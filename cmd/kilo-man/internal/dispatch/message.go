// Package dispatch leads one task from the first assignment of the developer to the
// confirmed verdict of the reviewer on the current HEAD of its pull request.
package dispatch

import (
	"strconv"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// VerdictFormat is the block the reviewer publishes as a comment of the pull request and
// prints at the end of its call.
const VerdictFormat = `<!-- pipeline-verdict -->
VERDICT: PASS | FAIL
HEAD: <SHA головного коммита PR>
CI: passed | failed | pending

Критерии приёмки:
- [x] <критерий> — <тест, файл>
- [ ] <критерий> — <почему не покрыт>

Существенные замечания:
1. <ссылка на исходный пункт либо «новое»> | OPEN / FIXED / DISMISSED / NEEDS-HUMAN | <сценарий и доказательство: для FIXED — полный SHA головного коммита PR, имя теста или команда воспроизведения; для DISMISSED — ссылка на требование; или вопрос>
<«нет», если таких пунктов не было>`

// firstMessage is what the developer gets with the first assignment: the issue with its
// acceptance criteria, the accepted edition of the spec and the place of the work.
func firstMessage(task store.Task, c Config) string {
	number := strconv.Itoa(task.Number)
	return "Выполни issue #" + number + " «" + task.Title + "» под управлением КМ.\n\n" +
		"Окружение. До первой правки сверь одиночными командами git rev-parse --show-toplevel и " +
		"git branch --show-current, что каталог и ветка совпадают с назначенными; при расхождении остановись.\n" +
		"- worktree: " + c.Worktree + "\n" +
		"- ожидаемая ветка: " + c.Branch + "\n" +
		"- базовая ветка PR: " + c.Base + "\n\n" +
		"Принятая редакция ТЗ: " + c.Spec + "\n\n" +
		"Критерии приёмки (тело issue):\n" + task.Body + "\n\n" +
		"Открой PR в " + c.Base + " и укажи в теле нейтральную ссылку на задачу строкой «Задача: #" + number +
		"». Ссылки закрытия в заголовке, описании и сообщениях коммитов PR запрещены: GitHub закрывает " +
		"issue по ключевому слову (close, fix, resolve и их формы) рядом со ссылкой на issue, как только PR " +
		"слит, а задача завершается только после подтверждения результата и закрытия issue КМ.\n\n" +
		stopDemand
}

// reviewMessage is what the reviewer gets for one commit of the pull request.
func reviewMessage(task store.Task, pull store.PullRequest, sha string, c Config) string {
	number := strconv.Itoa(pull.Number)
	return "Проведи независимое ревью PR #" + number + ": " + pull.URL + "\n" +
		"HEAD: " + sha + "\n" +
		"Базовая ветка: " + pull.BaseBranch + "\n\n" +
		"Задача — issue #" + strconv.Itoa(task.Number) + " «" + task.Title + "», критерии приёмки:\n" +
		task.Body + "\n\n" +
		"Сверь дифф с критериями. Опубликуй вердикт комментарием в PR от учётной записи " + c.Reviewer +
		" и выведи его в конце вызова вместе со ссылкой на комментарий в формате:\n" + VerdictFormat +
		"\n\nВ свидетельстве FIXED указывай полный SHA головного коммита PR — тот же, что в HEAD, — " +
		"плюс имя теста или команду воспроизведения. Исходный пункт записывай в виде " +
		"`<ссылка на комментарий>, пункт N` — ссылка на комментарий прежнего вердикта и номер пункта после неё.\n\n" +
		stopDemand
}

// reworkMessage is what the developer gets after a failed check or a FAIL verdict: the pull
// request, the comment of the verdict, every remark with its key, status and scenario, the
// checked commit, the failed checks and the demand to answer in the pull request for every item.
func reworkMessage(pull store.PullRequest, sha, verdict string, remarks []store.Remark, failed []string, c Config) string {
	number := strconv.Itoa(pull.Number)
	var b strings.Builder
	b.WriteString("Доработка по результатам проверок PR #" + number + ": " + pull.URL + "\n")
	b.WriteString("Проверенный SHA: " + sha + "\n")
	if verdict != "" {
		b.WriteString("Комментарий вердикта reviewer: " + verdict + "\n")
	}
	b.WriteString("Упавшие проверки:\n")
	if len(failed) == 0 {
		b.WriteString("- нет\n")
	}
	for _, check := range failed {
		b.WriteString("- " + check + "\n")
	}
	b.WriteString("Замечания reviewer:\n")
	if len(remarks) == 0 {
		b.WriteString("- нет\n")
	}
	for i, remark := range remarks {
		b.WriteString(strconv.Itoa(i+1) + ". ключ: " + remark.Key + "\n")
		b.WriteString("   статус: " + remark.Status + "\n")
		b.WriteString("   сценарий: " + remark.Scenario + "\n")
	}
	b.WriteString("\nИсправь в той же ветке " + c.Branch + ", worktree " + c.Worktree + " и PR #" + number +
		" (базовая ветка " + c.Base + "). До правки сверь каталог и ветку командами git rev-parse --show-toplevel и " +
		"git branch --show-current.\n")
	b.WriteString("На каждое замечание ответь комментарием в PR по тому же пункту: ссылка на исходный пункт, " +
		"SHA исправления и проверка сценария.\n\n")
	b.WriteString(stopDemand)
	return b.String()
}
