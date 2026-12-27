package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// m1Schema is the schema of the database of M1 as the build of 0c3f7b8 leaves it: the base
// tables of store.go, history.go and meta.go and the index of the interruptions that the
// migration of M1 creates. The copy stays as it is when the schema of the current version
// grows: the test updates a database of this shape.
const m1Schema = `
CREATE TABLE tasks (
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
CREATE TABLE attempts (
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
CREATE UNIQUE INDEX attempts_active ON attempts(task_id) WHERE state = 'active';
CREATE TABLE slots (
	number      INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL UNIQUE REFERENCES attempts(id),
	reserved_at TEXT NOT NULL
);
CREATE TABLE workspaces (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
	path    TEXT NOT NULL,
	branch  TEXT NOT NULL
);
CREATE TABLE sessions (
	task_id    INTEGER NOT NULL REFERENCES tasks(id),
	role       TEXT NOT NULL,
	session_id TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (task_id, role)
);
CREATE TABLE calls (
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
CREATE TABLE events (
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
CREATE INDEX events_attempt ON events(attempt_id, id);
CREATE TABLE pull_requests (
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
CREATE TABLE checks (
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
CREATE TABLE reviews (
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
CREATE TABLE remarks (
	attempt_id  INTEGER NOT NULL REFERENCES attempts(id),
	key         TEXT NOT NULL,
	scenario    TEXT NOT NULL,
	status      TEXT NOT NULL,
	sha         TEXT NOT NULL,
	review_id   INTEGER NOT NULL REFERENCES reviews(id),
	updated_at  TEXT NOT NULL,
	PRIMARY KEY (attempt_id, key)
);
CREATE TABLE meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE UNIQUE INDEX events_interrupt ON events(call_id)
	WHERE kind = 'interrupt' AND stage <> 'needs-human';
`

