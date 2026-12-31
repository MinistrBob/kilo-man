package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The models of the settings of a project and of the program (record 006, section 4): what the
// pages of the settings show, as the application of the panel reads it — at the addresses
// /projects/<owner>/<name>/settings.json and /settings.json. The panel reads the files by the code
// of policy, without an access to the clone of the project and to GitHub; a file that is invalid or
// missing closes no model — the values that could be read are in their place, the rest are empty,
// and the keys that could not be read are listed.

// Texts of the models of the settings: the value of a key the file does not name, the states of a
// file, the marks of a key and of a line of the stand.
const (
	// notSet is the value in the file of a key the file does not name.
	notSet = "не задано"
	// noBuiltIn is the value built into the program of the key model: a role is called only when a
	// file names the model (change 003, section 1).
	noBuiltIn = "вшитого значения нет"
	// validPolicy, validDefaults and absentDefaults are the states of a file that can be used as it
	// is written. The file of the defaults may be absent — it is no error, the built-in values act.
	validPolicy    = "действительна"
	validDefaults  = "действительны"
	absentDefaults = "файла нет — действуют вшитые значения"
	// actsNextRound and needsRestart are the marks of the action of an edit of a key (record 006,
	// section 4, point 4).
	actsNextRound = "действует со следующего раунда службы"
	needsRestart  = "требуется перезапуск службы leader"
	// unassignedKey is why the panel shows a key of the code that stands in no table for reading
	// only (record 006, section 4, point 2; П2).
	unassignedKey = "ключ не отнесён к редактируемым"
	// willBeDeleted is the mark of a key that could not be read from the file: a saving carries it
	// over to the new file no more (record 006, section 4, point 5; Б9).
	willBeDeleted = "при сохранении будут удалены"
	// standMark is the mark of every line of the block «Окружение стенда», and standUnavailable
	// what the block says when the file .env is not mounted to the panel.
	standMark        = "правит оператор на хосте; действует после пересоздания контейнеров"
	standUnavailable = "файл .env панели недоступен"
)

// ProjectSettings is the model of the settings of a project — the policy of the target project as
// the panel shows it (record 006, section 4, point 1): the model of the address
// /projects/<owner>/<name>/settings.json.
type ProjectSettings struct {
	// Project is the name owner/name of the project as the database spells it, RepoID the identity
	// of its repository in GitHub.
	Project string
	RepoID  string
	// Path of the file of the policy — the path of the registration, never of a request — and
	// Version, the SHA-256 of its bytes: empty when the file cannot be read.
	Path    string
	Version string
	// State is validPolicy, or the cause by the text of policy — unavailable, invalid or the policy
	// of another project —; Valid says which of the two it is. BecauseOfDefaults says the policy is
	// invalid because of the file of the defaults of the installation: the cause names the file, and
	// the page links to the settings of the program.
	State             string
	Valid             bool
	BecauseOfDefaults bool
	// Broken says not one key could be read: the file is missing, cannot be read or is not an object
	// of JSON. The panel cannot mend such a policy — the keys for reading only, repo among them,
	// have no source —, the file has to be corrected on the host.
	Broken bool
	// Keys are the rows of the page: every key of the code of policy by its dotted name, in the
	// order of the code.
	Keys []PolicyKey
	// Unread are the keys whose value could not be read from the file, in the order of the code.
	Unread []UnreadKey
	// Changes are the last 20 entries of the journal of the changes of the settings of this project
	// (record 006, section 5, point 10) — settings-changes.jsonl in the directory of the data —,
	// the newest last, without the author, who stands in the file of the journal alone (Б3).
	// ChangedOutside says the version of the file is not the one after the last entry, or that
	// there is no entry: the file was changed outside the panel or the panel has not written it
	// yet (point 11).
	Changes        []Change
	ChangedOutside bool
}

