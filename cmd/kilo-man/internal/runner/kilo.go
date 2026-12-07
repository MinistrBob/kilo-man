package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// RoleDeveloper keeps one session for a task and continues it on rework.
const RoleDeveloper = "developer"

// RoleReviewer checks every commit in a fresh session.
const RoleReviewer = "reviewer"

// ErrIncompatible means the installed Kilo CLI or its profile cannot run the role.
var ErrIncompatible = errors.New("установленный Kilo CLI или профиль не подходит для роли")

// Command is one call of a role for a task. Every value reaches the CLI separately.
type Command struct {
	Role      string
	Model     string
	Reasoning string // reasoning level the model supports; empty leaves the choice to the CLI
	Timeout   time.Duration
	Worktree  string // absolute path of the worktree of the task
	Branch    string // expected branch of the worktree
	Message   string
	Fresh     bool // start a fresh session even for the developer
}

// Outcome is what the executor observed at the end of one call.
type Outcome struct {
	Session  string // ID from the events, empty when the run emitted none
	Err      string // failure text, empty when the role exited with code 0
	TimedOut bool
	Stopped  bool // the process and its descendants are confirmed stopped
}

// Kilo runs the roles through the installed Kilo CLI.
type Kilo struct {
	path string
}

// NewKilo returns the adapter for the Kilo CLI at path.
func NewKilo(path string) *Kilo {
	return &Kilo{path: path}
}

// Check reports whether the installed CLI and its profile can run the role in dir: the CLI names
// its version and the profile lists the role as a primary agent. It runs before the first call.
func (k *Kilo) Check(ctx context.Context, dir, role string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	version, err := k.output(ctx, dir, "--version")
	if err != nil {
		return fmt.Errorf("%w: Kilo CLI не ответил на --version: %v", ErrIncompatible, err)
	}
	if version == "" {
		return fmt.Errorf("%w: Kilo CLI не назвал версию", ErrIncompatible)
	}
	agents, err := k.output(ctx, dir, "agent", "list")
	if err != nil {
		return fmt.Errorf("%w: Kilo %s не перечислил агентов профиля: %v", ErrIncompatible, version, err)
	}
	if !primaryAgent(agents, role) {
		return fmt.Errorf("%w: профиль Kilo %s не предоставляет роль %q как основного агента", ErrIncompatible, version, role)
	}
	return nil
}

// output runs one CLI query in dir and returns its trimmed output. The query runs in dir:
// `kilo agent list` has no --dir flag and reads the profile of its working directory.
func (k *Kilo) output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, k.path, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("kilo %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// primaryAgent reports whether the `kilo agent list` output names the role as a primary agent.
func primaryAgent(list, role string) bool {
	return strings.Contains("\n"+list+"\n", "\n"+role+" (primary)\n") ||
		strings.Contains("\n"+list+"\n", "\n"+role+" (all)\n")
}

// runArgs returns the argv of one `kilo run`: the role, the model, the reasoning level the model
// supports, the session to continue, the directory and the message, each as its own value.
func runArgs(cmd Command, session string) []string {
	args := []string{"run", "--format", "json", "--agent", cmd.Role, "--model", cmd.Model}
	if cmd.Reasoning != "" {
		args = append(args, "--variant", cmd.Reasoning)
	}
	if session != "" {
		args = append(args, "--session", session)
	}
	return append(args, "--dir", cmd.Worktree, cmd.Message)
}

// Run starts the CLI with args in dir, writes its full output to output and waits for the end of
// the process. The mark of the call travels to every process the call starts in its environment.
// The process leads its own process group: when ctx ends first or the process leaves descendants
// behind, the whole group is killed. The stop is confirmed only when the process has been waited
// for, the group kill has not failed and no process of the call remains in the system.
func (k *Kilo) Run(ctx context.Context, mark, dir string, args []string, output io.Writer) (Outcome, error) {
	if err := ctx.Err(); err != nil {
		return Outcome{}, fmt.Errorf("kilo run не начат: %w", err)
	}
	track := &events{}
	cmd := exec.Command(k.path, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), CallMark+"="+mark)
	// One writer for both streams keeps the full output in order and lets one goroutine copy it.
	sink := io.MultiWriter(output, track)
	cmd.Stdout, cmd.Stderr = sink, sink
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return Outcome{}, fmt.Errorf("запуск Kilo CLI: %w", err)
	}
	group := -cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	outcome := Outcome{Stopped: true}
	var waited error
	select {
	case waited = <-done:
	case <-ctx.Done():
		outcome.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		if err := killGroup(group); err != nil {
			outcome.Stopped = false
		}
		waited = <-done
	}
	// The call is over: nothing it started may keep running in the worktree.
	if err := killGroup(group); err != nil {
		outcome.Stopped = false
	}
	var exit *exec.ExitError
	if waited != nil && !errors.As(waited, &exit) {
		outcome.Stopped = false // the process could not be waited for, its state is unknown
	}
	track.flush()
	outcome.Session = track.session
	outcome.Err = failure(track.errs, waited, outcome)
	if outcome.Stopped {
		// A process that left the group survives its kill: the call stays unconfirmed while it lives.
		found, err := remaining(mark, dir)
		switch {
		case err != nil:
			outcome.Stopped = false
			outcome.Err = "остановка процесса и его потомков не подтверждена: " + err.Error()
		case len(found) > 0:
			outcome.Stopped = false
			outcome.Err = "остановка процесса и его потомков не подтверждена: остались процессы вызова " +
				list(found) + ". Задача ждёт решения человека"
			if outcome.TimedOut {
				outcome.Err = "превышен таймаут вызова, " + outcome.Err
			}
		}
	}
	return outcome, nil
}

