package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// sessionsFixture serves the executor of the export — the executor in the mode --sessions-only —
// over a Kilo database of its own.
type sessionsFixture struct {
	t        *testing.T
	logs     string
	url      string
	executor *Executor
	client   *ExecutorClient
}

// newSessionsFixture serves the executor of the export at a Kilo database of its own: the call
// 131 with the session ses_kilo, its child and a reasoning (kiloDB). The double of the second
// agent is registered by doubleIn before, and the assembly takes it in.
func newSessionsFixture(t *testing.T) *sessionsFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	return serveSessions(t, path, 0)
}

// serveSessions serves the executor of the export over the database of Kilo at path, with the
// stores the assembly gives at this moment; with an idle above zero the executor ends itself
// after it.
func serveSessions(t *testing.T, path string, idle time.Duration) *sessionsFixture {
	t.Helper()
	logs := filepath.Join(t.TempDir(), "logs")
	executor, err := NewSessionsOnly(path, logs, idle)
	if err != nil {
		t.Fatalf("NewSessionsOnly(%s) error = %v; want исполнитель выгрузки", path, err)
	}
	server := httptest.NewServer(executor)
	t.Cleanup(server.Close)
	return &sessionsFixture{t: t, logs: logs, url: server.URL, executor: executor,
		client: NewExecutorClient(server.URL, 10*time.Second)}
}

// request returns the body for a session of the tests: the call 131 of the example with the
// window and the outcome of its record.
func (f *sessionsFixture) request(call int64) SessionRequest {
	finished, log := atOf("2026-12-24T18:31:47Z"), "/var/log/kilo-man/call-131.log"
	return SessionRequest{Call: call, Task: 66, Attempt: 70, Role: RoleDeveloper,
		From: atOf("2026-12-24T18:02:11Z"), To: finished, State: agentsession.Stopped,
		FinishedAt: &finished, Log: &log}
}

