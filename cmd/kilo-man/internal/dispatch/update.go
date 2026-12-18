package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// BranchUpdater is what the dispatcher asks of the executor of the roles, apart from Roles, to
// update the branch of the task when the working branch moved: merge the working branch into the
// branch of the task in its worktree, push the branch and name the commit it stands on. The
// executor of the runner satisfies it in the local mode; in the container mode the worktree is
// out of the reach of the coordinator, and the executor answers an error with runner.ErrNoWorktree.
type BranchUpdater interface {
	UpdateBranch(ctx context.Context, workspace store.Workspace, base string) (string, error)
}

// updateBranch merges the working branch into the branch of the task and pushes it through the
// executor, then starts the checks of the new commit: the next steps take it as the commit of a
// rework — the checks, a new review by the reviewer, and the admission with the merge after the
// PASS; a failed check or a FAIL sends the attempt to the rework. The push goes through Git of
// the executor: the adapter of GitHub is asked nothing here, so nothing can start a deploy. When
// the executor cannot update the branch — a conflict, uncommitted changes, a worktree out of its
// reach —, the attempt goes to the human with the cause (baseNotUpdated). A branch that already
// holds the working branch is not pushed: the hold was stale, and the admission judges anew.
func (d *Dispatcher) updateBranch(ctx context.Context, attempt store.Attempt, pull store.PullRequest) (Result, error) {
	workspace, err := d.store.Workspace(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	updater, ok := d.roles.(BranchUpdater)
	if !ok {
		return d.baseNotUpdated(ctx, attempt, pull, errors.New("исполнитель ролей не умеет обновлять ветку задачи"))
	}
	head, err := updater.UpdateBranch(ctx, workspace, "origin/"+d.config.Base)
	if err != nil {
		return d.baseNotUpdated(ctx, attempt, pull, err)
	}
	base, err := d.github.BranchHead(ctx, d.config.Repo, d.config.Base)
	if err != nil {
		return Result{}, err
	}
	// The pull request as the push left it: the executor named the commit of the branch it pushed.
	current := github.PullRequest{Number: pull.Number, HeadBranch: pull.HeadBranch, BaseBranch: pull.BaseBranch,
		HeadSHA: head, BaseSHA: base, URL: pull.URL}
	if head != attempt.SHA {
		return d.cycle(ctx, attempt, current, base, store.Call{})
	}
	// The branch already holds the working branch: nothing to merge, nothing to push.
	if err := d.pullSaved(ctx, attempt.ID, current, base); err != nil {
		return Result{}, err
	}
	reason := fmt.Sprintf("ветка %s уже содержит рабочую ветку %s (%s); допуск повторяется на HEAD %s", pull.HeadBranch,
		d.config.Base, base, head)
	if _, err := d.setStage(ctx, attempt, store.StageReviewed, reason, store.Call{}); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageReviewed, Reason: reason, SHA: head}, nil
}

// baseNotUpdated brings the attempt to the human with the cause why the branch of the task was
// not updated: the label, the notice of the kind base-moved with the cause as its reason and the
// stage of the wait. The same cause finds the same open notice; the approval of the owner makes
// the coordinator try again, and an owner who updates the branch by hand gets the checks of the
// new commit started by the next step, as for any new commit of the pull request.
func (d *Dispatcher) baseNotUpdated(ctx context.Context, attempt store.Attempt, pull store.PullRequest,
	cause error) (Result, error) {
	if d.config.Exception == nil {
		return Result{}, cause
	}
	asked, err := d.askApproval(ctx, attempt, pull, BaseMovedKind, Decision{Reasons: []string{
		"ветка задачи не обновлена: " + cause.Error()}})
	return asked.Result, err
}
