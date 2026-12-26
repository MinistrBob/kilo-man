package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// sessionStandIn is the executor of the export for the tests of the client: it answers every
// request as it was told and keeps what it was asked.
type sessionStandIn struct {
	status int           // the status of the answer
	body   string        // the body of the answer
	wait   time.Duration // how long the answer takes, when it does not come at once
	cut    bool          // the answer declares more bytes than it writes: it is cut off

	mu                 sync.Mutex
	asked, contentType string
	received           []byte
}

// ServeHTTP keeps the request and answers as it was told.
func (s *sessionStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.asked, s.contentType, s.received = r.Method+" "+r.URL.RequestURI(), r.Header.Get("Content-Type"), body
	s.mu.Unlock()
	if s.wait > 0 {
		time.Sleep(s.wait)
	}
	if s.cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(s.body)+100))
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(s.status)
	_, _ = io.WriteString(w, s.body)
}

// wasAsked returns the request the stand-in kept: the method with the path, the content type
// and the body.
func (s *sessionStandIn) wasAsked() (path, contentType string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked, s.contentType, s.received
}

// exportOfTheStandIn is the document the stand-in answers: the call 131 with a task of the user
// and a reasoning of the model.
func exportOfTheStandIn() agentsession.Document {
	at := func(stamp string) *time.Time {
		time := atOf(stamp)
		return &time
	}
	return agentsession.Document{
		Header: agentsession.Header{
			Format:     agentsession.Format,
			Kind:       agentsession.KindHeader,
			Call:       131,
			Task:       66,
			Attempt:    70,
			Role:       RoleDeveloper,
			Session:    "ses_7f3a",
			Agent:      kiloAgent.Name,
			Store:      kiloAgent.Store,
			ExportedAt: atOf("2026-12-24T19:40:05.123Z"),
			Window:     agentsession.Window{From: atOf("2026-12-24T18:02:11Z"), To: atOf("2026-12-24T18:31:47Z")},
			Outcome: agentsession.Outcome{State: agentsession.Stopped, StartedAt: atOf("2026-12-24T18:02:11Z"),
				FinishedAt: at("2026-12-24T18:31:47Z")},
			Log:       stringPtr("/var/log/kilo-man/call-131.log"),
			Reasoning: agentsession.ReasoningStored,
			Counts:    agentsession.Counts{Message: 1, Reasoning: 1},
			Warnings:  []string{},
		},
		Entries: []agentsession.Entry{
			{Kind: agentsession.KindMessage, N: 1, At: at("2026-12-24T18:02:13.412Z"), Role: agentsession.RoleUser,
				Text: "<текст задания>"},
			{Kind: agentsession.KindReasoning, N: 2, At: at("2026-12-24T18:02:15.001Z"), Text: "<рассуждение модели>"},
		},
	}
}

// sessionFixture serves the stand-in and returns the client of the executor it stands for.
func sessionFixture(t *testing.T, stand *sessionStandIn, timeout time.Duration) *ExecutorClient {
	t.Helper()
	server := httptest.NewServer(stand)
	t.Cleanup(server.Close)
	return NewExecutorClient(server.URL, timeout)
}

// sessionRequest is the request of the tests of the client: the call 131 of the example.
func sessionRequest() SessionRequest {
	return SessionRequest{Call: 131, Task: 66, Attempt: 70, Role: RoleDeveloper,
		From: atOf("2026-12-24T18:02:11Z"), To: atOf("2026-12-24T18:31:47Z"), State: agentsession.Stopped}
}

// TestTheClientAsksTheExportForTheSession covers the success: the request goes to the path of
// the session with the body of the command, and the document the executor answered comes back as
// the document — the header and the entries.
func TestTheClientAsksTheExportForTheSession(t *testing.T) {
	document := exportOfTheStandIn()
	body, err := document.JSON()
	if err != nil {
		t.Fatal(err)
	}
	stand := &sessionStandIn{status: http.StatusOK, body: body}
	client := sessionFixture(t, stand, time.Second)
	got, err := client.Session(context.Background(), "ses_7f3a", sessionRequest())
	if err != nil {
		t.Fatalf("Session() error = %v; want документ", err)
	}
	path, contentType, received := stand.wasAsked()
	if sent := sessionBody(t, sessionRequest()); path != "POST /v1/sessions/ses_7f3a" ||
		contentType != "application/json" || string(received) != sent {
		t.Errorf("запрос = %q, %q, %q; want POST пути сессии с телом %q", path, contentType, received, sent)
	}
	if again, err := got.JSON(); err != nil || again != body {
		t.Errorf("JSON() полученного документа = %q, %v; want по байтам ответ %q", again, err, body)
	}
	if got.Header.Session != "ses_7f3a" || got.Header.Call != 131 || len(got.Entries) != 2 ||
		got.Entries[1].Text != "<рассуждение модели>" {
		t.Errorf("Session() = %+v; want заголовок вызова 131 и две записи", got)
	}
}

