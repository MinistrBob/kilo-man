package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

func issue(repoID, issueID string, number int, title string) github.Issue {
	return github.Issue{
		RepoID: repoID, IssueID: issueID, Number: number, Title: title,
		Body: "Тело issue " + issueID, URL: "https://github.com/example/tp/issues/" + issueID,
	}
}

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store, path
}

func counts(t *testing.T, store *Store) (tasks, attempts, active, slots int) {
	t.Helper()
	rows, err := store.db.Query(`SELECT
		(SELECT count(*) FROM tasks), (SELECT count(*) FROM attempts),
		(SELECT count(*) FROM attempts WHERE state = ?), (SELECT count(*) FROM slots)`, StateActive)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("counts: нет строки: %v", rows.Err())
	}
	if err := rows.Scan(&tasks, &attempts, &active, &slots); err != nil {
		t.Fatalf("counts: %v", err)
	}
	return tasks, attempts, active, slots
}

func TestSaveTaskUpdatesSameTaskByIdentity(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()

	first, err := store.SaveTask(ctx, issue("R_kgDOB", "I_kwD", 7, "Старое название"))
	if err != nil {
		t.Fatalf("SaveTask() error = %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	second, err := store.SaveTask(ctx, issue("R_kgDOB", "I_kwD", 7, "Новое название"))
	if err != nil {
		t.Fatalf("повторный SaveTask() error = %v", err)
	}
	other, err := store.SaveTask(ctx, issue("R_kgDOB", "I_other", 8, "Другая issue"))
	if err != nil {
		t.Fatalf("SaveTask() другой issue error = %v", err)
	}

	if second.ID != first.ID {
		t.Errorf("повторное чтение дало задачу %d; want %d", second.ID, first.ID)
	}
	if second.Title != "Новое название" || second.Body != first.Body || second.URL != first.URL {
		t.Errorf("повторная задача = %+v; want обновлённое название и прежние тело и ссылка", second)
	}
	if !second.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("создание изменилось с %v на %v", first.CreatedAt, second.CreatedAt)
	}
	if !second.UpdatedAt.After(first.UpdatedAt) {
		t.Errorf("обновление %v не позднее прежнего %v", second.UpdatedAt, first.UpdatedAt)
	}
	if other.ID == first.ID {
		t.Errorf("другая issue получила идентификатор задачи %d", other.ID)
	}
	if tasks, _, _, _ := counts(t, store); tasks != 2 {
		t.Errorf("в базе %d задач; want 2", tasks)
	}

	got, err := store.Task(ctx, "R_kgDOB", "I_kwD")
	if err != nil {
		t.Fatalf("Task() error = %v", err)
	}
	if got != second {
		t.Errorf("Task() = %+v; want %+v", got, second)
	}
}

func TestReserveConcurrentLeavesOneActiveAttemptAndOneReservation(t *testing.T) {
	for round := 0; round < 20; round++ {
		store, _ := open(t)
		ctx := context.Background()

		issues := []github.Issue{issue("R", "I_1", 1, "Первая"), issue("R", "I_2", 2, "Вторая"), issue("R", "I_3", 3, "Третья")}
		const slotLimit = 1
		results := make([]error, len(issues))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, current := range issues {
			wg.Add(1)
			go func(i int, current github.Issue) {
				defer wg.Done()
				<-start
				_, results[i] = store.Reserve(ctx, current, slotLimit)
			}(i, current)
		}
		close(start)
		wg.Wait()

		winner := -1
		for i, err := range results {
			switch {
			case err == nil:
				if winner >= 0 {
					t.Fatalf("раунд %d: успешных резерваций больше одной (issues %d и %d)", round, winner+1, i+1)
				}
				winner = i
			case !errors.Is(err, ErrSlotBusy):
				t.Fatalf("раунд %d: Reserve() issue %d error = %v; want %v", round, i+1, err, ErrSlotBusy)
			}
		}
		if winner < 0 {
			t.Fatalf("раунд %d: ни одна резервация не успешна; ошибки %v", round, results)
		}
		if tasks, attempts, active, slots := counts(t, store); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
			t.Fatalf("раунд %d: задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
				round, tasks, attempts, active, slots)
		}

		task, err := store.Task(ctx, issues[winner].RepoID, issues[winner].IssueID)
		if err != nil {
			t.Fatalf("Task() error = %v", err)
		}
		attempt, err := store.ActiveAttempt(ctx, task.ID)
		if err != nil {
			t.Fatalf("ActiveAttempt() error = %v", err)
		}
		if attempt.TaskID != task.ID || attempt.State != StateActive {
			t.Errorf("активная попытка = %+v; want задача %d в состоянии %s", attempt, task.ID, StateActive)
		}
		slot, err := store.Slot(ctx, attempt.ID)
		if err != nil {
			t.Fatalf("Slot() error = %v", err)
		}
		if slot.Number != 1 || slot.AttemptID != attempt.ID {
			t.Errorf("слот = %+v; want номер 1 для попытки %d", slot, attempt.ID)
		}
		for _, lost := range issues {
			if lost.IssueID == issues[winner].IssueID {
				continue
			}
			if _, err := store.Task(ctx, lost.RepoID, lost.IssueID); !errors.Is(err, ErrNotFound) {
				t.Errorf("у проигравшей issue %s осталась задача: %v; want %v", lost.IssueID, err, ErrNotFound)
			}
		}
	}
}

func TestReserveBusySlotLeavesNoAttempt(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()

	first, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if first.Attempt.TaskID != first.Task.ID || first.Slot.AttemptID != first.Attempt.ID || first.Slot.Number != 1 {
		t.Errorf("Reserve() = %+v; want попытка задачи %d в слоте 1", first, first.Task.ID)
	}
	if !first.Attempt.CreatedAt.Equal(first.Task.UpdatedAt) || !first.Slot.ReservedAt.Equal(first.Task.UpdatedAt) {
		t.Errorf("Reserve() metки времени расходятся: %+v", first)
	}

	if _, err := store.Reserve(ctx, issue("R", "I_2", 2, "Вторая"), 1); !errors.Is(err, ErrSlotBusy) {
		t.Fatalf("Reserve() при занятом слоте error = %v; want %v", err, ErrSlotBusy)
	}
	if tasks, attempts, active, slots := counts(t, store); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после отказа задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
			tasks, attempts, active, slots)
	}
	if _, err := store.Task(ctx, "R", "I_2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("после отказа задача второй issue читается: %v; want %v", err, ErrNotFound)
	}

	if _, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 2); !errors.Is(err, ErrAttemptActive) {
		t.Errorf("Reserve() с активной попыткой error = %v; want %v", err, ErrAttemptActive)
	}
	if _, _, active, slots := counts(t, store); active != 1 || slots != 1 {
		t.Errorf("после отказа по попытке активные %d, слоты %d; want 1, 1", active, slots)
	}

	third, err := store.Reserve(ctx, issue("R", "I_3", 3, "Третья"), 2)
	if err != nil {
		t.Fatalf("Reserve() со свободным слотом 2 error = %v", err)
	}
	if third.Slot.Number != 2 {
		t.Errorf("третья резервация получила слот %d; want 2", third.Slot.Number)
	}
}