// send makes the request to the executor of the fixture as it is and returns the status, the
// content type and the body of the answer.
func (f *sessionsFixture) send(method, path, body string) (int, http.Header, string) {
	f.t.Helper()
	request, err := http.NewRequest(method, f.url+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	response, err := f.client.client.Do(request)
	if err != nil {
		f.t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return response.StatusCode, response.Header, string(data)
}

// sessionBody returns the request as the JSON of the body of the command.
func sessionBody(t *testing.T, request SessionRequest) string {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// refusalMessage reads the message of the body of a refusal.
func refusalMessage(t *testing.T, body string) string {
	t.Helper()
	var refused refusal
	if err := json.Unmarshal([]byte(body), &refused); err != nil {
		t.Fatalf("тело отказа %q не читается: %v", body, err)
	}
	return refused.Message
}

// headerOfExample is the first example of section 2 of the record: the header of the call 131
// with the session that keeps reasoning.
const headerOfExample = `{"format":"kilo-man.session/1","kind":"header","call":131,"task":66,"attempt":70,` +
	`"role":"developer","session":"ses_7f3a…","agent":"kilo","store":"kilo-sqlite",` +
	`"exported_at":"2026-12-24T19:40:05.123Z","window":{"from":"2026-12-24T18:02:11.000Z",` +
	`"to":"2026-12-24T18:31:47.000Z"},"outcome":{"state":"stopped","error":"",` +
	`"started_at":"2026-12-24T18:02:11.000Z","finished_at":"2026-12-24T18:31:47.000Z"},` +
	`"log":"/var/log/kilo-man/call-131.log","file":null,"reasoning":"stored","counts":{"message":4,` +
	`"reasoning":70,"tool":137,"step":142,"error":0,"other":0},"outside":{"before":0,"after":0},` +
	`"warnings":[]}` + "\n"

// TestTheExecutorOfTheExportRefusesThePathsOfTheCalls covers the mode --sessions-only at the
// paths of the calls: /v1/calls and everything under it answers 404 with the refusal of the
// executor of the export, whatever the method and the body — no role starts by it. By that
// answer the readiness of the container is told: the client reads it as ErrNoCall.
func TestTheExecutorOfTheExportRefusesThePathsOfTheCalls(t *testing.T) {
	f := newSessionsFixture(t)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/calls", `{"id":131,"mark":"m","repo":"/tp","base":"origin/develop"}`},
		{http.MethodPost, "/v1/calls", ""},
		{http.MethodGet, "/v1/calls/131", ""},
		{http.MethodPost, "/v1/calls/131/stop", ""},
		{http.MethodGet, "/v1/calls", ""},
		{http.MethodDelete, "/v1/calls/131/stop/extra", ""},
	} {
		status, _, body := f.send(tc.method, tc.path, tc.body)
		if want := `{"message":"` + noRoles + `"` + "}\n"; status != http.StatusNotFound || body != want {
			t.Errorf("%s %s = %d %q; want 404 с телом-отказом %q", tc.method, tc.path, status, body, want)
		}
	}
	if _, err := f.client.Start(context.Background(), CallRequest{ID: 131, Mark: "m", Repo: "/tp",
		Base: "origin/develop"}); !errors.Is(err, ErrNoCall) {
		t.Errorf("Start() error = %v; want %v: исполнитель выгрузки не принимает вызов", err, ErrNoCall)
	}
	if _, err := f.client.State(context.Background(), 131); !errors.Is(err, ErrNoCall) {
		t.Errorf("State(131) error = %v; want %v: готовность узнаётся по 404", err, ErrNoCall)
	}
}

// TestTheExecutorOfTheCallsHasNoPathOfTheSessions covers the part of the third criterion of
// «Как пойму» about the route: the executor of the calls — the container of the role — has no
// path of the sessions, whatever is asked of it.
func TestTheExecutorOfTheCallsHasNoPathOfTheSessions(t *testing.T) {
	f := newExecutorFixture(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/sessions/ses_1"},
		{http.MethodGet, "/v1/sessions/ses_1"},
		{http.MethodPost, "/v1/sessions"},
	} {
		request, _ := http.NewRequest(tc.method, f.client.base+tc.path, strings.NewReader("{}"))
		response, err := f.client.client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s: статус %d; want %d: маршрута у исполнителя вызовов нет", tc.method, tc.path,
				response.StatusCode, http.StatusNotFound)
		}
	}
}

