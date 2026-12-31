// Package policy loads the settings of a target project that live outside the working copy
// of the roles, checks them and names their versions. The settings of the application — the
// flags of the human and of the agent, the observation of the applications, the label, the
// pause and the rest of the closed list of change 003 — come from three sources: the policy of
// the project, the file of the defaults of the installation and the values built into the
// program. The effective value of a key is the first one found in that order.
package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

// ErrUnavailable means the file of the policy cannot be read.
var ErrUnavailable = errors.New("недоступна")

// ErrInvalid means the policy cannot be used as it is written: an unknown key, a value of the
// wrong type, a required setting that is missing, a check of a source the coordinator does not
// observe, a check of an application that names no application or names Actions, a check of an
// application that is listed while their observation is off, or a function that is not
// implemented yet.
var ErrInvalid = errors.New("недействительна")

// ErrDefaultsUnavailable means the file of the defaults of the installation cannot be read.
var ErrDefaultsUnavailable = errors.New("недоступны")

// ErrDefaultsInvalid means the file of the defaults of the installation cannot be used as it is
// written: an unknown key — every key of the policy of a target project is unknown here —, a
// value of the wrong type or a value that breaks a rule the settings share with the policy. The
// built-in values do not step in for such a file: a typo must not change the mode of the projects
// in silence.
var ErrDefaultsInvalid = errors.New("недействительны")

// Built-in values of the settings of the application (change 003, section 1): they act when
// neither the policy of the project nor the file of the defaults names the key. The model has
// no built-in value: a role is called only when a file names one.
const (
	DefaultLabel       = "status:ready"
	DefaultMergeMethod = github.MergeCommit
	DefaultInterval    = 30 * time.Second
	DefaultWorktrees   = "/work"
)

// defaultsFile is the name of the file of the defaults of the installation, in the directory of
// the database of the coordinator.
const defaultsFile = "defaults.json"

// DefaultsPath returns the path of the file of the defaults of the installation the database at
// db belongs to: defaults.json next to the database. There is no flag and no variable of the
// environment for it: every command that reads a policy knows its database.
func DefaultsPath(db string) string {
	return filepath.Join(filepath.Dir(db), defaultsFile)
}

// sources are the sources of the required checks the adapter of GitHub observes: the jobs of
// GitHub Actions and the checks of third-party applications, their check runs and commit
// statuses. A check of an application is bound to it by the key app, the slug of the
// application, and is observed only when the key app_checks is on.
var sources = []string{github.SourceActions, github.SourceApp}

// HumanFlags are the flags of the participation of the human in the order of the table of
// change 001. A flag that is on waits for the human; every one is on by default. exception, pr,
// protected and close_issue may be off — the coordinator then decides by its rule —: the
// decision of the coordinator by any other flag is not implemented yet, and the file refuses it.
var HumanFlags = []string{
	"spec", "change", "plan", "pr", "close_issue", "exception", "milestone", "release", "protected",
	"production", "cleanup",
}

const (
	// FlagException names the flag of the exception of a task: a limit reached, a conflict or no
	// safe action left.
	FlagException = "exception"
	// FlagPR names the flag of the approval of the merge of the pull request: on — the merge
	// waits for the approval of the owner of the HEAD of the pull request.
	FlagPR = "pr"
	// FlagProtected names the flag of the changes of the gates and of the access: on — they
	// wait for a separate approval of the owner; off — the coordinator lets through the changes
	// the policy lists (Gates) and rejects the others.
	FlagProtected = "protected"
	// FlagCloseIssue names the flag of the closing of the issue of a task after its result is
	// confirmed in the working branch: on — the coordinator waits until the issue is closed by
	// the owner of the project or one of its administrators; off — the coordinator closes the
	// issue as completed itself, once, and checks the state in GitHub.
	FlagCloseIssue = "close_issue"
)

// decided are the flags whose decision by the coordinator is implemented: both files may turn
// them off. By every other flag every file refuses the value off.
var decided = []string{FlagException, FlagPR, FlagProtected, FlagCloseIssue}

// Protected are the gates of a target project: the paths a pull request may never change on
// its own — the rules of the checks and the roles, and the requirements. By the flag
// human.protected their change is the decision of the owner, or of the coordinator by the
// changes the policy lists under the key gates; the admission of the merge reads them.
var Protected = []string{"Makefile", ".github/", "AGENTS.md", ".kilo/", "docs/spec.md", "docs/changes/", "docs/design/"}

// AgentKeys are the keys of the object agent: what the agents of the coordinator do by
// themselves. Every one is off by default — the service leads no task, and the human is asked —;
// the file refuses an unknown key of the object and a value that is not a boolean.
var AgentKeys = []string{"automation", "branch_autoupdate"}

// FlagAutomation names the key that turns the leading of the tasks of the project over to the
// service: on — the service polls the label, reserves the issues and leads the tasks of this
// project by itself; off — the service leads none of them, and the commands of the command line
// work as before. A running service is needed beside the key: the key says which projects the
// service leads, and the service of the stand says whether anything is led at all.
const FlagAutomation = "automation"

// FlagBranchAutoupdate names the key that turns the update of the branch of the task over to the
// coordinator when the working branch moved after the PASS: on — the coordinator merges the
// working branch into the branch of the task and pushes, and the new commit passes the checks
// and the review anew by itself; off — the coordinator asks the human, whose answer makes the
// coordinator do the same or ends the attempt.
const FlagBranchAutoupdate = "branch_autoupdate"

// settingKeys are the keys of the settings of the application: the closed list of change 003,
// section 1 — a parameter with a value that suits any target project. The policy of the project
// and the file of the defaults of the installation name them the same way, and one code reads
// them from both: settingsOf. Every one is optional in both files.
var settingKeys = []string{"agent", "app_checks", "human", "interval", "label", "merge_method", "model", "worktrees"}

