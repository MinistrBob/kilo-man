// Package notice leads the wait for a human decision: it reads the answer of the owner in the
// discussion of GitHub against the open notice and tells whether a decision still stands
// before the action it allows. The notice itself, its delivery event and its decision are kept
// by the store.
package notice

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Actions of the decision of the human: the words the answer names. Whether an action is
// offered belongs to the notice.
const (
	// ActionApprove is the explicit positive answer: the wait ends, and the action the notice
	// was about may follow after the decision is checked again.
	ActionApprove = "approve"
	// ActionReject is the explicit refusal: the wait ends, and the object goes back for rework
	// or its handling stops.
	ActionReject = "reject"
)

// marker opens the line of the answer in the discussion of GitHub. The line names the
// identifier of the notice, the action and the version the notice was opened on, separated by
// spaces, and holds nothing else:
//
//	kilo-man decision: 7 approve 68f9aeadf263f098d262cf40040c2ab5b0421601
//
// The words are exact: the lower case and the ASCII spelling. A quoted line — one that starts
// with the sign of the quote — is not an answer, and a comment of several such lines is no
// answer either, for it would not say which of them is meant. A comment without such a line is
// a common comment and answers nothing.
const marker = "kilo-man decision:"

// ErrNotAnAnswer means the comment carries no line of an answer.
var ErrNotAnAnswer = errors.New("комментарий не является ответом на обращение")

// ErrAmbiguous means the comment carries a line of an answer that does not name one notice,
// one action and one version unambiguously.
var ErrAmbiguous = errors.New("строка ответа не разбирается однозначно")

// Reply is the answer the body of a comment carries: Notice the identifier of the notice it
// answers, Action and Version as the line names them.
type Reply struct {
	Notice  int64
	Action  string
	Version string
}

// Parse returns the answer the body of the comment carries. A comment without a line of an
// answer is ErrNotAnAnswer, and a line that names something else than the identifier, the
// action and the version — too few or too many words, an identifier that is not a number, or
// a second line of an answer — is ErrAmbiguous.
func Parse(body string) (Reply, error) {
	var reply Reply
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		// The spaces of the line may be the ones of the keyboard of the owner: any Unicode
		// space separates the words.
		words := strings.FieldsFunc(line, unicode.IsSpace)
		if len(words) < 2 || words[0] != "kilo-man" || words[1] != "decision:" {
			continue
		}
		if reply != (Reply{}) || len(words) != 5 {
			return Reply{}, ErrAmbiguous
		}
		id, err := strconv.ParseInt(words[2], 10, 64)
		if err != nil || id < 1 {
			return Reply{}, ErrAmbiguous
		}
		reply = Reply{Notice: id, Action: words[3], Version: words[4]}
	}
	if reply == (Reply{}) {
		return Reply{}, ErrNotAnAnswer
	}
	return reply, nil
}

// Discussion is what the notice needs from the adapter of GitHub: the comments of the
// discussion of an issue or a pull request, oldest first.
type Discussion interface {
	Comments(ctx context.Context, repo string, number int) ([]github.Comment, error)
}

// Deciders says who may decide for the target project. The policy of the project satisfies it
// with the owner of the project and its administrators.
type Deciders interface {
	Decides(login string) bool
}

// Span is the time one call of a role of the coordinator ran: From its start to To its end. A
// call whose stop nobody confirmed has no end: it may be running still, and To is zero.
type Span struct {
	ID   int64
	Role string
	From time.Time
	To   time.Time
}

// callMargin leaves room for the clocks of GitHub and of the host of the coordinator: a comment
// up to a minute before the start of a call and up to a minute after its end counts as written
// during it.
const callMargin = time.Minute

// Spans returns the spans of the calls of the store, in their order. Every call that is not
// stopped — it runs, or its stop is unknown — has no end.
func Spans(calls []store.Call) []Span {
	spans := make([]Span, 0, len(calls))
	for _, call := range calls {
		span := Span{ID: call.ID, Role: call.Role, From: call.StartedAt}
		if call.State == store.CallStopped {
			span.To = call.FinishedAt
		}
		spans = append(spans, span)
	}
	return spans
}

// callAt returns the span the moment falls in, and whether it does. Of the calls whose time
// covers the moment the latest one is named: it is the one that ran.
func (s Standing) callAt(at time.Time) (Span, bool) {
	inside, found := Span{}, false
	for _, span := range s.Calls {
		if !at.Before(span.From.Add(-callMargin)) && (span.To.IsZero() || !at.After(span.To.Add(callMargin))) {
			inside, found = span, true
		}
	}
	return inside, found
}

