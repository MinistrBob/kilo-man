package dispatch

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// heldGitHub holds its first read of the pull request until release closes: the sync with
// GitHub is in progress for as long as the test needs to look at the marks.
type heldGitHub struct {
	fakeGitHub
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (f *heldGitHub) PullRequest(ctx context.Context, repo string, number int) (github.PullRequest, error) {
	f.once.Do(func() {
		close(f.entered)
		<-f.release
	})
	return f.fakeGitHub.PullRequest(ctx, repo, number)
}

func TestSyncWithGitHubIsMarkedForThePanel(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kilo-man.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11,
		Title: "Мерж", Body: issueBody, URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	pull := github.PullRequest{Number: 7, State: "open", HeadBranch: branch, BaseBranch: base,
		HeadSHA: headA, BaseSHA: baseHead, URL: prURL}
	if err := st.SavePullRequest(ctx, store.PullRequest{AttemptID: reserved.Attempt.ID, Number: pull.Number,
		Repo: repo, HeadBranch: branch, BaseBranch: base, HeadSHA: headA, BaseSHA: baseHead, URL: prURL}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	held := &heldGitHub{fakeGitHub: fakeGitHub{pull: pull, files: []string{"cmd/kilo-man/main.go"}, branch: baseHead,
		issue: github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11, Title: "Мерж", Body: issueBody,
			URL: "https://github.com/example/tp/issues/11"}},
		entered: make(chan struct{}), release: make(chan struct{})}
	merger, err := NewMerger(st, held, MergeConfig{Repo: repo, Base: base, Checks: github.Actions("check"),
		Reviewer: reviewer, Allowed: []string{"cmd/kilo-man/"}})
	if err != nil {
		t.Fatalf("NewMerger() error = %v", err)
	}
	fresh := func() store.Freshness {
		t.Helper()
		got, err := st.Freshness(ctx)
		if err != nil {
			t.Fatalf("Freshness() error = %v", err)
		}
		return got
	}

	// Шаг не дошёл до GitHub: отметок сверки нет.
	if _, err := merger.Merge(ctx, reserved.Task.ID); !errors.Is(err, ErrNotReviewed) {
		t.Fatalf("Merge() до ревью error = %v; want %v", err, ErrNotReviewed)
	}
	if got := fresh(); got != (store.Freshness{}) {
		t.Errorf("отметки после шага без GitHub = %+v; want пусто", got)
	}

	// Обращение идёт: сверка в ходу, успешной ещё не было.
	done := make(chan error, 1)
	go func() {
		_, err := merger.Admit(ctx, reserved.Task.ID)
		done <- err
	}()
	select {
	case <-held.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("допуск не дошёл до GitHub")
	}
	if got := fresh(); got.SyncStarted.IsZero() || !got.LastOK.IsZero() || !got.FailedAt.IsZero() {
		t.Errorf("отметки во время обращения = %+v; want сверка в ходу без успеха и сбоя", got)
	}
	close(held.release)
	if err := <-done; err != nil {
		t.Fatalf("Admit() error = %v", err)
	}
	ok := fresh()
	if !ok.SyncStarted.IsZero() || ok.LastOK.IsZero() || !ok.FailedAt.IsZero() || ok.Failure != "" {
		t.Errorf("отметки после успешного шага = %+v; want время успеха без сверки в ходу и без сбоя", ok)
	}

	// Отказ GitHub: отметка сбоя с причиной, время последнего успеха сохраняется.
	held.pullErr = github.ErrUnavailable
	if _, err := merger.Admit(ctx, reserved.Task.ID); !errors.Is(err, github.ErrUnavailable) {
		t.Fatalf("Admit() при отказе GitHub error = %v; want %v", err, github.ErrUnavailable)
	}
	failed := fresh()
	if !failed.SyncStarted.IsZero() || failed.FailedAt.IsZero() || failed.Failure != github.ErrUnavailable.Error() ||
		!failed.LastOK.Equal(ok.LastOK) {
		t.Errorf("отметки после отказа = %+v; want сбой с причиной и прежнее время успеха", failed)
	}

	// Ответ «объект отсутствует» — успешная сверка: отметка сбоя уходит.
	held.pullErr = github.ErrNotFound
	decision, err := merger.Admit(ctx, reserved.Task.ID)
	if err != nil || decision.Admitted || decision.Expected != "" {
		t.Fatalf("Admit() без PR = %+v, %v; want удержание без ошибки", decision, err)
	}
	if got := fresh(); !got.FailedAt.IsZero() || got.Failure != "" || !got.LastOK.After(ok.LastOK) {
		t.Errorf("отметки после ответа «отсутствует» = %+v; want успешная сверка без сбоя", got)
	}

	// Диспетчер шага и его допуск делят один адаптер с отметками.
	held.pullErr = nil
	dispatcher, err := New(st, held, &fakeRoles{st: st, dir: t.TempDir()}, Config{Repo: repo, Base: base,
		Worktree: filepath.Join(t.TempDir(), "issue-11"), Branch: branch, Spec: spec, Checks: github.Actions("check"),
		Allowed: []string{"cmd/kilo-man/"}, Reviewer: reviewer, Model: "provider/model", Timeout: time.Minute, Slots: 1})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	before := fresh()
	if _, err := dispatcher.Admit(ctx, reserved.Task.ID); err != nil {
		t.Fatalf("Admit() диспетчера error = %v", err)
	}
	if got := fresh(); got.LastOK.Before(before.LastOK) || !got.SyncStarted.IsZero() || !got.FailedAt.IsZero() {
		t.Errorf("отметки после допуска диспетчера = %+v; want позднейшее время успеха без сбоя", got)
	}
}
