// Package store keeps the task, its active attempt and the slot reservation in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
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

// StateActive marks the one attempt that currently owns the task.
const StateActive = "active"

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
	id         INTEGER PRIMARY KEY,
	task_id    INTEGER NOT NULL REFERENCES tasks(id),
	state      TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS attempts_active ON attempts(task_id) WHERE state = 'active';
CREATE TABLE IF NOT EXISTS slots (
	number      INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL UNIQUE REFERENCES attempts(id),
	reserved_at TEXT NOT NULL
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

// Attempt is one reservation of a task by the coordinator.
type Attempt struct {
	ID        int64
	TaskID    int64
	State     string
	CreatedAt time.Time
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

// Store is an open SQLite database.
type Store struct {
	db *sql.DB
}

// Open opens the database at path, creating it with the schema when missing.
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
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("база %s: схема: %w", path, err)
	}
	return &Store{db: db}, nil
}

// Close releases the database.
func (s *Store) Close() error {
	return s.db.Close()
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

// ActiveAttempt returns the active attempt of the task, or ErrNotFound when it has none.
func (s *Store) ActiveAttempt(ctx context.Context, taskID int64) (Attempt, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, task_id, state, created_at FROM attempts
		WHERE task_id = ? AND state = ?`, taskID, StateActive)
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
// every slot is busy, it returns ErrAttemptActive or ErrSlotBusy and changes nothing.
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
	number, err := freeSlot(ctx, tx, slotLimit)
	if err != nil {
		return Reservation{}, err
	}
	if number == 0 {
		return Reservation{}, fmt.Errorf("issue %s: %w", issue.IssueID, ErrSlotBusy)
	}
	attempt, err := tx.ExecContext(ctx, `INSERT INTO attempts (task_id, state, created_at) VALUES (?, ?, ?)`,
		task.ID, StateActive, formatTime(now))
	if err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	attemptID, err := attempt.LastInsertId()
	if err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO slots (number, attempt_id, reserved_at) VALUES (?, ?, ?)`,
		number, attemptID, formatTime(now)); err != nil {
		return Reservation{}, fmt.Errorf("резервирование слота %d: %w", number, err)
	}
	if err := tx.Commit(); err != nil {
		return Reservation{}, fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	return Reservation{
		Task:    task,
		Attempt: Attempt{ID: attemptID, TaskID: task.ID, State: StateActive, CreatedAt: now},
		Slot:    Slot{Number: number, AttemptID: attemptID, ReservedAt: now},
	}, nil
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

func freeSlot(ctx context.Context, tx *sql.Tx, slotLimit int) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT number FROM slots WHERE number <= ? ORDER BY number`, slotLimit)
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

func scanTask(row *sql.Row) (Task, error) {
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

func scanAttempt(row *sql.Row) (Attempt, error) {
	var attempt Attempt
	var created string
	err := row.Scan(&attempt.ID, &attempt.TaskID, &attempt.State, &created)
	if err != nil {
		return Attempt{}, err
	}
	attempt.CreatedAt, err = parseTime(created)
	return attempt, err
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
