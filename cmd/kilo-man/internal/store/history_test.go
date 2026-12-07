package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

// legacySchema is the schema before the stage of the attempt and the journal existed.
const legacySchema = `CREATE TABLE tasks (
	id         INTEGER PRIMARY KEY,
	repo_id    TEXT NOT NULL,
	issue_id   TEXT NOT NULL,
	number     INTEGER NOT NULL,
	title      TEXT NOT NULL,
	body       TEXT NOT NULL,
	url        TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE (repo_id, issue_id)
);
CREATE TABLE attempts (
	id         INTEGER PRIMARY KEY,
	task_id    INTEGER NOT NULL REFERENCES tasks(id),
	state      TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX attempts_active ON attempts(task_id) WHERE state = 'active';
CREATE TABLE slots (
	number      INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL UNIQUE REFERENCES attempts(id),
	reserved_at TEXT NOT NULL
);
CREATE TABLE workspaces (
	task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
	path    TEXT NOT NULL,
	branch  TEXT NOT NULL
);
CREATE TABLE sessions (
	task_id    INTEGER NOT NULL REFERENCES tasks(id),
	role       TEXT NOT NULL,
	session_id TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (task_id, role)
);
CREATE TABLE calls (
	id          INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL REFERENCES attempts(id),
	role        TEXT NOT NULL,
	mark        TEXT NOT NULL,
	state       TEXT NOT NULL,
	session_id  TEXT NOT NULL,
	output      TEXT NOT NULL,
	error       TEXT NOT NULL,
	started_at  TEXT NOT NULL,
	finished_at TEXT NOT NULL
);
`

