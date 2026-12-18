package dispatch

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// slotHeld reports whether the task holds a slot now.
func slotHeld(t *testing.T, s *serviceFixture, task int64) bool {
	t.Helper()
	attempt, err := s.st.ActiveAttempt(context.Background(), task)
	if err != nil {
		t.Fatalf("ActiveAttempt() error = %v", err)
	}
	_, err = s.st.Slot(context.Background(), attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		t.Fatalf("Slot() error = %v", err)
	}
	return true
}

// slotTakingRoles is an executor that holds the slot of the attempt for the time of a call, as
// the executor of the roles does: it takes the slot before the call starts and gives it back
// when the stop of the call is confirmed. held notes for every call whether the attempt held the
// slot while the call ran.
type slotTakingRoles struct {
	Roles
	st   *store.Store
	held *[]bool
}

func (s slotTakingRoles) Call(ctx context.Context, taskID int64, cmd runner.Command) (store.Call, error) {
	attempt, err := s.st.ActiveAttempt(ctx, taskID)
	if err != nil {
		return store.Call{}, err
	}
	if _, err := s.st.TakeSlot(ctx, attempt.ID, 1); err != nil {
		return store.Call{}, err
	}
	*s.held = append(*s.held, true)
	call, err := s.Roles.Call(ctx, taskID, cmd)
	_ = s.st.ReleaseSlot(ctx, attempt.ID)
	return call, err
}

// restart reopens the storage and builds the service anew on it, as a restart of the coordinator
// does. The fakes keep what GitHub and the executor know.
func (s *serviceFixture) restart() {
	s.t.Helper()
	if err := s.st.Close(); err != nil {
		s.t.Fatalf("Close() error = %v", err)
	}
	st, err := store.Open(s.dbPath)
	if err != nil {
		s.t.Fatalf("Open() после перезапуска error = %v", err)
	}
	s.t.Cleanup(func() { st.Close() })
	s.fixture.st, s.roles.st = st, st
	s.svc = s.serveWith(s.gh, s.roles)
}

// passesTheReview publishes the verdict PASS of the reviewer on commit during its next call and
// gives the executor the output of that call.
func passesTheReview(f *fixture, commit, link string) {
	f.t.Helper()
	block := verdictBlock(Pass, commit)
	f.publishComment(link, "IC_"+commit[:4]+"-verdict", reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, link)
}

// TestASlotBelongsToACallAndNoWait covers the slot of a task with one slot only: the reserve
// holds it for the first call, every call of a role holds it while it runs, and the wait for the
// checks holds none — the task goes on in the same round with the reviewer's call, and the slot
// is free again when the merge is asked for.
func TestASlotBelongsToACallAndNoWait(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	ctx := context.Background()
	task := s.task.ID
	if !slotHeld(t, s, task) {
		t.Fatal("резерв не держит слот под первый вызов")
	}
	var held []bool
	s.cfg.Slots = 1
	s.svc = s.serveWith(s.gh, slotTakingRoles{Roles: f.roles, st: s.st, held: &held})
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s", got, store.StageWaitingPRCI, headA)
	}
	if !reflect.DeepEqual(held, []bool{true}) {
		t.Errorf("слот во время вызова developer = %v; want слот принадлежал попытке", held)
	}
	if slotHeld(t, s, task) {
		t.Error("слот занят во время ожидания CI; want свободен: ожидание слот не держит")
	}
	if free, err := s.st.FreeSlot(ctx, 1); err != nil || !free {
		t.Errorf("FreeSlot() во время ожидания CI = %t, %v; want свободен для другой задачи", free, err)
	}

	// The checks passed and the reviewer passes the commit: the merge follows in the same round.
	passesTheReview(f, headA, commentA)
	got := stepOf(t, s.round())
	if !reflect.DeepEqual(held, []bool{true, true}) {
		t.Errorf("слот во время вызовов = %v; want оба вызова держали слот попытки", held)
	}
	if got.Stage != store.StageClosing && got.Stage != store.StageDone {
		t.Fatalf("шаг = %+v; want результат подтверждён", got)
	}
	if slotHeld(t, s, task) {
		t.Error("слот занят после мержа; want свободен")
	}
}

