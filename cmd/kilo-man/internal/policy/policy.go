// Package policy loads the settings of a target project that live outside the working copy
// of the roles, checks them and names their version.
package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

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

// decided are the flags whose decision by the coordinator is implemented: the policy may turn
// them off. By every other flag the file refuses the value off.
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

// keys are the keys of the file of the policy. initiators, spec, owner, admins and gates are
// optional: without them the commands of M1 work as before, the assignment of an issue refuses
// with the cause, no answer of the discussion decides a wait for the human, and the coordinator
// lets through no change of the gates.
var keys = []string{"admins", "agent", "automation", "app_checks", "gates", "human", "initiators", "owner", "repo",
	"branches", "checks", "paths", "reviewer", "spec"}

// Check is one required check of the target project with its source and, for a check of an
// application, the application it is bound to. It is what the adapter of GitHub matches,
// github.Required, so the checks of a registered project reach the adapter as the policy
// names them.
type Check = github.Required

// Policy is one version of the settings of a target project. Version is the SHA-256 of the
// bytes of the file: two files with the same settings have the same version, and a decision
// taken under the policy names it. Human holds every flag of HumanFlags. AppChecks tells
// whether the checks of the applications of the list are observed: off unless the key
// app_checks turns them on. Initiators are the accounts of GitHub whose issue the assignment
// takes, and Spec the accepted revision of the spec; both are nil unless their key is set.
// Owner is the account of GitHub of the owner of the project and Admins the accounts of its
// administrators: they are the ones whose answer decides a wait for the human; both are empty
// unless their key is set, and then nobody decides. Gates are the changes of the gates the
// coordinator lets through by itself while human.protected is off — it rejects every other
// change of the gates —; they are empty unless the key is set.
type Policy struct {
	Path       string          `json:"path"`
	Version    string          `json:"version"`
	Repo       string          `json:"repo"`
	Working    string          `json:"working_branch"`
	Release    string          `json:"release_branch"`
	Checks     []Check         `json:"checks"`
	Paths      []string        `json:"paths"`
	Gates      []string        `json:"gates,omitempty"`
	Reviewer   string          `json:"reviewer"`
	Automation bool            `json:"automation"`
	AppChecks  bool            `json:"app_checks"`
	Human      map[string]bool `json:"human"`
	Agent      map[string]bool `json:"agent"`
	Initiators []string        `json:"initiators,omitempty"`
	Spec       *Spec           `json:"spec,omitempty"`
	Owner      string          `json:"owner,omitempty"`
	Admins     []string        `json:"admins,omitempty"`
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

// Load reads the policy at path, checks it and returns it with its version. A file that
// cannot be read is ErrUnavailable; an unknown key, a value of the wrong type, a missing
// required setting, a check of an unknown source, a check of an application listed while the
// key app_checks is off and a function that is not implemented yet are ErrInvalid. Every
// error names the path and the cause.
func Load(path string) (Policy, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("политика %s: %w: %v", path, ErrUnavailable, err)
	}
	loaded, err := parse(path, content)
	if err != nil {
		return Policy{}, err
	}
	sum := sha256.Sum256(content)
	loaded.Version = hex.EncodeToString(sum[:])
	return loaded, nil
}

