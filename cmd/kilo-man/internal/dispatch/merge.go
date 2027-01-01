package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Leads of the reason of the attempt in the reviewed stage after a merge step that did not
// merge: the admission held the merge and nothing was sent, GitHub refused the request, or the
// request was sent and its outcome is not known, so the pull request is read before the next
// request.
const (
	MergeHeld    = "мерж удержан"
	MergeRefused = "запрос мержа отклонён"
	MergeUnknown = "запрос мержа отправлен, результат неизвестен"
)

// TargetCIWait is the lead of the reason of the wait for the checks of the push to the working
// branch: the branch and the commit of the merge follow it.
const TargetCIWait = "Ожидание CI в "

// TargetCIFailed is the lead of the reason of the wait for the human when the checks of the
// push to the working branch did not pass on the commit of the merge.
const TargetCIFailed = "CI целевой ветки на "

// TargetCIClosed is the lead of the reason of the wait for the human when the issue of the task
// turned out closed before the checks of the push to the working branch passed.
const TargetCIClosed = "issue закрыта до подтверждения результата"

// PullClosedOutside is the lead of the reason of an attempt that ended without success because
// the pull request of the task was closed outside the service and was not merged. The panel
// reads the source of such an end by this lead.
const PullClosedOutside = "PR закрыт без вливания"

// IssueClosedOutside is the lead of the reason of an attempt that ended without success because
// the issue of the task was closed outside the service before the service confirmed a result. The
// panel reads the source of such an end by this lead.
const IssueClosedOutside = "issue закрыта вне службы"

// ErrNotReviewed means a merge step was asked for an attempt that does not wait for the merge.
var ErrNotReviewed = errors.New("мерж запрашивается после ревью или в ожидании CI целевой ветки")

// MergeResult is where the attempt stands after a merge step: the stage, the reason and the
// HEAD of the pull request as after every step; Merge, the commit GitHub named as the result
// of the merge, empty until the merge is confirmed; and the decision of the admission the step
// was based on, nil when the step made no admission.
type MergeResult struct {
	Result
	Merge     string    `json:"merge"`
	Admission *Decision `json:"admission,omitempty"`
}

// Merge performs one merge step of the attempt. An attempt in the reviewed stage is admitted
// for the current HEAD of its pull request first: a held decision sends nothing and names the
// reasons, an admitted one asks GitHub to merge the pull request with the expected HEAD. By the
// policy of the project the step also asks for an approval of the owner it lacks — of the HEAD
// of the pull request (human.pr) or of the changes of its gates (human.protected) —: the attempt
// then goes to the human with a notice and waits, and Step reads the answer; a change of the
// gates the coordinator refuses (human.protected = false) ends the attempt without success, and
// a new commit of the pull request starts the checks of the new cycle instead of the merge. A
// pull request that is closed and not merged, and an issue of the task that is closed before the
// service confirmed a result, end the attempt without success by themselves: nobody is asked,
// whatever human.exception says. A merged pull request gives the commit of the merge M, an entry
// of the journal with it and the stage target-ci, and the step goes on with the first
// observation of the checks of the push to the working branch on M. A refusal keeps the attempt
// in reviewed with the cause, and the next step repeats the admission and the request. An
// outcome that is not known is journalled as such, and the next step reads the pull request
// before anything is asked again: a merged one gives M without a second request, an open one is
// admitted and asked again. An attempt in target-ci only observes the checks: a success
// confirms the result and goes on with the closing of the issue of the task in the same step
// (closing), a failure is an exception of the task, a cancelled run keeps the wait. An attempt
// in closing steps the closing once more. The stages needs-human, unsuccessful and done return
// the saved state; any other stage is ErrNotReviewed. A step that fails leaves the attempt where
// it stood; a failure because GitHub is unavailable is repeated with a limit, and at the limit
// the attempt goes the way of an exception.
func (d *Dispatcher) Merge(ctx context.Context, taskID int64) (MergeResult, error) {
	var merged MergeResult
	result, err := d.retried(ctx, taskID, func() (Result, error) {
		var err error
		merged, err = d.merge(ctx, taskID)
		return merged.Result, err
	})
	switch {
	case err != nil:
		return MergeResult{}, err
	case result != merged.Result:
		// The repeats of the failure ran out: the attempt ended without success instead.
		return MergeResult{Result: result}, nil
	}
	return merged, nil
}