func TestLegacyDatabaseOpensWithStageAndJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	legacy, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	stamp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := legacy.Exec(legacySchema); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO tasks (id, repo_id, issue_id, number, title, body, url, created_at, updated_at)
			VALUES (1, 'R_kgDOB', 'I_kwD', 11, 'Доработка', 'Тело', 'https://github.com/example/tp/issues/11', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO attempts (id, task_id, state, created_at) VALUES (1, 1, 'active', '` + stamp + `')`,
		`INSERT INTO slots (number, attempt_id, reserved_at) VALUES (1, 1, '` + stamp + `')`,
		`INSERT INTO calls (id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at)
			VALUES (1, 1, 'developer', 'mark-1', 'stopped', 'ses_1', '', '', '` + stamp + `', '` + stamp + `')`,
		`CREATE TABLE pull_requests (
			attempt_id  INTEGER PRIMARY KEY REFERENCES attempts(id),
			number      INTEGER NOT NULL,
			repo        TEXT NOT NULL,
			head_branch TEXT NOT NULL,
			base_branch TEXT NOT NULL,
			head_sha    TEXT NOT NULL,
			url         TEXT NOT NULL,
			updated_at  TEXT NOT NULL
		)`,
		`INSERT INTO pull_requests VALUES (1, 7, 'example/tp', 'feature/11-rework', 'develop', 'aaaa0000',
			'https://github.com/example/tp/pull/7', '` + stamp + `')`,
	} {
		if _, err := legacy.Exec(statement); err != nil {
			t.Fatalf("legacy %q: %v", statement, err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	// Обновление: база прежней схемы открывается, прежняя попытка начинает с первой выдачи.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() прежней базы error = %v", err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	attempt, err := store.ActiveAttempt(ctx, 1)
	if err != nil {
		t.Fatalf("ActiveAttempt() после обновления error = %v", err)
	}
	if want := (Attempt{ID: 1, TaskID: 1, State: StateActive, Stage: StageDeveloping}); attempt.ID != want.ID ||
		attempt.TaskID != want.TaskID || attempt.State != want.State || attempt.Stage != want.Stage ||
		attempt.Reason != "" || attempt.SHA != "" || attempt.IssueBody != "" || attempt.CreatedAt.IsZero() {
		t.Errorf("ActiveAttempt() = %+v; want %+v с временем создания и пустыми причиной, SHA и телом issue", attempt, want)
	}
	task, err := store.TaskByID(ctx, 1)
	if err != nil || task.Number != 11 || task.Title != "Доработка" {
		t.Errorf("TaskByID(1) = %+v, %v; want задача прежней базы", task, err)
	}
	call, err := store.Call(ctx, 1)
	if err != nil || call.Role != "developer" || call.State != CallStopped {
		t.Errorf("Call(1) = %+v, %v; want прежний вызов", call, err)
	}
	if _, err := store.Slot(ctx, 1); err != nil {
		t.Errorf("Slot(1) после обновления error = %v; want прежний слот", err)
	}
	if _, err := store.Events(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Events() до первого перехода error = %v; want %v", err, ErrNotFound)
	}
	// Прежняя запись PR без коммита базы открывается с пустым base_sha.
	if pull, err := store.PullRequest(ctx, 1); err != nil || pull.Number != 7 || pull.HeadSHA != "aaaa0000" || pull.BaseSHA != "" {
		t.Errorf("PullRequest() прежней базы = %+v, %v; want PR 7 на aaaa0000 без сохранённого коммита базы", pull, err)
	}

	// Новые записи связываются с прежним вызовом, повторное открытие ничего не меняет.
	event, err := store.SetStage(ctx, 1, StageWaitingPRCI, "открыт PR #7", "aaaa0000", 1, "developer")
	if err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	if err := store.SavePullRequest(ctx, PullRequest{AttemptID: 1, Number: 7, Repo: "example/tp",
		HeadBranch: "feature/11-rework", BaseBranch: "develop", HeadSHA: "aaaa0000", BaseSHA: "cccc0000",
		URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer reopened.Close()
	attempt, err = reopened.ActiveAttempt(ctx, 1)
	if err != nil || attempt.Stage != StageWaitingPRCI || attempt.Reason != "открыт PR #7" || attempt.SHA != "aaaa0000" {
		t.Errorf("ActiveAttempt() после повторного открытия = %+v, %v; want стадия %s на aaaa0000", attempt, err, StageWaitingPRCI)
	}
	events, err := reopened.Events(ctx, 1)
	if err != nil || len(events) != 1 || events[0].ID != event.ID || events[0].CallID != 1 || events[0].Role != "developer" {
		t.Errorf("Events() = %+v, %v; want одна запись с прежним вызовом 1", events, err)
	}
	// Коммит базы обновлённой записи переживает повторное открытие.
	if pull, err := reopened.PullRequest(ctx, 1); err != nil || pull.BaseSHA != "cccc0000" || pull.Number != 7 {
		t.Errorf("PullRequest() после повторного открытия = %+v, %v; want PR 7 с base_sha cccc0000", pull, err)
	}
	if issued, err := reopened.IssuedCalls(ctx, 1, StageWaitingPRCI, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(waiting-pr-ci, developer) = %d, %v; want 1", issued, err)
	}
	if issued, err := reopened.IssuedCalls(ctx, 1, StageWaitingPRCI, "reviewer"); err != nil || issued != 0 {
		t.Errorf("IssuedCalls(waiting-pr-ci, reviewer) = %d, %v; want 0", issued, err)
	}
	if issued, err := reopened.IssuedCalls(ctx, 1, StageRework, "developer"); err != nil || issued != 0 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 0", issued, err)
	}
}

func TestSetStageJournalsTransitionsWithTheirCall(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt, task := reserved.Attempt.ID, reserved.Task.ID
	if reserved.Attempt.Stage != StageDeveloping {
		t.Errorf("новая попытка в стадии %q; want %s", reserved.Attempt.Stage, StageDeveloping)
	}
	call, err := store.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	call.State = CallStopped
	if err := store.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}

	for _, tc := range []struct {
		name        string
		attemptID   int64
		stage, role string
		callID      int64
	}{
		{name: "unknown stage", attemptID: attempt, stage: "", callID: 1, role: "developer"},
		{name: "zero attempt", attemptID: 0, stage: StageRework, callID: 1, role: "developer"},
		{name: "unknown attempt", attemptID: attempt + 99, stage: StageRework, callID: 1, role: "developer"},
		{name: "unknown call", attemptID: attempt, stage: StageRework, callID: call.ID + 99, role: "developer"},
		{name: "call of other role", attemptID: attempt, stage: StageReviewing, callID: call.ID, role: "reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event, err := store.SetStage(ctx, tc.attemptID, tc.stage, "причина", "aaaa0000", tc.callID, tc.role)
			want := ErrInvalid
			if tc.name == "unknown call" || tc.name == "unknown attempt" {
				want = ErrNotFound
			}
			if !errors.Is(err, want) || event != (Event{}) {
				t.Errorf("SetStage() = %+v, %v; want пустая запись и %v", event, err, want)
			}
		})
	}
	if current, err := store.ActiveAttempt(ctx, task); err != nil || current.Stage != StageDeveloping || current.Reason != "" {
		t.Errorf("после отказов попытка = %+v, %v; want прежняя стадия без причины", current, err)
	}

	first, err := store.SetStage(ctx, attempt, StageWaitingPRCI, "открыт PR #7, HEAD aaaa0000", "aaaa0000", call.ID, "developer")
	if err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	second, err := store.SetStage(ctx, attempt, StageReviewing, "обязательный CI успешен", "aaaa0000", 0, "")
	if err != nil {
		t.Fatalf("SetStage(reviewing) error = %v", err)
	}
	if second.ID != first.ID+1 || second.CallID != 0 || second.Role != "" || !second.CreatedAt.After(first.CreatedAt.Add(-time.Second)) {
		t.Errorf("вторая запись = %+v; want после первой %+v без вызова", second, first)
	}
	current, err := store.ActiveAttempt(ctx, task)
	if err != nil || current.Stage != StageReviewing || current.Reason != "обязательный CI успешен" || current.SHA != "aaaa0000" {
		t.Errorf("ActiveAttempt() = %+v, %v; want reviewing на aaaa0000", current, err)
	}
	events, err := store.Events(ctx, attempt)
	if err != nil || len(events) != 2 {
		t.Fatalf("Events() = %+v, %v; want 2 записи", events, err)
	}
	for i, want := range []Event{first, second} {
		if got := events[i]; got.ID != want.ID || got.AttemptID != attempt || got.Stage != want.Stage ||
			got.Reason != want.Reason || got.SHA != want.SHA || got.CallID != want.CallID || got.Role != want.Role ||
			!got.CreatedAt.Equal(want.CreatedAt) {
			t.Errorf("Events()[%d] = %+v; want %+v", i, got, want)
		}
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageWaitingPRCI, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(waiting-pr-ci, developer) = %d, %v; want 1", issued, err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageReviewing, ""); err != nil || issued != 0 {
		t.Errorf("IssuedCalls(reviewing, \"\") = %d, %v; want 0: запись без вызова не считается", issued, err)
	}
	// Доработка: вызов developer записывается в стадию rework, и считается каждый такой вызов.
	if _, err := store.SetStage(ctx, attempt, StageRework, "выдана доработка 1", "aaaa0000", call.ID, "developer"); err != nil {
		t.Fatalf("SetStage(rework) error = %v", err)
	}
	// Результат той же доработки — вторая запись того же вызова: вызов считается один раз.
	if _, err := store.SetStage(ctx, attempt, StageRework, "HEAD PR не изменился", "aaaa0000", call.ID, "developer"); err != nil {
		t.Fatalf("SetStage(rework) повторно error = %v", err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1 по двум записям одного вызова", issued, err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "reviewer"); err != nil || issued != 0 {
		t.Errorf("IssuedCalls(rework, reviewer) = %d, %v; want 0", issued, err)
	}
}

func TestPullRequestCheckReviewAndRemarkRecords(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Первая"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	if _, err := store.SetWorkspace(ctx, reserved.Task.ID, filepath.Join(t.TempDir(), "issue-1"), "feature/1-slug"); err != nil {
		t.Fatalf("SetWorkspace() error = %v", err)
	}
	for _, id := range []int64{1, 2, 3} {
		call, err := store.StartCall(ctx, attempt, "reviewer", fmt.Sprintf("mark-%d", id))
		if err != nil {
			t.Fatalf("StartCall(%d) error = %v", id, err)
		}
		call.State = CallStopped
		if err := store.FinishCall(ctx, call); err != nil {
			t.Fatalf("FinishCall(%d) error = %v", id, err)
		}
	}

	if _, err := store.PullRequest(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("PullRequest() до сохранения error = %v; want %v", err, ErrNotFound)
	}
	if _, err := store.Checks(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("Checks() до сохранения error = %v; want %v", err, ErrNotFound)
	}
	if _, err := store.Reviews(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("Reviews() до сохранения error = %v; want %v", err, ErrNotFound)
	}
	if _, err := store.Remarks(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("Remarks() до сохранения error = %v; want %v", err, ErrNotFound)
	}
	if _, err := store.TaskByID(ctx, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("TaskByID(0) error = %v; want %v", err, ErrInvalid)
	}
	if _, err := store.TaskByID(ctx, reserved.Task.ID+99); !errors.Is(err, ErrNotFound) {
		t.Errorf("TaskByID(неизвестная) error = %v; want %v", err, ErrNotFound)
	}
	if task, err := store.TaskByID(ctx, reserved.Task.ID); err != nil || task != reserved.Task {
		t.Errorf("TaskByID() = %+v, %v; want %+v", task, err, reserved.Task)
	}

	pull := PullRequest{AttemptID: attempt, Number: 7, Repo: "example/tp", HeadBranch: "feature/1-slug",
		BaseBranch: "develop", HeadSHA: "aaaa0000", BaseSHA: "cccc0000", URL: "https://github.com/example/tp/pull/7"}
	if err := store.SavePullRequest(ctx, pull); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	pull.HeadSHA, pull.BaseSHA = "bbbb0000", "dddd0000"
	if err := store.SavePullRequest(ctx, pull); err != nil {
		t.Fatalf("повторный SavePullRequest() error = %v", err)
	}
	if got, err := store.PullRequest(ctx, attempt); err != nil || got.Number != 7 || got.HeadBranch != "feature/1-slug" ||
		got.BaseBranch != "develop" || got.HeadSHA != "bbbb0000" || got.BaseSHA != "dddd0000" || got.URL != pull.URL ||
		got.UpdatedAt.IsZero() {
		t.Errorf("PullRequest() = %+v, %v; want PR 7 на bbbb0000 с базой dddd0000", got, err)
	}
	for _, invalid := range []PullRequest{
		{Number: 7, Repo: "example/tp", HeadBranch: "f", BaseBranch: "develop", HeadSHA: "aaaa0000", URL: "u"},
		{AttemptID: attempt, Repo: "example/tp", HeadBranch: "f", BaseBranch: "develop", HeadSHA: "aaaa0000", URL: "u"},
		{AttemptID: attempt, Number: 7, HeadBranch: "f", BaseBranch: "develop", HeadSHA: "aaaa0000", URL: "u"},
		{AttemptID: attempt, Number: 7, Repo: "example/tp", BaseBranch: "develop", HeadSHA: "aaaa0000", URL: "u"},
		{AttemptID: attempt, Number: 7, Repo: "example/tp", HeadBranch: "f", HeadSHA: "aaaa0000", URL: "u"},
		{AttemptID: attempt, Number: 7, Repo: "example/tp", HeadBranch: "f", BaseBranch: "develop", URL: "u"},
		{AttemptID: attempt, Number: 7, Repo: "example/tp", HeadBranch: "f", BaseBranch: "develop", HeadSHA: "aaaa0000"},
	} {
		if err := store.SavePullRequest(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Errorf("SavePullRequest(%+v) error = %v; want %v", invalid, err, ErrInvalid)
		}
	}

	for _, check := range []Check{
		{AttemptID: attempt, Number: 7, Repo: "example/tp", Branch: "feature/1-slug", Event: "pull_request", SHA: "aaaa0000", State: "pending", Detail: `[{"name":"check","state":"pending"}]`},
		{AttemptID: attempt, Number: 7, Repo: "example/tp", Branch: "feature/1-slug", Event: "pull_request", SHA: "aaaa0000", State: "success", Detail: `[{"name":"check","state":"success"}]`},
		{AttemptID: attempt, Number: 7, Repo: "example/tp", Branch: "feature/1-slug", Event: "pull_request", SHA: "bbbb0000", State: "failure", Detail: `[{"name":"check","state":"failure"}]`},
	} {
		if err := store.SaveCheck(ctx, check); err != nil {
			t.Fatalf("SaveCheck(%s, %s) error = %v", check.SHA, check.State, err)
		}
	}
	// Результаты A и B хранятся раздельно: повторное наблюдение A обновляет только A.
	checks, err := store.Checks(ctx, attempt)
	if err != nil || len(checks) != 2 {
		t.Fatalf("Checks() = %+v, %v; want 2 наблюдения", checks, err)
	}
	if checks[0].SHA != "aaaa0000" || checks[0].State != "success" || checks[0].Detail != `[{"name":"check","state":"success"}]` ||
		checks[0].ObservedAt.IsZero() || checks[0].Event != "pull_request" || checks[0].Branch != "feature/1-slug" {
		t.Errorf("Checks()[A] = %+v; want успех на aaaa0000", checks[0])
	}
	if checks[1].SHA != "bbbb0000" || checks[1].State != "failure" {
		t.Errorf("Checks()[B] = %+v; want сбой на bbbb0000", checks[1])
	}
	if err := store.SaveCheck(ctx, Check{AttemptID: attempt, Number: 7, State: "success"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("SaveCheck(неполное) error = %v; want %v", err, ErrInvalid)
	}

	created := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	review := Review{AttemptID: attempt, CallID: 1, Number: 7, SHA: "aaaa0000", Verdict: "FAIL",
		CommentID: "IC_kwDAAA", CommentURL: "https://github.com/example/tp/pull/7#issuecomment-11", Author: "reviewer-bot",
		CreatedAt: created}
	saved, err := store.SaveReview(ctx, review)
	if err != nil {
		t.Fatalf("SaveReview() error = %v", err)
	}
	if saved.ID == 0 {
		t.Errorf("SaveReview() = %+v; want идентификатор записи", saved)
	}
	review.CallID, review.Verdict = 2, "PASS"
	replaced, err := store.SaveReview(ctx, review)
	if err != nil || replaced.ID != saved.ID || replaced.CallID != 2 {
		t.Errorf("повторный SaveReview() = %+v, %v; want та же запись %d с вызовом 2", replaced, err, saved.ID)
	}
	// Один вызов даёт один вердикт: замена вердикта на A и новый вердикт на B идут от разных вызовов.
	review.CallID, review.SHA = 3, "bbbb0000"
	second, err := store.SaveReview(ctx, review)
	if err != nil || second.ID == saved.ID || second.SHA != "bbbb0000" {
		t.Errorf("SaveReview() на B = %+v, %v; want новая запись на bbbb0000", second, err)
	}
	reviews, err := store.Reviews(ctx, attempt)
	if err != nil || len(reviews) != 2 {
		t.Fatalf("Reviews() = %+v, %v; want 2 ревью", reviews, err)
	}
	if got := reviews[0]; got.ID != saved.ID || got.CallID != 2 || got.SHA != "aaaa0000" || got.Verdict != "PASS" ||
		got.CommentID != "IC_kwDAAA" || got.Author != "reviewer-bot" || !got.CreatedAt.Equal(created) || got.Number != 7 {
		t.Errorf("Reviews()[A] = %+v; want PASS вызова 2 на aaaa0000", got)
	}
	for _, invalid := range []Review{
		{CallID: 1, Number: 7, SHA: "aaaa0000", Verdict: "PASS", CommentID: "c", CommentURL: "u", Author: "a", CreatedAt: created},
		{AttemptID: attempt, Number: 7, SHA: "aaaa0000", Verdict: "PASS", CommentID: "c", CommentURL: "u", Author: "a", CreatedAt: created},
		{AttemptID: attempt, CallID: 1, SHA: "aaaa0000", Verdict: "PASS", CommentID: "c", CommentURL: "u", Author: "a"},
	} {
		if _, err := store.SaveReview(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Errorf("SaveReview(%+v) error = %v; want %v", invalid, err, ErrInvalid)
		}
	}
	if _, err := store.SaveReview(ctx, Review{AttemptID: attempt, CallID: 99, Number: 7, SHA: "cccc0000",
		Verdict: "PASS", CommentID: "c", CommentURL: "u", Author: "a", CreatedAt: created}); err == nil {
		t.Errorf("SaveReview() с неизвестным вызовом error = nil; want отказ внешнего ключа")
	}

	remark := Remark{Key: "https://github.com/example/tp/pull/7#issuecomment-11#1", Scenario: "шаг 2 падает без кода",
		Status: "OPEN", SHA: "aaaa0000", ReviewID: saved.ID}
	if err := store.SaveRemarks(ctx, attempt, []Remark{remark}); err != nil {
		t.Fatalf("SaveRemarks() error = %v", err)
	}
	remark.Status, remark.SHA, remark.ReviewID = "FIXED", "bbbb0000", second.ID
	if err := store.SaveRemarks(ctx, attempt, []Remark{remark,
		{Key: "https://github.com/example/tp/pull/7#issuecomment-12#1", Status: "OPEN", SHA: "bbbb0000", ReviewID: second.ID}}); err != nil {
		t.Fatalf("повторный SaveRemarks() error = %v", err)
	}
	remarks, err := store.Remarks(ctx, attempt)
	if err != nil || len(remarks) != 2 {
		t.Fatalf("Remarks() = %+v, %v; want 2 замечания", remarks, err)
	}
	if got := remarks[0]; got.Key != remark.Key || got.Scenario != "шаг 2 падает без кода" || got.Status != "FIXED" ||
		got.SHA != "bbbb0000" || got.ReviewID != second.ID || got.AttemptID != attempt || got.UpdatedAt.IsZero() {
		t.Errorf("Remarks()[0] = %+v; want прежний ключ со статусом FIXED на bbbb0000", got)
	}
	if got := remarks[1]; got.Key != "https://github.com/example/tp/pull/7#issuecomment-12#1" || got.Status != "OPEN" {
		t.Errorf("Remarks()[1] = %+v; want новое открытое замечание", got)
	}
	for _, invalid := range []Remark{
		{Status: "OPEN", SHA: "aaaa0000", ReviewID: saved.ID},
		{Key: "k", SHA: "aaaa0000", ReviewID: saved.ID},
		{Key: "k", Status: "OPEN", ReviewID: saved.ID},
		{Key: "k", Status: "OPEN", SHA: "aaaa0000"},
	} {
		before, err := store.Remarks(ctx, attempt)
		if err != nil {
			t.Fatalf("Remarks() error = %v", err)
		}
		if err := store.SaveRemarks(ctx, attempt, []Remark{{Key: "https://github.com/example/tp/pull/7#issuecomment-99#1",
			Status: "OPEN", SHA: "aaaa0000", ReviewID: saved.ID}, invalid}); !errors.Is(err, ErrInvalid) {
			t.Errorf("SaveRemarks(%+v) error = %v; want %v", invalid, err, ErrInvalid)
		}
		if after, err := store.Remarks(ctx, attempt); err != nil || !reflect.DeepEqual(after, before) {
			t.Errorf("после отказа замечания = %+v, %v; want прежние %+v: записи одной транзакции откатились", after, err, before)
		}
	}
	if err := store.SaveRemarks(ctx, attempt, []Remark{{Key: "k", Status: "OPEN", SHA: "aaaa0000", ReviewID: 99}}); err == nil {
		t.Errorf("SaveRemarks() с неизвестным ревью error = nil; want отказ внешнего ключа")
	}
}

func TestAttemptKeepsTheIssueBodyOfReservationAndListsCalls(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	const body = "## Критерии приёмки\n\n- [ ] КМ сохраняет замечание"
	issue := github.Issue{RepoID: "R", IssueID: "I_body", Number: 12, Title: "Тело на момент выдачи", Body: body,
		URL: "https://github.com/example/tp/issues/12"}
	reserved, err := store.Reserve(ctx, issue, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if reserved.Attempt.IssueBody != body {
		t.Errorf("Reservation.Attempt.IssueBody = %q; want тело issue при резервировании", reserved.Attempt.IssueBody)
	}
	// Повторное подключение issue обновляет тело задачи, но не тела активной попытки.
	issue.Body += "\n- [ ] новый критерий"
	if _, err := store.SaveTask(ctx, issue); err != nil {
		t.Fatalf("SaveTask() error = %v", err)
	}
	if task, err := store.TaskByID(ctx, reserved.Task.ID); err != nil || task.Body != issue.Body {
		t.Errorf("TaskByID() = %+v, %v; want обновлённое тело задачи", task, err)
	}
	if attempt, err := store.ActiveAttempt(ctx, reserved.Task.ID); err != nil || attempt.IssueBody != body ||
		attempt.ID != reserved.Attempt.ID {
		t.Errorf("ActiveAttempt() = %+v, %v; want попытка с телом issue на момент резервирования", attempt, err)
	}

	// Вызовы роли попытки идут по порядку; у роли без вызовов их нет.
	if _, err := store.Calls(ctx, reserved.Attempt.ID, "reviewer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Calls() до вызовов error = %v; want %v", err, ErrNotFound)
	}
	for _, role := range []string{"developer", "reviewer", "reviewer"} {
		call, err := store.StartCall(ctx, reserved.Attempt.ID, role, "mark-"+role)
		if err != nil {
			t.Fatalf("StartCall(%s) error = %v", role, err)
		}
		call.State = CallStopped
		if err := store.FinishCall(ctx, call); err != nil {
			t.Fatalf("FinishCall(%s) error = %v", role, err)
		}
	}
	calls, err := store.Calls(ctx, reserved.Attempt.ID, "reviewer")
	if err != nil || len(calls) != 2 || calls[0].ID >= calls[1].ID || calls[0].Role != "reviewer" ||
		calls[0].State != CallStopped || calls[1].State != CallStopped || calls[0].AttemptID != reserved.Attempt.ID ||
		calls[0].StartedAt.IsZero() || calls[1].FinishedAt.IsZero() {
		t.Errorf("Calls(reviewer) = %+v, %v; want два остановленных вызова по порядку", calls, err)
	}
	if calls, err := store.Calls(ctx, reserved.Attempt.ID, "developer"); err != nil || len(calls) != 1 {
		t.Errorf("Calls(developer) = %+v, %v; want один вызов", calls, err)
	}
	if _, err := store.Calls(ctx, reserved.Attempt.ID+99, "reviewer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Calls() неизвестной попытки error = %v; want %v", err, ErrNotFound)
	}
}
