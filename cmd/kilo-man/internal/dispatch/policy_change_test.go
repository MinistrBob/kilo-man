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
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// policyNext is the version of the policy of the fixture after the owner changed the file of
// the policy while the attempt waited, as it happened on the stand of 26.12.2026 (#173): the
// flags the wait depends on stand as they were, and the version of the policy is another one.
const policyNext = "policy-2"

// The version of the defaults of the installation and the fold of the effective flags of the
// project before and after the operator edited the file of the defaults in a flag the project
// takes from it, while the attempt waited.
const (
	defaultsFirst = "defaults-1"
	defaultsNext  = "defaults-2"
	flagsFirst    = "flags-1"
	flagsNext     = "flags-2"
)

// revokedByPolicy is the cause a step ends with when the decision the owner took on the notice
// of the former version of the policy is taken back before it acts: the rule of change 003
// stays — изменившиеся объект или версия политики снимают решение.
const revokedByPolicy = "решение отозвано: политика изменилась: решение принято по версии " + policyVersion +
	", сейчас " + policyNext

// changedPolicy gives the policy of the fixture another version, as the owner editing the file
// of the policy does while the attempt waits, and rebuilds the dispatcher on it.
func (f *fixture) changedPolicy() {
	f.t.Helper()
	f.config.Exception.Version = policyNext
	f.rebuild()
}

// TestTheAnswerToANoticeOfTheFormerPolicyIsTakenBackAndTheQuestionIsAskedAnew covers the
// decision of the owner of 27.12.2026 on #173 for the exception of the task: the rule of
// change 003 stays — a decision under another version of the policy is taken back —, and the
// question is issued anew under the version that stands now, so the wait stays solvable. The
// owner answered the notice of the former version before the next step: the step takes the
// answer and takes the decision back with the cause, the next step asks anew with a new
// identifier under the current version — the same question and object version —, the answer by
// the former identifier decides nothing, and the one by the new identifier ends the attempt
// without success and takes the label off.
func TestTheAnswerToANoticeOfTheFormerPolicyIsTakenBackAndTheQuestionIsAskedAnew(t *testing.T) {
	f := newFixture(t, 1)
	opened := f.waitsForTheOwner()
	ctx := context.Background()
	f.changedPolicy()
	f.gh.discussion = []github.Comment{answer(opened.ID, notice.ActionReject, headA, "MinistrBob",
		laterThanEveryCall(f))}
	held := f.step()
	if held.Stage != store.StageNeedsHuman || held.Reason != opened.Reason || held.Cause != revokedByPolicy {
		t.Fatalf("Step() с ответом при иной политике = %+v; want то же ожидание с причиной %q", held, revokedByPolicy)
	}
	if decision, err := f.st.Decision(ctx, opened.ID); err != nil || decision.Action != notice.ActionReject ||
		decision.RevokedAt.IsZero() || decision.RevokedBecause != strings.TrimPrefix(revokedByPolicy, "решение отозвано: ") {
		t.Errorf("Decision() = %+v, %v; want отказ владельца, отозванный по смене политики", decision, err)
	}
	if len(f.gh.unlabeled) != 0 || !labelled(f) {
		t.Errorf("снятий %d, метка на месте %t; want ожидание стоит: метка не снята", len(f.gh.unlabeled), labelled(f))
	}

	// Следующий шаг спрашивает заново под действующей версией политики: тот же вопрос и версия объекта, новый идентификатор.
	asked := f.step()
	if asked.Stage != store.StageNeedsHuman || asked.SHA != headA || asked.Reason != opened.Reason+"; "+revokedByPolicy {
		t.Fatalf("Step() после отзыва = %+v; want то же ожидание с причиной отзыва в причине попытки", asked)
	}
	list := noticesOf(t, f)
	if len(list) != 2 || list[0].State != store.NoticeResolved || list[1].State != store.NoticeOpen ||
		list[1].ID == opened.ID || list[1].PolicyVersion != policyNext || list[1].Kind != ExceptionKind ||
		list[1].Version != opened.Version || list[1].Question != opened.Question || list[1].Object != opened.Object {
		t.Fatalf("обращения = %+v; want решённое обращение %d и новое открытое под политикой %s с тем же вопросом и версией",
			list, opened.ID, policyNext)
	}

	// Ответ по прежнему идентификатору решает ничего.
	refused := f.step()
	if refused.Stage != store.StageNeedsHuman || !strings.Contains(refused.Cause, "идентификатор устарел") ||
		len(f.gh.unlabeled) != 0 {
		t.Fatalf("Step() с ответом по прежнему идентификатору = %+v, снятий %d; want ожидание с причиной об устаревшем "+
			"идентификаторе", refused, len(f.gh.unlabeled))
	}

	// Ответ по новому идентификатору исполняется.
	f.gh.discussion = append(f.gh.discussion, answer(list[1].ID, notice.ActionReject, headA, "MinistrBob",
		laterThanEveryCall(f)))
	ended := f.step()
	if ended.Stage != store.StageUnsuccessful || !strings.Contains(ended.Reason, "прекращено по решению MinistrBob") ||
		len(f.gh.unlabeled) != 1 {
		t.Fatalf("Step() с ответом по новому идентификатору = %+v, снятий %d; want попытка без успеха по отказу владельца "+
			"и метка снята", ended, len(f.gh.unlabeled))
	}
	if decision, err := f.st.Decision(ctx, list[1].ID); err != nil || !decision.RevokedAt.IsZero() ||
		decision.PolicyVersion != policyNext {
		t.Errorf("Decision() = %+v, %v; want неотозванный отказ по версии политики %s", decision, err, policyNext)
	}
	if again := f.step(); again != ended {
		t.Errorf("повторный Step() = %+v; want то же состояние", again)
	}
}

