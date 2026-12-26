package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The times of the records of the tests: the call started at startedAt and, when it is stopped,
// ended at finishedAt — half an hour later.
var (
	startedAt  = time.Date(2026, time.December, 24, 18, 2, 11, 0, time.UTC)
	finishedAt = startedAt.Add(30 * time.Minute)
)

// kiloMessage is one message of the database of Kilo as the tests write it, with its parts.
type kiloMessage struct {
	id, session, role string
	at                time.Time
	parts             []kiloPart
}

// kiloPart is one part of a message: its type with what the type needs, at its own time or at
// the time of its message.
type kiloPart struct {
	id, data string
}

// kiloStore builds a small database of Kilo at path: the three tables the store verifies, the
// sessions — a child names its parent in the map, an empty parent is no parent — and the
// messages with their parts.
func kiloStore(t *testing.T, path string, sessions map[string]string, messages ...kiloMessage) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		`CREATE TABLE session (id text PRIMARY KEY, parent_id text)`,
		`CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL,
			data text NOT NULL)`,
		`CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL,
			time_created integer NOT NULL, data text NOT NULL)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for id, parent := range sessions {
		if _, err := db.Exec(`INSERT INTO session (id, parent_id) VALUES (?, NULLIF(?, ''))`, id, parent); err != nil {
			t.Fatalf("session %s: %v", id, err)
		}
	}
	for _, m := range messages {
		if _, err := db.Exec(`INSERT INTO message VALUES (?, ?, ?, ?)`, m.id, m.session, m.at.UnixMilli(),
			fmt.Sprintf(`{"role":%q}`, m.role)); err != nil {
			t.Fatalf("message %s: %v", m.id, err)
		}
		for _, p := range m.parts {
			if _, err := db.Exec(`INSERT INTO part VALUES (?, ?, ?, ?, ?)`, p.id, m.id, m.session, m.at.UnixMilli(),
				p.data); err != nil {
				t.Fatalf("part %s: %v", p.id, err)
			}
		}
	}
}

// sessionFixture is one database of the coordinator with a task and its attempt that holds the
// slot, beside the database of Kilo with the session ses_1 of the call: the task of the user, a
// reasoning of the model and a call of a tool inside the window, and a message of a later call
// after the window. asked counts the requests to GitHub.
type sessionFixture struct {
	root  string
	db    string
	st    *store.Store
	task  int64
	asked *atomic.Int32
}

// newSessionFixture prepares the databases; the calls are recorded by the fixture afterwards.
func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	// GitHub is a counter: the command must not ask it anything.
	asked := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv(githubAPIEnv, server.URL)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(data, "kilo"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", data)
	kiloStore(t, filepath.Join(data, "kilo", "kilo.db"), map[string]string{"ses_1": "", "ses_child": "ses_1"},
		kiloMessage{id: "m_1", session: "ses_1", role: "user", at: startedAt.Add(time.Minute),
			parts: []kiloPart{{id: "p_1", data: `{"type":"text","text":"задание роли"}`}}},
		kiloMessage{id: "m_2", session: "ses_1", role: "assistant", at: startedAt.Add(2 * time.Minute),
			parts: []kiloPart{{id: "p_2", data: `{"type":"reasoning","text":"<рассуждение модели>"}`}}},
		kiloMessage{id: "m_3", session: "ses_child", role: "user", at: startedAt.Add(3 * time.Minute),
			parts: []kiloPart{{id: "p_3", data: `{"type":"text","text":"работа подагента"}`}}},
		kiloMessage{id: "m_4", session: "ses_1", role: "user", at: finishedAt.Add(time.Hour),
			parts: []kiloPart{{id: "p_4", data: `{"type":"text","text":"после окна"}`}}},
		kiloMessage{id: "m_5", session: "ses_1", role: "user", at: startedAt.Add(-time.Hour),
			parts: []kiloPart{{id: "p_5", data: `{"type":"text","text":"до окна"}`}}},
	)
	db := filepath.Join(root, "km.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: "I_9", Number: 9,
		Title: "Сессия вызова", Body: "Тело", URL: "https://github.com/example/tp/issues/9"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	return &sessionFixture{root: root, db: db, st: st, task: reserved.Task.ID, asked: asked}
}

// record is the record of a call as the tests write it into the database of the coordinator: the
// times that are zero are not written, as the store leaves them.
type record struct {
	role, state, session, output, reason string
	started, finished, posted, reported  time.Time
}

// saved writes the record of the call for the attempt of the fixture and returns the number of
// the call.
func (f *sessionFixture) saved(t *testing.T, r record) int64 {
	t.Helper()
	stamp := func(at time.Time) any {
		if at.IsZero() {
			return ""
		}
		return at.Format(time.RFC3339Nano)
	}
	if r.started.IsZero() {
		r.started = startedAt
	}
	raw, err := sql.Open("sqlite", f.db)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	saved, err := raw.Exec(`INSERT INTO calls (attempt_id, role, mark, state, session_id, output, error, started_at,
		finished_at, posted_at, reported_at) VALUES (?, ?, 'mark-1', ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.attempt(t), r.role, r.state, r.session, r.output, r.reason, stamp(r.started), stamp(r.finished),
		stamp(r.posted), stamp(r.reported))
	if err != nil {
		t.Fatalf("запись вызова: %v", err)
	}
	id, err := saved.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// attempt returns the active attempt of the task of the fixture.
