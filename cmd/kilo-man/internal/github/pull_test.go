package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
	"time"
)

const pullRequestJSON = `{"id":1,"node_id":"PR_kwD","number":7,"state":"open","merged":false,"html_url":"https://github.com/example/tp/pull/7","head":{"ref":"feature/8-pr-ci-state","sha":"bbbb0000"},"base":{"ref":"develop","sha":"cccc0000"}}`
const commentsJSON = `[{"id":11,"node_id":"IC_kwDAAA","user":{"login":"kilo-man"},"body":"Отчёт: make check прошёл","created_at":"2026-12-06T19:38:01Z","html_url":"https://github.com/example/tp/pull/7#issuecomment-11"},{"id":12,"node_id":"IC_kwDBBB","user":{"login":"reviewer-bot"},"body":"FAIL на aaaa0000","created_at":"2026-12-06T19:40:00Z","html_url":"https://github.com/example/tp/pull/7#issuecomment-12"}]`
const reviewsJSON = `[{"id":21,"node_id":"PRR_kwDAAA","user":{"login":"reviewer-bot"},"state":"CHANGES_REQUESTED","body":"FAIL","commit_id":"aaaa0000","submitted_at":"2026-12-06T19:39:00Z","html_url":"https://github.com/example/tp/pull/7#pullrequestreview-21"},{"id":22,"node_id":"PRR_kwDBBB","user":{"login":"reviewer-bot"},"state":"APPROVED","body":"PASS","commit_id":"bbbb0000","submitted_at":"2026-12-06T19:41:00Z","html_url":"https://github.com/example/tp/pull/7#pullrequestreview-22"}]`

const (
	readPull     = "GET /repos/example/tp/pulls/7"
	readComments = "GET /repos/example/tp/issues/7/comments?page=1&per_page=100"
	readReviews  = "GET /repos/example/tp/pulls/7/reviews?page=1&per_page=100"
)