// changedDefaults gives the rule of the fixture another version of the defaults of the
// installation and another fold of the effective flags, as the operator editing the file of the
// defaults in a flag the project takes from it does while the attempt waits, and rebuilds the
// dispatcher on it. The version of the policy stands.
func (f *fixture) changedDefaults() {
	f.t.Helper()
	f.config.Exception.DefaultsVersion, f.config.Exception.FlagsVersion = defaultsNext, flagsNext
	f.rebuild()
}

// waitsForTheOwnerUnder leads the attempt to the exception as waitsForTheOwner does, under the
// version of the defaults and the fold of the flags the rule names before the question is asked.
func (f *fixture) waitsForTheOwnerUnder(defaults, flags string) store.Notice {
	f.t.Helper()
	f.withPolicy(true)
	f.config.Exception.DefaultsVersion, f.config.Exception.FlagsVersion = defaults, flags
	f.rebuild()
	if ended := f.exhaustTheReview(); ended.Stage != store.StageNeedsHuman {
		f.t.Fatalf("Step() = %+v; want needs-human", ended)
	}
	f.gh.issueLabels = []string{store.LabelNeedsHuman}
	return noticesOf(f.t, f)[0]
}

// TestTheNoticeOfTheFormerFoldIsIssuedAnewUnderTheFlagsThatStandNow covers change 003, section
// 7.4, in the dispatcher: the file of the defaults was edited in a flag the project takes from it
// while the attempt waited, and the version of the policy stands. Without an answer the next step
// issues the notice anew under the fold that stands now — the same question about the same
// version of the object, with its own identifier, the current version of the defaults and the
// current fold —, and the cause names the change of the flags. An answer by the former identifier
// decides nothing; the answer by the new one is taken, and its decision carries the new values.
func TestTheNoticeOfTheFormerFoldIsIssuedAnewUnderTheFlagsThatStandNow(t *testing.T) {
	f := newFixture(t, 1)
	opened := f.waitsForTheOwnerUnder(defaultsFirst, flagsFirst)
	if opened.DefaultsVersion != defaultsFirst || opened.FlagsVersion != flagsFirst {
		t.Fatalf("обращение = %+v; want версия умолчаний %s и свёртка %s, с которыми задан вопрос", opened,
			defaultsFirst, flagsFirst)
	}
	ctx := context.Background()
	f.changedDefaults()
	count := len(events(t, f))
	reissued := f.step()
	if reissued.Stage != store.StageNeedsHuman || reissued.Reason != opened.Reason ||
		!strings.Contains(reissued.Cause, "нет ответа на обращение "+fmt.Sprint(opened.ID)) ||
		!strings.Contains(reissued.Cause, "действующие флаги изменились: обращение "+fmt.Sprint(opened.ID)+
			" переиздано как обращение ") {
		t.Fatalf("Step() без ответа при иной свёртке = %+v; want то же ожидание с причиной о переиздании обращения %d",
			reissued, opened.ID)
	}
	list := noticesOf(t, f)
	if len(list) != 2 || list[0].State != store.NoticeSuperseded || list[0].FlagsVersion != flagsFirst ||
		list[1].State != store.NoticeOpen || list[1].ID == opened.ID || list[1].PolicyVersion != policyVersion ||
		list[1].DefaultsVersion != defaultsNext || list[1].FlagsVersion != flagsNext ||
		list[1].Version != opened.Version || list[1].Question != opened.Question || list[1].Reason != opened.Reason {
		t.Fatalf("обращения = %+v; want обращение %d заменённым и новое открытое под умолчаниями %s и свёрткой %s с тем же "+
			"вопросом и версией политики %s", list, opened.ID, defaultsNext, flagsNext, policyVersion)
	}
	if delivery, err := f.st.Delivery(ctx, list[1].ID); err != nil || delivery.State != store.DeliveryPending {
		t.Errorf("Delivery(%d) = %+v, %v; want своё событие доставки у нового обращения", list[1].ID, delivery, err)
	}
	if len(f.gh.labeled) != 1 || len(f.gh.unlabeled) != 0 || len(events(t, f)) != count || !labelled(f) {
		t.Errorf("меток %d, снятий %d, метка на месте %t, записей %d (было %d); want без второй метки, снятия и записи",
			len(f.gh.labeled), len(f.gh.unlabeled), labelled(f), len(events(t, f)), count)
	}
	// Повторный шаг без ответа стоит на том же обращении: второго переиздания нет.
	if again := f.step(); again.Stage != store.StageNeedsHuman || strings.Contains(again.Cause, "переиздано") ||
		len(noticesOf(t, f)) != 2 {
		t.Errorf("повторный Step() = %+v, обращений %d; want ожидание без нового переиздания", again, len(noticesOf(t, f)))
	}
	// Ответ по прежнему идентификатору решает ничего; ответ по новому исполняется.
	f.gh.discussion = []github.Comment{answer(opened.ID, notice.ActionReject, headA, "MinistrBob", laterThanEveryCall(f))}
	if held := f.step(); held.Stage != store.StageNeedsHuman || !strings.Contains(held.Cause, "идентификатор устарел") ||
		len(f.gh.unlabeled) != 0 {
		t.Errorf("Step() с ответом по прежнему идентификатору = %+v, снятий %d; want ожидание с причиной об устаревшем "+
			"идентификаторе", held, len(f.gh.unlabeled))
	}
	f.answered(list[1], notice.ActionReject, headA, "MinistrBob")
	if ended := f.step(); ended.Stage != store.StageUnsuccessful || len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Fatalf("Step() с отказом по новому идентификатору = %+v, снятий %d; want попытка без успеха и метка снята",
			ended, len(f.gh.unlabeled))
	}
	if decision, err := f.st.Decision(ctx, list[1].ID); err != nil || !decision.RevokedAt.IsZero() ||
		decision.DefaultsVersion != defaultsNext || decision.FlagsVersion != flagsNext {
		t.Errorf("Decision() = %+v, %v; want неотозванный отказ под умолчаниями %s и свёрткой %s", decision, err,
			defaultsNext, flagsNext)
	}
}

