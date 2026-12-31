package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// fakeDocker speaks the protocol of the Docker Engine API for the CLI tests: it records every
// request, answers the creation with refuse when set, starts the container of call 1 when started
// is set, and knows either an exited container of call 1 or none at all.
type fakeDocker struct {
	mu       sync.Mutex
	requests []string
	body     string // the body of the last creation
	refuse   int    // status of the creation when set
	exited   bool   // the daemon has the container of call 1, not running
	started  bool   // the daemon started the container of call 1 and answers its start
	server   *httptest.Server
}

func newFakeDocker(t *testing.T) *fakeDocker {
	t.Helper()
	docker := &fakeDocker{}
	docker.server = httptest.NewServer(docker)
	t.Cleanup(docker.server.Close)
	return docker
}

func (d *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, r.Method+" "+r.URL.RequestURI())
	refuse, exited, started := d.refuse, d.exited, d.started
	if r.URL.Path == "/containers/create" {
		d.body = string(body)
	}
	d.mu.Unlock()
	switch {
	case r.URL.Path == "/containers/create" && refuse != 0:
		w.WriteHeader(refuse)
		io.WriteString(w, `{"message":"driver failed"}`)
	case r.URL.Path == "/containers/create":
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"Id":"id-1","Warnings":[]}`)
	case started && strings.HasSuffix(r.URL.Path, "/start"):
		w.WriteHeader(http.StatusNoContent)
	case exited && strings.HasSuffix(r.URL.Path, "/json"):
		io.WriteString(w, `{"Id":"id-1","State":{"Status":"exited","Running":false},"Config":{"Labels":{"kilo-man.call":"1"}}}`)
	case exited:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"No such container"}`)
	}
}

// syncBuffer is a writer the serving goroutine writes to while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// service is a command that serves until its context ends, with its exit code.
type service struct {
	code   int
	stderr *syncBuffer
	done   chan struct{}
}

// startService runs the serving command in its own goroutine. The command ends by the context
// the test cancels.
func startService(serve func(stderr *syncBuffer) int) *service {
	started := &service{stderr: &syncBuffer{}, done: make(chan struct{})}
	go func() {
		started.code = serve(started.stderr)
		close(started.done)
	}()
	return started
}

// stop ends the service and returns its exit code.
func (s *service) stop(t *testing.T, ctxCancel context.CancelFunc) int {
	t.Helper()
	ctxCancel()
	select {
	case <-s.done:
		return s.code
	case <-time.After(10 * time.Second):
		t.Fatalf("сервис не завершился после отмены контекста")
		return -1
	}
}

// awaitText waits until the writer holds the text.
func awaitText(t *testing.T, written *syncBuffer, text string) string {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if got := written.String(); strings.Contains(got, text) {
			return got
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("в выводе нет %q:\n%s", text, written.String())
		}
	}
}

// issueState9 is the request every step of the task of issue 9 begins with: the state of the
// issue, read before anything else, since an issue closed outside the service ends the attempt.
const issueState9 = "GET /repos/example/tp/issues/9"

// labelsOf9 is the request that follows the label of the wait on issue 9: the labels of the
// issue, read so that the other statuses — status:ready, status:review — leave it.
const labelsOf9 = "GET /repos/example/tp/issues/9/labels?page=1&per_page=100"

// reservedTask saves a task with its active attempt and slot and returns the database path.
func reservedTask(t *testing.T) (string, store.Reservation) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: "I_9", Number: 9,
		Title: "Один слот", Body: "Тело", URL: "https://github.com/example/tp/issues/9"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	return path, reserved
}

// unconfirmed records an unknown call of the task with the reason.
func unconfirmed(t *testing.T, st *store.Store, attempt int64, reason string) store.Call {
	t.Helper()
	ctx := context.Background()
	call, err := st.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	call.State, call.Err = store.CallUnknown, reason
	if err := st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	return call
}

// slotReleased checks that the attempt holds no slot anymore.
func slotReleased(t *testing.T, path string, attempt int64) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Slot(context.Background(), attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот не освобождён: %v", err)
	}
}

func TestRunInContainerHandsTheCallToTheExecutor(t *testing.T) {
	root := t.TempDir()
	db, reserved := reservedTask(t)
	docker := newFakeDocker(t)
	docker.refuse = http.StatusInternalServerError
	envFirst := filepath.Join(root, "github.env")
	envSecond := filepath.Join(root, "executor.env")
	for path, content := range map[string]string{
		envFirst:  "# учётные данные роли\nGITHUB_TOKEN=secret-example\n",
		envSecond: "KILO_MAN_KILO=/opt/kilo/bin/kilo\nEMPTY=\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	worktree := filepath.Join(root, "issue-9")
	args := []string{"run", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--repo", "/work/tp",
		"--worktree", worktree, "--branch", "feature/9-single-slot", "--role", "developer", "--model", "provider/model",
		"--timeout", "1m", "--message", "Выполни issue #9",
		"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--executor-user", "1000:1000", "--executor-binds", "/srv/work:/work",
		"--executor-binds", "/srv/logs:/var/log/kilo-man:ro",
		"--executor-env-file", envFirst, "--executor-env-file", envSecond, "--docker", docker.server.URL}

	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	var result callResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("code = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
	}
	// Docker refused the container: nothing ran, and the missing container confirms the stop.
	if code != 1 || result.State != store.CallStopped || result.Session != "" ||
		!strings.Contains(result.Error, "контейнер вызова не создан") || !strings.Contains(result.Error, "статус 500") ||
		!strings.Contains(result.Error, "остановка подтверждена: контейнера вызова kilo-man-call-1 нет в Docker") {
		t.Errorf("run() = %d, %+v, stderr = %q; want остановленный вызов с причиной отказа Docker", code, result, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Вызов 1: stopped: ") {
		t.Errorf("stderr = %q; want строка о вызове с причиной", stderr.String())
	}
	if _, err := os.Stat(worktree); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("в контейнерном режиме координатор подготовил worktree локально: %v", err)
	}
	docker.mu.Lock()
	body, requests := docker.body, append([]string(nil), docker.requests...)
	docker.mu.Unlock()
	if len(requests) == 0 || requests[0] != "POST /containers/create?name=kilo-man-call-1" {
		t.Fatalf("запросы Docker = %q; want создание контейнера вызова 1", requests)
	}
	var created struct {
		Image      string
		User       string
		Env        []string
		Labels     map[string]string
		HostConfig struct {
			Binds       []string
			NetworkMode string
			CapDrop     []string
			SecurityOpt []string
		}
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("тело создания не читается: %v", err)
	}
	if created.Image != "kilo-man-executor:test" || created.User != "1000:1000" ||
		created.HostConfig.NetworkMode != "kilo-man_internal" || created.Labels["kilo-man.call"] != "1" ||
		strings.Join(created.HostConfig.Binds, "|") != "/srv/work:/work|/srv/logs:/var/log/kilo-man:ro" ||
		strings.Join(created.Env, "|") != "GITHUB_TOKEN=secret-example|KILO_MAN_KILO=/opt/kilo/bin/kilo|EMPTY=" {
		t.Errorf("контейнер = %s; want образ, пользователь, сеть, метка, монтирования и окружение из флагов", body)
	}
	if strings.Join(created.HostConfig.CapDrop, ",") != "ALL" ||
		strings.Join(created.HostConfig.SecurityOpt, ",") != "no-new-privileges:true" {
		t.Errorf("контейнер = %s; want без capabilities и с no-new-privileges, как шаблон исполнителя", body)
	}
	slotReleased(t, db, reserved.Attempt.ID)
}

func TestRunRefusesIncompleteExecutorSettings(t *testing.T) {
	db, reserved := reservedTask(t)
	base := []string{"run", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--repo", "/work/tp",
		"--worktree", "/work/issue-9", "--branch", "feature/9", "--role", "developer", "--model", "provider/model",
		"--message", "Выполни issue #9"}
	for _, tc := range []struct {
		name, extra, want string
	}{
		{name: "image without network", extra: "--executor-image kilo-man-executor:test", want: "--executor-network"},
		{name: "unreadable env file", extra: "--executor-image i --executor-network n --executor-env-file /absent/env", want: "файл окружения"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(append(append([]string{}, base...), strings.Fields(tc.extra)...), &stdout, &stderr); code != 2 ||
				stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("run() = %d, stdout = %q, stderr = %q; want 2 и причину с %q", code, stdout.String(), stderr.String(), tc.want)
			}
		})
	}
	if pending, err := countCalls(t, db); err != nil || pending != 0 {
		t.Errorf("после отказа в базе %d вызовов, %v; want 0", pending, err)
	}
}