// m1Records is the installation of M1 of the example of the contract: one finished task with
// its history and the decisions of the review, and one task in rework with its slot, worktree,
// session, calls and an interrupted review.
const m1Records = `
INSERT INTO tasks (id, repo_id, issue_id, number, title, body, url, created_at, updated_at) VALUES
	(1, 'R_kgDOB', 'I_11', 11, 'Готовая задача', '## Критерии приёмки', 'https://github.com/example/tp/issues/11', '2026-12-01T10:00:00Z', '2026-12-02T12:00:00Z'),
	(2, 'R_kgDOB', 'I_12', 12, 'Задача в доработке', 'Тело', 'https://github.com/example/tp/issues/12', '2026-12-03T09:00:00Z', '2026-12-03T09:00:00Z');
INSERT INTO attempts (id, task_id, state, created_at, stage, reason, sha, issue_body, merge_sha) VALUES
	(1, 1, 'active', '2026-12-01T10:05:00Z', 'done', 'CI в develop прошёл на dddd0000', 'bbbb0000', '## Критерии приёмки', 'dddd0000'),
	(2, 2, 'active', '2026-12-03T09:01:00Z', 'rework', 'reviewer: FAIL на cccc0000', 'cccc0000', 'Тело', '');
INSERT INTO slots (number, attempt_id, reserved_at) VALUES (1, 2, '2026-12-03T09:01:00Z');
INSERT INTO workspaces (task_id, path, branch) VALUES (2, '/work/issue-12', 'feature/12-in-work');
INSERT INTO sessions (task_id, role, session_id, updated_at) VALUES (2, 'developer', 'ses_dev', '2026-12-03T09:30:00Z');
INSERT INTO calls (id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at) VALUES
	(1, 1, 'developer', 'mark-1', 'stopped', 'ses_1', 'call-1.log', '', '2026-12-01T10:05:00Z', '2026-12-01T10:20:00Z', '', '', ''),
	(2, 1, 'reviewer', 'mark-2', 'stopped', 'ses_2', 'call-2.log', '', '2026-12-01T11:00:00Z', '2026-12-01T11:10:00Z', '', '', ''),
	(3, 2, 'developer', 'mark-3', 'stopped', 'ses_dev', 'call-3.log', '', '2026-12-03T09:02:00Z', '2026-12-03T09:20:00Z', '2026-12-03T09:25:00Z', '2026-12-03T09:02:30Z', '2026-12-03T09:20:05Z'),
	(4, 2, 'reviewer', 'mark-4', 'stopped', 'ses_4', 'call-4.log', '', '2026-12-03T09:40:00Z', '2026-12-03T09:50:00Z', '', '', '');
INSERT INTO events (id, attempt_id, stage, reason, sha, call_id, role, created_at, kind) VALUES
	(1, 1, 'developing', 'выдача', '', 1, 'developer', '2026-12-01T10:05:00Z', ''),
	(2, 1, 'waiting-pr-ci', 'PR #7 на bbbb0000', 'bbbb0000', NULL, '', '2026-12-01T10:30:00Z', ''),
	(3, 1, 'reviewed', 'reviewer: PASS на bbbb0000', 'bbbb0000', 2, 'reviewer', '2026-12-01T11:10:00Z', ''),
	(4, 1, 'done', 'CI в develop прошёл на dddd0000', 'bbbb0000', NULL, '', '2026-12-01T12:00:00Z', ''),
	(5, 2, 'developing', 'выдача', '', 3, 'developer', '2026-12-03T09:02:00Z', ''),
	(6, 2, 'reviewing', 'вызов reviewer прерван перезапуском', 'cccc0000', 4, 'reviewer', '2026-12-03T09:40:00Z', 'interrupt'),
	(7, 2, 'rework', 'reviewer: FAIL на cccc0000', 'cccc0000', 4, 'reviewer', '2026-12-03T09:50:00Z', '');
INSERT INTO pull_requests (attempt_id, number, repo, head_branch, base_branch, head_sha, base_sha, url, updated_at) VALUES
	(1, 7, 'example/tp', 'feature/11-done', 'develop', 'bbbb0000', 'aaaa0000', 'https://github.com/example/tp/pull/7', '2026-12-01T10:30:00Z'),
	(2, 8, 'example/tp', 'feature/12-in-work', 'develop', 'cccc0000', 'aaaa0000', 'https://github.com/example/tp/pull/8', '2026-12-03T09:40:00Z');
INSERT INTO checks (attempt_id, number, repo, branch, event, sha, state, detail, observed_at) VALUES
	(1, 7, 'example/tp', 'feature/11-done', 'pull_request', 'bbbb0000', 'success', 'check: success', '2026-12-01T10:40:00Z'),
	(1, 7, 'example/tp', 'develop', 'push', 'dddd0000', 'success', 'check: success', '2026-12-01T12:00:00Z'),
	(2, 8, 'example/tp', 'feature/12-in-work', 'pull_request', 'cccc0000', 'success', 'check: success', '2026-12-03T09:35:00Z');
INSERT INTO reviews (id, attempt_id, call_id, number, sha, verdict, comment_id, comment_url, author, created_at) VALUES
	(1, 1, 2, 7, 'bbbb0000', 'PASS', 'IC_1', 'https://github.com/example/tp/pull/7#issuecomment-1', 'reviewer-bot', '2026-12-01T11:10:00Z'),
	(2, 2, 4, 8, 'cccc0000', 'FAIL', 'IC_2', 'https://github.com/example/tp/pull/8#issuecomment-2', 'reviewer-bot', '2026-12-03T09:50:00Z');
INSERT INTO remarks (attempt_id, key, scenario, status, sha, review_id, updated_at) VALUES
	(2, 'IC_2/1', 'Повторный запуск создаёт вторую запись', 'OPEN', 'cccc0000', 2, '2026-12-03T09:50:00Z');
INSERT INTO meta (key, value) VALUES
	('coordinator_started_at', '2026-12-03T09:00:00Z'), ('sync_ok_at', '2026-12-03T09:00:05Z');
`

// m1Tables are the tables of the M1 schema, whose every record must stand after the update.
var m1Tables = []string{"attempts", "calls", "checks", "events", "meta", "pull_requests", "remarks",
	"reviews", "sessions", "slots", "tasks", "workspaces"}