// projectKeys are the keys only the policy of a target project names: their value needs the
// knowledge of the project — its repository, branches, checks, paths, people and accepted spec —,
// so in the file of the defaults of the installation they are unknown keys. initiators, spec,
// owner, admins and gates are optional: without them the commands of M1 work as before, the
// assignment of an issue refuses with the cause, no answer of the discussion decides a wait for
// the human, and the coordinator lets through no change of the gates.
var projectKeys = []string{"admins", "automation", "branches", "checks", "gates", "initiators", "owner", "paths",
	"repo", "reviewer", "spec"}

// keys are the keys of the file of the policy: the settings of the application and the keys of
// the project.
var keys = append(slices.Clone(settingKeys), projectKeys...)

// Keys returns the keys of the file of the policy and SettingKeys the keys the file of the
// defaults of the installation names too — the closed list of change 003, section 1 —, each in
// the order of the code and as a copy. The panel lists them on the pages of the settings
// (record 006, section 4, point 2): a new key of the code reaches the page by itself.
func Keys() []string {
	return slices.Clone(keys)
}

// SettingKeys returns the keys of the settings of the application — the keys Keys returns without
// the keys of the project —, as a copy.
func SettingKeys() []string {
	return slices.Clone(settingKeys)
}

// Check is one required check of the target project with its source and, for a check of an
// application, the application it is bound to. It is what the adapter of GitHub matches,
// github.Required, so the checks of a registered project reach the adapter as the policy
// names them.
type Check = github.Required

// Source says where the effective value of a setting of the application comes from: the policy
// of the project, the file of the defaults of the installation, or the program — the value built
// into it.
type Source string

// The sources of an effective value, in the order they are looked for.
const (
	SourcePolicy   Source = "policy"
	SourceDefaults Source = "defaults"
	SourceBuiltIn  Source = "built-in"
)

// Policy is one version of the settings of a target project. Version is the SHA-256 of the
// bytes of the file of the policy: two files with the same settings have the same version, and
// a decision taken under the policy names it. DefaultsPath and DefaultsVersion name the file of
// the defaults of the installation the settings of the application were read with and its
// version, the SHA-256 of the bytes of that file — of {} when there is none.
//
// The settings of the application hold their effective values: the one the policy names, else
// the one the file of the defaults names, else the value built into the program — for human and
// agent flag by flag. Source says where each of them comes from. Human holds every flag of
// HumanFlags, and Agent the flags one of the files names. AppChecks tells whether the checks of
// the applications of the list are observed: off until a file turns them on. Label is the label
// of the ready issues, MergeMethod the method of the merge, Interval the pause between two
// rounds of the service and Worktrees the directory the worktrees of the tasks are made in; Model
// is the model of the roles, empty until a file names one.
//
// Initiators are the accounts of GitHub whose issue the assignment takes, and Spec the accepted
// revision of the spec; both are nil unless the key of the policy is set. Owner is the account of
// GitHub of the owner of the project and Admins the accounts of its administrators: they are the
// ones whose answer decides a wait for the human; both are empty unless their key is set, and
// then nobody decides. Gates are the changes of the gates the coordinator lets through by itself
// while human.protected is off — it rejects every other change of the gates —; they are empty
// unless the key is set.
type Policy struct {
	Path            string          `json:"path"`
	Version         string          `json:"version"`
	DefaultsPath    string          `json:"defaults_path"`
	DefaultsVersion string          `json:"defaults_version"`
	Repo            string          `json:"repo"`
	Working         string          `json:"working_branch"`
	Release         string          `json:"release_branch"`
	Checks          []Check         `json:"checks"`
	Paths           []string        `json:"paths"`
	Gates           []string        `json:"gates,omitempty"`
	Reviewer        string          `json:"reviewer"`
	Automation      bool            `json:"automation"`
	AppChecks       bool            `json:"app_checks"`
	Human           map[string]bool `json:"human"`
	Agent           map[string]bool `json:"agent"`
	Label           string          `json:"label"`
	MergeMethod     string          `json:"merge_method"`
	Interval        time.Duration   `json:"interval"`
	Model           string          `json:"model"`
	Worktrees       string          `json:"worktrees"`
	Initiators      []string        `json:"initiators,omitempty"`
	Spec            *Spec           `json:"spec,omitempty"`
	Owner           string          `json:"owner,omitempty"`
	Admins          []string        `json:"admins,omitempty"`

	// DefaultsAbsent says that the file of the defaults is not there: it counts as the file {},
	// the built-in values act and the version is the one of that file. The answer of connect
	// names the path and the version alone, so the field is not printed.
	DefaultsAbsent bool `json:"-"`

	// from says, by the dotted name of a setting of the application, which file gave it its
	// effective value.
	from map[string]Source
}

// Spec is the accepted revision of the spec of the target project: the four parameters of
// check-spec and connect. Repo is the absolute path of the local clone of the project, Path
// the spec from its root, Ref the checked Git link and Accepted the full SHA of the commit the
// owner accepted.
type Spec struct {
	Repo     string `json:"repo"`
	Path     string `json:"path"`
	Ref      string `json:"ref"`
	Accepted string `json:"accepted"`
}

// Load reads the policy at path together with the file of the defaults of the installation —
// defaults.json in the directory of the database at db —, checks both by the same rules and
// returns the policy with the effective values and its version. A file that cannot be read is
// ErrUnavailable or ErrDefaultsUnavailable; an unknown key, a value of the wrong type, a missing
// required setting, a check of an unknown source, a check of an application listed while the
// effective key app_checks is off and a function that is not implemented yet are ErrInvalid, and
// the same in the file of the defaults is ErrDefaultsInvalid. Every error names the file and the
// cause. A file of the defaults that is not there is no error: the built-in values act.
func Load(db, path string) (Policy, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("политика %s: %w: %v", path, ErrUnavailable, err)
	}
	def, err := readDefaults(DefaultsPath(db))
	if err != nil {
		return Policy{}, err
	}
	loaded, err := parse(path, content, def)
	if err != nil {
		return Policy{}, fmt.Errorf("политика %s: %w: %v", path, ErrInvalid, err)
	}
	loaded.Version = versionOf(content)
	return loaded, nil
}