// TestTheAnswerToANoticeOfTheFormerFoldIsTakenBackAndTheQuestionIsAskedAnew covers change 003,
// section 7.5, in the dispatcher: the fold changed while the attempt waited, and the owner
// answered the notice of the former fold before the next step. The step takes the answer and
// takes the decision back with the cause naming the folds; the next step asks anew with a new
// identifier under the fold that stands now.
func TestTheAnswerToANoticeOfTheFormerFoldIsTakenBackAndTheQuestionIsAskedAnew(t *testing.T) {
	f := newFixture(t, 1)
	opened := f.waitsForTheOwnerUnder(defaultsFirst, flagsFirst)
	ctx := context.Background()
	f.changedDefaults()
	f.gh.discussion = []github.Comment{answer(opened.ID, notice.ActionReject, headA, "MinistrBob",
		laterThanEveryCall(f))}
	const revokedByFlags = "решение отозвано: действующие флаги изменились: решение принято при свёртке " + flagsFirst +
		", сейчас " + flagsNext
	held := f.step()
	if held.Stage != store.StageNeedsHuman || held.Cause != revokedByFlags || len(f.gh.unlabeled) != 0 || !labelled(f) {
		t.Fatalf("Step() с ответом при иной свёртке = %+v; want то же ожидание с причиной %q", held, revokedByFlags)
	}
	if decision, err := f.st.Decision(ctx, opened.ID); err != nil || decision.RevokedAt.IsZero() ||
		decision.RevokedBecause != strings.TrimPrefix(revokedByFlags, "решение отозвано: ") {
		t.Errorf("Decision() = %+v, %v; want отказ владельца, снятый по свёртке", decision, err)
	}
	asked := f.step()
	if asked.Stage != store.StageNeedsHuman || asked.Reason != opened.Reason+"; "+revokedByFlags {
		t.Fatalf("Step() после отзыва = %+v; want то же ожидание с причиной отзыва в причине попытки", asked)
	}
	list := noticesOf(t, f)
	if len(list) != 2 || list[0].State != store.NoticeResolved || list[1].State != store.NoticeOpen ||
		list[1].ID == opened.ID || list[1].FlagsVersion != flagsNext || list[1].DefaultsVersion != defaultsNext ||
		list[1].Question != opened.Question || list[1].Version != opened.Version {
		t.Fatalf("обращения = %+v; want решённое обращение %d и новое открытое под свёрткой %s с тем же вопросом и версией",
			list, opened.ID, flagsNext)
	}
}