// TestTheExecutorOfTheExportRefusesWhatIsNotAValidRequest covers the 400 of the route — the body
// that does not parse, a field the header cannot be built without, an unknown state, a number
// that is not positive, a window that does not parse or ends before it starts, a session of
// other signs —, the 405 of another method on the path of a session and the 404 of the path
// without a session: the interface has no list of sessions.
func TestTheExecutorOfTheExportRefusesWhatIsNotAValidRequest(t *testing.T) {
	f := newSessionsFixture(t)
	for _, tc := range []struct {
		name, path, raw, want string
		change                func(*SessionRequest)
	}{
		{name: "not JSON", path: "ses_kilo", raw: "{not json", want: "тело запроса не читается"},
		{name: "window that does not parse", path: "ses_kilo",
			raw:  `{"call":131,"from":"вчера","to":"2026-12-24T18:31:47Z","state":"stopped"}`,
			want: "тело запроса не читается"},
		{name: "no call", path: "ses_kilo", change: func(r *SessionRequest) { r.Call = 0 },
			want: "номер вызова должен быть положительным, получен 0"},
		{name: "call below zero", path: "ses_kilo", change: func(r *SessionRequest) { r.Call = -131 },
			want: "номер вызова должен быть положительным"},
		{name: "no from", path: "ses_kilo", change: func(r *SessionRequest) { r.From = time.Time{} },
			want: "окно вызова должно быть задано"},
		{name: "no to", path: "ses_kilo", change: func(r *SessionRequest) { r.To = time.Time{} },
			want: "окно вызова должно быть задано"},
		{name: "no state", path: "ses_kilo", change: func(r *SessionRequest) { r.State = "" },
			want: "состояние вызова должно быть задано"},
		{name: "unknown state", path: "ses_kilo", change: func(r *SessionRequest) { r.State = "done" },
			want: `неизвестное состояние вызова "done"`},
		{name: "from after to", path: "ses_kilo", change: func(r *SessionRequest) { r.From, r.To = r.To, r.From },
			want: "начало окна позже конца"},
		{name: "session with a dot", path: "ses.kilo", want: `номер сессии "ses.kilo" не состоит`},
		{name: "session with an ellipsis", path: "ses_7f3a…", want: `номер сессии "ses_7f3a…" не состоит`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := f.request(131)
			if tc.change != nil {
				tc.change(&request)
			}
			body := tc.raw
			if body == "" {
				body = sessionBody(t, request)
			}
			status, _, got := f.send(http.MethodPost, "/v1/sessions/"+tc.path, body)
			if status != http.StatusBadRequest || !strings.Contains(refusalMessage(t, got), tc.want) {
				t.Errorf("POST /v1/sessions/%s = %d %q; want 400 с причиной %q", tc.path, status, got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/v1/sessions/ses_kilo", http.StatusMethodNotAllowed},
		{http.MethodPut, "/v1/sessions/ses_kilo", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/v1/sessions/ses_kilo", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/sessions", http.StatusNotFound},
		{http.MethodPost, "/v1/sessions/", http.StatusNotFound},
		{http.MethodPost, "/v1/sessions/ses_kilo/extra", http.StatusNotFound},
		{http.MethodGet, "/v1/other", http.StatusNotFound},
	} {
		status, _, body := f.send(tc.method, tc.path, sessionBody(t, f.request(131)))
		if status != tc.want {
			t.Errorf("%s %s = %d %q; want %d", tc.method, tc.path, status, body, tc.want)
		}
	}
}

// TestTheExecutorOfTheExportAssemblesTheHeaderFromTheRequest covers the header the executor
// assembles as a whole: what the record gives comes from the request — the window as it is,
// its end is not counted again by the state —, the rest is added by the export. A field that is
// missing goes into the header empty; summary and save are false by default: the answer is the
// document with its entries, and no file is written.
func TestTheExecutorOfTheExportAssemblesTheHeaderFromTheRequest(t *testing.T) {
	f := newSessionsFixture(t)
	f.executor.now = func() time.Time { return atOf("2026-12-24T19:40:05.123Z") }

	// The call still runs in the record: the window closes where the command said, not now.
	running := f.request(131)
	running.State = store.CallActive
	status, header, body := f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, running))
	document, err := agentsession.Read(strings.NewReader(body))
	if err != nil || status != http.StatusOK || header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("POST /v1/sessions/ses_kilo = %d %q, %v; want 200 с документом JSON-строками", status, body, err)
	}
	want := agentsession.Header{
		Format:     agentsession.Format,
		Kind:       agentsession.KindHeader,
		Call:       131,
		Task:       66,
		Attempt:    70,
		Role:       RoleDeveloper,
		Session:    "ses_kilo",
		Agent:      kiloAgent.Name,
		Store:      kiloAgent.Store,
		ExportedAt: atOf("2026-12-24T19:40:05.123Z"),
		Window:     agentsession.Window{From: atOf("2026-12-24T18:02:11Z"), To: atOf("2026-12-24T18:31:47Z")},
		Outcome: agentsession.Outcome{State: store.CallActive, StartedAt: atOf("2026-12-24T18:02:11Z"),
			FinishedAt: timePtr(atOf("2026-12-24T18:31:47Z"))},
		Log:       stringPtr("/var/log/kilo-man/call-131.log"),
		Reasoning: agentsession.ReasoningStored,
		Counts:    agentsession.Counts{Message: 1, Reasoning: 1},
		// The first entry of the window is the reasoning, not a message of the user: the export
		// warns that the window could have cut the entries.
		Warnings: []string{"окно могло срезать записи: первая запись окна — запись reasoning, а не сообщение user"},
	}
	if !reflect.DeepEqual(document.Header, want) {
		t.Errorf("заголовок = %+v; want %+v: из запроса как есть, остальное — от выгрузки", document.Header, want)
	}
	if got := described(document.Entries); !reflect.DeepEqual(got,
		[]string{"reasoning||<рассуждение модели>", "message|ses_kilo_child|работа подагента"}) {
		t.Errorf("записи = %q; want рассуждение сессии и сообщение дочерней сессии", got)
	}

	// The fields that are not needed are missing: the header carries them empty.
	bare := SessionRequest{Call: 131, From: atOf("2026-12-24T18:02:11Z"), To: atOf("2026-12-24T18:31:47Z"),
		State: agentsession.Stopped}
	_, _, body = f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, bare))
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(lines) != 3 {
		t.Errorf("документ из %d строк %q; want заголовок и 2 записи: summary по умолчанию false", len(lines), lines)
	}
	for _, part := range []string{`"task":0`, `"attempt":0`, `"role":""`, `"error":""`, `"finished_at":null`,
		`"log":null`, `"file":null`, `"window":{"from":"2026-12-24T18:02:11.000Z","to":"2026-12-24T18:31:47.000Z"}`,
		`"outcome":{"state":"stopped","error":"","started_at":"2026-12-24T18:02:11.000Z","finished_at":null}`} {
		if !strings.Contains(lines[0], part) {
			t.Errorf("в заголовке %q нет %s: отсутствующее поле идёт в заголовок пустым", lines[0], part)
		}
	}
	if _, err := os.Stat(filepath.Join(f.logs, "call-131.session.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("файл выгрузки без save: %v; want файла нет", err)
	}

	// The summary is the header alone.
	summary := f.request(131)
	summary.Summary = true
	_, _, got := f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, summary))
	if !strings.HasSuffix(got, "\n") || strings.Count(got, "\n") != 1 || !strings.Contains(got, `"task":66`) {
		t.Errorf("summary = %q; want одна строка — заголовок", got)
	}
}

