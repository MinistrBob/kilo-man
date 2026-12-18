package dispatch

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// fixedOnC is the item of the second round that resolves the remark of the first one on the
// third commit with a checkable evidence.
var fixedOnC = commentA + "#1 | FIXED | тест TestSecond проходит на " + head(3)

// TestTheEvidenceOfTheFormerCommitDoesNotCoverTheNewOne covers the fifth criterion: after a new
// commit the PASS of the reviewer on the former commit, with the resolved remark, covers nothing
// on the new one. The merge is held until the reviewer confirms the outcome of the remark on the
// new commit itself.
func TestTheEvidenceOfTheFormerCommitDoesNotCoverTheNewOne(t *testing.T) {
	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.openPull(head(3))
	if moved := f.merge().Result; moved.Stage != store.StageWaitingPRCI || moved.SHA != head(3) {
		t.Fatalf("Merge() после нового коммита = %+v; want новый цикл на %s", moved, head(3))
	}
	// PASS на C без исхода пункта: FIXED подтверждён на B, а не на C.
	if reviewed := f.verdictOn(head(3), commentC, verdictBlock(Pass, head(3))); reviewed.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want reviewed на %s", reviewed, head(3))
	}
	got := f.merge()
	if got.Stage != store.StageReviewed || !strings.HasPrefix(got.Reason, MergeHeld+": FIXED по пункту "+commentA+
		"#1 подтверждён reviewer на "+headB+", текущий HEAD "+head(3)+": новый коммит требует новых свидетельств") ||
		len(got.Admission.Reasons) != 1 || len(f.gh.merges) != 0 {
		t.Errorf("Merge() на C = %+v; want удержан: свидетельство B не действует на C", got)
	}
}

// approvalPolicy gives the fixture the policy of a registered project. By the flag human.pr the
// merge waits for the approval of the owner unless autoMerge says the coordinator merges by
// itself; by human.protected a change of the gates waits for a separate approval of the owner
// unless autoGates says the coordinator decides by the list gates of the policy.
func (f *fixture) approvalPolicy(autoMerge, autoGates bool, gates ...string) {
	f.withPolicy(false)
	f.config.Exception.AutoMerge, f.config.Exception.AutoGates, f.config.Exception.Gates = autoMerge, autoGates, gates
	f.rebuild()
}

// asksFor leads the attempt to the wait for an approval of the merge of the kind and returns the
// open notice: the merge step finds nothing but the approval in its way. The decision of the
// admission is admitted for the approval of the pull request — nothing but the approval holds —
// and held by the gates alone for their approval.
func (f *fixture) asksFor(kind string) (MergeResult, store.Notice) {
	f.t.Helper()
	got := f.merge()
	if got.Stage != store.StageNeedsHuman || got.SHA != headB || got.Merge != "" || got.Admission == nil ||
		got.Admission.Expected != headB || got.Admission.Admitted != (kind == PRKind) || len(f.gh.merges) != 0 {
		f.t.Fatalf("Merge() = %+v; want needs-human на %s с удержанным решением допуска и без запроса мержа", got, headB)
	}
	open := noticesOf(f.t, f)
	if len(open) != 1 || open[0].Kind != kind || open[0].State != store.NoticeOpen || open[0].Object != "PR #7" ||
		open[0].Version != headB || open[0].Number != 7 || open[0].Discussion != prURL ||
		open[0].PolicyVersion != policyVersion || len(open[0].Options) != 2 || got.Reason != open[0].Reason ||
		len(f.gh.labeled) != 1 || f.gh.labeled[0] != f.task.Number {
		f.t.Fatalf("Merge() = %+v, обращения = %+v, метки = %+v; want одно открытое обращение вида %s о PR #7 на %s, "+
			"метка на задаче и ни одного запроса мержа", got, open, f.gh.labeled, kind, headB)
	}
	return got, open[0]
}

// answered puts the line of the decision of the account about the notice and the commit into the
// discussion of the pull request, after every call of the fixture.
func (f *fixture) answered(n store.Notice, action, commit, login string) {
	f.t.Helper()
	f.gh.discussion = append(f.gh.discussion, answer(n.ID, action, commit, login, laterThanEveryCall(f)))
}

