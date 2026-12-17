package store

import (
	"context"
	"fmt"
)

// Tasks returns every stored task by its issue number.
func (s *Store) Tasks(ctx context.Context) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, repo_id, issue_id, number, title, body, url, created_at, updated_at
		FROM tasks ORDER BY number`)
	if err != nil {
		return nil, fmt.Errorf("чтение задач: %w", err)
	}
	defer rows.Close()
	var tasks []Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("чтение задач: %w", err)
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение задач: %w", err)
	}
	return tasks, nil
}

// Slots returns the reserved slots by their number.
func (s *Store) Slots(ctx context.Context) ([]Slot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT number, attempt_id, reserved_at FROM slots ORDER BY number`)
	if err != nil {
		return nil, fmt.Errorf("чтение слотов: %w", err)
	}
	defer rows.Close()
	var slots []Slot
	for rows.Next() {
		var slot Slot
		var reserved string
		if err := rows.Scan(&slot.Number, &slot.AttemptID, &reserved); err != nil {
			return nil, fmt.Errorf("чтение слотов: %w", err)
		}
		if slot.ReservedAt, err = parseTime(reserved); err != nil {
			return nil, fmt.Errorf("чтение слотов: %w", err)
		}
		slots = append(slots, slot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение слотов: %w", err)
	}
	return slots, nil
}

// ActiveCalls returns the calls whose process is not confirmed stopped, oldest first: the
// current runs of the roles.
func (s *Store) ActiveCalls(ctx context.Context) ([]Call, error) {
	return s.listCalls(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE state <> ? ORDER BY id`, CallStopped)
}

// AttemptCalls returns every call of the attempt, oldest first.
func (s *Store) AttemptCalls(ctx context.Context, attemptID int64) ([]Call, error) {
	return s.listCalls(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls WHERE attempt_id = ? ORDER BY id`, attemptID)
}

// AllCalls returns every call of every attempt, oldest first; an empty list means no role was
// called yet.
func (s *Store) AllCalls(ctx context.Context) ([]Call, error) {
	return s.listCalls(ctx, `SELECT id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at, stop_checked_at, posted_at, reported_at
		FROM calls ORDER BY id`)
}

// listCalls reads the calls the query selects with its arguments.
func (s *Store) listCalls(ctx context.Context, query string, args ...any) ([]Call, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("чтение вызовов: %w", err)
	}
	defer rows.Close()
	var calls []Call
	for rows.Next() {
		call, err := scanCall(rows)
		if err != nil {
			return nil, fmt.Errorf("чтение вызовов: %w", err)
		}
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение вызовов: %w", err)
	}
	return calls, nil
}
