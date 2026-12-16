package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// issueItem is one issue of a list of GitHub, by its number, with the labels and the time
// of its last change.
func issueItem(number int, labels string, updatedAt string) string {
	return fmt.Sprintf(`{"id":%d,"node_id":"I_kwD%d","number":%d,"title":"M2-%d","body":"Тело %d",`+
		`"html_url":"https://github.com/example/tp/issues/%d","state":"open","labels":[%s],"updated_at":"%s",`+
		`"user":{"login":"MinistrBob"}}`, number, number, number, number, number, number, labels, updatedAt)
}

// answer writes the status and the body of one answer of the stand-in.
func answer(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// TestLabeledIssuesReadsTheWholeList covers the list of the open issues with the label: every
// page is read, the old issue without a milestone is in it, and a pull request with the
// label is left out.
func TestLabeledIssuesReadsTheWholeList(t *testing.T) {
	var paths []string
	first := make([]string, 0, pageSize)
	for i := 1; i <= pageSize; i++ {
		first = append(first, issueItem(i, `{"name":"status:ready","color":"ead347"}`, "2026-12-01T10:00:00Z"))
	}
	// The old issue without a milestone is the first one: the list is read oldest first.
	old := strings.Replace(first[0], `"state":"open"`, `"state":"open","milestone":null`, 1)
	first[0] = old
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Query().Get("page") {
		case "1":
			answer(w, http.StatusOK, "["+strings.Join(first, ",")+"]")
		case "2":
			answer(w, http.StatusOK, "["+issueItem(101, `{"name":"status:ready"}`, "2026-12-02T10:00:00Z")+`,`+
				`{"id":102,"node_id":"PR_kwD102","number":102,"title":"PR","html_url":"https://github.com/example/tp/pull/102",`+
				`"state":"open","labels":[{"name":"status:ready"}],"pull_request":{"url":"u"}}]`)
		default:
			t.Errorf("страница %q не ожидалась", r.URL.Query().Get("page"))
			answer(w, http.StatusOK, "[]")
		}
	}))
	defer server.Close()

	issues, err := NewClient(server.URL, server.Client()).LabeledIssues(context.Background(), "example/tp", "status:ready")
	if err != nil {
		t.Fatalf("LabeledIssues() error = %v", err)
	}
	if len(issues) != pageSize+1 || issues[0].Number != 1 || issues[pageSize-1].Number != pageSize ||
		issues[pageSize].Number != 101 {
		t.Fatalf("LabeledIssues() вернул %d issue, первая %d, сотая %d, последняя %d; want %d issues со 2 страниц без pull request",
			len(issues), issues[0].Number, issues[pageSize-1].Number, issues[len(issues)-1].Number, pageSize+1)
	}
	at, _ := time.Parse(time.RFC3339, "2026-12-01T10:00:00Z")
	want := Issue{IssueID: "I_kwD1", Number: 1, Title: "M2-1", Body: "Тело 1", URL: "https://github.com/example/tp/issues/1",
		State: "open", Author: "MinistrBob", UpdatedAt: at}
	if issues[0] != want {
		t.Errorf("LabeledIssues()[0] = %+v; want %+v", issues[0], want)
	}
	if issues[0].RepoID != "" {
		t.Errorf("LabeledIssues()[0].RepoID = %q; want пусто: список не называет репозиторий", issues[0].RepoID)
	}
	wantPaths := []string{
		"GET /repos/example/tp/issues?direction=asc&labels=status%3Aready&page=1&per_page=100&sort=created&state=open",
		"GET /repos/example/tp/issues?direction=asc&labels=status%3Aready&page=2&per_page=100&sort=created&state=open",
	}
	if len(paths) != 2 || paths[0] != wantPaths[0] || paths[1] != wantPaths[1] {
		t.Errorf("запросы = %q; want %q", paths, wantPaths)
	}
}

