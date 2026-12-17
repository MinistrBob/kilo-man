package dispatch

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

// closingLink is what GitHub links an issue by at the merge of a pull request: one of its
// keywords of closing — close, closes, closed, fix, fixes, fixed, resolve, resolves, resolved —
// followed by the number of the issue, the owner and the repository with the number
// (owner/repo#11), or the link to the issue. The reference has to follow the keyword — at most
// a colon or a comma and spaces stand between them —, so a keyword in another sense, such as
// «fixed the parser, see #11», links nothing. The match keeps the keyword and the reference.
var closingLink = regexp.MustCompile(`(?i)\b(?:close[ds]?|fix(?:es|ed)?|resolve[ds]?)[\s:,]+` +
	`(?:(?:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[0-9]+|https?://github\.com/[^\s<>()]+/issues/[0-9]+)`)

// closingLinks names the references of the pull request that would close an issue when it is
// merged: the keyword with the reference as the title, the description or the message of a
// commit carries it. Nothing is named when the pull request links none: a neutral reference —
// «Задача: #11», «see #11» — closes nothing. Every text is read as a whole, the subject of a
// commit with its body.
func closingLinks(pull github.PullRequest, commits []string) []string {
	var found []string
	for _, part := range []struct{ where, text string }{{"заголовке PR", pull.Title}, {"описании PR", pull.Body}} {
		for _, link := range closingLink.FindAllString(part.text, -1) {
			found = append(found, fmt.Sprintf("в %s: %q", part.where, link))
		}
	}
	for i, message := range commits {
		for _, link := range closingLink.FindAllString(message, -1) {
			found = append(found, fmt.Sprintf("в сообщении коммита %d: %q", i+1, link))
		}
	}
	return found
}

// closingHold is the reason of the admission a pull request with a reference of closing makes:
// GitHub would close the issue as soon as the pull request is merged — before the checks of the
// working branch say anything about the result —, and the task is complete only after the result
// is confirmed and the issue is closed by its rules.
func closingHold(pull int, found []string) string {
	return fmt.Sprintf("ссылка закрытия в PR #%d — GitHub закроет issue при мерже, раньше подтверждения результата; "+
		"нужна нейтральная ссылка «Задача: #N» в описании: %s", pull, strings.Join(found, "; "))
}
