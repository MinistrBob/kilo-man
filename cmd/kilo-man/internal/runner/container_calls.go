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

// ErrExecutorNotReady means the executor of the active call neither knows it nor answers yet and
// the time of its start has not run out: the container of the call stays until it does.
var ErrExecutorNotReady = errors.New("исполнитель ещё не ответил в окне запуска")

// starting tells whether the call is still inside the window of its start, counted from the
// moment the call was recorded: the one-shot run gets the time to ask Docker twice, to wait for
// the readiness of the executor and to post the call, before not knowing the call or not
// answering counts against the container.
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

// requestTimeout bounds one request to the executor of a call.
const requestTimeout = 30 * time.Second

// containerPace is the pace of the deployed coordinator. The grace covers the worst start of a
// call before its executor has the call: two requests to Docker (create and start) and the
// request that posts the call. Added to the readiness wait, it is the window of the start
// (Calls.starting) inside which the periodic check leaves the container alone;
// TestStartWindowCoversTheWorstStartOfTheRun ties the window to that path.
var containerPace = pace{ready: 30 * time.Second, grace: 2*dockerTimeout + requestTimeout,
	stop: 10 * time.Second, poll: time.Second, request: requestTimeout}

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
func (c *Calls) callsInContainer(ctx context.Context, started prepared, cmd Command) (store.Call, error) {
	attemptID, session, took := started.attemptID, started.session, started.took
	var call store.Call
	for {
		var unavailable bool
		var err error
		if call, unavailable, err = c.callInContainer(ctx, attemptID, cmd, session, took); err != nil ||
			call.State != store.CallStopped {
			return call, err
		}
		if !unavailable {
			break
		}
		session = "" // the new call of the same role gets the former worktree and the same message
	}
	// The slot stayed with the attempt through every call of the role. A recheck of the service
	// or of confirm may have released it a moment earlier: that is the same outcome, not a failure.
	if err := c.store.ReleaseSlot(ctx, attemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return call, err
	}
	// The record decides what the caller prints: another check may have written it in the meantime.
	return c.store.Call(ctx, call.ID)
}

// callInContainer runs one call through the executor in the container of the call and records
// it, from its record to the confirmation of its stop. A failure before a call is recorded
// gives the slot this call took back. unavailable reports that the executor could not continue
// the saved session; the slot stays for a repeated call.
func (c *Calls) callInContainer(ctx context.Context, attemptID int64, cmd Command, session string,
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
	return c.endCall(ctx, call, reported, notes)
}

// endCall records the end of the call as its run learned it: reported is what the executor
// told and notes name the steps of the run that failed. The report of the executor goes into the
// record before anything is stopped: the check of the service may stop the same container a
// moment later and knows nothing then. A call the executor left running brings no report, only
// the number of its session: the poll put it into the record as well as it could, and a record
// that cannot take it does not keep the container of the call from being stopped. The container
// of the call is then stopped and inspected, and the stop is confirmed only by that inspection
// (haltContainer). While the container runs or Docker cannot tell, the call stays unknown and
// keeps the slot and the worktree. A record that another check confirmed in the meantime stands
// as it is. unavailable reports that the executor could not continue the saved session; the slot
// stays for a repeated call.
func (c *Calls) endCall(ctx context.Context, call store.Call, reported CallState, notes string) (
	settled store.Call, unavailable bool, err error) {
	if err := c.learn(ctx, call.ID, reported); err != nil && reported.State != store.CallActive {
		return call, false, err
	}
	confirmed, verdict := c.haltContainer(ctx, call.ID)
	if confirmed {
		_ = c.containers.Remove(ctx, ContainerName(call.ID))
	}
	settled, err = c.settle(ctx, call.ID, reported, confirmed, verdict, notes, false)
	if err != nil {
		return settled, false, err
	}
	return settled, confirmed && reported.SessionUnavailable, nil
}