// TestReissueEndsTheAttemptThatStoppedWithoutSuccessAndReservesAnew covers the explicit new
// input of a task whose attempt ended without success: the attempt gives the task away to a new
// active attempt with the body of the issue as read now and the free slot, and keeps its record
// as superseded — its stage and reason stay. An attempt that is not the active one of the task,
// or one that does not stand in unsuccessful, owns the task still (ErrAttemptActive); a busy
// slot changes nothing (ErrSlotBusy); a plain Reserve keeps answering ErrAttemptActive.
func TestReissueEndsTheAttemptThatStoppedWithoutSuccessAndReservesAnew(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	first, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	// An attempt that runs owns the task still: it is not issued anew.
	if _, err := store.Reissue(ctx, issue("R", "I_1", 1, "Первая"), 1, first.Attempt.ID); !errors.Is(err, ErrAttemptActive) {
		t.Fatalf("Reissue() с идущей попыткой error = %v; want %v", err, ErrAttemptActive)
	}
	const cause = "исчерпан предел повторов: 3 из 3; прекращено по решению MinistrBob"
	if _, err := store.SetStage(ctx, first.Attempt.ID, StageUnsuccessful, cause, "", 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) error = %v", err)
	}
	if err := store.ReleaseSlot(ctx, first.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if _, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1); !errors.Is(err, ErrAttemptActive) {
		t.Errorf("Reserve() с попыткой без успеха error = %v; want %v: без явного нового входа попытка одна", err,
			ErrAttemptActive)
	}

	changed := issue("R", "I_1", 1, "Первая")
	changed.Body = "Тело issue после правки"
	second, err := store.Reissue(ctx, changed, 1, first.Attempt.ID)
	if err != nil {
		t.Fatalf("Reissue() error = %v", err)
	}
	if second.Task.ID != first.Task.ID || second.Task.Body != changed.Body || second.Attempt.ID == first.Attempt.ID ||
		second.Attempt.TaskID != first.Task.ID || second.Attempt.State != StateActive ||
		second.Attempt.Stage != StageDeveloping || second.Attempt.IssueBody != changed.Body ||
		second.Slot.Number != 1 || second.Slot.AttemptID != second.Attempt.ID {
		t.Errorf("Reissue() = %+v; want новая активная попытка той же задачи с телом issue и слотом 1", second)
	}
	former, err := store.Attempt(ctx, first.Attempt.ID)
	if err != nil || former.State != StateSuperseded || former.Stage != StageUnsuccessful || former.Reason != cause ||
		former.IssueBody != first.Attempt.IssueBody {
		t.Errorf("Attempt(прежняя) = %+v, %v; want заменённая попытка в стадии unsuccessful с прежней причиной и телом",
			former, err)
	}
	if active, err := store.ActiveAttempt(ctx, second.Task.ID); err != nil || active.ID != second.Attempt.ID {
		t.Errorf("ActiveAttempt() = %+v, %v; want новая попытка %d", active, err, second.Attempt.ID)
	}
	if tasks, attempts, active, slots := counts(t, store); tasks != 1 || attempts != 2 || active != 1 || slots != 1 {
		t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 2, 1, 1", tasks, attempts, active, slots)
	}
	if _, err := store.Reserve(ctx, changed, 1); !errors.Is(err, ErrAttemptActive) {
		t.Errorf("Reserve() после повторной выдачи error = %v; want %v", err, ErrAttemptActive)
	}

	// The former attempt is no longer the active one: naming it owns nothing.
	if _, err := store.SetStage(ctx, second.Attempt.ID, StageUnsuccessful, cause, "", 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) второй попытки error = %v", err)
	}
	if _, err := store.Reissue(ctx, changed, 1, first.Attempt.ID); !errors.Is(err, ErrAttemptActive) {
		t.Errorf("Reissue() с заменённой попыткой error = %v; want %v", err, ErrAttemptActive)
	}
	// A busy slot changes nothing: the attempt that ended stays active.
	if err := store.ReleaseSlot(ctx, second.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() второй попытки error = %v", err)
	}
	if _, err := store.Reserve(ctx, issue("R", "I_2", 2, "Вторая"), 1); err != nil {
		t.Fatalf("Reserve() второй задачи error = %v", err)
	}
	if _, err := store.Reissue(ctx, changed, 1, second.Attempt.ID); !errors.Is(err, ErrSlotBusy) {
		t.Errorf("Reissue() при занятом слоте error = %v; want %v", err, ErrSlotBusy)
	}
	if tasks, attempts, active, slots := counts(t, store); tasks != 2 || attempts != 3 || active != 2 || slots != 1 {
		t.Errorf("после отказа задачи %d, попытки %d, активные %d, слоты %d; want 2, 3, 2, 1", tasks, attempts, active,
			slots)
	}
	if kept, err := store.Attempt(ctx, second.Attempt.ID); err != nil || kept.State != StateActive {
		t.Errorf("Attempt(второй) после отказа = %+v, %v; want активная попытка на месте", kept, err)
	}
	if _, err := store.Reissue(ctx, changed, 1, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("Reissue() без идентификатора попытки error = %v; want %v", err, ErrInvalid)
	}
	if _, err := store.Reissue(ctx, changed, 0, second.Attempt.ID); !errors.Is(err, ErrInvalid) {
		t.Errorf("Reissue() с нулевым пределом слотов error = %v; want %v", err, ErrInvalid)
	}
}

func TestReopenKeepsIdentifiers(t *testing.T) {
	store, path := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R_kgDOB", "I_kwD", 7, "Резервация"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer reopened.Close()

	task, err := reopened.Task(ctx, "R_kgDOB", "I_kwD")
	if err != nil {
		t.Fatalf("Task() после открытия error = %v", err)
	}
	if task != reserved.Task {
		t.Errorf("задача после открытия = %+v; want %+v", task, reserved.Task)
	}
	attempt, err := reopened.ActiveAttempt(ctx, reserved.Task.ID)
	if err != nil {
		t.Fatalf("ActiveAttempt() после открытия error = %v", err)
	}
	if attempt != reserved.Attempt {
		t.Errorf("попытка после открытия = %+v; want %+v", attempt, reserved.Attempt)
	}
	slot, err := reopened.Slot(ctx, reserved.Attempt.ID)
	if err != nil {
		t.Fatalf("Slot() после открытия error = %v", err)
	}
	if slot != reserved.Slot {
		t.Errorf("слот после открытия = %+v; want %+v", slot, reserved.Slot)
	}
	if _, err := reopened.Reserve(ctx, issue("R_kgDOB", "I_other", 8, "Другая"), 1); !errors.Is(err, ErrSlotBusy) {
		t.Errorf("Reserve() после открытия error = %v; want %v — слот 1 остался занят", err, ErrSlotBusy)
	}
	same, err := reopened.Reserve(ctx, issue("R_kgDOB", "I_kwD", 7, "Резервация"), 1)
	if !errors.Is(err, ErrAttemptActive) || same != (Reservation{}) {
		t.Errorf("Reserve() той же задачи после открытия = %+v, %v; want пустая резервация и %v", same, err, ErrAttemptActive)
	}
}

