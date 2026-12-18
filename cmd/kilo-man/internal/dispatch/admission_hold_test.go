package dispatch

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// newBase is the commit the working branch moved to while the pull request was checked.
const newBase = "eeee000000000000000000000000000000000000"

// openNoticeOf returns the one open notice of the kind of the attempt, or fails: a notice of
// another kind — an approval that was answered — may stand resolved beside it.
func openNoticeOf(t *testing.T, f *fixture, kind string) store.Notice {
	t.Helper()
	var found []store.Notice
	for _, n := range noticesOf(t, f) {
		if n.State == store.NoticeOpen {
			found = append(found, n)
		}
	}
	if len(found) != 1 || found[0].Kind != kind {
		t.Fatalf("открытые обращения = %+v; want одно открытое обращения вида %s", found, kind)
	}
	return found[0]
}

// mergedOrClosing reports whether the merge step of the fixture ended right after its one merge
// request: the policy of the fixture waits for the closing of the issue by the owner, so the
// step ends in the wait for the closing or before it.
func mergedOrClosing(got MergeResult) bool {
	return got.Merge == mergeM && (got.Stage == store.StageTargetCI || got.Stage == store.StageClosing ||
		got.Stage == store.StageNeedsHuman || got.Stage == store.StageDone)
}

// TestAMovedBranchWaitsForTheOwnerAndTheAnswerUpdatesItOrEndsTheAttempt covers the hold because
// the working branch moved after the PASS while agent.branch_autoupdate is off — the default:
// the merge step asks the owner — the label, one notice of the kind base-moved with the question
// about the update of the branch, no request of the merge —, and no step updates the branch or
// passes the hold by itself. The approval takes the label off and makes the coordinator update
// the branch: the checks of the new commit start. The refusal ends the attempt without success,
// and the branch is not touched.
func TestAMovedBranchWaitsForTheOwnerAndTheAnswerUpdatesItOrEndsTheAttempt(t *testing.T) {
	for _, answer := range []struct {
		name   string
		action string
	}{
		{name: "update", action: notice.ActionApprove},
		{name: "refuse", action: notice.ActionReject},
	} {
		t.Run(answer.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(true, false)
			f.reviewedOn(headB, commentB, fixedOnB)
			f.gh.branch = newBase
			f.updateTo(head(3))
			if got := f.merge(); got.Stage != store.StageNeedsHuman || got.SHA != headB || len(f.gh.merges) != 0 ||
				len(f.gh.labeled) != 1 || len(f.roles.updates) != 0 {
				t.Fatalf("Merge() = %+v, запросы %+v, метки %+v, обновления %+v; want needs-human на %s без запроса мержа и без "+
					"обновления ветки", got, f.gh.merges, f.gh.labeled, f.roles.updates, headB)
			}
			open := openNoticeOf(t, f, BaseMovedKind)
			if !strings.HasPrefix(open.Reason, "база продвинулась, нужна интеграция и новые проверки: сохранён "+baseHead+
				", текущий HEAD develop "+newBase) ||
				open.Question != "Обновить ветку PR #7, слив develop в "+branch+"?" ||
				open.Object != "PR #7" || open.Discussion != prURL || open.Version != headB {
				t.Fatalf("обращение = %+v; want вопрос об обновлении ветки PR #7", open)
			}
			// No step passes the hold by itself: the attempt stands at the human, nothing is asked.
			if again := f.merge(); again.Stage != store.StageNeedsHuman || len(f.gh.merges) != 0 || len(f.gh.labeled) != 1 ||
				openNoticeOf(t, f, BaseMovedKind).ID != open.ID || len(f.roles.updates) != 0 {
				t.Fatalf("Merge() в ожидании = %+v, запросы %+v; want то же ожидание без повтора и без обновления", again, f.gh.merges)
			}
			if !slices.Contains(f.gh.labels, store.LabelNeedsHuman) {
				t.Errorf("метки issue = %q; want %s", f.gh.labels, store.LabelNeedsHuman)
			}
			f.answered(open, answer.action, headB, "MinistrBob")
			if answer.action == notice.ActionReject {
				if ended := f.step(); ended.Stage != store.StageUnsuccessful || len(f.roles.updates) != 0 ||
					len(f.gh.merges) != 0 {
					t.Fatalf("Step() с отказом = %+v, обновления %+v; want %s без обновления ветки и без мержа", ended,
						f.roles.updates, store.StageUnsuccessful)
				}
			} else if updated := f.step(); updated.Stage != store.StageWaitingPRCI || updated.SHA != head(3) ||
				!reflect.DeepEqual(f.roles.updates, []string{branch + "<-origin/develop"}) {
				t.Fatalf("Step() с ответом = %+v, обновления %+v; want %s на новом коммите %s после одного обновления ветки",
					updated, f.roles.updates, store.StageWaitingPRCI, head(3))
			}
			if len(f.gh.labels) != 0 {
				t.Errorf("метки после ответа = %q; want метка снята шагом, который применил ответ", f.gh.labels)
			}
		})
	}
}

