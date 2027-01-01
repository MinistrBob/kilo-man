package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Recover checks the active attempt of the task after a restart of the coordinator before
// anything is issued again. It belongs to a call of the attempt whose stop nobody confirmed.
// A pull request closed without the merge, or an issue of the task closed before the result, end
// the attempt without success before the check, as in any step (closedOutside). First the
// executor checks the process of the former call, then GitHub names the pull request with its
// number, branch and HEAD, and only then the attempt moves; no role is issued. When the stop is
// not confirmed, the stage and the HEAD the attempt stood in stay in the journal with the
// cause, the attempt goes to the human, and the slot and the worktree stay held. When the
// executor or GitHub fails, the attempt stays where it stood and the cause comes back. An
// attempt without such a call gets its saved state and nothing else. A failure because GitHub
// is unavailable is repeated with a limit (retried).
func (d *Dispatcher) Recover(ctx context.Context, taskID int64) (Result, error) {
	return d.retried(ctx, taskID, func() (Result, error) { return d.recover(ctx, taskID) })
}

// recover is Recover without the repeats of its failure.
func (d *Dispatcher) recover(ctx context.Context, taskID int64) (Result, error) {
	attempt, err := d.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Result{}, err
	}
	// The closing outside the service is read before the check of the call: a zero result says
	// that nothing was closed.
	if ended, err := d.closedOutside(ctx, attempt); err != nil || ended.Stage != "" {
		return ended, err
	}
	saved := Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA}
	if attempt.Stage == store.StageNeedsHuman || attempt.Stage == store.StageUnsuccessful {
		// The attempt waits for the human, or ended without success: only Recheck repeats the
		// check on request, and nothing else moves the attempt.
		return saved, nil
	}
	call, check, err := d.unsettled(ctx, attempt)
	switch {
	case err != nil:
		return Result{}, err
	case call.ID == 0:
		return saved, nil
	case check:
		return d.settle(ctx, attempt, call)
	}
	return d.settled(ctx, attempt, recovery{call: call, restarted: true})
}

// Recheck repeats the check of Recover on request of the operator, for an attempt that waits
// for the human because the stop of its call was not confirmed, and for one whose call is
// still unconfirmed. When the executor confirms the stop, it frees the slot, the label leaves
// the issue, the attempt returns from needs-human to the stage it came from, and the next Step
// continues the work as a continuation of the interrupted call. When the stop is not
// confirmed, the attempt stays in needs-human and the cause of the call gets the text of the
// check. ErrNoInterruptedCall means the attempt has no call to check.
func (d *Dispatcher) Recheck(ctx context.Context, taskID int64) (Result, error) {
	return d.retried(ctx, taskID, func() (Result, error) { return d.recheck(ctx, taskID) })
}

// recheck is Recheck without the repeats of its failure.
func (d *Dispatcher) recheck(ctx context.Context, taskID int64) (Result, error) {
	attempt, err := d.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Result{}, err
	}
	call, check, err := d.unsettled(ctx, attempt)
	switch {
	case err != nil:
		return Result{}, err
	case call.ID == 0:
		return Result{}, fmt.Errorf("попытка %d: %w", attempt.ID, ErrNoInterruptedCall)
	case check:
		return d.settle(ctx, attempt, call)
	}
	return d.settled(ctx, attempt, recovery{call: call, restarted: true})
}

// recovery is what the settled check knows about the call of the attempt: the call as the store
// keeps it; whether the journal already names its interruption, as for an attempt that comes
// back from the wait for the human and for one in the developing whose journal ends with that
// entry because the coordinator stopped before the entry of the decision; whether this very
// check confirmed the stop of the call; and whether the check runs after a restart of the
// coordinator, as Recover and Recheck do. Without checked the call ended before and nothing says
// the restart cut it off: after a restart another process of the coordinator confirmed its stop,
// and in a plain Step the call ended and the step that followed it failed before it saved the
// entry.
type recovery struct {
	call      store.Call
	recorded  bool
	checked   bool
	restarted bool
}

