package policy

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

// manual is a policy with the manual defaults: only the settings the policy cannot do without.
const manual = `{
	"repo": "example/tp",
	"branches": {"working": "origin/develop", "release": "main"},
	"checks": [{"source": "github-actions", "name": "check"}],
	"paths": ["cmd/kilo-man/"],
	"reviewer": "reviewer-bot"
}`

// guard replaces the closing bracket of the list of checks of the manual policy with a check
// of an application bound to its application, next to the job of Actions.
const guard = `, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`

// edit replaces old in the manual policy, so that every case differs from it in one place.
func edit(old, new string) string {
	return strings.Replace(manual, old, new, 1)
}

// withKey adds the key app_checks with the value to the policy, next to the key repo.
func withKey(content, value string) string {
	return strings.Replace(content, `"repo"`, `"app_checks": `+value+`, "repo"`, 1)
}

func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadReturnsTheManualDefaultsForTheFlagsThatAreAbsent(t *testing.T) {
	loaded, err := Load(write(t, "policy.json", manual))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.Automation || loaded.AppChecks || loaded.Repo != "example/tp" || loaded.Working != "origin/develop" ||
		loaded.Release != "main" || loaded.Reviewer != "reviewer-bot" ||
		len(loaded.Checks) != 1 || loaded.Checks[0] != (Check{Source: github.SourceActions, Name: "check"}) ||
		len(loaded.Paths) != 1 || loaded.Paths[0] != "cmd/kilo-man" || len(loaded.Gates) != 0 {
		t.Errorf("Load() = %+v; want ручные значения с настройками ТП", loaded)
	}
	if len(loaded.Human) != len(HumanFlags) {
		t.Errorf("Human = %v; want флаги %v", loaded.Human, HumanFlags)
	}
	for _, flag := range HumanFlags {
		if !loaded.Human[flag] {
			t.Errorf("human.%s = false; want true: без ключа флаг включён", flag)
		}
	}
	if got := loaded.CheckNames(); len(got) != 1 || got[0] != "check" {
		t.Errorf("CheckNames() = %q; want [check]", got)
	}

	// Названные явно умолчания читаются так же, пути без завершающей косой черты — тот же путь.
	explicit := edit(`"repo": "example/tp"`,
		`"automation": false, "app_checks": false, "human": {"pr": true}, "repo": "example/tp"`)
	loaded, err = Load(write(t, "explicit.json", explicit))
	if err != nil || loaded.Automation || loaded.AppChecks || !sameHuman(loaded.Human) {
		t.Errorf("Load() явных умолчаний = %+v, %v; want те же флаги", loaded, err)
	}
}

func sameHuman(human map[string]bool) bool {
	for _, flag := range HumanFlags {
		if !human[flag] {
			return false
		}
	}
	return true
}