// killGroup sends SIGKILL to the process group. A group that no longer exists is already stopped.
func killGroup(group int) error {
	if err := syscall.Kill(group, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// failure names why the call did not end with exit code 0. Only the exit code means no details.
func failure(errs []string, waited error, outcome Outcome) string {
	switch {
	case len(errs) > 0:
		return strings.Join(errs, "\n")
	case outcome.TimedOut && outcome.Stopped:
		return "превышен таймаут вызова: процесс и его потомки остановлены"
	case !outcome.Stopped:
		return "остановка процесса и его потомков не подтверждена"
	case waited == nil:
		return ""
	}
	var exit *exec.ExitError
	if errors.As(waited, &exit) && exit.ExitCode() > 0 {
		return fmt.Sprintf("kilo run завершился с кодом возврата %d без подробностей", exit.ExitCode())
	}
	return "kilo run завершён сигналом без подробностей"
}

// events reads the JSON lines of `kilo run --format json`: every event carries the session ID,
// an event of type error carries the failure.
type events struct {
	pending []byte
	session string
	errs    []string
}

func (e *events) Write(p []byte) (int, error) {
	e.pending = append(e.pending, p...)
	for {
		line, rest, found := bytes.Cut(e.pending, []byte("\n"))
		if !found {
			break
		}
		e.pending = rest
		e.take(line)
	}
	return len(p), nil
}

// flush reads the last line of the output, the one without a newline.
func (e *events) flush() {
	if line := e.pending; len(bytes.TrimSpace(line)) > 0 {
		e.take(line)
	}
	e.pending = nil
}

func (e *events) take(line []byte) {
	var event struct {
		Type      string          `json:"type"`
		SessionID string          `json:"sessionID"`
		Error     json.RawMessage `json:"error"`
	}
	if json.Unmarshal(line, &event) != nil {
		return // a line that is not an event, such as a warning of the CLI
	}
	if event.SessionID != "" {
		e.session = event.SessionID
	}
	if event.Type == "error" {
		e.errs = append(e.errs, errorText(event.Error))
	}
}

// errorText reads the failure of an error event: a text or an object with the text inside.
func errorText(raw json.RawMessage) string {
	var text string
	var object struct {
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
		Message string `json:"message"`
		Name    string `json:"name"`
	}
	switch {
	case json.Unmarshal(raw, &text) == nil:
		return text
	case json.Unmarshal(raw, &object) == nil:
		for _, candidate := range []string{object.Data.Message, object.Message, object.Name} {
			if candidate != "" {
				return candidate
			}
		}
	}
	return strings.TrimSpace(string(raw))
}
