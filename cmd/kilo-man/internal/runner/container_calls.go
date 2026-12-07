package runner

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ErrNoContainer means the call ran without a container: only a human confirms its stop.
var ErrNoContainer = errors.New("у вызова нет контейнера")

// ErrRoleRunning means the executor reports the call as active: its role still works.
var ErrRoleRunning = errors.New("роль вызова ещё работает у исполнителя")

// ErrExecutorNotReady means the executor does not know the active call yet and the time of its
// start has not run out: the container of the call stays until it does.
var ErrExecutorNotReady = errors.New("исполнитель ещё не принял вызов")

// starting tells whether the call is still inside the window of its start, counted from the
// moment the call was recorded: the executor gets the time to come up and to take the call, the
// readiness wait and the grace of the pace, before its ignorance of the call counts against
// the container.
func (c *Calls) starting(call store.Call) bool {
	return c.now().Before(call.StartedAt.Add(c.pace.ready + c.pace.grace))
}

// pace bounds the waits of a call in its container.
type pace struct {
	ready   time.Duration // the started executor answers within it
	grace   time.Duration // beyond the timeout of the command the executor reports the end
	stop    time.Duration // the killed container stops within it
	poll    time.Duration // between two questions to the executor or to Docker
	request time.Duration // one request to the executor or to Docker
}

// containerPace is the pace of the deployed coordinator.
var containerPace = pace{ready: 30 * time.Second, grace: time.Minute, stop: 10 * time.Second,
	poll: time.Second, request: 30 * time.Second}

// NewContainerCalls returns the calls that run every call through the executor in the container
// of the call. containers creates, inspects, stops and removes the containers; executor names
// the image of the executor with the user, the network, the mounts and the environment of the
// role; workspace names the clone of the target project and the base as the executor sees them.
// The coordinator itself starts no process of a role.
func NewContainerCalls(st *store.Store, containers Containers, executor ExecutorSpec, workspace Workspace,
	slotLimit int) (*Calls, error) {
	if containers == nil || executor.Image == "" || executor.Network == "" {
		return nil, fmt.Errorf("%w: контейнерный режим требует границу контейнера, образ и сеть исполнителя", ErrInvalid)
	}
	calls, err := NewCalls(st, nil, workspace, slotLimit, "")
	if err != nil {
		return nil, err
	}
	calls.containers = containers
	calls.executor = executor
	calls.address = ExecutorAddress
	calls.pace = containerPace
	return calls, nil
}

// callsInContainer runs the call in the container of the call and, when the executor reports the
// saved session unavailable, repeats the call of the same role without a session in the former
// worktree with the same message, as the local mode does. Every call gets its own container: the
// stop of the one before is confirmed by its inspection before the next one starts. The slot of
// the attempt is released once every call is confirmed stopped.
func (c *Calls) callsInContainer(ctx context.Context, taskID, attemptID int64, cmd Command, session string,
	took bool) (store.Call, error) {
	var call store.Call
	for {
		var unavailable bool
		var err error
		if call, unavailable, err = c.callInContainer(ctx, taskID, attemptID, cmd, session, took); err != nil ||
			call.State != store.CallStopped {
			return call, err
		}
		if !unavailable {
			break
		}
		session = "" // the new call of the same role gets the former worktree and the same message
	}
	// The slot stayed with the attempt through every call of the role.
	if err := c.store.ReleaseSlot(ctx, attemptID); err != nil {
		return call, err
	}
	return call, nil
}

