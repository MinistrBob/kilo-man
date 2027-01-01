package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// heldByAPathOutside keeps the merge of the reviewed attempt of the fixture as the stand kept it
// in issue #170: a file of the pull request lies outside the allowed paths, so the attempt stands
// in the reviewed stage and nothing is asked of the owner.
func (f *fixture) heldByAPathOutside() {
	f.t.Helper()
	f.gh.files = append(f.gh.files, "deploy/Caddyfile")
	if got := f.merge(); got.Stage != store.StageReviewed ||
		!strings.HasPrefix(got.Reason, MergeHeld+": файлы вне разрешённых путей: deploy/Caddyfile") || len(f.gh.merges) != 0 {
		f.t.Fatalf("Merge() = %+v, запросы %+v; want %s с удержанием файлом вне разрешённых путей и без запроса мержа",
			got, f.gh.merges, store.StageReviewed)
	}
}

// pullClosed and issueClosed are the reasons the attempt ends with when the owner closes the pull
// request or the issue of the task by hand: the first names the HEAD GitHub keeps for the closed
// pull request, the second the pull request of the task beside the issue when the service saw one.
func pullClosed(sha string) string {
	return fmt.Sprintf("%s: PR #7 закрыт вне службы и не слит в develop (HEAD %s)", PullClosedOutside, sha)
}

// taskCancelled is the reason the attempt ends with when the owner cancels the task by closing
// its issue as not planned by hand: the attempt ends without success, with the lead of the
// cancellation the panel knows, and names the pull request of the task beside the issue when
// the service saw one — it stays unmerged.
func taskCancelled(pull int) string {
	reason := TaskCancelled + ": issue #11 закрыта как отменённая (not planned) вне службы"
	if pull > 0 {
		reason += "; PR #7 не слит"
	}
	return reason
}

// lastEntry is the last entry of the journal of the attempt of the fixture, absent when the
// journal is empty.
func lastEntry(t *testing.T, f *fixture) (store.Event, bool) {
	t.Helper()
	entries := journal(t, f)
	if len(entries) == 0 {
		return store.Event{}, false
	}
	return entries[len(entries)-1], true
}

// entries lists the entries of the journal of the attempt of the service fixture, none before
// its first entry.
func entries(t *testing.T, s *serviceFixture, attempt store.Attempt) []store.Event {
	t.Helper()
	list, err := s.st.Events(context.Background(), attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Events() error = %v", err)
	}
	return list
}

// TestTheLeadsOfTheReasonsOfAClosingAreTheOnesOfTheTask pins the leads of the reasons to the words
// the task named: the panel reads the source of such an end by them.
func TestTheLeadsOfTheReasonsOfAClosingAreTheOnesOfTheTask(t *testing.T) {
	if PullClosedOutside != "PR закрыт без вливания" || IssueClosedOutside != "issue закрыта вне службы" {
		t.Fatalf("начала причин = %q и %q; want %q и %q", PullClosedOutside, IssueClosedOutside,
			"PR закрыт без вливания", "issue закрыта вне службы")
	}
}

