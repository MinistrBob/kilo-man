package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ErrNoWorktree means the coordinator cannot read the worktree of the task: in the container
// mode it lives in the container of the call.
var ErrNoWorktree = errors.New("worktree задачи недоступен координатору")

// Changes is what the worktree of a task holds at the moment of the question: the branch as git
// names it, the commit it stands on and the uncommitted changes — the diff against that commit
// and, when there are any, the names of the files that were not added to the index.
type Changes struct {
	Branch string
	Head   string
	Diff   string
}

// Changes reads the uncommitted changes of the worktree of the task for the snapshot at the stop
// of a call: nobody edits the worktree any more once the stop of the call is confirmed. In the
// container mode the worktree lives in the container of the call, which the run removed once it
// confirmed the stop, so nothing can be read: ErrNoWorktree says so.
func (c *Calls) Changes(ctx context.Context, workspace store.Workspace) (Changes, error) {
	if c.containers != nil {
		return Changes{}, fmt.Errorf("%w: в контейнерном режиме worktree задачи лежит в контейнере вызова",
			ErrNoWorktree)
	}
	branch, err := git(ctx, workspace.Path, "branch", "--show-current")
	if err != nil {
		return Changes{}, fmt.Errorf("ветка в %s: %w", workspace.Path, err)
	}
	head, err := git(ctx, workspace.Path, "rev-parse", "HEAD")
	if err != nil {
		return Changes{}, fmt.Errorf("коммит worktree %s: %w", workspace.Path, err)
	}
	diff, err := git(ctx, workspace.Path, "diff", "HEAD")
	if err != nil {
		return Changes{}, fmt.Errorf("локальный дифф в %s: %w", workspace.Path, err)
	}
	fresh, err := git(ctx, workspace.Path, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return Changes{}, fmt.Errorf("файлы вне индекса в %s: %w", workspace.Path, err)
	}
	if fresh != "" {
		diff = strings.TrimSpace(diff + "\n\nФайлы вне индекса:\n" + fresh + "\n")
	}
	return Changes{Branch: branch, Head: head, Diff: diff}, nil
}