// PolicyKey is one key of the policy of the project as the page of its settings shows it.
type PolicyKey struct {
	// Name is the key by its dotted name: human.pr, branches.working, label.
	Name string
	// InFile is the value in the file as the text of JSON — true, "main", an object or an array over
	// several lines —; notSet when the file does not name the key, empty when it could not be read
	// and the key stands in Unread.
	InFile string
	// Effective is the effective value of a setting of the application with its source — the policy,
	// the defaults or the program (change 003, section 3) —; nil for the keys of the project and for
	// every key while the files cannot be read as they are written.
	Effective *Effective
	// Editable says the key is in the table of the keys the panel edits by its form (record 006,
	// section 5, point 1); ReadOnly is why the panel shows it for reading only, empty for an
	// editable key.
	Editable bool
	ReadOnly string
	// Action is the mark of the action of an edit of the key: actsNextRound, or needsRestart for a
	// key of the table of the startup keys.
	Action string
}

// Effective is the effective value of a setting of the application with its source.
type Effective struct {
	Value  any
	Source policy.Source
}

// UnreadKey is a key of the file whose value the panel could not read for showing: the file is no
// object of JSON, or the parent of the compound key is not one (record 006, section 1). A saving
// carries it over no more — Warning says so before the form is sent.
type UnreadKey struct {
	Name    string
	Warning string
}

// DefaultsSettings is the model of the settings of the program — the file of the defaults of the
// installation as the panel shows it (record 006, section 4, point 3): the model of the address
// /settings.json. The block «Окружение стенда» — the parameters of the stand from .env, for reading
// only — is part of it.
type DefaultsSettings struct {
	// Path of the file of the defaults — defaults.json next to the database — and Version, the
	// SHA-256 of its bytes; of the file {} when the file is not there, as policy names the version
	// of the defaults that are absent.
	Path    string
	Version string
	// State is validDefaults, absentDefaults or the cause by the text of policy; Absent says the
	// file is not there and Valid that the file can be used as it is written — absent included.
	State  string
	Absent bool
	Valid  bool
	// Broken says the file is there and not one key could be read: it cannot be read or is not an
	// object of JSON. The defaults have no required keys: a saving replaces such a file with the
	// content of the form.
	Broken bool
	// Keys are the rows of the page: every key of the settings of the application by its dotted
	// name, in the order of the code.
	Keys []DefaultsKey
	// Unread are the keys whose value could not be read from the file, in the order of the code.
	Unread []UnreadKey
	// Changes and ChangedOutside are the journal of the changes of the defaults, as
	// ProjectSettings.Changes and ChangedOutside are for a project.
	Changes        []Change
	ChangedOutside bool
	// Stand is the block «Окружение стенда».
	Stand Stand
}

// DefaultsKey is one key of the file of the defaults as the page of the settings of the program
// shows it.
type DefaultsKey struct {
	// Name is the key by its dotted name.
	Name string
	// InFile is the value in the file as the text of JSON; notSet when the file does not name the
	// key, empty when it could not be read and the key stands in Unread.
	InFile string
	// BuiltIn is the value built into the program that acts when neither file names the key — the
	// flag, the string or the pause in the Go notation —; noBuiltIn for the model.
	BuiltIn any
	// Projects are the registered projects that take the key from the defaults — their policy is
	// read with this file and does not name the key —, by name: the page shows their number and
	// warns that an edit of the key replaces their notices (record 006, section 5, point 9). A
	// project whose policy cannot be read takes nothing from the file and is not among them.
	Projects []string
	// Editable says the key is in the table of the keys the panel edits by its form; ReadOnly is
	// why the panel shows it for reading only, empty for an editable key.
	Editable bool
	ReadOnly string
	// Action is the mark of the action of an edit of the key, as PolicyKey.Action.
	Action string
}

// Stand is the block «Окружение стенда» of the settings of the program (record 006, section 4,
// point 3; the decisions В6, Б4, П3 and П16): the parameters of the stand from the file .env of
// the directory of Compose, for reading only — Compose reads the file on the host, the panel
// edits nothing in it. Only the variables of the display list are shown, whatever else the file
// holds: a secret put into .env by chance does not reach the browser.
type Stand struct {
	// State is empty when the file was read, and standUnavailable when it was not — the file is not
	// mounted to the panel; the rest of the page works all the same.
	State string
	// Lines — one for every variable of the display list that the file names, in the order of the
	// list; a variable the file does not name has no line.
	Lines []StandLine
}