// TestEveryStepBeforeTheMergeEndsTheAttemptOfAPullRequestOrAnIssueClosedOutsideTheService covers
// the decision of the owner for issue #170: a pull request closed by hand without the merge, or
// an issue closed by hand before the result, ends the attempt in every stage before the merge.
// The next step after the closing ends it — whatever it was about to do —, without asking
// anybody: the journal gets one entry that names the pull request or the issue, the open
// question is withdrawn and the label leaves, nothing is issued or merged, and the next steps
// return the saved state. Before the service saw a pull request — developing, waiting for the
// pull request — only the issue can be closed as far as the service knows.
func TestEveryStepBeforeTheMergeEndsTheAttemptOfAPullRequestOrAnIssueClosedOutsideTheService(t *testing.T) {
	stages := []struct {
		name    string
		stage   string
		sha     string
		pull    int
		reworks int // the limit of the reworks the fixture is built with
		prepare func(f *fixture)
	}{
		{
			name: "developing", stage: store.StageDeveloping,
			prepare: func(*fixture) {},
		},
		{
			name: "waiting for the pull request", stage: store.StageWaitingPR,
			prepare: func(f *fixture) { f.step() }, // the developer's call ended without a pull request
		},
		{
			name: "waiting for the checks", stage: store.StageWaitingPRCI, sha: headA, pull: 7,
			prepare: func(f *fixture) {
				f.openPull(headA)
				f.step()
			},
		},
		{
			name: "waiting for a slot", stage: store.StageWaitingReview, sha: headA, pull: 7,
			prepare: func(f *fixture) {
				f.openPull(headA)
				f.step()
				f.setCI(headA) // the checks passed; the only slot belongs to another task
				f.takeSlot()
				f.step()
			},
		},
		{
			name: "reviewing", stage: store.StageReviewing, sha: headA, pull: 7,
			prepare: func(f *fixture) {
				f.openPull(headA)
				f.step()
				f.step() // the checks passed; the reviewer's call ended without a verdict
			},
		},
		{
			name: "rework", stage: store.StageRework, sha: headA, pull: 7,
			prepare: func(f *fixture) {
				f.openPull(headA)
				f.step()
				f.failOn(headA, commentA)
				f.step() // the rework was issued and ended; the HEAD did not move
			},
		},
		{
			name: "reviewed", stage: store.StageReviewed, sha: headB, pull: 7,
			prepare: func(f *fixture) { f.reviewedOn(headB, commentB, fixedOnB) },
		},
		{
			name: "waiting for the approval of the merge", stage: store.StageNeedsHuman, sha: headB, pull: 7,
			prepare: func(f *fixture) {
				f.approvalPolicy(false, false)
				f.reviewedOn(headB, commentB, fixedOnB)
				f.asksFor(PRKind)
			},
		},
		{
			name: "waiting for the decision on the exception", stage: store.StageNeedsHuman, sha: headA, pull: 7, reworks: 1,
			prepare: func(f *fixture) { f.waitsForTheOwner() },
		},
	}
	closings := []struct {
		name   string
		pull   bool
		closed func(f *fixture)
		want   func(sha string, pull int) string
	}{
		{
			name: "pull request closed by hand", pull: true,
			closed: func(f *fixture) { f.gh.pull.State = "closed" },
			want:   func(sha string, _ int) string { return pullClosed(sha) },
		},
		{
			name: "issue closed as not planned",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
			},
			want: func(_ string, pull int) string { return taskCancelled(pull) },
		},
	}
	for _, stage := range stages {
		for _, closing := range closings {
			if closing.pull && stage.pull == 0 {
				continue
			}
			t.Run(stage.name+"/"+closing.name, func(t *testing.T) {
				f := newFixture(t, stage.reworks)
				ctx := context.Background()
				stage.prepare(f)
				f.expectStage(stage.stage, stage.sha, "")
				want := closing.want(stage.sha, stage.pull)
				count, calls := len(journal(t, f)), len(f.roles.commands)

				closing.closed(f)
				got := f.step()
				if got.Stage != store.StageUnsuccessful || got.SHA != stage.sha || got.Reason != want {
					t.Fatalf("Step() = %+v; want %s на %q с причиной %q", got, store.StageUnsuccessful, stage.sha, want)
				}
				if last, ok := lastEntry(t, f); !ok || len(journal(t, f)) != count+1 || last.Stage != store.StageUnsuccessful ||
					last.Reason != want || last.SHA != stage.sha || last.CallID != 0 {
					t.Errorf("журнал = %+v, записей %d (было %d); want одна запись о завершении без успеха с причиной %q",
						last, len(journal(t, f)), count, want)
				}
				// Ничего не выдано и не слито, ни о чём не спрашивают: открытых обращений и метки нет.
				if labels := f.gh.labels; len(f.roles.commands) != calls || len(f.gh.merges) != 0 || len(labels) != 0 {
					t.Errorf("команд %d (было %d), запросы мержа %+v, метки %q; want без новых команд, мержей и меток",
						len(f.roles.commands), calls, f.gh.merges, labels)
				}
				if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 0 {
					t.Errorf("открытые обращения = %+v, %v; want ни одного", open, err)
				}
				// Следующие шаги возвращают сохранённое состояние и ничего не пишут.
				if again := f.step(); again != got || len(journal(t, f)) != count+1 || len(f.roles.commands) != calls {
					t.Errorf("Step() после завершения = %+v, записей %d, команд %d; want сохранённое состояние без записей и команд",
						again, len(journal(t, f)), len(f.roles.commands))
				}
			})
		}
	}
}

