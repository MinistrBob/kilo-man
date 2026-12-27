package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Items of a verdict of the reviewer and the ways the next round follows up on them, as the
// reviewer writes them: the link to the comment of the first verdict with the number of the item.
const (
	itemOne  = "новое | OPEN | пункт 1: в ветке нет теста на --model"
	itemTwo  = "новое | OPEN | пункт 2: расхождение --merge-method не проверено"
	question = " | NEEDS-HUMAN | строка 1 таблицы контракта: какой путь описывает причина после мержа?"
	stands   = " | OPEN | HEAD не менялся с прежнего вердикта"
	fixed    = " | FIXED | на " + headB + ": TestTheCommands проходит, CI passed"
)

// unconfirmedFail opens the pull request on A and runs the first review so that the FAIL of the
// reviewer comes out a second after its call ended: the verdict is not confirmed, nothing of it
// is stored, and the attempt stands in the reviewing with the entry about the call. The comment
// stays in the discussion, as GitHub keeps it: the next round follows up on its items.
func unconfirmedFail(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	first := verdictBlock(Fail, headA, itemOne, itemTwo)
	f.publishComment(commentA, "IC_AAAA", reviewer, first, func(call store.Call) time.Time {
		return call.FinishedAt.Add(time.Second)
	})
	f.roles.nextOutput = reviewerOutput(first, commentA)
	f.step()
	f.expectStage(store.StageReviewing, headA, "вне интервала вызова")
	if reviews, err := f.st.Reviews(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Reviews() = %+v, %v; want %v: вердикт вне интервала вызова не записывается", reviews, err, store.ErrNotFound)
	}
	return f
}

// nextVerdict publishes the verdict of the reviewer on commit during the next call of the
// reviewer, gives the stand-in the output of that call naming the comment, and runs the step
// that takes the result of the call.
func nextVerdict(f *fixture, kind, commit, link, id string, items ...string) Result {
	f.t.Helper()
	block := verdictBlock(kind, commit, items...)
	f.publishComment(link, id, reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, link)
	return f.step()
}

// records returns the remarks of the attempt by their keys and its reviews.
func records(t *testing.T, f *fixture) (map[string]store.Remark, []store.Review) {
	t.Helper()
	ctx := context.Background()
	remarks, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil {
		t.Fatalf("Remarks() error = %v", err)
	}
	byKey := map[string]store.Remark{}
	for _, remark := range remarks {
		byKey[remark.Key] = remark
	}
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil {
		t.Fatalf("Reviews() error = %v", err)
	}
	return byKey, reviews
}