func (f *sessionFixture) attempt(t *testing.T) int64 {
	t.Helper()
	attempt, err := f.st.ActiveAttempt(context.Background(), f.task)
	if err != nil {
		t.Fatalf("ActiveAttempt() error = %v", err)
	}
	return attempt.ID
}

// call returns the number of the call as the command names it.
func callArg(id int64) []string {
	return []string{"--call", strconv.FormatInt(id, 10)}
}

// session runs the command with the database of the fixture.
func (f *sessionFixture) session(id int64, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(append(append([]string{"session", "--db", f.db}, callArg(id)...), args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// header reads the header of the document the command printed as JSON lines.
func headerOf(t *testing.T, document string) agentsession.Header {
	t.Helper()
	read, err := agentsession.Read(strings.NewReader(document))
	if err != nil {
		t.Fatalf("документ не читается %q: %v", document, err)
	}
	return read.Header
}

// tablesOf returns every table of the database with all its rows, as the tests compare them.
func tablesOf(t *testing.T, path string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	rows.Close()
	tables := map[string]string{}
	for _, name := range names {
		content, err := db.Query(`SELECT * FROM "` + name + `"`)
		if err != nil {
			t.Fatal(err)
		}
		columns, _ := content.Columns()
		var lines []string
		for content.Next() {
			values, pointers := make([]string, len(columns)), make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := content.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, strings.Join(values, "|"))
		}
		content.Close()
		tables[name] = strings.Join(lines, "\n")
	}
	return tables
}

// TestSessionIsListedInTheUsageAndWarnsAboutTheSizeAndGitHub covers the usage of the command: the
// general text names it, the usage of the command names its flags and warns that the result can
// be big — it goes to a file on the host — and that the reasoning is never published in GitHub.
func TestSessionIsListedInTheUsageAndWarnsAboutTheSizeAndGitHub(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"session", "--help"}, &stdout, &stderr); code != 0 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "kilo-man session --db <база SQLite> --call <id> [--format <text|json|summary>] ") ||
		!strings.Contains(stderr.String(), "--executor-image") {
		t.Errorf("session --help = %d, stdout = %q, stderr = %q; want 0 и справку с флагами", code, stdout.String(), stderr.String())
	}
	for _, want := range []string{"результат бывает большим — перенаправляйте в файл на хосте",
		"рассуждения модели в github не публикуются"} {
		if !strings.Contains(strings.ToLower(stderr.String()), want) {
			t.Errorf("справка session не содержит %q: %q", want, stderr.String())
		}
	}
}

