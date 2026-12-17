package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	shaA     = "aaaa1111111111111111111111111111111111111"
	shaB     = "bbbb2222222222222222222222222222222222222"
	shaM     = "cccc3333333333333333333333333333333333333" // the squash merge commit in develop
	feature  = "feature/8-pr-ci-state"
	jobURL   = "https://github.com/example/tp/actions/runs/1/job/1"
	runsPath = "/repos/example/tp/actions/runs"
)

// checkURL is the page of a check run of an application, statusURL the target of its commit
// status, commitsPath the commits of the repository, guardian the slug of the application and
// guardianBot its bot account, the creator of its commit statuses. codecov is another
// application of the installation, person an account of a person.
const (
	checkURL    = "https://github.com/example/tp/runs/2"
	statusURL   = "https://app.example/example/tp/status/1"
	commitsPath = "/repos/example/tp/commits"
	guardian    = "gitguardian"
	guardianBot = "gitguardian[bot]"
	codecov     = "codecov"
	actionsApp  = "github-actions"
	actionsBot  = "github-actions[bot]"
	person      = "octocat"
)

// The fields of CIKey go in the order repository, branch, event and commit.
var prKey = CIKey{"example/tp", feature, EventPullRequest, shaB}

var pushKey = CIKey{"example/tp", "develop", EventPush, shaM}

// workflowRun is one GitHub Actions run, jobs are the JSON jobs of its answer.
type workflowRun struct {
	id     int64
	event  string
	branch string
	sha    string
	jobs   []string
}

func (r workflowRun) json() string {
	return fmt.Sprintf(`{"id":%d,"event":%q,"head_branch":%q,"head_sha":%q,"status":"completed","conclusion":"success"}`,
		r.id, r.event, r.branch, r.sha)
}

// job is one job of a run. A job that has not completed has conclusion null, as GitHub answers.
func job(name, status, conclusion string) string {
	if conclusion == "" {
		conclusion = "null"
	} else {
		conclusion = strconv.Quote(conclusion)
	}
	return fmt.Sprintf(`{"id":1,"run_id":1,"name":%q,"status":%q,"conclusion":%s,"html_url":%q}`, name, status, conclusion, jobURL)
}

// prRun is the CI of the PR on sha, pushRun is the CI of the push to develop on sha.
func prRun(id int64, sha string, jobs ...string) workflowRun {
	return workflowRun{id: id, event: EventPullRequest, branch: feature, sha: sha, jobs: jobs}
}

func pushRun(id int64, sha string, jobs ...string) workflowRun {
	return workflowRun{id: id, event: EventPush, branch: "develop", sha: sha, jobs: jobs}
}

// passedJob is the single required job "check" that has passed.
var passedJob = []string{job("check", "completed", "success")}

// actionsCheck is the job name of GitHub Actions observed with the given GitHub status and
// conclusion, check the required job "check".
func actionsCheck(name, state, status, conclusion string) Check {
	return Check{Source: SourceActions, Name: name, State: state, Status: status, Conclusion: conclusion, URL: jobURL}
}

func check(state, status, conclusion string) Check {
	return actionsCheck("check", state, status, conclusion)
}

// appCheck is the check name of an application observed by the GitHub status and conclusion of
// its check run, statusCheck the same check observed by its commit status.
func appCheck(name, state, status, conclusion string) Check {
	return Check{Source: SourceApp, Name: name, State: state, Status: status, Conclusion: conclusion, URL: checkURL}
}

func statusCheck(name, state, status, conclusion string) Check {
	return Check{Source: SourceApp, Name: name, State: state, Status: status, Conclusion: conclusion, URL: statusURL}
}

// ofApp returns the required checks of SourceApp bound to the application guardian, with the
// names; ofAppOf is the same for the application given.
func ofApp(names ...string) []Required {
	return ofAppOf(guardian, names...)
}

func ofAppOf(app string, names ...string) []Required {
	var required []Required
	for _, name := range names {
		required = append(required, Required{Source: SourceApp, App: app, Name: name})
	}
	return required
}

// checkRunOf is one check run of the commit sha as GitHub lists it: app is the slug of the
// application that created it, github-actions for a job of Actions, and empty for a check run
// without an application, which GitHub answers as app: null. A check run that has not
// completed has conclusion null.
func checkRunOf(id int64, sha, name, app, status, conclusion string) string {
	application := "null"
	if app != "" {
		application = fmt.Sprintf(`{"slug":%q}`, app)
	}
	if conclusion == "" {
		conclusion = "null"
	} else {
		conclusion = strconv.Quote(conclusion)
	}
	return fmt.Sprintf(`{"id":%d,"name":%q,"head_sha":%q,"status":%q,"conclusion":%s,"html_url":%q,"app":%s}`,
		id, name, sha, status, conclusion, checkURL, application)
}

// statusOf is one commit status of the context as GitHub lists the statuses of a commit, set
// by the bot account of the application guardian. statusBy is the same status set by the
// account of the login and the type: the bot account of an application has the type Bot, an
// account of a person the type User.
func statusOf(id int64, context, state string) string {
	return statusBy(guardianBot, BotType, id, context, state)
}

