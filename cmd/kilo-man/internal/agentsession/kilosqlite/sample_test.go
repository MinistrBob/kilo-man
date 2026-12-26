package kilosqlite

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// Markers of what must never leave the database: the row of the service table credential, the
// big service table, the foreign sessions and the file auth.json of the directory. The child
// sessions of the call leave it — with their number in every entry.
const (
	markerCredential = "метка-credential-не-для-выгрузки"
	markerService    = "метка-служебная-таблица"
	markerForeign    = "метка-посторонняя-сессия"
	markerAuth       = "метка-auth-json"
)

// The session of the call, its child sessions — the child and the child of the child — and the
// foreign sessions; the window is the one of the call 131.
const (
	callSession  = "ses_call"
	child        = "ses_child"
	grandchild   = "ses_grandchild"
	foreignEarly = "ses_foreign_early"
	foreignLate  = "ses_foreign_late"
)

var (
	windowFrom = at("2026-12-24T18:02:11Z")
	windowTo   = at("2026-12-24T18:31:47Z")
	refCall    = refOf(windowFrom, windowTo)
)

// at parses the time of the examples.
func at(stamp string) time.Time {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		panic(err)
	}
	return t
}

// ms returns the milliseconds of the epoch of the time — what the columns time_created keep.
func ms(stamp string) int64 {
	return at(stamp).UnixMilli()
}

// refOf returns the reference of the call for the window.
func refOf(from, to time.Time) agentsession.Ref {
	return agentsession.Ref{ID: callSession, From: from, To: to}
}

// sample is the database of the sample with its directory.
type sample struct {
	dir  string
	path string
}

