package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Stages of one attempt, from the first assignment to the verified result.
const (
	// StageDeveloping means the developer has not finished the first call of the task.
	StageDeveloping = "developing"
	// StageWaitingPR means the developer call ended, but GitHub shows no pull request on the
	// branch of the task yet.
	StageWaitingPR = "waiting-pr"
	// StageWaitingPRCI means the required checks of the current HEAD of the pull request are
	// observed until they complete.
	StageWaitingPRCI = "waiting-pr-ci"
	// StageWaitingReview means the required checks of the current HEAD passed, but no slot is
	// free for the reviewer: the stage reviewing follows the start of the call.
	StageWaitingReview = "waiting-review"
	// StageReviewing means the reviewer is called in a fresh session on the current HEAD, or its
	// verdict is checked against GitHub.
	StageReviewing = "reviewing"
	// StageRework means a failed check or a FAIL verdict waits for the developer in the same
	// branch, worktree, pull request and session.
	StageRework = "rework"
	// StageReviewed means the reviewer confirmed PASS on the current HEAD.
	StageReviewed = "reviewed"
	// StageTargetCI means the pull request is merged and the required checks of the push to the
	// working branch are observed on the commit of the merge until they complete.
	StageTargetCI = "target-ci"
	// StageClosing means the required checks of the push to the working branch passed on the
	// commit of the merge: the result of the task is confirmed in the working branch, and the
	// attempt waits until the issue of the task is confirmed closed after the result — by the
	// event of its closing. By the flag human.close_issue of the policy of the project the
	// coordinator closes the issue itself, once, or closes nothing and waits for a human.
	StageClosing = "closing"
	// StageDone means the issue of the task is confirmed closed by an event of GitHub that came
	// after its result was confirmed in the working branch: the task is complete, and the tasks
	// that need its result may start.
	StageDone = "done"
	// StageNeedsHuman means the task waits for a human decision; nothing is issued.
	StageNeedsHuman = "needs-human"
	// StageUnsuccessful means the attempt ended without success by an exception of the task: a
	// limit, a conflict or the lack of a safe action. Nothing is issued and the result is not
	// confirmed, so the tasks that need it wait; the attempt stays the active one, so the
	// label of the ready input does not issue the task again.
	StageUnsuccessful = "unsuccessful"
)

// LabelNeedsHuman marks the issue of a task that waits for a human decision.
const LabelNeedsHuman = "status:needs-human"

// Kinds of the entries of the journal. An entry without a kind is a common transition.
const (
	// EventInterrupt marks the entry about a call the journal does not tell the end of, as a
	// rule one the restart of the coordinator interrupted: it names the call in the stage the
	// attempt stood in when the call was cut off, and the entry of the wait for the human that
	// follows the unconfirmed stop of the call. The call gets one such entry per stage.
	EventInterrupt = "interrupt"
	// EventResume marks the entry about the continuation of an interrupted call: the call it
	// names continues the work of the former one and is not a new issue.
	EventResume = "resume"
	// EventDecision marks the entry about the decision of the owner that lets the work of the
	// attempt go on after a wait for the human: it names the stage the attempt returns to and
	// no call. While it is the last entry of the journal, the next step of that stage runs once
	// past the limit that stopped the attempt.
	EventDecision = "decision"
)

const historySchema = `
CREATE TABLE IF NOT EXISTS events (
	id         INTEGER PRIMARY KEY,
	attempt_id INTEGER NOT NULL REFERENCES attempts(id),
	stage      TEXT NOT NULL,
	reason     TEXT NOT NULL,
	sha        TEXT NOT NULL,
	call_id    INTEGER REFERENCES calls(id),
	role       TEXT NOT NULL,
	created_at TEXT NOT NULL,
	kind       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS events_attempt ON events(attempt_id, id);
CREATE TABLE IF NOT EXISTS pull_requests (
	attempt_id  INTEGER PRIMARY KEY REFERENCES attempts(id),
	number      INTEGER NOT NULL,
	repo        TEXT NOT NULL,
	head_branch TEXT NOT NULL,
	base_branch TEXT NOT NULL,
	head_sha    TEXT NOT NULL,
	base_sha    TEXT NOT NULL DEFAULT '',
	url         TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS checks (
	attempt_id  INTEGER NOT NULL REFERENCES attempts(id),
	number      INTEGER NOT NULL,
	repo        TEXT NOT NULL,
	branch      TEXT NOT NULL,
	event       TEXT NOT NULL,
	sha         TEXT NOT NULL,
	state       TEXT NOT NULL,
	detail      TEXT NOT NULL,
	observed_at TEXT NOT NULL,
	PRIMARY KEY (attempt_id, sha)
);
CREATE TABLE IF NOT EXISTS reviews (
	id          INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL REFERENCES attempts(id),
	call_id     INTEGER NOT NULL UNIQUE REFERENCES calls(id),
	number      INTEGER NOT NULL,
	sha         TEXT NOT NULL,
	verdict     TEXT NOT NULL,
	comment_id  TEXT NOT NULL,
	comment_url TEXT NOT NULL,
	author      TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	UNIQUE (attempt_id, sha)
);
CREATE TABLE IF NOT EXISTS remarks (
	attempt_id  INTEGER NOT NULL REFERENCES attempts(id),
	key         TEXT NOT NULL,
	scenario    TEXT NOT NULL,
	status      TEXT NOT NULL,
	sha         TEXT NOT NULL,
	review_id   INTEGER NOT NULL REFERENCES reviews(id),
	updated_at  TEXT NOT NULL,
	PRIMARY KEY (attempt_id, key)
);
`

