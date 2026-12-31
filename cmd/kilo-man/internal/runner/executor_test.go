package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

type executorFixture struct {
	t        *testing.T
	dir      string // scenario directory of the Kilo CLI stand-in
	logs     string
	repo     string
	worktree string
	client   *ExecutorClient
	mark     string // unique on the machine: no process of another test run carries it
}

// newExecutorFixture serves the executor over the stand-in on a local address.
func newExecutorFixture(t *testing.T) *executorFixture {
	t.Helper()
	_, repo := project(t)
	dir := fakeKilo(t)
	logs := filepath.Join(t.TempDir(), "logs")
	executor, err := NewExecutor(NewKilo(filepath.Join(dir, "kilo")), logs)
	if err != nil {
		t.Fatalf("NewExecutor() error = %v", err)
	}
	server := httptest.NewServer(executor)
	t.Cleanup(server.Close)
	return &executorFixture{t: t, dir: dir, logs: logs, repo: repo,
		worktree: filepath.Join(t.TempDir(), "issue-9"),
		client:   NewExecutorClient(server.URL, 10*time.Second),
		mark:     fmt.Sprintf("executor-test-%d-%d", os.Getpid(), time.Now().UnixNano())}
}

// request returns the body of the call id for the worktree of the fixture.
func (f *executorFixture) request(id int64) CallRequest {
	return CallRequest{ID: id, Mark: f.mark, Repo: f.repo, Base: "origin/develop",
		Command: Command{Role: RoleDeveloper, Model: "provider/model", Timeout: time.Minute,
			Worktree: f.worktree, Branch: branch, Message: "Выполни issue #9"}}
}

// start posts the call and checks that the executor took it as active.
func (f *executorFixture) start(id int64) CallRequest {
	f.t.Helper()
	request := f.request(id)
	started, err := f.client.Start(context.Background(), request)
	if err != nil || started.ID != id || started.State != store.CallActive {
		f.t.Fatalf("Start(%d) = %+v, %v; want активный вызов", id, started, err)
	}
	return request
}

// awaitState polls the executor until the call leaves the state and returns what it reports.
func awaitState(t *testing.T, client *ExecutorClient, id int64, leaving string) CallState {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		current, err := client.State(context.Background(), id)
		if err != nil {
			t.Fatalf("State(%d) error = %v", id, err)
		}
		if current.State != leaving {
			return current
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("вызов %d не покинул состояние %s: %+v", id, leaving, current)
		}
	}
}

// awaitRun waits until the stand-in has received its `kilo run`: the process of the call runs.
func awaitRun(t *testing.T, dir string) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		for _, call := range invocations(t, dir) {
			if strings.HasPrefix(call, "run ") {
				return
			}
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("Kilo CLI не получил run: %q", invocations(t, dir))
		}
	}
}

func TestExecutorRunsCallAndReportsItsEnd(t *testing.T) {
	f := newExecutorFixture(t)
	ctx := context.Background()

	started, err := f.client.Start(ctx, f.request(7))
	if err != nil || started.ID != 7 || started.State != store.CallActive {
		t.Fatalf("Start() = %+v, %v; want активный вызов 7", started, err)
	}
	final := awaitState(t, f.client, 7, store.CallActive)
	if final.State != store.CallStopped || final.Error != "" || !strings.HasPrefix(final.Session, "ses_") ||
		final.Output != filepath.Join(f.logs, "call-7.log") {
		t.Errorf("State(7) в конце = %+v; want остановленный вызов с сессией и путём лога", final)
	}
	if content, err := os.ReadFile(final.Output); err != nil || !strings.Contains(string(content), final.Session) {
		t.Errorf("полный вывод %s = %q, %v; want сессия %s", final.Output, content, err, final.Session)
	}
	// The executor prepared the worktree the coordinator only named.
	if got := gitFixture(t, f.worktree, "branch", "--show-current"); got != branch {
		t.Errorf("ветка подготовленного worktree %s; want %s", got, branch)
	}
	want := []string{"--version", "agent list", "run --format json --agent developer --model provider/model --dir " +
		f.worktree + " Выполни issue #9"}
	if got := invocations(t, f.dir); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("вызовы CLI = %q; want %q", got, want)
	}

	// The call has ended: the next call runs, and the ended one keeps answering its state.
	next := f.request(8)
	next.Command.Role, next.Command.Message = RoleReviewer, "Проверь коммит"
	if _, err := f.client.Start(ctx, next); err != nil {
		t.Fatalf("Start(8) после конца вызова 7 error = %v; want допуск", err)
	}
	if final := awaitState(t, f.client, 8, store.CallActive); final.State != store.CallStopped {
		t.Errorf("State(8) = %+v; want остановленный вызов", final)
	}
	if again, err := f.client.State(ctx, 7); err != nil || again.State != store.CallStopped ||
		again.Session != final.Session || again.Output != final.Output {
		t.Errorf("State(7) после конца = %+v, %v; want прежний остановленный вызов %+v", again, err, final)
	}
}

