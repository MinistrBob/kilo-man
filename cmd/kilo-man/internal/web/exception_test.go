package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ended is a way the attempt of task 17 ended without success in the tests of the panel, with
// what the page names for it.
type ended struct {
	name    string
	refused bool
	reason  string
	shown   []string
}

// These are the records of an exception of task 17 in the tests of the panel.
const (
	// stopped17 is the reason of the attempt of task 17 that ended without success.
	stopped17 = "исчерпан предел повторов ревью: 3 из 3; решение КМ: human.exception = false (политика policy-1)"
	// stoppedByTheDefaults17 is the same reason for a project that takes human.exception from
	// the file of the defaults of the installation: the dispatcher names that file by its version.
	stoppedByTheDefaults17 = "исчерпан предел повторов ревью: 3 из 3; решение КМ: human.exception = false (умолчания defaults-1)"
	// cause17 is what failed last before the repeats ran out.
	cause17 = "CI " + head + ": GitHub недоступен: статус 502"
	// refused17 is the comment where the owner refused to continue the task.
	refused17 = "https://github.com/example/tp/issues/17#issuecomment-9"
)

// due is the moment the next repeat of the failed action is due.
var due = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

// endedStore fills the database as waitingStore does and ends the attempt of task 17 without
// success with the reason: by refused the notice is resolved by the refusal of the owner and the
// journal has the entry about the approval that came first; otherwise the notice is withdrawn and
// no decision stands — the coordinator decided by the flag of the human. The count of the repeats
// stays at one spent. It returns the store with the path of its database.
func endedStore(t *testing.T, refused bool, reason string) (*store.Store, string) {
	t.Helper()
	st, path := waitingStore(t)
	ctx := context.Background()
	if refused {
		if _, err := st.Decided(ctx, 3, store.StageReviewing, "решение MinistrBob: продолжить работу над задачей", head); err != nil {
			t.Fatalf("Decided() error = %v", err)
		}
		if _, err := st.ResolveNotice(ctx, 1, store.Answer{Action: "reject", Author: "MinistrBob", CommentID: "IC_9",
			CommentURL: refused17, At: due}); err != nil {
			t.Fatalf("ResolveNotice() error = %v", err)
		}
	} else if err := st.WithdrawNotice(ctx, 1); err != nil {
		t.Fatalf("WithdrawNotice() error = %v", err)
	}
	if err := st.SaveRetry(ctx, store.Retry{AttemptID: 3, Spent: 1, Repeats: 3, DueAt: due, Cause: cause17}); err != nil {
		t.Fatalf("SaveRetry() error = %v", err)
	}
	if _, err := st.SetStage(ctx, 3, store.StageUnsuccessful, reason, head, 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) error = %v", err)
	}
	return st, path
}

