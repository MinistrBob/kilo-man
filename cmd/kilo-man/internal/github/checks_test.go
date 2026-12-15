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
)

const (
	shaA     = "aaaa1111111111111111111111111111111111111"
	shaB     = "bbbb2222222222222222222222222222222222222"
	shaM     = "cccc3333333333333333333333333333333333333" // the squash merge commit in develop
	feature  = "feature/8-pr-ci-state"
	jobURL   = "https://github.com/example/tp/actions/runs/1/job/1"
	runsPath = "/repos/example/tp/actions/runs"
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

// check is the required job "check" observed with the given GitHub status and conclusion.
func check(state, status, conclusion string) Check {
	return Check{Name: "check", State: state, Status: status, Conclusion: conclusion, URL: jobURL}
}

func runsQuery(key CIKey) string {
	return "GET " + runsPath + "?branch=" + url.QueryEscape(key.Branch) + "&event=" + key.Event + "&head_sha=" + key.SHA + "&page=1&per_page=100"
}

func jobsQuery(id int64) string {
	return fmt.Sprintf("GET %s/%d/jobs?page=1&per_page=100", runsPath, id)
}

// runsServer answers the list of runs with every run whatever filter the request carries,
// so the adapter has to match the key itself, and answers the jobs of the run in the path.
// Both answers repeat the documented form of GitHub Actions: an object with the count
// and the array under the field workflow_runs or jobs.
type runsServer struct {
	runs       []workflowRun
	runsStatus int
	jobsStatus int
	runsHeader http.Header
	runsBody   string // the answer of the runs list instead of the fixture
	jobsBody   string // the answer of every jobs list instead of the fixture
	paths      []string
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
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
}

func TestRequiredChecks(t *testing.T) {
	passed := check(CISuccess, "completed", "success")
	missing := Check{Name: "check", State: CIPending}
	askPR := runsQuery(prKey)
	askPush := runsQuery(pushKey)

	tests := []struct {
		name       string
		runs       []workflowRun
		key        CIKey
		required   []string
		wantState  string
		wantChecks []Check
		wantPaths  []string
	}{
		{
			name: "PR checks on B passed", runs: []workflowRun{prRun(1, shaB, passedJob...)}, key: prKey, required: []string{"check"},
			wantState: CISuccess, wantChecks: []Check{passed}, wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "head moved to B while only A is green", runs: []workflowRun{prRun(1, shaA, passedJob...)}, key: prKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPR},
		},
		{
			name: "PR on B passed, push to develop on M not started", runs: []workflowRun{prRun(1, shaB, passedJob...)}, key: pushKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPush},
		},
		{
			name: "push to develop on M queued", runs: []workflowRun{prRun(1, shaB, passedJob...), pushRun(2, shaM, job("check", "queued", ""))},
			key: pushKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{check(CIPending, "queued", "")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "push to develop on M running", runs: []workflowRun{pushRun(2, shaM, job("check", "in_progress", ""))},
			key: pushKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{check(CIPending, "in_progress", "")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "cancelled push to develop on M keeps the wait", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "cancelled"))},
			key: pushKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{check(CIPending, "completed", "cancelled")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "push to develop on M passed", runs: []workflowRun{prRun(1, shaB, passedJob...), pushRun(2, shaM, passedJob...)},
			key: pushKey, required: []string{"check"},
			wantState: CISuccess, wantChecks: []Check{passed}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "push to develop on M failed", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "failure"))},
			key: pushKey, required: []string{"check"},
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "failure")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "timed out is a failure", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "timed_out"))},
			key: pushKey, required: []string{"check"},
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "timed_out")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "skipped is not a success", runs: []workflowRun{pushRun(2, shaM, job("check", "completed", "skipped"))},
			key: pushKey, required: []string{"check"},
			wantState: CIFailure, wantChecks: []Check{check(CIFailure, "completed", "skipped")}, wantPaths: []string{askPush, jobsQuery(2)},
		},
		{
			name: "a required check nobody runs is awaited", runs: []workflowRun{prRun(1, shaB, passedJob...)}, key: prKey, required: []string{"check", "lint"},
			wantState: CIPending, wantChecks: []Check{passed, {Name: "lint", State: CIPending}}, wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "push to the PR branch is not the PR checks", runs: []workflowRun{pushRun(1, shaB, passedJob...)},
			key: prKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPR},
		},
		{
			name: "PR checks on the merge commit are not the push checks", runs: []workflowRun{prRun(1, shaM, passedJob...)},
			key: pushKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPush},
		},
		{
			name: "push to another branch is not the push to develop", runs: []workflowRun{{id: 1, event: EventPush, branch: "main", sha: shaM, jobs: passedJob}},
			key: pushKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{missing}, wantPaths: []string{askPush},
		},
		{
			name: "the newest run decides", runs: []workflowRun{prRun(1, shaB, job("check", "completed", "failure")), prRun(2, shaB, passedJob...)},
			key: prKey, required: []string{"check"},
			wantState: CISuccess, wantChecks: []Check{passed}, wantPaths: []string{askPR, jobsQuery(2)},
		},
		{
			name: "the newest run keeps the wait", runs: []workflowRun{prRun(1, shaB, passedJob...), prRun(2, shaB, job("check", "in_progress", ""))},
			key: prKey, required: []string{"check"},
			wantState: CIPending, wantChecks: []Check{check(CIPending, "in_progress", "")}, wantPaths: []string{askPR, jobsQuery(2)},
		},
		{
			name: "checks spread over several runs", runs: []workflowRun{
				prRun(1, shaB, job("check", "completed", "success")),
				prRun(2, shaB, job("lint", "completed", "success")),
			},
			key: prKey, required: []string{"check", "lint"},
			wantState: CISuccess, wantChecks: []Check{passed, {Name: "lint", State: CISuccess, Status: "completed", Conclusion: "success", URL: jobURL}},
			wantPaths: []string{askPR, jobsQuery(2), jobsQuery(1)},
		},
		{
			name: "one failed check fails the observation", runs: []workflowRun{prRun(1, shaB, job("check", "completed", "success"), job("lint", "completed", "failure"))},
			key: prKey, required: []string{"check", "lint"},
			wantState: CIFailure, wantChecks: []Check{passed, {Name: "lint", State: CIFailure, Status: "completed", Conclusion: "failure", URL: jobURL}},
			wantPaths: []string{askPR, jobsQuery(1)},
		},
		{
			name: "a failure after a pending check fails the observation", runs: []workflowRun{prRun(1, shaB, job("lint", "in_progress", ""), job("check", "completed", "failure"))},
			key: prKey, required: []string{"lint", "check"},
			wantState: CIFailure, wantChecks: []Check{{Name: "lint", State: CIPending, Status: "in_progress", URL: jobURL}, check(CIFailure, "completed", "failure")},
			wantPaths: []string{askPR, jobsQuery(1)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := runsServer{runs: tc.runs}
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
		name       string
		runs       []workflowRun
		runsStatus int
		jobsStatus int
		runsHeader http.Header
		runsBody   string
		jobsBody   string
		wantErr    error
		wantPaths  []string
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
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := runsServer{runs: tc.runs, runsStatus: tc.runsStatus, jobsStatus: tc.jobsStatus, runsHeader: tc.runsHeader, runsBody: tc.runsBody, jobsBody: tc.jobsBody}
			server := fixture.start(t)
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).RequiredChecks(context.Background(), prKey, []string{"check"})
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
		required []string
	}{
		{"empty required list", prKey, nil},
		{"branch missing", CIKey{"example/tp", "", EventPush, shaM}, []string{"check"}},
		{"event missing", CIKey{"example/tp", "develop", "", shaM}, []string{"check"}},
		{"commit missing", CIKey{"example/tp", "develop", EventPush, ""}, []string{"check"}},
		{"repository without owner", CIKey{"tp", "develop", EventPush, shaM}, []string{"check"}},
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
