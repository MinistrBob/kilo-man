package dispatch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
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

// CloseKind is the notice of the closing of the issue of the task (human.close_issue): the owner
// of the project or one of its administrators closes the issue once the result is confirmed.
// The closing itself is the answer — the notice is not read in the discussion —, and the label
// and the delivery event tell the owner that the task waits.
const CloseKind = policy.FlagCloseIssue

// Leads of the reason of the attempt around the closing of the issue of the task.
const (
	// ResultConfirmed leads the reason of the stage closing: the checks of the push to the
	// working branch passed on the commit of the merge.
	ResultConfirmed = "результат подтверждён: "
	// CloseUnknown leads the reason when the request of the closing was sent and its outcome is
	// not known: the next step reads the issue before anything is asked again.
	CloseUnknown = "запрос закрытия issue отправлен, результат неизвестен"
)

// resultConfirmed records that the result of the task stands — the required checks of the push
// to the working branch passed on the commit of the merge —, moves the attempt to the stage
// closing and goes on with the closing of its issue in the same step. The moment of the result
// is the time GitHub names for the completion of the last of the checks, so that the events of
// GitHub are compared with it by the clock of GitHub; the clock of the coordinator stands in
// when GitHub named none.
func (d *Dispatcher) resultConfirmed(ctx context.Context, attempt store.Attempt, ci github.CI,
	decision *Decision) (MergeResult, error) {
	resultAt := d.now()
	if ci.CompletedAt != nil {
		resultAt = *ci.CompletedAt
	}
	if err := d.store.ResultConfirmed(ctx, attempt.ID, attempt.MergeSHA, resultAt); err != nil {
		return MergeResult{}, err
	}
	reason := fmt.Sprintf("%sCI целевой ветки в %s на %s успешен", ResultConfirmed, d.config.Base, attempt.MergeSHA)
	if d.config.Exception != nil && d.config.Exception.AutoClose {
		// human.close_issue is off: the coordinator closes the issue by the rule of the policy,
		// and the reason names the decision with the file the flag comes from.
		reason += d.config.Exception.DecidedBy(CloseKind)
	}
	if _, err := d.setStage(ctx, attempt, store.StageClosing, reason, store.Call{}); err != nil {
		return MergeResult{}, err
	}
	attempt.Stage, attempt.Reason = store.StageClosing, reason
	return d.closing(ctx, attempt, decision)
}

// closing is the step of an attempt whose result is confirmed: the issue of the task has to be
// closed after the result, and the task is complete when the event of its closing stands
// (closedIssue). GitHub is read before anything is asked (readClosing). A closing that came
// before the result, was taken back or is not the project's to take goes to the human as an
// exception of the task. By the flag human.close_issue of the policy of the project the
// coordinator either closes the issue itself — the request is recorded before it goes out, so a
// step that finds the record reads the issue instead of asking again, and a lost answer costs
// one request alone —, or closes nothing and asks the owner (askClosing). Without a policy the
// coordinator closes nothing, makes no notice and waits, as the operator closes the issue in M1.
func (d *Dispatcher) closing(ctx context.Context, attempt store.Attempt, decision *Decision) (MergeResult, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return MergeResult{}, err
	}
	closure, err := d.store.Closure(ctx, attempt.ID)
	if err != nil {
		return MergeResult{}, err
	}
	kept := MergeResult{Result: Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA},
		Merge: attempt.MergeSHA, Admission: decision}
	state, err := d.readClosing(ctx, task, closure)
	if err != nil {
		return MergeResult{}, err
	}
	if state.event.ID != "" {
		kept.Result, err = d.closedIssue(ctx, attempt, task, state.event)
		return kept, err
	}
	if state.cause != "" {
		kept.Result, err = d.needsHuman(ctx, attempt, store.Call{}, state.cause)
		return kept, err
	}
	switch {
	case d.config.Exception == nil:
		kept.Cause = fmt.Sprintf("issue #%d ещё не закрыта: без политики её закрывает оператор — задача завершится "+
			"событием закрытия после результата", task.Number)
		return kept, nil
	case !d.config.Exception.AutoClose:
		return d.askClosing(ctx, attempt, task, decision)
	}
	// The coordinator closes the issue itself. The record of the request comes first: a step
	// that finds the issue still open asks again — the earlier request did not reach GitHub —,
	// and one that finds it closed confirms the closing without a second request.
	if err := d.store.ClosingAsked(ctx, attempt.ID, d.now()); err != nil {
		return MergeResult{}, err
	}
	if err := d.github.CloseIssue(ctx, d.config.Repo, task.Number); err != nil {
		if !errors.Is(err, github.ErrCloseUnknown) {
			return MergeResult{}, err
		}
		// The request may have been fulfilled: nothing is asked again before the issue is read.
		reason := fmt.Sprintf("%s: issue #%d: %v", CloseUnknown, task.Number, err)
		if attempt.Reason != reason {
			if _, err := d.setStage(ctx, attempt, store.StageClosing, reason, store.Call{}); err != nil {
				return MergeResult{}, err
			}
		}
		kept.Reason = reason
		return kept, nil
	}
	// The record says now that the coordinator asked: the closing by any account is the answer.
	if closure, err = d.store.Closure(ctx, attempt.ID); err != nil {
		return MergeResult{}, err
	}
	state, err = d.readClosing(ctx, task, closure)
	if err != nil {
		return MergeResult{}, err
	}
	switch {
	case state.event.ID != "":
		kept.Result, err = d.closedIssue(ctx, attempt, task, state.event)
	case state.cause != "":
		kept.Result, err = d.needsHuman(ctx, attempt, store.Call{}, state.cause)
	default:
		kept.Cause = fmt.Sprintf("запрос закрытия issue #%d выполнен, событие закрытия подтверждается следующим шагом",
			task.Number)
	}
	return kept, err
}