func TestLoadRefusesWhatCannotBeUsed(t *testing.T) {
	for _, tc := range []struct {
		name, content, want string
	}{
		{"unknown key", edit(`"repo"`, `"label": "status:ready", "repo"`), `неизвестный ключ "label"`},
		{"unknown human flag", edit(`"repo"`, `"human": {"pr": true, "merge": true}, "repo"`),
			`неизвестный ключ "human.merge"`},
		{"unknown branch", edit(`"release": "main"`, `"release": "main", "hotfix": "x"`),
			`неизвестный ключ "branches.hotfix"`},
		{"unknown key of a check", edit(`"name": "check"}`, `"name": "check", "tool": "x"}`),
			`неизвестный ключ "checks[0].tool"`},
		{"application of the wrong type", edit(`"source": "github-actions", "name": "check"}`, `"source": "github-app", "name": "check", "app": 7}`),
			"ключ checks[0].app: ожидается строка, а в файле число"},
		{"application missing its value", edit(`"source": "github-actions", "name": "check"}`, `"source": "github-app", "name": "check", "app": null}`),
			"ключ checks[0].app: ожидается строка, а в файле null"},
		{"automation of the wrong type", edit(`"repo"`, `"automation": "no", "repo"`),
			"ключ automation: ожидается логическое значение, а в файле строка"},
		{"automation missing its value", edit(`"repo"`, `"automation": null, "repo"`),
			"ключ automation: ожидается логическое значение, а в файле null"},
		{"app_checks of the wrong type", edit(`"repo"`, `"app_checks": "yes", "repo"`),
			"ключ app_checks: ожидается логическое значение, а в файле строка"},
		{"app_checks a number", edit(`"repo"`, `"app_checks": 1, "repo"`),
			"ключ app_checks: ожидается логическое значение, а в файле число"},
		{"app_checks missing its value", edit(`"repo"`, `"app_checks": null, "repo"`),
			"ключ app_checks: ожидается логическое значение, а в файле null"},
		{"human of the wrong type", edit(`"repo"`, `"human": true, "repo"`),
			"ключ human: ожидается объект, а в файле логическое значение"},
		{"human flag of the wrong type", edit(`"repo"`, `"human": {"pr": "true"}, "repo"`),
			"ключ human.pr: ожидается логическое значение, а в файле строка"},
		{"repo of the wrong type", edit(`"repo": "example/tp"`, `"repo": ["example/tp"]`),
			"ключ repo: ожидается строка, а в файле массив"},
		{"repo without an owner", edit(`"repo": "example/tp"`, `"repo": "tp"`), "ключ repo: укажите репозиторий в виде owner/name"},
		{"working branch of the wrong type", edit(`"working": "origin/develop"`, `"working": 3`),
			"ключ branches.working: ожидается строка, а в файле число"},
		{"checks of the wrong type", edit(`"checks": [{"source": "github-actions", "name": "check"}]`, `"checks": "check"`),
			"ключ checks: ожидается массив, а в файле строка"},
		{"check of the wrong type", edit(`{"source": "github-actions", "name": "check"}`, `"check"`),
			"ключ checks[0]: ожидается объект, а в файле строка"},
		{"path of the wrong type", edit(`"paths": ["cmd/kilo-man/"]`, `"paths": [7]`),
			"ключ paths[0]: ожидается строка, а в файле число"},
		{"reviewer of the wrong type", edit(`"reviewer": "reviewer-bot"`, `"reviewer": 7`),
			"ключ reviewer: ожидается строка, а в файле число"},
		{"repo missing", edit("\"repo\": \"example/tp\",\n\t", ""), "ключ repo: обязательный ключ отсутствует"},
		{"release branch missing", edit(`, "release": "main"`, ``), "ключ branches.release: обязательный ключ отсутствует"},
		{"the working branch is the release branch", edit(`"release": "main"`, `"release": "origin/develop"`),
			`ключ branches: рабочая и релизная ветки совпадают ("origin/develop" и "origin/develop"): ` +
				"мерж задачи в рабочей ветке стал бы мержем в релизную"},
		{"the working branch is the release branch by another name of its remote",
			edit(`"release": "main"`, `"release": "develop"`),
			`ключ branches: рабочая и релизная ветки совпадают ("origin/develop" и "develop"): ` +
				"мерж задачи в рабочей ветке стал бы мержем в релизную"},
		{"checks missing", edit("\"checks\": [{\"source\": \"github-actions\", \"name\": \"check\"}],\n\t", ""),
			"ключ checks: обязательный ключ отсутствует"},
		{"no check", edit(`"checks": [{"source": "github-actions", "name": "check"}]`, `"checks": []`),
			"ключ checks: нужна хотя бы одна обязательная проверка"},
		{"no path", edit(`"paths": ["cmd/kilo-man/"]`, `"paths": []`), "ключ paths: нужен хотя бы один разрешённый путь"},
		{"blank reviewer", edit(`"reviewer": "reviewer-bot"`, `"reviewer": " "`), "ключ reviewer: укажите учётную запись GitHub"},
		{"source nobody observes", edit(`"source": "github-actions"`, `"source": "gitguardian"`),
			`ключ checks[0].source: источник "gitguardian" не наблюдается, ожидается github-actions или github-app`},
		{"blank name of a check", edit(`"name": "check"`, `"name": " "`), `ключ checks[0].name: укажите имя проверки`},
		{"name of a check missing", edit(`, "name": "check"}`, `}`),
			"ключ checks[0].name: обязательный ключ отсутствует"},
		{"check of an application without an application", edit(`"source": "github-actions"`, `"source": "github-app"`),
			"ключ checks[0].app: у проверки источника github-app не названо приложение; укажите slug приложения GitHub"},
		{"check of an application with a blank application", edit(`"source": "github-actions", "name": "check"}`, `"source": "github-app", "name": "check", "app": " "}`),
			"ключ checks[0].app: у проверки источника github-app не названо приложение; укажите slug приложения GitHub"},
		{"application next to a job of Actions", edit(`"name": "check"}`, `"name": "check", "app": "gitguardian"}`),
			"ключ checks[0].app: приложение называется только для источника github-app, а у проверки источник github-actions"},
		{"check of an application bound to Actions", edit(`"source": "github-actions", "name": "check"}`, `"source": "github-app", "name": "check", "app": "github-actions"}`),
			`ключ checks[0].app: приложение "github-actions" создаёт задания GitHub Actions; для них источник github-actions`},
		{"check twice", edit(`"name": "check"}]`, `"name": "check"}, {"source": "github-actions", "name": "check"}]`),
			`ключ checks: проверка "check" повторяется`},
		{"absolute path", edit(`"paths": ["cmd/kilo-man/"]`, `"paths": ["/etc"]`),
			`ключ paths[0]: путь должен быть относительным путём в проекте, а в файле путь "/etc"`},
		{"path above the project", edit(`"paths": ["cmd/kilo-man/"]`, `"paths": ["../other"]`),
			`путь должен быть относительным путём в проекте, а в файле путь "../other"`},
		{"path twice", edit(`"paths": ["cmd/kilo-man/"]`, `"paths": ["cmd/", "cmd"]`), `ключ paths: путь "cmd" повторяется`},
		{"automation not implemented", edit(`"repo"`, `"automation": true, "repo"`),
			"ключ automation: фоновая выдача включается ключом agent.automation политики ТП; здесь оставьте false"},
		{"decision of the coordinator not implemented", edit(`"repo"`, `"human": {"spec": false}, "repo"`),
			"ключ human.spec: собственное решение КМ по флагу spec не реализовано; оставьте true"},
		{"gates of the wrong type", edit(`"repo"`, `"gates": "docs/design/", "repo"`),
			"ключ gates: ожидается массив, а в файле строка"},
		{"gate of the wrong type", edit(`"repo"`, `"gates": [7], "repo"`),
			"ключ gates[0]: ожидается строка, а в файле число"},
		{"absolute gate", edit(`"repo"`, `"gates": ["/etc"], "repo"`),
			`ключ gates[0]: путь должен быть относительным путём в проекте, а в файле путь "/etc"`},
		{"gate above the gates", edit(`"repo"`, `"gates": ["../other"], "repo"`),
			`ключ gates[0]: путь должен быть относительным путём в проекте, а в файле путь "../other"`},
		{"gate outside the gates", edit(`"repo"`, `"gates": ["cmd/kilo-man/"], "repo"`),
			`ключ gates[0]: путь "cmd/kilo-man" лежит вне гейтов (Makefile, .github/, AGENTS.md, .kilo/, docs/spec.md, docs/changes/, docs/design/`},
		{"gate twice", edit(`"repo"`, `"gates": ["docs/design", "docs/design/"], "repo"`),
			`ключ gates: путь "docs/design" повторяется`},
		{"initiators of the wrong type", edit(`"repo"`, `"initiators": "MinistrBob", "repo"`),
			"ключ initiators: ожидается массив, а в файле строка"},
		{"initiator of the wrong type", edit(`"repo"`, `"initiators": [7], "repo"`),
			"ключ initiators[0]: ожидается строка, а в файле число"},
		{"no initiator", edit(`"repo"`, `"initiators": [], "repo"`),
			"ключ initiators: нужен хотя бы один доверенный инициатор"},
		{"blank initiator", edit(`"repo"`, `"initiators": [" "], "repo"`),
			"ключ initiators[0]: укажите учётную запись GitHub"},
		{"initiator twice", edit(`"repo"`, `"initiators": ["MinistrBob", "ministrbob"], "repo"`),
			`ключ initiators: учётная запись "ministrbob" повторяется`},
		{"owner of the wrong type", edit(`"repo"`, `"owner": ["MinistrBob"], "repo"`),
			"ключ owner: ожидается строка, а в файле массив"},
		{"blank owner", edit(`"repo"`, `"owner": " ", "repo"`),
			"ключ owner: укажите учётную запись GitHub владельца ТП"},
		{"admins of the wrong type", edit(`"repo"`, `"admins": "ops-admin", "repo"`),
			"ключ admins: ожидается массив, а в файле строка"},
		{"administrator of the wrong type", edit(`"repo"`, `"admins": [7], "repo"`),
			"ключ admins[0]: ожидается строка, а в файле число"},
		{"no administrator", edit(`"repo"`, `"admins": [], "repo"`), "ключ admins: нужен хотя бы один администратор ТП"},
		{"blank administrator", edit(`"repo"`, `"admins": [" "], "repo"`),
			"ключ admins[0]: укажите учётную запись GitHub"},
		{"administrator twice", edit(`"repo"`, `"admins": ["ops-admin", "OPS-Admin"], "repo"`),
			`ключ admins: учётная запись "OPS-Admin" повторяется`},
		{"spec of the wrong type", edit(`"repo"`, `"spec": "docs/spec.md", "repo"`),
			"ключ spec: ожидается объект, а в файле строка"},
		{"unknown key of the spec", edit(`"repo"`, `"spec": {"tool": "x"}, "repo"`),
			`неизвестный ключ "spec.tool"`},
		{"path of the spec missing", edit(`"repo"`, `"spec": {"repo": "/srv/tp"}, "repo"`),
			"ключ spec.path: обязательный ключ отсутствует"},
		{"accepted commit of the wrong type",
			edit(`"repo"`, `"spec": {"repo": "/srv/tp", "path": "docs/spec.md", "ref": "origin/develop", "accepted": 7}, "repo"`),
			"ключ spec.accepted: ожидается строка, а в файле число"},
		{"blank ref of the spec",
			edit(`"repo"`, `"spec": {"repo": "/srv/tp", "path": "docs/spec.md", "ref": " ", "accepted": "0c3f7b8"}, "repo"`),
			"ключ spec.ref: укажите проверяемую ссылку Git"},
		{"relative clone of the spec",
			edit(`"repo"`, `"spec": {"repo": "tp", "path": "docs/spec.md", "ref": "origin/develop", "accepted": "0c3f7b8"}, "repo"`),
			`ключ spec.repo: укажите абсолютный путь к локальному репозиторию ТП, получен "tp"`},
		{"not an object", `[]`, "ожидается объект с ключами настроек"},
		{"no content", `null`, "ожидается объект с ключами настроек"},
		{"broken JSON", `{"repo": `, "не удалось разобрать JSON"},
		{"empty file", ``, "не удалось разобрать JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := write(t, "policy.json", tc.content)
			loaded, err := Load(path)
			if !errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() {
				t.Errorf("Load() = %+v, %v; want пустая политика и %v", loaded, err, ErrInvalid)
			}
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load() error = %v; want путь %s и причину %q", err, path, tc.want)
			}
		})
	}
}

