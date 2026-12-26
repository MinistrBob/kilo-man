package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// callStarter records the active call of the role with its mark for the attempt before its
// process starts.
type callStarter func(ctx context.Context, attemptID int64, role, mark string) (store.Call, error)

// Calls runs the roles of the tasks through their reserved slots and records what it observes.
// Without containers the coordinator runs the Kilo CLI itself; with them every call goes through
// the executor in the container of the call (NewContainerCalls).
type Calls struct {
	store      *store.Store
	startCall  callStarter
	kilo       *Kilo // nil in the container mode: the coordinator starts no process of a role
	workspace  Workspace
	slots      int
	logs       string
	containers Containers // nil in the local mode
	executor   ExecutorSpec
	address    func(callID int64) string // address of the executor of the call
	pace       pace                      // bounds of the waits in the container mode
	now        func() time.Time          // the time the window of a start is counted by

	// followed are the attempts whose handed-over call a run of this coordinator follows, and
	// launched the calls it handed over to the executor (Handover); both live in this process alone.
	followed tracked
	launched tracked
}

// NewCalls returns the calls for the store, the Kilo CLI, the workspace of the target project,
// the common limit of simultaneously running agents and the directory of the full outputs.
func NewCalls(st *store.Store, kilo *Kilo, workspace Workspace, slotLimit int, logDir string) (*Calls, error) {
	if slotLimit < 1 {
		return nil, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, slotLimit)
	}
	if logDir != "" {
		if err := os.MkdirAll(logDir, 0755); err != nil {
			return nil, fmt.Errorf("каталог полного вывода %s: %w", logDir, err)
		}
	}
	return &Calls{store: st, startCall: st.StartCall, kilo: kilo, workspace: workspace, slots: slotLimit,
		logs: logDir, now: time.Now}, nil
}

// Assign prepares the one worktree and branch of the task and saves them. A task that already
// has them keeps them: the assigned pair must repeat the saved one. In the container mode the
// coordinator only saves the pair: the executor prepares the worktree in its container.
func (c *Calls) Assign(ctx context.Context, taskID int64, path, branch string) (store.Workspace, error) {
	saved, err := c.store.Workspace(ctx, taskID)
	if err == nil {
		if saved.Path != filepath.Clean(path) || saved.Branch != branch {
			return saved, fmt.Errorf("%w: у задачи %s на %q, назначено %s на %q",
				ErrWorkspaceMismatch, saved.Path, saved.Branch, path, branch)
		}
		return saved, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Workspace{}, err
	}
	if c.containers == nil {
		if err := c.workspace.Prepare(ctx, path, branch); err != nil {
			return store.Workspace{}, err
		}
	}
	return c.store.SetWorkspace(ctx, taskID, path, branch)
}

// Call runs one call of the role for the active attempt of the task through its slot. Before
// the process starts, the worktree and the branch of the task are verified, the installed CLI
// and the profile of the worktree are checked and the slot is held. The developer continues the
// saved session of the task; when that session is unavailable, a new call of the role starts in
// the same worktree with the same message. The reviewer and any other role always start a fresh
// session. The slot is released only when the stop of the call is confirmed: a process of the
// call that outlives it keeps the call unknown, the slot held and the task waiting for a human,
// in this process and after a restart alike. Call waits for the end of the call; Handover hands
// the call over to the executor instead and returns at once.
func (c *Calls) Call(ctx context.Context, taskID int64, cmd Command) (store.Call, error) {
	started, err := c.prepare(ctx, taskID, cmd)
	if err != nil {
		return store.Call{}, err
	}
	if c.containers != nil {
		return c.callsInContainer(ctx, started, cmd)
	}
	return c.callsLocally(ctx, started, cmd)
}

// prepared is what the coordinator established before a call of the role starts.
type prepared struct {
	taskID    int64  // the task of the call
	attemptID int64  // the active attempt of the task
	session   string // the saved session of the developer the call continues, empty for a fresh one
	took      bool   // the call took the slot of the attempt, which held none
}

