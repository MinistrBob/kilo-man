package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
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

// lockCause is the cause of a preparation that spent its repeats on a lock of Git in the clone:
// the base moved on origin, and the ref of the base is locked by another process, as the runner
// words it.
const lockCause = "повторов 3 с паузой 1m0s: fetch в /work/tp: git fetch origin: exit status 1: " +
	"error: cannot lock ref 'refs/remotes/origin/develop': Unable to create " +
	"'/work/tp/.git/refs/remotes/origin/develop.lock': File exists."

// lockedRoles is the executor of the roles whose preparation of the worktree of the task whose
// path contains locked fails as the runner does when its repeats are spent on a lock of Git: the
// local mode, where the coordinator prepares the worktree itself.
type lockedRoles struct {
	*fakeRoles
	locked string
}

func (r *lockedRoles) Assign(ctx context.Context, taskID int64, path, branch string) (store.Workspace, error) {
	if strings.Contains(path, r.locked) {
		return store.Workspace{}, fmt.Errorf("%w: %s", runner.ErrGitLocked, lockCause)
	}
	return r.fakeRoles.Assign(ctx, taskID, path, branch)
}

// TestTheServiceGoesOnWithTheIndependentTaskWhileAGitLockStopsAnother covers the service with
// two independent tasks when the preparation of the first one spends its repeats on a lock of
// Git in the shared clone: its step names the lock with the repeats and leaves the attempt where
// it stood — developing, without a call and without the human —, and the independent task is
// issued in the same round. Once the lock is gone the next round issues the first task too.
func TestTheServiceGoesOnWithTheIndependentTaskWhileAGitLockStopsAnother(t *testing.T) {
	s, many := handedFixture(t, 2, 41, 42)
	roles := &lockedRoles{fakeRoles: s.roles, locked: "issue-41"}
	s.svc = s.serveWith(many, roles)

	first := s.round()
	task41, blocked := s.attemptOfIssue(t, 41)
	task42, _ := s.attemptOfIssue(t, 42)
	if len(first.Steps) != 2 {
		t.Fatalf("шагов раунда %d; want по одному на задачу", len(first.Steps))
	}
	var stopped, issued TaskStep
	for _, step := range first.Steps {
		switch step.Task {
		case task41.ID:
			stopped = step
		case task42.ID:
			issued = step
		}
	}
	if stopped.Stage != "" || !strings.Contains(stopped.Error, runner.ErrGitLocked.Error()) ||
		!strings.Contains(stopped.Error, "File exists") || issued.Error != "" || issued.Stage != store.StageDeveloping {
		t.Fatalf("шаг issue 41 = %+v, шаг issue 42 = %+v; want причина блокировки Git без стадии и выданная независимая задача",
			stopped, issued)
	}
	if blocked.Stage != store.StageDeveloping || blocked.Reason != "" || len(s.workingFor(t, 41)) != 0 {
		t.Errorf("попытка issue 41 = %+v, работающие вызовы %d; want в developing без вызова: попытка сохранена",
			blocked, len(s.workingFor(t, 41)))
	}
	if issued := polled(t, first, 42); issued.State != queue.OutcomeReserved || len(s.workingFor(t, 42)) != 1 {
		t.Errorf("issue 42 = %+v, вызовы %d; want выдана в том же раунде", issued, len(s.workingFor(t, 42)))
	}
	if len(s.roles.commands) != 1 {
		t.Errorf("команды %d; want 1: только независимая задача", len(s.roles.commands))
	}

	// The lock of Git is gone: the next round issues the first task as well.
	roles.locked = "issue-none"
	second := s.round()
	for _, step := range second.Steps {
		if step.Task == task41.ID && (step.Error != "" || step.Stage != store.StageDeveloping) {
			t.Errorf("шаг issue 41 после конца блокировки = %+v; want выдана", step)
		}
	}
	if len(s.workingFor(t, 41)) != 1 || len(s.roles.commands) != 2 {
		t.Errorf("вызовы issue 41 = %d, команды %d; want 1 и 2: issue 41 выдана в следующем раунде",
			len(s.workingFor(t, 41)), len(s.roles.commands))
	}
}