// TestTheNoticeOfTheFormerPolicyIsIssuedAnewUnderThePolicyThatStandsNow covers the first
// criterion of #173: the policy changed while the attempt waited, and the owner has not answered
// yet. The next step issues the notice anew under the version of the policy that stands now —
// the same question about the same version of the object, with its own identifier —, so the wait
// is not left under a version whose answers are taken back. An answer by the former identifier
// decides nothing; the answer by the new one is taken and executed. The step is no transition: no
// second label, no entry of the journal, and a repeated step finds the same open notice.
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

// TestTheWaitForTheMergeApprovalSurvivesTheChangeOfThePolicy covers the decision of the owner of
// 27.12.2026 on #173 for the approval of the merge (human.pr). Without an answer the notice is
// issued anew at the next step under the version that stands now. An approval given to the
// notice of the former version is taken back by the rule of change 003 before it acts, and the
// merge step asks anew under the version that stands now. In both ways the answer by the new
// notice takes the attempt back to the review, and the merge follows.
func TestTheWaitForTheMergeApprovalSurvivesTheChangeOfThePolicy(t *testing.T) {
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
			var current store.Notice
			if tc.answered {
				// Ответ по прежнему обращению прочитан; решение снято правилом 003 до действия.
				f.answered(opened, notice.ActionApprove, headB, "MinistrBob")
				held := f.step()
				if held.Stage != store.StageNeedsHuman || held.Cause != revokedByPolicy || len(f.gh.unlabeled) != 0 ||
					len(f.gh.merges) != 0 {
					t.Fatalf("Step() с одобрением при иной политике = %+v, снятий %d; want то же ожидание с причиной %q",
						held, len(f.gh.unlabeled), revokedByPolicy)
				}
				if decision, err := f.st.Decision(ctx, opened.ID); err != nil || decision.RevokedAt.IsZero() ||
					!strings.Contains(decision.RevokedBecause, "политика изменилась") {
					t.Errorf("Decision() = %+v, %v; want одобрение, отозванное по смене политики", decision, err)
				}
				// Следующий шаг возвращает попытку в reviewed, где шаг мержа спрашивает заново под действующей версией.
				if back := f.step(); back.Stage != store.StageReviewed || len(f.gh.unlabeled) != 1 {
					t.Fatalf("Step() после отзыва = %+v, снятий %d; want reviewed и метка снята", back, len(f.gh.unlabeled))
				}
				if asked := f.merge(); asked.Stage != store.StageNeedsHuman || len(f.gh.merges) != 0 {
					t.Fatalf("Merge() после отзыва = %+v; want ожидание нового одобрения без запроса мержа", asked)
				}
				list := noticesOf(t, f)
				if len(list) != 2 || list[0].State != store.NoticeResolved || list[1].State != store.NoticeOpen ||
					list[1].Kind != PRKind || list[1].PolicyVersion != policyNext || list[1].Version != headB ||
					list[1].Question != opened.Question || !strings.Contains(list[1].Reason, "политика "+policyNext) {
					t.Fatalf("обращения = %+v; want обращение о мерже спросанным заново под политикой %s", list, policyNext)
				}
				current = list[1]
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
			}

			// Ответ по прежнему идентификатору решает ничего.
			f.answered(opened, notice.ActionApprove, headB, "MinistrBob")
			if held := f.step(); held.Stage != store.StageNeedsHuman ||
				!strings.Contains(held.Cause, "идентификатор устарел") || len(f.gh.merges) != 0 {
				t.Fatalf("Step() с ответом по прежнему идентификатору = %+v; want ожидание с причиной об устаревшем "+
					"идентификаторе", held)
			}
			f.answered(current, notice.ActionApprove, headB, "MinistrBob")
			if decided := f.step(); decided.Stage != store.StageReviewed || decided.SHA != headB || decided.Cause != "" ||
				labelled(f) {
				t.Fatalf("Step() с одобрением по новому идентификатору = %+v; want reviewed по одобрению владельца и метка снята",
					decided)
			}
			if result := f.merge(); result.Stage != store.StageTargetCI || result.Merge != mergeM ||
				len(f.gh.merges) != 1 || f.gh.merges[0].head != headB {
				t.Fatalf("Merge() после одобрения = %+v, запросы %+v; want запрос мержа одобренного %s", result,
					f.gh.merges, headB)
			}
			if decision, err := f.st.Decision(ctx, current.ID); err != nil || !decision.RevokedAt.IsZero() ||
				decision.PolicyVersion != policyNext {
				t.Errorf("Decision() = %+v, %v; want неотозванное одобрение по версии политики %s", decision, err, policyNext)
			}
		})
	}
}

