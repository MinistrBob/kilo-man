package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PullRequest is the observed state of one pull request. Title and Body are its title and
// its description as GitHub keeps them — the admission reads them for a reference that would
// close an issue when the pull request is merged —, and are empty for the items of the lists.
type PullRequest struct {
	Number     int       `json:"number"`
	State      string    `json:"state"` // open or closed
	Merged     bool      `json:"merged"`
	MergeSHA   string    `json:"merge_commit_sha"` // the commit GitHub named as the result of the merge, for a merged pull request
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"` // the HEAD the next checks and reviews belong to
	BaseBranch string    `json:"base_branch"`
	BaseSHA    string    `json:"base_sha"` // the commit the base branch stood on when the pull request was read
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	URL        string    `json:"url"`
	Comments   []Comment `json:"comments"`
	Reviews    []Review  `json:"reviews"`
}

// Comment is one message of the pull request discussion.
type Comment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	URL       string    `json:"url"`
}

// Review is one entry of the pull request review history.
type Review struct {
	ID          string    `json:"id"`
	Author      string    `json:"author"`
	State       string    `json:"state"` // APPROVED, CHANGES_REQUESTED, COMMENTED or DISMISSED
	Body        string    `json:"body"`
	Commit      string    `json:"commit"` // the HEAD the review was submitted on
	SubmittedAt time.Time `json:"submitted_at"`
	URL         string    `json:"url"`
}

// PullRequest reads the pull request number from the repository owner/name together with
// its discussion and review history. HEAD is what GitHub reports now: a PR that moved from
// A to B is observed on B, while every review keeps the commit it was given on.
func (c *Client) PullRequest(ctx context.Context, repo string, number int) (PullRequest, error) {
	pr, err := c.PullRequestState(ctx, repo, number)
	if err != nil {
		return PullRequest{}, err
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return PullRequest{}, err
	}
	numberPath := strconv.Itoa(number)

	if err := c.forEachPage(ctx, prefix+"/issues/"+numberPath+"/comments", nil, "", func(item json.RawMessage) error {
		var raw struct {
			NodeID string `json:"node_id"`
			User   struct {
				Login string `json:"login"`
			} `json:"user"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"created_at"`
			HTMLURL   string    `json:"html_url"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать комментарий: %v", ErrUnavailable, err)
		}
		pr.Comments = append(pr.Comments, Comment{ID: raw.NodeID, Author: raw.User.Login, Body: raw.Body, CreatedAt: raw.CreatedAt, URL: raw.HTMLURL})
		return nil
	}); err != nil {
		return PullRequest{}, fmt.Errorf("PR %s#%d: обсуждение: %w", repo, number, err)
	}

	if err := c.forEachPage(ctx, prefix+"/pulls/"+numberPath+"/reviews", nil, "", func(item json.RawMessage) error {
		var raw struct {
			NodeID string `json:"node_id"`
			User   struct {
				Login string `json:"login"`
			} `json:"user"`
			State       string    `json:"state"`
			Body        string    `json:"body"`
			CommitID    string    `json:"commit_id"`
			SubmittedAt time.Time `json:"submitted_at"`
			HTMLURL     string    `json:"html_url"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать ревью: %v", ErrUnavailable, err)
		}
		pr.Reviews = append(pr.Reviews, Review{
			ID: raw.NodeID, Author: raw.User.Login, State: raw.State, Body: raw.Body,
			Commit: raw.CommitID, SubmittedAt: raw.SubmittedAt, URL: raw.HTMLURL,
		})
		return nil
	}); err != nil {
		return PullRequest{}, fmt.Errorf("PR %s#%d: история ревью: %w", repo, number, err)
	}
	return pr, nil
}

// PullRequestState reads the pull request number from the repository owner/name with one
// request: whether it is open or closed, merged or not, and the HEAD GitHub reports now — what
// tells a pull request closed by hand from an open one. The discussion and the review history are
// not read: PullRequest gives them.
func (c *Client) PullRequestState(ctx context.Context, repo string, number int) (PullRequest, error) {
	if number <= 0 {
		return PullRequest{}, fmt.Errorf("%w: номер pull request должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return PullRequest{}, err
	}
	var raw struct {
		Number  int    `json:"number"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		Merge   string `json:"merge_commit_sha"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
	}
	if err := c.get(ctx, prefix+"/pulls/"+strconv.Itoa(number), &raw); err != nil {
		return PullRequest{}, fmt.Errorf("PR %s#%d: %w", repo, number, err)
	}
	if raw.Number != number || raw.HTMLURL == "" || raw.Head.Ref == "" || raw.Head.SHA == "" || raw.Base.Ref == "" {
		return PullRequest{}, fmt.Errorf("PR %s#%d: %w: неполный ответ", repo, number, ErrUnavailable)
	}
	return PullRequest{
		Number: raw.Number, State: raw.State, Merged: raw.Merged, MergeSHA: raw.Merge,
		HeadBranch: raw.Head.Ref, HeadSHA: raw.Head.SHA, BaseBranch: raw.Base.Ref, BaseSHA: raw.Base.SHA, URL: raw.HTMLURL,
		Title: raw.Title, Body: raw.Body,
	}, nil
}

// PullRequestByHead returns the open pull request of the repository owner/name whose head is
// the branch head and whose base is the branch base, or ErrNotFound when GitHub shows none.
// The discussion and the review history are not read: PullRequest number gives them.
func (c *Client) PullRequestByHead(ctx context.Context, repo, head, base string) (PullRequest, error) {
	prefix, err := repoPath(repo)
	if err != nil {
		return PullRequest{}, err
	}
	if head == "" || base == "" {
		return PullRequest{}, fmt.Errorf("%w: ветки head и base должны быть заполнены, получены %q и %q", ErrNotFound, head, base)
	}
	owner, _, _ := strings.Cut(repo, "/")
	query := url.Values{"state": {"open"}, "head": {owner + ":" + head}, "base": {base}}
	var pulls []PullRequest
	if err := c.forEachPage(ctx, prefix+"/pulls", query, "", func(item json.RawMessage) error {
		var raw struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"base"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать pull request: %v", ErrUnavailable, err)
		}
		// A pull request of another branch is ignored even when GitHub returns it.
		if raw.Head.Ref != head || raw.Base.Ref != base {
			return nil
		}
		if raw.Number <= 0 || raw.HTMLURL == "" || raw.Head.SHA == "" {
			return fmt.Errorf("PR %s#%d: %w: неполный ответ", repo, raw.Number, ErrUnavailable)
		}
		pulls = append(pulls, PullRequest{Number: raw.Number, State: "open", HeadBranch: raw.Head.Ref,
			HeadSHA: raw.Head.SHA, BaseBranch: raw.Base.Ref, BaseSHA: raw.Base.SHA, URL: raw.HTMLURL})
		return nil
	}); err != nil {
		return PullRequest{}, fmt.Errorf("PR %s: %q → %q: %w", repo, head, base, err)
	}
	if len(pulls) == 0 {
		return PullRequest{}, fmt.Errorf("PR %s: %q → %q: %w", repo, head, base, ErrNotFound)
	}
	return pulls[0], nil
}