// TestCardShowsTheResolutionAndTheAttemptsLeft covers the seventh criterion for the model of the
// card: an attempt that waits for the owner names the wait and the discussion; the repeats of the
// failed action are counted with the limit, the term and the cause; an attempt that ended without
// success names the owner and the action with the comment, or the coordinator by the flag of the
// policy; a task without an exception has neither.
func TestCardShowsTheResolutionAndTheAttemptsLeft(t *testing.T) {
	ctx := context.Background()
	st, path := waitingStore(t)
	waiting, err := readerOf(path).Card(ctx, 3)
	if err != nil || waiting.Question == nil || waiting.Resolution == nil ||
		waiting.Resolution.Source != "ожидание решения владельца: обращение #1, политика policy-1" ||
		waiting.Resolution.Link != "https://github.com/example/tp/issues/17" || waiting.Attempts != nil {
		t.Fatalf("Card(17) в ожидании = %+v, %v; want источник — ожидание решения со ссылкой на обсуждение", waiting, err)
	}
	if err := st.SaveRetry(ctx, store.Retry{AttemptID: 3, Spent: 1, Repeats: 3, DueAt: due, Cause: cause17}); err != nil {
		t.Fatalf("SaveRetry() error = %v", err)
	}
	counted, err := readerOf(path).Card(ctx, 3)
	if want := (&Attempts{Spent: 1, Repeats: 3, Left: 2, DueAt: due, Cause: cause17}); err != nil || counted.Attempts == nil ||
		*counted.Attempts != *want {
		t.Errorf("Card(17).Attempts = %+v, %v; want %+v: оставшиеся попытки со сроком и причиной", counted.Attempts, err, want)
	}
	if plain, err := readerOf(path).Card(ctx, 1); err != nil || plain.Resolution != nil || plain.Attempts != nil {
		t.Errorf("Card(15) = разрешение %+v, попытки %+v, %v; want ни того, ни другого", plain.Resolution, plain.Attempts, err)
	}
	ways := []ended{
		{name: "by the refusal of the owner", refused: true, reason: stopped17,
			shown: []string{"решение владельца MinistrBob: reject", refused17}},
		{name: "by the rule of the policy", reason: stopped17,
			shown: []string{"решение КМ по правилу human.exception = false политики ТП", "https://github.com/example/tp/issues/17"}},
		{name: "by the rule of the defaults of the application", reason: stoppedByTheDefaults17,
			shown: []string{"решение КМ по правилу human.exception = false умолчаний приложения",
				"https://github.com/example/tp/issues/17"}},
	}
	for _, tc := range ways {
		t.Run(tc.name, func(t *testing.T) {
			_, path := endedStore(t, tc.refused, tc.reason)
			card, err := readerOf(path).Card(ctx, 3)
			if err != nil || card.Stage != store.StageUnsuccessful || card.Reason != tc.reason || card.Question != nil ||
				card.Resolution == nil || card.Resolution.Source != tc.shown[0] || card.Resolution.Link != tc.shown[1] {
				t.Fatalf("Card(17) = стадия %q, вопрос %+v, разрешение %+v, %v; want без успеха с источником %q и ссылкой %q",
					card.Stage, card.Question, card.Resolution, err, tc.shown[0], tc.shown[1])
			}
			if card.Attempts == nil || card.Attempts.Left != 2 {
				t.Errorf("Card(17).Attempts = %+v; want счёт, оставшийся с попыткой: 2 из 3", card.Attempts)
			}
		})
	}
	if StageLabel(store.StageUnsuccessful) != "Завершена без успеха" || KindLabel(store.EventDecision) != "решение владельца" {
		t.Errorf("подписи: стадия %q, вид записи %q; want «Завершена без успеха» и «решение владельца»",
			StageLabel(store.StageUnsuccessful), KindLabel(store.EventDecision))
	}
}