func TestExecutorReportsTheSessionWhileTheRoleRuns(t *testing.T) {
	// The events of the run named the session: the executor answers with it while the role
	// works — the state stays active, and no error and no end are told —, and the report of the
	// end names the same number. The coordinator, which keeps the number of a poll in the record
	// of the call, loses nothing when the report is written over it.
	f := newExecutorFixture(t)
	scenario(t, f.dir, "mode", "gate")
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(f.dir, "release"), []byte("yes"), 0644) })
	ctx := context.Background()
	f.start(7)
	var running CallState
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		current, err := f.client.State(ctx, 7)
		if err != nil {
			t.Fatalf("State(7) error = %v", err)
		}
		if current.Session != "" {
			running = current
			break
		}
		if current.State != store.CallActive || time.Since(start) > 10*time.Second {
			t.Fatalf("State(7) во время роли = %+v; want активный вызов, назвавший сессию за 10 с", current)
		}
	}
	if running.State != store.CallActive || running.Error != "" || running.SessionUnavailable ||
		!strings.HasPrefix(running.Session, "ses_") || running.Output != filepath.Join(f.logs, "call-7.log") {
		t.Errorf("State(7) во время роли = %+v; want активный вызов с номером сессии и путём лога, без ошибки и без конца",
			running)
	}
	// The role ended without an error, and the executor confirmed its stop by itself.
	scenario(t, f.dir, "release", "yes")
	final := awaitState(t, f.client, 7, store.CallActive)
	if want := (CallState{ID: 7, State: store.CallStopped, Session: running.Session, Output: running.Output}); final != want {
		t.Errorf("State(7) в конце = %+v; want %+v: тот же номер сессии и пустая ошибка", final, want)
	}
}

func TestExecutorStopCancelsActiveCall(t *testing.T) {
	// sleep: the role and its descendant die with the group, the stop is confirmed locally.
	// vanish, hold: the descendant left the group, the worktree and its environment or keeps the
	// output: the executor cannot confirm the stop and reports unknown.
	for _, tc := range []struct{ mode, want, absent string }{
		{mode: "sleep", want: "вызов остановлен координатором"},
		{mode: "vanish", want: "не подтверждена", absent: "вызов остановлен координатором"},
		{mode: "hold", want: "держат каналы вывода", absent: "вызов остановлен координатором"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newExecutorFixture(t)
			scenario(t, f.dir, "mode", tc.mode)
			stopEscaped(t, f.dir)
			f.start(7)
			awaitRun(t, f.dir)
			awaitEscaped(t, f.dir) // the descendant of the role runs before the stop

			final, err := f.client.Stop(context.Background(), 7)
			if err != nil {
				t.Fatalf("Stop(7) error = %v", err)
			}
			wantState := store.CallStopped
			if tc.mode != "sleep" {
				wantState = store.CallUnknown
			}
			if final.State != wantState || !strings.Contains(final.Error, tc.want) ||
				tc.absent != "" && strings.Contains(final.Error, tc.absent) {
				t.Errorf("Stop(7) = %+v; want %s с причиной %q", final, wantState, tc.want)
			}
			if wantState == store.CallUnknown && !strings.Contains(final.Error, "ждёт решения человека") {
				t.Errorf("Stop(7) = %+v; want причина, по которой задача ждёт решения человека", final)
			}
			if reported, err := f.client.State(context.Background(), 7); err != nil || reported != final {
				t.Errorf("State(7) после Stop() = %+v, %v; want итоговое состояние %+v", reported, err, final)
			}
			if tc.mode == "sleep" {
				assertStopped(t, f.dir)
			} else {
				assertRunning(t, f.dir)
			}
			// The ended call does not keep the executor: the next call runs.
			scenario(t, f.dir, "mode", "")
			if _, err := f.client.Start(context.Background(), f.request(8)); err != nil {
				t.Errorf("Start(8) после Stop(7) error = %v; want допуск", err)
			}
		})
	}
}