// unsettled returns the call of the attempt the journal does not tell the end of. check says
// the executor still has to confirm its stop. Without check the call is already stopped and
// nothing says the restart cut it off: either an earlier check confirmed the stop and failed
// before it saved its decision, the call ended and the step that followed it failed before
// its entry, or the executor was handed the call over and its run ended it (Launched) — the
// step takes that one up as the result of a call it made. The call is then the last one of
// its role that started after the last entry of the journal and got no entry, or — in the
// developing only — the one whose entry about the interruption is the last entry of the
// journal: the coordinator stopped between it and the entry of the decision that ends the
// developing. A call without a confirmed stop is looked for in every stage; a confirmed one
// only where the dispatcher issues the role of the stage, since the reviewer without an entry
// is checked with its verdict. A call of ID 0 means the attempt has none.
func (d *Dispatcher) unsettled(ctx context.Context, attempt store.Attempt) (store.Call, bool, error) {
	call, err := d.store.UnconfirmedCall(ctx, attempt.ID)
	if err == nil {
		return call, true, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Call{}, false, err
	}
	role := runner.RoleDeveloper
	switch attempt.Stage {
	case store.StageDeveloping, store.StageRework:
	case store.StageNeedsHuman:
		// The entry of the wait names the call, with or without an entry of its own.
		waited, err := d.waitedCall(ctx, attempt)
		if errors.Is(err, ErrNoInterruptedCall) {
			return store.Call{}, false, nil
		}
		if err != nil {
			return store.Call{}, false, err
		}
		return waited, false, nil
	default:
		return store.Call{}, false, nil
	}
	lost, err := d.store.UnjournaledCall(ctx, attempt.ID, role)
	if errors.Is(err, store.ErrNotFound) {
		if attempt.Stage != store.StageDeveloping {
			// In the rework the entry about the interruption is the last word of the journal:
			// the next step continues the call from there.
			return store.Call{}, false, nil
		}
		call, err := d.undecided(ctx, attempt)
		return call, false, err
	}
	if err != nil {
		return store.Call{}, false, err
	}
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.Call{}, false, err
	}
	for _, event := range events {
		if event.CreatedAt.After(lost.StartedAt) {
			// The attempt moved on after the call started: the call is not the current one.
			return store.Call{}, false, nil
		}
	}
	return lost, false, nil
}

// undecided returns the call of the developer whose entry about the interruption is the last
// entry of the journal of the attempt in the developing. Every way out of the developing ends
// with an entry — the wait for the pull request or the cycle of the open one —, so an attempt
// that still stands there with that entry as the last one was cut off between the two: the
// call is still the one to settle, and its entry is not written again. A call of ID 0 means
// the journal ends with another entry, or has none.
func (d *Dispatcher) undecided(ctx context.Context, attempt store.Attempt) (store.Call, error) {
	last, found, err := d.lastInterrupt(ctx, attempt)
	if err != nil || !found {
		return store.Call{}, err
	}
	return d.store.Call(ctx, last.CallID)
}

// lastInterrupt is the last entry of the journal of the attempt in the developing when it is
// the entry about the interruption of a call of the developer there; found says there is one.
func (d *Dispatcher) lastInterrupt(ctx context.Context, attempt store.Attempt) (store.Event, bool, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Event{}, false, nil
	}
	if err != nil {
		return store.Event{}, false, err
	}
	last := events[len(events)-1]
	if last.Kind != store.EventInterrupt || last.CallID == 0 || last.Role != runner.RoleDeveloper ||
		last.Stage != store.StageDeveloping {
		return store.Event{}, false, nil
	}
	return last, true, nil
}

// waitedCall returns the call the attempt waits for the human for because its stop is not
// confirmed: the one the last entry of the needs-human stage names, as long as that entry is
// of the kind of the interruption. A wait for another reason, such as a question for the owner
// or a verdict that could not be placed, names no such call.
func (d *Dispatcher) waitedCall(ctx context.Context, attempt store.Attempt) (store.Call, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil {
		return store.Call{}, err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Stage != store.StageNeedsHuman {
			break
		}
		if events[i].CallID == 0 || events[i].Kind != store.EventInterrupt {
			return store.Call{}, ErrNoInterruptedCall
		}
		return d.store.Call(ctx, events[i].CallID)
	}
	return store.Call{}, ErrNoInterruptedCall
}