// TestTheWaitForAnApprovalEndsByTheClosingBeforeAnyLookAtTheHead covers the remark of the review
// of PR #175: a commit pushed to the branch and the pull request closed by hand before the next
// step. The closing is read before the HEAD, so the attempt does not start a new cycle on the
// commit: it ends without success with the reason about the pull request, the question is
// withdrawn, the label leaves, and the journal gets the entry of the end alone. An issue closed
// by hand while the approval is waited for ends the attempt the same way.
func TestTheWaitForAnApprovalEndsByTheClosingBeforeAnyLookAtTheHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		closed func(f *fixture)
		want   string
	}{
		{
			name:   "pull request closed by hand",
			closed: func(f *fixture) { f.gh.pull.State = "closed" },
			want:   pullClosed(headB),
		},
		{
			name: "pull request closed by hand after a push",
			closed: func(f *fixture) {
				f.gh.pull.State, f.gh.pull.HeadSHA = "closed", head(3)
			},
			want: pullClosed(head(3)),
		},
		{
			name: "issue closed as not planned",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
			},
			want: taskCancelled(7),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(false, false)
			f.reviewedOn(headB, commentB, fixedOnB)
			_, open := f.asksFor(PRKind)
			count, calls := len(events(t, f)), len(f.roles.commands)

			tc.closed(f)
			if ended := f.step(); ended.Stage != store.StageUnsuccessful || ended.SHA != headB || ended.Reason != tc.want {
				t.Fatalf("Step() = %+v; want %s на %s с причиной %q", ended, store.StageUnsuccessful, headB, tc.want)
			}
			if notices := noticesOf(t, f); len(notices) != 1 || notices[0].ID != open.ID || notices[0].State != store.NoticeWithdrawn {
				t.Errorf("обращения = %+v; want обращение %d отозвано", notices, open.ID)
			}
			if len(f.gh.labels) != 0 || len(f.gh.merges) != 0 || len(f.roles.commands) != calls {
				t.Errorf("метки = %q, запросы мержа %+v, команд %d (было %d); want метка снята, ни одного запроса и новых команд нет: нового цикла нет",
					f.gh.labels, f.gh.merges, len(f.roles.commands), calls)
			}
			if entries := events(t, f); len(entries) != count+1 || entries[len(entries)-1].Reason != tc.want {
				t.Errorf("записей %d (было %d), последняя %+v; want одна запись — о завершении", len(entries), count,
					entries[len(entries)-1])
			}
		})
	}
}

// TestAClosingOutsideTheServiceEndsTheAttemptWhileItsCallRuns covers a call the executor of the
// roles was handed over and that still works: the closing ends the attempt at the next step all
// the same. The call is not interrupted — it goes on until it ends by itself —, and no second
// call is issued; the slot stays with the call in the service, as with any call whose stop
// nobody confirmed, until the run that follows the call confirms the stop (the service tests
// cover the slot).
func TestAClosingOutsideTheServiceEndsTheAttemptWhileItsCallRuns(t *testing.T) {
	f := newFixture(t, 0)
	f.roles.handed = true
	ctx := context.Background()
	if running := f.step(); running.Stage != store.StageDeveloping || running.Reason != RoleRunning {
		t.Fatalf("Step() = %+v; want %s с причиной %q", running, store.StageDeveloping, RoleRunning)
	}
	calls, err := f.st.UnconfirmedCalls(ctx)
	if err != nil || len(calls) != 1 {
		t.Fatalf("работающие вызовы = %+v, %v; want один", calls, err)
	}

	f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
	want := taskCancelled(0)
	if ended := f.step(); ended.Stage != store.StageUnsuccessful || ended.Reason != want {
		t.Fatalf("Step() = %+v; want %s с причиной %q", ended, store.StageUnsuccessful, want)
	}
	// Вызов идёт дальше; второй developer не выдавался.
	if running, err := f.st.UnconfirmedCalls(ctx); err != nil || len(running) != 1 || running[0].ID != calls[0].ID ||
		running[0].State != store.CallActive {
		t.Errorf("работающие вызовы = %+v, %v; want прежний вызов %d активен", running, err, calls[0].ID)
	}
	if saved := f.step(); saved.Stage != store.StageUnsuccessful || len(f.roles.commands) != 1 {
		t.Errorf("Step() при работающем вызове = %+v, команд %d; want сохранённое %s и одна команда",
			saved, len(f.roles.commands), store.StageUnsuccessful)
	}

	// Вызов закончился — как его заканчивает собственный прогон исполнителя.
	if err := f.roles.end(calls[0], "ses_developer", ""); err != nil {
		t.Fatalf("end() error = %v", err)
	}
	if running, err := f.st.UnconfirmedCalls(ctx); err != nil || len(running) != 0 {
		t.Errorf("работающие вызовы = %+v, %v; want ни одного", running, err)
	}
	if entries := journal(t, f); len(entries) != 1 || entries[0].Stage != store.StageUnsuccessful {
		t.Errorf("журнал = %+v; want одна запись — о завершении", entries)
	}
}

