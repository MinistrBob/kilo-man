package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// shortLock is the pace of the waits of a preparation in the tests: the clone of another holder
// is waited for briefly, and a lock of Git is repeated often and without a long pause.
var shortLock = lockPace{wait: 5 * time.Second, retries: 100, pause: 10 * time.Millisecond}

// gitFixture runs git in dir and returns its trimmed output.
func gitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	config := []string{"-c", "user.name=Test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgSign=false", "-c", "init.defaultBranch=develop"}
	out, err := exec.Command("git", append(append(config, "-C", dir), args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// project prepares a local origin of the target project with develop and its clone.
func project(t *testing.T) (origin, repo string) {
	t.Helper()
	root := t.TempDir()
	origin, repo = filepath.Join(root, "origin.git"), filepath.Join(root, "tp")
	seed := filepath.Join(root, "seed")
	gitFixture(t, root, "init", "--quiet", "--bare", "--template=", origin)
	gitFixture(t, root, "init", "--quiet", "--template=", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("ТП\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "initial")
	gitFixture(t, seed, "push", "--quiet", origin, "develop")
	gitFixture(t, root, "clone", "--quiet", origin, repo)
	return origin, repo
}

// baseMoved pushes a new commit of the working branch to origin and returns its SHA: the clone
// behind it gets the new base from its next fetch.
func baseMoved(t *testing.T, origin, repo string) string {
	t.Helper()
	seed := filepath.Join(filepath.Dir(repo), "seed")
	if err := os.WriteFile(filepath.Join(seed, "feature.txt"), []byte("новая база\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "base moved")
	base := gitFixture(t, seed, "rev-parse", "HEAD")
	gitFixture(t, seed, "push", "--quiet", origin, "develop")
	return base
}

func TestPrepareCreatesOneWorktreeFromCurrentBase(t *testing.T) {
	origin, repo := project(t)
	base := baseMoved(t, origin, repo)

	worktree := filepath.Join(t.TempDir(), "issue-9")
	workspace := Workspace{Repo: repo, Base: "origin/develop"}
	if err := workspace.Prepare(context.Background(), worktree, "feature/9-single-slot"); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if got := gitFixture(t, worktree, "rev-parse", "HEAD"); got != base {
		t.Errorf("ветка начата от %s; want актуальный origin/develop %s", got, base)
	}
	if err := workspace.Prepare(context.Background(), worktree, "feature/9-single-slot"); err != nil {
		t.Errorf("повторный Prepare() error = %v; want тот же worktree", err)
	}
	if listed := gitFixture(t, repo, "worktree", "list", "--porcelain"); strings.Count(listed, "worktree ") != 2 {
		t.Errorf("у клона и задачи %d рабочих каталогов; want 2:\n%s", strings.Count(listed, "worktree "), listed)
	}
	if err := Verify(context.Background(), worktree, "feature/9-single-slot"); err != nil {
		t.Errorf("Verify() после Prepare error = %v", err)
	}

	for _, tc := range []struct{ name, path, branch string }{
		{"relative path", "worktrees/issue-9", "feature/9-relative"},
		{"empty branch", filepath.Join(t.TempDir(), "issue-9"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := workspace.Prepare(context.Background(), tc.path, tc.branch); !errors.Is(err, ErrInvalid) {
				t.Errorf("Prepare(%q, %q) error = %v; want %v", tc.path, tc.branch, err, ErrInvalid)
			}
		})
	}
}

func TestVerifyStopsCallOnMismatch(t *testing.T) {
	ctx := context.Background()
	origin, repo := project(t)
	workspace := Workspace{Repo: repo, Base: "origin/develop"}
	const branch = "feature/9-single-slot"
	worktree := filepath.Join(t.TempDir(), "issue-9")
	if err := workspace.Prepare(ctx, worktree, branch); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "draft.txt"), []byte("незакоммиченная правка\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := Verify(ctx, filepath.Join(t.TempDir(), "missing"), branch); !errors.Is(err, ErrWorkspaceMismatch) {
		t.Errorf("Verify() отсутствующего каталога error = %v; want %v", err, ErrWorkspaceMismatch)
	}

	// Кто-то переключил ветку в worktree задачи до возврата в сессию.
	gitFixture(t, worktree, "checkout", "--quiet", "-b", "feature/9-other")
	if err := Verify(ctx, worktree, branch); !errors.Is(err, ErrWorkspaceMismatch) || !strings.Contains(err.Error(), "feature/9-other") {
		t.Errorf("Verify() на другой ветке error = %v; want %v с именем фактической ветки", err, ErrWorkspaceMismatch)
	}
	if got := gitFixture(t, worktree, "branch", "--show-current"); got != "feature/9-other" {
		t.Errorf("после Verify ветка %s; want прежняя feature/9-other", got)
	}
	if draft, err := os.ReadFile(filepath.Join(worktree, "draft.txt")); err != nil || string(draft) != "незакоммиченная правка\n" {
		t.Errorf("незакоммиченная правка после Verify = %q, %v; want прежняя", draft, err)
	}

	// Назначенный каталог лежит внутри другого рабочего каталога: путь тоже сверяется.
	other := filepath.Join(filepath.Dir(repo), "other")
	gitFixture(t, filepath.Dir(repo), "clone", "--quiet", origin, other)
	nested := filepath.Join(other, "docs")
	if err := os.Mkdir(nested, 0755); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, nested, branch); !errors.Is(err, ErrWorkspaceMismatch) || !strings.Contains(err.Error(), other) {
		t.Errorf("Verify() вложенного каталога error = %v; want %v с фактическим каталогом %s", err, ErrWorkspaceMismatch, other)
	}
}

// gitLockOf puts into the clone the lock another process left: the file stays until the test
// removes it, as until that process ends.
func gitLockOf(t *testing.T, repo, name string) string {
	t.Helper()
	lock := filepath.Join(repo, ".git", name)
	if err := os.MkdirAll(filepath.Dir(lock), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0644); err != nil {
		t.Fatal(err)
	}
	return lock
}

// countRepeats counts the repeats of the preparations of the test by onRepeat.
func countRepeats(t *testing.T) *int {
	t.Helper()
	repeats := 0
	former := onRepeat
	onRepeat = func(string, int) { repeats++ }
	t.Cleanup(func() { onRepeat = former })
	return &repeats
}

// TestPrepareReadsTheResultOfTheRunThatFailedOnALockOfGit covers a lock of Git in the clone that
// does not end: git creates the branch of the task and fails on the lock before the worktree is
// made. Before the repeat the preparation reads what the failed run made — the branch stands,
// so the worktree is added on it and no second branch is asked for, which needs no lock —, and
// ends with one worktree on one branch from the current base while the lock of the other process
// stays where that process left it. Exactly one repeat tells that the first run failed.
func TestPrepareReadsTheResultOfTheRunThatFailedOnALockOfGit(t *testing.T) {
	ctx := context.Background()
	origin, repo := project(t)
	base := baseMoved(t, origin, repo)
	const branch = "feature/9-single-slot"
	workspace := Workspace{Repo: repo, Base: "origin/develop", Lock: shortLock}
	worktree := filepath.Join(t.TempDir(), "issue-9")
	lock := gitLockOf(t, repo, "config.lock")
	repeats := countRepeats(t)

	if err := workspace.Prepare(ctx, worktree, branch); err != nil {
		t.Fatalf("Prepare() error = %v; want подготовка, прочитавшая результат сбоя", err)
	}
	if *repeats != 1 {
		t.Errorf("повторов подготовки = %d; want 1: первый запуск отказал на блокировке, второй читает её результат",
			*repeats)
	}
	if !present(lock) {
		t.Errorf("блокировка %s другого процесса удалена; want сохранена", lock)
	}
	if err := Verify(ctx, worktree, branch); err != nil {
		t.Errorf("Verify() после Prepare error = %v", err)
	}
	if got := gitFixture(t, worktree, "rev-parse", "HEAD"); got != base {
		t.Errorf("ветка начата от %s; want актуальный origin/develop %s", got, base)
	}
	if listed := gitFixture(t, repo, "worktree", "list", "--porcelain"); strings.Count(listed, "worktree ") != 2 {
		t.Errorf("у клона и задачи %d рабочих каталогов; want 2:\n%s", strings.Count(listed, "worktree "), listed)
	}
	if branches := gitFixture(t, repo, "branch", "--list", "--format=%(refname:short)"); branches != "develop\n"+branch {
		t.Errorf("ветки клона = %q; want develop и одна ветка задачи", branches)
	}
}

// TestPrepareReportsTheLockKeptAfterTheRepeats covers a lock of Git that stands in the way of
// every run: the ref of the base is locked while origin moved on, so fetch fails each time. The
// preparation repeats as the pace says and then names the repeats and the lock with ErrGitLocked.
// The lock stays where its process left it, nothing is made, and once the process ends the lock
// the same preparation completes from the current base.
func TestPrepareReportsTheLockKeptAfterTheRepeats(t *testing.T) {
	ctx := context.Background()
	origin, repo := project(t)
	base := baseMoved(t, origin, repo)
	const branch = "feature/9-single-slot"
	workspace := Workspace{Repo: repo, Base: "origin/develop",
		Lock: lockPace{wait: 5 * time.Second, retries: 2, pause: 10 * time.Millisecond}}
	worktree := filepath.Join(t.TempDir(), "issue-9")
	lock := gitLockOf(t, repo, "refs/remotes/origin/develop.lock")
	repeats := countRepeats(t)

	err := workspace.Prepare(ctx, worktree, branch)
	if !errors.Is(err, ErrGitLocked) || !strings.Contains(err.Error(), "повторов 2 с паузой 10ms") ||
		!strings.Contains(err.Error(), "cannot lock ref 'refs/remotes/origin/develop'") {
		t.Errorf("Prepare() error = %v; want %v с числом повторов и причиной блокировки Git", err, ErrGitLocked)
	}
	if *repeats != 2 {
		t.Errorf("повторов подготовки = %d; want 2, как говорит темп", *repeats)
	}
	if !present(lock) {
		t.Errorf("блокировка %s другого процесса удалена; want сохранена", lock)
	}
	if present(worktree) {
		t.Errorf("рабочий каталог %s создан под блокировкой; want не создан", worktree)
	}
	if listed := gitFixture(t, repo, "worktree", "list", "--porcelain"); strings.Count(listed, "worktree ") != 1 {
		t.Errorf("рабочих каталогов %d; want один у клона:\n%s", strings.Count(listed, "worktree "), listed)
	}
	if branches := gitFixture(t, repo, "branch", "--list", "--format=%(refname:short)"); branches != "develop" {
		t.Errorf("ветки клона = %q; want одна develop: под блокировкой ничего не сделано", branches)
	}

	// The process ended and its lock is gone: the same preparation completes.
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Prepare(ctx, worktree, branch); err != nil {
		t.Fatalf("Prepare() после конца блокировки error = %v", err)
	}
	if err := Verify(ctx, worktree, branch); err != nil {
		t.Errorf("Verify() error = %v", err)
	}
	if got := gitFixture(t, worktree, "rev-parse", "HEAD"); got != base {
		t.Errorf("ветка начата от %s; want актуальный origin/develop %s", got, base)
	}
}

// TestLockHelperProcess is the process of another coordinator or of another container of the
// project: it takes the lock of the clone and holds it for KILO_TEST_HOLD, or until it is killed.
func TestLockHelperProcess(t *testing.T) {
	path := os.Getenv("KILO_TEST_LOCK")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		os.Exit(97)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		os.Exit(98)
	}
	fmt.Println("held")
	hold, _ := time.ParseDuration(os.Getenv("KILO_TEST_HOLD"))
	time.Sleep(hold)
	os.Exit(0)
}

// holder starts the process of another holder of the lock and waits until it holds the lock.
// stop ends the holder at once, as a container that is killed, the first time it is called.
func holder(t *testing.T, path string, hold time.Duration) (stop func()) {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	command.Env = append(os.Environ(), "KILO_TEST_LOCK="+path, "KILO_TEST_HOLD="+hold.String())
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "held" {
			ready <- fmt.Errorf("держатель блокировки ответил %q, %v; want held", line, err)
			return
		}
		ready <- nil
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("держатель блокировки не взял её за 10 с")
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = command.Process.Kill()
			_ = command.Wait()
		})
	}
}