// StandLine is one line of the block «Окружение стенда»: a variable of the display list that the
// file .env names, with the text of its line.
type StandLine struct {
	// Name is the variable.
	Name string
	// Value is the text of the line of the file after the sign =, as it is written: the panel
	// puts no value of the environment in its place.
	Value string
	// Mark is the mark of every line of the block: standMark.
	Mark string
	// Note is what the page says about the variable besides the mark — the variables KILO_MAN_LEAD_*
	// that went out of Compose —; empty for the rest.
	Note string
}

// ProjectSettings returns the settings of the project registered under the name owner/name —
// found as store.ProjectByName finds it, ignoring the case. A project that is not registered is
// store.ErrNotFound.
func (r *Reader) ProjectSettings(ctx context.Context, name string) (ProjectSettings, error) {
	var model ProjectSettings
	err := r.source.read(func(st *store.Store) (err error) {
		project, err := st.ProjectByName(ctx, name)
		if err != nil {
			return err
		}
		model = policySettings(st.Path(), project)
		return nil
	})
	return model, err
}

// DefaultsSettings returns the settings of the program: the file of the defaults of the installation
// next to the database, with the registered projects that take each key from it, and the block
// «Окружение стенда» from the file of the stand the reader knows.
func (r *Reader) DefaultsSettings(ctx context.Context) (DefaultsSettings, error) {
	var model DefaultsSettings
	err := r.source.read(func(st *store.Store) (err error) {
		var projects []store.Project
		if projects, err = st.Projects(ctx); err != nil {
			return err
		}
		model = defaultsSettings(st.Path(), projects, r.env)
		return nil
	})
	return model, err
}

// policySettings builds the model of the settings of the project: its policy is read twice — as
// the service reads it before every round, LoadRegistered, which says whether it is valid and
// gives the effective values; and as the object of JSON it is written, which gives the values in
// the file whoever valid they are. The two readings see the file as it stands at their moment: a
// file the operator rewrites in between shows the values of the second reading with the state of
// the first, and the next reading of the page shows both anew.
func policySettings(db string, project store.Project) ProjectSettings {
	file := readSettingsFile(project.PolicyPath)
	model := ProjectSettings{Project: project.Name, RepoID: project.RepoID, Path: project.PolicyPath,
		Version: file.version, Broken: file.object == nil, Keys: []PolicyKey{}, Unread: []UnreadKey{}}
	// The journal of the project says whether the file on the disk is the one the panel wrote last.
	model.Changes, model.ChangedOutside = changesOf(db, project.Name, file.version)
	var effective map[string]policy.Setting
	if loaded, err := policy.LoadRegistered(db, project.PolicyPath, project.Name); err != nil {
		model.State = err.Error()
		model.BecauseOfDefaults = errors.Is(err, policy.ErrDefaultsUnavailable) || errors.Is(err, policy.ErrDefaultsInvalid)
	} else {
		model.State, model.Valid = validPolicy, true
		effective = loaded.Settings()
	}
	for _, key := range leaves(policy.Keys()) {
		row := PolicyKey{Name: key, Action: actionOf(key)}
		var read bool
		if row.InFile, read = file.inFile(key); read {
			if setting, is := effective[key]; is {
				row.Effective = &Effective{Value: setting.Value, Source: setting.Source}
			}
		} else {
			model.Unread = append(model.Unread, UnreadKey{Name: key, Warning: willBeDeleted})
		}
		row.Editable, row.ReadOnly = access(key)
		model.Keys = append(model.Keys, row)
	}
	return model
}

