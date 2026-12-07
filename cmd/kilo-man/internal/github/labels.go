package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// AddLabels adds the labels to the issue number of the repository owner/name. Labels the
// issue already has stay as they are, so repeating the call changes nothing.
func (c *Client) AddLabels(ctx context.Context, repo string, issue int, labels []string) error {
	if issue <= 0 {
		return fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, issue)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return err
	}
	if len(labels) == 0 {
		return fmt.Errorf("%w: список меток пуст", ErrNotFound)
	}
	body, err := json.Marshal(struct {
		Labels []string `json:"labels"`
	}{labels})
	if err != nil {
		return fmt.Errorf("%w: не удалось собрать метки: %v", ErrUnavailable, err)
	}
	var added []json.RawMessage
	if err := c.post(ctx, prefix+"/issues/"+strconv.Itoa(issue)+"/labels", body, &added); err != nil {
		return fmt.Errorf("issue %s#%d: %w", repo, issue, err)
	}
	return nil
}