// TestAWaitForTheHumanHoldsNoSlot covers the slot while the policy waits for the owner: the
// task holds none, and the rounds that find no answer neither take one nor run a role.
func TestAWaitForTheHumanHoldsNoSlot(t *testing.T) {
	s := serviceFixtureOf(t, nil, true)
	f := s.fixture
	ctx := context.Background()
	f.openPull(headA)
	s.round()
	passesTheReview(f, headA, commentA)
	if got := stepOf(t, s.round()); got.Stage != store.StageNeedsHuman {
		t.Fatalf("шаг = %+v; want %s", got, store.StageNeedsHuman)
	}
	if slotHeld(t, s, s.task.ID) {
		t.Error("слот занят во время ожидания человека; want свободен")
	}
	if free, err := s.st.FreeSlot(ctx, 1); err != nil || !free {
		t.Errorf("FreeSlot() во время ожидания человека = %t, %v; want свободен", free, err)
	}
	calls := len(f.roles.commands)
	stepOf(t, s.round())
	if slotHeld(t, s, s.task.ID) || len(f.roles.commands) != calls {
		t.Errorf("после раунда без ответа слот занят %t, вызовов %d; want свободен и прежние %d",
			slotHeld(t, s, s.task.ID), len(f.roles.commands), calls)
	}
}

// TestAnUnconfirmedStopKeepsTheSlotUntilItIsChecked covers the slot of a call whose stop nobody
// confirmed: the process that ran the role died with the answer lost. The slot stays taken —
// another poll does not take it and no second role is started —, and the check of the stop by the
// next holder frees it; only then does the next round go on.
func TestAnUnconfirmedStopKeepsTheSlotUntilItIsChecked(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	ctx := context.Background()
	f.openPull(headA)
	// The executor cannot say whether the process of the developer stopped.
	f.roles.unknown = true
	f.roles.recheckErr = errors.New("остановка вызова не подтверждена: ответ исполнителя потерян")
	s.round()
	if calls := f.rolesOfCommands(); len(calls) != 1 || calls[0] != runner.RoleDeveloper {
		t.Fatalf("роли вызовов = %q; want один developer", calls)
	}
	if !slotHeld(t, s, s.task.ID) {
		t.Fatal("слот свободен при неподтверждённой остановке; want удержан вызовом")
	}
	if free, err := s.st.FreeSlot(ctx, 1); err != nil || free {
		t.Errorf("FreeSlot() при неподтверждённой остановке = %t, %v; want занят: другой процесс не заходит в чужой слот", free, err)
	}
	s.round()
	if calls := f.rolesOfCommands(); len(calls) != 1 || !slotHeld(t, s, s.task.ID) {
		t.Fatalf("роли вызовов = %q, слот занят %t; want без второго developer и слот по-прежнему удержан",
			calls, slotHeld(t, s, s.task.ID))
	}

	// The next holder checks the call — the recheck loop of the coordinator service — and the
	// confirmed stop frees the slot.
	pending, err := s.st.UnconfirmedCalls(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("UnconfirmedCalls() = %+v, %v; want один вызов", pending, err)
	}
	f.roles.recheckErr = nil
	for _, call := range pending {
		if _, err := f.roles.Recheck(ctx, call); err != nil {
			t.Fatalf("Recheck() error = %v", err)
		}
	}
	if slotHeld(t, s, s.task.ID) {
		t.Error("слот занят после сверки; want освобождён")
	}
	developers := 0
	for _, role := range f.rolesOfCommands() {
		if role == runner.RoleDeveloper {
			developers++
		}
	}
	if developers != 1 {
		t.Errorf("вызовов developer после сверки %d; want один: следующий владелец не повторяет вызов", developers)
	}
}

