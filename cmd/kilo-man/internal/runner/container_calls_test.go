package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// errDaemon is a daemon that was not reached.
var errDaemon = errors.New("Docker недоступен: соединение отклонено")

// fakeExecutor stands in for the executor inside the container of the call: it answers the three
// paths of the interface for one call from its script.
type fakeExecutor struct {
	mu       sync.Mutex
	requests []CallRequest // every POST /v1/calls
	stops    int
	refusal  int         // status of POST /v1/calls when set
	known    int64       // the call it answers for, 0 when it knows none
	ended    bool        // the call has ended and final is its state
	holds    bool        // a posted call ends only when Stop comes
	running  string      // the session the running call is answered with, as the events of the run named it
	final    CallState   // the state after the end
	onStart  func()      // runs when the call is posted
	onGet    func() bool // runs when the state is asked; false leaves the request without an answer
	server   *httptest.Server
}

func newFakeExecutor(t *testing.T) *fakeExecutor {
	t.Helper()
	executor := &fakeExecutor{}
	executor.server = httptest.NewServer(executor)
	t.Cleanup(executor.server.Close)
	return executor
}

// script sets the state the posted call ends with; hold keeps it active until Stop.
func (f *fakeExecutor) script(state CallState, hold bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.final, f.holds = state, hold
}

// know makes the executor answer for the call as running, without a POST: the coordinator was
// interrupted while the role worked.
func (f *fakeExecutor) know(callID int64, state CallState, ended bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.known, f.final, f.ended = callID, state, ended
}

// session makes the executor answer the running call with the number: the events of the run
// named it, and the role works on.
func (f *fakeExecutor) session(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = session
}

// started returns the calls posted to the executor.
func (f *fakeExecutor) started() []CallRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]CallRequest(nil), f.requests...)
}

func (f *fakeExecutor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, action, _ := route(r.URL.Path)
	f.mu.Lock()
	defer f.mu.Unlock()
	number, _ := strconv.ParseInt(id, 10, 64)
	switch {
	case id == "" && r.Method == http.MethodPost:
		var request CallRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		f.requests = append(f.requests, request)
		if f.refusal != 0 {
			fail(w, f.refusal, "отказ стенда")
			return
		}
		f.known = request.ID
		if f.final.State == "" {
			f.final = CallState{ID: request.ID, State: store.CallStopped, Session: "ses_executor",
				Output: fmt.Sprintf("/var/log/kilo-man/call-%d.log", request.ID)}
		}
		f.ended = !f.holds
		if f.onStart != nil {
			f.onStart()
		}
		answer(w, http.StatusAccepted, CallState{ID: request.ID, State: store.CallActive})
	case action == "" && r.Method == http.MethodGet && number == f.known && f.known != 0:
		if f.onGet != nil && !f.onGet() {
			return // the coordinator was stopped before the executor answered
		}
		if !f.ended {
			answer(w, http.StatusOK, CallState{ID: number, State: store.CallActive, Session: f.running})
			return
		}
		answer(w, http.StatusOK, f.final)
	case action == "stop" && r.Method == http.MethodPost && number == f.known && f.known != 0:
		if f.onGet != nil && !f.onGet() {
			return // the executor that does not answer does not stop either
		}
		f.stops++
		f.ended = true
		answer(w, http.StatusOK, f.final)
	default:
		fail(w, http.StatusNotFound, "вызов "+id+" неизвестен исполнителю")
	}
}

// fakeContainer is one container the stand-in of Docker keeps.
type fakeContainer struct {
	id      string
	number  int64
	running bool
	gone    bool
	status  string // the status the inspection names instead of running or exited
}

// fakeContainers keeps the containers of the calls in memory and records what was done to them.
type fakeContainers struct {
	mu          sync.Mutex
	containers  map[string]*fakeContainer
	events      []string // what was done, in order
	specs       []ContainerSpec
	survives    bool   // a killed container runs on
	down        bool   // the daemon is not reached
	blind       bool   // the daemon does not answer an inspection
	vanish      bool   // the container disappears when killed
	foreign     string // the label kilo-man.call the inspection reports instead of the number
	onKill      func() // runs when a kill is asked, before it is done
	afterKill   func() // runs once after a kill, with no lock held
	afterRemove func() // runs once after a removal, with no lock held
}

func newFakeContainers() *fakeContainers {
	return &fakeContainers{containers: map[string]*fakeContainer{}}
}

func (f *fakeContainers) record(event string) {
	f.events = append(f.events, event)
}

func (f *fakeContainers) set(name string, running bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers[name] = &fakeContainer{id: "id-" + name, number: callNumber(name), running: running}
}

func (f *fakeContainers) running(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.containers[name] != nil && f.containers[name].running
}

func (f *fakeContainers) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeContainers) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func callNumber(name string) int64 {
	number, _ := strconv.ParseInt(strings.TrimPrefix(name, "kilo-man-call-"), 10, 64)
	return number
}

func (f *fakeContainers) Create(ctx context.Context, spec ContainerSpec) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err // the real client does not send a request of a stopped coordinator
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	name := ContainerName(spec.Call)
	f.record("create " + name)
	f.specs = append(f.specs, spec)
	if f.down {
		return "", errDaemon
	}
	if container, found := f.containers[name]; found && !container.gone {
		return "", fmt.Errorf("%w %s: %w", ErrNameTaken, name, &EngineError{Status: http.StatusConflict, Message: "name is already in use"})
	}
	f.containers[name] = &fakeContainer{id: "id-" + name, number: spec.Call}
	return "id-" + name, nil
}

func (f *fakeContainers) Start(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("start " + name)
	if f.down {
		return errDaemon
	}
	container, found := f.containers[name]
	if !found || container.gone {
		return fmt.Errorf("%w: %s", ErrContainerMissing, name)
	}
	container.running = true
	return nil
}

func (f *fakeContainers) Inspect(ctx context.Context, name string) (ContainerState, error) {
	if err := ctx.Err(); err != nil {
		return ContainerState{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("inspect " + name)
	if f.down {
		return ContainerState{}, errDaemon
	}
	if f.blind {
		return ContainerState{}, &EngineError{Status: http.StatusInternalServerError, Message: "inspect failed"}
	}
	container, found := f.containers[name]
	if !found || container.gone {
		return ContainerState{}, fmt.Errorf("%w: %s", ErrContainerMissing, name)
	}
	state := ContainerState{ID: container.id, Running: container.running, Call: strconv.FormatInt(container.number, 10),
		Status: "exited"}
	if container.running {
		state.Status = "running"
	}
	if container.status != "" {
		state.Status = container.status
	}
	if f.foreign != "" {
		state.Call = f.foreign
	}
	return state, nil
}

// hook takes the one-shot hook of the kind and forgets it: a hook runs once, whatever writer
// asks for the container next.
func (f *fakeContainers) hook(kind *func()) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	hook := *kind
	*kind = nil
	return hook
}

func (f *fakeContainers) Kill(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err // the real client does not send a request of a stopped coordinator
	}
	if err := f.kill(ctx, name); err != nil {
		return err
	}
	if hook := f.hook(&f.afterKill); hook != nil {
		hook() // after the kill, with no lock held: the test may run another writer here
	}
	return nil
}

func (f *fakeContainers) kill(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("kill " + name)
	if f.onKill != nil {
		f.onKill()
		if err := ctx.Err(); err != nil {
			return err // the coordinator was stopped while the request was on its way
		}
	}
	if f.down {
		return errDaemon
	}
	container, found := f.containers[name]
	if !found || container.gone {
		return fmt.Errorf("%w: %s", ErrContainerMissing, name)
	}
	switch {
	case f.vanish:
		container.gone = true
	case !f.survives:
		container.running = false
	}
	return nil
}

func (f *fakeContainers) Remove(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := f.remove(name)
	if hook := f.hook(&f.afterRemove); hook != nil && err == nil {
		hook() // after the removal, with no lock held: the test may hold the writer here
	}
	return err
}

func (f *fakeContainers) remove(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("remove " + name)
	if f.down {
		return errDaemon
	}
	container, found := f.containers[name]
	if !found || container.gone {
		return fmt.Errorf("%w: %s", ErrContainerMissing, name)
	}
	if container.running {
		return &EngineError{Status: http.StatusConflict, Message: "You cannot remove a running container"}
	}
	container.gone = true
	return nil
}

type containerFixture struct {
	t          *testing.T
	path       string
	store      *store.Store
	calls      *Calls
	dir        string // scenario directory of the stand-in the coordinator must never call
	spec       ExecutorSpec
	workspace  Workspace
	containers *fakeContainers
	executor   *fakeExecutor
	worktree   string // the path the executor prepares in its container
	reserved   store.Reservation
	command    Command
}

// newContainerFixture prepares the calls of the coordinator that reaches the executor only
// through its container, with a reserved task and no local worktree.
func newContainerFixture(t *testing.T) *containerFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	dir := fakeKilo(t)
	containers := newFakeContainers()
	executor := newFakeExecutor(t)
	spec := ExecutorSpec{Image: "kilo-man-executor:test", User: "1000:1000", Network: "kilo-man_internal",
		Binds: []string{"/srv/work:/work"}, Env: []string{"GITHUB_TOKEN=secret"}}
	workspace := Workspace{Repo: "/work/tp", Base: "origin/develop"}
	calls := wireContainers(t, st, containers, executor, spec, workspace)
	calls.kilo = NewKilo(filepath.Join(dir, "kilo")) // a process started by the coordinator would show here
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: "I_9", Number: 9,
		Title: "Один слот", Body: "Тело", URL: "https://github.com/example/tp/issues/9"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	worktree := filepath.Join(t.TempDir(), "issue-9")
	if _, err := calls.Assign(context.Background(), reserved.Task.ID, worktree, branch); err != nil {
		t.Fatalf("Assign() error = %v", err)
	}
	if _, err := os.Stat(worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Assign() подготовил worktree локально в контейнерном режиме: %v", err)
	}
	if got := invocations(t, dir); len(got) != 0 {
		t.Fatalf("Assign() обратился к CLI в контейнерном режиме: %q", got)
	}
	return &containerFixture{t: t, path: path, store: st, calls: calls, dir: dir, spec: spec, workspace: workspace,
		containers: containers, executor: executor, worktree: worktree, reserved: reserved,
		command: Command{Role: RoleDeveloper, Model: "provider/model", Reasoning: "high", Timeout: time.Minute,
			Worktree: worktree, Branch: branch, Message: "Выполни issue #9"}}
}