func TestLoadKeepsTheSourceOfEveryCheck(t *testing.T) {
	// A check of an application is loaded with its source and the application it is bound to,
	// next to a job of Actions; the names stay the same list for the command line, the source
	// and the application are kept for the adapter.
	// The observation of the checks of the applications is turned on by the key app_checks.
	content := withKey(edit(`"name": "check"}]`, `"name": "check"}`+guard), "true")
	loaded, err := Load(write(t, "policy.json", content))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []github.Required{{Source: github.SourceActions, Name: "check"},
		{Source: github.SourceApp, App: "gitguardian", Name: "GitGuardian"}}
	if !reflect.DeepEqual(loaded.Checks, want) {
		t.Errorf("Load().Checks = %+v; want %+v", loaded.Checks, want)
	}
	if got := loaded.CheckNames(); !reflect.DeepEqual(got, []string{"check", "GitGuardian"}) {
		t.Errorf("CheckNames() = %q; want [check GitGuardian]", got)
	}
	// The application is read around its spaces and changes the version of the policy: a decision
	// taken under the policy names the application the check is bound to.
	padded, err := Load(write(t, "padded.json", strings.Replace(content, `"app": "gitguardian"`, `"app": " gitguardian "`, 1)))
	if err != nil || !reflect.DeepEqual(padded.Checks, want) {
		t.Errorf("Load() приложения с пробелами = %+v, %v; want %+v", padded.Checks, err, want)
	}
	other, err := Load(write(t, "other.json", strings.Replace(content, `"app": "gitguardian"`, `"app": "codecov"`, 1)))
	if err != nil || other.Version == loaded.Version {
		t.Errorf("Load() с другим приложением: версия %q, %v; want отличная от %q", other.Version, err, loaded.Version)
	}
}

