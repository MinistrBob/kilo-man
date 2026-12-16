package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// retrySchema is created by migration 4: the repeats of the action of an attempt that failed
// because GitHub was unavailable — how many failures are counted of the limit, when the next
// repeat is due and what failed last.
const retrySchema = `
CREATE TABLE IF NOT EXISTS retries (
	attempt_id  INTEGER PRIMARY KEY REFERENCES attempts(id),
	spent       INTEGER NOT NULL,
	repeats     INTEGER NOT NULL,
	due_at      TEXT NOT NULL,
	cause       TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);
`

// Retry is the count of the repeats of the action of an attempt that failed because GitHub was
// unavailable. Spent is how many failures are counted of the limit Repeats — the repeats left
// are Repeats minus Spent —, DueAt the moment the next repeat is due, and Cause what failed
// last. The record stands until an action of the attempt succeeds: the count and the term
// survive a restart of the coordinator, and a poll that finds the term not come spends nothing.
type Retry struct {
	AttemptID int64
	Spent     int
	Repeats   int
	DueAt     time.Time
	Cause     string
	UpdatedAt time.Time
}

// SaveRetry stores the count of the attempt or replaces its record: the last count stands with
// its time.
func (s *Store) SaveRetry(ctx context.Context, r Retry) error {
	if r.AttemptID < 1 || r.Repeats < 1 || r.Spent < 0 || r.Spent > r.Repeats || r.Cause == "" || r.DueAt.IsZero() {
		return fmt.Errorf("%w: повтор должен называть попытку, предел не меньше потраченного, причину и срок, получено %+v",
			ErrInvalid, r)
	}
	var attempts int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM attempts WHERE id = ?`, r.AttemptID).Scan(&attempts); err != nil {
		return fmt.Errorf("сохранение повторов попытки %d: %w", r.AttemptID, err)
	}
	if attempts == 0 {
		return fmt.Errorf("попытка %d: %w", r.AttemptID, ErrNotFound)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO retries (attempt_id, spent, repeats, due_at, cause, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (attempt_id) DO UPDATE SET spent = excluded.spent, repeats = excluded.repeats,
			due_at = excluded.due_at, cause = excluded.cause, updated_at = excluded.updated_at`,
		r.AttemptID, r.Spent, r.Repeats, formatTime(r.DueAt), r.Cause, formatTime(now())); err != nil {
		return fmt.Errorf("сохранение повторов попытки %d: %w", r.AttemptID, err)
	}
	return nil
}

// Retry returns the count of the repeats of the attempt, or ErrNotFound when no action of it
// failed.
func (s *Store) Retry(ctx context.Context, attemptID int64) (Retry, error) {
	var r Retry
	var due, updated string
	err := s.db.QueryRowContext(ctx, `SELECT attempt_id, spent, repeats, due_at, cause, updated_at
		FROM retries WHERE attempt_id = ?`, attemptID).
		Scan(&r.AttemptID, &r.Spent, &r.Repeats, &due, &r.Cause, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Retry{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if err != nil {
		return Retry{}, fmt.Errorf("чтение повторов попытки %d: %w", attemptID, err)
	}
	if r.DueAt, err = parseTime(due); err != nil {
		return Retry{}, fmt.Errorf("чтение повторов попытки %d: %w", attemptID, err)
	}
	r.UpdatedAt, err = parseTime(updated)
	return r, err
}

// ClearRetry drops the count of the repeats of the attempt: an action of it succeeded, and the
// next failure starts the count anew. An attempt without a count changes nothing.
func (s *Store) ClearRetry(ctx context.Context, attemptID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM retries WHERE attempt_id = ?`, attemptID); err != nil {
		return fmt.Errorf("очистка повторов попытки %d: %w", attemptID, err)
	}
	return nil
}
