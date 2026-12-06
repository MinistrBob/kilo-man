package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"-h"}} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "kilo-man [--help]") || stderr.Len() != 0 {
			t.Errorf("run(%q) = %d, stdout = %q, stderr = %q", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestUnknownArgument(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"unknown"}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--help") {
		t.Errorf("run with unknown argument = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestCheckSpec(t *testing.T) {
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	repo := t.TempDir()
	const path = "docs/spec [v1].md"
	const spec = "# ТЗ первой версии\n\nПроверяем принятую редакцию.\n"
	// Неизменённый шаблон dev-pipeline из карты компонента CLI.
	const template = `# ТЗ первой версии

<!-- Черновик заполняют владелец ТП и architect. Согласованные ответы и открытые
вопросы сохраняют здесь между сессиями. После принятия первой версии новые
требования оформляют в docs/changes/NNN-*.md. -->

## Для кого и какую задачу решаем

## Что входит в первую версию

## Термины

<!-- Раздел можно опустить. Для неоднозначного термина запиши согласованное
значение и пример, на котором разные трактовки дали бы разное поведение. -->

## Пользовательские сценарии и критерии приёмки

## Ограничения, ошибки и граничные случаи

## Что отложено

## Открытые вопросы
`
	gitFixture(t, repo, "init", "--quiet", "--template=")
	if err := os.Mkdir(filepath.Join(repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	writeSpec := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		gitFixture(t, repo, "add", "--all")
		gitFixture(t, repo, "commit", "--quiet", "-m", message)
		return gitFixture(t, repo, "rev-parse", "HEAD")
	}

	writeSpec(spec)
	accepted := commit("accepted spec")
	blob := gitFixture(t, repo, "rev-parse", accepted+":"+path)
	if err := os.WriteFile(filepath.Join(repo, "docs", "notes.md"), []byte("Соседний файл\n"), 0644); err != nil {
		t.Fatal(err)
	}
	neighbor := commit("add neighboring file")
	gitFixture(t, repo, "branch", "checked-spec", neighbor)
	writeSpec(spec + "\n")
	changed := commit("change spec bytes")
	writeSpec("")
	empty := commit("empty spec")
	writeSpec(template)
	placeholder := commit("untouched template")
	writeSpec(template + "\nОтложены уведомления.\n")
	filled := commit("filled template")
	filledBlob := gitFixture(t, repo, "rev-parse", filled+":"+path)
	if err := os.Remove(filepath.Join(repo, path)); err != nil {
		t.Fatal(err)
	}
	missing := commit("remove spec")
	writeSpec("Незакоммиченный текст\n")

	for _, tc := range []struct {
		name, ref, accepted, checked, contentID, reason string
	}{
		{name: "same commit", ref: accepted, accepted: accepted, checked: accepted, contentID: blob},
		{name: "neighbor changed", ref: "checked-spec", accepted: accepted, checked: neighbor, contentID: blob},
		{name: "filled template", ref: filled, accepted: filled, checked: filled, contentID: filledBlob},
		{name: "file missing", ref: missing, accepted: accepted, reason: "файл отсутствует"},
		{name: "empty file", ref: empty, accepted: accepted, reason: "файл пуст"},
		{name: "unfilled template", ref: placeholder, accepted: placeholder, reason: "незаполненный шаблон"},
		{name: "spec changed", ref: changed, accepted: accepted, reason: "редакции не совпадают"},
		{name: "accepted file missing", ref: accepted, accepted: missing, reason: "файл отсутствует"},
		{name: "unknown ref", ref: "unknown-ref", accepted: accepted, reason: "не удалось разрешить проверяемую ссылку"},
		{name: "accepted ref instead of SHA", ref: accepted, accepted: "checked-spec", reason: "полный SHA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"check-spec", "--repo", repo, "--path", path, "--ref", tc.ref, "--accepted", tc.accepted}
			var stdout, stderr bytes.Buffer
			code := run(args, &stdout, &stderr)
			if tc.reason != "" {
				if code == 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), path) || !strings.Contains(stderr.String(), tc.reason) {
					t.Fatalf("code = %d, stdout = %q, stderr = %q; want failure with %q and %q", code, stdout.String(), stderr.String(), path, tc.reason)
				}
				return
			}
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("code = %d, stderr = %q; want success", code, stderr.String())
			}
			var result map[string]string
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("invalid result %q: %v", stdout.String(), err)
			}
			want := map[string]string{"path": path, "checked_sha": tc.checked, "accepted_sha": tc.accepted, "content_id": tc.contentID}
			if !maps.Equal(result, want) {
				t.Errorf("result = %v; want %v", result, want)
			}
		})
	}
}

