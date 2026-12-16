package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// inputSchema is created by migration 2: the inputs of the poll of the ready label, one for
// an issue and a label of a project, with the decision of the last poll of that input.
const inputSchema = `
CREATE TABLE IF NOT EXISTS inputs (
	repo_id    TEXT NOT NULL,
	issue_id   TEXT NOT NULL,
	number     INTEGER NOT NULL,
	label      TEXT NOT NULL,
	state      TEXT NOT NULL,
	reason     TEXT NOT NULL,
	revision   TEXT NOT NULL,
	event_id   TEXT NOT NULL,
	event_at   TEXT NOT NULL,
	actor      TEXT NOT NULL,
	attempt_id INTEGER,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (repo_id, issue_id, label)
);
`

// States of an input of the poll: what the last poll did with the issue.
const (
	// InputReserved means the poll reserved the task and the attempt.
	InputReserved = "reserved"
	// InputBlocked means the issue was not issued and nothing was started: the cause is kept.
	InputBlocked = "blocked"
	// InputCancelled means the label was taken off before the reserve and the start was
	// cancelled: the cause is kept.
	InputCancelled = "cancelled"
)

// Input is one issue with the ready label of a project as the poll saw it last. State is one
// of InputReserved, InputBlocked and InputCancelled, Reason the cause of the decision — empty
// for a reserve —, Revision the SHA-256 of the body of the issue the decision was taken on, or
// empty when no revision could be checked. EventID and EventAt name and date the event of the
// label the decision relies on, Actor the account that put the label, and AttemptID the
// reserved attempt, 0 unless the state is InputReserved.
type Input struct {
	RepoID    string
	IssueID   string
	Number    int
	Label     string
	State     string
	Reason    string
	Revision  string
	EventID   string
	EventAt   time.Time
	Actor     string
	AttemptID int64
	UpdatedAt time.Time
}

// SaveInput stores the input or replaces the record of the same issue and label: the decision
// of the last poll stands, with its time.
func (s *Store) SaveInput(ctx context.Context, in Input) error {
	if in.RepoID == "" || in.IssueID == "" || in.Number < 1 || in.Label == "" || in.State == "" {
		return fmt.Errorf("%w: вход должен называть репозиторий, issue, номер, метку и состояние, получено %+v",
			ErrInvalid, in)
	}
	if in.AttemptID < 0 {
		return fmt.Errorf("%w: идентификатор попытки входа не может быть отрицательным, получен %d",
			ErrInvalid, in.AttemptID)
	}
	switch in.State {
	case InputReserved:
		if in.AttemptID < 1 {
			return fmt.Errorf("%w: вход в состоянии %s должен называть попытку, получен %d",
				ErrInvalid, InputReserved, in.AttemptID)
		}
	case InputBlocked, InputCancelled:
		if in.AttemptID != 0 {
			return fmt.Errorf("%w: вход в состоянии %s не называет попытку, получен %d",
				ErrInvalid, in.State, in.AttemptID)
		}
	default:
		return fmt.Errorf("%w: состояние входа %q не известно, ожидается %s, %s или %s", ErrInvalid, in.State,
			InputReserved, InputBlocked, InputCancelled)
	}
	at := now()
	var attempt any
	if in.AttemptID > 0 {
		attempt = in.AttemptID
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO inputs (repo_id, issue_id, number, label, state, reason, revision,
		event_id, event_at, actor, attempt_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo_id, issue_id, label) DO UPDATE SET number = excluded.number, state = excluded.state,
			reason = excluded.reason, revision = excluded.revision, event_id = excluded.event_id,
			event_at = excluded.event_at, actor = excluded.actor, attempt_id = excluded.attempt_id,
			updated_at = excluded.updated_at`,
		in.RepoID, in.IssueID, in.Number, in.Label, in.State, in.Reason, in.Revision, in.EventID,
		formatTime(in.EventAt), in.Actor, attempt, formatTime(at)); err != nil {
		return fmt.Errorf("сохранение входа issue %s: %w", in.IssueID, err)
	}
	return nil
}

// Input returns the record of the input of the issue and the label, or ErrNotFound when the
// poll never saw the issue with that label.
func (s *Store) Input(ctx context.Context, repoID, issueID, label string) (Input, error) {
	if repoID == "" || issueID == "" || label == "" {
		return Input{}, fmt.Errorf("%w: идентичность ТП, issue и метка должны быть заполнены", ErrInvalid)
	}
	row := s.db.QueryRowContext(ctx, `SELECT repo_id, issue_id, number, label, state, reason, revision, event_id,
		event_at, actor, attempt_id, updated_at FROM inputs WHERE repo_id = ? AND issue_id = ? AND label = ?`,
		repoID, issueID, label)
	var in Input
	var attempt sql.NullInt64
	var eventAt, updated string
	err := row.Scan(&in.RepoID, &in.IssueID, &in.Number, &in.Label, &in.State, &in.Reason, &in.Revision, &in.EventID,
		&eventAt, &in.Actor, &attempt, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Input{}, fmt.Errorf("issue %s, метка %q: %w", issueID, label, ErrNotFound)
	}
	if err != nil {
		return Input{}, fmt.Errorf("чтение входа issue %s: %w", issueID, err)
	}
	in.AttemptID = attempt.Int64
	if in.EventAt, err = parseTime(eventAt); err != nil {
		return Input{}, fmt.Errorf("чтение входа issue %s: %w", issueID, err)
	}
	in.UpdatedAt, err = parseTime(updated)
	return in, err
}