// TestCardPageShowsWhyTheAnswerWasNotTaken covers the second remark of the review: when the
// owner's answer was not taken — it was written while a call of a role ran —, the card names
// the cause with the question, in the model and on the page. A wait whose discussion holds no
// answer yet shows no refusal.
func TestCardPageShowsWhyTheAnswerWasNotTaken(t *testing.T) {
	const refused17 = "комментарий https://github.com/example/tp/issues/17#issuecomment-9: написан во время вызова 5 " +
		"роли reviewer (2026-12-17T09:00:00Z — 2026-12-17T09:20:00Z): комментарий вызова роли КМ ответом владельца " +
		"не является — повторите ответ, когда ни одна роль КМ не работает"
	st, path := waitingStore(t)
	ctx := context.Background()
	before, err := readerOf(path).Card(ctx, 3)
	if err != nil || before.Question == nil || before.Question.Refusal != "" {
		t.Fatalf("Card(17) до отказа = вопрос %+v, %v; want вопрос без причины отказа", before.Question, err)
	}
	if err := st.RefuseAnswer(ctx, 1, refused17); err != nil {
		t.Fatalf("RefuseAnswer() error = %v", err)
	}
	card, err := readerOf(path).Card(ctx, 3)
	if err != nil || card.Question == nil || card.Question.Refusal != refused17 {
		t.Fatalf("Card(17) = вопрос %+v, %v; want вопрос с причиной отказа", card.Question, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	handler := Handler(readerOf(path), auth)
	got := get(handler, "/tasks/3", owner, password)
	body := got.Body.String()
	if got.Code != http.StatusOK {
		t.Fatalf("GET /tasks/3 = %d; want 200:\n%s", got.Code, body)
	}
	for _, want := range []string{"Вопрос владельцу", "Ответ не принят", refused17} {
		if !strings.Contains(body, want) {
			t.Errorf("карточка не содержит %q:\n%s", want, body)
		}
	}
	assertNoSecrets(t, body)
	state := get(handler, "/tasks/3/state.json", owner, password)
	var model Card
	if state.Code != http.StatusOK || json.Unmarshal(state.Body.Bytes(), &model) != nil || model.Question == nil ||
		model.Question.Refusal != refused17 {
		t.Errorf("state.json карточки = %s; want вопрос с причиной отказа", state.Body.String())
	}
}

// TestCardPageShowsTheStageWithoutSuccessWithTheResolutionAndTheAttempts covers the seventh
// criterion for the page: the card of the task that ended without success names the stage, the
// source of the decision with the link and the attempts left with the term of the next repeat
// and the cause; the model of the card carries the same; the list has the stage among its
// filters. The refusal of the owner is named with the comment and the entry of the approval
// that came before it.
func TestCardPageShowsTheStageWithoutSuccessWithTheResolutionAndTheAttempts(t *testing.T) {
	ways := []ended{
		{name: "by the rule of the policy", reason: stopped17, shown: []string{
			"решение КМ по правилу human.exception = false политики ТП",
			`<a href="https://github.com/example/tp/issues/17" target="_blank" rel="noopener noreferrer">открыть в GitHub</a>`}},
		{name: "by the rule of the defaults of the application", reason: stoppedByTheDefaults17, shown: []string{
			"решение КМ по правилу human.exception = false умолчаний приложения",
			`<a href="https://github.com/example/tp/issues/17" target="_blank" rel="noopener noreferrer">открыть в GitHub</a>`}},
		{name: "by the refusal of the owner", refused: true, reason: stopped17, shown: []string{
			"решение владельца MinistrBob: reject", `<a href="` + refused17 + `" target="_blank" rel="noopener noreferrer">открыть в GitHub</a>`,
			"На ревью (решение владельца)"}},
	}
	for _, tc := range ways {
		t.Run(tc.name, func(t *testing.T) {
			st, path := endedStore(t, tc.refused, tc.reason)
			if err := st.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			auth, err := NewAuth(owner, writePassword(t, password+"\n"))
			if err != nil {
				t.Fatalf("NewAuth() error = %v", err)
			}
			handler := Handler(readerOf(path), auth)
			got := get(handler, "/tasks/3", owner, password)
			body := got.Body.String()
			if got.Code != http.StatusOK {
				t.Fatalf("GET /tasks/3 = %d; want 200:\n%s", got.Code, body)
			}
			for _, want := range append([]string{"Завершена без успеха", "Решение по исключению", "Источник решения",
				"Оставшиеся попытки", "2 из 3 (потрачено 1)", "следующий повтор не раньше", cause17, tc.reason}, tc.shown...) {
				if !strings.Contains(body, want) {
					t.Errorf("карточка не содержит %q:\n%s", want, body)
				}
			}
			if strings.Contains(body, "Вопрос владельцу") {
				t.Errorf("карточка задачи без ожидания содержит вопрос:\n%s", body)
			}
			assertNoSecrets(t, body)
			state := get(handler, "/tasks/3/state.json", owner, password)
			var card Card
			if state.Code != http.StatusOK || json.Unmarshal(state.Body.Bytes(), &card) != nil ||
				card.Stage != store.StageUnsuccessful || card.Resolution == nil || card.Attempts == nil ||
				card.Attempts.Left != 2 || card.Question != nil {
				t.Errorf("state.json карточки = %s; want стадия без успеха с источником решения и оставшимися попытками",
					state.Body.String())
			}
			list := get(handler, tpTasks+"?stage=unsuccessful", owner, password).Body.String()
			for _, want := range []string{"#17 Задача 17", `href="` + tpTasks + `?stage=unsuccessful"`} {
				if !strings.Contains(list, want) {
					t.Errorf("список по стадии unsuccessful не содержит %q", want)
				}
			}
			for _, unwanted := range []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, "#18"} {
				if strings.Contains(list, unwanted) {
					t.Errorf("список по стадии unsuccessful содержит %q", unwanted)
				}
			}
		})
	}
}
