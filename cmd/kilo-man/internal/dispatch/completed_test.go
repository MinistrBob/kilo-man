package dispatch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// mergedByHand makes GitHub show the pull request of the task merged outside the service — the
// coordinator merges it by hand after a review of its own —, with the commit of the merge.
func (f *fixture) mergedByHand() {
	f.t.Helper()
	f.gh.pull.State, f.gh.pull.Merged, f.gh.pull.MergeSHA = "closed", true, mergeM
}

// completedByHand is the night case of issue #251: the coordinator merged the pull request of the
// task by hand and closed its issue as completed. The issue may be closed before the merge or
// after it: the moment is not judged.
func (f *fixture) completedByHand() {
	f.t.Helper()
	f.mergedByHand()
	f.gh.closed(coordinator, github.IssueCompleted, time.Now())
}

// assertCompletedByCoordinator checks that the attempt of the fixture ended done by the records
// of GitHub: the stage and the commit of the merge are saved, the result counts for the tasks
// that need it, the closing is recorded with its event, the journal got one entry of the stage
// done, and nothing was merged or issued by the service. count and calls are what the journal
// and the executor held before.
func assertCompletedByCoordinator(t *testing.T, f *fixture, got Result, count, calls int) store.Attempt {
	t.Helper()
	ctx := context.Background()
	if got.Stage != store.StageDone || got.SHA != headA || !strings.HasPrefix(got.Reason, CompletedByCoordinator+":") {
		t.Fatalf("Step() = %+v; want %s на %s с причиной о завершении координатором", got, store.StageDone, headA)
	}
	saved := f.attemptNow()
	if saved.Stage != store.StageDone || saved.MergeSHA != mergeM || saved.Reason != got.Reason {
		t.Errorf("попытка = %+v; want %s с коммитом мержа %s и причиной шага", saved, store.StageDone, mergeM)
	}
	if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || !confirmed {
		t.Errorf("Confirmed() = %t, %v; want true: результат предшественника принят", confirmed, err)
	}
	closure, err := f.st.Closure(ctx, saved.ID)
	if err != nil || closure.MergeSHA != mergeM || closure.EventID == "" || closure.ClosedBy != coordinator ||
		closure.ClosedAt.IsZero() || closure.ResultAt.IsZero() {
		t.Errorf("Closure() = %+v, %v; want результат на %s и событие закрытия от %s", closure, err, mergeM, coordinator)
	}
	entries := events(t, f)
	if len(entries) != count+1 || entries[len(entries)-1].Stage != store.StageDone ||
		entries[len(entries)-1].Reason != got.Reason {
		t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись %s с причиной шага", len(entries),
			count, entries[len(entries)-1], store.StageDone)
	}
	if len(f.gh.merges) != 0 || len(f.roles.commands) != calls {
		t.Errorf("запросов мержа %d, команд %d (было %d); want служба ничего не сливала и не выдавала",
			len(f.gh.merges), len(f.roles.commands), calls)
	}
	if !slices.Contains(f.gh.keys, github.CIKey{Repo: repo, Branch: base, Event: github.EventPush, SHA: mergeM}) {
		t.Errorf("запросы CI = %+v; want наблюдение push на коммите мержа %s", f.gh.keys, mergeM)
	}
	// Следующие шаги возвращают сохранённое состояние и ничего не пишут.
	if again := f.step(); again != got || len(events(t, f)) != count+1 {
		t.Errorf("Step() после завершения = %+v, записей %d; want сохранённое состояние без новых записей",
			again, len(events(t, f)))
	}
	return saved
}

