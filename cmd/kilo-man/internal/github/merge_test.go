package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

const (
	mergeCommit = "dddd4444444444444444444444444444444444" // the commit GitHub named as the result of the merge
	mergePath   = "/repos/example/tp/pulls/7/merge"
)

const mergedJSON = `{"sha":"` + mergeCommit + `","merged":true,"message":"Pull Request successfully merged"}`

func TestMerge(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		status     int
		body       string
		header     http.Header
		want       string
		wantMethod string
		wantErr    error
	}{
		{name: "merged with a merge commit by default", status: http.StatusOK, body: mergedJSON,
			want: mergeCommit, wantMethod: MergeCommit},
		{name: "squash names the commit of the merge", method: MergeSquash, status: http.StatusOK, body: mergedJSON,
			want: mergeCommit, wantMethod: MergeSquash},
		{name: "rebase", method: MergeRebase, status: http.StatusOK, body: mergedJSON,
			want: mergeCommit, wantMethod: MergeRebase},
		{name: "pull request is not mergeable", status: http.StatusMethodNotAllowed,
			body: `{"message":"Pull request is not mergeable."}`, wantErr: ErrMergeRefused},
		{name: "head is not the expected one", status: http.StatusConflict,
			body: `{"message":"Head sha must match the current HEAD of the branch."}`, wantErr: ErrMergeRefused},
		{name: "server failed", status: http.StatusInternalServerError, body: `{"message":"Server Error"}`,
			wantErr: ErrMergeUnknown},
		{name: "gateway timed out", status: http.StatusGatewayTimeout, body: `<html>timeout</html>`,
			wantErr: ErrMergeUnknown},
		{name: "answer without the commit", status: http.StatusOK, body: `{"merged":true}`, wantErr: ErrMergeUnknown},
		{name: "answer says not merged", status: http.StatusOK, body: `{"sha":"` + mergeCommit + `","merged":false}`,
			wantErr: ErrMergeUnknown},
		{name: "answer unreadable", status: http.StatusOK, body: `{"sha":`, wantErr: ErrMergeUnknown},
		{name: "pull request missing", status: http.StatusNotFound, body: `{"message":"Not Found"}`, wantErr: ErrNotFound},
		{name: "access denied", status: http.StatusUnauthorized, body: `{"message":"Bad credentials"}`,
			wantErr: ErrUnauthorized},
		{name: "forbidden", status: http.StatusForbidden, body: `{"message":"Must have admin rights to Repository."}`,
			wantErr: ErrUnauthorized},
		{name: "rate limit stopped the request", status: http.StatusForbidden,
			header: http.Header{"X-RateLimit-Remaining": {"0"}}, body: `{"message":"API rate limit exceeded"}`,
			wantErr: ErrUnavailable},
		{name: "status the endpoint does not document", status: http.StatusUnprocessableEntity,
			body: `{"message":"Validation Failed"}`, wantErr: ErrMergeUnknown},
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

			got, err := NewClient(server.URL, server.Client()).Merge(context.Background(), "example/tp", 7, shaB, tc.method)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Merge() = %q, error %v; want error %v", got, err, tc.wantErr)
			}
			if err != nil {
				if got != "" {
					t.Errorf("Merge() = %q next to the error; want no commit", got)
				}
			} else if got != tc.want {
				t.Errorf("Merge() = %q; want %q", got, tc.want)
			}
			// The request carries the expected HEAD and the method, whatever GitHub answers.
			if want := []string{"PUT " + mergePath + " application/json"}; !reflect.DeepEqual(requests, want) {
				t.Errorf("requests = %q; want %q", requests, want)
			}
			method := tc.wantMethod
			if method == "" {
				method = MergeCommit
			}
			if want := []string{`{"sha":"` + shaB + `","merge_method":"` + method + `"}`}; !reflect.DeepEqual(bodies, want) {
				t.Errorf("bodies = %q; want %q", bodies, want)
			}
		})
	}
}

func TestMergeWithoutAnAnswerIsUnknown(t *testing.T) {
	t.Run("transport failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		server.Close()

		got, err := NewClient(server.URL, &http.Client{}).Merge(context.Background(), "example/tp", 7, shaB, "")
		if !errors.Is(err, ErrMergeUnknown) || !errors.Is(err, ErrUnavailable) || got != "" {
			t.Errorf("Merge() = %q, error %v; want no commit and %v inside %v", got, err, ErrUnavailable, ErrMergeUnknown)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
			io.WriteString(w, mergedJSON)
		}))
		defer server.Close()
		defer close(release)

		client := NewClient(server.URL, &http.Client{Timeout: 50 * time.Millisecond})
		got, err := client.Merge(context.Background(), "example/tp", 7, shaB, "")
		if !errors.Is(err, ErrMergeUnknown) || got != "" {
			t.Errorf("Merge() = %q, error %v; want no commit and %v", got, err, ErrMergeUnknown)
		}
	})
}

func TestMergeInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		repo   string
		method string
		number int
		head   string
	}{
		{"non-positive number", "example/tp", "", 0, shaB},
		{"repository without owner", "tp", "", 7, shaB},
		{"expected head missing", "example/tp", "", 7, ""},
		{"unknown method", "example/tp", "force", 7, shaB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if _, err := NewClient(server.URL, server.Client()).Merge(context.Background(), tc.repo, tc.number,
				tc.head, tc.method); !errors.Is(err, ErrNotFound) {
				t.Errorf("Merge() error = %v; want %v", err, ErrNotFound)
			}
			if calls != 0 {
				t.Errorf("made %d requests; want 0", calls)
			}
		})
	}
}

func TestNormalizeMergeMethod(t *testing.T) {
	for method, want := range map[string]string{"": MergeCommit, MergeCommit: MergeCommit, " squash ": MergeSquash, MergeRebase: MergeRebase} {
		if got, err := NormalizeMergeMethod(method); err != nil || got != want {
			t.Errorf("NormalizeMergeMethod(%q) = %q, %v; want %q", method, got, err, want)
		}
	}
	if got, err := NormalizeMergeMethod("force"); got != "" || !errors.Is(err, ErrMergeMethod) || !errors.Is(err, ErrNotFound) {
		t.Errorf("NormalizeMergeMethod(force) = %q, %v; want %v", got, err, ErrMergeMethod)
	}
}

func TestPullRequestNamesTheCommitOfTheMerge(t *testing.T) {
	// The answer of GitHub for a merged pull request: the commit of the merge differs from the HEAD.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/tp/pulls/7":
			io.WriteString(w, `{"number":7,"state":"closed","merged":true,"merge_commit_sha":"`+mergeCommit+
				`","html_url":"https://github.com/example/tp/pull/7","head":{"ref":"feature/8-pr-ci-state","sha":"`+shaB+
				`"},"base":{"ref":"develop","sha":"cccc0000"}}`)
		default:
			io.WriteString(w, `[]`)
		}
	}))
	defer server.Close()

	got, err := NewClient(server.URL, server.Client()).PullRequest(context.Background(), "example/tp", 7)
	if err != nil {
		t.Fatalf("PullRequest() error = %v", err)
	}
	if !got.Merged || got.MergeSHA != mergeCommit || got.HeadSHA != shaB {
		t.Errorf("PullRequest() = merged %v, коммит мержа %q, HEAD %q; want слит, коммит %q, HEAD %q",
			got.Merged, got.MergeSHA, got.HeadSHA, mergeCommit, shaB)
	}
}