func TestReserveRejectsInvalidInput(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		issue github.Issue
		limit int
	}{
		{"empty repo identity", issue("", "I_kwD", 7, "Без ТП"), 1},
		{"empty issue identity", issue("R_kgDOB", "", 7, "Без issue"), 1},
		{"zero slot limit", issue("R_kgDOB", "I_kwD", 7, "Без слота"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.Reserve(ctx, tc.issue, tc.limit)
			if !errors.Is(err, ErrInvalid) || got != (Reservation{}) {
				t.Errorf("Reserve() = %+v, %v; want пустая резервация и %v", got, err, ErrInvalid)
			}
		})
	}
	for _, tc := range []struct {
		name, repoID, issueID string
	}{{"empty repo identity", "", "I_kwD"}, {"empty issue identity", "R_kgDOB", ""}} {
		t.Run("SaveTask "+tc.name, func(t *testing.T) {
			if _, err := store.SaveTask(ctx, issue(tc.repoID, tc.issueID, 7, "Без идентичности")); !errors.Is(err, ErrInvalid) {
				t.Errorf("SaveTask() error = %v; want %v", err, ErrInvalid)
			}
		})
	}
	if tasks, attempts, _, slots := counts(t, store); tasks != 0 || attempts != 0 || slots != 0 {
		t.Errorf("после отказа задачи %d, попытки %d, слоты %d; want 0, 0, 0", tasks, attempts, slots)
	}
	if _, err := store.Task(ctx, "", "I_kwD"); !errors.Is(err, ErrInvalid) {
		t.Errorf("Task() с пустым ТП error = %v; want %v", err, ErrInvalid)
	}
}

func TestOpenRejectsEmptyPath(t *testing.T) {
	if _, err := Open(""); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open(\"\") error = %v; want %v", err, ErrInvalid)
	}
}

func TestWorkspaceAssignedOnce(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	worktree := filepath.Join(t.TempDir(), "issue-1")

	if _, err := store.Workspace(ctx, reserved.Task.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Workspace() до назначения error = %v; want %v", err, ErrNotFound)
	}
	for _, tc := range []struct{ name, path, branch string }{
		{"relative path", "worktrees/issue-1", "feature/1-slug"},
		{"empty branch", worktree, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.SetWorkspace(ctx, reserved.Task.ID, tc.path, tc.branch); !errors.Is(err, ErrInvalid) {
				t.Errorf("SetWorkspace(%q, %q) error = %v; want %v", tc.path, tc.branch, err, ErrInvalid)
			}
		})
	}
	if _, err := store.SetWorkspace(ctx, reserved.Task.ID+1, worktree, "feature/1-slug"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetWorkspace() неизвестной задачи error = %v; want %v", err, ErrNotFound)
	}

	assigned, err := store.SetWorkspace(ctx, reserved.Task.ID, worktree+string(filepath.Separator)+".", "feature/1-slug")
	if err != nil {
		t.Fatalf("SetWorkspace() error = %v", err)
	}
	if want := (Workspace{TaskID: reserved.Task.ID, Path: worktree, Branch: "feature/1-slug"}); assigned != want {
		t.Errorf("SetWorkspace() = %+v; want %+v", assigned, want)
	}
	if _, err := store.SetWorkspace(ctx, reserved.Task.ID, filepath.Join(t.TempDir(), "other"), "feature/1-other"); !errors.Is(err, ErrWorkspaceAssigned) {
		t.Errorf("повторное SetWorkspace() error = %v; want %v", err, ErrWorkspaceAssigned)
	}
	if got, err := store.Workspace(ctx, reserved.Task.ID); err != nil || got != assigned {
		t.Errorf("Workspace() после повторного назначения = %+v, %v; want %+v", got, err, assigned)
	}
}

func TestSessionSavedPerTaskAndRole(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	task := reserved.Task.ID

	if _, err := store.Session(ctx, task, "developer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Session() до вызова error = %v; want %v", err, ErrNotFound)
	}
	if err := store.SaveSession(ctx, task, "", "ses_1"); !errors.Is(err, ErrInvalid) {
		t.Errorf("SaveSession() с пустой ролью error = %v; want %v", err, ErrInvalid)
	}
	if err := store.SaveSession(ctx, task, "developer", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("SaveSession() с пустой сессией error = %v; want %v", err, ErrInvalid)
	}
	for _, saved := range []Session{
		{TaskID: task, Role: "developer", ID: "ses_1"},
		{TaskID: task, Role: "reviewer", ID: "ses_2"},
		{TaskID: task, Role: "developer", ID: "ses_3"},
	} {
		if err := store.SaveSession(ctx, saved.TaskID, saved.Role, saved.ID); err != nil {
			t.Fatalf("SaveSession(%+v) error = %v", saved, err)
		}
		want := Session{TaskID: task, Role: saved.Role, ID: saved.ID}
		if saved.Role == "reviewer" {
			want.ID = "ses_2"
		}
		got, err := store.Session(ctx, task, saved.Role)
		if err != nil || got.ID != want.ID || got.TaskID != task || got.Role != saved.Role || got.UpdatedAt.IsZero() {
			t.Errorf("Session(%s) после сохранения %+v = %+v, %v; want сессия %s", saved.Role, saved, got, err, want.ID)
		}
	}
}