// wireContainers returns the container calls of the coordinator with short waits for the stand.
func wireContainers(t *testing.T, st *store.Store, containers *fakeContainers, executor *fakeExecutor,
	spec ExecutorSpec, workspace Workspace) *Calls {
	t.Helper()
	calls, err := NewContainerCalls(st, containers, spec, workspace, 1)
	if err != nil {
		t.Fatalf("NewContainerCalls() error = %v", err)
	}
	calls.address = func(int64) string { return executor.server.URL }
	calls.pace = pace{ready: 2 * time.Second, grace: time.Second, stop: 300 * time.Millisecond,
		poll: 20 * time.Millisecond, request: 5 * time.Second}
	return calls
}

// reopen returns the calls of a restarted coordinator over the same stand.
func (f *containerFixture) reopen() *Calls {
	f.t.Helper()
	st, err := store.Open(f.path)
	if err != nil {
		f.t.Fatalf("store.Open() после перезапуска error = %v", err)
	}
	f.t.Cleanup(func() { st.Close() })
	return wireContainers(f.t, st, f.containers, f.executor, f.spec, f.workspace)
}

// ranByNobody checks that the coordinator started no process of a role.
func (f *containerFixture) ranByNobody() {
	f.t.Helper()
	if got := invocations(f.t, f.dir); len(got) != 0 {
		f.t.Errorf("координатор сам запустил CLI: %q", got)
	}
}

// slotHeld checks that the attempt still holds its slot.
func (f *containerFixture) slotHeld() {
	f.t.Helper()
	if slot, err := f.store.Slot(context.Background(), f.reserved.Attempt.ID); err != nil || slot.Number != f.reserved.Slot.Number {
		f.t.Errorf("слот = %+v, %v; want удержанный %d", slot, err, f.reserved.Slot.Number)
	}
}

// slotFree checks that the attempt holds no slot.
func (f *containerFixture) slotFree() {
	f.t.Helper()
	if _, err := f.store.Slot(context.Background(), f.reserved.Attempt.ID); !errors.Is(err, store.ErrNotFound) {
		f.t.Errorf("слот не освобождён после подтверждённой остановки: %v", err)
	}
}

// rejects checks that the next call is refused while the call stays unconfirmed and nothing starts.
func (f *containerFixture) rejects(calls *Calls, call store.Call) {
	f.t.Helper()
	events, requests := len(f.containers.asked()), len(f.executor.started())
	next, err := calls.Call(context.Background(), f.reserved.Task.ID, f.command)
	if !errors.Is(err, store.ErrCallActive) || !strings.Contains(err.Error(), fmt.Sprintf("вызова %d", call.ID)) {
		f.t.Errorf("Call() при неподтверждённой остановке = %+v, error = %v; want %v с номером вызова %d",
			next, err, store.ErrCallActive, call.ID)
	}
	if got := len(f.containers.asked()); got != events {
		f.t.Errorf("при неподтверждённой остановке обращений к Docker %d, было %d; want без новых", got, events)
	}
	if got := len(f.executor.started()); got != requests {
		f.t.Errorf("при неподтверждённой остановке исполнитель получил %d вызовов, было %d; want без новых", got, requests)
	}
	f.ranByNobody()
}