// TestRecoverEndsTheAttemptOfAClosingBeforeItChecksTheCall covers the check after a restart: a
// process died and left the call of the attempt without a confirmed stop, and the issue was
// closed by hand meanwhile. The closing is read before the check: the attempt ends without
// success without a check of the call and without an entry about an interruption. The call stays
// as it was until a check is asked for, and that check confirms its stop the old way.
func TestRecoverEndsTheAttemptOfAClosingBeforeItChecksTheCall(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	// Погибший процесс успел начать вызов developer; остановка не подтверждена.
	call, err := f.st.StartCall(ctx, f.attempt.ID, runner.RoleDeveloper, "mark-dead")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	call.State, call.Err, call.Session = store.CallUnknown, "остановка процесса и его потомков не подтверждена", "ses_developer"
	if err := f.st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}

	f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
	want := taskCancelled(0)
	ended, err := f.d.Recover(ctx, f.task.ID)
	if err != nil || ended.Stage != store.StageUnsuccessful || ended.Reason != want {
		t.Fatalf("Recover() = %+v, %v; want %s с причиной %q", ended, err, store.StageUnsuccessful, want)
	}
	if len(f.roles.rechecks) != 0 || len(f.roles.commands) != 0 {
		t.Errorf("сверки = %v, команд %d; want ни одной: закрытие прочитано до сверки вызова", f.roles.rechecks,
			len(f.roles.commands))
	}
	if entries := journal(t, f); len(entries) != 1 || entries[0].Stage != store.StageUnsuccessful || entries[0].Kind != "" {
		t.Errorf("журнал = %+v; want одна запись — о завершении, без записи о прерывании", entries)
	}
	if unknown, err := f.st.UnconfirmedCalls(ctx); err != nil || len(unknown) != 1 || unknown[0].ID != call.ID {
		t.Errorf("вызовы без подтверждения = %+v, %v; want прежний вызов %d не тронут сверкой", unknown, err, call.ID)
	}
	// Сверка по требованию подтверждает остановку прежним путём; завершённой попытке нечего сверять.
	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
		t.Errorf("Recheck() после завершения = %v; want %v", err, ErrNoInterruptedCall)
	}
	if unknown, err := f.st.UnconfirmedCalls(ctx); err != nil || len(unknown) != 0 {
		t.Errorf("вызовы без подтверждения = %+v, %v; want ни одного: остановка подтверждена", unknown, err)
	}
}

// TestAClosingIsConcludedFromTheAnswerOfGitHubAlone covers what is no closing: GitHub that does
// not answer about the pull request or the issue proves nothing — the step goes on as before and
// fails only by its own reads —, and a merged pull request is no closing at all: from the merge
// on, a closed issue is the way of the stages target-ci and closing.
func TestAClosingIsConcludedFromTheAnswerOfGitHubAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		refuse func(f *fixture)
	}{
		// The pull request is closed, but GitHub does not answer about it.
		{name: "pull request unreadable", refuse: func(f *fixture) {
			f.gh.pullErr, f.gh.pull.State = github.ErrUnavailable, "closed"
		}},
		// The issue is closed, but GitHub does not answer about it.
		{name: "issue unreadable", refuse: func(f *fixture) {
			f.gh.issueErr = github.ErrUnauthorized
			f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.openPull(headA)
			f.step()
			// The checks are still running: the step reads the checks alone and needs neither answer.
			f.setCI(headA, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
			count := len(events(t, f))

			tc.refuse(f)
			if got := f.step(); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
				t.Fatalf("Step() = %+v; want %s на %s: шаг идёт своим чередом", got, store.StageWaitingPRCI, headA)
			}
			if entries := events(t, f); len(entries) > count && entries[len(entries)-1].Stage == store.StageUnsuccessful {
				t.Errorf("журнал = %+v; want без записи о завершении", entries)
			}
		})
	}

	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.pull.State, f.gh.pull.Merged, f.gh.pull.MergeSHA = "closed", true, mergeM
	f.gh.closed("MinistrBob", github.IssueCompleted, time.Now())
	count := len(events(t, f))
	if got := f.step(); got.Stage != store.StageReviewed || got.SHA != headB || len(events(t, f)) != count {
		t.Errorf("Step() при слитом PR и закрытой issue = %+v, записей %d (было %d); want сохранённое %s: после мержа закрытая issue — путь стадий мержа",
			got, len(events(t, f)), count, store.StageReviewed)
	}
}