// TestSessionRefusesWrongArguments covers the code 2: a missing --db or --call, an unknown
// --format, a positional argument and the image of the executor without its network — the last
// one before the database is touched.
func TestSessionRefusesWrongArguments(t *testing.T) {
	f := newSessionFixture(t)
	for _, args := range [][]string{
		{"--call", "1"},
		{"--db", f.db},
		{"--db", f.db, "--call", "0"},
		{"--db", f.db, "--call", "1", "--format", "xml"},
		{"--db", f.db, "--call", "1", "extra"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(append([]string{"session"}, args...), &stdout, &stderr); code != 2 || stdout.Len() != 0 ||
			!strings.Contains(stderr.String(), "kilo-man session --db") {
			t.Errorf("session(%q) = %d, stdout = %q, stderr = %q; want 2 и справку", args, code, stdout.String(), stderr.String())
		}
	}
	absent := filepath.Join(t.TempDir(), "absent", "km.sqlite")
	var stdout, stderr bytes.Buffer
	args := []string{"session", "--db", absent, "--call", "1", "--executor-image", "kilo-man-executor:test"}
	if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "с --executor-image нужен --executor-network") {
		t.Errorf("session с образом без сети = %d, stdout = %q, stderr = %q; want 2 и причину", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("после отказа с образом без сети база %s существует: %v; want не тронута до отказа", absent, err)
	}
}

// TestSessionRefusesTheUnavailableStore covers the database of the coordinator that cannot be
// opened: the cause names itself, the code is 1, as at the other commands.
func TestSessionRefusesTheUnavailableStore(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"session", "--db", filepath.Join(t.TempDir(), "absent", "km.sqlite"), "--call", "1"}
	if code := run(args, &stdout, &stderr); code != 1 || stdout.Len() != 0 || stderr.String() == "" {
		t.Errorf("session без базы = %d, stdout = %q, stderr = %q; want 1 и причину", code, stdout.String(), stderr.String())
	}
}

// TestSessionRefusesByTheRecordOfTheCall covers the nine rows of the table of the contract: the
// refusal of a record without a session follows the order of the record — the time of the report,
// then the time of the handover, then the end of the record — and the developer without a report
// is exported by the session of the task with the note on stderr.
func TestSessionRefusesByTheRecordOfTheCall(t *testing.T) {
	f := newSessionFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		record record
		want   string // the line of stderr; empty when the export is printed
	}{
		{name: "reported without a session", record: record{role: "reviewer", state: store.CallStopped,
			finished: finishedAt, reported: finishedAt, reason: "kilo run: exit status 1"},
			want: "сессии нет — роль не дошла до модели"},
		{name: "handed over, not a developer", record: record{role: "reviewer", state: store.CallStopped,
			finished: finishedAt, posted: startedAt},
			want: "сессия не известна: отчёт исполнителя не получен"},
		{name: "handed over, a developer without a session of the task", record: record{role: "developer",
			state: store.CallStopped, finished: finishedAt, posted: startedAt},
			want: "сессия не известна: отчёт исполнителя не получен"},
		{name: "not handed over, ended, with a reason", record: record{role: "developer", state: store.CallStopped,
			finished: finishedAt, reason: "kilo run: exit status 1"},
			want: "сессии нет — роль не дошла до модели (вызов не передан исполнителю либо локальный): kilo run: exit status 1"},
		{name: "not handed over, ended, without a reason", record: record{role: "developer", state: store.CallStopped,
			finished: finishedAt},
			want: "сессии нет — роль не дошла до модели (вызов не передан исполнителю либо локальный)"},
		{name: "not handed over, not ended", record: record{role: "developer", state: store.CallActive},
			want: "роль ещё не дошла до модели"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := f.saved(t, tc.record)
			code, stdout, stderr := f.session(id)
			if code != 1 || stdout != "" || stderr != "вызов "+strconv.FormatInt(id, 10)+": "+tc.want+"\n" {
				t.Errorf("session() = %d, stdout = %q, stderr = %q; want 1 и строку %q", code, stdout, stderr, tc.want)
			}
		})
	}
	// The developer without a report is exported by the session of the task, with the note.
	if err := f.st.SaveSession(ctx, f.task, "developer", "ses_1"); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
	id := f.saved(t, record{role: "developer", state: store.CallStopped, finished: finishedAt, posted: startedAt})
	code, stdout, stderr := f.session(id, "--format", "summary")
	head := headerOf(t, stdout)
	if code != 0 || head.Session != "ses_1" || head.Counts.Message != 2 || stderr != "вызов "+strconv.FormatInt(id, 10)+
		": отчёта исполнителя не было — сессия взята из записи задачи; вызов мог начать новую сессию — выгрузка по сессии задачи может быть пустой\n" {
		t.Errorf("session() без отчёта = %d, %s, stderr = %q; want 0 по сессии задачи с заметкой", code, stdout, stderr)
	}
	// A call that does not exist is refused by its number.
	if code, stdout, stderr := f.session(131); code != 1 || stdout != "" || stderr != "вызов 131: не найден\n" {
		t.Errorf("session(131) = %d, stdout = %q, stderr = %q; want 1 и «вызов 131: не найден»", code, stdout, stderr)
	}
}