// TestLabeledIssuesRefusesWhatCannotBeRead covers the answers that cannot be used: an item
// without identity, an answer that is not a list, GitHub that does not answer, and an empty
// label, which makes no request.
func TestLabeledIssuesRefusesWhatCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		name    string
		label   string
		status  int
		body    string
		want    string
		wantErr error
	}{
		{name: "item without identity", label: "status:ready", status: http.StatusOK,
			body: `[{"number":7,"html_url":"u","labels":[]}]`, want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "item of another shape", label: "status:ready", status: http.StatusOK, body: `[7]`,
			want: "не удалось разобрать issue списка", wantErr: ErrUnavailable},
		{name: "answer is an object", label: "status:ready", status: http.StatusOK, body: `{"message":"no"}`,
			want: "не удалось разобрать ответ", wantErr: ErrUnavailable},
		{name: "time of the issue does not parse", label: "status:ready", status: http.StatusOK,
			body: "[" + issueItem(7, `[]`, "yesterday") + "]", want: "время изменения issue", wantErr: ErrUnavailable},
		{name: "GitHub does not answer", label: "status:ready", status: http.StatusBadGateway, wantErr: ErrUnavailable},
		{name: "repository missing", label: "status:ready", status: http.StatusNotFound, wantErr: ErrNotFound},
		{name: "empty label", label: "", want: "имя метки пусто", wantErr: ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				answer(w, tc.status, tc.body)
			}))
			defer server.Close()

			issues, err := NewClient(server.URL, server.Client()).LabeledIssues(context.Background(), "example/tp", tc.label)
			if !errors.Is(err, tc.wantErr) || issues != nil {
				t.Fatalf("LabeledIssues() = %+v, %v; want nil и %v", issues, err, tc.wantErr)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LabeledIssues() error = %v; want причину %q", err, tc.want)
			}
			// GitHub was asked with the name of the label; the empty label makes no request.
			if (tc.label == "") != !strings.Contains(err.Error(), `меткой "`+tc.label+`"`) {
				t.Errorf("LabeledIssues() error = %v; want имя метки в причине", err)
			}
			want := 1
			if tc.label == "" {
				want = 0
			}
			if requests != want {
				t.Errorf("запросов %d; want %d", requests, want)
			}
		})
	}
}

// eventItem is one event of the history of an issue, as GitHub answers it.
func eventItem(id int, kind, actor, label, at string) string {
	return fmt.Sprintf(`{"id":%d,"node_id":"LE_%d","event":%q,"actor":{"login":%q},`+
		`"label":{"name":%q},"created_at":%q}`, id, id, kind, actor, label, at)
}

// TestIssueEventsReadsEveryPage covers the events of an issue: every page is read in the
// order of GitHub, with the actor, the label and the time of each event.
func TestIssueEventsReadsEveryPage(t *testing.T) {
	var paths []string
	first := make([]string, 0, pageSize)
	for i := 1; i <= pageSize; i++ {
		at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second)
		first = append(first, eventItem(i, "milestoned", "MinistrBob", "", at.Format(time.RFC3339)))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Query().Get("page") {
		case "1":
			answer(w, http.StatusOK, "["+strings.Join(first, ",")+"]")
		case "2":
			answer(w, http.StatusOK, "["+eventItem(101, EventLabeled, "MinistrBob", "status:ready", "2026-12-02T10:00:00Z")+"]")
		default:
			t.Errorf("страница %q не ожидалась", r.URL.Query().Get("page"))
			answer(w, http.StatusOK, "[]")
		}
	}))
	defer server.Close()

	events, err := NewClient(server.URL, server.Client()).IssueEvents(context.Background(), "example/tp", 7)
	if err != nil {
		t.Fatalf("IssueEvents() error = %v", err)
	}
	if len(events) != pageSize+1 {
		t.Fatalf("IssueEvents() вернул %d событий; want %d со 2 страниц", len(events), pageSize+1)
	}
	at, _ := time.Parse(time.RFC3339, "2026-12-02T10:00:00Z")
	want := Event{ID: "LE_101", Kind: EventLabeled, Actor: "MinistrBob", Label: "status:ready", At: at}
	if events[pageSize] != want {
		t.Errorf("IssueEvents() последний = %+v; want %+v", events[pageSize], want)
	}
	if first := events[0]; first.Label != "" || first.At.Day() != 1 || first.At.Second() != 1 {
		t.Errorf("IssueEvents() первый = %+v; want событие без метки в первую секунду", first)
	}
	if want := []string{"GET /repos/example/tp/issues/7/events?page=1&per_page=100",
		"GET /repos/example/tp/issues/7/events?page=2&per_page=100"}; len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Errorf("запросы = %q; want %q", paths, want)
	}
}