// learn saves what the executor told about the call as soon as the coordinator learned it. The
// end of the role — stopped or unknown — is the report of the executor: it is saved with the
// session of the role for its next call, and a report that is in the record already stands. The
// record keeps the time the report came (store.Call.ReportedAt): the dispatcher tells a call
// whose executor told how it ended, with or without a session, from one whose executor never
// did. A call that still runs brings the number of its session as soon as the events of the run
// named it: the number goes into the record at once, for a snapshot of the working role, and is
// no report — the time of the report, the output and the error wait for the end of the role,
// and the session of the task changes with the report alone. Any other state saves nothing.
func (c *Calls) learn(ctx context.Context, callID int64, reported CallState) error {
	if reported.State == store.CallActive {
		if reported.Session == "" {
			return nil
		}
		return c.store.SaveCallSession(ctx, callID, reported.Session)
	}
	if reported.State != store.CallStopped && reported.State != store.CallUnknown {
		return nil
	}
	call, err := c.store.Call(ctx, callID)
	if err != nil {
		return err
	}
	// The reason is kept without the end for a human: the call does not wait for one anymore
	// once another writer confirms its stop.
	call.Session, call.Output, call.Err = reported.Session, reported.Output, withoutWaiting(reported.Error)
	if _, err := c.store.SaveCallReport(ctx, call); err != nil {
		return err
	}
	if call.Session == "" {
		return nil
	}
	attempt, err := c.store.Attempt(ctx, call.AttemptID)
	if err != nil {
		return err
	}
	return c.store.SaveSession(ctx, attempt.TaskID, call.Role, call.Session)
}

// settle records the end of the call by the inspection of its container and returns the record
// as it stands. A writer that got no report of the executor leaves the report that is in the
// record with its text and adds only the reason of its inspection; a record whose stop another
// writer confirmed already is not written over, whatever this one learned. checked says a check
// (Recheck) confirms the stop, and not the run that made the call: the record keeps the time of
// the check apart. The reason alone does not tell who confirmed the stop, since both end it with
// the confirmation. What the record says about the call itself is kept apart as well: the time
// it was posted to the executor (askExecutor) and the time the executor reported its end (learn).
// The dispatcher reads all of that from the record and nothing from the reason. A record holds
// the report of the executor when it has its output, its error or the time of the report; the
// number of a session alone, as a poll put it into the record while the role ran, is no report.
func (c *Calls) settle(ctx context.Context, callID int64, reported CallState, confirmed bool, verdict, notes string,
	checked bool) (store.Call, error) {
	call, err := c.store.Call(ctx, callID)
	if err != nil {
		return call, err
	}
	informed := reported.State == store.CallStopped || reported.State == store.CallUnknown
	switch {
	case !confirmed && informed:
		call.State, call.Err = store.CallUnknown, unknownReason(verdict, notes, reported.Error)
	case !confirmed && call.State == store.CallActive:
		call.State, call.Err = store.CallUnknown, unknownReason(verdict, notes, call.Err)
	case !confirmed:
		call.State, call.Err = store.CallUnknown, unknownReason(verdict, unreported(call.Err))
	case informed && reported.State == store.CallStopped:
		// The role ended and said how: its word stands, whatever troubled the coordinator after it.
		call.State, call.Err = store.CallStopped, reported.Error
	case informed:
		call.State, call.Err = store.CallStopped, text(withoutWaiting(reported.Error), notes, ConfirmedStop+verdict)
	case call.State == store.CallActive && (call.Output != "" || call.Err != "" || !call.ReportedAt.IsZero()):
		// The report of the executor is in the record already, with or without a session and a
		// log: a role that ended before its process leaves only its reason, and while the call
		// is active nothing but a report writes a reason into it. Its text stands, and the
		// confirmation adds nothing to it. The session ID alone is no report: a poll of the
		// executor puts it into the record while the role runs (learn).
		call.State = store.CallStopped
	case call.State == store.CallActive:
		call.State, call.Err = store.CallStopped, text(notes, ConfirmedStop+verdict)
	default:
		// The call was unknown: the reason that kept it waiting stays, followed by the confirmation.
		call.State, call.Err = store.CallStopped, text(withoutWaiting(call.Err), ConfirmedStop+verdict)
	}
	if _, err := c.store.SettleCall(ctx, call, checked); err != nil {
		return call, err
	}
	return c.store.Call(ctx, callID)
}

// runInContainer creates and starts the container of the call, hands the call to the executor
// of the container and waits for the end of the call: handIn and followCall. It returns what
// the executor last reported, empty when it never answered, and the notes about the steps that
// failed.
func (c *Calls) runInContainer(ctx context.Context, callID int64, mark string, attemptID int64, cmd Command,
	session string) (CallState, string) {
	executor, reported, note := c.handIn(ctx, callID, mark, attemptID, cmd, session)
	if note != "" {
		return reported, note
	}
	return c.followCall(ctx, executor, callID, cmd.Timeout, reported)
}

