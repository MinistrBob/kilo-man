package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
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

// TestTheMergeStepEndsTheAttemptOfAPullRequestOrAnIssueClosedOutsideTheService covers the case
// of the stand of issue #170: the review passed and the merge is held, and the owner gives the
// task up by closing its pull request or its issue by hand. The next merge step ends the attempt
// without success — by human.exception or without a policy alike, nobody is asked: no label and
// no notice — with a reason that names the pull request or the issue; the journal gets the
// entry, nothing is merged, and the next steps return the saved state.
func TestTheMergeStepEndsTheAttemptOfAPullRequestOrAnIssueClosedOutsideTheService(t *testing.T) {
	closings := []struct {
		name   string
		closed func(f *fixture)
		want   string
	}{
		{
			name:   "pull request closed by hand",
			closed: func(f *fixture) { f.gh.pull.State = "closed" },
			want:   PullClosedOutside + ": PR #7 закрыт вне службы и не слит в develop (HEAD " + headB + ")",
		},
		{
			name: "issue closed as not planned",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
			},
			want: IssueClosedOutside + ": issue #11 закрыта как отменённая (not planned) без результата службы; PR #7 не слит",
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
		want := PullClosedOutside + ": PR #7 закрыт вне службы и не слит в develop (HEAD " + head(3) + ")"
		if got := f.merge(); got.Stage != store.StageUnsuccessful || got.SHA != headB || got.Reason != want {
			t.Errorf("Merge() = %+v; want %s на %s с причиной %q", got, store.StageUnsuccessful, headB, want)
		}
	})
}

// TestTheWaitForAnApprovalEndsWhenThePullRequestIsClosedByHand covers the wait for the approval
// of the merge (human.pr): the owner closes the pull request instead of answering the question.
// The next step withdraws the question, takes the label off the issue and ends the attempt
// without success with the reason that names the pull request; nothing is merged.
func TestTheWaitForAnApprovalEndsWhenThePullRequestIsClosedByHand(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(false, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	_, open := f.asksFor(PRKind)
	f.gh.pull.State = "closed"
	want := PullClosedOutside + ": PR #7 закрыт вне службы и не слит в develop (HEAD " + headB + ")"
	if ended := f.step(); ended.Stage != store.StageUnsuccessful || ended.SHA != headB || ended.Reason != want {
		t.Fatalf("Step() = %+v; want %s на %s с причиной %q", ended, store.StageUnsuccessful, headB, want)
	}
	if notices := noticesOf(t, f); len(notices) != 1 || notices[0].ID != open.ID || notices[0].State != store.NoticeWithdrawn {
		t.Errorf("обращения = %+v; want обращение %d отозвано", notices, open.ID)
	}
	if len(f.gh.labels) != 0 || len(f.gh.merges) != 0 {
		t.Errorf("метки = %q, запросы мержа %+v; want метка снята и ни одного запроса", f.gh.labels, f.gh.merges)
	}
}

// TestTheServiceEndsTheAttemptWhenTheOwnerClosesThePullRequestOrTheIssue covers the case of the
// stand of issue #170 for the service: the round brought the task through the review, the merge
// is held by a file outside the allowed paths, and the attempt stands in the reviewed stage —
// the panel shows the task among the active ones. The owner closes the pull request or the issue
// by hand: the next round ends the attempt without success with the reason that names what was
// closed, the journal gets the entry, the right to the step and the slot are free, and the later
// rounds neither call a role nor ask GitHub for the merge.
func TestTheServiceEndsTheAttemptWhenTheOwnerClosesThePullRequestOrTheIssue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		closed func(f *fixture)
		want   string
	}{
		{
			name:   "pull request closed by hand",
			closed: func(f *fixture) { f.gh.pull.State = "closed" },
			want:   PullClosedOutside + ": PR #7 закрыт вне службы и не слит в develop (HEAD " + headA + ")",
		},
		{
			name: "issue closed as not planned",
			closed: func(f *fixture) {
				f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now())
			},
			want: IssueClosedOutside + ": issue #11 закрыта как отменённая (not planned) без результата службы; PR #7 не слит",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serviceFixtureOf(t, autoPolicy, true)
			f := s.fixture
			ctx := context.Background()
			f.openPull(headA)
			s.round()
			passesTheReview(f, headA, commentA)
			f.gh.files = append(f.gh.files, "deploy/Caddyfile")
			if got := stepOf(t, s.round()); got.Stage != store.StageReviewed ||
				!strings.HasPrefix(got.Reason, MergeHeld+": файлы вне разрешённых путей: deploy/Caddyfile") || len(f.gh.merges) != 0 {
				t.Fatalf("шаг = %+v, запросы %+v; want %s с удержанием файлом вне разрешённых путей и без запроса мержа",
					got, f.gh.merges, store.StageReviewed)
			}
			task, attempt := s.taskOf()
			entries, err := s.st.Events(ctx, attempt.ID)
			if err != nil {
				t.Fatalf("Events() error = %v", err)
			}
			count, calls := len(entries), len(f.roles.commands)

			// Владелец закрыл PR или issue вручную: следующий раунд завершает попытку.
			tc.closed(f)
			if got := stepOf(t, s.round()); got.Stage != store.StageUnsuccessful || got.SHA != headA || got.Reason != tc.want {
				t.Fatalf("шаг = %+v; want %s на %s с причиной %q", got, store.StageUnsuccessful, headA, tc.want)
			}
			if entries, err = s.st.Events(ctx, attempt.ID); err != nil || len(entries) != count+1 {
				t.Fatalf("журнал = %d записей (было %d), %v; want одна запись о завершении", len(entries), count, err)
			}
			if last := entries[len(entries)-1]; last.Stage != store.StageUnsuccessful || last.Reason != tc.want || last.SHA != headA {
				t.Errorf("последняя запись журнала = %+v; want %s с причиной %q", last, store.StageUnsuccessful, tc.want)
			}
			// Ничего не слито, никого не спрашивают: метки на issue не было.
			if len(f.gh.merges) != 0 || len(f.gh.labeled) != 0 || len(f.gh.labels) != 0 {
				t.Errorf("запросы мержа %+v, метки %+v %q; want ни одного запроса и ни одной метки",
					f.gh.merges, f.gh.labeled, f.gh.labels)
			}
			// Право на шаг и слот свободны.
			if hold, err := s.st.StepHold(ctx, attempt.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("StepHold() = %+v, %v; want %v: право свободно", hold, err, store.ErrNotFound)
			}
			if slotHeld(t, s, task.ID) {
				t.Error("слот занят после завершения попытки; want свободен")
			}
			// Последующие раунды возвращают сохранённое состояние и ничего не выдают.
			for i := 0; i < 2; i++ {
				if again := stepOf(t, s.round()); again.Stage != store.StageUnsuccessful || again.Reason != tc.want {
					t.Errorf("раунд после завершения = %+v; want сохранённое %s", again, store.StageUnsuccessful)
				}
			}
			if len(f.roles.commands) != calls || len(f.gh.merges) != 0 {
				t.Errorf("после завершения вызовов %d (было %d), запросов мержа %d; want без новых",
					len(f.roles.commands), calls, len(f.gh.merges))
			}
		})
	}
}