// defaultsSettings builds the model of the settings of the program over the file of the defaults
// next to the database at db and the registered projects, with the block «Окружение стенда» from
// the file at env. The file is read twice, as the policy of a project is in policySettings.
func defaultsSettings(db string, projects []store.Project, env string) DefaultsSettings {
	// The file is read as the saving of the defaults reads it: a file that is not there counts as
	// {}, with its version (change 003, section 3) — every key is read and «не задано», the page
	// shows the built-in values. It is no damaged file — a missing file is no error for the defaults.
	file := readDefaultsFile(policy.DefaultsPath(db))
	model := DefaultsSettings{Path: file.path, Absent: file.absent, Keys: []DefaultsKey{}, Unread: []UnreadKey{}}
	model.Version, model.Broken = file.version, file.object == nil
	// The defaults are the object of the journal with no project.
	model.Changes, model.ChangedOutside = changesOf(db, "", file.version)
	// A project takes a key from the defaults when its policy is read with them and the source of
	// the key is the defaults; the file of the defaults that cannot be read gives no project a
	// value, and a policy that cannot be read takes none.
	taken := map[string][]string{}
	if _, err := policy.LoadDefaults(db); err != nil {
		model.State = err.Error()
	} else {
		model.State, model.Valid = validDefaults, true
		if model.Absent {
			model.State = absentDefaults
		}
		for _, project := range projects {
			loaded, err := policy.LoadRegistered(db, project.PolicyPath, project.Name)
			if err != nil {
				continue
			}
			for _, key := range leaves(policy.SettingKeys()) {
				if loaded.Source(key) == policy.SourceDefaults {
					taken[key] = append(taken[key], project.Name)
				}
			}
		}
	}
	for _, key := range leaves(policy.SettingKeys()) {
		row := DefaultsKey{Name: key, BuiltIn: builtIn(key), Projects: taken[key], Action: actionOf(key)}
		if row.Projects == nil {
			row.Projects = []string{}
		}
		var read bool
		if row.InFile, read = file.inFile(key); !read {
			model.Unread = append(model.Unread, UnreadKey{Name: key, Warning: willBeDeleted})
		}
		row.Editable, row.ReadOnly = access(key)
		model.Keys = append(model.Keys, row)
	}
	model.Stand = readStand(env)
	return model
}

// fileSettings is a file of the settings — the policy of a project or the defaults of the
// installation — as the panel reads it for showing (record 006, section 4, point 5): the bytes give
// the version, the object gives the values. A file that is not there, cannot be read or is not an
// object of JSON has no object: not one key could be read, and the page lists every key as unread.
type fileSettings struct {
	path    string
	version string
	// content is the file as it stands; the saving compares its own text with it and reads the keys
	// in their order from it (saving.go).
	content []byte
	// absent says the file is not there — no error for the defaults, which may be absent.
	absent bool
	object map[string]json.RawMessage
}

// readSettingsFile reads the file at path as the panel shows it, whoever valid it is.
func readSettingsFile(path string) fileSettings {
	file := fileSettings{path: path}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		file.absent = true
		return file
	}
	if err != nil {
		return file
	}
	file.content, file.version = content, versionOf(content)
	if json.Unmarshal(content, &file.object) != nil || file.object == nil {
		file.object = nil
	}
	return file
}

// readDefaultsFile reads the file of the defaults of the installation at path — the one the page
// of the settings of the program shows and their saving replaces — as readSettingsFile gives it,
// with the file that is not there counting as the file {} with its version: so policy names the
// version of the defaults that are absent (change 003, section 3), and so the version of the form
// and the one on the disk compare equal while the file is not there. absent stays set.
func readDefaultsFile(path string) fileSettings {
	file := readSettingsFile(path)
	if file.absent {
		file.content, file.version = []byte("{}"), versionOf([]byte("{}"))
		file.object = map[string]json.RawMessage{}
	}
	return file
}

// inFile is the value of the key in the file as the text of JSON, without the spaces around it:
// notSet when the file does not name the key. ok is false when the key could not be read — the
// file is no object, or the parent of the compound key is not one (record 006, section 1).
func (f fileSettings) inFile(key string) (value string, ok bool) {
	if f.object == nil {
		return "", false
	}
	name, flag, compound := strings.Cut(key, ".")
	raw, named := f.object[name]
	if !named {
		return notSet, true
	}
	if !compound {
		return string(bytes.TrimSpace(raw)), true
	}
	var parent map[string]json.RawMessage
	if json.Unmarshal(raw, &parent) != nil || parent == nil {
		return "", false
	}
	if raw, named = parent[flag]; !named {
		return notSet, true
	}
	return string(bytes.TrimSpace(raw)), true
}