// handIn creates and starts the container of the call, waits for its executor to answer and
// posts the call to it. It returns the client of the executor, what the executor answered when
// it took the call and a note about a step that failed: then no role could start, and the caller
// ends the call at once instead of waiting for its end.
func (c *Calls) handIn(ctx context.Context, callID int64, mark string, attemptID int64, cmd Command,
	session string) (*ExecutorClient, CallState, string) {
	spec := ContainerSpec{Executor: c.executor, Call: callID, Mark: mark, Attempt: attemptID}
	if _, err := c.containers.Create(ctx, spec); err != nil {
		return nil, CallState{ID: callID}, "контейнер вызова не создан: " + err.Error()
	}
	if err := c.containers.Start(ctx, ContainerName(callID)); err != nil {
		return nil, CallState{ID: callID}, "контейнер вызова не запущен: " + err.Error()
	}
	executor := c.executorOf(callID)
	cmd.Session = session
	reported, note := c.postCall(ctx, executor, callID, CallRequest{ID: callID, Mark: mark, Repo: c.workspace.Repo,
		Base: c.workspace.Base, Command: cmd})
	return executor, reported, note
}

// postCall waits for the executor of the started container, posts the call to it and records
// the moment it took the call. It returns what the executor answered and a note about a step
// that failed: then the call did not reach its executor, or the record cannot tell that it did.
func (c *Calls) postCall(ctx context.Context, executor *ExecutorClient, callID int64,
	request CallRequest) (CallState, string) {
	reported, err := c.awaitExecutor(ctx, executor, callID)
	if err != nil {
		return CallState{ID: callID}, "исполнитель не ответил: " + err.Error()
	}
	if reported, err = executor.Start(ctx, request); err != nil {
		return reported, "исполнитель не принял вызов: " + err.Error()
	}
	// The executor took the call: from now on the role may start. The record keeps the moment, and
	// the dispatcher tells a call that failed before the role started from one that may have
	// worked by it. A record that cannot be written ends the call at once with the cause: the
	// container of the call is stopped right after, as after any other failure of the run.
	if err := c.store.PostCall(ctx, callID); err != nil {
		return reported, "передача вызова исполнителю не записана: " + err.Error()
	}
	return reported, ""
}

// followCall asks the state of the call until the executor reports its end within the timeout
// of the command and the grace, and stops the call in the executor whatever came of it. A
// transport error of the poll is checked against the container of the call: a container that
// does not run or is gone ends the poll at once, and a running one lets the poll go on no longer
// than the readiness wait of such errors in a row. It returns what the executor last reported
// and a note about a step that failed.
func (c *Calls) followCall(ctx context.Context, executor *ExecutorClient, callID int64, timeout time.Duration,
	reported CallState) (CallState, string) {
	var notes []string
	var unanswered time.Time // when the series of the transport errors began
	silent := false          // the series ended the poll before the timeout
	deadline := time.Now().Add(timeout + c.pace.grace)
poll:
	for reported.State == store.CallActive && time.Now().Before(deadline) {
		time.Sleep(c.pace.poll)
		current, err := executor.State(ctx, callID)
		switch {
		case err == nil:
			// The events of the run may have named the session while the role works: the number
			// goes into the record at once, for a snapshot of the working role, and is no report
			// (learn). A record that cannot take it costs the snapshot alone: the call goes on.
			if current.State == store.CallActive && current.Session != "" && current.Session != reported.Session {
				if err := c.learn(ctx, callID, current); err != nil {
					notes = append(notes, err.Error())
				}
			}
			reported, unanswered = current, time.Time{}
		case errors.Is(err, ErrNoCall):
			// The executor lost the call, as after its restart: nothing more can be learned.
			notes = append(notes, "исполнитель не знает вызова до его конца")
			reported = CallState{ID: callID}
		default:
			// A transport error says nothing by itself: the container of the call tells whether
			// the executor is still there to answer.
			if note, gone := c.vanished(ctx, callID, err); gone {
				return CallState{ID: callID}, text(append(notes, note)...)
			}
			if unanswered.IsZero() {
				unanswered = time.Now()
			}
			if time.Since(unanswered) >= c.pace.ready {
				notes = append(notes, "исполнитель не отвечает "+c.pace.ready.String()+": "+err.Error())
				silent = true
				break poll
			}
		}
	}
	if reported.State == store.CallActive && !silent {
		notes = append(notes, "исполнитель не сообщил конец вызова в пределах таймаута")
	}
	final, err := executor.Stop(ctx, callID)
	if err != nil {
		return reported, text(append(notes, "остановка в исполнителе не подтверждена: "+err.Error())...)
	}
	return final, text(notes...)
}

