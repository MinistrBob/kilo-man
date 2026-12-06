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