// callInContainer runs one call through the executor in the container of the call and records
// it. The call is recorded first. Then the container is created and started, the executor gets
// the call and reports its end within the timeout of the command and a margin, the call is
// stopped in the executor whatever came of it, and the container is killed and inspected. The
// stop is confirmed only by the inspection (haltContainer). While the container runs or Docker
// cannot tell, the call stays unknown and keeps the slot and the worktree. unavailable reports
// that the executor could not continue the saved session; the slot stays for a repeated call.
func (c *Calls) callInContainer(ctx context.Context, taskID, attemptID int64, cmd Command, session string,
	took bool) (call store.Call, unavailable bool, err error) {
	mark, err := newMark()
	if err != nil {
		return store.Call{}, false, c.giveBack(ctx, attemptID, took, err)
	}
	call, err = c.startCall(ctx, attemptID, cmd.Role, mark)
	if err != nil {
		return store.Call{}, false, c.giveBack(ctx, attemptID, took, err)
	}
	reported, notes := c.runInContainer(ctx, call.ID, mark, attemptID, cmd, session)
	confirmed, verdict := c.haltContainer(ctx, call.ID)
	call.Session, call.Output = reported.Session, reported.Output
	switch {
	case !confirmed:
		call.State = store.CallUnknown
		call.Err = unknownReason(verdict, notes, reported.Error)
	case reported.State == store.CallStopped && notes == "":
		call.State = store.CallStopped
		call.Err = reported.Error
	default:
		call.State = store.CallStopped
		call.Err = text(withoutWaiting(reported.Error), notes, "остановка подтверждена: "+verdict)
	}
	if confirmed {
		_ = c.containers.Remove(ctx, ContainerName(call.ID))
	}
	if err := c.store.FinishCall(ctx, call); err != nil {
		return call, false, err
	}
	if call.Session != "" {
		if err := c.store.SaveSession(ctx, taskID, call.Role, call.Session); err != nil {
			return call, false, err
		}
	}
	recorded, err := c.store.Call(ctx, call.ID)
	if err != nil {
		return call, false, err
	}
	return recorded, confirmed && reported.SessionUnavailable, nil
}

// runInContainer creates and starts the container of the call and runs the call in its executor.
// It returns what the executor last reported, empty when it never answered, and the notes about
// the steps that failed.
func (c *Calls) runInContainer(ctx context.Context, callID int64, mark string, attemptID int64, cmd Command,
	session string) (CallState, string) {
	spec := ContainerSpec{Executor: c.executor, Call: callID, Mark: mark, Attempt: attemptID}
	if _, err := c.containers.Create(ctx, spec); err != nil {
		return CallState{ID: callID}, "контейнер вызова не создан: " + err.Error()
	}
	if err := c.containers.Start(ctx, ContainerName(callID)); err != nil {
		return CallState{ID: callID}, "контейнер вызова не запущен: " + err.Error()
	}
	cmd.Session = session
	reported, note := c.askExecutor(ctx, callID, CallRequest{ID: callID, Mark: mark, Repo: c.workspace.Repo,
		Base: c.workspace.Base, Command: cmd})
	return reported, note
}

// askExecutor waits for the executor of the started container, posts the call, asks its state
// until the end within the timeout of the command and the grace, and stops the call in the
// executor whatever came of it. It returns what the executor last reported and a note about a
// step that failed.
func (c *Calls) askExecutor(ctx context.Context, callID int64, request CallRequest) (CallState, string) {
	executor := c.executorOf(callID)
	reported, err := c.awaitExecutor(ctx, executor, callID)
	if err != nil {
		return CallState{ID: callID}, "исполнитель не ответил: " + err.Error()
	}
	if reported, err = executor.Start(ctx, request); err != nil {
		return reported, "исполнитель не принял вызов: " + err.Error()
	}
	var notes []string
	var last error
	deadline := time.Now().Add(request.Command.Timeout + c.pace.grace)
	for reported.State == store.CallActive && time.Now().Before(deadline) {
		time.Sleep(c.pace.poll)
		current, err := executor.State(ctx, callID)
		switch {
		case err == nil:
			reported, last = current, nil
		case errors.Is(err, ErrNoCall):
			// The executor lost the call, as after its restart: nothing more can be learned.
			notes = append(notes, "исполнитель не знает вызова до его конца")
			reported = CallState{ID: callID}
		default:
			last = err // the executor may answer the next question
		}
	}
	if last != nil {
		notes = append(notes, "ответ исполнителя не получен: "+last.Error())
	}
	if reported.State == store.CallActive {
		notes = append(notes, "исполнитель не сообщил конец вызова в пределах таймаута")
	}
	final, err := executor.Stop(ctx, callID)
	if err != nil {
		return reported, text(append(notes, "остановка в исполнителе не подтверждена: "+err.Error())...)
	}
	return final, text(notes...)
}