// TestLoadTurnsTheChecksOfApplicationsOnByTheKey covers the key app_checks. Without it the
// checks of the applications are not observed, so a policy that lists one is refused with the
// key and the cause instead of skipping the check in silence; with it on the check is loaded
// with its application and the jobs of Actions stay as they were. A policy without a check of
// an application is read the same way with the key on and without it.
func TestLoadTurnsTheChecksOfApplicationsOnByTheKey(t *testing.T) {
	actions := []github.Required{{Source: github.SourceActions, Name: "check"}}
	withGuard := []github.Required{{Source: github.SourceActions, Name: "check"},
		{Source: github.SourceApp, App: "gitguardian", Name: "GitGuardian"}}
	const off = `ключ app_checks: учёт проверок приложений выключен, а в списке есть проверка "GitGuardian"`
	for _, tc := range []struct {
		name, content, refused string
		wantOn                 bool
		want                   []github.Required
	}{
		{"key missing, jobs of Actions alone", manual, "", false, actions},
		{"key off, jobs of Actions alone", withKey(manual, "false"), "", false, actions},
		{"key on, jobs of Actions alone", withKey(manual, "true"), "", true, actions},
		{"key on, check of an application", withKey(edit(`"name": "check"}]`, `"name": "check"}`+guard), "true"),
			"", true, withGuard},
		{"key missing, check of an application", edit(`"name": "check"}]`, `"name": "check"}`+guard), off, false, nil},
		{"key off, check of an application", withKey(edit(`"name": "check"}]`, `"name": "check"}`+guard), "false"),
			off, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := write(t, "policy.json", tc.content)
			loaded, err := Load(path)
			if tc.refused == "" {
				if err != nil || loaded.AppChecks != tc.wantOn || !reflect.DeepEqual(loaded.Checks, tc.want) {
					t.Errorf("Load() = %+v, %v; want app_checks = %t и проверки %+v", loaded, err, tc.wantOn, tc.want)
				}
				return
			}
			if !errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), tc.refused) {
				t.Errorf("Load() = %+v, %v; want пустая политика, %v, путь %s и причину %q", loaded, err, ErrInvalid, path, tc.refused)
			}
		})
	}
}

