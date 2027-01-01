package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// CompletedByCoordinator is the lead of the reason of an attempt that ended done outside the
// service: the coordinator merged the pull request of the task by hand, the required checks
// passed on the commit of the merge and the issue was closed as completed, and the service
// completed the attempt by these records. The panel reads the status of such an end by this lead.
const CompletedByCoordinator = "завершено координатором"

// TaskCancelled is the lead of the reason of an attempt that ended because the task was
// cancelled outside the service: the issue of the task is closed as not planned, whatever became
// of its pull request. The panel reads the status of such an end by this lead.
const TaskCancelled = "задача отменена"

// completedOutside completes an attempt whose task was completed outside the service — the
// coordinator merged the pull request by hand —, or cancels one whose issue was closed as not
// planned. It runs for an attempt that waits for the human or ended without success, before the
// merge was recorded, when GitHub shows its pull request merged: the way of the stages
// target-ci and closing is not open to such an attempt — no request of the merge was made and
// no commit of the merge was saved —, so the task is completed by the records GitHub keeps.
// Nothing is concluded without all of them: the issue of the task has to be closed — as not
// planned the task was cancelled and the attempt ends as cancelled (cancelled) —, the commit of
// the merge GitHub names has to still stand in the working branch — the branch is the commit or
// descends from it, and no commit after it reverts it: a result that was taken back confirms
// nothing —, the required checks of the push to the working branch have to have passed on that
// commit, and the history of the issue has to name the closing — its last event of closing or
// reopening — by an account that may close it, as the closing of the issue confirms a task
// (closingDeciders). The moment of the closing against the moment of the merge is not judged:
// the coordinator closes the issue by hand before or after the merge alike. While any record is
// missing the attempt stands where it stood, and the next step reads GitHub anew; an answer
// that does not come proves nothing, as in closedOutside. The result is zero when nothing ended.
func (d *Dispatcher) completedOutside(ctx context.Context, attempt store.Attempt, task store.Task,
	saved store.PullRequest, current github.PullRequest) (Result, error) {
	issue, err := d.github.IssueState(ctx, d.config.Repo, task.Number)
	if err != nil || issue.State != github.IssueStateClosed {
		return Result{}, nil
	}
	if issue.StateReason == github.IssueNotPlanned {
		return d.cancelled(ctx, attempt, task, issue, saved, current)
	}
	if current.MergeSHA == "" {
		return Result{}, nil
	}
	compared, err := d.github.Compare(ctx, d.config.Repo, current.MergeSHA, d.config.Base)
	if err != nil || !compared.Stands(current.MergeSHA) {
		return Result{}, nil
	}
	key := github.CIKey{Repo: saved.Repo, Branch: d.config.Base, Event: github.EventPush, SHA: current.MergeSHA}
	ci, err := d.github.RequiredChecks(ctx, key, d.config.Checks)
	if err != nil || ci.State != github.CISuccess {
		return Result{}, nil
	}
	events, err := d.github.IssueEvents(ctx, d.config.Repo, task.Number)
	if err != nil {
		return Result{}, nil
	}
	closing := lastClosing(events)
	if closing == nil {
		return Result{}, nil
	}
	if deciders := d.closingDeciders(false); deciders != nil && !deciders(closing.Actor) {
		return Result{}, nil
	}
	return d.completedByCoordinator(ctx, attempt, task, saved, current, ci, *closing)
}