// TestAMovedBaseThatCameBackEndsTheWaitByItself covers the hold that is gone before any answer:
// the working branch is back at the saved commit. The wait ends, the label leaves the issue and
// the attempt returns to the reviewed stage, where the merge step judges anew.
func TestAMovedBaseThatCameBackEndsTheWaitByItself(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.branch = newBase
	f.asksFor(BaseMovedKind)
	f.gh.branch = baseHead
	if freed := f.step(); freed.Stage != store.StageReviewed || !strings.HasPrefix(freed.Reason, "удержание снято: ") {
		t.Fatalf("Step() с вернувшейся базой = %+v; want reviewed: удержание снято", freed)
	}
	if len(f.gh.labels) != 0 {
		t.Errorf("метки = %q; want метка снята вместе с удержанием", f.gh.labels)
	}
	if got := f.merge(); !mergedOrClosing(got) || len(f.gh.merges) != 1 {
		t.Errorf("Merge() = %+v; want мерж без вопроса: удержания больше нет", got)
	}
}

// TestTheEditedCriteriaAreLookedThroughAfterTheAnswerOfTheOwner covers the hold because the body
// of the issue changed after the PASS: the answer «look it through» makes the attempt take the
// edited criteria, and the attempt returns to the checks of its HEAD — the stage before the
// review —, where the reviewer is called anew on the same commit. The PASS of the former review
// does not stand for the new one: it was published in another call. With the new PASS the
// admission finds the criteria it knows and asks GitHub for the merge.
func TestTheEditedCriteriaAreLookedThroughAfterTheAnswerOfTheOwner(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	ctx := context.Background()
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.issue.Body += "\n- [ ] новый критерий"
	calls := len(f.roles.commands)
	_, open := f.asksFor(CriteriaEditedKind)
	if open.Question != "Пересмотреть план и вердикт PR #7 с HEAD "+headB+" по новым критериям issue #11?" {
		t.Fatalf("вопрос = %q; want вопрос о пересмотре плана и вердикта по новым критериям", open.Question)
	}
	f.answered(open, notice.ActionApprove, headB, "MinistrBob")
	if decided := f.step(); decided.Stage != store.StageWaitingPRCI || decided.SHA != headB {
		t.Fatalf("Step() с ответом = %+v; want %s на %s: пересмотр начинается с проверок HEAD", decided, store.StageWaitingPRCI, headB)
	}
	if len(f.gh.labels) != 0 {
		t.Errorf("метки = %q; want метка снята ответом владельца", f.gh.labels)
	}
	if attempt, err := f.st.ActiveAttempt(ctx, f.task.ID); err != nil || attempt.IssueBody != f.gh.issue.Body {
		t.Errorf("тело issue попытки = %q, %v; want отредактированное тело", attempt.IssueBody, err)
	}

	// The next step calls the reviewer anew on the same commit; the PASS published during that
	// call ends the review.
	link := prURL + "#issuecomment-99"
	f.publishComment(link, "IC_99", reviewer, verdictBlock(Pass, headB, fixedOnB), duringCall)
	f.roles.nextOutput = reviewerOutput(verdictBlock(Pass, headB, fixedOnB), link)
	if reviewed := f.step(); reviewed.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want %s после нового ревью", reviewed, store.StageReviewed)
	}
	if roles := f.rolesOfCommands()[calls:]; len(roles) != 1 || roles[0] != "reviewer" {
		t.Errorf("роли новых вызовов = %q; want один новый вызов reviewer по новым критериям", roles)
	}
	if got := f.merge(); !mergedOrClosing(got) || len(f.gh.merges) != 1 {
		t.Errorf("Merge() = %+v; want мерж: допуск нашёл критерии, которые знает", got)
	}
}

// TestTheRefusalOfAHoldOfTheAdmissionEndsTheAttemptWithoutSuccess covers the other answer to the
// notice of a hold: the refusal ends the attempt without success, takes the label off and sends
// no request of the merge.
func TestTheRefusalOfAHoldOfTheAdmissionEndsTheAttemptWithoutSuccess(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.issue.Body += "\n- [ ] новый критерий"
	_, open := f.asksFor(CriteriaEditedKind)
	f.answered(open, notice.ActionReject, headB, "MinistrBob")
	if ended := f.step(); ended.Stage != store.StageUnsuccessful || !strings.Contains(ended.Reason, "прекращено по решению MinistrBob") {
		t.Fatalf("Step() с отказом = %+v; want %s по решению владельца", ended, store.StageUnsuccessful)
	}
	if len(f.gh.labels) != 0 || len(f.gh.merges) != 0 {
		t.Errorf("метки = %q, запросы мержа %+v; want метка снята и ни одного запроса", f.gh.labels, f.gh.merges)
	}
}

