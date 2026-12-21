package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestStepHoldBelongsToOneProcessUntilItIsFreed covers the exclusive right to act on an attempt:
// the first owner gets it, another one is refused with ErrStepTaken while the term stands, the
// owner itself takes it again to prolong it, and after the release another process gets it.
func TestStepHoldBelongsToOneProcessUntilItIsFreed(t *testing.T) {
	st, _ := open(t)
	attempt := reservedAttempt(t, st)
	ctx := context.Background()
	hold, takenOver, err := st.TakeStep(ctx, attempt, "coordinator-1", time.Minute)
	if err != nil || takenOver || hold.Owner != "coordinator-1" || hold.AttemptID != attempt ||
		hold.TakenAt.IsZero() || !hold.ExpiresAt.After(hold.TakenAt) {
		t.Fatalf("TakeStep() = %+v, %t, %v; want право процесса coordinator-1 на минуту", hold, takenOver, err)
	}
	if _, _, err := st.TakeStep(ctx, attempt, "cli-2", time.Minute); !errors.Is(err, ErrStepTaken) {
		t.Fatalf("TakeStep() второго процесса error = %v; want %v", err, ErrStepTaken)
	}
	if got, err := st.StepHold(ctx, attempt); err != nil || got.Owner != "coordinator-1" {
		t.Errorf("StepHold() после отказа второго = %+v, %v; want прежний владелец", got, err)
	}
	// The owner itself takes the right again: the term is counted anew, nobody took it over.
	again, takenOver, err := st.TakeStep(ctx, attempt, "coordinator-1", 2*time.Minute)
	if err != nil || takenOver || !again.ExpiresAt.After(hold.ExpiresAt) {
		t.Fatalf("TakeStep() тем же владельцем = %+v, %t, %v; want продлённый срок без перехода права", again, takenOver, err)
	}
	if err := st.ReleaseStep(ctx, attempt, "cli-2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReleaseStep() чужого права error = %v; want %v: право другого владельца остаётся", err, ErrNotFound)
	}
	if got, err := st.StepHold(ctx, attempt); err != nil || got.Owner != "coordinator-1" {
		t.Errorf("StepHold() после освобождения чужим = %+v, %v; want право на месте", got, err)
	}
	if err := st.ReleaseStep(ctx, attempt, "coordinator-1"); err != nil {
		t.Fatalf("ReleaseStep() error = %v", err)
	}
	if _, err := st.StepHold(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("StepHold() после освобождения error = %v; want %v", err, ErrNotFound)
	}
	if err := st.ReleaseStep(ctx, attempt, "coordinator-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReleaseStep() без права error = %v; want %v", err, ErrNotFound)
	}
	if _, _, err := st.TakeStep(ctx, attempt, "cli-2", time.Minute); err != nil {
		t.Fatalf("TakeStep() после освобождения error = %v; want nil", err)
	}
}