// awaitExecutor waits until the executor of the started container answers: it reports the call
// or does not know it yet (ErrNoCall). Any other outcome means it is not up yet.
func (c *Calls) awaitExecutor(ctx context.Context, executor *ExecutorClient, callID int64) (CallState, error) {
	deadline := time.Now().Add(c.pace.ready)
	for {
		reported, err := executor.State(ctx, callID)
		if err == nil || errors.Is(err, ErrNoCall) {
			return reported, nil
		}
		if !time.Now().Before(deadline) {
			return CallState{ID: callID}, err
		}
		time.Sleep(c.pace.poll)
	}
}

// executorOf returns the client of the executor of the call at the address its container has in
// the internal network.
func (c *Calls) executorOf(callID int64) *ExecutorClient {
	return NewExecutorClient(c.address(callID), c.pace.request)
}

// haltContainer kills the container of the call, waits within the bound for its end and
// inspects it. The stop is confirmed only when the inspection succeeded and the container does
// not run and carries the number of the call, or when Docker has no container of the call:
// nothing of the call ran. Every other outcome leaves the stop unconfirmed. The verdict names
// the outcome.
func (c *Calls) haltContainer(ctx context.Context, callID int64) (confirmed bool, verdict string) {
	name := ContainerName(callID)
	killErr := c.containers.Kill(ctx, name)
	if errors.Is(killErr, ErrContainerMissing) {
		killErr = nil // the container is gone: the inspection tells the same
	}
	state, err := c.awaitStopped(ctx, name)
	unkilled := ""
	if killErr != nil {
		unkilled = "остановить контейнер не удалось: " + killErr.Error()
	}
	switch {
	case errors.Is(err, ErrContainerMissing):
		return true, "контейнера вызова " + name + " нет в Docker"
	case err != nil:
		return false, text("осмотр контейнера вызова не удался: "+err.Error(), unkilled)
	case state.Running:
		return false, text("контейнер вызова "+name+" работает", unkilled)
	case state.Call != strconv.FormatInt(callID, 10):
		return false, "контейнер " + name + " помечен kilo-man.call=" + state.Call + " вместо номера вызова"
	}
	return true, "контейнер вызова " + name + " не работает"
}

// awaitStopped inspects the container until it does not run, Docker has no more of it, the
// coordinator is stopped or the bound passes. It returns the last inspection and its error.
func (c *Calls) awaitStopped(ctx context.Context, name string) (ContainerState, error) {
	deadline := time.Now().Add(c.pace.stop)
	for {
		state, err := c.containers.Inspect(ctx, name)
		if errors.Is(err, ErrContainerMissing) || (err == nil && !state.Running) || ctx.Err() != nil ||
			!time.Now().Before(deadline) {
			return state, err
		}
		time.Sleep(c.pace.poll)
	}
}

