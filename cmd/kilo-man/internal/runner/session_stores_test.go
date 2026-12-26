package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// The agents of the two stores of the tests: Kilo — the implementation — and the second agent —
// the double.
var (
	kiloAgent   = agentsession.Agent{Name: "kilo", Store: "kilo-sqlite", Reasons: true}
	doubleAgent = agentsession.Agent{Name: "test-agent", Store: "test-files", Reasons: false}
)

// sessionsCall is the call of the tests of the stores: the call 131 with the window of the
// record; the session is given by every test.
var sessionsCall = agentsession.Call{ID: 131, State: agentsession.Stopped,
	StartedAt: atOf("2026-12-24T18:02:11Z"), FinishedAt: atOf("2026-12-24T18:31:47Z")}

// The files of the double: the session ses_test — a task of the user, a call of a tool and an
// answer of the role inside the window, a message after the window — and another session of the
// same agent beside it.
const (
	doubleSession = `{"kind":"message","at":"2026-12-24T18:05:00Z","role":"user","text":"задание второго агента"}
{"kind":"tool","at":"2026-12-24T18:05:05Z","name":"bash","status":"completed","output":"ok"}
{"kind":"message","at":"2026-12-24T18:05:10Z","role":"assistant","text":"готово"}
{"kind":"message","at":"2026-12-24T19:00:00Z","role":"user","text":"после окна"}
`
	doubleOther = `{"kind":"message","at":"2026-12-24T18:06:00Z","role":"user","text":"задание другой сессии"}
`
)

// atOf parses the time of the examples; msOf gives its milliseconds of the epoch.
func atOf(stamp string) time.Time {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		panic(err)
	}
	return t
}

func msOf(stamp string) int64 {
	return atOf(stamp).UnixMilli()
}

// refOf returns the reference of the session in the window of the call.
func refOf(session string) agentsession.Ref {
	return agentsession.Ref{ID: session, From: sessionsCall.StartedAt, To: sessionsCall.FinishedAt}
}