// TestIssueEventsRefuseWhatCannotBeOrdered covers the events whose order cannot be read:
// an event without identity, without a kind or without a time, a time that does not parse,
// and an event of a dependency that names no predecessor. The answer is ErrUnverifiable —
// GitHub answered, and asking again would answer the same —, except for an answer of another
// shape, which is ErrUnavailable. The poll blocks the issue on it instead of guessing.
func TestIssueEventsRefuseWhatCannotBeOrdered(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		wantErr          error
	}{
		{name: "event without identity", body: `[{"event":"labeled","created_at":"2026-12-02T10:00:00Z"}]`,
			want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "event without kind", body: `[{"node_id":"LE_1","created_at":"2026-12-02T10:00:00Z"}]`,
			want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "event without time", body: `[{"node_id":"LE_1","event":"labeled"}]`, want: "неполный ответ",
			wantErr: ErrUnverifiable},
		{name: "time does not parse", body: `[{"node_id":"LE_1","event":"labeled","created_at":"now"}]`,
			want: "время события не разобралось", wantErr: ErrUnverifiable},
		{name: "event of a dependency without the predecessor",
			body: `[{"node_id":"BBAE_1","event":"blocked_by_removed","created_at":"2026-12-02T10:00:00Z"}]`,
			want: "событие зависимости без предшественника", wantErr: ErrUnverifiable},
		{name: "answer is an object", body: `{"message":"no"}`, want: "не удалось разобрать ответ", wantErr: ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer(w, http.StatusOK, tc.body)
			}))
			defer server.Close()

			events, err := NewClient(server.URL, server.Client()).IssueEvents(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) || events != nil {
				t.Fatalf("IssueEvents() = %+v, %v; want nil и %v", events, err, tc.wantErr)
			}
			if tc.wantErr == ErrUnverifiable && errors.Is(err, ErrUnavailable) {
				t.Errorf("IssueEvents() error = %v; want не %v: GitHub ответил, неверен ответ", err, ErrUnavailable)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "issue example/tp#7") {
				t.Errorf("IssueEvents() error = %v; want причину %q с issue", err, tc.want)
			}
		})
	}
}

// dependency is an event of the dependencies of an issue, as GitHub answers it: the kind, the
// number of the predecessor and the time.
func dependency(id int, kind string, predecessor int, at string) string {
	return fmt.Sprintf(`{"id":%d,"node_id":"BBAE_%d","event":%q,"actor":{"login":"MinistrBob"},`+
		`"blocked_by":{"number":%d,"title":"M2-03","state":"closed"},"created_at":%q}`, id, id, kind, predecessor, at)
}

// TestIssueEventsReadTheDependencies covers the events of the dependencies of an issue, in the
// shape GitHub answered for #62 of the test project: the kind of the event, the predecessor it
// is over and its time. An event of the dependencies of another issue on this one is read as
// an event of its kind and no predecessor.
func TestIssueEventsReadTheDependencies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, "["+eventItem(1, "milestoned", "MinistrBob", "", "2026-12-15T13:41:07Z")+`,`+
			dependency(2, EventBlockedByAdded, 57, "2026-12-15T13:42:26Z")+`,`+
			dependency(3, EventBlockedByAdded, 61, "2026-12-15T13:42:27Z")+`,`+
			`{"id":4,"node_id":"BAE_4","event":"blocking_added","actor":{"login":"MinistrBob"},`+
			`"blocking":{"number":65},"created_at":"2026-12-15T13:42:31Z"}]`)
	}))
	defer server.Close()

	events, err := NewClient(server.URL, server.Client()).IssueEvents(context.Background(), "example/tp", 62)
	if err != nil || len(events) != 4 {
		t.Fatalf("IssueEvents() = %+v, %v; want четыре события", events, err)
	}
	at, _ := time.Parse(time.RFC3339, "2026-12-15T13:42:26Z")
	want := Event{ID: "BBAE_2", Kind: EventBlockedByAdded, Actor: "MinistrBob", Subject: 57, At: at}
	if events[1] != want {
		t.Errorf("IssueEvents()[1] = %+v; want %+v", events[1], want)
	}
	if events[2].Kind != EventBlockedByAdded || events[2].Subject != 61 || events[0].Subject != 0 ||
		events[3].Kind != "blocking_added" || events[3].Subject != 0 {
		t.Errorf("IssueEvents() = %+v; want предшественники 57 и 61 в событиях зависимости и 0 в прочих", events)
	}
}

