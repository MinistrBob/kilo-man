package dispatch

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// blockingStep is a step that tells it started and ends when the test says so.
type blockingStep struct {
	started chan struct{}
	end     chan struct{}
	runs    atomic.Int32
	taken   atomic.Bool
}

func newBlockingStep() *blockingStep {
	return &blockingStep{started: make(chan struct{}, 16), end: make(chan struct{})}
}

func (b *blockingStep) step(ctx context.Context, _ bool) (Result, error) {
	b.runs.Add(1)
	b.started <- struct{}{}
	// The step ends when the test says so, or when its context is over: a test that failed
	// midway does not hang on a step nobody ends.
	select {
	case <-b.end:
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	return Result{Stage: store.StageDeveloping}, nil
}

// holdResult is the answer of one process that asked for the right to the step.
type holdResult struct {
	result Result
	err    error
}

// ask asks for the right to the step in its own process and reports the answer.
func ask(ctx context.Context, f *fixture, owner string, term time.Duration, step func(context.Context, bool) (Result, error)) <-chan holdResult {
	answer := make(chan holdResult, 1)
	go func() {
		result, err := Hold(ctx, f.st, f.task.ID, StepLease{Owner: owner, Term: term}, step)
		answer <- holdResult{result: result, err: err}
	}()
	return answer
}

// answerOf reads the answer of one asked process and fails the test with a diagnosis when it
// does not come in time, instead of hanging.
func answerOf(t *testing.T, asked <-chan holdResult, what string) holdResult {
	t.Helper()
	select {
	case got := <-asked:
		return got
	case <-time.After(30 * time.Second):
		t.Fatalf("%s не ответил за 30 с", what)
		return holdResult{}
	}
}

// startedOf waits until the step tells it started and fails the test with a diagnosis when it
// does not in time — as when the holder was refused before its step began.
func startedOf(t *testing.T, asked <-chan holdResult, step *blockingStep, what string) {
	t.Helper()
	select {
	case <-step.started:
	case got := <-asked:
		t.Fatalf("%s завершился до начала шага: %+v, %v", what, got.result, got.err)
	case <-time.After(30 * time.Second):
		t.Fatalf("шаг %s не начался за 30 с", what)
	}
}

// TestTwoProcessesDoNotPerformOneStepTwice is the race of the service and a command of the
// command line over one attempt: the process that got the right performs the step, the other
// one gets ErrStepTaken and performs nothing, and the right is free again when the step ended.
func TestTwoProcessesDoNotPerformOneStepTwice(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	step := newBlockingStep()
	service := ask(ctx, f, "service", time.Minute, step.step)
	startedOf(t, service, step, "службы")

	// Команда CLI приходит, пока служба ведёт шаг того же шага попытки.
	cli := ask(ctx, f, "cli", time.Minute, step.step)
	got := answerOf(t, cli, "команда CLI")
	if !errors.Is(got.err, ErrStepTaken) || got.result != (Result{}) {
		t.Errorf("Hold() команды CLI = %+v, %v; want %v без результата", got.result, got.err, ErrStepTaken)
	}
	if runs := step.runs.Load(); runs != 1 {
		t.Fatalf("шаг выполнен %d раз; want 1: право принадлежит одному процессу", runs)
	}
	if hold, err := f.st.StepHold(ctx, f.attempt.ID); err != nil || hold.Owner != "service" {
		t.Errorf("StepHold() во время шага = %+v, %v; want право службы", hold, err)
	}

	close(step.end)
	if got := answerOf(t, service, "служба"); got.err != nil || got.result.Stage != store.StageDeveloping {
		t.Errorf("Hold() службы = %+v, %v; want результат шага", got.result, got.err)
	}
	if _, err := f.st.StepHold(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("StepHold() после шага error = %v; want %v: право освобождено", err, store.ErrNotFound)
	}
	if got := answerOf(t, ask(ctx, f, "cli", time.Minute, func(context.Context, bool) (Result, error) {
		return Result{Stage: store.StageWaitingPR}, nil
	}), "команда CLI после освобождения"); got.err != nil || got.result.Stage != store.StageWaitingPR {
		t.Errorf("Hold() команды CLI после освобождения = %+v, %v; want шаг выполнен", got.result, got.err)
	}
}

// TestProcessesThatAskTogetherGetOneHolder is the race of the polls themselves: several
// processes ask for the right at one moment, and exactly one of them performs the step.
func TestProcessesThatAskTogetherGetOneHolder(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	step := newBlockingStep()
	const processes = 8
	answers := make(chan holdResult, processes)
	for i := 0; i < processes; i++ {
		go func(i int) {
			// Every process is named by its own owner: the owner is what tells the processes apart.
			result, err := Hold(ctx, f.st, f.task.ID, StepLease{Owner: fmt.Sprintf("process-%d", i), Term: time.Minute}, step.step)
			answers <- holdResult{result: result, err: err}
		}(i)
	}
	// The refused processes answer at once; the holder answers when its step ends.
	var refused, performed int
	for refused < processes-1 {
		got := answerOf(t, answers, "процесс, отказанный правом")
		if !errors.Is(got.err, ErrStepTaken) {
			t.Fatalf("ответ до конца шага = %+v, %v; want %v: только один процесс держит право", got.result, got.err, ErrStepTaken)
		}
		refused++
	}
	close(step.end)
	if got := answerOf(t, answers, "процесс, взявший право"); got.err != nil {
		t.Errorf("Hold() держателя = %+v, %v; want шаг выполнен", got.result, got.err)
	} else {
		performed++
	}
	if performed != 1 || refused != processes-1 || step.runs.Load() != 1 {
		t.Errorf("шаг выполнен %d раз, процессов с шагом %d, с отказом %d; want 1, 1 и %d",
			step.runs.Load(), performed, refused, processes-1)
	}
}

// TestTheRightIsProlongedWhileTheStepRuns covers a step longer than the term: the holder keeps
// the right while its step runs, another process is refused all along, and the right does not
// pass to it by the term alone.
func TestTheRightIsProlongedWhileTheStepRuns(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	step := newBlockingStep()
	// The term is a multiple of the time a write to the storage takes under load: a prolongation
	// is a write too, and a term as short as a busy database makes a holder lose its right
	// without any process taking it over on purpose.
	const term = 300 * time.Millisecond
	holder := ask(ctx, f, "service", term, step.step)
	startedOf(t, holder, step, "службы")
	deadline := time.Now().Add(3 * term)
	for i := 0; time.Now().Before(deadline); i++ {
		another := ask(ctx, f, "cli", term, step.step)
		select {
		case got := <-another:
			if !errors.Is(got.err, ErrStepTaken) {
				hold, _ := f.st.StepHold(ctx, f.attempt.ID)
				t.Fatalf("итерация %d: Hold() другого процесса = %+v, %v; want %v; право %+v, шагов %d",
					i, got.result, got.err, ErrStepTaken, hold, step.runs.Load())
			}
		case <-time.After(2 * time.Second):
			hold, _ := f.st.StepHold(ctx, f.attempt.ID)
			t.Fatalf("итерация %d: другой процесс не ответил за 2 с — вошёл в шаг; право %+v, шагов %d",
				i, hold, step.runs.Load())
		}
		time.Sleep(term / 4)
	}
	if hold, err := f.st.StepHold(ctx, f.attempt.ID); err != nil || hold.Owner != "service" ||
		!hold.ExpiresAt.After(time.Now()) {
		t.Errorf("StepHold() = %+v, %v; want продлённое право службы", hold, err)
	}
	close(step.end)
	if got := answerOf(t, holder, "служба"); got.err != nil {
		t.Errorf("Hold() службы = %+v, %v; want шаг завершился без потери права", got.result, got.err)
	}
	if runs := step.runs.Load(); runs != 1 {
		t.Errorf("шаг выполнен %d раз; want 1", runs)
	}
}

// TestTheNextHolderIsToldThatTheFormerOneDied covers the recovery after a failure: the former
// holder died with its right not freed. While its term stands the next process is refused; when
// the term runs out the next process gets the right and its step learns that it was taken over,
// so it checks the result of the former step before it repeats anything. The clock of the store
// stands still and the test moves it: the term runs out at a known moment, whatever the pace of
// the runner.
func TestTheNextHolderIsToldThatTheFormerOneDied(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	clock := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	f.st.Now = func() time.Time { return clock }
	const term = time.Minute
	former, _, err := f.st.TakeStep(ctx, f.attempt.ID, "dead-service", term)
	if err != nil {
		t.Fatalf("TakeStep() умершего процесса error = %v", err)
	}
	var told atomic.Bool
	next := func(_ context.Context, takenOver bool) (Result, error) {
		told.Store(takenOver)
		return Result{Stage: store.StageDeveloping}, nil
	}
	if _, err := Hold(ctx, f.st, f.task.ID, StepLease{Owner: "next-service", Term: term}, next); !errors.Is(err, ErrStepTaken) {
		t.Fatalf("Hold() до истечения срока error = %v; want %v", err, ErrStepTaken)
	}
	if told.Load() {
		t.Fatal("отказанный процесс получил шаг")
	}
	clock = former.ExpiresAt // the term has run out
	if _, err := Hold(ctx, f.st, f.task.ID, StepLease{Owner: "next-service", Term: term}, next); err != nil {
		t.Fatalf("Hold() после истечения срока error = %v; want nil", err)
	}
	if !told.Load() {
		t.Error("шаг следующего процесса не узнал о переходе права: сверка результата прежнего шага не последует")
	}
	// Свежее право не выдаёт себя за переход: тот же владелец продлевает его своим именем.
	if _, err := Hold(ctx, f.st, f.task.ID, StepLease{Owner: "next-service", Term: term}, next); err != nil || told.Load() {
		t.Errorf("Hold() после освобождения = %v, переход %t; want nil, false", err, told.Load())
	}
}

// TestHoldKeepsTheStorageFreeWhileTheStepAsksGitHub covers that the right is a record and not
// an open transaction: while the step asks GitHub, another connection writes to the storage
// without waiting for the step.
func TestHoldKeepsTheStorageFreeWhileTheStepAsksGitHub(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	other, err := store.Open(f.dbPath)
	if err != nil {
		t.Fatalf("Open() второго соединения error = %v", err)
	}
	t.Cleanup(func() { other.Close() })
	step := newBlockingStep()
	holder := ask(ctx, f, "service", time.Minute, step.step)
	startedOf(t, holder, step, "службы")
	// Второе соединение просит право другого процесса: ответ — отказ правом, и он приходит
	// сразу, потому что транзакция взятия права закрыта до начала шага.
	write, cancel := context.WithTimeout(ctx, 2*time.Second)
	if _, _, err := other.TakeStep(write, f.attempt.ID, "cli", time.Millisecond); !errors.Is(err, ErrStepTaken) {
		t.Errorf("TakeStep() второго соединения во время шага error = %v; want %v: отказ правом, а не занятой транзакцией",
			err, ErrStepTaken)
	}
	cancel()
	close(step.end)
	if got := <-holder; got.err != nil {
		t.Errorf("Hold() службы = %+v, %v; want шаг завершился", got.result, got.err)
	}
}
