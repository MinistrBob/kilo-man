package web

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// TestTheListLosesTheTaskWhoseAttemptEndedByAClosingOutsideTheService covers the panel for the
// attempt that ended because the owner closed its pull request or its issue by hand: while the
// attempt stood in the reviewed stage the list showed the task among the active ones, the merge
// waited for; once the dispatcher ended the attempt, the row left the active stages and stands
// as ended, the card asks nothing and names the closing as the source of the end — not a rule of
// the policy — with the link to what was closed, and the end is an entry of the history.
func TestTheListLosesTheTaskWhoseAttemptEndedByAClosingOutsideTheService(t *testing.T) {
	const (
		held  = "мерж удержан: файлы вне разрешённых путей: deploy/Caddyfile"
		pull  = "https://github.com/example/tp/pull/37"
		issue = "https://github.com/example/tp/issues/17"
	)
	for _, tc := range []struct {
		name, reason, source, link, status string
	}{
		{
			name:   "pull request closed by hand",
			reason: dispatch.PullClosedOutside + ": PR #37 закрыт вне службы и не слит в develop (HEAD " + head + ")",
			source: "PR задачи закрыт вне службы без вливания — попытку завершил КМ",
			link:   pull,
			status: store.StageUnsuccessful,
		},
		{
			name:   "issue closed by hand",
			reason: dispatch.IssueClosedOutside + ": issue #17 закрыта как выполненная (completed) без результата службы; PR #37 не слит",
			source: "issue задачи закрыта вне службы без результата — попытку завершил КМ",
			link:   issue,
			status: store.StageUnsuccessful,
		},
		{
			// The owner cancelled the task: the stage is the same, the status apart (issue #251).
			name:   "task cancelled by hand",
			reason: dispatch.TaskCancelled + ": issue #17 закрыта как отменённая (not planned) вне службы; PR #37 не слит",
			source: "задача отменена — issue закрыта как отменённая (not planned) вне службы; попытку завершил КМ",
			link:   issue,
			status: StatusCancelled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, path := fixedStore(t)
			ctx := context.Background()
			// Служба довела задачу до стадии reviewed и сохранила PR попытки.
			if err := st.SavePullRequest(ctx, store.PullRequest{AttemptID: 3, Number: 37, Repo: "example/tp",
				HeadBranch: "feature/17-closed-by-hand", BaseBranch: "develop", HeadSHA: head, BaseSHA: "cccc0000",
				URL: pull}); err != nil {
				t.Fatalf("SavePullRequest(37) error = %v", err)
			}
			if _, err := st.SetStage(ctx, 3, store.StageReviewed, held, head, 0, ""); err != nil {
				t.Fatalf("SetStage(reviewed) error = %v", err)
			}
			if err := st.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			auth, err := NewAuth(owner, writePassword(t, password+"\n"))
			if err != nil {
				t.Fatalf("NewAuth() error = %v", err)
			}
			handler := Handler(readerOf(path), auth)

			// До завершения задача стоит среди активных: ожидание мержа — в модели списка по стадии.
			before := overviewOf(t, handler, tpState+"?stage=reviewed")
			if numbers := issueNumbers(before.Tasks); len(numbers) != 1 || numbers[0] != 17 || before.Tasks[0].Stage != store.StageReviewed ||
				before.Tasks[0].Pull != 37 || before.Tasks[0].PullURL != pull {
				t.Errorf("список по стадии reviewed до завершения: %+v; want задача 17 в ожидании мержа с PR 37", before.Tasks)
			}

			// Следующий шаг диспетчера завершил попытку с его причиной.
			if st, err = store.Open(path); err != nil {
				t.Fatalf("store.Open() error = %v", err)
			}
			if _, err := st.SetStage(ctx, 3, store.StageUnsuccessful, tc.reason, head, 0, ""); err != nil {
				t.Fatalf("SetStage(unsuccessful) error = %v", err)
			}
			if err := st.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}

			// Строка ушла из активных стадий, а во всём списке стоит как завершённая без успеха;
			// фильтр стадии без успеха её находит — приложение показывает модель как есть
			// (Tasks.test.ts of ui/), страницы остаются документом.
			if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage=reviewed").Tasks); len(numbers) != 0 {
				t.Errorf("список по стадии reviewed после завершения содержит задачи %v; want строка ушла из активных", numbers)
			}
			whole := overviewOf(t, handler, tpState)
			at := -1
			for i, task := range whole.Tasks {
				if task.Number == 17 {
					at = i
				}
			}
			if at < 0 || whole.Tasks[at].Stage != store.StageUnsuccessful || whole.Tasks[at].Status != tc.status ||
				whole.Tasks[at].Milestone != "" {
				t.Errorf("список не показывает строку задачи завершённой вне службы со статусом %s: %+v", tc.status, whole.Tasks)
			}
			// Фильтр статуса находит строку; фильтр стадии без успеха — только пока статус не отменён.
			if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage="+tc.status).Tasks); len(numbers) != 1 || numbers[0] != 17 {
				t.Errorf("список по стадии %s: задачи %v; want задача 17", tc.status, numbers)
			}
			want := 1
			if tc.status != store.StageUnsuccessful {
				want = 0
			}
			if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage=unsuccessful").Tasks); len(numbers) != want {
				t.Errorf("список по стадии unsuccessful: задачи %v; want %d задач", numbers, want)
			}
			assertDocument(t, get(handler, tpTasks+"?stage="+tc.status, owner, password))

			// Карточка ни о чём не спрашивает, называет закрытие источником решения со ссылкой на
			// закрытое и хранит завершение записью истории — в модели, по которой приложение её
			// рисует (TaskCard.test.ts of ui/); страница — документ.
			card, err := readerOf(path).Card(ctx, 3)
			if err != nil || card.Stage != store.StageUnsuccessful || card.Status != tc.status || card.Reason != tc.reason ||
				card.Question != nil || card.Resolution == nil || card.Resolution.Source != tc.source ||
				card.Resolution.Link != tc.link || len(card.Events) == 0 || card.Events[len(card.Events)-1].Reason != tc.reason {
				t.Fatalf("Card(17) = стадия %q, статус %q, вопрос %+v, разрешение %+v, %v; want без успеха со статусом %q, источником %q и ссылкой %q",
					card.Stage, card.Status, card.Question, card.Resolution, err, tc.status, tc.source, tc.link)
			}
			assertDocument(t, get(handler, "/tasks/3", owner, password))
			state := get(handler, "/tasks/3/state.json", owner, password)
			var shown Card
			if err := json.Unmarshal(state.Body.Bytes(), &shown); state.Code != http.StatusOK || err != nil ||
				shown.Stage != store.StageUnsuccessful || shown.Status != tc.status || shown.Reason != tc.reason ||
				shown.Question != nil || shown.Resolution == nil || shown.Resolution.Source != tc.source ||
				shown.Resolution.Link != tc.link || len(shown.Events) != len(card.Events) || shown.SHA != head {
				t.Errorf("GET /tasks/3/state.json = %d, %s; want карточка без успеха со статусом %q, источником %q, ссылкой %q и историей",
					state.Code, state.Body.String(), tc.status, tc.source, tc.link)
			}
			assertNoSecrets(t, state.Body.String())
		})
	}
}

// overviewOf returns the model of the overview at the address, or fails the test.
func overviewOf(t *testing.T, handler http.Handler, target string) Overview {
	t.Helper()
	got := get(handler, target, owner, password)
	var overview Overview
	if err := json.Unmarshal(got.Body.Bytes(), &overview); got.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d, %s; want 200 с моделью обзора", target, got.Code, got.Body.String())
	}
	return overview
}
