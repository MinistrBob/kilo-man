// Package store keeps the task, its active attempt, the slot reservation, the worktree,
// the sessions of the roles and the calls of the roles in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"

	_ "modernc.org/sqlite"
)

// ErrSlotBusy means every slot is reserved, so no new attempt was created.
var ErrSlotBusy = errors.New("нет свободного слота")

// ErrAttemptActive means the task already has an active attempt.
var ErrAttemptActive = errors.New("по задаче уже есть активная попытка")

// ErrNotFound means no record exists for the requested identity.
var ErrNotFound = errors.New("запись отсутствует в хранилище")

// ErrInvalid means the input cannot identify a task or a slot limit.
var ErrInvalid = errors.New("недопустимые данные для резервирования")

// ErrWorkspaceAssigned means the task already has its one worktree and branch.
var ErrWorkspaceAssigned = errors.New("у задачи уже назначены worktree и ветка")

// ErrCallActive means an attempt has a call that is not confirmed stopped, so its slot stays reserved.
var ErrCallActive = errors.New("по попытке есть незавершённый вызов, состояние процесса неизвестно")

// StateActive marks the one attempt that currently owns the task.
const StateActive = "active"

// StateSuperseded marks an attempt that ended without success and gave the task away to a new
// attempt after an explicit new input (Reissue): it keeps its journal, calls, notices and pull
// request, and owns the task no more.
const StateSuperseded = "superseded"

// States of one call of a role.
const (
	// CallActive means the process of the call is running and nobody has confirmed its end.
	CallActive = "active"
	// CallStopped means the process of the call and its descendants are confirmed stopped.
	CallStopped = "stopped"
	// CallUnknown means the executor could not confirm whether the process is stopped.
	CallUnknown = "unknown"
)

const schema = `
CREATE TABLE IF NOT EXISTS tasks (
	id         INTEGER PRIMARY KEY,
	repo_id    TEXT NOT NULL,
	issue_id   TEXT NOT NULL,
	number     INTEGER NOT NULL,
	title      TEXT NOT NULL,
	body       TEXT NOT NULL,
	url        TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE (repo_id, issue_id)
);
CREATE TABLE IF NOT EXISTS attempts (
	id          INTEGER PRIMARY KEY,
	task_id     INTEGER NOT NULL REFERENCES tasks(id),
	state       TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	stage       TEXT NOT NULL DEFAULT '',
	reason      TEXT NOT NULL DEFAULT '',
	sha         TEXT NOT NULL DEFAULT '',
	issue_body  TEXT NOT NULL DEFAULT '',
	merge_sha   TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS attempts_active ON attempts(task_id) WHERE state = 'active';
CREATE TABLE IF NOT EXISTS slots (
	number      INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL UNIQUE REFERENCES attempts(id),
	reserved_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workspaces (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
	path    TEXT NOT NULL,
	branch  TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	task_id    INTEGER NOT NULL REFERENCES tasks(id),
	role       TEXT NOT NULL,
	session_id TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (task_id, role)
);
CREATE TABLE IF NOT EXISTS calls (
	id              INTEGER PRIMARY KEY,
	attempt_id      INTEGER NOT NULL REFERENCES attempts(id),
	role            TEXT NOT NULL,
	mark            TEXT NOT NULL,
	state           TEXT NOT NULL,
	session_id      TEXT NOT NULL,
	output          TEXT NOT NULL,
	error           TEXT NOT NULL,
	started_at      TEXT NOT NULL,
	finished_at     TEXT NOT NULL,
	stop_checked_at TEXT NOT NULL DEFAULT '',
	posted_at       TEXT NOT NULL DEFAULT '',
	reported_at     TEXT NOT NULL DEFAULT ''
);
`