// TestMergeWaitsForTheApprovalOfTheOwnerByTheFlagHumanPR covers the third criterion with
// human.pr on: after the PASS the merge step asks for the approval of the HEAD of the pull
// request — the label, one notice about the pull request with the commit and the link to its
// discussion — and sends no request to GitHub. The wait stands through polls and answers that
// decide nothing: another account, another commit. The approval of the owner takes the label off,
// returns the attempt to the reviewed stage with the decision in the journal, and the next merge
// step repeats the admission and asks GitHub for the approved HEAD.
func TestMergeWaitsForTheApprovalOfTheOwnerByTheFlagHumanPR(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(false, false)
	if result := f.reviewedOn(headB, commentB, fixedOnB); result.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want reviewed на %s", result, headB)
	}
	f.setCI(mergeM, notStarted)
	count := len(events(t, f))
	_, open := f.asksFor(PRKind)
	want := fmt.Sprintf("допуск к мержу выполнен: PR #7 на %s — обязательный CI успешен, независимый PASS reviewer, "+
		"исход каждого замечания подтверждён, база не менялась; нужно одобрение владельца (human.pr = true, политика %s)",
		headB, policyVersion)
	if open.Reason != want || open.Question != "Выполнить мерж PR #7 с HEAD "+headB+" в "+base+"?" ||
		open.Options[0].Action != notice.ActionApprove || open.Options[1].Action != notice.ActionReject {
		t.Errorf("обращение = %+v; want обращение о мерже PR #7 на %s с вопросом и двумя решениями", open, headB)
	}
	f.expectStage(store.StageNeedsHuman, headB, want)
	if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageNeedsHuman || last.Reason != want ||
		last.CallID != 0 {
		t.Errorf("журнал = %+v; want одна запись о переходе к ожиданию без вызова роли", last)
	}

	// Опросы в ожидании ничего не меняют: то же открытое обращение, ни одного нового.
	f.gh.commentReads = 0
	quiet := f.step()
	if quiet.Stage != store.StageNeedsHuman || !strings.Contains(quiet.Cause, "нет ответа на обращение") ||
		f.gh.commentReads != 1 || len(f.gh.unlabeled) != 0 {
		t.Errorf("Step() без ответа = %+v, чтений %d, снятий %d; want ожидание с причиной без ответа, одно чтение обсуждения",
			quiet, f.gh.commentReads, len(f.gh.unlabeled))
	}
	if again := f.merge(); again.Stage != store.StageNeedsHuman || len(f.gh.merges) != 0 {
		t.Errorf("Merge() в ожидании = %+v; want сохранённое состояние без запроса", again)
	}
	if same, err := f.st.OpenNotice(context.Background(), open.RepoID, PRKind, open.Object); err != nil ||
		same.ID != open.ID || same.Reason != open.Reason || len(events(t, f)) != count+1 || len(f.gh.labeled) != 1 {
		t.Errorf("открытое обращение = %+v, %v, записей %d (было %d), меток %d; want то же обращение без замены",
			same, err, len(events(t, f)), count+1, len(f.gh.labeled))
	}

	// Ответ другого аккаунта решением не является; ответ о другом коммите отклоняется.
	f.answered(open, notice.ActionApprove, headB, "stranger")
	if quiet = f.step(); quiet.Stage != store.StageNeedsHuman || !strings.Contains(quiet.Cause, `автор "stranger" не владелец`) {
		t.Errorf("Step() с ответом чужого аккаунта = %+v; want ожидание с причиной отказа", quiet)
	}
	f.answered(open, notice.ActionApprove, headA, "MinistrBob")
	if quiet = f.step(); quiet.Stage != store.StageNeedsHuman || !strings.Contains(quiet.Cause, headA) {
		t.Errorf("Step() с ответом о другом коммите = %+v; want ожидание с причиной отказа", quiet)
	}
	if stored, err := f.st.Notice(context.Background(), open.ID); err != nil || stored.Refusal == "" ||
		stored.State != store.NoticeOpen || len(f.gh.unlabeled) != 0 {
		t.Errorf("обращение после отказов = %+v, %v, снятий %d; want открытое обращение с сохранённой причиной отказа",
			stored, err, len(f.gh.unlabeled))
	}

	// Владелец одобряет HEAD: метка снята, попытка вернулась в reviewed с записью решения.
	f.answered(open, notice.ActionApprove, headB, "MinistrBob")
	decided := f.step()
	if decided.Stage != store.StageReviewed || decided.SHA != headB || decided.Cause != "" ||
		!strings.HasPrefix(decided.Reason, "решение MinistrBob: одобрен мерж PR #7 на "+headB+" (") ||
		len(f.gh.unlabeled) != 1 || len(f.gh.merges) != 0 {
		t.Errorf("Step() с одобрением = %+v, снятий %d, запросов %d; want reviewed с решением, метка снята, без запроса",
			decided, len(f.gh.unlabeled), len(f.gh.merges))
	}
	if last := lastEvent(t, f); last.Kind != store.EventDecision || last.Stage != store.StageReviewed ||
		last.Reason != decided.Reason || last.SHA != headB {
		t.Errorf("последняя запись = %+v; want запись решения о возврате в reviewed", last)
	}
	// Шаг мержа повторяет допуск и просит GitHub слить одобренный HEAD.
	result := f.merge()
	if result.Stage != store.StageTargetCI || result.SHA != headB || result.Merge != mergeM ||
		result.Admission == nil || !result.Admission.Admitted || result.Admission.Expected != headB {
		t.Errorf("Merge() после одобрения = %+v; want %s на %s с коммитом мержа %s", result, store.StageTargetCI, headB, mergeM)
	}
	if len(f.gh.merges) != 1 || f.gh.merges[0].number != 7 || f.gh.merges[0].head != headB ||
		f.gh.merges[0].method != f.d.config.MergeMethod {
		t.Errorf("запросы мержа = %+v; want один запрос с ожидаемым HEAD %s из решения допуска", f.gh.merges, headB)
	}
	if list := noticesOf(t, f); len(list) != 1 || list[0].State != store.NoticeResolved {
		t.Errorf("обращения после мержа = %+v; want одно решённое обращение", list)
	}
}