func TestContainerCallRunsThroughExecutorAndRemovesContainer(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID

	call, err := f.calls.Call(ctx, task, f.command)
	if err != nil || call.State != store.CallStopped || call.Err != "" || call.Session != "ses_executor" ||
		call.Output != "/var/log/kilo-man/call-1.log" {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с сессией и путём лога исполнителя", call, err)
	}
	// The executor took the call: the record keeps the moment, and no check confirmed the stop.
	if call.PostedAt.IsZero() || call.PostedAt.Before(call.StartedAt) || !call.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v; want время передачи вызова исполнителю не раньше начала вызова и без времени сверки", call)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_executor" {
		t.Errorf("Session(developer) = %+v, %v; want ses_executor", saved, err)
	}
	f.slotFree()
	f.ranByNobody()
	want := []string{"create kilo-man-call-1", "start kilo-man-call-1", "inspect kilo-man-call-1",
		"kill kilo-man-call-1", "inspect kilo-man-call-1", "remove kilo-man-call-1"}
	if got := f.containers.asked(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("обращения к Docker =\n%s\n; want\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	wantSpec := ContainerSpec{Executor: f.spec, Call: call.ID, Mark: call.Mark, Attempt: attempt}
	if got := f.containers.specs; len(got) != 1 || got[0].Call != wantSpec.Call || got[0].Mark != wantSpec.Mark ||
		got[0].Attempt != wantSpec.Attempt || fmt.Sprint(got[0].Executor) != fmt.Sprint(wantSpec.Executor) {
		t.Errorf("спецификация контейнера = %+v; want %+v", got, wantSpec)
	}
	wantCommand := f.command
	wantCommand.Session = ""
	requests := f.executor.started()
	if len(requests) != 1 || requests[0].ID != call.ID || requests[0].Mark != call.Mark ||
		requests[0].Repo != "/work/tp" || requests[0].Base != "origin/develop" ||
		fmt.Sprint(requests[0].Command) != fmt.Sprint(wantCommand) {
		t.Errorf("запрос к исполнителю = %+v; want вызов %d с командой %+v", requests, call.ID, wantCommand)
	}
	if f.executor.stops != 1 {
		t.Errorf("Stop() вызван %d раз; want 1: остановка в исполнителе идёт всегда", f.executor.stops)
	}

	// The next call of the developer continues the session the executor reported.
	rework := f.command
	rework.Message = "Доработка"
	second, err := f.calls.Call(ctx, task, rework)
	if err != nil || second.State != store.CallStopped || second.ID != call.ID+1 {
		t.Fatalf("повторный Call() = %+v, %v; want второй остановленный вызов", second, err)
	}
	if requests := f.executor.started(); len(requests) != 2 || requests[1].Command.Session != "ses_executor" ||
		requests[1].Command.Message != "Доработка" {
		t.Errorf("второй запрос к исполнителю = %+v; want продолжение сессии ses_executor", requests)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallConfirmsStopByContainerWhenExecutorReportsUnknown(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	const leftover = "превышен таймаут вызова, остановка процесса и его потомков не подтверждена: " +
		"остались процессы вызова pid 7 (потомок вне группы процессов)"
	f.executor.script(CallState{State: store.CallUnknown, Session: "ses_executor", Error: leftover + waiting}, false)

	call, err := f.calls.Call(ctx, task, f.command)
	if err != nil || call.State != store.CallStopped {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов: контейнер подтверждает остановку", call, err)
	}
	if !strings.Contains(call.Err, leftover) || !strings.Contains(call.Err, "остановка подтверждена: контейнер вызова kilo-man-call-1 не работает") ||
		strings.Contains(call.Err, waiting) {
		t.Errorf("причина = %q; want прежняя причина и подтверждение контейнером без ожидания человека", call.Err)
	}
	if call.Session != "ses_executor" {
		t.Errorf("Session = %q; want ses_executor", call.Session)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_executor" {
		t.Errorf("Session(developer) = %+v, %v; want ses_executor", saved, err)
	}
	f.slotFree()
	f.ranByNobody()
	if got := f.containers.asked(); got[len(got)-3] != "kill kilo-man-call-1" || got[len(got)-1] != "remove kilo-man-call-1" {
		t.Errorf("обращения к Docker = %q; want контейнер остановлен и убран", got)
	}
}

func TestContainerCallStaysUnknownWhileContainerRuns(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	const leftover = "остались процессы вызова pid 7 (потомок вне группы процессов)"
	f.containers.survives = true
	f.executor.script(CallState{State: store.CallUnknown, Error: leftover + waiting}, false)

	call, err := f.calls.Call(ctx, task, f.command)
	if err != nil || call.State != store.CallUnknown {
		t.Fatalf("Call() = %+v, %v; want неизвестное состояние", call, err)
	}
	if !strings.Contains(call.Err, "контейнер вызова kilo-man-call-1 работает") || !strings.Contains(call.Err, leftover) ||
		!strings.HasSuffix(call.Err, waiting) {
		t.Errorf("причина = %q; want работающий контейнер, прежняя причина и ожидание человека", call.Err)
	}
	f.slotHeld()
	f.ranByNobody()
	for _, event := range f.containers.asked() {
		if strings.HasPrefix(event, "remove") {
			t.Errorf("работающий контейнер убран: %q", event)
		}
	}
	// While the container runs the next call gets neither the slot nor the worktree.
	f.rejects(f.calls, call)

	// The coordinator restarts: the same decisions, and the repeats do not add a record.
	restarted := f.reopen()
	for round := 0; round < 2; round++ {
		after, err := restarted.Recheck(ctx, call)
		if !errors.Is(err, store.ErrCallActive) || after.State != store.CallUnknown || after.Err != call.Err {
			t.Errorf("Recheck() при работающем контейнере = %+v, %v; want неизвестное состояние с прежней причиной", after, err)
		}
		f.slotHeld()
		if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != store.CallUnknown || stored.Err != call.Err {
			t.Errorf("Call() = %+v, %v; want неизвестный вызов с прежней причиной", stored, err)
		}
	}
	if _, err := f.store.Call(ctx, call.ID+1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("повторная сверка добавила запись: %v", err)
	}
	f.rejects(restarted, call)

	// The operator stopped the container: the next recheck confirms the stop.
	f.containers.set("kilo-man-call-1", false)
	after, err := restarted.Recheck(ctx, call)
	if err != nil || after.State != store.CallStopped {
		t.Fatalf("Recheck() после остановки контейнера = %+v, %v; want остановленный вызов", after, err)
	}
	if !strings.HasPrefix(after.Err, leftover) || !strings.Contains(after.Err, "остановка подтверждена") ||
		strings.Contains(after.Err, waiting) {
		t.Errorf("причина = %q; want прежняя причина с подтверждением", after.Err)
	}
	f.slotFree()
	if pending, err := f.store.UnconfirmedCalls(ctx); err != nil || len(pending) != 0 {
		t.Errorf("UnconfirmedCalls() после подтверждения = %+v, %v; want пусто", pending, err)
	}
	// A repeated recheck of the settled call changes nothing.
	if again, err := restarted.Recheck(ctx, call); err != nil || again.Err != after.Err || again.State != store.CallStopped {
		t.Errorf("повторный Recheck() = %+v, %v; want тот же остановленный вызов", again, err)
	}
	if _, err := f.store.Call(ctx, call.ID+1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("повторная сверка добавила запись: %v", err)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallStaysUnknownWhenDockerCannotConfirm(t *testing.T) {
	for _, tc := range []struct {
		name, note string
		downAt     func(f *containerFixture)
	}{
		{name: "daemon fails at the confirmation", note: "осмотр контейнера вызова не удался",
			downAt: func(f *containerFixture) { f.executor.onStart = func() { f.containers.setDown(true) } }},
		{name: "daemon is down from the start", note: "контейнер вызова не создан",
			downAt: func(f *containerFixture) { f.containers.setDown(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			ctx := context.Background()
			tc.downAt(f)

			call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
			if err != nil || call.State != store.CallUnknown || !strings.Contains(call.Err, tc.note) ||
				!strings.Contains(call.Err, "Docker") || !strings.HasSuffix(call.Err, waiting) {
				t.Fatalf("Call() = %+v, %v; want неизвестное состояние с причиной %q", call, err, tc.note)
			}
			f.slotHeld()
			f.ranByNobody()
			f.rejects(f.calls, call)

			// Docker is back: the recheck decides by the inspection alone.
			f.containers.setDown(false)
			after, err := f.calls.Recheck(ctx, call)
			if err != nil || after.State != store.CallStopped || !strings.Contains(after.Err, tc.note) ||
				!strings.Contains(after.Err, "остановка подтверждена") || strings.Contains(after.Err, waiting) {
				t.Errorf("Recheck() = %+v, %v; want остановленный вызов с прежней причиной и подтверждением", after, err)
			}
			f.slotFree()
			f.ranByNobody()
		})
	}
}

func TestContainerCallConfirmsWhenContainerIsGone(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	f.containers.vanish = true // the killed container leaves Docker before the inspection

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallStopped || call.Err != "" || call.Session != "ses_executor" {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов: контейнера нет, значит процесс не работает", call, err)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallStaysUnknownOnForeignLabel(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	f.containers.foreign = "99" // the container of the name belongs to another call

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallUnknown || !strings.Contains(call.Err, "kilo-man.call=99") ||
		!strings.HasSuffix(call.Err, waiting) {
		t.Fatalf("Call() = %+v, %v; want неизвестное состояние с чужой меткой", call, err)
	}
	f.slotHeld()
	// The foreign container is not ours to stop: the label was checked first, so it keeps
	// running and no kill was ever sent to it.
	if !f.containers.running("kilo-man-call-1") {
		t.Errorf("чужой контейнер остановлен: остановка отправлена до сверки метки")
	}
	for _, event := range f.containers.asked() {
		if strings.HasPrefix(event, "kill ") {
			t.Errorf("kill отправлен чужому контейнеру: %q", event)
		}
	}
	f.rejects(f.calls, call)

	// The right container is back under the name: the inspection confirms the stop.
	f.containers.foreign = ""
	if after, err := f.calls.Recheck(ctx, call); err != nil || after.State != store.CallStopped {
		t.Errorf("Recheck() = %+v, %v; want остановленный вызов", after, err)
	}
	f.slotFree()
}

// uncreated and unstarted are the stands-in of Docker that refuse one step of the launch of the
// container and answer the rest as the stand does, as a daemon that is reached but fails.
type uncreated struct{ Containers }

func (uncreated) Create(context.Context, ContainerSpec) (string, error) {
	return "", &EngineError{Status: http.StatusInternalServerError, Message: "driver failed"}
}

type unstarted struct{ Containers }

func (unstarted) Start(context.Context, string) error {
	return &EngineError{Status: http.StatusInternalServerError, Message: "driver failed"}
}

func TestContainerCallEndsWhenExecutorRefusesOrVanishes(t *testing.T) {
	for _, tc := range []struct {
		name, note string
		refusal    int
		refuse     string // create or start: the daemon fails that step of the launch
		silent     bool   // the executor never answers
	}{
		{name: "container not created", note: "контейнер вызова не создан", refuse: "create"},
		{name: "container not started", note: "контейнер вызова не запущен", refuse: "start"},
		{name: "executor refuses the call", note: "исполнитель не принял вызов", refusal: http.StatusConflict},
		{name: "executor never answers", note: "исполнитель не ответил", silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			f.executor.refusal = tc.refusal
			switch {
			case tc.refuse == "create":
				f.calls.containers = uncreated{f.containers}
			case tc.refuse == "start":
				f.calls.containers = unstarted{f.containers}
			case tc.silent:
				f.executor.server.Close()
				f.calls.pace.ready = 100 * time.Millisecond
			}
			call, err := f.calls.Call(context.Background(), f.reserved.Task.ID, f.command)
			if err != nil || call.State != store.CallStopped || !strings.Contains(call.Err, tc.note) ||
				!strings.Contains(call.Err, "остановка подтверждена") || call.Session != "" {
				t.Errorf("Call() = %+v, %v; want остановленный вызов с причиной %q: контейнер остановлен", call, err, tc.note)
			}
			// The run itself confirmed the stop by its inspection: no check took part, and the
			// record keeps no time of one, whatever the confirmation in the reason says. The
			// executor never got the call, and the record keeps no time of that either.
			if stored, err := f.store.Call(context.Background(), call.ID); err != nil || !stored.StopCheckedAt.IsZero() ||
				!stored.PostedAt.IsZero() {
				t.Errorf("Call() в базе = %+v, %v; want без времени сверки и передачи: остановку подтвердил сам запуск, вызов не дошёл до исполнителя",
					stored, err)
			}
			f.slotFree()
			f.ranByNobody()
		})
	}
}

func TestRecheckKeepsTheTimeOfItsConfirmation(t *testing.T) {
	// The check confirms the stop of a call the restart cut off: the record keeps the time of the
	// check, with or without a report of the executor, and a check that confirms nothing keeps none.
	f := newContainerFixture(t)
	ctx := context.Background()
	attempt := f.reserved.Attempt.ID
	window := f.calls.pace.ready + f.calls.pace.grace

	// The executor lost the call: no session comes into the record.
	f.containers.set("kilo-man-call-1", true)
	lost, err := f.calls.startCall(ctx, attempt, RoleDeveloper, "mark-1")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	clockOf(f.calls, lost, window-time.Second)
	if _, err := f.calls.Recheck(ctx, lost); !errors.Is(err, ErrExecutorNotReady) {
		t.Fatalf("Recheck() внутри срока запуска error = %v; want %v", err, ErrExecutorNotReady)
	}
	if stored, err := f.store.Call(ctx, lost.ID); err != nil || !stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() после сверки в окне запуска = %+v, %v; want без времени сверки", stored, err)
	}
	clockOf(f.calls, lost, window)
	after, err := f.calls.Recheck(ctx, lost)
	if err != nil || after.State != store.CallStopped || after.Session != "" || after.StopCheckedAt.IsZero() {
		t.Errorf("Recheck() = %+v, %v; want остановленный вызов без сессии и со временем сверки", after, err)
	}

	// The executor knows how the role ended: its report and the session come with the time.
	f.executor.know(2, CallState{ID: 2, State: store.CallStopped, Session: "ses_cut",
		Output: "/var/log/kilo-man/call-2.log"}, true)
	f.containers.set("kilo-man-call-2", true)
	worked, err := f.calls.startCall(ctx, attempt, RoleDeveloper, "mark-2")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	clockOf(f.calls, worked, window)
	after, err = f.calls.Recheck(ctx, worked)
	if err != nil || after.State != store.CallStopped || after.Session != "ses_cut" || after.StopCheckedAt.IsZero() {
		t.Errorf("Recheck() = %+v, %v; want остановленный вызов с сессией и со временем сверки", after, err)
	}

	// A check that cannot inspect the container confirms nothing and keeps no time.
	third, err := f.calls.startCall(ctx, attempt, RoleDeveloper, "mark-3")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	clockOf(f.calls, third, window)
	f.containers.blind = true
	if _, err := f.calls.Recheck(ctx, third); !errors.Is(err, store.ErrCallActive) {
		t.Fatalf("Recheck() без осмотра error = %v; want %v", err, store.ErrCallActive)
	}
	if stored, err := f.store.Call(ctx, third.ID); err != nil || stored.State != store.CallUnknown ||
		!stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want неизвестный вызов без времени сверки", stored, err)
	}
	f.containers.blind = false
	if after, err = f.calls.Recheck(ctx, third); err != nil || after.State != store.CallStopped ||
		after.StopCheckedAt.IsZero() {
		t.Errorf("Recheck() после восстановления Docker = %+v, %v; want остановленный вызов со временем сверки", after, err)
	}
	f.slotFree()
}

func TestRecheckLeavesActiveCallAloneWhileRoleRuns(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	// The coordinator was interrupted while the role worked.
	f.executor.know(1, CallState{}, false)
	f.containers.set("kilo-man-call-1", true)
	call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}

	after, err := f.calls.Recheck(ctx, call)
	if !errors.Is(err, ErrRoleRunning) || after.State != store.CallActive {
		t.Errorf("Recheck() при работающей роли = %+v, %v; want активный вызов с %v", after, err, ErrRoleRunning)
	}
	if got := f.containers.asked(); len(got) != 0 {
		t.Errorf("контейнер тронут при работающей роли: %q", got)
	}
	if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != store.CallActive {
		t.Errorf("Call() = %+v, %v; want активный вызов", stored, err)
	}
	f.slotHeld()

	// The role ended: the next recheck stops the container and takes what the executor reported.
	f.executor.know(1, CallState{ID: 1, State: store.CallStopped, Session: "ses_late",
		Output: "/var/log/kilo-man/call-1.log"}, true)
	after, err = f.calls.Recheck(ctx, call)
	if err != nil || after.State != store.CallStopped || after.Err != "" || after.Session != "ses_late" ||
		after.Output != "/var/log/kilo-man/call-1.log" {
		t.Fatalf("Recheck() после конца роли = %+v, %v; want остановленный вызов с отчётом исполнителя", after, err)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_late" {
		t.Errorf("Session(developer) = %+v, %v; want ses_late", saved, err)
	}
	f.slotFree()
	if got := f.containers.asked(); strings.Join(got, "|") !=
		"inspect kilo-man-call-1|kill kilo-man-call-1|inspect kilo-man-call-1|remove kilo-man-call-1" {
		t.Errorf("обращения к Docker = %q; want осмотр метки, остановка, осмотр и уборка", got)
	}
	f.ranByNobody()
}

// clockOf sets the time of the calls a span after the recorded start of the call: the tests
// move time by the stored start and never sleep.
func clockOf(calls *Calls, call store.Call, after time.Duration) {
	calls.now = func() time.Time { return call.StartedAt.Add(after) }
}

func TestRecheckLeavesStartingCallAloneUntilTheStartWindowPasses(t *testing.T) {
	// The one-shot run recorded the call and is still starting its container. The periodic
	// check of the service comes before the run posted the call or before the executor
	// listens. Inside the window of the start the launch is left alone whatever its container
	// looks like — running, created, stopped or not created at all — and whatever the executor
	// says short of the end of the call; past the window the container goes and the inspection
	// confirms the stop.
	for _, tc := range []struct {
		name      string
		silent    bool   // the executor does not answer at all
		container string // running, created (made, not started), stopped or gone
		note      string
	}{
		{name: "executor does not know the call", container: "running", note: "исполнитель не знает вызова"},
		{name: "executor does not answer", silent: true, container: "running", note: "исполнитель недоступен"},
		{name: "executor does not answer and the container is created, not started", silent: true,
			container: "created", note: "исполнитель недоступен"},
		{name: "executor does not answer and the container does not run", silent: true,
			container: "stopped", note: "исполнитель недоступен"},
		{name: "executor does not answer and the container is gone", silent: true,
			container: "gone", note: "исполнитель недоступен"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			ctx := context.Background()
			switch tc.container {
			case "running":
				f.containers.set("kilo-man-call-1", true)
			case "created":
				f.containers.create("kilo-man-call-1")
			case "stopped":
				f.containers.set("kilo-man-call-1", false)
			default:
				f.containers.forget("kilo-man-call-1")
			}
			call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
			if err != nil {
				t.Fatalf("startCall() error = %v", err)
			}
			window := f.calls.pace.ready + f.calls.pace.grace
			if tc.silent {
				f.executor.server.Close()
			}

			clockOf(f.calls, call, window-time.Second)
			after, err := f.calls.Recheck(ctx, call)
			if !errors.Is(err, ErrExecutorNotReady) || after.State != store.CallActive || after.Err != "" ||
				!strings.Contains(err.Error(), "исполнитель ещё не ответил в окне запуска") {
				t.Errorf("Recheck() внутри срока запуска = %+v, %v; want активный вызов без решения и %v",
					after, err, ErrExecutorNotReady)
			}
			// The launch is not touched at all: Docker is not even asked, so neither a created nor
			// a missing container of a legitimate launch passes for a confirmed stop.
			if got := f.containers.asked(); len(got) != 0 {
				t.Errorf("обращения к Docker внутри срока запуска = %q; want ни одного", got)
			}
			if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != store.CallActive ||
				stored.Err != "" {
				t.Errorf("Call() = %+v, %v; want активный вызов без причины: сверка ничего не записывает", stored, err)
			}
			f.slotHeld()

			// The window has run out and the executor still neither knows nor answers: the run
			// will not post the call, the container goes and the inspection confirms the stop.
			clockOf(f.calls, call, window)
			after, err = f.calls.Recheck(ctx, call)
			if err != nil || after.State != store.CallStopped || !strings.Contains(after.Err, tc.note) ||
				!strings.Contains(after.Err, "остановка подтверждена") {
				t.Fatalf("Recheck() после срока запуска = %+v, %v; want остановленный вызов с причиной %q",
					after, err, tc.note)
			}
			if f.containers.running("kilo-man-call-1") {
				t.Errorf("контейнер работает после срока запуска")
			}
			f.slotFree()
		})
	}
}

func TestContainerCallKeepsTheReportOfARecheckThatConfirmedTheCall(t *testing.T) {
	// The check of the service lands between the last answer of the executor and the next
	// question of the one-shot run: it takes the report of the executor, stops the container,
	// confirms the stop and frees the slot. The run then finds the executor gone; its own, less
	// informed record must not overwrite the confirmed one, and the run ends with the report.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.calls.pace.poll = time.Second // the run asks rarely: the check lands between two questions
	done := make(chan struct{})
	var call store.Call
	var err error
	go func() {
		defer close(done)
		call, err = f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	}()
	// The run has posted the call and the role works.
	for start := time.Now(); len(f.executor.started()) == 0; {
		if time.Since(start) > 10*time.Second {
			t.Fatal("run не отправил вызов исполнителю")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The role ends: the executor reports the result.
	report := CallState{ID: 1, State: store.CallStopped, Session: "ses_done",
		Output: "/var/log/kilo-man/call-1.log"}
	f.executor.know(1, report, true)

	// The check of the service comes before the run asks again.
	active, err := f.store.UnconfirmedCall(ctx, f.reserved.Attempt.ID)
	if err != nil || active.State != store.CallActive {
		t.Fatalf("UnconfirmedCall() = %+v, %v; want активный вызов", active, err)
	}
	checked, err := f.calls.Recheck(ctx, active)
	if err != nil || checked.State != store.CallStopped || checked.Session != "ses_done" {
		t.Fatalf("Recheck() = %+v, %v; want остановленный вызов с отчётом исполнителя", checked, err)
	}
	f.slotFree()
	// The container is gone: the executor no longer answers the run.
	f.executor.server.Close()

	<-done
	if err != nil || call.State != store.CallStopped || call.Session != "ses_done" ||
		call.Output != "/var/log/kilo-man/call-1.log" || call.Err != "" ||
		strings.Contains(call.Err, "исполнитель исчез") {
		t.Fatalf("Call() = %+v, %v; want отчёт исполнителя: остановленный вызов с сессией и путём лога", call, err)
	}
	if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != store.CallStopped ||
		stored.Session != "ses_done" || stored.Output != "/var/log/kilo-man/call-1.log" || stored.Err != "" {
		t.Errorf("Call() в базе = %+v, %v; want запись сверки с отчётом исполнителя", stored, err)
	}
	if saved, err := f.store.Session(ctx, f.reserved.Task.ID, RoleDeveloper); err != nil || saved.ID != "ses_done" {
		t.Errorf("Session(developer) = %+v, %v; want ses_done", saved, err)
	}
	f.slotFree()
	f.ranByNobody()
}

// awaitPosted waits until the run has posted its call to the executor.
func awaitPosted(t *testing.T, f *containerFixture) {
	t.Helper()
	for start := time.Now(); len(f.executor.started()) == 0; {
		if time.Since(start) > 10*time.Second {
			t.Fatal("run не отправил вызов исполнителю")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// create makes the container of the name exist without running, as right after its creation.
func (f *fakeContainers) create(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers[name] = &fakeContainer{id: "id-" + name, number: callNumber(name), status: "created"}
}

// forget makes the container of the name disappear from Docker, as after docker rm.
func (f *fakeContainers) forget(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if container := f.containers[name]; container != nil {
		container.gone = true
	}
}

// awaitSignal waits for the signal and fails the test instead of hanging when it never comes.
func awaitSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(10 * time.Second):
		t.Fatalf("не дождался: %s", what)
	}
}

func TestContainerCallKeepsItsReportWhenARecheckRecordsTheCallFirst(t *testing.T) {
	// Entry a of the review: the role ended and the run is stopping its container. Between its
	// kill and its record the check of the service reads the still active call, finds the
	// executor gone and records the call by its inspection. The run has put the report into the
	// record before the kill, so the record of the check keeps it, and the run comes back with
	// the report. The report of the executor is any ended state it reported: a role that ended
	// before its process, as on an incompatible profile, leaves neither a session nor a log,
	// only its reason — and that reason stands as well (entry c of the review).
	for _, tc := range []struct {
		name    string
		report  CallState
		session string // the session the next call of the developer continues
	}{
		{name: "report with a session and a log",
			report:  CallState{ID: 1, State: store.CallStopped, Session: "ses_done", Output: "/var/log/kilo-man/call-1.log"},
			session: "ses_done"},
		{name: "report of a role that ended before its process",
			report: CallState{ID: 1, State: store.CallStopped,
				Error: "профиль не предоставляет роль \"developer\""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			ctx := context.Background()
			f.calls.pace.poll = 500 * time.Millisecond // the run asks rarely: the test leads the race
			f.executor.script(CallState{ID: 1, State: store.CallActive}, true)
			done := make(chan struct{})
			var call store.Call
			var err error
			go func() {
				defer close(done)
				call, err = f.calls.Call(ctx, f.reserved.Task.ID, f.command)
			}()
			awaitPosted(t, f)
			active, err := f.store.UnconfirmedCall(ctx, f.reserved.Attempt.ID)
			if err != nil || active.State != store.CallActive {
				t.Fatalf("UnconfirmedCall() = %+v, %v; want активный вызов", active, err)
			}
			clockOf(f.calls, active, f.calls.pace.ready+f.calls.pace.grace) // past the window of the start
			killed := make(chan struct{})
			f.containers.afterKill = func() {
				f.executor.server.Close() // the executor is gone with its container
				close(killed)
			}
			release := make(chan struct{})
			f.containers.afterRemove = func() { <-release } // the run records its call after the check did
			f.executor.know(1, tc.report, true)             // the role ended

			awaitSignal(t, killed, "остановка контейнера самим run")
			// The check of the service lands in the gap: the record is still active.
			checked, err := f.calls.Recheck(ctx, active)
			if err != nil || checked.State != store.CallStopped || checked.Session != tc.session ||
				checked.Output != tc.report.Output || checked.Err != tc.report.Error {
				t.Errorf("Recheck() = %+v, %v; want остановленный вызов с отчётом исполнителя", checked, err)
			}
			close(release)
			awaitSignal(t, done, "запись вызова самим run")
			if err != nil || call.State != store.CallStopped || call.Session != tc.session ||
				call.Output != tc.report.Output || call.Err != tc.report.Error ||
				strings.Contains(call.Err, "исполнитель недоступен") {
				t.Fatalf("Call() = %+v, %v; want отчёт исполнителя без «исполнитель недоступен»", call, err)
			}
			if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != store.CallStopped ||
				stored.Session != tc.session || stored.Output != tc.report.Output || stored.Err != tc.report.Error {
				t.Errorf("Call() в базе = %+v, %v; want запись с отчётом исполнителя", stored, err)
			}
			saved, err := f.store.Session(ctx, f.reserved.Task.ID, RoleDeveloper)
			if tc.session == "" {
				if !errors.Is(err, store.ErrNotFound) {
					t.Errorf("Session(developer) = %+v, %v; want %v: сессии не было", saved, err, store.ErrNotFound)
				}
			} else if err != nil || saved.ID != tc.session {
				t.Errorf("Session(developer) = %+v, %v; want %s", saved, err, tc.session)
			}
			f.slotFree()
			f.ranByNobody()
		})
	}
}

func TestContainerCallKeepsTheReportWhenARecheckStoppedTheContainerFirst(t *testing.T) {
	// Entry b of the review: the check of the service took the report of the executor and killed
	// the container, but has not recorded the call yet; the run finds the executor gone and
	// records the call first. The check has put the report into the record before the kill, so
	// the record of the run keeps it, and the run comes back with the report. A report that the
	// executor could not confirm itself comes without the end for a human: once the run confirms
	// the stop, the record does not wait for one.
	for _, tc := range []struct {
		name    string
		report  CallState
		session string
	}{
		{name: "report with a session and a log",
			report:  CallState{ID: 1, State: store.CallStopped, Session: "ses_done", Output: "/var/log/kilo-man/call-1.log"},
			session: "ses_done"},
		{name: "report the executor could not confirm",
			report: CallState{ID: 1, State: store.CallUnknown,
				Error: "остались процессы вызова pid 7 (потомок вне группы процессов)" + waiting}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			ctx := context.Background()
			f.calls.pace.poll = 500 * time.Millisecond // the run asks rarely: the check stops the container first
			f.executor.script(CallState{ID: 1, State: store.CallActive}, true)
			done := make(chan struct{})
			var call store.Call
			var err error
			go func() {
				defer close(done)
				call, err = f.calls.Call(ctx, f.reserved.Task.ID, f.command)
			}()
			awaitPosted(t, f)
			active, err := f.store.UnconfirmedCall(ctx, f.reserved.Attempt.ID)
			if err != nil || active.State != store.CallActive {
				t.Fatalf("UnconfirmedCall() = %+v, %v; want активный вызов", active, err)
			}
			killed := make(chan struct{})
			release := make(chan struct{})
			f.containers.afterKill = func() {
				f.executor.server.Close() // the executor is gone with its container
				close(killed)
				<-release // the check records its call after the run did
			}
			f.executor.know(1, tc.report, true) // the role ended
			checked := make(chan struct{})
			var after store.Call
			var checkErr error
			go func() {
				defer close(checked)
				after, checkErr = f.calls.Recheck(ctx, active)
			}()

			awaitSignal(t, killed, "остановка контейнера сверкой")
			awaitSignal(t, done, "запись вызова самим run") // the run found the executor gone and recorded first
			reason := withoutWaiting(tc.report.Error)
			if err != nil || call.State != store.CallStopped || call.Session != tc.session ||
				call.Output != tc.report.Output || call.Err != reason ||
				strings.Contains(call.Err, "исполнитель исчез") {
				t.Fatalf("Call() = %+v, %v; want отчёт исполнителя, а не «исполнитель исчез»", call, err)
			}
			close(release)
			awaitSignal(t, checked, "запись вызова сверкой")
			if checkErr != nil || after.State != store.CallStopped || after.Session != tc.session ||
				after.Output != tc.report.Output || after.Err != reason {
				t.Errorf("Recheck() = %+v, %v; want остановленный вызов с отчётом исполнителя", after, checkErr)
			}
			if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != store.CallStopped ||
				stored.Session != tc.session || stored.Output != tc.report.Output || stored.Err != reason {
				t.Errorf("Call() в базе = %+v, %v; want запись с отчётом исполнителя без ожидания человека", stored, err)
			}
			if saved, err := f.store.Session(ctx, f.reserved.Task.ID, RoleDeveloper); tc.session == "" {
				if !errors.Is(err, store.ErrNotFound) {
					t.Errorf("Session(developer) = %+v, %v; want %v: сессии не было", saved, err, store.ErrNotFound)
				}
			} else if err != nil || saved.ID != tc.session {
				t.Errorf("Session(developer) = %+v, %v; want %s", saved, err, tc.session)
			}
			f.slotFree()
			f.ranByNobody()
		})
	}
}

func TestStartWindowCoversTheWorstStartOfTheRun(t *testing.T) {
	// The one-shot run records the call, then asks Docker twice (create and start), waits for
	// the readiness of the executor and posts the call: until that last moment the executor may
	// not know the call or not answer, and the periodic check has no right to stop it.
	worst := 2*dockerTimeout + containerPace.ready + containerPace.request
	if window := containerPace.ready + containerPace.grace; window < worst {
		t.Errorf("окно запуска %s короче худшего пути запуска %s: сверка остановит законный запуск", window, worst)
	}
}

// The three calls below differ only by what the record says about the executor: the dispatcher
// sends a call whose executor told how it ended to the human and keeps the former way for one
// whose executor never did.

func TestContainerCallKeepsTheReportOfARoleThatEndedBeforeItsProcess(t *testing.T) {
	// The executor took the call and told at once how it ended, before any process of the role:
	// no session and no log come, only its reason. The record keeps the report of the executor
	// with its time, and the dispatcher sends such a call to the human.
	f := newContainerFixture(t)
	ctx := context.Background()
	const cause = `профиль не предоставляет роль "developer"`
	f.executor.script(CallState{ID: 1, State: store.CallStopped, Error: cause}, false)

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallStopped || call.Session != "" || call.Output != "" || call.Err != cause {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с причиной исполнителя без сессии и лога", call, err)
	}
	if call.PostedAt.IsZero() || call.ReportedAt.IsZero() || call.ReportedAt.Before(call.StartedAt) ||
		!call.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v; want времена передачи и отчёта не раньше начала вызова и без времени сверки", call)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallKeepsTheSessionThePollBroughtWhileTheRoleRuns(t *testing.T) {
	// The events of the run named the session while the role works. The poll of the run puts the
	// number into the record at once: another process of the coordinator reads it there before
	// the end — the record stays active with the time of the post alone, without the time of the
	// report, an output or an error, and the session of the task is not touched. The report of
	// the end is then written over the number as a whole: its time, the output and the error —
	// empty, as the role ended without one and the executor confirmed its stop by itself.
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	report := CallState{ID: 1, State: store.CallStopped, Session: "ses_7f3a", Output: "/var/log/kilo-man/call-1.log"}
	f.executor.session("ses_7f3a")
	f.executor.script(report, true) // the call ends when the executor learns its end
	other := f.reopen()             // another process of the coordinator over the same database
	done := make(chan callOf, 1)
	go func() {
		call, err := f.calls.Call(ctx, task, f.command)
		done <- callOf{call: call, err: err}
	}()
	awaitPosted(t, f)
	running := awaitSession(t, other, 1)
	if running.State != store.CallActive || running.Session != "ses_7f3a" || running.PostedAt.IsZero() ||
		!running.ReportedAt.IsZero() || !running.FinishedAt.IsZero() || !running.StopCheckedAt.IsZero() ||
		running.Output != "" || running.Err != "" {
		t.Errorf("Call() во время роли = %+v; want активный вызов с номером сессии и временем передачи, "+
			"без времени отчёта, вывода и причины", running)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session(developer) во время роли = %+v, %v; want %v: сессия задачи меняется только итоговым отчётом",
			saved, err, store.ErrNotFound)
	}
	f.slotHeld()

	// The role ended without an error: the executor tells it, and the run writes the report.
	f.executor.know(1, report, true)
	var got callOf
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("Call() не вернулся после конца роли")
	}
	call := got.call
	if got.err != nil || call.State != store.CallStopped || call.Err != "" || call.Session != "ses_7f3a" ||
		call.Output != report.Output || call.ReportedAt.IsZero() || call.ReportedAt.Before(call.StartedAt) ||
		!call.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов с отчётом целиком: номер, вывод, пустая ошибка "+
			"и время отчёта", call, got.err)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_7f3a" {
		t.Errorf("Session(developer) = %+v, %v; want ses_7f3a из отчёта", saved, err)
	}
	f.slotFree()
	f.ranByNobody()
}

// awaitSession waits until the record of the call gets the number of its session and returns it.
func awaitSession(t *testing.T, other *Calls, callID int64) store.Call {
	t.Helper()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		call, err := other.store.Call(context.Background(), callID)
		if err == nil && call.Session != "" {
			return call
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("запись вызова %d за 10 с не получила номер сессии: %+v, %v", callID, call, err)
		}
	}
}

