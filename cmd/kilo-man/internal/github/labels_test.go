package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// TestClientSendsTheTokenOfTheCoordinator runs the client against GitHub that refuses every
// request without the right Authorization, for reading and for writing alike.
func TestClientSendsTheTokenOfTheCoordinator(t *testing.T) {
	const token = "secret-example"
	var authorization []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = append(authorization, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"message":"Bad credentials"}`)
			return
		}
		switch r.Method {
		case http.MethodGet:
			io.WriteString(w, `{"name":"develop","commit":{"sha":"cccc0000"}}`)
		case http.MethodPut:
			io.WriteString(w, `{"sha":"dddd0000","merged":true}`)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			io.WriteString(w, `[]`)
		}
	}))
	defer server.Close()
	ctx := context.Background()

	client := NewClient(server.URL, server.Client()).WithToken(token)
	if _, err := client.BranchHead(ctx, "example/tp", "develop"); err != nil {
		t.Errorf("BranchHead() с токеном error = %v; want чтение разрешено", err)
	}
	if err := client.AddLabels(ctx, "example/tp", 11, []string{"status:needs-human"}); err != nil {
		t.Errorf("AddLabels() с токеном error = %v; want запись разрешена", err)
	}
	if err := client.RemoveLabels(ctx, "example/tp", 11, []string{"status:needs-human"}); err != nil {
		t.Errorf("RemoveLabels() с токеном error = %v; want запись разрешена", err)
	}
	if sha, err := client.Merge(ctx, "example/tp", 7, "bbbb0000", "squash"); err != nil || sha != "dddd0000" {
		t.Errorf("Merge() с токеном = %q, %v; want коммит мержа dddd0000", sha, err)
	}
	if len(authorization) != 4 {
		t.Errorf("запросов %d, Authorization %q; want 4 запроса", len(authorization), authorization)
	}
	for i, got := range authorization {
		if got != "Bearer "+token {
			t.Errorf("запрос %d с Authorization %q; want Bearer с токеном координатора", i+1, got)
		}
	}

	// Without the token the request carries no Authorization, and GitHub refuses it.
	authorization = nil
	err := NewClient(server.URL, server.Client()).AddLabels(ctx, "example/tp", 11, []string{"status:needs-human"})
	if !errors.Is(err, ErrUnauthorized) || len(authorization) != 1 || authorization[0] != "" {
		t.Errorf("AddLabels() без токена = %v, Authorization %q; want %v и запрос без заголовка",
			err, authorization, ErrUnauthorized)
	}
	// The token stays out of the errors: of the refusal and of a GitHub that cannot be reached.
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"message":"Must have admin rights to Repository."}`)
	}))
	defer refusing.Close()
	if _, err := NewClient(refusing.URL, refusing.Client()).WithToken(token).Issue(ctx, "example/tp", 7); !errors.Is(err, ErrUnauthorized) ||
		strings.Contains(err.Error(), token) {
		t.Errorf("Issue() при отказе = %v; want %v без токена в тексте", err, ErrUnauthorized)
	}
	unreachable := NewClient("http://127.0.0.1:1", server.Client()).WithToken(token)
	if _, err := unreachable.Issue(ctx, "example/tp", 7); !errors.Is(err, ErrUnavailable) ||
		strings.Contains(err.Error(), token) {
		t.Errorf("Issue() при недоступном GitHub = %v; want %v без токена в тексте", err, ErrUnavailable)
	}
}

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