// TestAPullRequestMergedByHandAndAClosedIssueCompleteTheAttemptThatWaitsForTheHuman reproduces
// issue #251: the role ran into the limit of the reworks and the attempt waits for the owner
// with the label and the open question; the coordinator reviewed the pull request by hand,
// merged it and closed the issue. The next step completes the attempt as done by the records of
// GitHub — the commit of the merge stands in the working branch and the required checks passed
// on it —: the question is answered by the closing, the label and every other status leave the
// issue, and the result counts for the tasks that need it.
func TestAPullRequestMergedByHandAndAClosedIssueCompleteTheAttemptThatWaitsForTheHuman(t *testing.T) {
	f := newFixture(t, 1)
	ctx := context.Background()
	open := f.waitsForTheOwner()
	f.expectStage(store.StageNeedsHuman, headA, "исчерпан предел")
	count, calls := len(events(t, f)), len(f.roles.commands)

	f.completedByHand()
	got := f.step()
	assertCompletedByCoordinator(t, f, got, count, calls)

	notices := noticesOf(t, f)
	if len(notices) != 1 || notices[0].ID != open.ID || notices[0].State != store.NoticeResolved {
		t.Errorf("обращения = %+v; want обращение %d решено закрытием issue", notices, open.ID)
	} else if decision, err := f.st.Decision(ctx, open.ID); err != nil || decision.Author != coordinator ||
		decision.CommentID == "" {
		t.Errorf("решение по обращению %d = %+v, %v; want закрытие issue учётной записью %s", open.ID, decision, err,
			coordinator)
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 0 {
		t.Errorf("открытые обращения = %+v, %v; want ни одного", open, err)
	}
	if len(f.gh.labels) != 0 || !slices.Contains(f.gh.unlabeled, 11) {
		t.Errorf("метки %q, снятия с issue %v; want метка ожидания снята с issue 11", f.gh.labels, f.gh.unlabeled)
	}
	if slot, err := f.st.Slot(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) || slot.Number != 0 {
		t.Errorf("Slot() = %+v, %v; want %v: слот свободен", slot, err, store.ErrNotFound)
	}
}

// TestTheAttemptThatEndedWithoutSuccessIsCompletedWhenGitHubKeepsTheRecordsOfTheTask covers the
// attempts the stand of issue #251 keeps active: the attempt ended without success — by the
// refusal of the owner or by the rule of the coordinator under human.exception = false — and the
// coordinator merged the pull request and closed the issue afterwards. The step of such an
// attempt used to return the saved state for ever; now it completes the task by the records of
// GitHub, after a restart and a check of the dispatcher as well.
func TestTheAttemptThatEndedWithoutSuccessIsCompletedWhenGitHubKeepsTheRecordsOfTheTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ended func(f *fixture)
	}{
		{name: "refused by the owner", ended: func(f *fixture) {
			open := f.waitsForTheOwner()
			f.answered(open, notice.ActionReject, headA, "MinistrBob")
			if ended := f.step(); ended.Stage != store.StageUnsuccessful ||
				!strings.Contains(ended.Reason, "прекращено по решению MinistrBob") {
				f.t.Fatalf("Step() с отказом = %+v; want %s по решению владельца", ended, store.StageUnsuccessful)
			}
		}},
		{name: "ended by the rule of the coordinator", ended: func(f *fixture) {
			f.withPolicy(false)
			if ended := f.exhaustTheReview(); ended.Stage != store.StageUnsuccessful {
				f.t.Fatalf("Step() = %+v; want %s по правилу human.exception = false", ended, store.StageUnsuccessful)
			}
		}},
	} {
		for _, way := range []struct {
			name  string
			query func(f *fixture) Result
		}{
			{name: "by a step", query: func(f *fixture) Result { return f.step() }},
			{name: "by the check after a restart", query: func(f *fixture) Result {
				f.restart()
				got, err := f.d.Recover(context.Background(), f.task.ID)
				if err != nil {
					f.t.Fatalf("Recover() error = %v", err)
				}
				return got
			}},
		} {
			t.Run(tc.name+"/"+way.name, func(t *testing.T) {
				f := newFixture(t, 1)
				tc.ended(f)
				f.expectStage(store.StageUnsuccessful, headA, "")
				count, calls := len(events(t, f)), len(f.roles.commands)

				// Ни мержа, ни закрытия: шаг завершённой попытки возвращает сохранённое состояние.
				if kept := f.step(); kept.Stage != store.StageUnsuccessful || len(events(t, f)) != count {
					t.Fatalf("Step() без мержа = %+v, записей %d (было %d); want сохранённое %s", kept,
						len(events(t, f)), count, store.StageUnsuccessful)
				}

				f.completedByHand()
				assertCompletedByCoordinator(t, f, way.query(f), count, calls)
			})
		}
	}
}

