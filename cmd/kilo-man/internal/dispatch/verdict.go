package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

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
// substantial remarks.
type Verdict struct {
	Kind    string // PASS or FAIL
	Head    string
	CI      string
	Remarks []Remark
}

// Remark is one item of the substantial remarks of a verdict. Source names the item it
// follows up on, or «новое»; the key of its record is built from the stored remarks.
type Remark struct {
	Number   int
	Source   string
	Status   string // OPEN, FIXED, DISMISSED or NEEDS-HUMAN
	Scenario string
}

// confirmation is the verdict of a call of the reviewer checked against GitHub. A confirmed
// verdict comes with the comment that published it; otherwise reason says what did not match.
// pull is the pull request as GitHub reported it during the check.
type confirmation struct {
	verdict Verdict
	comment github.Comment
	pull    github.PullRequest
	reason  string
}

// confirm checks the verdict of the call of the reviewer against GitHub. The comment of the
// verdict is chosen from the discussion of the pull request, not from the last link in the
// output of the call: it is written by the configured account of the reviewer during the call
// and carries the marker with a verdict on the HEAD the reviewer was called on, which must be
// the current HEAD of the pull request; of several such comments the last one by its time
// counts. The links to comments in the output of the call only corroborate the choice: when the
// output names candidates, the comment of the verdict is the last candidate the output names, so
// a link quoted from an earlier remark does not turn into the verdict; an output that names no
// candidate, with none or with links to other comments only, leaves the choice to the pull
// request. Only then the verdict is confirmed. A call without such a comment leaves the attempt
// in the reviewing: it is not a failure of the dispatcher, and review says what the next step
// does with the call.
func (d *Dispatcher) confirm(ctx context.Context, pull store.PullRequest, call store.Call, issued string) (confirmation, error) {
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return confirmation{}, fmt.Errorf("PR %s#%d: %w", pull.Repo, pull.Number, err)
	}
	check := confirmation{pull: current}
	if current.HeadSHA != issued {
		check.reason = fmt.Sprintf("HEAD PR %s отличается от SHA %s, на который выдан reviewer", current.HeadSHA, issued)
		return check, nil
	}
	return d.commentVerdict(check, call, issued, outputLinks(call.Output)), nil
}

// commentVerdict finds the comment that carries the verdict of the call in the discussion of the
// pull request and checks that it does. The candidates are the comments of the configured
// account of the reviewer created during the call whose block names the HEAD issued; the last
// of them by its time is the comment of the verdict. With links to comments in the output of the
// call the comment of the verdict is the last candidate the output names, when the output names
// any; otherwise the candidates stand as they are. Without a candidate the reason names the
// comment that came closest — the latest one that failed —, or the link the output named.
func (d *Dispatcher) commentVerdict(check confirmation, call store.Call, issued string, links []string) confirmation {
	var candidates []github.Comment
	closest, closestAt := "", time.Time{}
	for _, comment := range check.pull.Comments {
		reason := checkComment(comment, call, d.config.Reviewer, issued)
		switch {
		case reason == "":
			candidates = append(candidates, comment)
		case !comment.CreatedAt.Before(closestAt):
			// The latest comment that does not qualify says why better than an older one.
			closest, closestAt = reason, comment.CreatedAt
		}
	}
	if len(candidates) == 0 {
		switch {
		case closest != "":
			check.reason = closest
		case len(links) > 0:
			check.reason = fmt.Sprintf("комментарий %s отсутствует в PR #%d", links[len(links)-1], check.pull.Number)
		default:
			check.reason = fmt.Sprintf("в PR #%d нет комментария вердикта учётной записи %s, созданного в интервале вызова с маркером <!-- pipeline-verdict --> и HEAD %s",
				check.pull.Number, d.config.Reviewer, issued)
		}
		return check
	}
	chosen := latest(candidates)
	if len(links) > 0 {
		named := map[string]bool{}
		for _, link := range links {
			named[link] = true
		}
		var corroborated []github.Comment
		for _, comment := range candidates {
			if named[comment.URL] {
				corroborated = append(corroborated, comment)
			}
		}
		// The links only corroborate: when the output names none of the candidates — it quotes
		// other comments only —, the candidate of the pull request stands all the same, as with an
		// output without links.
		if len(corroborated) > 0 {
			chosen = latest(corroborated)
		}
	}
	verdict, _ := parseVerdict(chosen.Body)
	check.verdict, check.comment = verdict, chosen
	return check
}

