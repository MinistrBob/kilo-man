package store

import (
	"context"
	"fmt"
)

// BranchWait is one attempt whose merge was asked and confirmed by GitHub and whose result is
// not confirmed yet: the checks of the push to the working branch on the commit of the merge
// are waited for. Until they pass, the working branch takes no next ordinary merge.
type BranchWait struct {
	AttemptID int64
	Number    int    // the pull request that was merged
	Merge     string // the commit GitHub named as the result of the merge
}

// BranchWaits lists the attempts of the repository and the working branch that wait for the
// checks of the push on the commit of their merge, oldest first. The barrier of the branch is
// these records: they stand in SQLite, survive a restart of the coordinator, and leave with the
// confirmation of the result — the attempt goes on to the closing of its issue.
func (s *Store) BranchWaits(ctx context.Context, repo, base string) ([]BranchWait, error) {
	if repo == "" || base == "" {
		return nil, fmt.Errorf("%w: репозиторий и рабочая ветка должны быть названы", ErrInvalid)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, p.number, a.merge_sha
		FROM attempts a JOIN pull_requests p ON p.attempt_id = a.id
		WHERE a.state = ? AND a.stage = ? AND p.repo = ? AND p.base_branch = ?
		ORDER BY a.id`, StateActive, StageTargetCI, repo, base)
	if err != nil {
		return nil, fmt.Errorf("чтение ожиданий целевой ветки: %w", err)
	}
	defer rows.Close()
	var waits []BranchWait
	for rows.Next() {
		var wait BranchWait
		if err := rows.Scan(&wait.AttemptID, &wait.Number, &wait.Merge); err != nil {
			return nil, fmt.Errorf("чтение ожиданий целевой ветки: %w", err)
		}
		waits = append(waits, wait)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение ожиданий целевой ветки: %w", err)
	}
	return waits, nil
}