func TestPullRequest(t *testing.T) {
	readAll := []string{readPull, readComments, readReviews}

	tests := []struct {
		name           string
		pullBody       string
		commentsBody   string
		reviewsBody    string
		pullStatus     int
		commentsStatus int
		reviewsStatus  int
		want           PullRequest
		wantErr        error
		wantPaths      []string
	}{
		{
			name: "head moved to B keeps reviews on A and B", pullBody: pullRequestJSON, commentsBody: commentsJSON, reviewsBody: reviewsJSON,
			want: PullRequest{
				Number: 7, State: "open", HeadBranch: "feature/8-pr-ci-state", HeadSHA: "bbbb0000", BaseBranch: "develop", BaseSHA: "cccc0000", URL: "https://github.com/example/tp/pull/7",
				Comments: []Comment{
					{
						ID:        "IC_kwDAAA",
						Author:    "kilo-man",
						Body:      "Отчёт: make check прошёл",
						CreatedAt: time.Date(2026, 12, 6, 19, 38, 1, 0, time.UTC),
						URL:       "https://github.com/example/tp/pull/7#issuecomment-11",
					},
					{
						ID:        "IC_kwDBBB",
						Author:    "reviewer-bot",
						Body:      "FAIL на aaaa0000",
						CreatedAt: time.Date(2026, 12, 6, 19, 40, 0, 0, time.UTC),
						URL:       "https://github.com/example/tp/pull/7#issuecomment-12",
					},
				},
				Reviews: []Review{
					{
						ID:          "PRR_kwDAAA",
						Author:      "reviewer-bot",
						State:       "CHANGES_REQUESTED",
						Body:        "FAIL",
						Commit:      "aaaa0000",
						SubmittedAt: time.Date(2026, 12, 6, 19, 39, 0, 0, time.UTC),
						URL:         "https://github.com/example/tp/pull/7#pullrequestreview-21",
					},
					{
						ID:          "PRR_kwDBBB",
						Author:      "reviewer-bot",
						State:       "APPROVED",
						Body:        "PASS",
						Commit:      "bbbb0000",
						SubmittedAt: time.Date(2026, 12, 6, 19, 41, 0, 0, time.UTC),
						URL:         "https://github.com/example/tp/pull/7#pullrequestreview-22",
					},
				},
			},
			wantPaths: readAll,
		},
		{
			name: "no discussion yet", pullBody: pullRequestJSON, commentsBody: `[]`, reviewsBody: `[]`, wantPaths: readAll,
			want: PullRequest{Number: 7, State: "open", HeadBranch: "feature/8-pr-ci-state", HeadSHA: "bbbb0000", BaseBranch: "develop", BaseSHA: "cccc0000", URL: "https://github.com/example/tp/pull/7"},
		},
		{
			// The title and the description come with the pull request: the admission reads
			// them for a reference that would close an issue at the merge.
			name: "title and description", pullBody: `{"number":7,"state":"open","html_url":"u","title":"M2-10: закрытие issue","body":"Задача: #11","head":{"ref":"feature/11-close","sha":"bbbb0000"},"base":{"ref":"develop"}}`,
			commentsBody: `[]`, reviewsBody: `[]`, wantPaths: readAll,
			want: PullRequest{Number: 7, State: "open", HeadBranch: "feature/11-close", HeadSHA: "bbbb0000", BaseBranch: "develop",
				URL: "u", Title: "M2-10: закрытие issue", Body: "Задача: #11"},
		},
		{
			name: "merged pull request", pullBody: `{"number":7,"state":"closed","merged":true,"html_url":"u","head":{"ref":"feature/8-pr-ci-state","sha":"bbbb0000"},"base":{"ref":"develop"}}`, commentsBody: `[]`, reviewsBody: `[]`, wantPaths: readAll,
			want: PullRequest{Number: 7, State: "closed", Merged: true, HeadBranch: "feature/8-pr-ci-state", HeadSHA: "bbbb0000", BaseBranch: "develop", URL: "u"},
		},
		{name: "pull request missing", pullStatus: http.StatusNotFound, wantErr: ErrNotFound, wantPaths: []string{readPull}},
		{name: "answer for other number", pullBody: `{"number":8,"html_url":"u","head":{"ref":"f","sha":"s"},"base":{"ref":"develop"}}`, commentsBody: `[]`, reviewsBody: `[]`, wantErr: ErrUnavailable,
			wantPaths: []string{readPull}},
		{name: "head without commit", pullBody: `{"number":7,"html_url":"u","head":{"ref":"f","sha":""},"base":{"ref":"develop"}}`, commentsBody: `[]`, reviewsBody: `[]`, wantErr: ErrUnavailable,
			wantPaths: []string{readPull}},
		{name: "base without branch", pullBody: `{"number":7,"html_url":"u","head":{"ref":"f","sha":"s"},"base":{"ref":""}}`, commentsBody: `[]`, reviewsBody: `[]`, wantErr: ErrUnavailable,
			wantPaths: []string{readPull}},
		{name: "comments forbidden", pullBody: pullRequestJSON, commentsStatus: http.StatusForbidden, reviewsBody: reviewsJSON, wantErr: ErrUnauthorized,
			wantPaths: []string{readPull, readComments}},
		{name: "comments rate limited", pullBody: pullRequestJSON, commentsStatus: http.StatusTooManyRequests, reviewsBody: reviewsJSON, wantErr: ErrUnavailable,
			wantPaths: []string{readPull, readComments}},
		{name: "comments truncated", pullBody: pullRequestJSON, commentsBody: `[{"node_id":`, reviewsBody: reviewsJSON, wantErr: ErrUnavailable,
			wantPaths: []string{readPull, readComments}},
		{name: "reviews forbidden", pullBody: pullRequestJSON, commentsBody: commentsJSON, reviewsStatus: http.StatusForbidden, wantErr: ErrUnauthorized,
			wantPaths: readAll},
		{name: "reviews unavailable", pullBody: pullRequestJSON, commentsBody: commentsJSON, reviewsStatus: http.StatusBadGateway, wantErr: ErrUnavailable,
			wantPaths: readAll},
		{name: "reviews truncated", pullBody: pullRequestJSON, commentsBody: commentsJSON, reviewsBody: `[{"node_id":`, wantErr: ErrUnavailable,
			wantPaths: readAll},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.RequestURI())
				status, body := tc.pullStatus, tc.pullBody
				switch r.URL.Path {
				case "/repos/example/tp/issues/7/comments":
					status, body = tc.commentsStatus, tc.commentsBody
				case "/repos/example/tp/pulls/7/reviews":
					status, body = tc.reviewsStatus, tc.reviewsBody
				}
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				io.WriteString(w, body)
			}))
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).PullRequest(context.Background(), "example/tp", 7)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("PullRequest() error = %v; want %v", err, tc.wantErr)
				}
				if !reflect.DeepEqual(got, PullRequest{}) {
					t.Errorf("PullRequest() = %+v; want zero value next to the error", got)
				}
			} else {
				if err != nil {
					t.Fatalf("PullRequest() error = %v", err)
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Errorf("PullRequest() = %+v; want %+v", got, tc.want)
				}
			}
			if !reflect.DeepEqual(paths, tc.wantPaths) {
				t.Errorf("requests = %q; want %q", paths, tc.wantPaths)
			}
		})
	}
}