func statusBy(login, kind string, id int64, context, state string) string {
	return fmt.Sprintf(`{"id":%d,"state":%q,"context":%q,"target_url":%q,"creator":{"login":%q,"type":%q}}`,
		id, state, context, statusURL, login, kind)
}

func runsQuery(key CIKey) string {
	return "GET " + runsPath + "?branch=" + url.QueryEscape(key.Branch) + "&event=" + key.Event + "&head_sha=" + key.SHA + "&page=1&per_page=100"
}

func jobsQuery(id int64) string {
	return fmt.Sprintf("GET %s/%d/jobs?page=1&per_page=100", runsPath, id)
}

// checkRunsQuery and statusQuery are the request for one page of the check runs and of the
// statuses of the commit, as GitHub pages both lists.
func checkRunsQuery(sha string, page int) string {
	return "GET " + commitsPath + "/" + sha + "/check-runs?page=" + strconv.Itoa(page) + "&per_page=100"
}

func statusQuery(sha string, page int) string {
	return "GET " + commitsPath + "/" + sha + "/statuses?page=" + strconv.Itoa(page) + "&per_page=100"
}

// pageOf returns the items of the page the request asks for, as GitHub pages a list: the
// parameters of the request name the page and its size, 30 without per_page.
func pageOf(r *http.Request, items []string) []string {
	number, size := 1, 30
	if asked, _ := strconv.Atoi(r.URL.Query().Get("page")); asked > 0 {
		number = asked
	}
	if asked, _ := strconv.Atoi(r.URL.Query().Get("per_page")); asked > 0 {
		size = asked
	}
	start := (number - 1) * size
	if start >= len(items) {
		return nil
	}
	if end := start + size; end < len(items) {
		return items[start:end]
	}
	return items[start:]
}

// commitChecks is what GitHub reports for one commit: the JSON check runs and the JSON commit
// statuses of its answers.
type commitChecks struct {
	checkRuns []string
	statuses  []string
}

// runsServer answers the list of runs with every run whatever filter the request carries,
// so the adapter has to match the key itself, answers the jobs of the run in the path and, for
// the commits of the fixture, their check runs and their statuses.
// The answers of Actions repeat the documented form of GitHub Actions: an object with the
// count and the array under the field workflow_runs or jobs. The statuses of a commit are
// the list itself, as GitHub answers them.
type runsServer struct {
	runs       []workflowRun
	runsStatus int
	jobsStatus int
	runsHeader http.Header
	runsBody   string // the answer of the runs list instead of the fixture
	jobsBody   string // the answer of every jobs list instead of the fixture
	paths      []string

	// commits are the check runs and the commit statuses of a commit, by commit: a commit
	// without an entry has neither. The fields below answer every request of their kind with
	// the status code and the body instead of the fixture.
	commits         map[string]commitChecks
	checkRunsStatus int
	checkRunsBody   string
	statusesStatus  int
	statusesBody    string
}

func (s *runsServer) start(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.paths = append(s.paths, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.URL.Path == runsPath:
			for key, values := range s.runsHeader {
				w.Header()[key] = values
			}
			if s.runsStatus != 0 || s.runsBody != "" {
				if s.runsStatus != 0 {
					w.WriteHeader(s.runsStatus)
				}
				io.WriteString(w, s.runsBody)
				return
			}
			items := make([]string, len(s.runs))
			for i, run := range s.runs {
				items[i] = run.json()
			}
			io.WriteString(w, fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(items), strings.Join(items, ",")))
		case strings.HasPrefix(r.URL.Path, runsPath+"/") && strings.HasSuffix(r.URL.Path, "/jobs"):
			if s.jobsStatus != 0 || s.jobsBody != "" {
				if s.jobsStatus != 0 {
					w.WriteHeader(s.jobsStatus)
				}
				io.WriteString(w, s.jobsBody)
				return
			}
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, runsPath+"/"), "/jobs"), 10, 64)
			for _, run := range s.runs {
				if run.id == id {
					io.WriteString(w, fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, len(run.jobs), strings.Join(run.jobs, ",")))
					return
				}
			}
			t.Errorf("no run %d in the fixture", id)
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, commitsPath+"/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
			if s.checkRunsStatus != 0 || s.checkRunsBody != "" {
				if s.checkRunsStatus != 0 {
					w.WriteHeader(s.checkRunsStatus)
				}
				io.WriteString(w, s.checkRunsBody)
				return
			}
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, commitsPath+"/"), "/check-runs")
			seen := s.commits[sha]
			io.WriteString(w, fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(seen.checkRuns),
				strings.Join(pageOf(r, seen.checkRuns), ",")))
		case strings.HasPrefix(r.URL.Path, commitsPath+"/") && strings.HasSuffix(r.URL.Path, "/statuses"):
			if s.statusesStatus != 0 || s.statusesBody != "" {
				if s.statusesStatus != 0 {
					w.WriteHeader(s.statusesStatus)
				}
				io.WriteString(w, s.statusesBody)
				return
			}
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, commitsPath+"/"), "/statuses")
			seen := s.commits[sha]
			io.WriteString(w, fmt.Sprintf(`[%s]`, strings.Join(pageOf(r, seen.statuses), ",")))
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
}