// completedByCoordinator ends the attempt as done by the records of GitHub: the observation of
// the checks of the commit of the merge is kept with the attempt, the result and the closing are
// recorded as the closing stage records them, every open notice of the attempt — the exception
// the owner never answered in a line, the approval of the merge the owner gave by merging — is
// resolved by the closing itself, every label of status leaves the issue (clearStatus), the
// journal gets the stage done with the commit of the merge, and the slot is free, as it is after
// an attempt that ended without success. A step cut off in between finds the same records and
// completes the task without asking anything.
func (d *Dispatcher) completedByCoordinator(ctx context.Context, attempt store.Attempt, task store.Task,
	saved store.PullRequest, current github.PullRequest, ci github.CI, closing github.Event) (Result, error) {
	merge := current.MergeSHA
	resultAt := d.now()
	if ci.CompletedAt != nil {
		resultAt = *ci.CompletedAt
	}
	detail, err := json.Marshal(ci.Checks)
	if err != nil {
		return Result{}, fmt.Errorf("CI %s: не удалось собрать проверки: %w", merge, err)
	}
	if err := d.store.SaveCheck(ctx, store.Check{AttemptID: attempt.ID, Number: saved.Number, Repo: saved.Repo,
		Branch: d.config.Base, Event: github.EventPush, SHA: merge, State: ci.State, Detail: string(detail)}); err != nil {
		return Result{}, err
	}
	if err := d.store.ResultConfirmed(ctx, attempt.ID, merge, resultAt); err != nil {
		return Result{}, err
	}
	if err := d.store.ClosingConfirmed(ctx, attempt.ID, closing.ID, closing.At, closing.Actor); err != nil {
		return Result{}, err
	}
	opened, err := d.store.AttemptNotices(ctx, attempt.ID, store.NoticeOpen)
	if err != nil {
		return Result{}, err
	}
	for _, n := range opened {
		if closing.Actor == "" {
			err = d.store.WithdrawNotice(ctx, n.ID)
		} else {
			// The closing is the answer of the owner: its record names the event in place of the
			// comment, with the issue as the discussion.
			_, err = d.store.ResolveNotice(ctx, n.ID, store.Answer{Action: notice.ActionApprove,
				Author: closing.Actor, CommentID: closing.ID, CommentURL: task.URL, At: closing.At})
		}
		if err != nil {
			return Result{}, err
		}
	}
	if err := d.clearStatus(ctx, attempt); err != nil {
		return Result{}, err
	}
	reason := fmt.Sprintf("%s: PR #%d слит вне службы с HEAD %s (коммит %s), обязательный CI в %s на %s успешен, "+
		"результат стоит в ветке; issue #%d закрыта как выполненная — событие %s в %s (учётная запись %s); "+
		"обращения закрыты, метки статуса сняты",
		CompletedByCoordinator, saved.Number, current.HeadSHA, merge, d.config.Base, merge, task.Number, closing.ID,
		closing.At.UTC().Format(time.RFC3339), closing.Actor)
	if _, err := d.store.Merged(ctx, attempt.ID, merge, store.StageDone, reason, attempt.SHA); err != nil {
		return Result{}, err
	}
	switch err := d.store.ReleaseSlot(ctx, attempt.ID); {
	case err == nil, errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrCallActive):
	default:
		return Result{}, err
	}
	// The count of the repeats of a failed action belongs to the attempt that ended without
	// success; nothing is left to repeat.
	if err := d.store.ClearRetry(ctx, attempt.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	return Result{Stage: store.StageDone, Reason: reason, SHA: attempt.SHA}, nil
}

// cancelled ends the attempt as cancelled by the closing of the issue of the task as not planned,
// the way an attempt ends without success — nothing is issued, the result is not confirmed, the
// tasks that need it wait —, with the reason of the cancellation: the panel shows the task as
// cancelled, not as ended without success. An attempt that ended as cancelled already stands as
// it is.
func (d *Dispatcher) cancelled(ctx context.Context, attempt store.Attempt, task store.Task, issue github.Issue,
	saved store.PullRequest, current github.PullRequest) (Result, error) {
	if attempt.Stage == store.StageUnsuccessful && strings.HasPrefix(attempt.Reason, TaskCancelled+":") {
		return Result{}, nil
	}
	return d.unsuccessful(ctx, attempt, store.Call{}, cancelledReason(task, saved, current))
}

// cancelledReason names the cancellation of the task: the issue closed as not planned and what
// became of its pull request when the service saw one.
func cancelledReason(task store.Task, saved store.PullRequest, current github.PullRequest) string {
	reason := fmt.Sprintf("%s: issue #%d закрыта как отменённая (not planned) вне службы", TaskCancelled, task.Number)
	if saved.Number > 0 {
		switch {
		case current.Merged:
			reason += fmt.Sprintf("; PR #%d слит вне службы", saved.Number)
		case closedUnmerged(current):
			reason += fmt.Sprintf("; PR #%d закрыт вне службы и не слит", saved.Number)
		default:
			reason += fmt.Sprintf("; PR #%d не слит", saved.Number)
		}
	}
	return reason
}

// lastClosing returns the last event of the closing or the reopening of the issue — what stands
// of its closing now —, nil when the history names none or the issue was opened again after the
// closing.
func lastClosing(events []github.Event) *github.Event {
	var last *github.Event
	for i := range events {
		if events[i].Kind == github.EventClosed || events[i].Kind == github.EventReopened {
			last = &events[i]
		}
	}
	if last != nil && last.Kind == github.EventClosed {
		return last
	}
	return nil
}
