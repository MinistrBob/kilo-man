package store

import (
	"context"
	"fmt"
	"time"
)

// metaSchema keeps what the coordinator knows about itself and no task: the time of the last
// start of a coordinator process and the state of its sync with GitHub. A database of a former
// schema gets the table when the coordinator opens it; a connection for reading only finds
// no marks there until then.
const metaSchema = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Keys of the meta table. An absent key means the mark was never set or was cleared.
const (
	keyStarted     = "coordinator_started_at"
	keySyncStarted = "sync_started_at"
	keySyncOK      = "sync_ok_at"
	keySyncFailed  = "sync_failed_at"
	keySyncError   = "sync_error"
)

// Freshness is what the store knows about the sync of the coordinator with GitHub. Started is
// the time of the last start of a coordinator process, SyncStarted the time the access to
// GitHub began that is still in progress, LastOK the time of the last successful access, and
// FailedAt with Failure the time and the cause of the last access that failed. A zero time
// means the mark is absent.
type Freshness struct {
	Started     time.Time
	SyncStarted time.Time
	LastOK      time.Time
	FailedAt    time.Time
	Failure     string
}

// metaValue is one key of the meta table with its value; an empty value removes the key.
type metaValue struct {
	key, value string
}

// CoordinatorStarted marks the start of a coordinator process. The access to GitHub the former
// process may have left in progress is over: nobody completes it, so its mark is removed.
func (s *Store) CoordinatorStarted(ctx context.Context) error {
	return s.setMeta(ctx, metaValue{keyStarted, formatTime(now())}, metaValue{key: keySyncStarted})
}

// SyncStarted marks the beginning of an access to GitHub.
func (s *Store) SyncStarted(ctx context.Context) error {
	return s.setMeta(ctx, metaValue{keySyncStarted, formatTime(now())})
}

// SyncSucceeded marks the end of an access to GitHub that succeeded: the time of the last
// successful sync moves, and the mark of a failure leaves until the next one.
func (s *Store) SyncSucceeded(ctx context.Context) error {
	return s.setMeta(ctx, metaValue{keySyncOK, formatTime(now())}, metaValue{key: keySyncStarted},
		metaValue{key: keySyncFailed}, metaValue{key: keySyncError})
}

// SyncFailed marks the end of an access to GitHub that failed, with the cause. The marks of the
// last successful sync stay: the panel shows the former data with their time.
func (s *Store) SyncFailed(ctx context.Context, cause string) error {
	return s.setMeta(ctx, metaValue{keySyncFailed, formatTime(now())}, metaValue{keySyncError, cause},
		metaValue{key: keySyncStarted})
}

// setMeta writes the values and removes the keys with an empty value in one transaction.
func (s *Store) setMeta(ctx context.Context, values ...metaValue) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("запись отметок координатора: %w", err)
	}
	defer tx.Rollback()
	for _, value := range values {
		if value.value == "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, value.key); err != nil {
				return fmt.Errorf("запись отметок координатора: %w", err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, value.key, value.value); err != nil {
			return fmt.Errorf("запись отметок координатора: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("запись отметок координатора: %w", err)
	}
	return nil
}

// Freshness returns the marks of the sync with GitHub. A database of the former schema without
// the meta table has no marks: every time is zero.
func (s *Store) Freshness(ctx context.Context) (Freshness, error) {
	var present int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'`).
		Scan(&present); err != nil {
		return Freshness{}, fmt.Errorf("чтение отметок координатора: %w", err)
	}
	if present == 0 {
		return Freshness{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return Freshness{}, fmt.Errorf("чтение отметок координатора: %w", err)
	}
	defer rows.Close()
	marks := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return Freshness{}, fmt.Errorf("чтение отметок координатора: %w", err)
		}
		marks[key] = value
	}
	if err := rows.Err(); err != nil {
		return Freshness{}, fmt.Errorf("чтение отметок координатора: %w", err)
	}
	var fresh Freshness
	mark := func(key string, to *time.Time) error {
		if marks[key] == "" {
			return nil
		}
		parsed, err := parseTime(marks[key])
		*to = parsed
		return err
	}
	for _, err := range []error{
		mark(keyStarted, &fresh.Started), mark(keySyncStarted, &fresh.SyncStarted),
		mark(keySyncOK, &fresh.LastOK), mark(keySyncFailed, &fresh.FailedAt),
	} {
		if err != nil {
			return Freshness{}, fmt.Errorf("чтение отметок координатора: %w", err)
		}
	}
	fresh.Failure = marks[keySyncError]
	return fresh, nil
}