func TestRequiredChecks(t *testing.T) {
	passed := check(CISuccess, "completed", "success")
	missing := Check{Source: SourceActions, Name: "check", State: CIPending}
	awaited := Check{Source: SourceApp, Name: "check", State: CIPending}
	askPR := runsQuery(prKey)
	askPush := runsQuery(pushKey)
	// appAsks are the two requests for the checks of the applications of the commit.
	appAsks := func(sha string) []string { return []string{checkRunsQuery(sha, 1), statusQuery(sha, 1)} }
	// foreignStatuses and foreignRuns fill the first page of the answers about a commit, so
	// that the required check follows on the second page.
	foreignStatuses := make([]string, pageSize)
	foreignRuns := make([]string, pageSize)
	for i := range foreignStatuses {
		foreignStatuses[i] = statusOf(int64(i+1), fmt.Sprintf("other-%d", i), "success")
		foreignRuns[i] = checkRunOf(int64(i+1), shaB, fmt.Sprintf("other-%d", i), guardian, "completed", "success")
	}

	tests := []struct {
		name       string
		runs       []workflowRun
		commits    map[string]commitChecks
		key        CIKey
		required   []Required
		wantState  string
		wantChecks []Check
		wantPaths  []string
	}{
		{
			name: "PR checks on B passed", runs: []workflowRun{prRun(1, shaB, passedJob...)}, key: prKey, required: Actions("check"),
			wantState: CISuccess, wantChecks: []Check{passed}, wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "head moved to B while only A is green", runs: []workflowRun{prRun(1, shaA, passedJob...)}, key: prKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPR},
		},
		{
			name: "PR on B passed, push to develop on M not started", runs: []workflowRun{prRun(1, shaB, passedJob...)}, key: pushKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPush},
		},
		{
			name: "push to develop on M queued", runs: []workflowRun{prRun(1, shaB, passedJob...), pushRun(2, shaM, job("check", "queued", ""))},
			key: pushKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{check(CIPending, "queued", "")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "push to develop on M running", runs: []workflowRun{pushRun(2, shaM, job("check", "in_progress", ""))},
			key: pushKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{check(CIPending, "in_progress", "")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "cancelled push to develop on M keeps the wait", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "cancelled"))},
			key: pushKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{check(CIPending, "completed", "cancelled")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "push to develop on M passed", runs: []workflowRun{prRun(1, shaB, passedJob...), pushRun(2, shaM, passedJob...)},
			key: pushKey, required: Actions("check"),
			wantState: CISuccess, wantChecks: []Check{passed}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "push to develop on M failed", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "failure"))},
			key: pushKey, required: Actions("check"),
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "failure")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "timed out is a failure", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "timed_out"))},
			key: pushKey, required: Actions("check"),
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "timed_out")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "skipped is not a success", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "skipped"))},
			key: pushKey, required: Actions("check"),
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "skipped")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "a required check nobody runs is awaited", runs: []workflowRun{prRun(1, shaB, passedJob...)}, key: prKey, required: Actions("check", "lint"),
			wantState: CIPending, wantChecks: []Check{passed, {Source: SourceActions, Name: "lint", State: CIPending}}, wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "push to the PR branch is not the PR checks", runs: []workflowRun{pushRun(1, shaB, passedJob...)},
			key: prKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPR},
		},
		{
			name: "PR checks on the merge commit are not the push checks", runs: []workflowRun{prRun(1, shaM, passedJob...)},
			key: pushKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPush},
		},
		{
			name: "push to another branch is not the push to develop", runs: []workflowRun{{id: 1, event: EventPush, branch: "main", sha: shaM, jobs: passedJob}},
			key: pushKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPush},
		},
		{
			name: "the newest run decides", runs: []workflowRun{prRun(1, shaB, job("check", "completed", "failure")), prRun(2, shaB, passedJob...)},
			key: prKey, required: Actions("check"),
			wantState: CISuccess, wantChecks: []Check{passed}, wantPaths: []string{askPR, jobsQuery(2)},
		},
		{
			name: "the newest run keeps the wait", runs: []workflowRun{prRun(1, shaB, passedJob...), prRun(2, shaB, job("check", "in_progress", ""))},
			key: prKey, required: Actions("check"),
			wantState: CIPending, wantChecks: []Check{check(CIPending, "in_progress", "")}, wantPaths: []string{askPR, jobsQuery(2)},
		},
		{
			name: "checks spread over several runs", runs: []workflowRun{
				prRun(1, shaB, job("check", "completed", "success")),
				prRun(2, shaB, job("lint", "completed", "success")),
			},
			key: prKey, required: Actions("check", "lint"),
			wantState: CISuccess, wantChecks: []Check{passed, actionsCheck("lint", CISuccess, "completed", "success")},
			wantPaths: []string{askPR, jobsQuery(2), jobsQuery(1)},
		},
		{
			name: "one failed check fails the observation", runs: []workflowRun{prRun(1, shaB, job("check", "completed", "success"), job("lint", "completed", "failure"))},
			key: prKey, required: Actions("check", "lint"),
			wantState: CIFailure, wantChecks: []Check{passed, actionsCheck("lint", CIFailure, "completed", "failure")},
			wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "a failure after a pending check fails the observation", runs: []workflowRun{prRun(1, shaB, job("lint", "in_progress", ""), job("check", "completed", "failure"))},
			key: prKey, required: Actions("lint", "check"),
			wantState: CIFailure, wantChecks: []Check{actionsCheck("lint", CIPending, "in_progress", ""), check(CIFailure, "completed", "failure")},
			wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "check run of the application passed on B", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "success")}}},
			wantState: CISuccess, wantChecks: []Check{appCheck("check", CISuccess, "completed", "success")}, wantPaths: appAsks(shaB),
		},
		{
			name: "check run of the application queued", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "queued", "")}}},
			wantState: CIPending, wantChecks: []Check{appCheck("check", CIPending, "queued", "")}, wantPaths: appAsks(shaB),
		},
		{
			name: "check run of the application running", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "in_progress", "")}}},
			wantState: CIPending, wantChecks: []Check{appCheck("check", CIPending, "in_progress", "")}, wantPaths: appAsks(shaB),
		},
		{
			name: "cancelled check run of the application keeps the wait", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "cancelled")}}},
			wantState: CIPending, wantChecks: []Check{appCheck("check", CIPending, "completed", "cancelled")}, wantPaths: appAsks(shaB),
		},
		{
			name: "check run of the application failed", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "failure")}}},
			wantState: CIFailure, wantChecks: []Check{appCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "timed out check run of the application is a failure", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "timed_out")}}},
			wantState: CIFailure, wantChecks: []Check{appCheck("check", CIFailure, "completed", "timed_out")}, wantPaths: appAsks(shaB),
		},
		{
			name: "skipped check run of the application is not a success", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "skipped")}}},
			wantState: CIFailure, wantChecks: []Check{appCheck("check", CIFailure, "completed", "skipped")}, wantPaths: appAsks(shaB),
		},
		{
			name: "check run of the application nobody made is awaited", key: prKey, required: ofApp("check"),
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "a job of Actions listed as a check run is not the check of the application", runs: []workflowRun{prRun(1, shaB, passedJob...)},
			key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", actionsApp, "completed", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "a job of Actions and a check run of the application of one name have a state each",
			runs: []workflowRun{prRun(1, shaB, job("check", "completed", "failure"))},
			key:  prKey, required: append(Actions("check"), ofApp("check")...),
			commits: map[string]commitChecks{shaB: {checkRuns: []string{
				checkRunOf(1, shaB, "check", guardian, "completed", "success"),
				checkRunOf(2, shaB, "check", actionsApp, "completed", "failure"),
			}}},
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "failure"), appCheck("check", CISuccess, "completed", "success")},
			wantPaths: []string{askPR, jobsQuery(1), checkRunsQuery(shaB, 1), statusQuery(shaB, 1)},
		},
		{
			name: "jobs of Actions and a check run of the application pass together", runs: []workflowRun{prRun(1, shaB, passedJob...)},
			key: prKey, required: append(Actions("check"), ofApp("GitGuardian")...),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "GitGuardian", guardian, "completed", "success")}}},
			wantState: CISuccess, wantChecks: []Check{passed, appCheck("GitGuardian", CISuccess, "completed", "success")},
			wantPaths: []string{askPR, jobsQuery(1), checkRunsQuery(shaB, 1), statusQuery(shaB, 1)},
		},
		{
			name: "check run of another commit is not the check of this one", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaM, "check", guardian, "completed", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "check run of the application passed on B is not the check of the merge commit M", key: pushKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaM),
		},
		{
			name: "the newest check run of a name decides", key: prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {checkRuns: []string{
				checkRunOf(1, shaB, "check", guardian, "completed", "failure"),
				checkRunOf(2, shaB, "check", guardian, "completed", "success"),
			}}},
			wantState: CISuccess, wantChecks: []Check{appCheck("check", CISuccess, "completed", "success")}, wantPaths: appAsks(shaB),
		},
		{
			name: "the newest check run of a name keeps the wait", key: prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {checkRuns: []string{
				checkRunOf(1, shaB, "check", guardian, "completed", "success"),
				checkRunOf(2, shaB, "check", guardian, "in_progress", ""),
			}}},
			wantState: CIPending, wantChecks: []Check{appCheck("check", CIPending, "in_progress", "")}, wantPaths: appAsks(shaB),
		},
		{
			name: "commit status of the application passed", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "success")}}},
			wantState: CISuccess, wantChecks: []Check{statusCheck("check", CISuccess, "completed", "success")}, wantPaths: appAsks(shaB),
		},
		{
			name: "commit status of the application pending", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "pending")}}},
			wantState: CIPending, wantChecks: []Check{statusCheck("check", CIPending, "in_progress", "")}, wantPaths: appAsks(shaB),
		},
		{
			name: "commit status of the application failed", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "failure")}}},
			wantState: CIFailure, wantChecks: []Check{statusCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "commit status of the application in error is a failure", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "error")}}},
			wantState: CIFailure, wantChecks: []Check{statusCheck("check", CIFailure, "completed", "error")}, wantPaths: appAsks(shaB),
		},
		{
			name: "the newest status of a context decides", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "success"), statusOf(2, "check", "failure")}}},
			wantState: CIFailure, wantChecks: []Check{statusCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "a failed commit status fails the check run that passed", key: prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {
				checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "success")},
				statuses:  []string{statusOf(1, "check", "failure")},
			}},
			wantState: CIFailure, wantChecks: []Check{statusCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "a pending commit status keeps the wait of the check run that passed", key: prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {
				checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "success")},
				statuses:  []string{statusOf(1, "check", "pending")},
			}},
			wantState: CIPending, wantChecks: []Check{statusCheck("check", CIPending, "in_progress", "")}, wantPaths: appAsks(shaB),
		},
		{
			name: "a failed commit status of another context changes nothing", key: prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {
				statuses: []string{statusOf(1, "check", "success"), statusOf(2, "lint", "failure")},
			}},
			wantState: CISuccess, wantChecks: []Check{statusCheck("check", CISuccess, "completed", "success")}, wantPaths: appAsks(shaB),
		},
		{
			name: "check runs continued on the next page", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: append(foreignRuns, checkRunOf(101, shaB, "check", guardian, "completed", "success"))}},
			wantState: CISuccess, wantChecks: []Check{appCheck("check", CISuccess, "completed", "success")},
			wantPaths: []string{checkRunsQuery(shaB, 1), checkRunsQuery(shaB, 2), statusQuery(shaB, 1)},
		},
		{
			name: "statuses continued on the next page", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: append(foreignStatuses, statusOf(101, "check", "success"))}},
			wantState: CISuccess, wantChecks: []Check{statusCheck("check", CISuccess, "completed", "success")},
			wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1), statusQuery(shaB, 2)},
		},
		{
			name: "a check run without an application is not the check of the application", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {checkRuns: []string{checkRunOf(1, shaB, "check", "", "completed", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			// The reports of #101, first example: the check is bound to the application, and a
			// check run of the same name of another application and of Actions is no report of it.
			name: "check runs of another application and of Actions are not the check bound to the application",
			key:  prKey, required: ofApp("GitGuardian"),
			commits: map[string]commitChecks{shaB: {checkRuns: []string{
				checkRunOf(1, shaB, "GitGuardian", codecov, "completed", "success"),
				checkRunOf(2, shaB, "GitGuardian", actionsApp, "completed", "success"),
			}}},
			wantState: CIPending, wantChecks: []Check{{Source: SourceApp, Name: "GitGuardian", State: CIPending}},
			wantPaths: appAsks(shaB),
		},
		{
			// The reports of #101, second example: the failure of the bound application is not
			// covered by the success of another one, even a newer one.
			name: "the success of another application does not cover the failure of the application bound",
			key:  prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {checkRuns: []string{
				checkRunOf(1, shaB, "check", guardian, "completed", "failure"),
				checkRunOf(2, shaB, "check", codecov, "completed", "success"),
			}}},
			wantState: CIFailure, wantChecks: []Check{appCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "the newest check run of the bound application decides, whatever another application reported",
			key:  prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {checkRuns: []string{
				checkRunOf(1, shaB, "check", guardian, "completed", "failure"),
				checkRunOf(2, shaB, "check", guardian, "completed", "success"),
				checkRunOf(3, shaB, "check", codecov, "completed", "failure"),
			}}},
			wantState: CISuccess, wantChecks: []Check{appCheck("check", CISuccess, "completed", "success")}, wantPaths: appAsks(shaB),
		},
		{
			name: "a commit status set by a person is not the check of the application", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusBy(person, "User", 1, "check", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "a commit status made by Actions is not the check of the application", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusBy(actionsBot, BotType, 1, "check", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "a commit status of another application is not the check of the application", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusBy("codecov[bot]", BotType, 1, "check", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "a commit status without a creator is not the check of the application", key: prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {statuses: []string{
				`{"id":1,"state":"success","context":"check","target_url":"` + statusURL + `"}`,
			}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			name: "a bot login of the type of a person is not the bot account of the application", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusBy(guardianBot, "User", 1, "check", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaB),
		},
		{
			// The reports of #101, third example: statuses of a person and of Actions next to the
			// check run of the bound application: the check run decides.
			name: "commit statuses of a person and of Actions do not change the failed check run of the bound application",
			key:  prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {
				checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "failure")},
				statuses:  []string{statusBy(person, "User", 2, "check", "success"), statusBy(actionsBot, BotType, 3, "check", "success")},
			}},
			wantState: CIFailure, wantChecks: []Check{appCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "statuses of a person and of Actions do not change the check run of the application that passed",
			key:  prKey, required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {
				checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "success")},
				statuses:  []string{statusBy(person, "User", 2, "check", "failure"), statusBy(actionsBot, BotType, 3, "check", "pending")},
			}},
			wantState: CISuccess, wantChecks: []Check{appCheck("check", CISuccess, "completed", "success")}, wantPaths: appAsks(shaB),
		},
		{
			name: "the newest status of the application decides over a newer status of a person", key: prKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "failure"), statusBy(person, "User", 2, "check", "success")}}},
			wantState: CIFailure, wantChecks: []Check{statusCheck("check", CIFailure, "completed", "failure")}, wantPaths: appAsks(shaB),
		},
		{
			name: "every check takes the reports of the application it is bound to alone",
			key:  prKey, required: append(ofApp("check"), ofAppOf(codecov, "scan")...),
			commits: map[string]commitChecks{shaB: {
				checkRuns: []string{
					checkRunOf(1, shaB, "check", codecov, "completed", "failure"),
					checkRunOf(2, shaB, "scan", guardian, "completed", "success"),
					checkRunOf(5, shaB, "check", guardian, "completed", "success"),
				},
				statuses: []string{statusBy("codecov[bot]", BotType, 3, "check", "failure"), statusBy("codecov[bot]", BotType, 4, "scan", "pending")},
			}},
			wantState:  CIPending,
			wantChecks: []Check{appCheck("check", CISuccess, "completed", "success"), statusCheck("scan", CIPending, "in_progress", "")},
			wantPaths:  appAsks(shaB),
		},
		{
			name: "commit status of the application passed on B is not the check of the merge commit M", key: pushKey, required: ofApp("check"),
			commits:   map[string]commitChecks{shaB: {statuses: []string{statusOf(1, "check", "success")}}},
			wantState: CIPending, wantChecks: []Check{awaited}, wantPaths: appAsks(shaM),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := runsServer{runs: tc.runs, commits: tc.commits}
			server := fixture.start(t)
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).RequiredChecks(context.Background(), tc.key, tc.required)
			if err != nil {
				t.Fatalf("RequiredChecks() error = %v", err)
			}
			if got.Key != tc.key {
				t.Errorf("RequiredChecks().Key = %+v; want %+v", got.Key, tc.key)
			}
			if got.State != tc.wantState {
				t.Errorf("RequiredChecks().State = %q; want %q", got.State, tc.wantState)
			}
			if !reflect.DeepEqual(got.Checks, tc.wantChecks) {
				t.Errorf("RequiredChecks().Checks = %+v; want %+v", got.Checks, tc.wantChecks)
			}
			if !reflect.DeepEqual(fixture.paths, tc.wantPaths) {
				t.Errorf("requests = %q; want %q", fixture.paths, tc.wantPaths)
			}
		})
	}
}

