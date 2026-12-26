package dispatch

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// policyNext is the version of the policy of the fixture after the owner changed the file of
// the policy while the attempt waited, as it happened on the stand of 26.12.2026 (#173): the
// flags the wait depends on stand as they were, and the version of the policy is another one.
const policyNext = "policy-2"

// changedPolicy gives the policy of the fixture another version, as the owner editing the file
// of the policy does while the attempt waits, and rebuilds the dispatcher on it.
func (f *fixture) changedPolicy() {
	f.t.Helper()
	f.config.Exception.Version = policyNext
	f.rebuild()
}

// TestTheAnswerToTheNoticeOfTheFormerPolicyIsExecuted covers the second criterion of #173: the
// owner changed the policy while the attempt waited for the decision and then answered the
// notice that was opened under the former version. The answer is executed as it would be under
// the same version: the refusal ends the attempt without success, takes the label off the issue
// and leaves the decision standing — it is not taken back because the policy changed alone.
func TestTheAnswerToTheNoticeOfTheFormerPolicyIsExecuted(t *testing.T) {
	f := newFixture(t, 1)
	opened := f.waitsForTheOwner()
	ctx := context.Background()
	f.changedPolicy()
	f.gh.discussion = []github.Comment{answer(opened.ID, notice.ActionReject, headA, "MinistrBob",
		laterThanEveryCall(f))}
	result := f.step()
	if result.Stage != store.StageUnsuccessful || result.SHA != headA ||
		!strings.Contains(result.Reason, "прекращено по решению MinistrBob") || result.Cause != "" {
		t.Fatalf("Step() с ответом при иной политике = %+v; want попытка, завершённая без успеха по отказу владельца",
			result)
	}
	if len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Errorf("снятий %d, метка на месте %t; want метка снята", len(f.gh.unlabeled), labelled(f))
	}
	decision, err := f.st.Decision(ctx, opened.ID)
	if err != nil || decision.Action != notice.ActionReject || !decision.RevokedAt.IsZero() ||
		decision.PolicyVersion != policyVersion {
		t.Errorf("Decision() = %+v, %v; want неотозванный отказ, записанный по версии политики %s", decision, err,
			policyVersion)
	}
	if closed, err := f.st.Notice(ctx, opened.ID); err != nil || closed.State != store.NoticeResolved {
		t.Errorf("Notice() = %+v, %v; want решённое обращение: вопрос не спрашивается заново", closed, err)
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 0 {
		t.Errorf("открытых обращений = %+v, %v; want ни одного", open, err)
	}
	if again := f.step(); again != result {
		t.Errorf("повторный Step() = %+v; want то же состояние", again)
	}
}