func TestRunRefusesTheCoordinatorTokenInTheEnvFileOfTheExecutor(t *testing.T) {
	// Токен координатора — не учётные данные роли: файл окружения исполнителя с ним отклоняется
	// до запуска чего-либо, чтобы в контейнерном режиме он не дошёл до агентов. Значение токена
	// в сообщении об ошибке не называется.
	db, _ := reservedTask(t)
	envFile := filepath.Join(t.TempDir(), "executor.env")
	if err := os.WriteFile(envFile, []byte("GH_TOKEN=role\nKILO_MAN_GITHUB_TOKEN=coordinator-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "--db", db, "--task", "1", "--repo", "/work/tp", "--worktree", "/work/issue-9",
		"--branch", "feature/9", "--role", "developer", "--model", "provider/model", "--message", "Выполни issue #9",
		"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--executor-env-file", envFile, "--docker", "/var/run/docker.sock"}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "KILO_MAN_GITHUB_TOKEN не передаётся ролям") ||
		strings.Contains(stderr.String(), "coordinator-secret") {
		t.Errorf("run() = %d, stdout = %q, stderr = %q; want 2 с отказом без значения токена",
			code, stdout.String(), stderr.String())
	}
	if pending, err := countCalls(t, db); err != nil || pending != 0 {
		t.Errorf("после отказа в базе %d вызовов, %v; want 0", pending, err)
	}
}

// countCalls returns the number of the recorded calls.
func countCalls(t *testing.T, path string) (int, error) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	calls, err := st.UnconfirmedCalls(context.Background())
	if err != nil {
		return 0, err
	}
	return len(calls), nil
}

func TestConfirmReportsTheRecheckOfTheTask(t *testing.T) {
	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	call := unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена: контейнер вызова работает")
	confirm := func(extra ...string) (int, confirmResult, string) {
		t.Helper()
		args := append([]string{"confirm", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID))}, extra...)
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		var result confirmResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil && stdout.Len() > 0 {
			t.Fatalf("code = %d, stdout = %q: %v", code, stdout.String(), err)
		}
		return code, result, stderr.String()
	}

	// Without the task there is nothing to recheck: usage and code 2.
	var stdout, usage bytes.Buffer
	if code := run([]string{"confirm", "--db", db}, &stdout, &usage); code != 2 || stdout.Len() != 0 ||
		!strings.Contains(usage.String(), "kilo-man confirm") {
		t.Errorf("confirm без --task = %d, stdout = %q, stderr = %q; want 2 и справку", code, stdout.String(), usage.String())
	}
	if code, _, stderr := confirm("--task", "0"); code != 2 || !strings.Contains(stderr, "--task") {
		t.Errorf("confirm с --task 0 = %d, stderr = %q; want 2 и подсказку", code, stderr)
	}

	// Local mode: nothing confirms the stop, the call stays unknown with its reason.
	if code, result, stderr := confirm(); code != 1 || result.Call != call.ID || result.State != store.CallUnknown ||
		!strings.Contains(result.Reason, "нет контейнера") || !strings.Contains(result.Reason, "контейнер вызова работает") ||
		stderr != "" {
		t.Errorf("confirm() в локальном режиме = %d, %+v, stderr = %q; want неизвестное состояние с причиной", code, result, stderr)
	}

	// Container mode: Docker has no container of the call, so nothing of the call runs.
	docker := newFakeDocker(t)
	if code, result, stderr := confirm("--executor-image", "kilo-man-executor:test", "--executor-network",
		"kilo-man_internal", "--docker", docker.server.URL); code != 0 || result.Call != call.ID ||
		result.State != store.CallStopped || !strings.Contains(result.Reason, "контейнер вызова работает") ||
		!strings.Contains(result.Reason, "остановка подтверждена") || stderr != "" {
		t.Errorf("confirm() в контейнерном режиме = %d, %+v, stderr = %q; want остановленный вызов с прежней причиной", code, result, stderr)
	}
	slotReleased(t, db, reserved.Attempt.ID)
	if code, result, _ := confirm("--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--docker", docker.server.URL); code != 0 || result.Call != 0 || result.State != "" || result.Reason == "" {
		t.Errorf("confirm() без неподтверждённого вызова = %d, %+v; want нулевой вызов с причиной", code, result)
	}
	if code, _, stderr := confirm("--task", strconv.Itoa(int(reserved.Task.ID+1))); code != 1 || !strings.Contains(stderr, "отсутствует") {
		t.Errorf("confirm неизвестной задачи = %d, stderr = %q; want 1 и причину", code, stderr)
	}
}