func TestPullRequestReadsEveryPage(t *testing.T) {
	// The discussion of 102 comments is answered by a full page, a short page and nothing more.
	page := func(number int) []map[string]string {
		items := []map[string]string{}
		for id := (number-1)*100 + 1; id <= number*100 && id <= 102; id++ {
			items = append(items, map[string]string{"node_id": fmt.Sprintf("IC_%d", id), "body": "комментарий"})
		}
		return items
	}
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/repos/example/tp/pulls/7":
			io.WriteString(w, pullRequestJSON)
		case "/repos/example/tp/issues/7/comments":
			number, _ := strconv.Atoi(r.URL.Query().Get("page"))
			json.NewEncoder(w).Encode(page(number))
		default:
			io.WriteString(w, `[]`)
		}
	}))
	defer server.Close()

	got, err := NewClient(server.URL, server.Client()).PullRequest(context.Background(), "example/tp", 7)
	if err != nil {
		t.Fatalf("PullRequest() error = %v", err)
	}
	if len(got.Comments) != 102 || got.Comments[0].ID != "IC_1" || got.Comments[101].ID != "IC_102" {
		t.Errorf("PullRequest().Comments = %d comments, first %+v, last %+v; want 102 in order", len(got.Comments), got.Comments[0], got.Comments[len(got.Comments)-1])
	}
	want := []string{readPull, readComments, "GET /repos/example/tp/issues/7/comments?page=2&per_page=100", readReviews}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("requests = %q; want %q", paths, want)
	}
}

func TestPullRequestByHead(t *testing.T) {
	// GitHub answers the list of the branch; a pull request of another head is ignored.
	const list = `[{"number":7,"html_url":"https://github.com/example/tp/pull/7","head":{"ref":"feature/11-rework","sha":"aaaa0000"},"base":{"ref":"develop","sha":"cccc0000"}},
		{"number":8,"html_url":"https://github.com/example/tp/pull/8","head":{"ref":"feature/11-other","sha":"cccc0000"},"base":{"ref":"develop","sha":"dddd0000"}}]`
	tests := []struct {
		name    string
		body    string
		status  int
		want    PullRequest
		wantErr error
	}{
		{name: "pull request of the branch", body: list, want: PullRequest{Number: 7, State: "open",
			HeadBranch: "feature/11-rework", HeadSHA: "aaaa0000", BaseBranch: "develop", BaseSHA: "cccc0000", URL: "https://github.com/example/tp/pull/7"}},
		{name: "no pull request yet", body: `[]`, wantErr: ErrNotFound},
		{name: "pull request without commit", body: `[{"number":7,"html_url":"u","head":{"ref":"feature/11-rework","sha":""},"base":{"ref":"develop"}}]`,
			wantErr: ErrUnavailable},
		{name: "access denied", status: http.StatusUnauthorized, wantErr: ErrUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.RequestURI())
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				io.WriteString(w, tc.body)
			}))
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).PullRequestByHead(context.Background(), "example/tp", "feature/11-rework", "develop")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("PullRequestByHead() error = %v; want %v", err, tc.wantErr)
			}
			if err != nil {
				if !reflect.DeepEqual(got, PullRequest{}) {
					t.Errorf("PullRequestByHead() = %+v; want zero value next to the error", got)
				}
			} else if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("PullRequestByHead() = %+v; want %+v", got, tc.want)
			}
			want := []string{"GET /repos/example/tp/pulls?base=develop&head=example%3Afeature%2F11-rework&page=1&per_page=100&state=open"}
			if !reflect.DeepEqual(paths, want) {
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
	for _, args := range [][3]string{{"example/tp", "", "develop"}, {"example/tp", "feature/11-rework", ""}, {"tp", "feature/11-rework", "develop"}} {
		if _, err := NewClient(server.URL, server.Client()).PullRequestByHead(context.Background(), args[0], args[1], args[2]); !errors.Is(err, ErrNotFound) {
			t.Errorf("PullRequestByHead(%q) error = %v; want %v", args, err, ErrNotFound)
		}
	}
	if calls != 0 {
		t.Errorf("made %d requests for invalid input; want 0", calls)
	}
}

