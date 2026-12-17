package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
	"time"
)

const (
	closePath     = "/repos/example/tp/issues/7"
	closeRequest  = `{"state":"closed","state_reason":"completed"}`
	commitsRead   = "GET /repos/example/tp/pulls/7/commits?page=1&per_page=100"
	commitsSecond = "GET /repos/example/tp/pulls/7/commits?page=2&per_page=100"
)

func TestCloseIssue(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		header  http.Header
		wantErr error
	}{
		{name: "closed as completed", status: http.StatusOK, body: `{"number":7,"state":"closed","state_reason":"completed"}`},
		{name: "closed already", status: http.StatusOK, body: `{"number":7,"state":"closed"}`},
		{name: "issue is locked", status: http.StatusUnprocessableEntity,
			body: `{"message":"Issue is locked."}`, wantErr: ErrCloseRefused},
		{name: "issues are disabled", status: http.StatusMethodNotAllowed, body: `{"message":"Issues are disabled"}`,
			wantErr: ErrCloseRefused},
		{name: "conflict", status: http.StatusConflict, body: `{"message":"Conflict"}`, wantErr: ErrCloseRefused},
		{name: "server failed", status: http.StatusInternalServerError, body: `{"message":"Server Error"}`,
			wantErr: ErrCloseUnknown},
		{name: "gateway timed out", status: http.StatusGatewayTimeout, body: `<html>timeout</html>`,
			wantErr: ErrCloseUnknown},
		{name: "answer does not show the issue closed", status: http.StatusOK, body: `{"number":7,"state":"open"}`,
			wantErr: ErrCloseUnknown},
		{name: "answer unreadable", status: http.StatusOK, body: `{"state":`, wantErr: ErrCloseUnknown},
		{name: "answer without a body", status: http.StatusOK, wantErr: ErrCloseUnknown},
		{name: "issue missing", status: http.StatusNotFound, body: `{"message":"Not Found"}`, wantErr: ErrNotFound},
		{name: "access denied", status: http.StatusUnauthorized, body: `{"message":"Bad credentials"}`,
			wantErr: ErrUnauthorized},
		{name: "forbidden", status: http.StatusForbidden, body: `{"message":"Must have push access."}`,
			wantErr: ErrUnauthorized},
		{name: "rate limit stopped the request", status: http.StatusForbidden,
			header: http.Header{"X-RateLimit-Remaining": {"0"}}, body: `{"message":"API rate limit exceeded"}`,
			wantErr: ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests, bodies []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				requests = append(requests, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Content-Type"))
				bodies = append(bodies, string(body))
				for key, values := range tc.header {
					w.Header()[key] = values
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()

			err := NewClient(server.URL, server.Client()).CloseIssue(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CloseIssue() error = %v; want %v", err, tc.wantErr)
			}
			// Exactly one request goes out, whatever GitHub answers: the closed state with the
			// reason completed and nothing else.
			if want := []string{"PATCH " + closePath + " application/json"}; !reflect.DeepEqual(requests, want) {
				t.Errorf("requests = %q; want %q", requests, want)
			}
			if want := []string{closeRequest}; !reflect.DeepEqual(bodies, want) {
				t.Errorf("bodies = %q; want %q", bodies, want)
			}
		})
	}
}

// TestCloseIssueWithoutAnAnswerIsUnknown covers a lost answer: the request may have been
// fulfilled, so the outcome is unknown — and never a refusal — whether the transport failed or
// the answer did not come in time.
func TestCloseIssueWithoutAnAnswerIsUnknown(t *testing.T) {
	t.Run("transport failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		server.Close()

		err := NewClient(server.URL, &http.Client{}).CloseIssue(context.Background(), "example/tp", 7)
		if !errors.Is(err, ErrCloseUnknown) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrCloseRefused) {
			t.Errorf("CloseIssue() error = %v; want %v inside %v and not %v", err, ErrCloseUnknown, ErrUnavailable,
				ErrCloseRefused)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
			io.WriteString(w, `{"state":"closed"}`)
		}))
		defer server.Close()
		defer close(release)

		client := NewClient(server.URL, &http.Client{Timeout: 50 * time.Millisecond})
		if err := client.CloseIssue(context.Background(), "example/tp", 7); !errors.Is(err, ErrCloseUnknown) {
			t.Errorf("CloseIssue() error = %v; want %v", err, ErrCloseUnknown)
		}
	})
}

