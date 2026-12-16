package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// commentItem is one comment of a discussion, as GitHub answers it: by its number, with the
// account, the body and the time.
func commentItem(number int, login, body, at string) string {
	return fmt.Sprintf(`{"id":%d,"node_id":"IC_kwD%d","user":{"login":%q},"body":%q,`+
		`"html_url":"https://github.com/example/tp/issues/7#issuecomment-%d","created_at":%q}`,
		number, number, login, body, number, at)
}

// TestCommentsReadEveryPage covers the comments of the discussion of an issue: every page is
// read with the identity, the account, the body, the time and the link of every comment, and
// the comments stand oldest first whatever order the pages name them in.
func TestCommentsReadEveryPage(t *testing.T) {
	var paths []string
	first := make([]string, 0, pageSize)
	for i := pageSize; i >= 1; i-- {
		at := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second)
		first = append(first, commentItem(i, "MinistrBob", fmt.Sprintf("Комментарий %d", i), at.Format(time.RFC3339)))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Query().Get("page") {
		case "1":
			answer(w, http.StatusOK, "["+strings.Join(first, ",")+"]")
		case "2":
			answer(w, http.StatusOK, "["+commentItem(101, "stranger", "Ответ", "2026-12-16T16:02:00Z")+"]")
		default:
			t.Errorf("страница %q не ожидалась", r.URL.Query().Get("page"))
			answer(w, http.StatusOK, "[]")
		}
	}))
	defer server.Close()

	comments, err := NewClient(server.URL, server.Client()).Comments(context.Background(), "example/tp", 7)
	if err != nil {
		t.Fatalf("Comments() error = %v", err)
	}
	if len(comments) != pageSize+1 {
		t.Fatalf("Comments() вернул %d комментариев; want %d со 2 страниц", len(comments), pageSize+1)
	}
	at, _ := time.Parse(time.RFC3339, "2026-12-16T16:00:01Z")
	want := Comment{ID: "IC_kwD1", Author: "MinistrBob", Body: "Комментарий 1", CreatedAt: at,
		URL: "https://github.com/example/tp/issues/7#issuecomment-1"}
	if comments[0] != want {
		t.Errorf("Comments()[0] = %+v; want самый ранний комментарий %+v", comments[0], want)
	}
	if last := comments[pageSize]; last.Author != "stranger" || last.Body != "Ответ" || last.ID != "IC_kwD101" {
		t.Errorf("Comments() последний = %+v; want комментарий второй страницы", last)
	}
	if want := []string{"GET /repos/example/tp/issues/7/comments?page=1&per_page=100",
		"GET /repos/example/tp/issues/7/comments?page=2&per_page=100"}; len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Errorf("запросы = %q; want %q", paths, want)
	}
}

// TestCommentsReadTheShapeOfTheLiveAnswer reads the comments in the shape GitHub answered for
// the discussion of PR #107 of the test project: the list is read by the path of the comments
// of the issue, and the fields the coordinator relies on are where the live answer has them.
func TestCommentsReadTheShapeOfTheLiveAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/MinistrBob/kilo-man/issues/107/comments" {
			t.Errorf("запрос %q; want комментарии обсуждения PR по пути комментариев issue", r.URL.RequestURI())
		}
		answer(w, http.StatusOK, `[
  {
    "url": "https://api.github.com/repos/MinistrBob/kilo-man/issues/comments/7778773808",
    "html_url": "https://github.com/MinistrBob/kilo-man/pull/107#issuecomment-7778773808",
    "issue_url": "https://api.github.com/repos/MinistrBob/kilo-man/issues/107",
    "id": 7778773808,
    "node_id": "IC_kwDOWIpBLs8AAAABz6arMA",
    "user": {
      "login": "MinistrBob",
      "id": 5189583,
      "node_id": "MDQ6VXNlcjUxODk1ODM=",
      "type": "User",
      "site_admin": false
    },
    "created_at": "2026-12-16T16:56:15Z",
    "updated_at": "2026-12-16T16:56:15Z",
    "body": "<!-- pipeline-verdict -->\nVERDICT: FAIL\nHEAD: d5db4cacfcd3c499593faba4d22fdb2023490881\n",
    "author_association": "OWNER",
    "reactions": {
      "url": "https://api.github.com/repos/MinistrBob/kilo-man/issues/comments/7778773808/reactions",
      "total_count": 0
    },
    "performed_via_github_app": null,
    "minimized": null
  },
  {
    "id": 7779409520,
    "node_id": "IC_kwDOWIpBLs8AAAABz7BecA",
    "user": null,
    "created_at": "2026-12-16T17:18:22Z",
    "body": "Комментарий удалённой учётной записи",
    "html_url": "https://github.com/MinistrBob/kilo-man/pull/107#issuecomment-7779409520"
  }
]`)
	}))
	defer server.Close()

	comments, err := NewClient(server.URL, server.Client()).Comments(context.Background(), "MinistrBob/kilo-man", 107)
	if err != nil || len(comments) != 2 {
		t.Fatalf("Comments() = %+v, %v; want два комментария", comments, err)
	}
	first := comments[0]
	at, _ := time.Parse(time.RFC3339, "2026-12-16T16:56:15Z")
	if first.ID != "IC_kwDOWIpBLs8AAAABz6arMA" || first.Author != "MinistrBob" || !first.CreatedAt.Equal(at) ||
		first.URL != "https://github.com/MinistrBob/kilo-man/pull/107#issuecomment-7778773808" ||
		first.Body != "<!-- pipeline-verdict -->\nVERDICT: FAIL\nHEAD: d5db4cacfcd3c499593faba4d22fdb2023490881\n" {
		t.Errorf("Comments()[0] = %+v; want комментарий владельца с полями живого ответа", first)
	}
	// The account that is gone leaves no author: the comment is read and names nobody.
	if gone := comments[1]; gone.Author != "" || gone.ID != "IC_kwDOWIpBLs8AAAABz7BecA" {
		t.Errorf("Comments()[1] = %+v; want комментарий без автора", gone)
	}
}

