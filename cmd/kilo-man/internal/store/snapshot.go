package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// snapshotSchema keeps the local diff of the worktree of an attempt at the stop of a call of
// the developer that ended without a pull request. A database of a former schema gets the
// table when the coordinator opens it; a connection for reading only reports the database as
// one of a former schema until then.
const snapshotSchema = `
CREATE TABLE IF NOT EXISTS snapshots (
	attempt_id INTEGER PRIMARY KEY REFERENCES attempts(id),
	call_id    INTEGER NOT NULL REFERENCES calls(id),
	branch     TEXT NOT NULL,
	head       TEXT NOT NULL,
	diff       TEXT NOT NULL,
	note       TEXT NOT NULL DEFAULT '',
	taken_at   TEXT NOT NULL
);
`

// Snapshot is the state of the worktree of the attempt at the stop of a call of the developer:
// the branch as git names it, the commit the worktree stands on and the uncommitted changes as
// git reports them. Note says why the diff is absent when the executor could not read it. An
// attempt keeps one snapshot: the stop of its call that made it wait for the pull request.
type Snapshot struct {
	AttemptID int64
	CallID    int64
	Branch    string
	Head      string
	Diff      string
	Note      string
	TakenAt   time.Time
}

// SaveSnapshot stores the snapshot of the worktree of the attempt, or replaces the former one.
func (s *Store) SaveSnapshot(ctx context.Context, snapshot Snapshot) error {
	if snapshot.AttemptID < 1 || snapshot.CallID < 1 {
		return fmt.Errorf("%w: снимок должен называть попытку и вызов, получены %d и %d",
			ErrInvalid, snapshot.AttemptID, snapshot.CallID)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO snapshots (attempt_id, call_id, branch, head, diff, note, taken_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (attempt_id) DO UPDATE SET call_id = excluded.call_id, branch = excluded.branch,
			head = excluded.head, diff = excluded.diff, note = excluded.note, taken_at = excluded.taken_at`,
		snapshot.AttemptID, snapshot.CallID, snapshot.Branch, snapshot.Head, snapshot.Diff, snapshot.Note,
		formatTime(now())); err != nil {
		return fmt.Errorf("сохранение снимка попытки %d: %w", snapshot.AttemptID, err)
	}
	return nil
}

// Snapshot returns the snapshot of the worktree of the attempt, or ErrNotFound when it has none.
func (s *Store) Snapshot(ctx context.Context, attemptID int64) (Snapshot, error) {
	var snapshot Snapshot
	var taken string
	err := s.db.QueryRowContext(ctx, `SELECT attempt_id, call_id, branch, head, diff, note, taken_at
		FROM snapshots WHERE attempt_id = ?`, attemptID).
		Scan(&snapshot.AttemptID, &snapshot.CallID, &snapshot.Branch, &snapshot.Head, &snapshot.Diff,
			&snapshot.Note, &taken)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("чтение снимка попытки %d: %w", attemptID, err)
	}
	snapshot.TakenAt, err = parseTime(taken)
	return snapshot, err
}
