package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

const branch = "feature/9-single-slot"

type fixture struct {
	t         *testing.T
	path      string
	store     *store.Store
	calls     *Calls
	kilo      *Kilo
	workspace Workspace
	logs      string
	dir       string // scenario directory of the Kilo CLI stand-in
	worktree  string
	reserved  store.Reservation
	command   Command
}

// newFixture prepares a store with the reserved task, the worktree of the task and the CLI stand-in.
func newFixture(t *testing.T, slotLimit int) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	_, repo := project(t)
	dir := fakeKilo(t)
	kilo := NewKilo(filepath.Join(dir, "kilo"))
	workspace := Workspace{Repo: repo, Base: "origin/develop"}
	logs := filepath.Join(t.TempDir(), "logs")
	calls, err := NewCalls(st, kilo, workspace, slotLimit, logs)
	if err != nil {
		t.Fatalf("NewCalls() error = %v", err)
	}
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: "I_9", Number: 9,
		Title: "Один слот", Body: "Тело", URL: "https://github.com/example/tp/issues/9"}, slotLimit)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	worktree := filepath.Join(t.TempDir(), "issue-9")
	if _, err := calls.Assign(context.Background(), reserved.Task.ID, worktree, branch); err != nil {
		t.Fatalf("Assign() error = %v", err)
	}
	return &fixture{t: t, path: path, store: st, calls: calls, kilo: kilo, workspace: workspace, logs: logs,
		dir: dir, worktree: worktree, reserved: reserved,
		command: Command{Role: RoleDeveloper, Model: "provider/model", Reasoning: "high", Timeout: time.Minute,
			Worktree: worktree, Branch: branch, Message: "Выполни issue #9"}}
}

// reopen returns the calls of a restarted coordinator: a new connection to the same database.
func (f *fixture) reopen() *Calls {
	f.t.Helper()
	st, err := store.Open(f.path)
	if err != nil {
		f.t.Fatalf("store.Open() после перезапуска error = %v", err)
	}
	f.t.Cleanup(func() { st.Close() })
	calls, err := NewCalls(st, f.kilo, f.workspace, 1, f.logs)
	if err != nil {
		f.t.Fatalf("NewCalls() после перезапуска error = %v", err)
	}
	return calls
}

// runs returns the `kilo run` invocations of the stand-in.
func (f *fixture) runs() []string {
	f.t.Helper()
	var runs []string
	for _, call := range invocations(f.t, f.dir) {
		if strings.HasPrefix(call, "run ") {
			runs = append(runs, call)
		}
	}
	return runs
}