// merge is Merge without the repeats of its failure.
func (d *Dispatcher) merge(ctx context.Context, taskID int64) (MergeResult, error) {
	attempt, err := d.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return MergeResult{}, err
	}
	switch attempt.Stage {
	case store.StageTargetCI:
		return d.targetCI(ctx, attempt, nil)
	case store.StageClosing:
		return d.closing(ctx, attempt, nil)
	case store.StageReviewed:
		return d.mergePull(ctx, attempt)
	case store.StageNeedsHuman, store.StageUnsuccessful, store.StageDone:
		return MergeResult{Result: Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA},
			Merge: attempt.MergeSHA}, nil
	}
	return MergeResult{}, fmt.Errorf("попытка %d: %w: попытка в стадии %q", attempt.ID, ErrNotReviewed, attempt.Stage)
}

// MergeConfig is what the merge steps of the tasks read from the target project.
type MergeConfig struct {
	Repo     string            // GitHub owner/name of the target project
	Base     string            // working branch of the target project, the base of the pull request
	Checks   []github.Required // required checks with their sources
	Reviewer string            // GitHub account that publishes the verdicts of the reviewer
	Allowed  []string          // paths a pull request may change: a file or a directory with its content
	Method   string            // merge, squash or rebase; the merge commit by default

	// RetryPause is how long the dispatcher waits before it repeats a merge step that failed
	// because GitHub was unavailable — at once when zero —, and Exception is what the policy of
	// the registered project says of an exception of the task and of the approvals of the merge
	// (human.pr, human.protected), nil without a policy.
	RetryPause time.Duration
	Exception  *Exception
}

// NewMerger returns the dispatcher for the merge steps of the tasks of the store: the admission
// of the merge, the request and the wait for the checks of the push to the working branch. It
// needs neither the executor nor the parameters of the calls of the roles, so Step, Recover
// and Recheck are not for the dispatcher it returns.
func NewMerger(st *store.Store, gh GitHub, config MergeConfig) (*Dispatcher, error) {
	switch {
	case config.RetryPause < 0:
		return nil, fmt.Errorf("%w: пауза повтора не может быть отрицательной, получен %s", ErrInvalid, config.RetryPause)
	case config.Exception != nil && config.Exception.Version == "":
		return nil, fmt.Errorf("%w: с политикой ТП нужна её версия", ErrInvalid)
	case config.Exception != nil && config.Exception.Deciders == nil:
		return nil, fmt.Errorf("%w: с политикой ТП нужно, кто решает за проект", ErrInvalid)
	}
	admit, err := NewAdmission(st, gh, AdmissionConfig{Repo: config.Repo, Base: config.Base,
		Checks: config.Checks, Allowed: config.Allowed, Reviewer: config.Reviewer, Gates: gateRule(config.Exception)})
	if err != nil {
		return nil, err
	}
	method, err := github.NormalizeMergeMethod(config.Method)
	if err != nil {
		return nil, fmt.Errorf("%w: метод мержа должен быть одним из %s, %s или %s",
			ErrInvalid, github.MergeCommit, github.MergeSquash, github.MergeRebase)
	}
	return &Dispatcher{store: st, github: gh, admit: admit, now: time.Now,
		config: Config{Repo: config.Repo, Base: config.Base, Checks: config.Checks, MergeMethod: method,
			Retries: DefaultRetries, RetryPause: config.RetryPause, Exception: config.Exception}}, nil
}

// WithExecutor gives the dispatcher of the merge steps the executor of the roles: with it the
// dispatcher updates the branch of the task when the working branch moved — by itself under
// agent.branch_autoupdate or by the answer of the owner —, and without it such an update cannot
// be made, and the attempt waits for the human with the cause. No call of a role is asked of the
// executor here.
func (d *Dispatcher) WithExecutor(roles Roles) *Dispatcher {
	d.roles = roles
	return d
}

