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
			wantError: "с теми же VERDICT и HEAD"},
		{name: "comment without marker", output: reviewerOutput(fail, commentA), comment: true,
			author: reviewer, body: "FAIL на " + headA, stamp: inCall, wantError: "не содержит маркер"},
		{name: "comment is missing", output: reviewerOutput(fail, commentA), wantError: "отсутствует в PR #7"},
		{name: "output names other HEAD", output: reviewerOutput(verdictBlock(Fail, headB, remarkScenario), commentA),
			comment: true, author: reviewer, body: verdictBlock(Fail, headB, remarkScenario), stamp: inCall,
			wantError: "HEAD вердикта " + headB + " отличается от HEAD PR " + headA},
		{name: "output without block", output: reviewerOutput("готово", commentA), comment: true,
			author: reviewer, body: fail, stamp: inCall, wantError: "не содержит блок вердикта"},
		{name: "output without link", output: reviewerOutput(fail, ""), wantError: "не называет комментарий вердикта"},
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

	t.Run("PASS without a launched call", func(t *testing.T) {
		// Комментарий PASS уже лежит в PR, но вызова reviewer не было: диспетчер запускает
		// reviewer, а не верит комментарию, и вердикт не записывается.
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		if _, err := f.st.SetStage(context.Background(), f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
			t.Fatalf("SetStage() error = %v", err)
		}
		pass := verdictBlock(Pass, headA)
		f.gh.pull.Comments = []github.Comment{{ID: "IC_pass", Author: reviewer, Body: pass, URL: commentA,
			CreatedAt: time.Now()}}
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

func TestLastCommentLinkOfTheOutputNamesTheVerdictComment(t *testing.T) {
	const quoted = "https://github.com/example/tp/pull/7#issuecomment-9"
	fail := verdictBlock(Fail, headA, remarkScenario)
	// Вывод называет две ссылки: вердикт публикуется по последней, более ранняя — цитата.
	output := reviewerOutput(fail, commentA) + reviewerOutput("исходный пункт: "+quoted, "")
	inCall := func(call store.Call) time.Time { return call.StartedAt }

	f := newFixture(t, 0)
	result := f.reviewing(output, func() {
		f.publishComment(commentA, "IC_AAAA", reviewer, fail, inCall)
	})
	if result.Stage != store.StageReviewing || !strings.Contains(result.Reason, quoted+" отсутствует в PR #7") {
		t.Errorf("Step() = %+v; want reviewing: последняя ссылка %s не найдена, прежняя не подставляется", result, quoted)
	}

	f = newFixture(t, 0)
	result = f.reviewing(output, func() {
		f.publishComment(quoted, "IC_9999", reviewer, fail, inCall)
	})
	if result.Stage != store.StageRework || !strings.Contains(result.Reason, quoted) {
		t.Errorf("Step() = %+v; want rework по комментарию последней ссылки %s", result, quoted)
	}
}

func TestConfirmedFailSavesVerdictWithRemarksAndGoesToRework(t *testing.T) {
	f := newFixture(t, 0)
	const earlier = "https://github.com/example/tp/pull/7#issuecomment-9"
	fail := verdictBlock(Fail, headA, remarkScenario, earlier+" | FIXED | тест TestSecond проходит на "+headA)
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
		t.Errorf("замечание «новое» = %+v; want ключ %s#1, OPEN на %s, ревью %d", got, commentA, headA, review.ID)
	}
	if got := byKey[earlier+"#2"]; got.Scenario != "тест TestSecond проходит на "+headA ||
		got.Status != Fixed || got.SHA != headA || got.ReviewID != review.ID {
		t.Errorf("замечание со ссылкой = %+v; want ключ %s#2, FIXED", got, earlier)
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

func TestRemarkKeyNamesTheItemInsideThePullRequest(t *testing.T) {
	const comment = "https://github.com/example/tp/pull/7#issuecomment-21"
	for _, tc := range []struct {
		source, want string
	}{
		{"новое", comment + "#1"},
		{"«новое»", comment + "#1"},
		{"", comment + "#1"},
		{"замечание к тесту", comment + "#1"},
		{"https://github.com/example/tp/pull/7#issuecomment-9", "https://github.com/example/tp/pull/7#issuecomment-9#1"},
		{"https://github.com/example/tp/pull/7#issuecomment-9#3", "https://github.com/example/tp/pull/7#issuecomment-9#3"},
	} {
		if got := remarkKey(Remark{Number: 1, Source: tc.source}, comment); got != tc.want {
			t.Errorf("remarkKey(%q) = %q; want %q", tc.source, got, tc.want)
		}
	}
}

func TestCommentURLsAndOutputText(t *testing.T) {
	text := "см. https://github.com/example/tp/pull/7#issuecomment-21) и https://github.com/example/tp/actions/runs/1 " +
		"снова https://github.com/example/tp/pull/7#issuecomment-21, потом https://github.com/example/tp/pull/7#issuecomment-5."
	if got := commentURLs(text); strings.Join(got, "|") != "https://github.com/example/tp/pull/7#issuecomment-21|https://github.com/example/tp/pull/7#issuecomment-5" {
		t.Errorf("commentURLs() = %q", got)
	}
	if got := commentURLs("нет ссылок"); len(got) != 0 {
		t.Errorf("commentURLs() без ссылок = %q", got)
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
	// Сообщение ревью называет формат вердикта; сообщение доработки перечисляет ключи.
	if !strings.Contains(VerdictFormat, verdictMarker+"\nVERDICT: PASS | FAIL\nHEAD:") {
		t.Errorf("формат вердикта начинается иначе: %q", VerdictFormat)
	}
	message := reworkMessage(store.PullRequest{Number: 7, URL: prURL}, headA,
		[]store.Remark{{Key: commentA + "#1", Status: Open, Scenario: "создаётся вторая запись"}},
		[]string{"lint: failure (timed_out) " + jobURL}, Config{Branch: branch, Worktree: "/w", Base: base})
	for _, want := range []string{"PR #7", prURL, headA, "lint: failure (timed_out) " + jobURL, commentA + "#1",
		"создаётся вторая запись", Open, branch, "/w", "ответь комментарием в PR"} {
		if !strings.Contains(message, want) {
			t.Errorf("сообщение доработки не содержит %q:\n%s", want, message)
		}
	}
	empty := reworkMessage(store.PullRequest{Number: 7, URL: prURL}, headA, nil, nil, Config{})
	if !strings.Contains(empty, "Упавшие проверки:\n- нет\n") || !strings.Contains(empty, "Замечания reviewer:\n- нет\n") {
		t.Errorf("сообщение доработки без замечаний и сбоев = %q; want явные «нет»", empty)
	}
}
