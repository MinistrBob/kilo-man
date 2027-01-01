package dispatch

import (
	"context"
	"errors"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// syncedGitHub is the GitHub adapter of the coordinator with the marks of the sync in the
// store, for the panel of the owner. An access to GitHub begins with the mark of a sync in
// progress and ends with the time of the last successful sync or with the mark of a failure and
// its cause. The answer that an object is missing is a successful sync: GitHub was reached. A
// mark that cannot be written changes nothing for the access itself.
type syncedGitHub struct {
	GitHub
	marks *store.Store
}

// syncGitHub returns the adapter with the marks of the sync. An adapter that carries the marks
// already is returned as it is.
func syncGitHub(st *store.Store, gh GitHub) GitHub {
	if _, marked := gh.(*syncedGitHub); marked {
		return gh
	}
	return &syncedGitHub{GitHub: gh, marks: st}
}

// around performs the access to GitHub with the marks of the sync around it.
func (g *syncedGitHub) around(ctx context.Context, access func() error) error {
	_ = g.marks.SyncStarted(ctx)
	err := access()
	switch {
	case err == nil, errors.Is(err, github.ErrNotFound):
		_ = g.marks.SyncSucceeded(ctx)
	default:
		_ = g.marks.SyncFailed(ctx, err.Error())
	}
	return err
}

// PullRequest reads the pull request with the marks of the sync.
func (g *syncedGitHub) PullRequest(ctx context.Context, repo string, number int) (github.PullRequest, error) {
	var pull github.PullRequest
	err := g.around(ctx, func() error {
		var err error
		pull, err = g.GitHub.PullRequest(ctx, repo, number)
		return err
	})
	return pull, err
}

// PullRequestByHead reads the pull request of the head branch with the marks of the sync.
func (g *syncedGitHub) PullRequestByHead(ctx context.Context, repo, head, base string) (github.PullRequest, error) {
	var pull github.PullRequest
	err := g.around(ctx, func() error {
		var err error
		pull, err = g.GitHub.PullRequestByHead(ctx, repo, head, base)
		return err
	})
	return pull, err
}

// PullRequestState reads the state of the pull request with the marks of the sync.
func (g *syncedGitHub) PullRequestState(ctx context.Context, repo string, number int) (github.PullRequest, error) {
	var pull github.PullRequest
	err := g.around(ctx, func() error {
		var err error
		pull, err = g.GitHub.PullRequestState(ctx, repo, number)
		return err
	})
	return pull, err
}

// IssueState reads the state of the issue with the marks of the sync.
func (g *syncedGitHub) IssueState(ctx context.Context, repo string, number int) (github.Issue, error) {
	var issue github.Issue
	err := g.around(ctx, func() error {
		var err error
		issue, err = g.GitHub.IssueState(ctx, repo, number)
		return err
	})
	return issue, err
}

// Compare reads how a branch stands towards a commit with the marks of the sync.
func (g *syncedGitHub) Compare(ctx context.Context, repo, base, head string) (github.Comparison, error) {
	var compared github.Comparison
	err := g.around(ctx, func() error {
		var err error
		compared, err = g.GitHub.Compare(ctx, repo, base, head)
		return err
	})
	return compared, err
}

// PullRequestFiles reads the changed files with the marks of the sync.
func (g *syncedGitHub) PullRequestFiles(ctx context.Context, repo string, number int) ([]github.File, error) {
	var files []github.File
	err := g.around(ctx, func() error {
		var err error
		files, err = g.GitHub.PullRequestFiles(ctx, repo, number)
		return err
	})
	return files, err
}

// PullRequestCommits reads the messages of the commits with the marks of the sync.
func (g *syncedGitHub) PullRequestCommits(ctx context.Context, repo string, number int) ([]string, error) {
	var messages []string
	err := g.around(ctx, func() error {
		var err error
		messages, err = g.GitHub.PullRequestCommits(ctx, repo, number)
		return err
	})
	return messages, err
}

// BranchHead reads the commit of the branch with the marks of the sync.
func (g *syncedGitHub) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	var head string
	err := g.around(ctx, func() error {
		var err error
		head, err = g.GitHub.BranchHead(ctx, repo, branch)
		return err
	})
	return head, err
}

// Issue reads the issue with the marks of the sync.
func (g *syncedGitHub) Issue(ctx context.Context, repo string, number int) (github.Issue, error) {
	var issue github.Issue
	err := g.around(ctx, func() error {
		var err error
		issue, err = g.GitHub.Issue(ctx, repo, number)
		return err
	})
	return issue, err
}

// IssueEvents reads the history of the issue with the marks of the sync.
func (g *syncedGitHub) IssueEvents(ctx context.Context, repo string, number int) ([]github.Event, error) {
	var events []github.Event
	err := g.around(ctx, func() error {
		var err error
		events, err = g.GitHub.IssueEvents(ctx, repo, number)
		return err
	})
	return events, err
}

// RequiredChecks reads the checks with the marks of the sync.
func (g *syncedGitHub) RequiredChecks(ctx context.Context, key github.CIKey, required []github.Required) (github.CI, error) {
	var ci github.CI
	err := g.around(ctx, func() error {
		var err error
		ci, err = g.GitHub.RequiredChecks(ctx, key, required)
		return err
	})
	return ci, err
}

// Merge asks for the merge with the marks of the sync.
func (g *syncedGitHub) Merge(ctx context.Context, repo string, number int, expectedHead, method string) (string, error) {
	var merge string
	err := g.around(ctx, func() error {
		var err error
		merge, err = g.GitHub.Merge(ctx, repo, number, expectedHead, method)
		return err
	})
	return merge, err
}

// CloseIssue asks for the closing of the issue with the marks of the sync.
func (g *syncedGitHub) CloseIssue(ctx context.Context, repo string, number int) error {
	return g.around(ctx, func() error { return g.GitHub.CloseIssue(ctx, repo, number) })
}

// AddLabels sets the labels with the marks of the sync.
func (g *syncedGitHub) AddLabels(ctx context.Context, repo string, issue int, labels []string) error {
	return g.around(ctx, func() error { return g.GitHub.AddLabels(ctx, repo, issue, labels) })
}

// RemoveLabels takes the labels off with the marks of the sync.
func (g *syncedGitHub) RemoveLabels(ctx context.Context, repo string, issue int, labels []string) error {
	return g.around(ctx, func() error { return g.GitHub.RemoveLabels(ctx, repo, issue, labels) })
}

// Comments reads the discussion with the marks of the sync.
func (g *syncedGitHub) Comments(ctx context.Context, repo string, number int) ([]github.Comment, error) {
	var comments []github.Comment
	err := g.around(ctx, func() error {
		var err error
		comments, err = g.GitHub.Comments(ctx, repo, number)
		return err
	})
	return comments, err
}

// IssueLabels reads the labels of the issue with the marks of the sync.
func (g *syncedGitHub) IssueLabels(ctx context.Context, repo string, number int) ([]string, error) {
	var labels []string
	err := g.around(ctx, func() error {
		var err error
		labels, err = g.GitHub.IssueLabels(ctx, repo, number)
		return err
	})
	return labels, err
}