func TestRolesRunThroughOneSlot(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID

	first, err := f.calls.Call(ctx, task, f.command)
	if err != nil {
		t.Fatalf("Call(developer) error = %v", err)
	}
	if first.State != store.CallStopped || first.Err != "" || first.AttemptID != attempt ||
		first.Role != RoleDeveloper || !strings.HasPrefix(first.Session, "ses_") {
		t.Errorf("Call(developer) = %+v; want остановленный вызов с новой сессией", first)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != first.Session {
		t.Errorf("Session(developer) = %+v, %v; want %s", saved, err, first.Session)
	}
	if _, err := f.store.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот не освобождён после подтверждённой остановки: %v", err)
	}
	if content, err := os.ReadFile(first.Output); err != nil || !strings.Contains(string(content), `"sessionID":"ses_`) {
		t.Errorf("полный вывод %s = %q, %v", first.Output, content, err)
	}

	rework := f.command
	rework.Message = "Доработка по замечанию"
	second, err := f.calls.Call(ctx, task, rework)
	if err != nil || second.Session != first.Session || second.State != store.CallStopped {
		t.Errorf("повторный Call(developer) = %+v, %v; want та же сессия %s", second, err, first.Session)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != first.Session {
		t.Errorf("Session(developer) после доработки = %+v, %v; want прежняя %s", saved, err, first.Session)
	}

	reviewer := rework
	reviewer.Role, reviewer.Reasoning = RoleReviewer, ""
	third, err := f.calls.Call(ctx, task, reviewer)
	if err != nil || third.Session == "" || third.Session == first.Session || third.State != store.CallStopped {
		t.Errorf("Call(reviewer) = %+v, %v; want остановленный вызов со свежей сессией", third, err)
	}
	if saved, err := f.store.Session(ctx, task, RoleReviewer); err != nil || saved.ID != third.Session {
		t.Errorf("Session(reviewer) = %+v, %v; want %s", saved, err, third.Session)
	}

	want := []string{
		"run --format json --agent developer --model provider/model --variant high --dir " + f.worktree + " Выполни issue #9",
		"run --format json --agent developer --model provider/model --variant high --session " + first.Session +
			" --dir " + f.worktree + " Доработка по замечанию",
		"run --format json --agent reviewer --model provider/model --dir " + f.worktree + " Доработка по замечанию",
	}
	if got := f.runs(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("запуски CLI =\n%s\n; want\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, call := range []store.Call{first, second, third} {
		if stored, err := f.store.Call(ctx, call.ID); err != nil || stored.AttemptID != attempt || stored.State != store.CallStopped {
			t.Errorf("Call(%d) = %+v, %v; want вызов попытки %d", call.ID, stored, err, attempt)
		}
	}
	if _, err := f.store.UnconfirmedCall(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UnconfirmedCall() после трёх вызовов error = %v; want %v", err, store.ErrNotFound)
	}
	if _, err := f.store.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот занят после последнего вызова: %v", err)
	}
}

func TestCallPutsTheSessionIntoTheRecordAtTheFirstEvent(t *testing.T) {
	// The local mode follows the rule of the container mode: the number of the session goes into
	// the record of the call as soon as the events of the run name it, while the role works, and
	// another process of the coordinator reads the record with the number. The number is no
	// report: the record stays unconfirmed and without an error until the end, and the session
	// of the task is saved with the end alone.
	f := newFixture(t, 1)
	scenario(t, f.dir, "mode", "gate")
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(f.dir, "release"), []byte("yes"), 0644) })
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
	other := f.reopen() // another process of the coordinator over the same database
	done := make(chan callOf, 1)
	go func() {
		call, err := f.calls.Call(ctx, task, f.command)
		done <- callOf{call: call, err: err}
	}()
	var running store.Call
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		active, err := other.store.UnconfirmedCall(ctx, attempt)
		if err == nil && active.Session != "" {
			running = active
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("запись вызова за 10 с не получила номер сессии: %+v, %v", active, err)
		}
	}
	// The path of the log and the end come with the end of the call (FinishCall); the number
	// does not wait for them.
	if running.State != store.CallActive || !strings.HasPrefix(running.Session, "ses_") || running.Err != "" ||
		!running.FinishedAt.IsZero() {
		t.Errorf("Call() во время роли = %+v; want активный вызов с номером сессии, без причины и конца", running)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Session(developer) во время роли = %+v, %v; want %v: сессия задачи меняется только итоговым отчётом",
			saved, err, store.ErrNotFound)
	}
	if slot, err := f.store.Slot(ctx, attempt); err != nil || slot.Number != f.reserved.Slot.Number {
		t.Errorf("слот = %+v, %v; want удержанный %d, пока роль работает", slot, err, f.reserved.Slot.Number)
	}

	// The role ended without an error: its record is finished with the same number.
	scenario(t, f.dir, "release", "yes")
	var got callOf
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("Call() не вернулся после конца роли")
	}
	call := got.call
	if got.err != nil || call.State != store.CallStopped || call.Err != "" || call.Session != running.Session ||
		call.Output != filepath.Join(f.logs, fmt.Sprintf("call-%d.log", call.ID)) {
		t.Errorf("Call() = %+v, %v; want остановленный вызов без ошибки с тем же номером %q и путём лога",
			call, got.err, running.Session)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != running.Session {
		t.Errorf("Session(developer) = %+v, %v; want %s из итога вызова", saved, err, running.Session)
	}
	if _, err := f.store.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот не освобождён после подтверждённой остановки: %v", err)
	}
}

func TestUnavailableSessionStartsNewCallInFormerWorktree(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task := f.reserved.Task.ID

	first, err := f.calls.Call(ctx, task, f.command)
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	scenario(t, f.dir, "lost", "yes")
	rework := f.command
	rework.Message = "Доработка: прежний worktree и контекст"
	second, err := f.calls.Call(ctx, task, rework)
	if err != nil {
		t.Fatalf("Call() при недоступной сессии error = %v", err)
	}
	if second.Session == "" || second.Session == first.Session || second.State != store.CallStopped || second.Err != "" {
		t.Errorf("Call() = %+v; want новый вызов с новой сессией в состоянии %s", second, store.CallStopped)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != second.Session {
		t.Errorf("Session(developer) = %+v, %v; want новая %s", saved, err, second.Session)
	}
	lost, err := f.store.Call(ctx, second.ID-1)
	if err != nil || lost.State != store.CallStopped || lost.Err != "сессия "+first.Session+
		" недоступна: kilo run завершился с кодом возврата 1 без подробностей" {
		t.Errorf("вызов в недоступной сессии = %+v, %v; want остановленный вызов с причиной", lost, err)
	}
	want := []string{
		"run --format json --agent developer --model provider/model --variant high --session " + first.Session +
			" --dir " + f.worktree + " Доработка: прежний worktree и контекст",
		"run --format json --agent developer --model provider/model --variant high --dir " + f.worktree +
			" Доработка: прежний worktree и контекст",
	}
	if got := f.runs()[1:]; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("запуски CLI после потери сессии =\n%s\n; want\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if _, err := f.store.Slot(ctx, f.reserved.Attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот занят после нового вызова: %v", err)
	}
}

