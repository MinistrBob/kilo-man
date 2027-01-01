package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// pinnedKilo writes a stand-in of the Kilo CLI whose scenario directory is fixed in its script,
// whatever KILO_TEST_CLI says: two executors of one test each get a scenario of their own.
func pinnedKilo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nKILO_TEST_CLI=\"" + dir + "\" exec \"" + os.Args[0] + "\" -test.run=^TestKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// awaitFile waits until the file exists.
func awaitFile(t *testing.T, path string) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%s не появился за 10 с", path)
		}
	}
}

// awaitNumber waits until the file holds a number and returns it.
func awaitNumber(t *testing.T, path string) int {
	t.Helper()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if number, err := strconv.Atoi(strings.TrimSpace(string(content(path)))); err == nil {
			return number
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%s не получил число за 10 с", path)
		}
	}
}

// content returns what the file holds, empty while there is nothing to read.
func content(path string) []byte {
	read, _ := os.ReadFile(path)
	return read
}

// standPace is the pace of the waits of the coordinator on the stand: short, as its executors
// answer at once.
var standPace = pace{ready: 300 * time.Millisecond, grace: 20 * time.Millisecond, stop: 300 * time.Millisecond,
	poll: 20 * time.Millisecond, request: 5 * time.Second}

// standFixture is the container stand around one clone of the target project: the store, the
// stand-in of Docker and the container calls of the coordinator, with the real executors the
// test serves in place of the containers of the calls. Every executor gets a stand-in of the CLI
// of its own. address names the executor of a call by the number of the call.
type standFixture struct {
	t          *testing.T
	repo       string
	logs       string
	st         *store.Store
	slots      int
	containers *fakeContainers
	calls      *Calls // the coordinator of the stand; restart replaces it
	servers    []*httptest.Server
	dirs       []string // the scenario directory of every executor, in the order they were served
	address    func(callID int64) string
}

// newStand prepares the stand with the clone of the target project and slots for the tasks.
func newStand(t *testing.T, slots int) *standFixture {
	t.Helper()
	_, repo := project(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "kilo-man.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	f := &standFixture{t: t, repo: repo, logs: t.TempDir(), st: st, slots: slots, containers: newFakeContainers()}
	f.calls = f.wire()
	return f
}

// wire returns the container calls of a coordinator over the stand.
func (f *standFixture) wire() *Calls {
	f.t.Helper()
	calls, err := NewContainerCalls(f.st, f.containers, ExecutorSpec{Image: "kilo-man-executor:test",
		User: "1000:1000", Network: "kilo-man_internal", Binds: []string{"/srv/work:/work"}},
		Workspace{Repo: f.repo, Base: "origin/develop"}, f.slots)
	if err != nil {
		f.t.Fatalf("NewContainerCalls() error = %v", err)
	}
	calls.pace = standPace
	calls.address = func(callID int64) string { return f.address(callID) }
	return calls
}

// restart ends the coordinator and brings up a new one over the same stand.
func (f *standFixture) restart() *Calls {
	f.t.Helper()
	f.calls = f.wire()
	return f.calls
}

// serve makes a real executor over the clone with a stand-in of the CLI of its own and serves it
// at a new address, as the container of a call does. It returns the directory of the scenario
// and the address of the executor.
func (f *standFixture) serve() (dir, address string) {
	f.t.Helper()
	dir = pinnedKilo(f.t)
	executor, err := NewExecutor(NewKilo(filepath.Join(dir, "kilo")), f.logs)
	if err != nil {
		f.t.Fatalf("NewExecutor() error = %v", err)
	}
	executor.lock = shortLock
	server := httptest.NewServer(executor)
	f.t.Cleanup(server.Close)
	f.servers = append(f.servers, server)
	f.dirs = append(f.dirs, dir)
	return dir, server.URL
}

// reserve reserves the issue of the number as the poll does and assigns its worktree and branch.
func (f *standFixture) reserve(number int) (task int64, path, branch string) {
	f.t.Helper()
	reserved, err := f.st.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: fmt.Sprintf("I_%d", number),
		Number: number, Title: fmt.Sprintf("Задача %d", number), Body: "Тело",
		URL: fmt.Sprintf("https://github.com/example/tp/issues/%d", number)}, f.slots)
	if err != nil {
		f.t.Fatalf("Reserve(%d) error = %v", number, err)
	}
	path, branch = filepath.Join(f.t.TempDir(), fmt.Sprintf("issue-%d", number)), fmt.Sprintf("feature/%d-issue", number)
	if _, err := f.calls.Assign(context.Background(), reserved.Task.ID, path, branch); err != nil {
		f.t.Fatalf("Assign(%d) error = %v", number, err)
	}
	return reserved.Task.ID, path, branch
}

// command is the call of the developer for the task of the number.
func command(path, branch string) Command {
	return Command{Role: RoleDeveloper, Model: "provider/model", Timeout: time.Minute,
		Worktree: path, Branch: branch, Message: "Выполни issue"}
}

