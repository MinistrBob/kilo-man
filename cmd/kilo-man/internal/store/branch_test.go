package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// TestBranchWaitsListsTheMergesTheBranchWaitsFor covers the barrier of the working branch: the
// attempts that wait for the checks of the push on the commit of their merge hold the branch
// they were asked for. The records survive a restart of the coordinator, and the barrier leaves
// with the confirmation of the result, when the attempt goes on to the closing of its issue.
func TestBranchWaitsListsTheMergesTheBranchWaitsFor(t *testing.T) {
	st, path := open(t)
	ctx := context.Background()
	first := reservedAttempt(t, st)
	other, err := st.Reserve(ctx, issue("R_kgDOB", "I_13", 13, "Вторая задача"), 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	pulls := map[int64]PullRequest{
		first: {AttemptID: first, Number: 7, Repo: "example/tp", HeadBranch: "feature/11", BaseBranch: "develop",
			HeadSHA: "aaaa000000000000000000000000000000000000", URL: "https://github.com/example/tp/pull/7"},
		other.Attempt.ID: {AttemptID: other.Attempt.ID, Number: 8, Repo: "example/tp", HeadBranch: "feature/12",
			BaseBranch: "release", HeadSHA: "bbbb000000000000000000000000000000000000", URL: "https://github.com/example/tp/pull/8"},
	}
	for attempt, pull := range pulls {
		if err := st.SavePullRequest(ctx, pull); err != nil {
			t.Fatalf("SavePullRequest(%d) error = %v", attempt, err)
		}
	}
	const mergeM = "cccc000000000000000000000000000000000000"
	const mergeN = "dddd000000000000000000000000000000000000"
	if _, err := st.Merged(ctx, first, mergeM, StageTargetCI, "мерж выполнен", "aaaa000000000000000000000000000000000000"); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if _, err := st.Merged(ctx, other.Attempt.ID, mergeN, StageTargetCI, "мерж выполнен", "bbbb000000000000000000000000000000000000"); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	wantDevelop := []BranchWait{{AttemptID: first, Number: 7, Merge: mergeM}}
	wantRelease := []BranchWait{{AttemptID: other.Attempt.ID, Number: 8, Merge: mergeN}}
	for base, want := range map[string][]BranchWait{"develop": wantDevelop, "release": wantRelease} {
		if got, err := st.BranchWaits(ctx, "example/tp", base); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("BranchWaits(%s) = %+v, %v; want %+v", base, got, err, want)
		}
	}
	if got, err := st.BranchWaits(ctx, "other/tp", "develop"); err != nil || len(got) != 0 {
		t.Errorf("BranchWaits() другого репозитория = %+v, %v; want ни одного ожидания", got, err)
	}
	for _, unnamed := range [][2]string{{"", "develop"}, {"example/tp", ""}} {
		if _, err := st.BranchWaits(ctx, unnamed[0], unnamed[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("BranchWaits(%q, %q) error = %v; want %v", unnamed[0], unnamed[1], err, ErrInvalid)
		}
	}

	// The restart of the coordinator: the barrier stands as it stood.
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	t.Cleanup(func() { again.Close() })
	st = again
	if got, err := st.BranchWaits(ctx, "example/tp", "develop"); err != nil || !reflect.DeepEqual(got, wantDevelop) {
		t.Fatalf("BranchWaits() после перезапуска = %+v, %v; want %+v", got, err, wantDevelop)
	}

	// The result is confirmed on the merge: the attempt goes on to its closing, and the branch is
	// free for the next ordinary merge.
	if err := st.ResultConfirmed(ctx, first, mergeM, now()); err != nil {
		t.Fatalf("ResultConfirmed() error = %v", err)
	}
	if _, err := st.SetStage(ctx, first, StageClosing, "issue закрывается после результата", mergeM, 0, ""); err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	if got, err := st.BranchWaits(ctx, "example/tp", "develop"); err != nil || len(got) != 0 {
		t.Errorf("BranchWaits() после подтверждения = %+v, %v; want ни одного ожидания", got, err)
	}
	if got, err := st.BranchWaits(ctx, "example/tp", "release"); err != nil || !reflect.DeepEqual(got, wantRelease) {
		t.Errorf("BranchWaits(release) = %+v, %v; want %+v: другая ветка ждёт своего", got, err, wantRelease)
	}
}