// TestTheNoticeOfTheFormerPolicyIsIssuedAnewUnderThePolicyThatStandsNow covers the first
// criterion of #173: the policy changed while the attempt waited, and the owner has not answered
// yet. The next step issues the notice anew under the version of the policy that stands now —
// the same question about the same version of the object, with its own identifier —, so the wait
// is not left under a version nobody can answer. An answer by the former identifier decides
// nothing; the answer by the new one is taken and executed. The step is no transition: no second
// label, no entry of the journal, and a repeated step finds the same open notice.
func TestTheNoticeOfTheFormerPolicyIsIssuedAnewUnderThePolicyThatStandsNow(t *testing.T) {
	f := newFixture(t, 1)
	opened := f.waitsForTheOwner()
	ctx := context.Background()
	f.changedPolicy()
	count := len(events(t, f))
	reissued := f.step()
	if reissued.Stage != store.StageNeedsHuman || reissued.Reason != opened.Reason || reissued.SHA != headA ||
		!strings.Contains(reissued.Cause, "нет ответа на обращение "+fmt.Sprint(opened.ID)) ||
		!strings.Contains(reissued.Cause, "обращение "+fmt.Sprint(opened.ID)+" переиздано под версией "+policyNext) {
		t.Fatalf("Step() без ответа при иной политике = %+v; want то же ожидание с причиной о переиздании обращения %d",
			reissued, opened.ID)
	}
	list := noticesOf(t, f)
	if len(list) != 2 || list[0].State != store.NoticeSuperseded || list[1].State != store.NoticeOpen ||
		list[1].ID == opened.ID || list[1].PolicyVersion != policyNext || list[1].Kind != ExceptionKind ||
		list[1].Version != opened.Version || list[1].Object != opened.Object || list[1].Reason != opened.Reason ||
		list[1].Question != opened.Question || list[1].Number != opened.Number ||
		list[1].Discussion != opened.Discussion || !reflect.DeepEqual(list[1].Options, opened.Options) {
		t.Fatalf("обращения = %+v; want обращение %d заменённым и новое открытое под политикой %s с тем же вопросом, "+
			"объектом и версией", list, opened.ID, policyNext)
	}
	if delivery, err := f.st.Delivery(ctx, list[1].ID); err != nil || delivery.State != store.DeliveryPending {
		t.Errorf("Delivery(%d) = %+v, %v; want своё событие доставки у нового обращения", list[1].ID, delivery, err)
	}
	if len(f.gh.labeled) != 1 || len(f.gh.unlabeled) != 0 || len(events(t, f)) != count || !labelled(f) {
		t.Errorf("меток %d, снятий %d, метка на месте %t, записей %d (было %d); want без второй метки, снятия и записи",
			len(f.gh.labeled), len(f.gh.unlabeled), labelled(f), len(events(t, f)), count)
	}
	f.expectStage(store.StageNeedsHuman, headA, opened.Reason)

	// Повторный шаг без ответа стоит на том же обращении: второго переиздания нет.
	again := f.step()
	if again.Stage != store.StageNeedsHuman ||
		!strings.Contains(again.Cause, "нет ответа на обращение "+fmt.Sprint(list[1].ID)) ||
		strings.Contains(again.Cause, "переиздано") || len(noticesOf(t, f)) != 2 {
		t.Errorf("повторный Step() = %+v, обращений %d; want ожидание на обращении %d без нового переиздания",
			again, len(noticesOf(t, f)), list[1].ID)
	}

	// Ответ по прежнему идентификатору решает ничего; ответ по новому исполняется.
	f.gh.discussion = []github.Comment{answer(opened.ID, notice.ActionReject, headA, "MinistrBob",
		laterThanEveryCall(f))}
	held := f.step()
	if held.Stage != store.StageNeedsHuman || !strings.Contains(held.Cause, "идентификатор устарел") ||
		len(f.gh.unlabeled) != 0 {
		t.Errorf("Step() с ответом по прежнему идентификатору = %+v, снятий %d; want ожидание с причиной об устаревшем "+
			"идентификаторе", held, len(f.gh.unlabeled))
	}
	f.gh.discussion = append(f.gh.discussion, answer(list[1].ID, notice.ActionReject, headA, "MinistrBob",
		laterThanEveryCall(f)))
	ended := f.step()
	if ended.Stage != store.StageUnsuccessful || !strings.Contains(ended.Reason, "прекращено по решению MinistrBob") ||
		len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Fatalf("Step() с ответом по новому идентификатору = %+v, снятий %d; want попытка без успеха по отказу владельца "+
			"и метка снята", ended, len(f.gh.unlabeled))
	}
	if decision, err := f.st.Decision(ctx, list[1].ID); err != nil || !decision.RevokedAt.IsZero() ||
		decision.PolicyVersion != policyNext {
		t.Errorf("Decision() = %+v, %v; want неотозванный отказ по версии политики %s", decision, err, policyNext)
	}
}

