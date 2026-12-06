package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

const branch = "feature/9-single-slot"

type fixture struct {
	t        *testing.T
	store    *store.Store
	calls    *Calls
	dir      string // scenario directory of the Kilo CLI stand-in
	worktree string
	reserved store.Reservation
	command  Command
}

// newFixture prepares a store with the reserved task, the worktree of the task and the CLI stand-in.
func newFixture(t *testing.T, slotLimit int) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kilo-man.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	_, repo := project(t)
	dir := fakeKilo(t)
	calls, err := NewCalls(st, NewKilo(filepath.Join(dir, "kilo")), Workspace{Repo: repo, Base: "origin/develop"},
		slotLimit, filepath.Join(t.TempDir(), "logs"))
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
	return &fixture{t: t, store: st, calls: calls, dir: dir, worktree: worktree, reserved: reserved,
		command: Command{Role: RoleDeveloper, Model: "provider/model", Reasoning: "high", Timeout: time.Minute,
			Worktree: worktree, Branch: branch, Message: "Выполни issue #9"}}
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
	f.calls.startCall = func(context.Context, int64, string) (store.Call, error) { return store.Call{}, cause }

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

func TestCallKeepsSlotWhilePreviousProcessIsUnknown(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	task, attempt := f.reserved.Task.ID, f.reserved.Attempt.ID
	previous, err := f.store.StartCall(ctx, attempt, RoleDeveloper)
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	previous.State = store.CallUnknown
	if err := f.store.FinishCall(ctx, previous); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}

	if _, err := f.calls.Call(ctx, task, f.command); !errors.Is(err, store.ErrCallActive) {
		t.Errorf("Call() при неизвестном состоянии прежнего процесса error = %v; want %v", err, store.ErrCallActive)
	}
	if slot, err := f.store.Slot(ctx, attempt); err != nil || slot.Number != f.reserved.Slot.Number {
		t.Errorf("слот = %+v, %v; want удержанный слот %d", slot, err, f.reserved.Slot.Number)
	}
	if got := f.runs(); len(got) != 0 {
		t.Errorf("при неизвестном состоянии запущены вызовы CLI: %q", got)
	}

	// Сверка подтвердила остановку прежнего процесса: слот освобождается.
	confirmed, err := f.store.UnconfirmedCall(ctx, attempt)
	if err != nil {
		t.Fatalf("UnconfirmedCall() error = %v", err)
	}
	confirmed.State = store.CallStopped
	if err := f.store.FinishCall(ctx, confirmed); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	scenario(t, f.dir, "mode", "sleep")
	slow := f.command
	slow.Timeout = 2 * time.Second
	timed, err := f.calls.Call(ctx, task, slow)
	if err != nil || timed.State != store.CallStopped || timed.Err == "" {
		t.Errorf("Call() по таймауту = %+v, %v; want остановленный вызов с причиной", timed, err)
	}
	assertStopped(t, f.dir)
	if _, err := f.store.Slot(ctx, attempt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("слот не освобождён после подтверждённой остановки: %v", err)
	}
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