// versionOf is the version of a file of the settings: the SHA-256 of its bytes, as policy names it.
func versionOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// leaves are the rows of a page of the settings: the keys of a file of the settings by their
// dotted name, in the order of the code (record 006, section 4, point 2). The objects human, agent
// and branches stand by their flags and branches: the form names a field by the dotted name
// (section 5, point 3), the table of the editable keys knows no whole object, and a flag the parent
// of which is not an object is unread by its name (Б9). Every other key is a row of its own.
func leaves(keys []string) []string {
	var rows []string
	for _, key := range keys {
		var flags []string
		switch key {
		case "human":
			flags = policy.HumanFlags
		case "agent":
			flags = policy.AgentKeys
		case "branches":
			flags = []string{"working", "release"}
		}
		if flags == nil {
			rows = append(rows, key)
			continue
		}
		for _, flag := range flags {
			rows = append(rows, key+"."+flag)
		}
	}
	return rows
}

// readOnly are the keys of the files of the settings the panel shows for reading only, by the
// dotted name, with the reason — the table of record 006, section 5, point 1 (the decision В1);
// the keys of the project stand in the policy alone. The keys of the settings of the application
// are in every key policy.SettingKeys gives, and access tells a key of the code from the others.
var readOnly = map[string]string{
	"repo":             "идентификатор ТП: смена означала бы другой проект, сверку LoadRegistered не проходит; задаёт connect",
	"spec":             "принятая редакция: connect проверяет четыре параметра по локальному клону ТП, клон — у исполнителя, панель его не видит",
	"gates":            "гейт: список изменений гейтов, которые КМ пропускает без владельца",
	"human.protected":  "гейт: с выключенным флагом изменения гейтов идут без одобрения владельца",
	"human.spec":       "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"human.change":     "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"human.plan":       "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"human.milestone":  "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"human.release":    "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"human.production": "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"human.cleanup":    "решение КМ по флагу не реализовано: false недействительно в любом файле, панель показывает «включено»",
	"automation":       "единственное допустимое значение — false; true файл отвергает: фоновая выдача включается ключом agent.automation политики ТП",
}

// edited are the keys the panel edits by its form (record 006, section 5, point 1): the trusted
// parameters of the project, the flags of the human with a decision of the coordinator of their
// own, the flags of the agent, app_checks and the settings of the application.
var edited = []string{"human.pr", "human.exception", "human.close_issue", "agent.automation",
	"agent.branch_autoupdate", "app_checks", "label", "merge_method", "interval", "model", "worktrees",
	"branches.working", "branches.release", "checks", "paths", "reviewer", "initiators", "owner", "admins"}

// access tells how the panel treats the key: editable, or read-only with the reason. A key of the
// code that stands in neither — the task that added it to the code did not put it into the table —
// is read-only with the reason unassignedKey (П2), until a task puts it into the table.
func access(key string) (editable bool, reason string) {
	if reason, found := readOnly[key]; found {
		return false, reason
	}
	if slices.Contains(edited, key) {
		return true, ""
	}
	return false, unassignedKey
}

// startupKeys are the keys of the files of the settings the service that leads the tasks takes from
// the flags of its command at its start and not from the file it reads anew before every round
// (record 006, section 4, point 4): an edit of such a key acts after a restart of the service
// leader, which the panel does not do. The table is one for the panel; the task of the record
// fills it by the code of the service on the day of the writing — ServiceConfig and dispatchers of
// dispatch/service.go: since M2-17 (PR #187) the service takes the label, the method of the merge,
// the directory of the worktrees, the model and the pause from its reading before every round and
// no key of the files from its flags, so the table is empty and every key carries actsNextRound.
// The task that changes the distribution edits the table.
var startupKeys = []string{}

// actionOf is the mark of the action of an edit of the key: needsRestart for a key of the table of
// the startup keys, actsNextRound for the rest.
func actionOf(key string) string {
	if slices.Contains(startupKeys, key) {
		return needsRestart
	}
	return actsNextRound
}