// closingState is what GitHub says of the closing of the issue of an attempt: event is the
// closing that confirms the task — it came after the result and nothing took it back —, and
// cause says why the closing as it stands goes to the human instead. Both are empty while the
// issue waits for its closing.
type closingState struct {
	event github.Event
	cause string
}

// readClosing reads the issue of the task and then its history and judges the closing against
// the record of the result (judgeClosing). The history is read last, so where the two disagree
// it is the fresher answer: an issue seen closed and opened again before the history was read
// stands as open. The coordinator that asked for the closing itself takes any account's event
// as the answer to its request (closingDeciders).
func (d *Dispatcher) readClosing(ctx context.Context, task store.Task, closure store.IssueClosure) (closingState,
	error) {
	issue, err := d.github.Issue(ctx, d.config.Repo, task.Number)
	if err != nil {
		return closingState{}, err
	}
	events, err := d.github.IssueEvents(ctx, d.config.Repo, task.Number)
	if err != nil {
		return closingState{}, err
	}
	return judgeClosing(task, issue, events, closure, d.closingDeciders(!closure.AskedAt.IsZero())), nil
}

// closingDeciders says whose closing of the issue confirms the task of the attempt: nobody's in
// particular when the coordinator asked for the closing itself — then the event is the answer
// to its own request —, or without a policy — the operator closes the issue in M1 —; otherwise
// the accounts that decide for the project.
func (d *Dispatcher) closingDeciders(asked bool) func(string) bool {
	if asked || d.config.Exception == nil {
		return nil
	}
	return d.config.Exception.Deciders.Decides
}