func TestPullRequestInvalidInputMakesNoRequest(t *testing.T) {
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
			if _, err := NewClient(server.URL, server.Client()).PullRequest(context.Background(), tc.repo, tc.issue); !errors.Is(err, ErrNotFound) {
				t.Errorf("PullRequest() error = %v; want %v", err, ErrNotFound)
			}
			if paths != 0 {
				t.Errorf("made %d requests; want 0", paths)
			}
		})
	}
}

func TestPullRequestState(t *testing.T) {
	// The state alone costs one request: the discussion and the review history are not read. A
	// pull request closed by hand is closed and not merged, a merged one is closed and merged.
	tests := []struct {
		name       string
		pullBody   string
		pullStatus int
		want       PullRequest
		wantErr    error
	}{
		{name: "open", pullBody: pullRequestJSON,
			want: PullRequest{Number: 7, State: "open", HeadBranch: "feature/8-pr-ci-state", HeadSHA: "bbbb0000",
				BaseBranch: "develop", BaseSHA: "cccc0000", URL: "https://github.com/example/tp/pull/7"}},
		{name: "closed by hand", pullBody: `{"number":7,"state":"closed","merged":false,"html_url":"u","head":{"ref":"feature/8-pr-ci-state","sha":"bbbb0000"},"base":{"ref":"develop","sha":"cccc0000"}}`,
			want: PullRequest{Number: 7, State: "closed", HeadBranch: "feature/8-pr-ci-state", HeadSHA: "bbbb0000",
				BaseBranch: "develop", BaseSHA: "cccc0000", URL: "u"}},
		{name: "merged", pullBody: `{"number":7,"state":"closed","merged":true,"merge_commit_sha":"dddd0000","html_url":"u","head":{"ref":"feature/8-pr-ci-state","sha":"bbbb0000"},"base":{"ref":"develop","sha":"cccc0000"}}`,
			want: PullRequest{Number: 7, State: "closed", Merged: true, MergeSHA: "dddd0000", HeadBranch: "feature/8-pr-ci-state",
				HeadSHA: "bbbb0000", BaseBranch: "develop", BaseSHA: "cccc0000", URL: "u"}},
		{name: "pull request missing", pullStatus: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "answer for other number", pullBody: `{"number":8,"html_url":"u","head":{"ref":"f","sha":"s"},"base":{"ref":"develop"}}`,
			wantErr: ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.RequestURI())
				if tc.pullStatus != 0 {
					w.WriteHeader(tc.pullStatus)
				}
				io.WriteString(w, tc.pullBody)
			}))
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).PullRequestState(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("PullRequestState() error = %v; want %v", err, tc.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("PullRequestState() = %+v; want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(paths, []string{readPull}) {
				t.Errorf("requests = %q; want one: %q", paths, readPull)
			}
		})
	}
}