// awaitEscaped waits until the descendant of the stand-in has left the group of the role and
// writes its pulse, and returns its pid. Before the pulse the descendant may still die with the
// group of the role. The role names the pid before it waits for the pulse, but the pulse comes
// from the descendant: under load it may be seen while the pid is not readable yet, so the wait
// goes on until both are there.
func awaitEscaped(t *testing.T, dir string) int {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if heartbeat(dir) != "" && pidNamed(dir) {
			return escaped(t, dir)
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("потомок стенда не начался: %q", invocations(t, dir))
		}
	}
}

// pidNamed reports whether the scenario directory holds the whole pid of the descendant.
func pidNamed(dir string) bool {
	content, err := os.ReadFile(filepath.Join(dir, "pids"))
	if err != nil {
		return false
	}
	_, err = strconv.Atoi(string(content))
	return err == nil
}

func TestExecutorRefusesUnknownRepeatedAndSecondCall(t *testing.T) {
	f := newExecutorFixture(t)
	ctx := context.Background()

	// A call the executor does not know is 404 for the state and the stop alike.
	if _, err := f.client.State(ctx, 7); !errors.Is(err, ErrNoCall) {
		t.Errorf("State() неизвестного вызова error = %v; want %v", err, ErrNoCall)
	}
	if _, err := f.client.Stop(ctx, 7); !errors.Is(err, ErrNoCall) {
		t.Errorf("Stop() неизвестного вызова error = %v; want %v", err, ErrNoCall)
	}

	// Incomplete data is refused and leaves no call behind.
	for _, tc := range []struct {
		name   string
		change func(*CallRequest)
	}{
		{"no number", func(r *CallRequest) { r.ID = 0 }},
		{"no mark", func(r *CallRequest) { r.Mark = "" }},
		{"no repo", func(r *CallRequest) { r.Repo = "" }},
		{"no base", func(r *CallRequest) { r.Base = "" }},
		{"no role", func(r *CallRequest) { r.Command.Role = "" }},
		{"no timeout", func(r *CallRequest) { r.Command.Timeout = 0 }},
		{"relative worktree", func(r *CallRequest) { r.Command.Worktree = "issue-9" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := f.request(9)
			tc.change(&request)
			if _, err := f.client.Start(ctx, request); !errors.Is(err, ErrInvalid) {
				t.Errorf("Start() error = %v; want %v", err, ErrInvalid)
			}
		})
	}
	if _, err := f.client.State(ctx, 9); !errors.Is(err, ErrNoCall) {
		t.Errorf("State(9) после отказа error = %v; want %v: отказ не оставил вызова", err, ErrNoCall)
	}
	response, err := http.Post(f.client.base+"/v1/calls", "application/json", bytes.NewReader([]byte("{not json")))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("ответ на нечитаемое тело = %d; want %d", response.StatusCode, http.StatusBadRequest)
	}
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/v1/calls/7", http.StatusMethodNotAllowed},
		{http.MethodGet, "/v1/calls/7/stop", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/calls/7/stop/extra", http.StatusNotFound},
		{http.MethodGet, "/v1/other", http.StatusNotFound},
	} {
		request, _ := http.NewRequest(tc.method, f.client.base+tc.path, nil)
		response, err := f.client.client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		response.Body.Close()
		if response.StatusCode != tc.want {
			t.Errorf("%s %s: статус %d; want %d", tc.method, tc.path, response.StatusCode, tc.want)
		}
	}

	// While the call runs, its number and any other call are refused.
	scenario(t, f.dir, "mode", "sleep")
	stopEscaped(t, f.dir)
	f.start(7)
	awaitRun(t, f.dir)
	awaitEscaped(t, f.dir) // the descendant runs before the stop: the stand-in has named it
	if _, err := f.client.Start(ctx, f.request(7)); !errors.Is(err, ErrExecutorBusy) {
		t.Errorf("повторный Start(7) error = %v; want %v", err, ErrExecutorBusy)
	}
	if _, err := f.client.Start(ctx, f.request(8)); !errors.Is(err, ErrExecutorBusy) ||
		!strings.Contains(err.Error(), "7") {
		t.Errorf("Start(8) при активном вызове 7 error = %v; want %v с номером занятого вызова", err, ErrExecutorBusy)
	}
	if runs := f.runs(); runs != 1 {
		t.Errorf("при отказе запущено %d вызовов run; want 1", runs)
	}
	if _, err := f.client.Stop(ctx, 7); err != nil {
		t.Fatalf("Stop(7) error = %v", err)
	}
	// The same number stays known after the end: it is refused again, a new one runs.
	if _, err := f.client.Start(ctx, f.request(7)); !errors.Is(err, ErrExecutorBusy) {
		t.Errorf("Start(7) после конца error = %v; want %v: номер уже известен", err, ErrExecutorBusy)
	}
	scenario(t, f.dir, "mode", "")
	f.start(8)
	awaitState(t, f.client, 8, store.CallActive)
	assertStopped(t, f.dir)
}