// LoadRegistered reads the policy of the registered project at path and checks that it still
// names the repository registered under the name owner/name: the registration and the policy
// belong together, and a file that was replaced by the policy of another project does not
// govern the actions of this one.
func LoadRegistered(path, name string) (Policy, error) {
	loaded, err := Load(path)
	if err != nil {
		return Policy{}, err
	}
	if !strings.EqualFold(loaded.Repo, name) {
		return Policy{}, fmt.Errorf("политика %s относится к ТП %s, а в базе зарегистрирован %s",
			loaded.Path, loaded.Repo, name)
	}
	return loaded, nil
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
// goes to the human and waits. A flag the policy does not name — the key human without it, or a
// value built without the flags — is on, as it is in a file that omits it: omitted means the
// human decides.
func (p Policy) WaitsForTheHuman(flag string) bool {
	if on, named := p.Human[flag]; named {
		return on
	}
	return true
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

// parse checks the content of the policy at path and returns it without its version.
func parse(path string, content []byte) (Policy, error) {
	if text := bytes.TrimSpace(content); len(text) > 0 && text[0] != '{' {
		return Policy{}, invalid(path, "ожидается объект с ключами настроек, получено %s", typeName(text))
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(content, &file); err != nil {
		return Policy{}, invalid(path, "не удалось разобрать JSON: %v", err)
	}
	if file == nil {
		return Policy{}, invalid(path, "ожидается объект с ключами настроек, получено null")
	}
	for _, name := range sortedKeys(file) {
		if !slices.Contains(keys, name) {
			return Policy{}, invalid(path, "неизвестный ключ %q", name)
		}
	}
	p := Policy{Path: path}
	if raw, ok := file["automation"]; ok {
		if err := value(path, "automation", raw, &p.Automation); err != nil {
			return Policy{}, err
		}
		if p.Automation {
			return Policy{}, invalid(path, "ключ automation: фоновая выдача включается ключом agent.automation политики ТП; здесь оставьте false")
		}
	}
	// The key is off unless it is turned on. A check of an application that is listed while it
	// is off is refused by checksOf, with the list in hand.
	if raw, ok := file["app_checks"]; ok {
		if err := value(path, "app_checks", raw, &p.AppChecks); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["initiators"]; ok {
		if err := initiatorsOf(path, raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["owner"]; ok {
		if err := ownerOf(path, raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["admins"]; ok {
		if err := adminsOf(path, raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if raw, ok := file["spec"]; ok {
		if err := specOf(path, raw, &p); err != nil {
			return Policy{}, err
		}
	}
	p.Human = map[string]bool{}
	for _, flag := range HumanFlags {
		p.Human[flag] = true
	}
	if raw, ok := file["human"]; ok {
		if err := flagsOf(path, raw, p.Human); err != nil {
			return Policy{}, err
		}
	}
	p.Agent = map[string]bool{}
	if raw, ok := file["agent"]; ok {
		if err := agentOf(path, raw, p.Agent); err != nil {
			return Policy{}, err
		}
	}
	if err := required(path, file, "repo", &p.Repo); err != nil {
		return Policy{}, err
	}
	if owner, project, found := strings.Cut(p.Repo, "/"); !found || owner == "" || project == "" ||
		strings.Contains(project, "/") {
		return Policy{}, invalid(path, "ключ repo: укажите репозиторий в виде owner/name, получено %q", p.Repo)
	}
	if err := branchesOf(path, file, &p); err != nil {
		return Policy{}, err
	}
	if err := checksOf(path, file, &p); err != nil {
		return Policy{}, err
	}
	if err := pathsOf(path, file, &p); err != nil {
		return Policy{}, err
	}
	if raw, ok := file["gates"]; ok {
		if err := gatesOf(path, raw, &p); err != nil {
			return Policy{}, err
		}
	}
	if err := required(path, file, "reviewer", &p.Reviewer); err != nil {
		return Policy{}, err
	}
	if p.Reviewer = strings.TrimSpace(p.Reviewer); p.Reviewer == "" {
		return Policy{}, invalid(path, "ключ reviewer: укажите учётную запись GitHub роли reviewer")
	}
	return p, nil
}

// agentOf reads the object agent into agent: every key of AgentKeys is a boolean there. An
// unknown key of the object and a value of the wrong type are refused with the cause.
func agentOf(path string, raw json.RawMessage, agent map[string]bool) error {
	object := map[string]json.RawMessage{}
	if err := value(path, "agent", raw, &object); err != nil {
		return err
	}
	for _, name := range sortedKeys(object) {
		if !slices.Contains(AgentKeys, name) {
			return invalid(path, "неизвестный ключ %q", "agent."+name)
		}
		var on bool
		if err := value(path, "agent."+name, object[name], &on); err != nil {
			return err
		}
		agent[name] = on
	}
	return nil
}

// LeadsByItself reports whether the service leads the tasks of the project by itself
// (agent.automation). A policy that does not name the key does not: the commands of the command
// line work as before, and the service passes the project by.
func (p Policy) LeadsByItself() bool {
	return p.Agent[FlagAutomation]
}

// UpdatesTheBranch reports whether the coordinator updates the branch of the task by itself
// when the working branch moved after the PASS (agent.branch_autoupdate). A policy that does not
// name the key does not: the human is asked.
func (p Policy) UpdatesTheBranch() bool {
	return p.Agent[FlagBranchAutoupdate]
}

// flagsOf reads the object of the flags of the human into human, which already holds the
// defaults. A flag that is off turns the decision of the coordinator on; by exception, pr,
// protected and close_issue that decision is implemented, and by every other flag it is refused
// with the cause.
func flagsOf(path string, raw json.RawMessage, human map[string]bool) error {
	flags := map[string]json.RawMessage{}
	if err := value(path, "human", raw, &flags); err != nil {
		return err
	}
	for _, name := range sortedKeys(flags) {
		if !slices.Contains(HumanFlags, name) {
			return invalid(path, "неизвестный ключ %q", "human."+name)
		}
		var on bool
		if err := value(path, "human."+name, flags[name], &on); err != nil {
			return err
		}
		if !on && !slices.Contains(decided, name) {
			return invalid(path, "ключ human.%s: собственное решение КМ по флагу %s не реализовано; оставьте true",
				name, name)
		}
		human[name] = on
	}
	return nil
}

// branchesOf reads the working and the release branch of the target project.
func branchesOf(path string, file map[string]json.RawMessage, p *Policy) error {
	var raw json.RawMessage
	if err := required(path, file, "branches", &raw); err != nil {
		return err
	}
	branches := map[string]json.RawMessage{}
	if err := value(path, "branches", raw, &branches); err != nil {
		return err
	}
	for _, name := range sortedKeys(branches) {
		if name != "working" && name != "release" {
			return invalid(path, "неизвестный ключ %q", "branches."+name)
		}
	}
	for _, branch := range []struct {
		key    string
		branch *string
	}{{"working", &p.Working}, {"release", &p.Release}} {
		raw, ok := branches[branch.key]
		if !ok {
			return invalid(path, "ключ branches.%s: обязательный ключ отсутствует", branch.key)
		}
		if err := value(path, "branches."+branch.key, raw, branch.branch); err != nil {
			return err
		}
		if *branch.branch = strings.TrimSpace(*branch.branch); *branch.branch == "" {
			return invalid(path, "ключ branches.%s: укажите ветку ТП", branch.key)
		}
	}
	// The merge of a task goes into the working branch. With the release branch of the same name
	// every such merge would be a merge into the release branch, whatever else the policy says.
	if branchName(p.Working) == branchName(p.Release) {
		return invalid(path, "ключ branches: рабочая и релизная ветки совпадают (%q и %q): "+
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
// key app_checks is on.
func checksOf(path string, file map[string]json.RawMessage, p *Policy) error {
	items := []json.RawMessage{}
	if err := required(path, file, "checks", &items); err != nil {
		return err
	}
	if len(items) == 0 {
		return invalid(path, "ключ checks: нужна хотя бы одна обязательная проверка")
	}
	for i, item := range items {
		check := map[string]json.RawMessage{}
		if err := value(path, fmt.Sprintf("checks[%d]", i), item, &check); err != nil {
			return err
		}
		for _, name := range sortedKeys(check) {
			if name != "source" && name != "name" && name != "app" {
				return invalid(path, "неизвестный ключ %q", fmt.Sprintf("checks[%d].%s", i, name))
			}
		}
		var one Check
		for _, part := range []struct {
			key string
			to  *string
		}{{"source", &one.Source}, {"name", &one.Name}} {
			raw, ok := check[part.key]
			if !ok {
				return invalid(path, "ключ checks[%d].%s: обязательный ключ отсутствует", i, part.key)
			}
			if err := value(path, fmt.Sprintf("checks[%d].%s", i, part.key), raw, part.to); err != nil {
				return err
			}
		}
		if raw, ok := check["app"]; ok {
			if err := value(path, fmt.Sprintf("checks[%d].app", i), raw, &one.App); err != nil {
				return err
			}
		}
		if one.Source = strings.TrimSpace(one.Source); !slices.Contains(sources, one.Source) {
			return invalid(path, "ключ checks[%d].source: источник %q не наблюдается, ожидается %s",
				i, one.Source, strings.Join(sources, " или "))
		}
		if one.Name = strings.TrimSpace(one.Name); one.Name == "" {
			return invalid(path, "ключ checks[%d].name: укажите имя проверки", i)
		}
		if err := applicationOf(path, i, &one); err != nil {
			return err
		}
		if slices.Contains(p.CheckNames(), one.Name) {
			return invalid(path, "ключ checks: проверка %q повторяется", one.Name)
		}
		p.Checks = append(p.Checks, one)
	}
	// A check of an application that is listed while their observation is off would be skipped
	// in silence: the list is set up, but nobody looks at it. Such a policy is refused, so that
	// the mistake of the settings is seen before the first action.
	if i := slices.IndexFunc(p.Checks, func(check Check) bool { return check.Source == github.SourceApp }); i >= 0 && !p.AppChecks {
		return invalid(path, "ключ app_checks: учёт проверок приложений выключен, а в списке есть проверка %q источника %s (checks[%d]); "+
			"включите \"app_checks\": true или уберите проверку из checks", p.Checks[i].Name, github.SourceApp, i)
	}
	return nil
}

// applicationOf checks the application a check is bound to. A check of an application has to
// name one: the adapter tells its reports from the reports of other applications and of
// Actions by it. A job of Actions takes none, and the application github-actions would turn
// the check into a job of Actions by another source.
func applicationOf(path string, i int, check *Check) error {
	const key = "ключ checks[%d].app: "
	check.App = strings.TrimSpace(check.App)
	switch {
	case check.App != "" && check.Source != github.SourceApp:
		return invalid(path, key+"приложение называется только для источника %s, а у проверки источник %s",
			i, github.SourceApp, check.Source)
	case check.Source == github.SourceApp && check.App == "":
		return invalid(path, key+"у проверки источника %s не названо приложение; укажите slug приложения GitHub",
			i, github.SourceApp)
	case check.App == github.SourceActions:
		return invalid(path, key+"приложение %q создаёт задания GitHub Actions; для них источник %s",
			i, check.App, github.SourceActions)
	}
	return nil
}

// pathsOf reads the paths a pull request may change: relative paths of the project, at least
// one, every path once.
func pathsOf(path string, file map[string]json.RawMessage, p *Policy) error {
	items := []json.RawMessage{}
	if err := required(path, file, "paths", &items); err != nil {
		return err
	}
	if len(items) == 0 {
		return invalid(path, "ключ paths: нужен хотя бы один разрешённый путь")
	}
	for i, item := range items {
		allowed, err := pathOf(path, "paths", i, item)
		if err != nil {
			return err
		}
		if slices.Contains(p.Paths, allowed) {
			return invalid(path, "ключ paths: путь %q повторяется", allowed)
		}
		p.Paths = append(p.Paths, allowed)
	}
	return nil
}

// gatesOf reads the changes of the gates the coordinator lets through by itself with
// human.protected off: relative paths of the project inside the gates, every path once. A path
// outside the gates is no change of them: the key paths allows it.
func gatesOf(path string, raw json.RawMessage, p *Policy) error {
	items := []json.RawMessage{}
	if err := value(path, "gates", raw, &items); err != nil {
		return err
	}
	for i, item := range items {
		gate, err := pathOf(path, "gates", i, item)
		if err != nil {
			return err
		}
		if !inside(gate, Protected) {
			return invalid(path, "ключ gates[%d]: путь %q лежит вне гейтов (%s); изменения остальных путей разрешает ключ paths",
				i, gate, strings.Join(Protected, ", "))
		}
		if slices.Contains(p.Gates, gate) {
			return invalid(path, "ключ gates: путь %q повторяется", gate)
		}
		p.Gates = append(p.Gates, gate)
	}
	return nil
}

// pathOf reads one path of a list of the policy: a relative path of the project without the
// trailing slash.
func pathOf(path, key string, i int, item json.RawMessage) (string, error) {
	var read string
	if err := value(path, fmt.Sprintf("%s[%d]", key, i), item, &read); err != nil {
		return "", err
	}
	if read = strings.TrimSuffix(strings.TrimSpace(read), "/"); read == "" || strings.HasPrefix(read, "/") ||
		strings.Contains(read, "..") {
		return "", invalid(path, "ключ %s[%d]: путь должен быть относительным путём в проекте, а в файле путь %q", key, i, read)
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
func initiatorsOf(path string, raw json.RawMessage, p *Policy) error {
	accounts, err := accountsOf(path, "initiators", raw, "нужен хотя бы один доверенный инициатор")
	p.Initiators = accounts
	return err
}

// ownerOf reads the account of GitHub of the owner of the project: one filled name.
func ownerOf(path string, raw json.RawMessage, p *Policy) error {
	if err := value(path, "owner", raw, &p.Owner); err != nil {
		return err
	}
	if p.Owner = strings.TrimSpace(p.Owner); p.Owner == "" {
		return invalid(path, "ключ owner: укажите учётную запись GitHub владельца ТП")
	}
	return nil
}

// adminsOf reads the administrators of the project beside its owner. At least one, every
// account once; the names of GitHub ignore the case.
func adminsOf(path string, raw json.RawMessage, p *Policy) error {
	accounts, err := accountsOf(path, "admins", raw, "нужен хотя бы один администратор ТП")
	p.Admins = accounts
	return err
}

// accountsOf reads the list of accounts of GitHub under the key: at least one, none names the
// cause of an empty list, every account a filled name once.
func accountsOf(path, key string, raw json.RawMessage, none string) ([]string, error) {
	items := []json.RawMessage{}
	if err := value(path, key, raw, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, invalid(path, "ключ %s: %s", key, none)
	}
	var accounts []string
	for i, item := range items {
		var login string
		if err := value(path, fmt.Sprintf("%s[%d]", key, i), item, &login); err != nil {
			return nil, err
		}
		login = strings.TrimSpace(login)
		if login == "" {
			return nil, invalid(path, "ключ %s[%d]: укажите учётную запись GitHub", key, i)
		}
		if slices.ContainsFunc(accounts, func(named string) bool { return strings.EqualFold(named, login) }) {
			return nil, invalid(path, "ключ %s: учётная запись %q повторяется", key, login)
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
func specOf(path string, raw json.RawMessage, p *Policy) error {
	link := map[string]json.RawMessage{}
	if err := value(path, "spec", raw, &link); err != nil {
		return err
	}
	for _, name := range sortedKeys(link) {
		if !slices.Contains(specKeys, name) {
			return invalid(path, "неизвестный ключ %q", "spec."+name)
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
			return invalid(path, "ключ spec.%s: обязательный ключ отсутствует", part.key)
		}
		if err := value(path, "spec."+part.key, raw, part.to); err != nil {
			return err
		}
		if *part.to = strings.TrimSpace(*part.to); *part.to == "" {
			return invalid(path, "ключ spec.%s: укажите %s", part.key, part.hint)
		}
	}
	if !filepath.IsAbs(one.Repo) {
		return invalid(path, "ключ spec.repo: укажите абсолютный путь к локальному репозиторию ТП, получен %q", one.Repo)
	}
	one.Repo = filepath.Clean(one.Repo)
	p.Spec = &one
	return nil
}

// required reads the key that the policy cannot do without into into.
func required(path string, file map[string]json.RawMessage, key string, into any) error {
	raw, ok := file[key]
	if !ok {
		return invalid(path, "ключ %s: обязательный ключ отсутствует", key)
	}
	return value(path, key, raw, into)
}

// value reads the key into into and refuses a value of another type or a missing one. The
// keys of an object and the items of an array are read by the caller.
func value(path, key string, raw json.RawMessage, into any) error {
	raw = json.RawMessage(bytes.TrimSpace(raw))
	if len(raw) > 0 && raw[0] != 'n' && json.Unmarshal(raw, into) == nil {
		return nil
	}
	return invalid(path, "ключ %s: ожидается %s, а в файле %s", key, expected(into), typeName(raw))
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

// invalid returns ErrInvalid naming the path and the cause.
func invalid(path, format string, args ...any) error {
	return fmt.Errorf("политика %s: %w: %s", path, ErrInvalid, fmt.Sprintf(format, args...))
}
