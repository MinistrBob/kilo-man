package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ErrNoWorktree means the coordinator cannot read the worktree of the task: in the container
// mode it lives in the container of the call.
var ErrNoWorktree = errors.New("worktree задачи недоступен координатору")

// Limits of the contents of the files outside the index in one snapshot: a file above
// freshFileLimit, and every file once freshTotalLimit is spent, keeps its name with a note
// instead of the content.
const (
	freshFileLimit  = 64 << 10
	freshTotalLimit = 1 << 20
)

// Changes is what the worktree of a task holds at the moment of the question: the branch as git
// names it, the commit it stands on and the uncommitted changes — the diff against that commit
// and the files that were not added to the index, with their contents as far as the limits allow.
type Changes struct {
	Branch string
	Head   string
	Diff   string
}

// Changes reads the uncommitted changes of the worktree of the task for the snapshot at the stop
// of a call: nobody edits the worktree any more once the stop of the call is confirmed. The
// index is not touched. In the container mode the worktree lives in the container of the call,
// which the run removed once it confirmed the stop, so nothing can be read: ErrNoWorktree says
// so.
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
	// Separated by NUL, a name comes as it is in the worktree, whatever characters it holds.
	listed, err := git(ctx, workspace.Path, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return Changes{}, fmt.Errorf("файлы вне индекса в %s: %w", workspace.Path, err)
	}
	if fresh := freshNames(listed); len(fresh) > 0 {
		diff = strings.TrimSpace(diff + "\n\nФайлы вне индекса:\n" + strings.Join(fresh, "\n") + "\n" +
			freshFiles(workspace.Path, fresh))
	}
	return Changes{Branch: branch, Head: head, Diff: diff}, nil
}

// freshNames splits the names git listed, separated by NUL.
func freshNames(listed string) []string {
	var names []string
	for _, name := range strings.Split(listed, "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// freshFiles returns the contents of the files outside the index, each under a header with its
// name, as far as the limits allow. A symlink, a file that is not text, a file above
// freshFileLimit and every file after freshTotalLimit is spent keeps its name with a note
// instead of the content.
func freshFiles(path string, names []string) string {
	var out strings.Builder
	total := 0
	for _, name := range names {
		content, note, err := readFresh(filepath.Join(path, name))
		switch {
		case err != nil:
			note = "содержимое не сохранено: " + err.Error()
		case note != "":
		case total+len(content) > freshTotalLimit:
			note = "содержимое не сохранено: предел объёма снимка исчерпан"
		default:
			total += len(content)
		}
		fmt.Fprintf(&out, "\n=== %s ===\n", name)
		if note != "" {
			fmt.Fprintf(&out, "%s\n", note)
			continue
		}
		out.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			out.WriteString("\n")
		}
	}
	return out.String()
}

// readFresh reads one file outside the index of the worktree: its content, or a note why the
// content is not kept. The file is read apart from the index, and no more than the limit.
func readFresh(file string) (content, note string, err error) {
	info, err := os.Lstat(file)
	if err != nil {
		return "", "", err
	}
	switch mode := info.Mode(); {
	case mode&os.ModeSymlink != 0:
		return "", "содержимое не сохранено: символическая ссылка", nil
	case !mode.IsRegular():
		return "", "содержимое не сохранено: не обычный файл", nil
	case info.Size() > freshFileLimit:
		return "", fmt.Sprintf("содержимое не сохранено: %d байт, предел %d", info.Size(), freshFileLimit), nil
	}
	opened, err := os.Open(file)
	if err != nil {
		return "", "", err
	}
	defer opened.Close()
	data, err := io.ReadAll(io.LimitReader(opened, freshFileLimit+1))
	if err != nil {
		return "", "", err
	}
	switch {
	case len(data) > freshFileLimit:
		return "", fmt.Sprintf("содержимое не сохранено: больше %d байт", freshFileLimit), nil
	case !utf8.Valid(data) || bytes.ContainsRune(data, 0):
		return "", "содержимое не сохранено: не текст", nil
	}
	return string(data), "", nil
}