// TestTheRefusalOfTheMergeEndsTheAttemptWithoutSuccess covers reject as the answer to the
// approval of the pull request: nothing is merged, the attempt ends without success with the
// cause, the decision and its link, the label leaves the issue, and the next merge step issues
// nothing.
func TestTheRefusalOfTheMergeEndsTheAttemptWithoutSuccess(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(false, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	_, open := f.asksFor(PRKind)
	f.answered(open, notice.ActionReject, headB, "MinistrBob")
	refused := f.step()
	if refused.Stage != store.StageUnsuccessful || refused.SHA != headB ||
		!strings.HasPrefix(refused.Reason, open.Reason+"; прекращено по решению MinistrBob (") ||
		len(f.gh.unlabeled) != 1 || len(f.gh.merges) != 0 {
		t.Errorf("Step() с отказом = %+v, снятий %d, запросов %d; want %s с причиной, метка снята, без запроса",
			refused, len(f.gh.unlabeled), len(f.gh.merges), store.StageUnsuccessful)
	}
	f.expectStage(store.StageUnsuccessful, headB, "прекращено по решению MinistrBob")
	if result := f.merge(); result.Stage != store.StageUnsuccessful || len(f.gh.merges) != 0 {
		t.Errorf("Merge() после отказа = %+v; want сохранённое состояние без запроса", result)
	}
}

// TestTheFlagHumanPROffLetsTheCoordinatorMergeAfterTheChecks covers the third criterion with
// human.pr off: the coordinator performs the admission and the merge after the PASS and the
// other checks. No label, no notice and no wait: the request goes to GitHub with the HEAD of the
// decision. Without a policy — the installation of M1 — the merge goes the same way.
func TestTheFlagHumanPROffLetsTheCoordinatorMergeAfterTheChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy bool
	}{
		{name: "the flag off", policy: true},
		{name: "no policy", policy: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			if tc.policy {
				f.approvalPolicy(true, false)
			}
			f.reviewedOn(headB, commentB, fixedOnB)
			f.setCI(mergeM, notStarted)
			result := f.merge()
			if result.Stage != store.StageTargetCI || result.SHA != headB || result.Merge != mergeM ||
				len(f.gh.labeled) != 0 || len(f.gh.unlabeled) != 0 || len(noticesOf(t, f)) != 0 {
				t.Errorf("Merge() = %+v, метки %+v, снятия %+v, обращения %+v; want мерж после PASS без обращения и метки",
					result, f.gh.labeled, f.gh.unlabeled, noticesOf(t, f))
			}
		})
	}
}

