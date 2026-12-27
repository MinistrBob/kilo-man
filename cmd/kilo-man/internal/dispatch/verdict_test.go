package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

const remarkScenario = "новое | OPEN | при повторном запуске создаётся вторая запись"

// reviewing opens the pull request on A, runs the developer, lets prepare shape the discussion
// of the pull request and runs the checks with the call of the reviewer whose output is given.
func (f *fixture) reviewing(output string, prepare func()) Result {
	f.t.Helper()
	f.openPull(headA)
	f.step()
	if prepare != nil {
		prepare()
	}
	f.roles.nextOutput = output
	return f.step()
}

func TestReviewerVerdictIsRecordedOnlyWhenCommentMatchesTheCall(t *testing.T) {
	inCall := func(call store.Call) time.Time { return call.StartedAt }
	before := func(call store.Call) time.Time { return call.StartedAt.Add(-time.Minute) }
	after := func(call store.Call) time.Time { return call.FinishedAt.Add(time.Minute) }
	fail := verdictBlock(Fail, headA, remarkScenario)

	tests := []struct {
		name      string
		output    string
		comment   bool
		author    string
		body      string
		stamp     func(call store.Call) time.Time
		wantError string
	}{
		{name: "author is another account", output: reviewerOutput(fail, commentA), comment: true,
			author: "someone", body: fail, stamp: inCall, wantError: "автор комментария someone"},
		{name: "created before the call", output: reviewerOutput(fail, commentA), comment: true,
			author: reviewer, body: fail, stamp: before, wantError: "вне интервала вызова"},
		{name: "created after the call", output: reviewerOutput(fail, commentA), comment: true,
			author: reviewer, body: fail, stamp: after, wantError: "вне интервала вызова"},
		{name: "comment names other HEAD", output: reviewerOutput(fail, commentA), comment: true,
			author: reviewer, body: verdictBlock(Fail, headB, remarkScenario), stamp: inCall,
			wantError: "HEAD вердикта " + headB + " отличается от SHA " + headA + ", на который выдан reviewer"},
		{name: "comment without marker", output: reviewerOutput(fail, commentA), comment: true,
			author: reviewer, body: "FAIL на " + headA, stamp: inCall, wantError: "не содержит маркер"},
		{name: "comment is missing", output: reviewerOutput(fail, commentA), wantError: "отсутствует в PR #7"},
		{name: "output names other HEAD", output: reviewerOutput(verdictBlock(Fail, headB, remarkScenario), commentA),
			comment: true, author: reviewer, body: verdictBlock(Fail, headB, remarkScenario), stamp: inCall,
			wantError: "HEAD вердикта " + headB + " отличается от SHA " + headA + ", на который выдан reviewer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.openPull(headA)
			f.step()
			f.roles.nextOutput = tc.output
			if tc.comment {
				f.publishComment(commentA, "IC_kwDAAA", tc.author, tc.body, tc.stamp)
			}
			result := f.step()
			if result.Stage != store.StageReviewing || result.SHA != headA || !strings.Contains(result.Reason, tc.wantError) {
				t.Errorf("Step() = %+v; want %s на %s с причиной %q", result, store.StageReviewing, headA, tc.wantError)
			}
			f.expectStage(store.StageReviewing, headA, tc.wantError)
			if _, err := f.st.Reviews(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Reviews() = %v; want %v: вердикт не записывается", err, store.ErrNotFound)
			}
			if _, err := f.st.Remarks(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Remarks() = %v; want %v", err, store.ErrNotFound)
			}
			if len(f.roles.commands) != 2 {
				t.Errorf("запущено %d вызовов; want 2: developer и reviewer", len(f.roles.commands))
			}
		})
	}

	// The comment of the verdict in the pull request confirms the call by itself: the output of
	// the call needs neither the block nor the link.
	for _, tc := range []struct{ name, output string }{
		{"output without block", reviewerOutput("готово", commentA)},
		{"output without link", reviewerOutput(fail, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			result := f.reviewing(tc.output, func() {
				f.publishComment(commentA, "IC_kwDAAA", reviewer, fail, inCall)
			})
			if result.Stage != store.StageRework || result.SHA != headA || !strings.Contains(result.Reason, "FAIL") {
				t.Errorf("Step() = %+v; want rework на %s: комментарий в PR подтверждает вердикт", result, headA)
			}
		})
	}

	t.Run("PASS without a launched call", func(t *testing.T) {
		// Комментарий PASS лежит в PR с минуты до запуска: вызова reviewer ещё не было, и
		// диспетчер запускает reviewer, а не верит комментарию, и вердикт не записывается.
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		if _, err := f.st.SetStage(context.Background(), f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
			t.Fatalf("SetStage(reviewing) error = %v", err)
		}
		pass := verdictBlock(Pass, headA)
		f.gh.pull.Comments = []github.Comment{{ID: "IC_pass", Author: reviewer, Body: pass, URL: commentA,
			CreatedAt: time.Now().Add(-time.Minute)}}
		result := f.step()
		if result.Stage != store.StageReviewing || result.SHA != headA || !strings.Contains(result.Reason, "не подтверждён") {
			t.Errorf("Step() = %+v; want reviewing на %s с неподтверждённым вердиктом", result, headA)
		}
		f.expectStage(store.StageReviewing, headA, "не подтверждён")
		if _, err := f.st.Reviews(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Reviews() = %v; want %v: PASS без запущенного вызова не записывается", err, store.ErrNotFound)
		}
		if len(f.roles.commands) != 2 || f.roles.commands[1].Role != runner.RoleReviewer {
			t.Errorf("запущено %d вызовов; want второй вызов — reviewer в свежей сессии", len(f.roles.commands))
		}
	})
}