func TestTakeSlotKeepsAndReusesTheSlot(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	first, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	kept, err := store.TakeSlot(ctx, first.Attempt.ID, 2)
	if err != nil {
		t.Fatalf("TakeSlot() для попытки со слотом error = %v", err)
	}
	if kept != first.Slot {
		t.Errorf("TakeSlot() = %+v; want прежний слот %+v", kept, first.Slot)
	}

	if err := store.ReleaseSlot(ctx, first.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if _, err := store.Slot(ctx, first.Attempt.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Slot() после освобождения error = %v; want %v", err, ErrNotFound)
	}
	if err := store.ReleaseSlot(ctx, first.Attempt.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("повторное ReleaseSlot() error = %v; want %v", err, ErrNotFound)
	}
	again, err := store.TakeSlot(ctx, first.Attempt.ID, 2)
	if err != nil {
		t.Fatalf("TakeSlot() после освобождения error = %v", err)
	}
	if again.Number != 1 || again.AttemptID != first.Attempt.ID || again.ReservedAt.IsZero() {
		t.Errorf("TakeSlot() = %+v; want слот 1 для попытки %d", again, first.Attempt.ID)
	}
	if _, err := store.TakeSlot(ctx, first.Attempt.ID+99, 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("TakeSlot() неизвестной попытки error = %v; want %v", err, ErrNotFound)
	}
	for _, tc := range []struct {
		name    string
		attempt int64
		limit   int
	}{{"zero attempt", 0, 2}, {"zero limit", first.Attempt.ID, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.TakeSlot(ctx, tc.attempt, tc.limit); !errors.Is(err, ErrInvalid) {
				t.Errorf("TakeSlot(%d, %d) error = %v; want %v", tc.attempt, tc.limit, err, ErrInvalid)
			}
		})
	}

	second, err := store.Reserve(ctx, issue("R", "I_2", 2, "Вторая"), 3)
	if err != nil {
		t.Fatalf("Reserve() второй задачи error = %v", err)
	}
	if err := store.ReleaseSlot(ctx, second.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() второй попытки error = %v", err)
	}
	if _, err := store.TakeSlot(ctx, second.Attempt.ID, 1); !errors.Is(err, ErrSlotBusy) {
		t.Errorf("TakeSlot() при занятом слоте error = %v; want %v", err, ErrSlotBusy)
	}
	if _, err := store.Slot(ctx, second.Attempt.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("после отказа у второй попытки остался слот: %v; want %v", err, ErrNotFound)
	}
	if _, _, _, slots := counts(t, store); slots != 1 {
		t.Errorf("после отказа в базе %d слотов; want 1", slots)
	}
	if taken, err := store.TakeSlot(ctx, second.Attempt.ID, 2); err != nil || taken.Number != 2 {
		t.Errorf("TakeSlot() со свободным слотом 2 = %+v, %v; want слот 2", taken, err)
	}
}

func callCount(t *testing.T, store *Store) int {
	t.Helper()
	var calls int
	if err := store.db.QueryRow(`SELECT count(*) FROM calls`).Scan(&calls); err != nil {
		t.Fatalf("callCount: %v", err)
	}
	return calls
}

func TestSlotIsReleasedOnlyAfterConfirmedStop(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID

	call, err := store.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	if call.ID == 0 || call.AttemptID != attempt || call.Role != "developer" || call.Mark != "mark-1" ||
		call.State != CallActive || call.StartedAt.IsZero() || !call.FinishedAt.IsZero() {
		t.Errorf("StartCall() = %+v; want активный вызов developer с меткой для попытки %d", call, attempt)
	}
	if err := store.ReleaseSlot(ctx, attempt); !errors.Is(err, ErrCallActive) {
		t.Errorf("ReleaseSlot() при активном вызове error = %v; want %v", err, ErrCallActive)
	}
	if _, err := store.Slot(ctx, attempt); err != nil {
		t.Errorf("слот не удержан при активном вызове: %v", err)
	}

	call.State, call.Session, call.Output, call.Err = CallUnknown, "ses_1", "/logs/1.log", "не удалось подтвердить остановку"
	if err := store.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall(%s) error = %v", CallUnknown, err)
	}
	if err := store.ReleaseSlot(ctx, attempt); !errors.Is(err, ErrCallActive) {
		t.Errorf("ReleaseSlot() при неизвестном состоянии error = %v; want %v", err, ErrCallActive)
	}
	if pending, err := store.UnconfirmedCall(ctx, attempt); err != nil || pending.ID != call.ID {
		t.Errorf("UnconfirmedCall() = %+v, %v; want вызов %d", pending, err, call.ID)
	}

	call.State, call.Err = CallStopped, ""
	if err := store.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall(%s) error = %v", CallStopped, err)
	}
	if _, err := store.UnconfirmedCall(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("UnconfirmedCall() после подтверждения error = %v; want %v", err, ErrNotFound)
	}
	if err := store.ReleaseSlot(ctx, attempt); err != nil {
		t.Fatalf("ReleaseSlot() после подтверждения error = %v", err)
	}
	if _, err := store.Slot(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("Slot() после освобождения error = %v; want %v", err, ErrNotFound)
	}

	got, err := store.Call(ctx, call.ID)
	if err != nil || got.State != CallStopped || got.Session != "ses_1" || got.Output != "/logs/1.log" || got.Err != "" ||
		got.FinishedAt.IsZero() || !got.StartedAt.Equal(call.StartedAt) || !got.FinishedAt.After(got.StartedAt) {
		t.Errorf("Call() = %+v, %v; want остановленный вызов с сессией и выводом", got, err)
	}
	if _, err := store.Call(ctx, call.ID+1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Call() неизвестного вызова error = %v; want %v", err, ErrNotFound)
	}
}

