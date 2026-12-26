package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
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
	kiloStore(t, filepath.Join(data, "kilo", "kilo.db"), map[string]string{"ses_1": "", "ses_child": "ses_1",
		"ses_cut": ""},
		kiloMessage{id: "m_1", session: "ses_1", role: "user", at: startedAt.Add(time.Minute),
			parts: []kiloPart{{id: "p_1", data: `{"type":"text","text":"задание роли"}`}}},
		kiloMessage{id: "m_2", session: "ses_1", role: "assistant", at: startedAt.Add(2 * time.Minute),
			parts: []kiloPart{{id: "p_2", data: `{"type":"reasoning","text":"<рассуждение модели>"}`}}},
		kiloMessage{id: "m_3", session: "ses_child", role: "user", at: startedAt.Add(3 * time.Minute),
			parts: []kiloPart{{id: "p_3", data: `{"type":"text","text":"работа подагента"}`}}},
		kiloMessage{id: "m_4", session: "ses_1", role: "user", at: time.Now().Add(time.Hour),
			parts: []kiloPart{{id: "p_4", data: `{"type":"text","text":"после окна"}`}}},
		kiloMessage{id: "m_5", session: "ses_1", role: "user", at: startedAt.Add(-time.Hour),
			parts: []kiloPart{{id: "p_5", data: `{"type":"text","text":"до окна"}`}}},
		// The session ses_cut keeps messages outside the window alone: the export of it is empty.
		kiloMessage{id: "m_6", session: "ses_cut", role: "user", at: startedAt.Add(-time.Hour),
			parts: []kiloPart{{id: "p_6", data: `{"type":"text","text":"до окна"}`}}},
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
// opened: the cause names itself, the code is 1, as at the other commands. The command only
// reads: a base that does not exist is not created — in a directory that exists alike — and the
// database is opened for reading only, whatever the command does.
func TestSessionRefusesTheUnavailableStore(t *testing.T) {
	dir := t.TempDir()
	absent := filepath.Join(dir, "km.sqlite")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"session", "--db", absent, "--call", "1"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 ||
		stderr.String() == "" || !strings.Contains(stderr.String(), absent) {
		t.Errorf("session без базы = %d, stdout = %q, stderr = %q; want 1 и причину с путём базы", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("после команды база %s существует: %v; want не создана: команда только читает", absent, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("в каталоге базы остались файлы %v, %v; want ни одного", entries, err)
	}
	stdout.Reset()
	stderr.Reset()
	missing := filepath.Join(dir, "absent", "km.sqlite")
	if code := run([]string{"session", "--db", missing, "--call", "1"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 ||
		stderr.String() == "" {
		t.Errorf("session с базой в отсутствующем каталоге = %d, stdout = %q, stderr = %q; want 1 и причину", code, stdout.String(), stderr.String())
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
		{name: "reported and handed over: the report comes before the handover", record: record{role: "developer",
			state: store.CallStopped, finished: finishedAt, posted: startedAt, reported: finishedAt},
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

// stopped is the record of a call that ended with the report of its executor: the session is in
// the record, and the window is closed by the time of the end.
var stopped = record{role: "developer", state: store.CallStopped, session: "ses_1", finished: finishedAt,
	reported: finishedAt, output: "/var/log/kilo-man/call-1.log"}

// TestSessionReadsTheCallAndTouchesNothing covers the tenth criterion: the command reads the
// record and writes nothing — every table of the database of the coordinator is the same before
// and after, the slot of the attempt stays as it was, no right to the step is taken, GitHub is
// asked for nothing, and the text of the session never reaches the database of the coordinator.
func TestSessionReadsTheCallAndTouchesNothing(t *testing.T) {
	f := newSessionFixture(t)
	id := f.saved(t, stopped)
	before := tablesOf(t, f.db)
	code, stdout, stderr := f.session(id)
	if code != 0 || stderr != "" || !strings.Contains(stdout, "<рассуждение модели>") {
		t.Fatalf("session() = %d, stderr = %q; want 0 и текст сессии с рассуждением модели", code, stderr)
	}
	if after := tablesOf(t, f.db); !reflect.DeepEqual(after, before) {
		t.Errorf("таблицы базы КМ изменились после команды:\nбыло %v\nстало %v", before, after)
	}
	if f.asked.Load() != 0 {
		t.Errorf("обращений к GitHub %d; want 0", f.asked.Load())
	}
	content, err := os.ReadFile(f.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{f.db + "-wal", f.db + "-shm"} {
		if extra, err := os.ReadFile(path); err == nil {
			content = append(content, extra...)
		}
	}
	if bytes.Contains(content, []byte("<рассуждение модели>")) || bytes.Contains(content, []byte("задание роли")) {
		t.Errorf("текст сессии попал в базу КМ")
	}
	ctx := context.Background()
	if _, err := f.st.Slot(ctx, f.attempt(t)); err != nil {
		t.Errorf("Slot() после команды error = %v; want слот попытки на месте", err)
	}
	if _, err := f.st.StepHold(ctx, f.attempt(t)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("StepHold() после команды error = %v; want %v: команда не берёт право на шаг", err, store.ErrNotFound)
	}
}

// TestSessionTakesTheWindowOfTheRecord covers the second criterion on a stopped, a running and
// an unconfirmed call: from is started_at; to is finished_at of a stopped call and the time of
// the command otherwise; outcome.finished_at is finished_at of the record or null.
func TestSessionTakesTheWindowOfTheRecord(t *testing.T) {
	f := newSessionFixture(t)
	for _, tc := range []struct {
		name   string
		record record
		ended  bool // the record keeps the end of the call
	}{
		{name: "stopped", record: stopped, ended: true},
		{name: "running", record: record{role: "developer", state: store.CallActive, session: "ses_1"}},
		{name: "not confirmed", record: record{role: "developer", state: store.CallUnknown, session: "ses_1",
			finished: finishedAt}, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := f.saved(t, tc.record)
			before := time.Now()
			code, stdout, stderr := f.session(id, "--format", "summary")
			after := time.Now()
			head := headerOf(t, stdout)
			if code != 0 || stderr != "" {
				t.Fatalf("session() = %d, stderr = %q; want 0", code, stderr)
			}
			if !head.Window.From.Equal(startedAt) || head.Outcome.State != tc.record.state ||
				(head.Outcome.FinishedAt != nil) != tc.ended || !head.Outcome.StartedAt.Equal(startedAt) {
				t.Errorf("заголовок = %+v; want окно от %s, состояние %s, finished_at %v", head, startedAt,
					tc.record.state, tc.ended)
			}
			if tc.ended && !head.Outcome.FinishedAt.Equal(finishedAt) {
				t.Errorf("outcome.finished_at = %v; want %s — время записи", head.Outcome.FinishedAt, finishedAt)
			}
			if tc.record.state == store.CallStopped && !head.Window.To.Equal(finishedAt) {
				t.Errorf("конец окна = %s; want %s — конец записи остановленного вызова", head.Window.To, finishedAt)
			}
			if tc.record.state != store.CallStopped &&
				(head.Window.To.Before(before.Add(-time.Second)) || head.Window.To.After(after.Add(time.Second))) {
				t.Errorf("конец окна = %s; want время команды между %s и %s", head.Window.To, before, after)
			}
		})
	}
}

// TestSessionSnapshotsTheRunningCall covers the fourth criterion: the call that runs is exported
// as a snapshot with the same flags — code 0, the state other than stopped, outcome.finished_at
// null and the end of the window at the time of the command; the entries written later stay out
// and are counted after the window; the call is not touched.
func TestSessionSnapshotsTheRunningCall(t *testing.T) {
	f := newSessionFixture(t)
	id := f.saved(t, record{role: "developer", state: store.CallActive, session: "ses_1"})
	before, err := f.st.Call(context.Background(), id)
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	code, stdout, stderr := f.session(id, "--format", "json")
	document, readErr := agentsession.Read(strings.NewReader(stdout))
	if code != 0 || stderr != "" || readErr != nil {
		t.Fatalf("session() = %d, stderr = %q, %v; want 0 и документ", code, stderr, readErr)
	}
	head := document.Header
	if head.Outcome.State != store.CallActive || head.Outcome.FinishedAt != nil || head.Window.To.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("заголовок = %+v; want состояние %s, finished_at null, конец окна — время команды", head, store.CallActive)
	}
	if strings.Contains(stdout, "после окна") || head.Outside != (agentsession.Outside{Before: 1, After: 1}) {
		t.Errorf("в выгрузке есть записи после окна: outside = %+v", head.Outside)
	}
	after, err := f.st.Call(context.Background(), id)
	if err != nil || after != before {
		t.Errorf("вызов изменился: было %+v, стало %+v, %v", before, after, err)
	}
}

// TestSessionFormatsChangeTheStdoutAlone covers --format: text is the text view, json the
// document as JSON lines and summary the header line alone; stderr is the same for the three.
func TestSessionFormatsChangeTheStdoutAlone(t *testing.T) {
	f := newSessionFixture(t)
	id := f.saved(t, record{role: "developer", state: store.CallStopped, finished: finishedAt, posted: startedAt})
	if err := f.st.SaveSession(context.Background(), f.task, "developer", "ses_1"); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
	textCode, text, textErr := f.session(id)
	jsonCode, jsonLines, jsonErr := f.session(id, "--format", "json")
	summaryCode, summary, summaryErr := f.session(id, "--format", "summary")
	if textCode != 0 || jsonCode != 0 || summaryCode != 0 || textErr != jsonErr || jsonErr != summaryErr || textErr == "" {
		t.Fatalf("коды %d, %d, %d, stderr %q, %q, %q; want 0 и одна заметка", textCode, jsonCode, summaryCode,
			textErr, jsonErr, summaryErr)
	}
	// exported_at is the time of the command: it differs from run to run and is left out here.
	withoutStamp := func(document string) string {
		lines := strings.Split(document, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "exported_at: ") {
				lines[i] = "exported_at:"
			}
			if start := strings.Index(line, `"exported_at":"`); start >= 0 {
				value := start + len(`"exported_at":"`)
				end := value + strings.Index(line[value:], `"`)
				lines[i] = line[:value] + line[end:]
			}
		}
		return strings.Join(lines, "\n")
	}
	document, err := agentsession.Read(strings.NewReader(jsonLines))
	if err != nil {
		t.Fatalf("json не читается: %v", err)
	}
	if want := document.Text(); withoutStamp(text) != withoutStamp(want) {
		t.Errorf("text отличается от текстового вида документа:\n%s\nwant\n%s", text, want)
	}
	if lines := strings.Split(strings.TrimSuffix(summary, "\n"), "\n"); len(lines) != 1 ||
		!strings.HasPrefix(summary, `{"format":"kilo-man.session/1","kind":"header"`) ||
		withoutStamp(lines[0]) != withoutStamp(strings.Split(strings.TrimSuffix(jsonLines, "\n"), "\n")[0]) {
		t.Errorf("summary = %q; want одна строка — заголовок документа json", summary)
	}
	if want, _ := document.Summary(); withoutStamp(summary) != withoutStamp(want) {
		t.Errorf("summary отличается от строки заголовка: %q\nwant %q", summary, want)
	}
}

// TestSessionExportsTheDeveloperByTheNumberOfThePoll covers the seventh criterion: a developer
// without the report of the executor whose number came into the record by a poll is exported by
// the number — of the session of the record and not of the task — and without the note.
func TestSessionExportsTheDeveloperByTheNumberOfThePoll(t *testing.T) {
	f := newSessionFixture(t)
	if err := f.st.SaveSession(context.Background(), f.task, "developer", "ses_cut"); err != nil {
		t.Fatalf("SaveSession() error = %v", err)
	}
	id := f.saved(t, record{role: "developer", state: store.CallStopped, session: "ses_1", finished: finishedAt})
	code, stdout, stderr := f.session(id, "--format", "summary")
	if head := headerOf(t, stdout); code != 0 || stderr != "" || head.Session != "ses_1" || head.Counts.Reasoning != 1 {
		t.Errorf("session() = %d, %s, stderr = %q; want 0 по номеру из записи без заметки", code, stdout, stderr)
	}
}

// TestSessionWarnsAboutTheCutOfTheWindow covers the last rows of the table of the contract: the
// export with no entry in the window while messages stand outside, or whose first entry is not
// a message of the user, is printed — code 0 — with the warning about the cut.
func TestSessionWarnsAboutTheCutOfTheWindow(t *testing.T) {
	f := newSessionFixture(t)
	empty := f.saved(t, record{role: "reviewer", state: store.CallStopped, session: "ses_cut", finished: finishedAt})
	code, stdout, stderr := f.session(empty, "--format", "summary")
	if head := headerOf(t, stdout); code != 0 || stderr != "" || len(head.Warnings) != 1 ||
		!strings.Contains(head.Warnings[0], "окно могло срезать записи: в окне нет записей") {
		t.Errorf("session() пустое окно = %d, %s, stderr = %q; want 0 с предупреждением о срезе", code, stdout, stderr)
	}
	// The first entry of the window of the session ses_child is a message of the user of a child
	// session: its first entry is not the message of the user of the call when the call began
	// later than its own first message — the window starts inside the reasoning.
	late := record{role: "developer", state: store.CallStopped, session: "ses_1", started: startedAt.Add(2 * time.Minute),
		finished: finishedAt}
	id := f.saved(t, late)
	code, stdout, stderr = f.session(id, "--format", "summary")
	if head := headerOf(t, stdout); code != 0 || stderr != "" || len(head.Warnings) != 1 ||
		!strings.Contains(head.Warnings[0], "первая запись окна — запись reasoning, а не сообщение user") {
		t.Errorf("session() срез = %d, %s, stderr = %q; want 0 с предупреждением о первой записи", code, stdout, stderr)
	}
}

// TestSessionWritesNoFileInTheLocalMode covers the last criterion: save is always false — in the
// local mode the file of the export is not written, and the header names no file.
func TestSessionWritesNoFileInTheLocalMode(t *testing.T) {
	f := newSessionFixture(t)
	id := f.saved(t, stopped)
	code, stdout, stderr := f.session(id, "--format", "json")
	head := headerOf(t, stdout)
	if code != 0 || stderr != "" || head.File != nil {
		t.Errorf("session() = %d, stderr = %q, file = %v; want 0 и file null", code, stderr, head.File)
	}
	if entries, err := os.ReadDir(filepath.Join(f.root, "logs")); err == nil && len(entries) != 0 {
		t.Errorf("в каталоге logs есть файлы %v; want ни одного", entries)
	}
	for _, name := range []string{"call-" + strconv.FormatInt(id, 10) + ".session.jsonl"} {
		if _, err := os.Stat(filepath.Join(f.root, "logs", name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("файл выгрузки %s существует: %v; want нет", name, err)
		}
	}
}

// filesStore is the double of the store of a second agent for the tests of the command: another
// place — a directory with one file per session — and another format — JSON lines with the kind,
// the time and the text. The agent keeps no reasoning and knows no child sessions.
type filesStore struct {
	dir string
}

func (f *filesStore) Agent() agentsession.Agent {
	return agentsession.Agent{Name: "test-agent", Store: "test-files", Reasons: false}
}

func (f *filesStore) Session(_ context.Context, ref agentsession.Ref) (agentsession.Session, error) {
	body, err := os.ReadFile(filepath.Join(f.dir, ref.ID+".jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return agentsession.Session{}, fmt.Errorf("сессия %s: %w", ref.ID, agentsession.ErrNotInStore)
	}
	if err != nil {
		return agentsession.Session{}, err
	}
	session := agentsession.Session{}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var record struct {
			Kind string `json:"kind"`
			At   string `json:"at"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return agentsession.Session{}, err
		}
		at, err := time.Parse(time.RFC3339, record.At)
		if err != nil {
			return agentsession.Session{}, err
		}
		if at.Before(ref.From) {
			session.Outside.Before++
			continue
		}
		if at.After(ref.To) {
			session.Outside.After++
			continue
		}
		at = at.UTC()
		session.Entries = append(session.Entries, agentsession.Entry{Kind: record.Kind, At: &at, Text: record.Text})
	}
	return session, nil
}

// TestSessionExportsTheSessionOfTheSecondAgentByTheSameCommand covers the sixth criterion: a
// call whose session is kept by the second agent — the double of its store is registered in the
// assembly through its point of connection — is exported by the same command in the local mode:
// the header names the agent and the store of the double and reasoning absent, and the entries
// are read from its format.
func TestSessionExportsTheSessionOfTheSecondAgentByTheSameCommand(t *testing.T) {
	f := newSessionFixture(t)
	dir := t.TempDir()
	body := `{"kind":"message","at":"` + startedAt.Add(time.Minute).Format(time.RFC3339) + `","text":"задание второго агента"}
{"kind":"message","at":"` + finishedAt.Add(time.Hour).Format(time.RFC3339) + `","text":"после окна"}
`
	if err := os.WriteFile(filepath.Join(dir, "ses_test.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	former := runner.OtherStores
	runner.OtherStores = []agentsession.Store{&filesStore{dir: dir}}
	t.Cleanup(func() { runner.OtherStores = former })
	id := f.saved(t, record{role: "reviewer", state: store.CallStopped, session: "ses_test", finished: finishedAt})
	code, stdout, stderr := f.session(id, "--format", "json")
	document, err := agentsession.Read(strings.NewReader(stdout))
	if code != 0 || stderr != "" || err != nil {
		t.Fatalf("session() = %d, stderr = %q, %v; want 0 и документ", code, stderr, err)
	}
	head := document.Header
	if head.Agent != "test-agent" || head.Store != "test-files" || head.Reasoning != agentsession.ReasoningAbsent ||
		len(document.Entries) != 1 || document.Entries[0].Text != "задание второго агента" ||
		head.Outside != (agentsession.Outside{After: 1}) {
		t.Errorf("выгрузка = %+v, записи %+v; want агент и хранилище двойника, reasoning absent, одна запись", head,
			document.Entries)
	}
}