// TestTheMergeStepEndsTheAttemptOfAPullRequestOrAnIssueClosedOutsideTheService covers the case of
// the stand of issue #170 for the merge command, which reads no step: the review passed and the
// merge is held, and the owner gives the task up by closing its pull request or its issue by
// hand. The merge step ends the attempt without success — by human.exception or without a policy
// alike, nobody is asked: no label and no notice — with a reason that names the pull request or
// the issue; the journal gets the entry, nothing is merged, and the next steps return the saved
// state.
func TestTheMergeStepEndsTheAttemptOfAPullRequestOrAnIssueClosedOutsideTheService(t *testing.T) {
	closings := []struct {
		name   string
		closed func(f *fixture)
		want   string
	}{
		{
			name:   "pull request closed by hand",
			closed: func(f *fixture) { f.gh.pull.State = "closed" },
			want:   pullClosed(headB),
		},
		{
			name: "issue closed as not planned",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
			},
			want: taskCancelled(7),
		},
		{
			name: "issue closed as completed",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueCompleted, time.Now())
			},
			want: IssueClosedOutside + ": issue #11 закрыта как выполненная (completed) без результата службы; PR #7 не слит",
		},
	}
	policies := []struct {
		name string
		set  func(f *fixture)
	}{
		{name: "without a policy", set: func(*fixture) {}},
		{name: "with human.exception on", set: func(f *fixture) { f.withPolicy(true) }},
	}
	for _, policy := range policies {
		for _, closing := range closings {
			t.Run(policy.name+"/"+closing.name, func(t *testing.T) {
				f := newFixture(t, 0)
				policy.set(f)
				f.reviewedOn(headB, commentB, fixedOnB)
				f.heldByAPathOutside()
				count, calls := len(events(t, f)), len(f.roles.commands)
				closing.closed(f)
				got := f.merge()
				if got.Stage != store.StageUnsuccessful || got.SHA != headB || got.Merge != "" || got.Reason != closing.want ||
					got.Admission != nil || len(f.gh.merges) != 0 {
					t.Fatalf("Merge() = %+v, запросы %+v; want %s на %s с причиной %q и без запроса мержа",
						got, f.gh.merges, store.StageUnsuccessful, headB, closing.want)
				}
				if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageUnsuccessful ||
					last.Reason != closing.want || last.SHA != headB || last.CallID != 0 {
					t.Errorf("журнал = %+v, записей %d (было %d); want одна запись о завершении без успеха с причиной %q",
						last, len(events(t, f)), count, closing.want)
				}
				// Никого не спрашивают: метки на issue не было, обращения не создавалось.
				if labels, notices := f.gh.labeled, noticesOf(t, f); len(labels) != 0 || len(f.gh.labels) != 0 || len(notices) != 0 {
					t.Errorf("метки %+v %q, обращения %+v; want без метки и без обращения", labels, f.gh.labels, notices)
				}
				// Следующие шаги возвращают сохранённое состояние и ничего не выдают.
				if again, step := f.merge(), f.step(); again.Stage != store.StageUnsuccessful || step != again.Result ||
					len(events(t, f)) != count+1 || len(f.roles.commands) != calls {
					t.Errorf("после завершения Merge() = %+v, Step() = %+v, записей %d, вызовов %d; want сохранённое состояние без новых записей и вызовов",
						again, step, len(events(t, f)), len(f.roles.commands))
				}
			})
		}
	}

	// Закрытый PR — не новый цикл: HEAD, отправленный до закрытия, не начинает проверок.
	t.Run("a closed pull request with a moved HEAD", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.heldByAPathOutside()
		f.gh.pull.State, f.gh.pull.HeadSHA = "closed", head(3)
		if got := f.merge(); got.Stage != store.StageUnsuccessful || got.SHA != headB || got.Reason != pullClosed(head(3)) {
			t.Errorf("Merge() = %+v; want %s на %s с причиной %q", got, store.StageUnsuccessful, headB, pullClosed(head(3)))
		}
	})
}

