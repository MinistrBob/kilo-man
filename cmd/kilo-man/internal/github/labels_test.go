package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAddLabels(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		wantErr error
	}{
		{name: "labels added", status: http.StatusOK},
		{name: "issue missing", status: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "access denied", status: http.StatusForbidden, wantErr: ErrUnauthorized},
		{name: "label unknown to repository", status: http.StatusUnprocessableEntity, wantErr: ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			var requests []string
			var body []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Content-Type"))
				body, _ = io.ReadAll(r.Body)
				w.WriteHeader(status)
				io.WriteString(w, `[{"name":"status:needs-human"}]`)
			}))
			defer server.Close()

			err := NewClient(server.URL, server.Client()).AddLabels(context.Background(), "example/tp", 11, []string{"status:needs-human"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("AddLabels() error = %v; want %v", err, tc.wantErr)
			}
			want := []string{"POST /repos/example/tp/issues/11/labels application/json"}
			if !reflect.DeepEqual(requests, want) {
				t.Errorf("requests = %q; want %q", requests, want)
			}
			var sent struct {
				Labels []string `json:"labels"`
			}
			if err := json.Unmarshal(body, &sent); err != nil || !reflect.DeepEqual(sent.Labels, []string{"status:needs-human"}) {
				t.Errorf("body = %q, %v; want labels [status:needs-human]", body, err)
			}
		})
	}
}

func TestRemoveLabels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		wantErr error
	}{
		{name: "label removed", status: http.StatusNoContent},
		{name: "label already gone", status: http.StatusNotFound},
		{name: "access denied", status: http.StatusForbidden, wantErr: ErrUnauthorized},
		{name: "github unavailable", status: http.StatusBadGateway, wantErr: ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+r.URL.RequestURI())
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			err := NewClient(server.URL, server.Client()).RemoveLabels(context.Background(), "example/tp", 11,
				[]string{"status:needs-human"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RemoveLabels() error = %v; want %v", err, tc.wantErr)
			}
			want := []string{"DELETE /repos/example/tp/issues/11/labels/status:needs-human"}
			if !reflect.DeepEqual(requests, want) {
				t.Errorf("requests = %q; want %q", requests, want)
			}
		})
	}
}

func TestRemoveLabelsInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		repo   string
		issue  int
		labels []string
	}{
		{"non-positive issue", "example/tp", 0, []string{"status:needs-human"}},
		{"repository without owner", "tp", 11, []string{"status:needs-human"}},
		{"empty labels", "example/tp", 11, nil},
		{"empty label", "example/tp", 11, []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if err := NewClient(server.URL, server.Client()).RemoveLabels(context.Background(), tc.repo, tc.issue, tc.labels); !errors.Is(err, ErrNotFound) {
				t.Errorf("RemoveLabels() error = %v; want %v", err, ErrNotFound)
			}
			if calls != 0 {
				t.Errorf("made %d requests; want 0", calls)
			}
		})
	}
}

func TestAddLabelsInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		repo   string
		issue  int
		labels []string
	}{
		{"non-positive issue", "example/tp", 0, []string{"status:needs-human"}},
		{"repository without owner", "tp", 11, []string{"status:needs-human"}},
		{"empty labels", "example/tp", 11, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if err := NewClient(server.URL, server.Client()).AddLabels(context.Background(), tc.repo, tc.issue, tc.labels); !errors.Is(err, ErrNotFound) {
				t.Errorf("AddLabels() error = %v; want %v", err, ErrNotFound)
			}
			if calls != 0 {
				t.Errorf("made %d requests; want 0", calls)
			}
		})
	}
}