func TestCallStopsBeforeEditsWhenWorkspaceDiffers(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID

	scenario(t, f.dir, "agents", "code (primary)\n  {}")
	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, ErrIncompatible) {
		t.Errorf("Call() с профилем без роли error = %v; want %v", err, ErrIncompatible)
	}
	scenario(t, f.dir, "agents", "")
	if got := f.runs(); len(got) != 0 {
		t.Errorf("при несовместимом профиле запущены вызовы CLI: %q", got)
	}

	// Назначение расходится с сохранённым: вызов останавливается до обращения к CLI.
	other := f.command
	other.Branch = "feature/9-other"
	if _, err := f.calls.Call(ctx, task, other); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Call() с другой назначенной веткой error = %v; want %v", err, ErrWorkspaceMismatch)
	}
	other = f.command
	other.Worktree = filepath.Join(filepath.Dir(f.worktree), "issue-9-other")
	if _, err := f.calls.Call(ctx, task, other); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Call() с другим назначенным каталогом error = %v; want %v", err, ErrWorkspaceMismatch)
	}

	// В worktree задачи переключили ветку до возврата в сессию.
	gitFixture(t, f.worktree, "checkout", "--quiet", "-b", "feature/9-other")
	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Call() на другой ветке error = %v; want %v", err, ErrWorkspaceMismatch)
	}
	if got := gitFixture(t, f.worktree, "branch", "--show-current"); got != "feature/9-other" {
		t.Errorf("после отказа ветка %s; want прежняя feature/9-other", got)
	}
	if got := f.runs(); len(got) != 0 {
		t.Errorf("при расхождении запущены вызовы CLI: %q", got)
	}

	// Worktree отсутствует, профиль несовместим: каталог сверяют до проверки профиля.
	scenario(t, f.dir, "agents", "code (primary)\n  {}")
	if err := os.Rename(f.worktree, f.worktree+"-moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Call() без worktree error = %v; want %v до проверки профиля", err, ErrWorkspaceMismatch)
	}
	if _, err := f.store.Slot(ctx, attempt); err != nil {
		t.Errorf("слот не удержан после отказа: %v", err)
	}
	if _, err := f.store.UnconfirmedCall(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("после отказа остался вызов: %v", err)
	}
}

func TestCallReturnsCauseAndGivesBackSlotWhenStartIsRefused(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
	cause := errors.New("база недоступна")
	f.calls.startCall = func(context.Context, int64, string, string) (store.Call, error) {
		return store.Call{}, cause
	}

	// Слот, удержанный диспетчером, остаётся удержанным.
	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, cause) {
		t.Errorf("Call() error = %v; want исходная причина %v", err, cause)
	}
	if slot, err := f.store.Slot(ctx, attempt); err != nil || slot.Number != f.reserved.Slot.Number {
		t.Errorf("слот = %+v, %v; want удержанный диспетчером", slot, err)
	}

	// Слот, взятый самим вызовом, возвращается.
	if err := f.store.ReleaseSlot(ctx, attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, cause) {
		t.Errorf("Call() без слота error = %v; want исходная причина %v", err, cause)
	}
	if _, err := f.store.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот, взятый вызовом, не возвращён: %v", err)
	}
	if _, err := f.store.UnconfirmedCall(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("после отказа остался вызов: %v", err)
	}
	if got := f.runs(); len(got) != 0 {
		t.Errorf("при отказе запущены вызовы CLI: %q", got)
	}
}

// headroom is the timeout of a call whose role or descendant has to get started on a loaded
// runner before what is checked happens: a role that ends by itself has to end before the
// timeout, and a role ended by the timeout has to have started its descendant by then. A call
// that ends before that tells nothing about the check — the descendant is missing and the test
// falls with «потомок не успел начаться» —, so the bound stays wide. Every scenario of the
// stand-in that reads the descendant after the call runs under it, through Run and Call alike.
const headroom = 20 * time.Second