func TestIssueEventsRefuseTheNumberThatIsNotPositive(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
	}))
	defer server.Close()
	if _, err := NewClient(server.URL, server.Client()).IssueEvents(context.Background(), "example/tp", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("IssueEvents() error = %v; want %v", err, ErrNotFound)
	}
	if _, err := NewClient(server.URL, server.Client()).BlockedBy(context.Background(), "example/tp", -1); !errors.Is(err, ErrNotFound) {
		t.Errorf("BlockedBy() error = %v; want %v", err, ErrNotFound)
	}
	if requests != 0 {
		t.Errorf("запросов %d; want 0", requests)
	}
}

// TestIssueEventsRefuseTheAnswerOutOfOrder covers the order of the events: it is checked by
// the time, not assumed by the position. An event dated earlier than the one before it — in
// one page or on the page after the first — makes the answer unverifiable, for the order could
// not be read from it; events of one second stand in the order of GitHub. The error is
// ErrUnverifiable and not ErrUnavailable: GitHub answered, and asking again answers the same.
func TestIssueEventsRefuseTheAnswerOutOfOrder(t *testing.T) {
	pages := make([]string, 0, pageSize)
	for i := 1; i <= pageSize; i++ {
		at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second)
		pages = append(pages, eventItem(i, "milestoned", "MinistrBob", "", at.Format(time.RFC3339)))
	}
	for _, tc := range []struct {
		name   string
		first  []string
		second string
		want   string
	}{
		{name: "later event dated earlier in one page", first: []string{
			eventItem(1, "milestoned", "MinistrBob", "", "2026-12-01T10:00:02Z"),
			eventItem(2, EventLabeled, "MinistrBob", "status:ready", "2026-12-01T10:00:01Z"),
		}, want: "не по времени"},
		{name: "page after the first starts earlier than it ended", first: pages,
			second: eventItem(101, EventLabeled, "MinistrBob", "status:ready", "2026-12-01T10:01:39Z"),
			want:   "не по времени"},
		{name: "events of one second keep the order of GitHub", first: pages,
			second: eventItem(101, EventLabeled, "MinistrBob", "status:ready", "2026-12-01T10:01:40Z")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
					answer(w, http.StatusOK, "["+strings.Join(tc.first, ",")+"]")
				case "2":
					answer(w, http.StatusOK, "["+tc.second+"]")
				default:
					t.Errorf("страница %q не ожидалась", r.URL.Query().Get("page"))
					answer(w, http.StatusOK, "[]")
				}
			}))
			defer server.Close()

			events, err := NewClient(server.URL, server.Client()).IssueEvents(context.Background(), "example/tp", 7)
			if tc.want == "" {
				if err != nil || len(events) != len(tc.first)+1 {
					t.Errorf("IssueEvents() = %d событий, %v; want %d событий по порядку", len(events), err, len(tc.first)+1)
				}
				return
			}
			if !errors.Is(err, ErrUnverifiable) || events != nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("IssueEvents() = %d событий, %v; want nil и %v с причиной %q", len(events), err, ErrUnverifiable, tc.want)
			}
		})
	}
}