// TestStepHoldPassesToTheNextProcessAfterTheTerm covers the recovery after a failure: the holder
// died with the step unfinished and did not free the right. After its term the next process
// takes the right over — the answer says so, and the holder checks the result of the former step
// before it repeats anything. Before the term the right stays with the dead process. The clock
// of the store stands still and the test moves it: the term runs out at a known moment, whatever
// the pace of the runner.
func TestStepHoldPassesToTheNextProcessAfterTheTerm(t *testing.T) {
	st, path := open(t)
	attempt := reservedAttempt(t, st)
	ctx := context.Background()
	clock := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return clock }
	const term = time.Minute
	former, _, err := st.TakeStep(ctx, attempt, "dead-process", term)
	if err != nil {
		t.Fatalf("TakeStep() error = %v", err)
	}
	// Before the term, to its last millisecond, the right stays with the dead process.
	for _, left := range []time.Duration{term, time.Millisecond} {
		clock = former.ExpiresAt.Add(-left)
		if _, _, err := st.TakeStep(ctx, attempt, "next-process", term); !errors.Is(err, ErrStepTaken) {
			t.Errorf("TakeStep() за %s до конца срока error = %v; want %v", left, err, ErrStepTaken)
		}
	}
	clock = former.ExpiresAt // the term has run out

	// The restart of the coordinator on the same database: the right of the dead process is kept
	// and its term has run out.
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	t.Cleanup(func() { again.Close() })
	st = again
	st.now = func() time.Time { return clock }
	holds, err := st.StepHolds(ctx)
	if err != nil || len(holds) != 1 || holds[0] != former || holds[0].ExpiresAt.After(clock) {
		t.Fatalf("StepHolds() после перезапуска = %+v, %v; want право умершего процесса с истёкшим сроком", holds, err)
	}
	hold, takenOver, err := st.TakeStep(ctx, attempt, "next-process", term)
	want := StepHold{AttemptID: attempt, Owner: "next-process", TakenAt: clock, ExpiresAt: clock.Add(term)}
	if err != nil || !takenOver || hold != want {
		t.Fatalf("TakeStep() после истечения срока = %+v, %t, %v; want %+v: право перешло следующему процессу",
			hold, takenOver, err, want)
	}
	if got, err := st.StepHold(ctx, attempt); err != nil || got != hold {
		t.Errorf("StepHold() = %+v, %v; want %+v", got, err, hold)
	}
}

// TestStepHoldRefusesWhatIsNotIdentified covers the right that names nothing: no attempt, no
// owner and no term.
func TestStepHoldRefusesWhatIsNotIdentified(t *testing.T) {
	st, _ := open(t)
	attempt := reservedAttempt(t, st)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"no attempt":   func() error { _, _, err := st.TakeStep(ctx, 0, "owner", time.Minute); return err },
		"not there":    func() error { _, _, err := st.TakeStep(ctx, attempt+99, "owner", time.Minute); return err },
		"no owner":     func() error { _, _, err := st.TakeStep(ctx, attempt, "", time.Minute); return err },
		"no term":      func() error { _, _, err := st.TakeStep(ctx, attempt, "owner", 0); return err },
		"short term":   func() error { _, _, err := st.TakeStep(ctx, attempt, "owner", time.Microsecond); return err },
		"unidentified": func() error { _, err := st.StepHold(ctx, attempt+99); return err },
	} {
		want := ErrInvalid
		if name == "not there" || name == "unidentified" {
			want = ErrNotFound
		}
		if err := call(); !errors.Is(err, want) {
			t.Errorf("%s: error = %v; want %v", name, err, want)
		}
	}
	if holds, err := st.StepHolds(ctx); err != nil || len(holds) != 0 {
		t.Errorf("StepHolds() = %+v, %v; want ни одного права", holds, err)
	}
}

// TestUpdateOfTheM1DatabaseGetsTheStepHolds covers the migration of the right to act on an
// attempt: the copy of the database of M1 gets the table by version 7, and a right survives the
// next opening.
func TestUpdateOfTheM1DatabaseGetsTheStepHolds(t *testing.T) {
	path := copyOfTheM1Database(t)
	ctx := context.Background()
	updated, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы M1 error = %v", err)
	}
	hold, _, err := updated.TakeStep(ctx, 2, "coordinator", time.Minute)
	if err != nil {
		t.Fatalf("TakeStep() после обновления error = %v", err)
	}
	if err := updated.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	defer reopened.Close()
	if got, err := reopened.StepHold(ctx, 2); err != nil || got.Owner != hold.Owner || !got.ExpiresAt.Equal(hold.ExpiresAt) {
		t.Errorf("StepHold() после повторного открытия = %+v, %v; want %+v", got, err, hold)
	}
	applied, err := reopened.Migrations(ctx)
	if err != nil || len(applied) != len(migrations) || applied[len(applied)-1].Version != 7 {
		t.Errorf("Migrations() = %+v, %v; want %d записей с версией 7 в конце", applied, err, len(migrations))
	}
}