func TestRequiredChecksAccessError(t *testing.T) {
	askPR := runsQuery(prKey)

	tests := []struct {
		name            string
		runs            []workflowRun
		commits         map[string]commitChecks
		runsStatus      int
		jobsStatus      int
		checkRunsStatus int
		checkRunsBody   string
		statusesStatus  int
		runsHeader      http.Header
		runsBody        string
		jobsBody        string
		statusesBody    string
		required        []Required
		wantErr         error
		wantPaths       []string
	}{
		{name: "runs forbidden", runsStatus: http.StatusForbidden, runsBody: `{"message":"Resource not accessible by integration"}`,
			wantErr: ErrUnauthorized, wantPaths: []string{askPR}},
		{name: "runs unauthorized", runsStatus: http.StatusUnauthorized, wantErr: ErrUnauthorized, wantPaths: []string{askPR}},
		{name: "runs missing", runsStatus: http.StatusNotFound, wantErr: ErrNotFound, wantPaths: []string{askPR}},
		{name: "runs unavailable", runsStatus: http.StatusBadGateway, wantErr: ErrUnavailable, wantPaths: []string{askPR}},
		{name: "runs rate limited", runsStatus: http.StatusForbidden, runsHeader: http.Header{"X-RateLimit-Remaining": {"0"}},
			runsBody: `{"message":"API rate limit exceeded"}`, wantErr: ErrUnavailable, wantPaths: []string{askPR}},
		{name: "runs truncated", runsBody: `{"total_count":1,"workflow_runs":[{"id":`, wantErr: ErrUnavailable, wantPaths: []string{askPR}},
		{name: "runs answer is a bare array", runsBody: "[" + prRun(1, shaB, passedJob...).json() + "]",
			wantErr: ErrUnavailable, wantPaths: []string{askPR}},
		{name: "jobs forbidden", runs: []workflowRun{prRun(1, shaB, passedJob...)}, jobsStatus: http.StatusForbidden,
			wantErr: ErrUnauthorized, wantPaths: []string{askPR, jobsQuery(1)}},
		{name: "jobs unavailable", runs: []workflowRun{prRun(1, shaB, passedJob...)}, jobsStatus: http.StatusBadGateway,
			wantErr: ErrUnavailable, wantPaths: []string{askPR, jobsQuery(1)}},
		{name: "jobs truncated", runs: []workflowRun{prRun(1, shaB, passedJob...)}, jobsBody: `{"total_count":1,"jobs":[{"id":`,
			wantErr: ErrUnavailable, wantPaths: []string{askPR, jobsQuery(1)}},
		{name: "jobs answer without jobs", runs: []workflowRun{prRun(1, shaB, passedJob...)}, jobsBody: `{"total_count":0}`,
			wantErr: ErrUnavailable, wantPaths: []string{askPR, jobsQuery(1)}},
		{name: "check runs forbidden", required: ofApp("check"), checkRunsStatus: http.StatusForbidden,
			wantErr: ErrUnauthorized, wantPaths: []string{checkRunsQuery(shaB, 1)}},
		{name: "check runs unavailable", required: ofApp("check"), checkRunsStatus: http.StatusBadGateway,
			wantErr: ErrUnavailable, wantPaths: []string{checkRunsQuery(shaB, 1)}},
		{name: "check runs answer without check_runs", required: ofApp("check"), checkRunsBody: `{"total_count":0}`,
			wantErr: ErrUnavailable, wantPaths: []string{checkRunsQuery(shaB, 1)}},
		{name: "statuses unauthorized", required: ofApp("check"), statusesStatus: http.StatusUnauthorized,
			wantErr: ErrUnauthorized, wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "statuses forbidden", required: ofApp("check"), statusesStatus: http.StatusForbidden,
			wantErr: ErrUnauthorized, wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "statuses unavailable", required: ofApp("check"), statusesStatus: http.StatusBadGateway,
			wantErr: ErrUnavailable, wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "statuses truncated", required: ofApp("check"), statusesBody: `[{"id":1,`,
			wantErr: ErrUnavailable, wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "statuses answer is an object, not a list", required: ofApp("check"), statusesBody: `{"state":"success","statuses":[]}`,
			wantErr: ErrUnavailable, wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "statuses answer with an item that is not a status", required: ofApp("check"), statusesBody: `["success"]`,
			wantErr: ErrUnavailable, wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "statuses forbidden next to the passed check run of the application", required: ofApp("check"),
			commits: map[string]commitChecks{shaB: {
				checkRuns: []string{checkRunOf(1, shaB, "check", guardian, "completed", "success")},
			}},
			statusesStatus: http.StatusForbidden, wantErr: ErrUnauthorized,
			wantPaths: []string{checkRunsQuery(shaB, 1), statusQuery(shaB, 1)}},
		{name: "check runs forbidden next to the passed jobs of Actions",
			runs: []workflowRun{prRun(1, shaB, passedJob...)}, required: append(Actions("check"), ofApp("check")...),
			checkRunsStatus: http.StatusForbidden, wantErr: ErrUnauthorized,
			wantPaths: []string{askPR, jobsQuery(1), checkRunsQuery(shaB, 1)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := runsServer{runs: tc.runs, commits: tc.commits, runsStatus: tc.runsStatus, jobsStatus: tc.jobsStatus,
				checkRunsStatus: tc.checkRunsStatus, checkRunsBody: tc.checkRunsBody, statusesStatus: tc.statusesStatus,
				runsHeader: tc.runsHeader, runsBody: tc.runsBody, jobsBody: tc.jobsBody, statusesBody: tc.statusesBody}
			server := fixture.start(t)
			defer server.Close()

			required := tc.required
			if required == nil {
				required = Actions("check")
			}
			got, err := NewClient(server.URL, server.Client()).RequiredChecks(context.Background(), prKey, required)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RequiredChecks() error = %v; want %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(got, CI{}) {
				t.Errorf("RequiredChecks() = %+v; want no check state next to the access error", got)
			}
			if !reflect.DeepEqual(fixture.paths, tc.wantPaths) {
				t.Errorf("requests = %q; want %q", fixture.paths, tc.wantPaths)
			}
		})
	}
}

func TestRequiredChecksInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name     string
		key      CIKey
		required []Required
	}{
		{"empty required list", prKey, nil},
		{"branch missing", CIKey{"example/tp", "", EventPush, shaM}, Actions("check")},
		{"event missing", CIKey{"example/tp", "develop", "", shaM}, Actions("check")},
		{"commit missing", CIKey{"example/tp", "develop", EventPush, ""}, Actions("check")},
		{"repository without owner", CIKey{"tp", "develop", EventPush, shaM}, Actions("check")},
		{"source nobody observes", prKey, []Required{{Source: "travis", Name: "check"}}},
		{"source missing", prKey, []Required{{Name: "check"}}},
		{"name missing", prKey, []Required{{Source: SourceApp}, {Source: SourceApp, App: guardian}}},
		{"application missing", prKey, []Required{{Source: SourceApp, Name: "check"}}},
		{"application is Actions", prKey, []Required{{Source: SourceApp, App: SourceActions, Name: "check"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if _, err := NewClient(server.URL, server.Client()).RequiredChecks(context.Background(), tc.key, tc.required); !errors.Is(err, ErrNotFound) {
				t.Errorf("RequiredChecks() error = %v; want %v", err, ErrNotFound)
			}
			if paths != 0 {
				t.Errorf("made %d requests; want 0", paths)
			}
		})
	}
}