// Task is one issue of one target project, identified by the pair RepoID and IssueID.
type Task struct {
	ID        int64
	RepoID    string
	IssueID   string
	Number    int
	Title     string
	Body      string
	URL       string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Attempt is one reservation of a task by the coordinator. Stage is where the attempt stands,
// Reason why it reached the stage and SHA the commit the stage belongs to. IssueBody is the body
// of the issue as it was when the attempt was reserved: the acceptance criteria the task was
// assigned with; the body of the task is refreshed by every connection of the issue. MergeSHA
// is the commit GitHub named as the result of the merge of the pull request of the attempt: it
// is kept apart from the HEAD and stays empty until the merge is confirmed.
type Attempt struct {
	ID        int64
	TaskID    int64
	State     string
	CreatedAt time.Time
	Stage     string
	Reason    string
	SHA       string
	MergeSHA  string
	IssueBody string
}

// Slot is one place from the common limit of simultaneously running agents.
type Slot struct {
	Number     int
	AttemptID  int64
	ReservedAt time.Time
}

// Reservation is the result of reserving a task and a slot together.
type Reservation struct {
	Task    Task
	Attempt Attempt
	Slot    Slot
}

// Workspace is the one worktree and branch a task keeps until the end of work on its pull request.
type Workspace struct {
	TaskID int64
	Path   string
	Branch string
}

// Session is the Kilo session learned from the calls of one role for one task.
type Session struct {
	TaskID    int64
	Role      string
	ID        string
	UpdatedAt time.Time
}

// Call is one run of a role for an attempt. FinishedAt is zero until the call ends. Mark reaches
// every process of the call in its environment and lets a later check find the ones still running.
// PostedAt is the time the run handed the call to the executor of its container: from then on the
// role may start. It is zero while that did not happen — always in the local mode —, so the role
// could not have started, whatever confirmed the stop. Session is the ID of the session of the
// role: it may come to the record before the end of the role, while the call runs (SaveCallSession),
// so it does not tell that the record has its report. ReportedAt is the time the executor told how
// the call ended and the record got its report, with or without a session and a log: it is zero
// while the executor never did — the call did not reach it, it lost the call, it vanished or a
// restart cut the run off — and always in the local mode, where the end comes from FinishCall.
// StopCheckedAt is the time a check (Recheck) confirmed the stop of the call after the run that
// made the call stopped speaking for it, as after a restart of the coordinator; it is zero while
// no check did, also for a call whose stop the run itself confirmed by its inspection.
type Call struct {
	ID            int64
	AttemptID     int64
	Role          string
	Mark          string
	State         string
	Session       string
	Output        string
	Err           string
	StartedAt     time.Time
	FinishedAt    time.Time
	StopCheckedAt time.Time
	PostedAt      time.Time
	ReportedAt    time.Time
}

// Store is an open SQLite database.
type Store struct {
	db   *sql.DB
	path string
	// Now is the time the term of the right to act on an attempt is counted by: the package
	// function now, until a test moves the time itself instead of waiting for a term to run out.
	// Nothing else writes it: the processes that share a store read one clock.
	Now func() time.Time
}

// Open opens the database at path, creating it with the schema when missing. A database created
// by the former schema gets the tables and columns added since.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: путь к базе пуст", ErrInvalid)
	}
	dsn := "file:" + url.PathEscape(path) + "?_txlock=immediate" +
		"&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	for _, part := range []string{schema, historySchema, metaSchema, snapshotSchema} {
		if _, err := db.Exec(part); err != nil {
			db.Close()
			return nil, fmt.Errorf("база %s: схема: %w", path, err)
		}
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	return &Store{db: db, path: path, Now: now}, nil
}

// OpenReadonly opens the database at path for reading only: the file is not created, the
// tables of a former schema are not added, and every write fails. The panel of the owner reads
// the stored state this way, apart from the coordinator that writes it. A database that cannot
// be read is an error; a database of a former schema is ErrSchema, since only the coordinator
// of the current version brings it to the current one.
func OpenReadonly(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: путь к базе пуст", ErrInvalid)
	}
	dsn := "file:" + url.PathEscape(path) + "?mode=ro&_pragma=busy_timeout(5000)" +
		"&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("база %s: %w", path, err)
	}
	if err := checkSchema(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("база %s: %w; запустите координатор этой версии, панель базу не обновляет", path, err)
	}
	return &Store{db: db, path: path, Now: now}, nil
}

// Close releases the database.
func (s *Store) Close() error {
	return s.db.Close()
}

// Path returns the path the database was opened by, as it was given to Open or OpenReadonly.
// The settings of the installation live in the directory of the database, so a reader of a
// policy that holds the store finds the file of the defaults without a flag of its own.
func (s *Store) Path() string {
	return s.path
}

// SaveTask stores the issue or updates the existing task with the same project and issue identity.
func (s *Store) SaveTask(ctx context.Context, issue github.Issue) (Task, error) {
	if err := validate(issue); err != nil {
		return Task{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, fmt.Errorf("сохранение задачи: %w", err)
	}
	defer tx.Rollback()
	task, err := upsertTask(ctx, tx, issue, now())
	if err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, fmt.Errorf("сохранение задачи: %w", err)
	}
	return task, nil
}

// Task returns the task stored for the project and issue identity.
func (s *Store) Task(ctx context.Context, repoID, issueID string) (Task, error) {
	if repoID == "" || issueID == "" {
		return Task{}, fmt.Errorf("%w: идентичность ТП и issue должна быть заполнена", ErrInvalid)
	}
	row := s.db.QueryRowContext(ctx, `SELECT id, repo_id, issue_id, number, title, body, url, created_at, updated_at
		FROM tasks WHERE repo_id = ? AND issue_id = ?`, repoID, issueID)
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, fmt.Errorf("issue %s: %w", issueID, ErrNotFound)
	}
	return task, err
}

