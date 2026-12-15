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

// Sources of the required checks. A name alone does not tell them apart: a job of Actions and
// a check of an application of one name are two checks with a state each.
const (
	// SourceActions is a job of the GitHub Actions workflow runs started for the key.
	SourceActions = "github-actions"
	// SourceApp is a check of a third-party application, which reports it as a check run or as
	// a commit status of the commit. A job of Actions never stands for it, whatever its name.
	SourceApp = "github-app"
)

// ConclusionCancelled is the GitHub conclusion of a job somebody cancelled: it did not pass.
const ConclusionCancelled = "cancelled"

// Required is one check the observation has to match: its source and its name. A check of
// SourceActions is matched by name with the jobs of the workflow runs of the key, a check of
// SourceApp by name with the check runs and the commit statuses of the commit of the key.
type Required struct {
	Source string `json:"source"`
	Name   string `json:"name"`
}

// Actions returns the required checks of SourceActions with the names: the form of a list of
// names of jobs of GitHub Actions.
func Actions(names ...string) []Required {
	var required []Required
	for _, name := range names {
		required = append(required, Required{Source: SourceActions, Name: name})
	}
	return required
}

// Check is the observed state of one required check.
type Check struct {
	Source     string `json:"source"`
	Name       string `json:"name"`
	State      string `json:"state"`
	Status     string `json:"status"`     // GitHub status of the job or the check run; a commit status is in_progress while pending and completed otherwise; empty when the check is missing
	Conclusion string `json:"conclusion"` // GitHub conclusion of the job or the check run, the state of a commit status; empty until it completes
	URL        string `json:"url"`        // the page of the job or the check run, the target of a commit status; empty when the check is missing
}

// CI is the observation of the required checks of one CIKey.
type CI struct {
	Key    CIKey   `json:"key"`
	State  string  `json:"state"`
	Checks []Check `json:"checks"`
}

