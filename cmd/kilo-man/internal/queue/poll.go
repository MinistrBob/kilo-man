package queue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// DefaultLabel is the label of the ready issues built into the program (policy.DefaultLabel). The
// poll takes the issues by the effective label of the project when the input names none: the one
// its policy names, else the one the file of the defaults of the installation names, else this
// one.
const DefaultLabel = policy.DefaultLabel

// Source is what the poll reads from GitHub: the issue and its labels, the open issues with
// the label, the events of the issue and its predecessors. The adapter of GitHub is a Source.
type Source interface {
	IssueReader
	LabelReader
	LabeledIssues(ctx context.Context, repo, label string) ([]github.Issue, error)
	IssueEvents(ctx context.Context, repo string, number int) ([]github.Event, error)
	BlockedBy(ctx context.Context, repo string, number int) ([]github.Issue, error)
}

// PollInput selects one poll of the label: the registered project by its name owner/name,
// the label — the effective label of the project when empty — and the common limit of the
// simultaneously running agents, as for a reserve.
type PollInput struct {
	Project string
	Slots   int
	Label   string
}

// States of the outcome of one issue of the poll.
const (
	// OutcomeReserved means the poll reserved the task and the attempt.
	OutcomeReserved = "reserved"
	// OutcomeRepeated means the task had an active attempt already: nothing was created.
	OutcomeRepeated = "repeated"
	// OutcomeBlocked means the issue was not issued and nothing was started; the cause is kept.
	OutcomeBlocked = "blocked"
	// OutcomeCancelled means the label was taken off before the reserve; the cause is kept.
	OutcomeCancelled = "cancelled"
)

// Outcome is what the poll did with one issue of the list. State is one of OutcomeReserved,
// OutcomeRepeated, OutcomeBlocked and OutcomeCancelled; Reason is the cause of a refusal or of
// a cancellation, empty otherwise; Task, Attempt and Slot belong to a reserve or to the active
// attempt that was found.
type Outcome struct {
	Number  int
	State   string
	Reason  string
	Task    int64
	Attempt int64
	Slot    *int
}

// Report is the result of one poll: the label it took the issues by and what it did with each
// issue of the list, oldest first.
type Report struct {
	Label    string
	Outcomes []Outcome
}

// Poll reads the whole list of the open issues with the label of the registered project and
// issues each of them through Reserve, the operation of the command of the command line: the
// policy decides, the label does not. The label is the effective one of the project when the
// input names none. Before the reserve the poll checks what change 001 asks
// of the background path: the label was put by a trusted initiator of the policy, the issue
// was not changed after that — a change of the task needs a new confirmation —, and no
// predecessor stands in the way. The reserve then reads the issue, its labels and its
// predecessors again and issues only what stands as this verified reading. An issue that does
// not pass is not issued and its input keeps the cause in SQLite, as an issue that finds the
// slots busy or a path or a shared resource of its section "Затрагивает" held by the active
// attempt of another task — the poll goes on to the next issue, and the free slot goes to an
// independent one; a label taken off before the reserve cancels the start with its cause kept. A
// task with an active attempt is left as it is: after a reserve the label no longer concerns
// the work. One exception returns a task to work: the label put on the issue again after its
// attempt ended without success issues the task anew. When GitHub cannot be asked the poll
// returns the error and decides nothing: the issue is read at the next successful poll.
func Poll(ctx context.Context, st *store.Store, gh Source, in PollInput) (Report, error) {
	if in.Slots < 1 {
		return Report{}, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", store.ErrInvalid, in.Slots)
	}
	project, settings, err := prepare(ctx, st, in.Project)
	if err != nil {
		return Report{}, err
	}
	label := labelOf(in.Label, settings)
	issues, err := gh.LabeledIssues(ctx, project.Name, label)
	if err != nil {
		return Report{}, err
	}
	report := Report{Label: label}
	for _, listed := range issues {
		outcome, err := pollIssue(ctx, st, gh, project, settings, in.Slots, label, listed)
		if err != nil {
			return Report{}, err
		}
		report.Outcomes = append(report.Outcomes, outcome)
	}
	return report, nil
}

