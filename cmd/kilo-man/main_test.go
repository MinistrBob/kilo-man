package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/web"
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

// TestUsageListsEveryCommand guards the general text of the usage against a merge that loses a
// command from it: the merge c5943b6 of PR #38 lost web, and TestHelp did not notice, as it
// checks only the first line. A new command goes into commands together with its case in run.
func TestUsageListsEveryCommand(t *testing.T) {
	commands := []string{
		"check-spec", "connect", "reserve", "run", "dispatch", "admit", "merge", "executor", "coordinator", "confirm", "session", "web",
		"policy",
	}
	for _, args := range [][]string{nil, {"--help"}, {"-h"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("run(%q) = %d, stderr = %q; want 0 без вывода в stderr", args, code, stderr.String())
		}
		for _, command := range commands {
			if !strings.Contains(stdout.String(), "\nkilo-man "+command+" ") {
				t.Errorf("run(%q): в общем тексте использования нет команды %s", args, command)
			}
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

// TestCommandsRefuseTheStepAnotherProcessHolds covers the commands of the dispatcher against the
// service that leads the tasks: while another process of the coordinator holds the right to the
// step of the attempt, admit and merge refuse before GitHub is asked, change nothing and free
// no right; once the right is released the command takes it and goes its own way.
func TestCommandsRefuseTheStepAnotherProcessHolds(t *testing.T) {
	var asked int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db := filepath.Join(t.TempDir(), "kilo-man.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_12", Number: 12, Title: "Один шаг",
		Body: "Тело", URL: "https://github.com/example/tp/issues/12"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	// Служба держит право на шаг попытки, как во время своего раунда.
	if _, _, err := st.TakeStep(ctx, reserved.Attempt.ID, "service", time.Minute); err != nil {
		t.Fatalf("TakeStep() error = %v", err)
	}
	full := []string{"--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--checks", "check", "--reviewer", "reviewer-bot"}
	for _, command := range []string{"admit", "merge"} {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{command}, full...), &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "право на шаг попытки принадлежит другому процессу КМ") {
			t.Errorf("%s при занятом праве = %d, stdout = %q, stderr = %q; want 1 и отказ правом на шаг", command, code, stdout.String(), stderr.String())
		}
	}
	if asked != 0 {
		t.Errorf("обращений к GitHub %d; want 0: команда отказывает до запроса", asked)
	}
	if hold, err := st.StepHold(ctx, reserved.Attempt.ID); err != nil || hold.Owner != "service" {
		t.Errorf("StepHold() после отказов = %+v, %v; want право службы на месте", hold, err)
	}

	// Право свободно: команда берёт его и идёт своим путём — здесь отказывает стадия, а не право.
	if err := st.ReleaseStep(ctx, reserved.Attempt.ID, "service"); err != nil {
		t.Fatalf("ReleaseStep() error = %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"merge"}, full...), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "мерж запрашивается после ревью") ||
		strings.Contains(stderr.String(), "право на шаг") {
		t.Errorf("merge после освобождения = %d, stderr = %q; want отказ стадии, а не права", code, stderr.String())
	}
	if _, err := st.StepHold(ctx, reserved.Attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("StepHold() после команды error = %v; want %v: команда освободила право", err, store.ErrNotFound)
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

	// The service leader reads the clone of the project from a mount for reading only (compose.yml):
	// the check reads the objects of Git and writes nothing to the clone, so by a clone without
	// the write permission it answers the same.
	t.Run("read-only clone", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("the write permission stays with root: the clone would not be read-only")
		}
		args := []string{"check-spec", "--repo", repo, "--path", path, "--ref", accepted, "--accepted", accepted}
		check := func() map[string]string {
			t.Helper()
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
				t.Fatalf("code = %d, stderr = %q; want success", code, stderr.String())
			}
			var result map[string]string
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("invalid result %q: %v", stdout.String(), err)
			}
			return result
		}
		writable := check()
		if writable["checked_sha"] != accepted {
			t.Fatalf("checked_sha by the writable clone = %q; want %s", writable["checked_sha"], accepted)
		}
		makeReadOnly(t, repo)
		if got := check(); !maps.Equal(got, writable) {
			t.Errorf("result by the read-only clone = %v; want the one of the writable clone: %v", got, writable)
		}
	})
}

// makeReadOnly takes the write permission from every directory and file of root, as the clone of
// the project stands in the service leader: mounted for reading only. The permission of the
// directories comes back when the test ends, or the temporary directory could not be removed.
func makeReadOnly(t *testing.T, root string) {
	t.Helper()
	var dirs []string
	t.Cleanup(func() {
		for i := len(dirs) - 1; i >= 0; i-- {
			if err := os.Chmod(dirs[i], 0o755); err != nil {
				t.Errorf("write permission of %s is not given back: %v", dirs[i], err)
			}
		}
	})
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0o444)
		if info.IsDir() {
			dirs = append(dirs, path)
			mode = 0o555
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatalf("write permission of %s is not taken: %v", root, err)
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

// TestRunKiloCLI is the Kilo CLI stand-in of TestRun: the scenario directory is in KILO_MAN_TEST_KILO.
func TestRunKiloCLI(t *testing.T) {
	if dir := os.Getenv("KILO_MAN_TEST_KILO"); dir != "" {
		os.Exit(runKiloStandIn(dir))
	}
}

func runKiloStandIn(dir string) int {
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
		}
	}
	log, err := os.OpenFile(filepath.Join(dir, "args"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return 97
	}
	fmt.Fprintln(log, strings.Join(args, " "))
	log.Close()
	switch args[0] {
	case "--version":
		fmt.Println("7.8.32-test")
	case "agent":
		if agents, _ := os.ReadFile(filepath.Join(dir, "agents")); len(agents) > 0 {
			fmt.Print(string(agents))
		} else {
			fmt.Println("developer (primary)\nreviewer (primary)")
		}
	case "run":
		session := fmt.Sprintf("ses_%d", os.Getpid())
		for i, arg := range args {
			if arg == "--session" {
				session = args[i+1]
			}
		}
		fmt.Printf(`{"type":"text","timestamp":1,"sessionID":%q,"part":{"type":"text","text":"готово"}}`+"\n", session)
	}
	return 0
}

func TestRun(t *testing.T) {
	root := t.TempDir()
	// ТП: локальный origin с develop и его клон.
	origin, seed, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "seed"), filepath.Join(root, "tp")
	gitFixture(t, root, "init", "--quiet", "--bare", "--template=", origin)
	gitFixture(t, root, "init", "--quiet", "--template=", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ТП\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "initial")
	gitFixture(t, seed, "push", "--quiet", origin, "HEAD:refs/heads/develop")
	gitFixture(t, root, "clone", "--quiet", origin, repo)

	kiloDir := filepath.Join(root, "kilo")
	if err := os.Mkdir(kiloDir, 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestRunKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(kiloDir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KILO_MAN_TEST_KILO", kiloDir)

	const db = "kilo-man.db"
	open := func() *store.Store {
		t.Helper()
		st, err := store.Open(filepath.Join(root, db))
		if err != nil {
			t.Fatalf("store.Open() error = %v", err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	ctx := context.Background()
	reserved, err := open().Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_9", Number: 9,
		Title: "Один слот", Body: "Тело", URL: "https://github.com/example/tp/issues/9"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	task, attempt := reserved.Task.ID, reserved.Attempt.ID
	worktree := filepath.Join(root, "issue-9")
	const branch = "feature/9-single-slot"
	call := func(role, message string) (int, callResult, string) {
		t.Helper()
		args := []string{"run", "--db", filepath.Join(root, db), "--task", strconv.Itoa(int(task)), "--repo", repo,
			"--worktree", worktree, "--branch", branch, "--role", role, "--model", "provider/model",
			"--variant", "high", "--timeout", "1m", "--message", message, "--kilo", filepath.Join(kiloDir, "kilo")}
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		var result callResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil && stdout.Len() > 0 {
			t.Fatalf("invalid result %q: %v", stdout.String(), err)
		}
		return code, result, stderr.String()
	}

	code, developer, stderr := call("developer", "Выполни issue #9")
	if code != 0 || stderr != "" {
		t.Fatalf("run(developer) = %d, stdout = %+v, stderr = %q; want success", code, developer, stderr)
	}
	if developer.State != store.CallStopped || developer.Error != "" || !strings.HasPrefix(developer.Session, "ses_") {
		t.Errorf("developer = %+v; want остановленный вызов с сессией", developer)
	}
	st := open()
	if saved, err := st.Session(ctx, task, "developer"); err != nil || saved.ID != developer.Session {
		t.Errorf("Session(developer) = %+v, %v; want %s", saved, err, developer.Session)
	}
	if workspace, err := st.Workspace(ctx, task); err != nil || workspace.Path != worktree || workspace.Branch != branch {
		t.Errorf("Workspace() = %+v, %v; want %s на %s", workspace, err, worktree, branch)
	}
	if got := gitFixture(t, worktree, "branch", "--show-current"); got != branch {
		t.Errorf("ветка worktree %s; want %s", got, branch)
	}
	if _, err := st.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот не освобождён после вызова: %v", err)
	}
	if content, err := os.ReadFile(developer.Output); err != nil || !strings.Contains(string(content), developer.Session) {
		t.Errorf("полный вывод %s = %q, %v; want сессия %s", developer.Output, content, err, developer.Session)
	}
	invocations, err := os.ReadFile(filepath.Join(kiloDir, "args"))
	if err != nil || !strings.Contains(string(invocations),
		"run --format json --agent developer --model provider/model --variant high --dir "+worktree+" Выполни issue #9\n") {
		t.Errorf("обращения к CLI = %q, %v; want отдельные значения и каталог задачи", invocations, err)
	}

	code, reviewer, stderr := call("reviewer", "Проверь коммит")
	if code != 0 || stderr != "" || reviewer.State != store.CallStopped || reviewer.Session == developer.Session {
		t.Errorf("run(reviewer) = %d, %+v, stderr = %q; want свежая сессия", code, reviewer, stderr)
	}
	if invocations, err := os.ReadFile(filepath.Join(kiloDir, "args")); err != nil || strings.Contains(string(invocations), "--session") {
		t.Errorf("обращения к CLI = %q, %v; want без --session", invocations, err)
	}
	code, again, stderr := call("developer", "Доработка")
	if code != 0 || again.Session != developer.Session {
		t.Errorf("повторный run(developer) = %d, %+v, stderr = %q; want та же сессия %s", code, again, stderr, developer.Session)
	}

	if err := os.WriteFile(filepath.Join(kiloDir, "agents"), []byte("developer (primary)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = call("reviewer", "Проверь коммит")
	if code != 1 || !strings.Contains(stderr, "не предоставляет роль") {
		t.Errorf("run(reviewer) без роли в профиле = %d, stderr = %q; want отказ до запуска", code, stderr)
	}

	gitFixture(t, worktree, "checkout", "--quiet", "-b", "feature/9-other")
	code, _, stderr = call("developer", "Доработка")
	if code != 1 || !strings.Contains(stderr, "фактическая ветка") {
		t.Errorf("run(developer) на другой ветке = %d, stderr = %q; want остановку до правок", code, stderr)
	}
	if got := gitFixture(t, worktree, "branch", "--show-current"); got != "feature/9-other" {
		t.Errorf("ветка %s после отказа; want прежняя", got)
	}

	var stdout, usage bytes.Buffer
	if code := run([]string{"run", "--db", filepath.Join(root, db)}, &stdout, &usage); code != 2 || stdout.Len() != 0 ||
		!strings.Contains(usage.String(), "kilo-man run") {
		t.Errorf("run without parameters = %d, stdout = %q, stderr = %q; want 2 and usage", code, stdout.String(), usage.String())
	}
}

// issueState11 is the request every step of the task of issue 11 begins with: the state of the
// issue, read before anything else, since an issue closed outside the service ends the attempt.
const issueState11 = "GET /repos/example/tp/issues/11"

func TestDispatch(t *testing.T) {
	root := t.TempDir()
	// ТП: локальный origin с develop и его клон.
	origin, seed, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "seed"), filepath.Join(root, "tp")
	gitFixture(t, root, "init", "--quiet", "--bare", "--template=", origin)
	gitFixture(t, root, "init", "--quiet", "--template=", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ТП\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "initial")
	gitFixture(t, seed, "push", "--quiet", origin, "HEAD:refs/heads/develop")
	gitFixture(t, root, "clone", "--quiet", origin, repo)

	kiloDir := filepath.Join(root, "kilo")
	if err := os.Mkdir(kiloDir, 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestRunKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(kiloDir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KILO_MAN_TEST_KILO", kiloDir)

	// GitHub: пока PR нет — 404; по флагу — отказ в доступе.
	var remote struct {
		status int
		paths  []string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.paths = append(remote.paths, r.Method+" "+r.URL.RequestURI())
		if remote.status == 0 {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		w.WriteHeader(remote.status)
		io.WriteString(w, `{"message":"Must have admin rights to Repository."}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db := filepath.Join(root, "kilo-man.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: "I_11", Number: 11,
		Title: "Доработка в том же PR", Body: "## Критерии приёмки\n\n- [ ] КМ сохраняет замечание",
		URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	st.Close()
	task := strconv.Itoa(int(reserved.Task.ID))
	worktree := filepath.Join(root, "issue-11")
	const branch = "feature/11-rework-same-pr"
	const spec = "https://github.com/example/tp/blob/644fba9/docs/spec.md"
	full := []string{"--db", db, "--task", task, "--github", "example/tp", "--repo", repo, "--worktree", worktree,
		"--branch", branch, "--spec", spec, "--checks", "check", "--reviewer", "reviewer-bot", "--model", "provider/model"}
	step := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"dispatch"}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	// runs counts the `kilo run` invocations of the stand-in; before the first one there is no log.
	runs := func() int {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(kiloDir, "args"))
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, call := range strings.Split(string(content), "\n") {
			if strings.HasPrefix(call, "run ") {
				count++
			}
		}
		return count
	}

	// Неполные параметры: код 2, справка, без обращений к GitHub и Kilo CLI.
	without := func(flag string) []string {
		var args []string
		for i := 0; i < len(full); i += 2 {
			if full[i] != flag {
				args = append(args, full[i], full[i+1])
			}
		}
		return args
	}
	for _, args := range [][]string{
		nil,
		without("--task"),
		without("--github"),
		without("--checks"),
		append(append([]string{}, full...), "extra"),
		append(append([]string{}, full...), "--task", "0"),
		append(append([]string{}, full...), "--checks", " , "),
	} {
		code, stdout, stderr := step(args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "kilo-man dispatch") {
			t.Errorf("dispatch(%q) = %d, stdout = %q, stderr = %q; want 2 и справка", args, code, stdout, stderr)
		}
	}
	if len(remote.paths) != 0 || runs() != 0 {
		t.Errorf("неполные параметры дали обращения: GitHub %q, вызовов CLI %d", remote.paths, runs())
	}

	// Первый шаг: выдача developer, PR по ветке ещё нет — ожидание PR.
	code, stdout, stderr := step(append(append([]string{}, full...),
		"--checks", " check , lint,", "--timeout", "1m", "--kilo", filepath.Join(kiloDir, "kilo"))...)
	if code != 0 || stderr != "" {
		t.Fatalf("dispatch() = %d, stdout = %q, stderr = %q; want успех", code, stdout, stderr)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("invalid result %q: %v", stdout, err)
	}
	if result.Stage != store.StageWaitingPR || result.SHA != "" || !strings.Contains(result.Reason, branch) ||
		!strings.Contains(result.Reason, "develop") {
		t.Errorf("result = %+v; want %s без SHA и с причиной о ветке %s", result, store.StageWaitingPR, branch)
	}
	if got := gitFixture(t, worktree, "branch", "--show-current"); got != branch {
		t.Errorf("ветка worktree %s; want %s", got, branch)
	}
	if invocations, err := os.ReadFile(filepath.Join(kiloDir, "args")); err != nil ||
		!strings.Contains(string(invocations), "run --format json --agent developer --model provider/model --dir "+worktree+" Выполни issue #11") {
		t.Errorf("обращения к CLI = %q, %v; want вызов developer с сообщением по issue #11", invocations, err)
	}
	// The step reads the state of the issue first, then looks the pull request up by the base
	// the working branch origin/develop gives: develop.
	want := []string{issueState11,
		"GET /repos/example/tp/pulls?base=develop&head=example%3Afeature%2F11-rework-same-pr&page=1&per_page=100&state=open"}
	if strings.Join(remote.paths, "|") != strings.Join(want, "|") {
		t.Errorf("GitHub = %q; want %q: рабочая ветка origin/develop даёт базу PR develop", remote.paths, want)
	}

	// GitHub отказывает в доступе: прежнее состояние сохраняется, ошибка понятная, выдачи нет.
	remote.status = http.StatusForbidden
	before := runs()
	code, stdout, stderr = step(append(append([]string{}, full...),
		"--kilo", filepath.Join(kiloDir, "kilo"))...)
	if code == 0 || stdout != "" || !strings.Contains(stderr, "доступ к GitHub не разрешён") ||
		!strings.Contains(stderr, "прежнее состояние сохранено") {
		t.Fatalf("dispatch() при отказе GitHub = %d, stdout = %q, stderr = %q; want 1 и понятная ошибка", code, stdout, stderr)
	}
	if runs() != before {
		t.Errorf("после отказа GitHub запущено новых вызовов CLI: %d", runs()-before)
	}
	st, err = store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после шага error = %v", err)
	}
	defer st.Close()
	attempt, err := st.ActiveAttempt(context.Background(), reserved.Task.ID)
	if err != nil || attempt.Stage != store.StageWaitingPR || attempt.Reason != result.Reason {
		t.Errorf("ActiveAttempt() после отказа = %+v, %v; want прежние %s с причиной %q", attempt, err, store.StageWaitingPR, result.Reason)
	}
	var stdoutHelp, stderrHelp bytes.Buffer
	if code := run([]string{"dispatch", "--help"}, &stdoutHelp, &stderrHelp); code != 0 || stdoutHelp.Len() != 0 ||
		!strings.Contains(stderrHelp.String(), "kilo-man dispatch") {
		t.Errorf("dispatch --help = %d, stdout = %q, stderr = %q; want 0 и справка", code, stdoutHelp.String(), stderrHelp.String())
	}
	if !strings.Contains(stderrHelp.String(), "--recover") || !strings.Contains(stderrHelp.String(), "--recheck") {
		t.Errorf("справка dispatch не называет флаги сверки: %q", stderrHelp.String())
	}
}

func TestPrBranchNamesTheBranchWithoutTheRemote(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"origin/develop", "develop"},
		{"develop", "develop"},
		{"origin/e2e/m1", "e2e/m1"},
		{"origin/release/1.0", "release/1.0"},
	} {
		if got := prBranch(tc.base); got != tc.want {
			t.Errorf("prBranch(%q) = %q; want %q", tc.base, got, tc.want)
		}
	}
}

// TestDispatchFindsThePullRequestOfASlashedWorkingBranch runs the first step with a working
// branch whose name has a slash, as e2e/m1 on the stand: Git gets the full reference
// origin/e2e/m1, and the pull request is looked up by the branch e2e/m1. Looked up by the
// reference itself, it is not found, and the attempt waits for a pull request that exists.
func TestDispatchFindsThePullRequestOfASlashedWorkingBranch(t *testing.T) {
	root := t.TempDir()
	const working, task = "e2e/m1", "feature/37-e2e-m1"
	origin, seed, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "seed"), filepath.Join(root, "tp")
	gitFixture(t, root, "init", "--quiet", "--bare", "--template=", origin)
	gitFixture(t, root, "init", "--quiet", "--template=", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ТП\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "initial")
	gitFixture(t, seed, "push", "--quiet", origin, "HEAD:refs/heads/"+working)
	gitFixture(t, root, "clone", "--quiet", origin, repo)

	kiloDir := filepath.Join(root, "kilo")
	if err := os.Mkdir(kiloDir, 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestRunKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(kiloDir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KILO_MAN_TEST_KILO", kiloDir)

	// GitHub: the pull request of the task branch exists with the base e2e/m1 and only with it.
	const headSHA = "bbbb000000000000000000000000000000000000"
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.URL.Path == "/repos/example/tp/pulls" && r.URL.Query().Get("base") == working &&
			r.URL.Query().Get("head") == "example:"+task:
			io.WriteString(w, `[{"number":40,"html_url":"https://github.com/example/tp/pull/40","head":{"ref":"`+task+
				`","sha":"`+headSHA+`"},"base":{"ref":"e2e/m1","sha":"cccc000000000000000000000000000000000000"}}]`)
		case r.URL.Path == "/repos/example/tp/branches/"+working:
			io.WriteString(w, `{"name":"e2e/m1","commit":{"sha":"cccc000000000000000000000000000000000000"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, reserved := reservedTask(t)
	worktree := filepath.Join(root, "issue-9")
	args := []string{"dispatch", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--repo", repo, "--base", "origin/" + working, "--worktree", worktree, "--branch", task,
		"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
		"--reviewer", "reviewer-bot", "--model", "provider/model", "--kilo", filepath.Join(kiloDir, "kilo")}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	var result dispatch.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("dispatch() = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
	}
	// The pull request is found by the branch without the remote: the attempt waits for its checks.
	if code != 0 || stderr.String() != "" || result.Stage != store.StageWaitingPRCI || result.SHA != headSHA ||
		!strings.Contains(result.Reason, "PR #40") {
		t.Errorf("dispatch --base origin/%s = %d, %s, stderr = %q; want %s на %s с PR #40",
			working, code, stdout.String(), stderr.String(), store.StageWaitingPRCI, headSHA)
	}
	if got := gitFixture(t, worktree, "branch", "--show-current"); got != task {
		t.Errorf("ветка worktree %s; want %s", got, task)
	}
	// The state of the issue is read first; then the pull request is found by the branch without
	// the remote, and the head of the working branch is asked for.
	want := issueState9 + "|GET /repos/example/tp/pulls?base=e2e%2Fm1&head=example%3Afeature%2F37-e2e-m1&page=1&per_page=100&state=open|" +
		"GET /repos/example/tp/branches/e2e%2Fm1"
	if strings.Join(paths, "|") != want {
		t.Errorf("GitHub = %q; want %q: база PR — ветка без удалённого хранилища", paths, want)
	}
	if invocations, err := os.ReadFile(filepath.Join(kiloDir, "args")); err != nil ||
		!strings.Contains(string(invocations), "базовая ветка PR: "+working+"\n") ||
		!strings.Contains(string(invocations), "Открой PR в "+working+" ") {
		t.Errorf("обращения к CLI = %q, %v; want базовая ветка PR %s без удалённого хранилища", invocations, err, working)
	}
}

// TestDispatchRecoverAndRecheck runs the flags of the check after a restart through the CLI
// in the local mode: without the flags of the executor the roles run through the local Kilo
// CLI, so the check never confirms the stop: the attempt goes to the human with the label on
// the issue, and nothing is issued. The container mode is TestDispatchRecoverConfirmsTheStopByTheContainer.
func TestDispatchRecoverAndRecheck(t *testing.T) {
	root := t.TempDir()
	// GitHub: the label is added and removed, everything else is refused.
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodDelete || strings.HasSuffix(r.URL.Path, "/labels") {
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, `[{"name":"status:needs-human"}]`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db := filepath.Join(root, "kilo-man.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	first, err := st.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_11", Number: 11,
		Title: "Восстановление", Body: "Тело", URL: "https://github.com/example/tp/issues/11"}, 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	// The restart of the coordinator cut off the first call of the developer.
	if _, err := st.StartCall(ctx, first.Attempt.ID, "developer", "mark-1"); err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	plain, err := st.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_12", Number: 12,
		Title: "Без вызова", Body: "Тело", URL: "https://github.com/example/tp/issues/12"}, 2)
	if err != nil {
		t.Fatalf("Reserve() второй задачи error = %v", err)
	}
	st.Close()

	worktree := filepath.Join(root, "issue-11")
	flags := func(task int64, extra ...string) (int, string, string) {
		t.Helper()
		args := []string{"dispatch", "--db", db, "--task", strconv.FormatInt(task, 10), "--github", "example/tp",
			"--repo", root, "--worktree", worktree, "--branch", "feature/12-recover-after-push",
			"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
			"--reviewer", "reviewer-bot", "--model", "provider/model"}
		var stdout, stderr bytes.Buffer
		code := run(append(args, extra...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	// Kilo CLI is not on the path of the test: an issued role would fail the command.

	// Both flags at once are refused with the usage, before anything is touched.
	if code, out, errText := flags(first.Task.ID, "--recover", "--recheck"); code != 2 || out != "" ||
		!strings.Contains(errText, "не оба вместе") || !strings.Contains(errText, "kilo-man dispatch") {
		t.Errorf("dispatch --recover --recheck = %d, stdout = %q, stderr = %q; want 2 и справка", code, out, errText)
	}
	if len(requests) != 0 {
		t.Errorf("до сверки GitHub получил %q; want без обращений", requests)
	}

	// --recover: the check does not confirm the stop, the task waits for the human with the label.
	code, out, errText := flags(first.Task.ID, "--recover")
	if code != 0 || errText != "" {
		t.Fatalf("dispatch --recover = %d, stdout = %q, stderr = %q; want успех", code, out, errText)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid result %q: %v", out, err)
	}
	if result.Stage != store.StageNeedsHuman || result.SHA != "" ||
		!strings.Contains(result.Reason, "не подтверждена") || !strings.Contains(result.Reason, "нет контейнера") {
		t.Errorf("result = %+v; want needs-human с причиной сверки", result)
	}
	// The check read the state of the issue first, then set the label and read the labels of the
	// issue after it — the other statuses leave: no pull request was looked for.
	if want := issueState11 + "|POST /repos/example/tp/issues/11/labels|GET /repos/example/tp/issues/11/labels?page=1&per_page=100"; len(requests) != 3 ||
		strings.Join(requests, "|") != want {
		t.Errorf("GitHub = %q; want %q", requests, want)
	}
	// A repeated check and the step without a flag change nothing and turn to nobody but for the
	// reading of the state of the issue: no label is set anew, and --recheck turns to nobody at all.
	requests = nil
	for _, extra := range [][]string{nil, {"--recover"}, {"--recheck"}} {
		code, out, errText = flags(first.Task.ID, extra...)
		if code != 0 || errText != "" || !strings.Contains(out, `"stage":"needs-human"`) {
			t.Errorf("dispatch(%q) = %d, stdout = %q, stderr = %q; want needs-human без ошибки", extra, code, out, errText)
		}
	}
	if want := issueState11 + "|" + issueState11; strings.Join(requests, "|") != want {
		t.Errorf("повторные сверки и шаг обратились к GitHub: %q; want только два чтения состояния issue: %q", requests, want)
	}

	// --recheck of a task without a call to check is an error that changes nothing.
	code, out, errText = flags(plain.Task.ID, "--recheck")
	if code != 1 || out != "" || !strings.Contains(errText, "нет вызова без подтверждения остановки") ||
		!strings.Contains(errText, "прежнее состояние сохранено") {
		t.Errorf("dispatch --recheck без вызова = %d, stdout = %q, stderr = %q; want 1 и понятная ошибка", code, out, errText)
	}
}

// TestDispatchShowsTheRepeatsOfTheWaitForASlot leads an attempt to the wait for a free slot
// for the reviewer through the CLI — GitHub shows the passed checks of its HEAD while the only
// slot is held by another task — and reads the same database with the panel: the answer of the
// step, the journal and the card of the task with its history show the stage and the reason
// that names the repeats of the review spent on the HEAD, of the limit of the reworks.
func TestDispatchShowsTheRepeatsOfTheWaitForASlot(t *testing.T) {
	const (
		head   = "bbbb000000000000000000000000000000000000"
		branch = "feature/58-slot-retry-reason"
		spec   = "https://github.com/example/tp/blob/644fba9/docs/spec.md"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/tp/actions/runs":
			io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":1,"event":"pull_request","head_branch":"`+
				branch+`","head_sha":"`+head+`"}]}`)
		case "/repos/example/tp/actions/runs/1/jobs":
			io.WriteString(w, `{"total_count":1,"jobs":[{"id":1,"name":"check","status":"completed","conclusion":"success","html_url":""}]}`)
		case "/repos/example/tp/pulls":
			io.WriteString(w, `[{"number":7,"html_url":"https://github.com/example/tp/pull/7","head":{"ref":"`+branch+
				`","sha":"`+head+`"},"base":{"ref":"develop","sha":"cccc0000"}}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	db := filepath.Join(root, "kilo-man.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_11", Number: 11,
		Title: "Нет свободного слота", Body: "<!-- kilo-man-plan:M2 -->\n\n## Цель\n\nПоказать повторы.",
		URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	// The attempt waits for the checks of the HEAD of its pull request and holds no slot: the
	// calls hold and release the slot themselves.
	if err := st.ReleaseSlot(ctx, attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if err := st.SavePullRequest(ctx, store.PullRequest{AttemptID: attempt, Number: 7, Repo: "example/tp",
		HeadBranch: branch, BaseBranch: "develop", HeadSHA: head, BaseSHA: "cccc0000",
		URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	if _, err := st.SetStage(ctx, attempt, store.StageWaitingPRCI, "открыт PR #7, HEAD "+head, head, 0, ""); err != nil {
		t.Fatalf("SetStage(waiting-pr-ci) error = %v", err)
	}
	// Another task of the same limit of one slot holds the slot.
	if _, err := st.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_12", Number: 12, Title: "Другая задача",
		Body: "Тело", URL: "https://github.com/example/tp/issues/12"}, 1); err != nil {
		t.Fatalf("Reserve() другой задачи error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	task := strconv.Itoa(int(reserved.Task.ID))
	step := func() (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		// Kilo CLI is not on the path of the test: an issued reviewer would fail the command.
		code := run([]string{"dispatch", "--db", db, "--task", task, "--github", "example/tp", "--repo", root,
			"--worktree", filepath.Join(root, "issue-11"), "--branch", branch, "--spec", spec, "--checks", "check",
			"--reviewer", "reviewer-bot", "--model", "provider/model", "--slots", "1"}, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	want := dispatch.Result{Stage: store.StageWaitingReview, Reason: "Нет свободного слота; повторов ревью потрачено 0 из 3",
		SHA: head}
	code, out, errs := step()
	var result dispatch.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil || code != 0 || errs != "" || result != want {
		t.Fatalf("dispatch() при занятом слоте = %d, stdout = %q, stderr = %q; want %+v", code, out, errs, want)
	}
	// A poll finds the slot taken again: the same answer with the same count.
	first := out
	if code, out, errs = step(); code != 0 || errs != "" || out != first {
		t.Errorf("повторный dispatch() = %d, stdout = %q, stderr = %q; want тот же ответ:\n%s", code, out, errs, first)
	}
	// The journal keeps one entry of the wait with the stage, the HEAD and the reason.
	st, err = store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после шага error = %v", err)
	}
	events, err := st.Events(ctx, attempt)
	if err != nil || len(events) != 2 || events[1].Stage != store.StageWaitingReview ||
		events[1].Reason != want.Reason || events[1].SHA != head {
		t.Errorf("Events() = %+v, %v; want две записи, последняя — ожидание слота на %s с причиной %q",
			events, err, head, want.Reason)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// The panel reads the same database: the address of the card answers the embedded document
	// of the application (запись 008) — with the bundle and without the tag of the reload —, and
	// the model of the card names the stage and the reason, as the reason of the attempt and in
	// its history; the application draws the card by it.
	const password = "secret-пароль"
	passwordFile := filepath.Join(root, "web.passwd")
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	auth, err := web.NewAuth("owner", passwordFile)
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	panel := web.Handler(web.New(web.NewSource(db), 1, nil, "owner"), auth)
	get := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.SetBasicAuth("owner", password)
		recorder := httptest.NewRecorder()
		panel.ServeHTTP(recorder, request)
		return recorder
	}
	card := get("/tasks/" + task)
	if body := card.Body.String(); card.Code != http.StatusOK || !strings.HasPrefix(card.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(body, `/assets/main.js`) || !strings.Contains(body, `/assets/main.css`) ||
		strings.Contains(body, `http-equiv="refresh"`) || strings.Contains(body, want.Reason) {
		t.Errorf("GET /tasks/%s = %d; want встроенный документ с бандлом, без автообновления и без данных карточки:\n%s",
			task, card.Code, card.Body.String())
	}
	state := get("/tasks/" + task + "/state.json")
	var shown web.Card
	if err := json.Unmarshal(state.Body.Bytes(), &shown); err != nil || state.Code != http.StatusOK ||
		shown.Stage != store.StageWaitingReview || shown.Reason != want.Reason || shown.SHA != head ||
		len(shown.Events) != 2 || shown.Events[1].Stage != store.StageWaitingReview || shown.Events[1].Reason != want.Reason {
		t.Errorf("GET /tasks/%s/state.json = %d, %s; want карточка в %s на %s с причиной %q у попытки и в истории",
			task, state.Code, state.Body.String(), store.StageWaitingReview, head, want.Reason)
	}
}

func TestAdmit(t *testing.T) {
	// GitHub: открытый PR на B с изменением в коде, issue как при подключении, без запусков CI.
	var remote struct {
		status  int
		paths   []string
		files   string
		commits string
	}
	remote.files = `[{"filename":"cmd/kilo-man/main.go","status":"modified"}]`
	remote.commits = `[]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.paths = append(remote.paths, r.Method+" "+r.URL.RequestURI())
		if remote.status != 0 {
			w.WriteHeader(remote.status)
			io.WriteString(w, `{"message":"Must have admin rights to Repository."}`)
			return
		}
		switch r.URL.Path {
		case "/repos/example/tp":
			io.WriteString(w, `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`)
		case "/repos/example/tp/pulls/7":
			io.WriteString(w, `{"id":1,"node_id":"PR_kwD","number":7,"state":"open","merged":false,"html_url":"https://github.com/example/tp/pull/7","head":{"ref":"feature/11-rework-same-pr","sha":"bbbb0000"},"base":{"ref":"develop","sha":"cccc0000"}}`)
		case "/repos/example/tp/issues/7/comments", "/repos/example/tp/pulls/7/reviews":
			io.WriteString(w, `[]`)
		case "/repos/example/tp/pulls/7/commits":
			io.WriteString(w, remote.commits)
		case "/repos/example/tp/pulls/7/files":
			io.WriteString(w, remote.files)
		case "/repos/example/tp/issues/11":
			io.WriteString(w, `{"id":456,"node_id":"I_11","number":11,"title":"Доработка в том же PR","body":"## Критерии приёмки\n\n- [ ] КМ сохраняет замечание","html_url":"https://github.com/example/tp/issues/11"}`)
		case "/repos/example/tp/actions/runs":
			io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		case "/repos/example/tp/branches/develop":
			io.WriteString(w, `{"name":"develop","commit":{"sha":"cccc0000"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	db := filepath.Join(root, "kilo-man.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R_kgDOB", IssueID: "I_11", Number: 11,
		Title: "Доработка в том же PR", Body: "## Критерии приёмки\n\n- [ ] КМ сохраняет замечание",
		URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	task := strconv.Itoa(int(reserved.Task.ID))
	st.Close()
	full := []string{"--db", db, "--task", task, "--github", "example/tp", "--checks", "check", "--reviewer", "reviewer-bot",
		"--allow", "cmd/kilo-man/"}
	admit := func(args ...string) (int, dispatch.Decision, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"admit"}, args...), &stdout, &stderr)
		var decision dispatch.Decision
		if stdout.Len() > 0 {
			if err := json.Unmarshal(stdout.Bytes(), &decision); err != nil {
				t.Fatalf("invalid decision %q: %v", stdout.String(), err)
			}
		}
		return code, decision, stdout.String(), stderr.String()
	}

	// Неполные параметры: код 2, справка, без обращений к GitHub.
	without := func(flag string) []string {
		var args []string
		for i := 0; i < len(full); i += 2 {
			if full[i] != flag {
				args = append(args, full[i], full[i+1])
			}
		}
		return args
	}
	for _, args := range [][]string{
		nil,
		without("--task"),
		without("--github"),
		without("--checks"),
		without("--reviewer"),
		append(append([]string{}, full...), "extra"),
		append(append([]string{}, full...), "--task", "0"),
		append(append([]string{}, full...), "--checks", " , "),
	} {
		code, _, out, errs := admit(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "kilo-man admit") {
			t.Errorf("admit(%q) = %d, stdout = %q, stderr = %q; want 2 и справка", args, code, out, errs)
		}
	}
	if len(remote.paths) != 0 {
		t.Errorf("неполные параметры дали обращения к GitHub: %q", remote.paths)
	}

	// PR задачи ещё не найден: удержание без HEAD и без обращений к GitHub.
	code, decision, _, errs := admit(full...)
	if code != 0 || errs != "" || decision.Admitted || decision.Expected != "" ||
		!strings.Contains(strings.Join(decision.Reasons, "\n"), "pull request задачи ещё не найден") {
		t.Errorf("admit() без PR = %d, %+v, stderr = %q; want удержание без HEAD", code, decision, errs)
	}
	if len(remote.paths) != 0 {
		t.Errorf("без PR в хранилище обращений к GitHub = %q; want 0", remote.paths)
	}

	// PR найден диспетчером: CI не запускался, вердикта reviewer нет — обе причины в решении.
	st, err = store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if err := st.SavePullRequest(context.Background(), store.PullRequest{AttemptID: reserved.Attempt.ID, Number: 7,
		Repo: "example/tp", HeadBranch: "feature/11-rework-same-pr", BaseBranch: "develop", HeadSHA: "bbbb0000",
		BaseSHA: "cccc0000", URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	st.Close()
	remote.paths = nil
	code, decision, out, errs := admit(full...)
	want := dispatch.Decision{Expected: "bbbb0000", Reasons: []string{
		"обязательный CI на bbbb0000 не успешен: check: отсутствует",
		"независимый PASS reviewer на bbbb0000 отсутствует: комментарий с текстом PASS не считается"}}
	if code != 0 || errs != "" || !reflect.DeepEqual(decision, want) {
		t.Errorf("admit() = %d, %s, stderr = %q; want удержание %+v", code, out, errs, want)
	}
	requests := strings.Join(remote.paths, "\n")
	for _, path := range []string{"GET /repos/example/tp/pulls/7", "GET /repos/example/tp/pulls/7/commits?page=1&per_page=100",
		"GET /repos/example/tp/pulls/7/files?page=1&per_page=100",
		"GET /repos/example/tp/issues/11", "GET /repos/example/tp/branches/develop",
		"GET /repos/example/tp/actions/runs?branch=feature%2F11-rework-same-pr&event=pull_request&head_sha=bbbb0000&page=1&per_page=100"} {
		if !strings.Contains(requests, path) {
			t.Errorf("GitHub = %q; want обращение %q", remote.paths, path)
		}
	}
	if strings.Contains(requests, "POST") {
		t.Errorf("допуск отправил в GitHub: %q; want только чтение", remote.paths)
	}

	// Изменён гейт и файл вне разрешённых путей: причины добавляются к прежним.
	remote.files = `[{"filename":"cmd/kilo-man/main.go"},{"filename":"Makefile"},{"filename":"docs/dev/note.md"}]`
	_, decision, _, errs = admit(full...)
	joined := strings.Join(decision.Reasons, "\n")
	if errs != "" || decision.Admitted || len(decision.Reasons) != 4 ||
		!strings.Contains(joined, "изменение гейтов — решение владельца: Makefile") ||
		!strings.Contains(joined, "файлы вне разрешённых путей: docs/dev/note.md") {
		t.Errorf("admit() с гейтом = %+v, stderr = %q; want четыре причины, в том числе гейт и путь", decision, errs)
	}
	// Второй --allow разрешает каталог заметок: остаётся гейт и прежние причины.
	_, decision, _, errs = admit(append(append([]string{}, full...), "--allow", "docs/dev/")...)
	joined = strings.Join(decision.Reasons, "\n")
	if errs != "" || len(decision.Reasons) != 3 || strings.Contains(joined, "вне разрешённых путей") ||
		!strings.Contains(joined, "изменение гейтов — решение владельца: Makefile") {
		t.Errorf("admit() со вторым --allow = %+v, stderr = %q; want три причины без замечания о пути", decision, errs)
	}

	// Сообщение коммита PR закрывает issue при мерже: причина добавляется к прежним — GitHub
	// закрыл бы issue раньше подтверждения результата.
	remote.files = `[{"filename":"cmd/kilo-man/main.go"}]`
	remote.commits = `[{"sha":"aaaa0000","commit":{"message":"feat: работа"}},{"sha":"bbbb0000","commit":{"message":"fix: замечание\n\nCloses #11"}}]`
	_, decision, _, errs = admit(full...)
	joined = strings.Join(decision.Reasons, "\n")
	if errs != "" || decision.Admitted || len(decision.Reasons) != 3 ||
		!strings.Contains(joined, `ссылка закрытия в PR #7`) || !strings.Contains(joined, `в сообщении коммита 2: "Closes #11"`) {
		t.Errorf("admit() со ссылкой закрытия в коммите = %+v, stderr = %q; want три причины, в том числе ссылка закрытия",
			decision, errs)
	}
	remote.commits = `[]`

	// GitHub отказывает в доступе: решение не выдаётся, ошибка понятная, состояние то же.
	remote.status = http.StatusForbidden
	code, decision, out, errs = admit(full...)
	if code != 1 || out != "" || decision.Admitted || !strings.Contains(errs, "доступ к GitHub не разрешён") ||
		!strings.Contains(errs, "прежнее состояние сохранено") {
		t.Errorf("admit() при отказе GitHub = %d, stdout = %q, stderr = %q; want 1 и понятная ошибка без решения", code, out, errs)
	}
	st, err = store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после отказа error = %v", err)
	}
	defer st.Close()
	attempt, err := st.ActiveAttempt(context.Background(), reserved.Task.ID)
	if err != nil || attempt.Stage != store.StageDeveloping || attempt.Reason != "" || attempt.SHA != "" {
		t.Errorf("ActiveAttempt() после допуска = %+v, %v; want попытка не тронута", attempt, err)
	}
	if events, err := st.Events(context.Background(), reserved.Attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("после допуска в журнале есть записи: %+v, %v", events, err)
	}
}

// TestMergeCommand runs one merge step and the wait for the checks of the push to the working
// branch through the CLI.
func TestMergeCommand(t *testing.T) {
	const (
		head      = "bbbb000000000000000000000000000000000000"
		baseHead  = "cccc000000000000000000000000000000000000"
		mergeSHA  = "dddd000000000000000000000000000000000000"
		branch    = "feature/14-merge-and-target-ci"
		issueBody = "## Критерии приёмки\n\n- [ ] КМ вливает PR и ждёт CI целевой ветки."
	)
	// GitHub: открытый PR на B с изменением в коде, пройденный CI PR и PASS reviewer в базе;
	// CI push в develop появляется по флагу.
	var remote struct {
		status int
		paths  []string
		merges []string
		merged bool
		push   string // "", running или success
		closed bool   // оператор закрыл issue после результата
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.paths = append(remote.paths, r.Method+" "+r.URL.RequestURI())
		if remote.status != 0 {
			w.WriteHeader(remote.status)
			io.WriteString(w, `{"message":"Must have admin rights to Repository."}`)
			return
		}
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
			sent, _ := io.ReadAll(r.Body)
			remote.merges = append(remote.merges, string(sent))
			remote.merged = true
			io.WriteString(w, `{"sha":"`+mergeSHA+`","merged":true,"message":"Pull Request successfully merged"}`)
		case r.URL.Path == "/repos/example/tp":
			io.WriteString(w, `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`)
		case r.URL.Path == "/repos/example/tp/pulls/7":
			state, merged := "open", "false"
			if remote.merged {
				state, merged = "closed", "true"
			}
			io.WriteString(w, `{"id":1,"node_id":"PR_kwD","number":7,"state":"`+state+`","merged":`+merged+
				`,"merge_commit_sha":"`+mergeSHA+`","html_url":"https://github.com/example/tp/pull/7","head":{"ref":"`+
				branch+`","sha":"`+head+`"},"base":{"ref":"develop","sha":"`+baseHead+`"}}`)
		case r.URL.Path == "/repos/example/tp/issues/7/comments", r.URL.Path == "/repos/example/tp/pulls/7/reviews":
			io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/example/tp/pulls/7/commits":
			io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/example/tp/pulls/7/files":
			io.WriteString(w, `[{"filename":"cmd/kilo-man/main.go","status":"modified"}]`)
		case r.URL.Path == "/repos/example/tp/branches/develop":
			io.WriteString(w, `{"name":"develop","commit":{"sha":"`+baseHead+`"}}`)
		case r.URL.Path == "/repos/example/tp/issues/11":
			// State of the issue: open, or closed as completed once the operator closed it.
			state, reason := "open", ""
			if remote.closed {
				state, reason = "closed", `,"state_reason":"completed"`
			}
			io.WriteString(w, `{"id":456,"node_id":"I_11","number":11,"title":"Мерж","body":`+strconv.Quote(issueBody)+
				`,"state":"`+state+`"`+reason+`,"html_url":"https://github.com/example/tp/issues/11"}`)
		case r.URL.Path == "/repos/example/tp/issues/11/events":
			// The history of the issue carries the closing of the operator, after the result.
			if remote.closed {
				io.WriteString(w, `[{"node_id":"CE_1","event":"closed","actor":{"login":"MinistrBob"},"created_at":"`+
					time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}]`)
				return
			}
			io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/example/tp/actions/runs":
			switch {
			case r.URL.Query().Get("event") == "pull_request":
				io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":1,"event":"pull_request","head_branch":"`+branch+
					`","head_sha":"`+head+`"}]}`)
			case remote.push != "":
				io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":2,"event":"push","head_branch":"develop","head_sha":"`+
					mergeSHA+`"}]}`)
			default:
				io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			if remote.push == "running" {
				io.WriteString(w, `{"total_count":1,"jobs":[{"id":1,"run_id":2,"name":"check","status":"in_progress","conclusion":null,"html_url":""}]}`)
				return
			}
			io.WriteString(w, `{"total_count":1,"jobs":[{"id":1,"run_id":1,"name":"check","status":"completed","conclusion":"success","html_url":""}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	db := filepath.Join(root, "kilo-man.db")
	ctx := context.Background()
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_11", Number: 11,
		Title: "Мерж", Body: issueBody, URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	task := strconv.FormatInt(reserved.Task.ID, 10)
	full := []string{"--db", db, "--task", task, "--github", "example/tp", "--checks", "check", "--reviewer", "reviewer-bot",
		"--allow", "cmd/kilo-man/", "--merge-method", "squash"}
	merge := func(args ...string) (int, dispatch.MergeResult, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"merge"}, args...), &stdout, &stderr)
		var result dispatch.MergeResult
		if stdout.Len() > 0 {
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("invalid result %q: %v", stdout.String(), err)
			}
		}
		return code, result, stdout.String(), stderr.String()
	}

	// Неполные параметры: код 2, справка, без обращений к GitHub.
	without := func(flag string) []string {
		var args []string
		for i := 0; i < len(full); i += 2 {
			if full[i] != flag {
				args = append(args, full[i], full[i+1])
			}
		}
		return args
	}
	for _, args := range [][]string{nil, without("--task"), without("--github"), without("--checks"), without("--reviewer"),
		append(append([]string{}, full...), "extra"), append(append([]string{}, full...), "--task", "0")} {
		code, _, out, errs := merge(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "kilo-man merge") {
			t.Errorf("merge(%q) = %d, stdout = %q, stderr = %q; want 2 и справка", args, code, out, errs)
		}
	}
	if len(remote.paths) != 0 {
		t.Errorf("неполные параметры дали обращения к GitHub: %q", remote.paths)
	}

	// Задача ещё не на ревью: шаг мержа не выполняется, состояние то же, без обращений к GitHub.
	code, _, out, errs := merge(full...)
	if code != 1 || out != "" || !strings.Contains(errs, "мерж запрашивается после ревью") ||
		!strings.Contains(errs, "прежнее состояние сохранено") {
		t.Errorf("merge() до ревью = %d, stdout = %q, stderr = %q; want 1 и понятная ошибка", code, out, errs)
	}
	if len(remote.paths) != 0 {
		t.Errorf("до ревью GitHub получил %q; want без обращений", remote.paths)
	}

	// PR задачи проверен: HEAD B, база сохранена, CI PR прошёл, PASS привязан к остановленному вызову reviewer.
	// Слот попытки уже свободен: конец шага команды вернул его, раз ни один вызов не идёт.
	attempt := reserved.Attempt.ID
	if err := st.ReleaseSlot(ctx, attempt); err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if err := st.SavePullRequest(ctx, store.PullRequest{AttemptID: attempt, Number: 7, Repo: "example/tp",
		HeadBranch: branch, BaseBranch: "develop", HeadSHA: head, BaseSHA: baseHead,
		URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	call, err := st.StartCall(ctx, attempt, "reviewer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall(reviewer) error = %v", err)
	}
	call.State = store.CallStopped
	if err := st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if call, err = st.Call(ctx, call.ID); err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if _, err := st.SaveReview(ctx, store.Review{AttemptID: attempt, CallID: call.ID, Number: 7, SHA: head,
		Verdict: dispatch.Pass, CommentID: "IC_1", CommentURL: "https://github.com/example/tp/pull/7#issuecomment-21",
		Author: "reviewer-bot", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveReview() error = %v", err)
	}
	if _, err := st.SetStage(ctx, attempt, store.StageReviewed, "reviewer: PASS на "+head, head, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewed) error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	// База открывается чтением для сверки состояния после шагов.
	if st, err = store.Open(db); err != nil {
		t.Fatalf("store.Open() после подготовки error = %v", err)
	}
	defer st.Close()

	// Один шаг: допуск, запрос с ожидаемым HEAD и методом ТП, коммит мержа, ожидание CI push.
	code, result, out, errs := merge(full...)
	if code != 0 || errs != "" {
		t.Fatalf("merge() = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	if result.Stage != store.StageTargetCI || result.SHA != head || result.Merge != mergeSHA ||
		!strings.HasPrefix(result.Reason, "Ожидание CI в develop на "+mergeSHA) || result.Admission == nil ||
		!result.Admission.Admitted || result.Admission.Expected != head {
		t.Errorf("merge() = %s; want %s на HEAD %s с коммитом мержа %s и допустимым решением",
			out, store.StageTargetCI, head, mergeSHA)
	}
	if want := []string{`{"sha":"` + head + `","merge_method":"squash"}`}; !reflect.DeepEqual(remote.merges, want) {
		t.Errorf("запросы мержа = %q; want %q", remote.merges, want)
	}
	for _, path := range []string{"PUT /repos/example/tp/pulls/7/merge", "GET /repos/example/tp/pulls/7/files?page=1&per_page=100",
		"GET /repos/example/tp/branches/develop",
		"GET /repos/example/tp/actions/runs?branch=develop&event=push&head_sha=" + mergeSHA + "&page=1&per_page=100"} {
		if !strings.Contains(strings.Join(remote.paths, "\n"), path) {
			t.Errorf("GitHub = %q; want обращение %q", remote.paths, path)
		}
	}
	if saved, err := st.ActiveAttempt(ctx, reserved.Task.ID); err != nil || saved.Stage != store.StageTargetCI ||
		saved.MergeSHA != mergeSHA || saved.SHA != head {
		t.Errorf("ActiveAttempt() после шага = %+v, %v; want %s на HEAD %s с коммитом мержа %s",
			saved, err, store.StageTargetCI, head, mergeSHA)
	}

	// GitHub отказывает в доступе: прежнее состояние сохраняется, ошибка понятная.
	remote.status, remote.paths = http.StatusForbidden, nil
	code, _, out, errs = merge(full...)
	if code == 0 || out != "" || !strings.Contains(errs, "доступ к GitHub не разрешён") ||
		!strings.Contains(errs, "прежнее состояние сохранено") {
		t.Errorf("merge() при отказе GitHub = %d, stdout = %q, stderr = %q; want 1 и понятная ошибка", code, out, errs)
	}
	if saved, err := st.ActiveAttempt(ctx, reserved.Task.ID); err != nil || saved.Stage != store.StageTargetCI ||
		saved.MergeSHA != mergeSHA {
		t.Errorf("ActiveAttempt() после отказа = %+v, %v; want прежние %s с коммитом мержа %s",
			saved, err, store.StageTargetCI, mergeSHA)
	}
	remote.status = 0

	// Повторный шаг только наблюдает CI на M: PR уже слит, второго запроса нет.
	remote.paths = nil
	code, result, out, errs = merge(full...)
	if code != 0 || errs != "" || result.Stage != store.StageTargetCI || result.Merge != mergeSHA ||
		result.Admission != nil || strings.Contains(out, `"admission"`) || len(remote.merges) != 1 {
		t.Errorf("повторный merge() = %d, %s, stderr = %q, запросов %d; want ожидание CI без второго запроса и без допуска",
			code, out, errs, len(remote.merges))
	}
	if strings.Contains(strings.Join(remote.paths, "\n"), "PUT") || strings.Contains(strings.Join(remote.paths, "\n"), "/pulls/7/") {
		t.Errorf("повторный шаг обратился к PR или отправил запрос: %q; want только CI целевой ветки", remote.paths)
	}

	// CI push идёт — ожидание; прошёл — результат подтверждён, а задача ждёт закрытия issue после
	// результата: без политики её закрывает оператор, и M сохранён в базе.
	remote.push = "running"
	if _, result, _, errs = merge(full...); errs != "" || result.Stage != store.StageTargetCI ||
		!strings.Contains(result.Reason, "in_progress") {
		t.Errorf("merge() при идущем CI = %+v, stderr = %q; want ожидание с причиной о идущих проверках", result, errs)
	}
	remote.push = "success"
	if _, result, _, errs = merge(full...); errs != "" || result.Stage != store.StageClosing || result.Merge != mergeSHA ||
		result.SHA != head || !strings.HasPrefix(result.Reason, "результат подтверждён: CI целевой ветки в develop на "+mergeSHA) ||
		!strings.Contains(result.Cause, "issue #11 ещё не закрыта") {
		t.Errorf("merge() после успеха CI = %+v, stderr = %q; want %s с коммитом мержа %s: задача не выполнена до закрытия issue",
			result, errs, store.StageClosing, mergeSHA)
	}
	if confirmed, err := st.Confirmed(ctx, reserved.Task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() после успеха CI = %v, %v; want false: закрытие issue ещё не подтверждено", confirmed, err)
	}

	if strings.Contains(strings.Join(remote.paths, "\n"), "PATCH") {
		t.Errorf("без политики КМ закрыл issue сам: %q; want только чтение", remote.paths)
	}

	// Оператор закрыл issue после результата: событие закрытия завершает задачу.
	remote.closed = true
	if _, result, _, errs = merge(full...); errs != "" || result.Stage != store.StageDone ||
		result.Merge != mergeSHA || result.SHA != head ||
		!strings.HasPrefix(result.Reason, "issue #11 закрыта после результата на "+mergeSHA+": событие CE_1 в ") {
		t.Errorf("merge() после закрытия issue = %+v, stderr = %q; want %s по событию закрытия", result, errs, store.StageDone)
	}
	if confirmed, err := st.Confirmed(ctx, reserved.Task.ID); err != nil || !confirmed {
		t.Errorf("Confirmed() после закрытия issue = %v, %v; want true", confirmed, err)
	}
	if saved, err := st.Closure(ctx, attempt); err != nil || saved.MergeSHA != mergeSHA || saved.EventID != "CE_1" ||
		saved.ClosedBy != "MinistrBob" || !saved.AskedAt.IsZero() {
		t.Errorf("Closure() = %+v, %v; want результат на %s подтверждён событием CE_1 без запроса КМ", saved, err, mergeSHA)
	}

	// Неизвестный метод мержа отклоняется до обращений к GitHub.
	remote.paths = nil
	if code, _, out, errs = merge(append(append([]string{}, full...), "--merge-method", "force")...); code != 1 || out != "" ||
		!strings.Contains(errs, "метод мержа") || len(remote.paths) != 0 {
		t.Errorf("merge(--merge-method force) = %d, stdout = %q, stderr = %q, GitHub = %q; want 1 без обращений",
			code, out, errs, remote.paths)
	}
	var stdoutHelp, stderrHelp bytes.Buffer
	if code := run([]string{"merge", "--help"}, &stdoutHelp, &stderrHelp); code != 0 || stdoutHelp.Len() != 0 ||
		!strings.Contains(stderrHelp.String(), "kilo-man merge") {
		t.Errorf("merge --help = %d, stdout = %q, stderr = %q; want 0 и справка", code, stdoutHelp.String(), stderrHelp.String())
	}
}

// policyOfTheProject is the policy of the registered project of the tests: the manual
// defaults with the settings of the target project.
const policyOfTheProject = `{
	"repo": "example/tp",
	"branches": {"working": "origin/develop", "release": "main"},
	"checks": [{"source": "github-actions", "name": "check"}],
	"paths": ["cmd/kilo-man/"],
	"reviewer": "reviewer-bot"
}`

// withPolicy changes one place of the policy of the project.
func withPolicy(old, new string) string {
	return strings.Replace(policyOfTheProject, old, new, 1)
}

// registeredProject writes the policy of the project under root, prepares the database under
// root with the registration of the project and one reserved task of it, and returns the
// database, the identifier of the task and the path of the policy.
func registeredProject(t *testing.T, root, content string) (string, int64, string) {
	t.Helper()
	policyPath := filepath.Join(root, "policy.json")
	if err := os.WriteFile(policyPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "kilo-man.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	if _, err := st.RegisterProject(ctx, store.Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: policyPath}); err != nil {
		t.Fatalf("RegisterProject() error = %v", err)
	}
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_11", Number: 11, Title: "Политика",
		Body: "## Критерии приёмки", URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return db, reserved.Task.ID, policyPath
}

// attemptOf reads the active attempt of the task from the database.
func attemptOf(t *testing.T, db string, task int64) store.Attempt {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	defer st.Close()
	attempt, err := st.ActiveAttempt(context.Background(), task)
	if err != nil {
		t.Fatalf("ActiveAttempt() error = %v", err)
	}
	return attempt
}

// projectClone creates a local target project — a bare origin with develop and its clone —
// and the stand-in of the Kilo CLI that TestRunKiloCLI serves; it returns the clone and the
// directory of the stand-in.
func projectClone(t *testing.T, root string) (string, string) {
	t.Helper()
	origin, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	repo, kiloDir := filepath.Join(root, "tp"), filepath.Join(root, "kilo")
	gitFixture(t, root, "init", "--quiet", "--bare", "--template=", origin)
	gitFixture(t, root, "init", "--quiet", "--template=", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ТП\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "initial")
	gitFixture(t, seed, "push", "--quiet", origin, "HEAD:refs/heads/develop")
	gitFixture(t, root, "clone", "--quiet", origin, repo)
	if err := os.Mkdir(kiloDir, 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestRunKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(kiloDir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KILO_MAN_TEST_KILO", kiloDir)
	return repo, kiloDir
}

// TestConnectRegistersTheProjectWithItsPolicy connects a target project into the database of
// an installation of M1: the new build opens the database, the registration keeps the
// identity of the repository and the path of the policy, and the policy that was read has the
// manual defaults — automation off, every flag of the human on. A policy that cannot be used
// or belongs to another project stops the connection before GitHub is asked.
func TestConnectRegistersTheProjectWithItsPolicy(t *testing.T) {
	const repository = `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`
	const issue = `{"id":456,"node_id":"I_kwD","number":7,"title":"M2-01","body":"Подключить","html_url":"https://github.com/example/tp/issues/7"}`
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.HasSuffix(r.URL.Path, "/issues/7") {
			io.WriteString(w, issue)
			return
		}
		io.WriteString(w, repository)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	repo := filepath.Join(root, "tp")
	const path = "docs/spec.md"
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "init", "--quiet", "--template=")
	if err := os.WriteFile(filepath.Join(repo, path), []byte("# ТЗ\n\nПервая версия.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "add", "--all")
	gitFixture(t, repo, "commit", "--quiet", "-m", "accepted spec")
	accepted := gitFixture(t, repo, "rev-parse", "HEAD")
	policyPath := filepath.Join(root, "policy.json")
	if err := os.WriteFile(policyPath, []byte(policyOfTheProject), 0644); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "km.sqlite")

	// Установка M1: база с задачей и без проектов и записи миграций.
	legacy, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if _, err := legacy.Reserve(context.Background(), github.Issue{RepoID: "R_kgDOB", IssueID: "I_3", Number: 3,
		Title: "Прежняя", Body: "Тело", URL: "https://github.com/example/tp/issues/3"}, 1); err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	legacy.Close()
	raw, err := sql.Open("sqlite", "file:"+db+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open the database of M1: %v", err)
	}
	for _, table := range []string{"projects", "schema_migrations"} {
		if _, err := raw.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	raw.Close()

	connect := func(extra ...string) (int, string, string) {
		t.Helper()
		args := []string{"connect", "--repo", repo, "--path", path, "--ref", accepted, "--accepted", accepted,
			"--github", "example/tp", "--issue", "7"}
		var stdout, stderr bytes.Buffer
		code := run(append(args, extra...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// Подключение после обновлении M1: база открыта новой сборкой, ТП зарегистрирован, политика
	// прочитана с ручными значениями — фоновая выдача выключена, все флаги человека включены.
	code, out, errs := connect("--db", db, "--policy", policyPath)
	if code != 0 || errs != "" {
		t.Fatalf("connect(--db, --policy) = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	var result connectResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid result %q: %v", out, err)
	}
	if result.Project == nil || result.Project.ID != 1 || result.Project.RepoID != "R_kgDOB" ||
		result.Project.Name != "example/tp" || result.Project.PolicyPath != policyPath || result.Project.CreatedAt.IsZero() {
		t.Errorf("project = %+v; want регистрация с идентичностью репозитория и путём к политике", result.Project)
	}
	if result.Policy == nil || result.Policy.Path != policyPath || result.Policy.Automation || result.Policy.AppChecks ||
		len(result.Policy.Human) != len(policy.HumanFlags) || len(result.Policy.Version) != 64 {
		t.Errorf("policy = %+v; want политика файла с automation = false, всеми флагами и версией", result.Policy)
	}
	for _, flag := range policy.HumanFlags {
		if result.Policy != nil && !result.Policy.Human[flag] {
			t.Errorf("human.%s = false после подключения; want true", flag)
		}
	}
	if calls != 2 {
		t.Errorf("GitHub calls = %d; want 2 (repository and issue)", calls)
	}
	updated, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после подключения error = %v", err)
	}
	ctx := context.Background()
	if project, err := updated.Project(ctx, "R_kgDOB"); err != nil || project != *result.Project {
		t.Errorf("Project() = %+v, %v; want %+v", project, err, result.Project)
	}
	if applied, err := updated.Migrations(ctx); err != nil || len(applied) != 8 {
		t.Errorf("Migrations() после обновления = %+v, %v; want восемь записанных миграций", applied, err)
	}
	if tasks, err := updated.Tasks(ctx); err != nil || len(tasks) != 1 || tasks[0].Number != 3 {
		t.Errorf("Tasks() = %+v, %v; want прежняя задача M1", tasks, err)
	}
	updated.Close()

	// Повторное подключение с другим файлом политики обновляет путь регистрации.
	other := filepath.Join(root, "second.json")
	if err := os.WriteFile(other, []byte(policyOfTheProject), 0644); err != nil {
		t.Fatal(err)
	}
	if code, out, errs = connect("--db", db, "--policy", other); code != 0 || errs != "" {
		t.Fatalf("connect() повторно = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Project == nil ||
		result.Project.PolicyPath != other || result.Project.ID != 1 {
		t.Errorf("connect() повторно = %s; want регистрация 1 с путём %s", out, other)
	}

	// Политика другого ТП, с неизвестным ключом или недоступная останавливает подключение до GitHub.
	for _, tc := range []struct {
		name, content, want string
	}{
		{"another project", withPolicy(`"repo": "example/tp"`, `"repo": "example/other"`), "относится к ТП example/other"},
		{"unknown key", withPolicy(`"repo"`, `"lable": "status:ready", "repo"`), `неизвестный ключ "lable"`},
		{"wrong type", withPolicy(`"repo"`, `"automation": "no", "repo"`), "ключ automation: ожидается логическое значение"},
		{"unimplemented function", withPolicy(`"repo"`, `"automation": true, "repo"`), "фоновая выдача включается ключом agent.automation"},
		{"check of an application while their observation is off",
			withPolicy(`"name": "check"}]`, `"name": "check"}, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`),
			"ключ app_checks: учёт проверок приложений выключен"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(root, "refused.json")
			if err := os.WriteFile(path, []byte(tc.content), 0644); err != nil {
				t.Fatal(err)
			}
			calls = 0
			code, out, errs = connect("--db", db, "--policy", path)
			if code != 1 || out != "" || !strings.Contains(errs, path) || !strings.Contains(errs, tc.want) || calls != 0 {
				t.Errorf("connect() = %d, stdout = %q, stderr = %q, GitHub calls = %d; want 1 с путём и %q до GitHub",
					code, out, errs, calls, tc.want)
			}
		})
	}
	absent := filepath.Join(root, "absent.json")
	calls = 0
	if code, out, errs = connect("--db", db, "--policy", absent); code != 1 || out != "" ||
		!strings.Contains(errs, absent) || !strings.Contains(errs, "недоступна") || calls != 0 {
		t.Errorf("connect() без файла политики = %d, stdout = %q, stderr = %q, GitHub calls = %d; want 1 с путём и причиной",
			code, out, errs, calls)
	}
	for _, extra := range [][]string{{"--db", db}, {"--policy", policyPath}} {
		if code, out, errs = connect(extra...); code != 2 || out != "" || !strings.Contains(errs, "kilo-man connect") {
			t.Errorf("connect(%q) = %d, stdout = %q, stderr = %q; want 2 и справку", extra, code, out, errs)
		}
	}
}

// TestRegisteredProjectTakesTheTrustedParametersFromThePolicy runs the commands of the
// dispatcher for the task of a registered project: the repository, the working branch, the
// checks, the reviewer and the allowed paths come from the policy; an argument that repeats
// them is accepted, an argument that names another value refuses the command before anything
// is touched and leaves the state as it was.
func TestRegisteredProjectTakesTheTrustedParametersFromThePolicy(t *testing.T) {
	root := t.TempDir()
	repo, kiloDir := projectClone(t, root)
	const head = "bbbb000000000000000000000000000000000000"
	var remote struct {
		requests []string
		files    string
	}
	remote.files = `[{"filename":"cmd/kilo-man/main.go","status":"modified"}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.requests = append(remote.requests, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/repos/example/tp":
			io.WriteString(w, `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`)
		case "/repos/example/tp/pulls/7":
			io.WriteString(w, `{"id":1,"node_id":"PR_kwD","number":7,"state":"open","merged":false,"html_url":"https://github.com/example/tp/pull/7","head":{"ref":"feature/11-with-policy","sha":"`+head+`"},"base":{"ref":"develop","sha":"cccc0000"}}`)
		case "/repos/example/tp/issues/7/comments", "/repos/example/tp/pulls/7/reviews":
			io.WriteString(w, `[]`)
		case "/repos/example/tp/pulls/7/commits":
			io.WriteString(w, `[]`)
		case "/repos/example/tp/pulls/7/files":
			io.WriteString(w, remote.files)
		case "/repos/example/tp/issues/11":
			io.WriteString(w, `{"id":456,"node_id":"I_11","number":11,"title":"Политика","body":"## Критерии приёмки","html_url":"https://github.com/example/tp/issues/11"}`)
		case "/repos/example/tp/actions/runs":
			io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		case "/repos/example/tp/branches/develop":
			io.WriteString(w, `{"name":"develop","commit":{"sha":"cccc0000"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, task, policyPath := registeredProject(t, root, policyOfTheProject)
	id := strconv.FormatInt(task, 10)
	worktree := filepath.Join(root, "issue-11")
	const branch = "feature/11-with-policy"
	command := func(name string, args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(append([]string{name, "--db", db, "--task", id}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	step := func(args ...string) (int, string, string) {
		t.Helper()
		return command("dispatch", append([]string{"--repo", repo, "--worktree", worktree, "--branch", branch,
			"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--model", "provider/model",
			"--kilo", filepath.Join(kiloDir, "kilo")}, args...)...)
	}
	// runs counts the `kilo run` invocations of the stand-in; before the first one there is no log.
	runs := func() int {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(kiloDir, "args"))
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, call := range strings.Split(string(content), "\n") {
			if strings.HasPrefix(call, "run ") {
				count++
			}
		}
		return count
	}
	refused := func(code int, out, errs, flag string) {
		t.Helper()
		if code != 1 || out != "" || !strings.Contains(errs, "Команда отклонена, состояние не изменено") ||
			!strings.Contains(errs, "аргумент "+flag+" ") || !strings.Contains(errs, policyPath) {
			t.Errorf("команда = %d, stdout = %q, stderr = %q; want 1 с отказом по аргументу %s и путём политики", code, out, errs, flag)
		}
	}

	// Доверенные параметры опущены: они взяты из политики — базой PR стала рабочая ветка политики.
	code, out, errs := step()
	if code != 0 || errs != "" {
		t.Fatalf("dispatch() = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	var result dispatch.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid result %q: %v", out, err)
	}
	if result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "develop") {
		t.Errorf("dispatch() = %+v; want %s с рабочей веткой из политики", result, store.StageWaitingPR)
	}
	// The step reads the state of the issue in the repository of the policy first, then looks the
	// pull request up with the base the working branch of the policy gives.
	want := issueState11 + "|GET /repos/example/tp/pulls?base=develop&head=example%3Afeature%2F11-with-policy&page=1&per_page=100&state=open"
	if strings.Join(remote.requests, "|") != want {
		t.Errorf("GitHub = %q; want %q: репозиторий и рабочая ветка из политики", remote.requests, want)
	}
	before, issued := attemptOf(t, db, task), runs()

	// Аргументы, повторяющие политику в другой форме, принимаются.
	remote.requests = nil
	if code, out, errs = step("--github", "Example/TP", "--checks", "check", "--reviewer", "reviewer-bot", "--base", "develop"); code != 0 || errs != "" {
		t.Fatalf("dispatch() с совпадающими аргументами = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	if strings.Join(remote.requests, "|") != want {
		t.Errorf("GitHub = %q; want %q", remote.requests, want)
	}

	// Расходящийся аргумент отклоняет команду до GitHub и Kilo CLI; состояние то же.
	for _, args := range [][]string{{"--checks", "lint"}, {"--github", "other/tp"}, {"--reviewer", "someone"},
		{"--base", "origin/main"}} {
		remote.requests = nil
		code, out, errs = step(args...)
		refused(code, out, errs, args[0])
		if len(remote.requests) != 0 || runs() != issued {
			t.Errorf("dispatch(%q) обратился к GitHub %q или запустил %d вызовов; want без обращений и %d", args, remote.requests, runs(), issued)
		}
	}
	if after := attemptOf(t, db, task); after.Stage != before.Stage || after.Reason != before.Reason {
		t.Errorf("попытка = %+v; want прежняя %+v", after, before)
	}

	// Допуск без аргументов: обязательная проверка и разрешённые пути — из политики.
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	if err := st.SavePullRequest(ctx, store.PullRequest{AttemptID: before.ID, Number: 7, Repo: "example/tp",
		HeadBranch: branch, BaseBranch: "develop", HeadSHA: head, BaseSHA: "cccc0000",
		URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	st.Close()
	remote.files = `[{"filename":"docs/dev/note.md"},{"filename":"Makefile"}]`
	code, out, errs = command("admit")
	var decision dispatch.Decision
	if err := json.Unmarshal([]byte(out), &decision); err != nil {
		t.Fatalf("admit() = %d, stdout = %q, stderr = %q; want JSON решения", code, out, errs)
	}
	joined := strings.Join(decision.Reasons, "\n")
	if code != 0 || errs != "" || decision.Admitted || decision.Expected != head ||
		!strings.Contains(joined, "обязательный CI на "+head+" не успешен: check: отсутствует") ||
		!strings.Contains(joined, "файлы вне разрешённых путей: docs/dev/note.md") {
		t.Errorf("admit() = %d, %s, stderr = %q; want удержание с проверкой и путями из политики", code, out, errs)
	}
	remote.requests = nil
	if code, out, errs = command("admit", "--allow", "docs/"); code != 1 || out != "" ||
		!strings.Contains(errs, "аргумент --allow ") || !strings.Contains(errs, policyPath) || len(remote.requests) != 0 {
		t.Errorf("admit --allow docs/ = %d, stdout = %q, stderr = %q, GitHub = %q; want отказ до GitHub", code, out, errs, remote.requests)
	}
	// Шаг мержа с расходящимися аргументами отклоняется так же.
	for _, args := range [][]string{{"--allow", "docs/"}, {"--checks", "lint"}} {
		remote.requests = nil
		code, out, errs = command("merge", args...)
		refused(code, out, errs, args[0])
		if len(remote.requests) != 0 {
			t.Errorf("merge(%q) обратился к GitHub: %q; want без обращений", args, remote.requests)
		}
	}

	// Прямой вызов роли: рабочая ветка из политики; другая отклоняется до назначения worktree.
	code, out, errs = command("run", "--repo", repo, "--worktree", filepath.Join(root, "other"), "--branch", "feature/11-other",
		"--role", "developer", "--model", "provider/model", "--message", "Выполни issue #11", "--base", "origin/main",
		"--kilo", filepath.Join(kiloDir, "kilo"))
	refused(code, out, errs, "--base")
	if workspace, err := store.Open(db); err != nil {
		t.Fatalf("store.Open() error = %v", err)
	} else {
		defer workspace.Close()
		if got, err := workspace.Workspace(ctx, task); err != nil || got.Path != worktree || got.Branch != branch {
			t.Errorf("Workspace() = %+v, %v; want прежние %s на %s", got, err, worktree, branch)
		}
	}

	// Параметр, которого в политике нет, обязателен и для зарегистрированного ТП.
	if code, out, errs = command("dispatch", "--worktree", worktree, "--branch", branch); code != 2 || out != "" ||
		!strings.Contains(errs, "зарегистрированный ТП берёт из своей политики") || !strings.Contains(errs, "kilo-man dispatch") {
		t.Errorf("dispatch() без --repo = %d, stdout = %q, stderr = %q; want 2 и справку", code, out, errs)
	}
}

// TestRegisteredProjectObservesTheCheckOfAnApplicationFromThePolicy leads the admission of a
// task of a registered project through both values of the key app_checks. While the key is
// off, the policy lists the job of Actions alone: the command asks GitHub for the workflow
// runs and their jobs only, as in M2-01. With the key on, the policy requires a check of an
// application next to the job: the command asks GitHub for the check runs and the commit
// statuses of the commit too, and holds the merge by the name of the check nobody reported
// while the job of Actions passed. The policy binds the check to the application: a check run
// of the same name of another application and of Actions and a status of the same context of a
// person and of Actions leave the hold. A report of the application takes it away.
func TestRegisteredProjectObservesTheCheckOfAnApplicationFromThePolicy(t *testing.T) {
	root := t.TempDir()
	const head = "bbbb000000000000000000000000000000000000"
	var remote struct {
		requests  []string
		checkRuns string
		statuses  string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.requests = append(remote.requests, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/repos/example/tp":
			io.WriteString(w, `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`)
		case "/repos/example/tp/pulls/7":
			io.WriteString(w, `{"id":1,"node_id":"PR_kwD","number":7,"state":"open","merged":false,"html_url":"https://github.com/example/tp/pull/7","head":{"ref":"feature/11-with-policy","sha":"`+head+`"},"base":{"ref":"develop","sha":"cccc0000"}}`)
		case "/repos/example/tp/issues/7/comments", "/repos/example/tp/pulls/7/reviews":
			io.WriteString(w, `[]`)
		case "/repos/example/tp/pulls/7/commits":
			io.WriteString(w, `[]`)
		case "/repos/example/tp/pulls/7/files":
			io.WriteString(w, `[{"filename":"cmd/kilo-man/main.go","status":"modified"}]`)
		case "/repos/example/tp/issues/11":
			io.WriteString(w, `{"id":456,"node_id":"I_11","number":11,"title":"Политика","body":"## Критерии приёмки","html_url":"https://github.com/example/tp/issues/11"}`)
		case "/repos/example/tp/actions/runs":
			io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":1,"event":"pull_request","head_branch":"feature/11-with-policy","head_sha":"`+head+`"}]}`)
		case "/repos/example/tp/actions/runs/1/jobs":
			io.WriteString(w, `{"total_count":1,"jobs":[{"id":1,"name":"check","status":"completed","conclusion":"success","html_url":"https://github.com/example/tp/actions/runs/1/job/1"}]}`)
		case "/repos/example/tp/commits/" + head + "/check-runs":
			io.WriteString(w, remote.checkRuns)
		case "/repos/example/tp/commits/" + head + "/statuses":
			io.WriteString(w, remote.statuses)
		case "/repos/example/tp/branches/develop":
			io.WriteString(w, `{"name":"develop","commit":{"sha":"cccc0000"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, task, policyPath := registeredProject(t, root, withPolicy(`"repo"`, `"app_checks": false, "repo"`))
	id := strconv.FormatInt(task, 10)
	before := attemptOf(t, db, task)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if err := st.SavePullRequest(context.Background(), store.PullRequest{AttemptID: before.ID, Number: 7, Repo: "example/tp",
		HeadBranch: "feature/11-with-policy", BaseBranch: "develop", HeadSHA: head, BaseSHA: "cccc0000",
		URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	admit := func() dispatch.Decision {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run([]string{"admit", "--db", db, "--task", id}, &stdout, &stderr); code != 0 {
			t.Fatalf("admit() = %d, stdout = %q, stderr = %q; want JSON решения", code, stdout.String(), stderr.String())
		}
		var decision dispatch.Decision
		if err := json.Unmarshal(stdout.Bytes(), &decision); err != nil {
			t.Fatalf("invalid decision %q: %v", stdout.String(), err)
		}
		return decision
	}
	// held returns the reason of the hold about the required CI, or empty when the CI passed.
	held := func(decision dispatch.Decision) string {
		t.Helper()
		for _, reason := range decision.Reasons {
			if strings.HasPrefix(reason, "обязательный CI на ") {
				return reason
			}
		}
		return ""
	}

	// ciRequests returns the requests of the observation of the CI, without the other requests
	// of the admission.
	ciRequests := func() string {
		t.Helper()
		var ci []string
		for _, request := range remote.requests {
			if strings.Contains(request, "/actions/runs") || strings.Contains(request, "/commits/") {
				ci = append(ci, request)
			}
		}
		return strings.Join(ci, "|")
	}

	// Ключ app_checks выключен, в списке только задание Actions: как в M2-01 — запуски и их
	// задания, без check runs и commit statuses; задание прошло, ожидания обязательного CI нет.
	remote.checkRuns = `{"total_count":0,"check_runs":[]}`
	remote.statuses = `[]`
	if reason := held(admit()); reason != "" {
		t.Errorf("причина об удержании = %q; want задание Actions засчитано без проверок приложений", reason)
	}
	if got := ciRequests(); got != "GET /repos/example/tp/actions/runs?branch=feature%2F11-with-policy&event=pull_request&head_sha="+head+"&page=1&per_page=100|"+
		"GET /repos/example/tp/actions/runs/1/jobs?page=1&per_page=100" {
		t.Errorf("GitHub CI = %q; want запуски и задания Actions без check runs и статусов", got)
	}
	remote.requests = nil

	// Ключ включён, проверка закреплена за приложением: команда перечитывает политику.
	turnedOn := withPolicy(`"repo"`, `"app_checks": true, "repo"`)
	turnedOn = strings.Replace(turnedOn, `"name": "check"}]`, `"name": "check"}, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`, 1)
	if err := os.WriteFile(policyPath, []byte(turnedOn), 0644); err != nil {
		t.Fatal(err)
	}

	// Задание Actions прошло, проверку приложения никто не отчитал: ожидание по её имени.
	remote.checkRuns = `{"total_count":0,"check_runs":[]}`
	remote.statuses = `[]`
	if reason := held(admit()); !strings.Contains(reason, "GitGuardian: отсутствует") || strings.Contains(reason, "check:") {
		t.Errorf("причина об удержании = %q; want ожидание GitGuardian без ожидания check", reason)
	}
	want := "GET /repos/example/tp/actions/runs?branch=feature%2F11-with-policy&event=pull_request&head_sha=" + head + "&page=1&per_page=100|" +
		"GET /repos/example/tp/actions/runs/1/jobs?page=1&per_page=100|" +
		"GET /repos/example/tp/commits/" + head + "/check-runs?page=1&per_page=100|" +
		"GET /repos/example/tp/commits/" + head + "/statuses?page=1&per_page=100"
	if got := ciRequests(); got != want {
		t.Errorf("GitHub CI = %q; want %q: запуски Actions, затем check runs и commit statuses коммита", got, want)
	}

	// Одноимённые отчёты не приложения политики — check run другого приложения и задание Actions,
	// commit status пользователя и Actions — проверкой не являются: ожидание сохраняется.
	remote.checkRuns = `{"total_count":2,"check_runs":[` +
		`{"id":1,"name":"GitGuardian","head_sha":"` + head + `","status":"completed","conclusion":"success","html_url":"https://github.com/example/tp/runs/1","app":{"slug":"codecov"}},` +
		`{"id":2,"name":"GitGuardian","head_sha":"` + head + `","status":"completed","conclusion":"success","html_url":"https://github.com/example/tp/actions/runs/1/job/2","app":{"slug":"github-actions"}}]}`
	remote.statuses = `[{"id":1,"state":"success","context":"GitGuardian","target_url":"https://app.example/status/1","creator":{"login":"octocat","type":"User"}},` +
		`{"id":2,"state":"success","context":"GitGuardian","target_url":"https://github.com/example/tp/actions/runs/1","creator":{"login":"github-actions[bot]","type":"Bot"}}]`
	if reason := held(admit()); !strings.Contains(reason, "GitGuardian: отсутствует") || strings.Contains(reason, "check:") {
		t.Errorf("причина об удержании = %q; want ожидание GitGuardian: отчёты других приложений и Actions не считаются", reason)
	}

	// Check run приложения прошёл: ожидания обязательного CI больше нет.
	remote.checkRuns = `{"total_count":1,"check_runs":[{"id":1,"name":"GitGuardian","head_sha":"` + head + `","status":"completed","conclusion":"success","html_url":"https://github.com/example/tp/runs/1","app":{"slug":"gitguardian"}}]}`
	remote.statuses = `[]`
	if reason := held(admit()); reason != "" {
		t.Errorf("причина об удержании = %q; want проверка приложения засчитана", reason)
	}

	// Commit status приложения — от его ботовской учётной записи — засчитывается как check run.
	remote.checkRuns = `{"total_count":0,"check_runs":[]}`
	remote.statuses = `[{"id":1,"state":"success","context":"GitGuardian","target_url":"https://app.example/status/1","creator":{"login":"gitguardian[bot]","type":"Bot"}}]`
	if reason := held(admit()); reason != "" {
		t.Errorf("причина об удержании = %q; want commit status приложения засчитан", reason)
	}
}

// TestPolicyThatCannotBeUsedBlocksTheNewActionsOfTheProject covers the policy of a
// registered project that cannot be used — an unknown key, a value of the wrong type, a
// function that is not implemented, a file that is gone or a policy of another project: the
// new actions of the project are refused with the path and the cause before anything is
// touched. A task of a repository that is not registered gets no mode without a policy once
// the installation has a registered project.
func TestPolicyThatCannotBeUsedBlocksTheNewActionsOfTheProject(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	db, task, policyPath := registeredProject(t, root, policyOfTheProject)
	command := func(name string, id int64, args ...string) (int, string, string) {
		t.Helper()
		arguments := []string{name, "--db", db, "--task", strconv.FormatInt(id, 10)}
		if name == "dispatch" {
			arguments = append(arguments, "--repo", "tp", "--worktree", filepath.Join(root, "issue-11"),
				"--branch", "feature/11", "--spec", "spec", "--model", "provider/model")
		}
		var stdout, stderr bytes.Buffer
		code := run(append(arguments, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	before := attemptOf(t, db, task)
	for _, tc := range []struct {
		name, content, want string
	}{
		{"unknown key", withPolicy(`"repo"`, `"lable": "status:ready", "repo"`), `неизвестный ключ "lable"`},
		{"wrong type", withPolicy(`"repo"`, `"automation": "no", "repo"`), "ключ automation: ожидается логическое значение"},
		{"unimplemented function", withPolicy(`"repo"`, `"human": {"spec": false}, "repo"`),
			"ключ human.spec: собственное решение КМ"},
		{"check of an application while their observation is off",
			withPolicy(`"name": "check"}]`, `"name": "check"}, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`),
			`ключ app_checks: учёт проверок приложений выключен, а в списке есть проверка "GitGuardian"`},
		{"app_checks of the wrong type", withPolicy(`"repo"`, `"app_checks": "yes", "repo"`), "ключ app_checks: ожидается логическое значение"},
		{"another project", withPolicy(`"repo": "example/tp"`, `"repo": "example/other"`), "относится к ТП example/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(policyPath, []byte(tc.content), 0644); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"dispatch", "admit", "merge"} {
				requests = 0
				code, out, errs := command(name, task)
				if code != 1 || out != "" || !strings.Contains(errs, "Команда отклонена, состояние не изменено") ||
					!strings.Contains(errs, policyPath) || !strings.Contains(errs, tc.want) || requests != 0 {
					t.Errorf("%s() = %d, stdout = %q, stderr = %q, GitHub = %d; want 1 с путём политики и %q",
						name, code, out, errs, requests, tc.want)
				}
			}
		})
	}
	// Файла политики нет: путь и причина.
	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	requests = 0
	code, out, errs := command("dispatch", task)
	if code != 1 || out != "" || !strings.Contains(errs, policyPath) || !strings.Contains(errs, "недоступна") || requests != 0 {
		t.Errorf("dispatch() без политики = %d, stdout = %q, stderr = %q, GitHub = %d; want 1 с путём и причиной",
			code, out, errs, requests)
	}
	// Ни одна попытка действия не дошла до состояния: стадия, причина и вызовы прежние.
	after := attemptOf(t, db, task)
	if after.Stage != before.Stage || after.Reason != before.Reason || after.SHA != before.SHA {
		t.Errorf("попытка = %+v; want прежняя %+v", after, before)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if calls, err := st.AttemptCalls(context.Background(), before.ID); err != nil || len(calls) != 0 {
		t.Errorf("AttemptCalls() = %+v, %v; want ни одного вызова", calls, err)
	}
	// У установки с зарегистрированным ТП задача другого репозитория не получает режим без политики.
	other, err := st.Reserve(context.Background(), github.Issue{RepoID: "R_other", IssueID: "I_12", Number: 12,
		Title: "Другой ТП", Body: "Тело", URL: "https://github.com/example/other/issues/12"}, 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	st.Close()
	requests = 0
	code, out, errs = command("dispatch", other.Task.ID, "--github", "example/other", "--checks", "check", "--reviewer", "reviewer-bot")
	if code != 1 || out != "" || !strings.Contains(errs, "не зарегистрирован") || !strings.Contains(errs, "R_other") || requests != 0 {
		t.Errorf("dispatch() незарегистрированного ТП = %d, stdout = %q, stderr = %q, GitHub = %d; want 1 и причину",
			code, out, errs, requests)
	}
}

// TestCoordinatorDoesNotStartOnAConfigurationError starts the service for an installation
// whose registered project has a policy that cannot be read: the service does not start,
// names the path and the cause, and does not mark its start. With the policy in place the
// service starts and rechecks the calls as before.
func TestCoordinatorDoesNotStartOnAConfigurationError(t *testing.T) {
	root := t.TempDir()
	db, task, policyPath := registeredProject(t, root, policyOfTheProject)
	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	if code := serveCoordinator(context.Background(), db, 10*time.Millisecond, &executorFlags{}, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "Конфигурация недействительна, служба не запущена") ||
		!strings.Contains(stderr.String(), policyPath) || !strings.Contains(stderr.String(), "недоступна") {
		t.Errorf("coordinator() без политики = %d, stderr = %q; want 1 с путём и причиной", code, stderr.String())
	}
	if err := os.WriteFile(policyPath, []byte(withPolicy(`"repo"`, `"slots": 2, "repo"`)), 0644); err != nil {
		t.Fatal(err)
	}
	var unknown syncBuffer
	if code := serveCoordinator(context.Background(), db, 10*time.Millisecond, &executorFlags{}, &unknown); code != 1 ||
		!strings.Contains(unknown.String(), "Конфигурация недействительна, служба не запущена") ||
		!strings.Contains(unknown.String(), `неизвестный ключ "slots"`) {
		t.Errorf("coordinator() с неизвестным ключом = %d, stderr = %q; want 1 с причиной", code, unknown.String())
	}
	// Старт службы не отмечен: панель не показывает сверки, которой не было.
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	if fresh, err := st.Freshness(ctx); err != nil || !fresh.Started.IsZero() {
		t.Errorf("Freshness() после отказа = %+v, %v; want старт не отмечен", fresh, err)
	}
	// С действительной политикой служба стартует и сверяет вызовы как прежде.
	if err := os.WriteFile(policyPath, []byte(policyOfTheProject), 0644); err != nil {
		t.Fatal(err)
	}
	attempt, err := st.ActiveAttempt(ctx, task)
	if err != nil {
		t.Fatalf("ActiveAttempt() error = %v", err)
	}
	unconfirmed(t, st, attempt.ID, "остановка не подтверждена")
	st.Close()
	serve, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveCoordinator(serve, db, time.Nanosecond, &executorFlags{}, stderr)
	})
	awaitText(t, service.stderr, "вызов 1: ")
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("coordinator() с политикой завершился с кодом %d; want 0 после отмены", code)
	}
	if said := service.stderr.String(); strings.Contains(said, "Конфигурация") {
		t.Errorf("stderr = %q; want только строки сверки", said)
	}
}

// defaultsOfTheInstallation is the file of the defaults of change 003, section 2.
const defaultsOfTheInstallation = `{
	"human": {"pr": false},
	"agent": {"automation": true},
	"app_checks": false,
	"label": "status:ready",
	"merge_method": "squash",
	"interval": "30s",
	"model": "provider/model",
	"worktrees": "/work"
}`

// defaultsOf writes the content as the file of the defaults of the installation next to the
// database at db and returns the path of the file.
func defaultsOf(t *testing.T, db, content string) string {
	t.Helper()
	path := policy.DefaultsPath(db)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// sha256Of is the version of a file of the settings: the SHA-256 of its bytes.
func sha256Of(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// TestConnectReadsTheDefaultsWithThePolicy covers change 003 for connect: the command reads the
// policy together with the file of the defaults of the installation next to the database, the
// answer carries the path and the version of the file next to the version of the policy, and
// the settings the project takes from the file that let the coordinator act alone are said on
// stderr without changing the exit code. A file that cannot be used stops the connection before
// GitHub is asked, with its path and its cause.
func TestConnectReadsTheDefaultsWithThePolicy(t *testing.T) {
	const repository = `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`
	const issue = `{"id":456,"node_id":"I_kwD","number":7,"title":"M2-01","body":"Подключить","html_url":"https://github.com/example/tp/issues/7"}`
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.HasSuffix(r.URL.Path, "/issues/7") {
			io.WriteString(w, issue)
			return
		}
		io.WriteString(w, repository)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	repo, _ := projectClone(t, root)
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# ТЗ\n\nПервая версия.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "add", "--all")
	gitFixture(t, repo, "commit", "--quiet", "-m", "accepted spec")
	accepted := gitFixture(t, repo, "rev-parse", "HEAD")
	policyPath, db := filepath.Join(root, "policy.json"), filepath.Join(root, "km.sqlite")
	connect := func(content string) (int, map[string]json.RawMessage, string, string) {
		t.Helper()
		if err := os.WriteFile(policyPath, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"connect", "--repo", repo, "--path", "docs/spec.md", "--ref", accepted, "--accepted", accepted,
			"--github", "example/tp", "--issue", "7", "--db", db, "--policy", policyPath}, &stdout, &stderr)
		var answer map[string]json.RawMessage
		if code == 0 {
			if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
				t.Fatalf("connect() = %d, stdout = %q: %v", code, stdout.String(), err)
			}
		}
		return code, answer, stdout.String(), stderr.String()
	}
	// readPolicy is the policy of the answer with the keys it was printed with.
	readPolicy := func(answer map[string]json.RawMessage) (policy.Policy, map[string]json.RawMessage) {
		t.Helper()
		var read policy.Policy
		printed := map[string]json.RawMessage{}
		if err := json.Unmarshal(answer["policy"], &read); err != nil {
			t.Fatalf("policy = %s: %v", answer["policy"], err)
		}
		if err := json.Unmarshal(answer["policy"], &printed); err != nil {
			t.Fatalf("policy = %s: %v", answer["policy"], err)
		}
		return read, printed
	}

	// Без файла умолчаний: действуют вшитые значения, а ответ несёт путь к файлу и его версию —
	// у отсутствующего файла она та же, что у файла {}.
	code, answer, out, errs := connect(policyOfTheProject)
	if code != 0 || errs != "" || answer == nil {
		t.Fatalf("connect() без файла умолчаний = %d, stdout = %q, stderr = %q; want успех без предупреждений", code, out, errs)
	}
	read, printed := readPolicy(answer)
	for _, key := range []string{"version", "defaults_path", "defaults_version"} {
		if _, named := printed[key]; !named {
			t.Errorf("в ответе нет policy.%s: %s", key, answer["policy"])
		}
	}
	if read.DefaultsPath != policy.DefaultsPath(db) || read.DefaultsVersion != sha256Of("{}") || read.Model != "" ||
		read.Label != "status:ready" || read.MergeMethod != "merge" || read.Interval != 30*time.Second || read.LeadsByItself() {
		t.Errorf("policy без файла умолчаний = %+v; want путь %s, версия файла {} и вшитые значения",
			read, policy.DefaultsPath(db))
	}

	// Файл умолчаний раздела 2 рядом с базой: ТП без перекрытий берёт значения из файла, ответ
	// несёт версию файла, а настройки, отдавшие действие КМ, названы в stderr; код выхода прежний.
	path := defaultsOf(t, db, defaultsOfTheInstallation)
	code, answer, out, errs = connect(policyOfTheProject)
	want := fmt.Sprintf("ТП example/tp: human.pr = false из файла умолчаний %s — мерж после PASS и остальных проверок "+
		"пройдёт без одобрения владельца\nТП example/tp: agent.automation = true из файла умолчаний %s — "+
		"служба будет вести задачи ТП сама\n", path, path)
	if code != 0 || errs != want {
		t.Errorf("connect() с файлом умолчаний = %d, stderr = %q; want 0 и предупреждения %q", code, errs, want)
	}
	if read, _ = readPolicy(answer); read.DefaultsVersion != sha256Of(defaultsOfTheInstallation) ||
		!read.LeadsByItself() || read.WaitsForTheHuman(policy.FlagPR) || read.MergeMethod != "squash" ||
		read.Model != "provider/model" {
		t.Errorf("policy над файлом умолчаний = %+v; want версия файла и значения умолчаний", read)
	}

	// Политика называет свои значения: перекрытие — не ошибка, и предупреждать не о чем.
	over := withPolicy(`"repo"`, `"human": {"pr": true}, "agent": {"automation": false}, "repo"`)
	code, answer, out, errs = connect(over)
	if read, _ = readPolicy(answer); code != 0 || errs != "" || read.WaitsForTheHuman(policy.FlagPR) != true ||
		read.LeadsByItself() {
		t.Errorf("connect() с перекрытиями = %d, stderr = %q, политика = %+v; want успех без предупреждений и значения политики",
			code, errs, read)
	}

	// Файл, который нельзя использовать, останавливает подключение до GitHub с путём и причиной:
	// вшитые значения молча не подставляются.
	defaultsOf(t, db, `{"human": {"pr": false}, "lable": "status:ready"}`)
	calls = 0
	cause := fmt.Sprintf("умолчания %s: недействительны: неизвестный ключ %q", policy.DefaultsPath(db), "lable")
	code, answer, out, errs = connect(policyOfTheProject)
	if code != 1 || out != "" || answer != nil || !strings.Contains(errs, cause) || calls != 0 {
		t.Errorf("connect() с опечаткой в умолчаниях = %d, stdout = %q, stderr = %q, GitHub calls = %d; "+
			"want 1 с причиной %q до GitHub", code, out, errs, calls, cause)
	}
}

// TestTheDefaultsThatCannotBeUsedRefuseTheCommandsOfTheProject covers change 003, section 6.1:
// a file of the defaults that cannot be used — or cannot be read — blocks the new actions of
// every registered project of the installation with its path and its cause, and the built-in
// values do not step in. run, dispatch, admit, merge and reserve answer 1 before anything is
// touched and neither service starts; a corrected file lifts the refusal for the next command.
func TestTheDefaultsThatCannotBeUsedRefuseTheCommandsOfTheProject(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	db, task, _ := registeredProject(t, root, policyOfTheProject)
	command := func(name string, args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(append([]string{name, "--db", db, "--task", strconv.FormatInt(task, 10)}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	taskArgs := []string{"--repo", "tp", "--worktree", filepath.Join(root, "issue-11"), "--branch", "feature/11"}
	ofTheTask := func(extra ...string) []string { return append(append([]string(nil), taskArgs...), extra...) }
	actions := []struct {
		name string
		args []string
	}{
		{"run", ofTheTask("--role", "developer", "--model", "provider/model", "--message", "Выполни issue")},
		{"dispatch", ofTheTask("--spec", "spec", "--model", "provider/model")},
		{"admit", nil},
		{"merge", nil},
	}
	path := defaultsOf(t, db, `{"lable": "status:ready"}`)
	cause := fmt.Sprintf("умолчания %s: недействительны: неизвестный ключ %q", path, "lable")
	before := attemptOf(t, db, task)
	for _, action := range actions {
		requests = 0
		code, out, errs := command(action.name, action.args...)
		if code != 1 || out != "" || !strings.Contains(errs, "Команда отклонена, состояние не изменено") ||
			!strings.Contains(errs, cause) || requests != 0 {
			t.Errorf("%s() = %d, stdout = %q, stderr = %q, GitHub = %d; want 1 с причиной %q до GitHub",
				action.name, code, out, errs, requests, cause)
		}
	}
	if after := attemptOf(t, db, task); after.Stage != before.Stage || after.Reason != before.Reason || after.SHA != before.SHA {
		t.Errorf("попытка = %+v; want прежняя %+v", after, before)
	}

	// reserve отказывает так же — до обращения к GitHub.
	reserveDB := reserveProject(t, t.TempDir(), policyWithAssignment)
	reservePath := defaultsOf(t, reserveDB, `{"lable": "status:ready"}`)
	var stdout, stderr bytes.Buffer
	requests = 0
	if code := run([]string{"reserve", "--db", reserveDB, "--project", "example/tp", "--issue", "7"}, &stdout, &stderr); code != 1 ||
		stdout.Len() != 0 || !strings.Contains(stderr.String(), reservePath) ||
		!strings.Contains(stderr.String(), `неизвестный ключ "lable"`) || requests != 0 {
		t.Errorf("reserve() = %d, stdout = %q, stderr = %q, GitHub = %d; want 1 с путём умолчаний и причиной",
			code, stdout.String(), stderr.String(), requests)
	}

	// Ни одна служба не запускается: конфигурацию проверяют первой.
	var coordinator syncBuffer
	if code := serveCoordinator(context.Background(), db, 10*time.Millisecond, &executorFlags{}, &coordinator); code != 1 ||
		!strings.Contains(coordinator.String(), "Конфигурация недействительна, служба не запущена: ТП example/tp: "+cause) {
		t.Errorf("coordinator() = %d, stderr = %q; want 1 с причиной умолчаний", code, coordinator.String())
	}
	var leader syncBuffer
	lead := leadFlags{project: "example/tp", model: "provider/model", slots: 1, timeout: time.Minute}
	if code := serveLead(context.Background(), db, lead, &executorFlags{}, &leader); code != 1 ||
		!strings.Contains(leader.String(), "Конфигурация недействительна, служба не запущена: ТП example/tp: "+cause) {
		t.Errorf("coordinator --lead = %d, stderr = %q; want 1 с причиной умолчаний", code, leader.String())
	}

	// Файл, который нельзя прочитать, отказывает так же; исправленный файл снимает отказ.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	unavailable := fmt.Sprintf("умолчания %s: недоступны: ", path)
	if code, out, errs := command("admit"); code != 1 || out != "" || !strings.Contains(errs, unavailable) {
		t.Errorf("admit() с нечитаемыми умолчаниями = %d, stdout = %q, stderr = %q; want 1 с причиной %q",
			code, out, errs, unavailable)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	defaultsOf(t, db, "{}")
	if code, out, errs := command("admit"); code != 0 || !strings.Contains(out, "pull request задачи ещё не найден") {
		t.Errorf("admit() с исправленными умолчаниями = %d, stdout = %q, stderr = %q; want команда выполнена", code, out, errs)
	}
}

// TestACommandTakesThePolicyOverTheDefaults covers change 003, section 3.3, for the commands:
// a policy that lists a check of an application without the key app_checks is refused while
// nobody turns the key on, is valid once the file of the defaults of the installation turns it
// on, and is refused again when the policy names the key off over the file: the policy is
// checked by the effective values.
func TestACommandTakesThePolicyOverTheDefaults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	guarded := withPolicy(`"name": "check"}]`,
		`"name": "check"}, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`)
	db, task, policyPath := registeredProject(t, root, guarded)
	admit := func() (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"admit", "--db", db, "--task", strconv.FormatInt(task, 10)}, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	refusal := "Команда отклонена, состояние не изменено: политика " + policyPath +
		": недействительна: ключ app_checks: учёт проверок приложений выключен"
	if code, out, errs := admit(); code != 1 || out != "" || !strings.Contains(errs, refusal) {
		t.Errorf("admit() без файла умолчаний = %d, stdout = %q, stderr = %q; want 1 с причиной политики", code, out, errs)
	}
	defaultsOf(t, db, `{"app_checks": true}`)
	if code, out, errs := admit(); code != 0 || !strings.Contains(out, "pull request задачи ещё не найден") {
		t.Errorf("admit() над файлом с app_checks = %d, stdout = %q, stderr = %q; want команда выполнена", code, out, errs)
	}
	if err := os.WriteFile(policyPath, []byte(strings.Replace(guarded, `"repo"`, `"app_checks": false, "repo"`, 1)), 0644); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := admit(); code != 1 || out != "" || !strings.Contains(errs, refusal) {
		t.Errorf("admit() с app_checks = false в политике = %d, stdout = %q, stderr = %q; want 1: политика старше файла",
			code, out, errs)
	}
}

// TestAnInstallationWithoutRegisteredProjectsDoesNotReadTheDefaults covers change 003, section
// 5.2: the file of the defaults is read with the policy of a registered project and at no other
// moment. In an installation without a registered project a file that would refuse every action
// of the commands changes nothing: the commands take the trusted parameters from the arguments
// as in M1, confirm reads the calls alone, and the service coordinator starts as before.
func TestAnInstallationWithoutRegisteredProjectsDoesNotReadTheDefaults(t *testing.T) {
	db, reserved := reservedTask(t)
	defaultsOf(t, db, `{"lable": "status:ready"}`)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if settings, err := projectOf(context.Background(), st, reserved.Task.ID); err != nil || settings != nil {
		t.Errorf("projectOf() = %+v, %v; want ни политики, ни чтения умолчаний", settings, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"confirm", "--db", db, "--task", strconv.FormatInt(reserved.Task.ID, 10)}, &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), "у задачи нет вызова с неподтверждённой остановкой") || stderr.Len() != 0 {
		t.Errorf("confirm() = %d, stdout = %q, stderr = %q; want ответ без чтения умолчаний", code, stdout.String(), stderr.String())
	}
	// The service coordinator starts as in M1: without a registered project there is no policy to read the defaults with.
	st, err = store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service := startService(func(stderr *syncBuffer) int {
		return serveCoordinator(ctx, db, time.Nanosecond, &executorFlags{}, stderr)
	})
	awaitText(t, service.stderr, "вызов 1: ")
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("coordinator() завершился с кодом %d; want 0 после отмены", code)
	}
	if said := service.stderr.String(); strings.Contains(said, "умолчания") || strings.Contains(said, "Конфигурация") {
		t.Errorf("stderr = %q; want строки сверки без чтения умолчаний", said)
	}
}

// policyOfTheProjectA is the policy of the project A of change 003, section 4: the keys of the
// project alone, none of the settings of the application.
const policyOfTheProjectA = `{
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

// TestPolicyShowsTheEffectiveSettingsAndTheirSources covers change 003, section 10.5, and its
// criterion 5: the command policy only reads. Without --project it describes the file of the
// defaults of the installation — its path, its version and the effective value of every setting
// of the application with its source —, and with it the effective settings of the registered
// project with the path and the version of both files; the answers are the three examples of the
// section. The database and the files stand as they were, and GitHub is not asked. A file that
// cannot be read or cannot be used, a project that is not registered and a policy of another
// project answer 1 with the cause — the path and the text of section 6.
func TestPolicyShowsTheEffectiveSettingsAndTheirSources(t *testing.T) {
	asks := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks++
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	root := t.TempDir()
	policyPath, db := filepath.Join(root, "tp-a.json"), filepath.Join(root, "km.sqlite")
	if err := os.WriteFile(policyPath, []byte(policyOfTheProjectA), 0644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if _, err := st.RegisterProject(context.Background(), store.Project{RepoID: "R_kgLOA", Name: "example/tp-a",
		PolicyPath: policyPath}); err != nil {
		t.Fatalf("RegisterProject() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// command runs policy over the database and returns its code, the answer with the keys it was
	// printed with, and the streams; the answer is zero when the code is not 0.
	command := func(args ...string) (int, policyResult, map[string]json.RawMessage, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"policy", "--db", db}, args...), &stdout, &stderr)
		var result policyResult
		printed := map[string]json.RawMessage{}
		if code == 0 {
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("policy(%q) = %d, stdout = %q: %v", args, code, stdout.String(), err)
			}
			if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
				t.Fatalf("policy(%q) = %d, stdout = %q: %v", args, code, stdout.String(), err)
			}
		}
		return code, result, printed, stdout.String(), stderr.String()
	}
	// element is the element of settings as the command printed it.
	element := func(out, name string) string {
		t.Helper()
		var answer, settings map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out), &answer); err != nil {
			t.Fatalf("policy = %s: %v", out, err)
		}
		if err := json.Unmarshal(answer["settings"], &settings); err != nil {
			t.Fatalf("settings = %s: %v", answer["settings"], err)
		}
		return string(settings[name])
	}
	// names are the dotted names of the settings of the application, in the order of the table of
	// change 003, section 1.
	var names []string
	for _, flag := range policy.HumanFlags {
		names = append(names, "human."+flag)
	}
	for _, flag := range policy.AgentKeys {
		names = append(names, "agent."+flag)
	}
	names = append(names, "app_checks", "label", "merge_method", "interval", "model", "worktrees")
	// everySetting wants one element in settings for every key of the table, each with one of the
	// three sources.
	everySetting := func(result policyResult) {
		t.Helper()
		if len(result.Settings) != len(names) {
			t.Errorf("в settings %d элементов; want по одному на каждый из %d ключей таблицы", len(result.Settings), len(names))
		}
		for _, name := range names {
			setting, named := result.Settings[name]
			if !named || (setting.Source != policy.SourcePolicy && setting.Source != policy.SourceDefaults &&
				setting.Source != policy.SourceBuiltIn) {
				t.Errorf("settings[%q] = %+v, %t; want элемент с источником policy, defaults или built-in", name, setting, named)
			}
		}
	}
	// wants the element of settings to be the value from the source.
	wants := func(result policyResult, name string, value any, from policy.Source) {
		t.Helper()
		if got := result.Settings[name]; got.Value != value || got.Source != from {
			t.Errorf("settings[%q] = %+v; want %v из %s", name, got, value, from)
		}
	}
	// snapshot is what the command must leave as it was: every file of the directory of the
	// database with the SHA-256 of its bytes. The files -wal and -shm of the base are not
	// compared: a connection mode=ro touches them, as the panel and session do — the base itself
	// stands as it was.
	snapshot := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if name := entry.Name(); name == filepath.Base(db)+"-wal" || name == filepath.Base(db)+"-shm" {
				continue
			}
			content, err := os.ReadFile(filepath.Join(root, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got[entry.Name()] = sha256Of(string(content))
		}
		return got
	}
	// refused runs the command and wants the refusal: code 1, the cause on stderr and nothing on
	// stdout.
	refused := func(args []string, cause string) {
		t.Helper()
		code, _, _, out, errs := command(args...)
		if code != 1 || out != "" || !strings.Contains(errs, cause) {
			t.Errorf("policy(%q) = %d, stdout = %q, stderr = %q; want 1 с причиной %q", args, code, out, errs, cause)
		}
	}
	withProject := []string{"--project", "example/tp-a"}

	// The command has its own help, as every command has.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"policy", "--help"}, &stdout, &stderr); code != 0 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "kilo-man policy --db") {
		t.Errorf("policy --help = %d, stdout = %q, stderr = %q; want 0 и справку", code, stdout.String(), stderr.String())
	}

	// Without the file of the defaults the command describes the installation with the values
	// built into the program: the third example. The version is the one of the file {}, and the
	// model has no value.
	before := snapshot()
	database := before["km.sqlite"]
	code, result, printed, out, errs := command()
	if code != 0 || errs != "" {
		t.Fatalf("policy() = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	if len(printed) != 3 || printed["defaults_path"] == nil || printed["defaults_version"] == nil || printed["settings"] == nil {
		keys := ""
		for key := range printed {
			keys += " " + key
		}
		t.Errorf("ключи ответа без --project:%s; want defaults_path, defaults_version и settings", keys)
	}
	if result.DefaultsPath != policy.DefaultsPath(db) || result.DefaultsVersion != sha256Of("{}") {
		t.Errorf("умолчания без файла = %s, версия %s; want путь %s и версия файла {}", result.DefaultsPath,
			result.DefaultsVersion, policy.DefaultsPath(db))
	}
	wants(result, "human.pr", true, policy.SourceBuiltIn)
	wants(result, "label", "status:ready", policy.SourceBuiltIn)
	wants(result, "model", nil, policy.SourceBuiltIn)
	if got := element(out, "model"); got != `{"value":null,"source":"built-in"}` {
		t.Errorf("model без значения = %s; want значение null и вшитый источник", got)
	}
	everySetting(result)
	if after := snapshot(); !reflect.DeepEqual(after, before) {
		t.Errorf("файлы после команды = %v; want как были: %v", after, before)
	}

	// With the file of section 2 the command describes it: the second example.
	defaultsPath := defaultsOf(t, db, defaultsOfTheInstallation)
	code, result, printed, out, errs = command()
	if code != 0 || errs != "" || len(printed) != 3 {
		t.Fatalf("policy() с файлом умолчаний = %d, stdout = %q, stderr = %q; want успех с тремя ключами", code, out, errs)
	}
	if result.DefaultsPath != defaultsPath || result.DefaultsVersion != sha256Of(defaultsOfTheInstallation) {
		t.Errorf("умолчания = %s, версия %s; want путь %s и версия SHA-256 байтов файла", result.DefaultsPath,
			result.DefaultsVersion, defaultsPath)
	}
	wants(result, "human.pr", false, policy.SourceDefaults)
	wants(result, "human.plan", true, policy.SourceBuiltIn)
	wants(result, "worktrees", "/work", policy.SourceDefaults)
	if got := element(out, "human.pr"); got != `{"value":false,"source":"defaults"}` {
		t.Errorf("human.pr = %s; want значение false из умолчаний", got)
	}
	everySetting(result)

	// With --project the command describes the effective settings of the project: the first
	// example — both files with their versions, and every value with its source.
	before = snapshot()
	code, result, printed, out, errs = command(withProject...)
	if code != 0 || errs != "" {
		t.Fatalf("policy --project = %d, stdout = %q, stderr = %q; want успех", code, out, errs)
	}
	for _, key := range []string{"repo", "policy_path", "policy_version", "defaults_path", "defaults_version", "settings"} {
		if printed[key] == nil {
			t.Errorf("в ответе с --project нет %s: %s", key, out)
		}
	}
	if len(printed) != 6 {
		t.Errorf("в ответе с --project %d ключей; want шесть: %s", len(printed), out)
	}
	if result.Repo != "example/tp-a" || result.PolicyPath != policyPath || result.PolicyVersion != sha256Of(policyOfTheProjectA) ||
		result.DefaultsPath != defaultsPath || result.DefaultsVersion != sha256Of(defaultsOfTheInstallation) {
		t.Errorf("ответ = %s; want ТП example/tp-a, политика %s и умолчания %s с версиями SHA-256 их байтов",
			out, policyPath, defaultsPath)
	}
	wants(result, "human.pr", false, policy.SourceDefaults)
	wants(result, "human.exception", true, policy.SourceBuiltIn)
	wants(result, "agent.automation", true, policy.SourceDefaults)
	wants(result, "label", "status:ready", policy.SourceDefaults)
	wants(result, "merge_method", "squash", policy.SourceDefaults)
	wants(result, "interval", "30s", policy.SourceDefaults)
	wants(result, "model", "provider/model", policy.SourceDefaults)
	wants(result, "worktrees", "/work", policy.SourceDefaults)
	everySetting(result)
	if after := snapshot(); !reflect.DeepEqual(after, before) {
		t.Errorf("файлы после команды = %v; want как были: %v", after, before)
	}

	// The policy is older than the file: a pause it names is shown from the policy, as a string in
	// the Go notation.
	named := strings.Replace(policyOfTheProjectA, `"reviewer"`, `"interval": "1m", "reviewer"`, 1)
	if err := os.WriteFile(policyPath, []byte(named), 0644); err != nil {
		t.Fatal(err)
	}
	if code, result, _, out, errs = command(withProject...); code != 0 || errs != "" || result.PolicyVersion != sha256Of(named) {
		t.Errorf("policy --project с интервалом в политике = %d, stdout = %q, stderr = %q; want успех с версией её байтов",
			code, out, errs)
	}
	wants(result, "interval", "1m0s", policy.SourcePolicy)
	wants(result, "merge_method", "squash", policy.SourceDefaults)
	if err := os.WriteFile(policyPath, []byte(policyOfTheProjectA), 0644); err != nil {
		t.Fatal(err)
	}

	// Without a model in either file the project has none: the value is null with the built-in
	// source, as it is for the installation without the file.
	defaultsOf(t, db, "{}")
	if code, result, _, out, errs = command(withProject...); code != 0 || errs != "" || result.DefaultsVersion != sha256Of("{}") {
		t.Errorf("policy --project над файлом {} = %d, stdout = %q, stderr = %q; want успех и версию файла {}", code, out, errs)
	}
	wants(result, "model", nil, policy.SourceBuiltIn)
	wants(result, "human.pr", true, policy.SourceBuiltIn)
	wants(result, "agent.automation", false, policy.SourceBuiltIn)
	if got := element(out, "model"); got != `{"value":null,"source":"built-in"}` {
		t.Errorf("model без значения у ТП = %s; want значение null и вшитый источник", got)
	}
	everySetting(result)

	// A file of the defaults that cannot be used refuses both ways with the path and the cause of
	// section 6 — the built-in values do not step in —, and so does a file that cannot be read.
	defaultsOf(t, db, `{"human": {"pr": false}, "lable": "status:ready"}`)
	cause := fmt.Sprintf("умолчания %s: недействительны: неизвестный ключ %q", defaultsPath, "lable")
	refused(nil, cause)
	refused(withProject, cause)
	if err := os.Remove(defaultsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(defaultsPath, 0755); err != nil {
		t.Fatal(err)
	}
	cause = fmt.Sprintf("умолчания %s: недоступны: ", defaultsPath)
	refused(nil, cause)
	refused(withProject, cause)
	if err := os.Remove(defaultsPath); err != nil {
		t.Fatal(err)
	}
	defaultsOf(t, db, defaultsOfTheInstallation)

	// The policy of the project is refused alike, and so is a policy of another project. Without
	// --project the command reads the defaults alone and does not need the policy.
	if err := os.WriteFile(policyPath, []byte(`{"repo": "example/tp-a", "lable": "status:ready"}`), 0644); err != nil {
		t.Fatal(err)
	}
	refused(withProject, fmt.Sprintf("политика %s: недействительна: неизвестный ключ %q", policyPath, "lable"))
	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	refused(withProject, fmt.Sprintf("политика %s: недоступна: ", policyPath))
	if code, _, _, out, errs = command(); code != 0 || errs != "" {
		t.Errorf("policy() без политики ТП = %d, stdout = %q, stderr = %q; want умолчания описаны и без политики",
			code, out, errs)
	}
	other := strings.Replace(policyOfTheProjectA, `"example/tp-a"`, `"example/tp-b"`, 1)
	if err := os.WriteFile(policyPath, []byte(other), 0644); err != nil {
		t.Fatal(err)
	}
	refused(withProject, "политика "+policyPath+" относится к ТП example/tp-b, а в базе зарегистрирован example/tp-a")
	if err := os.WriteFile(policyPath, []byte(policyOfTheProjectA), 0644); err != nil {
		t.Fatal(err)
	}
	refused([]string{"--project", "example/tp-b"}, "ТП example/tp-b не зарегистрирован в этой базе")

	// The corrected files lift the refusal; the refusals changed neither the base nor the files,
	// and GitHub was not asked once.
	before = snapshot()
	if code, result, _, _, errs = command(withProject...); code != 0 || errs != "" {
		t.Errorf("policy --project после исправления = %d, stderr = %q; want успех", code, errs)
	}
	wants(result, "model", "provider/model", policy.SourceDefaults)
	if after := snapshot(); !reflect.DeepEqual(after, before) {
		t.Errorf("файлы после команды = %v; want как были: %v", after, before)
	}
	if after := snapshot(); after["km.sqlite"] != database {
		t.Errorf("база после команды изменилась: %s; want %s", after["km.sqlite"], database)
	}
	if asks != 0 {
		t.Errorf("обращений к GitHub %d; want 0: команда только читает", asks)
	}
}

// policyWithAssignment is the policy of the project with the keys of the assignment: the
// trusted initiator and the accepted revision of the spec, checked in the branch accepted of
// the clone at repo.
func policyWithAssignment(repo, accepted string) string {
	return withPolicy(`"reviewer": "reviewer-bot"`,
		`"reviewer": "reviewer-bot",
	"initiators": ["MinistrBob"],
	"spec": {"repo": "`+repo+`", "path": "docs/spec.md", "ref": "accepted", "accepted": "`+accepted+`"}`)
}

// policyWithChangedSpec is policyWithAssignment with the spec checked at HEAD, where it was
// changed after the acceptance.
func policyWithChangedSpec(repo, accepted string) string {
	return strings.Replace(policyWithAssignment(repo, accepted), `"ref": "accepted"`, `"ref": "HEAD"`, 1)
}

// reserveProject prepares the clone of the target project under root — the spec accepted in
// the branch accepted and then changed at HEAD — and returns the database under root with the
// registration of the project whose policy is written by content.
func reserveProject(t *testing.T, root string, content func(repo, accepted string) string) string {
	t.Helper()
	repo, db := filepath.Join(root, "tp"), filepath.Join(root, "kilo-man.db")
	const path = "docs/spec.md"
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "init", "--quiet", "--template=")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, path), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("# ТЗ\n\nПервая версия.\n")
	gitFixture(t, repo, "add", "--all")
	gitFixture(t, repo, "commit", "--quiet", "-m", "accepted spec")
	accepted := gitFixture(t, repo, "rev-parse", "HEAD")
	gitFixture(t, repo, "branch", "accepted")
	write("# ТЗ\n\nИзменённая редакция.\n")
	gitFixture(t, repo, "add", "--all")
	gitFixture(t, repo, "commit", "--quiet", "-m", "change spec")
	policyPath := filepath.Join(root, "policy.json")
	if err := os.WriteFile(policyPath, []byte(content(repo, accepted)), 0644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	defer st.Close()
	if _, err := st.RegisterProject(context.Background(), store.Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: policyPath}); err != nil {
		t.Fatalf("RegisterProject() error = %v", err)
	}
	return db
}

// reserveCounts returns the number of the tasks, the attempts, the active attempts and the
// slots in the database, read by a connection of its own.
func reserveCounts(t *testing.T, db string) (tasks, attempts, active, slots int) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		t.Fatalf("open the database for reading: %v", err)
	}
	defer raw.Close()
	if err := raw.QueryRow(`SELECT (SELECT count(*) FROM tasks), (SELECT count(*) FROM attempts),
		(SELECT count(*) FROM attempts WHERE state = 'active'), (SELECT count(*) FROM slots)`).
		Scan(&tasks, &attempts, &active, &slots); err != nil {
		t.Fatalf("counts: %v", err)
	}
	return tasks, attempts, active, slots
}

