// Package runner runs the roles of a task through the installed Kilo CLI in the worktree of the task.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ErrInvalid means a command cannot start a call.
var ErrInvalid = errors.New("недопустимая команда запуска")

// ErrWorkspaceMismatch means the actual directory or branch differs from the assigned one.
var ErrWorkspaceMismatch = errors.New("фактические каталог или ветка отличаются от назначенных")

// ErrCloneBusy means another process or container of the same project held the clone longer
// than the preparation waited for it: the lock stays with the holder.
var ErrCloneBusy = errors.New("общий клон занят")

// ErrGitLocked means git refused the preparation by a lock of another process as many times as
// the pace repeats: the lock stays as it is, and the cause names it.
var ErrGitLocked = errors.New("Git не освободил блокировку другого процесса")

// cloneLock names the file in the clone of the target project whose lock coordinates the
// processes and containers of one project: every preparation opens the same file, and the
// kernel gives the lock to one holder at a time and takes it back when its holder ends, whatever
// way it ended. The file is no lock of Git, and nothing removes it.
const cloneLock = "kilo-man.lock"

// clonePoll is the pause between two attempts on the lock of the clone.
const clonePoll = 50 * time.Millisecond

// lockPace bounds the waits of a preparation for the others: the clone that another process or
// container of the same project holds, and the lock of Git that another process left.
type lockPace struct {
	wait    time.Duration // how long the clone of another holder is waited for
	retries int           // how many times an operation git refused by a lock is repeated
	pause   time.Duration // before every repeat
}

// cloneLockPace is the pace of the deployed coordinator and executor. The lock of Git lasts as
// long as the command of another process in the clone — a fetch, a push, a commit, a gc —, so
// a few seconds between the repeats give it time to end.
var cloneLockPace = lockPace{wait: 2 * time.Minute, retries: 3, pause: 5 * time.Second}

// Workspace prepares the single worktree of a task in the local repository of the target project.
type Workspace struct {
	Repo string   // local clone of the target project
	Base string   // ref of the working branch the task starts from, such as origin/develop
	Lock lockPace // bounds of the waits for the clone and the locks of Git; the zero value is cloneLockPace
}

// pace is the bounds of the waits of the workspace: its own, or the deployed ones.
func (w Workspace) pace() lockPace {
	if w.Lock == (lockPace{}) {
		return cloneLockPace
	}
	return w.Lock
}

// Prepare fetches origin and creates the worktree at path on the new branch from Base. A task
// that already has its worktree on the branch gets no second one: the directory is verified and
// kept with its local changes. The clone is shared by the processes and containers of one
// project, so the preparation runs under their common lock. A lock of Git — of a role, a person
// or a maintenance command in the clone — is waited out a bounded number of times, and before
// every repeat the result of the failed run is read: git may have made the branch before it
// failed. Nothing removes a lock of another process.
func (w Workspace) Prepare(ctx context.Context, path, branch string) error {
	if !filepath.IsAbs(path) || branch == "" {
		return fmt.Errorf("%w: путь worktree должен быть абсолютным, а ветка заполнена, получены %q и %q",
			ErrInvalid, path, branch)
	}
	if present(path) {
		return Verify(ctx, path, branch)
	}
	pace := w.pace()
	for attempt := 0; ; attempt++ {
		err := w.exclusive(ctx, func() error { return w.create(ctx, path, branch) })
		if err == nil {
			return nil
		}
		if !gitLocked(err.Error()) {
			return err
		}
		if attempt >= pace.retries {
			return fmt.Errorf("%w: повторов %d с паузой %s: %w", ErrGitLocked, attempt, pace.pause, err)
		}
		if err := wait(ctx, pace.pause); err != nil {
			return err
		}
		onRepeat(path, attempt+1)
	}
}

// onRepeat is told of every repeat of a preparation that git refused by a lock: the number of
// the repeat and the worktree it is about. The tests count the repeats by it.
var onRepeat = func(path string, repeat int) {}

// exclusive runs the operation under the lock of the clone, as every process and container of
// the project reads and changes the clone under it.
func (w Workspace) exclusive(ctx context.Context, operation func() error) error {
	release, err := lockClone(ctx, w.Repo, w.pace().wait)
	if err != nil {
		return err
	}
	defer release()
	return operation()
}

// create makes the worktree of the task: the clone takes the current base, and the worktree is
// added on the new branch — or on the branch of the task when an earlier run made it already,
// as a run that failed on a lock of Git after git had created the branch. A directory another
// run made meanwhile is left to Verify.
func (w Workspace) create(ctx context.Context, path, branch string) error {
	if present(path) {
		return Verify(ctx, path, branch)
	}
	if _, err := git(ctx, w.Repo, "fetch", "origin"); err != nil {
		return fmt.Errorf("fetch в %s: %w", w.Repo, err)
	}
	add := []string{"worktree", "add"}
	if w.hasBranch(ctx, branch) {
		add = append(add, path, branch)
	} else {
		add = append(add, "-b", branch, path, w.Base)
	}
	if _, err := git(ctx, w.Repo, add...); err != nil {
		return fmt.Errorf("worktree %s на ветке %s от %s: %w", path, branch, w.Base, err)
	}
	return Verify(ctx, path, branch)
}

// hasBranch reports whether the clone has the branch.
func (w Workspace) hasBranch(ctx context.Context, branch string) bool {
	_, err := git(ctx, w.Repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// lockClone takes the lock of the clone of the target project for one operation. The file of
// the lock lies in the clone, so every process and container that sees the clone sees the same
// file, and the kernel gives the lock to one of them at a time — until its holder ends,
// whatever way it ended, so a crashed holder leaves nothing behind. The wait is bounded by
// bound and by ctx. A clone that does not exist is not locked: nothing is shared there, and the
// operation itself names the missing clone.
func lockClone(ctx context.Context, repo string, bound time.Duration) (release func(), err error) {
	name := filepath.Join(repo, ".git", cloneLock)
	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0644)
	if errors.Is(err, fs.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("блокировка клона %s: %w", repo, err)
	}
	deadline := time.Now().Add(bound)
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = file.Close()
			return nil, fmt.Errorf("блокировка клона %s: %w", repo, err)
		}
		if !time.Now().Before(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("%w: блокировка %s удержана дольше %s", ErrCloneBusy, name, bound)
		}
		if err := wait(ctx, clonePoll); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
}

// gitLocked reports whether the output of a failed git command names the lock of another
// process: a lock file exists where git was about to make its own.
func gitLocked(output string) bool {
	return strings.Contains(output, "File exists") &&
		(strings.Contains(output, "lock") || strings.Contains(output, "Unable to create"))
}

// present reports whether path exists, a symbolic link itself included.
func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// wait pauses for d or until ctx ends.
func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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

// git runs git in dir and returns its trimmed output. The language of its messages is fixed:
// gitLocked reads the lock of another process in them.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	command.Env = gitEnvironment()
	out, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// gitEnvironment is the environment of the git commands of the runner with the language of the
// messages fixed to C: git names the lock of another process "File exists" in English alone, and
// the preparation reads it. LC_ALL of the environment goes first, so it is dropped here.
func gitEnvironment() []string {
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "LC_ALL=") && !strings.HasPrefix(value, "LC_MESSAGES=") {
			env = append(env, value)
		}
	}
	return append(env, "LC_ALL=C")
}