// runs returns the number of `kilo run` invocations of the scenario directory.
func runs(dir string) int {
	content, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		return 0
	}
	return strings.Count(string(content), "run\x1f")
}

// worktrees returns the number of the working directories of the clone.
func worktrees(t *testing.T, repo string) int {
	t.Helper()
	return strings.Count(gitFixture(t, repo, "worktree", "list", "--porcelain"), "worktree ")
}

// TestTheStandStartsTwoTasksAtOnceInOneClone covers the container stand with two tasks started
// at once, each in its own container: the two executors prepare their worktrees in one clone at
// the same time, the lock of the clone lets them one by one, and both roles work in their own
// worktree on their own branch. No call fails on the lock the other run left, and every task
// has one call.
func TestTheStandStartsTwoTasksAtOnceInOneClone(t *testing.T) {
	ctx := context.Background()
	f := newStand(t, 2)
	first, firstPath, firstBranch := f.reserve(9)
	second, secondPath, secondBranch := f.reserve(10)
	_, a := f.serve()
	_, b := f.serve()
	f.address = func(callID int64) string {
		if callID == 1 {
			return a
		}
		return b
	}
	type ended struct {
		call store.Call
		err  error
	}
	results := make(chan ended, 2)
	for _, task := range []struct {
		id     int64
		path   string
		branch string
	}{{first, firstPath, firstBranch}, {second, secondPath, secondBranch}} {
		go func() {
			call, err := f.calls.Call(ctx, task.id, command(task.path, task.branch))
			results <- ended{call, err}
		}()
	}
	sessions := map[string]bool{}
	for i := 0; i < 2; i++ {
		result := <-results
		if result.err != nil || result.call.State != store.CallStopped || result.call.Err != "" ||
			!strings.HasPrefix(result.call.Session, "ses_") {
			t.Errorf("Call() = %+v, %v; want остановленный вызов с сессией и без причины", result.call, result.err)
		}
		sessions[result.call.Session] = true
	}
	if len(sessions) != 2 {
		t.Errorf("сессии двух вызовов = %v; want две разные", sessions)
	}
	for _, task := range []struct {
		path   string
		branch string
	}{{firstPath, firstBranch}, {secondPath, secondBranch}} {
		if err := Verify(ctx, task.path, task.branch); err != nil {
			t.Errorf("Verify(%s) error = %v", task.branch, err)
		}
	}
	if got := worktrees(t, f.repo); got != 3 {
		t.Errorf("рабочих каталогов клона %d; want 3: клон и по одному на задачу", got)
	}
	if calls, err := f.st.AllCalls(ctx); err != nil || len(calls) != 2 {
		t.Errorf("вызовов в хранилище %d, %v; want по одному на задачу", len(calls), err)
	}
	for _, dir := range f.dirs {
		if got := runs(dir); got != 1 {
			t.Errorf("запусков роли в %s = %d; want 1", dir, got)
		}
	}
	if asked := strings.Join(f.containers.asked(), "|"); strings.Count(asked, "remove kilo-man-call-") != 2 {
		t.Errorf("Docker = %q; want оба контейнера удалены после подтверждённой остановки", asked)
	}
}

// TestTheStandKeepsTheTaskThroughALockOfGit covers a temporary lock of Git in the clone on the
// container stand: git makes the branch of the task and fails on the lock before the worktree;
// the executor reads the result before the repeat, adds the worktree on the branch and runs the
// role. The call ends with a session — the attempt goes on, no human is asked —, the lock of the
// other process stays, and the task has one call, one worktree and one branch.
func TestTheStandKeepsTheTaskThroughALockOfGit(t *testing.T) {
	ctx := context.Background()
	f := newStand(t, 1)
	task, path, branch := f.reserve(9)
	dir, address := f.serve()
	f.address = func(int64) string { return address }
	lock := gitLockOf(t, f.repo, "config.lock")

	call, err := f.calls.Call(ctx, task, command(path, branch))
	if err != nil || call.State != store.CallStopped || call.Err != "" || !strings.HasPrefix(call.Session, "ses_") {
		t.Fatalf("Call() = %+v, %v; want остановленный вызов с сессией: попытка сохранена", call, err)
	}
	if !present(lock) {
		t.Errorf("блокировка %s другого процесса удалена; want сохранена", lock)
	}
	if err := Verify(ctx, path, branch); err != nil {
		t.Errorf("Verify() error = %v", err)
	}
	if got := worktrees(t, f.repo); got != 2 {
		t.Errorf("рабочих каталогов клона %d; want 2: клон и один на задачу", got)
	}
	if branches := gitFixture(t, f.repo, "branch", "--list", "--format=%(refname:short)"); branches != "develop\n"+branch {
		t.Errorf("ветки клона = %q; want develop и одна ветка задачи", branches)
	}
	if calls, err := f.st.AllCalls(ctx); err != nil || len(calls) != 1 {
		t.Errorf("вызовов в хранилище %d, %v; want один", len(calls), err)
	}
	if got := runs(dir); got != 1 {
		t.Errorf("запусков роли = %d; want 1", got)
	}
}