func TestConnect(t *testing.T) {
	const repository = `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`
	const issue = `{"id":456,"node_id":"I_kwD","number":7,"title":"M1-11","body":"Подключить issue","html_url":"https://github.com/example/tp/issues/7"}`
	var github struct {
		status int
		body   string
		calls  int
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		github.calls++
		if strings.HasSuffix(r.URL.Path, "/issues/7") {
			w.WriteHeader(github.status)
			io.WriteString(w, github.body)
			return
		}
		io.WriteString(w, repository)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	repo := t.TempDir()
	const path = "docs/spec.md"
	gitFixture(t, repo, "init", "--quiet", "--template=")
	if err := os.Mkdir(filepath.Join(repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("# ТЗ\n\nПервая версия.\n")
	gitFixture(t, repo, "add", "--all")
	gitFixture(t, repo, "commit", "--quiet", "-m", "accepted spec")
	accepted := gitFixture(t, repo, "rev-parse", "HEAD")
	write("# ТЗ\n\nИзменённая редакция.\n")
	gitFixture(t, repo, "add", "--all")
	gitFixture(t, repo, "commit", "--quiet", "-m", "change spec")
	changed := gitFixture(t, repo, "rev-parse", "HEAD")

	connect := func(ref string) (int, string, string) {
		t.Helper()
		args := []string{"connect", "--repo", repo, "--path", path, "--ref", ref, "--accepted", accepted, "--github", "example/tp", "--issue", "7"}
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	t.Run("issue read after accepted spec", func(t *testing.T) {
		github.status, github.body, github.calls = http.StatusOK, issue, 0
		code, stdout, stderr := connect(accepted)
		if code != 0 || stderr != "" {
			t.Fatalf("code = %d, stderr = %q; want success", code, stderr)
		}
		var result struct {
			Spec  map[string]string `json:"spec"`
			Issue struct {
				RepoID  string `json:"repo_id"`
				IssueID string `json:"issue_id"`
				Number  int    `json:"number"`
				Title   string `json:"title"`
				Body    string `json:"body"`
				URL     string `json:"url"`
			} `json:"issue"`
		}
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatalf("invalid result %q: %v", stdout, err)
		}
		wantSpec := map[string]string{"path": path, "checked_sha": accepted, "accepted_sha": accepted}
		for key, value := range wantSpec {
			if result.Spec[key] != value {
				t.Errorf("spec[%q] = %q; want %q", key, result.Spec[key], value)
			}
		}
		if result.Issue.RepoID == "" {
			t.Errorf("issue.repo_id is empty; want non-empty repository identity")
		}
		if got := result.Issue; got.RepoID != "R_kgDOB" || got.IssueID != "I_kwD" || got.Number != 7 || got.Title != "M1-11" || got.Body != "Подключить issue" || got.URL != "https://github.com/example/tp/issues/7" {
			t.Errorf("issue = %+v; want identity, number, title, body and URL", got)
		}
		if github.calls != 2 {
			t.Errorf("GitHub calls = %d; want 2 (repository and issue)", github.calls)
		}
	})

	t.Run("spec not accepted means no GitHub call", func(t *testing.T) {
		github.status, github.body, github.calls = http.StatusOK, issue, 0
		code, stdout, stderr := connect(changed)
		if code == 0 || stdout != "" || !strings.Contains(stderr, "редакции не совпадают") || !strings.Contains(stderr, path) {
			t.Fatalf("code = %d, stdout = %q, stderr = %q; want failure with the spec reason and path", code, stdout, stderr)
		}
		if github.calls != 0 {
			t.Errorf("GitHub calls = %d; want 0", github.calls)
		}
	})

	for _, tc := range []struct {
		name, body, reason string
		status             int
	}{
		{"issue missing", `{"message":"Not Found"}`, "объект отсутствует в GitHub", http.StatusNotFound},
		{"github unavailable", `{"message":"Server Error"}`, "GitHub недоступен", http.StatusInternalServerError},
		{"issue rate limit exhausted", `{"message":"API rate limit exceeded"}`, "GitHub недоступен", http.StatusForbidden},
		{"issue access denied", `{"message":"Must have admin rights to Repository."}`, "доступ к GitHub не разрешён", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github.status, github.body, github.calls = tc.status, tc.body, 0
			code, stdout, stderr := connect(accepted)
			if code == 0 || stdout != "" || !strings.Contains(stderr, tc.reason) || !strings.Contains(stderr, "example/tp#7") {
				t.Fatalf("code = %d, stdout = %q, stderr = %q; want failure with %q", code, stdout, stderr, tc.reason)
			}
		})
	}

	t.Run("github unavailable by transport", func(t *testing.T) {
		t.Setenv(githubAPIEnv, "http://127.0.0.1:1")
		code, stdout, stderr := connect(accepted)
		if code == 0 || stdout != "" || !strings.Contains(stderr, "GitHub недоступен") {
			t.Fatalf("code = %d, stdout = %q, stderr = %q; want failure with unavailability reason", code, stdout, stderr)
		}
	})

	for _, args := range [][]string{
		{"connect", "--repo", repo, "--path", path, "--ref", accepted, "--accepted", accepted, "--github", "example/tp"},
		{"connect", "--repo", repo, "--path", path, "--ref", accepted, "--accepted", accepted, "--github", "example/tp", "--issue", "0"},
		{"connect", "--repo", repo, "--path", path, "--ref", accepted, "--accepted", accepted, "--github", "", "--issue", "7"},
		{"connect", "--repo", repo, "--path", path, "--ref", accepted, "--accepted", accepted, "--github", "example/tp", "--issue", "7", "extra"},
	} {
		t.Run("usage "+strings.Join(args[1:], " "), func(t *testing.T) {
			github.calls = 0
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "kilo-man connect") {
				t.Errorf("run(%q) = %d, stderr = %q; want 2 and usage", args, code, stderr.String())
			}
			if github.calls != 0 || stdout.Len() != 0 {
				t.Errorf("GitHub calls = %d, stdout = %q; want 0 and empty", github.calls, stdout.String())
			}
		})
	}
}

func gitFixture(t *testing.T, repo string, args ...string) string {
	t.Helper()
	config := []string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgSign=false", "-c", "core.autocrlf=false"}
	cmd := exec.Command("git", append(config, args...)...)
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