// ActiveAttempt returns the active attempt of the task with its stage, or ErrNotFound when it
// has none.
func (s *Store) ActiveAttempt(ctx context.Context, taskID int64) (Attempt, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, task_id, state, created_at, stage, reason, sha, issue_body, merge_sha
		FROM attempts WHERE task_id = ? AND state = ?`, taskID, StateActive)
	attempt, err := scanAttempt(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, fmt.Errorf("задача %d: %w", taskID, ErrNotFound)
	}
	return attempt, err
}

// Slot returns the slot reserved by the attempt, or ErrNotFound when the attempt holds none.
func (s *Store) Slot(ctx context.Context, attemptID int64) (Slot, error) {
	row := s.db.QueryRowContext(ctx, `SELECT number, attempt_id, reserved_at FROM slots WHERE attempt_id = ?`, attemptID)
	slot, err := scanSlot(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Slot{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return slot, err
}

// Reserve saves the task, creates its active attempt and reserves the lowest free slot
// of the slotLimit in one transaction. When the task already has an active attempt or
// every slot is busy, it returns ErrAttemptActive or ErrSlotBusy and changes nothing; nor
// does it change anything when an active attempt of another task holds a path or a shared
// resource the issue declares (ErrResourceHeld).
func (s *Store) Reserve(ctx context.Context, issue github.Issue, slotLimit int) (Reservation, error) {
	if slotLimit < 1 {
		return Reservation{}, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, slotLimit)
	}
	if err := validate(issue); err != nil {
		return Reservation{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Reservation{}, fmt.Errorf("резервирование: %w", err)
	}
	defer tx.Rollback()

	now := now()
	task, err := upsertTask(ctx, tx, issue, now)
	if err != nil {
		return Reservation{}, err
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM attempts WHERE task_id = ? AND state = ?`,
		task.ID, StateActive).Scan(&active); err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	if active > 0 {
		return Reservation{}, fmt.Errorf("issue %s: %w", issue.IssueID, ErrAttemptActive)
	}
	return startAttempt(ctx, tx, task, now, slotLimit)
}

// Reissue reserves the task anew after its attempt ended without success, in one transaction as
// Reserve does: the former attempt — former, the active attempt of the task, standing in the
// stage unsuccessful — gets the state superseded, a new active attempt is created with the body
// of the issue as read now, and the lowest free slot of the slotLimit is reserved for it. The
// judgement that the new input is explicit is the caller's — the queue sees the label put on
// the issue again after the attempt ended —; the store keeps the rule: an attempt that is not
// the active one of the task or does not stand in unsuccessful owns the task still and is not
// issued anew (ErrAttemptActive), and a busy slot changes nothing (ErrSlotBusy).
func (s *Store) Reissue(ctx context.Context, issue github.Issue, slotLimit int, former int64) (Reservation, error) {
	if slotLimit < 1 {
		return Reservation{}, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, slotLimit)
	}
	if former < 1 {
		return Reservation{}, fmt.Errorf("%w: идентификатор прежней попытки должен быть положительным, получен %d",
			ErrInvalid, former)
	}
	if err := validate(issue); err != nil {
		return Reservation{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Reservation{}, fmt.Errorf("повторная выдача: %w", err)
	}
	defer tx.Rollback()

	now := now()
	task, err := upsertTask(ctx, tx, issue, now)
	if err != nil {
		return Reservation{}, err
	}
	var id int64
	var stage string
	err = tx.QueryRowContext(ctx, `SELECT id, stage FROM attempts WHERE task_id = ? AND state = ?`, task.ID, StateActive).
		Scan(&id, &stage)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Reservation{}, fmt.Errorf("issue %s: %w", issue.IssueID, ErrAttemptActive)
	case err != nil:
		return Reservation{}, fmt.Errorf("повторная выдача задачи %d: %w", task.ID, err)
	case id != former || stage != StageUnsuccessful:
		return Reservation{}, fmt.Errorf("issue %s: %w", issue.IssueID, ErrAttemptActive)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET state = ? WHERE id = ?`, StateSuperseded, id); err != nil {
		return Reservation{}, fmt.Errorf("повторная выдача задачи %d: %w", task.ID, err)
	}
	return startAttempt(ctx, tx, task, now, slotLimit)
}

// startAttempt inserts the active attempt of the task with the body of the issue, reserves the
// lowest free slot of the slotLimit for it and commits, inside tx. Before that the task takes
// what the body declares — the paths and the shared resources of its section "Затрагивает" —,
// and an attempt of another task holding a crossing one refuses the reserve with
// ErrResourceHeld: the check and the insert are one transaction, as the check of the active
// attempt is. A busy slot inserts nothing and leaves the transaction to the rollback of the
// caller.
func startAttempt(ctx context.Context, tx *sql.Tx, task Task, now time.Time, slotLimit int) (Reservation, error) {
	if err := heldIn(ctx, tx, task); err != nil {
		return Reservation{}, err
	}
	attempt, err := tx.ExecContext(ctx, `INSERT INTO attempts (task_id, state, created_at, stage, issue_body)
		VALUES (?, ?, ?, ?, ?)`, task.ID, StateActive, formatTime(now), StageDeveloping, task.Body)
	if err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	attemptID, err := attempt.LastInsertId()
	if err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	slot, err := insertSlot(ctx, tx, attemptID, slotLimit, now)
	if err != nil {
		return Reservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	return Reservation{
		Task: task,
		Attempt: Attempt{ID: attemptID, TaskID: task.ID, State: StateActive, CreatedAt: now, Stage: StageDeveloping,
			IssueBody: task.Body},
		Slot: slot,
	}, nil
}

// TakeSlot reserves the lowest free slot of the slotLimit for the active attempt in one
// transaction, as the dispatcher does before the next call of the same attempt. An attempt
// that already holds a slot keeps it. ErrSlotBusy leaves no slot.
func (s *Store) TakeSlot(ctx context.Context, attemptID int64, slotLimit int) (Slot, error) {
	if attemptID < 1 {
		return Slot{}, fmt.Errorf("%w: идентификатор попытки должен быть положительным, получен %d", ErrInvalid, attemptID)
	}
	if slotLimit < 1 {
		return Slot{}, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, slotLimit)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Slot{}, fmt.Errorf("резервирование слота: %w", err)
	}
	defer tx.Rollback()
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM attempts WHERE id = ?`, attemptID).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Slot{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
		}
		return Slot{}, fmt.Errorf("резервирование слота: %w", err)
	}
	if state != StateActive {
		return Slot{}, fmt.Errorf("попытка %d: %w: попытка в состоянии %s", attemptID, ErrInvalid, state)
	}
	now := now()
	if slot, err := scanSlot(tx.QueryRowContext(ctx, `SELECT number, attempt_id, reserved_at FROM slots WHERE attempt_id = ?`,
		attemptID)); err == nil {
		return slot, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Slot{}, fmt.Errorf("резервирование слота: %w", err)
	}
	slot, err := insertSlot(ctx, tx, attemptID, slotLimit, now)
	if err != nil {
		return Slot{}, err
	}
	if err := tx.Commit(); err != nil {
		return Slot{}, fmt.Errorf("резервирование слота: %w", err)
	}
	return slot, nil
}