// TestRequiredChecksNameTheTimeTheResultStands covers the moment the result stands: once every
// required check passed, the observation carries the time GitHub names for the completion of
// the last of them — the job or the check run completed last, or the commit status set last —,
// to be compared with the events of GitHub. Without a success, or when GitHub named no time
// for one of the checks, the observation carries none.
func TestRequiredChecksNameTheTimeTheResultStands(t *testing.T) {
	earlier := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	later := earlier.Add(2 * time.Minute)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339) }
	jobAt := func(name string, at string) string {
		return fmt.Sprintf(`{"id":1,"run_id":1,"name":%q,"status":"completed","conclusion":"success","html_url":%q,"completed_at":%q}`,
			name, jobURL, at)
	}
	runAt := func(name, at string) string {
		return fmt.Sprintf(`{"id":1,"name":%q,"head_sha":%q,"status":"completed","conclusion":"success","html_url":%q,"completed_at":%q,"app":{"slug":%q}}`,
			name, shaM, checkURL, at, guardian)
	}
	statusAt := func(id int, name, at string) string {
		return fmt.Sprintf(`{"id":%d,"state":"success","context":%q,"target_url":%q,"created_at":%q,"creator":{"login":%q,"type":%q}}`,
			id, name, statusURL, at, guardianBot, BotType)
	}
	for _, tc := range []struct {
		name      string
		required  []Required
		runs      []workflowRun
		jobs      string
		commits   map[string]commitChecks
		wantState string
		wantAt    *time.Time
	}{
		{name: "the job completed last", required: Actions("check", "lint"), runs: []workflowRun{pushRun(1, shaM)},
			jobs:      `{"total_count":2,"jobs":[` + jobAt("check", stamp(later)) + `,` + jobAt("lint", stamp(earlier)) + `]}`,
			wantState: CISuccess, wantAt: &later},
		{name: "a check that is not required decides nothing", required: Actions("lint"), runs: []workflowRun{pushRun(1, shaM)},
			jobs:      `{"total_count":2,"jobs":[` + jobAt("check", stamp(later)) + `,` + jobAt("lint", stamp(earlier)) + `]}`,
			wantState: CISuccess, wantAt: &earlier},
		{name: "a job without the time of its completion", required: Actions("check"), runs: []workflowRun{pushRun(1, shaM)},
			jobs: `{"total_count":1,"jobs":[` + job("check", "completed", "success") + `]}`, wantState: CISuccess},
		{name: "a cancelled run is no result", required: Actions("check"), runs: []workflowRun{pushRun(1, shaM)},
			jobs: `{"total_count":1,"jobs":[{"id":1,"run_id":1,"name":"check","status":"completed","conclusion":"cancelled","html_url":"` +
				jobURL + `","completed_at":"` + stamp(later) + `"}]}`, wantState: CIPending},
		{name: "a failure is no result", required: Actions("check"), runs: []workflowRun{pushRun(1, shaM)},
			jobs: `{"total_count":1,"jobs":[{"id":1,"run_id":1,"name":"check","status":"completed","conclusion":"failure","html_url":"` +
				jobURL + `","completed_at":"` + stamp(later) + `"}]}`, wantState: CIFailure},
		{name: "the check run of an application", required: ofApp("check"), runs: nil,
			commits:   map[string]commitChecks{shaM: {checkRuns: []string{runAt("check", stamp(later))}}},
			wantState: CISuccess, wantAt: &later},
		{name: "the commit status of an application", required: ofApp("check"),
			commits:   map[string]commitChecks{shaM: {statuses: []string{statusAt(1, "check", stamp(earlier))}}},
			wantState: CISuccess, wantAt: &earlier},
		{name: "the check run without its time", required: ofApp("check"),
			commits: map[string]commitChecks{shaM: {checkRuns: []string{checkRunOf(1, shaM, "check", guardian, "completed",
				"success")}}}, wantState: CISuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.jobs == "" {
				tc.jobs = `{"total_count":0,"jobs":[]}`
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == runsPath:
					items := make([]string, len(tc.runs))
					for i, run := range tc.runs {
						items[i] = run.json()
					}
					io.WriteString(w, fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(items), strings.Join(items, ",")))
				case strings.HasSuffix(r.URL.Path, "/jobs"):
					io.WriteString(w, tc.jobs)
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					seen := tc.commits[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, commitsPath+"/"), "/check-runs")]
					io.WriteString(w, fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(seen.checkRuns), strings.Join(seen.checkRuns, ",")))
				case strings.HasSuffix(r.URL.Path, "/statuses"):
					seen := tc.commits[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, commitsPath+"/"), "/statuses")]
					io.WriteString(w, fmt.Sprintf(`[%s]`, strings.Join(seen.statuses, ",")))
				default:
					t.Errorf("unexpected request %s", r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).RequiredChecks(context.Background(), pushKey, tc.required)
			if err != nil || got.State != tc.wantState {
				t.Fatalf("RequiredChecks() = %+v, %v; want состояние %s", got, err, tc.wantState)
			}
			if (got.CompletedAt == nil) != (tc.wantAt == nil) || got.CompletedAt != nil && !got.CompletedAt.Equal(*tc.wantAt) {
				t.Errorf("CompletedAt = %v; want %v: время результата — завершение последней обязательной проверки",
					got.CompletedAt, tc.wantAt)
			}
			for _, check := range got.Checks {
				// Every check that passed carries its own time; the last of them is the time of the result.
				if check.State == CISuccess && tc.wantAt != nil && check.CompletedAt == nil {
					t.Errorf("проверка %+v без времени завершения; want время GitHub", check)
				}
			}
		})
	}
}