// sampleDB builds the database of the sample in a directory of its own. The three tables have
// the DDL of the database of Kilo as the coordinator copied it on 25 December 2026. The session
// of the call has messages and parts of every kind in the window and messages before and after
// the window; the child sessions of the call — a tree two deep — have messages before, inside
// and after the window; two foreign sessions with markers in their texts stand aside — one of
// them the child of the other, which makes it no child of the call —; the service table
// credential has a marker, a big service table stands beside, and the file auth.json lies in
// the directory.
func sampleDB(t *testing.T) sample {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "kilo.db")
	db := openForWriting(t, path)
	defer db.Close()
	for _, ddl := range []string{ddlProject, ddlSession, ddlMessage, ddlPart,
		`CREATE TABLE credential (id text PRIMARY KEY, data text NOT NULL)`,
		`CREATE TABLE service_log (id INTEGER PRIMARY KEY, note text NOT NULL)`} {
		db.exec(t, ddl)
	}
	db.exec(t, `INSERT INTO credential (id, data) VALUES ('cred-1', '`+markerCredential+`')`)
	for i := 0; i < 500; i++ {
		db.exec(t, `INSERT INTO service_log (note) VALUES ('`+markerService+`')`)
	}
	db.session(t, callSession, "", ms("2026-12-24T18:02:11Z"))
	db.session(t, child, callSession, ms("2026-12-24T18:10:00Z"))
	db.session(t, grandchild, child, ms("2026-12-24T18:20:00Z"))
	db.session(t, foreignEarly, "", ms("2026-12-23T10:00:00Z"))
	db.session(t, foreignLate, foreignEarly, ms("2026-12-25T09:00:00Z"))

	// Before the window: a message of the former call of the developer.
	db.message(t, callSession, "msg_before", ms("2026-12-24T17:00:00Z"), userMessage())
	db.part(t, callSession, "msg_before", "p_before", ms("2026-12-24T17:00:00Z"), textPart("задание прежнего вызова"))
	// On the first end of the window.
	db.message(t, callSession, "msg_from", ms("2026-12-24T18:02:11Z"), userMessage())
	db.part(t, callSession, "msg_from", "p_from", ms("2026-12-24T18:02:11Z"), textPart("на границе from"))
	// The task: two texts and a file — the file is no record.
	db.message(t, callSession, "msg_user", ms("2026-12-24T18:02:13.412Z"), userMessage())
	db.part(t, callSession, "msg_user", "p_user_1", ms("2026-12-24T18:02:13.500Z"), textPart("текст задания"))
	db.part(t, callSession, "msg_user", "p_user_2", ms("2026-12-24T18:02:13.600Z"), textPart("вторая строка задания"))
	db.part(t, callSession, "msg_user", "p_user_3", ms("2026-12-24T18:02:13.700Z"),
		`{"type":"file","mime":"image/png","filename":"a.png","url":"data:a.png"}`)
	// The work: a step with a reasoning and two tools — one of them failed.
	db.message(t, callSession, "msg_work", ms("2026-12-24T18:02:14Z"), assistantMessage())
	db.part(t, callSession, "msg_work", "p_start", ms("2026-12-24T18:02:14Z"),
		fmt.Sprintf(`{"type":"step-start","time":{"start":%d}}`, ms("2026-12-24T18:02:14Z")))
	db.part(t, callSession, "msg_work", "p_reason", ms("2026-12-24T18:02:15Z"),
		fmt.Sprintf(`{"type":"reasoning","text":"<рассуждение модели>","time":{"start":%d,"end":%d}}`,
			ms("2026-12-24T18:02:15.001Z"), ms("2026-12-24T18:02:18.211Z")))
	db.part(t, callSession, "msg_work", "p_bash", ms("2026-12-24T18:02:19Z"),
		fmt.Sprintf(`{"type":"tool","callID":"call-1","tool":"bash","state":{"status":"completed",`+
			`"input":{"command":"git status --short"},"output":"<вывод инструмента>","time":{"start":%d,"end":%d}}}`,
			ms("2026-12-24T18:02:19.500Z"), ms("2026-12-24T18:02:19.900Z")))
	db.part(t, callSession, "msg_work", "p_read", ms("2026-12-24T18:02:20Z"),
		`{"type":"tool","callID":"call-2","tool":"read","state":{"status":"error","input":{"path":"nope"},"error":"нет файла"}}`)
	db.part(t, callSession, "msg_work", "p_text", ms("2026-12-24T18:02:21Z"), textPart("ответ роли"))
	db.part(t, callSession, "msg_work", "p_finish", ms("2026-12-24T18:02:22Z"),
		fmt.Sprintf(`{"type":"step-finish","reason":"stop","time":{"start":%d,"end":%d,"elapsed":6000}}`,
			ms("2026-12-24T18:02:21Z"), ms("2026-12-24T18:02:22Z")))
	// The end of the call on the last end of the window; its second text has no time of its
	// own — neither in the data nor in the row —, so it takes the time of the message.
	db.message(t, callSession, "msg_to", ms("2026-12-24T18:31:47Z"), assistantMessage())
	db.part(t, callSession, "msg_to", "p_to", ms("2026-12-24T18:31:47Z"), textPart("итог"))
	db.part(t, callSession, "msg_to", "p_to_timeless", 0, `{"type":"text","text":"без своего времени"}`)
	// A message without a time belongs to the window: its part has no time of its own either.
	db.message(t, callSession, "msg_timeless", 0, userMessage())
	db.part(t, callSession, "msg_timeless", "p_timeless", 0, `{"type":"text","text":"без времени"}`)
	// The format changed in part: a part of an unknown type, tools without a field.
	db.message(t, callSession, "msg_partial", ms("2026-12-24T18:02:30Z"), assistantMessage())
	db.part(t, callSession, "msg_partial", "p_compaction", ms("2026-12-24T18:02:30Z"),
		`{"type":"compaction","auto":true,"tail_start_id":"msg_user"}`)
	db.part(t, callSession, "msg_partial", "p_tool_nostate", ms("2026-12-24T18:02:30Z"),
		`{"type":"tool","callID":"call-3","tool":"grep"}`)
	db.part(t, callSession, "msg_partial", "p_tool_noname", ms("2026-12-24T18:02:30Z"),
		`{"type":"tool","state":{"status":"completed","input":{},"output":"ok"}}`)
	// A type the store does not know, with a field of another type than the known parts keep;
	// a known type with a field that changed its type.
	db.part(t, callSession, "msg_partial", "p_new_part", ms("2026-12-24T18:02:30Z"),
		`{"type":"new-part","time":1798235113898}`)
	db.part(t, callSession, "msg_partial", "p_tool_changed", ms("2026-12-24T18:02:30Z"),
		`{"type":"tool","tool":"write","state":{"status":"completed","input":{},"output":{"lines":1}}}`)
	// A reasoning without its text: the record goes with the empty field and a warning.
	db.part(t, callSession, "msg_partial", "p_reason_notext", ms("2026-12-24T18:02:30Z"),
		fmt.Sprintf(`{"type":"reasoning","time":{"start":%d,"end":%d}}`, ms("2026-12-24T18:02:30Z"),
			ms("2026-12-24T18:02:31Z")))
	db.part(t, callSession, "msg_partial", "p_partial_text", ms("2026-12-24T18:02:30Z"), textPart("после сжатия"))
	// A message of another role is not exported as a whole, with its parts.
	db.message(t, callSession, "msg_system", ms("2026-12-24T18:03:00Z"), `{"role":"system"}`)
	db.part(t, callSession, "msg_system", "p_system_1", ms("2026-12-24T18:03:00Z"), textPart("служебное"))
	db.part(t, callSession, "msg_system", "p_system_2", ms("2026-12-24T18:03:00Z"), textPart("тоже служебное"))
	// After the window: two parts of one message of the next call of the same session.
	db.message(t, callSession, "msg_after", ms("2026-12-24T19:00:00Z"), userMessage())
	db.part(t, callSession, "msg_after", "p_after_1", ms("2026-12-24T19:00:00Z"), textPart("замечание"))
	db.part(t, callSession, "msg_after", "p_after_2", ms("2026-12-24T19:00:01Z"), textPart("ещё одно"))
	// The child session of the call: a message of a former call before the window, the task of
	// the subagent and its work inside the window — a reasoning and a tool, as the ones of the
	// session of the call —, and a message after the window.
	db.message(t, child, "msg_child_before", ms("2026-12-24T17:30:00Z"), userMessage())
	db.part(t, child, "msg_child_before", "p_child_before", ms("2026-12-24T17:30:00Z"),
		textPart("задание прежнего вызова подагента"))
	db.message(t, child, "msg_child", ms("2026-12-24T18:10:00Z"), userMessage())
	db.part(t, child, "msg_child", "p_child", ms("2026-12-24T18:10:00Z"), textPart("задание подагента"))
	db.message(t, child, "msg_child_work", ms("2026-12-24T18:10:05Z"), assistantMessage())
	db.part(t, child, "msg_child_work", "p_child_reason", ms("2026-12-24T18:10:06Z"),
		fmt.Sprintf(`{"type":"reasoning","text":"<рассуждение подагента>","time":{"start":%d,"end":%d}}`,
			ms("2026-12-24T18:10:06.100Z"), ms("2026-12-24T18:10:06.800Z")))
	db.part(t, child, "msg_child_work", "p_child_tool", ms("2026-12-24T18:10:08Z"),
		fmt.Sprintf(`{"type":"tool","callID":"call-9","tool":"ls","state":{"status":"completed",`+
			`"input":{"path":"."},"output":"a.txt","time":{"start":%d,"end":%d}}}`,
			ms("2026-12-24T18:10:08Z"), ms("2026-12-24T18:10:08.500Z")))
	db.part(t, child, "msg_child_work", "p_child_text", ms("2026-12-24T18:10:09Z"), textPart("ответ подагента"))
	db.message(t, child, "msg_child_after", ms("2026-12-24T19:00:00Z"), userMessage())
	db.part(t, child, "msg_child_after", "p_child_after", ms("2026-12-24T19:00:00Z"),
		textPart("замечание подагенту"))
	// The child of the child: the tree is two deep.
	db.message(t, grandchild, "msg_grandchild", ms("2026-12-24T18:20:00Z"), userMessage())
	db.part(t, grandchild, "msg_grandchild", "p_grandchild", ms("2026-12-24T18:20:00Z"),
		textPart("задание подагента подагента"))
	// Other sessions: their texts carry markers.
	for _, session := range []string{foreignEarly, foreignLate} {
		db.message(t, session, "msg_"+session, ms("2026-12-24T18:05:00Z"), assistantMessage())
		db.part(t, session, "msg_"+session, "p_"+session, ms("2026-12-24T18:05:00Z"), textPart(markerForeign))
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"token":"`+markerAuth+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return sample{dir: dir, path: path}
}