func TestLoadReportsAnUnavailablePolicy(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{filepath.Join(dir, "absent.json"), dir} {
		loaded, err := Load(name)
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() {
			t.Errorf("Load(%s) = %+v, %v; want пустая политика и %v", name, loaded, err, ErrUnavailable)
		}
		if !strings.Contains(err.Error(), name) {
			t.Errorf("Load(%s) error = %v; want путь в причине", name, err)
		}
	}
}

func TestLoadNamesTheVersionByTheContent(t *testing.T) {
	first, err := Load(write(t, "first.json", manual))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	same, err := Load(write(t, "same.json", manual))
	if err != nil || same.Version != first.Version {
		t.Errorf("Load() того же содержания = %q, %v; want версия %q", same.Version, err, first.Version)
	}
	other, err := Load(write(t, "other.json", edit(`"name": "check"`, `"name": "lint"`)))
	if err != nil || other.Version == first.Version {
		t.Errorf("Load() другого содержания = %q, %v; want версия, отличная от %q", other.Version, err, first.Version)
	}
	if len(first.Version) != 64 || strings.ToLower(first.Version) != first.Version {
		t.Errorf("Version = %q; want SHA-256 в виде 16-ричной строки", first.Version)
	}
}

// assigned is the manual policy with the trusted initiators and the accepted revision of the
// spec: the two keys the assignment of an issue needs.
const assigned = `{
	"repo": "example/tp",
	"branches": {"working": "origin/develop", "release": "main"},
	"checks": [{"source": "github-actions", "name": "check"}],
	"paths": ["cmd/kilo-man/"],
	"reviewer": "reviewer-bot",
	"initiators": ["MinistrBob", "architect-bot"],
	"spec": {"repo": "/srv/tp", "path": "docs/spec.md", "ref": "origin/develop", "accepted": "0c3f7b857e474df1000699605e74fb70d067cb9a"}
}`

// TestLoadReadsTheInitiatorsAndTheAcceptedSpec covers the two optional keys of the assignment:
// the trusted initiators with the case of GitHub ignored, and the accepted revision of the
// spec with the four parameters of check-spec. A policy without them loads as before — nobody
// initiates and no revision is accepted —, so the commands of M1 keep working.
func TestLoadReadsTheInitiatorsAndTheAcceptedSpec(t *testing.T) {
	loaded, err := Load(write(t, "assigned.json", assigned))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := Spec{Repo: "/srv/tp", Path: "docs/spec.md", Ref: "origin/develop",
		Accepted: "0c3f7b857e474df1000699605e74fb70d067cb9a"}
	if loaded.Spec == nil || *loaded.Spec != want {
		t.Errorf("Load().Spec = %+v; want %+v", loaded.Spec, want)
	}
	if len(loaded.Initiators) != 2 || loaded.Initiators[0] != "MinistrBob" || loaded.Initiators[1] != "architect-bot" {
		t.Errorf("Load().Initiators = %q; want [MinistrBob architect-bot]", loaded.Initiators)
	}
	// The names of GitHub ignore the case; an account that is not named initiates nothing.
	for login, want := range map[string]bool{"MinistrBob": true, "ministrbob": true, "ARCHITECT-bot": true, "stranger": false, "": false} {
		if got := loaded.Initiates(login); got != want {
			t.Errorf("Initiates(%q) = %t; want %t", login, got, want)
		}
	}
	// The values come without their spaces and the clone without its trailing slash.
	padded := strings.Replace(strings.Replace(assigned, `"MinistrBob"`, `" MinistrBob "`, 1),
		`"/srv/tp"`, `"/srv/tp/"`, 1)
	paddedLoad, err := Load(write(t, "padded.json", padded))
	if err != nil || paddedLoad.Spec == nil || *paddedLoad.Spec != want || paddedLoad.Initiators == nil ||
		!paddedLoad.Initiates("ministrbob") {
		t.Errorf("Load() значений с пробелами = %+v, %v; want та же редакция и инициаторы", paddedLoad, err)
	}

	plain, err := Load(write(t, "manual.json", manual))
	if err != nil || plain.Spec != nil || plain.Initiators != nil || plain.Initiates("MinistrBob") {
		t.Errorf("Load() без ключей = %+v, %v; want без инициаторов и принятой редакции", plain, err)
	}
}