// Recheck confirms the stop of the call by the boundary of its container and records what it
// found. A call the executor still runs is left alone: its role works and the slot stays. An
// active call the executor does not know yet is left alone as well inside the window of its
// start (starting): the one-shot run may not have posted it. Any other call has its container
// killed and inspected within the bound, and the inspection alone confirms the stop; the reason
// already stored stays in the text of the call. In the local mode nothing confirms the stop: a
// repeated search is not a confirmation either.
func (c *Calls) Recheck(ctx context.Context, call store.Call) (store.Call, error) {
	// The record decides, not the copy the caller holds: a repeated check of a settled call is a no-op.
	stored, err := c.store.Call(ctx, call.ID)
	if err != nil {
		return call, err
	}
	call = stored
	if call.State == store.CallStopped {
		return call, nil
	}
	if c.containers == nil {
		reason := withoutWaiting(call.Err)
		if reason == "" {
			reason = "состояние вызова " + call.State
		}
		return call, fmt.Errorf("%w: повторная сверка без контейнера ничего не подтверждает: %s%s",
			ErrNoContainer, reason, waiting)
	}
	var notes []string
	if call.State == store.CallActive {
		reported, err := c.executorOf(call.ID).State(ctx, call.ID)
		switch {
		case err == nil && reported.State == store.CallActive:
			return call, fmt.Errorf("%w: контейнер вызова %s не тронут", ErrRoleRunning, ContainerName(call.ID))
		case err == nil:
			// The executor ended the call before the coordinator went away: take what it reported.
			call.Session, call.Output, call.Err = reported.Session, reported.Output, reported.Error
		case errors.Is(err, ErrNoCall):
			// The executor does not know the call. Inside the window of its start that proves
			// nothing: the container may be up before the coordinator posted the call, and the
			// container stays. Past the window the call will not be posted: the container goes.
			if c.starting(call) {
				return call, fmt.Errorf("%w: контейнер вызова %s не тронут до истечения срока запуска",
					ErrExecutorNotReady, ContainerName(call.ID))
			}
			notes = append(notes, "исполнитель не знает вызова")
		case ctx.Err() != nil:
			// The coordinator was stopped while asking: nothing is decided and the container stays.
			return call, ctx.Err()
		default:
			notes = append(notes, "исполнитель недоступен: "+err.Error())
		}
	}
	confirmed, verdict := c.haltContainer(ctx, call.ID)
	if !confirmed && ctx.Err() != nil {
		// The stop of the coordinator cut the inspection: the next one repeats it, and no
		// verdict of a cut request is written into the call.
		return call, ctx.Err()
	}
	wasUnknown := call.State == store.CallUnknown
	noted := text(notes...)
	if !confirmed {
		call.State = store.CallUnknown
		call.Err = unknownReason(verdict, unreported(call.Err), noted)
	} else {
		call.State = store.CallStopped
		// The reason that kept the call waits stays in the text, followed by the confirmation.
		if reason := text(withoutWaiting(call.Err), noted); reason != "" || wasUnknown {
			call.Err = text(reason, "остановка подтверждена: "+verdict)
		}
	}
	if err := c.store.FinishCall(ctx, call); err != nil {
		return call, err
	}
	if call.Session != "" {
		attempt, err := c.store.Attempt(ctx, call.AttemptID)
		if err != nil {
			return call, err
		}
		if err := c.store.SaveSession(ctx, attempt.TaskID, call.Role, call.Session); err != nil {
			return call, err
		}
	}
	if !confirmed {
		return call, fmt.Errorf("%w: %s", store.ErrCallActive, call.Err)
	}
	if err := c.store.ReleaseSlot(ctx, call.AttemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return call, err
	}
	_ = c.containers.Remove(ctx, ContainerName(call.ID))
	return c.store.Call(ctx, call.ID)
}

// text joins the parts that are not empty.
func text(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "; ")
}

// withoutWaiting strips the end of the reason of a call that waited for a human.
func withoutWaiting(part string) string {
	return strings.TrimSuffix(part, waiting)
}

// unconfirmedLead opens the verdict of the coordinator in the reason of a call that stays
// unconfirmed. The verdict ends the reason, so a repeated check can replace it.
const unconfirmedLead = "остановка не подтверждена: "

// unknownReason is the reason of a call whose stop stays unconfirmed: what was reported comes
// first, the verdict of the coordinator ends it, and the task waits for a human.
func unknownReason(verdict string, parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part = withoutWaiting(part); part != "" {
			kept = append(kept, part)
		}
	}
	return text(append(kept, unconfirmedLead+verdict)...) + waiting
}

// unreported returns the reason of an unconfirmed call without the verdict of the coordinator
// that ends it.
func unreported(reason string) string {
	reason = withoutWaiting(reason)
	if before, _, found := strings.Cut(reason, "; "+unconfirmedLead); found {
		return before
	}
	if strings.HasPrefix(reason, unconfirmedLead) {
		return ""
	}
	return reason
}
