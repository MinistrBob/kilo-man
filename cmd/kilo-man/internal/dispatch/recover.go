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
// First the executor checks the process of the former call, then GitHub names the pull request
// with its number, branch and HEAD, and only then the attempt moves; no role is issued. When
// the stop is not confirmed, the stage and the HEAD the attempt stood in stay in the journal
// with the cause, the attempt goes to the human, and the slot and the worktree stay held. When
// the executor or GitHub fails, the attempt stays where it stood and the cause comes back. An
// attempt without such a call gets its saved state and nothing else.
func (d *Dispatcher) Recover(ctx context.Context, taskID int64) (Result, error) {
	attempt, err := d.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Result{}, err
	}
	saved := Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA}
	if attempt.Stage == store.StageNeedsHuman {
		// The attempt waits for the human: only Recheck repeats the check on request.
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
	return d.settled(ctx, attempt, call)
}

// Recheck repeats the check of Recover on request of the operator, for an attempt that waits
// for the human because the stop of its call was not confirmed, and for one whose call is
// still unconfirmed. When the executor confirms the stop, it frees the slot, the label leaves
// the issue, the attempt returns from needs-human to the stage it came from, and the next Step
// continues the work as a continuation of the interrupted call. When the stop is not
// confirmed, the attempt stays in needs-human and the cause of the call gets the text of the
// check. ErrNoInterruptedCall means the attempt has no call to check.
func (d *Dispatcher) Recheck(ctx context.Context, taskID int64) (Result, error) {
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
	return d.settled(ctx, attempt, call)
}

// unsettled returns the call of the attempt the journal does not tell the end of. check says
// the executor still has to confirm its stop. Without check the executor confirmed the stop by
// an earlier check that failed before it saved its decision: the call is the last one of its
// role that started after the last entry of the journal and got no entry. A call without a
// confirmed stop is looked for in every stage; a confirmed one only where the dispatcher
// issues the role of the stage, since the reviewer without an entry is checked with its
// verdict. A call of ID 0 means the attempt has none.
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
		return store.Call{}, false, nil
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
	case errors.Is(err, store.ErrCallActive), errors.Is(err, store.ErrNoContainer):
		return d.stopUnconfirmed(ctx, attempt, call, err)
	case errors.Is(err, store.ErrRoleRunning):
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
	return d.settled(ctx, attempt, saved)
}

// settled decides what becomes of the attempt whose call is confirmed stopped. The decision is
// taken for the stage the attempt stands in, or for the one it came to the human from, where
// its interrupted call already has its entry. Every request to GitHub is made before the
// attempt changes: an attempt that waits for the human gets the label off the issue only once
// nothing else can fail, right before its entries.
func (d *Dispatcher) settled(ctx context.Context, attempt store.Attempt, call store.Call) (Result, error) {
	from, recorded := attempt.Stage, false
	if from == store.StageNeedsHuman {
		former, err := d.formerStage(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		from, recorded = former, true
	}
	switch from {
	case store.StageDeveloping:
		return d.recoveredDeveloping(ctx, attempt, call, recorded)
	case store.StageRework:
		return d.recoveredRework(ctx, attempt, call, recorded)
	case store.StageReviewing:
		return d.recoveredReviewing(ctx, attempt, call, recorded)
	}
	return Result{}, fmt.Errorf("попытка %d: %w: вызов %d роли %s в стадии %q",
		attempt.ID, ErrNoInterruptedCall, call.ID, call.Role, from)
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
	if err := d.github.AddLabels(ctx, d.config.Repo, task.Number, []string{store.LabelNeedsHuman}); err != nil {
		return Result{}, fmt.Errorf("переход к ожиданию человека не сохранён, задача %d: %w", task.ID, err)
	}
	if _, err := d.store.ToHuman(ctx, attempt.ID, call.ID, cause); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageNeedsHuman, Reason: cause, SHA: attempt.SHA}, nil
}