// LoadRegistered reads the policy of the registered project at path — together with the file of
// the defaults next to the database at db, as Load does — and checks that it still names the
// repository registered under the name owner/name: the registration and the policy belong
// together, and a file that was replaced by the policy of another project does not govern the
// actions of this one.
func LoadRegistered(db, path, name string) (Policy, error) {
	loaded, err := Load(db, path)
	if err != nil {
		return Policy{}, err
	}
	if err := namesRepository(loaded, name); err != nil {
		return Policy{}, err
	}
	return loaded, nil
}

// namesRepository refuses a policy that names another repository than the one registered under
// the name.
func namesRepository(loaded Policy, name string) error {
	if !strings.EqualFold(loaded.Repo, name) {
		return fmt.Errorf("политика %s относится к ТП %s, а в базе зарегистрирован %s",
			loaded.Path, loaded.Repo, name)
	}
	return nil
}

// LoadDefaults reads the file of the defaults of the installation next to the database at db
// alone, as every reader of a policy reads it, and returns the settings of the application over
// it: the value the file names, else the value built into the program, so the source of every
// value is SourceDefaults or SourceBuiltIn. The policy carries no key of a project — only the
// settings, the path of the file and its version —: it describes the installation, as the
// command policy does without --project. A file that is not there is no error: the built-in
// values act, with the version of the file {}. A file that cannot be read is
// ErrDefaultsUnavailable and one that cannot be used is ErrDefaultsInvalid; both name the path
// and the cause.
func LoadDefaults(db string) (Policy, error) {
	def, err := readDefaults(DefaultsPath(db))
	if err != nil {
		return Policy{}, err
	}
	var loaded Policy
	loaded.apply(settings{}, def)
	return loaded, nil
}

// Setting is the effective value of one setting of the application with its source, as the
// command policy prints it. The pause is a string in the Go notation — 30s, 1m0s —, and the
// model without a value is nil.
type Setting struct {
	Value  any    `json:"value"`
	Source Source `json:"source"`
}

// Settings returns the effective value of every setting of the application — each key of the
// table of change 003, section 1, by its dotted name — with its source: one element for every
// flag of human and agent, and for app_checks, label, merge_method, interval, model and
// worktrees.
func (p Policy) Settings() map[string]Setting {
	values := make(map[string]Setting, len(HumanFlags)+len(AgentKeys)+6)
	for _, flag := range HumanFlags {
		values["human."+flag] = Setting{p.WaitsForTheHuman(flag), p.Source("human." + flag)}
	}
	for _, flag := range AgentKeys {
		values["agent."+flag] = Setting{p.Agent[flag], p.Source("agent." + flag)}
	}
	var model any
	if p.Model != "" {
		model = p.Model
	}
	values["app_checks"] = Setting{p.AppChecks, p.Source("app_checks")}
	values["label"] = Setting{p.Label, p.Source("label")}
	values["merge_method"] = Setting{p.MergeMethod, p.Source("merge_method")}
	values["interval"] = Setting{p.Interval.String(), p.Source("interval")}
	values["model"] = Setting{model, p.Source("model")}
	values["worktrees"] = Setting{p.Worktrees, p.Source("worktrees")}
	return values
}

// Source says where the effective value of the setting comes from, by its dotted name — human.pr,
// agent.automation, label and so on. A setting neither file names is built in, and so is every
// setting of a value built without the files.
func (p Policy) Source(setting string) Source {
	if from, named := p.from[setting]; named {
		return from
	}
	return SourceBuiltIn
}

// WithoutModel is the refusal of an action that would call a role of the project while no file
// names the model of the roles — neither the policy nor the defaults of the installation: a
// command does not run, the service does not start, and a step of a running service that needs
// a role is not performed, with this cause (change 003, sections 10 and 11). It is nil when the
// project has an effective model.
func (p Policy) WithoutModel() error {
	if p.Model != "" {
		return nil
	}
	return fmt.Errorf("не задана модель ролей: назовите model в файле умолчаний %s или в политике ТП %s",
		p.DefaultsPath, p.Path)
}

// DefaultsLine is the line of the journal about the file of the defaults of the installation the
// policy was read with (change 003, section 5.3). Both services write it at their start, with
// before empty, and the service that leads the tasks writes it again when a later reading finds
// another version — a file that changed, appeared or disappeared —, naming in before the version
// the journal wrote about last.
func (p Policy) DefaultsLine(before string) string {
	switch {
	case p.DefaultsAbsent && before == "":
		return fmt.Sprintf("умолчания: файл %s отсутствует, действуют вшитые значения", p.DefaultsPath)
	case p.DefaultsAbsent:
		return fmt.Sprintf("умолчания: файл %s отсутствует, действуют вшитые значения, было %s", p.DefaultsPath, before)
	case before == "":
		return fmt.Sprintf("умолчания: файл %s, версия %s", p.DefaultsPath, p.DefaultsVersion)
	}
	return fmt.Sprintf("умолчания: файл %s, версия %s, было %s", p.DefaultsPath, p.DefaultsVersion, before)
}

// CheckNames returns the names of the required checks in the order of the policy.
func (p Policy) CheckNames() []string {
	names := make([]string, 0, len(p.Checks))
	for _, check := range p.Checks {
		names = append(names, check.Name)
	}
	return names
}

// Initiates reports whether the account is one of the trusted initiators of the project. The
// names of GitHub ignore the case, and an account that is not named initiates nothing.
func (p Policy) Initiates(login string) bool {
	return slices.ContainsFunc(p.Initiators, func(trusted string) bool { return strings.EqualFold(trusted, login) })
}