func TestOutputLinksCorroborateTheVerdictComment(t *testing.T) {
	const quoted = "https://github.com/example/tp/pull/7#issuecomment-9"
	fail := verdictBlock(Fail, headA, remarkScenario)
	// Вывод называет две ссылки: за комментарием вердикта — цитата прежнего пункта.
	output := reviewerOutput(fail, commentA) + reviewerOutput("исходный пункт: "+quoted, "")
	inCall := func(call store.Call) time.Time { return call.StartedAt }

	// Комментарий вердикта есть в PR: цитате не нужно ни быть в PR, ни быть последней ссылкой.
	f := newFixture(t, 0)
	result := f.reviewing(output, func() {
		f.publishComment(commentA, "IC_AAAA", reviewer, fail, inCall)
	})
	if result.Stage != store.StageRework || !strings.Contains(result.Reason, commentA) {
		t.Errorf("Step() = %+v; want rework по комментарию вердикта %s, цитата %s не подставляется", result, commentA, quoted)
	}

	// Из двух кандидатов вывод называет тот, на который ссылается: цитата и есть вердикт.
	f = newFixture(t, 0)
	result = f.reviewing(output, func() {
		f.publishComment(quoted, "IC_9999", reviewer, fail, inCall)
	})
	if result.Stage != store.StageRework || !strings.Contains(result.Reason, quoted) {
		t.Errorf("Step() = %+v; want rework по комментарию %s, который называет вывод", result, quoted)
	}

	// Вывод называет только чужой комментарий: кандидат в PR подтверждается и без упоминания в
	// выводе — тот же исход, что у вывода без ссылок и у непрочитанного вывода (рекомендация 1 раунда 3).
	f = newFixture(t, 0)
	result = f.reviewing(reviewerOutput("исходный пункт: "+quoted, ""), func() {
		f.gh.pull.Comments = []github.Comment{{ID: "IC_9999", Author: "someone", Body: fail, URL: quoted,
			CreatedAt: time.Now()}}
		f.publishComment(commentA, "IC_AAAA", reviewer, fail, inCall)
	})
	if result.Stage != store.StageRework || !strings.Contains(result.Reason, commentA) {
		t.Errorf("Step() = %+v; want rework по кандидату %s из PR: вывод без ссылок на кандидата подтверждению не мешает",
			result, commentA)
	}

	// Из двух кандидатов в PR вердиктом становится созданный последним, а не последний в ответе
	// GitHub: здесь более поздний комментарий стоит первым, а второй создан раньше в той же секунде.
	f = newFixture(t, 0)
	later := verdictBlock(Fail, headA, remarkScenario)
	result = f.reviewing(reviewerOutput(later, ""), func() {
		f.roles.afterCall = func(call store.Call) {
			f.gh.pull.Comments = []github.Comment{
				{ID: "IC_9999", Author: reviewer, Body: later, URL: quoted, CreatedAt: call.StartedAt},
				{ID: "IC_AAAA", Author: reviewer, Body: fail, URL: commentA, CreatedAt: call.StartedAt.Truncate(time.Second)},
			}
		}
	})
	if result.Stage != store.StageRework || !strings.Contains(result.Reason, quoted) {
		t.Errorf("Step() = %+v; want rework по комментарию %s, созданному последним", result, quoted)
	}
}

func TestVerdictCommentIsChosenFromThePullRequestNotFromTheLastLink(t *testing.T) {
	const passB = prURL + "#issuecomment-31"
	// Повторное ревью по образцу стенда: FAIL на A, доработка, push B, новый вызов reviewer. Он
	// публикует PASS на B и в конце вывода ссылается на прежний пункт замечания — комментарий
	// FAIL первого ревью; «последняя ссылка» вывода ведёт не на вердикт.
	secondReview := func(t *testing.T, author string) (*fixture, Result) {
		t.Helper()
		f := newFixture(t, 1)
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		earlier := f.gh.pull.Comments[0]
		earlier.CreatedAt = time.Now().Add(-time.Hour)
		if issued := f.step(); issued.Stage != store.StageRework {
			t.Fatalf("Step() с выдачей доработки = %+v; want rework", issued)
		}
		f.openPull(headB)
		f.gh.pull.Comments = []github.Comment{earlier}
		if result := f.step(); result.Stage != store.StageWaitingPRCI || result.SHA != headB {
			t.Fatalf("Step() после push B = %+v; want waiting-pr-ci на %s", result, headB)
		}
		pass := verdictBlock(Pass, headB, commentA+"#1 | FIXED | тест TestRework проходит на "+headB)
		f.roles.nextOutput = reviewerOutput(pass, passB) + reviewerOutput("исправлен пункт "+commentA, "")
		f.publishComment(passB, "IC_BBBB", author, pass, func(call store.Call) time.Time { return call.StartedAt })
		return f, f.step()
	}

	f, result := secondReview(t, reviewer)
	if result.Stage != store.StageReviewed || result.SHA != headB || !strings.Contains(result.Reason, "PASS") ||
		!strings.Contains(result.Reason, passB) {
		t.Errorf("Step() = %+v; want reviewed на %s по комментарию PASS %s в интервале вызова", result, headB, passB)
	}
	reviews, err := f.st.Reviews(context.Background(), f.attempt.ID)
	if err != nil || len(reviews) != 2 || reviews[1].Verdict != Pass || reviews[1].CommentURL != passB ||
		reviews[1].CallID != f.roles.calls[3].ID {
		t.Errorf("Reviews() = %+v, %v; want FAIL первого ревью и PASS второго по комментарию %s", reviews, err, passB)
	}

	// Комментарий PASS другого автора не подходит, прежний FAIL вне интервала — тем более:
	// попытка остаётся в reviewing, вердикт второго вызова не записывается.
	if f, result := secondReview(t, "someone"); result.Stage != store.StageReviewing || result.SHA != headB ||
		!strings.Contains(result.Reason, "автор комментария someone") {
		t.Errorf("Step() = %+v; want reviewing: комментарий PASS опубликован другим автором", result)
	} else if reviews, err := f.st.Reviews(context.Background(), f.attempt.ID); err != nil || len(reviews) != 1 {
		t.Errorf("Reviews() = %+v, %v; want только ревью первого вызова", reviews, err)
	}
}

