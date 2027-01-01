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

func TestCompare(t *testing.T) {
	const readComparison = "GET /repos/example/tp/compare/dddd0000...develop"
	const comparedJSON = `{"status":"ahead","ahead_by":2,"behind_by":0,"total_commits":2,"commits":[
		{"sha":"eeee0000","commit":{"message":"Revert \"Merge pull request #7\"\n\nThis reverts commit dddd0000."}},
		{"sha":"ffff0000","commit":{"message":"yet another change"}}]}`
	tests := []struct {
		name     string
		body     string
		status   int
		want     Comparison
		wantErr  error
		noRepeat bool
	}{
		{name: "commits beyond the base", body: comparedJSON, want: Comparison{Status: CompareAhead, AheadBy: 2,
			Commits: []Commit{{SHA: "eeee0000", Message: "Revert \"Merge pull request #7\"\n\nThis reverts commit dddd0000."},
				{SHA: "ffff0000", Message: "yet another change"}}, Total: 2}},
		{name: "the branch is the base", body: `{"status":"identical","ahead_by":0,"behind_by":0,"total_commits":0}`,
			want: Comparison{Status: CompareIdentical, Commits: []Commit{}}},
		{name: "the base left the branch", body: `{"status":"diverged","ahead_by":3,"behind_by":1,"total_commits":3}`,
			want: Comparison{Status: CompareDiverged, AheadBy: 3, BehindBy: 1, Total: 3, Commits: []Commit{}}},
		{name: "commit missing", status: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "answer without status", body: `{"ahead_by":1}`, wantErr: ErrUnavailable},
		{name: "access denied", status: http.StatusUnauthorized, wantErr: ErrUnauthorized},
		{name: "truncated answer", body: `{"status":`, wantErr: ErrUnavailable},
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

			got, err := NewClient(server.URL, server.Client()).Compare(context.Background(), "example/tp", "dddd0000",
				"develop")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Compare() error = %v; want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Compare() = %+v; want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(paths, []string{readComparison}) {
				t.Errorf("requests = %q; want one: %q", paths, readComparison)
			}
		})
	}
}

func TestCompareInvalidInputMakesNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name, repo, base, head string
	}{{"empty base", "example/tp", "", "develop"}, {"empty head", "example/tp", "dddd0000", ""},
		{"repository without owner", "tp", "dddd0000", "develop"}} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			if _, err := NewClient(server.URL, server.Client()).Compare(context.Background(), tc.repo, tc.base, tc.head); !errors.Is(err, ErrNotFound) {
				t.Errorf("Compare() error = %v; want %v", err, ErrNotFound)
			}
			if requests != 0 {
				t.Errorf("made %d requests; want 0", requests)
			}
		})
	}
}

// TestStandsCoversTheRollback pins how the comparison of the commit of the merge with the
// branch tells a result that still stands from one taken back: the branch is the commit or
// descends from it and no commit after it reverts it. A branch that does not descend from the
// commit — the commit was pushed away — and a revert among the commits after it both say the
// result is gone.
func TestStandsCoversTheRollback(t *testing.T) {
	const merge = "dddd0000"
	revert := Commit{SHA: "eeee0000", Message: "Revert \"Merge pull request #7\"\n\nThis reverts commit dddd0000."}
	for _, tc := range []struct {
		name   string
		comped Comparison
		want   bool
	}{
		{name: "the branch is the commit", comped: Comparison{Status: CompareIdentical}, want: true},
		{name: "commits came after", comped: Comparison{Status: CompareAhead,
			Commits: []Commit{{SHA: "eeee0000", Message: "another change"}}}, want: true},
		{name: "a revert came after", comped: Comparison{Status: CompareAhead, Commits: []Commit{revert}}, want: false},
		{name: "the revert of another commit", comped: Comparison{Status: CompareAhead,
			Commits: []Commit{{SHA: "eeee0000", Message: "This reverts commit cccc0000."}}}, want: true},
		{name: "the commit left the branch", comped: Comparison{Status: CompareDiverged, BehindBy: 1}, want: false},
		{name: "the branch is behind", comped: Comparison{Status: CompareBehind}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.comped.Stands(merge); got != tc.want {
				t.Errorf("Stands(%s) = %t over %+v; want %t", merge, got, tc.comped, tc.want)
			}
			if tc.comped.reverted(merge) != "" && tc.want {
				t.Errorf("reverted(%s) names a commit over %+v; want none", merge, tc.comped)
			}
		})
	}
}