// TestTheFlagTurnedOffWhileTheAttemptWaitedEndsTheWaitToTheCoordinator covers the change of the
// policy while the attempt waits: with the flag turned off the notice is withdrawn, the label
// leaves the issue and the attempt returns to reviewed with the decision of the coordinator in
// its reason; the merge step then merges by the rule of the policy. The same for the wait for the
// gates: the change of the gate is among the ones the policy lists.
func TestTheFlagTurnedOffWhileTheAttemptWaitedEndsTheWaitToTheCoordinator(t *testing.T) {
	turnMerge := func(f *fixture) { f.config.Exception.AutoMerge = true }
	turnGates := func(f *fixture) { f.config.Exception.AutoGates = true }
	for _, tc := range []struct {
		name   string
		kind   string
		flag   string
		turned func(f *fixture)
	}{
		{name: "the merge", kind: PRKind, flag: "pr", turned: turnMerge},
		{name: "the gates", kind: ProtectedKind, flag: "protected", turned: turnGates},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(tc.kind == ProtectedKind, tc.kind == PRKind, "Makefile")
			f.gh.files = append(f.gh.files, "Makefile")
			f.reviewedOn(headB, commentB, fixedOnB)
			_, open := f.asksFor(tc.kind)
			tc.turned(f)
			f.rebuild()
			ended := f.step()
			if ended.Stage != store.StageReviewed || ended.SHA != headB ||
				!strings.Contains(ended.Reason, "решение КМ: human."+tc.flag+" = false (политика "+policyVersion+")") ||
				len(f.gh.unlabeled) != 1 || len(f.gh.merges) != 0 {
				t.Errorf("Step() после выключения флага = %+v, снятий %d; want reviewed с решением КМ и снятой меткой",
					ended, len(f.gh.unlabeled))
			}
			if stored, err := f.st.Notice(context.Background(), open.ID); err != nil || stored.State == store.NoticeOpen {
				t.Errorf("обращение после выключения флага = %+v, %v; want закрытое", stored, err)
			}
			f.setCI(mergeM, notStarted)
			if result := f.merge(); result.Stage != store.StageTargetCI || result.Merge != mergeM {
				t.Errorf("Merge() после выключения флага = %+v, обращения %+v; want мерж по правилу политики",
					result, noticesOf(t, f))
			}
		})
	}
}

