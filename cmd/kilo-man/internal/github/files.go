package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// File is one changed file of a pull request. Path is the name the file has in the pull request;
// PreviousPath is the name it had before, when the pull request renames it, and empty otherwise.
// A renaming takes the file away from the former path, so the admission of the merge judges both
// names: a gate or a path outside the allowed ones counts by the former name as by the new one.
type File struct {
	Path         string
	PreviousPath string
}

// PullRequestFiles returns every file the pull request number changes, in the order GitHub lists
// them, page by page, with the former name of a renamed one. A file GitHub lists without a name
// makes the answer unavailable. An access or availability failure is returned as the error
// without a list.
func (c *Client) PullRequestFiles(ctx context.Context, repo string, number int) ([]File, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер pull request должен быть положительным, получено %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	files := []File{}
	if err := c.forEachPage(ctx, prefix+"/pulls/"+strconv.Itoa(number)+"/files", nil, "", func(item json.RawMessage) error {
		var raw struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать файл: %v", ErrUnavailable, err)
		}
		if raw.Filename == "" {
			return fmt.Errorf("%w: файл без имени", ErrUnavailable)
		}
		files = append(files, File{Path: raw.Filename, PreviousPath: raw.PreviousFilename})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("PR %s#%d: файлы: %w", repo, number, err)
	}
	return files, nil
}