// timePtr and stringPtr return the pointers to the values, as the request and the header carry them.
func timePtr(t time.Time) *time.Time { return &t }

func stringPtr(s string) *string { return &s }

// kiloExample builds the database of Kilo behind the first example of section 2 of the record:
// the session begins with the four entries of the example — the task of the user, a reasoning, a
// call of bash and the start of a step —, the work of the role brings the counts to the ones of
// the header — 70 reasonings, 137 tools and 142 steps —, and three messages follow.
func kiloExample(t *testing.T, path, session string) {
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
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	message, err := tx.Prepare(`INSERT INTO message (id, session_id, time_created, data) VALUES (?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	part, err := tx.Prepare(`INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO session (id, parent_id) VALUES (?, NULL)`, session); err != nil {
		t.Fatal(err)
	}
	at := msOf("2026-12-24T18:03:00Z") // the rest of the work of the role: inside the window
	put := func(statement *sql.Stmt, args ...any) {
		t.Helper()
		if _, err := statement.Exec(args...); err != nil {
			t.Fatal(err)
		}
	}
	reasoning := func(start int64) string {
		return `{"type":"reasoning","text":"<рассуждение модели>","time":{"start":` + decimal(start) + `,"end":` +
			decimal(start+3210) + `}}`
	}
	tool := func(start int64) string {
		return `{"type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"git status --short"},` +
			`"output":"<вывод инструмента>","error":"","time":{"start":` + decimal(start) + `,"end":` +
			decimal(start+400) + `}}}`
	}
	step := func(kind string, start int64) string {
		return `{"type":"` + kind + `","time":{"start":` + decimal(start) + `}}`
	}
	// The task of the user.
	put(message, "msg_1", session, msOf("2026-12-24T18:02:13.412Z"), `{"role":"user"}`)
	put(part, "p_1", "msg_1", session, msOf("2026-12-24T18:02:13.412Z"), `{"type":"text","text":"<текст задания>"}`)
	// The work: the three entries of the example first, then the counts.
	put(message, "msg_2", session, msOf("2026-12-24T18:02:14Z"), `{"role":"assistant"}`)
	put(part, "p_2", "msg_2", session, at, reasoning(msOf("2026-12-24T18:02:15.001Z")))
	put(part, "p_3", "msg_2", session, at, tool(msOf("2026-12-24T18:02:19.500Z")))
	put(part, "p_4", "msg_2", session, at, step("step-start", msOf("2026-12-24T18:02:20.100Z")))
	for i := 0; i < 69; i++ {
		put(part, "r_"+decimal(int64(i)), "msg_2", session, at, reasoning(at))
	}
	for i := 0; i < 136; i++ {
		put(part, "t_"+decimal(int64(i)), "msg_2", session, at, tool(at))
	}
	for i := 0; i < 141; i++ {
		put(part, "s_"+decimal(int64(i)), "msg_2", session, at, step("step-finish", at))
	}
	// The dialogue goes on: three messages.
	put(message, "msg_3", session, at, `{"role":"assistant"}`)
	put(part, "p_5", "msg_3", session, at, `{"type":"text","text":"ответ"}`)
	put(message, "msg_4", session, msOf("2026-12-24T18:03:01Z"), `{"role":"user"}`)
	put(part, "p_6", "msg_4", session, at, `{"type":"text","text":"замечание"}`)
	put(message, "msg_5", session, msOf("2026-12-24T18:03:02Z"), `{"role":"assistant"}`)
	put(part, "p_7", "msg_5", session, at, `{"type":"text","text":"правка"}`)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// decimal returns the decimal of the number for the data of the parts.
func decimal(n int64) string {
	return strconv.FormatInt(n, 10)
}

// TestTheExecutorOfTheExportWritesTheHeaderOfTheExampleByBytes covers the sixth criterion: the
// header the executor assembles is by bytes equal to the first example of section 2 of the
// record with exported_at of the example. The example abbreviates the session with an ellipsis,
// and such a number the route refuses; so the document of that session is read through the
// method of the executor alone, and the route answers with the same header for the session
// ses_7f3a, followed by the entries.
func TestTheExecutorOfTheExportWritesTheHeaderOfTheExampleByBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloExample(t, path, "ses_7f3a…")
	f := serveSessions(t, path, 0)
	f.executor.now = func() time.Time { return atOf("2026-12-24T19:40:05.123Z") }
	request := f.request(131)
	document, err := f.executor.document(context.Background(), "ses_7f3a…", request)
	if err != nil {
		t.Fatalf("document() error = %v; want документ вызова 131", err)
	}
	if got, err := document.Summary(); err != nil || got != headerOfExample {
		t.Errorf("Summary() =\n%s\nwant по байтам\n%s", got, headerOfExample)
	}

	path = filepath.Join(t.TempDir(), "kilo.db")
	kiloExample(t, path, "ses_7f3a")
	f = serveSessions(t, path, 0)
	f.executor.now = func() time.Time { return atOf("2026-12-24T19:40:05.123Z") }
	status, header, body := f.send(http.MethodPost, "/v1/sessions/ses_7f3a", sessionBody(t, request))
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if status != http.StatusOK || header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("POST /v1/sessions/ses_7f3a = %d, %q; want 200 с документом JSON-строками", status, body)
	}
	if want := strings.Replace(headerOfExample, "ses_7f3a…", "ses_7f3a", 1); lines[0]+"\n" != want {
		t.Errorf("заголовок =\n%s\nwant по байтам, с номером сессии без сокращения,\n%s", lines[0], want)
	}
	second := ""
	if len(lines) > 1 {
		second = lines[1]
	}
	if want := `{"n":1,"kind":"message","at":"2026-12-24T18:02:13.412Z","role":"user","text":"<текст задания>"}`; len(lines) != 354 || second != want {
		t.Errorf("документ из %d строк, вторая %q; want заголовок и 353 записи, первая из них %s", len(lines),
			second, want)
	}
}