// TestTheWaitForTheApprovalSurvivesTheRestart covers the restart of the coordinator while the
// attempt waits: the open notice and the cause stay, the step reads the answer from the same
// records, and the approval merges as without the restart.
func TestTheWaitForTheApprovalSurvivesTheRestart(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(false, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	_, open := f.asksFor(PRKind)
	f.restart()
	if quiet := f.step(); quiet.Stage != store.StageNeedsHuman || !strings.Contains(quiet.Cause, "нет ответа на обращение") {
		t.Fatalf("Step() после перезапуска = %+v; want то же ожидание", quiet)
	}
	f.answered(open, notice.ActionApprove, headB, "MinistrBob")
	if decided := f.step(); decided.Stage != store.StageReviewed {
		t.Fatalf("Step() с одобрением после перезапуска = %+v; want reviewed", decided)
	}
	f.setCI(mergeM, notStarted)
	if result := f.merge(); result.Stage != store.StageTargetCI || result.Merge != mergeM || len(f.gh.merges) != 1 ||
		f.gh.merges[0].head != headB {
		t.Errorf("Merge() после перезапуска = %+v, запросы %+v; want мерж одобренного %s", result, f.gh.merges, headB)
	}
}

// TestAnApprovalOfAnotherCommitGivesNoAdmission covers the first example of the contract with
// human.pr: an approval on B, then a push of C. While the attempt waited for the answer, the new
// commit ends the wait and starts the checks of the new commit; after the answer, the new commit
// sends the merge step into a new cycle too. In both cases C is checked anew — the checks and the
// reviewer — and its merge waits for an approval of its own: the approval of B covers B alone,
// and the old decision gives no admission on C.
func TestAnApprovalOfAnotherCommitGivesNoAdmission(t *testing.T) {
	for _, tc := range []struct {
		name    string
		approve bool
	}{
		{name: "the push came while the owner had not answered", approve: false},
		{name: "the push came after the approval, before the request", approve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(false, false)
			f.reviewedOn(headB, commentB, fixedOnB)
			f.setCI(mergeM, notStarted)
			_, open := f.asksFor(PRKind)
			if tc.approve {
				f.answered(open, notice.ActionApprove, headB, "MinistrBob")
				if decided := f.step(); decided.Stage != store.StageReviewed {
					t.Fatalf("Step() с одобрением = %+v; want reviewed", decided)
				}
			}
			// Новый коммит C в PR.
			f.openPull(head(3))
			var moved Result
			if tc.approve {
				moved = f.merge().Result
			} else {
				moved = f.step()
			}
			if moved.Stage != store.StageWaitingPRCI || moved.SHA != head(3) ||
				!strings.Contains(moved.Reason, "новый цикл проверок: HEAD "+head(3)) || len(f.gh.merges) != 0 {
				t.Errorf("шаг после нового коммита = %+v, запросы %+v; want %s на %s без запроса мержа",
					moved, f.gh.merges, store.StageWaitingPRCI, head(3))
			}
			if stored, err := f.st.Notice(context.Background(), open.ID); err != nil || stored.State == store.NoticeOpen ||
				len(f.gh.unlabeled) != 1 {
				t.Errorf("обращение = %+v, %v, снятий %d; want закрытое обращение и снятая метка", stored, err, len(f.gh.unlabeled))
			}
			if saved, err := f.st.PullRequest(context.Background(), f.attempt.ID); err != nil || saved.HeadSHA != head(3) {
				t.Errorf("PR в базе = %+v, %v; want HEAD %s", saved, err, head(3))
			}
			// C проходит CI и получает свой PASS reviewer — с исходом пункта на C: свидетельство B
			// на C не действует. Допуск просит одобрение именно C.
			if reviewed := f.verdictOn(head(3), commentC, verdictBlock(Pass, head(3), fixedOnC)); reviewed.Stage != store.StageReviewed {
				t.Fatalf("Step() = %+v; want reviewed на %s", reviewed, head(3))
			}
			if got := f.merge(); got.Stage != store.StageNeedsHuman || got.SHA != head(3) || len(f.gh.merges) != 0 {
				t.Fatalf("Merge() на C = %+v, запросы %+v; want needs-human на %s без запроса", got, f.gh.merges, head(3))
			}
			list := noticesOf(t, f)
			if len(list) != 2 || list[1].Kind != PRKind || list[1].Version != head(3) || list[1].State != store.NoticeOpen ||
				list[1].ID == open.ID || !strings.Contains(list[1].Question, head(3)) {
				t.Fatalf("обращения = %+v; want второе обращение о мерже PR на %s", list, head(3))
			}
			// Ответ на прежнее обращение — об одобрении B — новое не решает.
			f.answered(open, notice.ActionApprove, headB, "MinistrBob")
			if quiet := f.step(); quiet.Stage != store.StageNeedsHuman || !strings.Contains(quiet.Cause, "идентификатор устарел") {
				t.Errorf("Step() с ответом о B = %+v; want ожидание одобрения C с причиной об устаревшем обращении", quiet)
			}
			f.answered(list[1], notice.ActionApprove, head(3), "MinistrBob")
			if decided := f.step(); decided.Stage != store.StageReviewed || decided.SHA != head(3) {
				t.Fatalf("Step() с одобрением C = %+v; want reviewed на %s", decided, head(3))
			}
			if result := f.merge(); result.Stage != store.StageTargetCI || result.SHA != head(3) ||
				len(f.gh.merges) != 1 || f.gh.merges[0].head != head(3) {
				t.Errorf("Merge() с одобрением C = %+v, запросы %+v; want один запрос с ожидаемым HEAD %s",
					result, f.gh.merges, head(3))
			}
		})
	}
}

