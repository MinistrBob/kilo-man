package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
)

// Events of the workflow runs the coordinator observes.
const (
	// EventPullRequest is the CI of a pull request on its head commit.
	EventPullRequest = "pull_request"
	// EventPush is the CI of a push to the target branch.
	EventPush = "push"
)

// CIKey identifies one CI observation: the repository owner/name, the branch and the event
// the workflow runs belong to and the commit they were started for. The checks of a PR on B
// and the push to the target branch on M are different keys, as are the checks of the old
// head A and the new head B of one PR.
type CIKey struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Event  string `json:"event"`
	SHA    string `json:"sha"`
}

// States of one required check and of the whole observation.
const (
	// CISuccess means every required check completed successfully.
	CISuccess = "success"
	// CIPending means a required check is still missing, queued, running or cancelled, so the wait is kept.
	CIPending = "pending"
	// CIFailure means a required check completed with any other conclusion.
	CIFailure = "failure"
)

// ConclusionCancelled is the GitHub conclusion of a job somebody cancelled: it did not pass.
const ConclusionCancelled = "cancelled"

// Check is the observed state of one required check.
type Check struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	Status     string `json:"status"`     // GitHub status of the job, empty when the check is missing
	Conclusion string `json:"conclusion"` // GitHub conclusion of the job, empty until it completes
	URL        string `json:"url"`        // the job page, empty when the check is missing
}

// CI is the observation of the required checks of one CIKey.
type CI struct {
	Key    CIKey   `json:"key"`
	State  string  `json:"state"`
	Checks []Check `json:"checks"`
}

// RequiredChecks matches every name of required against the jobs of the GitHub Actions
// workflow runs started for the key. Runs for another commit, branch or event are ignored
// even when GitHub returns them. A check nobody has started yet, a running check and a
// cancelled check keep the wait. An access or availability failure is returned as the error
// without an observation, apart from the check state.
func (c *Client) RequiredChecks(ctx context.Context, key CIKey, required []string) (CI, error) {
	prefix, err := repoPath(key.Repo)
	if err != nil {
		return CI{}, err
	}
	if key.Branch == "" || key.Event == "" || key.SHA == "" {
		return CI{}, fmt.Errorf("%w: ветка, событие и SHA ключа CI должны быть заполнены, получено %+v", ErrNotFound, key)
	}
	if len(required) == 0 {
		return CI{}, fmt.Errorf("%w: список обязательных проверок пуст", ErrNotFound)
	}
	observation := fmt.Sprintf("CI %s: %s на %s, коммит %s", key.Repo, key.Event, key.Branch, key.SHA)

	type run struct {
		ID         int64  `json:"id"`
		Event      string `json:"event"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
	}
	var runs []run
	query := url.Values{"event": {key.Event}, "branch": {key.Branch}, "head_sha": {key.SHA}}
	if err := c.forEachPage(ctx, prefix+"/actions/runs", query, "workflow_runs", func(item json.RawMessage) error {
		var raw run
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать запуск: %v", ErrUnavailable, err)
		}
		if raw.Event == key.Event && raw.HeadBranch == key.Branch && raw.HeadSHA == key.SHA {
			runs = append(runs, raw)
		}
		return nil
	}); err != nil {
		return CI{}, fmt.Errorf("%s: %w", observation, err)
	}
	// The newest run decides: a reopened PR starts a new run for the same key.
	slices.SortFunc(runs, func(a, b run) int { return cmp.Compare(b.ID, a.ID) })

	type job struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		URL        string `json:"html_url"`
	}
	jobs := make(map[string]job, len(required))
	for _, r := range runs {
		if len(jobs) == len(required) {
			break // every required check is found, the older runs change nothing
		}
		if err := c.forEachPage(ctx, prefix+"/actions/runs/"+strconv.FormatInt(r.ID, 10)+"/jobs", nil, "jobs", func(item json.RawMessage) error {
			var raw job
			if err := json.Unmarshal(item, &raw); err != nil {
				return fmt.Errorf("%w: не удалось разобрать задание: %v", ErrUnavailable, err)
			}
			_, seen := jobs[raw.Name]
			if !seen && slices.Contains(required, raw.Name) {
				jobs[raw.Name] = raw
			}
			return nil
		}); err != nil {
			return CI{}, fmt.Errorf("%s: %w", observation, err)
		}
	}

	ci := CI{Key: key, State: CISuccess, Checks: make([]Check, 0, len(required))}
	for _, name := range required {
		// A check that no run has started is a zero job: nothing has completed.
		raw := jobs[name]
		check := Check{Name: name, State: checkState(raw.Status, raw.Conclusion), Status: raw.Status, Conclusion: raw.Conclusion, URL: raw.URL}
		ci.Checks = append(ci.Checks, check)
		switch check.State {
		case CIFailure:
			ci.State = CIFailure
		case CIPending:
			if ci.State == CISuccess {
				ci.State = CIPending
			}
		}
	}
	return ci, nil
}

// checkState maps the GitHub status and conclusion of one job to a CI state. A job that has
// not completed — missing, queued or running — and a cancelled job keep the wait. Every other
// conclusion, such as failure, timed out or skipped, is a failure: only an explicit success passes.
func checkState(status, conclusion string) string {
	if status != "completed" {
		return CIPending
	}
	switch conclusion {
	case "success":
		return CISuccess
	case ConclusionCancelled:
		return CIPending
	default:
		return CIFailure
	}
}