func TestRecheckKeepsTheSessionWhileTheRoleRuns(t *testing.T) {
	// The coordinator was interrupted while the role worked. Its check finds the role running
	// and the executor answering with the number of the session the events named: the number
	// goes into the record for a snapshot of the working role, and the call is left alone as
	// before — the container is not touched, the slot stays held, and no time of the report and
	// no error are written. A check of a call without a number writes nothing.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.containers.set("kilo-man-call-1", true)
	call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	f.executor.know(1, CallState{}, false)
	after, err := f.calls.Recheck(ctx, call)
	if !errors.Is(err, ErrRoleRunning) || after.State != store.CallActive {
		t.Errorf("Recheck() без номера = %+v, %v; want активный вызов с %v", after, err, ErrRoleRunning)
	}
	if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.Session != "" || !stored.ReportedAt.IsZero() ||
		stored.Err != "" {
		t.Errorf("Call() после сверки без номера = %+v, %v; want активный вызов без номера, отчёта и причины", stored, err)
	}

	f.executor.session("ses_7f3a")
	after, err = f.calls.Recheck(ctx, call)
	if !errors.Is(err, ErrRoleRunning) || after.State != store.CallActive {
		t.Errorf("Recheck() = %+v, %v; want активный вызов с %v", after, err, ErrRoleRunning)
	}
	stored, err := f.store.Call(ctx, call.ID)
	if err != nil || stored.State != store.CallActive || stored.Session != "ses_7f3a" || !stored.ReportedAt.IsZero() ||
		!stored.FinishedAt.IsZero() || !stored.StopCheckedAt.IsZero() || stored.Output != "" || stored.Err != "" {
		t.Errorf("Call() после сверки = %+v, %v; want активный вызов с номером сессии — и больше без изменений", stored, err)
	}
	if _, err := f.store.Session(ctx, f.reserved.Task.ID, RoleDeveloper); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session(developer) = %v; want %v: сессия задачи меняется только итоговым отчётом", err, store.ErrNotFound)
	}
	if got := f.containers.asked(); len(got) != 0 {
		t.Errorf("обращения к Docker = %q; want ни одного: контейнер работающей роли не тронут", got)
	}
	f.slotHeld()
	f.ranByNobody()
}