// Event is one entry of the journal of an attempt: the stage the attempt reached, why, the
// HEAD the entry belongs to and the call of the role that caused it. CallID is 0 when no call
// caused the entry. Kind is empty for a common transition, EventInterrupt for the entry about
// an interrupted call and EventResume for the entry about its continuation.
type Event struct {
	ID        int64
	AttemptID int64
	Stage     string
	Reason    string
	SHA       string
	CallID    int64
	Role      string
	Kind      string
	CreatedAt time.Time
}

// PullRequest is the one pull request of an attempt with the HEAD GitHub reported last. BaseSHA
// is the commit the working branch stood on when the pull request was last saved.
type PullRequest struct {
	AttemptID  int64
	Number     int
	Repo       string
	HeadBranch string
	BaseBranch string
	HeadSHA    string
	BaseSHA    string
	URL        string
	UpdatedAt  time.Time
}

// Check is one observation of the required checks of a commit of the pull request. Detail keeps
// the checks of the observation, so the checks of A and of B stay apart.
type Check struct {
	AttemptID  int64
	Number     int
	Repo       string
	Branch     string
	Event      string
	SHA        string
	State      string
	Detail     string
	ObservedAt time.Time
}

// Review is a verdict of the reviewer confirmed against GitHub for one commit, with the call
// whose output carried it.
type Review struct {
	ID         int64
	AttemptID  int64
	CallID     int64
	Number     int
	SHA        string
	Verdict    string
	CommentID  string
	CommentURL string
	Author     string
	CreatedAt  time.Time
}

// Remark is one substantial remark of a review. Key names the item inside the pull request,
// SHA is the commit the remark was found on and ReviewID the review that set its status.
type Remark struct {
	AttemptID int64
	Key       string
	Scenario  string
	Status    string
	SHA       string
	ReviewID  int64
	UpdatedAt time.Time
}

