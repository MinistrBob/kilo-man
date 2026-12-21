package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrStepTaken means another process of the coordinator holds the right to act on the attempt:
// its term has not run out, so the caller performs no step.
var ErrStepTaken = errors.New("право на шаг попытки принадлежит другому процессу КМ")

// stepSchema keeps the exclusive right of one process of the coordinator to act on an attempt.
// A row lives while its holder works; the term lets the next holder take the right over when
// the former one died without releasing it.
const stepSchema = `
CREATE TABLE IF NOT EXISTS step_holds (
	attempt_id  INTEGER PRIMARY KEY REFERENCES attempts(id),
	owner       TEXT NOT NULL,
	taken_at    TEXT NOT NULL,
	expires_at  TEXT NOT NULL
);
`

// StepHold is the exclusive right of the process owner to act on the attempt, from TakenAt
// until ExpiresAt.
type StepHold struct {
	AttemptID int64
	Owner     string
	TakenAt   time.Time
	ExpiresAt time.Time
}

// TakeStep gives the owner the exclusive right to act on the attempt until the term runs out.
// The same owner takes the right again to prolong it. Another owner gets the right only when
// the term of the former one has run out — the former holder then died without releasing it —,
// and takenOver says so: the new holder checks the result of the former step before it repeats
// anything. While another owner holds the right within its term the answer is ErrStepTaken and
// nothing changes. The check and the change sit in one transaction, so two processes that ask
// at the same time get one holder.
func (s *Store) TakeStep(ctx context.Context, attemptID int64, owner string, term time.Duration) (StepHold, bool, error) {
	if attemptID < 1 {
		return StepHold{}, false, fmt.Errorf("%w: идентификатор попытки должен быть положительным, получен %d", ErrInvalid, attemptID)
	}
	if owner == "" {
		return StepHold{}, false, fmt.Errorf("%w: владелец права на шаг должен быть назван", ErrInvalid)
	}
	if term < time.Millisecond {
		return StepHold{}, false, fmt.Errorf("%w: срок права на шаг должен быть не меньше миллисекунды, получен %s", ErrInvalid, term)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StepHold{}, false, fmt.Errorf("право на шаг: %w", err)
	}
	defer tx.Rollback()
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM attempts WHERE id = ?`, attemptID).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return StepHold{}, false, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
		}
		return StepHold{}, false, fmt.Errorf("право на шаг: %w", err)
	}
	now := s.now()
	var former, expires string
	takenOver := false
	err = tx.QueryRowContext(ctx, `SELECT owner, expires_at FROM step_holds WHERE attempt_id = ?`, attemptID).
		Scan(&former, &expires)
	switch {
	case err == nil:
		end, err := parseTime(expires)
		if err != nil {
			return StepHold{}, false, fmt.Errorf("право на шаг: %w", err)
		}
		if former != owner {
			if end.After(now) {
				return StepHold{}, false, fmt.Errorf("попытка %d: %w: процесс %s взял его до %s", attemptID, ErrStepTaken,
					former, end.UTC().Format(time.RFC3339))
			}
			// The term of the former holder ran out: it died with the step unfinished.
			takenOver = true
		}
	case !errors.Is(err, sql.ErrNoRows):
		return StepHold{}, false, fmt.Errorf("право на шаг: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO step_holds (attempt_id, owner, taken_at, expires_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (attempt_id) DO UPDATE SET owner = excluded.owner, taken_at = excluded.taken_at,
		expires_at = excluded.expires_at`, attemptID, owner, formatTime(now), formatTime(now.Add(term))); err != nil {
		return StepHold{}, false, fmt.Errorf("право на шаг: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return StepHold{}, false, fmt.Errorf("право на шаг: %w", err)
	}
	return StepHold{AttemptID: attemptID, Owner: owner, TakenAt: now, ExpiresAt: now.Add(term)}, takenOver, nil
}

// ReleaseStep frees the right of the owner on the attempt. The right of another owner stays as
// it is, and ErrNotFound means the attempt holds no right.
func (s *Store) ReleaseStep(ctx context.Context, attemptID int64, owner string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("освобождение права на шаг: %w", err)
	}
	defer tx.Rollback()
	freed, err := tx.ExecContext(ctx, `DELETE FROM step_holds WHERE attempt_id = ? AND owner = ?`, attemptID, owner)
	if err != nil {
		return fmt.Errorf("освобождение права на шаг: %w", err)
	}
	if count, err := freed.RowsAffected(); err != nil {
		return fmt.Errorf("освобождение права на шаг: %w", err)
	} else if count == 0 {
		return fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("освобождение права на шаг: %w", err)
	}
	return nil
}

// StepHold returns who holds the right to act on the attempt and until when, or ErrNotFound
// when nobody does.
func (s *Store) StepHold(ctx context.Context, attemptID int64) (StepHold, error) {
	var owner, taken, expires string
	if err := s.db.QueryRowContext(ctx,
		`SELECT owner, taken_at, expires_at FROM step_holds WHERE attempt_id = ?`, attemptID).
		Scan(&owner, &taken, &expires); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return StepHold{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
		}
		return StepHold{}, fmt.Errorf("чтение права на шаг: %w", err)
	}
	from, err := parseTime(taken)
	if err != nil {
		return StepHold{}, fmt.Errorf("чтение права на шаг: %w", err)
	}
	until, err := parseTime(expires)
	if err != nil {
		return StepHold{}, fmt.Errorf("чтение права на шаг: %w", err)
	}
	return StepHold{AttemptID: attemptID, Owner: owner, TakenAt: from, ExpiresAt: until}, nil
}

// StepHolds lists the rights every attempt holds now, in the order of the attempts. The service
// reads them at its start to tell the attempts whose step a former process left unfinished.
func (s *Store) StepHolds(ctx context.Context) ([]StepHold, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id, owner, taken_at, expires_at FROM step_holds
		ORDER BY attempt_id`)
	if err != nil {
		return nil, fmt.Errorf("чтение прав на шаг: %w", err)
	}
	defer rows.Close()
	var holds []StepHold
	for rows.Next() {
		var attemptID int64
		var owner, taken, expires string
		if err := rows.Scan(&attemptID, &owner, &taken, &expires); err != nil {
			return nil, fmt.Errorf("чтение прав на шаг: %w", err)
		}
		from, err := parseTime(taken)
		if err != nil {
			return nil, fmt.Errorf("чтение прав на шаг: %w", err)
		}
		until, err := parseTime(expires)
		if err != nil {
			return nil, fmt.Errorf("чтение прав на шаг: %w", err)
		}
		holds = append(holds, StepHold{AttemptID: attemptID, Owner: owner, TakenAt: from, ExpiresAt: until})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение прав на шаг: %w", err)
	}
	return holds, nil
}
