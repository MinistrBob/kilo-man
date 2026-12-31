package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// affecting is the body of an issue whose section "Затрагивает" names the keys.
func affecting(keys ...string) string {
	body := "## Критерии приёмки\n\n## Затрагивает\n\n"
	for _, key := range keys {
		body += "- `" + key + "`\n"
	}
	return body
}

// listedDeclaring adds the issue number to the list of GitHub with the label put by the
// initiator, the issue unchanged since, and the body declaring the keys.
func (s *pollStandIn) listedDeclaring(number int, keys ...string) {
	s.listedWithTheLabel(number)
	if s.bodies == nil {
		s.bodies = map[int]string{}
	}
	s.bodies[number] = affecting(keys...)
}

// outcomeOf returns what the poll did with the issue of the number.
func outcomeOf(t *testing.T, report Report, number int) Outcome {
	t.Helper()
	for _, outcome := range report.Outcomes {
		if outcome.Number == number {
			return outcome
		}
	}
	t.Fatalf("опрос = %+v; want исход issue %d", report, number)
	return Outcome{}
}

// TestThePollPassesTheIssueThatCrossesAHeldResourceAndIssuesTheIndependentOne covers the third
// and the fourth criteria at the level of the poll: the first issue of the list takes its
// resource and a slot; the second one crosses it — a file inside the declared directory — and
// waits with the cause that names the holder, while the slot is free for the third, independent
// one. Once the holder merged, the next poll issues the waiting issue on the same label: no
// label is put again.
func TestThePollPassesTheIssueThatCrossesAHeldResourceAndIssuesTheIndependentOne(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	gh.listed = nil
	gh.listedDeclaring(7, "docs/")
	gh.listedDeclaring(8, "docs/deploy.md")
	gh.listedDeclaring(9, "cmd/x/")
	in := PollInput{Project: "example/tp", Slots: 2}

	first, err := Poll(ctx, f.st, gh, in)
	if err != nil || len(first.Outcomes) != 3 {
		t.Fatalf("Poll() = %+v, %v; want три исхода", first, err)
	}
	holder := outcomeOf(t, first, 7)
	if holder.State != OutcomeReserved || holder.Slot == nil || *holder.Slot != 1 {
		t.Errorf("issue 7 = %+v; want зарезервирована в слот 1", holder)
	}
	waiting := outcomeOf(t, first, 8)
	if waiting.State != OutcomeBlocked || waiting.Task != 0 || waiting.Slot != nil ||
		!strings.Contains(waiting.Reason, "docs/deploy.md пересекается с docs задачи #7") ||
		!strings.Contains(waiting.Reason, "стадия developing") {
		t.Errorf("issue 8 = %+v; want заблокирована причиной о пересечении с задачей #7", waiting)
	}
	if input := inputOf(t, f, 8); input.State != store.InputBlocked || input.Reason != waiting.Reason {
		t.Errorf("Input(8) = %+v; want заблокированный вход с причиной ожидания", input)
	}
	if independent := outcomeOf(t, first, 9); independent.State != OutcomeReserved || independent.Slot == nil ||
		*independent.Slot != 2 {
		t.Errorf("issue 9 = %+v; want зарезервирована в слот 2: независимая задача занимает свободный слот", independent)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 2 || attempts != 2 || active != 2 || slots != 2 {
		t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 2, 2, 2, 2", tasks, attempts, active, slots)
	}

	// The holder merged and freed its slot for the checks of the push: the resource is free.
	if err := f.st.ReleaseSlot(ctx, holder.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if _, err := f.st.Merged(ctx, holder.Attempt, "dddd0000", store.StageTargetCI, "мерж подтверждён", "bbbb0000"); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	second, err := Poll(ctx, f.st, gh, in)
	if err != nil {
		t.Fatalf("Poll() после мержа error = %v", err)
	}
	if issued := outcomeOf(t, second, 8); issued.State != OutcomeReserved || issued.Slot == nil || *issued.Slot != 1 {
		t.Errorf("issue 8 после мержа = %+v; want зарезервирована в слот 1 без новой постановки метки", issued)
	}
	for _, number := range []int{7, 9} {
		if again := outcomeOf(t, second, number); again.State != OutcomeRepeated {
			t.Errorf("issue %d после мержа = %+v; want повтор", number, again)
		}
	}
}

// TestTheIssueWaitsForBothPredecessorsUntilTheLastIsConfirmed covers the graph A → B, C → D at
// the level of the poll: with A done, B and C are issued into two slots and D waits; D waits
// while C works and after B merged — its checks of the push are waited for —, and is issued on
// the same label once both are confirmed.
func TestTheIssueWaitsForBothPredecessorsUntilTheLastIsConfirmed(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	mergedIntoTheStage(t, f, 59, store.StageDone, "issue #59 закрыта после результата")
	gh.listed = nil
	gh.listedDeclaring(7, "cmd/b/")
	gh.listedDeclaring(8, "cmd/c/")
	gh.listedDeclaring(9, "cmd/d/")
	in := PollInput{Project: "example/tp", Slots: 2}
	blockedBy := func(stateB, stateC string) {
		gh.blockers = map[int][]github.Issue{9: {
			{RepoID: "R_kgDOB", IssueID: "I_7", Number: 7, StateReason: github.IssueCompleted},
			{RepoID: "R_kgDOB", IssueID: "I_8", Number: 8, StateReason: github.IssueCompleted}}}
		gh.blockers[9][0].State = stateB
		gh.blockers[9][1].State = stateC
	}
	blockedBy("open", "open")

	first, err := Poll(ctx, f.st, gh, in)
	if err != nil || len(first.Outcomes) != 3 {
		t.Fatalf("Poll() = %+v, %v; want три исхода", first, err)
	}
	for _, number := range []int{7, 8} {
		if issued := outcomeOf(t, first, number); issued.State != OutcomeReserved || issued.Slot == nil {
			t.Errorf("issue %d = %+v; want зарезервирована: B и C идут одновременно после A", number, issued)
		}
	}
	slots := map[int]bool{}
	for _, number := range []int{7, 8} {
		issued := outcomeOf(t, first, number)
		if issued.Slot == nil {
			continue
		}
		slots[*issued.Slot] = true
	}
	if len(slots) != 2 {
		t.Errorf("слоты B и C = %v; want два разных", slots)
	}
	if wait := outcomeOf(t, first, 9); wait.State != OutcomeBlocked ||
		!strings.Contains(wait.Reason, "активный предшественник #7") {
		t.Errorf("issue 9 = %+v; want заблокирована предшественником #7", wait)
	}

	// B merged: the checks of the push are waited for — the slot is free for that wait —, and D
	// waits for them too.
	b := outcomeOf(t, first, 7)
	if _, err := f.st.Merged(ctx, b.Attempt, "dddd0000", store.StageTargetCI, "мерж подтверждён", "bbbb0000"); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if err := f.st.ReleaseSlot(ctx, b.Attempt); err != nil {
		t.Fatalf("ReleaseSlot(B) error = %v", err)
	}
	blockedBy("closed", "open")
	second, err := Poll(ctx, f.st, gh, in)
	if err != nil {
		t.Fatalf("Poll() после мержа B error = %v", err)
	}
	if wait := outcomeOf(t, second, 9); wait.State != OutcomeBlocked ||
		!strings.Contains(wait.Reason, "попытка в стадии target-ci") {
		t.Errorf("issue 9 при ожидании CI B = %+v; want заблокирована причиной ожидания CI предшественника", wait)
	}
	if input := inputOf(t, f, 9); input.State != store.InputBlocked {
		t.Errorf("Input(9) = %+v; want заблокированный вход с причиной ожидания", input)
	}

	// B confirmed, C merged but not confirmed yet: D still waits.
	if _, err := f.st.Merged(ctx, b.Attempt, "dddd0000", store.StageDone, "CI в develop прошёл", "bbbb0000"); err != nil {
		t.Fatalf("Merged(done) error = %v", err)
	}
	c := outcomeOf(t, first, 8)
	if _, err := f.st.Merged(ctx, c.Attempt, "eeee0000", store.StageTargetCI, "мерж подтверждён", "cccc0000"); err != nil {
		t.Fatalf("Merged(C) error = %v", err)
	}
	if err := f.st.ReleaseSlot(ctx, c.Attempt); err != nil {
		t.Fatalf("ReleaseSlot(C) error = %v", err)
	}
	blockedBy("closed", "closed")
	third, err := Poll(ctx, f.st, gh, in)
	if err != nil {
		t.Fatalf("Poll() после мержа C error = %v", err)
	}
	if wait := outcomeOf(t, third, 9); wait.State != OutcomeBlocked ||
		!strings.Contains(wait.Reason, "попытка в стадии target-ci") {
		t.Errorf("issue 9 при ожидании CI C = %+v; want заблокирована: D ждёт обеих", wait)
	}

	// C confirmed: D is issued on the same label.
	if _, err := f.st.Merged(ctx, c.Attempt, "eeee0000", store.StageDone, "CI в develop прошёл", "cccc0000"); err != nil {
		t.Fatalf("Merged(done C) error = %v", err)
	}
	fourth, err := Poll(ctx, f.st, gh, in)
	if err != nil {
		t.Fatalf("Poll() после подтверждения C error = %v", err)
	}
	if issued := outcomeOf(t, fourth, 9); issued.State != OutcomeReserved || issued.Slot == nil {
		t.Errorf("issue 9 после подтверждений = %+v; want зарезервирована без перестановки метки", issued)
	}
	if input := inputOf(t, f, 9); input.State != store.InputReserved || input.EventID != fmt.Sprintf("LE_%d", 9) {
		t.Errorf("Input(9) = %+v; want зарезервированный вход по тому же событию метки", input)
	}
}

// TestTheReserveCommandRefusesTheCrossedResourceAsThePollDoes covers the race of the command of
// the command line with the poll: the reserve through the command refuses an issue that crosses
// what an active attempt holds, as the poll does, with the cause kept and nothing reserved.
func TestTheReserveCommandRefusesTheCrossedResourceAsThePollDoes(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	gh.bodies = map[int]string{7: affecting("стенд"), 8: affecting("compose.yml", "стенд")}
	if _, err := Reserve(ctx, f.st, gh, Input{Project: "example/tp", Issue: 7, Slots: 2}); err != nil {
		t.Fatalf("Reserve(7) error = %v", err)
	}
	if reserved, err := Reserve(ctx, f.st, gh, Input{Project: "example/tp", Issue: 8, Slots: 2}); !errors.Is(err, store.ErrResourceHeld) ||
		!strings.Contains(err.Error(), "стенд пересекается с стенд задачи #7") || reserved != (Reservation{}) {
		t.Errorf("Reserve(8) = %+v, %v; want пустая резервация и %v о задаче #7", reserved, err, store.ErrResourceHeld)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
	}
}