// TestTheStandRestartsBetweenThePreparationAndTheRole covers the restart of the stand between
// the preparation of the worktree and the start of the role: the coordinator and the container
// of the call are gone, while the clone, the worktree of the task with its branch and the record
// of the call stay. The coordinator that came up confirms the stop of the call by its container
// and issues the next call: its executor finds the worktree on the branch, keeps the local
// changes made meanwhile and runs the role there. The task has one branch, one worktree and one
// call on the current step; the role ran once.
func TestTheStandRestartsBetweenThePreparationAndTheRole(t *testing.T) {
	ctx := context.Background()
	f := newStand(t, 1)
	task, path, branch := f.reserve(9)
	before, address := f.serve()
	scenario(t, before, "hold", "yes")
	f.address = func(int64) string { return address }

	// The coordinator of the stand starts the call: the executor prepares the worktree and holds
	// the check of the CLI before the role.
	former, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		_, _ = f.calls.Call(former, task, command(path, branch))
		close(ended)
	}()
	awaitFile(t, filepath.Join(before, "prepared"))
	if err := Verify(ctx, path, branch); err != nil {
		t.Fatalf("Verify() подготовленного worktree error = %v", err)
	}
	if got := runs(before); got != 0 {
		t.Fatalf("запусков роли до рестарта = %d; want 0: роль не началась", got)
	}

	// The stand restarts: the coordinator ends, and the container of the call goes with its
	// executor and the process of its check — killed with the container, not ended by the CLI —;
	// the clone and the record of the call stay.
	cancel()
	<-ended
	if err := syscall.Kill(awaitNumber(t, filepath.Join(before, "prepared")), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	awaitNobodyIn(t, path)
	f.containers.forget(ContainerName(1))
	f.servers[0].Close()
	active, err := f.st.Call(ctx, 1)
	if err != nil || active.State != store.CallActive {
		t.Fatalf("Call(1) после рестарта = %+v, %v; want активный вызов: остановка не подтверждена", active, err)
	}

	// The coordinator that came up: the check of its service confirms the stop of the call by the
	// container that is gone, and frees the slot.
	_, next := f.serve()
	f.address = func(callID int64) string {
		if callID == 1 {
			return address
		}
		return next
	}
	up := f.restart()
	up.now = func() time.Time { return time.Now().Add(time.Hour) } // no window of a start anymore
	settled, err := up.Recheck(ctx, active)
	if err != nil || settled.State != store.CallStopped || settled.Session != "" {
		t.Fatalf("Recheck() = %+v, %v; want остановленный вызов без сессии", settled, err)
	}
	if _, err := f.st.Slot(ctx, active.AttemptID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот попытки = %v; want освобождён сверкой", err)
	}

	// Local changes made in the worktree meanwhile stay.
	draft := filepath.Join(path, "draft.txt")
	if err := os.WriteFile(draft, []byte("правка до запуска роли\n"), 0644); err != nil {
		t.Fatal(err)
	}
	call, err := up.Call(ctx, task, command(path, branch))
	if err != nil || call.ID != 2 || call.State != store.CallStopped || call.Err != "" ||
		!strings.HasPrefix(call.Session, "ses_") {
		t.Fatalf("Call() после рестарта = %+v, %v; want второй вызов, остановленный с сессией", call, err)
	}
	if content, err := os.ReadFile(draft); err != nil || string(content) != "правка до запуска роли\n" {
		t.Errorf("локальная правка после вызова = %q, %v; want прежняя", content, err)
	}
	if got := worktrees(t, f.repo); got != 2 {
		t.Errorf("рабочих каталогов клона %d; want 2: клон и один worktree задачи", got)
	}
	if branches := gitFixture(t, f.repo, "branch", "--list", "--format=%(refname:short)"); branches != "develop\n"+branch {
		t.Errorf("ветки клона = %q; want develop и одна ветка задачи", branches)
	}
	if calls, err := f.st.AllCalls(ctx); err != nil || len(calls) != 2 {
		t.Errorf("вызовов в хранилище %d, %v; want два: до и после рестарта", len(calls), err)
	}
	if got := runs(before); got != 0 {
		t.Errorf("запусков роли в первом контейнере = %d; want 0", got)
	}
	if got := runs(f.dirs[1]); got != 1 {
		t.Errorf("запусков роли во втором контейнере = %d; want 1", got)
	}
}

// awaitNobodyIn waits until no process of the machine works in the directory.
func awaitNobodyIn(t *testing.T, dir string) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			t.Fatal(err)
		}
		inside := 0
		for _, entry := range entries {
			if cwd, err := os.Readlink(filepath.Join("/proc", entry.Name(), "cwd")); err == nil && cwd == dir {
				inside++
			}
		}
		if inside == 0 {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("в %s работают %d процессов; want ни одного", dir, inside)
		}
	}
}