// hangBound is the bound of a call under the headroom: twice the timeout, so that a hang is
// reported only after the timeout ran out and the stop of the call was looked at.
const hangBound = 2 * headroom

func TestCallReleasesSlotAfterConfirmedStop(t *testing.T) {
	// sleep: the role with a descendant in the group ends by the timeout; leave: it ends by
	// itself and leaves the descendant behind. No descendant left the group: the stop is
	// confirmed and the slot is released. The timeout of sleep has to run out, the one of leave
	// must not. Both are the headroom: the timeout counts from the start of the call, so a short
	// one runs out on a loaded runner before the role has started its descendant, and a call
	// ended before that tells nothing about the stop of the descendants.
	for _, tc := range []struct{ mode, wantErr string }{
		{"sleep", "превышен таймаут вызова: процесс и его потомки остановлены"},
		{"leave", ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t, 1)
			ctx := context.Background()
			task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
			scenario(t, f.dir, "mode", tc.mode)
			cmd := f.command
			cmd.Timeout = headroom
			call, err := f.calls.Call(ctx, task, cmd)
			if err != nil || call.State != store.CallStopped || call.Err != tc.wantErr {
				t.Errorf("Call() = %+v, %v; want остановленный вызов с причиной %q", call, err, tc.wantErr)
			}
			assertStopped(t, f.dir)
			if _, err := f.store.UnconfirmedCall(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("после подтверждённой остановки остался незавершённый вызов: %v", err)
			}
			if _, err := f.store.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("слот не освобождён после подтверждённой остановки: %v", err)
			}
		})
	}
}

func TestCallKeepsSlotAndWorktreeWhileDescendantLeftTheGroupLives(t *testing.T) {
	// hold: the descendant also keeps the output of the call, so the call must not wait for it.
	for _, mode := range []string{"setsid", "hold"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, 1)
			ctx := context.Background()
			task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
			scenario(t, f.dir, "mode", mode)
			slow := f.command
			slow.Timeout = headroom

			stopEscaped(t, f.dir)
			got := bounded(t, hangBound, func() callOf {
				call, err := f.calls.Call(ctx, task, slow)
				return callOf{call: call, err: err}
			})
			timed, err := got.call, got.err
			if err != nil {
				t.Fatalf("Call() по таймауту error = %v", err)
			}
			if timed.State != store.CallUnknown || !strings.Contains(timed.Err, "превышен таймаут") ||
				!strings.Contains(timed.Err, "не подтверждена") || !strings.Contains(timed.Err, "ждёт решения человека") {
				t.Errorf("Call() по таймауту = %+v; want неизвестное состояние, задача ждёт решения человека", timed)
			}
			pid := escaped(t, f.dir)
			if !strings.Contains(timed.Err, fmt.Sprintf("pid %d", pid)) {
				t.Errorf("причина %q не называет оставшийся процесс %d", timed.Err, pid)
			}
			if slot, err := f.store.Slot(ctx, attempt); err != nil || slot.Number != f.reserved.Slot.Number {
				t.Errorf("слот = %+v, %v; want удержанный %d", slot, err, f.reserved.Slot.Number)
			}
			assertRunning(t, f.dir)

			// Пока потомок жив, следующий вызов не получает ни слот, ни worktree.
			scenario(t, f.dir, "mode", "")
			runs := len(f.runs())
			for round := 0; round < 2; round++ {
				next, err := f.calls.Call(ctx, task, f.command)
				if !errors.Is(err, store.ErrCallActive) || !strings.Contains(err.Error(), fmt.Sprintf("pid %d", pid)) {
					t.Errorf("Call() при живом потомке = %+v, %v; want %v с pid потомка", next, err, store.ErrCallActive)
				}
			}
			if got := len(f.runs()); got != runs {
				t.Errorf("при живом потомке запущено %d новых вызовов CLI; want 0", got-runs)
			}
			if stored, err := f.store.Call(ctx, timed.ID); err != nil || stored.State != store.CallUnknown {
				t.Errorf("Call() прежнего вызова = %+v, %v; want неизвестное состояние", stored, err)
			}
			if _, err := f.store.Slot(ctx, attempt); err != nil {
				t.Errorf("слот не удержан при живом потомке: %v", err)
			}

			// Человек остановил потомка. КМ перезапущен: сверка по сохранённой метке не находит
			// процессов вызова, но пустой поиск не подтверждает остановку. Вызов остаётся
			// неизвестным, слот удержан, новый вызов не начинается: решает человек.
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			gone(t, pid)
			f.rejects(t, f.reopen(), timed)
		})
	}
}