func TestFollowUpItemIsReadWithPunctuationBetweenLinkAndNumber(t *testing.T) {
	const failComment = prURL + "#issuecomment-21"
	const passComment = prURL + "#issuecomment-22"
	const itemX = "новое | OPEN | пункт X: при повторном запуске создаётся вторая запись"
	const itemY = "новое | OPEN | пункт Y: тест не различает две причины"
	const fixX = "FIXED | тест TestX проходит на " + headB
	const dropY = "DISMISSED | проверка не нужна: docs/spec.md"
	inCall := func(call store.Call) time.Time { return call.StartedAt }

	// reviewOnB ведёт попытку по образцу сквозной приёмки #17: FAIL на A с пунктами first одного
	// комментария, доработка, push B и PASS повторного ревью на B с пунктами next.
	reviewOnB := func(t *testing.T, first, next []string) (*fixture, Result) {
		t.Helper()
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		fail := verdictBlock(Fail, headA, first...)
		f.publishComment(failComment, "IC_AAAA", reviewer, fail, inCall)
		f.roles.nextOutput = reviewerOutput(fail, failComment)
		f.step()
		f.pushDuringRework(headB)
		f.step()
		f.expectStage(store.StageWaitingPRCI, headB, "")
		pass := verdictBlock(Pass, headB, next...)
		f.publishComment(passComment, "IC_BBBB", reviewer, pass, inCall)
		f.roles.nextOutput = reviewerOutput(pass, passComment)
		return f, f.step()
	}
	// records возвращает записи замечаний попытки по ключам и её ревью.
	records := func(t *testing.T, f *fixture) (map[string]store.Remark, []store.Review) {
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

	// Роль пишет исходный пункт со знаками препинания между ссылкой и номером — так reviewer при
	// сквозной приёмке #17 назвал «<ссылка>, пункт 1». Подтверждённый PASS закрывает оба пункта.
	for _, form := range []struct{ name, x, y string }{
		{"comma after the link", ", пункт 1", ", пункт 2"},
		{"number in brackets", " (пункт 1)", " (пункт 2)"},
		{"dash before the number", " — п. 1", " — п. 2"},
	} {
		t.Run(form.name, func(t *testing.T) {
			f, result := reviewOnB(t, []string{itemX, itemY},
				[]string{failComment + form.x + " | " + fixX, failComment + form.y + " | " + dropY})
			f.expectStage(store.StageReviewed, headB, "reviewer: PASS на "+headB)
			if result.Stage != store.StageReviewed || result.SHA != headB {
				t.Errorf("Step() = %+v; want reviewed на %s", result, headB)
			}
			if len(f.gh.labeled) != 0 || len(f.gh.labels) != 0 {
				t.Errorf("метки = %v, запросы = %v; want без метки %s: подтверждённый PASS — не вопрос к человеку",
					f.gh.labels, f.gh.labeled, store.LabelNeedsHuman)
			}
			byKey, reviews := records(t, f)
			if len(byKey) != 2 || len(reviews) != 2 || reviews[1].Verdict != Pass ||
				reviews[1].CommentURL != passComment {
				t.Fatalf("записи = %+v, ревью = %+v; want две записи прежних пунктов, FAIL на A и PASS на B", byKey, reviews)
			}
			// Статус каждого пункта пришёл в запись его исходного пункта на новом HEAD.
			if x, y := byKey[failComment+"#1"], byKey[failComment+"#2"]; x.Status != Fixed ||
				x.Scenario != "тест TestX проходит на "+headB || y.Status != Dismissed ||
				y.Scenario != "проверка не нужна: docs/spec.md" || x.SHA != headB || y.SHA != headB ||
				x.ReviewID != reviews[1].ID || y.ReviewID != reviews[1].ID {
				t.Errorf("X = %+v, Y = %+v; want FIXED и DISMISSED на %s от ревью с PASS", x, y, headB)
			}
		})
	}

	// Ссылка без номера — и с запятой после неё — ведёт к единственной записи комментария.
	t.Run("link without a number", func(t *testing.T) {
		f, _ := reviewOnB(t, []string{itemX}, []string{failComment + ", | " + fixX})
		f.expectStage(store.StageReviewed, headB, "reviewer: PASS на "+headB)
		byKey, reviews := records(t, f)
		if len(byKey) != 1 || len(reviews) != 2 {
			t.Fatalf("записи = %+v, ревью = %+v; want единственная запись, FAIL на A и PASS на B", byKey, reviews)
		}
		if x := byKey[failComment+"#1"]; x.Status != Fixed || x.SHA != headB || x.ReviewID != reviews[1].ID {
			t.Errorf("запись = %+v; want %s#1 закрыта FIXED на %s", x, failComment, headB)
		}
		if len(f.gh.labels) != 0 {
			t.Errorf("метки = %v; want без метки %s", f.gh.labels, store.LabelNeedsHuman)
		}
	})

	// Номер вне записей комментария ведёт к неоднозначным пунктам в любом оформлении, как и ссылка
	// без номера при двух записях комментария: вердикт подтверждён, но к замечаниям ничего не применено.
	for _, form := range []string{", пункт 7", " (пункт 7)", " — п. 7", ","} {
		t.Run("ambiguous "+form, func(t *testing.T) {
			f, _ := reviewOnB(t, []string{itemX, itemY}, []string{failComment + form + " | " + fixX})
			f.expectStage(store.StageNeedsHuman, headB, "неоднозначные пункты вердикта")
			byKey, reviews := records(t, f)
			if x, y := byKey[failComment+"#1"], byKey[failComment+"#2"]; len(byKey) != 2 || len(reviews) != 2 ||
				x.Status != Open || y.Status != Open || x.ReviewID != reviews[0].ID || y.ReviewID != reviews[0].ID {
				t.Errorf("X = %+v, Y = %+v, ревью = %+v; want обе записи прежними, без третьей", x, y, reviews)
			}
			if labels := f.gh.labels; len(labels) != 1 || labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v; want метка %s", labels, store.LabelNeedsHuman)
			}
		})
	}

	// Граница этой правки: у комментария одна запись, и ссылка без номера ведёт к ней — а номер вне
	// записей остаётся неоднозначным в любом оформлении. Неизвестный номер не становится ссылкой без
	// номера: запись #1 остаётся открытой, несмотря на FIXED в подтверждённом PASS.
	for _, form := range []string{"#7", ", пункт 7", " (пункт 7)", " — п. 7"} {
		t.Run("number outside the single record "+form, func(t *testing.T) {
			f, _ := reviewOnB(t, []string{itemX}, []string{failComment + form + " | " + fixX})
			f.expectStage(store.StageNeedsHuman, headB, "неоднозначные пункты вердикта")
			byKey, reviews := records(t, f)
			if len(byKey) != 1 || len(reviews) != 2 || reviews[1].Verdict != Pass {
				t.Fatalf("записи = %+v, ревью = %+v; want одна запись прежнего пункта, FAIL на A и PASS на B", byKey, reviews)
			}
			if x := byKey[failComment+"#1"]; x.Status != Open || x.SHA != headA || x.ReviewID != reviews[0].ID ||
				x.Scenario != "пункт X: при повторном запуске создаётся вторая запись" {
				t.Errorf("запись = %+v; want %s#1 OPEN от ревью на %s: FIXED по номеру вне записей не применён", x, failComment, headA)
			}
			if labels := f.gh.labels; len(labels) != 1 || labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v; want метка %s", labels, store.LabelNeedsHuman)
			}
		})
	}
}