// TestTheClientTellsTheRefusalOfTheExport covers the answers 400, 404 and 500: each is an error
// with the reason of the message of the executor, and the 400 is ErrInvalid. No document comes
// back with them.
func TestTheClientTellsTheRefusalOfTheExport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		message string
		kind    error // the error the refusal is, nil when it is none of the known ones
	}{
		{name: "invalid request", status: http.StatusBadRequest,
			message: `неизвестное состояние вызова "done"`, kind: ErrInvalid},
		{name: "no session in any store", status: http.StatusNotFound,
			message: "сессия ses_1 вызова 131 не найдена в хранилищах: kilo-sqlite"},
		{name: "the reading failed", status: http.StatusInternalServerError,
			message: "хранилище kilo-sqlite недоступно: /no/kilo.db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stand := &sessionStandIn{status: tc.status, body: `{"message":"` + tc.message + `"}` + "\n"}
			client := sessionFixture(t, stand, time.Second)
			document, err := client.Session(context.Background(), "ses_1", sessionRequest())
			if err == nil || !strings.Contains(err.Error(), tc.message) ||
				!strings.Contains(err.Error(), "/v1/sessions/ses_1") || len(document.Entries) != 0 {
				t.Errorf("Session() = %+v, %v; want ошибка с причиной %q и путём запроса", document, err, tc.message)
			}
			if tc.kind != nil && !errors.Is(err, tc.kind) {
				t.Errorf("Session() error = %v; want %v", err, tc.kind)
			}
		})
	}
}

// TestTheClientRefusesAnAnswerThatIsNoDocument covers an answer that is cut off or is no
// document — empty, not the lines of the format, of another format —, and an executor that
// cannot be reached: each is an error, and no document comes back.
func TestTheClientRefusesAnAnswerThatIsNoDocument(t *testing.T) {
	document := exportOfTheStandIn()
	lines, err := document.JSON()
	if err != nil {
		t.Fatal(err)
	}
	header := lines[:strings.Index(lines, "\n")+1]
	for _, tc := range []struct {
		name  string
		stand *sessionStandIn
		want  string
	}{
		{
			name:  "cut off",
			stand: &sessionStandIn{status: http.StatusOK, body: header, cut: true},
			want:  "ответ не читается",
		},
		{
			name:  "empty",
			stand: &sessionStandIn{status: http.StatusOK},
			want:  "ответ не читается",
		},
		{
			name:  "not the lines",
			stand: &sessionStandIn{status: http.StatusOK, body: "<html>ошибка</html>\n"},
			want:  "ответ не читается",
		},
		{
			name:  "of another format",
			stand: &sessionStandIn{status: http.StatusOK, body: strings.Replace(header, "session/1", "session/2", 1)},
			want:  "не заголовок kilo-man.session/1",
		},
		{
			name:  "not a success",
			stand: &sessionStandIn{status: http.StatusForbidden, body: `{"message":"нет"}`},
			want:  "ответ 403: нет",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := sessionFixture(t, tc.stand, time.Second)
			got, err := client.Session(context.Background(), "ses_1", sessionRequest())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Session() = %+v, %v; want ошибка с %q", got, err, tc.want)
			}
		})
	}

	// The executor is not there at all.
	stand := &sessionStandIn{status: http.StatusOK, body: lines}
	client := sessionFixture(t, stand, time.Second)
	client.base = "http://127.0.0.1:1" // nothing listens on this port
	if _, err := client.Session(context.Background(), "ses_1", sessionRequest()); err == nil ||
		!strings.Contains(err.Error(), "исполнитель http://127.0.0.1:1") {
		t.Errorf("Session() без исполнителя error = %v; want ошибка транспорта", err)
	}
}

// TestTheRequestOfASessionHasADeadlineOfItsOwn covers the deadline of five minutes apart from
// the timeout of the client: a session that takes longer than the timeout of the client still
// comes back, and one that takes longer than SessionTimeout is an error.
func TestTheRequestOfASessionHasADeadlineOfItsOwn(t *testing.T) {
	if SessionTimeout != 5*time.Minute {
		t.Fatalf("SessionTimeout = %s; want 5 минут", SessionTimeout)
	}
	document := exportOfTheStandIn()
	body, err := document.JSON()
	if err != nil {
		t.Fatal(err)
	}
	stand := &sessionStandIn{status: http.StatusOK, body: body, wait: 400 * time.Millisecond}
	client := sessionFixture(t, stand, 100*time.Millisecond)
	if _, err := client.State(context.Background(), 1); err == nil ||
		!strings.Contains(err.Error(), "Client.Timeout") {
		t.Errorf("State() error = %v; want отказ по сроку клиента: подставка отвечает дольше", err)
	}
	got, err := client.Session(context.Background(), "ses_7f3a", sessionRequest())
	if err != nil || got.Header.Session != "ses_7f3a" {
		t.Errorf("Session() = %+v, %v; want документ: у запроса сессии свой срок", got, err)
	}

	// The session needs longer than the deadline of its own.
	former := SessionTimeout
	SessionTimeout = 100 * time.Millisecond
	t.Cleanup(func() { SessionTimeout = former })
	if _, err := client.Session(context.Background(), "ses_7f3a", sessionRequest()); err == nil ||
		!strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("Session() дольше срока error = %v; want отказ по сроку запроса сессии", err)
	}
}
