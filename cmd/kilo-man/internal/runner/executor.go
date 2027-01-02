package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// CallRequest is the body of POST /v1/calls: one call of a role for the executor.
type CallRequest struct {
	ID      int64   `json:"id"`   // number of the call in the SQLite of the coordinator
	Mark    string  `json:"mark"` // mark of the call for the environment of its processes
	Repo    string  `json:"repo"` // local clone of the target project
	Base    string  `json:"base"` // ref the working branch of the task starts from
	Command Command `json:"command"`
}

// SessionRequest is the body of POST /v1/sessions/{session}: what the header of the export takes
// from the record of the call — its numbers, the role, the window and the outcome —, with
// summary and save. Call, From, To and State are needed; a field that is missing goes into the
// header empty. The window goes as it is: its end is the time of the command that made the
// request, and the executor does not count it again.
type SessionRequest struct {
	Call       int64      `json:"call"` // number of the call in the SQLite of the coordinator
	Task       int64      `json:"task"`
	Attempt    int64      `json:"attempt"`
	Role       string     `json:"role"`
	From       time.Time  `json:"from"`
	To         time.Time  `json:"to"`
	State      string     `json:"state"`
	Error      string     `json:"error"`
	FinishedAt *time.Time `json:"finished_at"`
	Log        *string    `json:"log"`
	Summary    bool       `json:"summary"`
	Save       bool       `json:"save"`
}

// header returns the part of the header of the export the request gives. The window closes where
// the request says, whatever the state; the outcome starts with the window.
func (q SessionRequest) header(session string) agentsession.Header {
	return agentsession.Header{
		Call:    q.Call,
		Task:    q.Task,
		Attempt: q.Attempt,
		Role:    q.Role,
		Session: session,
		Window:  agentsession.Window{From: q.From, To: q.To},
		Outcome: agentsession.Outcome{State: q.State, Error: q.Error, StartedAt: q.From, FinishedAt: q.FinishedAt},
		Log:     q.Log,
	}
}

// CallState is what the executor knows about one call: the answer to every request. The state is
// active while the call runs, stopped when its processes are confirmed stopped and unknown when
// the executor could not confirm the stop. SessionUnavailable tells the saved session was not
// continued: the call ended before a single event, so the coordinator starts a new call. The
// session and the path of the output are known while the call runs already; the state, the
// error and the end of the call are told with the end of the role.
type CallState struct {
	ID                 int64  `json:"id"`
	State              string `json:"state"`
	Session            string `json:"session"`
	Error              string `json:"error"`
	Output             string `json:"output"` // path of the full output of the call
	SessionUnavailable bool   `json:"sessionUnavailable"`
}

// Executor serves the internal HTTP interface of the executor: it starts the calls of the roles
// through the Kilo CLI, reports their state and stops them by their number. The executor has no
// database: the state lives in memory and is gone with the process, so a call it does not know
// is unknown, never stopped. One call runs at a time. The executor of the export
// (NewSessionsOnly) serves the reading of the sessions alone and runs no role.
type Executor struct {
	kilo *Kilo
	logs string

	sessionsOnly bool                   // the executor of the export: the sessions alone
	stores       *agentsession.Registry // where the sessions are read; the assembly alone gives it
	now          func() time.Time       // the time of the export of a session
	idle         time.Duration          // how long no request ends before the executor ends itself
	done         chan struct{}          // closes once idle passed; nil while the executor never ends
	lock         lockPace               // bounds of the waits of a preparation for the clone and the locks of Git

	mu     sync.Mutex
	calls  map[int64]*execCall
	active *execCall
	last   time.Time // the end of the last request served; the start while there was none
}

// NewExecutor returns the executor over the Kilo CLI that writes the full outputs to logDir.
func NewExecutor(kilo *Kilo, logDir string) (*Executor, error) {
	if kilo == nil {
		return nil, fmt.Errorf("%w: не задан Kilo CLI", ErrInvalid)
	}
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return nil, fmt.Errorf("каталог полного вывода %s: %w", logDir, err)
	}
	return &Executor{kilo: kilo, logs: logDir, calls: map[int64]*execCall{}}, nil
}

// NewSessionsOnly returns the executor of the export — the executor in the mode --sessions-only
// — over the stores the assembly gives for the database of Kilo at kiloDB, its default path when
// empty. It serves the reading of the sessions alone (POST /v1/sessions/{session}): the paths of
// the calls answer 404, no role is started or stopped and no CLI is run. With save the full
// document of an export goes to logDir. Once no request ended for idle — from the start when
// there was none —, the executor ends itself: Idle closes then. With no idle it never ends.
func NewSessionsOnly(kiloDB, logDir string, idle time.Duration) (*Executor, error) {
	stores, err := SessionStores(kiloDB)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return nil, fmt.Errorf("каталог полного вывода %s: %w", logDir, err)
	}
	executor := &Executor{logs: logDir, sessionsOnly: true, stores: stores, idle: idle, now: time.Now,
		last: time.Now()}
	if idle > 0 {
		executor.done = make(chan struct{})
		go executor.watch()
	}
	return executor, nil
}