// TestCommentsOfTheDiscussionWithoutComments covers the empty list: GitHub answers no comment
// with an empty list, and that is an answer — nobody answered —, not an error.
func TestCommentsOfTheDiscussionWithoutComments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, `[

]`)
	}))
	defer server.Close()
	comments, err := NewClient(server.URL, server.Client()).Comments(context.Background(), "example/tp", 61)
	if err != nil || comments == nil || len(comments) != 0 {
		t.Errorf("Comments() = %#v, %v; want пустой список — ответ, а не его отсутствие", comments, err)
	}
}

// TestCommentsRefuseWhatCannotBeRead covers the answers whose comments cannot be used: a
// comment without an identity, without a link or without a time is ErrUnverifiable — GitHub
// answered, and asking again answers the same —; a comment of another shape and GitHub that
// does not answer are ErrUnavailable.
func TestCommentsRefuseWhatCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
		wantErr          error
	}{
		{name: "comment without identity", status: http.StatusOK,
			body: `[{"user":{"login":"MinistrBob"},"body":"Ответ","html_url":"u","created_at":"2026-12-16T16:56:15Z"}]`,
			want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "comment without link", status: http.StatusOK,
			body: `[{"node_id":"IC_1","user":{"login":"MinistrBob"},"body":"Ответ","created_at":"2026-12-16T16:56:15Z"}]`,
			want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "comment without time", status: http.StatusOK,
			body: `[{"node_id":"IC_1","user":{"login":"MinistrBob"},"body":"Ответ","html_url":"u"}]`,
			want: "неполный ответ", wantErr: ErrUnverifiable},
		{name: "comment of another shape", status: http.StatusOK, body: `["ответ"]`,
			want: "не удалось разобрать комментарий", wantErr: ErrUnavailable},
		{name: "answer is an object", status: http.StatusOK, body: `{"message":"no"}`,
			want: "не удалось разобрать ответ", wantErr: ErrUnavailable},
		{name: "time of the comment does not parse", status: http.StatusOK,
			body: `[{"node_id":"IC_1","user":{"login":"MinistrBob"},"body":"Ответ","html_url":"u","created_at":"now"}]`,
			want: "не удалось разобрать комментарий", wantErr: ErrUnavailable},
		{name: "GitHub does not answer", status: http.StatusBadGateway, wantErr: ErrUnavailable},
		{name: "discussion missing", status: http.StatusNotFound, wantErr: ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer(w, tc.status, tc.body)
			}))
			defer server.Close()

			comments, err := NewClient(server.URL, server.Client()).Comments(context.Background(), "example/tp", 7)
			if !errors.Is(err, tc.wantErr) || comments != nil {
				t.Fatalf("Comments() = %+v, %v; want nil и %v", comments, err, tc.wantErr)
			}
			if tc.wantErr == ErrUnverifiable && errors.Is(err, ErrUnavailable) {
				t.Errorf("Comments() error = %v; want не %v: GitHub ответил, неверен ответ", err, ErrUnavailable)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "обсуждение example/tp#7") {
				t.Errorf("Comments() error = %v; want причину %q с обсуждением", err, tc.want)
			}
		})
	}
}

// TestCommentsRefuseTheNumberThatIsNotPositive covers a number that names no discussion: no
// request is made.
func TestCommentsRefuseTheNumberThatIsNotPositive(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
	}))
	defer server.Close()
	if _, err := NewClient(server.URL, server.Client()).Comments(context.Background(), "example/tp", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("Comments() error = %v; want %v", err, ErrNotFound)
	}
	if requests != 0 {
		t.Errorf("запросов %d; want 0", requests)
	}
}
