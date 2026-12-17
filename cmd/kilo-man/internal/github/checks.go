package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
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
	// BotSuffix ends the login of the bot account of a GitHub App: <slug>[bot]. An application
	// acts from that account when it reports with a commit status.
	BotSuffix = "[bot]"
	// BotType is the type of the account of GitHub that acts for a GitHub App.
	BotType = "Bot"
)

// ConclusionCancelled is the GitHub conclusion of a job somebody cancelled: it did not pass.
const ConclusionCancelled = "cancelled"

// Required is one check the observation has to match: its source and its name, and for a check
// of SourceApp the application it is bound to. A check of SourceActions is matched by name
// with the jobs of the workflow runs of the key. A check of SourceApp is matched by name with
// the check runs and the commit statuses of the commit of the key that its application made:
// App is the slug of the application, the app field of its check runs and the slug in the
// login of its bot account, <slug>[bot], the creator of its commit statuses.
type Required struct {
	Source string `json:"source"`
	App    string `json:"app,omitempty"`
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

// Check is the observed state of one required check. CompletedAt is the time GitHub names for
// the completion of the check — the job or the check run completed, or the commit status set —,
// nil while the check is missing or not completed; its time is compared with the times of the
// events of GitHub, never with the clock of the coordinator.
type Check struct {
	Source      string     `json:"source"`
	Name        string     `json:"name"`
	State       string     `json:"state"`
	Status      string     `json:"status"`     // GitHub status of the job or the check run; a commit status is in_progress while pending and completed otherwise; empty when the check is missing
	Conclusion  string     `json:"conclusion"` // GitHub conclusion of the job or the check run, the state of a commit status; empty until it completes
	URL         string     `json:"url"`        // the page of the job or the check run, the target of a commit status; empty when the check is missing
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// CI is the observation of the required checks of one CIKey. CompletedAt is the moment the last
// of the checks completed once every one passed, the time GitHub names — the moment the result
// stands, compared with the times of the events of GitHub —, and the zero time while the checks
// did not all pass or GitHub named no time for one of them.
type CI struct {
	Key         CIKey      `json:"key"`
	State       string     `json:"state"`
	Checks      []Check    `json:"checks"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// RequiredChecks matches every required check with GitHub for the key and returns the
// observation with the checks in the order of required, each with the source it was asked
// for. A check of SourceActions is matched with the jobs of the Actions workflow runs started
// for the key: runs for another commit, branch or event are ignored even when GitHub returns
// them. A check of SourceApp is matched by name with the check runs and the commit statuses
// of the commit of the key that the application of the check made; a report of another
// application and a job of Actions that GitHub lists as a check run of the same name are not
// the check. A check of SourceApp has to name an application other than github-actions, and
// is refused like a check of a source nobody observes. A check nobody has started yet, a
// running check and a cancelled check keep the wait. An access or availability failure is
// returned as the error without an observation, apart from the check state.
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
		switch {
		case check.Source != SourceActions && check.Source != SourceApp:
			return CI{}, fmt.Errorf("%w: источник проверки %q не наблюдается, ожидается %s или %s",
				ErrNotFound, check.Source, SourceActions, SourceApp)
		case check.Name == "":
			return CI{}, fmt.Errorf("%w: имя обязательной проверки с источником %s не заполнено", ErrNotFound, check.Source)
		case check.Source == SourceApp && check.App == "":
			return CI{}, fmt.Errorf("%w: у обязательной проверки %q с источником %s не названо приложение", ErrNotFound, check.Name, SourceApp)
		case check.Source == SourceApp && check.App == SourceActions:
			return CI{}, fmt.Errorf("%w: обязательная проверка %q закреплена за приложением %s, а оно создаёт задания Actions; для них источник %s",
				ErrNotFound, check.Name, SourceActions, SourceActions)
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
	if ci.State == CISuccess {
		// The result stands when the last of the checks completed, by the time of GitHub; an
		// observation with a check whose time GitHub did not name has none.
		for _, check := range ci.Checks {
			if check.CompletedAt == nil {
				ci.CompletedAt = nil
				break
			}
			if ci.CompletedAt == nil || check.CompletedAt.After(*ci.CompletedAt) {
				ci.CompletedAt = check.CompletedAt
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
		Name        string     `json:"name"`
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		URL         string     `json:"html_url"`
		CompletedAt *time.Time `json:"completed_at"`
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
			Status: raw.Status, Conclusion: raw.Conclusion, URL: raw.URL, CompletedAt: raw.CompletedAt}
	}
	return nil
}

// appChecks reads the check runs and the commit statuses of the commit of the key and fills
// found with the checks of SourceApp of the list, each with the application it is bound to.
// A check run stands for the check of an application when its app field names that
// application and its name is the one asked for; a commit status, when its creator is the bot
// account of the application, <slug>[bot], and its context is the one asked for. A check run
// of another application, a job of Actions, a check run without an application, a check run
// of another commit and a status that any other account set are ignored even when the name
// is the one asked for: the application decides, not the name. The newest check run of an
// application and name and the newest status of a creator and context decide. When the
// application reports one check both ways, a failure of either fails the check and a pending
// one keeps the wait; otherwise the check run stands for the check.
func (c *Client) appChecks(ctx context.Context, prefix string, key CIKey, required []Required, found map[Required]Check) error {
	commit := prefix + "/commits/" + url.PathEscape(key.SHA)
	type checkRun struct {
		ID          int64      `json:"id"`
		Name        string     `json:"name"`
		HeadSHA     string     `json:"head_sha"`
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		URL         string     `json:"html_url"`
		CompletedAt *time.Time `json:"completed_at"`
		App         struct {
			Slug string `json:"slug"`
		} `json:"app"`
	}
	var listed []checkRun
	if err := c.forEachPage(ctx, commit+"/check-runs", nil, "check_runs", func(item json.RawMessage) error {
		var raw checkRun
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать check run: %v", ErrUnavailable, err)
		}
		if raw.HeadSHA == key.SHA {
			listed = append(listed, raw)
		}
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(listed, func(a, b checkRun) int { return cmp.Compare(b.ID, a.ID) })

	// A report is bound to an application and a name: the app field of a check run, the bot
	// account of the creator of a commit status.
	type binding struct{ app, name string }
	runs := make(map[binding]checkRun)
	for _, raw := range listed {
		if _, seen := runs[binding{raw.App.Slug, raw.Name}]; !seen {
			runs[binding{raw.App.Slug, raw.Name}] = raw
		}
	}

	reported, err := c.commitStatuses(ctx, commit)
	if err != nil {
		return err
	}
	statuses := make(map[binding]commitStatus)
	for _, raw := range reported {
		if known, seen := statuses[binding{raw.app(), raw.Context}]; !seen || raw.ID > known.ID {
			statuses[binding{raw.app(), raw.Context}] = raw
		}
	}

	for _, wanted := range required {
		if wanted.Source != SourceApp {
			continue
		}
		var reports []Check
		if raw, ok := runs[binding{wanted.App, wanted.Name}]; ok {
			reports = append(reports, Check{State: checkState(raw.Status, raw.Conclusion),
				Status: raw.Status, Conclusion: raw.Conclusion, URL: raw.URL, CompletedAt: raw.CompletedAt})
		}
		if raw, ok := statuses[binding{wanted.App, wanted.Name}]; ok {
			reports = append(reports, commitStatusCheck(raw.State, raw.TargetURL, raw.CreatedAt))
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

// commitStatus is one status of a context of the commit, as GitHub lists the statuses of a
// commit. Creator is the account that set the status: the bot account of an application that
// set it as itself, <slug>[bot] of the type Bot, or an account of a person, of the type User.
type commitStatus struct {
	ID        int64      `json:"id"`
	State     string     `json:"state"`
	Context   string     `json:"context"`
	TargetURL string     `json:"target_url"`
	CreatedAt *time.Time `json:"created_at"`
	Creator   struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"creator"`
}

// app names the application whose bot account set the status, and nothing for a status that
// any other account set: the slug before [bot] of a bot account.
func (s commitStatus) app() string {
	slug, bot := strings.CutSuffix(s.Creator.Login, BotSuffix)
	if !bot || s.Creator.Type != BotType {
		return ""
	}
	return slug
}

// commitStatuses reads the list of the commit statuses of the commit page by page, as
// forEachPage reads the other lists, and returns every status with its creator. The combined
// status of the commit is not read: its statuses come without the creator, so the report of
// the application could not be told from the report of any account with the access to set
// statuses. An answer that is not a list is ErrUnavailable.
func (c *Client) commitStatuses(ctx context.Context, commit string) ([]commitStatus, error) {
	var statuses []commitStatus
	err := c.forEachPage(ctx, commit+"/statuses", nil, "", func(item json.RawMessage) error {
		var raw commitStatus
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать commit status: %v", ErrUnavailable, err)
		}
		statuses = append(statuses, raw)
		return nil
	})
	return statuses, err
}

// commitStatusCheck is the check a commit status reports: a pending status is a check in
// progress, any other is completed with the state as its conclusion, so the dispatcher reads
// it like a check run. Only an explicit success passes. createdAt is the time the status was
// set, the completion of the check.
func commitStatusCheck(state, targetURL string, createdAt *time.Time) Check {
	if state == "pending" {
		return Check{State: CIPending, Status: "in_progress", URL: targetURL}
	}
	return Check{State: checkState("completed", state), Status: "completed", Conclusion: state, URL: targetURL,
		CompletedAt: createdAt}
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