// TestTheCloneLockIsSharedByTheProcessesOfTheProject covers the lock of the clone across
// processes, as across the containers of one project that see the same clone: a holder of
// another process makes the preparation wait and go on when the holder ends; a holder that
// outlasts the wait is answered with ErrCloneBusy that names the lock, and its lock stays; a
// holder that died leaves nothing behind — the kernel took the lock back — and the preparation
// goes on at once.
func TestTheCloneLockIsSharedByTheProcessesOfTheProject(t *testing.T) {
	ctx := context.Background()
	_, repo := project(t)
	lock := filepath.Join(repo, ".git", cloneLock)
	workspace := Workspace{Repo: repo, Base: "origin/develop", Lock: shortLock}

	// Another process holds the clone: the preparation waits for it and goes on when it ends.
	stop := holder(t, lock, 400*time.Millisecond)
	worktree := filepath.Join(t.TempDir(), "issue-9")
	started := time.Now()
	if err := workspace.Prepare(ctx, worktree, "feature/9-single-slot"); err != nil {
		t.Fatalf("Prepare() под держателем другого процесса error = %v", err)
	}
	if waited := time.Since(started); waited < 300*time.Millisecond {
		t.Errorf("Prepare() под держателем шёл %s; want не меньше времени держателя", waited)
	}
	stop()

	// The holder outlasts the wait: the cause names the lock, and the lock of the holder stays.
	stop = holder(t, lock, time.Minute)
	defer stop()
	workspace.Lock.wait = 200 * time.Millisecond
	second := filepath.Join(t.TempDir(), "issue-10")
	err := workspace.Prepare(ctx, second, "feature/10-single-slot")
	if !errors.Is(err, ErrCloneBusy) || !strings.Contains(err.Error(), lock) {
		t.Errorf("Prepare() под держателем дольше ожидания error = %v; want %v с путём блокировки", err, ErrCloneBusy)
	}
	if !present(lock) {
		t.Errorf("файл блокировки %s удалён; want на месте: держатель держит его", lock)
	}
	if present(second) {
		t.Errorf("рабочий каталог %s создан без блокировки клона; want не создан", second)
	}

	// The holder died: nothing is left to remove, and the preparation goes on at once.
	stop()
	workspace.Lock.wait = 5 * time.Second
	started = time.Now()
	if err := workspace.Prepare(ctx, second, "feature/10-single-slot"); err != nil {
		t.Fatalf("Prepare() после смерти держателя error = %v", err)
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Errorf("Prepare() после смерти держателя шёл %s; want без ожидания", waited)
	}
}