// ReleaseSlot frees the slot of the attempt in one transaction once every call of the attempt
// is confirmed stopped. While a call is active or unknown the slot stays reserved and
// ErrCallActive is returned. ErrNotFound means the attempt holds no slot.
func (s *Store) ReleaseSlot(ctx context.Context, attemptID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("освобождение слота: %w", err)
	}
	defer tx.Rollback()
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM calls WHERE attempt_id = ? AND state <> ?`,
		attemptID, CallStopped).Scan(&pending); err != nil {
		return fmt.Errorf("освобождение слота: %w", err)
	}
	if pending > 0 {
		return fmt.Errorf("попытка %d: %w: вызовов без подтверждения %d", attemptID, ErrCallActive, pending)
	}
	freed, err := tx.ExecContext(ctx, `DELETE FROM slots WHERE attempt_id = ?`, attemptID)
	if err != nil {
		return fmt.Errorf("освобождение слота: %w", err)
	}
	if count, err := freed.RowsAffected(); err != nil {
		return fmt.Errorf("освобождение слота: %w", err)
	} else if count == 0 {
		return fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("освобождение слота: %w", err)
	}
	return nil
}

// Workspace returns the worktree and branch of the task, or ErrNotFound when it has none.
func (s *Store) Workspace(ctx context.Context, taskID int64) (Workspace, error) {
	var workspace Workspace
	if err := s.db.QueryRowContext(ctx, `SELECT task_id, path, branch FROM workspaces WHERE task_id = ?`, taskID).
		Scan(&workspace.TaskID, &workspace.Path, &workspace.Branch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Workspace{}, fmt.Errorf("задача %d: %w", taskID, ErrNotFound)
		}
		return Workspace{}, fmt.Errorf("чтение worktree задачи %d: %w", taskID, err)
	}
	return workspace, nil
}

// SetWorkspace assigns the one worktree and branch of the task in one transaction. The path
// must be absolute and the branch filled. A task that already has them keeps the former
// ones: ErrWorkspaceAssigned changes nothing.
func (s *Store) SetWorkspace(ctx context.Context, taskID int64, path, branch string) (Workspace, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || branch == "" {
		return Workspace{}, fmt.Errorf("%w: путь worktree должен быть абсолютным, а ветка заполнена, получены %q и %q",
			ErrInvalid, path, branch)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Workspace{}, fmt.Errorf("назначение worktree: %w", err)
	}
	defer tx.Rollback()
	var tasks, assigned int
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM tasks WHERE id = ?), (SELECT count(*) FROM workspaces WHERE task_id = ?)`,
		taskID, taskID).Scan(&tasks, &assigned); err != nil {
		return Workspace{}, fmt.Errorf("назначение worktree: %w", err)
	}
	if tasks == 0 {
		return Workspace{}, fmt.Errorf("задача %d: %w", taskID, ErrNotFound)
	}
	if assigned > 0 {
		return Workspace{}, fmt.Errorf("задача %d: %w", taskID, ErrWorkspaceAssigned)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO workspaces (task_id, path, branch) VALUES (?, ?, ?)`,
		taskID, path, branch); err != nil {
		return Workspace{}, fmt.Errorf("назначение worktree: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, fmt.Errorf("назначение worktree: %w", err)
	}
	return Workspace{TaskID: taskID, Path: path, Branch: branch}, nil
}

// Session returns the saved session of the role for the task, or ErrNotFound when the role has none.
func (s *Store) Session(ctx context.Context, taskID int64, role string) (Session, error) {
	var session Session
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT task_id, role, session_id, updated_at FROM sessions WHERE task_id = ? AND role = ?`,
		taskID, role).Scan(&session.TaskID, &session.Role, &session.ID, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, fmt.Errorf("задача %d, роль %s: %w", taskID, role, ErrNotFound)
	}
	if err != nil {
		return Session{}, fmt.Errorf("чтение сессии роли %s: %w", role, err)
	}
	session.UpdatedAt, err = parseTime(updated)
	return session, err
}

