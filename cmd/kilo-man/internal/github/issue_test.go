package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const repositoryJSON = `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`
const issueJSON = `{"id":456,"node_id":"I_kwD","number":7,"title":"M1-11","body":"Подключить issue","html_url":"https://github.com/example/tp/issues/7","state":"open","user":{"login":"MinistrBob"}}`
const pullJSON = `{"id":456,"node_id":"PR_kwD","number":7,"title":"PR","html_url":"https://github.com/example/tp/pull/7","pull_request":{"url":"u"}}`

func TestIssue(t *testing.T) {
	tests := []struct {
		name, repo, repositoryBody, issueBody string
		issue, repositoryStatus, issueStatus  int
		issueHeader                           http.Header
		want                                  Issue
		wantErr                               error
	}{
		{
			name: "success", repo: "example/tp", issue: 7,
			repositoryBody: repositoryJSON, issueBody: issueJSON,
			want: Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 7, Title: "M1-11", Body: "Подключить issue",
				URL: "https://github.com/example/tp/issues/7", State: "open", Author: "MinistrBob"},
		},
		{
			// The reason of the state tells a closed issue that was done from one that was
			// cancelled: the closing of an issue is confirmed by the first alone.
			name: "closed as completed", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON,
			issueBody: `{"id":456,"node_id":"I_kwD","number":7,"title":"M1-11","html_url":"https://github.com/example/tp/issues/7","state":"closed","state_reason":"completed","user":{"login":"MinistrBob"}}`,
			want: Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 7, Title: "M1-11",
				URL: "https://github.com/example/tp/issues/7", State: "closed", StateReason: "completed", Author: "MinistrBob"},
		},
		{
			name: "closed as not planned", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON,
			issueBody: `{"id":456,"node_id":"I_kwD","number":7,"title":"M1-11","html_url":"https://github.com/example/tp/issues/7","state":"closed","state_reason":"not_planned"}`,
			want: Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 7, Title: "M1-11",
				URL: "https://github.com/example/tp/issues/7", State: "closed", StateReason: "not_planned"},
		},
		{name: "repository missing", repo: "example/tp", issue: 7, repositoryStatus: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "issue missing", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueStatus: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "number is pull request", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueBody: pullJSON, wantErr: ErrNotFound},
		{name: "repository unavailable", repo: "example/tp", issue: 7, repositoryStatus: http.StatusBadGateway, wantErr: ErrUnavailable},
		{name: "issue rate limited", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueStatus: http.StatusTooManyRequests, wantErr: ErrUnavailable},
		{name: "issue primary limit exhausted", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueStatus: http.StatusForbidden,
			issueHeader: http.Header{"X-RateLimit-Remaining": {"0"}}, issueBody: `{"message":"API rate limit exceeded"}`, wantErr: ErrUnavailable},
		{name: "issue secondary limit by retry-after", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueStatus: http.StatusForbidden,
			issueHeader: http.Header{"Retry-After": {"60"}}, issueBody: `{"message":"You have exceeded a secondary rate limit."}`, wantErr: ErrUnavailable},
		{name: "issue limit exhausted by message only", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueStatus: http.StatusForbidden,
			issueBody: `{"message":"API rate limit exceeded for 1.2.3.4."}`, wantErr: ErrUnavailable},
		{name: "repository empty node id", repo: "example/tp", issue: 7, repositoryBody: `{"id":123,"full_name":"example/tp"}`, issueBody: issueJSON, wantErr: ErrUnavailable},
		{name: "unauthorized", repo: "example/tp", issue: 7, repositoryStatus: http.StatusUnauthorized, wantErr: ErrUnauthorized},
		{name: "forbidden", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueStatus: http.StatusForbidden, issueBody: `{"message":"Must have admin rights to Repository."}`, wantErr: ErrUnauthorized},
		{name: "repository forbidden", repo: "example/tp", issue: 7, repositoryStatus: http.StatusForbidden, repositoryBody: `{"message":"Resource not accessible by integration"}`, wantErr: ErrUnauthorized},
		{name: "repository limit exhausted", repo: "example/tp", issue: 7, repositoryStatus: http.StatusForbidden, repositoryBody: `{"message":"API rate limit exceeded"}`, wantErr: ErrUnavailable},
		{name: "truncated answer", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueBody: `{"node_id":`, wantErr: ErrUnavailable},
		{name: "answer for other number", repo: "example/tp", issue: 7, repositoryBody: repositoryJSON, issueBody: `{"node_id":"I","number":8,"html_url":"u"}`, wantErr: ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.RequestURI())
				if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
					t.Errorf("Accept = %q", got)
				}
				status := http.StatusOK
				body := tc.repositoryBody
				if r.URL.Path == "/repos/example/tp/issues/7" {
					if tc.issueStatus != 0 {
						status = tc.issueStatus
					}
					body = tc.issueBody
					for key, values := range tc.issueHeader {
						w.Header()[key] = values
					}
				} else if tc.repositoryStatus != 0 {
					status = tc.repositoryStatus
				}
				w.WriteHeader(status)
				io.WriteString(w, body)
			}))
			defer server.Close()

			got, err := NewClient(server.URL+"/", server.Client()).Issue(context.Background(), tc.repo, tc.issue)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Issue() error = %v; want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Issue() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("Issue() = %+v; want %+v", got, tc.want)
			}
			if got.RepoID == "" {
				t.Errorf("Issue().RepoID is empty")
			}
			if want := []string{"GET /repos/example/tp", "GET /repos/example/tp/issues/7"}; len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
				t.Errorf("requests = %q; want %q", paths, want)
			}
		})
	}
}

func TestIssueInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name, repo string
		issue      int
	}{{"non-positive number", "example/tp", 0}, {"repository without owner", "tp", 7}} {
		t.Run(tc.name, func(t *testing.T) {
			paths := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if _, err := NewClient(server.URL, server.Client()).Issue(context.Background(), tc.repo, tc.issue); !errors.Is(err, ErrNotFound) {
				t.Errorf("Issue() error = %v; want %v", err, ErrNotFound)
			}
			if paths != 0 {
				t.Errorf("made %d requests; want 0", paths)
			}
		})
	}
}

func TestIssueTransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	if _, err := NewClient(server.URL, server.Client()).Issue(context.Background(), "example/tp", 7); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Issue() against stopped server error = %v; want %v", err, ErrUnavailable)
	}
}

func TestIssueEscapesRepository(t *testing.T) {
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	NewClient(server.URL, server.Client()).Issue(context.Background(), "ex ample/tp?x", 7)
	if want := "/repos/ex%20ample/tp%3Fx"; path != want {
		t.Errorf("request path = %q; want %q", path, want)
	}
}

func TestIssueState(t *testing.T) {
	// The state alone costs one request, and the repository is not read: RepoID stays empty. The
	// reason of the state tells an issue closed as cancelled from one closed as done.
	tests := []struct {
		name        string
		issueBody   string
		issueStatus int
		want        Issue
		wantErr     error
	}{
		{name: "open", issueBody: issueJSON,
			want: Issue{IssueID: "I_kwD", Number: 7, Title: "M1-11", Body: "Подключить issue",
				URL: "https://github.com/example/tp/issues/7", State: "open", Author: "MinistrBob"}},
		{name: "closed as not planned",
			issueBody: `{"id":456,"node_id":"I_kwD","number":7,"title":"M1-11","html_url":"https://github.com/example/tp/issues/7","state":"closed","state_reason":"not_planned","user":{"login":"MinistrBob"}}`,
			want: Issue{IssueID: "I_kwD", Number: 7, Title: "M1-11", URL: "https://github.com/example/tp/issues/7", State: "closed",
				StateReason: "not_planned", Author: "MinistrBob"}},
		{name: "issue missing", issueStatus: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "number is pull request", issueBody: pullJSON, wantErr: ErrNotFound},
		{name: "answer for other number", issueBody: `{"node_id":"I","number":8,"html_url":"u"}`, wantErr: ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.RequestURI())
				if tc.issueStatus != 0 {
					w.WriteHeader(tc.issueStatus)
				}
				io.WriteString(w, tc.issueBody)
			}))
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).IssueState(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("IssueState() error = %v; want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if got != tc.want || got.RepoID != "" {
				t.Errorf("IssueState() = %+v; want %+v without RepoID", got, tc.want)
			}
			if want := []string{"GET /repos/example/tp/issues/7"}; len(paths) != 1 || paths[0] != want[0] {
				t.Errorf("requests = %q; want %q", paths, want)
			}
		})
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	for _, tc := range []struct {
		repo  string
		issue int
	}{{"example/tp", 0}, {"tp", 7}} {
		if _, err := NewClient(server.URL, server.Client()).IssueState(context.Background(), tc.repo, tc.issue); !errors.Is(err, ErrNotFound) {
			t.Errorf("IssueState(%q, %d) error = %v; want %v", tc.repo, tc.issue, err, ErrNotFound)
		}
	}
	if calls != 0 {
		t.Errorf("made %d requests for invalid input; want 0", calls)
	}
}