// vanished tells whether the container of the call does not run or is gone, so that its executor
// cannot answer anymore, and names what was seen with the error of the last question. An
// inspection that cannot be made tells nothing.
func (c *Calls) vanished(ctx context.Context, callID int64, ask error) (note string, gone bool) {
	name := ContainerName(callID)
	state, err := c.containers.Inspect(ctx, name)
	last := "последний ответ: " + ask.Error()
	switch {
	case errors.Is(err, ErrContainerMissing):
		return text("контейнера вызова "+name+" нет в Docker: исполнитель исчез до конца вызова", last), true
	case err != nil:
		return "", false
	case state.Running:
		return "", false
	}
	return text("контейнер вызова "+name+" не работает: исполнитель исчез до конца вызова", last), true
}

// awaitExecutor waits until the executor of the started container answers: it reports the call
// or does not know it yet (ErrNoCall). Any other outcome means it is not up yet.
func (c *Calls) awaitExecutor(ctx context.Context, executor *ExecutorClient, callID int64) (CallState, error) {
	return awaitReady(ctx, executor, callID, c.pace)
}

// awaitReady waits until the executor of a started container answers within the readiness wait of
// the pace: it reports the call or does not know it yet (ErrNoCall) — as the executor of the
// export answers every path of the calls. Any other outcome means the executor is not up yet;
// past the wait the last error comes back.
func awaitReady(ctx context.Context, executor *ExecutorClient, callID int64, p pace) (CallState, error) {
	deadline := time.Now().Add(p.ready)
	for {
		reported, err := executor.State(ctx, callID)
		if err == nil || errors.Is(err, ErrNoCall) {
			return reported, nil
		}
		if !time.Now().Before(deadline) {
			return CallState{ID: callID}, err
		}
		time.Sleep(p.poll)
	}
}

// executorOf returns the client of the executor of the call at the address its container has in
// the internal network.
func (c *Calls) executorOf(callID int64) *ExecutorClient {
	return NewExecutorClient(c.address(callID), c.pace.request)
}

// haltContainer stops the container of the call and inspects it by halt: the stop is confirmed
// by the inspection alone, and the verdict names the outcome.
func (c *Calls) haltContainer(ctx context.Context, callID int64) (confirmed bool, verdict string) {
	return halt(ctx, c.containers, c.pace, ContainerName(callID), callID, "вызова")
}

// halt stops the container under the name — of the call, as haltContainer does, or of the export
// of the call — and inspects it; kind names whose container it is in the verdict: вызова or
// выгрузки. The label of the container is checked before anything is killed: a container of
// another call under the name is not ours to stop — a missing label counts as another one —, and
// a container Docker cannot describe is not killed blindly. The stop is confirmed only when the
// inspection succeeded and the container does not run and carries the number of the call, or when
// Docker has no container of the name: nothing of the call ran. Every other outcome leaves the
// stop unconfirmed. The verdict names the outcome.
func halt(ctx context.Context, containers Containers, p pace, name string, callID int64, kind string) (
	confirmed bool, verdict string) {
	number := strconv.FormatInt(callID, 10)
	state, err := containers.Inspect(ctx, name)
	switch {
	case errors.Is(err, ErrContainerMissing):
		return true, "контейнера " + kind + " " + name + " нет в Docker"
	case err == nil && state.Call != number:
		return false, "контейнер " + name + " помечен kilo-man.call=" + state.Call + " вместо номера вызова"
	case err != nil:
		return false, "осмотр контейнера " + kind + " не удался: " + err.Error()
	}
	if !state.Running {
		return true, "контейнер " + kind + " " + name + " не работает"
	}
	killErr := containers.Kill(ctx, name)
	if errors.Is(killErr, ErrContainerMissing) {
		killErr = nil // the container is gone: the inspection tells the same
	}
	state, err = waitStopped(ctx, containers, p, name)
	unkilled := ""
	if killErr != nil {
		unkilled = "остановить контейнер не удалось: " + killErr.Error()
	}
	switch {
	case errors.Is(err, ErrContainerMissing):
		return true, "контейнера " + kind + " " + name + " нет в Docker"
	case err != nil:
		return false, text("осмотр контейнера "+kind+" не удался: "+err.Error(), unkilled)
	case state.Running:
		return false, text("контейнер "+kind+" "+name+" работает", unkilled)
	case state.Call != number:
		return false, "контейнер " + name + " помечен kilo-man.call=" + state.Call + " вместо номера вызова"
	}
	return true, "контейнер " + kind + " " + name + " не работает"
}