// judgeClosing names the closing of the issue of the task by its last event of closing or
// reopening, compared with the moment of the result. A closing counts only when it came after
// the result — by the time GitHub names for both —, closed the issue as completed, and was made
// by an account that may close it (deciders; nil when any account may). An issue closed before
// the result, closed as not planned, closed by anybody else while the coordinator asked for no
// closing, or closed and opened again after the result goes to the human; without an event of
// closing in a history that shows the issue closed, the state cannot be confirmed and goes to
// the human as well.
func judgeClosing(task store.Task, issue github.Issue, events []github.Event, closure store.IssueClosure,
	deciders func(string) bool) closingState {
	var last github.Event
	for _, event := range events {
		if event.Kind == github.EventClosed || event.Kind == github.EventReopened {
			last = event
		}
	}
	const stampFormat = "событие %s в %s (учётная запись %s)"
	stamp := fmt.Sprintf(stampFormat, last.ID, last.At.UTC().Format(time.RFC3339), last.Actor)
	switch {
	case last.ID == "" && issue.State != github.IssueStateClosed:
		return closingState{}
	case last.ID == "":
		return closingState{cause: fmt.Sprintf("issue #%d закрыта, но история issue не называет события закрытия: "+
			"состояние сверяется с GitHub вручную", task.Number)}
	case last.Kind == github.EventReopened && last.At.Before(closure.ResultAt):
		// Closed and opened again before the result: the issue is open, and nothing stands.
		return closingState{}
	case last.Kind == github.EventReopened:
		return closingState{cause: fmt.Sprintf("issue #%d закрыта и открыта снова после результата на %s: %s — "+
			"закрытие отменено, нужен разбор: закройте issue снова после результата либо прекратите задачу",
			task.Number, closure.MergeSHA, stamp)}
	case last.At.Before(closure.ResultAt):
		return closingState{cause: fmt.Sprintf("issue #%d закрыта до подтверждения результата на %s: %s — откройте issue "+
			"и закройте его после результата либо прекратите задачу", task.Number, closure.MergeSHA, stamp)}
	case issue.StateReason == github.IssueNotPlanned:
		return closingState{cause: fmt.Sprintf("issue #%d закрыта как отменённая (not planned): %s — выполненная задача "+
			"закрывается как выполненная, нужен разбор", task.Number, stamp)}
	case deciders != nil && !deciders(last.Actor):
		return closingState{cause: fmt.Sprintf("issue #%d закрыта учётной записью, которая не решает за проект: %s — "+
			"закрытие подтверждает только владелец проекта или его администратор, нужен разбор", task.Number, stamp)}
	}
	return closingState{event: last}
}

// askClosing moves the attempt to the human for the closing of its issue, as askApproval does for
// an approval of the merge: the issue gets its label first, then the notice with its delivery
// event is stored, then the journal gets the stage. The step of the wait reads GitHub for the
// closing (waitedClosing), not the discussion.
func (d *Dispatcher) askClosing(ctx context.Context, attempt store.Attempt, task store.Task,
	decision *Decision) (MergeResult, error) {
	n := d.closingNotice(task, attempt)
	if err := d.github.AddLabels(ctx, d.config.Repo, task.Number, []string{store.LabelNeedsHuman}); err != nil {
		return MergeResult{}, fmt.Errorf("переход к ожиданию человека не сохранён, задача %d: %w", task.ID, err)
	}
	if _, _, err := d.store.WaitForDecision(ctx, n); err != nil {
		return MergeResult{}, err
	}
	if _, err := d.setStage(ctx, attempt, store.StageNeedsHuman, n.Reason, store.Call{}); err != nil {
		return MergeResult{}, err
	}
	return MergeResult{Result: Result{Stage: store.StageNeedsHuman, Reason: n.Reason, SHA: attempt.SHA},
		Merge: attempt.MergeSHA, Admission: decision}, nil
}

// closingNotice is the notice of the closing of the issue of the task: the cause, one question
// and the one decision — the closing of the issue by the owner is the answer, a line of
// decision is not needed. The texts depend on the stored state alone, so every step that comes
// to the same wait finds the same open notice instead of replacing it. The version of the object
// is the commit of the merge the result was confirmed on; the notice carries the version of the
// policy, the version of the defaults and the fold of the flags the question is asked under.
func (d *Dispatcher) closingNotice(task store.Task, attempt store.Attempt) store.Notice {
	reason := fmt.Sprintf("%sCI целевой ветки в %s на %s успешен; нужно закрытие issue владельцем "+
		"(human.close_issue = true, политика %s)", ResultConfirmed, d.config.Base, attempt.MergeSHA, d.config.Exception.Version)
	return store.Notice{
		RepoID:          task.RepoID,
		AttemptID:       attempt.ID,
		Kind:            CloseKind,
		Object:          fmt.Sprintf("issue #%d", task.Number),
		Version:         attempt.MergeSHA,
		Reason:          reason,
		Question:        fmt.Sprintf("Закрыть issue #%d как выполненную после результата на %s?", task.Number, attempt.MergeSHA),
		Options:         []store.Option{{Action: notice.ActionApprove, Title: "Закрыть issue как выполненную: само закрытие issue — и есть ответ, строка решения не нужна"}},
		Number:          task.Number,
		Discussion:      task.URL,
		PolicyVersion:   d.config.Exception.Version,
		DefaultsVersion: d.config.Exception.DefaultsVersion,
		FlagsVersion:    d.config.Exception.FlagsVersion,
	}
}

