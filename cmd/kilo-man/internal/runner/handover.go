package runner

import (
	"context"
	"errors"
	"sync"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Handover is the executor of the roles for a service that leads many tasks at once. Its Call
// hands the call over to the executor of the call and returns at once: the call comes back
// active, the step that made it ends, and the role works on in its container while the service
// leads the other tasks and polls the label — as many calls run at once as there are slots. A
// run of its own brings the call to its end as the one-shot run of Calls does: it asks the
// executor until the end within the timeout, stops the call and the container, records what it
// learned and gives the slot of the attempt back. A later step of the dispatcher takes the result
// up by the record of the call, which Launched tells apart from a call another process found
// without its entry. The check of a call the run follows leaves it alone, as it leaves a role
// that still works. In the local mode, where the coordinator itself runs the process of the role
// and is the one to stop it, Call waits for the end of the call as Calls does: there the tasks
// are led one call at a time.
type Handover struct {
	*Calls
}

// Call hands the call of the role over to the executor of the call and returns the call, active.
func (h Handover) Call(ctx context.Context, taskID int64, cmd Command) (store.Call, error) {
	return h.Calls.handOver(ctx, taskID, cmd)
}

// handOver is Call for a call that goes on at the executor: the preparation is the same, and in
// the container mode the call is handed over instead of being waited for. In the local mode the
// call runs to its end as Call does.
func (c *Calls) handOver(ctx context.Context, taskID int64, cmd Command) (store.Call, error) {
	started, err := c.prepare(ctx, taskID, cmd)
	if err != nil {
		return store.Call{}, err
	}
	if c.containers == nil {
		return c.callsLocally(ctx, started, cmd)
	}
	return c.callsHandedOver(ctx, started, cmd)
}

// callsHandedOver records the call, creates and starts its container and hands the call to the
// executor. A step that fails before the executor took the call ends the call at once, as the
// one-shot run ends it, and the call comes back as it ended. Otherwise the call goes on at the
// executor: the record stays active with the moment of the post, the slot stays with the attempt,
// and a run of its own follows the call to its end. The call comes back as its record stands.
func (c *Calls) callsHandedOver(ctx context.Context, started prepared, cmd Command) (store.Call, error) {
	attemptID := started.attemptID
	mark, err := newMark()
	if err != nil {
		return store.Call{}, c.giveBack(ctx, attemptID, started.took, err)
	}
	call, err := c.startCall(ctx, attemptID, cmd.Role, mark)
	if err != nil {
		return store.Call{}, c.giveBack(ctx, attemptID, started.took, err)
	}
	executor, reported, note := c.handIn(ctx, call.ID, mark, attemptID, cmd, started.session)
	if note != "" {
		settled, _, err := c.endCall(ctx, call, reported, note)
		if err != nil || settled.State != store.CallStopped {
			return settled, err
		}
		// The role never started, and the stop is confirmed: the slot goes back, as after a call
		// that ran to its end — unless a check gave it back a moment earlier.
		if err := c.store.ReleaseSlot(ctx, attemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return settled, err
		}
		return settled, nil
	}
	c.launched.add(call.ID)
	c.followed.add(attemptID)
	// The step that made the call ends here; the run that follows the call outlives its context
	// and ends with the coordinator itself.
	go c.follow(context.WithoutCancel(ctx), attemptID, cmd, call, executor, reported)
	return c.store.Call(ctx, call.ID)
}

// follow brings a handed-over call to its end without the step that made it, as the one-shot run
// brings its own: it asks the executor until the end within the timeout, stops the call in the
// executor, stops the container and records what it learned — the inspection alone confirms the
// stop, and no check took part. When the executor could not continue the saved session, the role
// is called again without one, in the former worktree with the same message. The slot of the
// attempt stayed with it through every call and is given back at the end. A call the run could
// not confirm stopped keeps the slot, as any unknown stop does, until a check confirms it. The
// coordinator may end before the run does: the call stays as its record stands, and the next
// start checks it as a call a restart cut off.
func (c *Calls) follow(ctx context.Context, attemptID int64, cmd Command, call store.Call,
	executor *ExecutorClient, reported CallState) {
	defer c.followed.remove(attemptID)
	for {
		var notes string
		reported, notes = c.followCall(ctx, executor, call.ID, cmd.Timeout, reported)
		settled, unavailable, err := c.endCall(ctx, call, reported, notes)
		if err != nil || settled.State != store.CallStopped || !unavailable {
			break
		}
		// The saved session was unavailable: the role is called again without one, in the former
		// worktree with the same message, and the slot stays for the repeated call.
		mark, err := newMark()
		if err != nil {
			break
		}
		next, err := c.startCall(ctx, attemptID, cmd.Role, mark)
		if err != nil {
			break
		}
		c.launched.add(next.ID)
		executor, reported, notes = c.handIn(ctx, next.ID, mark, attemptID, cmd, "")
		if notes != "" {
			c.endCall(ctx, next, reported, notes)
			break
		}
		call = next
	}
	// A check of the service or of confirm may have freed the slot a moment earlier: that is the
	// same outcome, not a failure.
	_ = c.store.ReleaseSlot(ctx, attemptID)
}

// Launched reports whether this coordinator handed the call over to the executor of the call: a
// step of this process made it and went on, and the result of the call is to be entered in the
// journal as the result of a call a step made — not as a call another process found without its
// entry. The knowledge lives in this process alone: after a restart every call is one a check
// found, and the journal names it as an interrupted call.
func (c *Calls) Launched(callID int64) bool {
	return c.launched.has(callID)
}

// tracked is a set of identifiers the coordinator keeps in the memory of its process.
type tracked struct {
	mu   sync.Mutex
	keys map[int64]bool
}

func (t *tracked) add(key int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.keys == nil {
		t.keys = map[int64]bool{}
	}
	t.keys[key] = true
}

func (t *tracked) remove(key int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.keys, key)
}

func (t *tracked) has(key int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.keys[key]
}
