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

// edit replaces old in the manual policy, so that every case differs from it in one place.
func edit(old, new string) string {
	return strings.Replace(manual, old, new, 1)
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
	if loaded.Automation || loaded.Repo != "example/tp" || loaded.Working != "origin/develop" ||
		loaded.Release != "main" || loaded.Reviewer != "reviewer-bot" ||
		len(loaded.Checks) != 1 || loaded.Checks[0] != (Check{Source: github.SourceActions, Name: "check"}) ||
		len(loaded.Paths) != 1 || loaded.Paths[0] != "cmd/kilo-man" {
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
		`"automation": false, "human": {"pr": true}, "repo": "example/tp"`)
	loaded, err = Load(write(t, "explicit.json", explicit))
	if err != nil || loaded.Automation || !sameHuman(loaded.Human) {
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
			"ключ automation: фоновая выдача не реализована (M2-06); оставьте false"},
		{"decision of the coordinator not implemented", edit(`"repo"`, `"human": {"pr": false}, "repo"`),
			"ключ human.pr: собственное решение КМ по флагу pr не реализовано; оставьте true"},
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
	content := edit(`"checks": [{"source": "github-actions", "name": "check"}]`,
		`"checks": [{"source": "github-actions", "name": "check"}, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`)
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