// TaskByID returns the stored task with the identifier, or ErrNotFound when it does not exist.
func (s *Store) TaskByID(ctx context.Context, id int64) (Task, error) {
	if id < 1 {
		return Task{}, fmt.Errorf("%w: идентификатор задачи должен быть положительным, получен %d", ErrInvalid, id)
	}
	task, err := scanTask(s.db.QueryRowContext(ctx, `SELECT id, repo_id, issue_id, number, title, body, url, created_at, updated_at
		FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, fmt.Errorf("задача %d: %w", id, ErrNotFound)
	}
	return task, err
}

// SetStage moves the attempt to the stage and appends the entry to its journal in one
// transaction. The entry names the reason, the HEAD it belongs to and the call of the role
// that caused it: a call must exist and belong to the attempt with the same role. An attempt
// without a call gets CallID 0.
func (s *Store) SetStage(ctx context.Context, attemptID int64, stage, reason, sha string, callID int64, role string) (Event, error) {
	if stage == "" {
		return Event{}, fmt.Errorf("%w: попытка и стадия должны быть заполнены, получены %d и %q",
			ErrInvalid, attemptID, stage)
	}
	return s.journal(ctx, attemptID, stage, reason, sha, callID, role, "", "")
}

// Merged saves the commit GitHub named as the result of the merge of the pull request of the
// attempt, moves the attempt to the stage and appends the entry to its journal in one
// transaction, as SetStage does. The HEAD of the attempt stays the one the pull request had:
// the commit of the merge is kept apart from it, and the later transitions leave it as it is.
func (s *Store) Merged(ctx context.Context, attemptID int64, merge, stage, reason, sha string) (Event, error) {
	if merge == "" {
		return Event{}, fmt.Errorf("%w: коммит результата мержа должен быть заполнен", ErrInvalid)
	}
	return s.journal(ctx, attemptID, stage, reason, sha, 0, "", "", merge)
}

// Interrupt appends the entry about the interrupted call to the journal in one transaction and
// makes its cause the reason of the attempt. The entry names the call in the stage and on the
// HEAD the attempt stood in when the restart of the coordinator cut the call off; the stage
// and the HEAD stay as they were. A call gets one such entry: a second one changes nothing
// and reports ErrInvalid.
func (s *Store) Interrupt(ctx context.Context, attemptID, callID int64, cause string) (Event, error) {
	return s.journal(ctx, attemptID, "", cause, "", callID, "", EventInterrupt, "")
}

// Resume appends the entry about the continuation of an interrupted call to the journal and
// updates the attempt in one transaction. Without a stage the attempt keeps its stage and HEAD
// and only the reason changes; with a stage the attempt moves to it on the HEAD, as SetStage
// says. IssuedCalls does not count the entry: the continuation is not a new issue.
func (s *Store) Resume(ctx context.Context, attemptID int64, stage, reason, sha string, callID int64, role string) (Event, error) {
	return s.journal(ctx, attemptID, stage, reason, sha, callID, role, EventResume, "")
}

// Waited refreshes the cause of the wait for the human that follows the unconfirmed stop of
// the call: the journal gets one more entry of the wait, of the kind of the interruption, with
// the call and the cause.
func (s *Store) Waited(ctx context.Context, attemptID, callID int64, cause string) (Event, error) {
	return s.journal(ctx, attemptID, "", cause, "", callID, "", EventInterrupt, "")
}

// Decided appends the entry about the decision of the owner to the journal and moves the
// attempt to the stage the decision returns it to, in one transaction. The entry names no
// call: it is no issue of a role and spends no repeat. While it is the last entry of the
// journal the step of the stage runs once past the limit that stopped the attempt (Granted);
// every later entry takes that back.
func (s *Store) Decided(ctx context.Context, attemptID int64, stage, reason, sha string) (Event, error) {
	return s.journal(ctx, attemptID, stage, reason, sha, 0, "", EventDecision, "")
}

// Granted reports whether the decision of the owner lets the step of the stage of the attempt
// run once past the limit that stopped it: the last entry of the journal is the entry about the
// decision. An attempt without a journal has no such entry: ErrNotFound.
func (s *Store) Granted(ctx context.Context, attemptID int64) (bool, error) {
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT kind FROM events WHERE attempt_id = ? ORDER BY id DESC LIMIT 1`,
		attemptID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return kind == EventDecision, err
}

// ToHuman moves the attempt to the human because the stop of the call is not confirmed, in one
// transaction. The journal gets the entry about the interrupted call in the stage and on the
// HEAD the attempt stood in, and then the entry of the wait with the cause; both are of the
// kind of the interruption, so the wait is told apart from a wait for another reason. A call
// gets one entry of the interruption per stage: a second one changes nothing and reports
// ErrInvalid.
func (s *Store) ToHuman(ctx context.Context, attemptID, callID int64, cause string) (Event, error) {
	if attemptID < 1 {
		return Event{}, fmt.Errorf("%w: попытка должна быть заполнена, получен %d", ErrInvalid, attemptID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, fmt.Errorf("ожидание человека: %w", err)
	}
	defer tx.Rollback()
	var stage, sha, role string
	err = tx.QueryRowContext(ctx, `SELECT a.stage, a.sha, c.role FROM attempts a, calls c
		WHERE a.id = ? AND c.id = ? AND c.attempt_id = a.id`, attemptID, callID).Scan(&stage, &sha, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, fmt.Errorf("попытка %d, вызов %d: %w", attemptID, callID, ErrNotFound)
	}
	if err != nil {
		return Event{}, fmt.Errorf("ожидание человека: %w", err)
	}
	var recorded int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE call_id = ? AND kind = ? AND stage = ?`,
		callID, EventInterrupt, stage).Scan(&recorded); err != nil {
		return Event{}, fmt.Errorf("ожидание человека: %w", err)
	}
	if recorded > 0 {
		return Event{}, fmt.Errorf("%w: прерывание вызова %d уже записано", ErrInvalid, callID)
	}
	at := now()
	stamp := formatTime(at)
	var id int64
	for _, entry := range []struct{ stage, reason string }{{stage, cause}, {StageNeedsHuman, cause}} {
		inserted, err := tx.ExecContext(ctx, `INSERT INTO events (attempt_id, stage, reason, sha, call_id, role, created_at, kind)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, attemptID, entry.stage, entry.reason, sha, callID, role, stamp,
			EventInterrupt)
		if err != nil {
			return Event{}, fmt.Errorf("ожидание человека: %w", err)
		}
		if id, err = inserted.LastInsertId(); err != nil {
			return Event{}, fmt.Errorf("ожидание человека: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET stage = ?, reason = ? WHERE id = ?`,
		StageNeedsHuman, cause, attemptID); err != nil {
		return Event{}, fmt.Errorf("ожидание человека: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Event{}, fmt.Errorf("ожидание человека: %w", err)
	}
	return Event{ID: id, AttemptID: attemptID, Stage: StageNeedsHuman, Reason: cause, SHA: sha, CallID: callID,
		Role: role, Kind: EventInterrupt, CreatedAt: at}, nil
}

// journal appends the entry of the kind to the journal of the attempt and updates the attempt
// in one transaction. Without a stage the attempt keeps its stage and HEAD and only the reason
// changes; the call then has to belong to the attempt and names the role of the entry. With a
// stage the attempt moves to it on the HEAD, as SetStage says, and a merge that is filled is
// saved as the commit of the merge.
func (s *Store) journal(ctx context.Context, attemptID int64, stage, reason, sha string, callID int64, role, kind, merge string) (Event, error) {
	if attemptID < 1 || (stage == "" && kind == "") {
		return Event{}, fmt.Errorf("%w: попытка и стадия должны быть заполнены, получены %d и %q",
			ErrInvalid, attemptID, stage)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, fmt.Errorf("запись стадии: %w", err)
	}
	defer tx.Rollback()
	if stage == "" {
		err := tx.QueryRowContext(ctx, `SELECT a.stage, a.sha, c.role FROM attempts a, calls c
			WHERE a.id = ? AND c.id = ? AND c.attempt_id = a.id`, attemptID, callID).Scan(&stage, &sha, &role)
		if errors.Is(err, sql.ErrNoRows) {
			return Event{}, fmt.Errorf("попытка %d, вызов %d: %w", attemptID, callID, ErrNotFound)
		}
		if err != nil {
			return Event{}, fmt.Errorf("запись стадии: %w", err)
		}
		if kind == EventInterrupt && stage != StageNeedsHuman {
			var recorded int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE call_id = ? AND kind = ? AND stage = ?`,
				callID, EventInterrupt, stage).Scan(&recorded); err != nil {
				return Event{}, fmt.Errorf("запись стадии: %w", err)
			}
			if recorded > 0 {
				return Event{}, fmt.Errorf("%w: прерывание вызова %d уже записано", ErrInvalid, callID)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET reason = ? WHERE id = ?`, reason, attemptID); err != nil {
			return Event{}, fmt.Errorf("запись стадии: %w", err)
		}
	} else {
		updated, err := tx.ExecContext(ctx, `UPDATE attempts SET stage = ?, reason = ?, sha = ? WHERE id = ?`,
			stage, reason, sha, attemptID)
		if err != nil {
			return Event{}, fmt.Errorf("запись стадии: %w", err)
		}
		if count, err := updated.RowsAffected(); err != nil {
			return Event{}, fmt.Errorf("запись стадии: %w", err)
		} else if count == 0 {
			return Event{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
		}
		if merge != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE attempts SET merge_sha = ? WHERE id = ?`, merge, attemptID); err != nil {
				return Event{}, fmt.Errorf("запись стадии: %w", err)
			}
		}
		if callID > 0 {
			var owner int64
			var callRole string
			err := tx.QueryRowContext(ctx, `SELECT attempt_id, role FROM calls WHERE id = ?`, callID).Scan(&owner, &callRole)
			if errors.Is(err, sql.ErrNoRows) {
				return Event{}, fmt.Errorf("вызов %d: %w", callID, ErrNotFound)
			}
			if err != nil {
				return Event{}, fmt.Errorf("запись стадии: %w", err)
			}
			if owner != attemptID || callRole != role {
				return Event{}, fmt.Errorf("%w: вызов %d принадлежит попытке %d роли %q, указаны попытка %d роль %q",
					ErrInvalid, callID, owner, callRole, attemptID, role)
			}
		}
	}
	at := now()
	stamp := formatTime(at)
	var call any
	if callID > 0 {
		call = callID
	}
	inserted, err := tx.ExecContext(ctx, `INSERT INTO events (attempt_id, stage, reason, sha, call_id, role, created_at, kind)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, attemptID, stage, reason, sha, call, role, stamp, kind)
	if err != nil {
		return Event{}, fmt.Errorf("запись стадии: %w", err)
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		return Event{}, fmt.Errorf("запись стадии: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Event{}, fmt.Errorf("запись стадии: %w", err)
	}
	return Event{ID: id, AttemptID: attemptID, Stage: stage, Reason: reason, SHA: sha, CallID: callID,
		Role: role, Kind: kind, CreatedAt: at}, nil
}

// PendingResume returns the call of the role whose work is to be continued in the stage: the
// last call the restart interrupted there on the HEAD the attempt stands on, as long as no
// continuation of the role followed. An interruption on a former HEAD continues nothing: the
// new commit starts the cycle again. ErrNotFound means the stage has no such call.
func (s *Store) PendingResume(ctx context.Context, attemptID int64, stage, role string) (int64, error) {
	var call sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT call_id FROM events
		WHERE attempt_id = ? AND kind = ? AND stage = ? AND role = ?
			AND sha = (SELECT sha FROM attempts WHERE id = ?)
			AND id > COALESCE((SELECT max(id) FROM events WHERE attempt_id = ? AND kind = ?), 0)
		ORDER BY id DESC LIMIT 1`, attemptID, EventInterrupt, stage, role, attemptID, attemptID, EventResume).Scan(&call)
	if errors.Is(err, sql.ErrNoRows) || !call.Valid {
		return 0, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return call.Int64, err
}

// Events returns the journal of the attempt in order, or ErrNotFound when it is empty.
func (s *Store) Events(ctx context.Context, attemptID int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, attempt_id, stage, reason, sha, call_id, role, created_at, kind
		FROM events WHERE attempt_id = ? ORDER BY id`, attemptID)
	if err != nil {
		return nil, fmt.Errorf("чтение журнала попытки %d: %w", attemptID, err)
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("чтение журнала попытки %d: %w", attemptID, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение журнала попытки %d: %w", attemptID, err)
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return events, nil
}

// AttemptEnded returns the time of the last entry of the journal of the attempt — for an attempt
// that ended, the moment it ended, since nothing writes after it —, or ErrNotFound when the
// attempt has no entry.
func (s *Store) AttemptEnded(ctx context.Context, attemptID int64) (time.Time, error) {
	var stamp string
	if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM events WHERE attempt_id = ? ORDER BY id DESC LIMIT 1`,
		attemptID).Scan(&stamp); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
		}
		return time.Time{}, fmt.Errorf("чтение журнала попытки %d: %w", attemptID, err)
	}
	ended, err := parseTime(stamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("чтение журнала попытки %d: %w", attemptID, err)
	}
	return ended, nil
}

// IssuedCalls returns how many distinct calls of the role the journal of the attempt names for
// the stage. Two entries of one call, such as the issue of a rework and its result, count once;
// the entry about the interruption of the call keeps the issue counted. A continuation of an
// interrupted call is not an issue and is not counted, however many times the restart cuts the
// continuation off: a call whose interruption follows an interrupted call of the same stage and
// HEAD, with no ended continuation between them, continues that call.
func (s *Store) IssuedCalls(ctx context.Context, attemptID int64, stage, role string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(DISTINCT e.call_id) FROM events e
		WHERE e.attempt_id = ? AND e.stage = ? AND e.role = ? AND e.call_id IS NOT NULL AND e.kind <> ?
			AND NOT (e.kind = ? AND EXISTS (
				SELECT 1 FROM events p
				WHERE p.attempt_id = e.attempt_id AND p.kind = ? AND p.stage = e.stage AND p.sha = e.sha AND p.id < e.id
					AND NOT EXISTS (SELECT 1 FROM events r
						WHERE r.attempt_id = e.attempt_id AND r.kind = ? AND r.id > p.id AND r.id < e.id)))`,
		attemptID, stage, role, EventResume, EventInterrupt, EventInterrupt, EventResume).Scan(&count); err != nil {
		return 0, fmt.Errorf("подсчёт вызовов роли %s в стадии %s попытки %d: %w", role, stage, attemptID, err)
	}
	return count, nil
}

// Calls returns the calls of the role the attempt has, oldest first, or ErrNotFound when it
// has none.
func (s *Store) Calls(ctx context.Context, attemptID int64, role string) ([]Call, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE attempt_id = ? AND role = ? ORDER BY id`, attemptID, role)
	if err != nil {
		return nil, fmt.Errorf("чтение вызовов роли %s попытки %d: %w", role, attemptID, err)
	}
	defer rows.Close()
	var calls []Call
	for rows.Next() {
		call, err := scanCall(rows)
		if err != nil {
			return nil, fmt.Errorf("чтение вызовов роли %s попытки %d: %w", role, attemptID, err)
		}
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение вызовов роли %s попытки %d: %w", role, attemptID, err)
	}
	if len(calls) == 0 {
		return nil, fmt.Errorf("попытка %d, роль %s: %w", attemptID, role, ErrNotFound)
	}
	return calls, nil
}

// SavePullRequest stores the pull request of the attempt or updates it with the HEAD GitHub
// reported last. Observing the same pull request again updates its record.
func (s *Store) SavePullRequest(ctx context.Context, pull PullRequest) error {
	if pull.AttemptID < 1 || pull.Number < 1 || pull.Repo == "" || pull.HeadBranch == "" ||
		pull.BaseBranch == "" || pull.HeadSHA == "" || pull.URL == "" {
		return fmt.Errorf("%w: pull request должен называть попытку, номер, репозиторий, ветки, HEAD и ссылку, получено %+v",
			ErrInvalid, pull)
	}
	at := now()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO pull_requests (attempt_id, number, repo, head_branch, base_branch, head_sha, base_sha, url, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (attempt_id) DO UPDATE SET head_sha = excluded.head_sha, base_sha = excluded.base_sha,
		updated_at = excluded.updated_at`,
		pull.AttemptID, pull.Number, pull.Repo, pull.HeadBranch, pull.BaseBranch, pull.HeadSHA, pull.BaseSHA, pull.URL,
		formatTime(at)); err != nil {
		return fmt.Errorf("сохранение PR %s#%d: %w", pull.Repo, pull.Number, err)
	}
	return nil
}

// PullRequest returns the stored pull request of the attempt, or ErrNotFound when it has none.
func (s *Store) PullRequest(ctx context.Context, attemptID int64) (PullRequest, error) {
	var pull PullRequest
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT attempt_id, number, repo, head_branch, base_branch, head_sha, base_sha, url, updated_at
		FROM pull_requests WHERE attempt_id = ?`, attemptID).
		Scan(&pull.AttemptID, &pull.Number, &pull.Repo, &pull.HeadBranch, &pull.BaseBranch, &pull.HeadSHA, &pull.BaseSHA,
			&pull.URL, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return PullRequest{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if err != nil {
		return PullRequest{}, fmt.Errorf("чтение PR попытки %d: %w", attemptID, err)
	}
	pull.UpdatedAt, err = parseTime(updated)
	return pull, err
}

// SaveCheck stores one observation of the required checks of a commit. Observing the same
// commit again updates its record.
func (s *Store) SaveCheck(ctx context.Context, check Check) error {
	if check.AttemptID < 1 || check.Number < 1 || check.Repo == "" || check.Branch == "" ||
		check.Event == "" || check.SHA == "" || check.State == "" {
		return fmt.Errorf("%w: наблюдение CI должно называть попытку, PR, репозиторий, ветку, событие, SHA и состояние, получено %+v",
			ErrInvalid, check)
	}
	at := now()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO checks (attempt_id, number, repo, branch, event, sha, state, detail, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (attempt_id, sha) DO UPDATE SET state = excluded.state, detail = excluded.detail,
			observed_at = excluded.observed_at`,
		check.AttemptID, check.Number, check.Repo, check.Branch, check.Event, check.SHA, check.State, check.Detail,
		formatTime(at)); err != nil {
		return fmt.Errorf("сохранение CI %s на %s: %w", check.Event, check.SHA, err)
	}
	return nil
}

// Checks returns the observations of the attempt, one per commit, or ErrNotFound when it has none.
func (s *Store) Checks(ctx context.Context, attemptID int64) ([]Check, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id, number, repo, branch, event, sha, state, detail, observed_at
		FROM checks WHERE attempt_id = ? ORDER BY sha`, attemptID)
	if err != nil {
		return nil, fmt.Errorf("чтение CI попытки %d: %w", attemptID, err)
	}
	defer rows.Close()
	var checks []Check
	for rows.Next() {
		var check Check
		var observed string
		if err := rows.Scan(&check.AttemptID, &check.Number, &check.Repo, &check.Branch, &check.Event, &check.SHA,
			&check.State, &check.Detail, &observed); err != nil {
			return nil, fmt.Errorf("чтение CI попытки %d: %w", attemptID, err)
		}
		if check.ObservedAt, err = parseTime(observed); err != nil {
			return nil, fmt.Errorf("чтение CI попытки %d: %w", attemptID, err)
		}
		checks = append(checks, check)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение CI попытки %d: %w", attemptID, err)
	}
	if len(checks) == 0 {
		return nil, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return checks, nil
}

// SaveReview stores the verdict the reviewer's call produced for one commit of the pull
// request. A second verdict for the same commit replaces the first one.
func (s *Store) SaveReview(ctx context.Context, review Review) (Review, error) {
	if review.AttemptID < 1 || review.CallID < 1 || review.Number < 1 || review.SHA == "" ||
		review.Verdict == "" || review.CommentID == "" || review.CommentURL == "" || review.Author == "" ||
		review.CreatedAt.IsZero() {
		return Review{}, fmt.Errorf("%w: ревью должно называть попытку, вызов, PR, SHA, вердикт, комментарий и автора, получено %+v",
			ErrInvalid, review)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO reviews (attempt_id, call_id, number, sha, verdict, comment_id, comment_url, author, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (attempt_id, sha) DO UPDATE SET call_id = excluded.call_id, verdict = excluded.verdict,
			comment_id = excluded.comment_id, comment_url = excluded.comment_url, author = excluded.author,
			created_at = excluded.created_at`,
		review.AttemptID, review.CallID, review.Number, review.SHA, review.Verdict, review.CommentID,
		review.CommentURL, review.Author, formatTime(review.CreatedAt)); err != nil {
		return Review{}, fmt.Errorf("сохранение ревью на %s: %w", review.SHA, err)
	}
	// The record of the commit keeps its identifier when the verdict is replaced.
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM reviews WHERE attempt_id = ? AND sha = ?`,
		review.AttemptID, review.SHA).Scan(&review.ID); err != nil {
		return Review{}, fmt.Errorf("сохранение ревью на %s: %w", review.SHA, err)
	}
	return review, nil
}

// Reviews returns the confirmed verdicts of the attempt in order, or ErrNotFound when it has none.
func (s *Store) Reviews(ctx context.Context, attemptID int64) ([]Review, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, attempt_id, call_id, number, sha, verdict, comment_id, comment_url, author, created_at
		FROM reviews WHERE attempt_id = ? ORDER BY id`, attemptID)
	if err != nil {
		return nil, fmt.Errorf("чтение ревью попытки %d: %w", attemptID, err)
	}
	defer rows.Close()
	var reviews []Review
	for rows.Next() {
		var review Review
		var created string
		if err := rows.Scan(&review.ID, &review.AttemptID, &review.CallID, &review.Number, &review.SHA, &review.Verdict,
			&review.CommentID, &review.CommentURL, &review.Author, &created); err != nil {
			return nil, fmt.Errorf("чтение ревью попытки %d: %w", attemptID, err)
		}
		if review.CreatedAt, err = parseTime(created); err != nil {
			return nil, fmt.Errorf("чтение ревью попытки %d: %w", attemptID, err)
		}
		reviews = append(reviews, review)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение ревью попытки %d: %w", attemptID, err)
	}
	if len(reviews) == 0 {
		return nil, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return reviews, nil
}

// SaveRemarks stores the substantial remarks of one review in one transaction. A remark with
// the key of an earlier one updates its scenario, status, commit and review instead of adding
// a second record.
func (s *Store) SaveRemarks(ctx context.Context, attemptID int64, remarks []Remark) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("сохранение замечаний: %w", err)
	}
	defer tx.Rollback()
	for _, remark := range remarks {
		if remark.Key == "" || remark.Status == "" || remark.SHA == "" || remark.ReviewID < 1 {
			return fmt.Errorf("%w: замечание должно называть ключ, статус, SHA и ревью, получено %+v", ErrInvalid, remark)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO remarks (attempt_id, key, scenario, status, sha, review_id, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (attempt_id, key) DO UPDATE SET scenario = excluded.scenario, status = excluded.status,
				sha = excluded.sha, review_id = excluded.review_id, updated_at = excluded.updated_at`,
			attemptID, remark.Key, remark.Scenario, remark.Status, remark.SHA, remark.ReviewID,
			formatTime(now())); err != nil {
			return fmt.Errorf("сохранение замечаний: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("сохранение замечаний: %w", err)
	}
	return nil
}

// Remarks returns the substantial remarks of the attempt in order of their keys, or ErrNotFound
// when it has none.
func (s *Store) Remarks(ctx context.Context, attemptID int64) ([]Remark, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id, key, scenario, status, sha, review_id, updated_at
		FROM remarks WHERE attempt_id = ? ORDER BY key`, attemptID)
	if err != nil {
		return nil, fmt.Errorf("чтение замечаний попытки %d: %w", attemptID, err)
	}
	defer rows.Close()
	var remarks []Remark
	for rows.Next() {
		var remark Remark
		var updated string
		if err := rows.Scan(&remark.AttemptID, &remark.Key, &remark.Scenario, &remark.Status, &remark.SHA,
			&remark.ReviewID, &updated); err != nil {
			return nil, fmt.Errorf("чтение замечаний попытки %d: %w", attemptID, err)
		}
		if remark.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, fmt.Errorf("чтение замечаний попытки %d: %w", attemptID, err)
		}
		remarks = append(remarks, remark)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение замечаний попытки %d: %w", attemptID, err)
	}
	if len(remarks) == 0 {
		return nil, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return remarks, nil
}

// migrateColumns brings a database created by a former M1 schema to the final M1 schema: the
// attempts get their stage, the body of their issue and the commit of the merge, the calls get
// the time of the check that confirmed their stop, the time the run posted them to the
// executor and the time the executor reported their end, an attempt that has no stage starts
// in the developing stage, the pull requests get the commit of the base branch, and the journal
// gets the kind of its entries. It runs on every opening: the columns themselves say whether
// one is missing, so the step is repeated without effect. The changes after the M1 schema are
// the versioned migrations of migrate.
// A call recorded before the columns existed keeps no time: no check confirmed its stop, and
// nothing says the executor got the call or told how it ended.
func migrateColumns(db *sql.DB) error {
	for _, column := range []struct{ table, name string }{
		{"attempts", "stage"}, {"attempts", "reason"}, {"attempts", "sha"}, {"attempts", "issue_body"},
		{"attempts", "merge_sha"}, {"pull_requests", "base_sha"}, {"events", "kind"},
		{"calls", "stop_checked_at"}, {"calls", "posted_at"}, {"calls", "reported_at"},
	} {
		present, err := hasColumn(db, column.table, column.name)
		if err != nil {
			return err
		}
		if present {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + column.table + ` ADD COLUMN ` + column.name + ` TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("добавление столбца %s.%s: %w", column.table, column.name, err)
		}
	}
	if _, err := db.Exec(`UPDATE attempts SET stage = ? WHERE stage = ''`, StageDeveloping); err != nil {
		return fmt.Errorf("стадия прежних попыток: %w", err)
	}
	// The entry about an interrupted call is written once per stage: the index keeps the second
	// one out. The entry of the wait for the human that follows the unconfirmed stop is of the
	// same kind and keeps the attempt apart from a wait for another reason.
	if _, err := db.Exec(`DROP INDEX IF EXISTS events_interrupt`); err != nil {
		return fmt.Errorf("индекс прерываний: %w", err)
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS events_interrupt ON events(call_id)
		WHERE kind = '` + EventInterrupt + `' AND stage <> '` + StageNeedsHuman + `'`); err != nil {
		return fmt.Errorf("индекс прерываний: %w", err)
	}
	return nil
}

// hasColumn reports whether the table has the column.
func hasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, fmt.Errorf("состояние схемы: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name string
		var kind, value sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &value, &primaryKey); err != nil {
			return false, fmt.Errorf("состояние схемы: %w", err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("состояние схемы: %w", err)
	}
	return false, nil
}

// scanner is what a row and a row set have in common for Scan.
type scanner interface {
	Scan(dest ...any) error
}

func scanEvent(row scanner) (Event, error) {
	var event Event
	var call sql.NullInt64
	var created string
	err := row.Scan(&event.ID, &event.AttemptID, &event.Stage, &event.Reason, &event.SHA, &call, &event.Role, &created, &event.Kind)
	if err != nil {
		return Event{}, err
	}
	event.CallID = call.Int64
	event.CreatedAt, err = parseTime(created)
	return event, err
}