// TestTheServiceLeadsTheTaskThroughTheChangedPolicyToItsNewIssueByTheLabel covers the third
// criterion of #173 as the owner read it on 27.12.2026, by the service and the stand of
// 26.12.2026: the attempt waits for the decision under version A of the policy, the owner
// changes the policy to version B, and the round without an answer issues the notice anew under
// B — the same question and object version, a new identifier —; the rejection by the new
// identifier ends the attempt without success and takes every label of status off the issue:
// status:needs-human and the status:ready that stood next to it. The stand of the poll still
// lists the issue by status:ready, and the label does not issue the task again; the owner takes
// it off and puts it again, and the next round issues the task anew — a new attempt that the
// service leads from the developer's call in the former worktree, with the former pull request.
func TestTheServiceLeadsTheTaskThroughTheChangedPolicyToItsNewIssueByTheLabel(t *testing.T) {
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
	f.gh.issueLabels = []string{queue.DefaultLabel, store.LabelNeedsHuman}

	// Раунд без ответа переиздаёт обращение под действующей версией политики.
	round := s.round()
	if got := stepOf(t, round); got.Stage != store.StageNeedsHuman || !labelled(f) {
		t.Fatalf("раунд без ответа после смены политики: шаг = %+v, метка на месте %t; want %s на месте", got, labelled(f),
			store.StageNeedsHuman)
	}
	list := noticesOf(t, f)
	if len(list) != 2 || list[0].State != store.NoticeSuperseded || list[1].State != store.NoticeOpen ||
		list[1].PolicyVersion != settings.Version || list[1].Version != opened.Version ||
		list[1].Question != opened.Question || list[1].Reason != opened.Reason {
		t.Fatalf("обращения = %+v; want обращение %d заменённым и новое открытое под политикой %s с тем же вопросом и версией",
			list, opened.ID, settings.Version)
	}
	reissued := list[1]

	// Отказ по новому идентификатору: попытка без успеха, с issue сняты обе метки статуса —
	// status:needs-human и status:ready, стоявшая рядом (стенд показывает её всё ещё на месте),
	// — решение не отозвано.
	f.gh.unlabeled, f.gh.removed = nil, nil
	f.gh.discussion = []github.Comment{answer(reissued.ID, notice.ActionReject, reissued.Version, "MinistrBob",
		laterThanEveryCall(f))}
	got := stepOf(t, s.round())
	if got.Stage != store.StageUnsuccessful || !strings.Contains(got.Reason, "прекращено по решению MinistrBob") {
		t.Fatalf("шаг после отказа по новому идентификатору = %+v; want %s по отказу владельца", got,
			store.StageUnsuccessful)
	}
	if len(f.gh.unlabeled) != 2 || labelled(f) || !reflect.DeepEqual(f.gh.removed,
		[]string{store.LabelNeedsHuman, queue.DefaultLabel}) {
		t.Errorf("снятий %d (%v), метка на месте %t; want сняты %s, затем %s", len(f.gh.unlabeled), f.gh.removed,
			labelled(f), store.LabelNeedsHuman, queue.DefaultLabel)
	}
	if decision, err := s.st.Decision(ctx, reissued.ID); err != nil || decision.Action != notice.ActionReject ||
		!decision.RevokedAt.IsZero() || decision.PolicyVersion != settings.Version {
		t.Errorf("Decision() = %+v, %v; want неотозванный отказ по версии политики %s", decision, err, settings.Version)
	}
	task, former := s.taskOf()
	if former.Stage != store.StageUnsuccessful {
		t.Fatalf("попытка = %+v; want %s", former, store.StageUnsuccessful)
	}

	// Метка status:ready, которую стенд опроса ещё показывает на issue, не выдаёт задачу снова:
	// её событие раньше конца попытки.
	if round := s.round(); round.Poll == nil || len(round.Poll.Outcomes) != 1 ||
		round.Poll.Outcomes[0].State != queue.OutcomeRepeated || round.Poll.Outcomes[0].Attempt != former.ID {
		t.Errorf("опрос с оставшейся меткой = %+v; want повтор попытки %d", round.Poll, former.ID)
	}
	if len(f.roles.commands) != 2 {
		t.Errorf("вызовов %d; want 2: повторного вызова нет", len(f.roles.commands))
	}

	// Владелец снял и снова поставил status:ready после конца попытки — явный новый вход.
	ended, err := s.st.AttemptEnded(ctx, former.ID)
	if err != nil {
		t.Fatalf("AttemptEnded() error = %v", err)
	}
	later := ended.Add(time.Minute)
	f.gh.events = append(f.gh.events,
		github.Event{ID: "LE_2", Kind: github.EventUnlabeled, Actor: "MinistrBob", Label: queue.DefaultLabel, At: later},
		github.Event{ID: "LE_3", Kind: github.EventLabeled, Actor: "MinistrBob", Label: queue.DefaultLabel,
			At: later.Add(time.Minute)})

	round = s.round()
	if round.Poll == nil || len(round.Poll.Outcomes) != 1 || round.Poll.Outcomes[0].State != queue.OutcomeReserved ||
		round.Poll.Outcomes[0].Number != 11 || round.Poll.Outcomes[0].Task != task.ID ||
		round.Poll.Outcomes[0].Attempt == former.ID || round.Poll.Outcomes[0].Slot == nil {
		t.Fatalf("опрос после новой постановки метки = %+v; want issue 11 выдана снова новой попыткой задачи %d", round.Poll,
			task.ID)
	}
	issued := stepOf(t, round)
	_, fresh := s.taskOf()
	if fresh.ID != round.Poll.Outcomes[0].Attempt || fresh.Stage != store.StageWaitingPRCI ||
		issued.Stage != store.StageWaitingPRCI || issued.SHA != headA {
		t.Errorf("новая попытка = %+v, шаг = %+v; want попытка %d, которую служба ведёт с вызова developer к %s на %s",
			fresh, issued, round.Poll.Outcomes[0].Attempt, store.StageWaitingPRCI, headA)
	}
	if old, err := s.st.Attempt(ctx, former.ID); err != nil || old.State != store.StateSuperseded ||
		old.Stage != store.StageUnsuccessful || old.Reason != former.Reason {
		t.Errorf("Attempt(прежней) = %+v, %v; want заменённая попытка с прежней стадией и причиной", old, err)
	}
	if input, err := s.st.Input(ctx, task.RepoID, task.IssueID, queue.DefaultLabel); err != nil ||
		input.State != store.InputReserved || input.EventID != "LE_3" || input.AttemptID != fresh.ID {
		t.Errorf("Input() = %+v, %v; want зарезервированный вход с событием LE_3 и новой попыткой %d", input, err, fresh.ID)
	}
	if roles := f.rolesOfCommands(); len(roles) != 3 || roles[2] != runner.RoleDeveloper || len(f.roles.assigned) != 2 {
		t.Errorf("роли вызовов = %q, назначений %d; want developer, reviewer, developer и два вызова Assign в прежнем "+
			"worktree", roles, len(f.roles.assigned))
	}
	if pull, err := s.st.PullRequest(ctx, fresh.ID); err != nil || pull.Number != 7 || pull.HeadSHA != headA {
		t.Errorf("PullRequest(новой попытки) = %+v, %v; want прежний PR #7 на %s", pull, err, headA)
	}

	// Повторный раунд повторяет новую попытку — без третьей выдачи — и ведёт её дальше: CI прошёл,
	// вызван reviewer новой попытки.
	round = s.round()
	if round.Poll.Outcomes[0].State != queue.OutcomeRepeated || round.Poll.Outcomes[0].Attempt != fresh.ID ||
		len(f.roles.commands) != 4 || f.roles.commands[3].Role != runner.RoleReviewer {
		t.Errorf("опрос = %+v, вызовы = %+v; want повтор попытки %d и вызов reviewer", round.Poll, f.roles.commands, fresh.ID)
	}
	calls, err := s.st.AttemptCalls(ctx, fresh.ID)
	if err != nil || len(calls) != 2 || calls[0].Role != runner.RoleDeveloper || calls[1].Role != runner.RoleReviewer {
		t.Errorf("AttemptCalls(новой) = %+v, %v; want вызовы developer и reviewer новой попытки", calls, err)
	}
	if kept, err := s.st.AttemptCalls(ctx, former.ID); err != nil || len(kept) != 2 {
		t.Errorf("AttemptCalls(прежней) = %+v, %v; want её два вызова на месте", kept, err)
	}
	if tasks, err := s.st.Tasks(ctx); err != nil || len(tasks) != 1 {
		t.Errorf("Tasks() = %+v, %v; want одна задача: повторная выдача не создаёт вторую запись задачи", tasks, err)
	}
}
