package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

func TestChangesReportTheUncommittedChangesOfTheWorktree(t *testing.T) {
	// Снимок локального диффа на остановке вызова: ветка, коммит и незакоммиченные правки —
	// изменение отслеживаемого файла и новый файл, который не попал в индекс, с содержимым.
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

	write := func(name string, content []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(worktree, name), content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", []byte("ТП\nновая строка\n"))
	write("draft.txt", []byte("черновик без перевода строки"))
	if err := os.Symlink("README.md", filepath.Join(worktree, "link")); err != nil {
		t.Fatal(err)
	}
	// Файл сверх предела и нетекстовый файл остаются в снимке именем с причиной.
	write("big.txt", []byte(strings.Repeat("a", freshFileLimit+1)))
	write("note.txt", []byte{0, 1, 2, 255})

	changed, err := calls.Changes(ctx, workspace)
	if err != nil || changed.Branch != branch || changed.Head != base {
		t.Fatalf("Changes() = %+v, %v; want та же ветка %s на %s", changed, err, branch, base)
	}
	for _, want := range []string{"diff --git a/README.md b/README.md", "+новая строка",
		"Файлы вне индекса:\nbig.txt\ndraft.txt\nlink\nnote.txt",
		"=== draft.txt ===\nчерновик без перевода строки\n",
		fmt.Sprintf("=== big.txt ===\nсодержимое не сохранено: %d байт, предел %d\n", freshFileLimit+1, freshFileLimit),
		"=== note.txt ===\nсодержимое не сохранено: не текст",
		"=== link ===\nсодержимое не сохранено: символическая ссылка\n"} {
		if !strings.Contains(changed.Diff, want) {
			t.Errorf("Diff не содержит %q:\n%s", want, changed.Diff)
		}
	}
	if strings.Contains(changed.Diff, strings.Repeat("a", 100)) {
		t.Errorf("Diff хранит содержимое файла сверх предела:\n%s", changed.Diff)
	}
	// Индекс не тронут: новые файлы как были вне индекса, так и остались.
	if staged := gitFixture(t, worktree, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("в индексе появились %s; want индекс не тронут", staged)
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

func TestFreshFilesKeepContentsWithinTheTotalLimit(t *testing.T) {
	// Суммарный предел: файлы в пределах его сохраняются с содержимым, а после его исчерпания
	// остаются именами с причиной. Читаются сами файлы, индекс не трогается.
	root := t.TempDir()
	const kept = freshTotalLimit / freshFileLimit
	const count = kept + 4
	var names []string
	for index := 0; index < count; index++ {
		name := fmt.Sprintf("part-%02d.txt", index)
		names = append(names, name)
		if err := os.WriteFile(filepath.Join(root, name), []byte(strings.Repeat("b", freshFileLimit)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	out := freshFiles(root, names)
	if got := strings.Count(out, "содержимое не сохранено: предел объёма снимка исчерпан"); got != count-kept {
		t.Errorf("файлов сверх суммарного предела = %d; want %d", got, count-kept)
	}
	for index, want := range []string{"\n=== part-00.txt ===\nbbbb", "\n=== part-15.txt ===\nbbbb"} {
		if !strings.Contains(out, want) {
			t.Errorf("снимок не содержит %q (проверка %d); файлы в пределах хранят содержимое", want, index)
		}
	}
	if !strings.Contains(out, "\n=== part-16.txt ===\nсодержимое не сохранено: предел") {
		t.Errorf("файл после исчерпания предела хранит содержимое: длина снимка %d", len(out))
	}
}