// waitStopped inspects the container until it does not run, Docker has no more of it, the
// coordinator is stopped or the bound passes. It returns the last inspection and its error.
func waitStopped(ctx context.Context, containers Containers, p pace, name string) (ContainerState, error) {
	deadline := time.Now().Add(p.stop)
	for {
		state, err := containers.Inspect(ctx, name)
		if errors.Is(err, ErrContainerMissing) || (err == nil && !state.Running) || ctx.Err() != nil ||
			!time.Now().Before(deadline) {
			return state, err
		}
		time.Sleep(p.poll)
	}
}

// Recheck confirms the stop of the call by the boundary of its container and records what it
// found. A call the executor still runs is left alone: its role works and the slot stays. An
// active call the executor does not know yet is left alone as well inside the window of its
// start (starting): the one-shot run may not have posted it. A call a run of this coordinator
// follows — one it handed over to the executor, as Handover does — is left to that run alike.
// Any other call has its container killed and inspected within the bound, and the inspection
// alone confirms the stop; the reason already stored stays in the text of the call. In the local
// mode nothing confirms the stop: a repeated search is not a confirmation either.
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
	var reported CallState // what the executor said about the end of the call, when it did
	if call.State == store.CallActive {
		if c.followed.has(call.AttemptID) {
			// A run of this coordinator follows the call it handed over and brings it to its end,
			// as the one-shot run brings its own: the check leaves the call to that run, as it
			// leaves a role that still works. A stop confirmed here would make the dispatcher take
			// the call for one a restart cut off.
			return call, fmt.Errorf("%w: вызов %s ведёт его собственный запуск, контейнер не тронут",
				ErrRoleRunning, ContainerName(call.ID))
		}
		var err error
		reported, err = c.executorOf(call.ID).State(ctx, call.ID)
		switch {
		case err == nil && reported.State == store.CallActive:
			// The role works on. The events of the run may have named its session: the number
			// goes into the record for a snapshot of the working role before the call is left
			// alone, and is no report (learn).
			if reported.Session != "" && reported.Session != call.Session {
				if err := c.learn(ctx, call.ID, reported); err != nil {
					return call, err
				}
			}
			return call, fmt.Errorf("%w: контейнер вызова %s не тронут", ErrRoleRunning, ContainerName(call.ID))
		case err == nil:
			// The executor ended the call: its report goes into the record before anything is
			// stopped, as the one-shot run does it.
			if err := c.learn(ctx, call.ID, reported); err != nil {
				return call, err
			}
		case ctx.Err() != nil:
			// The coordinator was stopped while asking: nothing is decided and the container stays.
			return call, ctx.Err()
		case c.starting(call):
			// Inside the window of its start the call may not have been posted yet, its executor
			// may not be listening yet, and its container may be merely created or not created
			// at all: not knowing the call and not answering prove nothing. The launch of the
			// one-shot run is left alone whatever its container looks like, and only the word of
			// the executor about the end of the call counts. Past the window the container goes.
			return call, fmt.Errorf("%w: контейнер вызова %s не тронут до истечения срока запуска",
				ErrExecutorNotReady, ContainerName(call.ID))
		case errors.Is(err, ErrNoCall):
			notes = append(notes, "исполнитель не знает вызова")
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
	// The one-shot run may be stopping the same container a moment earlier or later: the record
	// keeps the report that is in it, and a stop that another writer confirmed already stands.
	settled, err := c.settle(ctx, call.ID, reported, confirmed, verdict, text(notes...), true)
	if err != nil {
		return settled, err
	}
	// The record decides, not this inspection alone: a stop that another writer confirmed
	// already is confirmed, whatever this one saw.
	if settled.State != store.CallStopped {
		return settled, fmt.Errorf("%w: %s", store.ErrCallActive, settled.Err)
	}
	if err := c.store.ReleaseSlot(ctx, call.AttemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return settled, err
	}
	_ = c.containers.Remove(ctx, ContainerName(call.ID))
	return settled, nil
}

// ConfirmedStop closes the reason of a call whose stop was confirmed by an inspection of its
// container: what kept the call waiting stays in the text, followed by the verdict of the
// coordinator. The run that made the call writes it as well as a check: a call that failed before
// the role started ends with the same confirmation as one cut off by a restart. The dispatcher
// therefore tells the calls apart by the record (store.Call.PostedAt, store.Call.ReportedAt) and
// not by this text, which stays for a human.
const ConfirmedStop = "остановка подтверждена: "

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