// slotNumber names the slot of the answer of reserve for the diagnostics, «нет» when the
// active attempt holds none.
func slotNumber(result reserveResult) string {
	if result.Slot == nil {
		return "нет"
	}
	return strconv.Itoa(*result.Slot)
}

// reserveStored names what the database holds for a before/after comparison of a refusal.
func reserveStored(t *testing.T, db string) string {
	t.Helper()
	tasks, attempts, active, slots := reserveCounts(t, db)
	return fmt.Sprintf("задачи %d, попытки %d, активные %d, слоты %d", tasks, attempts, active, slots)
}

// TestReserve runs the command reserve against the stand-in of GitHub. The command reserves
// the issue of the registered project and answers with the identifiers of the task, the
// attempt and the slot; a repeated command answers with the identifiers of the active attempt,
// without a slot once it was released for CI. A busy slot and every refusal of the inputs
// change nothing. The command goes through the operation the background poll uses: each of
// them repeats the reservation of the other, and their race leaves one attempt.
func TestReserve(t *testing.T) {
	const repository = `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`
	var remote struct {
		mu     sync.Mutex
		status int
		author string
		state  string
		calls  []string
	}
	answer := func(status int, state, author string) {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		remote.status, remote.state, remote.author = status, state, author
	}
	requests := func() []string {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		return append([]string(nil), remote.calls...)
	}
	answer(http.StatusOK, "open", "MinistrBob")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.mu.Lock()
		remote.calls = append(remote.calls, r.Method+" "+r.URL.RequestURI())
		status, state, author := remote.status, remote.state, remote.author
		remote.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/repos/example/tp") {
			io.WriteString(w, repository)
			return
		}
		number := strings.TrimPrefix(r.URL.Path, "/repos/example/tp/issues/")
		w.WriteHeader(status)
		if status != http.StatusOK {
			io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		io.WriteString(w, `{"id":456,"node_id":"I_`+number+`","number":`+number+`,"title":"M2-05","body":"## Критерии приёмки","html_url":"https://github.com/example/tp/issues/`+number+`","state":"`+state+`","user":{"login":"`+author+`"}}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	reserve := func(t *testing.T, db string, args ...string) (int, reserveResult, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		command := append([]string{"reserve", "--db", db, "--project", "example/tp", "--issue", "7"}, args...)
		code := run(command, &stdout, &stderr)
		var result reserveResult
		if code == 0 {
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("reserve(%q) = %d, stdout = %q, stderr = %q; want JSON результата: %v", args, code, stdout.String(), stderr.String(), err)
			}
		} else if stdout.Len() != 0 {
			t.Errorf("reserve(%q) = %d, stdout = %q; want пустой stdout при отказе", args, code, stdout.String())
		}
		return code, result, stdout.String(), stderr.String()
	}
	// served is the reservation of the background poll: the same operation over a connection
	// of its own.
	served := func(t *testing.T, db string) (queue.Reservation, error) {
		t.Helper()
		st, err := store.Open(db)
		if err != nil {
			t.Fatalf("store.Open() error = %v", err)
		}
		defer st.Close()
		return queue.Reserve(context.Background(), st, githubClient(), queue.Input{Project: "example/tp", Issue: 7, Slots: 1})
	}

	t.Run("reserves and answers with the identifiers", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		before := len(requests())
		code, result, out, errs := reserve(t, db)
		if code != 0 || errs != "" || result.Task != 1 || result.Attempt != 1 || result.Slot == nil ||
			*result.Slot != 1 || result.Repeated {
			t.Fatalf("reserve() = %d, stdout = %q, stderr = %q; want задача 1, попытка 1 и слот 1 без повтора", code, out, errs)
		}
		if want := `{"task":1,"attempt":1,"slot":1,"repeated":false}` + "\n"; out != want {
			t.Errorf("stdout = %q; want %q", out, want)
		}
		if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
			t.Errorf("в базе задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
		}
		// The attempt keeps the body of the issue as it was assigned, and the slot belongs to it.
		st, err := store.OpenReadonly(db)
		if err != nil {
			t.Fatalf("store.OpenReadonly() error = %v", err)
		}
		defer st.Close()
		task, err := st.Task(context.Background(), "R_kgDOB", "I_7")
		attempt, err := st.ActiveAttempt(context.Background(), task.ID)
		slot, err := st.Slot(context.Background(), attempt.ID)
		if err != nil || task.ID != 1 || task.Number != 7 || attempt.ID != 1 || attempt.IssueBody != "## Критерии приёмки" ||
			slot.Number != 1 {
			t.Errorf("в базе задача %+v, попытка %+v, слот %+v, %v; want задача 1 issue 7 с телом и слот 1", task, attempt, slot, err)
		}
		// The spec is checked in the local clone; GitHub is asked for the repository and the issue.
		if got, want := requests()[before:], []string{"GET /repos/example/tp", "GET /repos/example/tp/issues/7"}; !reflect.DeepEqual(got, want) {
			t.Errorf("GitHub = %q; want %q", got, want)
		}
	})

	t.Run("repeated command answers with the identifiers of the active attempt", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		code, first, _, errs := reserve(t, db)
		if code != 0 || first.Slot == nil {
			t.Fatalf("reserve() = %d, stderr = %q; want успех", code, errs)
		}
		code, again, out, errs := reserve(t, db)
		if code != 0 || errs != "" || again.Task != first.Task || again.Attempt != first.Attempt ||
			slotNumber(again) != slotNumber(first) || !again.Repeated {
			t.Errorf("reserve() повторно = %d, stdout = %q, stderr = %q; want задача %d, попытка %d и слот %s с повтором",
				code, out, errs, first.Task, first.Attempt, slotNumber(first))
		}
		if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
			t.Errorf("после повтора задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1: второй попытки нет",
				tasks, attempts, active, slots)
		}
	})

	t.Run("repeat after the slot was released for CI shows no slot", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		code, first, _, errs := reserve(t, db)
		if code != 0 || first.Slot == nil {
			t.Fatalf("reserve() = %d, stderr = %q; want успех", code, errs)
		}
		// The dispatcher frees the slot of the attempt while it waits for CI.
		st, err := store.Open(db)
		if err != nil {
			t.Fatalf("store.Open() error = %v", err)
		}
		if err := st.ReleaseSlot(context.Background(), first.Attempt); err != nil {
			t.Fatalf("ReleaseSlot() error = %v", err)
		}
		st.Close()
		code, again, out, errs := reserve(t, db)
		if code != 0 || errs != "" || again.Task != first.Task || again.Attempt != first.Attempt || again.Slot != nil ||
			!again.Repeated {
			t.Errorf("reserve() после освобождения слота = %d, stdout = %q, stderr = %q; want задача %d и попытка %d с повтором",
				code, out, errs, first.Task, first.Attempt)
		}
		if want := `{"task":1,"attempt":1,"slot":null,"repeated":true}` + "\n"; out != want {
			t.Errorf("stdout = %q; want %q: слота нет", out, want)
		}
		if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
			t.Errorf("после повтора задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0: повтор слот не захватывает",
				tasks, attempts, active, slots)
		}
	})

	t.Run("busy slot leaves no partial reservation", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		if code, _, _, errs := reserve(t, db); code != 0 {
			t.Fatalf("reserve() = %d, stderr = %q; want успех", code, errs)
		}
		before := reserveStored(t, db)
		code, _, out, errs := reserve(t, db, "--issue", "8")
		if code != 1 || out != "" || !strings.Contains(errs, "нет свободного слота") ||
			!strings.Contains(errs, "состояние не изменено") {
			t.Errorf("reserve() второй issue = %d, stdout = %q, stderr = %q; want 1 с занятым слотом", code, out, errs)
		}
		if after := reserveStored(t, db); after != before {
			t.Errorf("после отказа %s; want как было: %s", after, before)
		}
		st, err := store.OpenReadonly(db)
		if err != nil {
			t.Fatalf("store.OpenReadonly() error = %v", err)
		}
		defer st.Close()
		if _, err := st.Task(context.Background(), "R_kgDOB", "I_8"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("после отказа задача второй issue читается: %v; want %v", err, store.ErrNotFound)
		}
	})

	t.Run("refuses what is not assigned and reserves nothing", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			want    string
			asked   bool
			policy  func(repo, accepted string) string
			arrange func()
			args    []string
		}{
			{name: "project not registered", want: "ТП example/other не зарегистрирован в этой базе",
				args: []string{"--project", "example/other"}},
			{name: "spec changed since it was accepted", want: "редакции не совпадают",
				policy: policyWithChangedSpec},
			{name: "issue closed", want: `не открыта: состояние "closed"`, asked: true,
				arrange: func() { answer(http.StatusOK, "closed", "MinistrBob") }},
			{name: "author is a stranger", want: `автор "stranger" не входит в доверенные инициаторы`, asked: true,
				arrange: func() { answer(http.StatusOK, "open", "stranger") }},
			{name: "issue missing", want: "объект отсутствует в GitHub", asked: true,
				arrange: func() { answer(http.StatusNotFound, "open", "MinistrBob") }},
			{name: "GitHub unavailable", want: "GitHub недоступен", asked: true,
				arrange: func() { answer(http.StatusInternalServerError, "open", "MinistrBob") }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				content := tc.policy
				if content == nil {
					content = policyWithAssignment
				}
				db := reserveProject(t, t.TempDir(), content)
				answer(http.StatusOK, "open", "MinistrBob")
				if tc.arrange != nil {
					tc.arrange()
				}
				before := len(requests())
				code, result, out, errs := reserve(t, db, tc.args...)
				if code != 1 || out != "" || result != (reserveResult{}) || !strings.Contains(errs, tc.want) ||
					!strings.Contains(errs, "Резервирование не выполнено, состояние не изменено") {
					t.Errorf("reserve(%q) = %d, stdout = %q, stderr = %q; want 1 с причиной %q", tc.args, code, out, errs, tc.want)
				}
				if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 0 || attempts != 0 || active != 0 || slots != 0 {
					t.Errorf("после отказа задачи %d, попытки %d, активные %d, слоты %d; want 0, 0, 0, 0",
						tasks, attempts, active, slots)
				}
				// The registration and the spec are checked before GitHub is asked for the issue.
				want := 0
				if tc.asked {
					want = 2
				}
				if got := len(requests()) - before; got != want {
					t.Errorf("обращений к GitHub %d; want %d", got, want)
				}
				answer(http.StatusOK, "open", "MinistrBob")
			})
		}
	})

	t.Run("usage", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		var out, usage bytes.Buffer
		if code := run([]string{"reserve", "--help"}, &out, &usage); code != 0 || out.Len() != 0 ||
			!strings.Contains(usage.String(), "kilo-man reserve --db") || !strings.Contains(usage.String(), "--project") {
			t.Errorf("reserve --help = %d, stdout = %q, stderr = %q; want 0 и справку", code, out.String(), usage.String())
		}
		for _, args := range [][]string{
			{"reserve"},
			{"reserve", "--db", db},
			{"reserve", "--db", db, "--project", "example/tp"},
			{"reserve", "--db", db, "--project", "example/tp", "--issue", "0"},
			{"reserve", "--db", db, "--project", "example/tp", "--issue", "7", "--slots", "0"},
			{"reserve", "--db", db, "--project", "example/tp", "--issue", "7", "extra"},
		} {
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), "kilo-man reserve") {
				t.Errorf("run(%q) = %d, stdout = %q, stderr = %q; want 2 и справку", args, code, stdout.String(), stderr.String())
			}
		}
		if tasks, attempts, _, slots := reserveCounts(t, db); tasks != 0 || attempts != 0 || slots != 0 {
			t.Errorf("после отказа по параметрам задачи %d, попытки %d, слоты %d; want 0, 0, 0", tasks, attempts, slots)
		}
	})

	// The command and the background poll call one operation: the identifiers of the first
	// reservation come back from the other caller with the mark of a repeat.
	t.Run("the poll repeats the reservation of the command", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		code, first, _, errs := reserve(t, db)
		if code != 0 || first.Slot == nil {
			t.Fatalf("reserve() = %d, stderr = %q; want успех", code, errs)
		}
		again, err := served(t, db)
		if err != nil || again.Task != first.Task || again.Attempt != first.Attempt || again.Slot == nil ||
			*again.Slot != *first.Slot || !again.Repeated {
			t.Errorf("queue.Reserve() после команды = %+v, %v; want задача %d, попытка %d и слот %s с повтором", again, err,
				first.Task, first.Attempt, slotNumber(first))
		}
		if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
			t.Errorf("после повтора задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
				tasks, attempts, active, slots)
		}
	})

	t.Run("the command repeats the reservation of the poll", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		first, err := served(t, db)
		if err != nil || first.Slot == nil || first.Repeated {
			t.Fatalf("queue.Reserve() = %+v, %v; want новая резервация", first, err)
		}
		code, again, out, errs := reserve(t, db)
		if code != 0 || errs != "" || again.Task != first.Task || again.Attempt != first.Attempt || again.Slot == nil ||
			*again.Slot != *first.Slot || !again.Repeated {
			t.Errorf("reserve() после опроса = %d, stdout = %q, stderr = %q; want задача %d, попытка %d и слот %d с повтором",
				code, out, errs, first.Task, first.Attempt, *first.Slot)
		}
		if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
			t.Errorf("после повтора задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
				tasks, attempts, active, slots)
		}
	})

	t.Run("race of the command with the poll leaves one attempt", func(t *testing.T) {
		db := reserveProject(t, t.TempDir(), policyWithAssignment)
		st, err := store.Open(db)
		if err != nil {
			t.Fatalf("store.Open() error = %v", err)
		}
		defer st.Close()
		var stdout, stderr bytes.Buffer
		var code int
		var poll queue.Reservation
		var pollErr error
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			code = run([]string{"reserve", "--db", db, "--project", "example/tp", "--issue", "7"}, &stdout, &stderr)
		}()
		go func() {
			defer wg.Done()
			<-start
			poll, pollErr = queue.Reserve(context.Background(), st, githubClient(), queue.Input{Project: "example/tp", Issue: 7, Slots: 1})
		}()
		close(start)
		wg.Wait()
		var result reserveResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("reserve() = %d, stdout = %q, stderr = %q; want JSON результата: %v", code, stdout.String(), stderr.String(), err)
		}
		if code != 0 || stderr.Len() != 0 || pollErr != nil || result.Task != poll.Task || result.Attempt != poll.Attempt ||
			poll.Slot == nil || result.Slot == nil || *result.Slot != *poll.Slot || result.Repeated == poll.Repeated {
			t.Errorf("reserve() = %d, stdout = %q, stderr = %q, опрос = %+v, %v; want одна задача и попытка и ровно одна новая резервация",
				code, stdout.String(), stderr.String(), poll, pollErr)
		}
		if tasks, attempts, active, slots := reserveCounts(t, db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
			t.Errorf("после гонки задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
				tasks, attempts, active, slots)
		}
	})
}

// TestTheCommandsTakeTheModelFromTheEffectiveValueOfTheProject covers the examples of change
// 003 for the model of the roles through the CLI: run and dispatch without --model take the
// effective model of the registered project — from its policy, else from the file of the
// defaults of the installation —; without one anywhere the command refuses and names both files
// to set it in. The flag --model follows the rule of the trusted arguments: with no effective
// value it is taken for this run alone; naming the effective value counts as the same; naming
// another value refuses the command before any action — no role starts, GitHub is asked nothing
// and the attempt stands as it was —, and the cause names the file the effective value is set in.
func TestTheCommandsTakeTheModelFromTheEffectiveValueOfTheProject(t *testing.T) {
	root := t.TempDir()
	repo, kiloDir := projectClone(t, root)
	asks := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks++
		switch r.URL.Path {
		case "/repos/example/tp":
			io.WriteString(w, `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`)
		case "/repos/example/tp/actions/runs":
			io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		default:
			io.WriteString(w, `[]`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)
	const spec = "https://github.com/example/tp/blob/644fba9/docs/spec.md"
	// policy is the addition to the policy of the project, defaults the content of the file of
	// the defaults — empty for no file —, flag the value of --model — empty for no flag —, want
	// the model the role is called with — empty for a refusal —, refusal the start of the cause
	// of the refusal, and file the file the cause names: policy or defaults.
	for i, tc := range []struct {
		name     string
		policy   string
		defaults string
		flag     string
		want     string
		refusal  string
		file     string
	}{
		{name: "from the policy", policy: `,"model": "provider/policy"`, defaults: `{"model": "provider/defaults"}`,
			want: "provider/policy"},
		{name: "from the defaults", defaults: `{"model": "provider/defaults"}`, want: "provider/defaults"},
		{name: "nowhere", refusal: "не задана модель ролей: назовите model в файле умолчаний ", file: "defaults"},
		{name: "the flag with no effective value", flag: "provider/flag", want: "provider/flag"},
		{name: "the flag naming the effective value", policy: `,"model": "provider/policy"`, flag: "provider/policy",
			want: "provider/policy"},
		{name: "the flag naming another value than the policy", policy: `,"model": "provider/policy"`, flag: "provider/other",
			refusal: `аргумент --model "provider/other" расходится с политикой ТП example/tp: в `, file: "policy"},
		{name: "the flag naming another value than the defaults", defaults: `{"model": "provider/defaults"}`,
			flag: "provider/other", refusal: `аргумент --model "provider/other" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `,
			file: "defaults"},
	} {
		for _, name := range []string{"dispatch", "run"} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				dir := filepath.Join(root, "case-"+strconv.Itoa(i)+"-"+name)
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				db, task, policyPath := registeredProject(t, dir, withPolicy(`"reviewer": "reviewer-bot"`,
					`"reviewer": "reviewer-bot", "owner": "MinistrBob"`+tc.policy))
				defaultsPath := policy.DefaultsPath(db)
				if tc.defaults != "" {
					if err := os.WriteFile(defaultsPath, []byte(tc.defaults), 0644); err != nil {
						t.Fatal(err)
					}
				}
				before := attemptOf(t, db, task)
				calls, asked := len(kiloCalls(t, kiloDir)), asks
				args := []string{name, "--db", db, "--task", strconv.FormatInt(task, 10)}
				args = append(args, "--repo", repo)
				args = append(args, "--worktree", filepath.Join(dir, "issue-11"))
				args = append(args, "--branch", "feature/11-"+name+"-"+strconv.Itoa(i))
				args = append(args, "--kilo", filepath.Join(kiloDir, "kilo"))
				if name == "dispatch" {
					args = append(args, "--spec", spec)
				} else {
					args = append(args, "--role", "developer", "--message", "Выполни issue #11")
				}
				if tc.flag != "" {
					args = append(args, "--model", tc.flag)
				}
				var stdout, stderr bytes.Buffer
				code := run(args, &stdout, &stderr)
				out, errs := stdout.String(), stderr.String()

				if tc.want != "" {
					if code != 0 || errs != "" {
						t.Fatalf("%s() = %d, stdout = %q, stderr = %q; want успех", name, code, out, errs)
					}
					var started []string
					for _, line := range kiloCalls(t, kiloDir)[calls:] {
						if strings.HasPrefix(line, "run ") {
							started = append(started, line)
						}
					}
					if len(started) != 1 || !strings.Contains(started[0], "--model "+tc.want+" ") {
						t.Errorf("вызовы Kilo = %q; want один новый вызов роли с --model %s", started, tc.want)
					}
					return
				}
				want := tc.refusal + map[string]string{"policy": policyPath, "defaults": defaultsPath}[tc.file]
				if code != 1 || out != "" || !strings.Contains(errs, "Команда отклонена, состояние не изменено") ||
					!strings.Contains(errs, want) {
					t.Fatalf("%s() = %d, stdout = %q, stderr = %q; want отказ с причиной %q", name, code, out, errs, want)
				}
				if tc.name == "nowhere" && !strings.Contains(errs, " или в политике ТП "+policyPath) {
					t.Errorf("%s() stderr = %q; want причина называет и политику %s", name, errs, policyPath)
				}
				if len(kiloCalls(t, kiloDir)) != calls || asks != asked {
					t.Errorf("%s() запустил %d вызовов и обратился к GitHub %d раз; want без ролей и без обращений", name,
						len(kiloCalls(t, kiloDir))-calls, asks-asked)
				}
				if after := attemptOf(t, db, task); after.Stage != before.Stage || after.Reason != before.Reason {
					t.Errorf("попытка = %+v; want прежняя %+v: состояние не изменено", after, before)
				}
			})
		}
	}
}

// kiloCalls returns the commands the stand-in of Kilo was started with, one per line of its log
// that begins a command — `--version`, `agent list` or `run …`; the other lines of the log are
// the lines of the message of a call. None before the first call.
func kiloCalls(t *testing.T, kiloDir string) []string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(kiloDir, "args"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(content)), "\n") {
		if strings.HasPrefix(line, "--version") || strings.HasPrefix(line, "agent list") || strings.HasPrefix(line, "run ") {
			calls = append(calls, line)
		}
	}
	return calls
}

// TestTheExampleOfTheDefaultsIsReadByTheLoaderAndNamesEveryBuiltInValue covers change 003,
// section 2.3: deploy/defaults.example.json is read by the loader of the defaults without an
// error, names every key that has a value built into the program with that value — the source of
// each is defaults —, and does not name the model. An operator who copies the sample onto the
// host without editing it holds a valid file that does not start the service with a model that
// does not exist: without a model named the service does not start, with the cause.
func TestTheExampleOfTheDefaultsIsReadByTheLoaderAndNamesEveryBuiltInValue(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "deploy", "defaults.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	// copied is the installation of an operator who copied the sample next to the database
	// without editing it; empty is an installation without the file — the values built into the
	// program.
	db := filepath.Join(t.TempDir(), "km.sqlite")
	if err := os.WriteFile(policy.DefaultsPath(db), example, 0644); err != nil {
		t.Fatal(err)
	}
	copied, err := policy.LoadDefaults(db)
	if err != nil {
		t.Fatalf("LoadDefaults() образца = %v; want файл читается без ошибки", err)
	}
	empty, err := policy.LoadDefaults(filepath.Join(t.TempDir(), "km.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if copied.DefaultsPath != policy.DefaultsPath(db) || copied.DefaultsVersion != sha256Of(string(example)) ||
		copied.DefaultsAbsent {
		t.Errorf("LoadDefaults() образца: путь %s, версия %s, отсутствует %t; want путь %s и версия байтов образца",
			copied.DefaultsPath, copied.DefaultsVersion, copied.DefaultsAbsent, policy.DefaultsPath(db))
	}
	// The model is the one key without a value built into the program: the sample must not name
	// it, so its effective value is the one built in — none.
	settings, builtIn := copied.Settings(), empty.Settings()
	if len(settings) != len(builtIn) {
		t.Fatalf("settings образца: %d элементов; want по одному на каждый из %d ключей", len(settings), len(builtIn))
	}
	for key, want := range builtIn {
		got := settings[key]
		switch {
		case key == "model":
			if got.Value != nil || got.Source != policy.SourceBuiltIn {
				t.Errorf("settings[model] = %+v; want nil из built-in: образец не называет модель", got)
			}
		case got.Source != policy.SourceDefaults:
			t.Errorf("settings[%q] = %+v; want значение из defaults: образец не называет ключ", key, got)
		case got.Value != want.Value:
			t.Errorf("settings[%q] = %+v; want вшитое значение %v из defaults", key, got, want.Value)
		}
	}
	if err := copied.WithoutModel(); err == nil || !strings.HasPrefix(err.Error(), "не задана модель ролей") {
		t.Errorf("WithoutModel() образца = %v; want причина «не задана модель ролей»: служба с образцом не запускается", err)
	}
}

// TestComposeAndTheEnvExampleKeepTheProjectAsTheOnlyLeadVariable covers change 003, section 8.1:
// the service leader of compose.yml passes --worktrees, --model, --interval, --label and
// --merge-method no more — the values come from the file of the defaults or from the policy of
// the project —, and of the variables KILO_MAN_LEAD_* compose.yml and .env.example name
// KILO_MAN_LEAD_PROJECT alone, until the service leads many projects (M4-01). The parameters of
// the containers stay in .env.example, and the comment that came in place of the five variables
// names the file of the defaults and the model in it.
func TestComposeAndTheEnvExampleKeepTheProjectAsTheOnlyLeadVariable(t *testing.T) {
	compose, err := os.ReadFile(filepath.Join("..", "..", "compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	// Every variable KILO_MAN_LEAD_* either file names is the project of the service.
	lead := regexp.MustCompile(`KILO_MAN_LEAD_[A-Z_]*`)
	for name, content := range map[string]string{"compose.yml": string(compose), ".env.example": string(env)} {
		others := map[string]bool{}
		for _, variable := range lead.FindAllString(content, -1) {
			if variable != "KILO_MAN_LEAD_PROJECT" {
				others[variable] = true
			}
		}
		if len(others) > 0 {
			t.Errorf("%s называет переменные %v; want только KILO_MAN_LEAD_PROJECT до M4-01", name,
				slices.Sorted(maps.Keys(others)))
		}
	}
	// service is the block of the service leader of compose.yml without its comments: from its
	// name to the next service or key of the file, across the empty lines inside it.
	lines := strings.Split(string(compose), "\n")
	start := -1
	for i, line := range lines {
		if line == "  leader:" {
			start = i
		}
	}
	if start < 0 {
		t.Fatal("в compose.yml нет сервиса leader")
	}
	var service []string
	for _, line := range lines[start+1:] {
		if line != "" && !strings.HasPrefix(line, "    ") {
			break // the next service or a key of the file: an empty line does not end the block
		}
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			service = append(service, line)
		}
	}
	command := strings.Join(service, "\n")
	if !strings.Contains(command, "--lead") || !strings.Contains(command, "${KILO_MAN_LEAD_PROJECT") {
		t.Errorf("сервис leader без --lead или без --project ${KILO_MAN_LEAD_PROJECT}:\n%s", command)
	}
	var passed []string
	for _, flag := range []string{"--worktrees", "--model", "--interval", "--label", "--merge-method"} {
		if strings.Contains(command, flag) {
			passed = append(passed, flag)
		}
	}
	if len(passed) > 0 {
		t.Errorf("сервис leader передаёт флаги %s; want значения из файла умолчаний или политики ТП:\n%s",
			strings.Join(passed, ", "), command)
	}
	// The parameters of the containers stay, and the comment names the file of the defaults.
	for _, key := range []string{"KILO_MAN_COORDINATOR_IMAGE", "KILO_MAN_EXECUTOR_IMAGE", "KILO_MAN_COORDINATOR_DATA",
		"KILO_MAN_EXECUTOR_DATA", "KILO_MAN_SECRETS_DIR", "KILO_MAN_UID", "KILO_MAN_GID", "DOCKER_GID",
		"KILO_MAN_SLOTS", "KILO_MAN_WEB_HOST", "KILO_MAN_WEB_USER", "KILO_MAN_WEB_TLS_CERT",
		"KILO_MAN_WEB_TLS_KEY", "KILO_MAN_WEB_LISTEN", "KILO_MAN_WEB_PORT", "KILO_MAN_ANGIE_IMAGE",
		"KILO_MAN_LEAD_PROJECT"} {
		if !strings.Contains(string(env), "\n"+key+"=") {
			t.Errorf("в .env.example нет параметра %s", key)
		}
	}
	if !strings.Contains(string(env), "defaults.json") || !strings.Contains(string(env), "model") {
		t.Errorf("комментарий .env.example не называет файл умолчаний и место модели в нём")
	}
}

// TestPolicyRefusesTheBaseOfTheFormerSchemaUntilTheCoordinatorMigrates pins what the update of
// the stand says about checking the file of the defaults (docs/deploy.md, «Обновление стенда»):
// policy opens the base for reading only and does not migrate it, so against the base of a
// stand at the version before migration 8 — where the update from the version before the file
// of the defaults starts — it answers 1 with the cause and the pointer at the coordinator,
// whatever the file says. The first start of the coordinator of the new version adds the
// columns; after it policy answers 0 and describes the file. The file is checked after that
// start, not before it.
func TestPolicyRefusesTheBaseOfTheFormerSchemaUntilTheCoordinatorMigrates(t *testing.T) {
	db := filepath.Join(t.TempDir(), "km.sqlite")
	defaultsOf(t, db, defaultsOfTheInstallation)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// former is the base before migration 8, as a stand at the version before the file of the
	// defaults left it — the way the reader of the panel is tested against it.
	former, err := sql.Open("sqlite", "file:"+db+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`ALTER TABLE notices DROP COLUMN defaults_version`, `ALTER TABLE notices DROP COLUMN flags_version`,
		`ALTER TABLE decisions DROP COLUMN defaults_version`, `ALTER TABLE decisions DROP COLUMN flags_version`,
		`DELETE FROM schema_migrations WHERE version = 8`,
	} {
		if _, err := former.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := former.Close(); err != nil {
		t.Fatal(err)
	}
	// command runs policy over the base and returns its code and the streams.
	command := func() (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"policy", "--db", db}, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	// Before the coordinator started: the refusal names the base, the missing column and the one
	// who migrates; the file is not described and nothing goes to stdout.
	code, out, errs := command()
	cause := fmt.Sprintf("база %s: база создана прежней схемой: нет столбца decisions.defaults_version; "+
		"запустите координатор этой версии, панель базу не обновляет", db)
	if code != 1 || out != "" || !strings.Contains(errs, cause) {
		t.Errorf("policy() над базой прежней схемы = %d, stdout = %q, stderr = %q; want 1 с причиной %q",
			code, out, errs, cause)
	}
	// The first start of the coordinator of the new version adds the columns; from then on the
	// command describes the file.
	migrated, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() базы прежней схемы error = %v", err)
	}
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}
	code, out, errs = command()
	if code != 0 || errs != "" || !strings.Contains(out, sha256Of(defaultsOfTheInstallation)) {
		t.Errorf("policy() после старта координатора = %d, stdout = %q, stderr = %q; want 0 с версией файла умолчаний",
			code, out, errs)
	}
}