// RoleRunning is the reason of a check that found the role of the call still working.
const RoleRunning = "роль вызова ещё работает"

// settle checks the process of the call with the executor and moves the attempt by what the
// check said: an unconfirmed stop, with or without a container to look into, leads to the
// human; a role that still works changes nothing and is reported; a confirmed stop leads to
// the decision by the stage of the attempt.
func (d *Dispatcher) settle(ctx context.Context, attempt store.Attempt, call store.Call) (Result, error) {
	confirmed, err := d.roles.Recheck(ctx, call)
	switch {
	case errors.Is(err, store.ErrCallActive), errors.Is(err, runner.ErrNoContainer):
		return d.stopUnconfirmed(ctx, attempt, call, err)
	case errors.Is(err, runner.ErrRoleRunning):
		// The call goes on: its slot stays held and nothing is issued until it ends.
		return Result{Stage: attempt.Stage, Reason: RoleRunning, SHA: attempt.SHA}, nil
	case err != nil:
		return Result{}, fmt.Errorf("попытка %d: сверка вызова %d роли %s: %w", attempt.ID, call.ID, call.Role, err)
	case confirmed.ID != call.ID:
		return Result{}, fmt.Errorf("попытка %d: исполнитель сверил вызов %d вместо %d",
			attempt.ID, confirmed.ID, call.ID)
	}
	// The call as the store keeps it now: the entries to come name its role.
	saved, err := d.store.Call(ctx, call.ID)
	if err != nil {
		return Result{}, err
	}
	if saved.State != store.CallStopped {
		return Result{}, fmt.Errorf("попытка %d: исполнитель подтвердил остановку вызова %d, но хранилище держит его "+
			"в состоянии %q", attempt.ID, call.ID, saved.State)
	}
	return d.settled(ctx, attempt, recovery{call: saved, checked: true})
}

