package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// noticeSchema is created by migration 3: the notices — one wait for a human decision with its
// cause, its question, the possible decisions and the link to the discussion —, the one
// delivery event of every notice and the decisions taken on them. Migration 8 adds to notices
// and to decisions the columns defaults_version and flags_version (schema.go): the schema of
// migration 3 stays as it was recorded.
const noticeSchema = `
CREATE TABLE IF NOT EXISTS notices (
	id             INTEGER PRIMARY KEY,
	repo_id        TEXT NOT NULL,
	attempt_id     INTEGER REFERENCES attempts(id),
	kind           TEXT NOT NULL,
	object         TEXT NOT NULL,
	version        TEXT NOT NULL,
	reason         TEXT NOT NULL,
	question       TEXT NOT NULL,
	options        TEXT NOT NULL,
	number         INTEGER NOT NULL,
	discussion     TEXT NOT NULL,
	policy_version TEXT NOT NULL,
	state          TEXT NOT NULL,
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS notices_open ON notices(repo_id, kind, object) WHERE state = 'open';
CREATE TABLE IF NOT EXISTS deliveries (
	id         INTEGER PRIMARY KEY,
	notice_id  INTEGER NOT NULL UNIQUE REFERENCES notices(id),
	state      TEXT NOT NULL,
	message_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS decisions (
	id              INTEGER PRIMARY KEY,
	notice_id       INTEGER NOT NULL UNIQUE REFERENCES notices(id),
	repo_id         TEXT NOT NULL,
	kind            TEXT NOT NULL,
	object          TEXT NOT NULL,
	version         TEXT NOT NULL,
	action          TEXT NOT NULL,
	author          TEXT NOT NULL,
	comment_id      TEXT NOT NULL,
	comment_url     TEXT NOT NULL,
	policy_version  TEXT NOT NULL,
	created_at      TEXT NOT NULL,
	revoked_at      TEXT NOT NULL DEFAULT '',
	revoked_because TEXT NOT NULL DEFAULT ''
);
`

// States of a notice.
const (
	// NoticeOpen means the notice waits for the decision of the human.
	NoticeOpen = "open"
	// NoticeResolved means a valid decision was taken on the notice.
	NoticeResolved = "resolved"
	// NoticeSuperseded means the object got another version and another notice took the place
	// of this one: an answer to it decides nothing.
	NoticeSuperseded = "superseded"
	// NoticeWithdrawn means the wait ended without a decision — the coordinator decided by the
	// rule of the policy of the project —: an answer to the notice decides nothing.
	NoticeWithdrawn = "withdrawn"
)

// States of the delivery event of a notice.
const (
	// DeliveryPending means the event is in the queue of the sender; nothing confirms it was sent.
	DeliveryPending = "pending"
	// DeliverySent means the sender confirmed the delivery and named the message it sent.
	DeliverySent = "sent"
)

// ErrNoticeClosed means the notice is not open any more: its decision was taken, or another
// notice took its place. An answer to it changes nothing.
var ErrNoticeClosed = errors.New("обращение уже закрыто")

// Option is one possible decision of a notice: Action is the word of the answer that chooses
// it, Title what it means, for the owner.
type Option struct {
	Action string `json:"action"`
	Title  string `json:"title"`
}

// Notice is one wait for a human decision. RepoID is the target project; AttemptID the attempt
// the wait belongs to, 0 for a wait that belongs to no attempt. Kind is the kind of the
// decision — the name of the flag human.* of the policy —, Object what the decision is over,
// an issue, a pull request or a document, and Version the content version or the commit the
// answer has to name. Reason is why the wait began, Question what the owner is asked, Options
// the decisions the answer may choose and Discussion the link to the discussion of GitHub
// where the owner answers; Number is the issue or the pull request of that discussion.
// PolicyVersion, DefaultsVersion and FlagsVersion are the values the wait began under: the
// version of the policy, the version of the file of the defaults of the installation and the
// fold of the effective flags human.* and agent.* of the project (policy.Policy.FlagsVersion).
// A repeated call finds the same notice while the version of the policy and the fold stand —
// the version of the defaults alone replaces nothing —; the two columns are empty in a record
// of a former version of the program, and such a notice stands under any fold. State is
// NoticeOpen, NoticeResolved, NoticeSuperseded or NoticeWithdrawn. Refusal is why the last
// reading of the discussion took no answer to the open notice — a comment with a line of an
// answer that decides nothing —, empty while the discussion holds none or the notice is closed
// (RefuseAnswer).
type Notice struct {
	ID              int64
	RepoID          string
	AttemptID       int64
	Kind            string
	Object          string
	Version         string
	Reason          string
	Question        string
	Options         []Option
	Number          int
	Discussion      string
	PolicyVersion   string
	DefaultsVersion string
	FlagsVersion    string
	State           string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Refusal         string
}