func TestConfirmedFailSavesVerdictWithRemarksAndGoesToRework(t *testing.T) {
	f := newFixture(t, 0)
	// Два новых пункта одного комментария вердикта: ключи — комментарий и номер в нём.
	fail := verdictBlock(Fail, headA, remarkScenario, "«новое» | FIXED | тест TestSecond проходит на "+headA)
	result := f.reviewing(reviewerOutput(fail, commentA), func() {
		f.publishComment(commentA, "IC_kwDAAA", reviewer, fail, func(call store.Call) time.Time { return call.StartedAt })
	})
	f.expectStage(store.StageRework, headA, "reviewer: FAIL на "+headA)
	if result.Stage != store.StageRework || result.SHA != headA || !strings.Contains(result.Reason, "замечаний 2") ||
		!strings.Contains(result.Reason, commentA) {
		t.Errorf("Step() = %+v; want rework на %s с числом замечаний и ссылкой", result, headA)
	}

	ctx := context.Background()
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 1 {
		t.Fatalf("Reviews() = %+v, %v; want одно ревью", reviews, err)
	}
	review := reviews[0]
	call := f.roles.calls[1]
	if review.CallID != call.ID || review.AttemptID != f.attempt.ID || review.Number != 7 || review.SHA != headA ||
		review.Verdict != Fail || review.CommentID != "IC_kwDAAA" || review.CommentURL != commentA ||
		review.Author != reviewer || !review.CreatedAt.Equal(call.StartedAt) || review.ID == 0 {
		t.Errorf("Review = %+v; want FAIL вызова %d на %s с комментарием %s", review, call.ID, headA, commentA)
	}
	remarks, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil || len(remarks) != 2 {
		t.Fatalf("Remarks() = %+v, %v; want 2 замечания", remarks, err)
	}
	byKey := map[string]store.Remark{}
	for _, remark := range remarks {
		byKey[remark.Key] = remark
	}
	if got := byKey[commentA+"#1"]; got.Scenario != "при повторном запуске создаётся вторая запись" ||
		got.Status != Open || got.SHA != headA || got.ReviewID != review.ID || got.UpdatedAt.IsZero() {
		t.Errorf("замечание 1 = %+v; want ключ %s#1, OPEN на %s, ревью %d", got, commentA, headA, review.ID)
	}
	if got := byKey[commentA+"#2"]; got.Scenario != "тест TestSecond проходит на "+headA ||
		got.Status != Fixed || got.SHA != headA || got.ReviewID != review.ID {
		t.Errorf("замечание 2 = %+v; want ключ %s#2, FIXED", got, commentA)
	}
	events, err := f.st.Events(ctx, f.attempt.ID)
	if err != nil || len(events) != 3 {
		t.Fatalf("Events() = %+v, %v; want 3 записи", events, err)
	}
	if last := events[2]; last.Stage != store.StageRework || last.CallID != call.ID || last.Role != runner.RoleReviewer ||
		last.SHA != headA || !strings.Contains(last.Reason, "FAIL") {
		t.Errorf("Events()[последняя] = %+v; want переход в rework с вызовом reviewer на %s", last, headA)
	}
}