func TestLearnKeepsTheSessionOfAPollApartFromTheReport(t *testing.T) {
	// learn saves the number of the session as soon as a poll of the executor brings it while
	// the role runs: the record gets the number alone — no time of the report, no output, no
	// error — and the session of the task is not touched. The same number again changes nothing,
	// and a running call without a number saves nothing at all.
	f := newContainerFixture(t)
	ctx := context.Background()
	call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	if err := f.store.PostCall(ctx, call.ID); err != nil {
		t.Fatalf("PostCall() error = %v", err)
	}
	before, err := f.store.Call(ctx, call.ID)
	if err != nil {
		t.Fatalf("Call() до номера error = %v", err)
	}
	if err := f.calls.learn(ctx, call.ID, CallState{ID: call.ID, State: store.CallActive}); err != nil {
		t.Fatalf("learn() без номера error = %v; want nil", err)
	}
	if stored, err := f.store.Call(ctx, call.ID); err != nil || stored != before {
		t.Errorf("Call() после learn() без номера = %+v, %v; want запись без изменений: %+v", stored, err, before)
	}
	want := before
	want.Session = "ses_7f3a"
	for round := 0; round < 2; round++ {
		polled := CallState{ID: call.ID, State: store.CallActive, Session: "ses_7f3a"}
		if err := f.calls.learn(ctx, call.ID, polled); err != nil {
			t.Fatalf("learn() с номером, круг %d, error = %v; want nil", round, err)
		}
		if stored, err := f.store.Call(ctx, call.ID); err != nil || stored != want {
			t.Errorf("Call() после learn() с номером, круг %d = %+v, %v; want та же запись с номером: %+v",
				round, stored, err, want)
		}
	}
	if saved, err := f.store.Session(ctx, f.reserved.Task.ID, RoleDeveloper); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session(developer) = %+v, %v; want %v: сессия задачи меняется только итоговым отчётом",
			saved, err, store.ErrNotFound)
	}
	f.slotHeld()
}