// recoveredDeveloping settles the interrupted first call of the developer: GitHub names the
// pull request of the branch of the task, and the attempt waits for its checks or for the
// pull request itself.
func (d *Dispatcher) recoveredDeveloping(ctx context.Context, attempt store.Attempt, call store.Call, recorded bool) (Result, error) {
	pull, err := d.github.PullRequestByHead(ctx, d.config.Repo, d.config.Branch, d.config.Base)
	if err != nil && !errors.Is(err, github.ErrNotFound) {
		return Result{}, err
	}
	const cause = "вызов developer первой выдачи прерван перезапуском КМ: остановка подтверждена сверкой"
	if err := d.returning(ctx, attempt, recorded); err != nil {
		return Result{}, err
	}
	if err := d.interrupted(ctx, attempt.ID, call, recorded, cause); err != nil {
		return Result{}, err
	}
	if errors.Is(err, github.ErrNotFound) {
		reason := "вызов developer прерван перезапуском КМ, PR с веткой " + d.config.Branch + " в " + d.config.Base + " не найден"
		if _, err := d.setStage(ctx, attempt, store.StageWaitingPR, reason, call); err != nil {
			return Result{}, err
		}
		return Result{Stage: store.StageWaitingPR, Reason: reason, SHA: attempt.SHA}, nil
	}
	return d.pullOpened(ctx, attempt, pull, call)
}

// recoveredRework settles the interrupted call of a rework. GitHub names the HEAD of the pull
// request: a HEAD that moved to the fix the developer pushed starts the checks of the new
// commit without a second issue of the rework, the same HEAD keeps the rework with its
// remarks, and the next step continues the interrupted call in the same branch, pull request
// and session. The entry about the interruption counts as the issue of the rework.
func (d *Dispatcher) recoveredRework(ctx context.Context, attempt store.Attempt, call store.Call, recorded bool) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return Result{}, err
	}
	// A call that continues an interrupted rework is no new issue: the rework stays counted once,
	// however many times the restart cuts the continuation off.
	continues := false
	if !recorded {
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
	if !recorded && !continues {
		reworks++
	}
	what := fmt.Sprintf("вызов доработки %d developer прерван", reworks)
	if continues {
		what = fmt.Sprintf("продолжение доработки %d (вызов %d) прервано", reworks, call.ID)
	}
	cause := what + " перезапуском КМ: остановка подтверждена сверкой"
	if current.HeadSHA == attempt.SHA {
		cause = what + fmt.Sprintf(" перезапуском КМ: остановка вызова %d подтверждена сверкой, "+
			"HEAD PR не изменился, продолжится в той же ветке, PR и сессии", call.ID)
	}
	if err := d.returning(ctx, attempt, recorded); err != nil {
		return Result{}, err
	}
	if err := d.interrupted(ctx, attempt.ID, call, recorded, cause); err != nil {
		return Result{}, err
	}
	if current.HeadSHA != attempt.SHA {
		return d.newCycle(ctx, attempt, current, call)
	}
	if recorded {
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
func (d *Dispatcher) recoveredReviewing(ctx context.Context, attempt store.Attempt, call store.Call, recorded bool) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.currentPull(ctx, pull)
	if err != nil {
		return Result{}, err
	}
	const cause = "вызов reviewer прерван перезапуском КМ: остановка подтверждена сверкой"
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
	if err := d.returning(ctx, attempt, recorded); err != nil {
		return Result{}, err
	}
	if err := d.interrupted(ctx, attempt.ID, call, recorded, cause); err != nil {
		return Result{}, err
	}
	if moved {
		return d.newCycle(ctx, attempt, current, call)
	}
	if check.reason == "" {
		return d.applyVerdict(ctx, attempt, pull, call, check)
	}
	return d.reviewWait(ctx, attempt, fmt.Sprintf("вызов reviewer прерван перезапуском КМ, вердикта нет: %s", check.reason))
}

// reviewWait keeps the attempt waiting for the start of a new call of the reviewer on the
// current HEAD: the stage reviewing follows the start itself. Without a free slot the reason
// says so.
func (d *Dispatcher) reviewWait(ctx context.Context, attempt store.Attempt, lead string) (Result, error) {
	free, err := d.store.FreeSlot(ctx, d.config.Slots)
	if err != nil {
		return Result{}, err
	}
	reason := lead + "; reviewer будет запущен заново"
	if !free {
		reason = NoSlot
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
// wait for the human. It is called once every request to GitHub is made: while the label stays,
// the attempt stays in needs-human, and a later Recheck ends the return.
func (d *Dispatcher) returning(ctx context.Context, attempt store.Attempt, recorded bool) error {
	if !recorded {
		return nil
	}
	return d.unlabel(ctx, attempt)
}

// unlabel takes the label of the human off the issue of the task.
func (d *Dispatcher) unlabel(ctx context.Context, attempt store.Attempt) error {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return err
	}
	if err := d.github.RemoveLabels(ctx, d.config.Repo, task.Number, []string{store.LabelNeedsHuman}); err != nil {
		return fmt.Errorf("возврат из ожидания человека не сохранён, задача %d: %w", task.ID, err)
	}
	return nil
}
