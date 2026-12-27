package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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

// bare is the path of a database in a directory of its own: a policy read with it finds no
// file of the defaults next to the database, so the built-in values act.
func bare(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "km.db")
}

// load reads the policy at path with no file of the defaults, as the tests did before the file
// existed.
func load(t *testing.T, path string) (Policy, error) {
	t.Helper()
	return Load(bare(t), path)
}

// withDefaults writes the content as the file of the defaults of the installation next to a new
// database and returns the path of the database: Load reads the file with every policy then.
func withDefaults(t *testing.T, content string) string {
	t.Helper()
	db := bare(t)
	if err := os.WriteFile(DefaultsPath(db), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestLoadReturnsTheManualDefaultsForTheFlagsThatAreAbsent(t *testing.T) {
	loaded, err := load(t, write(t, "policy.json", manual))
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
	loaded, err = load(t, write(t, "explicit.json", explicit))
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
		{"unknown key", edit(`"repo"`, `"lable": "status:ready", "repo"`), `неизвестный ключ "lable"`},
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
			loaded, err := load(t, path)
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
	loaded, err := load(t, write(t, "policy.json", content))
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
	padded, err := load(t, write(t, "padded.json", strings.Replace(content, `"app": "gitguardian"`, `"app": " gitguardian "`, 1)))
	if err != nil || !reflect.DeepEqual(padded.Checks, want) {
		t.Errorf("Load() приложения с пробелами = %+v, %v; want %+v", padded.Checks, err, want)
	}
	other, err := load(t, write(t, "other.json", strings.Replace(content, `"app": "gitguardian"`, `"app": "codecov"`, 1)))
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
			loaded, err := load(t, path)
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
		loaded, err := load(t, name)
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() {
			t.Errorf("Load(%s) = %+v, %v; want пустая политика и %v", name, loaded, err, ErrUnavailable)
		}
		if !strings.Contains(err.Error(), name) {
			t.Errorf("Load(%s) error = %v; want путь в причине", name, err)
		}
	}
}

func TestLoadNamesTheVersionByTheContent(t *testing.T) {
	first, err := load(t, write(t, "first.json", manual))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	same, err := load(t, write(t, "same.json", manual))
	if err != nil || same.Version != first.Version {
		t.Errorf("Load() того же содержания = %q, %v; want версия %q", same.Version, err, first.Version)
	}
	other, err := load(t, write(t, "other.json", edit(`"name": "check"`, `"name": "lint"`)))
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
	loaded, err := load(t, write(t, "assigned.json", assigned))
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
	paddedLoad, err := load(t, write(t, "padded.json", padded))
	if err != nil || paddedLoad.Spec == nil || *paddedLoad.Spec != want || paddedLoad.Initiators == nil ||
		!paddedLoad.Initiates("ministrbob") {
		t.Errorf("Load() значений с пробелами = %+v, %v; want та же редакция и инициаторы", paddedLoad, err)
	}

	plain, err := load(t, write(t, "manual.json", manual))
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
	loaded, err := load(t, write(t, "decided.json", both))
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
	padded, err := load(t, write(t, "padded.json", edit(`"repo"`, `"owner": " MinistrBob ", "admins": [" ops-admin "], "repo"`)))
	if err != nil || padded.Owner != "MinistrBob" || len(padded.Admins) != 1 || padded.Admins[0] != "ops-admin" ||
		!padded.Decides("ministrbob") || !padded.Decides("ops-admin") {
		t.Errorf("Load() значений с пробелами = владелец %q, администраторы %q, %v; want без пробелов",
			padded.Owner, padded.Admins, err)
	}
	owner, err := load(t, write(t, "owner.json", edit(`"repo"`, `"owner": "MinistrBob", "repo"`)))
	if err != nil || owner.Owner != "MinistrBob" || owner.Admins != nil || !owner.Decides("MinistrBob") ||
		owner.Decides("ops-admin") {
		t.Errorf("Load() только владельца = %+v, %v; want решает один владелец", owner, err)
	}
	admins, err := load(t, write(t, "admins.json", edit(`"repo"`, `"admins": ["ops-admin"], "repo"`)))
	if err != nil || admins.Owner != "" || len(admins.Admins) != 1 || admins.Decides("MinistrBob") ||
		!admins.Decides("ops-admin") {
		t.Errorf("Load() только администраторов = %+v, %v; want решает один администратор", admins, err)
	}
	plain, err := load(t, write(t, "manual.json", manual))
	if err != nil || plain.Owner != "" || plain.Admins != nil || plain.Decides("MinistrBob") {
		t.Errorf("Load() без ключей = владелец %q, администраторы %q, %v; want никто не решает",
			plain.Owner, plain.Admins, err)
	}
}

// TestLoadReadsTheExceptionFlagOff covers human.exception = false: it loads, the other flags
// stay on, and the policy that names the flag on — or omits it, as the manual policy and a value
// built without the flags do — waits for the human.
func TestLoadReadsTheExceptionFlagOff(t *testing.T) {
	off, err := load(t, write(t, "exception-off.json", edit(`"repo"`, `"human": {"exception": false}, "repo"`)))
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
	on, err := load(t, write(t, "exception-on.json", edit(`"repo"`, `"human": {"exception": true}, "repo"`)))
	if err != nil || !on.WaitsForTheHuman(FlagException) {
		t.Errorf("Load() с human.exception = true = %+v, %v; want ожидание человека", on.Human, err)
	}
	// Опущенное значение — то же, что true: без ключа решение остаётся за человеком, и значение
	// без флагов говорит о том же.
	omitted, err := load(t, write(t, "omitted.json", manual))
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
	off, err := load(t, write(t, "merge-off.json", edit(`"repo"`,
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
	if on, err := load(t, write(t, "merge-on.json", edit(`"repo"`, `"human": {"pr": true, "protected": true}, "repo"`))); err != nil ||
		!on.WaitsForTheHuman(FlagPR) || !on.WaitsForTheHuman(FlagProtected) || len(on.Gates) != 0 {
		t.Errorf("Load() с human.pr = true и human.protected = true = %+v, %v; want ожидание человека и никаких путей гейтов",
			on, err)
	}
	// Опущенное значение — то же, что true: мерж и изменение гейтов ждут владельца.
	omitted, err := load(t, write(t, "omitted-merge.json", manual))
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
		_, err := load(t, write(t, "gate.json", edit(`"repo"`, `"gates": ["`+gate+`"], "repo"`)))
		if loads != (err == nil) {
			t.Errorf("Load() с gates [%q] error = %v; want loads %t", gate, err, loads)
		}
	}
}

// TestLoadReadsTheFlagOfTheClosingOfTheIssue covers human.close_issue: the policy may turn it
// off — the coordinator then closes the issue of the task itself —, an omitted value and a
// value built without the flags wait for the human, and the other flags stand as they are.
func TestLoadReadsTheFlagOfTheClosingOfTheIssue(t *testing.T) {
	off, err := load(t, write(t, "close-off.json", edit(`"repo"`, `"human": {"close_issue": false}, "repo"`)))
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
	merged, err := load(t, write(t, "close-off-pr-on.json", edit(`"repo"`,
		`"human": {"close_issue": false, "exception": false}, "repo"`)))
	if err != nil || merged.WaitsForTheHuman(FlagCloseIssue) || merged.WaitsForTheHuman(FlagException) ||
		!merged.WaitsForTheHuman(FlagPR) || !merged.WaitsForTheHuman(FlagProtected) {
		t.Errorf("Load() с close_issue = false и exception = false = %+v, %v; want закрытие issue КМ, решение КМ по "+
			"исключению, мерж и гейты — у владельца", merged.Human, err)
	}
	on, err := load(t, write(t, "close-on.json", edit(`"repo"`, `"human": {"close_issue": true}, "repo"`)))
	if err != nil || !on.WaitsForTheHuman(FlagCloseIssue) {
		t.Errorf("Load() с human.close_issue = true = %+v, %v; want ожидание человека", on.Human, err)
	}
	// Опущенное значение — то же, что true: issue закрывает человек.
	omitted, err := load(t, write(t, "omitted-close.json", manual))
	bare := Policy{}
	if err != nil || !omitted.WaitsForTheHuman(FlagCloseIssue) || !bare.WaitsForTheHuman(FlagCloseIssue) {
		t.Errorf("human.close_issue опущен: у файла %t, у значения без флагов %t, %v; want true и true: опущенное значение ждёт человека",
			omitted.WaitsForTheHuman(FlagCloseIssue), bare.WaitsForTheHuman(FlagCloseIssue), err)
	}
	if _, err := load(t, write(t, "close-wrong.json", edit(`"repo"`, `"human": {"close_issue": "no"}, "repo"`))); err == nil {
		t.Errorf("Load() с human.close_issue = \"no\" error = nil; want отказ: значение не логическое")
	}
}

// TestLoadRegisteredChecksTheRegisteredRepository covers the policy of a registered project:
// the name of the registration may differ from the policy in the case only, and a policy of
// another project or without a file is the error of its cause.
func TestLoadRegisteredChecksTheRegisteredRepository(t *testing.T) {
	path := write(t, "policy.json", manual)
	loaded, err := LoadRegistered(bare(t), path, "Example/TP")
	if err != nil || loaded.Repo != "example/tp" || loaded.Path != path {
		t.Errorf("LoadRegistered() того же ТП = %+v, %v; want политика ТП", loaded, err)
	}
	if _, err := LoadRegistered(bare(t), path, "example/other"); err == nil ||
		!strings.Contains(err.Error(), "а в базе зарегистрирован example/other") {
		t.Errorf("LoadRegistered() другого ТП error = %v; want политика относится к другому ТП", err)
	}
	absent := filepath.Join(t.TempDir(), "absent.json")
	if _, err := LoadRegistered(bare(t), absent, "example/tp"); !errors.Is(err, ErrUnavailable) {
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

// installationDefaults is the file of the defaults of the installation of change 003, section 2.
const installationDefaults = `{
	"human": {"pr": false},
	"agent": {"automation": true},
	"app_checks": false,
	"label": "status:ready",
	"merge_method": "squash",
	"interval": "30s",
	"model": "provider/model",
	"worktrees": "/work"
}`

// projectA is the policy of the project A of change 003, section 4: the keys of the project
// alone, none of the settings of the application.
const projectA = `{
	"repo": "example/tp-a",
	"branches": {"working": "origin/develop", "release": "origin/main"},
	"checks": [{"source": "github-actions", "name": "ci"}],
	"paths": ["cmd/"],
	"reviewer": "km-reviewer",
	"initiators": ["km-owner"],
	"spec": {
		"repo": "/work/example/tp-a/tp",
		"path": "docs/spec.md",
		"ref": "origin/develop",
		"accepted": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	}
}`

// projectB is the policy of the project B of the same section: it names five settings of the
// application with values other than the ones of the file of the defaults.
const projectB = `{
	"repo": "example/tp-b",
	"branches": {"working": "origin/develop", "release": "origin/main"},
	"checks": [{"source": "github-actions", "name": "ci"}],
	"paths": ["src/"],
	"reviewer": "km-reviewer",
	"initiators": ["km-owner"],
	"spec": {
		"repo": "/work/example/tp-b/tp",
		"path": "docs/spec.md",
		"ref": "origin/develop",
		"accepted": "b2c3d4e5f60718293a4b5c6d7e8f9012345678a9"
	},
	"human": {"pr": true, "exception": false},
	"agent": {"automation": false, "branch_autoupdate": true},
	"label": "km:ready",
	"merge_method": "merge"
}`

// settingNames are the dotted names of the settings of the application, in the order of the
// table of change 003, section 1.
func settingNames() []string {
	names := make([]string, 0, len(HumanFlags)+len(AgentKeys)+6)
	for _, flag := range HumanFlags {
		names = append(names, "human."+flag)
	}
	for _, flag := range AgentKeys {
		names = append(names, "agent."+flag)
	}
	return append(names, "app_checks", "label", "merge_method", "interval", "model", "worktrees")
}

// valueOf is the effective value of the setting of the policy, by its dotted name.
func valueOf(p Policy, name string) any {
	object, flag, _ := strings.Cut(name, ".")
	switch object {
	case "human":
		return p.WaitsForTheHuman(flag)
	case "agent":
		return p.Agent[flag]
	}
	switch name {
	case "app_checks":
		return p.AppChecks
	case "label":
		return p.Label
	case "merge_method":
		return p.MergeMethod
	case "interval":
		return p.Interval
	case "model":
		return p.Model
	}
	return p.Worktrees
}

// effectiveSetting is one line of the table of the effective values: the value and its source.
type effectiveSetting struct {
	value any
	from  Source
}

// builtIn is the table of the effective values without the files: the values of the program.
func builtIn() map[string]effectiveSetting {
	values := map[string]effectiveSetting{}
	for _, name := range settingNames() {
		values[name] = effectiveSetting{true, SourceBuiltIn}
	}
	for _, flag := range AgentKeys {
		values["agent."+flag] = effectiveSetting{false, SourceBuiltIn}
	}
	values["app_checks"] = effectiveSetting{false, SourceBuiltIn}
	values["label"] = effectiveSetting{"status:ready", SourceBuiltIn}
	values["merge_method"] = effectiveSetting{"merge", SourceBuiltIn}
	values["interval"] = effectiveSetting{30 * time.Second, SourceBuiltIn}
	values["model"] = effectiveSetting{"", SourceBuiltIn}
	values["worktrees"] = effectiveSetting{"/work", SourceBuiltIn}
	return values
}

// table is base with the named settings taking the value from the source.
func table(base map[string]effectiveSetting, overrides map[string]any, from Source) map[string]effectiveSetting {
	got := make(map[string]effectiveSetting, len(base))
	for name, setting := range base {
		got[name] = setting
	}
	for name, value := range overrides {
		got[name] = effectiveSetting{value, from}
	}
	return got
}

// TestLoadTakesTheValueFromThePolicyThenTheDefaultsThenTheProgram covers change 003, sections
// 3 and 4. With the file of the defaults of section 2 the project A, which names no setting of
// the application, takes them from the file and from the program; the project B overrides five
// of them, a flag of an object at a time. A value in the policy other than the one of the file
// is no error. Without the file the values of the program are the effective ones.
func TestLoadTakesTheValueFromThePolicyThenTheDefaultsThenTheProgram(t *testing.T) {
	fromFile := map[string]any{"human.pr": false, "agent.automation": true, "app_checks": false,
		"label": "status:ready", "merge_method": "squash", "interval": 30 * time.Second, "model": "provider/model",
		"worktrees": "/work"}
	fromPolicy := map[string]any{"human.pr": true, "human.exception": false, "agent.automation": false,
		"agent.branch_autoupdate": true, "label": "km:ready", "merge_method": "merge"}
	for _, tc := range []struct {
		name     string
		policy   string
		defaults string
		want     map[string]effectiveSetting
	}{
		{"project A without the file", projectA, "", builtIn()},
		{"project A over the file of section 2", projectA, installationDefaults, table(builtIn(), fromFile, SourceDefaults)},
		{"project B over the file of section 2", projectB, installationDefaults, table(table(builtIn(), fromFile, SourceDefaults), fromPolicy, SourcePolicy)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := bare(t)
			if tc.defaults != "" {
				db = withDefaults(t, tc.defaults)
			}
			loaded, err := Load(db, write(t, "policy.json", tc.policy))
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			for _, name := range settingNames() {
				want := tc.want[name]
				if got := valueOf(loaded, name); !reflect.DeepEqual(got, want.value) || loaded.Source(name) != want.from {
					t.Errorf("%s = %v из %s; want %v из %s", name, got, loaded.Source(name), want.value, want.from)
				}
			}
			if got, want := len(loaded.Human), len(HumanFlags); got != want {
				t.Errorf("флагов human %d; want %d", got, want)
			}
		})
	}

	// What the projects get from it: A is led by the service and merges without the approval of
	// the owner; B is not led, waits for the approval, ends an exception itself and updates the
	// branch of its tasks by itself.
	db := withDefaults(t, installationDefaults)
	a, err := Load(db, write(t, "a.json", projectA))
	if err != nil {
		t.Fatalf("Load() ТП A error = %v", err)
	}
	b, err := Load(db, write(t, "b.json", projectB))
	if err != nil {
		t.Fatalf("Load() ТП B error = %v", err)
	}
	if a.LeadsByItself() != true || a.UpdatesTheBranch() || a.WaitsForTheHuman(FlagPR) || !a.WaitsForTheHuman(FlagException) ||
		len(a.Agent) != 1 {
		t.Errorf("ТП A: ведение %t, обновление ветки %t, флаги %v, agent %v; служба ведёт, мерж без одобрения, исключение к человеку",
			a.LeadsByItself(), a.UpdatesTheBranch(), a.Human, a.Agent)
	}
	if b.LeadsByItself() || b.UpdatesTheBranch() != true || !b.WaitsForTheHuman(FlagPR) || b.WaitsForTheHuman(FlagException) ||
		len(b.Agent) != 2 {
		t.Errorf("ТП B: ведение %t, обновление ветки %t, флаги %v, agent %v; служба не ведёт, мерж ждёт одобрения, исключение решает КМ",
			b.LeadsByItself(), b.UpdatesTheBranch(), b.Human, b.Agent)
	}
}

// TestTheVersionOfThePolicyDoesNotDependOnTheDefaults covers change 003, section 7: the version
// of the policy is the SHA-256 of the bytes of its file alone, whatever the file of the defaults
// is — so a policy valid before the change keeps its version —, and the version of the defaults
// is the SHA-256 of the bytes of its file. A file that is not there counts as the file {}, with
// the same version.
func TestTheVersionOfThePolicyDoesNotDependOnTheDefaults(t *testing.T) {
	for _, policy := range []struct{ name, content string }{{"the policy of M2-01", manual}, {"project A", projectA}} {
		t.Run(policy.name, func(t *testing.T) {
			path := write(t, "policy.json", policy.content)
			sum := sha256.Sum256([]byte(policy.content))
			want := hex.EncodeToString(sum[:])
			versions := map[string]string{}
			for _, tc := range []struct{ name, defaults string }{
				{"no file", ""}, {"the file {}", "{}"}, {"the file of section 2", installationDefaults},
				{"another file", `{"label": "km:ready"}`},
			} {
				db := bare(t)
				if tc.defaults != "" {
					db = withDefaults(t, tc.defaults)
				}
				loaded, err := Load(db, path)
				if err != nil || loaded.Version != want {
					t.Errorf("%s: Load() = версия %q, %v; want действительная политика с версией %q", tc.name, loaded.Version, err, want)
				}
				if loaded.DefaultsPath != DefaultsPath(db) {
					t.Errorf("%s: DefaultsPath = %q; want %q", tc.name, loaded.DefaultsPath, DefaultsPath(db))
				}
				content := tc.defaults
				if content == "" {
					content = "{}"
				}
				sum := sha256.Sum256([]byte(content))
				if loaded.DefaultsVersion != hex.EncodeToString(sum[:]) {
					t.Errorf("%s: DefaultsVersion = %q; want SHA-256 байтов файла %q", tc.name, loaded.DefaultsVersion, content)
				}
				versions[tc.name] = loaded.DefaultsVersion
			}
			if versions["no file"] != versions["the file {}"] || versions["the file {}"] == versions["the file of section 2"] {
				t.Errorf("версии умолчаний = %v; want одна версия у отсутствующего файла и у {}, иная у файла с настройками", versions)
			}
		})
	}
}

// TestLoadReadsTheDefaultsNextToTheDatabaseAlone covers the place of the file, change 003,
// section 2: defaults.json in the directory of the database and nowhere else. A file of the name
// next to the policy is not read.
func TestLoadReadsTheDefaultsNextToTheDatabaseAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(path, []byte(projectA), 0644); err != nil {
		t.Fatal(err)
	}
	// A file that would be refused stands next to the policy; the database lies elsewhere.
	if err := os.WriteFile(filepath.Join(dir, defaultsFile), []byte(`{"lable": "status:ready"}`), 0644); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(bare(t), path)
	if err != nil || loaded.Label != "status:ready" || loaded.LeadsByItself() {
		t.Errorf("Load() = %+v, %v; want политика без файла умолчаний рядом с политикой: вшитые значения", loaded, err)
	}
	if got := DefaultsPath(filepath.Join("/data", "km", "km.sqlite")); got != filepath.Join("/data", "km", "defaults.json") {
		t.Errorf("DefaultsPath() = %q; want defaults.json в каталоге базы", got)
	}
}

// refusedSetting is a setting that no file may name as it is written, with the cause after the
// name and the state of the file.
type refusedSetting struct {
	name, setting, cause string
}

// refusedSettings are the settings of the application that break a rule of change 003, section
// 1.6, one case by rule.
var refusedSettings = []refusedSetting{
	{"human is not an object", `"human": "no"`, "ключ human: ожидается объект, а в файле строка"},
	{"flag of the human is not a boolean", `"human": {"pr": "no"}`, "ключ human.pr: ожидается логическое значение, а в файле строка"},
	{"agent is not an object", `"agent": true`, "ключ agent: ожидается объект, а в файле логическое значение"},
	{"flag of the agent is not a boolean", `"agent": {"branch_autoupdate": 1}`, "ключ agent.branch_autoupdate: ожидается логическое значение, а в файле число"},
	{"app_checks is not a boolean", `"app_checks": "yes"`, "ключ app_checks: ожидается логическое значение, а в файле строка"},
	{"label is not a string", `"label": ["status:ready"]`, "ключ label: ожидается строка, а в файле массив"},
	{"label is blank", `"label": " "`, "ключ label: укажите метку готовых issue"},
	{"merge_method is unknown", `"merge_method": "squosh"`, `ключ merge_method: ожидается merge, squash или rebase, а в файле "squosh"`},
	{"interval is zero", `"interval": "0s"`, `ключ interval: ожидается положительная длительность, например 30s, а в файле "0s"`},
	{"interval is negative", `"interval": "-1m"`, `ключ interval: ожидается положительная длительность, например 30s, а в файле "-1m"`},
	{"interval is not a duration", `"interval": "half an hour"`, `ключ interval: ожидается положительная длительность, например 30s, а в файле "half an hour"`},
	{"interval is not a string", `"interval": 30`, "ключ interval: ожидается положительная длительность, например 30s, а в файле число"},
	{"model is blank", `"model": ""`, "ключ model: укажите модель ролей в виде provider/model"},
	{"model is not a string", `"model": 7`, "ключ model: ожидается строка, а в файле число"},
	{"worktrees is relative", `"worktrees": "work"`, `ключ worktrees: укажите абсолютный путь к каталогу worktree, получен "work"`},
	{"worktrees is not a string", `"worktrees": ["/work"]`, "ключ worktrees: ожидается строка, а в файле массив"},
}

// TestBothFilesRefuseASettingAlike covers the rules of change 003, section 1.6, and its first
// decision: the policy of the project and the file of the defaults of the installation are
// checked by one code, so a setting that breaks a rule is refused with the same cause — only the
// name and the state of the file differ. The seven flags the coordinator does not decide by are
// refused with false in any file.
func TestBothFilesRefuseASettingAlike(t *testing.T) {
	cases := refusedSettings
	for _, flag := range []string{"spec", "change", "plan", "milestone", "release", "production", "cleanup"} {
		cases = append(cases, refusedSetting{"decision of the coordinator by " + flag + " is not implemented",
			`"human": {"` + flag + `": false}`,
			"ключ human." + flag + ": собственное решение КМ по флагу " + flag + " не реализовано; оставьте true"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// In the policy of the project.
			path := write(t, "policy.json", edit(`"repo"`, tc.setting+`, "repo"`))
			loaded, err := load(t, path)
			if !errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() ||
				err.Error() != "политика "+path+": недействительна: "+tc.cause {
				t.Errorf("в политике: Load() = %+v, %v; want пустая политика и точную причину", loaded, err)
			}
			// In the file of the defaults of the installation: the same cause.
			db := withDefaults(t, "{"+tc.setting+"}")
			loaded, err = Load(db, write(t, "policy.json", manual))
			if !errors.Is(err, ErrDefaultsInvalid) || errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() ||
				err.Error() != "умолчания "+DefaultsPath(db)+": недействительны: "+tc.cause {
				t.Errorf("в умолчаниях: Load() = %+v, %v; want пустая политика и ту же причину", loaded, err)
			}
		})
	}
}

// TestTheDefaultsRefuseTheKeysOfTheProject covers change 003, section 1.1: a key whose value
// needs the knowledge of the project is unknown in the file of the defaults — the five keys the
// policy cannot do without, its optional keys and the key automation of the top level —, as is a
// key that is no setting at all.
func TestTheDefaultsRefuseTheKeysOfTheProject(t *testing.T) {
	for _, tc := range []refusedSetting{
		{"repository", `"repo": "example/tp-a"`, `неизвестный ключ "repo"`},
		{"branches", `"branches": {"working": "origin/develop", "release": "main"}`, `неизвестный ключ "branches"`},
		{"checks", `"checks": []`, `неизвестный ключ "checks"`},
		{"paths", `"paths": ["cmd/"]`, `неизвестный ключ "paths"`},
		{"reviewer", `"reviewer": "km-reviewer"`, `неизвестный ключ "reviewer"`},
		{"accepted spec", `"spec": {"repo": "/srv/tp"}`, `неизвестный ключ "spec"`},
		{"initiators", `"initiators": ["km-owner"]`, `неизвестный ключ "initiators"`},
		{"owner", `"owner": "km-owner"`, `неизвестный ключ "owner"`},
		{"administrators", `"admins": ["km-owner"]`, `неизвестный ключ "admins"`},
		{"gates", `"gates": ["Makefile"]`, `неизвестный ключ "gates"`},
		{"automation of the top level", `"automation": false`, `неизвестный ключ "automation"`},
		{"a typo", `"lable": "status:ready"`, `неизвестный ключ "lable"`},
		{"an unknown flag of the human", `"human": {"base_update": false}`, `неизвестный ключ "human.base_update"`},
		{"a flag named as a key", `"agent.automation": true`, `неизвестный ключ "agent.automation"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := withDefaults(t, "{"+tc.setting+"}")
			loaded, err := Load(db, write(t, "policy.json", projectA))
			if !errors.Is(err, ErrDefaultsInvalid) || errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() ||
				err.Error() != "умолчания "+DefaultsPath(db)+": недействительны: "+tc.cause {
				t.Errorf("Load() = %+v, %v; want пустая политика, %v и причину %q", loaded, err, ErrDefaultsInvalid, tc.cause)
			}
		})
	}
}

// TestLoadReportsTheFileOfTheDefaults covers the table of change 003, section 6: every state of
// the file has its cause after «умолчания <путь>: », with the examples of section 6.3, and the
// built-in values never step in for a file that cannot be used.
func TestLoadReportsTheFileOfTheDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, content, cause string
	}{
		{"empty file", ``, "не удалось разобрать JSON: "},
		{"not JSON", `{"human": `, "не удалось разобрать JSON: "},
		{"an array", `[]`, "ожидается объект с ключами настроек, получено массив"},
		{"a string", `"ready"`, "ожидается объект с ключами настроек, получено строка"},
		{"a number", `30`, "ожидается объект с ключами настроек, получено число"},
		{"a boolean", `true`, "ожидается объект с ключами настроек, получено логическое значение"},
		{"null", `null`, "ожидается объект с ключами настроек, получено null"},
		{"a key of the policy", `{"repo": "example/tp-a"}`, `неизвестный ключ "repo"`},
		{"automation of the top level", `{"automation": false}`, `неизвестный ключ "automation"`},
		{"a typo next to a valid setting", `{"human": {"pr": false}, "lable": "status:ready"}`, `неизвестный ключ "lable"`},
		{"an unknown flag of the human", `{"human": {"base_update": false}}`, `неизвестный ключ "human.base_update"`},
		{"a flag the coordinator does not decide by", `{"human": {"plan": false}}`,
			"ключ human.plan: собственное решение КМ по флагу plan не реализовано; оставьте true"},
		{"label of another type", `{"label": ["status:ready"]}`, "ключ label: ожидается строка, а в файле массив"},
		{"interval that is not positive", `{"interval": "0s"}`,
			`ключ interval: ожидается положительная длительность, например 30s, а в файле "0s"`},
		{"unknown merge method", `{"merge_method": "squosh"}`,
			`ключ merge_method: ожидается merge, squash или rebase, а в файле "squosh"`},
		{"relative worktrees", `{"worktrees": "work"}`,
			`ключ worktrees: укажите абсолютный путь к каталогу worktree, получен "work"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := withDefaults(t, tc.content)
			loaded, err := Load(db, write(t, "policy.json", projectA))
			if !errors.Is(err, ErrDefaultsInvalid) || errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() ||
				!strings.HasPrefix(err.Error(), "умолчания "+DefaultsPath(db)+": недействительны: "+tc.cause) {
				t.Errorf("Load() = %+v, %v; want пустая политика, %v и причину после «умолчания %s: недействительны: %s»",
					loaded, err, ErrDefaultsInvalid, DefaultsPath(db), tc.cause)
			}
		})
	}

	// A file that cannot be read — a directory stands in its place — is unavailable, with the
	// cause of the system after it. The policy beside it is valid: the file alone blocks.
	db := filepath.Join(t.TempDir(), "km.db")
	if err := os.Mkdir(DefaultsPath(db), 0755); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(db, write(t, "policy.json", projectA))
	if !errors.Is(err, ErrDefaultsUnavailable) || errors.Is(err, ErrDefaultsInvalid) || errors.Is(err, ErrInvalid) ||
		!reflect.ValueOf(loaded).IsZero() || !strings.HasPrefix(err.Error(), "умолчания "+DefaultsPath(db)+": недоступны: ") {
		t.Errorf("Load() = %+v, %v; want пустая политика, %v и причину после «умолчания %s: недоступны: »",
			loaded, err, ErrDefaultsUnavailable, DefaultsPath(db))
	}
}

// TestLoadChecksThePolicyByTheEffectiveValues covers change 003, section 3.3: a check of an
// application in checks without the key app_checks in the policy is valid when the file of the
// defaults turns the key on, and refused when the effective value is off — the policy names it
// off over the file, or nobody names it on.
func TestLoadChecksThePolicyByTheEffectiveValues(t *testing.T) {
	guarded := edit(`"name": "check"}]`, `"name": "check"}`+guard)
	const off = `ключ app_checks: учёт проверок приложений выключен, а в списке есть проверка "GitGuardian"`
	for _, tc := range []struct {
		name, policy, defaults, refused string
	}{
		{"the file turns the key on", guarded, `{"app_checks": true}`, ""},
		{"the policy turns it off over the file", withKey(guarded, "false"), `{"app_checks": true}`, off},
		{"the file turns it off", guarded, `{"app_checks": false}`, off},
		{"nobody names it on", guarded, `{}`, off},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loaded, err := Load(withDefaults(t, tc.defaults), write(t, "policy.json", tc.policy))
			if tc.refused == "" {
				if err != nil || !loaded.AppChecks || loaded.Source("app_checks") != SourceDefaults || len(loaded.Checks) != 2 {
					t.Errorf("Load() = %+v, %v; want app_checks = true из умолчаний и обе проверки", loaded, err)
				}
				return
			}
			if !errors.Is(err, ErrInvalid) || !reflect.ValueOf(loaded).IsZero() || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("Load() = %+v, %v; want пустая политика, %v и причину %q", loaded, err, ErrInvalid, tc.refused)
			}
		})
	}
}