// TestTheExecutorOfTheExportSavesTheFileOfTheExport covers save: before the answer the full
// document lies in the file of the export beside the logs — written with the rights 0600,
// without a temporary file left —, the header names the file, a summary keeps the whole document
// in the file, a repeated request replaces the file. A file that cannot be written takes its
// temporary file away and is 500.
func TestTheExecutorOfTheExportSavesTheFileOfTheExport(t *testing.T) {
	f := newSessionsFixture(t)
	request := f.request(131)
	request.Save = true
	file := filepath.Join(f.logs, "call-131.session.jsonl")
	temp := filepath.Join(f.logs, ".call-131.session.jsonl.tmp")
	status, _, body := f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, request))
	info, err := os.Stat(file)
	if status != http.StatusOK || err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("save = %d, файл %s: %v, права %v; want 200 и файл с правами 0600", status, file, err, info)
	}
	if content, err := os.ReadFile(file); err != nil || string(content) != body || !strings.Contains(body,
		`"file":"`+filepath.ToSlash(file)+`"`) {
		t.Errorf("файл выгрузки = %q, %v; want документ ответа %q с путём файла в заголовке", content, err, body)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("временный файл %s остался: %v; want переименован", temp, err)
	}

	// A summary saves the whole document just the same: one line in the answer, the header and
	// the entries in the file.
	request.Summary = true
	status, _, summary := f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, request))
	content, _ := os.ReadFile(file)
	saved := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if status != http.StatusOK || strings.Count(summary, "\n") != 1 || len(saved) != 3 || saved[0]+"\n" != summary {
		t.Errorf("summary = %q, файл = %q; want одна строка в ответе и весь документ в файле", summary, content)
	}

	// A repeated request replaces the file.
	request.Summary, request.Role = false, RoleReviewer
	if status, _, _ := f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, request)); status != http.StatusOK {
		t.Fatalf("повторный запрос = %d; want 200", status)
	}
	if content, _ := os.ReadFile(file); !strings.Contains(string(content), `"role":"reviewer"`) {
		t.Errorf("файл после повторного запроса = %q; want заменён: роль reviewer", content)
	}

	// Without save nothing is written and the header says so.
	other := f.request(132)
	status, _, body = f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, other))
	if status != http.StatusOK || !strings.Contains(body, `"file":null`) {
		t.Errorf("без save = %d %q; want 200 и file: null", status, body)
	}
	if _, err := os.Stat(filepath.Join(f.logs, "call-132.session.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("файл выгрузки без save: %v; want файла нет", err)
	}

	// The file cannot take the place of its name: the temporary file goes, the answer is 500.
	blocked := f.request(133)
	blocked.Save = true
	if err := os.Mkdir(filepath.Join(f.logs, "call-133.session.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	status, _, body = f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, blocked))
	if status != http.StatusInternalServerError ||
		!strings.Contains(refusalMessage(t, body), "файл выгрузки "+filepath.Join(f.logs, "call-133.session.jsonl")+" не записан") {
		t.Errorf("файл не записан = %d %q; want 500 с причиной в message", status, body)
	}
	if _, err := os.Stat(filepath.Join(f.logs, ".call-133.session.jsonl.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("временный файл не удалён: %v", err)
	}

	// The path of the temporary file is taken by a directory, and the file of the export lies
	// there with its former content: nothing is written over it — the answer is 500, the former
	// content stands and the path of the temporary file is free again. A write straight into the
	// file would replace the content and answer 200.
	kept := f.request(134)
	kept.Save = true
	former := "прежняя выгрузка\n"
	if err := os.WriteFile(filepath.Join(f.logs, "call-134.session.jsonl"), []byte(former), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.logs, ".call-134.session.jsonl.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	status, _, body = f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, kept))
	stored, readErr := os.ReadFile(filepath.Join(f.logs, "call-134.session.jsonl"))
	if status != http.StatusInternalServerError ||
		!strings.Contains(refusalMessage(t, body), "файл выгрузки "+filepath.Join(f.logs, "call-134.session.jsonl")+" не записан") ||
		readErr != nil || string(stored) != former {
		t.Errorf("занятый путь временного файла = %d %q, файл = %q, %v; want 500 и прежнее содержимое на месте",
			status, body, stored, readErr)
	}
	if _, err := os.Stat(filepath.Join(f.logs, ".call-134.session.jsonl.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("путь временного файла не освобождён: %v; want каталог убран", err)
	}
}

// TestTheExecutorOfTheExportTellsWhatNoStoreKeepsAndWhatFailsToRead covers the 404 of a session
// no store keeps — the refusal names both stores —, and the 500 of a reading that failed: the
// store is unavailable, its format is not known, the session is found in several stores. Each
// answer carries its cause in the message.
func TestTheExecutorOfTheExportTellsWhatNoStoreKeepsAndWhatFailsToRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	double := doubleIn(t, map[string]string{"ses_test": doubleSession})
	f := serveSessions(t, path, 0)
	status, _, body := f.send(http.MethodPost, "/v1/sessions/ses_nobody", sessionBody(t, f.request(131)))
	if want := "сессия ses_nobody вызова 131 не найдена в хранилищах: kilo-sqlite, test-files"; status != http.StatusNotFound ||
		refusalMessage(t, body) != want || !askedFor(double, "ses_nobody") {
		t.Errorf("POST ses_nobody = %d %q; want 404 с %q", status, body, want)
	}
	_, err := f.client.Session(context.Background(), "ses_nobody", f.request(131))
	if err == nil || !strings.Contains(err.Error(), "не найдена в хранилищах: kilo-sqlite, test-files") {
		t.Errorf("Session(ses_nobody) error = %v; want причина из message, называющая оба хранилища", err)
	}

	// The session lies in two stores: kilo-sqlite and the double.
	doubleIn(t, map[string]string{"ses_kilo": doubleSession})
	f = serveSessions(t, path, 0)
	status, _, body = f.send(http.MethodPost, "/v1/sessions/ses_kilo", sessionBody(t, f.request(131)))
	if status != http.StatusInternalServerError ||
		refusalMessage(t, body) != "сессия ses_kilo вызова 131 найдена в нескольких хранилищах: kilo-sqlite, test-files" {
		t.Errorf("сессия в двух хранилищах = %d %q; want 500 с ошибкой неоднозначности", status, body)
	}

	// The database of Kilo is not there at all, and there it is empty: no table to read. The
	// double stands registered with its sessions: it has not this one, so the failure of Kilo is
	// the answer.
	for _, tc := range []struct {
		name, file, want string
		empty            bool
	}{
		{name: "unavailable", file: filepath.Join(t.TempDir(), "no", "kilo.db"), want: "хранилище kilo-sqlite недоступно"},
		{name: "unknown format", file: filepath.Join(t.TempDir(), "kilo.db"), empty: true, want: "формат не опознан"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.empty {
				if err := os.WriteFile(tc.file, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f := serveSessions(t, tc.file, 0)
			status, _, body := f.send(http.MethodPost, "/v1/sessions/ses_none", sessionBody(t, f.request(131)))
			if status != http.StatusInternalServerError || !strings.Contains(refusalMessage(t, body), tc.want) {
				t.Errorf("POST ses_none = %d %q; want 500 с причиной %q", status, body, tc.want)
			}
		})
	}
}

// TestTheExecutorOfTheExportEndsItselfWhenItIsIdle covers the end by itself: with no request
// the executor ends after its idle period from the start, and a request moves the term — the
// period is counted from the end of the last request.
func TestTheExecutorOfTheExportEndsItselfWhenItIsIdle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	t.Run("from the start without a request", func(t *testing.T) {
		f := serveSessions(t, path, 500*time.Millisecond)
		select {
		case <-f.executor.Idle():
			t.Fatal("исполнитель завершился до срока")
		default:
		}
		select {
		case <-f.executor.Idle():
		case <-time.After(10 * time.Second):
			t.Fatal("исполнитель не завершился сам после срока простоя")
		}
	})
	t.Run("from the end of the last request", func(t *testing.T) {
		const idle = 2 * time.Second
		f := serveSessions(t, path, idle)
		time.Sleep(1300 * time.Millisecond)
		if status, _, _ := f.send(http.MethodGet, "/v1/calls/131", ""); status != http.StatusNotFound {
			t.Fatalf("GET /v1/calls/131 = %d; want 404", status)
		}
		// The term of the start has passed; the request moved it.
		time.Sleep(time.Second)
		select {
		case <-f.executor.Idle():
			t.Fatal("исполнитель завершился по сроку от старта, а не от конца последнего запроса")
		default:
		}
		select {
		case <-f.executor.Idle():
		case <-time.After(10 * time.Second):
			t.Fatal("исполнитель не завершился сам после срока простоя")
		}
	})
}

// TestTheExecutorOfTheExportReadsTheSessionOfTheSecondAgent covers the sixth criterion of
// «Как пойму» by the route: the double of the second agent — another place and another format,
// registered by the same assembly — answers the request of its session with its agent and its
// store, reasoning absent and the entries of the session itself alone; a session of Kilo still
// comes from the implementation of Kilo, and the double is asked and answers ErrNotInStore; a
// session nobody keeps is refused by the names of both stores.
func TestTheExecutorOfTheExportReadsTheSessionOfTheSecondAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	kiloDB(t, path)
	double := doubleIn(t, map[string]string{"ses_test": doubleSession, "ses_test_other": doubleOther})
	f := serveSessions(t, path, 0)
	ctx := context.Background()

	document, err := f.client.Session(ctx, "ses_test", f.request(131))
	if err != nil {
		t.Fatalf("Session(ses_test) error = %v; want документ от двойника", err)
	}
	head := document.Header
	if head.Agent != doubleAgent.Name || head.Store != doubleAgent.Store || head.Reasoning != agentsession.ReasoningAbsent {
		t.Errorf("заголовок: agent %q, store %q, reasoning %q; want %+v и %q", head.Agent, head.Store,
			head.Reasoning, doubleAgent, agentsession.ReasoningAbsent)
	}
	if got := described(document.Entries); !reflect.DeepEqual(got,
		[]string{"message||задание второго агента", "tool||ok", "message||готово"}) {
		t.Errorf("записи = %q; want записи самой сессии из формата двойника", got)
	}
	for _, entry := range document.Entries {
		if entry.Session != "" || strings.Contains(entry.Text, "другой сессии") {
			t.Errorf("запись %+v назвала иную сессию: у двойника нет дочерних", entry)
		}
	}

	// A session of Kilo comes from Kilo; the double was asked and has it not.
	document, err = f.client.Session(ctx, "ses_kilo", f.request(131))
	head = document.Header
	if err != nil || head.Agent != kiloAgent.Name || head.Store != kiloAgent.Store ||
		head.Reasoning != agentsession.ReasoningStored || head.Counts.Reasoning != 1 {
		t.Errorf("Session(ses_kilo) = %+v, %v; want выгрузка от реализации Kilo", head, err)
	}
	if !askedFor(double, "ses_kilo") {
		t.Errorf("двойник не получил запрос сессии Kilo; want получил")
	}
	if _, err := double.Session(ctx, agentsession.Ref{ID: "ses_kilo"}); !errors.Is(err, agentsession.ErrNotInStore) {
		t.Errorf("Session(ses_kilo) двойника error = %v; want %v", err, agentsession.ErrNotInStore)
	}

	// Nobody keeps the session: the refusal names both stores.
	_, err = f.client.Session(ctx, "ses_test_nobody", f.request(131))
	if err == nil || !strings.Contains(err.Error(), "не найдена в хранилищах: kilo-sqlite, test-files") {
		t.Errorf("Session(ses_test_nobody) error = %v; want причина, называющая оба хранилища", err)
	}
}