// kiloDB builds a small database of Kilo at path for the store of Kilo: the three tables the
// store verifies — with the fields it needs alone —, the session ses_kilo with a reasoning of
// the model and its child ses_kilo_child with a text of the subagent, both inside the window.
func kiloDB(t *testing.T, path string) {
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
		`INSERT INTO session (id, parent_id) VALUES ('ses_kilo', NULL)`,
		`INSERT INTO session (id, parent_id) VALUES ('ses_kilo_child', 'ses_kilo')`,
		fmt.Sprintf(`INSERT INTO message (id, session_id, time_created, data) VALUES ('msg_kilo', 'ses_kilo', %d,
			'{"role":"assistant"}')`, msOf("2026-12-24T18:02:14Z")),
		fmt.Sprintf(`INSERT INTO part (id, message_id, session_id, time_created, data) VALUES ('p_kilo', 'msg_kilo',
			'ses_kilo', %d, '{"type":"reasoning","text":"<рассуждение модели>"}')`, msOf("2026-12-24T18:02:15Z")),
		fmt.Sprintf(`INSERT INTO message (id, session_id, time_created, data) VALUES ('msg_kilo_child', 'ses_kilo_child',
			%d, '{"role":"user"}')`, msOf("2026-12-24T18:10:00Z")),
		fmt.Sprintf(`INSERT INTO part (id, message_id, session_id, time_created, data) VALUES ('p_kilo_child',
			'msg_kilo_child', 'ses_kilo_child', %d, '{"type":"text","text":"работа подагента"}')`,
			msOf("2026-12-24T18:10:00Z")),
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// filesStore is the double of the store of a second agent: another place — a directory with one
// file per session — and another format — JSON lines, an entry per line: its kind, its time and
// what its kind needs. The agent keeps no reasoning and knows no child sessions: a session is
// its file alone. asked gets the number of every session the store was asked for.
type filesStore struct {
	dir   string
	asked []string
}

// Agent names the agent of the double: it keeps no reasoning.
func (f *filesStore) Agent() agentsession.Agent {
	return doubleAgent
}

// Session returns the entries of the file of the session that stand inside the window, or
// ErrNotInStore when the directory has no file of the session.
func (f *filesStore) Session(_ context.Context, ref agentsession.Ref) (agentsession.Session, error) {
	f.asked = append(f.asked, ref.ID)
	body, err := os.ReadFile(filepath.Join(f.dir, ref.ID+".jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return agentsession.Session{}, fmt.Errorf("сессия %s: %w", ref.ID, agentsession.ErrNotInStore)
	}
	if err != nil {
		return agentsession.Session{}, fmt.Errorf("хранилище %s: %w: %v", doubleAgent.Store,
			agentsession.ErrStoreUnavailable, err)
	}
	session := agentsession.Session{Entries: []agentsession.Entry{}}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var record struct {
			Kind   string `json:"kind"`
			At     string `json:"at"`
			Role   string `json:"role"`
			Text   string `json:"text"`
			Name   string `json:"name"`
			Status string `json:"status"`
			Output string `json:"output"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return agentsession.Session{}, fmt.Errorf("хранилище %s: %w: %v", doubleAgent.Store,
				agentsession.ErrUnknownFormat, err)
		}
		at, err := time.Parse(time.RFC3339, record.At)
		if err != nil {
			return agentsession.Session{}, fmt.Errorf("хранилище %s: %w: %v", doubleAgent.Store,
				agentsession.ErrUnknownFormat, err)
		}
		switch {
		case at.Before(ref.From):
			session.Outside.Before++
			continue
		case at.After(ref.To):
			session.Outside.After++
			continue
		}
		at = at.UTC()
		session.Entries = append(session.Entries, agentsession.Entry{Kind: record.Kind, At: &at, Role: record.Role,
			Text: record.Text, Name: record.Name, Status: record.Status, Output: record.Output})
	}
	return session, nil
}

// doubleIn returns the double of the second agent in a directory of its own with the sessions
// given — a file per session in its format —, registered in the assembly through its point of
// connection; the registration is taken back at the end of the test.
func doubleIn(t *testing.T, sessions map[string]string) *filesStore {
	t.Helper()
	dir := t.TempDir()
	for id, body := range sessions {
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	double := &filesStore{dir: dir}
	former := OtherStores
	OtherStores = []agentsession.Store{double}
	t.Cleanup(func() { OtherStores = former })
	return double
}

// askedFor reports whether the store was asked for the session.
func askedFor(store *filesStore, session string) bool {
	for _, id := range store.asked {
		if id == session {
			return true
		}
	}
	return false
}

// described returns one line per entry: its kind, the session it names and its text — the
// output for a tool.
func described(entries []agentsession.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		what := e.Text
		if e.Kind == agentsession.KindTool {
			what = e.Output
		}
		out = append(out, e.Kind+"|"+e.Session+"|"+what)
	}
	return out
}

// exportOf exports the call with the session from the stores through the representation.
func exportOf(t *testing.T, stores *agentsession.Registry, session string) agentsession.Document {
	t.Helper()
	call := sessionsCall
	call.Session = session
	doc, err := agentsession.Export(context.Background(), stores, agentsession.FromCall(call, call.FinishedAt),
		call.FinishedAt)
	if err != nil {
		t.Fatalf("Export(%s) error = %v; want документ вызова 131", session, err)
	}
	return doc
}

// TestTheAssemblyIsTheOneWayToTheStores covers the fourth criterion at the source: the assembly
// is one function — SessionStores —, and the implementation of Kilo takes one line in it. The
// executor and the command of the export in the local mode get the stores through it alone: the
// test of the boundary in the package agentsession leaves the import of the implementation to
// this file and to the tests.
func TestTheAssemblyIsTheOneWayToTheStores(t *testing.T) {
	body, err := os.ReadFile("session_stores.go")
	if err != nil {
		t.Fatal(err)
	}
	var declared, used []string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "func "):
			declared = append(declared, line)
		case strings.Contains(line, "kilosqlite."):
			used = append(used, line)
		}
	}
	if len(declared) != 1 || !strings.HasPrefix(declared[0], "func SessionStores(") {
		t.Errorf("функции сборки = %q; want одна — SessionStores: исполнитель и команда получают хранилища "+
			"только через неё", declared)
	}
	if len(used) != 1 {
		t.Errorf("строки сборки с реализацией Kilo = %q; want одна строка", used)
	}
}

// TestTheAssemblyKeepsTheStoreOfKiloFirst covers the registry from the assembly with no other
// agent registered: kilo-sqlite alone answers a session of Kilo, at the path given, and a
// session of another agent is refused by the name of the store of Kilo alone.
func TestTheAssemblyKeepsTheStoreOfKiloFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	stores, err := SessionStores(path)
	if err != nil {
		t.Fatalf("SessionStores() error = %v; want реестр с kilo-sqlite", err)
	}
	session, agent, err := stores.Session(context.Background(), refOf("ses_kilo"), 131)
	if want := []string{"reasoning||<рассуждение модели>", "message|ses_kilo_child|работа подагента"}; err != nil ||
		agent != kiloAgent || !reflect.DeepEqual(described(session.Entries), want) {
		t.Errorf("Session(ses_kilo) = %q, %+v, %v; want сессия из базы Kilo от %+v — с дочерней и её номером",
			described(session.Entries), agent, err, kiloAgent)
	}
	_, _, err = stores.Session(context.Background(), refOf("ses_test"), 131)
	if want := "сессия ses_test вызова 131 не найдена в хранилищах: kilo-sqlite"; err == nil || err.Error() != want {
		t.Errorf("Session(ses_test) error = %v; want %q", err, want)
	}
}

// TestTheAssemblyAnswersTheSessionOfKiloFromKilo covers the seventh criterion on the example of
// the contract — a request of a session of Kilo to the registry from the assembly: kilo-sqlite
// answers with the session; the double got the request and answered ErrNotInStore; the export
// of the call goes from the implementation of Kilo.
func TestTheAssemblyAnswersTheSessionOfKiloFromKilo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	double := doubleIn(t, map[string]string{"ses_test": doubleSession})
	stores, err := SessionStores(path)
	if err != nil {
		t.Fatalf("SessionStores() error = %v; want реестр с kilo-sqlite и двойником", err)
	}
	session, agent, err := stores.Session(context.Background(), refOf("ses_kilo"), 131)
	if want := []string{"reasoning||<рассуждение модели>", "message|ses_kilo_child|работа подагента"}; err != nil ||
		agent != kiloAgent || !reflect.DeepEqual(described(session.Entries), want) {
		t.Fatalf("Session(ses_kilo) = %q, %+v, %v; want сессия от %+v", described(session.Entries), agent, err,
			kiloAgent)
	}
	if !askedFor(double, "ses_kilo") {
		t.Errorf("двойник не получил запрос сессии Kilo; want получил: реестр опрашивает все хранилища")
	}
	if _, err := double.Session(context.Background(), refOf("ses_kilo")); !errors.Is(err, agentsession.ErrNotInStore) {
		t.Errorf("Session(ses_kilo) двойника error = %v; want %v", err, agentsession.ErrNotInStore)
	}
	head := exportOf(t, stores, "ses_kilo").Header
	if head.Agent != kiloAgent.Name || head.Store != kiloAgent.Store ||
		head.Reasoning != agentsession.ReasoningStored || head.Counts.Reasoning != 1 {
		t.Errorf("заголовок: agent %q, store %q, reasoning %q, рассуждений %d; want %+v, %q и 1: выгрузка идёт от "+
			"реализации Kilo", head.Agent, head.Store, head.Reasoning, head.Counts.Reasoning, kiloAgent,
			agentsession.ReasoningStored)
	}
}

// TestTheAssemblyAnswersTheSessionOfTheDoubleFromTheDouble covers the sixth and the eighth
// criteria: the double — a directory with files in another format, Reasons: false — is
// registered by the same assembly through its point of connection, and nothing of the executor
// is substituted; its session is answered by the double alone with the entries of the session
// itself: the double knows no child sessions, though the directory holds another session of the
// agent beside it.
func TestTheAssemblyAnswersTheSessionOfTheDoubleFromTheDouble(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	double := doubleIn(t, map[string]string{"ses_test": doubleSession, "ses_test_other": doubleOther})
	stores, err := SessionStores(path)
	if err != nil {
		t.Fatalf("SessionStores() error = %v; want реестр с kilo-sqlite и двойником", err)
	}
	if agent := double.Agent(); agent.Reasons || agent.Store == kiloAgent.Store || agent.Name == kiloAgent.Name {
		t.Errorf("Agent() двойника = %+v; want другой агент и другое хранилище без рассуждений", agent)
	}
	session, agent, err := stores.Session(context.Background(), refOf("ses_test"), 131)
	if want := []string{"message||задание второго агента", "tool||ok", "message||готово"}; err != nil ||
		agent != doubleAgent || !reflect.DeepEqual(described(session.Entries), want) ||
		session.Outside != (agentsession.Outside{After: 1}) {
		t.Fatalf("Session(ses_test) = %q, %+v, %+v, %v; want записи самой сессии из формата двойника %+v, "+
			"1 сообщение после окна", described(session.Entries), session.Outside, agent, err, doubleAgent)
	}
	head := exportOf(t, stores, "ses_test").Header
	if head.Agent != doubleAgent.Name || head.Store != doubleAgent.Store ||
		head.Reasoning != agentsession.ReasoningAbsent {
		t.Errorf("заголовок: agent %q, store %q, reasoning %q; want %+v и %q", head.Agent, head.Store,
			head.Reasoning, doubleAgent, agentsession.ReasoningAbsent)
	}
}

// TestTheAssemblyRefusesTheSessionThatNoStoreKeeps covers the ninth criterion — the last example
// of the contract: a session that neither store keeps is refused, and the refusal names both
// stores by the field store.
func TestTheAssemblyRefusesTheSessionThatNoStoreKeeps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	double := doubleIn(t, map[string]string{"ses_test": doubleSession})
	stores, err := SessionStores(path)
	if err != nil {
		t.Fatalf("SessionStores() error = %v; want реестр с kilo-sqlite и двойником", err)
	}
	_, _, err = stores.Session(context.Background(), refOf("ses_nobody"), 131)
	want := "сессия ses_nobody вызова 131 не найдена в хранилищах: kilo-sqlite, test-files"
	if err == nil || err.Error() != want || !errors.Is(err, agentsession.ErrNotFoundInStores) {
		t.Errorf("Session(ses_nobody) error = %v; want %q", err, want)
	}
	if !askedFor(double, "ses_nobody") {
		t.Errorf("двойник не получил запрос; want получил: отказ называют оба хранилища")
	}
}