// The DDL of the three tables, as the coordinator copied it from the database of Kilo. The
// table session refers to project, so the sample keeps an empty one.
const (
	ddlProject = `CREATE TABLE project (id text PRIMARY KEY)`
	ddlSession = `CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, parent_id text,
		slug text NOT NULL, directory text NOT NULL, title text NOT NULL, version text NOT NULL,
		share_url text, summary_additions integer, summary_deletions integer, summary_files integer,
		summary_diffs text, revert text, permission text, time_created integer NOT NULL,
		time_updated integer NOT NULL, time_compacting integer, time_archived integer, workspace_id text,
		path text, agent text, model text, cost real DEFAULT 0 NOT NULL, tokens_input integer DEFAULT 0 NOT NULL,
		tokens_output integer DEFAULT 0 NOT NULL, tokens_reasoning integer DEFAULT 0 NOT NULL,
		tokens_cache_read integer DEFAULT 0 NOT NULL, tokens_cache_write integer DEFAULT 0 NOT NULL, metadata text,
		CONSTRAINT fk_session_project_id_project_id_fk FOREIGN KEY (project_id) REFERENCES project(id) ON DELETE CASCADE)`
	ddlMessage = `CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL,
		time_updated integer NOT NULL, data text NOT NULL,
		CONSTRAINT fk_message_session_id_session_id_fk FOREIGN KEY (session_id) REFERENCES session(id) ON DELETE CASCADE)`
	ddlPart = `CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL,
		time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL,
		CONSTRAINT fk_part_message_id_message_id_fk FOREIGN KEY (message_id) REFERENCES message(id) ON DELETE CASCADE)`
)

