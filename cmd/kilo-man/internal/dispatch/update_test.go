package dispatch

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// UpdateBranch stands in for the executor that merges the working branch into the branch of the
// task and pushes it: the request is recorded, updateErr refuses it, and afterUpdate names the
// commit the branch stands on after the push.
func (f *fakeRoles) UpdateBranch(_ context.Context, workspace store.Workspace, base string) (string, error) {
	f.updates = append(f.updates, workspace.Branch+"<-"+base)
	if f.updateErr != nil {
		return "", f.updateErr
	}
	if f.afterUpdate == nil {
		return "", errors.New("исполнитель-заглушка не знает коммит после обновления ветки")
	}
	return f.afterUpdate(), nil
}

// updateTo makes the stand-in move the pull request of the fixture to commit, as the merge of the
// working branch into the branch of the task and its push do.
func (f *fixture) updateTo(commit string) {
	f.roles.afterUpdate = func() string {
		f.openPull(commit)
		return commit
	}
}

// autoUpdate turns agent.branch_autoupdate on for the fixture with the policy of a registered
// project.
func (f *fixture) autoUpdate() {
	f.config.Exception.AutoUpdate = true
	f.rebuild()
}

// passedOn publishes the verdict PASS of the reviewer on commit with the items, during its call,
// and gives the stand-in the output of that call.
func passedOn(f *fixture, commit, link string, items ...string) {
	f.t.Helper()
	block := verdictBlock(Pass, commit, items...)
	f.publishComment(link, "IC_"+strings.ToUpper(commit[:4]), reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, link)
}

// TestTheMovedBranchIsUpdatedByTheCoordinatorAndTheNewCommitIsCheckedAnew covers
// agent.branch_autoupdate = true: when the working branch moved after the PASS, the merge step
// makes the executor merge the working branch into the branch of the task and push it — nobody
// is asked, no label and no notice —, and the checks of the new commit start. The verdict of the
// former commit covers the new one not: the reviewer is called anew, and only its PASS brings
// the admission and the merge of the new commit.
func TestTheMovedBranchIsUpdatedByTheCoordinatorAndTheNewCommitIsCheckedAnew(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	f.autoUpdate()
	f.reviewedOn(headB, commentB, fixedOnB)
	calls := len(f.roles.commands)
	f.gh.branch = newBase
	f.updateTo(head(3))
	got := f.merge()
	if got.Stage != store.StageWaitingPRCI || got.SHA != head(3) || len(f.gh.merges) != 0 || len(f.gh.labeled) != 0 ||
		!reflect.DeepEqual(f.roles.updates, []string{branch + "<-origin/develop"}) {
		t.Fatalf("Merge() = %+v, запросы %+v, метки %+v, обновления %+v; want %s на новом коммите %s после одного обновления ветки, "+
			"без вопроса и без запроса мержа", got, f.gh.merges, f.gh.labeled, f.roles.updates, store.StageWaitingPRCI, head(3))
	}
	if notices := noticesOf(t, f); len(notices) != 0 {
		t.Errorf("обращения = %+v; want ни одного: КМ обновляет ветку сам", notices)
	}
	// The verdict on the former commit stands for that commit alone: the reviewer is called anew.
	if reviewed := f.step(); reviewed.Stage != store.StageReviewing || reviewed.SHA != head(3) {
		t.Fatalf("Step() = %+v; want %s на %s: новое ревью", reviewed, store.StageReviewing, head(3))
	}
	if len(f.roles.commands) != calls+1 || f.roles.commands[calls].Role != runner.RoleReviewer {
		t.Errorf("вызовов %d, want %d; want один новый вызов reviewer", len(f.roles.commands), calls+1)
	}
	// The open remark of the first round needs its evidence on the new commit as well.
	passedOn(f, head(3), prURL+"#issuecomment-97", commentA+"#1 | FIXED | тест TestSecond проходит на "+head(3))
	if reviewed := f.step(); reviewed.Stage != store.StageReviewed || reviewed.SHA != head(3) {
		t.Fatalf("Step() после PASS = %+v; want %s на %s", reviewed, store.StageReviewed, head(3))
	}
	if merged := f.merge(); !mergedOrClosing(merged) || len(f.gh.merges) != 1 || f.gh.merges[0].head != head(3) ||
		len(f.roles.updates) != 1 {
		t.Errorf("Merge() после PASS = %+v, запросы %+v, обновления %+v; want один запрос мержа нового коммита %s",
			merged, f.gh.merges, f.roles.updates, head(3))
	}
}

