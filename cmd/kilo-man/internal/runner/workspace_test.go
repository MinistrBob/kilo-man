package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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

func TestPrepareCreatesOneWorktreeFromCurrentBase(t *testing.T) {
	origin, repo := project(t)
	seed := filepath.Join(filepath.Dir(repo), "seed")
	if err := os.WriteFile(filepath.Join(seed, "feature.txt"), []byte("новая база\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "add", "--all")
	gitFixture(t, seed, "commit", "--quiet", "-m", "base moved")
	base := gitFixture(t, seed, "rev-parse", "HEAD")
	gitFixture(t, seed, "push", "--quiet", origin, "develop")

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
