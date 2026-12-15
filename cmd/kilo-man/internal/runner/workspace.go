// Package runner runs the roles of a task through the installed Kilo CLI in the worktree of the task.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrInvalid means a command cannot start a call.
var ErrInvalid = errors.New("недопустимая команда запуска")

// ErrWorkspaceMismatch means the actual directory or branch differs from the assigned one.
var ErrWorkspaceMismatch = errors.New("фактические каталог или ветка отличаются от назначенных")

// Workspace prepares the single worktree of a task in the local repository of the target project.
type Workspace struct {
	Repo string // local clone of the target project
	Base string // ref of the working branch the task starts from, such as origin/develop
}

// Prepare fetches origin and creates the worktree at path on the new branch from Base. A task
// that already has its worktree on the branch gets no second one.
func (w Workspace) Prepare(ctx context.Context, path, branch string) error {
	if !filepath.IsAbs(path) || branch == "" {
		return fmt.Errorf("%w: путь worktree должен быть абсолютным, а ветка заполнена, получены %q и %q",
			ErrInvalid, path, branch)
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if _, err := git(ctx, w.Repo, "fetch", "origin"); err != nil {
			return fmt.Errorf("fetch в %s: %w", w.Repo, err)
		}
		if _, err := git(ctx, w.Repo, "worktree", "add", "-b", branch, path, w.Base); err != nil {
			return fmt.Errorf("worktree %s на ветке %s от %s: %w", path, branch, w.Base, err)
		}
	}
	return Verify(ctx, path, branch)
}

// Verify reports that path is a Git worktree on branch. Nothing is checked out or created: on a
// mismatch the call must stop before the first edit.
func Verify(ctx context.Context, path, branch string) error {
	actual, err := git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("%w: %s не является рабочим каталогом Git: %v", ErrWorkspaceMismatch, path, err)
	}
	expected, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(actual) != filepath.Clean(expected) {
		return fmt.Errorf("%w: фактический каталог %s, назначен %s", ErrWorkspaceMismatch, actual, path)
	}
	current, err := git(ctx, path, "branch", "--show-current")
	if err != nil {
		return fmt.Errorf("ветка в %s: %w", path, err)
	}
	if current != branch {
		return fmt.Errorf("%w: фактическая ветка %q в %s, назначена %q", ErrWorkspaceMismatch, current, path, branch)
	}
	return nil
}

// git runs git in dir and returns its trimmed output.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