// TestAMovedBranchUpdatedThatFailsACheckOrTheReviewGoesToTheRework covers the update under
// agent.branch_autoupdate = true that ends badly: a failed check of the new commit, or the FAIL of
// the new review, sends the attempt to the rework as after the work of the developer, and no
// merge is asked for.
func TestAMovedBranchUpdatedThatFailsACheckOrTheReviewGoesToTheRework(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(f *fixture)
	}{
		{name: "check", fail: func(f *fixture) {
			f.setCI(head(3), github.Check{Name: "check", State: github.CIFailure})
		}},
		{name: "review", fail: func(f *fixture) {
			link := prURL + "#issuecomment-96"
			block := verdictBlock(Fail, head(3), remarkScenario)
			f.publishComment(link, "IC_96", reviewer, block, duringCall)
			f.roles.nextOutput = reviewerOutput(block, link)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(true, false)
			f.autoUpdate()
			f.reviewedOn(headB, commentB, fixedOnB)
			f.gh.branch = newBase
			f.updateTo(head(3))
			if got := f.merge(); got.Stage != store.StageWaitingPRCI {
				t.Fatalf("Merge() = %+v; want %s на новом коммите", got, store.StageWaitingPRCI)
			}
			tc.fail(f)
			if got := f.step(); got.Stage != store.StageRework || got.SHA != head(3) || len(f.gh.merges) != 0 {
				t.Fatalf("Step() = %+v, запросы %+v; want %s на %s без запроса мержа", got, f.gh.merges, store.StageRework, head(3))
			}
		})
	}
}

// TestABranchTheCoordinatorCannotUpdateWaitsForTheHumanWithTheCause covers the update the executor
// cannot do — the merge conflicts —: under agent.branch_autoupdate = true the attempt goes to the
// human with the cause as the reason of the notice of the kind base-moved, the label on the
// issue and no request of the merge. The approval makes the coordinator try again, and succeeds
// once the cause is gone.
func TestABranchTheCoordinatorCannotUpdateWaitsForTheHumanWithTheCause(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	f.autoUpdate()
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.branch = newBase
	f.roles.updateErr = fmt.Errorf("%w: git merge origin/develop: CONFLICT (content): Merge conflict in README.md",
		runner.ErrBranchConflict)
	if got := f.merge(); got.Stage != store.StageNeedsHuman || len(f.gh.merges) != 0 || len(f.gh.labeled) != 1 {
		t.Fatalf("Merge() при конфликте = %+v, запросы %+v, метки %+v; want needs-human без запроса мержа", got, f.gh.merges,
			f.gh.labeled)
	}
	open := openNoticeOf(t, f, BaseMovedKind)
	if !strings.HasPrefix(open.Reason, "ветка задачи не обновлена: ") || !strings.Contains(open.Reason, "Merge conflict") ||
		!strings.Contains(open.Reason, runner.ErrBranchConflict.Error()) ||
		open.Question != "Обновить ветку PR #7, слив develop в "+branch+"?" {
		t.Fatalf("обращение = %+v; want обращение об обновлении ветки с причиной конфликта", open)
	}
	if again := f.merge(); again.Stage != store.StageNeedsHuman || openNoticeOf(t, f, BaseMovedKind).ID != open.ID {
		t.Fatalf("Merge() в ожидании = %+v; want то же обращение", again)
	}
	// The conflict is solved outside: the approval of the owner makes the coordinator update the
	// branch.
	f.roles.updateErr = nil
	f.updateTo(head(3))
	f.answered(open, notice.ActionApprove, headB, "MinistrBob")
	if updated := f.step(); updated.Stage != store.StageWaitingPRCI || updated.SHA != head(3) ||
		!reflect.DeepEqual(f.roles.updates, []string{branch + "<-origin/develop", branch + "<-origin/develop"}) {
		t.Fatalf("Step() с ответом = %+v, обновления %+v; want %s на %s после второй попытки", updated, f.roles.updates,
			store.StageWaitingPRCI, head(3))
	}
	if len(f.gh.labels) != 0 {
		t.Errorf("метки = %q; want метка снята", f.gh.labels)
	}
}

// TestABranchThatAlreadyHoldsTheWorkingBranchIsNotMergedAnew covers the update that finds nothing
// to do: the branch of the task already holds the working branch. The attempt returns to the
// reviewed stage with the current base saved, and the admission judges anew on the same HEAD —
// its checks and its verdict stand, and the merge is asked for.
func TestABranchThatAlreadyHoldsTheWorkingBranchIsNotMergedAnew(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	f.autoUpdate()
	f.reviewedOn(headB, commentB, fixedOnB)
	calls := len(f.roles.commands)
	f.gh.branch = newBase
	f.roles.afterUpdate = func() string { return headB }
	if got := f.merge(); got.Stage != store.StageReviewed || got.SHA != headB || len(f.gh.merges) != 0 ||
		!strings.Contains(got.Reason, "уже содержит рабочую ветку") {
		t.Fatalf("Merge() = %+v, запросы %+v; want reviewed на %s: обновлять нечего", got, f.gh.merges, headB)
	}
	if merged := f.merge(); !mergedOrClosing(merged) || len(f.gh.merges) != 1 || len(f.roles.commands) != calls {
		t.Errorf("Merge() после обновления = %+v, запросы %+v, вызовов %d; want один запрос на %s без новых вызовов ролей",
			merged, f.gh.merges, len(f.roles.commands), headB)
	}
}
