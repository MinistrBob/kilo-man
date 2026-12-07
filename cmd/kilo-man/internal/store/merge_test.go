package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

const (
	prHead   = "bbbb000000000000000000000000000000000000"
	mergedAs = "dddd4444444444444444444444444444444444" // the commit GitHub named as the result of the merge
)

func TestMergedKeepsTheCommitOfTheMergeApartFromTheHead(t *testing.T) {
	store, path := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_14", 14, "Мерж"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	if _, err := store.SetStage(ctx, attempt, StageReviewed, "reviewer: PASS на "+prHead, prHead, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewed) error = %v", err)
	}
	if confirmed, err := store.Confirmed(ctx, reserved.Task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() до мержа = %v, %v; want false", confirmed, err)
	}

	// Мерж подтверждён: коммит результата сохранён отдельно от HEAD PR, ожидание CI записано.
	const wait = "Ожидание CI в develop на " + mergedAs
	entry, err := store.Merged(ctx, attempt, mergedAs, StageTargetCI, wait, prHead)
	if err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if entry.ID == 0 || entry.AttemptID != attempt || entry.Stage != StageTargetCI || entry.Reason != wait ||
		entry.SHA != prHead || entry.CallID != 0 || entry.Role != "" || entry.Kind != "" || entry.CreatedAt.IsZero() {
		t.Errorf("Merged() = %+v; want запись ожидания CI целевой ветки на HEAD PR %s", entry, prHead)
	}
	current, err := store.ActiveAttempt(ctx, reserved.Task.ID)
	if err != nil || current.Stage != StageTargetCI || current.Reason != wait || current.SHA != prHead ||
		current.MergeSHA != mergedAs {
		t.Errorf("ActiveAttempt() = %+v, %v; want %s на HEAD %s с коммитом мержа %s",
			current, err, StageTargetCI, prHead, mergedAs)
	}
	if confirmed, err := store.Confirmed(ctx, reserved.Task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() в ожидании CI целевой ветки = %v, %v; want false: результат ещё не подтверждён", confirmed, err)
	}

	// Последующие переходы оставляют коммит мержа на месте.
	failed := "CI целевой ветки на " + mergedAs + " не прошёл"
	if _, err := store.SetStage(ctx, attempt, StageNeedsHuman, failed, prHead, 0, ""); err != nil {
		t.Fatalf("SetStage(needs-human) error = %v", err)
	}
	if current, err = store.ActiveAttempt(ctx, reserved.Task.ID); err != nil || current.Stage != StageNeedsHuman ||
		current.MergeSHA != mergedAs {
		t.Errorf("ActiveAttempt() в needs-human = %+v, %v; want прежний коммит мержа %s", current, err, mergedAs)
	}
	if confirmed, err := store.Confirmed(ctx, reserved.Task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() после сбоя CI целевой ветки = %v, %v; want false", confirmed, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer reopened.Close()
	if current, err = reopened.ActiveAttempt(ctx, reserved.Task.ID); err != nil || current.MergeSHA != mergedAs ||
		current.SHA != prHead {
		t.Errorf("ActiveAttempt() после повторного открытия = %+v, %v; want HEAD %s и коммит мержа %s",
			current, err, prHead, mergedAs)
	}
	if confirmed, err := reopened.Confirmed(ctx, reserved.Task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() после повторного открытия = %v, %v; want false", confirmed, err)
	}

	// Только успех CI целевой ветки подтверждает результат задачи.
	if _, err := reopened.SetStage(ctx, attempt, StageDone, "CI целевой ветки на "+mergedAs+" успешен", prHead, 0, ""); err != nil {
		t.Fatalf("SetStage(done) error = %v", err)
	}
	if confirmed, err := reopened.Confirmed(ctx, reserved.Task.ID); err != nil || !confirmed {
		t.Errorf("Confirmed() в done = %v, %v; want true", confirmed, err)
	}
	events, err := reopened.Events(ctx, attempt)
	if err != nil || len(events) != 4 || events[1].Stage != StageTargetCI || events[1].Reason != wait ||
		events[3].Stage != StageDone {
		t.Errorf("Events() = %+v, %v; want reviewed, target-ci, needs-human и done", events, err)
	}

	// Без коммита результата и для чужой попытки мерж не записывается.
	for _, tc := range []struct {
		name    string
		attempt int64
		merge   string
		wantErr error
	}{
		{name: "commit of the merge missing", attempt: attempt, merge: "", wantErr: ErrInvalid},
		{name: "unknown attempt", attempt: attempt + 99, merge: mergedAs, wantErr: ErrNotFound},
	} {
		if got, err := reopened.Merged(ctx, tc.attempt, tc.merge, StageTargetCI, wait, prHead); !errors.Is(err, tc.wantErr) ||
			got != (Event{}) {
			t.Errorf("Merged(%s) = %+v, %v; want пустая запись и %v", tc.name, got, err, tc.wantErr)
		}
	}
	if confirmed, err := reopened.Confirmed(ctx, reserved.Task.ID+99); err != nil || confirmed {
		t.Errorf("Confirmed() задачи без попытки = %v, %v; want false без ошибки", confirmed, err)
	}
}

func TestDatabaseBeforeMergeOpensWithTheCommitOfTheMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	former, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open former database: %v", err)
	}
	stamp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := former.Exec(formerRecoverySchema); err != nil {
		t.Fatalf("create former schema: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO tasks (id, repo_id, issue_id, number, title, body, url, created_at, updated_at)
			VALUES (1, 'R_kgDOB', 'I_kwD', 14, 'Мерж', 'Тело', 'https://github.com/example/tp/issues/14', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO attempts (id, task_id, state, created_at, stage, reason, sha)
			VALUES (1, 1, 'active', '` + stamp + `', 'reviewed', 'reviewer: PASS на ` + prHead + `', '` + prHead + `')`,
	} {
		if _, err := former.Exec(statement); err != nil {
			t.Fatalf("former %q: %v", statement, err)
		}
	}
	if err := former.Close(); err != nil {
		t.Fatalf("close former database: %v", err)
	}

	// Обновление: прежняя попытка читается без коммита мержа, а новый мерж в неё записывается.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() прежней базы error = %v", err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	attempt, err := store.ActiveAttempt(ctx, 1)
	if err != nil || attempt.Stage != StageReviewed || attempt.SHA != prHead || attempt.MergeSHA != "" {
		t.Errorf("ActiveAttempt() после обновления = %+v, %v; want reviewed на %s без коммита мержа", attempt, err, prHead)
	}
	if confirmed, err := store.Confirmed(ctx, 1); err != nil || confirmed {
		t.Errorf("Confirmed() после обновления = %v, %v; want false", confirmed, err)
	}
	if _, err := store.Merged(ctx, 1, mergedAs, StageTargetCI, "Ожидание CI в develop", prHead); err != nil {
		t.Fatalf("Merged() после обновления error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer reopened.Close()
	if attempt, err = reopened.ActiveAttempt(ctx, 1); err != nil || attempt.MergeSHA != mergedAs || attempt.SHA != prHead {
		t.Errorf("ActiveAttempt() после повторного открытия = %+v, %v; want HEAD %s и коммит мержа %s",
			attempt, err, prHead, mergedAs)
	}
}