// TestTheServiceEndsTheAttemptOfAClosedPullRequestOrIssueInEveryStageBeforeTheMerge covers the
// decision of the owner for issue #170 for the service: whatever stage before the merge the round
// brought the task to — developing, waiting for the pull request, for the checks, for a slot,
// reviewing, rework, reviewed, waiting for the approval of the merge or for the decision on an
// exception —, the round after the owner closed the pull request or the issue by hand ends the
// attempt without success with the reason that names what was closed. The journal gets one
// entry, the label leaves, nothing is issued or merged, and the later rounds return the saved
// state. Another task of the fixture is not touched.
func TestTheServiceEndsTheAttemptOfAClosedPullRequestOrIssueInEveryStageBeforeTheMerge(t *testing.T) {
	failTheReview := func(s *serviceFixture) {
		s.t.Helper()
		fail := verdictBlock(Fail, headA, remarkScenario)
		s.fixture.publishComment(commentA, "IC_AAAA", reviewer, fail, duringCall)
		s.roles.nextOutput = reviewerOutput(fail, commentA)
	}
	stages := []struct {
		name  string
		stage string
		sha   string
		pull  int
		other bool // another task of the fixture holds a slot with a running call
		lead  func(t *testing.T) (*serviceFixture, store.Attempt)
	}{
		{
			name: "developing", stage: store.StageDeveloping,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				s := serviceFixtureOf(t, autoPolicy, true)
				return s, s.attempt
			},
		},
		{
			name: "waiting for the pull request", stage: store.StageWaitingPR,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				s := serviceFixtureOf(t, autoPolicy, true)
				if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPR {
					t.Fatalf("шаг = %+v; want %s после выдачи без PR", got, store.StageWaitingPR)
				}
				return s, s.attempt
			},
		},
		{
			name: "waiting for the checks", stage: store.StageWaitingPRCI, sha: headA, pull: 7,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				s := serviceFixtureOf(t, autoPolicy, true)
				s.fixture.openPull(headA)
				if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
					t.Fatalf("шаг = %+v; want %s на %s после первой выдачи", got, store.StageWaitingPRCI, headA)
				}
				return s, s.attempt
			},
		},
		{
			name: "waiting for a slot", stage: store.StageWaitingReview, sha: headA, pull: 7, other: true,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				s, attempt := reviewedWithoutAVerdict(t, 1)
				s.runningReview(t, 1)
				if got := stepOfTask(t, s.round(), attempt.TaskID); got.Error != "" || got.Stage != store.StageWaitingReview {
					t.Fatalf("шаг = %+v; want %s при занятом слоте", got, store.StageWaitingReview)
				}
				return s, attempt
			},
		},
		{
			name: "reviewing", stage: store.StageReviewing, sha: headA, pull: 7,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) { return reviewedWithoutAVerdict(t, 2) },
		},
		{
			name: "rework", stage: store.StageRework, sha: headA, pull: 7,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				s := serviceFixtureOf(t, autoPolicy, true)
				s.fixture.openPull(headA)
				s.round()
				failTheReview(s)
				if got := stepOf(t, s.round()); got.Stage != store.StageRework {
					t.Fatalf("шаг = %+v; want %s после FAIL reviewer", got, store.StageRework)
				}
				if got := stepOf(t, s.round()); got.Stage != store.StageRework || !strings.Contains(got.Reason, "не изменился") {
					t.Fatalf("шаг = %+v; want %s после выдачи доработки без нового HEAD", got, store.StageRework)
				}
				return s, s.attempt
			},
		},
		{
			name: "reviewed", stage: store.StageReviewed, sha: headA, pull: 7,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				s := serviceFixtureOf(t, autoPolicy, true)
				s.fixture.openPull(headA)
				s.round()
				passesTheReview(s.fixture, headA, commentA)
				s.fixture.gh.files = append(s.fixture.gh.files, "deploy/Caddyfile")
				if got := stepOf(t, s.round()); got.Stage != store.StageReviewed || !strings.HasPrefix(got.Reason,
					MergeHeld+": файлы вне разрешённых путей: deploy/Caddyfile") {
					t.Fatalf("шаг = %+v; want %s с удержанием файлом вне разрешённых путей", got, store.StageReviewed)
				}
				return s, s.attempt
			},
		},
		{
			name: "waiting for the approval of the merge", stage: store.StageNeedsHuman, sha: headA, pull: 7,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				// Политика по умолчанию: мерж ждёт одобрения владельца.
				s := serviceFixtureOf(t, nil, true)
				s.fixture.openPull(headA)
				s.round()
				passesTheReview(s.fixture, headA, commentA)
				if got := stepOf(t, s.round()); got.Stage != store.StageNeedsHuman {
					t.Fatalf("шаг = %+v; want %s: ожидание одобрения мержа", got, store.StageNeedsHuman)
				}
				return s, s.attempt
			},
		},
		{
			name: "waiting for the decision on the exception", stage: store.StageNeedsHuman, sha: headA, pull: 7,
			lead: func(t *testing.T) (*serviceFixture, store.Attempt) {
				// Одна доработка на задачу: FAIL, доработка без нового HEAD — предел исчерпан.
				s := serviceFixtureOf(t, autoPolicy, true)
				s.cfg.Reworks = 1
				s.svc = s.serveWith(s.gh, s.roles)
				s.fixture.openPull(headA)
				s.round()
				failTheReview(s)
				s.round()
				s.round()
				if got := stepOf(t, s.round()); got.Stage != store.StageNeedsHuman ||
					!strings.Contains(got.Reason, "исчерпан предел доработок") {
					t.Fatalf("шаг = %+v; want %s с причиной об исчерпании доработок", got, store.StageNeedsHuman)
				}
				return s, s.attempt
			},
		},
	}
	closings := []struct {
		name   string
		pull   bool
		closed func(f *fixture)
		want   func(sha string, pull int) string
	}{
		{
			name: "pull request closed by hand", pull: true,
			closed: func(f *fixture) { f.gh.pull.State = "closed" },
			want:   func(sha string, _ int) string { return pullClosed(sha) },
		},
		{
			name: "issue closed as not planned",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
			},
			want: func(_ string, pull int) string { return taskCancelled(pull) },
		},
	}
	for _, stage := range stages {
		for _, closing := range closings {
			if closing.pull && stage.pull == 0 {
				continue
			}
			t.Run(stage.name+"/"+closing.name, func(t *testing.T) {
				s, attempt := stage.lead(t)
				f := s.fixture
				ctx := context.Background()
				task := attempt.TaskID
				step := func(round RoundReport) TaskStep {
					t.Helper()
					got := stepOfTask(t, round, task)
					if got.Error != "" || got.Held {
						t.Fatalf("шаг = %+v; want шаг без ошибки и без чужого права", got)
					}
					return got
				}
				saved, err := s.st.Attempt(ctx, attempt.ID)
				if err != nil || saved.Stage != stage.stage || saved.SHA != stage.sha {
					t.Fatalf("попытка = %+v, %v; want %s на %q", saved, err, stage.stage, stage.sha)
				}
				count, calls := len(entries(t, s, attempt)), len(f.roles.commands)

				// Владелец закрыл PR или issue вручную: следующий раунд завершает попытку.
				want := closing.want(stage.sha, stage.pull)
				closing.closed(f)
				got := step(s.round())
				if got.Stage != store.StageUnsuccessful || got.SHA != stage.sha || got.Reason != want {
					t.Fatalf("шаг = %+v; want %s на %q с причиной %q", got, store.StageUnsuccessful, stage.sha, want)
				}
				written := entries(t, s, attempt)
				if len(written) != count+1 {
					t.Fatalf("журнал = %d записей (было %d); want одна запись о завершении", len(written), count)
				}
				if last := written[len(written)-1]; last.Stage != store.StageUnsuccessful || last.Reason != want ||
					last.SHA != stage.sha || last.CallID != 0 {
					t.Errorf("последняя запись журнала = %+v; want %s с причиной %q", last, store.StageUnsuccessful, want)
				}
				if len(f.roles.commands) != calls || len(f.gh.merges) != 0 || len(f.gh.labels) != 0 {
					t.Errorf("команд %d (было %d), запросы мержа %+v, метки %q; want без новых команд, мержей и меток",
						len(f.roles.commands), calls, f.gh.merges, f.gh.labels)
				}
				if open, err := s.st.AttemptNotices(ctx, attempt.ID, store.NoticeOpen); err != nil || len(open) != 0 {
					t.Errorf("открытые обращения = %+v, %v; want ни одного", open, err)
				}
				// Последующие раунды возвращают сохранённое состояние и ничего не выдают.
				for i := 0; i < 2; i++ {
					if again := step(s.round()); again.Stage != store.StageUnsuccessful || again.Reason != want {
						t.Errorf("раунд после завершения = %+v; want сохранённое %s", again, store.StageUnsuccessful)
					}
				}
				if len(entries(t, s, attempt)) != count+1 || len(f.roles.commands) != calls || len(f.gh.merges) != 0 {
					t.Errorf("после завершения записей %d, команд %d (было %d), запросов мержа %d; want без новых",
						len(entries(t, s, attempt)), len(f.roles.commands), calls, len(f.gh.merges))
				}
				// Другая задача стенда не тронута: её вызов идёт.
				if stage.other {
					tasks, err := s.st.Tasks(ctx)
					if err != nil || len(tasks) != 2 {
						t.Fatalf("Tasks() = %+v, %v; want две задачи", tasks, err)
					}
					for _, other := range tasks {
						if other.ID == task {
							continue
						}
						untouched, err := s.st.ActiveAttempt(ctx, other.ID)
						if err != nil || untouched.Stage != store.StageReviewing {
							t.Errorf("попытка другой задачи = %+v, %v; want %s", untouched, err, store.StageReviewing)
						}
					}
				}
			})
		}
	}
}