// TestNothingIsConcludedOfACompletionWithoutEveryRecordOfGitHub covers the checks of the
// completion outside the service separately: a pull request merged by hand confirms nothing
// while the issue is open, while the commit of the merge left the working branch or was
// reverted — the result does not stand any more —, while the required checks of the push did
// not pass on it — no confirmation —, while the history of the issue names no closing or names
// an account that may not close it, or while the issue was opened again. In every such case the
// attempt stands where it stood, with its question open and its label on the issue, and its
// result counts for nobody; the next step reads GitHub anew.
func TestNothingIsConcludedOfACompletionWithoutEveryRecordOfGitHub(t *testing.T) {
	cases := []struct {
		name   string
		hand   func(f *fixture)
		beyond string // what the cause of the wait says: the discussion holds no answer
	}{
		{name: "the issue is still open", hand: func(f *fixture) { f.mergedByHand() },
			beyond: "нет ответа на обращение"},
		{name: "the checks of the push did not start", hand: func(f *fixture) {
			f.completedByHand()
			f.setCI(mergeM, notStarted)
		}, beyond: "нет ответа на обращение"},
		{name: "the checks of the push failed", hand: func(f *fixture) {
			f.completedByHand()
			f.setCI(mergeM, github.Check{Name: "check", State: github.CIFailure, Status: "completed", Conclusion: "failure"})
		}, beyond: "нет ответа на обращение"},
		{name: "the commit of the merge was reverted", hand: func(f *fixture) {
			f.completedByHand()
			f.gh.compared = github.Comparison{Status: github.CompareAhead, AheadBy: 1, Total: 1, Commits: []github.Commit{
				{SHA: "eeee0000", Message: "Revert \"Merge pull request #7\"\n\nThis reverts commit " + mergeM + "."}}}
		}, beyond: "нет ответа на обращение"},
		{name: "the commit of the merge left the working branch", hand: func(f *fixture) {
			f.completedByHand()
			f.gh.compared = github.Comparison{Status: github.CompareDiverged, AheadBy: 2, BehindBy: 1, Total: 2,
				Commits: []github.Commit{}}
		}, beyond: "нет ответа на обращение"},
		{name: "the comparison is unreadable", hand: func(f *fixture) {
			f.completedByHand()
			f.gh.compareErr = github.ErrUnauthorized
		}, beyond: "нет ответа на обращение"},
		{name: "the history names no closing", hand: func(f *fixture) {
			f.mergedByHand()
			f.gh.issue.State, f.gh.issue.StateReason = github.IssueStateClosed, github.IssueCompleted
		}, beyond: "нет ответа на обращение"},
		{name: "closed by an account that does not decide for the project", hand: func(f *fixture) {
			f.mergedByHand()
			f.gh.closed("stranger", github.IssueCompleted, time.Now())
		}, beyond: "нет ответа на обращение"},
		{name: "closed and opened again", hand: func(f *fixture) {
			f.completedByHand()
			f.gh.reopened(coordinator, time.Now())
		}, beyond: "нет ответа на обращение"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 1)
			ctx := context.Background()
			open := f.waitsForTheOwner()
			count, calls := len(events(t, f)), len(f.roles.commands)

			tc.hand(f)
			got := f.step()
			if got.Stage != store.StageNeedsHuman || !strings.Contains(got.Cause, tc.beyond) {
				t.Fatalf("Step() = %+v; want %s: ожидание стоит, сведения о завершении неполные", got,
					store.StageNeedsHuman)
			}
			if saved := f.attemptNow(); saved.Stage != store.StageNeedsHuman || saved.MergeSHA != "" ||
				len(events(t, f)) != count {
				t.Errorf("попытка = %+v, записей %d (было %d); want ожидание без изменений и без новых записей",
					saved, len(events(t, f)), count)
			}
			if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
				t.Errorf("Confirmed() = %t, %v; want false: результат не подтверждён", confirmed, err)
			}
			if notices := noticesOf(t, f); len(notices) != 1 || notices[0].ID != open.ID ||
				notices[0].State != store.NoticeOpen {
				t.Errorf("обращения = %+v; want обращение %d открыто", notices, open.ID)
			}
			if len(f.gh.labels) != 1 || len(f.gh.unlabeled) != 0 || len(f.gh.merges) != 0 || len(f.roles.commands) != calls {
				t.Errorf("метки %q, снятия %v, запросы мержа %+v, команд %d (было %d); want метка на месте и ничего не сделано",
					f.gh.labels, f.gh.unlabeled, f.gh.merges, len(f.roles.commands), calls)
			}
		})
	}

	// The same records lack nothing for an attempt that ended without success, and nothing ends
	// it anew: it stands where it stood.
	t.Run("an attempt that ended without success stands while a record is missing", func(t *testing.T) {
		f := newFixture(t, 1)
		f.withPolicy(false)
		f.exhaustTheReview()
		count := len(events(t, f))
		f.mergedByHand()
		if got := f.step(); got.Stage != store.StageUnsuccessful || len(events(t, f)) != count {
			t.Errorf("Step() при слитом PR и открытой issue = %+v, записей %d (было %d); want сохранённое %s",
				got, len(events(t, f)), count, store.StageUnsuccessful)
		}
	})
}