// RequiredChecks matches every required check with GitHub for the key and returns the
// observation with the checks in the order of required, each with the source it was asked
// for. A check of SourceActions is matched with the jobs of the Actions workflow runs started
// for the key: runs for another commit, branch or event are ignored even when GitHub returns
// them. A check of SourceApp is matched by name with the check runs and the commit statuses
// of the commit of the key; a job of Actions that GitHub lists as a check run of the same
// name belongs to SourceActions alone. A check nobody has started yet, a running check and a
// cancelled check keep the wait. An access or availability failure is returned as the error
// without an observation, apart from the check state.
func (c *Client) RequiredChecks(ctx context.Context, key CIKey, required []Required) (CI, error) {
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
	for _, check := range required {
		if check.Source != SourceActions && check.Source != SourceApp {
			return CI{}, fmt.Errorf("%w: источник проверки %q не наблюдается, ожидается %s или %s",
				ErrNotFound, check.Source, SourceActions, SourceApp)
		}
		if check.Name == "" {
			return CI{}, fmt.Errorf("%w: имя обязательной проверки с источником %s не заполнено", ErrNotFound, check.Source)
		}
	}
	observation := fmt.Sprintf("CI %s: %s на %s, коммит %s", key.Repo, key.Event, key.Branch, key.SHA)

	found := make(map[Required]Check, len(required))
	if asked(required, SourceActions) {
		if err := c.actionsChecks(ctx, prefix, key, required, found); err != nil {
			return CI{}, fmt.Errorf("%s: %w", observation, err)
		}
	}
	if asked(required, SourceApp) {
		if err := c.appChecks(ctx, prefix, key, required, found); err != nil {
			return CI{}, fmt.Errorf("%s: %w", observation, err)
		}
	}

	ci := CI{Key: key, State: CISuccess, Checks: make([]Check, 0, len(required))}
	for _, wanted := range required {
		// A check nobody has started is not found: nothing has completed.
		check := found[wanted]
		check.Source, check.Name = wanted.Source, wanted.Name
		if check.State == "" {
			check.State = CIPending
		}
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

// asked reports whether the list names a check of the source.
func asked(required []Required, source string) bool {
	return slices.ContainsFunc(required, func(check Required) bool { return check.Source == source })
}

// actionsChecks reads the workflow runs started for the key and fills found with the checks of
// SourceActions of the list, matched by name with the jobs of their runs. Runs for another
// commit, branch or event are ignored even when GitHub returns them.
func (c *Client) actionsChecks(ctx context.Context, prefix string, key CIKey, required []Required, found map[Required]Check) error {
	names := make([]string, 0, len(required))
	for _, check := range required {
		if check.Source == SourceActions {
			names = append(names, check.Name)
		}
	}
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
		return err
	}
	// The newest run decides: a reopened PR starts a new run for the same key.
	slices.SortFunc(runs, func(a, b run) int { return cmp.Compare(b.ID, a.ID) })

	type job struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		URL        string `json:"html_url"`
	}
	jobs := make(map[string]job, len(names))
	for _, r := range runs {
		if len(jobs) == len(names) {
			break // every required check is found, the older runs change nothing
		}
		if err := c.forEachPage(ctx, prefix+"/actions/runs/"+strconv.FormatInt(r.ID, 10)+"/jobs", nil, "jobs", func(item json.RawMessage) error {
			var raw job
			if err := json.Unmarshal(item, &raw); err != nil {
				return fmt.Errorf("%w: не удалось разобрать задание: %v", ErrUnavailable, err)
			}
			_, seen := jobs[raw.Name]
			if !seen && slices.Contains(names, raw.Name) {
				jobs[raw.Name] = raw
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, name := range names {
		raw := jobs[name]
		found[Required{Source: SourceActions, Name: name}] = Check{State: checkState(raw.Status, raw.Conclusion),
			Status: raw.Status, Conclusion: raw.Conclusion, URL: raw.URL}
	}
	return nil
}

// appChecks reads the check runs and the commit statuses of the commit of the key and fills
// found with the checks of SourceApp of the list. A check run is matched by name, a commit
// status by its context. A check run of another commit, a check run GitHub Actions made for
// its job and a check run without an application are ignored even when the name is the one
// asked for: the source decides, not the name. The newest check run of a name and the newest
// status of a context decide. When an application reports one check both ways, a failure of
// either fails the check and a pending one keeps the wait; otherwise the check run stands for
// the check.
func (c *Client) appChecks(ctx context.Context, prefix string, key CIKey, required []Required, found map[Required]Check) error {
	commit := prefix + "/commits/" + url.PathEscape(key.SHA)
	type checkRun struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		URL        string `json:"html_url"`
		App        struct {
			Slug string `json:"slug"`
		} `json:"app"`
	}
	var listed []checkRun
	if err := c.forEachPage(ctx, commit+"/check-runs", nil, "check_runs", func(item json.RawMessage) error {
		var raw checkRun
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать check run: %v", ErrUnavailable, err)
		}
		if raw.HeadSHA == key.SHA && raw.App.Slug != "" && raw.App.Slug != SourceActions {
			listed = append(listed, raw)
		}
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(listed, func(a, b checkRun) int { return cmp.Compare(b.ID, a.ID) })
	runs := make(map[string]checkRun)
	for _, raw := range listed {
		if _, seen := runs[raw.Name]; !seen {
			runs[raw.Name] = raw
		}
	}

	reported, err := c.commitStatuses(ctx, commit)
	if err != nil {
		return err
	}
	statuses := make(map[string]commitStatus)
	for _, raw := range reported {
		if known, seen := statuses[raw.Context]; !seen || raw.ID > known.ID {
			statuses[raw.Context] = raw
		}
	}

	for _, wanted := range required {
		if wanted.Source != SourceApp {
			continue
		}
		var reports []Check
		if raw, ok := runs[wanted.Name]; ok {
			reports = append(reports, Check{State: checkState(raw.Status, raw.Conclusion),
				Status: raw.Status, Conclusion: raw.Conclusion, URL: raw.URL})
		}
		if raw, ok := statuses[wanted.Name]; ok {
			reports = append(reports, commitStatusCheck(raw.State, raw.TargetURL))
		}
		if len(reports) > 0 {
			found[wanted] = deciding(reports)
		}
	}
	return nil
}

// checkState maps the GitHub status and conclusion of one job or check run to a CI state. A
// check that has not completed — missing, queued or running — and a cancelled one keep the
// wait. Every other conclusion, such as failure, timed out or skipped, is a failure: only an
// explicit success passes.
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

// commitStatus is one status of a context in the combined status of a commit.
type commitStatus struct {
	ID        int64  `json:"id"`
	State     string `json:"state"`
	Context   string `json:"context"`
	TargetURL string `json:"target_url"`
}

// commitStatuses reads the combined status of the commit page by page, as forEachPage reads
// the other lists, and returns every status of it. An answer without the field statuses and a
// list that carries fewer statuses than its total_count are ErrUnavailable: a required context
// lost from a truncated list would read as a check nobody started.
func (c *Client) commitStatuses(ctx context.Context, commit string) ([]commitStatus, error) {
	var statuses []commitStatus
	total := 0
	for page := 1; ; page++ {
		var answer struct {
			TotalCount int             `json:"total_count"`
			Statuses   json.RawMessage `json:"statuses"`
		}
		query := url.Values{"per_page": {strconv.Itoa(pageSize)}, "page": {strconv.Itoa(page)}}
		if err := c.get(ctx, commit+"/status?"+query.Encode(), &answer); err != nil {
			return nil, err
		}
		if answer.Statuses == nil {
			return nil, fmt.Errorf("%w: не удалось разобрать ответ: в ответе нет поля %q", ErrUnavailable, "statuses")
		}
		var items []commitStatus
		if err := json.Unmarshal(answer.Statuses, &items); err != nil {
			return nil, fmt.Errorf("%w: не удалось разобрать ответ: %v", ErrUnavailable, err)
		}
		statuses = append(statuses, items...)
		total = answer.TotalCount
		if len(items) < pageSize {
			break
		}
	}
	if len(statuses) < total {
		return nil, fmt.Errorf("%w: combined status %s: получено статусов %d из %d", ErrUnavailable, commit, len(statuses), total)
	}
	return statuses, nil
}

// commitStatusCheck is the check a commit status reports: a pending status is a check in
// progress, any other is completed with the state as its conclusion, so the dispatcher reads
// it like a check run. Only an explicit success passes.
func commitStatusCheck(state, targetURL string) Check {
	if state == "pending" {
		return Check{State: CIPending, Status: "in_progress", URL: targetURL}
	}
	return Check{State: checkState("completed", state), Status: "completed", Conclusion: state, URL: targetURL}
}

// deciding returns the report that decides a check an application made twice, by a check run
// and by a commit status: a failure, else a pending one, else the first.
func deciding(reports []Check) Check {
	for _, state := range []string{CIFailure, CIPending} {
		for _, report := range reports {
			if report.State == state {
				return report
			}
		}
	}
	return reports[0]
}