// lostNotes is what the run notes about a call the executor lost after its poll, without the
// verdict of the inspection of the container.
func lostNotes(callID int64) string {
	return fmt.Sprintf("исполнитель не знает вызова до его конца; остановка в исполнителе не подтверждена: "+
		"исполнителю неизвестен вызов: /v1/calls/%d/stop", callID)
}

// polledAndLost makes the stand-in answer the running call with the session, as the events of
// the run named it, and lose the call at the second question about its state: the poll of the
// run gets the number, and the executor never tells how the call ended. The second question is
// answered once more, and every one after it gets 404.
func (f *containerFixture) polledAndLost(session string) {
	f.executor.session(session)
	f.executor.script(CallState{State: store.CallStopped}, true)
	asks := 0
	f.executor.onGet = func() bool {
		asks++
		if asks == 2 {
			f.executor.known = 0
		}
		return true
	}
}

func TestContainerCallOfAPolledSessionEndsAsOneWithoutASession(t *testing.T) {
	// A call whose record got the number of its session from a poll, but no report of the
	// executor — it lost the call before the end — ends by the inspection of its container
	// exactly as a call without a number: stopped with the same reason when the stop is
	// confirmed, unknown with the same reason when it is not. The number is no report: the time
	// of the report stays empty, and the session of the task is not touched.
	const container = "контейнер вызова kilo-man-call-1"
	confirmedReason := lostNotes(1) + "; " + ConfirmedStop + container + " не работает"
	unconfirmedReason := lostNotes(1) + "; остановка не подтверждена: " + container + " работает" + waiting
	for _, tc := range []struct {
		name        string
		session     string
		state       string
		want        string
		unconfirmed bool
	}{
		{name: "without a session", state: store.CallStopped, want: confirmedReason},
		{name: "with the session of a poll", session: "ses_7f3a", state: store.CallStopped, want: confirmedReason},
		{name: "without a session, stop not confirmed", state: store.CallUnknown, want: unconfirmedReason,
			unconfirmed: true},
		{name: "with the session of a poll, stop not confirmed", session: "ses_7f3a", state: store.CallUnknown,
			want: unconfirmedReason, unconfirmed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			f.containers.survives = tc.unconfirmed
			f.polledAndLost(tc.session)

			call, err := f.calls.Call(context.Background(), f.reserved.Task.ID, f.command)
			if err != nil || call.State != tc.state || call.Err != tc.want {
				t.Fatalf("Call() = %+v, %v; want %s с причиной %q", call, err, tc.state, tc.want)
			}
			if call.Session != tc.session || call.PostedAt.IsZero() || !call.ReportedAt.IsZero() || call.Output != "" {
				t.Errorf("Call() = %+v; want переданный вызов с номером %q, без отчёта исполнителя и без вывода",
					call, tc.session)
			}
			if saved, err := f.store.Session(context.Background(), f.reserved.Task.ID, RoleDeveloper); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Session(developer) = %+v, %v; want %v: без отчёта исполнителя сессия задачи не меняется",
					saved, err, store.ErrNotFound)
			}
			if tc.unconfirmed {
				f.slotHeld()
			} else {
				f.slotFree()
			}
			f.ranByNobody()
		})
	}
}