// Idle returns a channel that closes once the executor of the export served no request for its
// idle period. The executor of the calls never ends by itself: the channel is nil and never
// closes.
func (e *Executor) Idle() <-chan struct{} {
	return e.done
}

// watch closes done once no request ended for the idle period: a request moves the term.
func (e *Executor) watch() {
	for {
		e.mu.Lock()
		last := e.last
		e.mu.Unlock()
		if quiet := time.Since(last); quiet < e.idle {
			time.Sleep(e.idle - quiet)
			continue // the end of a request may have moved the term meanwhile
		}
		close(e.done)
		return
	}
}

// served notes the end of a request: the idle period is counted from it.
func (e *Executor) served() {
	e.mu.Lock()
	e.last = time.Now()
	e.mu.Unlock()
}

// execCall is one call of the executor.
type execCall struct {
	request CallRequest
	state   CallState
	cancel  context.CancelFunc
	done    chan struct{} // closed once the call has ended and its state is final
	stopped bool          // the coordinator asked for the stop
}

// ServeHTTP routes the paths of the interface: POST /v1/calls starts a call,
// GET /v1/calls/{id} reports its state, POST /v1/calls/{id}/stop stops it and
// POST /v1/sessions/{session} reads a session. Each path stands in its mode alone: in the mode
// of the sessions the paths of the calls answer 404 — by that answer the readiness of the
// executor of the export is told —, in the mode of the calls the path of the sessions is unknown.
func (e *Executor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if e.sessionsOnly {
		defer e.served() // the idle period is counted from the end of a request
		if underCalls(r.URL.Path) {
			fail(w, http.StatusNotFound, noRoles)
			return
		}
		e.session(w, r)
		return
	}
	id, action, ok := route(r.URL.Path)
	switch {
	case !ok:
		fail(w, http.StatusNotFound, "неизвестный путь "+r.URL.Path)
	case id == "" && r.Method == http.MethodPost:
		e.start(w, r)
	case action == "" && r.Method == http.MethodGet:
		e.report(w, id)
	case action == "stop" && r.Method == http.MethodPost:
		e.stop(w, r, id)
	default:
		fail(w, http.StatusMethodNotAllowed, "метод "+r.Method+" не служит путём "+r.URL.Path)
	}
}

// noRoles is the refusal of the executor of the export to every path of the calls, whatever the
// method.
const noRoles = "исполнитель выгрузки не запускает роли"

// underCalls reports whether the path is /v1/calls or lies under it.
func underCalls(path string) bool {
	return path == "/v1/calls" || strings.HasPrefix(path, "/v1/calls/")
}

// session serves the reading of one session: POST /v1/sessions/{session}. The path without a
// session — and anything else under /v1/sessions that is not one session — is unknown: the
// interface has no list of sessions. Another method on the path of a session is refused.
func (e *Executor) session(w http.ResponseWriter, r *http.Request) {
	id, ok := sessionPath(r.URL.Path)
	switch {
	case !ok:
		fail(w, http.StatusNotFound, "неизвестный путь "+r.URL.Path)
	case r.Method != http.MethodPost:
		fail(w, http.StatusMethodNotAllowed, "метод "+r.Method+" не служит путём "+r.URL.Path)
	default:
		e.export(w, r, id)
	}
}

// sessionPath returns the session of the path /v1/sessions/{session}; ok is false for the path
// without a session and for anything else.
func sessionPath(path string) (id string, ok bool) {
	rest, found := strings.CutPrefix(path, "/v1/sessions/")
	if !found || rest == "" || strings.Contains(rest, "/") {
		return "", false
	}
	return rest, true
}