// TestAFollowUpVerdictReadsTheItemsOfAVerdictTheDispatcherDidNotStore covers the verdict of the
// second round when the first verdict left no record: the reviewer follows up on the items of
// its first comment by the link to it, and the dispatcher places every item by the discussion
// of the pull request — the comment of the reviewer's account with the verdict block —, not
// only by the records it keeps. A FAIL with open follow-ups goes to the rework, a FAIL with a
// question asks the owner, and a PASS that marks the items FIXED with an evidence ends the work
// on the commit; none of them is «неоднозначные пункты вердикта».
func TestAFollowUpVerdictReadsTheItemsOfAVerdictTheDispatcherDidNotStore(t *testing.T) {
	t.Run("FAIL with open follow-ups goes to the rework", func(t *testing.T) {
		f := unconfirmedFail(t)
		got := nextVerdict(f, Fail, headA, commentB, "IC_BBBB", commentA+", пункт 1"+stands, commentA+", пункт 2"+stands)
		f.expectStage(store.StageRework, headA, "reviewer: FAIL на "+headA)
		if !strings.Contains(got.Reason, "замечаний 2 ("+commentB+")") || strings.Contains(got.Reason, "неоднозначные") {
			t.Errorf("Step() = %+v; want rework по FAIL на %s с двумя замечаниями и без неоднозначных пунктов", got, headA)
		}
		byKey, reviews := records(t, f)
		if len(byKey) != 2 || len(reviews) != 1 || reviews[0].Verdict != Fail || reviews[0].CommentURL != commentB {
			t.Fatalf("записи = %+v, ревью = %+v; want две записи пунктов первого комментария и FAIL второго", byKey, reviews)
		}
		// Оба пункта лежат на записях первого комментария со статусом второго вердикта.
		for _, key := range []string{commentA + "#1", commentA + "#2"} {
			if item := byKey[key]; item.Status != Open || item.SHA != headA || item.ReviewID != reviews[0].ID ||
				!strings.HasSuffix(item.Scenario, "HEAD не менялся с прежнего вердикта") {
				t.Errorf("запись %s = %+v; want OPEN на %s от ревью со вторым вердиктом и сценарием второго раунда", key, item, headA)
			}
		}
		// Доработка получает оба пункта с ключами первого комментария и ссылку на второй.
		f.step()
		if roles := f.rolesOfCommands(); len(roles) != 4 || roles[3] != runner.RoleDeveloper {
			t.Fatalf("роли = %q; want developer, reviewer, reviewer, developer", roles)
		}
		for _, want := range []string{"Комментарий вердикта reviewer: " + commentB, commentA + "#1", commentA + "#2", "статус: " + Open} {
			if !strings.Contains(f.roles.commands[3].Message, want) {
				t.Errorf("сообщение доработки не содержит %q:\n%s", want, f.roles.commands[3].Message)
			}
		}
	})

	t.Run("FAIL with a question for the owner asks the owner", func(t *testing.T) {
		f := unconfirmedFail(t)
		got := nextVerdict(f, Fail, headA, commentB, "IC_BBBB", commentA+", пункт 1"+stands, commentA+", пункт 2"+question)
		f.expectStage(store.StageNeedsHuman, headA, "reviewer: вопрос к владельцу на "+headA)
		if strings.Contains(got.Reason, "неоднозначные") || !strings.Contains(got.Reason, "какой путь описывает причина после мержа") {
			t.Errorf("Step() = %+v; want needs-human с вопросом владельцу, а не неоднозначными пунктами", got)
		}
		byKey, _ := records(t, f)
		if x, y := byKey[commentA+"#1"], byKey[commentA+"#2"]; x.Status != Open || y.Status != NeedsHuman {
			t.Errorf("записи = %+v; want пункт 1 OPEN и пункт 2 NEEDS-HUMAN", byKey)
		}
		if len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman || len(f.roles.commands) != 3 {
			t.Errorf("метки = %v, роли = %q; want метка %s и без доработки", f.gh.labels, f.rolesOfCommands(),
				store.LabelNeedsHuman)
		}
	})

	t.Run("PASS with FIXED follow-ups ends the work on the commit", func(t *testing.T) {
		// Разработчик отправил исправление, пока вердикт первого ревью не был подтверждён: на новом
		// HEAD повторное ревью помечает оба пункта первого комментария FIXED со ссылкой на него.
		// Комментарий первого вердикта остаётся в обсуждении.
		f := unconfirmedFail(t)
		f.gh.pull.HeadSHA = headB
		f.step()
		f.expectStage(store.StageWaitingPRCI, headB, "")
		nextVerdict(f, Pass, headB, commentB, "IC_BBBB", commentA+", пункт 1"+fixed, commentA+", пункт 2"+fixed)
		f.expectStage(store.StageReviewed, headB, "reviewer: PASS на "+headB)
		if len(f.gh.labels) != 0 {
			t.Errorf("метки = %v; want без метки: подтверждённый PASS — не вопрос к человеку", f.gh.labels)
		}
		byKey, reviews := records(t, f)
		if len(byKey) != 2 || len(reviews) != 1 || reviews[0].Verdict != Pass || reviews[0].CommentURL != commentB {
			t.Fatalf("записи = %+v, ревью = %+v; want две записи пунктов первого комментария и PASS на %s", byKey, reviews, headB)
		}
		for _, key := range []string{commentA + "#1", commentA + "#2"} {
			if item := byKey[key]; item.Status != Fixed || item.SHA != headB || item.ReviewID != reviews[0].ID {
				t.Errorf("запись %s = %+v; want FIXED на %s от ревью с PASS", key, item, headB)
			}
		}
		if decision := f.admit(); !decision.Admitted || decision.Expected != headB || len(decision.Reasons) != 0 {
			t.Errorf("Admit() = %+v; want допустим: исход обоих пунктов подтверждён на %s", decision, headB)
		}
	})
}