// callOf carries the result of Calls.Call through bounded.
type callOf struct {
	call store.Call
	err  error
}

// vanished runs the call of the fixture in the given vanish mode of the stand-in: the descendant
// left the group, the worktree and its environment and runs on. In the mode vanish the role waits
// for the timeout, in vanish-leave it ends by itself. The call ends unknown, the slot of the
// attempt stays held. It returns the call and the pid of the descendant.
func (f *fixture) vanished(t *testing.T, mode string) (store.Call, int) {
	t.Helper()
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
	scenario(t, f.dir, "mode", mode)
	slow := f.command
	// vanish: the role waits for the timeout, which has to run out only after it started its
	// descendant; vanish-leave: the role ends by itself, and the timeout is a bound that must
	// not run out. Both are the headroom; the hang is reported only after it.
	slow.Timeout = headroom
	stopEscaped(t, f.dir)
	got := bounded(t, hangBound, func() callOf {
		call, err := f.calls.Call(ctx, task, slow)
		return callOf{call: call, err: err}
	})
	if got.err != nil {
		t.Fatalf("Call() в режиме %s error = %v", mode, got.err)
	}
	timed := got.call
	if timed.State != store.CallUnknown || !strings.Contains(timed.Err, "не подтверждена") ||
		!strings.Contains(timed.Err, "ждёт решения человека") ||
		(mode == "vanish") != strings.Contains(timed.Err, "превышен таймаут") {
		t.Errorf("Call() в режиме %s = %+v; want неизвестное состояние, задача ждёт решения человека", mode, timed)
	}
	pid := escaped(t, f.dir)
	if !strings.Contains(timed.Err, fmt.Sprintf("pid %d", pid)) {
		t.Errorf("причина %q не называет потомка %d вне группы", timed.Err, pid)
	}
	if found, err := leftovers(timed.Mark, f.worktree); err != nil || len(found) != 0 {
		t.Errorf("leftovers() = %v, %v; want потомок не виден ни по метке, ни по каталогу", found, err)
	}
	if slot, err := f.store.Slot(ctx, attempt); err != nil || slot.Number != f.reserved.Slot.Number {
		t.Errorf("слот = %+v, %v; want удержанный %d", slot, err, f.reserved.Slot.Number)
	}
	assertRunning(t, f.dir)
	return timed, pid
}

// rejects checks that the call of the restarted coordinator is refused while the call stays
// unknown: no CLI starts, the slot stays held and the reason of the call is not replaced.
func (f *fixture) rejects(t *testing.T, restarted *Calls, timed store.Call) {
	t.Helper()
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
	before := len(invocations(t, f.dir))
	next, err := restarted.Call(ctx, task, f.command)
	if !errors.Is(err, store.ErrCallActive) || !strings.Contains(err.Error(), fmt.Sprintf("вызова %d", timed.ID)) ||
		!strings.Contains(err.Error(), "не подтверждена") || !strings.Contains(err.Error(), "ждёт решения человека") {
		t.Errorf("Call() при неподтверждённой остановке = %+v, error = %v; want %v с номером вызова %d",
			next, err, store.ErrCallActive, timed.ID)
	}
	if got := len(invocations(t, f.dir)); got != before {
		t.Errorf("при неподтверждённой остановке запущено %d вызовов CLI; want 0", got-before)
	}
	if stored, err := f.store.Call(ctx, timed.ID); err != nil || stored.State != store.CallUnknown || stored.Err != timed.Err {
		t.Errorf("Call() прежнего вызова = %+v, %v; want неизвестное состояние с прежней причиной", stored, err)
	}
	if slot, err := f.store.Slot(ctx, attempt); err != nil || slot.Number != f.reserved.Slot.Number {
		t.Errorf("слот = %+v, %v; want удержанный %d", slot, err, f.reserved.Slot.Number)
	}
}

func TestCallKeepsSlotAndWorktreeWhileVanishedDescendantRuns(t *testing.T) {
	f := newFixture(t, 1)
	timed, _ := f.vanished(t, "vanish")

	// The descendant is alive and invisible: the worktree goes to no next call, and the search
	// that finds nothing is not a confirmation.
	scenario(t, f.dir, "mode", "")
	f.rejects(t, f.calls, timed)
	assertRunning(t, f.dir)
}