// export reads the session from the stores and answers with the document of the export as JSON
// lines: the header and the entries — the header alone with summary. With save the full document
// is written to its file in the directory of the logs before the answer, and the header names the
// file. A session no store keeps is 404; any other failure of the reading or of the file is 500,
// with the cause in the message.
func (e *Executor) export(w http.ResponseWriter, r *http.Request, session string) {
	var request SessionRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		fail(w, http.StatusBadRequest, "тело запроса не читается: "+err.Error())
		return
	}
	if err := validateSession(session, request); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	document, err := e.document(r.Context(), session, request)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, agentsession.ErrNotFoundInStores) {
			status = http.StatusNotFound
		}
		fail(w, status, err.Error())
		return
	}
	file := ""
	if request.Save {
		file = exportFile(e.logs, request.Call)
		document.Header.File = &file
	}
	body, err := document.JSON()
	if err == nil && request.Save {
		err = saveDocument(file, body)
	}
	if err == nil && request.Summary {
		body, err = document.Summary()
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

// document reads the session of the request from the stores and returns the export of the call.
// The header is assembled as a whole: what the record of the call gives comes from the request —
// the window as it is —, the rest is added by the export with the time of the executor.
func (e *Executor) document(ctx context.Context, session string, request SessionRequest) (
	agentsession.Document, error) {
	return agentsession.Export(ctx, e.stores, request.header(session), e.now())
}

// exportFile returns the path of the file of the export of the call: beside the log of the call.
func exportFile(logs string, call int64) string {
	return filepath.Join(logs, fmt.Sprintf("call-%d.session.jsonl", call))
}

// saveDocument writes the document to the file of the export: to its temporary file in the same
// directory — created with 0600 at once —, then renamed to the name of the file, so a reader
// never sees half of it. A repeated request replaces the file. A file that cannot be written
// takes its temporary file away and is the error.
func saveDocument(file, document string) error {
	temp := filepath.Join(filepath.Dir(file), "."+filepath.Base(file)+".tmp")
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err == nil {
		_, err = io.WriteString(f, document)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err == nil {
		err = os.Rename(temp, file)
	}
	if err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("файл выгрузки %s не записан: %w", file, err)
	}
	return nil
}

// sessionStates are the states of the record of a call that a request of a session may name.
var sessionStates = map[string]bool{store.CallActive: true, store.CallStopped: true, store.CallUnknown: true}

// validateSession reports what a request of a session cannot be read with: the session, the
// fields the header cannot be built without, the state of the record and the window.
func validateSession(session string, request SessionRequest) error {
	switch {
	case !sessionID(session):
		return fmt.Errorf("номер сессии %q не состоит из букв, цифр, _ и -", session)
	case request.Call < 1:
		return fmt.Errorf("номер вызова должен быть положительным, получен %d", request.Call)
	case request.From.IsZero() || request.To.IsZero():
		return errors.New("окно вызова должно быть задано полями from и to")
	case request.State == "":
		return errors.New("состояние вызова должно быть задано полем state")
	case !sessionStates[request.State]:
		return fmt.Errorf("неизвестное состояние вызова %q", request.State)
	case request.From.After(request.To):
		return fmt.Errorf("начало окна позже конца: from %s позже to %s", request.From.UTC().Format(time.RFC3339),
			request.To.UTC().Format(time.RFC3339))
	}
	return nil
}

// sessionID reports whether the session consists of letters, digits, _ and - alone.
func sessionID(session string) bool {
	if session == "" {
		return false
	}
	for _, r := range session {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// route splits the path of the interface into the number of the call and the action on it.
func route(path string) (id, action string, ok bool) {
	rest, found := strings.CutPrefix(path, "/v1/calls")
	if !found {
		return "", "", false
	}
	if rest == "" {
		return "", "", true
	}
	id, action, found = strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	if id == "" || strings.Contains(action, "/") || (action != "" && action != "stop") {
		return "", "", false
	}
	return id, action, true
}

// start records the call and runs it on its own; the answer comes back at once. A call the
// executor already knows and a second call beside the running one are refused.
func (e *Executor) start(w http.ResponseWriter, r *http.Request) {
	var request CallRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		fail(w, http.StatusBadRequest, "тело запроса не читается: "+err.Error())
		return
	}
	if err := validateRequest(request); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	e.mu.Lock()
	if _, known := e.calls[request.ID]; known {
		e.mu.Unlock()
		fail(w, http.StatusConflict, fmt.Sprintf("вызов %d уже известен исполнителю", request.ID))
		return
	}
	if e.active != nil {
		busy := e.active.request.ID
		e.mu.Unlock()
		fail(w, http.StatusConflict, fmt.Sprintf("исполнитель выполняет вызов %d", busy))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	call := &execCall{request: request, cancel: cancel, done: make(chan struct{}),
		state: CallState{ID: request.ID, State: store.CallActive}}
	e.calls[request.ID] = call
	e.active = call
	e.mu.Unlock()
	go e.run(call, ctx)
	answer(w, http.StatusAccepted, CallState{ID: request.ID, State: store.CallActive})
}

// run prepares the worktree of the task, checks the profile and runs the CLI, then records the
// final state of the call. A failure before the process starts ends the call without a process.
// The preparation and the run share the timeout of the command.
func (e *Executor) run(call *execCall, ctx context.Context) {
	defer close(call.done)
	request := call.request
	ctx, cancel := context.WithTimeout(ctx, request.Command.Timeout)
	defer cancel()

	var outcome Outcome
	prepare := Workspace{Repo: request.Repo, Base: request.Base, Lock: e.lock}.Prepare(ctx,
		request.Command.Worktree, request.Command.Branch)
	if prepare == nil {
		prepare = e.kilo.Check(ctx, request.Command.Worktree, request.Command.Role)
	}
	final := CallState{ID: request.ID}
	var runErr error
	if prepare == nil {
		final.Output = filepath.Join(e.logs, fmt.Sprintf("call-%d.log", request.ID))
		e.mu.Lock() // the output is known while the call runs
		call.state.Output = final.Output
		e.mu.Unlock()
		outcome, runErr = e.runCLI(ctx, call, final.Output)
	}
	session := request.Command.Session
	switch {
	case prepare != nil:
		final.State, final.Error = store.CallStopped, prepare.Error()
	case runErr != nil:
		final.State, final.Error = store.CallStopped, runErr.Error()
	default:
		// The number is the one the events named last: the same the state of the call answered
		// with while the role ran.
		final.Session = outcome.Session
		unavailable := session != "" && outcome.Session == "" && outcome.Stopped && !outcome.TimedOut && outcome.Err != ""
		switch {
		case unavailable:
			// Without a single event the saved session was not continued: the call ended before
			// the model, and the coordinator starts a new call of the role without the session.
			final.State, final.Error, final.SessionUnavailable = store.CallStopped, "сессия "+session+" недоступна: "+outcome.Err, true
		default:
			final.State, final.Error = state(outcome.Stopped), outcome.Err
		}
	}
	e.mu.Lock()
	if call.stopped && final.State == store.CallStopped && final.Error != "" {
		final.Error = "вызов остановлен координатором: " + final.Error
	}
	call.state = final
	if e.active == call {
		e.active = nil
	}
	e.mu.Unlock()
}

// runCLI runs the CLI of the call and writes its full output to output. The session ID goes into
// the state of the call as soon as the events of the run name it: report answers with it while
// the role runs. The number alone goes out early: the state, the error and the end of the call
// are told with the end of the role.
func (e *Executor) runCLI(ctx context.Context, call *execCall, output string) (Outcome, error) {
	cmd := call.request.Command
	log, err := os.Create(output)
	if err != nil {
		return Outcome{}, fmt.Errorf("полный вывод вызова %d: %w", call.request.ID, err)
	}
	defer log.Close()
	told := func(session string) {
		e.mu.Lock()
		call.state.Session = session
		e.mu.Unlock()
	}
	return e.kilo.Run(ctx, call.request.Mark, cmd.Worktree, runArgs(cmd, cmd.Session), log, told)
}

// report answers with what the executor knows about the call; a call it does not know is 404.
func (e *Executor) report(w http.ResponseWriter, id string) {
	call, ok := e.lookup(id)
	if !ok {
		fail(w, http.StatusNotFound, "вызов "+id+" неизвестен исполнителю")
		return
	}
	e.mu.Lock()
	current := call.state
	e.mu.Unlock()
	answer(w, http.StatusOK, current)
}

// stop cancels the call, waits for its local end and answers with the final local state. A call
// that has already ended answers with its state at once; an unknown call is 404.
func (e *Executor) stop(w http.ResponseWriter, r *http.Request, id string) {
	call, ok := e.lookup(id)
	if !ok {
		fail(w, http.StatusNotFound, "вызов "+id+" неизвестен исполнителю")
		return
	}
	e.mu.Lock()
	call.stopped = true
	cancel := call.cancel
	e.mu.Unlock()
	cancel()
	select {
	case <-call.done:
	case <-r.Context().Done():
		return // the coordinator stopped waiting
	}
	e.mu.Lock()
	final := call.state
	e.mu.Unlock()
	answer(w, http.StatusOK, final)
}

// lookup returns the call by the number in the path.
func (e *Executor) lookup(id string) (*execCall, bool) {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	call, known := e.calls[number]
	return call, known
}

// validateRequest reports the fields a call cannot start without.
func validateRequest(request CallRequest) error {
	switch {
	case request.ID < 1:
		return fmt.Errorf("%w: номер вызова должен быть положительным, получен %d", ErrInvalid, request.ID)
	case request.Mark == "":
		return fmt.Errorf("%w: метка вызова должна быть заполнена", ErrInvalid)
	case request.Repo == "" || request.Base == "":
		return fmt.Errorf("%w: репозиторий и база вызова должны быть заполнены, получены %q и %q",
			ErrInvalid, request.Repo, request.Base)
	}
	return validate(request.Command)
}

// refusal is the body of a refused request.
type refusal struct {
	Message string `json:"message"`
}

// answer writes the status and the JSON body.
func answer(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// fail refuses the request with its reason.
func fail(w http.ResponseWriter, status int, message string) {
	answer(w, status, refusal{Message: message})
}