// Delivery is the one event of the delivery of a notice: the message the sender is to send.
// State is DeliveryPending until the sender confirms it, MessageID the message the sender
// named then, empty before.
type Delivery struct {
	ID        int64
	NoticeID  int64
	State     string
	MessageID string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Answer is the valid decision of the human as the discussion of GitHub carries it: Action the
// word the answer chose, Author the account that answered, CommentID and CommentURL the
// comment that carries the answer, and At its time.
type Answer struct {
	Action     string
	Author     string
	CommentID  string
	CommentURL string
	At         time.Time
}

// Decision is the decision taken on a notice: everything the notice was over — the target
// project, the kind, the object and its version —, with the action, the author, the link to
// the comment and the three values the answer was given under — the version of the policy, the
// version of the defaults and the fold of the flags —, copied from the notice: the question and
// the answer stand under the same values. RevokedAt is the time the decision was taken back
// because the object, the policy or the effective flags changed before the action, zero while it
// stands; RevokedBecause says why. A decision of a former version of the program carries no
// version of the defaults and no fold, and is checked by the object and the policy alone.
type Decision struct {
	ID              int64
	NoticeID        int64
	RepoID          string
	Kind            string
	Object          string
	Version         string
	Action          string
	Author          string
	CommentID       string
	CommentURL      string
	PolicyVersion   string
	DefaultsVersion string
	FlagsVersion    string
	CreatedAt       time.Time
	RevokedAt       time.Time
	RevokedBecause  string
}

// noticeColumns are the columns of a notice in the order scanNotice reads them.
const noticeColumns = `id, repo_id, attempt_id, kind, object, version, reason, question, options, number,
	discussion, policy_version, defaults_version, flags_version, state, created_at, updated_at, refusal`

// WaitForDecision stores the wait for a human decision in one transaction: the notice with its
// cause, question, possible decisions and link to the discussion, and its one delivery event,
// pending. The notice is identified by the project, the kind of the decision and the object:
// for a project and a kind one object has one open notice. A repeated call that says the same
// — the version, the cause, the question, the decisions, the link, the version of the policy
// and the fold of the flags — returns that notice: its identifier and its event stand, and
// nothing is stored; the version of the defaults is not compared, for a change of it alone
// changes no question. A call that says anything else closes the open notice as superseded and
// stores a new one with its own identifier and its own event, under the values that act now:
// the owner who read the former question is asked anew, and an answer by the former identifier
// decides nothing. The second value reports whether a notice was stored.
func (s *Store) WaitForDecision(ctx context.Context, n Notice) (Notice, bool, error) {
	options, err := optionsOf(n.Options)
	if err != nil {
		return Notice{}, false, err
	}
	if n.RepoID == "" || n.Kind == "" || n.Object == "" || n.Version == "" || n.Reason == "" ||
		n.Question == "" || n.Discussion == "" || n.PolicyVersion == "" || n.AttemptID < 0 || n.Number < 1 {
		return Notice{}, false, fmt.Errorf("%w: обращение должно называть ТП, вид решения, объект, версию, причину, вопрос, "+
			"ссылку на обсуждение, его номер и версию политики, получено %+v", ErrInvalid, n)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
	}
	defer tx.Rollback()
	if n.AttemptID > 0 {
		var attempts int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM attempts WHERE id = ?`, n.AttemptID).
			Scan(&attempts); err != nil {
			return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
		}
		if attempts == 0 {
			return Notice{}, false, fmt.Errorf("попытка %d: %w", n.AttemptID, ErrNotFound)
		}
	}
	open, err := scanNotice(tx.QueryRowContext(ctx, `SELECT `+noticeColumns+` FROM notices
		WHERE repo_id = ? AND kind = ? AND object = ? AND state = ?`, n.RepoID, n.Kind, n.Object, NoticeOpen))
	switch {
	case err == nil && open.Version == n.Version && same(open, n, options):
		return open, false, nil
	case err == nil:
		// The open notice says something else: it is closed, never changed in place. A question
		// replaced under the same identifier would take an answer to what the owner never read.
		if _, err := tx.ExecContext(ctx, `UPDATE notices SET state = ?, updated_at = ? WHERE id = ?`,
			NoticeSuperseded, formatTime(now()), open.ID); err != nil {
			return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
		}
	case !errors.Is(err, sql.ErrNoRows):
		return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
	}
	at := now()
	stamp := formatTime(at)
	var attempt any
	if n.AttemptID > 0 {
		attempt = n.AttemptID
	}
	inserted, err := tx.ExecContext(ctx, `INSERT INTO notices (repo_id, attempt_id, kind, object, version, reason, question,
		options, number, discussion, policy_version, defaults_version, flags_version, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, n.RepoID, attempt, n.Kind, n.Object, n.Version, n.Reason,
		n.Question, options, n.Number, n.Discussion, n.PolicyVersion, n.DefaultsVersion, n.FlagsVersion, NoticeOpen,
		stamp, stamp)
	if err != nil {
		return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
	}
	// The event of the delivery stands and falls with the notice: one transaction keeps the
	// owner from learning of a wait that is not stored, and the wait from waiting for a message
	// that is not queued.
	if _, err := tx.ExecContext(ctx, `INSERT INTO deliveries (notice_id, state, created_at, updated_at)
		VALUES (?, ?, ?, ?)`, id, DeliveryPending, stamp, stamp); err != nil {
		return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Notice{}, false, fmt.Errorf("ожидание решения: %w", err)
	}
	n.ID, n.State, n.CreatedAt, n.UpdatedAt = id, NoticeOpen, at, at
	return n, true, nil
}

// same reports whether the open notice says what the call says, so that nothing is written for
// it. The project, the kind and the object are equal by the way the notice was found; the
// version is compared by the caller. The version of the defaults is not compared: a file that
// changed in nothing but that version asks the same question.
func same(open, n Notice, options string) bool {
	stored, _ := json.Marshal(open.Options)
	return open.AttemptID == n.AttemptID && open.Reason == n.Reason && open.Question == n.Question &&
		open.Number == n.Number && open.Discussion == n.Discussion && open.PolicyVersion == n.PolicyVersion &&
		SameFlags(open.FlagsVersion, n.FlagsVersion) && string(stored) == options
}

// SameFlags reports whether a notice or a decision stored under the fold of the effective flags
// stands under the fold the caller names: it does when both folds are equal, and when the record
// carries none — it was written by a former version of the program, which knew no fold —, so
// that the update of the program alone replaces no notice and takes back no decision.
func SameFlags(stored, flags string) bool {
	return stored == "" || stored == flags
}

// optionsOf checks the possible decisions of a notice and returns them as they are stored.
func optionsOf(options []Option) (string, error) {
	var actions []string
	for _, option := range options {
		if option.Action == "" || option.Title == "" {
			return "", fmt.Errorf("%w: каждое возможное решение должно называть действие и его смысл, получено %+v",
				ErrInvalid, options)
		}
		if contains(actions, option.Action) {
			return "", fmt.Errorf("%w: возможное решение %q повторяется", ErrInvalid, option.Action)
		}
		actions = append(actions, option.Action)
	}
	if len(options) == 0 {
		return "", fmt.Errorf("%w: обращение должно назвать хотя бы одно возможное решение", ErrInvalid)
	}
	stored, err := json.Marshal(options)
	if err != nil {
		return "", fmt.Errorf("возможные решения: %w", err)
	}
	return string(stored), nil
}

// contains reports whether the list holds the value.
func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// Notice returns the stored notice, or ErrNotFound when there is none.
func (s *Store) Notice(ctx context.Context, id int64) (Notice, error) {
	if id < 1 {
		return Notice{}, fmt.Errorf("%w: идентификатор обращения должен быть положительным, получен %d", ErrInvalid, id)
	}
	notice, err := scanNotice(s.db.QueryRowContext(ctx, `SELECT `+noticeColumns+` FROM notices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Notice{}, fmt.Errorf("обращение %d: %w", id, ErrNotFound)
	}
	return notice, err
}

// OpenNotice returns the open notice of the project for the kind of the decision and the
// object, or ErrNotFound when the object waits for no decision of the kind.
func (s *Store) OpenNotice(ctx context.Context, repoID, kind, object string) (Notice, error) {
	if repoID == "" || kind == "" || object == "" {
		return Notice{}, fmt.Errorf("%w: ТП, вид решения и объект должны быть заполнены", ErrInvalid)
	}
	notice, err := scanNotice(s.db.QueryRowContext(ctx, `SELECT `+noticeColumns+` FROM notices
		WHERE repo_id = ? AND kind = ? AND object = ? AND state = ?`, repoID, kind, object, NoticeOpen))
	if errors.Is(err, sql.ErrNoRows) {
		return Notice{}, fmt.Errorf("ТП %s, %s, объект %s: %w", repoID, kind, object, ErrNotFound)
	}
	return notice, err
}

// AttemptNotices returns the notices of the attempt in the state, oldest first; an empty state
// returns every notice of the attempt.
func (s *Store) AttemptNotices(ctx context.Context, attemptID int64, state string) ([]Notice, error) {
	if attemptID < 1 {
		return nil, fmt.Errorf("%w: идентификатор попытки должен быть положительным, получен %d", ErrInvalid, attemptID)
	}
	query := `SELECT ` + noticeColumns + ` FROM notices WHERE attempt_id = ?`
	var args []any
	if state != "" {
		query += ` AND state = ?`
		args = []any{state}
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY id`, append([]any{attemptID}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("чтение обращений попытки %d: %w", attemptID, err)
	}
	defer rows.Close()
	var notices []Notice
	for rows.Next() {
		notice, err := scanNotice(rows)
		if err != nil {
			return nil, fmt.Errorf("чтение обращений попытки %d: %w", attemptID, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение обращений попытки %d: %w", attemptID, err)
	}
	return notices, nil
}

// ResolveNotice stores the valid decision on the notice and closes it in one transaction. The
// record keeps everything the notice was over with the answer, so the decision names the
// target project, the kind, the object and its version, the author, the link to the comment and
// the three values of the notice — the version of the policy, the version of the defaults and
// the fold of the flags —, copied from it: the answer was given under the values the question
// was asked under. The event of the delivery is not touched: confirming it is no decision. An
// answer to a notice that is not open — its decision was taken, or another notice took its
// place — is ErrNoticeClosed and changes nothing.
func (s *Store) ResolveNotice(ctx context.Context, noticeID int64, answer Answer) (Decision, error) {
	if answer.Action == "" || answer.Author == "" || answer.CommentID == "" || answer.CommentURL == "" ||
		answer.At.IsZero() {
		return Decision{}, fmt.Errorf("%w: ответ должен называть действие, автора, комментарий и время, получено %+v",
			ErrInvalid, answer)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Decision{}, fmt.Errorf("решение по обращению: %w", err)
	}
	defer tx.Rollback()
	inserted, err := tx.ExecContext(ctx, `INSERT INTO decisions (notice_id, repo_id, kind, object, version, action, author,
		comment_id, comment_url, policy_version, defaults_version, flags_version, created_at)
		SELECT id, repo_id, kind, object, version, ?, ?, ?, ?, policy_version, defaults_version, flags_version, ?
		FROM notices WHERE id = ? AND state = ?`, answer.Action, answer.Author, answer.CommentID, answer.CommentURL,
		formatTime(answer.At), noticeID, NoticeOpen)
	if err != nil {
		return Decision{}, fmt.Errorf("решение по обращению: %w", err)
	}
	if count, err := inserted.RowsAffected(); err != nil {
		return Decision{}, fmt.Errorf("решение по обращению: %w", err)
	} else if count == 0 {
		return Decision{}, unresolved(ctx, tx, noticeID)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notices SET state = ?, updated_at = ? WHERE id = ?`,
		NoticeResolved, formatTime(now()), noticeID); err != nil {
		return Decision{}, fmt.Errorf("решение по обращению: %w", err)
	}
	decision, err := scanDecision(tx.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM decisions
		WHERE notice_id = ?`, noticeID))
	if err != nil {
		return Decision{}, fmt.Errorf("решение по обращению: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Decision{}, fmt.Errorf("решение по обращению: %w", err)
	}
	return decision, nil
}

// unresolved names why the notice takes no decision: there is no such notice, or it is closed.
func unresolved(ctx context.Context, tx *sql.Tx, noticeID int64) error {
	var state string
	err := tx.QueryRowContext(ctx, `SELECT state FROM notices WHERE id = ?`, noticeID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("обращение %d: %w", noticeID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("решение по обращению: %w", err)
	}
	return fmt.Errorf("обращение %d в состоянии %s: %w", noticeID, state, ErrNoticeClosed)
}

// RefuseAnswer stores why the last reading of the discussion took no answer to the open notice:
// the cause the owner reads in the panel. An empty cause says the discussion holds no line of
// an answer yet. A notice that is not open stands as it is.
func (s *Store) RefuseAnswer(ctx context.Context, noticeID int64, cause string) error {
	if noticeID < 1 {
		return fmt.Errorf("%w: идентификатор обращения должен быть положительным, получен %d", ErrInvalid, noticeID)
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE notices SET refusal = ?, updated_at = ? WHERE id = ? AND state = ?`,
		cause, formatTime(now()), noticeID, NoticeOpen)
	if err != nil {
		return fmt.Errorf("сохранение причины отказа обращения %d: %w", noticeID, err)
	}
	if count, err := updated.RowsAffected(); err != nil {
		return fmt.Errorf("сохранение причины отказа обращения %d: %w", noticeID, err)
	} else if count == 1 {
		return nil
	}
	// Nothing was written: the notice is gone, or it is closed already.
	if _, err := s.Notice(ctx, noticeID); err != nil {
		return fmt.Errorf("сохранение причины отказа обращения %d: %w", noticeID, err)
	}
	return nil
}

// WithdrawNotice closes the open notice without a decision: its wait ended another way, and an
// answer to the notice decides nothing any more. A notice that is not open stands as it is.
func (s *Store) WithdrawNotice(ctx context.Context, noticeID int64) error {
	if noticeID < 1 {
		return fmt.Errorf("%w: идентификатор обращения должен быть положительным, получен %d", ErrInvalid, noticeID)
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE notices SET state = ?, updated_at = ? WHERE id = ? AND state = ?`,
		NoticeWithdrawn, formatTime(now()), noticeID, NoticeOpen)
	if err != nil {
		return fmt.Errorf("отзыв обращения %d: %w", noticeID, err)
	}
	if count, err := updated.RowsAffected(); err != nil {
		return fmt.Errorf("отзыв обращения %d: %w", noticeID, err)
	} else if count == 1 {
		return nil
	}
	// Nothing was written: the notice is gone, or it is closed already.
	if _, err := s.Notice(ctx, noticeID); err != nil {
		return fmt.Errorf("отзыв обращения %d: %w", noticeID, err)
	}
	return nil
}

// ConfirmDelivery stores that the sender delivered the message of the notice and named it.
// Only the event changes: the notice stays open until the decision is taken, for a delivered
// message is no answer. Confirming an event that was confirmed already changes nothing and
// returns the record.
func (s *Store) ConfirmDelivery(ctx context.Context, noticeID int64, messageID string) (Delivery, error) {
	if messageID == "" {
		return Delivery{}, fmt.Errorf("%w: подтверждение доставки должно называть сообщение, получено %q",
			ErrInvalid, messageID)
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE deliveries SET state = ?, message_id = ?, updated_at = ?
		WHERE notice_id = ? AND state = ?`, DeliverySent, messageID, formatTime(now()), noticeID, DeliveryPending)
	if err != nil {
		return Delivery{}, fmt.Errorf("подтверждение доставки обращения %d: %w", noticeID, err)
	}
	if _, err := updated.RowsAffected(); err != nil {
		return Delivery{}, fmt.Errorf("подтверждение доставки обращения %d: %w", noticeID, err)
	}
	// Nothing was written when the event was confirmed already: the first confirmation stands.
	return s.Delivery(ctx, noticeID)
}

// Delivery returns the delivery event of the notice, or ErrNotFound when the notice has none.
func (s *Store) Delivery(ctx context.Context, noticeID int64) (Delivery, error) {
	var delivery Delivery
	var created, updated string
	err := s.db.QueryRowContext(ctx, `SELECT id, notice_id, state, message_id, created_at, updated_at
		FROM deliveries WHERE notice_id = ?`, noticeID).
		Scan(&delivery.ID, &delivery.NoticeID, &delivery.State, &delivery.MessageID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, fmt.Errorf("обращение %d: событие доставки: %w", noticeID, ErrNotFound)
	}
	if err != nil {
		return Delivery{}, fmt.Errorf("чтение события доставки обращения %d: %w", noticeID, err)
	}
	if delivery.CreatedAt, err = parseTime(created); err != nil {
		return Delivery{}, fmt.Errorf("чтение события доставки обращения %d: %w", noticeID, err)
	}
	delivery.UpdatedAt, err = parseTime(updated)
	return delivery, err
}

// Decision returns the decision taken on the notice, or ErrNotFound when none was.
func (s *Store) Decision(ctx context.Context, noticeID int64) (Decision, error) {
	decision, err := scanDecision(s.db.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM decisions
		WHERE notice_id = ?`, noticeID))
	if errors.Is(err, sql.ErrNoRows) {
		return Decision{}, fmt.Errorf("обращение %d: решение: %w", noticeID, ErrNotFound)
	}
	return decision, err
}

// RevokeDecision takes the decision back with the cause: the object or the policy changed
// before the action the decision allowed, so it allows nothing any more. A decision that was
// taken back already stands as it is, whatever the later cause. The record is returned.
func (s *Store) RevokeDecision(ctx context.Context, decisionID int64, cause string) (Decision, error) {
	if cause == "" {
		return Decision{}, fmt.Errorf("%w: причина отмены решения должна быть заполнена", ErrInvalid)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE decisions SET revoked_at = ?, revoked_because = ?
		WHERE id = ? AND revoked_at = ''`, formatTime(now()), cause, decisionID); err != nil {
		return Decision{}, fmt.Errorf("отмена решения %d: %w", decisionID, err)
	}
	decision, err := scanDecision(s.db.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM decisions
		WHERE id = ?`, decisionID))
	if errors.Is(err, sql.ErrNoRows) {
		return Decision{}, fmt.Errorf("решение %d: %w", decisionID, ErrNotFound)
	}
	if err != nil {
		return Decision{}, fmt.Errorf("отмена решения %d: %w", decisionID, err)
	}
	return decision, nil
}

// decisionColumns are the columns of a decision in the order scanDecision reads them.
const decisionColumns = `id, notice_id, repo_id, kind, object, version, action, author, comment_id, comment_url,
	policy_version, defaults_version, flags_version, created_at, revoked_at, revoked_because`

func scanNotice(row scanner) (Notice, error) {
	var notice Notice
	var attempt sql.NullInt64
	var options, created, updated string
	err := row.Scan(&notice.ID, &notice.RepoID, &attempt, &notice.Kind, &notice.Object, &notice.Version, &notice.Reason,
		&notice.Question, &options, &notice.Number, &notice.Discussion, &notice.PolicyVersion,
		&notice.DefaultsVersion, &notice.FlagsVersion, &notice.State, &created, &updated, &notice.Refusal)
	if err != nil {
		return Notice{}, err
	}
	notice.AttemptID = attempt.Int64
	if err := json.Unmarshal([]byte(options), &notice.Options); err != nil {
		return Notice{}, fmt.Errorf("возможные решения обращения %d: %w", notice.ID, err)
	}
	if notice.CreatedAt, err = parseTime(created); err != nil {
		return Notice{}, err
	}
	notice.UpdatedAt, err = parseTime(updated)
	return notice, err
}

func scanDecision(row scanner) (Decision, error) {
	var decision Decision
	var created, revoked string
	err := row.Scan(&decision.ID, &decision.NoticeID, &decision.RepoID, &decision.Kind, &decision.Object, &decision.Version,
		&decision.Action, &decision.Author, &decision.CommentID, &decision.CommentURL, &decision.PolicyVersion,
		&decision.DefaultsVersion, &decision.FlagsVersion, &created, &revoked, &decision.RevokedBecause)
	if err != nil {
		return Decision{}, err
	}
	if decision.CreatedAt, err = parseTime(created); err != nil {
		return Decision{}, err
	}
	if revoked != "" {
		decision.RevokedAt, err = parseTime(revoked)
	}
	return decision, err
}
