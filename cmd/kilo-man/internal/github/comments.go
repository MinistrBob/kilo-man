package github

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Comments lists the comments of the discussion of the issue or the pull request number of the
// repository owner/name, oldest first, page by page. GitHub answers the comments of a pull
// request by the list of the comments of its issue: the answer of a human to a notice of the
// coordinator stands in that list, both for an issue and for a pull request. The comments of
// the reviews and the comments of the lines of a pull request are not in it. A comment without
// an identity, without a link or without a time makes the answer unverifiable: a decision
// taken on it could not be referred to. The author is empty when the account is gone.
func (c *Client) Comments(ctx context.Context, repo string, number int) ([]Comment, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер обсуждения должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var comments []Comment
	err = c.forEachPage(ctx, prefix+"/issues/"+strconv.Itoa(number)+"/comments", nil, "", func(item json.RawMessage) error {
		var raw struct {
			NodeID    string    `json:"node_id"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"created_at"`
			HTMLURL   string    `json:"html_url"`
			User      struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать комментарий: %v", ErrUnavailable, err)
		}
		if raw.NodeID == "" || raw.HTMLURL == "" || raw.CreatedAt.IsZero() {
			return incomplete("комментарий без идентичности, ссылки или времени")
		}
		comments = append(comments, Comment{ID: raw.NodeID, Author: raw.User.Login, Body: raw.Body,
			CreatedAt: raw.CreatedAt, URL: raw.HTMLURL})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("обсуждение %s#%d: %w", repo, number, err)
	}
	// The order is checked, not assumed: comments of one second keep the order of GitHub.
	slices.SortStableFunc(comments, func(a, b Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if comments == nil {
		// GitHub answered an empty list: nobody wrote in the discussion, and that is an answer.
		comments = []Comment{}
	}
	return comments, nil
}
