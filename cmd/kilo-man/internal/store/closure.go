package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// closureSchema is created by migration 6: the closing of the issue of an attempt after its
// result was confirmed in the working branch — when the result was fixed, whether the
// coordinator asked GitHub to close the issue, and the event of GitHub that confirmed the
// closing.
const closureSchema = `
CREATE TABLE IF NOT EXISTS issue_closures (
	attempt_id INTEGER PRIMARY KEY REFERENCES attempts(id),
	merge_sha  TEXT NOT NULL,
	result_at  TEXT NOT NULL,
	asked_at   TEXT NOT NULL DEFAULT '',
	event_id   TEXT NOT NULL DEFAULT '',
	closed_at  TEXT NOT NULL DEFAULT '',
	closed_by  TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);
`

// IssueClosure is the state of the closing of the issue of an attempt. MergeSHA is the commit of
// the merge the result was confirmed on, and ResultAt the moment the result was fixed: the time
// GitHub names for the completion of the required checks of the push to the working branch on
// that commit, or the time of the coordinator when GitHub named none. A closing counts only
// after it. AskedAt is the time the coordinator recorded that it was about to ask GitHub to
// close the issue, zero while it never asked — then the issue is closed by a human. EventID,
// ClosedAt and ClosedBy name the event of GitHub that confirmed the closing: the event comes
// after the result, and they are empty until the closing is confirmed; ClosedBy is empty when
// the account that closed the issue is gone.
type IssueClosure struct {
	AttemptID int64
	MergeSHA  string
	ResultAt  time.Time
	AskedAt   time.Time
	EventID   string
	ClosedAt  time.Time
	ClosedBy  string
	UpdatedAt time.Time
}

// closureColumns are the columns of the record in the order scanClosure reads them.
const closureColumns = `attempt_id, merge_sha, result_at, asked_at, event_id, closed_at, closed_by, updated_at`

// ResultConfirmed stores that the result of the attempt is confirmed on the commit of the merge
// at the moment resultAt, and starts the closing of its issue anew: whatever an earlier result
// of the attempt kept — a request of the coordinator, the event that confirmed a closing — is
// replaced, since it belongs to a result nobody stands on any more.
func (s *Store) ResultConfirmed(ctx context.Context, attemptID int64, merge string, resultAt time.Time) error {
	if attemptID < 1 || merge == "" || resultAt.IsZero() {
		return fmt.Errorf("%w: подтверждение результата должно называть попытку, коммит мержа и время, получено %d, %q, %v",
			ErrInvalid, attemptID, merge, resultAt)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO issue_closures (attempt_id, merge_sha, result_at, asked_at, event_id,
		closed_at, closed_by, updated_at)
		VALUES (?, ?, ?, '', '', '', '', ?)
		ON CONFLICT (attempt_id) DO UPDATE SET merge_sha = excluded.merge_sha, result_at = excluded.result_at,
		asked_at = '', event_id = '', closed_at = '', closed_by = '', updated_at = excluded.updated_at`,
		attemptID, merge, formatTime(resultAt), formatTime(now())); err != nil {
		return fmt.Errorf("подтверждение результата попытки %d: %w", attemptID, err)
	}
	return nil
}

// ClosingAsked records that the coordinator is about to ask GitHub to close the issue of the
// attempt. The time is written once: a closing that was asked for already stands as it is.
func (s *Store) ClosingAsked(ctx context.Context, attemptID int64, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("%w: время запроса закрытия должно быть заполнено", ErrInvalid)
	}
	return s.marked(ctx, attemptID, `UPDATE issue_closures SET asked_at = ?, updated_at = ? WHERE attempt_id = ? AND asked_at = ''`,
		formatTime(at), formatTime(now()), attemptID)
}

// ClosingConfirmed records the event of GitHub that confirmed the closing of the issue of the
// attempt: its identity, its time and the account that closed the issue — empty when the
// account is gone. A record that names the same event already stands as it is.
func (s *Store) ClosingConfirmed(ctx context.Context, attemptID int64, eventID string, at time.Time, by string) error {
	if eventID == "" || at.IsZero() {
		return fmt.Errorf("%w: подтверждение закрытия должно называть событие и его время, получено %q и %v",
			ErrInvalid, eventID, at)
	}
	return s.marked(ctx, attemptID, `UPDATE issue_closures SET event_id = ?, closed_at = ?, closed_by = ?, updated_at = ?
		WHERE attempt_id = ? AND event_id <> ?`, eventID, formatTime(at), by, formatTime(now()), attemptID, eventID)
}

// marked writes the change of the record of the closing of the attempt. Nothing written means
// the record says so already, or the result of the attempt was never confirmed: the latter is
// ErrNotFound.
func (s *Store) marked(ctx context.Context, attemptID int64, query string, args ...any) error {
	updated, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("запись закрытия issue попытки %d: %w", attemptID, err)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return fmt.Errorf("запись закрытия issue попытки %d: %w", attemptID, err)
	}
	if count == 0 {
		if _, err := s.Closure(ctx, attemptID); err != nil {
			return err
		}
	}
	return nil
}

// Closure returns the record of the closing of the issue of the attempt, or ErrNotFound while
// the result of the attempt was not confirmed.
func (s *Store) Closure(ctx context.Context, attemptID int64) (IssueClosure, error) {
	closure, err := scanClosure(s.db.QueryRowContext(ctx, `SELECT `+closureColumns+` FROM issue_closures
		WHERE attempt_id = ?`, attemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return IssueClosure{}, fmt.Errorf("попытка %d: закрытие issue: %w", attemptID, ErrNotFound)
	}
	if err != nil {
		return IssueClosure{}, fmt.Errorf("чтение закрытия issue попытки %d: %w", attemptID, err)
	}
	return closure, nil
}

func scanClosure(row scanner) (IssueClosure, error) {
	var closure IssueClosure
	var result, asked, event, closed, updated string
	if err := row.Scan(&closure.AttemptID, &closure.MergeSHA, &result, &asked, &event, &closed, &closure.ClosedBy,
		&updated); err != nil {
		return IssueClosure{}, err
	}
	for _, part := range []struct {
		text string
		to   *time.Time
	}{{result, &closure.ResultAt}, {asked, &closure.AskedAt}, {closed, &closure.ClosedAt}, {updated, &closure.UpdatedAt}} {
		if part.text == "" {
			continue
		}
		at, err := parseTime(part.text)
		if err != nil {
			return IssueClosure{}, fmt.Errorf("время %q записи закрытия issue попытки %d: %w", part.text, closure.AttemptID, err)
		}
		*part.to = at
	}
	closure.EventID = event
	return closure, nil
}