func TestConfirmedPassEndsTheWorkOnTheCommit(t *testing.T) {
	f := newFixture(t, 0)
	pass := verdictBlock(Pass, headA)
	result := f.reviewing(reviewerOutput(pass, commentA), func() {
		f.publishComment(commentA, "IC_pass", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
	})
	if result.Stage != store.StageReviewed || result.SHA != headA || !strings.Contains(result.Reason, "PASS") ||
		!strings.Contains(result.Reason, commentA) {
		t.Errorf("Step() = %+v; want reviewed на %s со ссылкой на комментарий", result, headA)
	}
	f.expectStage(store.StageReviewed, headA, "reviewer: PASS")
	ctx := context.Background()
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 1 || reviews[0].Verdict != Pass || reviews[0].CallID != f.roles.calls[1].ID ||
		reviews[0].SHA != headA {
		t.Errorf("Reviews() = %+v, %v; want PASS вызова reviewer на %s", reviews, err, headA)
	}
	if _, err := f.st.Remarks(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Remarks() = %v; want %v: у PASS без замечаний нет записей", err, store.ErrNotFound)
	}
	// Повторный шаг ничего не выдаёт.
	again := f.step()
	if again != result || len(f.roles.commands) != 2 {
		t.Errorf("повторный Step() = %+v, вызовов %d; want тот же результат и 2 вызова", again, len(f.roles.commands))
	}
}

func TestUnconfirmedVerdictIsRecheckedWithoutNewCall(t *testing.T) {
	f := newFixture(t, 0)
	fail := verdictBlock(Fail, headA, remarkScenario)
	result := f.reviewing(reviewerOutput(fail, commentA), func() {
		f.publishComment(commentA, "IC_kwDAAA", "someone", fail, func(call store.Call) time.Time { return call.StartedAt })
	})
	if result.Stage != store.StageReviewing || !strings.Contains(result.Reason, "автор комментария someone") {
		t.Fatalf("Step() = %+v; want reviewing с причиной об авторе", result)
	}

	// Комментарий исправлен: тот же вызов сверяется заново, нового вызова нет.
	f.gh.pull.Comments[0].Author = reviewer
	result = f.step()
	if result.Stage != store.StageRework || !strings.Contains(result.Reason, "FAIL") {
		t.Errorf("Step() = %+v; want rework после подтверждения", result)
	}
	if len(f.roles.commands) != 2 || len(f.roles.calls) != 2 {
		t.Errorf("вызовов %d, %d; want 2 и 2: повторная сверка не запускает reviewer", len(f.roles.commands), len(f.roles.calls))
	}
	reviews, err := f.st.Reviews(context.Background(), f.attempt.ID)
	if err != nil || len(reviews) != 1 || reviews[0].CallID != f.roles.calls[1].ID {
		t.Errorf("Reviews() = %+v, %v; want вердикт прежнего вызова reviewer", reviews, err)
	}
}

func TestParseVerdictReadsTheLastBlock(t *testing.T) {
	first := verdictBlock(Pass, headA)
	last := verdictBlock(Fail, headB, remarkScenario, "«новое» | NEEDS-HUMAN | спорное требование",
		"не замечание", "2. только две | части")
	got, ok := parseVerdict("отчёт\n" + first + "\n" + last + "\n" + "https://github.com/example/tp/pull/7#issuecomment-21")
	if !ok || got.Kind != Fail || got.Head != headB || got.CI != "passed" || len(got.Remarks) != 2 {
		t.Fatalf("parseVerdict() = %+v, %v; want FAIL на %s с двумя замечаниями", got, ok, headB)
	}
	if got.Remarks[0] != (Remark{Number: 1, Source: "новое", Status: Open, Scenario: "при повторном запуске создаётся вторая запись"}) ||
		got.Remarks[1] != (Remark{Number: 2, Source: "«новое»", Status: NeedsHuman, Scenario: "спорное требование"}) {
		t.Errorf("Remarks = %+v; want разобранные пункты 1 и 2", got.Remarks)
	}
	for _, text := range []string{
		"",
		"VERDICT: PASS\nHEAD: " + headA,
		verdictMarker + "\nVERDICT: PASS\n",
		verdictMarker + "\nVERDICT: MAYBE\nHEAD: " + headA,
	} {
		if got, ok := parseVerdict(text); ok {
			t.Errorf("parseVerdict(%q) = %+v; want отказ", text, got)
		}
	}
	if got, ok := parseVerdict(verdictMarker + "\nVERDICT: fail\nHEAD: " + headA + "\nCI: Failed\n"); !ok ||
		got.Kind != Fail || got.CI != "failed" {
		t.Errorf("parseVerdict() в ином регистре = %+v, %v; want FAIL с CI failed", got, ok)
	}
}

func TestParseItemRefReadsTheSourceOfARemark(t *testing.T) {
	const comment = "https://github.com/example/tp/pull/7#issuecomment-21"
	for _, tc := range []struct {
		source string
		want   itemRef
	}{
		{"новое", itemRef{fresh: true}},
		{"«новое»", itemRef{fresh: true}},
		{"", itemRef{fresh: true}},
		{"New", itemRef{fresh: true}},
		{"замечание к тесту", itemRef{}},
		{comment, itemRef{link: comment}},
		{comment + "#2", itemRef{link: comment, number: 2}},
		{comment + " п. 2", itemRef{link: comment, number: 2}},
		{comment + " п.2", itemRef{link: comment, number: 2}},
		{"«" + comment + " пункт 2»", itemRef{link: comment, number: 2}},
		// Знаки препинания между ссылкой и номером — оформление предложения, а не пункта.
		{comment + ", пункт 2", itemRef{link: comment, number: 2}},
		{comment + " (пункт 2)", itemRef{link: comment, number: 2}},
		{comment + " — п. 2", itemRef{link: comment, number: 2}},
		{comment + ", п. 2", itemRef{link: comment, number: 2}},
		{comment + " (п. 2)", itemRef{link: comment, number: 2}},
		{comment + " — пункт 2", itemRef{link: comment, number: 2}},
		{"«" + comment + ", пункт 2»", itemRef{link: comment, number: 2}},
		{comment + "#2,", itemRef{link: comment, number: 2}},
		// Ссылка без номера остаётся ссылкой без номера и со знаком препинания рядом.
		{comment + ",", itemRef{link: comment}},
		{comment + ".", itemRef{link: comment}},
		// Слова после ссылки, которые не называют номер, пунктом не считаются.
		{comment + ", и ещё", itemRef{}},
		{comment + " (второй пункт)", itemRef{}},
		{comment + ", пункт 0", itemRef{}},
		{comment + " и ещё", itemRef{}},
		{comment + "#0", itemRef{}},
		{"https://github.com/example/tp/issues/7#issuecomment-21", itemRef{}},
		{"https://github.com/example/tp/pull/7#issuecomment-x", itemRef{}},
	} {
		if got := parseItemRef(tc.source); got != tc.want {
			t.Errorf("parseItemRef(%q) = %+v; want %+v", tc.source, got, tc.want)
		}
	}
}

func TestRemarkKeysFollowTheOriginalItem(t *testing.T) {
	const c21 = "https://github.com/example/tp/pull/7#issuecomment-21"
	const c9 = "https://github.com/example/tp/pull/7#issuecomment-9"
	const c30 = "https://github.com/example/tp/pull/7#issuecomment-30"
	one := []store.Remark{{Key: c9 + "#1", Status: Open}}
	two := []store.Remark{{Key: c21 + "#1", Status: Open}, {Key: c21 + "#2", Status: Open}}

	// «новое» и явный номер пункта дают ключ исходного комментария; ссылка без номера при двух
	// записях комментария неоднозначна.
	remarks := []Remark{{Number: 1, Source: "новое"}, {Number: 2, Source: c21 + "#1"},
		{Number: 3, Source: c9 + " п. 1"}, {Number: 4, Source: c21}}
	keys, ambiguous := remarkKeys(remarks, c30, append(append([]store.Remark{}, one...), two...), nil)
	if len(ambiguous) != 1 || ambiguous[0].Number != 4 ||
		strings.Join(keys, "|") != strings.Join([]string{c30 + "#1", c21 + "#1", c9 + "#1", ""}, "|") {
		t.Errorf("remarkKeys() = %q, неоднозначные %+v; want ключи по исходным пунктам и один неоднозначный", keys, ambiguous)
	}
	// Ссылка без номера при двух записях комментария неоднозначна.
	if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c21}}, c9, two, nil); len(ambiguous) != 1 || keys[0] != "" {
		t.Errorf("remarkKeys(ссылка без номера, две записи) = %q, %+v; want неоднозначный пункт", keys, ambiguous)
	}
	// Ссылка без номера при единственной записи комментария ведёт к ней.
	if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c9}}, c9, one, nil); len(ambiguous) != 0 || keys[0] != c9+"#1" {
		t.Errorf("remarkKeys(ссылка без номера, одна запись) = %q, %+v; want %s#1", keys, ambiguous, c9)
	}
	// Ссылка без номера ведёт к единственной записи комментария и со знаком препинания после
	// ссылки, как его пишет роль.
	for _, source := range []string{c9, c9 + ",", c9 + "."} {
		if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: source}}, c9, one, nil); len(ambiguous) != 0 ||
			keys[0] != c9+"#1" {
			t.Errorf("remarkKeys(%q) = %q, %+v; want %s#1", source, keys, ambiguous, c9)
		}
	}
	// Знаки между ссылкой и номером ведут к той же записи, что и «URL пункт 2».
	for _, source := range []string{c21 + " пункт 2", c21 + ", пункт 2", c21 + " (пункт 2)", c21 + " — п. 2"} {
		if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: source}}, c30, two, nil); len(ambiguous) != 0 ||
			keys[0] != c21+"#2" {
			t.Errorf("remarkKeys(%q) = %q, %+v; want %s#2", source, keys, ambiguous, c21)
		}
	}
	// Номер вне записей комментария остаётся неоднозначным и в таком оформлении: третью запись
	// он не создаёт, а ссылкой без номера не становится.
	for _, source := range []string{c21 + "#7", c21 + ", пункт 7", c21 + " (пункт 7)", c21 + " — п. 7"} {
		if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: source}}, c30, two, nil); len(ambiguous) != 1 ||
			keys[0] != "" {
			t.Errorf("remarkKeys(%q) = %q, %+v; want неоднозначный пункт", source, keys, ambiguous)
		}
	}
	// У комментария с одной записью ссылка без номера ведёт к ней, а номер вне записей — нет:
	// неизвестный номер не становится ссылкой без номера, ключ остаётся пустым.
	single := []store.Remark{{Key: c21 + "#1", Status: Open}}
	if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c21 + ","}}, c30, single, nil); len(ambiguous) != 0 ||
		keys[0] != c21+"#1" {
		t.Errorf("remarkKeys(ссылка без номера, одна запись) = %q, %+v; want %s#1", keys, ambiguous, c21)
	}
	for _, source := range []string{c21 + "#7", c21 + ", пункт 7", c21 + " (пункт 7)", c21 + " — п. 7"} {
		if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: source}}, c30, single, nil); len(ambiguous) != 1 ||
			ambiguous[0].Number != 1 || keys[0] != "" {
			t.Errorf("remarkKeys(%q) = %q, %+v; want неоднозначный пункт и пустой ключ", source, keys, ambiguous)
		}
	}
	// Ссылка без записи и источник без ссылки неоднозначны; два пункта одного вердикта на одну запись — тоже.
	for _, remarks := range [][]Remark{
		{{Number: 1, Source: c21}},
		{{Number: 1, Source: "к тесту"}},
		{{Number: 1, Source: c9 + "#1"}},
		{{Number: 1, Source: c21 + "#1"}, {Number: 2, Source: c21 + "#1"}},
	} {
		if _, ambiguous := remarkKeys(remarks, c30, nil, nil); len(ambiguous) == 0 {
			t.Errorf("remarkKeys(%+v) без неоднозначных; want неоднозначный пункт", remarks)
		}
	}
	// Явный номер вне записей комментария не создаёт третью запись: пункт неоднозначен.
	if _, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c21 + "#7"}}, c30, two, nil); len(ambiguous) != 1 {
		t.Errorf("remarkKeys(номер вне записей): неоднозначные %+v; want один неоднозначный пункт", ambiguous)
	}
	if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c21 + "#2"}}, c30, two, nil); len(ambiguous) != 0 || keys[0] != c21+"#2" {
		t.Errorf("remarkKeys(номер в записях) = %q, %+v; want %s#2", keys, ambiguous, c21)
	}
}