// TestTheApprovalOfTheMergeSurvivesTheChangeOfThePolicy covers both ways of #173 for the approval
// of the merge (human.pr): the approval of the notice opened under the former version of the
// policy is executed — the attempt returns to the review and the merge follows —, and without an
// answer the notice is issued anew under the version that stands now, with its cause naming that
// version; the answer by the new identifier merges as the former one would.
func TestTheApprovalOfTheMergeSurvivesTheChangeOfThePolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answered bool
	}{
		{name: "the owner answered before the next step", answered: true},
		{name: "no answer yet", answered: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.approvalPolicy(false, false)
			f.reviewedOn(headB, commentB, fixedOnB)
			f.setCI(mergeM, notStarted)
			_, opened := f.asksFor(PRKind)
			ctx := context.Background()
			f.changedPolicy()
			current := opened
			if tc.answered {
				f.answered(opened, notice.ActionApprove, headB, "MinistrBob")
			} else {
				reissued := f.step()
				if reissued.Stage != store.StageNeedsHuman ||
					!strings.Contains(reissued.Cause, "обращение "+fmt.Sprint(opened.ID)+" переиздано под версией "+
						policyNext) {
					t.Fatalf("Step() без ответа при иной политике = %+v; want ожидание с причиной о переиздании", reissued)
				}
				list := noticesOf(t, f)
				if len(list) != 2 || list[0].State != store.NoticeSuperseded || list[1].State != store.NoticeOpen ||
					list[1].Kind != PRKind || list[1].PolicyVersion != policyNext || list[1].Version != headB ||
					list[1].Question != opened.Question || !strings.Contains(list[1].Reason, "политика "+policyNext) ||
					strings.Contains(list[1].Reason, "политика "+policyVersion) {
					t.Fatalf("обращения = %+v; want обращение о мерже переизданным под политикой %s, с её версией в причине",
						list, policyNext)
				}
				current = list[1]
				// Ответ по прежнему идентификатору решает ничего.
				f.answered(opened, notice.ActionApprove, headB, "MinistrBob")
				if held := f.step(); held.Stage != store.StageNeedsHuman ||
					!strings.Contains(held.Cause, "идентификатор устарел") || len(f.gh.merges) != 0 {
					t.Fatalf("Step() с ответом по прежнему идентификатору = %+v; want ожидание с причиной об устаревшем "+
						"идентификаторе", held)
				}
			}
			f.answered(current, notice.ActionApprove, headB, "MinistrBob")
			if decided := f.step(); decided.Stage != store.StageReviewed || decided.SHA != headB || decided.Cause != "" ||
				len(f.gh.unlabeled) != 1 {
				t.Fatalf("Step() с одобрением = %+v; want reviewed по одобрению владельца и метка снята", decided)
			}
			if result := f.merge(); result.Stage != store.StageTargetCI || result.Merge != mergeM ||
				len(f.gh.merges) != 1 || f.gh.merges[0].head != headB {
				t.Fatalf("Merge() после одобрения = %+v, запросы %+v; want запрос мержа одобренного %s", result,
					f.gh.merges, headB)
			}
			if decision, err := f.st.Decision(ctx, current.ID); err != nil || !decision.RevokedAt.IsZero() {
				t.Errorf("Decision() = %+v, %v; want неотозванное одобрение", decision, err)
			}
		})
	}
}

// TestTheNoticeOfTheClosingIsIssuedAnewUnderThePolicyThatStandsNow covers the first criterion of
// #173 for the closing of the issue: the notice of the kind close opened under the former version
// of the policy is issued anew under the one that stands now, with its cause naming that version,
// and the closing of the issue by the owner resolves the new notice as it resolved the former
// one.
func TestTheNoticeOfTheClosingIsIssuedAnewUnderThePolicyThatStandsNow(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.config.Exception = closingPolicy(false)
	f.restart()
	f.merged()
	delete(f.gh.ci, mergeM)
	if result := f.merge(); result.Stage != store.StageNeedsHuman {
		t.Fatalf("Merge() = %+v; want %s: ожидание закрытия issue владельцем", result, store.StageNeedsHuman)
	}
	opened := noticesOf(t, f)[0]
	f.changedPolicy()
	count := len(events(t, f))

	reissued := f.step()
	if reissued.Stage != store.StageNeedsHuman || !strings.Contains(reissued.Cause, "issue #11 ещё не закрыта") ||
		!strings.Contains(reissued.Cause, "обращение "+fmt.Sprint(opened.ID)+" переиздано под версией "+policyNext) {
		t.Fatalf("Step() при иной политике = %+v; want то же ожидание с причиной о переиздании обращения %d", reissued,
			opened.ID)
	}
	list := noticesOf(t, f)
	if len(list) != 2 || list[0].State != store.NoticeSuperseded || list[1].State != store.NoticeOpen ||
		list[1].Kind != CloseKind || list[1].PolicyVersion != policyNext || list[1].Version != mergeM ||
		list[1].Question != opened.Question || !strings.Contains(list[1].Reason, "политика "+policyNext) ||
		strings.Contains(list[1].Reason, "политика "+policyVersion) {
		t.Fatalf("обращения = %+v; want обращение о закрытии переизданным под политикой %s, с её версией в причине",
			list, policyNext)
	}
	if len(f.gh.labeled) != 1 || len(f.gh.unlabeled) != 0 || len(events(t, f)) != count || len(f.gh.closes) != 0 {
		t.Errorf("меток %d, снятий %d, записей %d (было %d), запросов закрытия %d; want без второй метки, снятия, записи "+
			"и запроса", len(f.gh.labeled), len(f.gh.unlabeled), len(events(t, f)), count, len(f.gh.closes))
	}

	// Владелец закрыл issue после результата: событие закрывает новое обращение, задача выполнена.
	at := time.Now().Add(time.Minute).Truncate(time.Second)
	f.gh.closed("MinistrBob", github.IssueCompleted, at)
	done := f.step()
	if done.Stage != store.StageDone || len(f.gh.unlabeled) != 1 || len(f.gh.closes) != 0 {
		t.Fatalf("Step() после закрытия issue владельцем = %+v, снятий %d, запросов закрытия %d; want %s по событию закрытия "+
			"и метка снята", done, len(f.gh.unlabeled), len(f.gh.closes), store.StageDone)
	}
	if decision, err := f.st.Decision(ctx, list[1].ID); err != nil || decision.Kind != CloseKind ||
		!decision.RevokedAt.IsZero() || decision.CommentID != "CE_1" {
		t.Errorf("Decision() = %+v, %v; want решение о закрытии по событию CE_1 на новом обращении", decision, err)
	}
}

