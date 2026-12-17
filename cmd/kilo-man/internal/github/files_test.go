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
)

func TestPullRequestFiles(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		status   int
		want     []File
		wantErr  error
		wantPath string
	}{
		{name: "files in order", body: `[{"filename":"cmd/kilo-man/main.go","status":"modified"},{"filename":"Makefile","status":"modified"}]`,
			want: []File{{Path: "cmd/kilo-man/main.go"}, {Path: "Makefile"}}, wantPath: readFiles},
		{name: "no changes", body: `[]`, want: []File{}, wantPath: readFiles},
		{name: "renamed file keeps its former name", body: `[{"filename":"cmd/kilo-man/AGENTS.md","previous_filename":"AGENTS.md",` +
			`"status":"renamed"}]`, want: []File{{Path: "cmd/kilo-man/AGENTS.md", PreviousPath: "AGENTS.md"}}, wantPath: readFiles},
		{name: "removed file has no former name", body: `[{"filename":"cmd/kilo-man/x.go","status":"removed"}]`,
			want: []File{{Path: "cmd/kilo-man/x.go"}}, wantPath: readFiles},
		{name: "file without name", body: `[{"filename":""}]`, wantErr: ErrUnavailable, wantPath: readFiles},
		{name: "truncated answer", body: `[{"filename":`, wantErr: ErrUnavailable, wantPath: readFiles},
		{name: "pull request missing", status: http.StatusNotFound, wantErr: ErrNotFound, wantPath: readFiles},
		{name: "access denied", status: http.StatusUnauthorized, wantErr: ErrUnauthorized, wantPath: readFiles},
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

			got, err := NewClient(server.URL, server.Client()).PullRequestFiles(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("PullRequestFiles() error = %v; want %v", err, tc.wantErr)
			}
			if err != nil {
				if got != nil {
					t.Errorf("PullRequestFiles() = %q; want nil next to the error", got)
				}
			} else if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("PullRequestFiles() = %+v; want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(paths, []string{tc.wantPath}) {
				t.Errorf("requests = %q; want %q", paths, []string{tc.wantPath})
			}
		})
	}
}

const readFiles = "GET /repos/example/tp/pulls/7/files?page=1&per_page=100"

func TestPullRequestFilesReadsEveryPage(t *testing.T) {
	// GitHub lists 102 files as a full page and a short one; a third page is not requested.
	page := func(number int) []map[string]string {
		items := []map[string]string{}
		for id := (number-1)*100 + 1; id <= number*100 && id <= 102; id++ {
			items = append(items, map[string]string{"filename": "cmd/file" + strconv.Itoa(id) + ".go"})
		}
		return items
	}
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		number, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if number > 2 {
			io.WriteString(w, `[]`)
			return
		}
		var items string
		for index, item := range page(number) {
			if index > 0 {
				items += ","
			}
			items += `{"filename":"` + item["filename"] + `"}`
		}
		io.WriteString(w, "["+items+"]")
	}))
	defer server.Close()

	got, err := NewClient(server.URL, server.Client()).PullRequestFiles(context.Background(), "example/tp", 7)
	if err != nil {
		t.Fatalf("PullRequestFiles() error = %v", err)
	}
	if len(got) != 102 || got[0].Path != "cmd/file1.go" || got[101].Path != "cmd/file102.go" || got[0].PreviousPath != "" {
		t.Errorf("PullRequestFiles() = %d files, first %+v, last %q; want 102 in order without former names",
			len(got), got[0], got[len(got)-1].Path)
	}
	want := []string{readFiles, "GET /repos/example/tp/pulls/7/files?page=2&per_page=100"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("requests = %q; want %q", paths, want)
	}
}

func TestPullRequestFilesInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name, repo string
		number     int
	}{{"non-positive number", "example/tp", 0}, {"repository without owner", "tp", 7}} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if _, err := NewClient(server.URL, server.Client()).PullRequestFiles(context.Background(), tc.repo, tc.number); !errors.Is(err, ErrNotFound) {
				t.Errorf("PullRequestFiles() error = %v; want %v", err, ErrNotFound)
			}
			if requests != 0 {
				t.Errorf("made %d requests; want 0", requests)
			}
		})
	}
}