// TestAnApprovalDoesNotCoverChangedCriteria covers the first example of the contract with the
// second change: the approval on B stands, but the body of the issue — the acceptance criteria
// — changed since the task was given. The old decision gives no admission: the merge is held,
// nothing is sent, and the owner is asked about the hold — the label and one notice of the kind
// criteria-edited.
func TestAnApprovalDoesNotCoverChangedCriteria(t *testing.T) {
	f := newFixture(t, 0)
	f.approvalPolicy(false, false)
	f.reviewedOn(headB, commentB, fixedOnB)
	_, open := f.asksFor(PRKind)
	f.answered(open, notice.ActionApprove, headB, "MinistrBob")
	if decided := f.step(); decided.Stage != store.StageReviewed {
		t.Fatalf("Step() с одобрением = %+v; want reviewed", decided)
	}
	f.gh.issue.Body += "\n- [ ] новый критерий"
	// The edited criteria hold the merge, and the hold asks the owner: the label, one notice of
	// the kind criteria-edited, no request of the merge. What the answer does is covered by
	// TestTheEditedCriteriaAreLookedThroughAfterTheAnswerOfTheOwner.
	f.gh.labeled = nil
	if got := f.merge(); got.Stage != store.StageNeedsHuman || got.SHA != headB || len(f.gh.merges) != 0 ||
		len(f.gh.labeled) != 1 {
		t.Fatalf("Merge() после правки критериев = %+v, метки %+v; want needs-human без запроса мержа", got, f.gh.labeled)
	}
	held := openNoticeOf(t, f, CriteriaEditedKind)
	if !strings.HasPrefix(held.Reason, "тело issue #11 изменилось с момента выдачи задачи") {
		t.Errorf("причина обращения = %q; want правка критериев после выдачи", held.Reason)
	}
	f.expectStage(store.StageNeedsHuman, headB, held.Reason)
}

