package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Verdicts of the reviewer.
const (
	// Pass means the reviewer found the diff meeting the criteria.
	Pass = "PASS"
	// Fail means the reviewer found a substantial remark.
	Fail = "FAIL"
)

// Statuses of a substantial remark.
const (
	// Open means the remark waits for the developer.
	Open = "OPEN"
	// Fixed means the reviewer confirmed the fix on the current HEAD.
	Fixed = "FIXED"
	// Dismissed means the reviewer attached a reason to drop the remark.
	Dismissed = "DISMISSED"
	// NeedsHuman means the remark carries a question for the owner.
	NeedsHuman = "NEEDS-HUMAN"
)

// verdictMarker opens the block of the verdict format.
const verdictMarker = "<!-- pipeline-verdict -->"

// Verdict is the block of the reviewer's format: the verdict, the HEAD it belongs to and the
// substantial remarks with their keys.
type Verdict struct {
	Kind    string // PASS or FAIL
	Head    string
	CI      string
	Remarks []Remark
}

// Remark is one item of the substantial remarks of a verdict. Key names the item inside the
// pull request: the original comment and the number of the item.
type Remark struct {
	Number   int
	Key      string
	Source   string
	Status   string // OPEN, FIXED, DISMISSED or NEEDS-HUMAN
	Scenario string
}

// confirmation is the verdict of a call of the reviewer checked against GitHub. A confirmed
// verdict comes with the comment that published it; otherwise reason says what did not match.
type confirmation struct {
	verdict Verdict
	comment github.Comment
	reason  string
}

// confirm checks the verdict of the call of the reviewer against GitHub. The verdict and its
// HEAD come from the last verdict block of the full output of the call, the comment from the
// last link to a comment of the pull request in that output. The comment must exist in the
// pull request, be written by the configured account of the reviewer during the call and carry
// the marker with the same verdict and HEAD, and the HEAD must be the current one of the pull
// request. Only then the verdict is confirmed, with the keys of its remarks. A call without
// such a link or block leaves the attempt in the reviewing: it is not a failure of the dispatcher.
func (d *Dispatcher) confirm(ctx context.Context, pull store.PullRequest, call store.Call) (confirmation, error) {
	content, err := os.ReadFile(call.Output)
	if err != nil {
		return confirmation{reason: fmt.Sprintf("полный вывод вызова %d недоступен: %v", call.ID, err)}, nil
	}
	text := outputText(content)
	verdict, ok := parseVerdict(text)
	if !ok {
		return confirmation{reason: fmt.Sprintf("вывод вызова %d не содержит блок вердикта с VERDICT и HEAD", call.ID)}, nil
	}
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return confirmation{}, fmt.Errorf("PR %s#%d: %w", pull.Repo, pull.Number, err)
	}
	if verdict.Head != current.HeadSHA {
		return confirmation{reason: fmt.Sprintf("HEAD вердикта %s отличается от HEAD PR %s",
			verdict.Head, current.HeadSHA)}, nil
	}
	links := commentURLs(text)
	if len(links) == 0 {
		return confirmation{reason: "вывод вызова не называет комментарий вердикта"}, nil
	}
	// The reviewer prints the link to its comment last; an earlier link may quote another comment.
	link := links[len(links)-1]
	var found *github.Comment
	for i := range current.Comments {
		if current.Comments[i].URL == link {
			found = &current.Comments[i]
			break
		}
	}
	if found == nil {
		return confirmation{reason: fmt.Sprintf("комментарий %s отсутствует в PR #%d", link, pull.Number)}, nil
	}
	if reason := checkComment(*found, verdict, call, d.config.Reviewer); reason != "" {
		return confirmation{reason: reason}, nil
	}
	for i := range verdict.Remarks {
		verdict.Remarks[i].Key = remarkKey(verdict.Remarks[i], found.URL)
	}
	return confirmation{verdict: verdict, comment: *found}, nil
}

// checkComment reports why the comment cannot carry the verdict of the call, or nothing.
func checkComment(comment github.Comment, verdict Verdict, call store.Call, reviewer string) string {
	switch {
	case comment.Author != reviewer:
		return fmt.Sprintf("автор комментария %s, настроенная учётная запись reviewer %s", comment.Author, reviewer)
	case comment.CreatedAt.Before(call.StartedAt.Truncate(time.Second)) || comment.CreatedAt.After(call.FinishedAt):
		// GitHub names the second of the creation, so the start of the call is compared by seconds.
		return fmt.Sprintf("комментарий создан %s вне интервала вызова с %s по %s",
			comment.CreatedAt.UTC().Format(time.RFC3339), call.StartedAt.UTC().Format(time.RFC3339),
			call.FinishedAt.UTC().Format(time.RFC3339))
	}
	published, ok := parseVerdict(comment.Body)
	if !ok || published.Kind != verdict.Kind || published.Head != verdict.Head {
		return "тело комментария не содержит маркер <!-- pipeline-verdict --> с теми же VERDICT и HEAD"
	}
	return ""
}