// TestRemarkKeysReadTheEarlierVerdictFromTheDiscussion covers the verdict that follows up on
// a verdict the dispatcher did not store: the records hold nothing of the earlier comment, the
// discussion carries it with its items. A number the comment has makes the key from the link
// and the number — the record is made by this verdict —; a number outside its items, a link
// without a number to a comment with two items, and a link to a comment the discussion does
// not carry as a verdict stay ambiguous.
func TestRemarkKeysReadTheEarlierVerdictFromTheDiscussion(t *testing.T) {
	const c21 = "https://github.com/example/tp/pull/7#issuecomment-21"
	const c9 = "https://github.com/example/tp/pull/7#issuecomment-9"
	const c30 = "https://github.com/example/tp/pull/7#issuecomment-30"
	earlier := earlierVerdicts{
		c21: {Kind: Fail, Head: headA, Remarks: []Remark{
			{Number: 1, Status: Open, Source: "новое", Scenario: "первый"},
			{Number: 2, Status: Open, Source: "новое", Scenario: "второй"},
		}},
		c9: {Kind: Fail, Head: headA, Remarks: []Remark{{Number: 1, Status: Open, Source: "новое", Scenario: "один"}}},
	}
	// Номер внутри пунктов прежнего комментария даёт ключ из ссылки и номера.
	keys, ambiguous := remarkKeys([]Remark{
		{Number: 1, Source: c21 + ", пункт 2"},
		{Number: 2, Source: c21 + "#1"},
		{Number: 3, Source: c9},
		{Number: 4, Source: "новое"},
	}, c30, nil, earlier)
	if len(ambiguous) != 0 || strings.Join(keys, "|") != strings.Join([]string{c21 + "#2", c21 + "#1", c9 + "#1", c30 + "#4"}, "|") {
		t.Errorf("remarkKeys() = %q, неоднозначные %+v; want ключи пунктов прежних комментариев и нового пункта", keys, ambiguous)
	}
	// Записи прежнего комментария и обсуждение ведут к одному ключу.
	if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c21 + ", пункт 1"}}, c30,
		[]store.Remark{{Key: c21 + "#1", Status: Open}}, earlier); len(ambiguous) != 0 || keys[0] != c21+"#1" {
		t.Errorf("remarkKeys(запись и обсуждение) = %q, %+v; want %s#1", keys, ambiguous, c21)
	}
	// Номер вне пунктов комментария, ссылка без номера при двух пунктах, ссылка на комментарий
	// без вердикта в обсуждении и два пункта вердикта на один прежний пункт остаются неоднозначными.
	for _, remarks := range [][]Remark{
		{{Number: 1, Source: c21 + "#7"}},
		{{Number: 1, Source: c21 + ", пункт 7"}},
		{{Number: 1, Source: c21}},
		{{Number: 1, Source: c21 + ","}},
		{{Number: 1, Source: c30 + "#1"}},
		{{Number: 1, Source: c21 + "#1"}, {Number: 2, Source: c21 + ", пункт 1"}},
	} {
		if _, ambiguous := remarkKeys(remarks, c30, nil, earlier); len(ambiguous) != 1 {
			t.Errorf("remarkKeys(%+v): неоднозначные %+v; want один неоднозначный пункт", remarks, ambiguous)
		}
	}
	// Ссылка без номера к комментарию с одним пунктом называет этот пункт.
	if keys, ambiguous := remarkKeys([]Remark{{Number: 1, Source: c9 + ","}}, c30, nil, earlier); len(ambiguous) != 0 ||
		keys[0] != c9+"#1" {
		t.Errorf("remarkKeys(ссылка без номера, один пункт) = %q, %+v; want %s#1", keys, ambiguous, c9)
	}
}