// TestBlockedByReadsThePredecessors covers the list of the issues the issue is blocked by:
// every page, with the identity of the repository and of the issue, the number and the state.
func TestBlockedByReadsThePredecessors(t *testing.T) {
	var paths []string
	item := func(number int, state string) string {
		return fmt.Sprintf(`{"id":%d,"node_id":"I_kwD%d","number":%d,"title":"M2-%d","html_url":"https://github.com/example/tp/issues/%d",`+
			`"state":%q,"repository":{"id":1485455662,"node_id":"R_kgDOB","name":"tp"},`+
			`"issue_dependencies_summary":{"blocked_by":0,"blocking":0,"total_blocked_by":0,"total_blocking":0}}`,
			number, number, number, number, number, state)
	}
	first := make([]string, 0, pageSize)
	for i := 1; i <= pageSize; i++ {
		first = append(first, item(i, "closed"))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Query().Get("page") {
		case "1":
			answer(w, http.StatusOK, "["+strings.Join(first, ",")+"]")
		case "2":
			answer(w, http.StatusOK, "["+item(101, "open")+"]")
		default:
			t.Errorf("страница %q не ожидалась", r.URL.Query().Get("page"))
			answer(w, http.StatusOK, "[]")
		}
	}))
	defer server.Close()

	blockers, err := NewClient(server.URL, server.Client()).BlockedBy(context.Background(), "example/tp", 65)
	if err != nil {
		t.Fatalf("BlockedBy() error = %v", err)
	}
	if len(blockers) != pageSize+1 {
		t.Fatalf("BlockedBy() вернул %d предшественников; want %d со 2 страниц", len(blockers), pageSize+1)
	}
	want := Issue{RepoID: "R_kgDOB", IssueID: "I_kwD101", Number: 101, Title: "M2-101",
		URL: "https://github.com/example/tp/issues/101", State: "open"}
	if blockers[pageSize] != want {
		t.Errorf("BlockedBy() последний = %+v; want %+v", blockers[pageSize], want)
	}
	if blockers[0].State != "closed" {
		t.Errorf("BlockedBy()[0].State = %q; want закрытый предшественник", blockers[0].State)
	}
	if want := []string{"GET /repos/example/tp/issues/65/dependencies/blocked_by?page=1&per_page=100",
		"GET /repos/example/tp/issues/65/dependencies/blocked_by?page=2&per_page=100"}; len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Errorf("запросы = %q; want %q", paths, want)
	}
}

// TestBlockedByRefuseWhatCannotBeRead covers the answers about the predecessors that cannot
// be used: a predecessor without identity, without a state or of another shape.
func TestBlockedByRefuseWhatCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		wantErr          error
	}{
		{name: "predecessor without identity", body: `[{"number":59,"state":"open"}]`, want: "неполный ответ",
			wantErr: ErrUnverifiable},
		{name: "predecessor without state", body: `[{"node_id":"I_59","number":59}]`, want: "неполный ответ",
			wantErr: ErrUnverifiable},
		{name: "predecessor of another shape", body: `[59]`, want: "не удалось разобрать предшественник",
			wantErr: ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer(w, http.StatusOK, tc.body)
			}))
			defer server.Close()

			blockers, err := NewClient(server.URL, server.Client()).BlockedBy(context.Background(), "example/tp", 65)
			if !errors.Is(err, tc.wantErr) || blockers != nil {
				t.Fatalf("BlockedBy() = %+v, %v; want nil и %v", blockers, err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "предшественники issue example/tp#65") {
				t.Errorf("BlockedBy() error = %v; want причину %q с issue", err, tc.want)
			}
		})
	}
}

// TestBlockedByOfTheIssueWithoutPredecessors covers the empty list: GitHub answers no
// predecessor with an empty list, and that is not an error.
func TestBlockedByOfTheIssueWithoutPredecessors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, `[]`)
	}))
	defer server.Close()
	blockers, err := NewClient(server.URL, server.Client()).BlockedBy(context.Background(), "example/tp", 60)
	if err != nil || len(blockers) != 0 {
		t.Errorf("BlockedBy() = %+v, %v; want пустой список", blockers, err)
	}
}

// TestIssueReadsTheTimeOfTheChange covers the time of the last change of the one issue: it
// comes with the issue when GitHub names it and stays zero when it does not.
func TestIssueReadsTheTimeOfTheChange(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       string
	}{
		{name: "with the time", body: strings.Replace(issueJSON, `"state":"open",`,
			`"state":"open","updated_at":"2026-12-16T16:00:29Z",`, 1), want: "2026-12-16T16:00:29Z"},
		{name: "without the time", body: issueJSON, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/example/tp" {
					answer(w, http.StatusOK, repositoryJSON)
					return
				}
				answer(w, http.StatusOK, tc.body)
			}))
			defer server.Close()

			got, err := NewClient(server.URL, server.Client()).Issue(context.Background(), "example/tp", 7)
			if err != nil {
				t.Fatalf("Issue() error = %v", err)
			}
			if tc.want == "" {
				if !got.UpdatedAt.IsZero() {
					t.Errorf("Issue().UpdatedAt = %v; want нулевое время", got.UpdatedAt)
				}
				return
			}
			at, _ := time.Parse(time.RFC3339, tc.want)
			if !got.UpdatedAt.Equal(at) {
				t.Errorf("Issue().UpdatedAt = %v; want %v", got.UpdatedAt, at)
			}
		})
	}
}