// TestTheServiceAndTheMergeCommandAskAlikeAboutAMovedBase covers that the service and the command
// merge ask alike: the dispatcher of the merge step — the way of the command merge — and the
// round of the service come to the same wait, with notices of one kind about one object, with
// the same discussion and the same two decisions, and the label on the issue both times.
func TestTheServiceAndTheMergeCommandAskAlikeAboutAMovedBase(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(true, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.branch = newBase
	_, byCommand := f.asksFor(BaseMovedKind)

	s := serviceFixtureOf(t, autoPolicy, true)
	g := s.fixture
	g.openPull(headA)
	s.round()
	passesTheReview(g, headA, commentA)
	g.gh.branch = newBase
	if got := stepOf(t, s.round()); got.Stage != store.StageNeedsHuman || len(g.gh.merges) != 0 {
		t.Fatalf("шаг службы = %+v; want %s без запроса мержа", got, store.StageNeedsHuman)
	}
	open := noticesOf(t, g)
	if len(open) != 1 || open[0].Kind != byCommand.Kind || open[0].Object != byCommand.Object ||
		open[0].Discussion != byCommand.Discussion || !reflect.DeepEqual(open[0].Options, byCommand.Options) ||
		open[0].Version != headA || !slices.Contains(g.gh.labels, store.LabelNeedsHuman) {
		t.Fatalf("обращение службы = %+v, метки %q; want обращение того же вида и вида, что у команды: %+v", open[0], g.gh.labels, byCommand)
	}
}

// TestTheServiceAsksAboutAHoldAndGoesOnAfterTheAnswer covers the service with a hold that asks
// the owner: the round brings the attempt to the wait with the label and the notice, further
// rounds without an answer change nothing, and the answer of the owner lets the next round go on
// to the merge.
func TestTheServiceAsksAboutAHoldAndGoesOnAfterTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		hold       func(f *fixture)
	}{
		{name: "moved base", kind: BaseMovedKind, hold: func(f *fixture) { f.gh.branch = newBase }},
		{name: "edited criteria", kind: CriteriaEditedKind, hold: func(f *fixture) { f.gh.issue.Body += "\n- [ ] новый критерий" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serviceFixtureOf(t, autoPolicy, true)
			f := s.fixture
			f.openPull(headA)
			s.round()
			passesTheReview(f, headA, commentA)
			// The policy merges by itself after the checks; the hold met by the merge step of the
			// same round asks the owner all the same.
			tc.hold(f)
			got := stepOf(t, s.round())
			open := openNoticeOf(t, f, tc.kind)
			if got.Stage != store.StageNeedsHuman || len(f.gh.merges) != 0 ||
				!slices.Contains(f.gh.labels, store.LabelNeedsHuman) {
				t.Fatalf("шаг = %+v, обращение = %+v, запросы %+v, метки %q; want ожидание человека с обращением %s и меткой",
					got, open, f.gh.merges, f.gh.labels, tc.kind)
			}
			if again := stepOf(t, s.round()); again.Stage != store.StageNeedsHuman || len(f.gh.merges) != 0 ||
				openNoticeOf(t, f, tc.kind).ID != open.ID {
				t.Fatalf("раунд без ответа = %+v; want то же ожидание: удержание не обходится само", again)
			}
			f.gh.discussion = append(f.gh.discussion, answer(open.ID, notice.ActionApprove, headA, "MinistrBob",
				laterThanEveryCall(f)))
			if tc.kind == CriteriaEditedKind {
				// The attempt returns to the checks of its HEAD, and the next round calls the reviewer
				// anew by the edited criteria.
				link := prURL + "#issuecomment-98"
				f.publishComment(link, "IC_98", reviewer, verdictBlock(Pass, headA), duringCall)
				f.roles.nextOutput = reviewerOutput(verdictBlock(Pass, headA), link)
				if back := stepOf(t, s.round()); back.Stage != store.StageWaitingPRCI {
					t.Fatalf("раунд после ответа = %+v; want %s: пересмотр начинается с проверок HEAD",
						back, store.StageWaitingPRCI)
				}
			}
			if tc.kind == BaseMovedKind {
				// The answer «update» makes the coordinator update the branch: the checks of the new
				// commit start, and the reviewer passes it before the merge.
				f.updateTo(head(3))
				if updated := stepOf(t, s.round()); updated.Stage != store.StageWaitingPRCI || updated.SHA != head(3) {
					t.Fatalf("раунд после ответа = %+v; want %s на новом коммите %s", updated, store.StageWaitingPRCI, head(3))
				}
				passedOn(f, head(3), prURL+"#issuecomment-98")
			}
			if decided := stepOf(t, s.round()); decided.Stage != store.StageTargetCI && decided.Stage != store.StageClosing &&
				decided.Stage != store.StageDone || len(f.gh.merges) != 1 {
				t.Fatalf("раунд после ответа = %+v, запросы %+v; want мерж выполнен", decided, f.gh.merges)
			}
			if len(f.gh.labels) != 0 {
				t.Errorf("метки = %q; want метка снята ответом", f.gh.labels)
			}
		})
	}
}