func TestCommentURLsAndOutputText(t *testing.T) {
	const c21 = "https://github.com/example/tp/pull/7#issuecomment-21"
	const c5 = "https://github.com/example/tp/pull/7#issuecomment-5"
	text := "см. " + c21 + ") и https://github.com/example/tp/actions/runs/1 снова " + c21 + ", потом " + c5 + "."
	// Повтор не убирается: последняя ссылка — последняя в тексте, а не последняя уникальная.
	if got := commentURLs(text); strings.Join(got, "|") != strings.Join([]string{c21, c21, c5}, "|") {
		t.Errorf("commentURLs() = %q; want %s, %s, %s", got, c21, c21, c5)
	}
	for _, text := range []string{"нет ссылок", "https://github.com/example/tp/issues/7#issuecomment-21",
		"https://github.com/example/tp/pull/7#issuecomment-"} {
		if got := commentURLs(text); len(got) != 0 {
			t.Errorf("commentURLs(%q) = %q; want пусто: подходит только …/pull/<N>#issuecomment-<цифры>", text, got)
		}
	}

	event := func(text string) string {
		line, _ := json.Marshal(map[string]any{"type": "text", "part": map[string]string{"type": "text", "text": text}})
		return string(line)
	}
	output := "warning: профиль устарел\r\n" + event("первая часть\nвторая строка") + "\n" +
		`{"type":"finish","text":"конец"}` + "\n" + `{"type":"tool","part":{"type":"tool","tool":"bash"}}` + "\n"
	got := outputText([]byte(output))
	if want := "warning: профиль устарел\nпервая часть\nвторая строка\nконец\n"; got != want {
		t.Errorf("outputText() = %q; want %q", got, want)
	}
	if got := outputText(nil); got != "" {
		t.Errorf("outputText(nil) = %q; want пусто", got)
	}
}