// mergePull is the merge step of an attempt in the reviewed stage. GitHub is read before
// anything is asked for: a pull request that is merged already — the former request ended
// without a usable answer, or the coordinator stopped before its record — is not asked again.
// A pull request closed without the merge, and an issue of the task closed before the result,
// end the attempt without success before the admission judges anything. A new commit of the pull
// request starts the checks of the new cycle: nothing of the commit the reviewer passed covers
// it. A pull request closed without the merge, and an issue of the task closed before the result,
// end the attempt without success before the admission judges anything, and an issue closed as
// not planned ends it as cancelled (judgeOutside). Then the admission decides, and the policy of the project says of what it names: a change
// of the gates the coordinator refuses by human.protected = false ends the attempt without
// success; an approval of the owner that is missing — of the gates or of the pull request — is
// asked for while nothing else holds the merge, otherwise the hold names every reason. A
// standing approval is checked against the commit and the version of the policy by the
// admission before the request leaves.
func (d *Dispatcher) mergePull(ctx context.Context, attempt store.Attempt) (MergeResult, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return MergeResult{}, err
	}
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return MergeResult{}, err
	}
	if current.Merged {
		if current.HeadSHA != attempt.SHA {
			// Somebody merged another commit than the one the reviewer passed: the result in
			// the working branch does not confirm the review of the attempt.
			done, err := d.needsHuman(ctx, attempt, store.Call{}, fmt.Sprintf("PR #%d слит с HEAD %s, а проверен и допущен %s: "+
				"результат в %s не подтверждает ревью", pull.Number, current.HeadSHA, attempt.SHA, d.config.Base))
			return MergeResult{Result: done}, err
		}
		if current.MergeSHA == "" {
			return MergeResult{}, fmt.Errorf("PR %s#%d слит, но GitHub не назвал коммит результата: %w",
				pull.Repo, pull.Number, github.ErrMergeUnknown)
		}
		return d.merged(ctx, attempt, pull, current.MergeSHA, nil)
	}
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return MergeResult{}, err
	}
	// A pull request closed without the merge, and an issue closed before any result, end the
	// attempt before the admission judges anything — as every step ends it (judgeOutside); a
	// merged one is read above, and a task cancelled by hand ends as cancelled.
	ended, err := d.judgeOutside(ctx, attempt, task, pull, current, true)
	if err != nil || ended.Stage != "" {
		return MergeResult{Result: ended}, err
	}
	if current.HeadSHA != attempt.SHA {
		result, err := d.newCycle(ctx, attempt, current, store.Call{})
		return MergeResult{Result: result}, err
	}
	decision, err := d.Admit(ctx, attempt.TaskID)
	if err != nil {
		return MergeResult{}, err
	}
	if len(decision.Refused) > 0 {
		// human.protected = false: the change of the gates is not among the operations the policy
		// lists, and the coordinator rejects it: the pull request is not merged.
		done, err := d.unsuccessful(ctx, attempt, store.Call{}, strings.Join(decision.Reasons, "; ")+
			d.config.Exception.DecidedBy(policy.FlagProtected))
		return MergeResult{Result: done, Admission: &decision}, err
	}
	kind, err := d.approvalWaiting(ctx, attempt.ID, decision)
	if err != nil {
		return MergeResult{}, err
	}
	if kind != "" && !decision.besideTheGates() {
		return d.askApproval(ctx, attempt, pull, kind, decision)
	}
	if !decision.Admitted {
		if d.config.Exception != nil && decision.Hold != "" && len(decision.Reasons) == 1 &&
			len(decision.Gates)+len(decision.Refused) == 0 {
			if decision.Hold == BaseMovedKind && d.config.Exception.AutoUpdate {
				// agent.branch_autoupdate = true: the coordinator merges the working branch into
				// the branch of the task and pushes it by itself; the new commit passes the checks
				// and the review anew. When it cannot, the attempt goes to the human with the cause.
				updated, err := d.updateBranch(ctx, attempt, pull)
				return MergeResult{Result: updated, Admission: &decision}, err
			}
			// Nothing but a hold that waits for nobody by itself keeps the merge — the working
			// branch moved, the body of the issue changed —: the owner is asked, with the label
			// and the notice, in the manual and in the automatic mode alike.
			return d.askApproval(ctx, attempt, pull, decision.Hold, decision)
		}
		return d.mergeHeld(ctx, attempt, decision)
	}
	merge, err := d.github.Merge(ctx, pull.Repo, pull.Number, decision.Expected, d.config.MergeMethod)
	switch {
	case err == nil:
		return d.merged(ctx, attempt, pull, merge, &decision)
	case errors.Is(err, github.ErrMergeRefused), errors.Is(err, github.ErrMergeUnknown):
		outcome := MergeRefused
		if errors.Is(err, github.ErrMergeUnknown) {
			outcome = MergeUnknown
		}
		done, kept := d.mergeKept(ctx, attempt, decision.Expected, outcome, err)
		if kept == nil {
			done.Admission = &decision
		}
		return done, kept
	}
	return MergeResult{}, err
}