func TestOneUnconfirmedCallPerAttemptAcrossReopen(t *testing.T) {
	store, path := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt, task := reserved.Attempt.ID, reserved.Task.ID

	if _, err := store.StartCall(ctx, attempt, "", "mark-1"); !errors.Is(err, ErrInvalid) {
		t.Errorf("StartCall() с пустой ролью error = %v; want %v", err, ErrInvalid)
	}
	if _, err := store.StartCall(ctx, attempt, "developer", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("StartCall() с пустой меткой error = %v; want %v", err, ErrInvalid)
	}
	if _, err := store.StartCall(ctx, attempt+1, "developer", "mark-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("StartCall() неизвестной попытки error = %v; want %v", err, ErrNotFound)
	}
	developer, err := store.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	if _, err := store.StartCall(ctx, attempt, "reviewer", "mark-2"); !errors.Is(err, ErrCallActive) {
		t.Errorf("StartCall() при активном вызове error = %v; want %v", err, ErrCallActive)
	}
	if calls := callCount(t, store); calls != 1 {
		t.Errorf("после отказа в базе %d вызовов; want 1", calls)
	}

	developer.State = CallActive
	if err := store.FinishCall(ctx, developer); !errors.Is(err, ErrInvalid) {
		t.Errorf("FinishCall(%s) error = %v; want %v", CallActive, err, ErrInvalid)
	}
	if calls := callCount(t, store); calls != 1 {
		t.Errorf("после отказа в базе %d вызовов; want 1", calls)
	}
	developer.State, developer.Session, developer.Err = CallUnknown, "", "процесс остаётся неизвестным"
	if err := store.FinishCall(ctx, developer); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if err := store.FinishCall(ctx, Call{ID: developer.ID + 1, State: CallStopped}); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishCall() неизвестного вызова error = %v; want %v", err, ErrNotFound)
	}
	worktree := filepath.Join(t.TempDir(), "issue-1")
	if _, err := store.SetWorkspace(ctx, task, worktree, "feature/1-slug"); err != nil {
		t.Fatalf("SetWorkspace() error = %v", err)
	}

	// После рестарта КМ прежний вызов остаётся неизвестным: слот удержан, новый вызов не начинается.
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer store.Close()
	if _, err := store.StartCall(ctx, attempt, "developer", "mark-2"); !errors.Is(err, ErrCallActive) {
		t.Errorf("StartCall() после открытия error = %v; want %v", err, ErrCallActive)
	}
	if err := store.ReleaseSlot(ctx, attempt); !errors.Is(err, ErrCallActive) {
		t.Errorf("ReleaseSlot() после открытия error = %v; want %v", err, ErrCallActive)
	}
	if _, err := store.Slot(ctx, attempt); err != nil {
		t.Errorf("слот не удержан после открытия: %v", err)
	}

	// Хранилище не подтверждает остановку само: вызов остаётся неизвестным, пока в него не
	// запишут решение человека. Тот же вызов обновляется, слот освобождается.
	confirmed, err := store.UnconfirmedCall(ctx, attempt)
	if err != nil || confirmed.ID != developer.ID || confirmed.Mark != "mark-1" {
		t.Fatalf("UnconfirmedCall() после открытия = %+v, %v; want вызов %d с меткой mark-1", confirmed, err, developer.ID)
	}
	confirmed.State = CallStopped
	if err := store.FinishCall(ctx, confirmed); err != nil {
		t.Fatalf("FinishCall() после решения error = %v", err)
	}
	if err := store.ReleaseSlot(ctx, attempt); err != nil {
		t.Fatalf("ReleaseSlot() после решения error = %v", err)
	}
	if calls := callCount(t, store); calls != 1 {
		t.Errorf("после решения в базе %d вызовов; want 1", calls)
	}

	// Reviewer идёт через тот же слот той же попытки после developer.
	reviewer, err := store.StartCall(ctx, attempt, "reviewer", "mark-2")
	if err != nil {
		t.Fatalf("StartCall(reviewer) error = %v", err)
	}
	reviewer.State, reviewer.Session = CallStopped, "ses_2"
	if err := store.FinishCall(ctx, reviewer); err != nil {
		t.Fatalf("FinishCall(reviewer) error = %v", err)
	}
	if err := store.SaveSession(ctx, task, "developer", "ses_1"); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() перед повторным открытием error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer reopened.Close()
	for _, id := range []int64{developer.ID, reviewer.ID} {
		if got, err := reopened.Call(ctx, id); err != nil || got.State != CallStopped {
			t.Errorf("Call(%d) после открытия = %+v, %v; want остановленный вызов", id, got, err)
		}
	}
	if session, err := reopened.Session(ctx, task, "developer"); err != nil || session.ID != "ses_1" {
		t.Errorf("Session(developer) после открытия = %+v, %v; want ses_1", session, err)
	}
	if workspace, err := reopened.Workspace(ctx, task); err != nil || workspace.Path != worktree || workspace.Branch != "feature/1-slug" {
		t.Errorf("Workspace() после открытия = %+v, %v; want %s на feature/1-slug", workspace, err, worktree)
	}
	if slot, err := reopened.TakeSlot(ctx, attempt, 1); err != nil || slot.Number != reserved.Slot.Number {
		t.Errorf("TakeSlot() после открытия = %+v, %v; want прежний слот %d", slot, err, reserved.Slot.Number)
	}
}

func TestUnconfirmedCallsListsEveryAttemptAcrossReopen(t *testing.T) {
	store, path := open(t)
	ctx := context.Background()
	first, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 2)
	if err != nil {
		t.Fatalf("Reserve(первая) error = %v", err)
	}
	second, err := store.Reserve(ctx, issue("R", "I_2", 2, "Вторая"), 2)
	if err != nil {
		t.Fatalf("Reserve(вторая) error = %v", err)
	}
	if calls, err := store.UnconfirmedCalls(ctx); err != nil || len(calls) != 0 {
		t.Fatalf("UnconfirmedCalls() без вызовов = %+v, %v; want пустой список", calls, err)
	}

	// Остановленный вызов первой задачи не входит; неизвестный и активный входят по номеру.
	done, err := store.StartCall(ctx, first.Attempt.ID, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	done.State = CallStopped
	if err := store.FinishCall(ctx, done); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	unknown, err := store.StartCall(ctx, second.Attempt.ID, "developer", "mark-2")
	if err != nil {
		t.Fatalf("StartCall(вторая) error = %v", err)
	}
	unknown.State, unknown.Err = CallUnknown, "остановка не подтверждена"
	if err := store.FinishCall(ctx, unknown); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	active, err := store.StartCall(ctx, first.Attempt.ID, "reviewer", "mark-3")
	if err != nil {
		t.Fatalf("StartCall(reviewer) error = %v", err)
	}
	listed := func(store *Store) []int64 {
		t.Helper()
		calls, err := store.UnconfirmedCalls(ctx)
		if err != nil {
			t.Fatalf("UnconfirmedCalls() error = %v", err)
		}
		var ids []int64
		for _, call := range calls {
			ids = append(ids, call.ID)
			if call.Mark == "" || call.StartedAt.IsZero() {
				t.Errorf("вызов %d в списке без метки или времени старта: %+v", call.ID, call)
			}
		}
		return ids
	}
	if got := listed(store); len(got) != 2 || got[0] != unknown.ID || got[1] != active.ID {
		t.Errorf("UnconfirmedCalls() = %v; want [%d %d]", got, unknown.ID, active.ID)
	}
	if attempt, err := store.Attempt(ctx, active.AttemptID); err != nil || attempt.TaskID != first.Task.ID || attempt.State != StateActive {
		t.Errorf("Attempt(%d) = %+v, %v; want активная попытка задачи %d", active.AttemptID, attempt, err, first.Task.ID)
	}
	if _, err := store.Attempt(ctx, active.AttemptID+100); !errors.Is(err, ErrNotFound) {
		t.Errorf("Attempt() неизвестной попытки error = %v; want %v", err, ErrNotFound)
	}

	// После переоткрытия список тот же; подтверждённый вызов покидает его.
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer store.Close()
	if got := listed(store); len(got) != 2 || got[0] != unknown.ID || got[1] != active.ID {
		t.Errorf("UnconfirmedCalls() после открытия = %v; want [%d %d]", got, unknown.ID, active.ID)
	}
	unknown.State = CallStopped
	if err := store.FinishCall(ctx, unknown); err != nil {
		t.Fatalf("FinishCall() после подтверждения error = %v", err)
	}
	if got := listed(store); len(got) != 1 || got[0] != active.ID {
		t.Errorf("UnconfirmedCalls() после подтверждения = %v; want [%d]", got, active.ID)
	}
	if calls := callCount(t, store); calls != 3 {
		t.Errorf("в базе %d вызовов; want 3: список не добавляет записей", calls)
	}
}