// TestTheServiceEndsTheAttemptOfAClosedIssueWhileItsHandedOverCallRuns covers the stand, where
// calls are handed over to the executor: the developer works on the task and the owner closes
// its issue by hand. The next round ends the attempt; the call goes on and keeps its slot until
// it ends, the run that follows it gives the slot back, and no later round issues anything.
func TestTheServiceEndsTheAttemptOfAClosedIssueWhileItsHandedOverCallRuns(t *testing.T) {
	s, many := handedFixture(t, 3, 11)
	first := s.round()
	task, attempt := s.attemptOfIssue(t, 11)
	if step := stepOfTask(t, first, task.ID); step.Error != "" || step.Stage != store.StageDeveloping ||
		step.Reason != RoleRunning {
		t.Fatalf("шаг = %+v; want %s с причиной %q", step, store.StageDeveloping, RoleRunning)
	}
	running := s.runningCalls(t)
	if len(running) != 1 {
		t.Fatalf("работающие вызовы = %+v; want один", running)
	}

	closed := many.issues[11]
	closed.State, closed.StateReason = "closed", github.IssueNotPlanned
	many.issues[11] = closed
	want := taskCancelled(0)
	ended := stepOfTask(t, s.round(), task.ID)
	if ended.Error != "" || ended.Stage != store.StageUnsuccessful || ended.Reason != want {
		t.Fatalf("шаг = %+v; want %s с причиной %q", ended, store.StageUnsuccessful, want)
	}
	// Вызов идёт дальше и держит слот; второй developer не выдавался.
	if calls := s.runningCalls(t); len(calls) != 1 || calls[0].ID != running[0].ID || calls[0].State != store.CallActive {
		t.Errorf("работающие вызовы = %+v; want прежний вызов %d активен", calls, running[0].ID)
	}
	if !slotHeld(t, s, task.ID) || len(s.roles.commands) != 1 {
		t.Errorf("слот занят %t, команд %d; want слот при вызове и одна команда", slotHeld(t, s, task.ID), len(s.roles.commands))
	}

	// Прогон исполнителя закончил вызов: слот свободен, а попытка остаётся завершённой.
	if err := s.roles.end(running[0], "ses_developer", ""); err != nil {
		t.Fatalf("end() error = %v", err)
	}
	if slotHeld(t, s, task.ID) {
		t.Error("слот занят после конца вызова; want свободен")
	}
	again := stepOfTask(t, s.round(), task.ID)
	if again.Error != "" || again.Stage != store.StageUnsuccessful || again.Reason != want || len(s.roles.commands) != 1 {
		t.Errorf("шаг после конца вызова = %+v, команд %d; want сохранённое %s без новых команд",
			again, len(s.roles.commands), store.StageUnsuccessful)
	}
	if written := entries(t, s, attempt); len(written) != 1 || written[0].Stage != store.StageUnsuccessful ||
		written[0].Reason != want {
		t.Errorf("журнал = %+v; want одна запись %s с причиной %q", written, store.StageUnsuccessful, want)
	}
}

