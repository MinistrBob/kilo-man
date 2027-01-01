package github

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Statuses of a comparison of two commits, as GitHub names them: head is the base itself
// (identical), descends from it (ahead), is its ancestor (behind) or leaves it on another line
// (diverged).
const (
	CompareIdentical = "identical"
	CompareAhead     = "ahead"
	CompareBehind    = "behind"
	CompareDiverged  = "diverged"
)

// Comparison is what GitHub says of two commits of one repository — base...head —: Status says
// how head stands towards base, and Commits are the commits head has beyond base, the oldest
// first, with the SHA and the whole message of each. Total is how many of them there are: GitHub
// names the first 250 alone.
type Comparison struct {
	Status   string   `json:"status"`
	AheadBy  int      `json:"ahead_by"`
	BehindBy int      `json:"behind_by"`
	Total    int      `json:"total_commits"`
	Commits  []Commit `json:"commits"`
}

// Commit is one commit of a comparison: its SHA and the message of the commit, the subject with
// its body.
type Commit struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
}

// Compare reads how the commit head of the repository owner/name stands towards the commit
// base with one request: GET /repos/{owner}/{repo}/compare/{base}...{head}. It writes nothing.
// The comparison tells whether a commit of the merge still stands in a branch — the branch is
// compared with the commit —, and what came after it.
func (c *Client) Compare(ctx context.Context, repo, base, head string) (Comparison, error) {
	prefix, err := repoPath(repo)
	if err != nil {
		return Comparison{}, err
	}
	if base == "" || head == "" {
		return Comparison{}, fmt.Errorf("%w: сравниваемые ревизии должны быть заполнены, получены %q и %q", ErrNotFound,
			base, head)
	}
	var raw struct {
		Status   string `json:"status"`
		AheadBy  int    `json:"ahead_by"`
		BehindBy int    `json:"behind_by"`
		Total    int    `json:"total_commits"`
		Commits  []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commits"`
	}
	if err := c.get(ctx, prefix+"/compare/"+url.PathEscape(base)+"..."+url.PathEscape(head), &raw); err != nil {
		return Comparison{}, fmt.Errorf("сравнение %s %s...%s: %w", repo, base, head, err)
	}
	switch raw.Status {
	case CompareIdentical, CompareAhead, CompareBehind, CompareDiverged:
	default:
		return Comparison{}, fmt.Errorf("сравнение %s %s...%s: %w: неполный ответ", repo, base, head, ErrUnavailable)
	}
	compared := Comparison{Status: raw.Status, AheadBy: raw.AheadBy, BehindBy: raw.BehindBy, Total: raw.Total,
		Commits: []Commit{}}
	for _, commit := range raw.Commits {
		compared.Commits = append(compared.Commits, Commit{SHA: commit.SHA, Message: commit.Commit.Message})
	}
	return compared, nil
}

// reverted names the commit of the comparison that takes the commit of the merge back — GitHub
// writes «This reverts commit <sha>» into the message of a revert —, empty when none does. The
// comparison is the one of the commit of the merge with the branch.
func (compared Comparison) reverted(merge string) string {
	for _, commit := range compared.Commits {
		if commit.SHA != merge && strings.Contains(commit.Message, "This reverts commit "+merge) {
			return commit.SHA
		}
	}
	return ""
}

// Stands says whether the commit of the merge still stands in the branch the comparison was
// made with: the branch is the commit itself or descends from it, and nothing after it takes
// the commit back.
func (compared Comparison) Stands(merge string) bool {
	switch compared.Status {
	case CompareIdentical, CompareAhead:
		return compared.reverted(merge) == ""
	}
	return false
}