// merged saves the commit of the merge with the stage target-ci and observes the checks of the
// push to the working branch on it, so one step merges and starts the wait. When the policy of
// the project turns human.pr off, the coordinator merged by its rule, and the reason names the
// decision with the file the flag comes from — as change 003, section 4, says of the first row.
func (d *Dispatcher) merged(ctx context.Context, attempt store.Attempt, pull store.PullRequest, merge string,
	decision *Decision) (MergeResult, error) {
	reason := fmt.Sprintf("%s%s на %s: PR #%d слит с HEAD %s", TargetCIWait, d.config.Base, merge, pull.Number, attempt.SHA) +
		d.mergeDecision()
	if _, err := d.store.Merged(ctx, attempt.ID, merge, store.StageTargetCI, reason, attempt.SHA); err != nil {
		return MergeResult{}, err
	}
	attempt.Stage, attempt.Reason, attempt.MergeSHA = store.StageTargetCI, reason, merge
	return d.targetCI(ctx, attempt, decision)
}

// mergeKept journals the outcome of a request that did not merge and keeps the attempt in the
// reviewed stage with the cause.
func (d *Dispatcher) mergeKept(ctx context.Context, attempt store.Attempt, expected, outcome string, cause error) (MergeResult, error) {
	reason := fmt.Sprintf("%s (ожидаемый HEAD %s): %v", outcome, expected, cause)
	if _, err := d.setStage(ctx, attempt, store.StageReviewed, reason, store.Call{}); err != nil {
		return MergeResult{}, err
	}
	return MergeResult{Result: Result{Stage: store.StageReviewed, Reason: reason, SHA: attempt.SHA}}, nil
}

// mergeHeld keeps the attempt in the reviewed stage with the reasons of the admission: nothing
// is sent to GitHub. The entry is written when the reasons changed, so a repeated step that
// meets the same hold does not repeat the entry.
func (d *Dispatcher) mergeHeld(ctx context.Context, attempt store.Attempt, decision Decision) (MergeResult, error) {
	reason := MergeHeld + ": " + strings.Join(decision.Reasons, "; ")
	if attempt.Reason != reason {
		if _, err := d.setStage(ctx, attempt, store.StageReviewed, reason, store.Call{}); err != nil {
			return MergeResult{}, err
		}
	}
	return MergeResult{Result: Result{Stage: store.StageReviewed, Reason: reason, SHA: attempt.SHA},
		Admission: &decision}, nil
}

// closedUnmerged says GitHub shows the pull request closed and not merged: it was closed outside
// the service — the service closes no pull request —, by hand. A merged one is closed as well
// and is no closing: the caller tells them apart by Merged first.
func closedUnmerged(pull github.PullRequest) bool {
	return pull.State == github.IssueStateClosed && !pull.Merged
}

// pullClosedOutside is the reason of the attempt that ends because the pull request of the task
// was closed outside the service and was not merged: it names the pull request, the branch it
// was not merged into and the HEAD GitHub keeps for it. current is the pull request as GitHub
// answers it now.
func pullClosedOutside(pull store.PullRequest, current github.PullRequest, base string) string {
	return fmt.Sprintf("%s: PR #%d закрыт вне службы и не слит в %s (HEAD %s)", PullClosedOutside, pull.Number, base,
		current.HeadSHA)
}

// issueClosedOutside is the reason of the attempt that ends because the issue of the task was
// closed outside the service before the service confirmed a result. The reason names the issue
// with the cause GitHub gives for its closing and, when pull is positive, the pull request of the
// task beside it as the one that stays unmerged.
func issueClosedOutside(task store.Task, issue github.Issue, pull int) string {
	how := "закрыта"
	switch issue.StateReason {
	case github.IssueCompleted:
		how = "закрыта как выполненная (completed)"
	case github.IssueNotPlanned:
		how = "закрыта как отменённая (not planned)"
	}
	reason := fmt.Sprintf("%s: issue #%d %s без результата службы", IssueClosedOutside, task.Number, how)
	if pull > 0 {
		reason += fmt.Sprintf("; PR #%d не слит", pull)
	}
	return reason
}

