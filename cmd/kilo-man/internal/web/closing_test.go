package web

import (
	"context"
	"net/http"
	"strings"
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
	page := get(handler, "/tasks/3", owner, password)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /tasks/3 = %d; want 200", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"Ожидание решения владельца", "#1 (close_issue)",
		"Закрыть issue #17 как выполненную после результата на",
		`<a href="` + link + `" target="_blank" rel="noopener noreferrer">открыть issue в GitHub</a>`, "Ответ — само закрытие issue как выполненной"} {
		if !strings.Contains(body, want) {
			t.Errorf("карточка не содержит %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Ответ — комментарий в обсуждении строкой вида") {
		t.Errorf("карточка вида close просит строку решения; want ответ — само закрытие issue:\n%s", body)
	}
	assertNoSecrets(t, body)
	if list := get(handler, tpTasks, owner, password); list.Code != http.StatusOK ||
		!strings.Contains(list.Body.String(), `href="`+tpTasks+`?stage=closing"`) {
		t.Errorf("GET %s = %d; want 200 с фильтром стадии %s в списке", tpTasks, list.Code, store.StageClosing)
	}
}