func TestCloseIssueRefusesWhatCannotBeAsked(t *testing.T) {
	for _, tc := range []struct {
		name   string
		repo   string
		number int
	}{
		{"non-positive number", "example/tp", 0},
		{"negative number", "example/tp", -7},
		{"repository without owner", "tp", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if err := NewClient(server.URL, server.Client()).CloseIssue(context.Background(), tc.repo, tc.number); !errors.Is(err, ErrNotFound) {
				t.Errorf("CloseIssue() error = %v; want %v", err, ErrNotFound)
			}
			if calls != 0 {
				t.Errorf("made %d requests; want 0", calls)
			}
		})
	}
}

func TestPullRequestCommits(t *testing.T) {
	t.Run("messages oldest first, page by page", func(t *testing.T) {
		var paths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.Method+" "+r.URL.RequestURI())
			if r.URL.Query().Get("page") == "2" {
				io.WriteString(w, `[{"sha":"bbbb0000","commit":{"message":"fix: the second\n\nЗадача: #7"}}]`)
				return
			}
			items := `[{"sha":"aaaa0000","commit":{"message":"feat: the first"}}`
			for i := 0; i < pageSize-1; i++ {
				items += `,{"sha":"ffff` + strconv.Itoa(1000+i) + `","commit":{"message":"wip"}}`
			}
			io.WriteString(w, items+`]`)
		}))
		defer server.Close()

		got, err := NewClient(server.URL, server.Client()).PullRequestCommits(context.Background(), "example/tp", 7)
		if err != nil {
			t.Fatalf("PullRequestCommits() error = %v", err)
		}
		want := []string{"feat: the first", "fix: the second\n\nЗадача: #7"}
		if len(got) != pageSize+1 || !reflect.DeepEqual(got[:1], want[:1]) || !reflect.DeepEqual(got[len(got)-1:], want[1:]) {
			t.Errorf("PullRequestCommits() = %d сообщений, первое %q, последнее %q; want %d сообщений, первое %q, последнее %q",
				len(got), got[0], got[len(got)-1], pageSize+1, want[0], want[1])
		}
		if want := []string{commitsRead, commitsSecond}; !reflect.DeepEqual(paths, want) {
			t.Errorf("requests = %q; want %q", paths, want)
		}
	})
	t.Run("no commits", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `[]`)
		}))
		defer server.Close()
		got, err := NewClient(server.URL, server.Client()).PullRequestCommits(context.Background(), "example/tp", 7)
		if err != nil || len(got) != 0 {
			t.Errorf("PullRequestCommits() = %q, %v; want ни одного сообщения", got, err)
		}
	})
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"pull request missing", http.StatusNotFound, `{"message":"Not Found"}`, ErrNotFound},
		{"forbidden", http.StatusForbidden, `{"message":"Resource not accessible"}`, ErrUnauthorized},
		{"truncated", http.StatusOK, `[{"sha":`, ErrUnavailable},
		{"an item without a commit", http.StatusOK, `[{"sha":"aaaa0000"}]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			got, err := NewClient(server.URL, server.Client()).PullRequestCommits(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.want) {
				t.Fatalf("PullRequestCommits() error = %v; want %v", err, tc.want)
			}
			if tc.want == nil && !reflect.DeepEqual(got, []string{""}) {
				t.Errorf("PullRequestCommits() = %q; want одно пустое сообщение: коммит без текста", got)
			}
		})
	}
	if _, err := NewClient("http://example.invalid", &http.Client{}).PullRequestCommits(context.Background(), "tp", 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("PullRequestCommits() без владельца репозитория error = %v; want %v", err, ErrNotFound)
	}
	if _, err := NewClient("http://example.invalid", &http.Client{}).PullRequestCommits(context.Background(), "example/tp", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("PullRequestCommits() с номером 0 error = %v; want %v", err, ErrNotFound)
	}
}