func TestSettleCallAndSaveCallReportKeepTheReportOfTheExecutor(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_3", 3, "Третья"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	start := func() Call {
		t.Helper()
		call, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", "mark-1")
		if err != nil {
			t.Fatalf("StartCall() error = %v", err)
		}
		return call
	}
	const log = "/var/log/kilo-man/call-1.log"

	// The report of the executor is saved while the call is not settled yet: the first report
	// stands, and the state and the time of the end are not its business.
	call := start()
	report := call
	report.Session, report.Output, report.Err = "ses_done", log, ""
	if written, err := store.SaveCallReport(ctx, report); err != nil || !written {
		t.Fatalf("SaveCallReport() = %t, %v; want записан", written, err)
	}
	other := report
	other.Session, other.Output, other.Err = "ses_other", "/other.log", "другой отчёт"
	if written, err := store.SaveCallReport(ctx, other); err != nil || written {
		t.Errorf("SaveCallReport() повторно = %t, %v; want не записан: первый отчёт стоит", written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored.State != CallActive || stored.Session != "ses_done" {
		t.Errorf("Call() после отчёта = %+v, %v; want активный вызов с отчётом", stored, err)
	}
	// The settlement of a writer that learned less keeps the report and its text, and a stopped
	// record stands as it is.
	settled := call
	settled.State, settled.Err = CallStopped, ""
	if written, err := store.SettleCall(ctx, settled, false); err != nil || !written {
		t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
	}
	late := call
	late.State, late.Err = CallUnknown, "остановка не подтверждена"
	if written, err := store.SettleCall(ctx, late, false); err != nil || written {
		t.Errorf("SettleCall() после подтверждения = %t, %v; want не записан", written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored.State != CallStopped || stored.Session != "ses_done" ||
		stored.Output != log || stored.Err != "" {
		t.Errorf("Call() = %+v, %v; want остановленный вызов с отчётом без перезаписи", stored, err)
	}

	// The other order: a writer that learned less settles first, the report comes later and
	// takes its place in the record, the state stays as it was settled.
	call = start()
	settled = call
	settled.State, settled.Err = CallStopped, "контейнер вызова не работает: исполнитель исчез до конца вызова"
	if written, err := store.SettleCall(ctx, settled, false); err != nil || !written {
		t.Fatalf("SettleCall() первым = %t, %v; want записан", written, err)
	}
	report = call
	report.Session, report.Output = "ses_done", log
	if written, err := store.SaveCallReport(ctx, report); err != nil || !written {
		t.Errorf("SaveCallReport() после записи = %t, %v; want записан: отчёта в записи не было", written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored.State != CallStopped || stored.Session != "ses_done" ||
		stored.Output != log || stored.Err != "" {
		t.Errorf("Call() = %+v, %v; want остановленный вызов с отчётом", stored, err)
	}

	// An unknown record with a report becomes stopped by a later check and keeps the report.
	call = start()
	report = call
	report.Session, report.Output = "ses_done", log
	if _, err := store.SaveCallReport(ctx, report); err != nil {
		t.Fatalf("SaveCallReport() unknown error = %v", err)
	}
	settled = call
	settled.State, settled.Err = CallUnknown, "остановка не подтверждена: контейнер работает"
	if written, err := store.SettleCall(ctx, settled, false); err != nil || !written {
		t.Fatalf("SettleCall(unknown) = %t, %v; want записан", written, err)
	}
	settled.State, settled.Err = CallStopped, "остановка подтверждена"
	if written, err := store.SettleCall(ctx, settled, true); err != nil || !written {
		t.Fatalf("SettleCall(stopped) = %t, %v; want записан", written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored.State != CallStopped || stored.Session != "ses_done" ||
		stored.Output != log || stored.Err != "остановка подтверждена" || stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов с отчётом, новой причиной и временем сверки", stored, err)
	}

	missing := call
	missing.ID, missing.State = call.ID+100, CallStopped
	if _, err := store.SettleCall(ctx, missing, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("SettleCall() отсутствующего вызова error = %v; want %v", err, ErrNotFound)
	}
	if _, err := store.SaveCallReport(ctx, missing); !errors.Is(err, ErrNotFound) {
		t.Errorf("SaveCallReport() отсутствующего вызова error = %v; want %v", err, ErrNotFound)
	}
	invalid := call
	invalid.State = CallActive
	if _, err := store.SettleCall(ctx, invalid, false); !errors.Is(err, ErrInvalid) {
		t.Errorf("SettleCall() с состоянием active error = %v; want %v", err, ErrInvalid)
	}
}

func TestSaveCallSessionWritesOnlyTheNumberOfTheRunningCall(t *testing.T) {
	// The coordinator learns the number of the session from a poll of the executor while the
	// role runs and puts it into the record of the call at once: a snapshot of the working role
	// needs it. The number is no report: the record keeps its state, its times and its texts,
	// and a number that is in it already stands — the same number again is no error.
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_7", 7, "Седьмая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	call, err := store.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	if err := store.PostCall(ctx, call.ID); err != nil {
		t.Fatalf("PostCall() error = %v", err)
	}
	before, err := store.Call(ctx, call.ID)
	if err != nil {
		t.Fatalf("Call() до номера error = %v", err)
	}
	if err := store.SaveCallSession(ctx, call.ID, "ses_7f3a"); err != nil {
		t.Fatalf("SaveCallSession() error = %v", err)
	}
	want := before
	want.Session = "ses_7f3a"
	if stored, err := store.Call(ctx, call.ID); err != nil || stored != want {
		t.Errorf("Call() после номера = %+v, %v; want та же запись с номером: %+v", stored, err, want)
	}
	// The number is in the record: another one does not replace it, and the same one again is
	// no error — the record stands.
	if err := store.SaveCallSession(ctx, call.ID, "ses_other"); err != nil {
		t.Errorf("SaveCallSession() другим номером error = %v; want nil: записанный номер стоит", err)
	}
	if err := store.SaveCallSession(ctx, call.ID, "ses_7f3a"); err != nil {
		t.Errorf("SaveCallSession() тем же номером error = %v; want nil", err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored != want {
		t.Errorf("Call() после повтора = %+v, %v; want запись без изменений: %+v", stored, err, want)
	}
	if err := store.SaveCallSession(ctx, call.ID+100, "ses_7f3a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SaveCallSession() отсутствующего вызова error = %v; want %v", err, ErrNotFound)
	}

	// A call whose stop is not confirmed keeps its state, its reason and the time of its end:
	// the number does not touch them either. The first call ends, so that the attempt is free.
	ended := want
	ended.State = CallStopped
	if written, err := store.SettleCall(ctx, ended, true); err != nil || !written {
		t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
	}
	unknown, err := store.StartCall(ctx, attempt, "developer", "mark-2")
	if err != nil {
		t.Fatalf("StartCall() второго вызова error = %v", err)
	}
	if err := store.PostCall(ctx, unknown.ID); err != nil {
		t.Fatalf("PostCall() второго вызова error = %v", err)
	}
	unknown.State, unknown.Err = CallUnknown, "остановка не подтверждена: контейнер вызова работает"
	if written, err := store.SettleCall(ctx, unknown, false); err != nil || !written {
		t.Fatalf("SettleCall(unknown) = %t, %v; want записан", written, err)
	}
	if before, err = store.Call(ctx, unknown.ID); err != nil {
		t.Fatalf("Call() до номера второго вызова error = %v", err)
	}
	if err := store.SaveCallSession(ctx, unknown.ID, "ses_7f3b"); err != nil {
		t.Fatalf("SaveCallSession() второго вызова error = %v", err)
	}
	want = before
	want.Session = "ses_7f3b"
	if stored, err := store.Call(ctx, unknown.ID); err != nil || stored != want {
		t.Errorf("Call() после номера = %+v, %v; want неизвестный вызов с причиной и номером: %+v", stored, err, want)
	}
}

func TestSaveCallReportIsWrittenOverTheSessionAndTheReasonOfTheRecord(t *testing.T) {
	// The record of a call may hold the number of its session before the end of the role — a
	// poll of the executor brought it (SaveCallSession) — and the reason of a check that ended
	// the call. Neither is a report of the executor: the report is written over both, as a
	// whole — the time it came, the output and the error are its own —, and the first report
	// stands, whatever comes after it.
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_8", 8, "Восьмая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	start := func(mark string) Call {
		t.Helper()
		call, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", mark)
		if err != nil {
			t.Fatalf("StartCall(%s) error = %v", mark, err)
		}
		return call
	}
	const log = "/var/log/kilo-man/call-131.log"

	// The number of a poll is in the record; the report of the executor comes with the same
	// number and is written as a whole, while the call is active still.
	call := start("mark-1")
	if err := store.SaveCallSession(ctx, call.ID, "ses_7f3a"); err != nil {
		t.Fatalf("SaveCallSession() error = %v", err)
	}
	report := call
	report.Session, report.Output, report.Err = "ses_7f3a", log, ""
	if written, err := store.SaveCallReport(ctx, report); err != nil || !written {
		t.Fatalf("SaveCallReport() поверх номера = %t, %v; want записан", written, err)
	}
	reported, err := store.Call(ctx, call.ID)
	if err != nil || reported.ReportedAt.IsZero() || reported.ReportedAt.Before(call.StartedAt) ||
		reported.Session != "ses_7f3a" || reported.Output != log || reported.Err != "" || reported.State != CallActive {
		t.Errorf("Call() после отчёта = %+v, %v; want активный вызов с отчётом целиком", reported, err)
	}
	// The first report stands: the second one is not written.
	other := report
	other.Output, other.Err = "/other.log", "другой отчёт"
	if written, err := store.SaveCallReport(ctx, other); err != nil || written {
		t.Errorf("SaveCallReport() повторно = %t, %v; want не записан: первый отчёт стоит", written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored != reported {
		t.Errorf("Call() после второго отчёта = %+v, %v; want первый отчёт без изменений", stored, err)
	}
	// The call ends, so that the attempt is free for the next one.
	ended := reported
	ended.State = CallStopped
	if written, err := store.SettleCall(ctx, ended, true); err != nil || !written {
		t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
	}

	// The reason of a check is in the record, and no report: the reason is no report, so the
	// report is written over it, with its text in place of the reason.
	call = start("mark-2")
	settled := call
	settled.State, settled.Err = CallStopped, "контейнер вызова не работает: исполнитель исчез до конца вызова"
	if written, err := store.SettleCall(ctx, settled, false); err != nil || !written {
		t.Fatalf("SettleCall() первым = %t, %v; want записан", written, err)
	}
	report = call
	report.Session, report.Output, report.Err = "ses_done", log, ""
	if written, err := store.SaveCallReport(ctx, report); err != nil || !written {
		t.Errorf("SaveCallReport() поверх причины = %t, %v; want записан", written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored.ReportedAt.IsZero() || stored.State != CallStopped ||
		stored.Session != "ses_done" || stored.Output != log || stored.Err != "" {
		t.Errorf("Call() после отчёта = %+v, %v; want остановленный вызов с отчётом целиком", stored, err)
	}

	// A report with neither a session nor a log is a report as well: the one that comes after
	// it stands back.
	call = start("mark-3")
	report = call
	report.Err = `профиль не предоставляет роль "developer"`
	if written, err := store.SaveCallReport(ctx, report); err != nil || !written {
		t.Fatalf("SaveCallReport() без сессии и журнала = %t, %v; want записан", written, err)
	}
	if reported, err = store.Call(ctx, call.ID); err != nil {
		t.Fatalf("Call() после отчёта error = %v", err)
	}
	later := call
	later.Session, later.Output = "ses_late", log
	if written, err := store.SaveCallReport(ctx, later); err != nil || written {
		t.Errorf("SaveCallReport() после отчёта без сессии и журнала = %t, %v; want не записан: первый отчёт стоит",
			written, err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || stored != reported {
		t.Errorf("Call() после второго отчёта = %+v, %v; want первый отчёт без изменений", stored, err)
	}
}

func TestSettleCallKeepsTheTimeOfTheCheckThatConfirmedTheStop(t *testing.T) {
	// The dispatcher tells a call cut off by a restart from one that failed before the role
	// started by this time and not by the reason: the run that made the call ends the reason of
	// its own failed call with the same confirmation.
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_4", 4, "Четвёртая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	start := func() Call {
		t.Helper()
		call, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", "mark-1")
		if err != nil {
			t.Fatalf("StartCall() error = %v", err)
		}
		return call
	}

	// The run that made the call confirmed the stop itself: no check took part.
	run := start()
	run.State, run.Err = CallStopped, "контейнер вызова не создан; остановка подтверждена: контейнера вызова нет в Docker"
	if written, err := store.SettleCall(ctx, run, false); err != nil || !written {
		t.Fatalf("SettleCall() без сверки = %t, %v; want записан", written, err)
	}
	stored, err := store.Call(ctx, run.ID)
	if err != nil || stored.State != CallStopped || stored.FinishedAt.IsZero() || !stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов без времени сверки", stored, err)
	}
	// The first writer stands: a check that comes afterwards writes neither the state nor its time.
	late := run
	if written, err := store.SettleCall(ctx, late, true); err != nil || written {
		t.Errorf("SettleCall() после подтверждения = %t, %v; want не записан", written, err)
	}
	if stored, err := store.Call(ctx, run.ID); err != nil || !stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want без времени сверки: запись запуска стоит", stored, err)
	}

	// The local mode ends the call by the report of its executor: no check confirmed anything.
	local := start()
	local.State, local.Session, local.Err = CallStopped, "ses_local", ""
	if err := store.FinishCall(ctx, local); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if stored, err := store.Call(ctx, local.ID); err != nil || stored.State != CallStopped ||
		!stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want остановленный вызов без времени сверки", stored, err)
	}

	// A check that did not confirm the stop leaves the call without the time; the check that
	// confirms it later keeps the time with the end, and every way to the call reads it.
	waiting := start()
	waiting.State, waiting.Err = CallUnknown, "остановка не подтверждена: контейнер вызова работает"
	if written, err := store.SettleCall(ctx, waiting, true); err != nil || !written {
		t.Fatalf("SettleCall(unknown) = %t, %v; want записан", written, err)
	}
	if stored, err := store.Call(ctx, waiting.ID); err != nil || stored.State != CallUnknown ||
		!stored.StopCheckedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want неизвестный вызов без времени сверки", stored, err)
	}
	waiting.State, waiting.Err = CallStopped, "исполнитель не знает вызова; остановка подтверждена: контейнер не работает"
	if written, err := store.SettleCall(ctx, waiting, true); err != nil || !written {
		t.Fatalf("SettleCall(stopped) = %t, %v; want записан", written, err)
	}
	confirmed, err := store.Call(ctx, waiting.ID)
	if err != nil || confirmed.StopCheckedAt.IsZero() || confirmed.StopCheckedAt.Before(waiting.StartedAt) ||
		!confirmed.StopCheckedAt.Equal(confirmed.FinishedAt) {
		t.Errorf("Call() = %+v, %v; want время сверки с концом вызова, не раньше его начала", confirmed, err)
	}
	lost, err := store.UnjournaledCall(ctx, reserved.Attempt.ID, "developer")
	if err != nil || lost.ID != waiting.ID || !lost.StopCheckedAt.Equal(confirmed.StopCheckedAt) {
		t.Errorf("UnjournaledCall() = %+v, %v; want вызов сверки %d со временем сверки", lost, err, waiting.ID)
	}
	calls, err := store.Calls(ctx, reserved.Attempt.ID, "developer")
	if err != nil || len(calls) != 3 || !calls[0].StopCheckedAt.IsZero() || !calls[1].StopCheckedAt.IsZero() ||
		!calls[2].StopCheckedAt.Equal(confirmed.StopCheckedAt) {
		t.Errorf("Calls() = %+v, %v; want время сверки только у вызова %d", calls, err, waiting.ID)
	}
	every, err := store.AttemptCalls(ctx, reserved.Attempt.ID)
	if err != nil || len(every) != 3 || !every[2].StopCheckedAt.Equal(confirmed.StopCheckedAt) {
		t.Errorf("AttemptCalls() = %+v, %v; want время сверки у вызова %d", every, err, waiting.ID)
	}
}

func TestPostCallKeepsTheTimeTheCallReachedTheExecutor(t *testing.T) {
	// The dispatcher tells a first call that failed before the role started from one that may
	// have worked by this time: a call without it never reached its executor, so the role could
	// not start, whatever confirmed the stop.
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_5", 5, "Пятая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	call, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	stored, err := store.Call(ctx, call.ID)
	if err != nil || !stored.PostedAt.IsZero() {
		t.Errorf("Call() до передачи = %+v, %v; want без времени передачи", stored, err)
	}
	if err := store.PostCall(ctx, call.ID); err != nil {
		t.Fatalf("PostCall() error = %v", err)
	}
	posted, err := store.Call(ctx, call.ID)
	if err != nil || posted.PostedAt.IsZero() || posted.PostedAt.Before(call.StartedAt) || posted.State != CallActive {
		t.Errorf("Call() = %+v, %v; want активный вызов со временем передачи не раньше начала", posted, err)
	}
	// The time is written once, and nothing else of the record changes.
	if err := store.PostCall(ctx, call.ID); err != nil {
		t.Errorf("PostCall() повторно error = %v", err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || !stored.PostedAt.Equal(posted.PostedAt) {
		t.Errorf("Call() после повторной передачи = %+v, %v; want прежнее время передачи", stored, err)
	}
	// The end of the call does not touch the time, whatever confirms the stop.
	ended := posted
	ended.State, ended.Err = CallStopped, "исполнитель не знает вызова"
	if written, err := store.SettleCall(ctx, ended, true); err != nil || !written {
		t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
	}
	calls, err := store.Calls(ctx, reserved.Attempt.ID, "developer")
	if err != nil || len(calls) != 1 || !calls[0].PostedAt.Equal(posted.PostedAt) || calls[0].StopCheckedAt.IsZero() {
		t.Errorf("Calls() = %+v, %v; want время передачи и время сверки у одного вызова", calls, err)
	}
	if err := store.PostCall(ctx, call.ID+100); !errors.Is(err, ErrNotFound) {
		t.Errorf("PostCall() отсутствующего вызова error = %v; want %v", err, ErrNotFound)
	}
}

func TestSaveCallReportKeepsTheTimeTheExecutorToldTheEnd(t *testing.T) {
	// The dispatcher tells a call whose executor told how it ended from one whose executor never
	// did by this time. A report with neither a session nor a log counts as well.
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_6", 6, "Шестая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	call, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	if stored, err := store.Call(ctx, call.ID); err != nil || !stored.ReportedAt.IsZero() {
		t.Errorf("Call() до отчёта = %+v, %v; want без времени отчёта", stored, err)
	}
	told := call
	told.Err = `профиль не предоставляет роль "developer"`
	if written, err := store.SaveCallReport(ctx, told); err != nil || !written {
		t.Fatalf("SaveCallReport() = %t, %v; want записан", written, err)
	}
	stored, err := store.Call(ctx, call.ID)
	if err != nil || stored.ReportedAt.IsZero() || stored.ReportedAt.Before(call.StartedAt) || stored.State != CallActive ||
		stored.Session != "" || stored.Err != told.Err {
		t.Errorf("Call() = %+v, %v; want активный вызов с причиной отчёта и временем отчёта не раньше начала", stored, err)
	}
	// The end of the call does not touch the time of the report, whoever confirms the stop.
	ended := stored
	ended.State = CallStopped
	if written, err := store.SettleCall(ctx, ended, true); err != nil || !written {
		t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
	}
	calls, err := store.Calls(ctx, reserved.Attempt.ID, "developer")
	if err != nil || len(calls) != 1 || !calls[0].ReportedAt.Equal(stored.ReportedAt) || calls[0].StopCheckedAt.IsZero() {
		t.Errorf("Calls() = %+v, %v; want время отчёта на месте и время сверки", calls, err)
	}

	// The local mode ends the call by FinishCall: no executor told anything.
	local, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", "mark-2")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	local.State, local.Err = CallStopped, "подготовка worktree не удалась"
	if err := store.FinishCall(ctx, local); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if stored, err := store.Call(ctx, local.ID); err != nil || !stored.ReportedAt.IsZero() {
		t.Errorf("Call() = %+v, %v; want без времени отчёта: в локальном режиме исполнителя нет", stored, err)
	}
}

// TestStoreNamesThePathItWasOpenedBy covers Path: the store gives back the path it was opened
// by, as it was given. The settings of the installation live in the directory of the database,
// and a reader of a policy that holds nothing but the store finds the file of the defaults by it.
func TestStoreNamesThePathItWasOpenedBy(t *testing.T) {
	store, path := open(t)
	if store.Path() != path {
		t.Errorf("Path() = %q; want %q", store.Path(), path)
	}
	readonly, err := OpenReadonly(path)
	if err != nil {
		t.Fatalf("OpenReadonly() error = %v", err)
	}
	defer readonly.Close()
	if readonly.Path() != path {
		t.Errorf("Path() базы, открытой только для чтения, = %q; want %q", readonly.Path(), path)
	}
}
