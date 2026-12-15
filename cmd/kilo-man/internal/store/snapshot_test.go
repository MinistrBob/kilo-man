package store

import (
	"context"
	"errors"
	"testing"
)

func TestSnapshotKeepsTheLocalDiffWithTheAttempt(t *testing.T) {
	// Снимок связывает попытку, вызов developer, ветку, коммит и незакоммиченные правки; у
	// попытки один снимок — повторная запись заменяет прежний, а не добавляет второй.
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_57", 57, "Остановленный developer"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	call, err := store.StartCall(ctx, reserved.Attempt.ID, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	if _, err := store.Snapshot(ctx, reserved.Attempt.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Snapshot() до записи error = %v; want %v", err, ErrNotFound)
	}

	first := Snapshot{AttemptID: reserved.Attempt.ID, CallID: call.ID, Branch: "feature/57-x",
		Head: "aaaa0000", Diff: "+новая строка\n"}
	if err := store.SaveSnapshot(ctx, first); err != nil {
		t.Fatalf("SaveSnapshot() error = %v", err)
	}
	kept, err := store.Snapshot(ctx, reserved.Attempt.ID)
	if err != nil || kept.AttemptID != first.AttemptID || kept.CallID != first.CallID ||
		kept.Branch != first.Branch || kept.Head != first.Head || kept.Diff != first.Diff ||
		kept.Note != "" || kept.TakenAt.IsZero() {
		t.Errorf("Snapshot() = %+v, %v; want %+v со временем снимка", kept, err, first)
	}

	// Снимок, в котором диффа нет, называет причину; повторная запись заменяет прежнюю.
	second := Snapshot{AttemptID: reserved.Attempt.ID, CallID: call.ID, Branch: "feature/57-x",
		Note: "локальный дифф не получен: worktree задачи недоступен"}
	if err := store.SaveSnapshot(ctx, second); err != nil {
		t.Fatalf("SaveSnapshot() повторно error = %v", err)
	}
	kept, err = store.Snapshot(ctx, reserved.Attempt.ID)
	if err != nil || kept.Diff != "" || kept.Note != second.Note || kept.TakenAt.Before(first.TakenAt) {
		t.Errorf("Snapshot() после замены = %+v, %v; want без диффа и с причиной %q", kept, err, second.Note)
	}
	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM snapshots WHERE attempt_id = ?`,
		reserved.Attempt.ID).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("снимков у попытки = %d, %v; want 1", rows, err)
	}
	for _, bad := range []Snapshot{{CallID: call.ID}, {AttemptID: reserved.Attempt.ID}} {
		if err := store.SaveSnapshot(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("SaveSnapshot(%+v) error = %v; want %v", bad, err, ErrInvalid)
		}
	}
}