// prepare checks the command and the task before a call of the role: the worktree and the branch
// are the task's own, no call of the attempt waits for a confirmed stop, and in the local mode
// the worktree and the profile of the role are verified. The slot of the attempt is held when it
// holds none, and the session the developer continues is named. A refusal comes before any slot
// is taken or any call is recorded.
func (c *Calls) prepare(ctx context.Context, taskID int64, cmd Command) (prepared, error) {
	if err := validate(cmd); err != nil {
		return prepared{}, err
	}
	attempt, err := c.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return prepared{}, err
	}
	saved, err := c.store.Workspace(ctx, taskID)
	if err != nil {
		return prepared{}, fmt.Errorf("задача %d: %w", taskID, err)
	}
	if saved.Path != filepath.Clean(cmd.Worktree) || saved.Branch != cmd.Branch {
		return prepared{}, fmt.Errorf("%w: вызов назначен в %s на %q, у задачи %s на %q",
			ErrWorkspaceMismatch, cmd.Worktree, cmd.Branch, saved.Path, saved.Branch)
	}
	if previous, err := c.store.UnconfirmedCall(ctx, attempt.ID); err == nil {
		// The stop of the previous call is not confirmed: neither the slot nor the worktree goes
		// to the next call. A search that finds no process of the call is not a confirmation.
		return prepared{}, fmt.Errorf("попытка %d: %w: %v", attempt.ID, store.ErrCallActive,
			c.unconfirmed(previous, saved.Path))
	} else if !errors.Is(err, store.ErrNotFound) {
		return prepared{}, err
	}
	if c.containers == nil {
		// The executor verifies the worktree and the profile in the container mode.
		if err := Verify(ctx, cmd.Worktree, cmd.Branch); err != nil {
			return prepared{}, err
		}
		if err := c.kilo.Check(ctx, cmd.Worktree, cmd.Role); err != nil {
			return prepared{}, err
		}
	}
	session := ""
	if cmd.Role == RoleDeveloper && !cmd.Fresh {
		saved, err := c.store.Session(ctx, taskID, cmd.Role)
		if err == nil {
			session = saved.ID
		} else if !errors.Is(err, store.ErrNotFound) {
			return prepared{}, err
		}
	}
	took, err := c.hold(ctx, attempt.ID)
	if err != nil {
		return prepared{}, err
	}
	return prepared{taskID: taskID, attemptID: attempt.ID, session: session, took: took}, nil
}

// callsLocally runs the call through the local Kilo CLI and ends it as the run observed it: the
// record of the call is finished with the state of its process, and a call that stopped gives the
// slot of the attempt back. A saved session the run could not continue makes the role run again
// without one, in the former worktree with the same message.
func (c *Calls) callsLocally(ctx context.Context, started prepared, cmd Command) (store.Call, error) {
	attemptID, session, took := started.attemptID, started.session, started.took
	for {
		call, outcome, err := c.start(ctx, attemptID, cmd, session)
		if call.ID == 0 {
			// No call was recorded and no process ran: the cause comes back as it is.
			return store.Call{}, c.giveBack(ctx, attemptID, took, err)
		}
		call.Session = outcome.Session
		// Without a single event the run has not reached the model: the saved session is unavailable.
		unavailable := session != "" && outcome.Session == "" && outcome.Stopped && !outcome.TimedOut && outcome.Err != ""
		switch {
		case err != nil:
			call.State, call.Err = store.CallStopped, err.Error()
		case unavailable:
			call.State, call.Err = store.CallStopped, "сессия "+session+" недоступна: "+outcome.Err
		default:
			call.State, call.Err = state(outcome.Stopped), outcome.Err
		}
		if err := c.store.FinishCall(ctx, call); err != nil {
			return call, err
		}
		if call.Session != "" {
			if err := c.store.SaveSession(ctx, started.taskID, cmd.Role, call.Session); err != nil {
				return call, err
			}
		}
		if !unavailable {
			if call.State == store.CallStopped {
				if err := c.store.ReleaseSlot(ctx, attemptID); err != nil {
					return call, err
				}
			}
			return c.store.Call(ctx, call.ID)
		}
		session = "" // the new call of the same role gets the former worktree and the same message
	}
}