// closedOutside ends the attempt without success when the task was given up outside the
// service: its pull request is closed and not merged, or its issue is closed before the service
// confirmed a result. It runs before anything else in every step of an attempt before the merge
// — while the developer, the checks, the reviewer or a decision of the owner are waited for, a
// running call included (step, recover) —, so the next step after the closing ends the attempt
// whatever it was about to do: no new cycle starts on a HEAD pushed before the closing, and no
// question is asked anew. Nobody is asked and no flag of the policy is read: the owner decided
// by closing. An issue closed as not planned cancels the task, whatever became of its pull
// request: the attempt ends as cancelled, with the lead of the reason the panel knows
// (cancelled). An attempt past the merge — the commit of the merge is recorded, or GitHub shows
// the pull request merged — is never closed this way: from the merge on, a closed issue is the
// way of the stages target-ci, closing and the wait for it, and so is any stage past the merge;
// one exception is an attempt that waits for the human or ended without success with no commit
// of the merge saved — for those a pull request merged by hand is the way to the completion of
// the task by the records of GitHub (completedOutside), and the attempt that ended is read
// again for it alone: nothing else ends it a second time. An answer that does not come — GitHub
// unreachable or refusing, or showing no such object — proves nothing: the attempt stands and
// the step goes on, and its own reads of GitHub fail as they did; a step that needs no GitHub,
// such as one that reports a running call, does not begin to fail for it. The result is zero
// when nothing ended.
func (d *Dispatcher) closedOutside(ctx context.Context, attempt store.Attempt) (Result, error) {
	switch attempt.Stage {
	case store.StageDeveloping, store.StageWaitingPR, store.StageWaitingPRCI, store.StageWaitingReview,
		store.StageReviewing, store.StageRework, store.StageReviewed, store.StageNeedsHuman, store.StageUnsuccessful:
	default:
		return Result{}, nil
	}
	if attempt.MergeSHA != "" {
		return Result{}, nil
	}
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	saved, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	var current github.PullRequest
	if err == nil {
		if current, err = d.github.PullRequestState(ctx, saved.Repo, saved.Number); err != nil {
			// GitHub did not answer about the pull request: nothing is concluded of it.
			current = github.PullRequest{}
		}
	}
	return d.judgeOutside(ctx, attempt, task, saved, current, false)
}

// judgeOutside decides by the state of the pull request of the attempt — current, as GitHub
// answers it now; zero when the service saw no pull request or GitHub did not answer — and by
// the state of the issue of the task what a closing outside the service means for the attempt
// before the merge: a merged pull request completes or cancels an attempt that waits for the
// human or ended without success (completedOutside) and means nothing to any other stage; an
// issue closed as not planned cancels the task, whatever became of its pull request; a pull
// request closed without the merge, and an issue closed before any result, end the attempt
// without success — unless it ended already, then nothing more is concluded of them. The result
// is zero when nothing ended. With strict, an answer of GitHub about the issue that does not
// come is the error of the caller — the merge step asks before it merges —; without it,
// nothing is concluded, as closedOutside says.
func (d *Dispatcher) judgeOutside(ctx context.Context, attempt store.Attempt, task store.Task, saved store.PullRequest,
	current github.PullRequest, strict bool) (Result, error) {
	stopped := attempt.Stage == store.StageUnsuccessful
	if stopped && strings.HasPrefix(attempt.Reason, TaskCancelled+":") {
		// The attempt ended as cancelled already: nothing changes it.
		return Result{}, nil
	}
	if current.Merged {
		if !stopped && attempt.Stage != store.StageNeedsHuman {
			return Result{}, nil
		}
		return d.completedOutside(ctx, attempt, task, saved, current)
	}
	issue, err := d.github.IssueState(ctx, d.config.Repo, task.Number)
	if err != nil {
		if strict {
			return Result{}, err
		}
		return Result{}, nil
	}
	if issue.State == github.IssueStateClosed && issue.StateReason == github.IssueNotPlanned {
		// The task was cancelled by hand — whatever became of its pull request.
		return d.cancelled(ctx, attempt, task, issue, saved, current)
	}
	if stopped {
		// The attempt ended already, by the closing of its pull request or by a decision: a
		// closed issue without the merge confirms nothing.
		return Result{}, nil
	}
	if saved.Number > 0 && closedUnmerged(current) {
		// Closed outside the service and not merged — the task was given up by hand: nothing is
		// left to merge, and nobody is asked, whatever human.exception says.
		return d.unsuccessful(ctx, attempt, store.Call{}, pullClosedOutside(saved, current, d.config.Base))
	}
	if issue.State != github.IssueStateClosed {
		return Result{}, nil
	}
	// The issue of the task is closed before any result: the task is no longer led, whether
	// its pull request stands open or not.
	return d.unsuccessful(ctx, attempt, store.Call{}, issueClosedOutside(task, issue, saved.Number))
}