// TestLoadReadsTheOwnerAndTheAdministrators covers the two optional keys of the decision: the
// owner of the project and its administrators, with the case of GitHub ignored — the accounts
// whose answer in the discussion decides a wait for the human. Each key stands alone. A policy
// without them loads as before — nobody decides —, so the commands of M1 keep working.
func TestLoadReadsTheOwnerAndTheAdministrators(t *testing.T) {
	both := edit(`"repo"`, `"owner": "MinistrBob", "admins": ["ops-admin"], "repo"`)
	loaded, err := Load(write(t, "decided.json", both))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.Owner != "MinistrBob" || len(loaded.Admins) != 1 || loaded.Admins[0] != "ops-admin" {
		t.Errorf("Load() = владелец %q, администраторы %q; want MinistrBob и [ops-admin]", loaded.Owner, loaded.Admins)
	}
	for login, want := range map[string]bool{"MinistrBob": true, "ministrbob": true, "OPS-admin": true,
		"stranger": false, "": false} {
		if got := loaded.Decides(login); got != want {
			t.Errorf("Decides(%q) = %t; want %t", login, got, want)
		}
	}
	// The values come without their spaces.
	padded, err := Load(write(t, "padded.json", edit(`"repo"`, `"owner": " MinistrBob ", "admins": [" ops-admin "], "repo"`)))
	if err != nil || padded.Owner != "MinistrBob" || len(padded.Admins) != 1 || padded.Admins[0] != "ops-admin" ||
		!padded.Decides("ministrbob") || !padded.Decides("ops-admin") {
		t.Errorf("Load() значений с пробелами = владелец %q, администраторы %q, %v; want без пробелов",
			padded.Owner, padded.Admins, err)
	}
	owner, err := Load(write(t, "owner.json", edit(`"repo"`, `"owner": "MinistrBob", "repo"`)))
	if err != nil || owner.Owner != "MinistrBob" || owner.Admins != nil || !owner.Decides("MinistrBob") ||
		owner.Decides("ops-admin") {
		t.Errorf("Load() только владельца = %+v, %v; want решает один владелец", owner, err)
	}
	admins, err := Load(write(t, "admins.json", edit(`"repo"`, `"admins": ["ops-admin"], "repo"`)))
	if err != nil || admins.Owner != "" || len(admins.Admins) != 1 || admins.Decides("MinistrBob") ||
		!admins.Decides("ops-admin") {
		t.Errorf("Load() только администраторов = %+v, %v; want решает один администратор", admins, err)
	}
	plain, err := Load(write(t, "manual.json", manual))
	if err != nil || plain.Owner != "" || plain.Admins != nil || plain.Decides("MinistrBob") {
		t.Errorf("Load() без ключей = владелец %q, администраторы %q, %v; want никто не решает",
			plain.Owner, plain.Admins, err)
	}
}

// TestLoadReadsTheExceptionFlagOff covers human.exception = false: it loads, the other flags
// stay on, and the policy that names the flag on — or omits it, as the manual policy and a value
// built without the flags do — waits for the human.
func TestLoadReadsTheExceptionFlagOff(t *testing.T) {
	off, err := Load(write(t, "exception-off.json", edit(`"repo"`, `"human": {"exception": false}, "repo"`)))
	if err != nil {
		t.Fatalf("Load() с human.exception = false error = %v; want политика читается", err)
	}
	if off.WaitsForTheHuman(FlagException) || len(off.Human) != len(HumanFlags) {
		t.Errorf("Load() с human.exception = false: флаги %v; want все флаги, кроме %s, включены", off.Human, FlagException)
	}
	for _, flag := range HumanFlags {
		if want := flag != FlagException; off.WaitsForTheHuman(flag) != want {
			t.Errorf("WaitsForTheHuman(%q) = %t; want %t", flag, off.WaitsForTheHuman(flag), want)
		}
	}
	on, err := Load(write(t, "exception-on.json", edit(`"repo"`, `"human": {"exception": true}, "repo"`)))
	if err != nil || !on.WaitsForTheHuman(FlagException) {
		t.Errorf("Load() с human.exception = true = %+v, %v; want ожидание человека", on.Human, err)
	}
	// Опущенное значение — то же, что true: без ключа решение остаётся за человеком, и значение
	// без флагов говорит о том же.
	omitted, err := Load(write(t, "omitted.json", manual))
	bare := Policy{}
	if err != nil || !omitted.WaitsForTheHuman(FlagException) || !bare.WaitsForTheHuman(FlagException) {
		t.Errorf("human.exception опущен: у файла %t, у значения без флагов %t, %v; want true и true: опущенное значение оставляет решение человеку",
			omitted.WaitsForTheHuman(FlagException), bare.WaitsForTheHuman(FlagException), err)
	}
}