// start records the call with a fresh mark, runs the CLI in the worktree and writes the full
// output to the log directory. The call stays unconfirmed until the caller finishes it.
func (c *Calls) start(ctx context.Context, attemptID int64, cmd Command, session string) (store.Call, Outcome, error) {
	mark, err := newMark()
	if err != nil {
		return store.Call{}, Outcome{}, err
	}
	call, err := c.startCall(ctx, attemptID, cmd.Role, mark)
	if err != nil {
		return store.Call{}, Outcome{}, err
	}
	log, err := os.Create(filepath.Join(c.logs, fmt.Sprintf("call-%d.log", call.ID)))
	if err != nil {
		return call, Outcome{}, fmt.Errorf("полный вывод вызова %d: %w", call.ID, err)
	}
	defer log.Close()
	call.Output = log.Name()
	ctx, cancel := context.WithTimeout(ctx, cmd.Timeout)
	defer cancel()
	// The number of the session goes into the record of the call as soon as the events of the run
	// name it, as a poll of the executor does in the container mode (learn): another process
	// reads the record for a snapshot of the working role. It is no report: the record is
	// finished below with the end of the call, and a number that could not be written costs the
	// snapshot alone — the end writes the session of the outcome over it.
	told := func(session string) {
		_ = c.store.SaveCallSession(context.WithoutCancel(ctx), call.ID, session)
	}
	outcome, err := c.kilo.Run(ctx, mark, cmd.Worktree, runArgs(cmd, session), log, told)
	return call, outcome, err
}

// unconfirmed names why the unconfirmed call keeps the slot of its attempt: the processes of the
// call a search still finds in the worktree, or the absence of a confirmation. The search is not
// a confirmation: a descendant that left the group, the worktree and its environment stays
// unseen, in this process and after a restart alike. The call stays as it is until a human
// decides.
func unconfirmed(call store.Call, worktree string) error {
	found, err := remaining(call.Mark, worktree)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("вызов %d не остановлен, остались процессы вызова %s", call.ID, list(found))
	}
	return fmt.Errorf("остановка вызова %d не подтверждена: сверка не нашла процессов вызова, "+
		"но пустой поиск не подтверждает остановку%s", call.ID, waiting)
}

// unconfirmed names why the unconfirmed call keeps the slot of its attempt. In the container
// mode the container alone confirms the stop: the search of the local mode is not made.
func (c *Calls) unconfirmed(call store.Call, worktree string) error {
	if c.containers != nil {
		return fmt.Errorf("остановка вызова %d не подтверждена: сверьте контейнер вызова повторной сверкой%s",
			call.ID, waiting)
	}
	return unconfirmed(call, worktree)
}

// newMark returns the mark of a call that no other call shares.
func newMark() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("метка вызова: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// hold reserves the slot of the attempt when it holds none. It reports whether this call took it.
func (c *Calls) hold(ctx context.Context, attemptID int64) (bool, error) {
	_, err := c.store.Slot(ctx, attemptID)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if _, err := c.store.TakeSlot(ctx, attemptID, c.slots); err != nil {
		return false, err
	}
	return true, nil
}

// giveBack frees the slot this call took when no call of it was recorded and returns the cause
// of the refusal. A slot that cannot be freed stays held.
func (c *Calls) giveBack(ctx context.Context, attemptID int64, took bool, cause error) error {
	if took {
		_ = c.store.ReleaseSlot(ctx, attemptID)
	}
	return cause
}

// state names the state of the call for the confirmation of the executor.
func state(stopped bool) string {
	if stopped {
		return store.CallStopped
	}
	return store.CallUnknown
}

// validate reports the fields a call cannot run without.
func validate(cmd Command) error {
	switch {
	case cmd.Role == "" || cmd.Model == "" || cmd.Message == "":
		return fmt.Errorf("%w: роль, модель и сообщение должны быть заполнены", ErrInvalid)
	case cmd.Timeout <= 0:
		return fmt.Errorf("%w: таймаут должен быть положительным, получен %s", ErrInvalid, cmd.Timeout)
	case !filepath.IsAbs(cmd.Worktree) || cmd.Branch == "":
		return fmt.Errorf("%w: путь worktree должен быть абсолютным, а ветка заполнена, получены %q и %q",
			ErrInvalid, cmd.Worktree, cmd.Branch)
	}
	return nil
}