// Standing is the object as it stands when the discussion is read, read again for the answer:
// Version is the content version or the commit of the object now, and Labels the labels of the
// issue of the task — nil when the object is no issue that carries the label of the wait. A
// label that was taken off is named in the cause when no answer was taken; it keeps a valid
// answer from being taken no more than the label on does. Calls are the spans of the calls of
// the roles of the coordinator, of every task. The roles work under the account of the owner of
// the project, so the account of a comment tells a role from the owner; the time does: a comment
// that carries a line of an answer and was written during a call — or after a call whose stop
// nobody confirmed — is no answer of the owner whatever its body says. It decides nothing, and
// the cause names the comment and the call; the owner repeats the answer once no role runs.
// Without the spans every comment is read.
type Standing struct {
	Version string
	Labels  []string
	Calls   []Span
}

// Result is what the discussion gave: Decision is the answer that was taken — the zero value
// when none was —, and Cause says why none was, for the journal of the attempt. Refused says the
// discussion or the issue gave something that is no valid answer — a comment with a line of an
// answer, or the label of the wait taken off —: Cause names it, and the owner has to be told why
// it decides nothing. Without Refused the discussion simply holds no line of an answer yet.
type Result struct {
	Decision store.Decision
	Cause    string
	Refused  bool
}

// Answer reads the discussion of the open notice and takes the first valid answer it carries:
// a line of an answer to the identifier of the notice, written by the owner of the project or
// one of its administrators, that names an action the notice offers and the version the notice
// was opened on — which the object still stands on. The decision is stored with its author, the
// link to the comment and the values of the notice — the version of the policy, the version of
// the defaults and the fold of the flags —, and the notice is closed. An answer that
// is not valid is named in the cause and takes nothing: the notice stays open and nothing is
// issued. A comment written during a call of a role of the coordinator (Standing.Calls) is no
// answer whatever it says. The label of the wait taken off the issue keeps no answer from being
// read: a valid
// answer decides as it does with the label on, and without one the cause names the label too,
// for taking it off resumes nothing by itself. A notice that is not open any more — its decision
// was taken, or another notice took its place — is store.ErrNoticeClosed: the identifier the
// answer names is outdated.
func Answer(ctx context.Context, st *store.Store, discussion Discussion, noticeID int64, repo string,
	who Deciders, standing Standing) (Result, error) {
	notice, err := st.Notice(ctx, noticeID)
	if err != nil {
		return Result{}, err
	}
	if notice.State != store.NoticeOpen {
		return Result{}, fmt.Errorf("обращение %d в состоянии %s: %w", notice.ID, notice.State, store.ErrNoticeClosed)
	}
	if standing.Version == "" {
		return Result{}, fmt.Errorf("%w: состояние объекта должно называть версию или SHA, получено %+v",
			store.ErrInvalid, standing)
	}
	// The object got another version: the notice is over the former one, and an answer to it
	// would allow an action on content nobody saw.
	if standing.Version != notice.Version {
		return Result{Cause: fmt.Sprintf("объект изменился с момента обращения %d: было %s, стало %s; "+
			"ответ на прежнюю версию не принимается", notice.ID, notice.Version, standing.Version)}, nil
	}
	comments, err := discussion.Comments(ctx, repo, notice.Number)
	if err != nil {
		return Result{}, fmt.Errorf("обращение %d: обсуждение %s#%d: %w", notice.ID, repo, notice.Number, err)
	}
	var causes []string
	for _, comment := range comments {
		if _, err := Parse(comment.Body); errors.Is(err, ErrNotAnAnswer) {
			// A common comment is no event: it is passed over in silence.
			continue
		}
		// The line of an answer written while a role of the coordinator ran is the line of the
		// role: the account is the account of the owner, and no marker of the body would tell
		// them apart — a role that leaves the marker out writes like the owner. The time of the
		// call is what the coordinator knows by itself.
		if call, during := standing.callAt(comment.CreatedAt); during {
			end := "остановка не подтверждена"
			if !call.To.IsZero() {
				end = call.To.Format(time.RFC3339)
			}
			causes = append(causes, fmt.Sprintf("комментарий %s: написан во время вызова %d роли %s (%s — %s): "+
				"комментарий вызова роли КМ ответом владельца не является — повторите ответ, когда ни одна роль "+
				"КМ не работает", comment.URL, call.ID, call.Role, call.From.Format(time.RFC3339), end))
			continue
		}
		decision, refusal, err := answer(ctx, st, notice, comment, who)
		if err != nil {
			return Result{}, err
		}
		if refusal == "" {
			return Result{Decision: decision}, nil
		}
		causes = append(causes, refusal)
	}
	// No valid answer was taken. The label taken off the issue is no answer, and it does not
	// resume the task by itself: the notice stays open.
	if standing.Labels != nil && !github.HasLabel(standing.Labels, store.LabelNeedsHuman) {
		causes = append(causes, "метка "+store.LabelNeedsHuman+" снята с issue: снятие метки ответом не является")
	}
	if len(causes) == 0 {
		return Result{Cause: fmt.Sprintf("в обсуждении %s#%d нет ответа на обращение %d", repo, notice.Number, notice.ID)}, nil
	}
	return Result{Cause: strings.Join(causes, "; "), Refused: true}, nil
}