// StartCall records the active call of the role with its mark for the attempt before its process
// starts. While the attempt has a call that is not confirmed stopped, no second call starts:
// ErrCallActive.
func (s *Store) StartCall(ctx context.Context, attemptID int64, role, mark string) (Call, error) {
	if role == "" || mark == "" {
		return Call{}, fmt.Errorf("%w: роль и метка вызова должны быть заполнены, получены %q и %q",
			ErrInvalid, role, mark)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Call{}, fmt.Errorf("начало вызова: %w", err)
	}
	defer tx.Rollback()
	var attempts, pending int
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM attempts WHERE id = ?),
		(SELECT count(*) FROM calls WHERE attempt_id = ? AND state <> ?)`, attemptID, attemptID, CallStopped).
		Scan(&attempts, &pending); err != nil {
		return Call{}, fmt.Errorf("начало вызова: %w", err)
	}
	if attempts == 0 {
		return Call{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if pending > 0 {
		return Call{}, fmt.Errorf("попытка %d: %w: без подтверждения %d", attemptID, ErrCallActive, pending)
	}
	now := now()
	started, err := tx.ExecContext(ctx, `INSERT INTO calls (attempt_id, role, mark, state, session_id, output, error, started_at, finished_at)
		VALUES (?, ?, ?, ?, '', '', '', ?, '')`, attemptID, role, mark, CallActive, formatTime(now))
	if err != nil {
		return Call{}, fmt.Errorf("начало вызова: %w", err)
	}
	id, err := started.LastInsertId()
	if err != nil {
		return Call{}, fmt.Errorf("начало вызова: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Call{}, fmt.Errorf("начало вызова: %w", err)
	}
	return Call{ID: id, AttemptID: attemptID, Role: role, Mark: mark, State: CallActive, StartedAt: now}, nil
}

// FinishCall stores what the executor observed at the end of the call: the state of its process,
// the session ID, the link to the full output and the failure text. Observing the same call again
// updates its record instead of adding one.
func (s *Store) FinishCall(ctx context.Context, call Call) error {
	if call.State != CallStopped && call.State != CallUnknown {
		return fmt.Errorf("%w: состояние вызова должно быть %q или %q, получено %q",
			ErrInvalid, CallStopped, CallUnknown, call.State)
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE calls SET state = ?, session_id = ?, output = ?, error = ?, finished_at = ?
		WHERE id = ?`, call.State, call.Session, call.Output, call.Err, formatTime(now()), call.ID)
	if err != nil {
		return fmt.Errorf("завершение вызова %d: %w", call.ID, err)
	}
	if count, err := updated.RowsAffected(); err != nil {
		return fmt.Errorf("завершение вызова %d: %w", call.ID, err)
	} else if count == 0 {
		return fmt.Errorf("вызов %d: %w", call.ID, ErrNotFound)
	}
	return nil
}