// TestThePolicyNamesTheFiveSettingsOfTheService covers change 003, section 3.4: label,
// merge_method, interval, model and worktrees are optional keys of the policy. A policy without
// them stays valid with the same version — the SHA-256 of its bytes —, and with them the values
// of the policy are effective over any file of the defaults; the settings it does not name still
// come from the file.
func TestThePolicyNamesTheFiveSettingsOfTheService(t *testing.T) {
	plain, err := load(t, write(t, "plain.json", manual))
	sum := sha256.Sum256([]byte(manual))
	if err != nil || plain.Version != hex.EncodeToString(sum[:]) || plain.Model != "" ||
		plain.Label != "status:ready" || plain.MergeMethod != "merge" || plain.Interval != 30*time.Second || plain.Worktrees != "/work" {
		t.Errorf("Load() политики без пяти ключей = %+v, %v; want действительна, версия %q и вшитые значения",
			plain, err, hex.EncodeToString(sum[:]))
	}
	named := edit(`"repo"`, `"label": " km:ready ", "merge_method": " squash ", "interval": "1m", "model": "any/model", "worktrees": "/srv/work/", "repo"`)
	db := withDefaults(t, installationDefaults)
	loaded, err := Load(db, write(t, "named.json", named))
	if err != nil {
		t.Fatalf("Load() политики с пятью ключами error = %v", err)
	}
	sum = sha256.Sum256([]byte(named))
	if loaded.Version != hex.EncodeToString(sum[:]) || loaded.Label != "km:ready" || loaded.MergeMethod != "squash" ||
		loaded.Interval != time.Minute || loaded.Model != "any/model" || loaded.Worktrees != "/srv/work" {
		t.Errorf("Load() политики с пятью ключами = %+v; want версия %q и значения политики без пробелов",
			loaded, hex.EncodeToString(sum[:]))
	}
	for _, name := range []string{"label", "merge_method", "interval", "model", "worktrees"} {
		if loaded.Source(name) != SourcePolicy {
			t.Errorf("%s из %s; want из политики: названный в политике ключ действует как раньше", name, loaded.Source(name))
		}
	}
	if loaded.WaitsForTheHuman(FlagPR) || loaded.Source("human.pr") != SourceDefaults {
		t.Errorf("human.pr = %t из %s; want false из умолчаний: неназванный ключ политика берёт из файла",
			loaded.WaitsForTheHuman(FlagPR), loaded.Source("human.pr"))
	}
}