// builtIn is the value the program acts by when neither the policy of the project nor the file of
// the defaults names the key (change 003, section 1): the constants of policy, which the program
// acts by; the flags of the human are on and the flags of the agent and app_checks are off; the
// model has none. TestTheBuiltInValuesAreTheOnesOfPolicy keeps the values to the code of policy.
func builtIn(key string) any {
	switch key {
	case "label":
		return policy.DefaultLabel
	case "merge_method":
		return policy.DefaultMergeMethod
	case "interval":
		return policy.DefaultInterval.String()
	case "worktrees":
		return policy.DefaultWorktrees
	case "app_checks":
		return false
	case "model":
		return noBuiltIn
	}
	name, flag, compound := strings.Cut(key, ".")
	if !compound {
		return nil
	}
	switch name {
	case "human":
		if slices.Contains(policy.HumanFlags, flag) {
			return true
		}
	case "agent":
		if slices.Contains(policy.AgentKeys, flag) {
			return false
		}
	}
	return nil
}

// standEnv is the file of the parameters of the stand as the service web has it: .env of the
// directory of Compose, mounted for reading only (compose.yml; record 006, section 5, point 14).
const standEnv = "/run/kilo-man/env"

// leadGone is the note of the variables KILO_MAN_LEAD_* that went out of Compose with M2-20 (Б4).
const leadGone = "ушла из Compose с M2-20 — удалите строку из .env"

// standVariables is the display list of the block «Окружение стенда» (record 006, section 4, point
// 3; the decision П3): the variables of .env the panel shows, in this order — the whole .env.example
// but the directory of the secrets, the paths to the files of the keys (KILO_MAN_SECRETS_DIR,
// KILO_MAN_WEB_TLS_CERT, KILO_MAN_WEB_TLS_KEY) and the name of the owner of the login
// (KILO_MAN_WEB_USER) —, and the variables KILO_MAN_LEAD_* with the note of what became of them.
// A line of the file outside the list is not shown, whatever the operator put there.
// TestTheDisplayListCoversTheExampleOfTheStand keeps the list to .env.example.
var standVariables = []struct{ name, note string }{
	{name: "KILO_MAN_COORDINATOR_IMAGE"},
	{name: "KILO_MAN_EXECUTOR_IMAGE"},
	{name: "KILO_MAN_ANGIE_IMAGE"},
	{name: "KILO_MAN_COORDINATOR_DATA"},
	{name: "KILO_MAN_EXECUTOR_DATA"},
	{name: "KILO_MAN_UID"},
	{name: "KILO_MAN_GID"},
	{name: "DOCKER_GID"},
	{name: "KILO_MAN_SLOTS"},
	{name: "KILO_MAN_WEB_HOST"},
	{name: "KILO_MAN_WEB_PORT"},
	{name: "KILO_MAN_WEB_LISTEN"},
	{name: "KILO_MAN_LEAD_PROJECT", note: "до M4-01 передаётся службе leader флагом --project; после M4-01 уходит из Compose задачей M4-01"},
	{name: "KILO_MAN_LEAD_WORKTREES", note: leadGone},
	{name: "KILO_MAN_LEAD_MODEL", note: leadGone},
	{name: "KILO_MAN_LEAD_INTERVAL", note: leadGone},
	{name: "KILO_MAN_LEAD_LABEL", note: leadGone},
	{name: "KILO_MAN_LEAD_MERGE_METHOD", note: leadGone},
}

// readStand reads the lines of the display list from the file of the stand at path, as Compose
// reads the file: a line NAME=value, the lines of a comment and the empty ones apart. The value is
// the text after the sign = as it is written; a variable named twice keeps the last line.
func readStand(path string) Stand {
	content, err := os.ReadFile(path)
	if err != nil {
		return Stand{State: standUnavailable, Lines: []StandLine{}}
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(content), "\n") {
		name, value, set := strings.Cut(strings.TrimRight(line, "\r"), "=")
		if name = strings.TrimSpace(name); set && name != "" && !strings.HasPrefix(name, "#") {
			values[name] = value
		}
	}
	stand := Stand{Lines: []StandLine{}}
	for _, variable := range standVariables {
		if value, named := values[variable.name]; named {
			stand.Lines = append(stand.Lines, StandLine{Name: variable.name, Value: value, Mark: standMark, Note: variable.note})
		}
	}
	return stand
}