// answer takes the decision of the comment when the comment is a valid answer to the notice,
// or returns why it is none. The comment carries a line of an answer: a comment without one
// was passed over by the caller.
func answer(ctx context.Context, st *store.Store, notice store.Notice, comment github.Comment,
	who Deciders) (store.Decision, string, error) {
	reply, err := Parse(comment.Body)
	if errors.Is(err, ErrAmbiguous) {
		return store.Decision{}, fmt.Sprintf("комментарий %s: строка ответа не разбирается: нужны обращение, действие и версия",
			comment.URL), nil
	}
	switch {
	case reply.Notice != notice.ID:
		return store.Decision{}, fmt.Sprintf("комментарий %s: ответ на обращение %d, а открыто %d: идентификатор устарел",
			comment.URL, reply.Notice, notice.ID), nil
	case !who.Decides(comment.Author):
		author := comment.Author
		if author == "" {
			author = "учётная запись удалена"
		}
		return store.Decision{}, fmt.Sprintf("комментарий %s: автор %q не владелец и не администратор ТП", comment.URL,
			author), nil
	case !offers(notice.Options, reply.Action):
		return store.Decision{}, fmt.Sprintf("комментарий %s: действие %q не из возможных решений обращения", comment.URL,
			reply.Action), nil
	case reply.Version != notice.Version:
		return store.Decision{}, fmt.Sprintf("комментарий %s: названа версия %s, а обращение открыто на %s", comment.URL,
			reply.Version, notice.Version), nil
	}
	decision, err := st.ResolveNotice(ctx, notice.ID, store.Answer{Action: reply.Action, Author: comment.Author,
		CommentID: comment.ID, CommentURL: comment.URL, At: comment.CreatedAt})
	return decision, "", err
}

// offers reports whether the notice offers the action among its possible decisions.
func offers(options []store.Option, action string) bool {
	for _, option := range options {
		if option.Action == action {
			return true
		}
	}
	return false
}

// Recheck reports whether the decision still stands before the action it allows, with the
// record of the decision, the policy and the object read again and with the fold of the
// effective flags that act now: a decision on another version of the object — the content or the
// candidate changed —, under another version of the policy, or under other effective flags of
// the project — human.* and agent.*, as their fold names them — is taken back with the cause and
// allows nothing any more. The rule of change 003 stays: изменившиеся объект, версия политики
// или свёртка флагов снимают решение.
// The version of the defaults of the installation alone takes nothing back: a decision stands
// while the flags it was taken under still act, whatever else the file of the defaults says
// (Recheck takes no version of the defaults). A decision of a former version of the program
// carries no fold (Decision.FlagsVersion is empty) and is not checked by the flags: the waiting
// decisions are not taken back at the first check after the update. A wait that goes on under
// another version of the policy is not left unsolvable by that — the dispatcher issues its
// notice anew under the version that stands now and the answer to the new notice decides. A
// decision that was taken back already stands as it is, whatever copy of its record the caller
// holds.
func Recheck(ctx context.Context, st *store.Store, decision store.Decision, policyVersion, version,
	flagsVersion string) (bool, error) {
	current, err := st.Decision(ctx, decision.NoticeID)
	if err != nil {
		return false, err
	}
	if current.ID != decision.ID {
		return false, fmt.Errorf("решение %d обращения %d: %w", decision.ID, decision.NoticeID, store.ErrNotFound)
	}
	if !current.RevokedAt.IsZero() {
		return false, nil
	}
	var cause string
	switch {
	case version != current.Version:
		cause = fmt.Sprintf("объект изменился: решение принято на %s, сейчас %s", current.Version, version)
	case policyVersion != current.PolicyVersion:
		cause = fmt.Sprintf("политика изменилась: решение принято по версии %s, сейчас %s", current.PolicyVersion,
			policyVersion)
	case !store.SameFlags(current.FlagsVersion, flagsVersion):
		cause = fmt.Sprintf("действующие флаги изменились: решение принято при свёртке %s, сейчас %s",
			current.FlagsVersion, flagsVersion)
	default:
		return true, nil
	}
	if _, err := st.RevokeDecision(ctx, current.ID, cause); err != nil {
		return false, err
	}
	return false, nil
}