// TestATaskCancelledByHandEndsTheAttemptAsCancelled covers the addition of the owner of
// 31.12.2026: an issue closed as not planned cancels the task, whatever became of its pull
// request — open, closed by hand or merged —. The attempt ends without success with the lead of
// the reason the panel tells from an attempt the service failed (задача отменена), the label and
// the question leave, and the result counts for nobody. An attempt that ended before — by the
// closing of its pull request, as issue #205 did — is ended as cancelled once the issue is
// closed as not planned, and never again.
func TestATaskCancelledByHandEndsTheAttemptAsCancelled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pull   func(f *fixture)
		before string // the state of the attempt before the closing of the issue
		want   string
	}{
		{name: "the pull request stands open", pull: func(*fixture) {},
			want: TaskCancelled + ": issue #11 закрыта как отменённая (not planned) вне службы; PR #7 не слит"},
		{name: "the pull request was closed by hand", pull: func(f *fixture) { f.gh.pull.State = "closed" },
			want: TaskCancelled + ": issue #11 закрыта как отменённая (not planned) вне службы; PR #7 закрыт вне службы и не слит"},
		{name: "the pull request was merged by hand", pull: func(f *fixture) { f.mergedByHand() },
			want: TaskCancelled + ": issue #11 закрыта как отменённая (not planned) вне службы; PR #7 слит вне службы"},
	} {
		t.Run(tc.name+" while the attempt waits for the human", func(t *testing.T) {
			f := newFixture(t, 1)
			ctx := context.Background()
			open := f.waitsForTheOwner()
			count := len(events(t, f))

			tc.pull(f)
			f.gh.closed(coordinator, github.IssueNotPlanned, time.Now())
			got := f.step()
			if got.Stage != store.StageUnsuccessful || got.SHA != headA || got.Reason != tc.want {
				t.Fatalf("Step() = %+v; want %s с причиной %q", got, store.StageUnsuccessful, tc.want)
			}
			if notices := noticesOf(t, f); len(notices) != 1 || notices[0].ID != open.ID ||
				notices[0].State != store.NoticeWithdrawn {
				t.Errorf("обращения = %+v; want обращение %d отозвано", notices, open.ID)
			}
			if len(f.gh.labels) != 0 || len(f.gh.merges) != 0 || len(events(t, f)) != count+1 {
				t.Errorf("метки %q, запросы мержа %+v, записей %d (было %d); want метка снята, без мержа и одна запись",
					f.gh.labels, f.gh.merges, len(events(t, f)), count)
			}
			if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
				t.Errorf("Confirmed() = %t, %v; want false: отменённый результат не принят", confirmed, err)
			}
			// Отменённая попытка не пересматривается: следующие шаги ничего не пишут.
			f.gh.closed(coordinator, github.IssueNotPlanned, time.Now())
			if again := f.step(); again != got || len(events(t, f)) != count+1 || len(f.gh.unlabeled) != 1 {
				t.Errorf("Step() после отмены = %+v, записей %d, снятий %d; want сохранённое состояние без записей",
					again, len(events(t, f)), len(f.gh.unlabeled))
			}
		})
	}

	t.Run("after the attempt ended by the closing of its pull request", func(t *testing.T) {
		f := newFixture(t, 1)
		ctx := context.Background()
		f.withPolicy(true)
		f.waitsForTheOwner()
		// The owner closed the pull request first: the attempt ended as given up (#205, PR #158).
		f.gh.pull.State = "closed"
		if ended := f.step(); ended.Stage != store.StageUnsuccessful ||
			!strings.HasPrefix(ended.Reason, PullClosedOutside+":") {
			t.Fatalf("Step() = %+v; want %s по закрытию PR", ended, store.StageUnsuccessful)
		}
		count := len(events(t, f))

		// Days later the issue is closed as not planned (#205): the attempt ends as cancelled.
		f.gh.closed(coordinator, github.IssueNotPlanned, time.Now())
		want := TaskCancelled + ": issue #11 закрыта как отменённая (not planned) вне службы; PR #7 закрыт вне службы и не слит"
		if got := f.step(); got.Stage != store.StageUnsuccessful || got.Reason != want || len(events(t, f)) != count+1 {
			t.Fatalf("Step() = %+v, записей %d (было %d); want %s с причиной %q и одной записью", got,
				len(events(t, f)), count, store.StageUnsuccessful, want)
		}
		if again := f.step(); again.Reason != want || len(events(t, f)) != count+1 {
			t.Errorf("Step() после отмены = %+v, записей %d; want сохранённое состояние без новых записей",
				again, len(events(t, f)))
		}
		// An issue closed as completed without the merge ends nothing anew.
		f.gh.issue.StateReason = github.IssueCompleted
		if again := f.step(); again.Reason != want || len(events(t, f)) != count+1 {
			t.Errorf("Step() при закрытой как выполненной issue = %+v, записей %d; want сохранённое состояние",
				again, len(events(t, f)))
		}
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
			t.Errorf("Confirmed() = %t, %v; want false", confirmed, err)
		}
	})
}

