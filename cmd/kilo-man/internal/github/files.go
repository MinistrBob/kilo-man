package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// PullRequestFiles returns the paths of every file the pull request number changes, in the
// order GitHub lists them, page by page. An access or availability failure is returned as
// the error without a list.
func (c *Client) PullRequestFiles(ctx context.Context, repo string, number int) ([]string, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер pull request должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	files := []string{}
	if err := c.forEachPage(ctx, prefix+"/pulls/"+strconv.Itoa(number)+"/files", nil, "", func(item json.RawMessage) error {
		var raw struct {
			Filename string `json:"filename"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать файл: %v", ErrUnavailable, err)
		}
		if raw.Filename == "" {
			return fmt.Errorf("%w: файл без имени", ErrUnavailable)
		}
		files = append(files, raw.Filename)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("PR %s#%d: файлы: %w", repo, number, err)
	}
	return files, nil
}
