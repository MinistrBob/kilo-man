package projectspec

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os/exec"
	"regexp"
	"strings"
)

// Result identifies the two commits and the Git blob they share at Path.
type Result struct {
	Path        string `json:"path"`
	CheckedSHA  string `json:"checked_sha"`
	AcceptedSHA string `json:"accepted_sha"`
	ContentID   string `json:"content_id"`
}

// Check reads the spec from local Git commits, independent of the working tree.
func Check(repo, path, ref, acceptedSHA string) (Result, error) {
	if path == "." || !fs.ValidPath(path) {
		return Result{}, fmt.Errorf("ТЗ %q: ожидается путь к файлу от корня репозитория", path)
	}
	if _, err := hex.DecodeString(acceptedSHA); err != nil || (len(acceptedSHA) != 40 && len(acceptedSHA) != 64) {
		return Result{}, fmt.Errorf("ТЗ %q: укажите полный SHA принятого коммита", path)
	}
	checked, err := resolveCommit(repo, ref)
	if err != nil {
		return Result{}, fmt.Errorf("ТЗ %q: не удалось разрешить проверяемую ссылку %q: %w", path, ref, err)
	}
	accepted, err := resolveCommit(repo, acceptedSHA)
	if err != nil {
		return Result{}, fmt.Errorf("ТЗ %q: не удалось разрешить принятый коммит %q: %w", path, acceptedSHA, err)
	}
	if !strings.EqualFold(acceptedSHA, accepted) {
		return Result{}, fmt.Errorf("ТЗ %q: %q не является полным SHA принятого коммита", path, acceptedSHA)
	}

	checkedContent, blob, err := readSpec(repo, checked, path)
	if err != nil {
		return Result{}, err
	}
	acceptedContent, _, err := readSpec(repo, accepted, path)
	if err != nil {
		return Result{}, err
	}
	if !bytes.Equal(checkedContent, acceptedContent) {
		return Result{}, fmt.Errorf("ТЗ %q: редакции не совпадают (проверяемая %s, принятая %s)", path, checked, accepted)
	}
	return Result{Path: path, CheckedSHA: checked, AcceptedSHA: accepted, ContentID: blob}, nil
}

func resolveCommit(repo, ref string) (string, error) {
	out, err := runGit(repo, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(string(out)), err
}

func readSpec(repo, sha, path string) ([]byte, string, error) {
	out, err := runGit(repo, "ls-tree", "--full-tree", "--format=%(objectmode) %(objectname)", sha, "--", path)
	if err != nil {
		return nil, "", fmt.Errorf("ТЗ %q в коммите %s: не удалось прочитать дерево Git: %w", path, sha, err)
	}
	entry := strings.Fields(string(out))
	if len(entry) == 0 {
		return nil, "", fmt.Errorf("ТЗ %q в коммите %s: файл отсутствует", path, sha)
	}
	if len(entry) != 2 || (entry[0] != "100644" && entry[0] != "100755") {
		return nil, "", fmt.Errorf("ТЗ %q в коммите %s: ожидается обычный файл", path, sha)
	}
	blob := entry[1]
	content, err := runGit(repo, "cat-file", "blob", blob)
	if err != nil {
		return nil, "", fmt.Errorf("ТЗ %q в коммите %s: не удалось прочитать содержимое: %w", path, sha, err)
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, "", fmt.Errorf("ТЗ %q в коммите %s: файл пуст", path, sha)
	}
	if strings.Join(strings.Fields(htmlComment.ReplaceAllString(string(content), "")), " ") == emptyTemplateHeadings {
		return nil, "", fmt.Errorf("ТЗ %q в коммите %s: незаполненный шаблон", path, sha)
	}
	return content, blob, nil
}

// Headings of templates/project/docs/spec.md at dev-pipeline b3fb729.
const emptyTemplateHeadings = "# ТЗ первой версии " +
	"## Для кого и какую задачу решаем " +
	"## Что входит в первую версию " +
	"## Термины " +
	"## Пользовательские сценарии и критерии приёмки " +
	"## Ограничения, ошибки и граничные случаи " +
	"## Что отложено " +
	"## Открытые вопросы"

var htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)

func runGit(repo string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"--no-replace-objects", "--literal-pathspecs", "-C", repo}, args...)...)
	// Partial clones can fetch missing objects even for commands that only read Git objects.
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	out, err := cmd.Output()
	if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) != 0 {
		return nil, fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(exitErr.Stderr)))
	}
	return out, err
}