// The canonical records of the effective flags the folds of the tests are taken of: the two
// objects agent and human with the value of every flag, the keys in order.
const (
	// flagsBuiltIn is the record without the files: every flag of the human on, of the agent off.
	flagsBuiltIn = `{"agent":{"automation":false,"branch_autoupdate":false},"human":{"change":true,"cleanup":true,` +
		`"close_issue":true,"exception":true,"milestone":true,"plan":true,"pr":true,"production":true,"protected":true,` +
		`"release":true,"spec":true}}`
	// flagsOfA is the record of the project A over the file of the defaults of section 2: human.pr
	// and agent.automation come from the file, the rest is built in.
	flagsOfA = `{"agent":{"automation":true,"branch_autoupdate":false},"human":{"change":true,"cleanup":true,` +
		`"close_issue":true,"exception":true,"milestone":true,"plan":true,"pr":false,"production":true,` +
		`"protected":true,"release":true,"spec":true}}`
	// flagsOfB is the record of the project B over the same file: human.pr, human.exception,
	// agent.automation and agent.branch_autoupdate come from its policy, the rest is built in.
	flagsOfB = `{"agent":{"automation":false,"branch_autoupdate":true},"human":{"change":true,"cleanup":true,` +
		`"close_issue":true,"exception":false,"milestone":true,"plan":true,"pr":true,"production":true,` +
		`"protected":true,"release":true,"spec":true}}`
)