// TestTheMergeStepEndsATaskCancelledByHandAsCancelled covers the merge command, which reads no
// step: the review passed, the merge is held, and the owner cancels the task. The merge step
// ends the attempt as cancelled — with the lead of the reason the panel knows — and nothing is
// merged.
func TestTheMergeStepEndsATaskCancelledByHandAsCancelled(t *testing.T) {
	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.heldByAPathOutside()
	count := len(events(t, f))
	f.gh.closed(coordinator, github.IssueNotPlanned, time.Now())
	want := TaskCancelled + ": issue #11 закрыта как отменённая (not planned) вне службы; PR #7 не слит"
	if got := f.merge(); got.Stage != store.StageUnsuccessful || got.SHA != headB || got.Reason != want ||
		got.Merge != "" || len(f.gh.merges) != 0 || len(events(t, f)) != count+1 {
		t.Fatalf("Merge() = %+v, запросы %+v, записей %d (было %d); want %s с причиной %q без запроса мержа",
			got, f.gh.merges, len(events(t, f)), count, store.StageUnsuccessful, want)
	}
}

// TestTheServiceCompletesTheAttemptTheCoordinatorFinishedByHandAndIssuesTheDependent covers the
// night case of issue #251 at the level of the service: the attempt of issue 21 waits for the
// owner after the limit of the reworks, and the dependent issue 22 carries the label and waits
// for the result of 21 — «предшественник #21 закрыт, но результат не подтверждён». The
// coordinator merges the pull request of 21 by hand and closes its issue. The next round
// completes the attempt of 21 as done by the records of GitHub — the question closes, the labels
// of status leave the issue —, and the round after that reserves 22 at the free slot on the same
// label: nobody puts the label again.
func TestTheServiceCompletesTheAttemptTheCoordinatorFinishedByHandAndIssuesTheDependent(t *testing.T) {
	s, many := handedFixture(t, 2, 22)
	ctx := context.Background()
	f := s.fixture
	// Issue 21: the service exhausted the reworks and waits for the owner; its pull request stands open.
	reserved, err := s.st.Reserve(ctx, many.issue(21), 2)
	if err != nil {
		t.Fatalf("Reserve(21) error = %v", err)
	}
	if err := s.st.SavePullRequest(ctx, store.PullRequest{AttemptID: reserved.Attempt.ID, Number: 31, Repo: repo,
		HeadBranch: "feature/21-issue", BaseBranch: base, HeadSHA: headA, BaseSHA: baseHead, URL: prURL}); err != nil {
		t.Fatalf("SavePullRequest(31) error = %v", err)
	}
	const cause = "исчерпан предел доработок: 1 из 1"
	if _, err := s.st.SetStage(ctx, reserved.Attempt.ID, store.StageNeedsHuman, cause, headA, 0, ""); err != nil {
		t.Fatalf("SetStage(needs-human) error = %v", err)
	}
	open, _, err := s.st.WaitForDecision(ctx, store.Notice{RepoID: "R_kgDOB", AttemptID: reserved.Attempt.ID,
		Kind: ExceptionKind, Object: "issue #21", Version: headA, Reason: cause, Question: "Продолжить или прекратить?",
		Options:  []store.Option{{Action: notice.ActionApprove, Title: "продолжить"}, {Action: notice.ActionReject, Title: "прекратить"}},
		Number: 21, Discussion: "https://github.com/example/tp/issues/21", PolicyVersion: "policy-21"})
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	if err := s.st.ReleaseSlot(ctx, reserved.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot(21) error = %v", err)
	}
	many.issues[21] = many.issue(21)
	many.pulls[21] = github.PullRequest{Number: 31, State: "open", HeadBranch: "feature/21-issue",
		BaseBranch: base, HeadSHA: headA, BaseSHA: baseHead, URL: prURL}
	many.blockers = map[int][]github.Issue{22: {closedIssue(21)}}
	task21 := reserved.Task.ID

	// The dependent waits: 21 is closed in GitHub, but its result is not confirmed.
	first := s.round()
	if wait := polled(t, first, 22); wait.State != queue.OutcomeBlocked || !strings.Contains(wait.Reason,
		"предшественник #21 закрыт, но результат не подтверждён: попытка в стадии needs-human") {
		t.Fatalf("issue 22 = %+v; want заблокирована неподтверждённым предшественником #21", wait)
	}

	// The coordinator merged PR #31 by hand and closed #21 as completed.
	closed := many.issue(21)
	closed.State, closed.StateReason = "closed", github.IssueCompleted
	many.issues[21] = closed
	merged := many.pulls[21]
	merged.State, merged.Merged, merged.MergeSHA = "closed", true, "dddd0000"
	many.pulls[21] = merged
	many.events[21] = []github.Event{{ID: "CE_9", Kind: github.EventClosed, Actor: "MinistrBob", At: time.Now()}}
	second := s.round()
	if got := stepOfTask(t, second, task21); got.Error != "" || got.Held || got.Stage != store.StageDone ||
		!strings.HasPrefix(got.Reason, CompletedByCoordinator+":") {
		t.Fatalf("шаг issue 21 = %+v; want %s по завершении координатором", got, store.StageDone)
	}
	if wait := polled(t, second, 22); wait.State != queue.OutcomeBlocked {
		t.Errorf("issue 22 в раунде завершения = %+v; want ещё заблокирована: опрос идёт до шагов", wait)
	}
	_, done := s.attemptOfIssue(t, 21)
	if done.MergeSHA != "dddd0000" {
		t.Errorf("попытка issue 21 = %+v; want коммит мержа dddd0000", done)
	}
	if confirmed, err := s.st.Confirmed(ctx, task21); err != nil || !confirmed {
		t.Errorf("Confirmed(21) = %t, %v; want true: предшественник считается выполненным", confirmed, err)
	}
	if left, err := s.st.AttemptNotices(ctx, done.ID, store.NoticeOpen); err != nil || len(left) != 0 {
		t.Errorf("открытые обращения issue 21 = %+v, %v; want ни одного: обращение %d закрыто", left, err, open.ID)
	}
	if !slices.Contains(f.gh.unlabeled, 21) || !slices.Contains(f.gh.removed, store.LabelNeedsHuman) ||
		!slices.Contains(f.gh.removed, queue.DefaultLabel) {
		t.Errorf("снятия с issue %v, метки %+v; want метки статуса сняты с issue 21", f.gh.unlabeled, f.gh.removed)
	}
	if written := entries(t, s, done); written[len(written)-1].Stage != store.StageDone {
		t.Errorf("журнал issue 21 = %+v; want последняя запись %s", written, store.StageDone)
	}

	// The next round issues the dependent on the same label: the slot is free, nobody labelled again.
	third := s.round()
	if issued := polled(t, third, 22); issued.State != queue.OutcomeReserved || issued.Slot == nil {
		t.Fatalf("issue 22 после подтверждения = %+v; want зарезервирована в свободный слот без перестановки метки", issued)
	}
	if working := s.workingFor(t, 22); len(working) != 1 || working[0].State != store.CallActive ||
		working[0].Role != "developer" {
		t.Errorf("работающие вызовы issue 22 = %+v; want один активный вызов developer", working)
	}
	if again := stepOfTask(t, third, task21); again.Error != "" || again.Stage != store.StageDone {
		t.Errorf("шаг issue 22-го раунда по issue 21 = %+v; want сохранённое %s", again, store.StageDone)
	}
	if !slices.Equal(many.labeled, []int{22}) || len(f.gh.merges) != 0 {
		t.Errorf("issue с меткой %v, запросы мержа %+v; want метка не переставлялась и служба не сливала",
			many.labeled, f.gh.merges)
	}
}
