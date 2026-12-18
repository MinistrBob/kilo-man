package store

import (
	"context"
	"fmt"
)

// AcceptIssueBody makes the body of the issue the one the attempt works by from now on: the
// owner decided to look the plan and the verdict through by the edited criteria, and the
// admission compares the body of the issue with this one from then on.
func (s *Store) AcceptIssueBody(ctx context.Context, attemptID int64, body string) error {
	if attemptID < 1 {
		return fmt.Errorf("%w: идентификатор попытки должен быть положительным, получен %d", ErrInvalid, attemptID)
	}
	if body == "" {
		return fmt.Errorf("%w: тело issue не может быть пустым", ErrInvalid)
	}
	changed, err := s.db.ExecContext(ctx, `UPDATE attempts SET issue_body = ? WHERE id = ?`, body, attemptID)
	if err != nil {
		return fmt.Errorf("принятие тела issue попыткой %d: %w", attemptID, err)
	}
	if count, err := changed.RowsAffected(); err != nil {
		return fmt.Errorf("принятие тела issue попыткой %d: %w", attemptID, err)
	} else if count == 0 {
		return fmt.Errorf("попытка %d: %w", attemptID, ErrNotFound)
	}
	return nil
}