// endedBeforeTheRole brings a handed-over call to its end as the run of the runner does when
// the executor failed the preparation before any process, as after the repeats on a lock of Git:
// the report of the end goes into the record with the cause and without a session, the stop is
// confirmed without a check, and the slot of the attempt goes free.
func (f *fakeRoles) endedBeforeTheRole(call store.Call, cause string) error {
	ctx := context.Background()
	saved, err := f.st.Call(ctx, call.ID)
	if err != nil {
		return err
	}
	reported := saved
	reported.Session, reported.Output, reported.Err = "", "", cause
	if _, err := f.st.SaveCallReport(ctx, reported); err != nil {
		return err
	}
	// The settlement writes the reason of the end, as settle of the runner does with the report.
	saved.State, saved.Err = store.CallStopped, cause
	if _, err := f.st.SettleCall(ctx, saved, false); err != nil {
		return err
	}
	if err := f.st.ReleaseSlot(ctx, saved.AttemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	ended, err := f.st.Call(ctx, saved.ID)
	if err != nil {
		return err
	}
	f.calls = append(f.calls, ended)
	return nil
}

// TestTheServiceGivesTheFreedSlotToTheIndependentTaskWhenAGitLockEndsTheFirstCall covers two
// independent tasks with one slot in the container mode: the second task waits for the slot the
// first one holds while its call is handed over, and the call of the first task ends before its
// role started — the preparation spent its repeats on a lock of Git. The next round sends the
// first attempt to the human with the cause, the label and the stage, frees its slot, and
// reserves and issues the second task in that very slot.
func TestTheServiceGivesTheFreedSlotToTheIndependentTaskWhenAGitLockEndsTheFirstCall(t *testing.T) {
	s, _ := handedFixture(t, 1, 51, 52)

	first := s.round()
	if issued := polled(t, first, 51); issued.State != queue.OutcomeReserved || issued.Slot == nil || *issued.Slot != 1 {
		t.Fatalf("issue 51 = %+v; want зарезервирована в слот 1", issued)
	}
	if wait := polled(t, first, 52); wait.State != queue.OutcomeBlocked || !strings.Contains(wait.Reason, "нет свободного слота") {
		t.Errorf("issue 52 = %+v; want заблокирована занятым слотом", wait)
	}
	working := s.workingFor(t, 51)
	if len(working) != 1 || working[0].State != store.CallActive {
		t.Fatalf("работающие вызовы issue 51 = %+v; want один активный вызов", working)
	}

	// The executor fails the preparation of the worktree on a lock of Git as many times as the
	// pace repeats: the call ends before the role and its stop frees the slot.
	if err := s.roles.endedBeforeTheRole(working[0], runner.ErrGitLocked.Error()+": "+lockCause); err != nil {
		t.Fatalf("конец вызова issue 51 error = %v", err)
	}

	second := s.round()
	task51, waited := s.attemptOfIssue(t, 51)
	if waited.Stage != store.StageNeedsHuman ||
		!strings.Contains(waited.Reason, "вызов developer первой выдачи") ||
		!strings.Contains(waited.Reason, runner.ErrGitLocked.Error()) || !strings.Contains(waited.Reason, "File exists") {
		t.Errorf("попытка issue 51 = %+v; want %s с причиной блокировки Git: задача ждёт человека", waited,
			store.StageNeedsHuman)
	}
	if slotHeld(t, s, task51.ID) {
		t.Error("слот занят во время ожидания человека; want свободен")
	}
	if labeled := s.gh.labeled; len(labeled) != 1 || labeled[0] != 51 {
		t.Errorf("метка needs-human поставлена issue %v; want issue 51", labeled)
	}
	if issued := polled(t, second, 52); issued.State != queue.OutcomeReserved || issued.Slot == nil || *issued.Slot != 1 {
		t.Errorf("issue 52 = %+v; want зарезервирована в освободившийся слот 1", issued)
	}
	if calls := s.workingFor(t, 52); len(calls) != 1 || calls[0].State != store.CallActive || calls[0].Role != "developer" {
		t.Errorf("работающие вызовы issue 52 = %+v; want один активный вызов developer", calls)
	}
	if len(s.roles.commands) != 2 || len(s.runningCalls(t)) != 1 {
		t.Errorf("команды %d, работающие вызовы %d; want 2 и 1: по вызову на задачу, ждёт только B",
			len(s.roles.commands), len(s.runningCalls(t)))
	}
}