// TestTheServiceExecutesTheAnswerToTheNoticeOfTheFormerPolicy covers the third criterion of #173
// by the service and the stand of 26.12.2026: the attempt waits for the decision of the owner
// under one version of the policy, the owner changes the file of the policy and answers the
// notice that was opened under the former version. The service reads the policy anew before the
// round and executes the answer all the same: the attempt ends without success by the refusal,
// the label leaves the issue, and the decision stands.
func TestTheServiceExecutesTheAnswerToTheNoticeOfTheFormerPolicy(t *testing.T) {
	s := serviceFixtureOf(t, nil, true)
	f := s.fixture
	ctx := context.Background()
	s.cfg.Reworks = 1
	s.svc = s.serveWith(s.gh, s.roles)
	f.openPull(headA)
	s.round()
	s.round()
	if got := stepOf(t, s.round()); got.Stage != store.StageNeedsHuman {
		t.Fatalf("шаг = %+v; want %s: ревью без вердикта исчерпало предел", got, store.StageNeedsHuman)
	}
	opened := noticesOf(t, f)[0]

	// Владелец меняет политику, пока попытка ждёт: у файла политики другая версия.
	project, err := s.st.ProjectByName(ctx, s.cfg.Project)
	if err != nil {
		t.Fatalf("ProjectByName() error = %v", err)
	}
	content, err := os.ReadFile(project.PolicyPath)
	if err != nil {
		t.Fatalf("ReadFile() политики error = %v", err)
	}
	if err := os.WriteFile(project.PolicyPath, []byte(autoPolicy(string(content))), 0644); err != nil {
		t.Fatalf("WriteFile() политики error = %v", err)
	}
	settings, err := policy.LoadRegistered(s.st.Path(), project.PolicyPath, project.Name)
	if err != nil || settings.Version == opened.PolicyVersion {
		t.Fatalf("LoadRegistered() = версия %q, %v; want иная версия политики, чем у обращения %q",
			settings.Version, err, opened.PolicyVersion)
	}
	f.gh.issueLabels = []string{store.LabelNeedsHuman}
	f.gh.discussion = []github.Comment{answer(opened.ID, notice.ActionReject, opened.Version, "MinistrBob",
		laterThanEveryCall(f))}

	got := stepOf(t, s.round())
	if got.Stage != store.StageUnsuccessful || !strings.Contains(got.Reason, "прекращено по решению MinistrBob") {
		t.Fatalf("шаг после смены политики и ответа = %+v; want %s по отказу владельца", got, store.StageUnsuccessful)
	}
	if len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Errorf("снятий %d, метка на месте %t; want метка снята", len(f.gh.unlabeled), labelled(f))
	}
	decision, err := s.st.Decision(ctx, opened.ID)
	if err != nil || decision.Action != notice.ActionReject || !decision.RevokedAt.IsZero() ||
		decision.PolicyVersion != opened.PolicyVersion {
		t.Errorf("Decision() = %+v, %v; want неотозванный отказ, записанный по версии политики обращения", decision, err)
	}
	if attempt := s.attemptNow(); attempt.Stage != store.StageUnsuccessful {
		t.Errorf("попытка = %+v; want %s", attempt, store.StageUnsuccessful)
	}
	// Следующий раунд ничего не повторяет: ни снятия метки, ни вызова роли.
	s.round()
	if len(f.gh.unlabeled) != 1 || len(f.roles.commands) != 2 {
		t.Errorf("после повторного раунда снятий %d, вызовов %d; want 1 и 2", len(f.gh.unlabeled), len(f.roles.commands))
	}
}
