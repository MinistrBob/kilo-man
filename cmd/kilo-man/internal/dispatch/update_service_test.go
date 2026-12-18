package dispatch

import (
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// updatePolicy adds agent.branch_autoupdate = true to the policy of the service fixture: the
// coordinator updates the branch of the task by itself when the working branch moved.
func updatePolicy(content string) string {
	return strings.Replace(autoPolicy(content), `"human": {"pr": false, "close_issue": false}`,
		`"agent": {"branch_autoupdate": true}, "human": {"pr": false, "close_issue": false}`, 1)
}

// movedFixture leads the task to the reviewed commit and moves the working branch, as another
// merge does: the next round meets the hold.
func movedFixture(t *testing.T) *serviceFixture {
	s := serviceFixtureOf(t, updatePolicy, true)
	s.fixture.openPull(headA)
	s.round()
	passesTheReview(s.fixture, headA, commentA)
	s.fixture.gh.branch = newBase
	s.fixture.updateTo(head(3))
	return s
}

// TestTheServiceUpdatesTheMovedBranchByItselfAndMergesTheNewCommit covers the way of a task under
// agent.branch_autoupdate = true: the round that meets the moved working branch updates the branch
// of the task by itself — the executor merges the working branch into it and pushes —, and the next
// rounds take the new commit as the commit of a rework: its checks, a new review and, after the
// PASS, the admission and the merge. Nobody is asked.
func TestTheServiceUpdatesTheMovedBranchByItselfAndMergesTheNewCommit(t *testing.T) {
	s := movedFixture(t)
	f := s.fixture
	got := stepOf(t, s.round())
	if got.Stage != store.StageWaitingPRCI || got.SHA != head(3) || len(f.gh.merges) != 0 || len(f.gh.labeled) != 0 ||
		len(f.roles.updates) != 1 {
		t.Fatalf("шаг = %+v, запросы %+v, метки %+v, обновления %+v; want %s на новом коммите %s после одного обновления ветки, "+
			"без вопроса и без запроса мержа", got, f.gh.merges, f.gh.labeled, f.roles.updates, store.StageWaitingPRCI, head(3))
	}
	if notices := noticesOf(t, f); len(notices) != 0 {
		t.Errorf("обращения = %+v; want ни одного: служба обновляет ветку сама", notices)
	}
	// The checks passed: the reviewer is called on the new commit, and its PASS — published during
	// that call — ends the review in the same round; the merge follows there and then.
	passedOn(f, head(3), prURL+"#issuecomment-98")
	if merged := stepOf(t, s.round()); (merged.Stage != store.StageClosing && merged.Stage != store.StageDone &&
		merged.Stage != store.StageNeedsHuman) || len(f.gh.merges) != 1 || f.gh.merges[0].head != head(3) {
		t.Fatalf("шаг = %+v, запросы %+v; want мерж нового коммита %s", merged, f.gh.merges, head(3))
	}
}

// TestTheServiceSendsAMovedBranchUpdatedThatFailsItsChecksToTheRework covers the update that ends
// badly: a check of the new commit fails, and the attempt goes to the rework — the developer is
// called with the failed check —, and no merge is asked for.
func TestTheServiceSendsAMovedBranchUpdatedThatFailsItsChecksToTheRework(t *testing.T) {
	s := movedFixture(t)
	f := s.fixture
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI {
		t.Fatalf("шаг = %+v; want %s на новом коммите", got, store.StageWaitingPRCI)
	}
	f.setCI(head(3), github.Check{Name: "check", State: github.CIFailure})
	reworked := stepOf(t, s.round())
	if (reworked.Stage != store.StageRework && reworked.Stage != store.StageWaitingPRCI) || len(f.gh.merges) != 0 {
		t.Fatalf("шаг после упавшего CI = %+v, запросы %+v; want доработка без запроса мержа", reworked, f.gh.merges)
	}
	// The next round issues the rework: the developer is called with the failed check.
	if reworked.Stage == store.StageRework {
		if issued := stepOf(t, s.round()); issued.Stage != store.StageRework && issued.Stage != store.StageWaitingPRCI ||
			len(f.gh.merges) != 0 {
			t.Fatalf("шаг доработки = %+v, запросы %+v; want выданная доработка без запроса мержа", issued, f.gh.merges)
		}
	}
	last := f.roles.commands[len(f.roles.commands)-1]
	if last.Role != "developer" || !strings.Contains(last.Message, "check") {
		t.Errorf("последний вызов = роль %s, задание без имени упавшей проверки %t; want вызов developer с доработкой",
			last.Role, strings.Contains(last.Message, "check"))
	}
}
