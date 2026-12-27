package web

import (
	"context"
	"net/http"
	"strings"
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
		held   = "мерж удержан: файлы вне разрешённых путей: deploy/Caddyfile"
		pull   = "https://github.com/example/tp/pull/37"
		issue  = "https://github.com/example/tp/issues/17"
		active = `<a href="/tasks/3">#17 Задача 17</a></td>` + "\n" + `<td>—</td>` + "\n"
	)
	for _, tc := range []struct {
		name, reason, source, link string
	}{
		{
			name:   "pull request closed by hand",
			reason: dispatch.PullClosedOutside + ": PR #37 закрыт вне службы и не слит в develop (HEAD " + head + ")",
			source: "PR задачи закрыт вне службы без вливания — попытку завершил КМ",
			link:   pull,
		},
		{
			name:   "issue closed by hand",
			reason: dispatch.IssueClosedOutside + ": issue #17 закрыта как отменённая (not planned) без результата службы; PR #37 не слит",
			source: "issue задачи закрыта вне службы без результата — попытку завершил КМ",
			link:   issue,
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

			// До завершения задача стоит среди активных: ожидание мержа.
			before := get(handler, tpTasks+"?stage=reviewed", owner, password).Body.String()
			for _, want := range []string{"#17 Задача 17", "Ревью пройдено, ожидание мержа", `href="` + pull + `"`} {
				if !strings.Contains(before, want) {
					t.Errorf("список по стадии reviewed до завершения не содержит %q", want)
				}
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
			// фильтр стадии без успеха её находит.
			if stage := get(handler, tpTasks+"?stage=reviewed", owner, password).Body.String(); strings.Contains(stage, "#17") {
				t.Errorf("список по стадии reviewed после завершения содержит задачу; want строка ушла из активных:\n%s", stage)
			}
			whole := get(handler, tpTasks, owner, password).Body.String()
			if !strings.Contains(whole, active+"<td>Завершена без успеха</td>") {
				t.Errorf("список не показывает строку задачи завершённой без успеха:\n%s", whole)
			}
			if ended := get(handler, tpTasks+"?stage=unsuccessful", owner, password).Body.String(); !strings.Contains(ended, "#17 Задача 17") {
				t.Errorf("список по стадии unsuccessful не содержит задачу:\n%s", ended)
			}

			// Карточка ни о чём не спрашивает, называет закрытие источником решения со ссылкой на
			// закрытое и хранит завершение записью истории.
			card, err := readerOf(path).Card(ctx, 3)
			if err != nil || card.Stage != store.StageUnsuccessful || card.Reason != tc.reason || card.Question != nil ||
				card.Resolution == nil || card.Resolution.Source != tc.source || card.Resolution.Link != tc.link ||
				len(card.Events) == 0 || card.Events[len(card.Events)-1].Reason != tc.reason {
				t.Fatalf("Card(17) = стадия %q, вопрос %+v, разрешение %+v, %v; want без успеха с источником %q и ссылкой %q",
					card.Stage, card.Question, card.Resolution, err, tc.source, tc.link)
			}
			page := get(handler, "/tasks/3", owner, password)
			body := page.Body.String()
			if page.Code != http.StatusOK {
				t.Fatalf("GET /tasks/3 = %d; want 200:\n%s", page.Code, body)
			}
			opened := `<a href="` + tc.link + `" target="_blank" rel="noopener noreferrer">открыть в GitHub</a>`
			history := `<td>Завершена без успеха</td><td>` + tc.reason + `</td><td class="sha">` + head[:7] + `</td><td></td>`
			for _, want := range []string{"Завершена без успеха", tc.reason, tc.source, opened, history} {
				if !strings.Contains(body, want) {
					t.Errorf("карточка не содержит %q:\n%s", want, body)
				}
			}
			for _, unwanted := range []string{"Вопрос владельцу", "решение КМ по правилу human.exception"} {
				if strings.Contains(body, unwanted) {
					t.Errorf("карточка содержит %q:\n%s", unwanted, body)
				}
			}
			assertNoSecrets(t, body)
		})
	}
}