// SettleCall records the state of the process of the call and the reason at its end unless its
// stop is already confirmed: a record that is stopped stands as it is, whatever a later writer
// learned. The report of the executor is saved apart (SaveCallReport) and is never touched here.
// checked says the record comes from a check of the call that confirmed the stop, as after a
// restart of the coordinator, and not from the run that made the call: the time of the check is
// kept with the end and is written once, together with it. A check that did not confirm the stop
// leaves the call without the time. It reports whether the record was written.
func (s *Store) SettleCall(ctx context.Context, call Call, checked bool) (bool, error) {
	if call.State != CallStopped && call.State != CallUnknown {
		return false, fmt.Errorf("%w: состояние вызова должно быть %q или %q, получено %q",
			ErrInvalid, CallStopped, CallUnknown, call.State)
	}
	at := now()
	mark := ""
	if checked && call.State == CallStopped {
		mark = formatTime(at)
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE calls SET state = ?, error = ?, finished_at = ?, stop_checked_at = ?
		WHERE id = ? AND state <> ?`, call.State, call.Err, formatTime(at), mark, call.ID, CallStopped)
	if err != nil {
		return false, fmt.Errorf("завершение вызова %d: %w", call.ID, err)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("завершение вызова %d: %w", call.ID, err)
	}
	if count == 1 {
		return true, nil
	}
	// Nothing was written: the call is gone, or another check confirmed its stop first.
	if _, err := s.Call(ctx, call.ID); err != nil {
		return false, fmt.Errorf("завершение вызова %d: %w", call.ID, err)
	}
	return false, nil
}

// PostCall records that the run handed the call to the executor of its container: from then on
// the role may start. The time is written once: a call that was posted already stays as it is.
func (s *Store) PostCall(ctx context.Context, callID int64) error {
	updated, err := s.db.ExecContext(ctx, `UPDATE calls SET posted_at = ? WHERE id = ? AND posted_at = ''`,
		formatTime(now()), callID)
	if err != nil {
		return fmt.Errorf("передача вызова %d исполнителю: %w", callID, err)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return fmt.Errorf("передача вызова %d исполнителю: %w", callID, err)
	}
	if count == 1 {
		return nil
	}
	// Nothing was written: the call is gone, or it was posted already.
	if _, err := s.Call(ctx, callID); err != nil {
		return fmt.Errorf("передача вызова %d исполнителю: %w", callID, err)
	}
	return nil
}

// SaveCallReport stores the report of the executor for the call — the session ID, the link to the
// full output and the failure text of the role — unless a report is in the record already: the
// first report stands, and a writer that learned less does not replace it. A report is told by
// the output or by the time of the report in the record. The session ID does not tell it: it may
// be in the record before the end of the role (SaveCallSession). Nor does the error: it may hold
// the reason of a check that ended the call. The time the report came is kept with it
// (ReportedAt). The state and the time of the end are not touched: they are settled apart
// (SettleCall). It reports whether the record was written.
func (s *Store) SaveCallReport(ctx context.Context, call Call) (bool, error) {
	updated, err := s.db.ExecContext(ctx, `UPDATE calls SET session_id = ?, output = ?, error = ?, reported_at = ?
		WHERE id = ? AND output = '' AND reported_at = ''`, call.Session, call.Output, call.Err, formatTime(now()),
		call.ID)
	if err != nil {
		return false, fmt.Errorf("отчёт вызова %d: %w", call.ID, err)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("отчёт вызова %d: %w", call.ID, err)
	}
	if count == 1 {
		return true, nil
	}
	// Nothing was written: the call is gone, or its report is already there.
	if _, err := s.Call(ctx, call.ID); err != nil {
		return false, fmt.Errorf("отчёт вызова %d: %w", call.ID, err)
	}
	return false, nil
}

// SaveCallSession stores the session ID of the call in its record before the end of the role, as
// the coordinator does when a poll of the executor brought the number while the call runs. The
// number alone is no report: the time of the report (ReportedAt), the output, the error, the
// state and the times of the record stay as they are. The number is written when the record has
// none — a number that is in the record already stands, and the same number again is no error.
// ErrNotFound means the call does not exist.
func (s *Store) SaveCallSession(ctx context.Context, callID int64, sessionID string) error {
	updated, err := s.db.ExecContext(ctx, `UPDATE calls SET session_id = ? WHERE id = ? AND session_id = ''`,
		sessionID, callID)
	if err != nil {
		return fmt.Errorf("номер сессии вызова %d: %w", callID, err)
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return fmt.Errorf("номер сессии вызова %d: %w", callID, err)
	}
	if count == 1 {
		return nil
	}
	// Nothing was written: the call is gone, or its number is in the record already.
	if _, err := s.Call(ctx, callID); err != nil {
		return fmt.Errorf("номер сессии вызова %d: %w", callID, err)
	}
	return nil
}

// Call returns the stored call, or ErrNotFound when it does not exist.
func (s *Store) Call(ctx context.Context, id int64) (Call, error) {
	call, err := scanCall(s.db.QueryRowContext(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Call{}, fmt.Errorf("вызов %d: %w", id, ErrNotFound)
	}
	return call, err
}

// UnconfirmedCall returns the call of the attempt whose process is not confirmed stopped, or
// ErrNotFound when the attempt has none.
func (s *Store) UnconfirmedCall(ctx context.Context, attemptID int64) (Call, error) {
	call, err := scanCall(s.db.QueryRowContext(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE attempt_id = ? AND state <> ? ORDER BY id DESC LIMIT 1`, attemptID, CallStopped))
	if errors.Is(err, sql.ErrNoRows) {
		return Call{}, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return call, err
}