// TestMergeWaitsForASeparateApprovalOfTheGatesByTheFlagHumanProtected covers the fourth criterion
// with human.protected on: a pull request that changes the gates waits for a separate approval
// of the owner — its own notice about the pull request and the commit, naming the files — before
// anything else is asked; the approval lets the merge step go on with the other conditions, and
// the refusal ends the attempt without success. While another condition holds the merge, the
// hold names every reason and no approval is asked for.
func TestMergeWaitsForASeparateApprovalOfTheGatesByTheFlagHumanProtected(t *testing.T) {
	t.Run("approved", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, false)
		f.gh.files = append(f.gh.files, ".github/workflows/ci.yml", "Makefile")
		f.reviewedOn(headB, commentB, fixedOnB)
		f.setCI(mergeM, notStarted)
		_, open := f.asksFor(ProtectedKind)
		want := "PR #7 на " + headB + " изменяет гейты, нужно отдельное одобрение владельца (human.protected = true, политика " +
			policyVersion + "): .github/workflows/ci.yml, Makefile"
		if open.Reason != want || open.Question != "Разрешить изменение гейтов в PR #7 на HEAD "+headB+
			": .github/workflows/ci.yml, Makefile?" {
			t.Errorf("обращение = %+v; want обращение об изменении гейтов PR #7 на %s с именами файлов", open, headB)
		}
		f.answered(open, notice.ActionApprove, headB, "MinistrBob")
		if decided := f.step(); decided.Stage != store.StageReviewed ||
			!strings.HasPrefix(decided.Reason, "решение MinistrBob: разрешено изменение гейтов PR #7 на "+headB+" (") {
			t.Fatalf("Step() с одобрением = %+v; want reviewed с решением о гейтах", decided)
		}
		result := f.merge()
		if result.Stage != store.StageTargetCI || result.Merge != mergeM || result.Admission == nil ||
			!result.Admission.Admitted || result.Admission.Gates != nil || len(result.Admission.Reasons) != 0 {
			t.Errorf("Merge() после одобрения гейтов = %+v; want мерж: гейты покрыты решением владельца", result)
		}
		if list := noticesOf(t, f); len(list) != 1 || list[0].Kind != ProtectedKind {
			t.Errorf("обращения = %+v; want одно обращение о гейтах: human.pr выключен, о мерже не спрашивается", list)
		}
	})
	t.Run("refused", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, false)
		f.gh.files = append(f.gh.files, "Makefile")
		f.reviewedOn(headB, commentB, fixedOnB)
		_, open := f.asksFor(ProtectedKind)
		f.answered(open, notice.ActionReject, headB, "MinistrBob")
		if refused := f.step(); refused.Stage != store.StageUnsuccessful ||
			!strings.HasPrefix(refused.Reason, open.Reason+"; прекращено по решению MinistrBob (") || len(f.gh.merges) != 0 {
			t.Errorf("Step() с отказом = %+v; want %s с причиной и без запроса мержа", refused, store.StageUnsuccessful)
		}
	})
	t.Run("held by another condition", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, false)
		f.gh.files = append(f.gh.files, "Makefile")
		f.reviewedOn(headB, commentB, fixedOnB)
		f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
		got := f.merge()
		if got.Stage != store.StageReviewed || !strings.HasPrefix(got.Reason, MergeHeld+": изменение гейтов — нужно отдельное "+
			"одобрение владельца (human.protected = true): Makefile; обязательный CI на "+headB) || len(f.gh.merges) != 0 ||
			len(f.gh.labeled) != 0 || len(noticesOf(t, f)) != 0 {
			t.Errorf("Merge() = %+v, метки %+v, обращения %+v; want удержан со всеми причинами, без обращения",
				got, f.gh.labeled, noticesOf(t, f))
		}
		if got.Admission == nil || !reflect.DeepEqual(got.Admission.Gates, []string{"Makefile"}) ||
			!got.Admission.besideTheGates() {
			t.Errorf("решение допуска = %+v; want гейты отдельно и причина помимо гейтов", got.Admission)
		}
	})
}