// Decides reports whether the account is the owner of the project or one of its
// administrators: the ones whose answer in the discussion of GitHub decides a wait for the
// human. The names of GitHub ignore the case; a policy that names neither, and an empty
// account, decide nothing.
func (p Policy) Decides(login string) bool {
	if login == "" {
		return false
	}
	return strings.EqualFold(p.Owner, login) ||
		slices.ContainsFunc(p.Admins, func(admin string) bool { return strings.EqualFold(admin, login) })
}

// WaitsForTheHuman reports whether the flag of the human is on: an attempt the flag is about
// goes to the human and waits. A flag neither file names — the key human without it, or a value
// built without the flags — is on: omitted means the human decides.
func (p Policy) WaitsForTheHuman(flag string) bool {
	if on, named := p.Human[flag]; named {
		return on
	}
	return true
}

// FlagsVersion is the fold of the effective flags of the target project — human.* and agent.* —
// (change 003, section 7.3): the SHA-256 of the canonical JSON record of the two objects with
// the values that act, every flag of HumanFlags and of AgentKeys by its effective value. A
// notice of the wait for a human decision stores the fold with the versions, and a repeated
// call, and the check of a decision before the action it allows, compare the folds: the same
// fold means the question stands as it was asked, whatever else the file of the defaults or the
// policy says — the version of the defaults alone decides nothing. The record is canonical —
// encoding/json writes the keys of every object in order —, so one set of effective values has
// one fold in every run of every version of the program; a change of the record would take back
// the decisions and replace the notices stored before it.
func (p Policy) FlagsVersion() string {
	human := make(map[string]bool, len(HumanFlags))
	for _, flag := range HumanFlags {
		human[flag] = p.WaitsForTheHuman(flag)
	}
	agent := make(map[string]bool, len(AgentKeys))
	for _, flag := range AgentKeys {
		agent[flag] = p.Agent[flag]
	}
	// A map of strings and booleans is always written; the fold of nothing is not a value.
	record, _ := json.Marshal(map[string]map[string]bool{"human": human, "agent": agent})
	return versionOf(record)
}

// SameSet reports whether both lists name the same values: the spaces and the trailing slash
// of every value are dropped, empty values and repetitions are ignored, the order does not
// matter. Two empty lists are the same set.
func SameSet(a, b []string) bool {
	return slices.Equal(normalized(a), normalized(b))
}