// waitedClosing is the step of an attempt that waits for the closing of its issue by a human
// (human.close_issue on). The closing itself answers the notice, so the discussion is not read:
// GitHub is asked for the issue and its history (readClosing). A closing that stands completes
// the task, one that goes to the human is an exception of the task, and otherwise the wait
// stands with the cause saying what is waited for — a notice of another version of the policy
// is issued anew under the one that stands now (reissue). While the flag was turned off the
// coordinator decides: the notice is withdrawn, the label leaves the issue and the attempt
// returns to the stage closing, where the step closes the issue by the rule of the policy.
func (d *Dispatcher) waitedClosing(ctx context.Context, attempt store.Attempt, latest store.Notice,
	saved Result) (Result, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	closure, err := d.store.Closure(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	if d.config.Exception.AutoClose {
		if err := d.closeNotice(ctx, latest); err != nil {
			return Result{}, err
		}
		if err := d.unlabel(ctx, attempt); err != nil {
			return Result{}, err
		}
		reason := attempt.Reason + d.config.Exception.DecidedBy(CloseKind) +
			"; одобрение закрытия не требуется, шаг закрытия оценит его по правилу политики"
		if _, err := d.setStage(ctx, attempt, store.StageClosing, reason, store.Call{}); err != nil {
			return Result{}, err
		}
		return Result{Stage: store.StageClosing, Reason: reason, SHA: attempt.SHA}, nil
	}
	state, err := d.readClosing(ctx, task, closure)
	if err != nil {
		return Result{}, err
	}
	if state.cause != "" {
		return d.needsHuman(ctx, attempt, store.Call{}, state.cause)
	}
	if state.event.ID != "" {
		return d.closedIssue(ctx, attempt, task, state.event)
	}
	saved.Cause = fmt.Sprintf("issue #%d ещё не закрыта: задача завершится событием закрытия после результата на %s",
		task.Number, closure.MergeSHA)
	reissued, created, err := d.reissue(ctx, latest)
	if err != nil {
		return Result{}, err
	}
	if created {
		saved.Cause += reissuedCause(latest, reissued)
	}
	return saved, nil
}

// closeNotice ends the wait for the closing without the issue closed: an open notice is
// withdrawn, so an answer to it decides nothing; a closed one keeps its record.
func (d *Dispatcher) closeNotice(ctx context.Context, latest store.Notice) error {
	if latest.State != store.NoticeOpen {
		return nil
	}
	return d.store.WithdrawNotice(ctx, latest.ID)
}

// closedIssue completes the task: the event of the closing is recorded as what confirmed it,
// the open notice of the wait — if the task waited for a human — is resolved by the closing
// itself, the label leaves the issue and the journal gets the stage done. A step that is cut
// off in between finds the same event again and completes the task without asking anything.
func (d *Dispatcher) closedIssue(ctx context.Context, attempt store.Attempt, task store.Task,
	event github.Event) (Result, error) {
	if err := d.store.ClosingConfirmed(ctx, attempt.ID, event.ID, event.At, event.Actor); err != nil {
		return Result{}, err
	}
	notices, err := d.store.AttemptNotices(ctx, attempt.ID, store.NoticeOpen)
	if err != nil {
		return Result{}, err
	}
	for _, opened := range notices {
		if opened.Kind != CloseKind {
			continue
		}
		if event.Actor == "" {
			if err := d.store.WithdrawNotice(ctx, opened.ID); err != nil {
				return Result{}, err
			}
			continue
		}
		// The decision of the owner is the closing: its record names the event in place of the
		// comment, with the issue as the discussion.
		if _, err := d.store.ResolveNotice(ctx, opened.ID, store.Answer{Action: notice.ActionApprove,
			Author: event.Actor, CommentID: event.ID, CommentURL: task.URL, At: event.At}); err != nil {
			return Result{}, err
		}
	}
	if d.config.Exception != nil {
		if err := d.unlabel(ctx, attempt); err != nil {
			return Result{}, err
		}
	}
	reason := fmt.Sprintf("issue #%d закрыта после результата на %s: событие %s в %s (учётная запись %s) — задача выполнена",
		task.Number, attempt.MergeSHA, event.ID, event.At.UTC().Format(time.RFC3339), event.Actor)
	if _, err := d.setStage(ctx, attempt, store.StageDone, reason, store.Call{}); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageDone, Reason: reason, SHA: attempt.SHA}, nil
}
