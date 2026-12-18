package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// branchFixture is the clone of the target project with its origin and its seed, the calls of the
// coordinator, the worktree of a task on its branch with a commit of its own pushed to origin,
// and the commit the branch stood on before the update. The working branch has moved on.
type branchFixture struct {
	calls  *Calls
	task   store.Workspace
	before string
	origin string
	seed   string
}

func newBranchFixture(t *testing.T) branchFixture {
	t.Helper()
	// A clean machine: Git has no configuration of its own — no global and no system file, no
	// home directory to read one from, no configuration through the environment and no identity
	// in it —, so the step cannot take the identity of whoever runs the tests.
	empty := t.TempDir()
	for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_SYSTEM": "/dev/null", "GIT_CONFIG_COUNT": "0", "GIT_CONFIG": "/dev/null",
		"HOME": empty, "XDG_CONFIG_HOME": empty, "XDG_CONFIG_DIRS": empty} {
		t.Setenv(name, value)
	}
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
		"EMAIL"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	origin, repo := project(t)
	seed := filepath.Join(filepath.Dir(repo), "seed")
	worktree := filepath.Join(t.TempDir(), "issue-9")
	branch := "feature/9-update"
	workspace := Workspace{Repo: repo, Base: "origin/develop"}
	if err := workspace.Prepare(context.Background(), worktree, branch); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("задача\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, worktree, "add", "--all")
	gitFixture(t, worktree, "commit", "--quiet", "-m", "task")
	gitFixture(t, worktree, "push", "--quiet", "origin", branch)
	before := gitFixture(t, worktree, "rev-parse", "HEAD")

	// The working branch moves on: another change lands in develop.
	if err := os.WriteFile(filepath.Join(seed, "base.txt"), []byte("новая база\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "base moved")
	gitFixture(t, seed, "push", "--quiet", origin, "develop")
	calls, err := NewCalls(nil, nil, workspace, 1, "")
	if err != nil {
		t.Fatalf("NewCalls() error = %v", err)
	}
	f := branchFixture{calls: calls, before: before, origin: origin, seed: seed}
	f.task = store.Workspace{TaskID: 9, Path: worktree, Branch: branch}
	return f
}

// gitFileGone reports whether the path of a Git file does not exist.
func gitFileGone(t *testing.T, worktree, name string) bool {
	t.Helper()
	path := gitFixture(t, worktree, "rev-parse", "--git-path", name)
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	t.Fatalf("stat %s: %v", path, err)
	return false
}

// TestUpdateBranchMergesTheBaseAndPushes covers the update of the branch of the task: the working
// branch is merged into it in the worktree, the commit of the branch is a merge commit with the
// former commit among its parents, the base is among its ancestors, and origin gets the branch.
func TestUpdateBranchMergesTheBaseAndPushes(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	head, err := f.calls.UpdateBranch(ctx, f.task, "origin/develop")
	if err != nil {
		t.Fatalf("UpdateBranch() error = %v", err)
	}
	if head == f.before || gitFixture(t, f.task.Path, "rev-parse", "HEAD") != head {
		t.Errorf("UpdateBranch() = %s, HEAD worktree %s, было %s; want новый коммит в worktree", head,
			gitFixture(t, f.task.Path, "rev-parse", "HEAD"), f.before)
	}
	parents := strings.Fields(gitFixture(t, f.task.Path, "rev-list", "--parents", "-n", "1", "HEAD"))
	if len(parents) != 3 || parents[0] != head || parents[1] != f.before {
		t.Errorf("родители %s = %v; want коммит слияния с прежним коммитом %s среди родителей", head, parents, f.before)
	}
	if out := gitFixture(t, f.task.Path, "merge-base", "--is-ancestor", "origin/develop", "HEAD"); out != "" {
		t.Errorf("новая база не входит в историю ветки: %s", out)
	}
	if pushed := gitFixture(t, f.origin, "rev-parse", f.task.Branch); pushed != head {
		t.Errorf("origin/%s = %s; want %s: ветка отправлена", f.task.Branch, pushed, head)
	}
	if status := gitFixture(t, f.task.Path, "status", "--porcelain"); status != "" {
		t.Errorf("после обновления в worktree изменения:\n%s", status)
	}
	if !gitFileGone(t, f.task.Path, "MERGE_HEAD") {
		t.Error("после обновления MERGE_HEAD на месте: слияние не завершено")
	}
	// The merge commit is made under the identity of the coordinator, whatever Git is configured
	// with on the machine.
	if author := gitFixture(t, f.task.Path, "log", "-1", "--format=%an <%ae>"); author != "kilo-man <kilo-man@localhost>" {
		t.Errorf("автор коммита слияния = %q; want удостоверение КМ kilo-man <kilo-man@localhost>", author)
	}
	// A branch that already holds the base is left as it stands: the commit does not change.
	if again, err := f.calls.UpdateBranch(ctx, f.task, "origin/develop"); err != nil || again != head {
		t.Errorf("повторный UpdateBranch() = %s, %v; want %s без ошибки", again, err, head)
	}
}

// TestUpdateBranchMakesARemovedWorktreeAnew covers the worktree that was removed after the work
// of the task: it is made anew from the branch of the task, on the same path and the same branch,
// and the former commit stays in the history of the branch.
func TestUpdateBranchMakesARemovedWorktreeAnew(t *testing.T) {
	f := newBranchFixture(t)
	if err := os.RemoveAll(f.task.Path); err != nil {
		t.Fatal(err)
	}
	head, err := f.calls.UpdateBranch(context.Background(), f.task, "origin/develop")
	if err != nil {
		t.Fatalf("UpdateBranch() без worktree error = %v", err)
	}
	if err := Verify(context.Background(), f.task.Path, f.task.Branch); err != nil {
		t.Errorf("Verify() после обновления error = %v", err)
	}
	if ancestors := gitFixture(t, f.task.Path, "merge-base", "--is-ancestor", f.before, "HEAD"); ancestors != "" {
		t.Errorf("прежний коммит %s не входит в историю восстановленной ветки", f.before)
	}
	if head == f.before {
		t.Error("ветка не обновлена")
	}
}

// TestUpdateBranchRefusesAConflictAndADirtyWorktree covers the two answers that leave the
// worktree as it was: a merge that conflicts is taken back — the state of the worktree does not
// change, no merge is left open and nothing is pushed —, and a worktree with uncommitted changes
// is refused before anything is merged.
func TestUpdateBranchRefusesAConflictAndADirtyWorktree(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	// The same line changes in the base and in the task: the merge conflicts.
	gitFixture(t, f.task.Path, "fetch", "--quiet", "origin")
	if err := os.WriteFile(filepath.Join(f.task.Path, "README.md"), []byte("ТП, правка задачи\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.task.Path, "add", "--all")
	gitFixture(t, f.task.Path, "commit", "--quiet", "-m", "task edits README")
	gitFixture(t, f.task.Path, "push", "--quiet", "origin", f.task.Branch)
	task := gitFixture(t, f.task.Path, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(f.seed, "README.md"), []byte("ТП, правка базы\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.seed, "add", "--all")
	gitFixture(t, f.seed, "commit", "--quiet", "-m", "base edits README")
	gitFixture(t, f.seed, "push", "--quiet", f.origin, "develop")

	if _, err := f.calls.UpdateBranch(ctx, f.task, "origin/develop"); !errors.Is(err, ErrBranchConflict) {
		t.Fatalf("UpdateBranch() при конфликте error = %v; want %v", err, ErrBranchConflict)
	}
	if status := gitFixture(t, f.task.Path, "status", "--porcelain"); status != "" {
		t.Errorf("после отката слияния в worktree изменения:\n%s", status)
	}
	if !gitFileGone(t, f.task.Path, "MERGE_HEAD") {
		t.Error("слияние не откачено: MERGE_HEAD на месте")
	}
	if pushed := gitFixture(t, f.origin, "rev-parse", f.task.Branch); pushed != task {
		t.Errorf("при конфликте origin/%s = %s; want прежний %s: без push", f.task.Branch, pushed, task)
	}

	// Uncommitted changes in the worktree: nothing is merged.
	if err := os.WriteFile(filepath.Join(f.task.Path, "notes.txt"), []byte("черновик\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.calls.UpdateBranch(ctx, f.task, "origin/develop"); !errors.Is(err, ErrDirtyWorktree) {
		t.Fatalf("UpdateBranch() с незакоммиченными изменениями error = %v; want %v", err, ErrDirtyWorktree)
	}
	if _, err := os.Stat(filepath.Join(f.task.Path, "notes.txt")); err != nil {
		t.Errorf("незакоммиченный файл исчез: %v", err)
	}
}

// noContainers is a Containers that is never asked anything: it only turns the container mode on.
type noContainers struct {
	Containers
}

// TestUpdateBranchIsNotAvailableInContainers covers the container mode: the worktree lives in the
// container of the call, so the coordinator cannot update the branch itself, and the answer names
// ErrNoWorktree; nothing is run. A relative path, an empty branch and an empty base are refused.
func TestUpdateBranchIsNotAvailableInContainers(t *testing.T) {
	calls := &Calls{containers: noContainers{}}
	if _, err := calls.UpdateBranch(context.Background(), store.Workspace{Path: "/work/issue-9", Branch: "feature/9"},
		"origin/develop"); !errors.Is(err, ErrNoWorktree) {
		t.Errorf("UpdateBranch() в контейнерном режиме error = %v; want %v", err, ErrNoWorktree)
	}
	local := &Calls{workspace: Workspace{Repo: "/nowhere"}}
	for _, tc := range []struct {
		name string
		task store.Workspace
		base string
	}{
		{name: "relative", task: store.Workspace{Branch: "feature/9"}, base: "origin/develop"},
		{name: "no branch", task: store.Workspace{Path: "/work/issue-9"}, base: "origin/develop"},
		{name: "no base", task: store.Workspace{Path: "/work/issue-9", Branch: "feature/9"}},
	} {
		if _, err := local.UpdateBranch(context.Background(), tc.task, tc.base); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: UpdateBranch() error = %v; want %v", tc.name, err, ErrInvalid)
		}
	}
}