// FreeSlot reports whether a slot of the slotLimit is free for the attempt to take with its
// next call. The check takes nothing: the call itself reserves the slot.
func (s *Store) FreeSlot(ctx context.Context, slotLimit int) (bool, error) {
	if slotLimit < 1 {
		return false, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, slotLimit)
	}
	number, err := freeSlot(ctx, s.db, slotLimit)
	return number > 0, err
}

// UnjournaledCall returns the last call of the role of the attempt that no entry of the journal
// names, or ErrNotFound when every call has its entry. The records of the calls are read apart
// from the journal: a coordinator that stopped between the end of a call and its entry leaves
// the call without one.
func (s *Store) UnjournaledCall(ctx context.Context, attemptID int64, role string) (Call, error) {
	call, err := scanCall(s.db.QueryRowContext(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE attempt_id = ? AND role = ? AND NOT EXISTS (SELECT 1 FROM events WHERE events.call_id = calls.id)
		ORDER BY id DESC LIMIT 1`, attemptID, role))
	if errors.Is(err, sql.ErrNoRows) {
		return Call{}, fmt.Errorf("попытка %d, роль %s: %w", attemptID, role, ErrNotFound)
	}
	return call, err
}

// UnconfirmedCalls lists the calls of every attempt whose process is not confirmed stopped,
// oldest first. An empty list means that every call is confirmed stopped.
func (s *Store) UnconfirmedCalls(ctx context.Context) ([]Call, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE state <> ? ORDER BY id`, CallStopped)
	if err != nil {
		return nil, fmt.Errorf("поиск вызовов без подтверждения: %w", err)
	}
	defer rows.Close()
	var calls []Call
	for rows.Next() {
		call, err := scanCall(rows)
		if err != nil {
			return nil, fmt.Errorf("поиск вызовов без подтверждения: %w", err)
		}
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("поиск вызовов без подтверждения: %w", err)
	}
	return calls, nil
}

// Attempt returns the attempt by its ID, or ErrNotFound when there is none.
func (s *Store) Attempt(ctx context.Context, id int64) (Attempt, error) {
	attempt, err := scanAttempt(s.db.QueryRowContext(ctx, `SELECT id, task_id, state, created_at, stage, reason, sha, issue_body, merge_sha FROM attempts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, fmt.Errorf("попытка %d: %w", id, ErrNotFound)
	}
	return attempt, err
}

// SaveSession stores the session of the role for the task, replacing the former session of the same pair.
func (s *Store) SaveSession(ctx context.Context, taskID int64, role, sessionID string) error {
	if role == "" || sessionID == "" {
		return fmt.Errorf("%w: роль и идентификатор сессии должны быть заполнены, получены %q и %q", ErrInvalid, role, sessionID)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sessions (task_id, role, session_id, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (task_id, role) DO UPDATE SET session_id = excluded.session_id, updated_at = excluded.updated_at`,
		taskID, role, sessionID, formatTime(now())); err != nil {
		return fmt.Errorf("сохранение сессии роли %s: %w", role, err)
	}
	return nil
}

func validate(issue github.Issue) error {
	if issue.RepoID == "" || issue.IssueID == "" {
		return fmt.Errorf("%w: идентичность ТП и issue должна быть заполнена", ErrInvalid)
	}
	return nil
}

func upsertTask(ctx context.Context, tx *sql.Tx, issue github.Issue, now time.Time) (Task, error) {
	stamp := formatTime(now)
	row := tx.QueryRowContext(ctx, `INSERT INTO tasks (repo_id, issue_id, number, title, body, url, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (repo_id, issue_id) DO UPDATE SET
			number = excluded.number, title = excluded.title, body = excluded.body,
			url = excluded.url, updated_at = excluded.updated_at
		RETURNING id, repo_id, issue_id, number, title, body, url, created_at, updated_at`,
		issue.RepoID, issue.IssueID, issue.Number, issue.Title, issue.Body, issue.URL, stamp, stamp)
	task, err := scanTask(row)
	if err != nil {
		return Task{}, fmt.Errorf("сохранение issue %s: %w", issue.IssueID, err)
	}
	return task, nil
}

// insertSlot reserves the lowest free slot of the slotLimit for the attempt inside tx.
// When every slot is busy it returns ErrSlotBusy and inserts nothing.
func insertSlot(ctx context.Context, tx *sql.Tx, attemptID int64, slotLimit int, now time.Time) (Slot, error) {
	number, err := freeSlot(ctx, tx, slotLimit)
	if err != nil {
		return Slot{}, err
	}
	if number == 0 {
		return Slot{}, fmt.Errorf("попытка %d: %w", attemptID, ErrSlotBusy)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO slots (number, attempt_id, reserved_at) VALUES (?, ?, ?)`,
		number, attemptID, formatTime(now)); err != nil {
		return Slot{}, fmt.Errorf("резервирование слота %d: %w", number, err)
	}
	return Slot{Number: number, AttemptID: attemptID, ReservedAt: now}, nil
}

// querier is what a connection and a transaction have in common for a query.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// freeSlot returns the lowest free slot of the slotLimit inside q, 0 when every slot is busy.
func freeSlot(ctx context.Context, q querier, slotLimit int) (int, error) {
	rows, err := q.QueryContext(ctx, `SELECT number FROM slots WHERE number <= ? ORDER BY number`, slotLimit)
	if err != nil {
		return 0, fmt.Errorf("поиск свободного слота: %w", err)
	}
	defer rows.Close()
	free := 1
	for rows.Next() {
		var taken int
		if err := rows.Scan(&taken); err != nil {
			return 0, fmt.Errorf("поиск свободного слота: %w", err)
		}
		if taken == free {
			free++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("поиск свободного слота: %w", err)
	}
	if free > slotLimit {
		return 0, nil
	}
	return free, nil
}

func scanTask(row scanner) (Task, error) {
	var task Task
	var created, updated string
	err := row.Scan(&task.ID, &task.RepoID, &task.IssueID, &task.Number, &task.Title, &task.Body, &task.URL, &created, &updated)
	if err != nil {
		return Task{}, err
	}
	if task.CreatedAt, err = parseTime(created); err != nil {
		return Task{}, err
	}
	task.UpdatedAt, err = parseTime(updated)
	return task, err
}

func scanAttempt(row scanner) (Attempt, error) {
	var attempt Attempt
	var created string
	err := row.Scan(&attempt.ID, &attempt.TaskID, &attempt.State, &created, &attempt.Stage, &attempt.Reason, &attempt.SHA,
		&attempt.IssueBody, &attempt.MergeSHA)
	if err != nil {
		return Attempt{}, err
	}
	attempt.CreatedAt, err = parseTime(created)
	return attempt, err
}

// Confirmed reports whether the result of the task is confirmed in the working branch and its
// issue is confirmed closed: its active attempt keeps the commit of the merge and reached the
// stage done, where the closing of the issue is confirmed by an event of GitHub that came after
// the result. Until then the tasks that need the result wait; a task without an active attempt
// has no confirmed result either.
func (s *Store) Confirmed(ctx context.Context, taskID int64) (bool, error) {
	attempt, err := s.ActiveAttempt(ctx, taskID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return attempt.Stage == StageDone && attempt.MergeSHA != "", nil
}

func scanSlot(row *sql.Row) (Slot, error) {
	var slot Slot
	var reserved string
	err := row.Scan(&slot.Number, &slot.AttemptID, &reserved)
	if err != nil {
		return Slot{}, err
	}
	slot.ReservedAt, err = parseTime(reserved)
	return slot, err
}

func scanCall(row scanner) (Call, error) {
	var call Call
	var started, finished, checked, posted, reported string
	err := row.Scan(&call.ID, &call.AttemptID, &call.Role, &call.Mark, &call.State, &call.Session, &call.Output,
		&call.Err, &started, &finished, &checked, &posted, &reported)
	if err != nil {
		return Call{}, err
	}
	if call.StartedAt, err = parseTime(started); err != nil {
		return Call{}, err
	}
	if finished != "" {
		if call.FinishedAt, err = parseTime(finished); err != nil {
			return Call{}, err
		}
	}
	if checked != "" {
		if call.StopCheckedAt, err = parseTime(checked); err != nil {
			return Call{}, err
		}
	}
	if posted != "" {
		if call.PostedAt, err = parseTime(posted); err != nil {
			return Call{}, err
		}
	}
	if reported != "" {
		if call.ReportedAt, err = parseTime(reported); err != nil {
			return Call{}, err
		}
	}
	return call, err
}

// now returns the UTC time without the monotonic reading, so returned values equal stored ones.
func now() time.Time {
	return time.Now().UTC().Round(0)
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, value)
}