// settled decides what becomes of the attempt whose call is confirmed stopped. The decision is
// taken for the stage the attempt stands in, or for the one it came to the human from, where
// its interrupted call already has its entry; the developing has it too when the coordinator
// stopped between that entry and the entry of the decision, which leaves the interruption as
// the last entry of the journal. Every request to GitHub is made before the attempt changes:
// an attempt that waits for the human gets the label off the issue only once nothing else can
// fail, right before its entries, and keeps the label when the decision keeps it waiting for
// the human.
func (d *Dispatcher) settled(ctx context.Context, attempt store.Attempt, r recovery) (Result, error) {
	from := attempt.Stage
	if from == store.StageNeedsHuman {
		former, err := d.formerStage(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		from, r.recorded = former, true
	} else if from == store.StageDeveloping {
		last, found, err := d.lastInterrupt(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		r.recorded = found && last.CallID == r.call.ID
	}
	switch from {
	case store.StageDeveloping:
		return d.recoveredDeveloping(ctx, attempt, r)
	case store.StageRework:
		return d.recoveredRework(ctx, attempt, r)
	case store.StageReviewing:
		return d.recoveredReviewing(ctx, attempt, r)
	}
	return Result{}, fmt.Errorf("попытка %d: %w: вызов %d роли %s в стадии %q",
		attempt.ID, ErrNoInterruptedCall, r.call.ID, r.call.Role, from)
}

// stopUnconfirmed moves the attempt to the human because the stop of its call is not
// confirmed: the stage and the HEAD the attempt stood in stay in the journal with the cause,
// the slot and the worktree stay held and nothing is issued. An attempt that already waits
// keeps its label and only gets the cause of the check, as long as it changed.
func (d *Dispatcher) stopUnconfirmed(ctx context.Context, attempt store.Attempt, call store.Call, cause error) (Result, error) {
	reason := fmt.Sprintf("сверка после перезапуска: остановка вызова %d роли %s не подтверждена: %v",
		call.ID, call.Role, cause)
	waited := Result{Stage: store.StageNeedsHuman, Reason: reason, SHA: attempt.SHA}
	if attempt.Stage == store.StageNeedsHuman {
		if attempt.Reason == reason {
			return waited, nil
		}
		if _, err := d.store.Waited(ctx, attempt.ID, call.ID, reason); err != nil {
			return Result{}, err
		}
		return waited, nil
	}
	return d.toHuman(ctx, attempt, call, reason)
}

// toHuman moves the attempt to the human because the stop of the call is not confirmed. The
// issue gets its label first: while GitHub refuses, nothing is written and the error comes
// back, and the next check ends the move. The journal then gets, in one transaction, the stage
// and the HEAD the attempt stood in and the wait for the human with the cause.
func (d *Dispatcher) toHuman(ctx context.Context, attempt store.Attempt, call store.Call, cause string) (Result, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	if err := d.toHumanLabel(ctx, task); err != nil {
		return Result{}, err
	}
	if _, err := d.store.ToHuman(ctx, attempt.ID, call.ID, cause); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageNeedsHuman, Reason: cause, SHA: attempt.SHA}, nil
}

// recoveredDeveloping settles the interrupted first call of the developer: GitHub names the
// pull request of the branch of the task and the commit of the working branch, and the attempt
// waits for its checks or for the pull request itself. The wait for the pull request is not for
// ever: the local diff of the worktree is kept with the attempt, and a later step ends the
// wait by the timeout of the target project, as for a call the step itself saw end. The
// snapshot is kept before any entry is written, so that a snapshot that fails leaves the
// attempt and its journal as they stood and the next check finds the call by its records
// instead of issuing a second developer: once the entry about the interruption names the call,
// only the entry of the wait may follow, as before. A coordinator that stops between the two
// leaves the attempt in the developing with that entry as the last one of the journal: the
// next check finds the call by it (unsettled) and writes the entry of the wait without a
// second entry about the interruption and without a request for the label, which was never
// put. A failure
// of GitHub ends the check before anything changes: it does not say that there is no pull
// request. A first call that failed before the role
// started goes to the human instead, as on the step that saw it: that step may have failed on
// the label or have been cut off before the entry, and the call is found here without one. The
// record of the call decides and not the command: the stop may have been confirmed by this very
// check, by the service or by confirm, and an attempt that waits for the human already keeps its
// label and gets the cause of the call.
func (d *Dispatcher) recoveredDeveloping(ctx context.Context, attempt store.Attempt, r recovery) (Result, error) {
	if failedBeforeStart(r.call) {
		return d.failedFirstCall(ctx, attempt, r)
	}
	if stop, ok := stopReportOf(r.call); ok {
		// The developer stopped by the rules of its role: the human is asked at once, as on the
		// step that saw the call end; no pull request is looked for.
		return d.needsCommand(ctx, attempt, r.call, stop)
	}
	pull, err := d.github.PullRequestByHead(ctx, d.config.Repo, d.config.Branch, d.config.Base)
	if err != nil && !errors.Is(err, github.ErrNotFound) {
		return Result{}, err
	}
	missing := errors.Is(err, github.ErrNotFound)
	var branch string
	if !missing {
		if branch, err = d.github.BranchHead(ctx, d.config.Repo, d.config.Base); err != nil {
			return Result{}, err
		}
	}
	if missing {
		if err := d.snapshot(ctx, attempt, r.call); err != nil {
			return Result{}, err
		}
	}
	if err := d.returning(ctx, attempt); err != nil {
		return Result{}, err
	}
	if err := d.interrupted(ctx, attempt.ID, r.call, r.recorded,
		d.cutOff("вызов developer первой выдачи", "прерван", r)); err != nil {
		return Result{}, err
	}
	if missing {
		lead := "шаг повторён после сбоя: вызов developer первой выдачи"
		if r.cutOffByRestart() {
			lead = "вызов developer первой выдачи прерван перезапуском КМ"
		}
		reason := lead + ", PR с веткой " + d.config.Branch + " в " + d.config.Base + " не найден"
		return d.waitPull(ctx, attempt, r.call, reason)
	}
	return d.opened(ctx, attempt, pull, branch, r.call)
}

// recoveredRework settles the interrupted call of a rework. GitHub names the HEAD of the pull
// request: a HEAD that moved to the fix the developer pushed starts the checks of the new
// commit without a second issue of the rework, the same HEAD keeps the rework with its
// remarks, and the next step continues the interrupted call in the same branch, pull request
// and session. The entry about the interruption counts as the issue of the rework.
func (d *Dispatcher) recoveredRework(ctx context.Context, attempt store.Attempt, r recovery) (Result, error) {
	call := r.call
	if stop, ok := stopReportOf(call); ok {
		// The developer stopped by the rules of its role: the human is asked at once, and the
		// call spends no rework, as on the step that saw the call end.
		return d.needsCommand(ctx, attempt, call, stop)
	}
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return Result{}, err
	}
	moved := current.HeadSHA != attempt.SHA
	var branch string
	if moved {
		if branch, err = d.github.BranchHead(ctx, d.config.Repo, d.config.Base); err != nil {
			return Result{}, err
		}
	}
	// A call that continues an interrupted rework is no new issue: the rework stays counted once,
	// however many times the restart cuts the continuation off.
	continues := false
	if !r.recorded {
		_, err := d.store.PendingResume(ctx, attempt.ID, store.StageRework, runner.RoleDeveloper)
		continues = err == nil
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return Result{}, err
		}
	}
	reworks, err := d.store.IssuedCalls(ctx, attempt.ID, store.StageRework, runner.RoleDeveloper)
	if err != nil {
		return Result{}, err
	}
	if !r.recorded && !continues {
		reworks++
	}
	what, verb := fmt.Sprintf("вызов доработки %d developer", reworks), "прерван"
	if continues {
		what, verb = fmt.Sprintf("продолжение доработки %d (вызов %d)", reworks, call.ID), "прервано"
	}
	cause := d.cutOff(what, verb, r)
	if !moved {
		cause = d.cutOff(what, verb, r, "HEAD PR не изменился, продолжится в той же ветке, PR и сессии")
	}
	if err := d.returning(ctx, attempt); err != nil {
		return Result{}, err
	}
	if err := d.interrupted(ctx, attempt.ID, call, r.recorded, cause); err != nil {
		return Result{}, err
	}
	if moved {
		return d.cycle(ctx, attempt, current, branch, call)
	}
	if r.recorded {
		reason := fmt.Sprintf("повторная сверка подтвердила остановку вызова %d: доработка %d продолжится", call.ID, reworks)
		if _, err := d.setStage(ctx, attempt, store.StageRework, reason, call); err != nil {
			return Result{}, err
		}
		return Result{Stage: store.StageRework, Reason: reason, SHA: attempt.SHA}, nil
	}
	return Result{Stage: store.StageRework, Reason: cause, SHA: attempt.SHA}, nil
}

