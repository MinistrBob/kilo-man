package github

import (
	"context"
	"fmt"
	"net/url"
)

// BranchHead returns the commit the branch of the repository owner/name stands on as GitHub
// reports it now. The base branch of a pull request is read this way: the base.sha of the pull
// request answer is refreshed by a background job and may lag behind.
func (c *Client) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	prefix, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if branch == "" {
		return "", fmt.Errorf("%w: ветка должна быть заполнена", ErrNotFound)
	}
	var raw struct {
		Name   string `json:"name"`
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := c.get(ctx, prefix+"/branches/"+url.PathEscape(branch), &raw); err != nil {
		return "", fmt.Errorf("ветка %s %s: %w", repo, branch, err)
	}
	if raw.Commit.SHA == "" {
		return "", fmt.Errorf("ветка %s %s: %w: неполный ответ", repo, branch, ErrUnavailable)
	}
	return raw.Commit.SHA, nil
}