// normalized returns the values of the list without spaces and trailing slashes, without
// empty values and repetitions, in order.
func normalized(values []string) []string {
	var out []string
	for _, value := range values {
		if value = strings.TrimSuffix(strings.TrimSpace(value), "/"); value != "" && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	slices.Sort(out)
	return out
}

// settings are the settings of the application as one file names them: every key is optional,
// so a scalar is a pointer that stays nil until the file names it, and the maps hold the flags
// the file names alone.
type settings struct {
	Human       map[string]bool
	Agent       map[string]bool
	AppChecks   *bool
	Label       *string
	MergeMethod *string
	Interval    *time.Duration
	Model       *string
	Worktrees   *string
}

// defaults is the file of the defaults of the installation as it was read: the settings it
// names — none when the file is not there —, its path, its version and whether it is there.
type defaults struct {
	Path    string
	Version string
	Absent  bool
	settings
}

// readDefaults reads the file of the defaults of the installation at path. A file that is not
// there is no error: it counts as the empty file {}, so the two give the projects the same values
// and the same version of the defaults, and Absent says which of them was read. A file that
// cannot be read is ErrDefaultsUnavailable, and one that cannot be used is ErrDefaultsInvalid;
// both name the path and the cause, and the built-in values do not step in.
func readDefaults(path string) (defaults, error) {
	content, err := os.ReadFile(path)
	absent := errors.Is(err, fs.ErrNotExist)
	if absent {
		content = []byte("{}")
	} else if err != nil {
		return defaults{}, fmt.Errorf("умолчания %s: %w: %v", path, ErrDefaultsUnavailable, err)
	}
	_, set, err := readSettings(content, settingKeys)
	if err != nil {
		return defaults{}, fmt.Errorf("умолчания %s: %w: %v", path, ErrDefaultsInvalid, err)
	}
	return defaults{Path: path, Version: versionOf(content), Absent: absent, settings: set}, nil
}

// readSettings checks the content of a file of the settings — the policy of a project or the
// defaults of an installation — whose keys must be among known, and returns it as an object with
// the settings of the application it names. The cause of a file that cannot be used comes back
// without the file: the reader of the file names it.
func readSettings(content []byte, known []string) (map[string]json.RawMessage, settings, error) {
	file, err := object(content)
	if err != nil {
		return nil, settings{}, err
	}
	for _, name := range sortedKeys(file) {
		if !slices.Contains(known, name) {
			return nil, settings{}, invalid("неизвестный ключ %q", name)
		}
	}
	set, err := settingsOf(file)
	if err != nil {
		return nil, settings{}, err
	}
	return file, set, nil
}

// object reads the content of a file of the settings as an object with the keys. Content that
// is not JSON, and JSON that is not an object, is refused with the type it turned out to be.
func object(content []byte) (map[string]json.RawMessage, error) {
	if text := bytes.TrimSpace(content); len(text) > 0 && text[0] != '{' {
		return nil, invalid("ожидается объект с ключами настроек, получено %s", typeName(text))
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(content, &file); err != nil {
		return nil, invalid("не удалось разобрать JSON: %v", err)
	}
	if file == nil {
		return nil, invalid("ожидается объект с ключами настроек, получено null")
	}
	return file, nil
}

// settingsOf reads the settings of the application the file names. The policy of the project and
// the file of the defaults of the installation are read here alike: the keys, the types and the
// rules are the same, and so is the cause when one of them is broken.
func settingsOf(file map[string]json.RawMessage) (settings, error) {
	set := settings{Human: map[string]bool{}, Agent: map[string]bool{}}
	if raw, ok := file["human"]; ok {
		if err := flagsOf(raw, set.Human); err != nil {
			return settings{}, err
		}
	}
	if raw, ok := file["agent"]; ok {
		if err := agentOf(raw, set.Agent); err != nil {
			return settings{}, err
		}
	}
	if raw, ok := file["app_checks"]; ok {
		set.AppChecks = new(bool)
		if err := value("app_checks", raw, set.AppChecks); err != nil {
			return settings{}, err
		}
	}
	if raw, ok := file["label"]; ok {
		read, err := stringOf("label", raw)
		if err != nil {
			return settings{}, err
		}
		if read == "" {
			return settings{}, invalid("ключ label: укажите метку готовых issue")
		}
		set.Label = &read
	}
	if raw, ok := file["merge_method"]; ok {
		read, err := stringOf("merge_method", raw)
		if err != nil {
			return settings{}, err
		}
		if !slices.Contains([]string{github.MergeCommit, github.MergeSquash, github.MergeRebase}, read) {
			return settings{}, invalid("ключ merge_method: ожидается merge, squash или rebase, а в файле %q", read)
		}
		set.MergeMethod = &read
	}
	if raw, ok := file["interval"]; ok {
		raw = json.RawMessage(bytes.TrimSpace(raw))
		var read string
		if len(raw) == 0 || raw[0] == 'n' || json.Unmarshal(raw, &read) != nil {
			return settings{}, invalid("ключ interval: ожидается положительная длительность, например 30s, а в файле %s",
				typeName(raw))
		}
		interval, err := time.ParseDuration(read)
		if err != nil || interval <= 0 {
			return settings{}, invalid("ключ interval: ожидается положительная длительность, например 30s, а в файле %q", read)
		}
		set.Interval = &interval
	}
	if raw, ok := file["model"]; ok {
		read, err := stringOf("model", raw)
		if err != nil {
			return settings{}, err
		}
		if read == "" {
			return settings{}, invalid("ключ model: укажите модель ролей в виде provider/model")
		}
		set.Model = &read
	}
	if raw, ok := file["worktrees"]; ok {
		read, err := stringOf("worktrees", raw)
		if err != nil {
			return settings{}, err
		}
		if !filepath.IsAbs(read) {
			return settings{}, invalid("ключ worktrees: укажите абсолютный путь к каталогу worktree, получен %q", read)
		}
		read = filepath.Clean(read)
		set.Worktrees = &read
	}
	return set, nil
}

// stringOf reads a key that is a string and returns it without the spaces at its ends.
func stringOf(key string, raw json.RawMessage) (string, error) {
	var read string
	if err := value(key, raw, &read); err != nil {
		return "", err
	}
	return strings.TrimSpace(read), nil
}

// apply sets the settings of the application of p to their effective values: the value the
// policy names, else the one the defaults of the installation name, else the value built into
// the program — for human and agent flag by flag. It remembers where every value came from and
// the file of the defaults it was read with.
func (p *Policy) apply(own settings, def defaults) {
	p.DefaultsPath, p.DefaultsVersion, p.DefaultsAbsent = def.Path, def.Version, def.Absent
	p.from = make(map[string]Source, len(HumanFlags)+len(AgentKeys)+6)
	p.Human = make(map[string]bool, len(HumanFlags))
	for _, flag := range HumanFlags {
		p.Human[flag], p.from["human."+flag] = effectiveFlag(own.Human, def.Human, flag, true)
	}
	// The map of the agent holds the flags a file names, as it always did: a flag nobody names is off.
	p.Agent = map[string]bool{}
	for _, flag := range AgentKeys {
		on, from := effectiveFlag(own.Agent, def.Agent, flag, false)
		p.from["agent."+flag] = from
		if from != SourceBuiltIn {
			p.Agent[flag] = on
		}
	}
	p.AppChecks, p.from["app_checks"] = effective(own.AppChecks, def.AppChecks, false)
	p.Label, p.from["label"] = effective(own.Label, def.Label, DefaultLabel)
	p.MergeMethod, p.from["merge_method"] = effective(own.MergeMethod, def.MergeMethod, DefaultMergeMethod)
	p.Interval, p.from["interval"] = effective(own.Interval, def.Interval, DefaultInterval)
	p.Model, p.from["model"] = effective(own.Model, def.Model, "")
	p.Worktrees, p.from["worktrees"] = effective(own.Worktrees, def.Worktrees, DefaultWorktrees)
}

// effective returns the effective value of a setting either file may name — the one of the
// policy, else the one of the defaults, else the value built into the program — and its source.
func effective[T any](own, inherited *T, builtIn T) (T, Source) {
	switch {
	case own != nil:
		return *own, SourcePolicy
	case inherited != nil:
		return *inherited, SourceDefaults
	}
	return builtIn, SourceBuiltIn
}

// effectiveFlag is effective for a flag of the objects human and agent, which a file names by
// its key in the map. The order is the same, flag by flag: the policy may override one flag of
// the object and take the rest from the defaults.
func effectiveFlag(own, inherited map[string]bool, flag string, builtIn bool) (bool, Source) {
	if on, named := own[flag]; named {
		return on, SourcePolicy
	}
	if on, named := inherited[flag]; named {
		return on, SourceDefaults
	}
	return builtIn, SourceBuiltIn
}

// versionOf is the version of a file of the settings: the SHA-256 of its bytes.
func versionOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// parse checks the content of the policy at path over the defaults of the installation and
// returns it without its version. The cause of a policy that cannot be used comes back without
// the file: Load names it.
func parse(path string, content []byte, def defaults) (Policy, error) {
	file, own, err := readSettings(content, keys)
	if err != nil {
		return Policy{}, err
	}
	p := Policy{Path: path}
	if raw, ok := file["automation"]; ok {
		if err := value("automation", raw, &p.Automation); err != nil {
			return Policy{}, err
		}
		if p.Automation {
			return Policy{}, invalid("ключ automation: фоновая выдача включается ключом agent.automation политики ТП; здесь оставьте false")
		}
	}
	// The settings of the application take their effective values before the keys of the project
	// are read: a check of an application is judged by the effective app_checks, which the policy
	// may leave to the defaults of the installation.
	p.apply(own, def)
	if raw, ok := file["initiators"]; ok {
		if err := initiatorsOf(raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["owner"]; ok {
		if err := ownerOf(raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["admins"]; ok {
		if err := adminsOf(raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["spec"]; ok {
		if err := specOf(raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if err := required(file, "repo", &p.Repo); err != nil {
		return Policy{}, err
	}
	if owner, project, found := strings.Cut(p.Repo, "/"); !found || owner == "" || project == "" ||
		strings.Contains(project, "/") {
		return Policy{}, invalid("ключ repo: укажите репозиторий в виде owner/name, получено %q", p.Repo)
	}
	if err := branchesOf(file, &p); err != nil {
		return Policy{}, err
	}
	if err := checksOf(file, &p); err != nil {
		return Policy{}, err
	}
	if err := pathsOf(file, &p); err != nil {
		return Policy{}, err
	}
	if raw, ok := file["gates"]; ok {
		if err := gatesOf(raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if err := required(file, "reviewer", &p.Reviewer); err != nil {
		return Policy{}, err
	}
	if p.Reviewer = strings.TrimSpace(p.Reviewer); p.Reviewer == "" {
		return Policy{}, invalid("ключ reviewer: укажите учётную запись GitHub роли reviewer")
	}
	return p, nil
}

// agentOf reads the object agent into agent: every key of AgentKeys is a boolean there. An
// unknown key of the object and a value of the wrong type are refused with the cause.
func agentOf(raw json.RawMessage, agent map[string]bool) error {
	object := map[string]json.RawMessage{}
	if err := value("agent", raw, &object); err != nil {
		return err
	}
	for _, name := range sortedKeys(object) {
		if !slices.Contains(AgentKeys, name) {
			return invalid("неизвестный ключ %q", "agent."+name)
		}
		var on bool
		if err := value("agent."+name, object[name], &on); err != nil {
			return err
		}
		agent[name] = on
	}
	return nil
}

// LeadsByItself reports whether the service leads the tasks of the project by itself
// (agent.automation). A project whose policy and defaults do not name the key does not: the
// commands of the command line work as before, and the service passes the project by.
func (p Policy) LeadsByItself() bool {
	return p.Agent[FlagAutomation]
}

// UpdatesTheBranch reports whether the coordinator updates the branch of the task by itself
// when the working branch moved after the PASS (agent.branch_autoupdate). A project whose policy
// and defaults do not name the key does not: the human is asked.
func (p Policy) UpdatesTheBranch() bool {
	return p.Agent[FlagBranchAutoupdate]
}

// flagsOf reads the object of the flags of the human into human, which holds the flags the file
// names. A flag that is off turns the decision of the coordinator on; by exception, pr,
// protected and close_issue that decision is implemented, and by every other flag it is refused
// with the cause — in the policy and in the defaults alike.
func flagsOf(raw json.RawMessage, human map[string]bool) error {
	flags := map[string]json.RawMessage{}
	if err := value("human", raw, &flags); err != nil {
		return err
	}
	for _, name := range sortedKeys(flags) {
		if !slices.Contains(HumanFlags, name) {
			return invalid("неизвестный ключ %q", "human."+name)
		}
		var on bool
		if err := value("human."+name, flags[name], &on); err != nil {
			return err
		}
		if !on && !slices.Contains(decided, name) {
			return invalid("ключ human.%s: собственное решение КМ по флагу %s не реализовано; оставьте true",
				name, name)
		}
		human[name] = on
	}
	return nil
}

// branchesOf reads the working and the release branch of the target project.
func branchesOf(file map[string]json.RawMessage, p *Policy) error {
	var raw json.RawMessage
	if err := required(file, "branches", &raw); err != nil {
		return err
	}
	branches := map[string]json.RawMessage{}
	if err := value("branches", raw, &branches); err != nil {
		return err
	}
	for _, name := range sortedKeys(branches) {
		if name != "working" && name != "release" {
			return invalid("неизвестный ключ %q", "branches."+name)
		}
	}
	for _, branch := range []struct {
		key    string
		branch *string
	}{{"working", &p.Working}, {"release", &p.Release}} {
		raw, ok := branches[branch.key]
		if !ok {
			return invalid("ключ branches.%s: обязательный ключ отсутствует", branch.key)
		}
		if err := value("branches."+branch.key, raw, branch.branch); err != nil {
			return err
		}
		if *branch.branch = strings.TrimSpace(*branch.branch); *branch.branch == "" {
			return invalid("ключ branches.%s: укажите ветку ТП", branch.key)
		}
	}
	// The merge of a task goes into the working branch. With the release branch of the same name
	// every such merge would be a merge into the release branch, whatever else the policy says.
	if branchName(p.Working) == branchName(p.Release) {
		return invalid("ключ branches: рабочая и релизная ветки совпадают (%q и %q): "+
			"мерж задачи в рабочей ветке стал бы мержем в релизную", p.Working, p.Release)
	}
	return nil
}

// branchName is the branch without the name of its remote, as the commands take the working
// branch: origin/develop and origin/e2e/m1 give develop and e2e/m1, and a name without a slash
// stays as it is (prBranch in main.go).
func branchName(branch string) string {
	if _, name, found := strings.Cut(branch, "/"); found {
		return name
	}
	return branch
}

// checksOf reads the required checks with their sources: at least one, every name once. A
// check of an application names the application it is bound to and is observed only when the
// effective key app_checks is on.
func checksOf(file map[string]json.RawMessage, p *Policy) error {
	items := []json.RawMessage{}
	if err := required(file, "checks", &items); err != nil {
		return err
	}
	if len(items) == 0 {
		return invalid("ключ checks: нужна хотя бы одна обязательная проверка")
	}
	for i, item := range items {
		check := map[string]json.RawMessage{}
		if err := value(fmt.Sprintf("checks[%d]", i), item, &check); err != nil {
			return err
		}
		for _, name := range sortedKeys(check) {
			if name != "source" && name != "name" && name != "app" {
				return invalid("неизвестный ключ %q", fmt.Sprintf("checks[%d].%s", i, name))
			}
		}
		var one Check
		for _, part := range []struct {
			key string
			to  *string
		}{{"source", &one.Source}, {"name", &one.Name}} {
			raw, ok := check[part.key]
			if !ok {
				return invalid("ключ checks[%d].%s: обязательный ключ отсутствует", i, part.key)
			}
			if err := value(fmt.Sprintf("checks[%d].%s", i, part.key), raw, part.to); err != nil {
				return err
			}
		}
		if raw, ok := check["app"]; ok {
			if err := value(fmt.Sprintf("checks[%d].app", i), raw, &one.App); err != nil {
				return err
			}
		}
		if one.Source = strings.TrimSpace(one.Source); !slices.Contains(sources, one.Source) {
			return invalid("ключ checks[%d].source: источник %q не наблюдается, ожидается %s",
				i, one.Source, strings.Join(sources, " или "))
		}
		if one.Name = strings.TrimSpace(one.Name); one.Name == "" {
			return invalid("ключ checks[%d].name: укажите имя проверки", i)
		}
		if err := applicationOf(i, &one); err != nil {
			return err
		}
		if slices.Contains(p.CheckNames(), one.Name) {
			return invalid("ключ checks: проверка %q повторяется", one.Name)
		}
		p.Checks = append(p.Checks, one)
	}
	// A check of an application that is listed while their observation is off would be skipped
	// in silence: the list is set up, but nobody looks at it. Such a policy is refused, so that
	// the mistake of the settings is seen before the first action.
	if i := slices.IndexFunc(p.Checks, func(check Check) bool { return check.Source == github.SourceApp }); i >= 0 && !p.AppChecks {
		return invalid("ключ app_checks: учёт проверок приложений выключен, а в списке есть проверка %q источника %s (checks[%d]); "+
			"включите \"app_checks\": true или уберите проверку из checks", p.Checks[i].Name, github.SourceApp, i)
	}
	return nil
}

// applicationOf checks the application a check is bound to. A check of an application has to
// name one: the adapter tells its reports from the reports of other applications and of
// Actions by it. A job of Actions takes none, and the application github-actions would turn
// the check into a job of Actions by another source.
func applicationOf(i int, check *Check) error {
	const key = "ключ checks[%d].app: "
	check.App = strings.TrimSpace(check.App)
	switch {
	case check.App != "" && check.Source != github.SourceApp:
		return invalid(key+"приложение называется только для источника %s, а у проверки источник %s",
			i, github.SourceApp, check.Source)
	case check.Source == github.SourceApp && check.App == "":
		return invalid(key+"у проверки источника %s не названо приложение; укажите slug приложения GitHub",
			i, github.SourceApp)
	case check.App == github.SourceActions:
		return invalid(key+"приложение %q создаёт задания GitHub Actions; для них источник %s",
			i, check.App, github.SourceActions)
	}
	return nil
}

// pathsOf reads the paths a pull request may change: relative paths of the project, at least
// one, every path once.
func pathsOf(file map[string]json.RawMessage, p *Policy) error {
	items := []json.RawMessage{}
	if err := required(file, "paths", &items); err != nil {
		return err
	}
	if len(items) == 0 {
		return invalid("ключ paths: нужен хотя бы один разрешённый путь")
	}
	for i, item := range items {
		allowed, err := pathOf("paths", i, item)
		if err != nil {
			return err
		}
		if slices.Contains(p.Paths, allowed) {
			return invalid("ключ paths: путь %q повторяется", allowed)
		}
		p.Paths = append(p.Paths, allowed)
	}
	return nil
}

// gatesOf reads the changes of the gates the coordinator lets through by itself with
// human.protected off: relative paths of the project inside the gates, every path once. A path
// outside the gates is no change of them: the key paths allows it.
func gatesOf(raw json.RawMessage, p *Policy) error {
	items := []json.RawMessage{}
	if err := value("gates", raw, &items); err != nil {
		return err
	}
	for i, item := range items {
		gate, err := pathOf("gates", i, item)
		if err != nil {
			return err
		}
		if !inside(gate, Protected) {
			return invalid("ключ gates[%d]: путь %q лежит вне гейтов (%s); изменения остальных путей разрешает ключ paths",
				i, gate, strings.Join(Protected, ", "))
		}
		if slices.Contains(p.Gates, gate) {
			return invalid("ключ gates: путь %q повторяется", gate)
		}
		p.Gates = append(p.Gates, gate)
	}
	return nil
}

// pathOf reads one path of a list of the policy: a relative path of the project without the
// trailing slash.
func pathOf(key string, i int, item json.RawMessage) (string, error) {
	var read string
	if err := value(fmt.Sprintf("%s[%d]", key, i), item, &read); err != nil {
		return "", err
	}
	if read = strings.TrimSuffix(strings.TrimSpace(read), "/"); read == "" || strings.HasPrefix(read, "/") ||
		strings.Contains(read, "..") {
		return "", invalid("ключ %s[%d]: путь должен быть относительным путём в проекте, а в файле путь %q", key, i, read)
	}
	return read, nil
}

// inside reports whether the file is one of the paths or lies below one of them. A path that
// names a directory takes the files below it, with or without its trailing slash; a file takes
// itself alone.
func inside(file string, paths []string) bool {
	return slices.ContainsFunc(paths, func(named string) bool {
		named = strings.TrimSuffix(named, "/")
		return file == named || strings.HasPrefix(file, named+"/")
	})
}

// initiatorsOf reads the trusted initiators of the project: the accounts of GitHub whose issue
// the assignment takes. At least one, every account once; the names of GitHub ignore the case.
func initiatorsOf(raw json.RawMessage, p *Policy) error {
	accounts, err := accountsOf("initiators", raw, "нужен хотя бы один доверенный инициатор")
	p.Initiators = accounts
	return err
}

// ownerOf reads the account of GitHub of the owner of the project: one filled name.
func ownerOf(raw json.RawMessage, p *Policy) error {
	if err := value("owner", raw, &p.Owner); err != nil {
		return err
	}
	if p.Owner = strings.TrimSpace(p.Owner); p.Owner == "" {
		return invalid("ключ owner: укажите учётную запись GitHub владельца ТП")
	}
	return nil
}

// adminsOf reads the administrators of the project beside its owner. At least one, every
// account once; the names of GitHub ignore the case.
func adminsOf(raw json.RawMessage, p *Policy) error {
	accounts, err := accountsOf("admins", raw, "нужен хотя бы один администратор ТП")
	p.Admins = accounts
	return err
}

// accountsOf reads the list of accounts of GitHub under the key: at least one, none names the
// cause of an empty list, every account a filled name once.
func accountsOf(key string, raw json.RawMessage, none string) ([]string, error) {
	items := []json.RawMessage{}
	if err := value(key, raw, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, invalid("ключ %s: %s", key, none)
	}
	var accounts []string
	for i, item := range items {
		var login string
		if err := value(fmt.Sprintf("%s[%d]", key, i), item, &login); err != nil {
			return nil, err
		}
		login = strings.TrimSpace(login)
		if login == "" {
			return nil, invalid("ключ %s[%d]: укажите учётную запись GitHub", key, i)
		}
		if slices.ContainsFunc(accounts, func(named string) bool { return strings.EqualFold(named, login) }) {
			return nil, invalid("ключ %s: учётная запись %q повторяется", key, login)
		}
		accounts = append(accounts, login)
	}
	return accounts, nil
}

// specKeys are the keys of the accepted revision of the spec in the policy.
var specKeys = []string{"accepted", "path", "ref", "repo"}

// specOf reads the accepted revision of the spec: an object with the four parameters of
// check-spec, everyone a filled string. The local clone is an absolute path, since the commands
// read it from any working directory.
func specOf(raw json.RawMessage, p *Policy) error {
	link := map[string]json.RawMessage{}
	if err := value("spec", raw, &link); err != nil {
		return err
	}
	for _, name := range sortedKeys(link) {
		if !slices.Contains(specKeys, name) {
			return invalid("неизвестный ключ %q", "spec."+name)
		}
	}
	var one Spec
	for _, part := range []struct {
		key  string
		hint string
		to   *string
	}{
		{"repo", "абсолютный путь к локальному репозиторию ТП", &one.Repo},
		{"path", "путь к ТЗ от корня репозитория", &one.Path},
		{"ref", "проверяемую ссылку Git", &one.Ref},
		{"accepted", "полный SHA принятого коммита", &one.Accepted},
	} {
		raw, ok := link[part.key]
		if !ok {
			return invalid("ключ spec.%s: обязательный ключ отсутствует", part.key)
		}
		if err := value("spec."+part.key, raw, part.to); err != nil {
			return err
		}
		if *part.to = strings.TrimSpace(*part.to); *part.to == "" {
			return invalid("ключ spec.%s: укажите %s", part.key, part.hint)
		}
	}
	if !filepath.IsAbs(one.Repo) {
		return invalid("ключ spec.repo: укажите абсолютный путь к локальному репозиторию ТП, получен %q", one.Repo)
	}
	one.Repo = filepath.Clean(one.Repo)
	p.Spec = &one
	return nil
}

// required reads the key that the policy cannot do without into into.
func required(file map[string]json.RawMessage, key string, into any) error {
	raw, ok := file[key]
	if !ok {
		return invalid("ключ %s: обязательный ключ отсутствует", key)
	}
	return value(key, raw, into)
}

// value reads the key into into and refuses a value of another type or a missing one. The
// keys of an object and the items of an array are read by the caller.
func value(key string, raw json.RawMessage, into any) error {
	raw = json.RawMessage(bytes.TrimSpace(raw))
	if len(raw) > 0 && raw[0] != 'n' && json.Unmarshal(raw, into) == nil {
		return nil
	}
	return invalid("ключ %s: ожидается %s, а в файле %s", key, expected(into), typeName(raw))
}

// expected names the type the key is read into for the diagnostics.
func expected(into any) string {
	switch into.(type) {
	case *bool:
		return "логическое значение"
	case *string:
		return "строка"
	case *map[string]json.RawMessage:
		return "объект"
	case *[]json.RawMessage:
		return "массив"
	}
	return "значение"
}

// typeName names the type of the value of the file for the diagnostics.
func typeName(raw json.RawMessage) string {
	switch {
	case len(raw) == 0 || raw[0] == 'n':
		return "null"
	case raw[0] == '{':
		return "объект"
	case raw[0] == '[':
		return "массив"
	case raw[0] == '"':
		return "строка"
	case raw[0] == 't' || raw[0] == 'f':
		return "логическое значение"
	}
	return "число"
}

// sortedKeys returns the keys of the object in order, so that the diagnostics of one file do
// not depend on the order of a map.
func sortedKeys(object map[string]json.RawMessage) []string {
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// invalid is the cause why a file of the settings cannot be used as it is written. The cause
// comes back without the file: the reader of the file names it, with ErrInvalid or
// ErrDefaultsInvalid.
func invalid(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