func TestCallKeepsSlotAndWorktreeWhileVanishedDescendantOutlivesTheRole(t *testing.T) {
	f := newFixture(t, 1)
	timed, _ := f.vanished(t, "vanish-leave")

	// The role ended by itself with the code 0: its orphan keeps the slot and the worktree from
	// the next call, in this process and after a restart alike.
	scenario(t, f.dir, "mode", "")
	f.rejects(t, f.calls, timed)
	f.rejects(t, f.reopen(), timed)
	assertRunning(t, f.dir)
}

func TestCallStaysUnknownAfterRestartWhileStopIsUnconfirmed(t *testing.T) {
	f := newFixture(t, 1)
	timed, pid := f.vanished(t, "vanish")

	// The coordinator restarts: a new connection to the same database finds no process of the
	// call and must not take it for a confirmation.
	scenario(t, f.dir, "mode", "")
	f.rejects(t, f.reopen(), timed)
	assertRunning(t, f.dir)

	// The human stopped the descendant: the restart still does not confirm the stop. Only a human
	// decision does.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
	f.rejects(t, f.reopen(), timed)
}

func TestCallRejectsInvalidCommandAndBusySlot(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task := f.reserved.Task.ID
	for _, tc := range []struct {
		name   string
		change func(*Command)
	}{
		{"empty role", func(c *Command) { c.Role = "" }},
		{"empty model", func(c *Command) { c.Model = "" }},
		{"empty message", func(c *Command) { c.Message = "" }},
		{"zero timeout", func(c *Command) { c.Timeout = 0 }},
		{"relative worktree", func(c *Command) { c.Worktree = "issue-9" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := f.command
			tc.change(&cmd)
			if _, err := f.calls.Call(ctx, task, cmd); !errors.Is(err, ErrInvalid) {
				t.Errorf("Call() error = %v; want %v", err, ErrInvalid)
			}
		})
	}
	if _, err := NewCalls(f.store, NewKilo("kilo"), Workspace{}, 0, t.TempDir()); !errors.Is(err, ErrInvalid) {
		t.Errorf("NewCalls() с нулевым пределом слотов error = %v; want %v", err, ErrInvalid)
	}
	if got := f.runs(); len(got) != 0 {
		t.Errorf("при отказе запущены вызовы CLI: %q", got)
	}
	if _, err := f.store.UnconfirmedCall(ctx, f.reserved.Attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("после отказа остался вызов: %v", err)
	}

	if _, err := f.store.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_8", Number: 8,
		Title: "Заняла слот", Body: "", URL: ""}, 1); !errors.Is(err, store.ErrSlotBusy) {
		t.Fatalf("Reserve() при занятом слоте error = %v; want %v", err, store.ErrSlotBusy)
	}
	if err := f.store.ReleaseSlot(ctx, f.reserved.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if _, err := f.store.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_8", Number: 8,
		Title: "Заняла слот", Body: "", URL: ""}, 1); err != nil {
		t.Fatalf("Reserve() другой задачи error = %v", err)
	}
	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, store.ErrSlotBusy) {
		t.Errorf("Call() без свободного слота error = %v; want %v", err, store.ErrSlotBusy)
	}
	if got := f.runs(); len(got) != 0 {
		t.Errorf("без свободного слота запущены вызовы CLI: %q", got)
	}
}

func TestAssignKeepsOneWorktreePerTask(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task := f.reserved.Task.ID
	again, err := f.calls.Assign(ctx, task, f.worktree+string(filepath.Separator)+".", branch)
	if err != nil || again.Path != f.worktree || again.Branch != branch {
		t.Errorf("повторный Assign() = %+v, %v; want %s на %s", again, err, f.worktree, branch)
	}
	if _, err := f.calls.Assign(ctx, task, filepath.Join(filepath.Dir(f.worktree), "issue-9-other"), branch); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Assign() другого каталога error = %v; want %v", err, ErrWorkspaceMismatch)
	}
	if _, err := f.calls.Assign(ctx, task, f.worktree, "feature/9-other"); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Assign() другой ветки error = %v; want %v", err, ErrWorkspaceMismatch)
	}
	if listed := gitFixture(t, f.worktree, "worktree", "list", "--porcelain"); strings.Count(listed, "worktree ") != 2 {
		t.Errorf("у клона и задачи %d рабочих каталогов; want 2", strings.Count(listed, "worktree "))
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.worktree), "issue-9-other")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("второй worktree создан: %v", err)
	}
}