// recoveredReviewing settles the interrupted call of the reviewer on the current HEAD. A HEAD
// that moved starts the checks of the new commit. A verdict the call published in its interval
// by the rules of the confirmation counts as the verdict of the call; without one the reviewer
// is called again in a fresh session as soon as a slot is free, and the attempt waits for it.
func (d *Dispatcher) recoveredReviewing(ctx context.Context, attempt store.Attempt, r recovery) (Result, error) {
	call := r.call
	if stop, ok := stopReportOf(call); ok {
		// The reviewer stopped by the rules of its role: the human is asked at once, as on the
		// step that saw the call end; the verdict is not looked for.
		return d.needsCommand(ctx, attempt, call, stop)
	}
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.currentPull(ctx, pull)
	if err != nil {
		return Result{}, err
	}
	moved := current.HeadSHA != attempt.SHA
	var check confirmation
	if !moved {
		check, err = d.confirm(ctx, pull, call, attempt.SHA)
		if err != nil {
			return Result{}, err
		}
		if check.pull.HeadSHA != "" && check.pull.HeadSHA != attempt.SHA {
			moved, current = true, check.pull
		}
	}
	var branch string
	if moved {
		if branch, err = d.github.BranchHead(ctx, d.config.Repo, d.config.Base); err != nil {
			return Result{}, err
		}
	}
	// The label leaves only on a way that leads the attempt away from the human: a new cycle or
	// a wait for a new reviewer. A verdict keeps it until the verdict says where the attempt goes.
	if moved || check.reason != "" {
		if err := d.returning(ctx, attempt); err != nil {
			return Result{}, err
		}
	}
	if err := d.interrupted(ctx, attempt.ID, call, r.recorded, d.cutOff("вызов reviewer", "прерван", r)); err != nil {
		return Result{}, err
	}
	if moved {
		return d.cycle(ctx, attempt, current, branch, call)
	}
	if check.reason == "" {
		// The label leaves only with a verdict that leads the attempt away from the human.
		var unlabel func(context.Context) error
		if r.recorded {
			unlabel = func(ctx context.Context) error { return d.unlabel(ctx, attempt) }
		}
		return d.applyVerdict(ctx, attempt, pull, call, check, unlabel)
	}
	lead := "вызов reviewer без записи в журнале: шаг повторён после сбоя, вердикта нет"
	if r.cutOffByRestart() {
		lead = "вызов reviewer прерван перезапуском КМ, вердикта нет"
	}
	return d.reviewWait(ctx, attempt, fmt.Sprintf("%s: %s", lead, check.reason))
}