// pollIssue takes one issue of the list through the checks of the background path and the
// reserve, and keeps the decision of the input in SQLite. A task whose active attempt runs or
// waits is left as it is. A task whose attempt ended without success is left as it is too,
// unless the label was put on the issue again after the attempt ended: that confirmation is
// the explicit new input that issues the task anew — the former attempt gives way to a new
// one (putAgain, Checked.Reissue).
func pollIssue(ctx context.Context, st *store.Store, gh Source, project store.Project, settings policy.Policy,
	slots int, label string, listed github.Issue) (Outcome, error) {
	// A task with an active attempt is issued already: the label no longer concerns the work.
	// An attempt that ended without success may be issued anew by a new confirmation.
	var former store.Attempt
	task, err := st.Task(ctx, project.RepoID, listed.IssueID)
	if err == nil {
		attempt, err := st.ActiveAttempt(ctx, task.ID)
		switch {
		case err == nil && attempt.Stage != store.StageUnsuccessful:
			return repeated(ctx, st, task, attempt)
		case err == nil:
			former = attempt
		case !errors.Is(err, store.ErrNotFound):
			return Outcome{}, err
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return Outcome{}, err
	}

	in := store.Input{RepoID: project.RepoID, IssueID: listed.IssueID, Number: listed.Number, Label: label}
	keep := func(state, reason string) (Outcome, error) {
		record := in
		record.State, record.Reason = state, reason
		if err := st.SaveInput(ctx, record); err != nil {
			return Outcome{}, err
		}
		return Outcome{Number: listed.Number, State: state, Reason: reason}, nil
	}
	issue, err := gh.Issue(ctx, project.Name, listed.Number)
	if err != nil {
		if unasked(err) {
			return Outcome{}, err
		}
		return keep(store.InputBlocked, err.Error())
	}
	if err := admitted(project, settings, issue); err != nil {
		return keep(store.InputBlocked, err.Error())
	}
	events, err := gh.IssueEvents(ctx, project.Name, issue.Number)
	if err != nil {
		if unasked(err) {
			return Outcome{}, err
		}
		// GitHub answered, but the history cannot be read in order: this issue alone is blocked.
		return keep(store.InputBlocked, fmt.Sprintf("историю issue %s#%d проверить нельзя: %v", project.Name, issue.Number, err))
	}
	trust, decision, reason := confirmation(events, label, settings)
	if trust.ID != "" {
		in.EventID, in.EventAt, in.Actor = trust.ID, trust.At, trust.Actor
	}
	if former.ID != 0 {
		again, err := putAgain(ctx, st, former, trust)
		if err != nil {
			return Outcome{}, err
		}
		if !again {
			// The label that stayed on, or one put again before the attempt ended, is no new
			// input: the attempt that ended is left as it is.
			return repeated(ctx, st, task, former)
		}
	}
	if decision == gone {
		// The list was read before the label was taken off: there is nothing to start.
		return keep(store.InputCancelled, reason)
	}
	if decision == refused {
		return keep(store.InputBlocked, reason)
	}
	if reason = unchanged(issue, trust); reason != "" {
		return keep(store.InputBlocked, reason)
	}
	blockers, err := gh.BlockedBy(ctx, project.Name, issue.Number)
	if err != nil {
		if unasked(err) {
			return Outcome{}, err
		}
		return keep(store.InputBlocked, fmt.Sprintf("предшественников issue %s#%d проверить нельзя: %v",
			project.Name, issue.Number, err))
	}
	for _, blocker := range blockers {
		if reason := predecessorStands(ctx, st, blocker); reason != "" {
			return keep(store.InputBlocked, reason)
		}
	}

	// The reserve reads the issue and the predecessors again and compares them with this reading.
	checked := Checked{Body: issue.Body, EventID: trust.ID, EventAt: trust.At, Blockers: blockers, Reissue: former.ID}
	reserved, err := Reserve(ctx, st, gh, Input{Project: project.Name, Issue: issue.Number, Slots: slots, Label: label,
		Checked: &checked})
	switch {
	case err == nil:
		if reserved.Repeated {
			// The attempt appeared between the reading of the list and the reserve: it stands.
			return Outcome{Number: issue.Number, State: OutcomeRepeated, Task: reserved.Task,
				Attempt: reserved.Attempt, Slot: reserved.Slot}, nil
		}
		attempt, err := st.ActiveAttempt(ctx, reserved.Task)
		if err != nil {
			return Outcome{}, err
		}
		in.State, in.Revision, in.AttemptID = store.InputReserved, revision(attempt.IssueBody), reserved.Attempt
		if err := st.SaveInput(ctx, in); err != nil {
			return Outcome{}, err
		}
		return Outcome{Number: issue.Number, State: OutcomeReserved, Task: reserved.Task, Attempt: reserved.Attempt,
			Slot: reserved.Slot}, nil
	case errors.Is(err, ErrLabelRemoved):
		return keep(store.InputCancelled, err.Error())
	case unasked(err):
		return Outcome{}, err
	default:
		return keep(store.InputBlocked, err.Error())
	}
}

// repeated is the outcome of an issue whose task keeps its active attempt: nothing is issued,
// and the slot is reported when the attempt holds one.
func repeated(ctx context.Context, st *store.Store, task store.Task, attempt store.Attempt) (Outcome, error) {
	outcome := Outcome{Number: task.Number, State: OutcomeRepeated, Task: task.ID, Attempt: attempt.ID}
	if slot, err := st.Slot(ctx, attempt.ID); err == nil {
		outcome.Slot = &slot.Number
	} else if !errors.Is(err, store.ErrNotFound) {
		return Outcome{}, err
	}
	return outcome, nil
}

// putAgain reports whether the confirmation of the label came after the attempt ended: the
// event that put the label stands later than the last entry of the journal of the attempt.
// That is the explicit new input that issues a task whose attempt stopped without success
// anew — the owner takes the label off and puts it again —; the label that stayed on from
// the first issue is no new input, and neither is one put again before the attempt ended.
func putAgain(ctx context.Context, st *store.Store, attempt store.Attempt, trust github.Event) (bool, error) {
	ended, err := st.AttemptEnded(ctx, attempt.ID)
	if err != nil {
		return false, err
	}
	return trust.At.After(ended), nil
}

// Decisions on the confirmation of an issue by the label.
const (
	// confirmed means the last event of the label confirms the issue.
	confirmed = "confirmed"
	// refused means the label does not confirm the issue: the author is not trusted, the event
	// cannot be checked, or the dependencies were changed after the confirmation.
	refused = "refused"
	// gone means the history shows the label taken off after it was put.
	gone = "gone"
)

// confirmation reads the history of the issue for the label: the last event of the label put
// on the issue is the confirmation, when it stands in the history, names an author among the
// trusted initiators of the policy, and neither a taking off of the label nor a change of the
// dependencies follows it. A predecessor put on the issue or taken off it after the
// confirmation is a change of the task that no new confirmation covers; it is read from the
// events and not from the time of the change, for GitHub does not name every change of the
// dependencies in it. The events of the dependencies before the confirmation belong to the
// confirmed revision. The reason tells why the issue is not confirmed, or why the label is
// gone; both are empty when it is confirmed.
func confirmation(events []github.Event, label string, settings policy.Policy) (github.Event, string, string) {
	var trust github.Event
	after := -1
	for i, event := range events {
		if event.Kind == github.EventLabeled && event.Label == label {
			trust, after = event, i+1
		}
	}
	if trust.ID == "" {
		return github.Event{}, refused, fmt.Sprintf("в истории issue нет события постановки метки %q: "+
			"автора и момент события проверить нельзя", label)
	}
	if trust.Actor == "" {
		return trust, refused, fmt.Sprintf("событие постановки метки %q не называет автора: "+
			"полномочия инициатора не проверить", label)
	}
	if !settings.Initiates(trust.Actor) {
		return trust, refused, fmt.Sprintf("метку %q поставил посторонний %q, а не доверенный инициатор политики %s",
			label, trust.Actor, settings.Path)
	}
	for _, event := range events[after:] {
		const layout = "2006-01-02T15:04:05Z"
		switch {
		case event.Kind == github.EventUnlabeled && event.Label == label:
			return github.Event{}, gone, fmt.Sprintf("метка %q снята до резерва: история issue показывает снятие после "+
				"постановки, запуск отменён", label)
		case event.Kind == github.EventBlockedByAdded:
			return trust, refused, dependenciesChanged("добавлен предшественник", event, trust, label, layout)
		case event.Kind == github.EventBlockedByRemoved:
			return trust, refused, dependenciesChanged("снят предшественник", event, trust, label, layout)
		}
	}
	return trust, confirmed, ""
}

// dependenciesChanged names the change of the dependencies after the confirmation: what was
// done to which predecessor and when, against the time of the confirmation.
func dependenciesChanged(what string, event, trust github.Event, label, layout string) string {
	return fmt.Sprintf("зависимости изменены после подтверждения: после постановки метки %q в %s %s #%d в %s: "+
		"правка зависимостей требует нового подтверждения — снимите и поставьте метку снова", label,
		trust.At.UTC().Format(layout), what, event.Subject, event.At.UTC().Format(layout))
}

// unchanged reports why the revision of the task cannot be told from the one at the moment of
// the confirmation, or empty when the issue stands as it was confirmed.
func unchanged(issue github.Issue, trust github.Event) string {
	const layout = "2006-01-02T15:04:05Z"
	if issue.UpdatedAt.IsZero() {
		return "GitHub не называет времени изменения issue: редакцию задания на момент события не проверить"
	}
	if issue.UpdatedAt.After(trust.At) {
		return fmt.Sprintf("issue изменена в %s, позже постановки метки в %s: правка задания после доверенного события требует "+
			"нового подтверждения — снимите и поставьте метку снова", issue.UpdatedAt.UTC().Format(layout), trust.At.UTC().Format(layout))
	}
	return ""
}

// unasked reports whether GitHub could not be asked: the answer is missing and no decision
// can be taken on it, neither to issue nor to refuse.
func unasked(err error) bool {
	return errors.Is(err, github.ErrUnavailable) || errors.Is(err, github.ErrUnauthorized)
}

// revision is the identity of the text of the task the decision was taken on.
func revision(body string) string {
	digest := sha256.Sum256([]byte(body))
	return hex.EncodeToString(digest[:])
}
