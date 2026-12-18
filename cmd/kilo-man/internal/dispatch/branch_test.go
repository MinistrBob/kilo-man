package dispatch

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// mergedAside leads another task of the repository — with its pull request on the same base —
// to the stage after its merge, as the dispatcher does once GitHub confirmed the merge. It
// returns the reservation of that task.
func mergedAside(t *testing.T, f *fixture, stage string) store.Reservation {
	t.Helper()
	ctx := context.Background()
	other, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_12", Number: 12, Title: "Мерж вперёд",
		Body: issueBody, URL: "https://github.com/example/tp/issues/12"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if err := f.st.SavePullRequest(ctx, store.PullRequest{AttemptID: other.Attempt.ID, Number: 8, Repo: repo,
		HeadBranch: "feature/12-ahead", BaseBranch: base, HeadSHA: headB, BaseSHA: baseHead, URL: prURL}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	if _, err := f.st.Merged(ctx, other.Attempt.ID, mergeM, stage, "мерж выполнен", headB); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if err := f.st.ReleaseSlot(ctx, other.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	return other
}

// TestTheBranchTakesNoNextMergeUntilTheChecksOfTheMergeAreConfirmed covers the barrier of the
// working branch: an earlier merge M was performed and its checks of the push to the branch are
// waited for. The next ordinary merge — admitted by everything else — is held with the reason
// that names M, neither admitted nor asked of GitHub; the barrier is a record of the storage
// and stands after a restart of the coordinator. Once the checks of M are confirmed and that
// attempt goes on to the closing of its issue, the next merge is asked for.
func TestTheBranchTakesNoNextMergeUntilTheChecksOfTheMergeAreConfirmed(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	// The pull request is checked and the reviewer passed it on A.
	f.openPull(headA)
	f.step()
	block := verdictBlock(Pass, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, commentA)
	if got := f.step(); got.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want %s", got, store.StageReviewed)
	}
	other := mergedAside(t, f, store.StageTargetCI)
	want := BranchBarrier + " " + mergeM + " (PR #8, попытка " + strconv.FormatInt(other.Attempt.ID, 10) +
		"): следующий обычный мерж в " + base + " не выполняется"
	if decision := f.admit(); decision.Admitted || !slices.Contains(decision.Reasons, want) {
		t.Fatalf("Admit() = %+v; want удержан причиной %q", decision, want)
	}
	held := f.merge()
	if held.Stage != store.StageReviewed || held.Merge != "" || len(f.gh.merges) != 0 ||
		!strings.Contains(held.Reason, BranchBarrier) {
		t.Fatalf("Merge() = %+v, запросы мержа = %+v; want %s с удержанием барьером ветки без запроса",
			held, f.gh.merges, store.StageReviewed)
	}

	// The restart of the coordinator: the barrier is a record of the storage and stands as it stood.
	f.restart()
	if again := f.merge(); !sameMerge(held, again) || len(f.gh.merges) != 0 {
		t.Errorf("Merge() после перезапуска = %+v; want тот же результат %+v без запроса", again, held)
	}
	if waits, err := f.st.BranchWaits(ctx, repo, base); err != nil || len(waits) != 1 || waits[0].AttemptID != other.Attempt.ID {
		t.Errorf("BranchWaits() после перезапуска = %+v, %v; want ожидание попытки %d", waits, err, other.Attempt.ID)
	}

	// The checks of the push on M passed: the result is confirmed and that attempt goes on to the
	// closing of its issue. The branch is free, and the next ordinary merge is asked for; the
	// checks of its own commit have not started.
	f.setCI(mergeM, notStarted)
	if err := f.st.ResultConfirmed(ctx, other.Attempt.ID, mergeM, time.Now()); err != nil {
		t.Fatalf("ResultConfirmed() error = %v", err)
	}
	if _, err := f.st.SetStage(ctx, other.Attempt.ID, store.StageClosing, "issue закрывается после результата", mergeM, 0, ""); err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	if got := f.merge(); got.Stage != store.StageTargetCI || len(f.gh.merges) != 1 {
		t.Fatalf("Merge() после подтверждения = %+v, запросы мержа = %+v; want %s с одним запросом",
			got, f.gh.merges, store.StageTargetCI)
	}
	// The merge just performed is the barrier of the branch now, until its own checks pass.
	if waits, err := f.st.BranchWaits(ctx, repo, base); err != nil || len(waits) != 1 || waits[0].AttemptID != f.attempt.ID {
		t.Errorf("BranchWaits() после мержа = %+v, %v; want ожидание попытки %d", waits, err, f.attempt.ID)
	}
}
