package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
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

// doneBefore reserves the issue of the number as the poll does, brings its attempt to done with
// the commit of the merge — the result confirmed in the working branch — and frees its slot:
// a predecessor whose result stands, as the service leaves it.
func doneBefore(t *testing.T, many *manyGitHub, s *serviceFixture, number int) store.Reservation {
	t.Helper()
	reserved, err := s.st.Reserve(context.Background(), many.issue(number), 2)
	if err != nil {
		t.Fatalf("Reserve(%d) error = %v", number, err)
	}
	if _, err := s.st.Merged(context.Background(), reserved.Attempt.ID, "dddd0000", store.StageDone,
		"CI в develop прошёл", "bbbb0000"); err != nil {
		t.Fatalf("Merged(%d) error = %v", number, err)
	}
	if err := s.st.ReleaseSlot(context.Background(), reserved.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot(%d) error = %v", number, err)
	}
	return reserved
}

// closedIssue is a predecessor of the number closed as completed outside the coordinator.
func closedIssue(number int) github.Issue {
	return github.Issue{RepoID: "R_kgDOB", IssueID: fmt.Sprintf("I_%d", number), Number: number, State: "closed",
		StateReason: github.IssueCompleted}
}

// polled returns what the poll of the round did with the issue of the number.
func polled(t *testing.T, round RoundReport, number int) queue.Outcome {
	t.Helper()
	if round.Poll == nil {
		t.Fatalf("раунд = %+v; want опрос метки", round)
	}
	for _, outcome := range round.Poll.Outcomes {
		if outcome.Number == number {
			return outcome
		}
	}
	t.Fatalf("опрос = %+v; want исход issue %d", round.Poll, number)
	return queue.Outcome{}
}

// workingFor returns the running calls of the attempt of the issue of the number.
func (s *serviceFixture) workingFor(t *testing.T, number int) []store.Call {
	t.Helper()
	_, attempt := s.attemptOfIssue(t, number)
	var working []store.Call
	for _, call := range s.runningCalls(t) {
		if call.AttemptID == attempt.ID {
			working = append(working, call)
		}
	}
	return working
}

// TestTheServiceIssuesBothDescendantsAtOnceAfterThePredecessorAndTheGrandchildAfterBoth covers
// the graph A → B, C → D with two slots at the level of the service: with A confirmed, one
// round reserves B and C and hands a call of the developer over for each — the two calls work
// at once, each in its own slot —, and D waits for them with the cause kept. D is not issued
// while B is confirmed and C works, and the round after both are confirmed issues D on the same
// label: no label is put again.
func TestTheServiceIssuesBothDescendantsAtOnceAfterThePredecessorAndTheGrandchildAfterBoth(t *testing.T) {
	s, many := handedFixture(t, 2, 22, 23, 24)
	ctx := context.Background()
	doneBefore(t, many, s, 21)
	many.blockers = map[int][]github.Issue{22: {closedIssue(21)}, 23: {closedIssue(21)},
		24: {{RepoID: "R_kgDOB", IssueID: "I_22", Number: 22, State: "open"},
			{RepoID: "R_kgDOB", IssueID: "I_23", Number: 23, State: "open"}}}

	first := s.round()
	for _, number := range []int{22, 23} {
		if issued := polled(t, first, number); issued.State != queue.OutcomeReserved || issued.Slot == nil {
			t.Errorf("issue %d = %+v; want зарезервирована: B и C идут одновременно после A", number, issued)
		}
		if working := s.workingFor(t, number); len(working) != 1 || working[0].State != store.CallActive ||
			working[0].Role != "developer" {
			t.Errorf("работающие вызовы issue %d = %+v; want один активный вызов developer", number, working)
		}
	}
	wait := polled(t, first, 24)
	if wait.State != queue.OutcomeBlocked || !strings.Contains(wait.Reason, "активный предшественник #22") {
		t.Errorf("issue 24 = %+v; want заблокирована предшественником #22 с причиной", wait)
	}
	if input, err := s.st.Input(ctx, "R_kgDOB", "I_24", queue.DefaultLabel); err != nil ||
		input.State != store.InputBlocked || input.Reason != wait.Reason {
		t.Errorf("Input(24) = %+v, %v; want заблокированный вход с причиной ожидания", input, err)
	}
	if _, err := s.st.Task(ctx, "R_kgDOB", "I_24"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("задача issue 24 error = %v; want %v: потомок не выдан", err, store.ErrNotFound)
	}
	running := s.runningCalls(t)
	if len(running) != 2 || len(s.roles.commands) != 2 {
		t.Fatalf("работающие вызовы %d, команды %d; want 2 и 2: два вызова перекрываются во времени",
			len(running), len(s.roles.commands))
	}
	slots := map[int]bool{}
	for _, call := range running {
		slot, err := s.st.Slot(ctx, call.AttemptID)
		if err != nil {
			t.Fatalf("Slot(попытка %d) error = %v", call.AttemptID, err)
		}
		slots[slot.Number] = true
	}
	if len(slots) != 2 {
		t.Errorf("слоты двух вызовов = %v; want два разных", slots)
	}

	// B ended and its result is confirmed; C works on: D waits for C.
	_, b := s.attemptOfIssue(t, 22)
	for _, call := range running {
		if call.AttemptID == b.ID {
			if err := s.roles.end(call, "ses_developer", ""); err != nil {
				t.Fatalf("end(B) error = %v", err)
			}
		}
	}
	if _, err := s.st.Merged(ctx, b.ID, "dddd0000", store.StageDone, "CI в develop прошёл", "bbbb0000"); err != nil {
		t.Fatalf("Merged(B) error = %v", err)
	}
	many.blockers[24][0] = closedIssue(22)
	second := s.round()
	if wait := polled(t, second, 24); wait.State != queue.OutcomeBlocked ||
		!strings.Contains(wait.Reason, "активный предшественник #23") {
		t.Errorf("issue 24 при работающей C = %+v; want заблокирована предшественником #23", wait)
	}
	if len(s.roles.commands) != 2 || len(s.workingFor(t, 23)) != 1 {
		t.Errorf("команды %d, вызовы C %d; want 2 и 1: C работает, D не выдана", len(s.roles.commands),
			len(s.workingFor(t, 23)))
	}

	// C ended and its result is confirmed: the next round issues D on the same label.
	_, c := s.attemptOfIssue(t, 23)
	for _, call := range s.workingFor(t, 23) {
		if err := s.roles.end(call, "ses_developer", ""); err != nil {
			t.Fatalf("end(C) error = %v", err)
		}
	}
	if _, err := s.st.Merged(ctx, c.ID, "eeee0000", store.StageDone, "CI в develop прошёл", "cccc0000"); err != nil {
		t.Fatalf("Merged(C) error = %v", err)
	}
	many.blockers[24][1] = closedIssue(23)
	third := s.round()
	if issued := polled(t, third, 24); issued.State != queue.OutcomeReserved || issued.Slot == nil {
		t.Errorf("issue 24 после подтверждений = %+v; want зарезервирована без перестановки метки", issued)
	}
	if working := s.workingFor(t, 24); len(working) != 1 || working[0].State != store.CallActive {
		t.Errorf("работающие вызовы D = %+v; want один активный вызов: потомок выдан автоматически", working)
	}
	if len(s.roles.commands) != 3 {
		t.Errorf("команды %d; want 3: по одной на задачу", len(s.roles.commands))
	}
	for _, number := range []int{22, 23} {
		if again := polled(t, third, number); again.State != queue.OutcomeRepeated {
			t.Errorf("issue %d после подтверждений = %+v; want повтор", number, again)
		}
	}
}

