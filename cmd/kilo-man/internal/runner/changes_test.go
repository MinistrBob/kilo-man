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

func TestChangesReportTheUncommittedChangesOfTheWorktree(t *testing.T) {
	// Снимок локального диффа на остановке вызова: ветка, коммит и незакоммиченные правки —
	// изменение отслеживаемого файла и файл, который не попал в индекс.
	ctx := context.Background()
	_, repo := project(t)
	const branch = "feature/57-stopped"
	worktree := filepath.Join(t.TempDir(), "issue-57")
	if err := (Workspace{Repo: repo, Base: "origin/develop"}).Prepare(ctx, worktree, branch); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	base := gitFixture(t, worktree, "rev-parse", "HEAD")
	calls := &Calls{}
	workspace := store.Workspace{Path: worktree, Branch: branch}

	clean, err := calls.Changes(ctx, workspace)
	if err != nil || clean != (Changes{Branch: branch, Head: base}) {
		t.Fatalf("Changes() чистого worktree = %+v, %v; want ветка %s на %s без диффа", clean, err, branch, base)
	}

	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("ТП\nновая строка\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "draft.txt"), []byte("черновик\n"), 0644); err != nil {
		t.Fatal(err)
	}
	changed, err := calls.Changes(ctx, workspace)
	if err != nil || changed.Branch != branch || changed.Head != base {
		t.Fatalf("Changes() = %+v, %v; want та же ветка %s на %s", changed, err, branch, base)
	}
	for _, want := range []string{"diff --git a/README.md b/README.md", "+новая строка", "Файлы вне индекса:", "draft.txt"} {
		if !strings.Contains(changed.Diff, want) {
			t.Errorf("Diff не содержит %q:\n%s", want, changed.Diff)
		}
	}

	// В контейнерном режиме worktree задачи лежит в контейнере вызова: прочитать его нельзя,
	// и причина говорит об этом, а не о сбое git.
	inContainer := &Calls{containers: &Docker{}}
	if _, err := inContainer.Changes(ctx, workspace); !errors.Is(err, ErrNoWorktree) {
		t.Errorf("Changes() в контейнерном режиме error = %v; want %v", err, ErrNoWorktree)
	}
	// Каталог, в котором git не работает, тоже называет причину.
	if _, err := calls.Changes(ctx, store.Workspace{Path: filepath.Join(t.TempDir(), "missing"), Branch: branch}); err == nil ||
		!strings.Contains(err.Error(), "ветка в") {
		t.Errorf("Changes() отсутствующего каталога error = %v; want причина шага git", err)
	}
}