// runs returns the number of `kilo run` invocations of the stand-in.
func (f *executorFixture) runs() int {
	runs := 0
	for _, call := range invocations(f.t, f.dir) {
		if strings.HasPrefix(call, "run ") {
			runs++
		}
	}
	return runs
}

func TestExecutorReportsUnavailableSessionApartFromTheReason(t *testing.T) {
	f := newExecutorFixture(t)
	ctx := context.Background()

	// The saved session is not continued: the call ends before a single event and says so by
	// its own field, not only by the text of the reason.
	scenario(t, f.dir, "lost", "yes")
	lost := f.request(7)
	lost.Command.Session = "ses_lost"
	if _, err := f.client.Start(ctx, lost); err != nil {
		t.Fatalf("Start(7) error = %v", err)
	}
	if final := awaitState(t, f.client, 7, store.CallActive); final.State != store.CallStopped ||
		!final.SessionUnavailable || final.Session != "" ||
		!strings.Contains(final.Error, "сессия ses_lost недоступна") {
		t.Errorf("State(7) = %+v; want остановленный вызов с sessionUnavailable и причиной", final)
	}

	// A call in a fresh session does not carry the field.
	scenario(t, f.dir, "lost", "")
	f.start(8)
	if final := awaitState(t, f.client, 8, store.CallActive); final.State != store.CallStopped ||
		final.SessionUnavailable || !strings.HasPrefix(final.Session, "ses_") {
		t.Errorf("State(8) = %+v; want остановленный вызов с новой сессией без sessionUnavailable", final)
	}
}

func TestExecutorEndsCallWithoutProcessWhenWorkspaceOrProfileFails(t *testing.T) {
	f := newExecutorFixture(t)
	ctx := context.Background()

	// The clone of the target project is missing: the preparation fails before any process.
	missing := f.request(7)
	missing.Repo = filepath.Join(t.TempDir(), "no-clone")
	if _, err := f.client.Start(ctx, missing); err != nil {
		t.Fatalf("Start() без клона error = %v", err)
	}
	if final := awaitState(t, f.client, 7, store.CallActive); final.State != store.CallStopped ||
		!strings.Contains(final.Error, "fetch") {
		t.Errorf("вызов без клона = %+v; want остановленный вызов с причиной подготовки", final)
	}

	// The worktree exists on another branch.
	other := f.worktree + "-other"
	gitFixture(t, f.repo, "worktree", "add", "--quiet", "-b", "feature/9-other", other)
	wrong := f.request(8)
	wrong.Command.Worktree = other
	if _, err := f.client.Start(ctx, wrong); err != nil {
		t.Fatalf("Start(8) error = %v", err)
	}
	if final := awaitState(t, f.client, 8, store.CallActive); final.State != store.CallStopped ||
		!strings.Contains(final.Error, "фактическая ветка \"feature/9-other\"") {
		t.Errorf("вызов на другой ветке = %+v; want остановленный вызов с причиной ветки", final)
	}

	// The profile does not provide the role.
	scenario(t, f.dir, "agents", "code (primary)\n  {}")
	if _, err := f.client.Start(ctx, f.request(9)); err != nil {
		t.Fatalf("Start(9) error = %v", err)
	}
	if final := awaitState(t, f.client, 9, store.CallActive); final.State != store.CallStopped ||
		!strings.Contains(final.Error, "не предоставляет роль \"developer\"") {
		t.Errorf("вызов без роли в профиле = %+v; want остановленный вызов с причиной профиля", final)
	}
	for _, call := range invocations(t, f.dir) {
		if strings.HasPrefix(call, "run ") {
			t.Errorf("при отказе до процесса запущен CLI: %q", call)
		}
	}
	for _, id := range []int64{7, 8, 9} {
		if reported, err := f.client.State(ctx, id); err != nil || reported.State != store.CallStopped ||
			reported.Output != "" || reported.Error == "" {
			t.Errorf("State(%d) = %+v, %v; want остановленный вызов с причиной, без процесса и без лога", id, reported, err)
		}
	}
}