// TestDispatchRecoverConfirmsTheStopByTheContainer runs the check after a restart through
// dispatch in the container mode: the stand-in of Docker has the container of the call, not
// running, so the inspection confirms the stop and the attempt goes on from the interrupted
// first call. The run handed the call to its executor before the restart, so the role may have
// worked; a call that never reached its executor goes to the human instead
// (TestDispatchRecoverKeepsTheFirstCallThatNeverReachedTheExecutorWithTheHuman). Without the
// flags of the executor the same check ends in the human (TestDispatchRecoverAndRecheck).
func TestDispatchRecoverConfirmsTheStopByTheContainer(t *testing.T) {
	// GitHub: no pull request of the branch yet; everything else is refused.
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/example/tp/pulls") {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	call := unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает")
	// The run handed the call to its executor before the restart cut it off: the role may have worked.
	if err := st.PostCall(context.Background(), call.ID); err != nil {
		t.Fatalf("PostCall() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	docker := newFakeDocker(t)
	docker.exited = true

	args := []string{"dispatch", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--repo", "/work/tp", "--worktree", "/work/issue-9", "--branch", "feature/9-single-slot",
		"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
		"--reviewer", "reviewer-bot", "--model", "provider/model", "--recover",
		"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--docker", docker.server.URL}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	var result dispatch.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("dispatch --recover = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
	}
	// The inspection confirmed the stop: the first call is journalled as interrupted and the
	// attempt waits for the pull request, as after the check in the tests of the dispatcher.
	if code != 0 || stderr.String() != "" || result.Stage != store.StageWaitingPR || result.SHA != "" ||
		!strings.Contains(result.Reason, "прерван перезапуском") || !strings.Contains(result.Reason, "feature/9-single-slot") {
		t.Errorf("dispatch --recover = %d, %s, stderr = %q; want %s с причиной о прерванном вызове",
			code, stdout.String(), stderr.String(), store.StageWaitingPR)
	}
	// Docker: the container of the call was inspected and removed; nothing was created.
	docker.mu.Lock()
	asked := append([]string(nil), docker.requests...)
	docker.mu.Unlock()
	if want := "GET /containers/kilo-man-call-1/json|DELETE /containers/kilo-man-call-1"; strings.Join(asked, "|") != want {
		t.Errorf("Docker = %q; want %q", asked, want)
	}
	if want := issueState9 + "|GET /repos/example/tp/pulls?base=develop&head=example%3Afeature%2F9-single-slot&page=1&per_page=100&state=open"; strings.Join(requests, "|") != want {
		t.Errorf("GitHub = %q; want чтение состояния issue, затем только поиск PR: %q", requests, want)
	}
	if st, err = store.Open(db); err != nil {
		t.Fatalf("store.Open() после сверки error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if saved, err := st.Call(context.Background(), call.ID); err != nil || saved.State != store.CallStopped ||
		!strings.Contains(saved.Err, "остановка подтверждена: контейнер вызова kilo-man-call-1 не работает") ||
		saved.StopCheckedAt.IsZero() || saved.PostedAt.IsZero() || !saved.ReportedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов со временем сверки и передачи и без отчёта исполнителя", saved, err)
	}
	slotReleased(t, db, reserved.Attempt.ID)
}

// TestDispatchSendsTheFirstCallTheExecutorEndedBeforeItsProcessToTheHuman runs the plain step of
// dispatch in the container mode against the stand-in of Docker and the real executor, served by
// the test at the address it hands to every call. Docker starts the container, the executor takes
// the call and tells at once how it ended: the clone of the target project is missing, so the
// preparation fails at fetch before any process — stopped with a cause, without a session and
// without a log. The executor reads the file system of the machine the test runs on, so both
// paths lie in the directory of the test: a worktree that exists there already, as /work/issue-9
// on a stand, spares the fetch and fails the preparation with another cause. The attempt goes to
// the human with the cause and the label, and no pull request is looked for: the role produced
// nothing, and the next step would fail the same way.
func TestDispatchSendsTheFirstCallTheExecutorEndedBeforeItsProcessToTheHuman(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		io.WriteString(w, `[{"name":"status:needs-human"}]`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, reserved := reservedTask(t)
	docker := newFakeDocker(t)
	docker.started = true
	executor, err := runner.NewExecutor(runner.NewKilo(filepath.Join(t.TempDir(), "kilo")),
		filepath.Join(t.TempDir(), "logs"))
	if err != nil {
		t.Fatalf("NewExecutor() error = %v", err)
	}
	served := httptest.NewServer(executor)
	t.Cleanup(served.Close)
	former := runner.ExecutorAddress
	runner.ExecutorAddress = func(int64) string { return served.URL }
	t.Cleanup(func() { runner.ExecutorAddress = former })

	// Both paths belong to the test alone and nothing exists there: the executor fails at fetch
	// on every machine, whatever lies in /work.
	root := t.TempDir()
	repo, worktree := filepath.Join(root, "tp"), filepath.Join(root, "issue-9")
	args := []string{"dispatch", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--repo", repo, "--worktree", worktree, "--branch", "feature/9-single-slot",
		"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
		"--reviewer", "reviewer-bot", "--model", "provider/model",
		"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--docker", docker.server.URL}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	var result dispatch.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("dispatch = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
	}
	// The reason of the journal is the cause the executor told: the preparation failed at fetch —
	// in the clone of the test, which is missing on every machine.
	if code != 0 || stderr.String() != "" || result.Stage != store.StageNeedsHuman || result.SHA != "" ||
		!strings.Contains(result.Reason, "вызов developer первой выдачи") ||
		!strings.Contains(result.Reason, "fetch в "+repo) {
		t.Errorf("dispatch = %d, %s, stderr = %q; want %s с причиной подготовки внутри исполнителя",
			code, stdout.String(), stderr.String(), store.StageNeedsHuman)
	}
	// The state of the issue, the label and the reading of the labels that follows it are the
	// only requests to GitHub: no pull request was looked for.
	if want := issueState9 + "|POST /repos/example/tp/issues/9/labels|" + labelsOf9; strings.Join(requests, "|") != want {
		t.Errorf("GitHub = %q; want чтение состояния issue, постановку метки и чтение меток issue: %q", requests, want)
	}
	// Docker made and started the container of the call; the call is gone from Docker, and that
	// is what confirmed its stop.
	docker.mu.Lock()
	asked := strings.Join(docker.requests, "|")
	docker.mu.Unlock()
	if !strings.HasPrefix(asked, "POST /containers/create?name=kilo-man-call-1|") || !strings.Contains(asked, "/start") ||
		!strings.Contains(asked, "/json") {
		t.Errorf("Docker = %q; want создание и запуск контейнера вызова, затем осмотр", asked)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после шага error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	call, err := st.Call(ctx, 1)
	if err != nil || call.State != store.CallStopped || call.Session != "" || !strings.Contains(call.Err, "fetch") ||
		call.PostedAt.IsZero() || call.ReportedAt.IsZero() || !call.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов с причиной исполнителя, временем передачи и отчёта, "+
			"без сессии", call, err)
	}
	entries, err := st.Events(ctx, reserved.Attempt.ID)
	if err != nil || len(entries) != 1 || entries[0].Stage != store.StageNeedsHuman ||
		entries[0].CallID != call.ID || entries[0].Role != runner.RoleDeveloper || entries[0].Reason != result.Reason {
		t.Errorf("Events() = %+v, %v; want одна запись needs-human с вызовом %d и причиной", entries, err, call.ID)
	}
	slotReleased(t, db, reserved.Attempt.ID)
}

// TestDispatchRecoverKeepsTheFirstCallThatNeverReachedTheExecutorWithTheHuman runs the same check
// for a first call whose executor never got it, as when Docker is not reached at the start of
// the call: the inspection confirms the stop and the record gets the time of the check, but the
// role could not have started. The attempt goes to the human with the cause and the label, and
// no pull request is looked for: nothing says a working role was cut off.
func TestDispatchRecoverKeepsTheFirstCallThatNeverReachedTheExecutorWithTheHuman(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		io.WriteString(w, `[{"name":"status:needs-human"}]`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	call := unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	docker := newFakeDocker(t)
	docker.exited = true

	args := []string{"dispatch", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--repo", "/work/tp", "--worktree", "/work/issue-9", "--branch", "feature/9-single-slot",
		"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
		"--reviewer", "reviewer-bot", "--model", "provider/model", "--recover",
		"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--docker", docker.server.URL}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	var result dispatch.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("dispatch --recover = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
	}
	if code != 0 || stderr.String() != "" || result.Stage != store.StageNeedsHuman || result.SHA != "" ||
		!strings.Contains(result.Reason, "вызов developer первой выдачи") ||
		!strings.Contains(result.Reason, "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает") {
		t.Errorf("dispatch --recover = %d, %s, stderr = %q; want %s с причиной вызова",
			code, stdout.String(), stderr.String(), store.StageNeedsHuman)
	}
	// The state of the issue, the label and the reading of the labels that follows it are the
	// only requests to GitHub: no pull request was looked for.
	if want := issueState9 + "|POST /repos/example/tp/issues/9/labels|" + labelsOf9; strings.Join(requests, "|") != want {
		t.Errorf("GitHub = %q; want чтение состояния issue, постановку метки и чтение меток issue: %q", requests, want)
	}
	if st, err = store.Open(db); err != nil {
		t.Fatalf("store.Open() после сверки error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if saved, err := st.Call(ctx, call.ID); err != nil || saved.State != store.CallStopped ||
		!strings.Contains(saved.Err, "остановка подтверждена: контейнер вызова kilo-man-call-1 не работает") ||
		saved.StopCheckedAt.IsZero() || !saved.PostedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов со временем сверки и без времени передачи", saved, err)
	}
	entries, err := st.Events(ctx, reserved.Attempt.ID)
	if err != nil || len(entries) != 1 || entries[0].Stage != store.StageNeedsHuman ||
		entries[0].CallID != call.ID || entries[0].Role != runner.RoleDeveloper || entries[0].Reason != result.Reason {
		t.Errorf("Events() = %+v, %v; want одна запись needs-human с вызовом %d и причиной, без записи о прерывании",
			entries, err, call.ID)
	}
	slotReleased(t, db, reserved.Attempt.ID)
}

// TestDispatchSendsTheFirstCallFailedBeforeTheStartToTheHuman runs the plain step of dispatch in
// the container mode against the stand-ins of Docker and GitHub: Docker refuses the container of
// the call, so the role never starts. The run itself confirms the stop by its inspection, and
// the reason of the call ends with that confirmation, as the reason of a call cut off by a
// restart does. The attempt goes to the human with the cause and the label, and no pull request
// is looked for: the developer opened none.
func TestDispatchSendsTheFirstCallFailedBeforeTheStartToTheHuman(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		io.WriteString(w, `[{"name":"status:needs-human"}]`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, reserved := reservedTask(t)
	docker := newFakeDocker(t)
	docker.refuse = http.StatusInternalServerError

	args := []string{"dispatch", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--repo", "/work/tp", "--worktree", "/work/issue-9", "--branch", "feature/9-single-slot",
		"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
		"--reviewer", "reviewer-bot", "--model", "provider/model",
		"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--docker", docker.server.URL}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	var result dispatch.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("dispatch = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
	}
	if code != 0 || stderr.String() != "" || result.Stage != store.StageNeedsHuman || result.SHA != "" ||
		!strings.Contains(result.Reason, "вызов developer первой выдачи") ||
		!strings.Contains(result.Reason, "контейнер вызова не создан") {
		t.Errorf("dispatch = %d, %s, stderr = %q; want %s с причиной вызова",
			code, stdout.String(), stderr.String(), store.StageNeedsHuman)
	}
	// The state of the issue, the label and the reading of the labels that follows it are the
	// only requests to GitHub: no pull request was looked for.
	if want := issueState9 + "|POST /repos/example/tp/issues/9/labels|" + labelsOf9; strings.Join(requests, "|") != want {
		t.Errorf("GitHub = %q; want чтение состояния issue, постановку метки и чтение меток issue: %q", requests, want)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после шага error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	// The run itself confirmed the stop: the record keeps the cause of Docker and no time of a check.
	call, err := st.Call(ctx, 1)
	if err != nil || call.State != store.CallStopped || call.Session != "" || !call.StopCheckedAt.IsZero() ||
		!strings.Contains(call.Err, "контейнер вызова не создан") || !strings.Contains(call.Err, "остановка подтверждена") {
		t.Errorf("Call() = %+v, %v; want остановленный вызов без сессии и времени сверки, с причиной отказа Docker",
			call, err)
	}
	entries, err := st.Events(ctx, reserved.Attempt.ID)
	if err != nil || len(entries) != 1 || entries[0].Stage != store.StageNeedsHuman ||
		entries[0].CallID != call.ID || entries[0].Role != runner.RoleDeveloper || entries[0].Reason != result.Reason {
		t.Errorf("Events() = %+v, %v; want одна запись needs-human с вызовом %d и причиной", entries, err, call.ID)
	}
	slotReleased(t, db, reserved.Attempt.ID)
}

// fixedRoles is an executor of the roles that answers every request with the same error.
type fixedRoles struct{ err error }

func (f fixedRoles) Assign(context.Context, int64, string, string) (store.Workspace, error) {
	return store.Workspace{}, f.err
}

func (f fixedRoles) Call(context.Context, int64, runner.Command) (store.Call, error) {
	return store.Call{}, f.err
}

func (f fixedRoles) Recheck(context.Context, store.Call) (store.Call, error) {
	return store.Call{}, f.err
}

// TestLeadingHandsTheCallsOfTheRunnerOver checks what the service gets as the executor of the
// roles: the executor of the runner wrapped so that every call is handed over to the executor of
// the call, with the check of the calls still the one of the same executor; a stand-in that is
// not the executor of the runner is passed by unchanged.
func TestLeadingHandsTheCallsOfTheRunnerOver(t *testing.T) {
	run := &runner.Calls{}
	if handed, ok := leading(run).(runner.Handover); !ok || handed.Calls != run {
		t.Errorf("leading(*runner.Calls) = %T; want runner.Handover над тем же исполнителем", leading(run))
	}
	standIn := fixedRoles{}
	if got := leading(standIn); got != standIn {
		t.Errorf("leading(двойник) = %T; want тот же двойник", got)
	}
}

// TestDispatchBuildsTheRolesByTheExecutorFlags replaces the builder of the roles to see which
// mode dispatch chose: with the image and the network of the executor the roles are built for
// the containers of the calls, without them for the local Kilo CLI. The image without the
// network is refused before the roles are built.
func TestDispatchBuildsTheRolesByTheExecutorFlags(t *testing.T) {
	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	// GitHub is asked for nothing but the state of the issue while the role of the call still
	// works, and its refusal to answer changes nothing.
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	// The builder records the boundary it was given and returns an executor whose check
	// reports the role of the call as still working.
	type built struct {
		containers bool
		spec       runner.ExecutorSpec
		workspace  runner.Workspace
		kilo       string
	}
	var made []built
	former := buildCalls
	buildCalls = func(st *store.Store, containers runner.Containers, spec runner.ExecutorSpec,
		workspace runner.Workspace, kilo string, slots int, logDir string) (dispatch.Roles, error) {
		made = append(made, built{containers: containers != nil, spec: spec, workspace: workspace, kilo: kilo})
		return fixedRoles{err: runner.ErrRoleRunning}, nil
	}
	t.Cleanup(func() { buildCalls = former })

	command := func(storage string, extra ...string) []string {
		args := []string{"dispatch", "--db", storage, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
			"--repo", "/work/tp", "--worktree", "/work/issue-9", "--branch", "feature/9-single-slot",
			"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
			"--reviewer", "reviewer-bot", "--model", "provider/model", "--recover"}
		return append(args, extra...)
	}
	perform := func(args []string) (int, dispatch.Result, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		var result dispatch.Result
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil && stdout.Len() > 0 {
			t.Fatalf("dispatch(%q) = %d, stdout = %q, stderr = %q; want JSON результата", args, code, stdout.String(), stderr.String())
		}
		return code, result, stderr.String()
	}
	step := func(extra ...string) (int, dispatch.Result, string) {
		t.Helper()
		return perform(command(db, extra...))
	}
	// The check reached the stand-in of the executor both times: the role is reported as working.
	want := dispatch.Result{Stage: store.StageDeveloping, Reason: dispatch.RoleRunning}

	code, result, stderr := step("--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--executor-user", "1000:1000")
	if code != 0 || stderr != "" || result != want {
		t.Errorf("dispatch --recover в контейнерном режиме = %d, %+v, stderr = %q; want %+v", code, result, stderr, want)
	}
	if len(made) != 1 || !made[0].containers || made[0].spec.Image != "kilo-man-executor:test" ||
		made[0].spec.Network != "kilo-man_internal" || made[0].spec.User != "1000:1000" ||
		made[0].workspace != (runner.Workspace{Repo: "/work/tp", Base: "origin/develop"}) {
		t.Errorf("исполнитель ролей построен по %+v; want контейнеры с образом, сетью и пользователем из флагов", made)
	}

	code, result, stderr = step("--kilo", "/opt/kilo/bin/kilo")
	if code != 0 || stderr != "" || result != want {
		t.Errorf("dispatch --recover в локальном режиме = %d, %+v, stderr = %q; want %+v", code, result, stderr, want)
	}
	if local := made[len(made)-1]; len(made) != 2 || local.containers || local.spec.Image != "" || local.spec.Network != "" ||
		local.spec.User != "" || len(local.spec.Binds) > 0 || len(local.spec.Env) > 0 || local.kilo != "/opt/kilo/bin/kilo" {
		t.Errorf("исполнитель ролей построен по %+v; want без контейнеров, с путём к Kilo CLI из флага", made)
	}

	// The image without the network is a refusal before anything is built or opened, as in run:
	// the storage the flag names stays untouched, so a base that does not exist is not created.
	absent := filepath.Join(t.TempDir(), "absent", "km.sqlite")
	if code, _, stderr := perform(command(absent, "--executor-image", "kilo-man-executor:test")); code != 2 ||
		!strings.Contains(stderr, "с --executor-image нужен --executor-network") {
		t.Errorf("dispatch с образом без сети = %d, stderr = %q; want 2 и причину", code, stderr)
	}
	if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("после отказа с образом без сети база %s существует: %v; want не тронута до отказа", absent, err)
	}
	if len(made) != 2 || strings.Join(requests, "|") != issueState9+"|"+issueState9 {
		t.Errorf("после отказа построено %d исполнителей, обращений к GitHub %q; want без новых — только два чтения состояния issue",
			len(made), requests)
	}
}

// TestAdmitAndMergeAcceptTheExecutorFlags runs the two commands of the dispatcher that issue no
// role with the flags of the executor: one set of the flags serves every command of the
// dispatcher, and these two only accept them.
func TestAdmitAndMergeAcceptTheExecutorFlags(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	db, reserved := reservedTask(t)
	common := []string{"--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--checks", "check", "--reviewer", "reviewer-bot", "--allow", "cmd/kilo-man/"}
	executor := []string{"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
		"--executor-user", "1000:1000", "--executor-binds", "/srv/work:/work", "--docker", "/var/run/docker.sock"}

	// The pull request of the task is not found yet: the hold comes without GitHub.
	var stdout, stderr bytes.Buffer
	code := run(append(append([]string{"admit"}, common...), executor...), &stdout, &stderr)
	var decision dispatch.Decision
	if err := json.Unmarshal(stdout.Bytes(), &decision); err != nil {
		t.Fatalf("admit() = %d, stdout = %q, stderr = %q; want JSON решения", code, stdout.String(), stderr.String())
	}
	if code != 0 || stderr.String() != "" || decision.Admitted ||
		!strings.Contains(strings.Join(decision.Reasons, "\n"), "pull request задачи ещё не найден") {
		t.Errorf("admit() с флагами исполнителя = %d, %s, stderr = %q; want удержание без HEAD", code, stdout.String(), stderr.String())
	}
	// The task is not reviewed yet: the step is refused by its own cause, not by the flags.
	stdout.Reset()
	stderr.Reset()
	code = run(append(append([]string{"merge"}, common...), executor...), &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "мерж запрашивается после ревью") ||
		strings.Contains(stderr.String(), "not defined") {
		t.Errorf("merge() с флагами исполнителя = %d, stdout = %q, stderr = %q; want 1 с причиной до ревью", code, stdout.String(), stderr.String())
	}
	if len(requests) != 0 {
		t.Errorf("GitHub = %q; want без обращений", requests)
	}
	// The usage of every command of the dispatcher names the flags.
	for _, command := range []string{"dispatch", "admit", "merge"} {
		var out, usage bytes.Buffer
		if code := run([]string{command, "--help"}, &out, &usage); code != 0 || out.Len() != 0 ||
			!strings.Contains(usage.String(), "kilo-man "+command) || !strings.Contains(usage.String(), "--executor-image") {
			t.Errorf("%s --help = %d, stdout = %q, stderr = %q; want 0 и справку с флагами исполнителя", command, code, out.String(), usage.String())
		}
	}
}

// TestGitHubClientTakesTheTokenFromTheEnvironment checks the client every command of the
// dispatcher builds: with KILO_MAN_GITHUB_TOKEN the request carries the token as the bearer,
// without the variable it stays anonymous.
func TestGitHubClientTakesTheTokenFromTheEnvironment(t *testing.T) {
	var authorization []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = append(authorization, r.Header.Get("Authorization"))
		io.WriteString(w, `{"name":"develop","commit":{"sha":"cccc0000"}}`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	t.Setenv(githubTokenEnv, " secret-example\n")
	if _, err := githubClient().BranchHead(context.Background(), "example/tp", "develop"); err != nil {
		t.Fatalf("BranchHead() с токеном error = %v", err)
	}
	t.Setenv(githubTokenEnv, "")
	if _, err := githubClient().BranchHead(context.Background(), "example/tp", "develop"); err != nil {
		t.Fatalf("BranchHead() без токена error = %v", err)
	}
	if got := strings.Join(authorization, "|"); got != "Bearer secret-example|" {
		t.Errorf("Authorization = %q; want токен из переменной без окружающих пробелов, затем анонимный запрос", got)
	}
}

// TestDispatchRecoverSendsTheTokenOfTheCoordinator runs the label of the human, the write the
// anonymous coordinator of the stand could not make: GitHub refuses it without the token of
// KILO_MAN_GITHUB_TOKEN and accepts it with the token.
func TestDispatchRecoverSendsTheTokenOfTheCoordinator(t *testing.T) {
	const token = "secret-example"
	var authorization, paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = append(authorization, r.Header.Get("Authorization"))
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		io.WriteString(w, `[{"name":"status:needs-human"}]`)
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)
	t.Setenv(githubTokenEnv, token)

	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	args := []string{"dispatch", "--db", db, "--task", strconv.Itoa(int(reserved.Task.ID)), "--github", "example/tp",
		"--repo", "/work/tp", "--worktree", "/work/issue-9", "--branch", "feature/9-single-slot",
		"--spec", "https://github.com/example/tp/blob/644fba9/docs/spec.md", "--checks", "check",
		"--reviewer", "reviewer-bot", "--model", "provider/model", "--recover"}

	// Without the token GitHub refuses the label: the check fails with its cause, as on the stand.
	t.Setenv(githubTokenEnv, "")
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "доступ к GitHub не разрешён: статус 401") ||
		!strings.Contains(stderr.String(), "прежнее состояние сохранено") {
		t.Errorf("dispatch --recover без токена = %d, stdout = %q, stderr = %q; want 1 и отказ GitHub",
			code, stdout.String(), stderr.String())
	}

	// With the token the label is set and the attempt goes to the human.
	t.Setenv(githubTokenEnv, token)
	stdout.Reset()
	stderr.Reset()
	code = run(args, &stdout, &stderr)
	var result dispatch.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("dispatch --recover с токеном = %d, stdout = %q, stderr = %q; want JSON результата",
			code, stdout.String(), stderr.String())
	}
	if code != 0 || stderr.String() != "" || result.Stage != store.StageNeedsHuman {
		t.Errorf("dispatch --recover с токеном = %d, %s, stderr = %q; want %s с поставленной меткой",
			code, stdout.String(), stderr.String(), store.StageNeedsHuman)
	}
	// Each run reads the state of the issue before it sets the label, and the label that stands is
	// followed by the reading of the labels of the issue — the other statuses leave it: GitHub
	// refused both requests without the token and accepted all with it.
	if want := strings.Join([]string{issueState9, "POST /repos/example/tp/issues/9/labels", issueState9,
		"POST /repos/example/tp/issues/9/labels", labelsOf9}, "|"); strings.Join(paths, "|") != want {
		t.Errorf("GitHub = %q; want две попытки постановки метки, каждая после чтения состояния issue, и чтение меток: %q",
			paths, want)
	}
	if want := strings.Join([]string{"", "", "Bearer " + token, "Bearer " + token, "Bearer " + token}, "|"); strings.Join(authorization, "|") != want {
		t.Errorf("Authorization = %q; want анонимные запросы, затем Bearer с токеном координатора: %q",
			strings.Join(authorization, "|"), want)
	}
	if strings.Contains(stdout.String()+stderr.String(), token) {
		t.Errorf("токен попал в вывод команды: %q %q", stdout.String(), stderr.String())
	}
}

func TestCoordinatorChecksTheStorageAndReportsEveryRecheck(t *testing.T) {
	// The storage first: without it the service names the reason and exits.
	var stderr syncBuffer
	if code := serveCoordinator(context.Background(), filepath.Join(t.TempDir(), "absent", "km.sqlite"),
		10*time.Millisecond, &executorFlags{}, &stderr); code != 1 || !strings.Contains(stderr.String(), "Хранилище недоступно") {
		t.Errorf("coordinator() без хранилища = %d, stderr = %q; want 1 и причину", code, stderr.String())
	}
	var stdout, usage bytes.Buffer
	if code := run([]string{"coordinator", "--db", "km.sqlite", "--interval", "0"}, &stdout, &usage); code != 2 ||
		!strings.Contains(usage.String(), "kilo-man coordinator") {
		t.Errorf("coordinator() с нулевым интервалом = %d, stderr = %q; want 2 и справку", code, usage.String())
	}

	for _, tc := range []struct {
		name, want string
		exited     bool
	}{
		{name: "local mode leaves the call unknown", want: "нет контейнера"},
		{name: "container mode confirms by the inspection", want: "остановка подтверждена", exited: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, reserved := reservedTask(t)
			st, err := store.Open(db)
			if err != nil {
				t.Fatalf("store.Open() error = %v", err)
			}
			unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
			if err := st.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			docker := newFakeDocker(t)
			docker.exited = tc.exited
			flags := &executorFlags{}
			if tc.exited {
				flags = &executorFlags{image: "kilo-man-executor:test", network: "kilo-man_internal", docker: docker.server.URL}
			}
			ctx, cancel := context.WithCancel(context.Background())
			service := startService(func(stderr *syncBuffer) int {
				// Without a pause between the rounds the stop lands inside a round.
				return serveCoordinator(ctx, db, time.Nanosecond, flags, stderr)
			})
			got := awaitText(t, service.stderr, "вызов 1: ")
			if code := service.stop(t, cancel); code != 0 {
				t.Errorf("coordinator() завершился с кодом %d; want 0 после отмены", code)
			}
			if said := service.stderr.String(); strings.Contains(said, "Хранилище недоступно") ||
				strings.Contains(said, "context canceled") {
				t.Errorf("stderr = %q; want только строки сверки без отказа хранилища", said)
			}
			lines := strings.Split(strings.TrimSpace(got), "\n")
			if len(lines) == 0 || !strings.HasPrefix(lines[0], "вызов 1: ") || !strings.Contains(lines[0], tc.want) {
				t.Errorf("stderr = %q; want по одной строке на результат сверки с %q", got, tc.want)
			}
			for _, line := range lines {
				if !strings.HasPrefix(line, "вызов 1: ") {
					t.Errorf("строка результата %q не начинается с номера вызова", line)
				}
			}
			if tc.exited {
				slotReleased(t, db, reserved.Attempt.ID)
			}
		})
	}
}

func TestCoordinatorEndsQuietlyWhenStoppedInsideARound(t *testing.T) {
	// The stop of the service lands inside a round again and again: the service ends with 0
	// every time and reports neither a failed storage nor a cut check. In CI the stop used to
	// land in the query that opens a round, and the cancelled query was taken for a dead storage.
	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	for round := 1; round <= 30; round++ {
		ctx, cancel := context.WithCancel(context.Background())
		service := startService(func(stderr *syncBuffer) int {
			return serveCoordinator(ctx, db, time.Nanosecond, &executorFlags{}, stderr)
		})
		awaitText(t, service.stderr, "вызов 1: ")
		if code := service.stop(t, cancel); code != 0 {
			t.Fatalf("круг %d: coordinator() завершился с кодом %d; want 0 после отмены", round, code)
		}
		if said := service.stderr.String(); strings.Contains(said, "Хранилище недоступно") ||
			strings.Contains(said, "context canceled") {
			t.Fatalf("круг %d: stderr = %q; want только строки сверки", round, said)
		}
	}
}

func TestExecutorServesTheInterfaceUntilItIsStopped(t *testing.T) {
	for _, args := range [][]string{
		{"executor"},
		{"executor", "--listen", "127.0.0.1:0"},
		{"executor", "--listen", "127.0.0.1:0", "--logs", t.TempDir(), "extra"},
	} {
		var stdout, usage bytes.Buffer
		if code := run(args, &stdout, &usage); code != 2 || stdout.Len() != 0 || !strings.Contains(usage.String(), "kilo-man executor") {
			t.Errorf("run(%q) = %d, stderr = %q; want 2 и справку", args, code, usage.String())
		}
	}

	// Without the flag the Kilo CLI comes from the environment of the role.
	t.Setenv(kiloPathEnv, "/opt/kilo/bin/kilo")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	logs := filepath.Join(t.TempDir(), "logs")
	ctx, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveExecutor(ctx, []string{"--listen", address, "--logs", logs}, io.Discard, stderr)
	})
	client := runner.NewExecutorClient("http://"+address, time.Second)
	known := false
	for start := time.Now(); !known; {
		if _, err := client.State(context.Background(), 1); errors.Is(err, runner.ErrNoCall) {
			known = true
		} else if time.Since(start) > 10*time.Second {
			t.Fatalf("исполнитель не отвечает на %s: %v", address, err)
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if _, err := client.Start(context.Background(), runner.CallRequest{ID: 1}); !errors.Is(err, runner.ErrInvalid) {
		t.Errorf("Start() с неполными данными error = %v; want %v", err, runner.ErrInvalid)
	}
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("executor завершился с кодом %d; want 0 после отмены", code)
	}
	if _, err := os.Stat(logs); err != nil {
		t.Errorf("каталог полных логов не создан: %v", err)
	}
	if said := awaitText(t, service.stderr, "Исполнитель слушает"); !strings.Contains(said, address) ||
		!strings.Contains(said, "/opt/kilo/bin/kilo") {
		t.Errorf("stderr = %q; want адрес и путь к Kilo CLI из окружения", said)
	}
}

// kiloSample builds a small database of Kilo at path: the three tables the store verifies and
// one session with a message of the user.
func kiloSample(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := strconv.FormatInt(time.Date(2026, time.December, 24, 18, 2, 13, 0, time.UTC).UnixMilli(), 10)
	for _, statement := range []string{
		`CREATE TABLE session (id text PRIMARY KEY, parent_id text)`,
		`CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL,
			data text NOT NULL)`,
		`CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL,
			time_created integer NOT NULL, data text NOT NULL)`,
		`INSERT INTO session (id, parent_id) VALUES ('ses_1', NULL)`,
		`INSERT INTO message VALUES ('msg_1', 'ses_1', ` + at + `, '{"role":"user"}')`,
		`INSERT INTO part VALUES ('p_1', 'msg_1', 'ses_1', ` + at + `, '{"type":"text","text":"задание"}')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// TestExecutorInSessionsOnlyReadsSessionsAndRunsNoRole covers the flag --sessions-only of the
// command executor: the usage names it; the paths of the calls answer 404 with the refusal of
// the executor of the export; a session is read through the stores the assembly gives at the
// data directory of the user; the Kilo CLI is not run though its path is given; and with no
// request the executor ends by itself with the code 0 — from the start when there was none.
func TestExecutorInSessionsOnlyReadsSessionsAndRunsNoRole(t *testing.T) {
	var usage bytes.Buffer
	if code := run([]string{"executor", "--help"}, io.Discard, &usage); code != 0 ||
		!strings.Contains(usage.String(), "[--sessions-only]") {
		t.Errorf("executor --help = %d, %q; want флаг --sessions-only в справке", code, usage.String())
	}
	// The stores of the assembly read kilo.db at the data directory of the user.
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	if err := os.Mkdir(filepath.Join(data, "kilo"), 0o700); err != nil {
		t.Fatal(err)
	}
	kiloSample(t, filepath.Join(data, "kilo", "kilo.db"))
	// The stand-in of the CLI records every run of it.
	kiloDir := t.TempDir()
	script := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestRunKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(kiloDir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KILO_MAN_TEST_KILO", kiloDir)
	// The stand-in does record a run — proven by one run of it, erased before the executor starts —,
	// so its silence below says that the executor ran none.
	if out, err := exec.Command(filepath.Join(kiloDir, "kilo"), "--version").CombinedOutput(); err != nil ||
		!strings.Contains(string(out), "7.8.32-test") {
		t.Fatalf("стенд Kilo CLI не работает: %v, %q", err, out)
	}
	if err := os.Remove(filepath.Join(kiloDir, "args")); err != nil {
		t.Fatal(err)
	}
	former := executorIdle
	executorIdle = time.Second
	t.Cleanup(func() { executorIdle = former })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	args := []string{"--listen", address, "--logs", filepath.Join(t.TempDir(), "logs"),
		"--kilo", filepath.Join(kiloDir, "kilo"), "--sessions-only"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serve := func() *service {
		return startService(func(stderr *syncBuffer) int {
			return serveExecutor(ctx, args, io.Discard, stderr)
		})
	}
	service := serve()
	client := runner.NewExecutorClient("http://"+address, time.Second)
	known := false
	for start := time.Now(); !known; {
		if _, err := client.State(context.Background(), 131); errors.Is(err, runner.ErrNoCall) {
			known = true // the readiness of the container of the export is told by the 404
		} else if time.Since(start) > 10*time.Second {
			t.Fatalf("исполнитель выгрузки не отвечает на %s: %v", address, err)
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1/calls/131"},
		{http.MethodPost, "/v1/calls"},
		{http.MethodPost, "/v1/calls/131/stop"},
	} {
		request, _ := http.NewRequest(tc.method, "http://"+address+tc.path, nil)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound || string(body) != `{"message":"исполнитель выгрузки не запускает роли"}`+"\n" {
			t.Errorf("%s %s = %d %q; want 404 с телом-отказом исполнителя выгрузки", tc.method, tc.path,
				response.StatusCode, body)
		}
	}
	// The session is read through the assembly.
	from := time.Date(2026, time.December, 24, 18, 0, 0, 0, time.UTC)
	document, err := client.Session(context.Background(), "ses_1", runner.SessionRequest{Call: 1, From: from,
		To: from.Add(time.Hour), State: "stopped"})
	if err != nil || document.Header.Session != "ses_1" || document.Header.Agent != "kilo" ||
		len(document.Entries) != 1 || document.Entries[0].Text != "задание" {
		t.Errorf("Session(ses_1) = %+v, %v; want сессия из хранилищ сборки — одно задание пользователя", document, err)
	}
	if _, err := os.Stat(filepath.Join(kiloDir, "args")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Kilo CLI запущен, хотя его путь задан: %v; want ни одного запуска", err)
	}
	if said := awaitText(t, service.stderr, "Исполнитель слушает"); !strings.Contains(said, "только чтение сессий") {
		t.Errorf("stderr = %q; want исполнитель, который читает сессии", said)
	}
	// No request comes any more: the executor ends by itself with the code 0.
	select {
	case <-service.done:
		if service.code != 0 {
			t.Errorf("executor завершился с кодом %d; want 0 после простоя", service.code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("исполнитель выгрузки не завершился сам после простоя")
	}

	// Without a request it ends from its start alike.
	service = serve()
	select {
	case <-service.done:
		if service.code != 0 {
			t.Errorf("executor без запросов завершился с кодом %d; want 0 после простоя от старта", service.code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("исполнитель выгрузки без запросов не завершился сам после простоя от старта")
	}
}

func TestKiloPathComesFromTheFlagOrTheEnvironment(t *testing.T) {
	t.Setenv(kiloPathEnv, "")
	if got := kiloPath(); got != "kilo" {
		t.Errorf("kiloPath() без переменной = %q; want kilo", got)
	}
	t.Setenv(kiloPathEnv, "  /opt/kilo/bin/kilo\n")
	if got := kiloPath(); got != "/opt/kilo/bin/kilo" {
		t.Errorf("kiloPath() = %q; want значение переменной без пробелов", got)
	}
}

// TestComposePublishesThePanelPortOfTheEnvironment runs docker compose config on compose.yml with
// the .env of a stand: without KILO_MAN_WEB_PORT the service entry publishes the default port 443,
// with KILO_MAN_WEB_PORT=9443 — the port the variable names.
func TestComposePublishesThePanelPortOfTheEnvironment(t *testing.T) {
	data := t.TempDir()
	// config refuses a missing env_file: the stand has coordinator.env, so the test makes an empty one.
	secrets := filepath.Join(data, "secrets")
	if err := os.Mkdir(secrets, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "coordinator.env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// config refuses a missing certificate of the panel: the stand keeps it in the directory of secrets.
	for _, name := range []string{"kilo-man.crt", "kilo-man.key"} {
		if err := os.WriteFile(filepath.Join(secrets, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, port, want string }{
		{name: "default port", want: "443"},
		{name: "port from the environment", port: "9443", want: "9443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := filepath.Join(t.TempDir(), ".env")
			content := "KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator:test\nKILO_MAN_EXECUTOR_IMAGE=kilo-man-executor:test\n" +
				"KILO_MAN_COORDINATOR_DATA=" + data + "\nKILO_MAN_EXECUTOR_DATA=" + data + "\n" +
				"KILO_MAN_SECRETS_DIR=" + secrets + "\nDOCKER_GID=104\n" +
				"KILO_MAN_WEB_HOST=localhost\nKILO_MAN_WEB_USER=owner\n" +
				"KILO_MAN_WEB_TLS_CERT=" + filepath.Join(secrets, "kilo-man.crt") + "\n" +
				"KILO_MAN_WEB_TLS_KEY=" + filepath.Join(secrets, "kilo-man.key") + "\n"
			if tc.port != "" {
				content += "KILO_MAN_WEB_PORT=" + tc.port + "\n"
			}
			if err := os.WriteFile(env, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			// The variables of the process running the test stay out of the substitution: a value
			// of the environment wins over the one of --env-file.
			cmd := exec.Command("docker", "compose", "-f", filepath.Join("..", "..", "compose.yml"),
				"--env-file", env, "config", "--format", "json")
			for _, v := range os.Environ() {
				if !strings.HasPrefix(v, "KILO_MAN_") && !strings.HasPrefix(v, "COMPOSE_") {
					cmd.Env = append(cmd.Env, v)
				}
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("docker compose config = %v, stderr:\n%s", err, stderr.String())
			}
			var config struct {
				Services map[string]struct {
					Ports []struct {
						Target    int
						Published json.Number // a number or a quoted number, by the version of Compose
					}
				}
			}
			if err := json.Unmarshal(stdout.Bytes(), &config); err != nil {
				t.Fatalf("вывод docker compose config не читается: %v\n%s", err, stdout.String())
			}
			ports := config.Services["entry"].Ports
			if len(ports) != 1 || ports[0].Target != 443 || ports[0].Published.String() != tc.want {
				t.Errorf("порты entry = %+v; want один: публикация %s на порт 443 контейнера", ports, tc.want)
			}
		})
	}
}

// TestComposeGivesTheLeadingServiceTheCloneOfTheProject runs docker compose config on compose.yml
// with the .env of a stand: the service leader mounts KILO_MAN_EXECUTOR_DATA/work at /work, read
// only. The service itself reads the clone of the project at spec.repo of the policy to check the
// accepted spec before every poll of the label — at the path the containers of the calls see;
// without the mount every poll fails with "не удалось разрешить проверяемую ссылку".
func TestComposeGivesTheLeadingServiceTheCloneOfTheProject(t *testing.T) {
	data := t.TempDir()
	// config refuses a missing env_file and the certificate of the panel: the stand keeps both
	// in the directory of secrets, so the test makes empty files.
	secrets := filepath.Join(data, "secrets")
	if err := os.Mkdir(secrets, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"coordinator.env", "kilo-man.crt", "kilo-man.key"} {
		if err := os.WriteFile(filepath.Join(secrets, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := filepath.Join(t.TempDir(), ".env")
	content := "KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator:test\nKILO_MAN_EXECUTOR_IMAGE=kilo-man-executor:test\n" +
		"KILO_MAN_COORDINATOR_DATA=" + data + "\nKILO_MAN_EXECUTOR_DATA=" + data + "\n" +
		"KILO_MAN_SECRETS_DIR=" + secrets + "\nDOCKER_GID=104\n" +
		"KILO_MAN_WEB_HOST=localhost\nKILO_MAN_WEB_USER=owner\n" +
		"KILO_MAN_WEB_TLS_CERT=" + filepath.Join(secrets, "kilo-man.crt") + "\n" +
		"KILO_MAN_WEB_TLS_KEY=" + filepath.Join(secrets, "kilo-man.key") + "\n"
	if err := os.WriteFile(env, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	// The variables of the process running the test stay out of the substitution: a value
	// of the environment wins over the one of --env-file. leader runs under the profile lead.
	cmd := exec.Command("docker", "compose", "--profile", "lead", "-f", filepath.Join("..", "..", "compose.yml"),
		"--env-file", env, "config", "--format", "json")
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "KILO_MAN_") && !strings.HasPrefix(v, "COMPOSE_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker compose config = %v, stderr:\n%s", err, stderr.String())
	}
	var config struct {
		Services map[string]struct {
			Volumes []struct {
				Type     string
				Source   string
				Target   string
				ReadOnly bool `json:"read_only"`
			}
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &config); err != nil {
		t.Fatalf("вывод docker compose config не читается: %v\n%s", err, stdout.String())
	}
	leader, found := config.Services["leader"]
	if !found {
		t.Fatal("вывод docker compose config не называет сервис leader; want сервис профиля lead")
	}
	want := filepath.Join(data, "work")
	for _, volume := range leader.Volumes {
		if volume.Target != "/work" {
			continue
		}
		if volume.Type != "bind" || volume.Source != want || !volume.ReadOnly {
			t.Errorf("монтирование /work службы leader = %+v; want bind %s в /work только для чтения", volume, want)
		}
		return
	}
	t.Errorf("монтирования службы leader = %+v; want bind %s в /work только для чтения", leader.Volumes, want)
}

// TestComposeGivesThePanelTheEnvOfTheStand runs docker compose config on compose.yml with the .env
// of a stand: the service web mounts the .env of the directory of Compose at /run/kilo-man/env,
// read only — the block «Окружение стенда» of the settings of the program reads it (record 006,
// sections 4.3 and 5.14); the panel edits nothing in the file.
func TestComposeGivesThePanelTheEnvOfTheStand(t *testing.T) {
	data := t.TempDir()
	// config refuses a missing env_file and the certificate of the panel: the stand keeps both
	// in the directory of secrets, so the test makes empty files.
	secrets := filepath.Join(data, "secrets")
	if err := os.Mkdir(secrets, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"coordinator.env", "kilo-man.crt", "kilo-man.key"} {
		if err := os.WriteFile(filepath.Join(secrets, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := filepath.Join(t.TempDir(), ".env")
	content := "KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator:test\nKILO_MAN_EXECUTOR_IMAGE=kilo-man-executor:test\n" +
		"KILO_MAN_COORDINATOR_DATA=" + data + "\nKILO_MAN_EXECUTOR_DATA=" + data + "\n" +
		"KILO_MAN_SECRETS_DIR=" + secrets + "\nDOCKER_GID=104\n" +
		"KILO_MAN_WEB_HOST=localhost\nKILO_MAN_WEB_USER=owner\n" +
		"KILO_MAN_WEB_TLS_CERT=" + filepath.Join(secrets, "kilo-man.crt") + "\n" +
		"KILO_MAN_WEB_TLS_KEY=" + filepath.Join(secrets, "kilo-man.key") + "\n"
	if err := os.WriteFile(env, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("docker", "compose", "-f", filepath.Join("..", "..", "compose.yml"),
		"--env-file", env, "config", "--format", "json")
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "KILO_MAN_") && !strings.HasPrefix(v, "COMPOSE_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker compose config = %v, stderr:\n%s", err, stderr.String())
	}
	var config struct {
		Services map[string]struct {
			Volumes []struct {
				Type     string
				Source   string
				Target   string
				ReadOnly bool `json:"read_only"`
			}
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &config); err != nil {
		t.Fatalf("вывод docker compose config не читается: %v\n%s", err, stdout.String())
	}
	web, found := config.Services["web"]
	if !found {
		t.Fatal("вывод docker compose config не называет сервис web")
	}
	for _, volume := range web.Volumes {
		if volume.Target != "/run/kilo-man/env" {
			continue
		}
		if volume.Type != "bind" || filepath.Base(volume.Source) != ".env" || !volume.ReadOnly {
			t.Errorf("монтирование /run/kilo-man/env службы web = %+v; want bind .env каталога Compose только для чтения", volume)
		}
		return
	}
	t.Errorf("монтирования службы web = %+v; want bind .env в /run/kilo-man/env только для чтения", web.Volumes)
}

// TestComposeGivesThePanelTheDataDirectoryForWriting runs docker compose config on compose.yml with
// the .env of a stand: the service web mounts KILO_MAN_COORDINATOR_DATA at /data/km for writing —
// the panel replaces the file of the policy of a project and defaults.json there by the saving of
// the settings (record 006, section 5, point 14); the database it opens for reading only by its code.
func TestComposeGivesThePanelTheDataDirectoryForWriting(t *testing.T) {
	data := t.TempDir()
	// config refuses a missing env_file and the certificate of the panel: the stand keeps both
	// in the directory of secrets, so the test makes empty files.
	secrets := filepath.Join(data, "secrets")
	if err := os.Mkdir(secrets, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"coordinator.env", "kilo-man.crt", "kilo-man.key"} {
		if err := os.WriteFile(filepath.Join(secrets, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := filepath.Join(t.TempDir(), ".env")
	content := "KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator:test\nKILO_MAN_EXECUTOR_IMAGE=kilo-man-executor:test\n" +
		"KILO_MAN_COORDINATOR_DATA=" + data + "\nKILO_MAN_EXECUTOR_DATA=" + data + "\n" +
		"KILO_MAN_SECRETS_DIR=" + secrets + "\nDOCKER_GID=104\n" +
		"KILO_MAN_WEB_HOST=localhost\nKILO_MAN_WEB_USER=owner\n" +
		"KILO_MAN_WEB_TLS_CERT=" + filepath.Join(secrets, "kilo-man.crt") + "\n" +
		"KILO_MAN_WEB_TLS_KEY=" + filepath.Join(secrets, "kilo-man.key") + "\n"
	if err := os.WriteFile(env, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("docker", "compose", "-f", filepath.Join("..", "..", "compose.yml"),
		"--env-file", env, "config", "--format", "json")
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "KILO_MAN_") && !strings.HasPrefix(v, "COMPOSE_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker compose config = %v, stderr:\n%s", err, stderr.String())
	}
	var config struct {
		Services map[string]struct {
			Volumes []struct {
				Type     string
				Source   string
				Target   string
				ReadOnly bool `json:"read_only"`
			}
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &config); err != nil {
		t.Fatalf("вывод docker compose config не читается: %v\n%s", err, stdout.String())
	}
	web, found := config.Services["web"]
	if !found {
		t.Fatal("вывод docker compose config не называет сервис web")
	}
	for _, volume := range web.Volumes {
		if volume.Target != "/data/km" {
			continue
		}
		if volume.Type != "bind" || volume.Source != data || volume.ReadOnly {
			t.Errorf("монтирование /data/km службы web = %+v; want bind %s на запись", volume, data)
		}
		return
	}
	t.Errorf("монтирования службы web = %+v; want bind %s в /data/km на запись", web.Volumes, data)
}