// TestTheServiceNeedsNewChecksAndAVerdictOnTheFixAndTheChecksOfTheMerge is the example of the
// issue: FAIL on A, the fix B, the squash merge M. On B the checks and the verdict are new ones —
// a verdict on A holds the review —, and on M the required checks of the push to the working
// branch are asked for on their own; until they pass the result is not confirmed and the barrier
// of the branch stands over a restart of the service.
func TestTheServiceNeedsNewChecksAndAVerdictOnTheFixAndTheChecksOfTheMerge(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	s.cfg.MergeMethod = github.MergeSquash
	s.svc = s.serveWith(s.gh, s.roles)
	f := s.fixture
	ctx := context.Background()
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s", got, store.StageWaitingPRCI, headA)
	}
	// FAIL on A: the reviewer publishes the verdict during its call, and the round sends the
	// attempt to the rework. The developer pushes the fix B during the call of the rework.
	fail := verdictBlock(Fail, headA, remarkScenario)
	delete(f.gh.ci, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, fail, func(call store.Call) time.Time { return call.StartedAt })
	f.roles.nextOutput = reviewerOutput(fail, commentA)
	if got := stepOf(t, s.round()); got.Stage != store.StageRework || got.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s после FAIL", got, store.StageRework, headA)
	}
	f.pushDuringRework(headB)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headB {
		t.Fatalf("шаг = %+v; want %s на %s после исправления", got, store.StageWaitingPRCI, headB)
	}
	if roles := f.rolesOfCommands(); len(roles) != 3 || roles[0] != runner.RoleDeveloper ||
		roles[1] != runner.RoleReviewer || roles[2] != runner.RoleDeveloper {
		t.Fatalf("роли вызовов = %q; want developer первой выдачи, reviewer с FAIL и developer доработки", roles)
	}

	// A verdict on A does not pass the review of B: the reviewer is called on B and its verdict
	// is awaited there.
	block := verdictBlock(Pass, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, commentA)
	if got := stepOf(t, s.round()); got.Stage != store.StageReviewing || got.SHA != headB || len(f.gh.merges) != 0 {
		t.Fatalf("шаг = %+v, запросы мержа = %+v; want %s на %s без мержа по вердикту на A", got, f.gh.merges, store.StageReviewing, headB)
	}
	// PASS on B with every open item of the FAIL on A confirmed on B, published during the call
	// of the reviewer on B; the checks of the merge have not started on M. A PASS that leaves the
	// item open counts as FAIL: the round before this one ended in the rework for that reason.
	fixed := verdictBlock(Pass, headB, fixedOnB)
	f.publishComment(commentB, "IC_BBBB", reviewer, fixed, duringCall)
	f.roles.nextOutput = reviewerOutput(fixed, commentB)
	f.setCI(mergeM, notStarted)
	if got := stepOf(t, s.round()); got.Stage != store.StageTargetCI || len(f.gh.merges) != 1 ||
		f.gh.merges[0].method != github.MergeSquash || f.gh.merges[0].head != headB {
		t.Fatalf("шаг = %+v, запросы мержа = %+v; want %s после одного squash-мержа B", got, f.gh.merges, store.StageTargetCI)
	}
	if roles := f.rolesOfCommands(); len(roles) != 5 || roles[3] != runner.RoleReviewer || roles[4] != runner.RoleReviewer {
		t.Errorf("роли вызовов = %q; want два новых вызова reviewer — на B по вердикту A и на B с PASS", roles)
	}
	if _, err := s.st.Closure(ctx, s.attempt.ID); err == nil {
		t.Error("Closure() до проверок M; want записи нет: результат ещё не подтверждён")
	}
	if waits, err := s.st.BranchWaits(ctx, repo, base); err != nil || len(waits) != 1 || waits[0].Merge != mergeM {
		t.Errorf("BranchWaits() = %+v, %v; want барьер на %s", waits, err, mergeM)
	}

	// The restart of the service: the checks of M are still waited for, and the barrier stands.
	s.restart()
	if waits, err := s.st.BranchWaits(ctx, repo, base); err != nil || len(waits) != 1 {
		t.Fatalf("BranchWaits() после рестарта = %+v, %v; want барьер сохранён", waits, err)
	}
	if got := stepOf(t, s.round()); got.Stage != store.StageTargetCI {
		t.Fatalf("шаг после рестарта = %+v; want %s: проверки M ещё не подтверждены", got, store.StageTargetCI)
	}
	f.setCI(mergeM)
	if got := stepOf(t, s.round()); got.Stage != store.StageClosing && got.Stage != store.StageDone {
		t.Fatalf("шаг = %+v; want результат подтверждён проверками M", got)
	}
	closure, err := s.st.Closure(ctx, s.attempt.ID)
	if err != nil || closure.MergeSHA != mergeM || closure.ResultAt.IsZero() {
		t.Errorf("Closure() = %+v, %v; want результат подтверждён на %s", closure, err, mergeM)
	}
	if waits, err := s.st.BranchWaits(ctx, repo, base); err != nil || len(waits) != 0 {
		t.Errorf("BranchWaits() после подтверждения = %+v, %v; want барьер снят", waits, err)
	}
}