// TestContinueAfterAStopInTheReviewAppliesTheStoredVerdictWithoutANewReview covers the answer
// «продолжить» after a stop in the reviewing that a confirmed verdict made: the verdict of the
// call is stored, and the next step applies it again instead of calling the reviewer on the same
// HEAD — a new review would publish the same verdict. While the verdict leads to the human, the
// attempt waits again with the same cause and no new call; once the discussion says what the
// dispatcher can place, the same verdict leads on, still without a new review.
func TestContinueAfterAStopInTheReviewAppliesTheStoredVerdictWithoutANewReview(t *testing.T) {
	f := newFixture(t, 1)
	f.withPolicy(true)
	f.openPull(headA)
	f.step()
	// Пункт ссылается на номер вне пунктов собственного комментария: вердикт подтверждён и
	// сохранён, но пункт не помещается на запись.
	broken := commentA + "#7 | FIXED | тест TestSecond проходит на " + headA
	stopped := nextVerdict(f, Fail, headA, commentA, "IC_AAAA", itemOne, broken)
	f.expectStage(store.StageNeedsHuman, headA, "неоднозначные пункты вердикта")
	calls := len(f.roles.commands)
	// goOn answers the open notice of the exception with the decision to go on: the attempt
	// returns to the reviewing.
	goOn := func() store.Notice {
		t.Helper()
		open := openNoticeOf(t, f, ExceptionKind)
		f.gh.issueLabels = []string{store.LabelNeedsHuman}
		f.gh.discussion = []github.Comment{answer(open.ID, "approve", headA, "MinistrBob", laterThanEveryCall(f))}
		if returned := f.step(); returned.Stage != store.StageReviewing || returned.SHA != headA {
			t.Fatalf("Step() после решения = %+v; want возврат в reviewing на %s", returned, headA)
		}
		return open
	}

	// Шаг в reviewing применяет сохранённый вердикт: он ведёт к человеку с той же причиной, а
	// нового вызова reviewer нет.
	first := goOn()
	again := f.step()
	if again.Stage != store.StageNeedsHuman || again.Reason != stopped.Reason || len(f.roles.commands) != calls {
		t.Fatalf("Step() после решения = %+v, команд %d (было %d); want то же ожидание без нового ревью",
			again, len(f.roles.commands), calls)
	}
	notices := noticesOf(t, f)
	if len(notices) != 2 || notices[0].ID != first.ID || notices[0].State != store.NoticeResolved ||
		notices[1].State != store.NoticeOpen || notices[1].Reason != stopped.Reason {
		t.Errorf("обращения = %+v; want решённое обращение и новое открытое с той же причиной", notices)
	}

	// Владелец исправил комментарий вердикта в обсуждении и снова продолжил: вердикт того же
	// вызова ведёт в доработку — по-прежнему без нового ревью.
	f.gh.pull.Comments[0].Body = verdictBlock(Fail, headA, itemOne, "новое | FIXED | тест TestSecond проходит на "+headA)
	goOn()
	got := f.step()
	f.expectStage(store.StageRework, headA, "reviewer: FAIL на "+headA)
	if got.SHA != headA || len(f.roles.commands) != calls {
		t.Errorf("Step() = %+v, команд %d (было %d); want rework по исправленному вердикту без нового ревью",
			got, len(f.roles.commands), calls)
	}
	byKey, reviews := records(t, f)
	if len(reviews) != 1 || len(byKey) != 2 {
		t.Fatalf("записи = %+v, ревью = %+v; want одно ревью и две записи", byKey, reviews)
	}
	if x, y := byKey[commentA+"#1"], byKey[commentA+"#2"]; x.Status != Open || y.Status != Fixed ||
		x.ReviewID != reviews[0].ID || y.ReviewID != reviews[0].ID {
		t.Errorf("записи = %+v; want пункт 1 OPEN и пункт 2 FIXED от единственного ревью", byKey)
	}
	if granted, err := f.st.Granted(context.Background(), f.attempt.ID); err != nil || granted {
		t.Errorf("Granted() = %t, %v; want false: запись о решении больше не последняя", granted, err)
	}
}