// TestPrepareOfManyTasksInOneClone covers the start of many tasks at once in one clone, as the
// service starts them in parallel, with the base moved on origin: every fetch has a ref to
// update, so runs without the lock of the clone would collide on it. Every task gets its
// worktree on its own branch from the current base, and no run fails on the lock another run
// left in the clone.
func TestPrepareOfManyTasksInOneClone(t *testing.T) {
	ctx := context.Background()
	origin, repo := project(t)
	base := baseMoved(t, origin, repo)
	workspace := Workspace{Repo: repo, Base: "origin/develop"}
	const tasks = 12
	root := t.TempDir()
	var mu sync.Mutex
	var failures []error
	var group sync.WaitGroup
	for i := 0; i < tasks; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			err := workspace.Prepare(ctx, filepath.Join(root, fmt.Sprintf("issue-%d", i)),
				fmt.Sprintf("feature/%d-issue", i))
			if err != nil {
				mu.Lock()
				failures = append(failures, fmt.Errorf("задача %d: %w", i, err))
				mu.Unlock()
			}
		}(i)
	}
	group.Wait()
	if len(failures) > 0 {
		t.Fatalf("Prepare() параллельных задач = %v; want без отказов", failures)
	}
	if listed := gitFixture(t, repo, "worktree", "list", "--porcelain"); strings.Count(listed, "worktree ") != tasks+1 {
		t.Errorf("рабочих каталогов %d; want %d — по одному на задачу и клон:\n%s", strings.Count(listed, "worktree "),
			tasks+1, listed)
	}
	for i := 0; i < tasks; i++ {
		path, branch := filepath.Join(root, fmt.Sprintf("issue-%d", i)), fmt.Sprintf("feature/%d-issue", i)
		if err := Verify(ctx, path, branch); err != nil {
			t.Errorf("Verify(задача %d) error = %v", i, err)
		}
		if got := gitFixture(t, path, "rev-parse", "HEAD"); got != base {
			t.Errorf("ветка задачи %d начата от %s; want актуальный origin/develop %s", i, got, base)
		}
	}
}