// TestLoadReadsTheFlagsOfTheMergeAndTheGates covers human.pr and human.protected turned off and
// the changes of the gates the policy lists for the coordinator: the three flags the
// coordinator decides by load, the others stay on, and the policy that omits the flags — or a
// value built without them — waits for the human. The listed paths lose their trailing slash.
func TestLoadReadsTheFlagsOfTheMergeAndTheGates(t *testing.T) {
	off, err := Load(write(t, "merge-off.json", edit(`"repo"`,
		`"gates": ["docs/design/", ".github/workflows/ci.yml", "Makefile"], "human": {"pr": false, "protected": false}, "repo"`)))
	if err != nil {
		t.Fatalf("Load() с human.pr = false и human.protected = false error = %v; want политика читается", err)
	}
	if off.WaitsForTheHuman(FlagPR) || off.WaitsForTheHuman(FlagProtected) || len(off.Human) != len(HumanFlags) {
		t.Errorf("Load() с выключенными pr и protected: флаги %v; want все флаги, кроме %s и %s, включены",
			off.Human, FlagPR, FlagProtected)
	}
	for _, flag := range HumanFlags {
		if want := flag != FlagPR && flag != FlagProtected; off.WaitsForTheHuman(flag) != want {
			t.Errorf("WaitsForTheHuman(%q) = %t; want %t", flag, off.WaitsForTheHuman(flag), want)
		}
	}
	if want := []string{"docs/design", ".github/workflows/ci.yml", "Makefile"}; !reflect.DeepEqual(off.Gates, want) {
		t.Errorf("Gates = %q; want %q", off.Gates, want)
	}
	if on, err := Load(write(t, "merge-on.json", edit(`"repo"`, `"human": {"pr": true, "protected": true}, "repo"`))); err != nil ||
		!on.WaitsForTheHuman(FlagPR) || !on.WaitsForTheHuman(FlagProtected) || len(on.Gates) != 0 {
		t.Errorf("Load() с human.pr = true и human.protected = true = %+v, %v; want ожидание человека и никаких путей гейтов",
			on, err)
	}
	// Опущенное значение — то же, что true: мерж и изменение гейтов ждут владельца.
	omitted, err := Load(write(t, "omitted-merge.json", manual))
	bare := Policy{}
	for _, flag := range []string{FlagPR, FlagProtected} {
		if err != nil || !omitted.WaitsForTheHuman(flag) || !bare.WaitsForTheHuman(flag) {
			t.Errorf("human.%s опущен: у файла %t, у значения без флагов %t, %v; want true и true: опущенное значение ждёт владельца",
				flag, omitted.WaitsForTheHuman(flag), bare.WaitsForTheHuman(flag), err)
		}
	}
	// Каталог гейта называется и без концевой косой черты, файл гейта — сам.
	for gate, loads := range map[string]bool{"docs/design/": true, "docs/design": true, "docs/design/other": true,
		"docs/spec.md": true, "docs": false, "docs/changes/001-x.md": true, ".github/workflows/ci.yml": true,
		"kilo/": false, "AGENTS.md": true, "AGENTS": false} {
		_, err := Load(write(t, "gate.json", edit(`"repo"`, `"gates": ["`+gate+`"], "repo"`)))
		if loads != (err == nil) {
			t.Errorf("Load() с gates [%q] error = %v; want loads %t", gate, err, loads)
		}
	}
}