func TestReviewerMessageAndReworkMessageFormats(t *testing.T) {
	// Сообщение ревью называет формат вердикта и одним предложением — ожидаемый вид исходного
	// пункта; сообщение доработки перечисляет ключи.
	if !strings.Contains(VerdictFormat, verdictMarker+"\nVERDICT: PASS | FAIL\nHEAD:") {
		t.Errorf("формат вердикта начинается иначе: %q", VerdictFormat)
	}
	const itemForm = "<ссылка на комментарий>, пункт N"
	review := reviewMessage(store.Task{Number: 11, Title: "Доработка в том же PR"},
		store.PullRequest{Number: 7, URL: prURL}, headB, Config{Reviewer: reviewer, Base: base})
	const sentence = "Исходный пункт записывай в виде `" + itemForm +
		"` — ссылка на комментарий прежнего вердикта и номер пункта после неё."
	if !strings.Contains(review, sentence) {
		t.Errorf("сообщение ревью не содержит предложение о виде исходного пункта %q:\n%s", sentence, review)
	}
	// Названный вид диспетчер читает: ссылка на комментарий и номер пункта после неё.
	example := strings.NewReplacer("<ссылка на комментарий>", commentA, "N", "2").Replace(itemForm)
	if got := parseItemRef(example); got != (itemRef{link: commentA, number: 2}) {
		t.Errorf("parseItemRef(%q) = %+v; want вид из сообщения ревью: ссылка %s и номер 2", example, got, commentA)
	}
	message := reworkMessage(store.PullRequest{Number: 7, URL: prURL}, headA, commentA,
		[]store.Remark{{Key: commentA + "#1", Status: Open, Scenario: "создаётся вторая запись"}},
		[]string{"lint: failure (timed_out) " + jobURL}, Config{Branch: branch, Worktree: "/w", Base: base})
	for _, want := range []string{"PR #7", prURL, headA, "Комментарий вердикта reviewer: " + commentA,
		"lint: failure (timed_out) " + jobURL, commentA + "#1", "создаётся вторая запись", Open, branch, "/w",
		"ответь комментарием в PR"} {
		if !strings.Contains(message, want) {
			t.Errorf("сообщение доработки не содержит %q:\n%s", want, message)
		}
	}
	empty := reworkMessage(store.PullRequest{Number: 7, URL: prURL}, headA, "", nil, nil, Config{})
	if !strings.Contains(empty, "Упавшие проверки:\n- нет\n") || !strings.Contains(empty, "Замечания reviewer:\n- нет\n") ||
		strings.Contains(empty, "Комментарий вердикта") {
		t.Errorf("сообщение доработки без замечаний, сбоев и вердикта = %q; want явные «нет» без ссылки на вердикт", empty)
	}
}