// fold is the version of the record: the SHA-256 of its bytes.
func fold(record string) string {
	sum := sha256.Sum256([]byte(record))
	return hex.EncodeToString(sum[:])
}

// TestFlagsVersionIsTheFoldOfTheEffectiveFlags covers change 003, section 7.3: the fold of the
// policy is the SHA-256 of the canonical JSON record of the objects human and agent with the
// values that act. The fold follows the effective values alone: the project A takes two of them
// from the file of the defaults and the project B four from its policy, and each has its own
// fold; a policy that names the same values the file gave another has the same fold; a file that
// changes any other setting — interval, label, merge_method, model, worktrees, app_checks —
// changes the version of the defaults and leaves the fold as it was; the missing file and the
// file {} give one fold. A value built in code without the files folds like the built-in values.
func TestFlagsVersionIsTheFoldOfTheEffectiveFlags(t *testing.T) {
	for _, tc := range []struct {
		name, policy, defaults, record string
	}{
		{"project A over the file of section 2", projectA, installationDefaults, flagsOfA},
		{"project B over the file of section 2", projectB, installationDefaults, flagsOfB},
		{"project A without the file", projectA, "", flagsBuiltIn},
		{"the file {}", projectA, "{}", flagsBuiltIn},
		{"project B without the file", projectB, "", flagsOfB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := bare(t)
			if tc.defaults != "" {
				db = withDefaults(t, tc.defaults)
			}
			loaded, err := Load(db, write(t, "policy.json", tc.policy))
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got, want := loaded.FlagsVersion(), fold(tc.record); got != want {
				t.Errorf("FlagsVersion() = %q; want свёртка %q записи %s", got, want, tc.record)
			}
		})
	}
	if flagsOfA == flagsOfB || flagsOfA == flagsBuiltIn || flagsOfB == flagsBuiltIn {
		t.Errorf("записи флагов должны различаться: A берёт два флага из умолчаний, B — четыре из политики")
	}

	// Та же действующая величина из другого источника: политика, назвавшая сама то, что файл дал
	// проекту A, сворачивается так же, а версия политики у неё иная.
	same := edit(`"repo"`, `"human": {"pr": false}, "agent": {"automation": true}, "repo"`)
	named, err := load(t, write(t, "same.json", same))
	if err != nil {
		t.Fatalf("Load() политики с теми же флагами error = %v", err)
	}
	if named.FlagsVersion() != fold(flagsOfA) || named.Source("human.pr") != SourcePolicy {
		t.Errorf("FlagsVersion() политики с теми же значениями = %q, human.pr из %s; want свёртка %q записи %s: "+
			"свёртка следует действующей величине, не источнику", named.FlagsVersion(), named.Source("human.pr"),
			fold(flagsOfA), flagsOfA)
	}

	// Правка прочих настроек умолчаний меняет версию умолчаний и не трогает свёртку.
	for _, tc := range []struct{ name, old, new string }{
		{"interval", `"interval": "30s"`, `"interval": "1m"`},
		{"label", `"label": "status:ready"`, `"label": "km:ready"`},
		{"merge_method", `"merge_method": "squash"`, `"merge_method": "merge"`},
		{"model", `"model": "provider/model"`, `"model": "other/model"`},
		{"worktrees", `"worktrees": "/work"`, `"worktrees": "/srv/work"`},
		{"app_checks", `"app_checks": false`, `"app_checks": true`},
	} {
		t.Run("the file changes "+tc.name, func(t *testing.T) {
			edited := strings.Replace(installationDefaults, tc.old, tc.new, 1)
			if edited == installationDefaults {
				t.Fatalf("правка %s не нашла %q в файле умолчаний", tc.name, tc.old)
			}
			loaded, err := Load(withDefaults(t, edited), write(t, "a.json", projectA))
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if loaded.FlagsVersion() != fold(flagsOfA) || loaded.DefaultsVersion == fold(installationDefaults) ||
				loaded.DefaultsVersion != fold(edited) {
				t.Errorf("после правки %s: свёртка = %q, версия умолчаний = %q; want свёртка %q без изменений и версия "+
					"умолчаний %q правленого файла", tc.name, loaded.FlagsVersion(), loaded.DefaultsVersion,
					fold(flagsOfA), fold(edited))
			}
		})
	}

	// Значение, собранное в коде без файлов, сворачивается как вшитые величины.
	if built := (Policy{Version: "v1"}); built.FlagsVersion() != fold(flagsBuiltIn) {
		t.Errorf("FlagsVersion() без файлов = %q; want свёртка %q вшитых значений", built.FlagsVersion(),
			fold(flagsBuiltIn))
	}
}

// TestAValueBuiltWithoutTheFilesTakesEverythingFromTheProgram covers a policy built in code,
// without the files: it waits for the human, leads nothing and takes every setting from the
// program.
func TestAValueBuiltWithoutTheFilesTakesEverythingFromTheProgram(t *testing.T) {
	built := Policy{Version: "v1"}
	for _, name := range settingNames() {
		if built.Source(name) != SourceBuiltIn {
			t.Errorf("Source(%s) = %s; want %s", name, built.Source(name), SourceBuiltIn)
		}
	}
	if !built.WaitsForTheHuman(FlagPR) || built.LeadsByItself() || built.UpdatesTheBranch() {
		t.Errorf("значение без файлов: human.pr %t, ведение %t, обновление ветки %t; want человек, без ведения и без обновления",
			built.WaitsForTheHuman(FlagPR), built.LeadsByItself(), built.UpdatesTheBranch())
	}
}