// TestLoadReadsTheFlagOfTheClosingOfTheIssue covers human.close_issue: the policy may turn it
// off — the coordinator then closes the issue of the task itself —, an omitted value and a
// value built without the flags wait for the human, and the other flags stand as they are.
func TestLoadReadsTheFlagOfTheClosingOfTheIssue(t *testing.T) {
	off, err := Load(write(t, "close-off.json", edit(`"repo"`, `"human": {"close_issue": false}, "repo"`)))
	if err != nil {
		t.Fatalf("Load() с human.close_issue = false error = %v; want политика читается", err)
	}
	if off.WaitsForTheHuman(FlagCloseIssue) || len(off.Human) != len(HumanFlags) {
		t.Errorf("Load() с human.close_issue = false: флаги %v; want все флаги, кроме %s, включены",
			off.Human, FlagCloseIssue)
	}
	for _, flag := range HumanFlags {
		if want := flag != FlagCloseIssue; off.WaitsForTheHuman(flag) != want {
			t.Errorf("WaitsForTheHuman(%q) = %t; want %t", flag, off.WaitsForTheHuman(flag), want)
		}
	}
	// Флаги независимы: закрытие КМ не отменяет ожидания одобрения мержа.
	merged, err := Load(write(t, "close-off-pr-on.json", edit(`"repo"`,
		`"human": {"close_issue": false, "exception": false}, "repo"`)))
	if err != nil || merged.WaitsForTheHuman(FlagCloseIssue) || merged.WaitsForTheHuman(FlagException) ||
		!merged.WaitsForTheHuman(FlagPR) || !merged.WaitsForTheHuman(FlagProtected) {
		t.Errorf("Load() с close_issue = false и exception = false = %+v, %v; want закрытие issue КМ, решение КМ по "+
			"исключению, мерж и гейты — у владельца", merged.Human, err)
	}
	on, err := Load(write(t, "close-on.json", edit(`"repo"`, `"human": {"close_issue": true}, "repo"`)))
	if err != nil || !on.WaitsForTheHuman(FlagCloseIssue) {
		t.Errorf("Load() с human.close_issue = true = %+v, %v; want ожидание человека", on.Human, err)
	}
	// Опущенное значение — то же, что true: issue закрывает человек.
	omitted, err := Load(write(t, "omitted-close.json", manual))
	bare := Policy{}
	if err != nil || !omitted.WaitsForTheHuman(FlagCloseIssue) || !bare.WaitsForTheHuman(FlagCloseIssue) {
		t.Errorf("human.close_issue опущен: у файла %t, у значения без флагов %t, %v; want true и true: опущенное значение ждёт человека",
			omitted.WaitsForTheHuman(FlagCloseIssue), bare.WaitsForTheHuman(FlagCloseIssue), err)
	}
	if _, err := Load(write(t, "close-wrong.json", edit(`"repo"`, `"human": {"close_issue": "no"}, "repo"`))); err == nil {
		t.Errorf("Load() с human.close_issue = \"no\" error = nil; want отказ: значение не логическое")
	}
}

// TestLoadRegisteredChecksTheRegisteredRepository covers the policy of a registered project:
// the name of the registration may differ from the policy in the case only, and a policy of
// another project or without a file is the error of its cause.
func TestLoadRegisteredChecksTheRegisteredRepository(t *testing.T) {
	path := write(t, "policy.json", manual)
	loaded, err := LoadRegistered(path, "Example/TP")
	if err != nil || loaded.Repo != "example/tp" || loaded.Path != path {
		t.Errorf("LoadRegistered() того же ТП = %+v, %v; want политика ТП", loaded, err)
	}
	if _, err := LoadRegistered(path, "example/other"); err == nil ||
		!strings.Contains(err.Error(), "а в базе зарегистрирован example/other") {
		t.Errorf("LoadRegistered() другого ТП error = %v; want политика относится к другому ТП", err)
	}
	absent := filepath.Join(t.TempDir(), "absent.json")
	if _, err := LoadRegistered(absent, "example/tp"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("LoadRegistered() без файла error = %v; want %v", err, ErrUnavailable)
	}
}

func TestSameSetIgnoresOrderSpacesAndRepetitions(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []string
		same bool
	}{
		{"both empty", nil, []string{}, true},
		{"same order", []string{"check", "lint"}, []string{"check", "lint"}, true},
		{"other order", []string{"check", "lint"}, []string{"lint", "check"}, true},
		{"spaces, slash and repetition", []string{"cmd/kilo-man/", "cmd/"}, []string{" cmd ", "cmd/kilo-man", "cmd"}, true},
		{"extra value", []string{"check"}, []string{"check", "lint"}, false},
		{"other value", []string{"check"}, []string{"lint"}, false},
		{"one empty", []string{"check"}, nil, false},
	} {
		if got := SameSet(tc.a, tc.b); got != tc.same || SameSet(tc.b, tc.a) != tc.same {
			t.Errorf("SameSet(%q, %q) = %t; want %t", tc.a, tc.b, got, tc.same)
		}
	}
}