// latest returns the comment created last of the given, by its time and not by its place in the
// answer of GitHub.
func latest(comments []github.Comment) github.Comment {
	chosen := comments[0]
	for _, comment := range comments[1:] {
		if !comment.CreatedAt.Before(chosen.CreatedAt) {
			chosen = comment
		}
	}
	return chosen
}

// checkComment reports why the comment cannot carry the verdict of the call, or nothing: it has
// to be written by the configured account of the reviewer during the call and to carry the
// marker with a verdict on the HEAD issued.
func checkComment(comment github.Comment, call store.Call, reviewer, issued string) string {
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
	switch {
	case !ok:
		return "комментарий не содержит маркер <!-- pipeline-verdict --> с VERDICT и HEAD"
	case published.Head != issued:
		return fmt.Sprintf("HEAD вердикта %s отличается от SHA %s, на который выдан reviewer", published.Head, issued)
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

// itemRef is what the source of a remark names: a new item of the verdict, an item of an
// earlier comment, or nothing the dispatcher can tie to a record.
type itemRef struct {
	link   string // comment the item belongs to, empty for a new item
	number int    // number of the item in that comment, 0 when the source names none
	fresh  bool   // «новое»: a new item of the comment of the verdict
}

// punctuation is what the sentence puts next to the link to an item and between the link and
// the number of the item in words; it belongs to neither of them.
const punctuation = ".,;:!?()—–-"

// besideItem reports whether the rune is whitespace or punctuation: what the sentence puts
// between the link to an item and its number belongs to neither of them.
func besideItem(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(punctuation, r)
}

// parseItemRef reads the source of a remark. A link may carry the number of the item either
// as its fragment (URL#2) or in words after it (URL п. 2); without a number the item is the
// one record of the comment when the comment has exactly one. The punctuation between the link
// and the number is the way the sentence is written, not of the item: «URL, пункт 2»,
// «URL (пункт 2)» and «URL — п. 2» read like «URL пункт 2».
func parseItemRef(source string) itemRef {
	source = strings.Trim(strings.TrimSpace(source), "«»\"'`")
	if source == "" || strings.EqualFold(source, "новое") || strings.EqualFold(source, "new") {
		return itemRef{fresh: true}
	}
	if !strings.HasPrefix(source, "http") {
		return itemRef{}
	}
	link, rest, _ := strings.Cut(source, " ")
	link = strings.TrimRightFunc(link, besideItem)
	if at := strings.LastIndex(link, "#"); at > 0 {
		if n, err := strconv.Atoi(link[at+1:]); err == nil && n > 0 && isCommentLink(link[:at]) {
			return itemRef{link: link[:at], number: n}
		}
	}
	if !isCommentLink(link) {
		return itemRef{}
	}
	rest = strings.TrimFunc(rest, besideItem)
	if rest == "" {
		return itemRef{link: link}
	}
	if n, ok := itemNumber(rest); ok {
		return itemRef{link: link, number: n}
	}
	return itemRef{}
}

// itemNumber reads the number of an item written after a link: «п. 2», «п 2», «пункт 2».
func itemNumber(text string) (int, bool) {
	for _, prefix := range []string{"п.", "п ", "пункт "} {
		if rest, found := strings.CutPrefix(text, prefix); found {
			if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && n > 0 {
				return n, true
			}
		}
	}
	return 0, false
}

// remarkKeys gives every remark of the verdict the key of the record it belongs to. A new
// item gets the comment of the verdict with its number there. An item of an earlier comment
// gets the record of that comment with the number its source names, or the one record of the
// comment when the source names none. An item whose source leads to no single record — a
// number outside the records of the comment included — or to the record of another item of the
// same verdict is ambiguous: nothing of the verdict is applied to remarks.
func remarkKeys(remarks []Remark, comment string, stored []store.Remark) (keys []string, ambiguous []Remark) {
	keys = make([]string, len(remarks))
	taken := map[string]bool{}
	for i, remark := range remarks {
		ref := parseItemRef(remark.Source)
		key := ""
		switch {
		case ref.fresh:
			key = fmt.Sprintf("%s#%d", comment, remark.Number)
		case ref.number > 0:
			for _, saved := range stored {
				if saved.Key == fmt.Sprintf("%s#%d", ref.link, ref.number) {
					key = saved.Key
				}
			}
		case ref.link != "":
			found := []string{}
			for _, saved := range stored {
				if strings.HasPrefix(saved.Key, ref.link+"#") {
					found = append(found, saved.Key)
				}
			}
			if len(found) == 1 {
				key = found[0]
			}
		}
		if key == "" || taken[key] {
			ambiguous = append(ambiguous, remark)
			continue
		}
		taken[key] = true
		keys[i] = key
	}
	return keys, ambiguous
}

// isCommentLink reports whether s is a link to a comment of a pull request:
// https://github.com/<owner>/<repo>/pull/<N>#issuecomment-<digits>.
func isCommentLink(s string) bool {
	if !strings.HasPrefix(s, "https://github.com/") {
		return false
	}
	at := strings.Index(s, "#issuecomment-")
	if at < 0 || !digits(s[at+len("#issuecomment-"):]) {
		return false
	}
	pull := strings.LastIndex(s[:at], "/pull/")
	return pull >= 0 && digits(s[:at][pull+len("/pull/"):])
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// commentURLs returns the links to comments of a pull request in text in order, repeats kept.
func commentURLs(text string) []string {
	var links []string
	for _, field := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '"' || r == '\'' || r == '`' ||
			r == '(' || r == ')' || r == '<' || r == '>' || r == '[' || r == ']' || r == ',' || r == ';'
	}) {
		// A link that ends a sentence keeps its period.
		field = strings.TrimRight(field, ".,;:!?")
		if isCommentLink(field) {
			links = append(links, field)
		}
	}
	return links
}

// outputLinks returns the links to comments of the pull request in the full output of the call.
// An output that cannot be read names none: the comment of the verdict is chosen from the pull
// request all the same, and in the container mode the output stays in the container of the call.
func outputLinks(path string) []string {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return commentURLs(outputText(content))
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

// recorded is what a confirmed verdict leaves in the store: the review, the remarks as they
// were stored and the items whose key could not be built.
type recorded struct {
	review    store.Review
	remarks   []store.Remark
	ambiguous []Remark
}

// recordVerdict stores a verdict confirmed against GitHub: the review with the call that
// produced it and the comment that published it, and every item on the record of the item it
// follows up on. An item FIXED without a checkable evidence on the commit, or DISMISSED
// without a reason, stays open: its scenario says what the reviewer left unnamed. When an
// item cannot be tied to a single record the review is stored and nothing is applied to the
// remarks.
func recordVerdict(ctx context.Context, st *store.Store, attemptID int64, number int, call store.Call,
	verdict Verdict, comment github.Comment, stored []store.Remark) (recorded, error) {
	review, err := st.SaveReview(ctx, store.Review{AttemptID: attemptID, CallID: call.ID, Number: number,
		SHA: verdict.Head, Verdict: verdict.Kind, CommentID: comment.ID, CommentURL: comment.URL,
		Author: comment.Author, CreatedAt: comment.CreatedAt})
	if err != nil {
		return recorded{}, err
	}
	keys, ambiguous := remarkKeys(verdict.Remarks, comment.URL, stored)
	if len(ambiguous) > 0 {
		return recorded{review: review, ambiguous: ambiguous}, nil
	}
	remarks := make([]store.Remark, 0, len(keys))
	for i, remark := range verdict.Remarks {
		status, scenario := outcome(remark, verdict.Head)
		remarks = append(remarks, store.Remark{Key: keys[i], Scenario: scenario, Status: status,
			SHA: verdict.Head, ReviewID: review.ID})
	}
	if len(remarks) > 0 {
		if err := st.SaveRemarks(ctx, attemptID, remarks); err != nil {
			return recorded{}, err
		}
	}
	return recorded{review: review, remarks: remarks}, nil
}

// outcome is how an item of a confirmed verdict is stored. A decision the reviewer did not
// back — FIXED without a checkable evidence on the commit, DISMISSED without a reason — leaves
// the item open, and the scenario keeps what the reviewer wrote next to what is missing.
func outcome(remark Remark, head string) (status, scenario string) {
	status, scenario = remark.Status, remark.Scenario
	switch status {
	case Fixed:
		if !fixedEvidence(scenario, head) {
			status = Open
			scenario += " (reviewer назвал FIXED без проверяемого свидетельства: нужен тест или воспроизведение на " + head + ")"
		}
	case Dismissed:
		if !reasoned(scenario) {
			status = Open
			scenario += " (reviewer назвал DISMISSED без обоснования: нужна ссылка на требование или проверку)"
		}
	}
	return status, scenario
}