// targetCI observes the required checks of the push to the working branch on the commit of the
// merge M. Checks that are missing, queued, running or cancelled keep the wait, since a new
// run decides; a success confirms the result and goes on with the closing of the issue of the
// task (resultConfirmed); a failure sends the attempt to the human, since the next issue waits
// for the result of this one in the working branch. An issue closed while the checks do not
// pass yet was closed too early, and goes to the human as well.
func (d *Dispatcher) targetCI(ctx context.Context, attempt store.Attempt, decision *Decision) (MergeResult, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return MergeResult{}, err
	}
	key := github.CIKey{Repo: pull.Repo, Branch: d.config.Base, Event: github.EventPush, SHA: attempt.MergeSHA}
	ci, err := d.github.RequiredChecks(ctx, key, d.config.Checks)
	if err != nil {
		return MergeResult{}, err
	}
	detail, err := json.Marshal(ci.Checks)
	if err != nil {
		return MergeResult{}, fmt.Errorf("CI %s: не удалось собрать проверки: %w", attempt.MergeSHA, err)
	}
	if err := d.store.SaveCheck(ctx, store.Check{AttemptID: attempt.ID, Number: pull.Number, Repo: pull.Repo,
		Branch: d.config.Base, Event: github.EventPush, SHA: attempt.MergeSHA, State: ci.State,
		Detail: string(detail)}); err != nil {
		return MergeResult{}, err
	}
	done := MergeResult{Result: Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA},
		Merge: attempt.MergeSHA, Admission: decision}
	if failed := failedChecks(ci); len(failed) > 0 {
		reason := fmt.Sprintf("%s%s не прошёл: %s", TargetCIFailed, attempt.MergeSHA, strings.Join(failed, "; "))
		done.Result, err = d.needsHuman(ctx, attempt, store.Call{}, reason)
		return done, err
	}
	if ci.State == github.CISuccess {
		return d.resultConfirmed(ctx, attempt, ci, decision)
	}
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return MergeResult{}, err
	}
	// An issue closed while the result does not stand yet was closed too early — by a reference
	// of closing at the merge, or by a human by hand: the task is not complete before the result
	// is confirmed, so the closing goes to the human now, not when the checks complete.
	issue, err := d.github.Issue(ctx, d.config.Repo, task.Number)
	if err != nil {
		return MergeResult{}, err
	}
	if issue.State == github.IssueStateClosed {
		reason := fmt.Sprintf("%s: issue #%d закрыта, а %s%s на %s ещё не успешен; откройте issue и закройте её после "+
			"результата либо прекратите задачу", TargetCIClosed, task.Number, TargetCIWait, d.config.Base, attempt.MergeSHA)
		done.Result, err = d.needsHuman(ctx, attempt, store.Call{}, reason)
		return done, err
	}
	var open []string
	for _, check := range ci.Checks {
		switch {
		case check.State == github.CISuccess:
		case check.Conclusion == github.ConclusionCancelled:
			// A cancelled run neither passed nor failed: a new run decides, the wait is kept.
			open = append(open, check.Name+": запуск отменён")
		default:
			open = append(open, check.Name+": "+checkDetail(check))
		}
	}
	done.Reason = fmt.Sprintf("%s%s на %s: обязательный CI идёт, ещё не запущен или отменён: %s",
		TargetCIWait, d.config.Base, attempt.MergeSHA, strings.Join(open, "; ")) + d.mergeDecision()
	return done, nil
}

// mergeDecision is the tail of the reason of an attempt the coordinator merged by the rule of
// the policy — human.pr is off —: the decision with the file the flag comes from. Empty when the
// owner approved the merge or when there is no policy, as in M1: then the coordinator decided
// nothing about the merge.
func (d *Dispatcher) mergeDecision() string {
	if d.config.Exception == nil || !d.config.Exception.AutoMerge {
		return ""
	}
	return d.config.Exception.DecidedBy(policy.FlagPR)
}
