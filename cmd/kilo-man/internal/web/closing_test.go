package web

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// TestCardShowsTheWaitForTheClosingOfTheIssue covers the panel for the closing of the issue:
// the stage closing has its name and its filter in the list, and the card of the task that
// waits for the owner shows the question of the kind close with the link to the issue. The page
// says that the answer is the closing itself — a line of decision is not needed there.
func TestCardShowsTheWaitForTheClosingOfTheIssue(t *testing.T) {
	if StageLabel(store.StageClosing) != "Ожидание закрытия issue" {
		t.Errorf("StageLabel(%s) = %q; want %q", store.StageClosing, StageLabel(store.StageClosing), "Ожидание закрытия issue")
	}
	st, path := fixedStore(t)
	ctx := context.Background()
	const (
		reason = "результат подтверждён: CI целевой ветки в develop на " + head +
			" успешен; нужно закрытие issue владельцем (human.close_issue = true, политика policy-1)"
		link = "https://github.com/example/tp/issues/17"
	)
	if _, _, err := st.WaitForDecision(ctx, store.Notice{RepoID: "R", AttemptID: 3, Kind: dispatch.CloseKind,
		Object: "issue #17", Version: head, Reason: reason,
		Question: "Закрыть issue #17 как выполненную после результата на " + head + "?",
		Options:  []store.Option{{Action: "approve", Title: "Закрыть issue как выполненная"}}, Number: 17,
		Discussion: link, PolicyVersion: "policy-1"}); err != nil {
		t.Fatalf("WaitForDecision(17, %s) error = %v", dispatch.CloseKind, err)
	}
	if _, err := st.SetStage(ctx, 3, store.StageNeedsHuman, reason, head, 0, ""); err != nil {
		t.Fatalf("SetStage(needs-human) error = %v", err)
	}
	card, err := readerOf(path).Card(ctx, 3)
	if err != nil || card.Question == nil || card.Question.Kind != dispatch.CloseKind ||
		card.Question.Discussion != link || card.Question.Version != head || card.Resolution == nil ||
		card.Resolution.Source != "ожидание решения владельца: обращение #1, политика policy-1" ||
		card.Resolution.Link != link {
		t.Errorf("Card(17) в ожидании закрытия issue = %+v, %v; want вопрос вида close со ссылкой на issue и источником ожидания",
			card, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	handler := Handler(readerOf(path), auth)
	// Страница карточки — документ; модель несёт вопрос вида close со ссылкой на issue — по ней
	// приложение рисует «открыть issue в GitHub» и ответ — само закрытие issue (TaskCard.test.ts
	// of ui/).
	assertDocument(t, get(handler, "/tasks/3", owner, password))
	state := get(handler, "/tasks/3/state.json", owner, password)
	var shown Card
	if err := json.Unmarshal(state.Body.Bytes(), &shown); state.Code != http.StatusOK || err != nil || shown.Question == nil ||
		shown.Question.Kind != dispatch.CloseKind || shown.Question.Discussion != link ||
		shown.Question.Version != head || len(shown.Question.Options) != 1 ||
		shown.Question.Options[0].Title != "Закрыть issue как выполненная" || shown.Resolution == nil ||
		shown.Resolution.Link != link {
		t.Errorf("GET /tasks/3/state.json = %d, %s; want вопрос вида close со ссылкой на issue и источником ожидания",
			state.Code, state.Body.String())
	}
	assertNoSecrets(t, state.Body.String())
	// Стадия closing имеет свой пункт счётчиков фильтра — из него приложение строит вкладку
	// фильтра со ссылкой …?stage=closing (addresses.test.ts of ui/).
	overview := overviewOf(t, handler, tpState)
	found := false
	for _, counter := range overview.Nav.Stages {
		found = found || counter.Stage == store.StageClosing
	}
	if !found {
		t.Errorf("GET %s: в счётчиках стадий нет пункта %s; want вкладка фильтра списка строится из него", tpState, store.StageClosing)
	}
	assertDocument(t, get(handler, tpTasks+"?stage=closing", owner, password))
}
