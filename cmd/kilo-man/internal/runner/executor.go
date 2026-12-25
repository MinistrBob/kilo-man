package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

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
// is unknown, never stopped. One call runs at a time.
type Executor struct {
	kilo *Kilo
	logs string

	mu     sync.Mutex
	calls  map[int64]*execCall
	active *execCall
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

// execCall is one call of the executor.
type execCall struct {
	request CallRequest
	state   CallState
	cancel  context.CancelFunc
	done    chan struct{} // closed once the call has ended and its state is final
	stopped bool          // the coordinator asked for the stop
}

// ServeHTTP routes the three paths of the interface: POST /v1/calls starts a call,
// GET /v1/calls/{id} reports its state and POST /v1/calls/{id}/stop stops it.
func (e *Executor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	prepare := Workspace{Repo: request.Repo, Base: request.Base}.Prepare(ctx, request.Command.Worktree, request.Command.Branch)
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
