package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrResourceHeld means a path or a shared resource the issue declares is held by the active
// attempt of another task: its changes are not in the working branch yet and may conflict with
// the changes of the task, so the task waits and nothing is reserved.
var ErrResourceHeld = errors.New("путь или общий ресурс удерживает другая задача")

// Hold is a path or a shared resource one active attempt holds: the key the body of its issue
// declares in its section "Затрагивает", the attempt, its task, the number of that issue and
// the stage the attempt stands in. An attempt holds what its issue declares from the reserve
// until its changes reach the working branch — the merge is confirmed — or it ends without
// success: while a call runs, while the checks of the pull request or of the push are waited
// for and while the human is waited for. The holds are the records of the attempts themselves —
// the stage, the commit of the merge and the body of the issue —, so they survive a restart of
// the coordinator and need no table of their own. The slot of the attempt is another matter:
// it is freed for every wait.
type Hold struct {
	Key       string
	AttemptID int64
	TaskID    int64
	Number    int
	Stage     string
}

// Holds returns the paths and the shared resources the attempt holds at the moment — what the
// body of its issue declares while the attempt is active and has neither merged nor ended
// without success —, or ErrNotFound when the attempt does not exist. An attempt that merged or
// ended holds nothing.
func (s *Store) Holds(ctx context.Context, attemptID int64) ([]string, error) {
	return holdsOf(ctx, s.db, attemptID)
}

// Holder returns the hold that crosses the key — the very key, or a path or a directory it
// lies in or contains —, the hold of the oldest attempt when several do, or ErrNotFound when
// no active attempt holds it.
func (s *Store) Holder(ctx context.Context, key string) (Hold, error) {
	holds, err := holding(ctx, s.db, 0)
	if err != nil {
		return Hold{}, err
	}
	if _, hold, found := crossed(holds, []string{key}); found {
		return hold, nil
	}
	return Hold{}, fmt.Errorf("%q: %w", key, ErrNotFound)
}

// holdsOf returns what the attempt holds, read through the store or a transaction of it.
func holdsOf(ctx context.Context, q querier, attemptID int64) ([]string, error) {
	var state, stage, merge, body string
	err := q.QueryRowContext(ctx, `SELECT state, stage, merge_sha, issue_body FROM attempts WHERE id = ?`, attemptID).
		Scan(&state, &stage, &merge, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("чтение удержаний попытки %d: %w", attemptID, err)
	}
	if state != StateActive || merge != "" || stage == StageUnsuccessful {
		return nil, nil
	}
	return Declared(body), nil
}

// holding lists what the active attempts hold, the oldest attempt first: every key the body of
// the issue of an attempt declares, for the attempts that have not merged and have not ended
// without success — their changes are not in the working branch yet and may conflict with the
// changes of another task. The attempts of the task except are left out: a task reserves what
// its issue declares anew, as a repeated issue after an attempt that ended does.
func holding(ctx context.Context, q querier, except int64) ([]Hold, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.id, a.task_id, t.number, a.stage, a.issue_body
		FROM attempts a JOIN tasks t ON t.id = a.task_id
		WHERE a.state = ? AND a.merge_sha = '' AND a.stage <> ? AND a.task_id <> ?
		ORDER BY a.id`, StateActive, StageUnsuccessful, except)
	if err != nil {
		return nil, fmt.Errorf("чтение удержаний: %w", err)
	}
	defer rows.Close()
	var holds []Hold
	for rows.Next() {
		var hold Hold
		var body string
		if err := rows.Scan(&hold.AttemptID, &hold.TaskID, &hold.Number, &hold.Stage, &body); err != nil {
			return nil, fmt.Errorf("чтение удержаний: %w", err)
		}
		for _, key := range Declared(body) {
			hold.Key = key
			holds = append(holds, hold)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение удержаний: %w", err)
	}
	return holds, nil
}

// crossed returns the first of the keys that crosses a hold — the keys in their order, and
// among the holds the oldest attempt first.
func crossed(holds []Hold, keys []string) (string, Hold, bool) {
	for _, key := range keys {
		for _, hold := range holds {
			if Crosses(key, hold.Key) {
				return key, hold, true
			}
		}
	}
	return "", Hold{}, false
}

// heldIn refuses with ErrResourceHeld when an active attempt of another task holds a path or a
// shared resource the issue of the task declares — the very key or a crossing one, as a file
// inside a declared directory. The check runs inside the transaction of the reserve, as the
// check of the active attempt does: the poll and the command of the command line reserve
// through one operation, and two reserves that cross each other leave one of them the holder.
func heldIn(ctx context.Context, tx *sql.Tx, task Task) error {
	keys := Declared(task.Body)
	if len(keys) == 0 {
		return nil
	}
	holds, err := holding(ctx, tx, task.ID)
	if err != nil {
		return fmt.Errorf("резервирование задачи %d: %w", task.ID, err)
	}
	key, hold, found := crossed(holds, keys)
	if !found {
		return nil
	}
	return fmt.Errorf("%w: %s пересекается с %s задачи #%d (попытка %d, стадия %s): изменения не влиты, "+
		"конфликтующие задачи идут по очереди", ErrResourceHeld, key, hold.Key, hold.Number, hold.AttemptID, hold.Stage)
}