// cutOff names what became of the call in the journal. When this very check confirmed the stop
// of the process of the call, the restart of the coordinator cut the call off: what names the
// call and verb its form of "interrupted". When the check runs after a restart and found the
// call stopped already, another process of the coordinator confirmed its stop after the restart
// cut the call off, and the entry says so. Otherwise the call ended before, and the step that
// followed it failed before it saved the entry, as a plain Step sees it: nothing says a restart
// cut it off. The tail, when given, says what becomes of the work of the call.
func (d *Dispatcher) cutOff(what, verb string, r recovery, tail ...string) string {
	cause := what + " без записи в журнале: шаг повторён после сбоя"
	switch {
	case r.checked:
		cause = what + " " + verb + " перезапуском КМ: остановка подтверждена сверкой"
	case r.restarted:
		cause = what + " " + verb + " перезапуском КМ: остановка подтверждена сверкой (другим процессом КМ)"
	}
	if len(tail) > 0 {
		return cause + ", " + tail[0]
	}
	return cause
}

// cutOffByRestart says the restart of the coordinator cut the call off: this very check
// confirmed its stop, or the check after the restart found it stopped by another process.
func (r recovery) cutOffByRestart() bool {
	return r.checked || r.restarted
}

// reviewWait keeps the attempt waiting for the start of a new call of the reviewer on the
// current HEAD: the stage reviewing follows the start itself. Without a free slot the reason
// names the repeats of the review spent on the HEAD before the interrupted call, which spends
// none: its entry is of the kind of the interruption.
func (d *Dispatcher) reviewWait(ctx context.Context, attempt store.Attempt, lead string) (Result, error) {
	free, err := d.slotFree(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	reason := lead + "; reviewer будет запущен заново"
	if !free {
		spent, err := d.spentOnHead(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		reason = d.noSlot(spent)
	}
	if _, err := d.setStage(ctx, attempt, store.StageWaitingReview, reason, store.Call{}); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageWaitingReview, Reason: reason, SHA: attempt.SHA}, nil
}

// interrupted writes the entry about the interrupted call. recorded says the journal already
// names the interruption, as after a check that did not confirm the stop.
func (d *Dispatcher) interrupted(ctx context.Context, attemptID int64, call store.Call, recorded bool, cause string) error {
	if recorded {
		return nil
	}
	_, err := d.store.Interrupt(ctx, attemptID, call.ID, cause)
	return err
}

// formerStage returns the stage the attempt stood in before it went to wait for the human.
func (d *Dispatcher) formerStage(ctx context.Context, attempt store.Attempt) (string, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil {
		return "", err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Stage != store.StageNeedsHuman {
			return events[i].Stage, nil
		}
	}
	return "", fmt.Errorf("попытка %d: %w: журнал не называет стадию до ожидания человека",
		attempt.ID, ErrNoInterruptedCall)
}

// returning takes the label of the human off the issue of an attempt that comes back from the
// wait for the human, as its stage says. It is called once every request to GitHub is made:
// while the label stays, the attempt stays in needs-human, and a later Recheck ends the return.
// An attempt that did not wait for the human gets no request: the label was never put on its
// issue, as for one in the developing that the coordinator stopped before the entry of the
// decision.
func (d *Dispatcher) returning(ctx context.Context, attempt store.Attempt) error {
	if attempt.Stage != store.StageNeedsHuman {
		return nil
	}
	return d.unlabel(ctx, attempt)
}