// parseVerdict reads the last block of the verdict format in text. ok is false when the text
// has no block with a known verdict and a HEAD.
func parseVerdict(text string) (Verdict, bool) {
	at := strings.LastIndex(text, verdictMarker)
	if at < 0 {
		return Verdict{}, false
	}
	var verdict Verdict
	remarks := false
	for _, line := range strings.Split(text[at+len(verdictMarker):], "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "VERDICT:"):
			verdict.Kind = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "VERDICT:")))
		case strings.HasPrefix(line, "HEAD:"):
			verdict.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD:"))
		case strings.HasPrefix(line, "CI:"):
			verdict.CI = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "CI:")))
		case remarkHeading(line):
			remarks = true
		case remarks:
			if remark, ok := parseRemark(line); ok {
				verdict.Remarks = append(verdict.Remarks, remark)
			}
		}
	}
	if verdict.Kind != Pass && verdict.Kind != Fail {
		return Verdict{}, false
	}
	if verdict.Head == "" {
		return Verdict{}, false
	}
	return verdict, true
}

// remarkHeading reports whether the line opens the list of the substantial remarks.
func remarkHeading(line string) bool {
	return strings.HasPrefix(line, "Существенные замечания") || strings.HasPrefix(strings.ToUpper(line), "SUBSTANTIAL REMARKS")
}

// parseRemark reads one item of the format "N. <source> | <STATUS> | <scenario>".
func parseRemark(line string) (Remark, bool) {
	number, rest, found := strings.Cut(line, ". ")
	if !found {
		return Remark{}, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || n < 1 {
		return Remark{}, false
	}
	parts := strings.SplitN(rest, "|", 3)
	if len(parts) != 3 {
		return Remark{}, false
	}
	status := strings.ToUpper(strings.TrimSpace(parts[1]))
	switch status {
	case Open, Fixed, Dismissed, NeedsHuman:
	default:
		return Remark{}, false
	}
	return Remark{Number: n, Source: strings.TrimSpace(parts[0]), Status: status,
		Scenario: strings.TrimSpace(parts[2])}, true
}

// remarkKey names the item inside the pull request. A new item («новое») belongs to the
// comment of its verdict; an item that refers to an earlier comment keeps the key of that
// comment with the number of the item, so the follow-up updates the status of the earlier one.
func remarkKey(remark Remark, comment string) string {
	source := strings.Trim(strings.TrimSpace(remark.Source), "«»\"'`")
	if strings.HasPrefix(source, "http") {
		if i := strings.LastIndex(source, "#"); i >= 0 {
			if _, err := strconv.Atoi(source[i+1:]); err == nil {
				return source
			}
		}
		return source + "#" + strconv.Itoa(remark.Number)
	}
	return comment + "#" + strconv.Itoa(remark.Number)
}

// commentURLs returns the links to comments of a pull request in text, each once, in order.
func commentURLs(text string) []string {
	var links []string
	seen := map[string]bool{}
	for _, field := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '"' || r == '\'' || r == '`' ||
			r == '(' || r == ')' || r == '<' || r == '>' || r == '[' || r == ']' || r == ',' || r == ';'
	}) {
		if !strings.HasPrefix(field, "http") || !strings.Contains(field, "#issuecomment-") {
			continue
		}
		// A link that ends a sentence keeps its period.
		field = strings.TrimRight(field, ".,;:!?")
		if seen[field] {
			continue
		}
		seen[field] = true
		links = append(links, field)
	}
	return links
}

// outputText reads the full output of a call: the texts of the JSON events of `kilo run` and
// the lines that are not events, such as a warning of the CLI.
func outputText(content []byte) string {
	var text strings.Builder
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		var event struct {
			Part struct {
				Text string `json:"text"`
			} `json:"part"`
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			text.WriteString(line + "\n")
			continue
		}
		if event.Part.Text != "" {
			text.WriteString(event.Part.Text + "\n")
		}
		if event.Text != "" {
			text.WriteString(event.Text + "\n")
		}
	}
	return text.String()
}
