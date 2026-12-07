package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestBranchHead(t *testing.T) {
	const readBranch = "GET /repos/example/tp/branches/develop"
	tests := []struct {
		name    string
		body    string
		status  int
		want    string
		wantErr error
	}{
		{name: "commit of the branch", body: `{"name":"develop","commit":{"sha":"cccc0000"}}`, want: "cccc0000"},
		{name: "branch missing", status: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "answer without commit", body: `{"name":"develop","commit":{}}`, wantErr: ErrUnavailable},
		{name: "access denied", status: http.StatusUnauthorized, wantErr: ErrUnauthorized},
		{name: "truncated answer", body: `{"name":`, wantErr: ErrUnavailable},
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

			got, err := NewClient(server.URL, server.Client()).BranchHead(context.Background(), "example/tp", "develop")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("BranchHead() error = %v; want %v", err, tc.wantErr)
			}
			if err != nil {
				if got != "" {
					t.Errorf("BranchHead() = %q; want empty next to the error", got)
				}
			} else if got != tc.want {
				t.Errorf("BranchHead() = %q; want %q", got, tc.want)
			}
			if !reflect.DeepEqual(paths, []string{readBranch}) {
				t.Errorf("requests = %q; want %q", paths, []string{readBranch})
			}
		})
	}
}

func TestBranchHeadInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name, repo, branch string
	}{{"empty branch", "example/tp", ""}, {"repository without owner", "tp", "develop"}} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if _, err := NewClient(server.URL, server.Client()).BranchHead(context.Background(), tc.repo, tc.branch); !errors.Is(err, ErrNotFound) {
				t.Errorf("BranchHead() error = %v; want %v", err, ErrNotFound)
			}
			if requests != 0 {
				t.Errorf("made %d requests; want 0", requests)
			}
		})
	}
}