// TestContinueAfterAQuestionOfTheReviewerCallsTheReviewerAnewWithTheDecision covers the other
// stop in the reviewing: the verdict asks the owner, and the answer of the owner is what the
// next review needs. The reviewer is called again on the same HEAD, and the message of the call
// names the decision of the owner and the question the verdict asked: the repeat is not the
// same review.
func TestContinueAfterAQuestionOfTheReviewerCallsTheReviewerAnewWithTheDecision(t *testing.T) {
	f := newFixture(t, 0)
	f.withPolicy(true)
	f.openPull(headA)
	f.step()
	const asks = "новое | NEEDS-HUMAN | повторять ли выдачу при ошибке записи?"
	stopped := nextVerdict(f, Fail, headA, commentA, "IC_AAAA", asks)
	f.expectStage(store.StageNeedsHuman, headA, "reviewer: вопрос к владельцу на "+headA)
	calls := len(f.roles.commands)
	open := openNoticeOf(t, f, ExceptionKind)
	f.gh.issueLabels = []string{store.LabelNeedsHuman}
	f.gh.discussion = []github.Comment{answer(open.ID, "approve", headA, "MinistrBob", laterThanEveryCall(f))}
	if returned := f.step(); returned.Stage != store.StageReviewing {
		t.Fatalf("Step() после решения = %+v; want возврат в reviewing", returned)
	}
	// Новый вызов reviewer читает ответ владельца: вопрос стал открытым пунктом, FAIL ведёт в
	// доработку.
	const resolved = commentA + ", пункт 1 | OPEN | следовать ответу владельца: повторять выдачу"
	next := nextVerdict(f, Fail, headA, commentB, "IC_BBBB", resolved)
	f.expectStage(store.StageRework, headA, "reviewer: FAIL на "+headA)
	if next.SHA != headA || len(f.roles.commands) != calls+1 ||
		f.roles.commands[len(f.roles.commands)-1].Role != runner.RoleReviewer {
		t.Fatalf("Step() после решения = %+v, роли = %q; want новый вызов reviewer на %s с ответом владельца",
			next, f.rolesOfCommands(), headA)
	}
	message := f.roles.commands[len(f.roles.commands)-1].Message
	for _, want := range []string{"решение MinistrBob: продолжить работу над задачей (" + f.gh.discussion[0].URL + ")",
		strings.TrimPrefix(stopped.Reason, "reviewer: "), "HEAD: " + headA} {
		if !strings.Contains(message, want) {
			t.Errorf("сообщение ревью не содержит %q:\n%s", want, message)
		}
	}
	if len(f.gh.labels) != 0 || len(f.gh.unlabeled) != 1 {
		t.Errorf("метки = %v, снятий %d; want метка снята решением и не поставлена снова", f.gh.labels, len(f.gh.unlabeled))
	}
}

// TestVerdictsBeforeReadsTheEarlierVerdictsOfTheReviewer covers what the dispatcher takes from
// the discussion for the items a remark may follow up on: the verdict blocks of the comments of
// the reviewer's account, by the link to the comment, without the comment of the verdict being
// placed and without the comments that carry no verdict.
func TestVerdictsBeforeReadsTheEarlierVerdictsOfTheReviewer(t *testing.T) {
	const other = prURL + "#issuecomment-40"
	block := verdictBlock(Fail, headA, itemOne, itemTwo)
	comments := []github.Comment{
		{ID: "IC_AAAA", Author: reviewer, Body: block, URL: commentA},
		{ID: "IC_BBBB", Author: reviewer, Body: verdictBlock(Pass, headB), URL: commentB},
		{ID: "IC_CCCC", Author: "someone", Body: block, URL: commentC},
		{ID: "IC_DDDD", Author: reviewer, Body: "отчёт разработчика", URL: other},
	}
	earlier := verdictsBefore(comments, reviewer, commentB)
	if len(earlier) != 1 {
		t.Fatalf("verdictsBefore() = %+v; want один прежний вердикт: %s", earlier, commentA)
	}
	if verdict := earlier[commentA]; verdict.Kind != Fail || verdict.Head != headA || len(verdict.Remarks) != 2 {
		t.Errorf("verdictsBefore()[%s] = %+v; want FAIL на %s с двумя пунктами", commentA, verdict, headA)
	}
	if _, own := earlier[commentB]; own {
		t.Errorf("verdictsBefore() содержит комментарий самого вердикта %s", commentB)
	}
}