// userMessage and assistantMessage are the data of a message of each role, by the keys of the
// database of Kilo.
func userMessage() string {
	return `{"role":"user","time":{"created":1798235113898},"agent":"developer"}`
}

func assistantMessage() string {
	return `{"role":"assistant","agent":"developer","mode":"code","tokens":{"total":1}}`
}

// textPart is the data of a part text.
func textPart(text string) string {
	return `{"type":"text","text":"` + text + `"}`
}

// database is a connection that writes the database of the sample.
type database struct {
	db *sql.DB
}

// openForWriting opens the database at path for writing, in the journal mode of Kilo.
func openForWriting(t *testing.T, path string) *database {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		t.Fatal(err)
	}
	return &database{db: db}
}

// Close releases the connection.
func (d *database) Close() error {
	return d.db.Close()
}

// exec runs one statement of the sample.
func (d *database) exec(t *testing.T, query string) {
	t.Helper()
	if _, err := d.db.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// session inserts a row of the table session; an empty parent is NULL.
func (d *database) session(t *testing.T, id, parent string, created int64) {
	t.Helper()
	if parent == "" {
		parent = "NULL"
	} else {
		parent = "'" + parent + "'"
	}
	d.exec(t, `INSERT INTO session (id, project_id, parent_id, slug, directory, title, version, time_created, time_updated)
		VALUES ('`+id+`', 'project-1', `+parent+`, 'abc123', '/work/issue-137', '…', '1.0', `+itoa(created)+`, `+
		itoa(created)+`)`)
}

// message inserts a row of the table message.
func (d *database) message(t *testing.T, session, id string, created int64, data string) {
	t.Helper()
	d.exec(t, `INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES ('`+id+`', '`+session+
		`', `+itoa(created)+`, `+itoa(created)+`, '`+data+`')`)
}

// part inserts a row of the table part.
func (d *database) part(t *testing.T, session, message, id string, created int64, data string) {
	t.Helper()
	d.exec(t, `INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES ('`+id+
		`', '`+message+`', '`+session+`', `+itoa(created)+`, `+itoa(created)+`, '`+data+`')`)
}

// itoa returns the decimal of the number for the statements of the sample.
func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