// TestTheFlagHumanProtectedOffLetsTheCoordinatorDecideByTheList covers the fourth criterion with
// human.protected off: the coordinator lets through the changes of the gates the policy lists
// and rejects every other — the attempt ends without success with the source of the decision,
// nothing is merged, no label and no notice are made. A file outside the allowed paths holds the
// merge as it does without the flag.
func TestTheFlagHumanProtectedOffLetsTheCoordinatorDecideByTheList(t *testing.T) {
	const refused = "изменение гейтов отклонено КМ: операция не перечислена в политике (human.protected = false): "
	const by = "; решение КМ: human.protected = false (политика " + policyVersion + ")"
	for _, tc := range []struct {
		name    string
		gates   []string
		files   []string
		merged  bool
		refused []string // the files the coordinator rejects; nil when it merges or the merge is held
		held    string   // the reason of the hold besides the gates
	}{
		{name: "nothing listed", files: []string{"Makefile"}, refused: []string{"Makefile"}},
		{name: "another gate", gates: []string{"docs/design"}, files: []string{"Makefile", "docs/design/x.md"},
			refused: []string{"Makefile"}},
		{name: "listed file", gates: []string{"Makefile"}, files: []string{"Makefile"}, merged: true},
		{name: "listed directory", gates: []string{"docs/design/"}, files: []string{"docs/design/x.md", "docs/design/other/y.md"},
			merged: true},
		{name: "listed directory does not cover its neighbour", gates: []string{"docs/design"},
			files: []string{"docs/changes/001-x.md"}, refused: []string{"docs/changes/001-x.md"}},
		{name: "file outside the allowed paths", gates: []string{"Makefile"}, files: []string{"Makefile", "cmd/other/x.go"},
			held: "файлы вне разрешённых путей: cmd/other/x.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(true, true, tc.gates...)
			f.gh.files = append(f.gh.files, tc.files...)
			f.reviewedOn(headB, commentB, fixedOnB)
			f.setCI(mergeM, notStarted)
			got := f.merge()
			if len(f.gh.labeled) != 0 || len(noticesOf(t, f)) != 0 {
				t.Errorf("метки %+v, обращения %+v; want ни метки, ни обращения: решает КМ", f.gh.labeled, noticesOf(t, f))
			}
			switch {
			case tc.merged:
				if got.Stage != store.StageTargetCI || got.Merge != mergeM || got.Admission == nil || !got.Admission.Admitted {
					t.Errorf("Merge() = %+v; want мерж: изменение гейта перечислено в политике", got)
				}
			case tc.held != "":
				if got.Stage != store.StageReviewed || !strings.HasPrefix(got.Reason, MergeHeld+": "+tc.held) ||
					got.Admission == nil || len(got.Admission.Reasons) != 1 || got.Admission.Refused != nil || len(f.gh.merges) != 0 {
					t.Errorf("Merge() = %+v; want удержан по пути вне разрешённых, гейты перечислены", got)
				}
			default:
				if got.Stage != store.StageUnsuccessful || got.SHA != headB || got.Reason != refused+
					strings.Join(tc.refused, ", ")+by || got.Admission == nil ||
					!reflect.DeepEqual(got.Admission.Refused, tc.refused) || len(f.gh.merges) != 0 || len(f.gh.unlabeled) != 1 {
					t.Errorf("Merge() = %+v, запросы %+v; want %s с причиной %q%s и без запроса мержа",
						got, f.gh.merges, store.StageUnsuccessful, refused+strings.Join(tc.refused, ", "), by)
				}
				f.expectStage(store.StageUnsuccessful, headB, "решение КМ: human.protected = false")
			}
		})
	}
}

// TestMergeStartsTheChecksAnewWhenTheHeadMovedAfterTheReview covers the fifth criterion without
// a policy: a new commit after the PASS starts the checks of the new commit in place of the
// merge. Nothing of the former commit covers the new one — the request leaves for neither — and
// the checks and the reviewer run on the new commit.
func TestMergeStartsTheChecksAnewWhenTheHeadMovedAfterTheReview(t *testing.T) {
	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	count := len(events(t, f))
	f.openPull(head(3))
	got := f.merge()
	if got.Stage != store.StageWaitingPRCI || got.SHA != head(3) || got.Merge != "" || got.Admission != nil ||
		got.Reason != "новый цикл проверок: HEAD "+head(3) || len(f.gh.merges) != 0 {
		t.Errorf("Merge() после нового коммита = %+v; want %s на %s без запроса мержа и без допуска",
			got, store.StageWaitingPRCI, head(3))
	}
	if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageWaitingPRCI || last.SHA != head(3) {
		t.Errorf("журнал = %+v; want одна запись о новом цикле на %s", last, head(3))
	}
	// На новом коммите — свои проверки и свой PASS; прежний PASS на B не покрывает C.
	if reviewed := f.verdictOn(head(3), commentC, verdictBlock(Pass, head(3))); reviewed.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want reviewed на %s", reviewed, head(3))
	}
	if reviews, err := f.st.Reviews(context.Background(), f.attempt.ID); err != nil || len(reviews) != 3 ||
		reviews[2].SHA != head(3) || reviews[2].Verdict != Pass {
		t.Errorf("Reviews() = %+v, %v; want FAIL на A, PASS на B и PASS на %s", reviews, err, head(3))
	}
}