// TestTheServiceSerializesTheTasksThatShareAResourceAndGivesTheSlotToAnIndependentOne covers
// the shared resource at the level of the service: the first issue holds it from its reserve,
// the second one crosses it — a file inside the declared directory — and waits with the cause
// that names the holder, round after round while the role of the holder works, and the
// independent third issue takes the second slot at once. Once the holder merged, the next round
// issues the waiting issue on the same label.
func TestTheServiceSerializesTheTasksThatShareAResourceAndGivesTheSlotToAnIndependentOne(t *testing.T) {
	s, many := handedFixture(t, 2, 31, 32, 33)
	many.bodies = map[int]string{31: affecting("docs/"), 32: affecting("docs/deploy.md"), 33: affecting("cmd/x/")}
	for _, number := range []int{31, 32, 33} {
		many.issues[number] = many.issue(number)
	}
	ctx := context.Background()

	first := s.round()
	if holder := polled(t, first, 31); holder.State != queue.OutcomeReserved || holder.Slot == nil || *holder.Slot != 1 {
		t.Errorf("issue 31 = %+v; want зарезервирована в слот 1", holder)
	}
	if wait := polled(t, first, 32); wait.State != queue.OutcomeBlocked ||
		!strings.Contains(wait.Reason, "docs/deploy.md пересекается с docs задачи #31") {
		t.Errorf("issue 32 = %+v; want заблокирована причиной о пересечении с задачей #31", wait)
	}
	if independent := polled(t, first, 33); independent.State != queue.OutcomeReserved || independent.Slot == nil ||
		*independent.Slot != 2 {
		t.Errorf("issue 33 = %+v; want зарезервирована в слот 2: независимая задача занимает свободный слот", independent)
	}
	if len(s.roles.commands) != 2 || len(s.runningCalls(t)) != 2 {
		t.Fatalf("команды %d, работающие вызовы %d; want 2 и 2", len(s.roles.commands), len(s.runningCalls(t)))
	}

	// The role of the holder works: the crossing issue keeps waiting, and nothing is issued twice.
	second := s.round()
	if wait := polled(t, second, 32); wait.State != queue.OutcomeBlocked || wait.Reason != polled(t, first, 32).Reason {
		t.Errorf("issue 32 во втором раунде = %+v; want та же причина ожидания", wait)
	}
	if len(s.roles.commands) != 2 || len(s.runningCalls(t)) != 2 {
		t.Errorf("команды %d, работающие вызовы %d; want 2 и 2: слоты заняты работой", len(s.roles.commands),
			len(s.runningCalls(t)))
	}

	// The holder merged: the resource is free, and the waiting issue takes the free slot.
	for _, call := range s.workingFor(t, 31) {
		if err := s.roles.end(call, "ses_developer", ""); err != nil {
			t.Fatalf("end(31) error = %v", err)
		}
	}
	_, holder := s.attemptOfIssue(t, 31)
	if _, err := s.st.Merged(ctx, holder.ID, "dddd0000", store.StageTargetCI, "мерж подтверждён", "bbbb0000"); err != nil {
		t.Fatalf("Merged(31) error = %v", err)
	}
	third := s.round()
	if issued := polled(t, third, 32); issued.State != queue.OutcomeReserved || issued.Slot == nil || *issued.Slot != 1 {
		t.Errorf("issue 32 после мержа = %+v; want зарезервирована в слот 1 без новой постановки метки", issued)
	}
	if len(s.roles.commands) != 3 {
		t.Errorf("команды %d; want 3: вызов issue 32 выдан после мержа держателя", len(s.roles.commands))
	}
}