func TestContainerCallKeepsTheSessionOfTheTaskAfterACallWithAPolledSessionWasCutOff(t *testing.T) {
	// The first call of the developer reported its session, and the task keeps it. The next
	// call got the number of its session from a poll, and the executor lost the call before its
	// end: the record keeps the number without a report, and the session of the task stands. The
	// third call of the developer, without --fresh, continues the session of the call that
	// reported, not the one of the poll.
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	if first, err := f.calls.Call(ctx, task, f.command); err != nil || first.Session != "ses_executor" {
		t.Fatalf("Call() = %+v, %v; want первый вызов с сессией ses_executor", first, err)
	}
	f.polledAndLost("ses_7f3a")
	rework := f.command
	rework.Message = "Доработка"
	second, err := f.calls.Call(ctx, task, rework)
	if err != nil || second.ID != 2 || second.State != store.CallStopped || second.Session != "ses_7f3a" ||
		!second.ReportedAt.IsZero() || second.Output != "" || second.Err != lostNotes(2)+"; "+ConfirmedStop+
		"контейнер вызова kilo-man-call-2 не работает" {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов 2 с номером опроса, без отчёта исполнителя "+
			"и с причиной потерянного вызова", second, err)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_executor" {
		t.Errorf("Session(developer) после оборванного вызова = %+v, %v; want прежняя ses_executor: "+
			"сессия задачи меняется только итоговым отчётом", saved, err)
	}

	// The next call of the developer continues the session that reported.
	f.executor.session("")
	f.executor.onGet = nil
	f.executor.script(CallState{ID: 3, State: store.CallStopped, Session: "ses_executor",
		Output: "/var/log/kilo-man/call-3.log"}, false)
	third, err := f.calls.Call(ctx, task, rework)
	if err != nil || third.ID != 3 || third.State != store.CallStopped || third.Err != "" {
		t.Fatalf("Call() = %+v, %v; want третий остановленный вызов", third, err)
	}
	requests := f.executor.started()
	if len(requests) != 3 || requests[1].Command.Session != "ses_executor" || requests[2].Command.Session != "ses_executor" {
		t.Errorf("команды в запросах к исполнителю = %+v; want второй и третий вызовы продолжают ses_executor — "+
			"сессию прошлого отчитавшегося вызова, не ses_7f3a", requests)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallGoesOnWhenTheSessionOfTheRunningCallCannotBeRecorded(t *testing.T) {
	// The record cannot take the number of the running call: the call goes on exactly as if the
	// events had named no session — the number costs the snapshot alone —, the container is
	// stopped all the same, and the reason of a call that ends without the word of the executor
	// names what was not written.
	for _, tc := range []struct {
		name string
		lead func(f *containerFixture)
	}{
		{name: "the executor lost the call", lead: func(f *containerFixture) {
			f.polledAndLost("ses_7f3a")
		}},
		{name: "the executor fell silent", lead: func(f *containerFixture) {
			f.executor.session("ses_7f3a")
			f.executor.script(CallState{State: store.CallStopped}, true)
			f.calls.pace.ready = 200 * time.Millisecond
			asks := 0
			f.executor.onGet = func() bool {
				asks++
				return asks == 1 // the first question gets the number, the rest no answer
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			raw, err := sql.Open("sqlite", "file:"+f.path)
			if err != nil {
				t.Fatalf("open database: %v", err)
			}
			t.Cleanup(func() { raw.Close() })
			if _, err := raw.Exec(`CREATE TRIGGER refuse_session BEFORE UPDATE OF session_id ON calls
				BEGIN SELECT RAISE(ABORT, 'диск переполнен'); END`); err != nil {
				t.Fatalf("create trigger: %v", err)
			}
			tc.lead(f)

			call, err := f.calls.Call(context.Background(), f.reserved.Task.ID, f.command)
			want := "; " + ConfirmedStop + "контейнер вызова kilo-man-call-1 не работает"
			if err != nil || call.State != store.CallStopped || !strings.HasPrefix(call.Err, "номер сессии вызова 1: ") ||
				!strings.Contains(call.Err, "диск переполнен") || !strings.HasSuffix(call.Err, want) {
				t.Fatalf("Call() = %+v, %v; want остановленный вызов, причина которого начинается с ошибки записи "+
					"номера и заканчивается на %q", call, err, want)
			}
			if call.Session != "" || call.PostedAt.IsZero() || !call.ReportedAt.IsZero() {
				t.Errorf("Call() = %+v; want переданный вызов без номера, без отчёта исполнителя и без вывода", call)
			}
			if asked := strings.Join(f.containers.asked(), "|"); !strings.Contains(asked, "kill kilo-man-call-1") {
				t.Errorf("обращения к Docker = %q; want остановка контейнера вызова: незаписанный номер её не отменяет", asked)
			}
			f.slotFree()
			f.ranByNobody()
		})
	}
}

func TestContainerCallKeepsNoReportWhenTheExecutorLostTheCall(t *testing.T) {
	// The executor took the call and lost it before its end, as after its restart: the poll gets
	// 404 and Stop too. The run learns nothing from the executor and records only its inspection:
	// no session and no report with its time, only the time of the post. The dispatcher keeps
	// the former way for such a call: the role may have worked.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.executor.onStart = func() { f.executor.known = 0 } // the call is lost right after it was taken

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallStopped || call.Session != "" ||
		!strings.Contains(call.Err, "исполнитель не знает вызова до его конца") ||
		!strings.Contains(call.Err, "остановка подтверждена") {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с причиной потерянного вызова", call, err)
	}
	if call.PostedAt.IsZero() || !call.ReportedAt.IsZero() || !call.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v; want время передачи без времени отчёта исполнителя и сверки", call)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallEndsWhenThePostCannotBeRecorded(t *testing.T) {
	// The record cannot be written once the executor took the call: the run ends the call at once
	// with the cause instead of going on with a call nobody could tell from a failed one, and the
	// inspection of the container confirms the stop. No time of the post is kept, so the
	// dispatcher sends such a call to the human.
	f := newContainerFixture(t)
	ctx := context.Background()
	raw, err := sql.Open("sqlite", "file:"+f.path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { raw.Close() })
	if _, err := raw.Exec(`CREATE TRIGGER refuse_post BEFORE UPDATE OF posted_at ON calls
		BEGIN SELECT RAISE(ABORT, 'диск переполнен'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallStopped || call.Session != "" ||
		!strings.Contains(call.Err, "передача вызова исполнителю не записана: ") ||
		!strings.Contains(call.Err, "диск переполнен") || !strings.Contains(call.Err, "остановка подтверждена") {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с причиной незаписанной передачи", call, err)
	}
	if !call.PostedAt.IsZero() || !call.ReportedAt.IsZero() {
		t.Errorf("Call() = %+v; want без времени передачи и без отчёта исполнителя", call)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallEndsAtOnceWhenTheContainerVanishesDuringThePoll(t *testing.T) {
	// The role works when the container of the executor is killed or dies: the next question of
	// the poll fails with a transport error, the container tells that the executor is gone, and
	// the call ends at once instead of polling to the timeout of the command.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.command.Timeout = 2 * time.Second
	f.executor.script(CallState{ID: 1, State: store.CallStopped, Session: "ses_lost"}, true)
	var asked atomic.Int32
	f.executor.onGet = func() bool {
		asked.Add(1)
		f.containers.set("kilo-man-call-1", false)
		return false // the executor is gone: no answer
	}

	began := time.Now()
	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if passed := time.Since(began); passed >= f.command.Timeout {
		t.Fatalf("Call() шёл %s до конца опроса; want сразу после исчезновения контейнера", passed)
	}
	if err != nil || call.State != store.CallStopped || !strings.Contains(call.Err, "исполнитель исчез до конца вызова") ||
		!strings.Contains(call.Err, "остановка подтверждена") {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с причиной исчезновения исполнителя", call, err)
	}
	if got := asked.Load(); got != 1 {
		t.Errorf("опрос сделан %d раз; want 1: контейнер исчез при первом же вопросе", got)
	}
	// The call reached its executor, which never told how it ended: no report and no session.
	if call.PostedAt.IsZero() || !call.ReportedAt.IsZero() || call.Session != "" {
		t.Errorf("Call() = %+v; want время передачи без времени отчёта исполнителя и без сессии", call)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallEndsAfterBoundedSilenceOfTheExecutor(t *testing.T) {
	// The container runs but the executor stopped answering: the poll goes on no longer than
	// the readiness wait, then the call is stopped and confirmed by the inspection.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.command.Timeout = 2 * time.Second
	f.calls.pace.ready = 200 * time.Millisecond
	f.executor.script(CallState{ID: 1, State: store.CallStopped, Session: "ses_lost"}, true)
	f.executor.onGet = func() bool { return false }

	began := time.Now()
	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if passed := time.Since(began); passed >= f.command.Timeout {
		t.Fatalf("Call() шёл %s; want не дольше готовности при молчащем исполнителе", passed)
	}
	if err != nil || call.State != store.CallStopped ||
		!strings.Contains(call.Err, "исполнитель не отвечает "+f.calls.pace.ready.String()) {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с причиной молчания исполнителя", call, err)
	}
	// The call reached its executor, which never told how it ended: no report and no session.
	if call.PostedAt.IsZero() || !call.ReportedAt.IsZero() || call.Session != "" {
		t.Errorf("Call() = %+v; want время передачи без времени отчёта исполнителя и без сессии", call)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestContainerCallReturnsTheRecordWhenARecheckFreedTheSlotEarlier(t *testing.T) {
	// The service or confirm confirmed the stop of the call a moment before the one-shot run
	// came to release the slot: the release finds nothing, and that is the same outcome.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.executor.onStart = func() { // what a recheck does once the inspection confirmed the stop
		parallel := context.Background()
		call, err := f.store.Call(parallel, 1)
		if err != nil {
			t.Errorf("Call() параллельной сверкой error = %v", err)
			return
		}
		call.State = store.CallStopped
		if err := f.store.FinishCall(parallel, call); err != nil {
			t.Errorf("FinishCall() параллельной сверкой error = %v", err)
			return
		}
		if err := f.store.ReleaseSlot(parallel, f.reserved.Attempt.ID); err != nil {
			t.Errorf("ReleaseSlot() параллельной сверкой error = %v", err)
		}
	}

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallStopped || call.Err != "" || call.ID == 0 {
		t.Fatalf("Call() = %+v, %v; want сохранённый остановленный вызов без ошибки", call, err)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestRecheckStopsUnknownCallTheExecutorDoesNotKnowAtOnce(t *testing.T) {
	// An unknown call is not inside a start: nobody is going to post it, whatever its age.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.containers.set("kilo-man-call-1", true)
	call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	call.State, call.Err = store.CallUnknown, "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает"+waiting
	if err := f.store.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	clockOf(f.calls, call, time.Second)

	after, err := f.calls.Recheck(ctx, call)
	if err != nil || after.State != store.CallStopped || !strings.Contains(after.Err, "остановка подтверждена") {
		t.Errorf("Recheck() неизвестного вызова = %+v, %v; want остановленный вызов без ожидания срока запуска", after, err)
	}
	if f.containers.running("kilo-man-call-1") {
		t.Errorf("контейнер неизвестного вызова работает после сверки")
	}
	f.slotFree()
}

func TestRecheckKeepsUnknownWhenInspectionCannotBeMade(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	f.containers.blind = true // Docker answers an inspection with a failure

	call, err := f.calls.Call(ctx, f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallUnknown || !strings.Contains(call.Err, "осмотр контейнера вызова не удался") {
		t.Fatalf("Call() = %+v, %v; want неизвестное состояние с причиной осмотра", call, err)
	}
	f.slotHeld()
	if after, err := f.calls.Recheck(ctx, call); !errors.Is(err, store.ErrCallActive) || after.State != store.CallUnknown ||
		!strings.Contains(after.Err, "осмотр контейнера вызова не удался") {
		t.Errorf("Recheck() = %+v, %v; want неизвестное состояние: осмотр не удался", after, err)
	}
	f.slotHeld()
	f.containers.blind = false
	if after, err := f.calls.Recheck(ctx, call); err != nil || after.State != store.CallStopped {
		t.Errorf("Recheck() после восстановления Docker = %+v, %v; want остановленный вызов", after, err)
	}
	f.slotFree()
}

func TestRecheckConfirmsNothingWithoutContainer(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	timed, pid := f.vanished(t, "vanish")

	// Local mode: neither the search nor a reopened database confirms the stop, even after the
	// human stopped the descendant.
	for _, calls := range []*Calls{f.calls, f.reopen()} {
		after, err := calls.Recheck(ctx, timed)
		if !errors.Is(err, ErrNoContainer) || after.State != store.CallUnknown {
			t.Errorf("Recheck() в локальном режиме = %+v, %v; want неизвестное состояние с %v", after, err, ErrNoContainer)
		}
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
	for _, calls := range []*Calls{f.calls, f.reopen()} {
		after, err := calls.Recheck(ctx, timed)
		if !errors.Is(err, ErrNoContainer) || after.State != store.CallUnknown {
			t.Errorf("Recheck() после остановки потомка = %+v, %v; want неизвестное состояние с %v", after, err, ErrNoContainer)
		}
		if stored, err := f.store.Call(ctx, timed.ID); err != nil || stored.State != store.CallUnknown || stored.Err != timed.Err {
			t.Errorf("Call() = %+v, %v; want неизвестный вызов с прежней причиной", stored, err)
		}
	}
	if slot, err := f.store.Slot(ctx, f.reserved.Attempt.ID); err != nil || slot.Number != f.reserved.Slot.Number {
		t.Errorf("слот = %+v, %v; want удержанный %d", slot, err, f.reserved.Slot.Number)
	}
}

func TestContainerCallRepeatsWithoutSessionWhenSavedSessionIsUnavailable(t *testing.T) {
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	if first, err := f.calls.Call(ctx, task, f.command); err != nil || first.Session != "ses_executor" {
		t.Fatalf("Call() = %+v, %v; want первый вызов с сессией ses_executor", first, err)
	}
	const lost = "сессия ses_executor недоступна: kilo run завершился с кодом возврата 1 без подробностей"
	posts := 0
	f.executor.onStart = func() { // runs under the lock of the stand-in
		posts++
		if posts == 1 {
			f.executor.final = CallState{ID: 2, State: store.CallStopped, SessionUnavailable: true, Error: lost}
			return
		}
		f.executor.final = CallState{ID: 3, State: store.CallStopped, Session: "ses_fresh",
			Output: "/var/log/kilo-man/call-3.log"}
	}

	// The rework continues the saved session; the executor cannot: the same role runs again in a
	// new call without the session, with the former worktree and the same message.
	rework := f.command
	rework.Message = "Доработка по замечанию"
	second, err := f.calls.Call(ctx, task, rework)
	if err != nil || second.ID != 3 || second.State != store.CallStopped || second.Err != "" ||
		second.Session != "ses_fresh" {
		t.Fatalf("Call() при недоступной сессии = %+v, %v; want новый вызов 3 с новой сессией", second, err)
	}
	if first, err := f.store.Call(ctx, 2); err != nil || first.State != store.CallStopped || first.Err != lost {
		t.Errorf("вызов в недоступной сессии = %+v, %v; want остановленный вызов с причиной %q", first, err, lost)
	}
	requests := f.executor.started()
	if len(requests) != 3 || requests[1].Command.Session != "ses_executor" ||
		requests[1].Command.Message != rework.Message || requests[2].ID != 3 ||
		requests[2].Command.Session != "" || requests[2].Command.Message != rework.Message ||
		requests[2].Command.Role != RoleDeveloper || requests[2].Mark == requests[1].Mark {
		t.Errorf("запросы к исполнителю = %+v; want продолжение сессии, затем новый вызов без сессии", requests)
	}
	// Every call gets its own container, and the one before is gone before the next starts.
	events := f.containers.asked()
	position := func(event string) int {
		for i, candidate := range events {
			if candidate == event {
				return i
			}
		}
		return -1
	}
	if position("remove kilo-man-call-2") < 0 || position("create kilo-man-call-3") < 0 ||
		position("remove kilo-man-call-2") > position("create kilo-man-call-3") {
		t.Errorf("обращения к Docker = %q; want контейнер вызова 2 убран до контейнера вызова 3", events)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_fresh" {
		t.Errorf("Session(developer) = %+v, %v; want ses_fresh", saved, err)
	}
	f.slotFree()
	f.ranByNobody()
}

// intercepting wraps the containers of the stand: before the first inspection it lets the test
// do what another writer would do at that moment.
type intercepting struct {
	Containers
	once   sync.Once
	before func()
}

func (i *intercepting) Inspect(ctx context.Context, name string) (ContainerState, error) {
	i.once.Do(i.before)
	return i.Containers.Inspect(ctx, name)
}

func TestRecheckReportsTheConfirmedStopWhenItsOwnInspectionFails(t *testing.T) {
	// Another writer confirmed the stop between the reading of the record and the inspection of
	// this check, and the inspection itself fails: the record decides, and the check reports the
	// confirmation instead of an unconfirmed call.
	f := newContainerFixture(t)
	ctx := context.Background()
	f.containers.set("kilo-man-call-1", true)
	call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
	if err != nil {
		t.Fatalf("startCall() error = %v", err)
	}
	call.State, call.Err = store.CallUnknown, "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает"+waiting
	if err := f.store.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	const confirmed = "остались процессы вызова pid 7 (потомок вне группы процессов); остановка подтверждена: контейнер вызова kilo-man-call-1 не работает"
	f.calls.containers = &intercepting{Containers: f.containers, before: func() {
		// The one-shot run confirmed the stop a moment earlier and recorded it; and now Docker
		// does not answer this check.
		f.containers.set("kilo-man-call-1", false)
		other := call
		other.State, other.Err = store.CallStopped, confirmed
		if _, err := f.store.SettleCall(ctx, other, false); err != nil {
			t.Errorf("SettleCall() другого писателя error = %v", err)
		}
		f.containers.blind = true
	}}

	after, err := f.calls.Recheck(ctx, call)
	if err != nil || after.State != store.CallStopped || after.Err != confirmed {
		t.Errorf("Recheck() = %+v, %v; want подтверждённая запись другого писателя без ошибки", after, err)
	}
	f.slotFree()
}

func TestRecheckDecidesNothingWhenTheCoordinatorIsStopped(t *testing.T) {
	// The coordinator is stopped in the middle of the recheck: nothing is decided, the
	// container stays as it was and no verdict of a cut request is written into the call.
	for _, tc := range []struct {
		name, state string
	}{
		{name: "active call", state: store.CallActive},
		{name: "unknown call", state: store.CallUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			ctx := context.Background()
			f.containers.set("kilo-man-call-1", true)
			call, err := f.calls.startCall(ctx, f.reserved.Attempt.ID, RoleDeveloper, "mark-1")
			if err != nil {
				t.Fatalf("startCall() error = %v", err)
			}
			const reason = "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает"
			if tc.state == store.CallUnknown {
				call.State, call.Err = store.CallUnknown, reason+waiting
				if err := f.store.FinishCall(ctx, call); err != nil {
					t.Fatalf("FinishCall() error = %v", err)
				}
			}
			stopped, cancel := context.WithCancel(ctx)
			defer cancel()
			if tc.state == store.CallActive {
				// The role works; the coordinator is stopped before the executor answers.
				f.executor.know(1, CallState{}, false)
				f.executor.onGet = func() bool {
					cancel()
					return false
				}
			} else {
				// The coordinator is stopped while the kill is on its way to Docker.
				f.containers.onKill = cancel
			}

			after, err := f.calls.Recheck(stopped, call)
			if !errors.Is(err, context.Canceled) || after.State != tc.state || after.Err != call.Err {
				t.Errorf("Recheck() прерванной сверкой = %+v, %v; want %+v без решения и %v",
					after, err, call, context.Canceled)
			}
			if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.State != tc.state || stored.Err != call.Err {
				t.Errorf("Call() = %+v, %v; want %+v: прерванная сверка ничего не записывает", stored, err, call)
			}
			if !f.containers.running("kilo-man-call-1") {
				t.Errorf("контейнер остановлен прерванной сверкой")
			}
			f.slotHeld()
		})
	}
}