// TestIssueLabelsReadsEveryPage covers the labels of one issue: every page is read, by the
// exact name.
func TestIssueLabelsReadsEveryPage(t *testing.T) {
	var paths []string
	first := make([]string, 0, pageSize)
	for i := 1; i <= pageSize; i++ {
		first = append(first, fmt.Sprintf(`{"id":%d,"node_id":"LA_%d","name":"label-%d","color":"ededed"}`, i, i, i))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Query().Get("page") {
		case "1":
			answer(w, http.StatusOK, "["+strings.Join(first, ",")+"]")
		case "2":
			answer(w, http.StatusOK, `[{"id":101,"node_id":"LA_101","name":"status:ready","color":"ead347"}]`)
		default:
			t.Errorf("страница %q не ожидалась", r.URL.Query().Get("page"))
			answer(w, http.StatusOK, "[]")
		}
	}))
	defer server.Close()

	labels, err := NewClient(server.URL, server.Client()).IssueLabels(context.Background(), "example/tp", 7)
	if err != nil {
		t.Fatalf("IssueLabels() error = %v", err)
	}
	if len(labels) != pageSize+1 || labels[0] != "label-1" || labels[pageSize] != "status:ready" {
		t.Errorf("IssueLabels() = %q; want %d меток со 2 страниц, последняя status:ready", labels, pageSize+1)
	}
	if !HasLabel(labels, "status:ready") || HasLabel(labels, "Status:Ready") {
		t.Errorf("HasLabel(%q, status:ready) сказал не то: имя метки точное", labels)
	}
	if want := []string{"GET /repos/example/tp/issues/7/labels?page=1&per_page=100",
		"GET /repos/example/tp/issues/7/labels?page=2&per_page=100"}; len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Errorf("запросы = %q; want %q", paths, want)
	}
}

// TestIssueLabelsOfTheIssueWithoutLabels covers the empty list: GitHub answers it with an
// empty list, which is an answer — the issue has no label — and not the absence of one.
func TestIssueLabelsOfTheIssueWithoutLabels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, `[]`)
	}))
	defer server.Close()
	labels, err := NewClient(server.URL, server.Client()).IssueLabels(context.Background(), "example/tp", 7)
	if err != nil || labels == nil || len(labels) != 0 || HasLabel(labels, "status:ready") {
		t.Errorf("IssueLabels() = %#v, %v; want пустой список — ответ, а не его отсутствие", labels, err)
	}
	if HasLabel(nil, "status:ready") {
		t.Errorf("HasLabel(nil, …) = true; want false: без списка меток нельзя сказать, что метка стоит")
	}
}

// TestIssueLabelsRefuseWhatCannotBeRead covers the answers about the labels that cannot be
// used: a label without a name, an answer of another shape and GitHub that does not answer.
func TestIssueLabelsRefuseWhatCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
		wantErr          error
	}{
		{name: "label without a name", status: http.StatusOK, body: `[{"id":1,"color":"ededed"}]`,
			want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "label of another shape", status: http.StatusOK, body: `["status:ready"]`,
			want: "не удалось разобрать метку", wantErr: ErrUnavailable},
		{name: "GitHub does not answer", status: http.StatusBadGateway, wantErr: ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer(w, tc.status, tc.body)
			}))
			defer server.Close()

			labels, err := NewClient(server.URL, server.Client()).IssueLabels(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) || labels != nil {
				t.Fatalf("IssueLabels() = %q, %v; want nil и %v", labels, err, tc.wantErr)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("IssueLabels() error = %v; want причину %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "метки issue example/tp#7") {
				t.Errorf("IssueLabels() error = %v; want issue в причине", err)
			}
		})
	}
}
