package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// StepLease is how one process of the coordinator names its right to act on the attempt of a
// task: Owner tells its processes apart — every process gets its own —, and Term is how long
// the right lives without a renewal. The commands of the command line and the service take the
// right through Hold alike, so they never act on one attempt at the same time.
//
// The term has a lower bound of its own: a prolongation is a write to the storage, and a
// storage that is busy with the writes of other processes keeps the prolongation waiting. A
// term comparable to that wait lets the right run out under load — the holder then gets
// ErrStepLost although nobody took the right over on purpose —, so the term is counted in
// minutes, not in the fractions of a second a step needs.
type StepLease struct {
	Owner string
	Term  time.Duration
}

// ErrStepTaken means another process of the coordinator holds the right to the step.
var ErrStepTaken = store.ErrStepTaken

// ErrStepLost means the right passed to another process while the step ran: its term ran out
// and nobody prolonged it, so the result of the step is not trusted and the attempt is read
// anew by the next holder.
var ErrStepLost = errors.New("право на шаг перешло другому процессу КМ во время шага")

// releaseTimeout bounds the freeing of the right after a step, even when the context of the
// step is over: a right that stays taken keeps the attempt waiting for its term.
const releaseTimeout = 5 * time.Second

// Hold takes the exclusive right to act on the attempt of the task and performs one step under
// it. The right is a record in SQLite, not an open transaction: the step asks GitHub and calls
// the roles as long as it needs, and the storage is free for other processes meanwhile — the
// right is prolonged in the background while the step runs. Another process that asks for the
// right while the step runs gets ErrStepTaken and performs nothing. takenOver reaches the step
// when the right came from a process whose term ran out — it died with its step unfinished —,
// and the step checks the result of that step before it repeats anything. The right is freed
// when the step ends, however it ends; when another process took it over in the meantime the
// step is cut off and its result is dropped with ErrStepLost. A failure of the storage before
// the step names its cause and performs nothing. When the step is over, the slot of the attempt
// is given back if no call of the attempt runs any more (freeTheSlot).
func Hold(ctx context.Context, st *store.Store, taskID int64, lease StepLease,
	step func(ctx context.Context, takenOver bool) (Result, error)) (Result, error) {
	attempt, err := st.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Result{}, err
	}
	_, takenOver, err := st.TakeStep(ctx, attempt.ID, lease.Owner, lease.Term)
	if err != nil {
		return Result{}, err
	}
	return keepRight(ctx, st, attempt.ID, lease, takenOver, step)
}

// keepRight runs the step under the right the owner already holds and prolongs the right until
// the step ends.
func keepRight(ctx context.Context, st *store.Store, attemptID int64, lease StepLease, takenOver bool,
	step func(context.Context, bool) (Result, error)) (Result, error) {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := step(work, takenOver)
		done <- outcome{result: result, err: err}
	}()
	renew := time.NewTicker(lease.Term / 3)
	defer renew.Stop()
	for {
		select {
		case out := <-done:
			release(ctx, st, attemptID, lease.Owner)
			freeTheSlot(ctx, st, attemptID)
			return out.result, out.err
		case <-renew.C:
			if _, _, err := st.TakeStep(ctx, attemptID, lease.Owner, lease.Term); errors.Is(err, store.ErrStepTaken) {
				// Another process took the right over: this step no longer speaks for the attempt.
				// It is cut off where it asks GitHub or the executor next; its answer is not waited
				// for and is dropped.
				cancel()
				return Result{}, fmt.Errorf("попытка %d: %w", attemptID, ErrStepLost)
			}
		}
	}
}

// release frees the right of the owner after the step, with a context of its own: the context
// of the step may be over already.
func release(ctx context.Context, st *store.Store, attemptID int64, owner string) {
	freed, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	_ = st.ReleaseStep(freed, attemptID, owner)
}

// freeTheSlot gives back the slot of the attempt at the end of a step when no call of the attempt
// runs any more. A slot belongs to a call of a role: the reserve takes it for the first call,
// and every wait — for the pull request, for the checks, for the human, for the checks of the
// merge — holds none, so another task can start meanwhile. A call whose stop nobody confirmed
// keeps the slot: ReleaseSlot refuses it with ErrCallActive, and the slot stays until the check
// of the next holder confirms the stop. A slot that is not held gets ErrNotFound and nothing
// happens. A failure of the storage here leaves the slot held: the end of the next step frees it.
func freeTheSlot(ctx context.Context, st *store.Store, attemptID int64) {
	freed, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	_ = st.ReleaseSlot(freed, attemptID)
}

// slotFree reports whether the attempt can start its next call: the slot it holds itself since
// its reserve or its last call serves it, and without one there must be a free slot of the limit.
// The call itself reserves what is free; the check takes nothing.
func (d *Dispatcher) slotFree(ctx context.Context, attemptID int64) (bool, error) {
	if _, err := d.store.Slot(ctx, attemptID); err == nil {
		return true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	return d.store.FreeSlot(ctx, d.config.Slots)
}
