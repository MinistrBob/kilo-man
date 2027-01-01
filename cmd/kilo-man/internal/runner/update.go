package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ErrBranchConflict means the merge of the working branch into the branch of the task conflicts.
// The coordinator solves no conflict: the merge is taken back, and the task waits for the human.
var ErrBranchConflict = errors.New("слияние рабочей ветки в ветку задачи конфликтует")

// ErrDirtyWorktree means the worktree of the task holds changes that were not committed: the
// merge would touch them, so nothing is done until the human looks at them.
var ErrDirtyWorktree = errors.New("в рабочей копии задачи есть незакоммиченные изменения")

// UpdateBranch merges base — the working branch as its remote names it, such as origin/develop —
// into the branch of the task in its worktree and pushes the branch to origin. It returns the
// commit the branch stands on after that; when the branch already held the base it is the commit
// it stood on before. A worktree that was removed is made anew from the branch of the task. A
// worktree with uncommitted changes is refused with ErrDirtyWorktree, and a conflict with
// ErrBranchConflict: nothing is solved, the merge is taken back and the worktree stays as it
// was. The merge commit is made and the push is done under the identity of the coordinator,
// named for the commands of this step alone. The push goes through Git, with the credentials the
// fetch of Prepare runs under; the adapter of GitHub is not asked, so nothing here can start a
// deploy. In the container mode the worktree lives in the container of the call and the answer
// is ErrNoWorktree.
func (c *Calls) UpdateBranch(ctx context.Context, workspace store.Workspace, base string) (string, error) {
	if c.containers != nil {
		return "", fmt.Errorf("%w: в контейнерном режиме worktree задачи лежит в контейнере вызова", ErrNoWorktree)
	}
	path, branch := workspace.Path, workspace.Branch
	if !filepath.IsAbs(path) || branch == "" || base == "" {
		return "", fmt.Errorf("%w: путь worktree должен быть абсолютным, ветка задачи и рабочая ветка — заполнены, получены %q, %q и %q",
			ErrInvalid, path, branch, base)
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		// The worktree was removed: the clone keeps the branch, and a new worktree is made on it —
		// under the lock of the clone, as every preparation: a prune of another task must not
		// take the admin directory of a worktree that is being made.
		if err := c.workspace.exclusive(ctx, func() error {
			if _, err := git(ctx, c.workspace.Repo, "worktree", "prune"); err != nil {
				return fmt.Errorf("чистка рабочих копий в %s: %w", c.workspace.Repo, err)
			}
			if _, err := git(ctx, c.workspace.Repo, "worktree", "add", path, branch); err != nil {
				return fmt.Errorf("worktree %s на ветке %s: %w", path, branch, err)
			}
			return nil
		}); err != nil {
			return "", err
		}
	}
	if err := Verify(ctx, path, branch); err != nil {
		return "", err
	}
	if status, err := git(ctx, path, "status", "--porcelain"); err != nil {
		return "", fmt.Errorf("состояние %s: %w", path, err)
	} else if status != "" {
		return "", fmt.Errorf("%w: %s", ErrDirtyWorktree, path)
	}
	if err := c.workspace.exclusive(ctx, func() error {
		if _, err := git(ctx, c.workspace.Repo, "fetch", "origin"); err != nil {
			return fmt.Errorf("fetch в %s: %w", c.workspace.Repo, err)
		}
		return nil
	}); err != nil {
		return "", err
	}
	if _, err := gitOfTheCoordinator(ctx, path, "merge", "--no-edit", base); err != nil {
		// git names its output in the error; a conflict says so in it.
		if !conflicted(err.Error()) {
			return "", fmt.Errorf("git merge %s в %s: %w", base, path, err)
		}
		// The conflict is not solved: the merge is taken back and the human is asked.
		if _, abort := git(ctx, path, "merge", "--abort"); abort != nil {
			return "", fmt.Errorf("%w: git merge %s в %s: %v; откат слияния не выполнен: %v", ErrBranchConflict, base, path,
				err, abort)
		}
		return "", fmt.Errorf("%w: git merge %s в %s: %v", ErrBranchConflict, base, path, err)
	}
	head, err := git(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("коммит worktree %s: %w", path, err)
	}
	if _, err := gitOfTheCoordinator(ctx, path, "push", "--quiet", "origin", branch); err != nil {
		return "", fmt.Errorf("push ветки %s: %w", branch, err)
	}
	return head, nil
}

// The identity of the coordinator for the commits the update of the branch of the task makes. The
// step names it for its own commands alone: it must not depend on the Git configuration of
// whoever runs the coordinator — a clean machine has none —, and neither the configuration of the
// repository of the project nor the global one is touched.
const (
	coordinatorName  = "kilo-man"
	coordinatorEmail = "kilo-man@localhost"
)

// gitOfTheCoordinator runs git in dir under the identity of the coordinator and returns its
// trimmed output; a failed command names its output in the error.
func gitOfTheCoordinator(ctx context.Context, dir string, args ...string) (string, error) {
	command := append([]string{"-C", dir, "-c", "user.name=" + coordinatorName, "-c", "user.email=" + coordinatorEmail},
		args...)
	run := exec.CommandContext(ctx, "git", command...)
	run.Env = gitEnvironment()
	out, err := run.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// conflicted reports whether the output of a failed merge names a conflict.
func conflicted(output string) bool {
	return strings.Contains(output, "CONFLICT") || strings.Contains(output, "Automatic merge failed")
}