// TestUpdateOfTheM1DatabaseKeepsEveryRecord updates a copy of the database of M1 to the
// current version: the tasks, the attempts, the calls, the history and the decisions of the
// review stand as they were, the migration is recorded with its version, a second opening
// repeats nothing, and the registered project of the updated installation survives as well.
func TestUpdateOfTheM1DatabaseKeepsEveryRecord(t *testing.T) {
	path := copyOfTheM1Database(t)
	before := dump(t, path, m1Tables)
	if len(before["events"]) != 7 || len(before["calls"]) != 4 || len(before["reviews"]) != 2 {
		t.Fatalf("копия M1 неполна: %v", before)
	}
	ctx := context.Background()

	// Соединение чтения базу M1 не обновляет: панели нужен координатор этой версии.
	refused, err := OpenReadonly(path)
	if !errors.Is(err, ErrSchema) || refused != nil || !strings.Contains(err.Error(), "нет таблицы decisions") {
		t.Errorf("OpenReadonly() базы M1 = %v, %v; want nil и %v с именем таблицы", refused, err, ErrSchema)
	}

	// Новая сборка открывает копию: миграции записаны, ни одна запись прежних таблиц не изменилась.
	updated, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы M1 error = %v", err)
	}
	applied, err := updated.Migrations(ctx)
	if err != nil || len(applied) != 8 {
		t.Fatalf("Migrations() после обновления = %+v, %v; want версии с 1 по 8", applied, err)
	}
	for i, change := range migrations {
		if applied[i].Version != change.version || applied[i].AppliedAt.IsZero() {
			t.Errorf("Migrations()[%d] после обновления = %+v; want версия %d со временем применения", i, applied[i], change.version)
		}
	}
	if !reflect.DeepEqual(dump(t, path, m1Tables), before) {
		t.Errorf("после обновления записи M1 изменились")
	}
	assertTheM1RecordsRead(t, updated)
	var projects, notices, closures int
	if err := updated.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM projects), (SELECT count(*) FROM notices), (SELECT count(*) FROM issue_closures)`).
		Scan(&projects, &notices, &closures); err != nil || projects != 0 || notices != 0 || closures != 0 {
		t.Errorf("проекты после обновления = %d, обращения = %d, закрытия = %d, %v; want пустые таблицы",
			projects, notices, closures, err)
	}
	// Миграция 6 даёт обновленной базе запись закрытия issue: попытка M1 в done получает её.
	if err := updated.ResultConfirmed(ctx, 1, "dddd0000", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("ResultConfirmed() после обновления error = %v", err)
	}
	// Миграция 3 даёт обновленной базе ожидание решения: обращение, событие доставки и решение;
	// миграция 8 — столбцы версии умолчаний и свёртки флагов: обращение хранит их, решение копирует.
	for _, part := range []struct{ table, column string }{
		{"notices", "defaults_version"}, {"notices", "flags_version"},
		{"decisions", "defaults_version"}, {"decisions", "flags_version"},
	} {
		if !columnOf(t, updated.db, part.table, part.column) {
			t.Errorf("после обновления в таблице %s нет столбца %s; want столбец миграции 8", part.table, part.column)
		}
	}
	wait, created, err := updated.WaitForDecision(ctx, Notice{RepoID: "R_kgDOB", Kind: "exception", Object: "issue 12",
		Version: "bbbb0000", Reason: "две правки оставили ту же ошибку", Question: "Повторять ли выдачу?",
		Options: []Option{{Action: "approve", Title: "Повторить"}}, Number: 12,
		Discussion: "https://github.com/example/tp/issues/12", PolicyVersion: "policy-1",
		DefaultsVersion: "defaults-1", FlagsVersion: "flags-1"})
	if err != nil || !created {
		t.Fatalf("WaitForDecision() после обновления = %+v, %t, %v; want сохранённое обращение", wait, created, err)
	}
	if wait.DefaultsVersion != "defaults-1" || wait.FlagsVersion != "flags-1" {
		t.Errorf("WaitForDecision() после обновления: версия умолчаний %q, свёртка %q; want defaults-1 и flags-1",
			wait.DefaultsVersion, wait.FlagsVersion)
	}
	if decision, err := updated.ResolveNotice(ctx, wait.ID, Answer{Action: "approve", Author: "MinistrBob",
		CommentID: "IC_9", CommentURL: "https://github.com/example/tp/issues/12#issuecomment-9",
		At: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}); err != nil || decision.PolicyVersion != "policy-1" ||
		decision.DefaultsVersion != "defaults-1" || decision.FlagsVersion != "flags-1" {
		t.Fatalf("ResolveNotice() после обновления = %+v, %v; want решение с версиями и свёрткой своего обращения",
			decision, err)
	}
	if err := updated.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Повторное открытие идемпотентно: та же запись миграции с тем же временем, те же записи.
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	repeated, err := again.Migrations(ctx)
	if err != nil || !reflect.DeepEqual(repeated, applied) {
		t.Errorf("Migrations() после повторного открытия = %+v, %v; want %+v", repeated, err, applied)
	}
	if kept, err := again.Closure(ctx, 1); err != nil || kept.AttemptID != 1 || kept.MergeSHA != "dddd0000" ||
		kept.ResultAt.IsZero() || !kept.AskedAt.IsZero() || kept.EventID != "" {
		t.Errorf("Closure(1) после повторного открытия = %+v, %v; want запись результата попытки M1 без запроса и события",
			kept, err)
	}
	if !reflect.DeepEqual(dump(t, path, m1Tables), before) {
		t.Errorf("после повторного открытия записи M1 изменились")
	}
	// Обновлённая установка регистрирует ТП, и регистрация переживает следующее открытие.
	project, err := again.RegisterProject(ctx, Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: "/data/km/policy/example-tp.json"})
	if err != nil {
		t.Fatalf("RegisterProject() после обновления error = %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	last, err := Open(path)
	if err != nil {
		t.Fatalf("Open() с регистрацией error = %v", err)
	}
	t.Cleanup(func() { last.Close() })
	if got, err := last.Project(ctx, "R_kgDOB"); err != nil || got != project {
		t.Errorf("Project() после повторного открытия = %+v, %v; want %+v", got, err, project)
	}
	if repeated, err = last.Migrations(ctx); err != nil || !reflect.DeepEqual(repeated, applied) {
		t.Errorf("Migrations() после регистрации = %+v, %v; want %+v", repeated, err, applied)
	}
	live, err := OpenReadonly(path)
	if err != nil {
		t.Errorf("OpenReadonly() после обновления error = %v; want база читается", err)
	} else {
		live.Close()
	}
}

// assertTheM1RecordsRead reads the former records through the store of the current version.
func assertTheM1RecordsRead(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	tasks, err := st.Tasks(ctx)
	if err != nil || len(tasks) != 2 || tasks[0].Number != 11 || tasks[1].Number != 12 ||
		tasks[0].RepoID != "R_kgDOB" || tasks[1].Body != "Тело" {
		t.Errorf("Tasks() = %+v, %v; want две прежние задачи", tasks, err)
	}
	done, err := st.ActiveAttempt(ctx, 1)
	if err != nil || done.Stage != StageDone || done.MergeSHA != "dddd0000" || done.SHA != "bbbb0000" ||
		done.Reason != "CI в develop прошёл на dddd0000" {
		t.Errorf("ActiveAttempt(1) = %+v, %v; want прежняя завершённая попытка", done, err)
	}
	if confirmed, err := st.Confirmed(ctx, 1); err != nil || !confirmed {
		t.Errorf("Confirmed(1) = %t, %v; want true", confirmed, err)
	}
	rework, err := st.ActiveAttempt(ctx, 2)
	if err != nil || rework.Stage != StageRework || rework.Reason != "reviewer: FAIL на cccc0000" {
		t.Errorf("ActiveAttempt(2) = %+v, %v; want прежняя доработка", rework, err)
	}
	developer, err := st.Calls(ctx, 2, "developer")
	if err != nil || len(developer) != 1 || developer[0].Session != "ses_dev" ||
		developer[0].StopCheckedAt.IsZero() || developer[0].PostedAt.IsZero() || developer[0].ReportedAt.IsZero() {
		t.Errorf("Calls(2, developer) = %+v, %v; want вызов со всеми тремя временами", developer, err)
	}
	first, err := st.Events(ctx, 1)
	if err != nil || len(first) != 4 || first[3].Stage != StageDone || first[0].CallID != 1 {
		t.Errorf("Events(1) = %+v, %v; want четыре записи журнала", first, err)
	}
	second, err := st.Events(ctx, 2)
	if err != nil || len(second) != 3 || second[1].Kind != EventInterrupt || second[1].CallID != 4 {
		t.Errorf("Events(2) = %+v, %v; want журнал с прерванным вызовом", second, err)
	}
	if issued, err := st.IssuedCalls(ctx, 2, StageReviewing, "reviewer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(2, reviewing) = %d, %v; want 1", issued, err)
	}
	pull, err := st.PullRequest(ctx, 1)
	if err != nil || pull.Number != 7 || pull.HeadSHA != "bbbb0000" || pull.BaseSHA != "aaaa0000" {
		t.Errorf("PullRequest(1) = %+v, %v; want прежний PR", pull, err)
	}
	checks, err := st.Checks(ctx, 1)
	if err != nil || len(checks) != 2 || checks[0].Event != "pull_request" || checks[1].Event != "push" {
		t.Errorf("Checks(1) = %+v, %v; want два наблюдения CI", checks, err)
	}
	reviews, err := st.Reviews(ctx, 1)
	if err != nil || len(reviews) != 1 || reviews[0].Verdict != "PASS" || reviews[0].SHA != "bbbb0000" ||
		reviews[0].Author != "reviewer-bot" || reviews[0].CallID != 2 {
		t.Errorf("Reviews(1) = %+v, %v; want прежнее решение ревью", reviews, err)
	}
	remarks, err := st.Remarks(ctx, 2)
	if err != nil || len(remarks) != 1 || remarks[0].Status != "OPEN" || remarks[0].ReviewID != 2 {
		t.Errorf("Remarks(2) = %+v, %v; want прежнее замечание", remarks, err)
	}
	if slot, err := st.Slot(ctx, 2); err != nil || slot.Number != 1 {
		t.Errorf("Slot(2) = %+v, %v; want прежний слот", slot, err)
	}
	if workspace, err := st.Workspace(ctx, 2); err != nil || workspace.Path != "/work/issue-12" {
		t.Errorf("Workspace(2) = %+v, %v; want прежний worktree", workspace, err)
	}
	if session, err := st.Session(ctx, 2, "developer"); err != nil || session.ID != "ses_dev" {
		t.Errorf("Session(2, developer) = %+v, %v; want прежняя сессия", session, err)
	}
	fresh, err := st.Freshness(ctx)
	if err != nil || fresh.Started.IsZero() || fresh.LastOK.IsZero() {
		t.Errorf("Freshness() = %+v, %v; want прежние отметки", fresh, err)
	}
}

// copyOfTheM1Database creates a database of the M1 schema with the records of the installation
// of M1, as a copy taken before the update, and returns its path.
func copyOfTheM1Database(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "km.sqlite")
	m1, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open the database of M1: %v", err)
	}
	if _, err := m1.Exec(m1Schema); err != nil {
		t.Fatalf("create the schema of M1: %v", err)
	}
	if _, err := m1.Exec(m1Records); err != nil {
		t.Fatalf("records of M1: %v", err)
	}
	if err := m1.Close(); err != nil {
		t.Fatalf("close the database of M1: %v", err)
	}
	return path
}

// dump reads every record of the tables of the database as one line per record, by table.
func dump(t *testing.T, path string, tables []string) map[string][]string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	out := map[string][]string{}
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatalf("columns of %s: %v", table, err)
		}
		for rows.Next() {
			values, pointers := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatalf("record of %s: %v", table, err)
			}
			out[table] = append(out[table], fmt.Sprint(values...))
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("records of %s: %v", table, err)
		}
		rows.Close()
	}
	return out
}

// TestNewDatabaseRecordsTheMigrationsOnce checks that a database the current version creates
// stands at the recorded version from the start, and that a repeated opening changes nothing.
func TestNewDatabaseRecordsTheMigrationsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "km.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	applied, err := first.Migrations(context.Background())
	if err != nil || len(applied) != len(migrations) {
		t.Errorf("Migrations() новой базы = %+v, %v; want %d записей", applied, err, len(migrations))
	}
	for i, change := range migrations {
		if applied[i].Version != change.version || time.Since(applied[i].AppliedAt) > time.Minute {
			t.Errorf("Migrations()[%d] = %+v; want версия %d с недавним временем", i, applied[i], change.version)
		}
	}
	before := dump(t, path, []string{"schema_migrations"})
	first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	defer second.Close()
	if !reflect.DeepEqual(dump(t, path, []string{"schema_migrations"}), before) {
		t.Errorf("повторное открытие изменило записи миграций")
	}
}

// formerNotice and formerDecision are the inserts of the former image of the program — the build
// before migration 8 —: they name the columns of before the migration alone.
const (
	formerNotice = `INSERT INTO notices (repo_id, attempt_id, kind, object, version, reason, question, options, number,
		discussion, policy_version, state, created_at, updated_at)
		VALUES (?, ?, 'pr', ?, ?, 'мерж ждёт решения', 'Выполнить мерж?', '[{"action":"approve","title":"Выполнить мерж"}]', ?,
		?, 'policy-1', 'open', '2026-12-16T10:00:00Z', '2026-12-16T10:00:00Z')`
	formerDecision = `INSERT INTO decisions (notice_id, repo_id, kind, object, version, action, author, comment_id,
		comment_url, policy_version, created_at)
		SELECT id, repo_id, kind, object, version, 'approve', 'MinistrBob', 'IC_1', 'u', policy_version,
		'2026-12-16T10:05:00Z' FROM notices WHERE id = ?`
)

// TestTheVersionsOfTheNoticeAreAddedWhereTheyAreMissing covers migration 8 (change 003, section
// 7.3): the tables of the notices and of the decisions get the columns of the version of the
// defaults and of the fold of the flags — empty for a record of the former version of the
// program —; the connection for reading only refuses the database until the coordinator opens it,
// so the panel of the new version answers 503 with the cause; the former image writes and reads
// both tables on the new schema as before, by the former columns alone; the table projects stands
// as it was; and the migration adds a column only where it is missing, so a database that carries
// the columns without the record of the version is opened without a refusal.
func TestTheVersionsOfTheNoticeAreAddedWhereTheyAreMissing(t *testing.T) {
	st, path := open(t)
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, issue("R_kgDOB", "I_12", 12, "Задача в ожидании"), 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Прежняя схема — без столбцов миграции 8 и без её записи — и прежний образ программы: открытое
	// и решённое обращения с событиями доставки и решение, записанные прежними столбцами.
	former, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open the database of the former schema: %v", err)
	}
	for _, statement := range []string{
		`ALTER TABLE notices DROP COLUMN defaults_version`, `ALTER TABLE notices DROP COLUMN flags_version`,
		`ALTER TABLE decisions DROP COLUMN defaults_version`, `ALTER TABLE decisions DROP COLUMN flags_version`,
		`DELETE FROM schema_migrations WHERE version = 8`,
	} {
		if _, err := former.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	// formerStore пишет обращение прежними столбцами — как прежний образ программы.
	formerStore := func(object string, number int) {
		if _, err := former.Exec(formerNotice, "R_kgDOB", attempt, object, commitB, number,
			fmt.Sprintf("https://github.com/example/tp/pull/%d", number)); err != nil {
			t.Fatalf("обращение прежнего образа о %s: %v", object, err)
		}
	}
	formerStore("PR #8", 8)
	formerStore("PR #9", 9)
	if _, err := former.Exec(`INSERT INTO deliveries (notice_id, state, created_at, updated_at)
		SELECT id, 'pending', created_at, updated_at FROM notices`); err != nil {
		t.Fatalf("события доставки прежнего образа: %v", err)
	}
	if _, err := former.Exec(`UPDATE notices SET state = 'resolved' WHERE id = 1`); err != nil {
		t.Fatalf("решённое обращение прежнего образа: %v", err)
	}
	if _, err := former.Exec(formerDecision, 1); err != nil {
		t.Fatalf("решение прежнего образа: %v", err)
	}
	projects := columnsOf(t, former, "projects")
	if columnOf(t, former, "notices", "flags_version") || columnOf(t, former, "decisions", "defaults_version") {
		t.Fatalf("прежде миграции в таблицах уже есть столбцы миграции 8")
	}
	former.Close()

	// Соединение чтения базу прежней схемы не обновляет: панели нужен координатор этой версии.
	refused, err := OpenReadonly(path)
	if !errors.Is(err, ErrSchema) || refused != nil || !strings.Contains(err.Error(), "нет столбца decisions.defaults_version") {
		t.Errorf("OpenReadonly() базы прежней схемы = %+v, %v; want nil и %v с именем столбца", refused, err, ErrSchema)
	}

	// Координатор открывает базу: столбцы добавлены, версия записана, записи прежнего образа читаются
	// с пустыми величинами — признак записи прежней версии программы —, а таблица projects стоит как была.
	updated, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы прежней схемы error = %v", err)
	}
	t.Cleanup(func() { updated.Close() })
	if applied, err := updated.Migrations(ctx); err != nil || len(applied) != 8 || applied[7].Version != 8 {
		t.Errorf("Migrations() после обновления = %+v, %v; want версии с 1 по 8", applied, err)
	}
	for _, part := range []struct{ table, column string }{
		{"notices", "defaults_version"}, {"notices", "flags_version"},
		{"decisions", "defaults_version"}, {"decisions", "flags_version"},
	} {
		if !columnOf(t, updated.db, part.table, part.column) {
			t.Errorf("после обновления в таблице %s нет столбца %s", part.table, part.column)
		}
	}
	if !reflect.DeepEqual(columnsOf(t, updated.db, "projects"), projects) {
		t.Errorf("столбцы projects = %v после обновления, были %v; want таблица projects не меняется",
			columnsOf(t, updated.db, "projects"), projects)
	}
	for _, old := range []struct {
		id    int64
		state string
	}{{1, NoticeResolved}, {2, NoticeOpen}} {
		if got, err := updated.Notice(ctx, old.id); err != nil || got.State != old.state || got.PolicyVersion != "policy-1" ||
			got.DefaultsVersion != "" || got.FlagsVersion != "" || len(got.Options) != 1 {
			t.Errorf("Notice(%d) прежнего образа = %+v, %v; want %s с пустыми версией умолчаний и свёрткой", old.id, got,
				err, old.state)
		}
		if delivery, err := updated.Delivery(ctx, old.id); err != nil || delivery.NoticeID != old.id ||
			delivery.State != DeliveryPending {
			t.Errorf("Delivery(%d) прежнего образа = %+v, %v; want ожидаемое событие", old.id, delivery, err)
		}
	}
	if old, err := updated.Decision(ctx, 1); err != nil || old.Action != "approve" || old.PolicyVersion != "policy-1" ||
		old.DefaultsVersion != "" || old.FlagsVersion != "" {
		t.Errorf("Decision(1) прежнего образа = %+v, %v; want решение с пустыми версией умолчаний и свёрткой", old, err)
	}

	// Прежний образ пишет и на новой схеме прежними столбцами: у новых столбцов пустое умолчание.
	if _, err := updated.db.Exec(formerNotice, "R_kgDOB", attempt, "PR #10", commitB, 10,
		"https://github.com/example/tp/pull/10"); err != nil {
		t.Fatalf("обращение прежнего образа на новой схеме: %v", err)
	}
	if _, err := updated.db.Exec(`UPDATE notices SET state = 'resolved' WHERE id = 3`); err != nil {
		t.Fatalf("решение обращения 3: %v", err)
	}
	if _, err := updated.db.Exec(formerDecision, 3); err != nil {
		t.Fatalf("решение прежнего образа на новой схеме: %v", err)
	}
	if written, err := updated.Notice(ctx, 3); err != nil || written.State != NoticeResolved || written.Object != "PR #10" ||
		written.DefaultsVersion != "" || written.FlagsVersion != "" {
		t.Errorf("Notice(3), записанное прежним образом = %+v, %v; want обращение с пустыми новыми столбцами", written, err)
	}
	if written, err := updated.Decision(ctx, 3); err != nil || written.Object != "PR #10" || written.DefaultsVersion != "" ||
		written.FlagsVersion != "" {
		t.Errorf("Decision(3), записанное прежним образом = %+v, %v; want решение с пустыми новыми столбцами", written, err)
	}
	if err := updated.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Столбцы на месте без записи версии — база, созданная текущей сборкой до записи: повторное
	// применение миграции только записывает версию, а не падает на повторном столбце.
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open the database without the record: %v", err)
	}
	if _, err := raw.Exec(`DELETE FROM schema_migrations WHERE version = 8`); err != nil {
		t.Fatalf("drop the record of version 8: %v", err)
	}
	raw.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы со столбцами без записи error = %v; want миграция записана без отказа", err)
	}
	t.Cleanup(func() { again.Close() })
	if applied, err := again.Migrations(ctx); err != nil || len(applied) != 8 || applied[7].Version != 8 {
		t.Errorf("Migrations() после повторного применения = %+v, %v; want версии с 1 по 8", applied, err)
	}
}

// columnsOf returns the names of the columns of the table of the database, in the order of their
// definition.
func columnsOf(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("столбцы %s: %v", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("столбец %s: %v", table, err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("столбцы %s: %v", table, err)
	}
	return columns
}

// columnOf reports whether the table of the database has the column.
func columnOf(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	return slices.Contains(columnsOf(t, db, table), column)
}