// TestTheServiceEndsTheAttemptOfAClosedIssueWhenItTakesTheRightOverFromADeadProcess covers the
// start after a restart: a process died with its right to the step not freed and left the call of
// the attempt without a confirmed stop, and the issue was closed by hand meanwhile. The round
// that takes the right over reads the closing before it checks the call: the attempt ends without
// success, nothing is checked, repeated or written about an interruption, and the slot stays
// with the unconfirmed call until a check confirms its stop.
func TestTheServiceEndsTheAttemptOfAClosedIssueWhenItTakesTheRightOverFromADeadProcess(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	ctx := context.Background()
	attempt := s.attempt
	call, err := s.st.StartCall(ctx, attempt.ID, runner.RoleDeveloper, "mark-dead")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	call.State, call.Err, call.Session = store.CallUnknown, "остановка процесса и его потомков не подтверждена", "ses_developer"
	if err := s.st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	// Право погибшего процесса истекает к следующему раунду.
	clock := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	s.st.Now = func() time.Time { return clock }
	former, _, err := s.st.TakeStep(ctx, attempt.ID, "dead-service", time.Minute)
	if err != nil {
		t.Fatalf("TakeStep() error = %v", err)
	}
	clock = former.ExpiresAt

	f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
	want := taskCancelled(0)
	if got := stepOf(t, s.round()); got.Stage != store.StageUnsuccessful || got.Reason != want {
		t.Fatalf("шаг = %+v; want %s с причиной %q", got, store.StageUnsuccessful, want)
	}
	if len(f.roles.rechecks) != 0 || len(f.roles.commands) != 0 {
		t.Errorf("сверки = %v, команд %d; want ни одной: закрытие прочитано до сверки вызова", f.roles.rechecks,
			len(f.roles.commands))
	}
	if written := entries(t, s, attempt); len(written) != 1 || written[0].Stage != store.StageUnsuccessful {
		t.Errorf("журнал = %+v; want одна запись — о завершении, без записи о прерывании", written)
	}
	if !slotHeld(t, s, attempt.TaskID) {
		t.Error("слот свободен при вызове, остановка которого не подтверждена; want занят")
	}
	if hold, err := s.st.StepHold(ctx, attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("StepHold() = %+v, %v; want %v: право свободно после раунда", hold, err, store.ErrNotFound)
	}
	if again := stepOf(t, s.round()); again.Stage != store.StageUnsuccessful || again.Reason != want {
		t.Errorf("раунд после завершения = %+v; want сохранённое %s", again, store.StageUnsuccessful)
	}
}
