package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// DefaultRetries is the limit of the repeats of an action of an attempt that failed because
// GitHub was unavailable, when the config sets none.
const DefaultRetries = 3

// ErrRetry means the action of the attempt was not repeated: the term of the next repeat has not
// come. The error also carries github.ErrUnavailable, the cause the repeat is counted for.
var ErrRetry = errors.New("повтор не настал")

// ExceptionKind names the notices of an exception of the task: a limit reached, a conflict or no
// safe action left. It is the name of the flag human.exception of the policy.
const ExceptionKind = "exception"

// Exception is what the dispatcher takes from the policy of the registered project for an
// exception of the task and for the approvals of the merge; it is named after its first use.
// Without one — the installation without a policy — the attempt goes to the human as in M1:
// with the label and without a notice, and no decision is read; the merge waits for no approval,
// and every change of the gates holds the merge as the decision of the owner.
type Exception struct {
	// Human is the flag human.exception: on — the attempt goes to the human with a notice and
	// waits for the decision; off — the coordinator ends the attempt without success with the
	// cause, and no label and no notice are made.
	Human bool
	// AutoMerge is the flag human.pr turned off: the coordinator performs the admission and the
	// merge after the PASS and the other checks. With it off the merge waits for the approval of
	// the owner of the HEAD of the pull request (notice of the kind pr).
	AutoMerge bool
	// AutoGates is the flag human.protected turned off: the coordinator lets through the changes
	// of the gates the policy lists (Gates) and ends the attempt without success on any other.
	// With it off a change of the gates waits for a separate approval of the owner (notice of
	// the kind protected).
	AutoGates bool
	// AutoClose is the flag human.close_issue turned off: once the result of the task is
	// confirmed in the working branch, the coordinator closes the issue as completed itself —
	// once — and checks the state in GitHub. With it off the coordinator closes nothing and
	// waits until the issue is closed by the owner of the project or one of its administrators
	// (Deciders); without a policy any closing after the result confirms the task, as the
	// operator closes the issue in M1.
	AutoClose bool
	// AutoUpdate is the key agent.branch_autoupdate turned on: when the working branch moved
	// after the PASS, the coordinator merges the working branch into the branch of the task and
	// pushes by itself, and the new commit passes the checks and the review anew. With it off the
	// coordinator asks the human (notice of the kind base-moved); the answer «update» makes the
	// coordinator do the same, and a refusal ends the attempt without success.
	AutoUpdate bool
	// Gates are the changes of the gates the policy lists for AutoGates.
	Gates []string
	// Version is the version of the policy the decisions are checked against: a decision taken
	// under another version is taken back before it acts, and an open notice of another version
	// is issued anew under it (reissue) while nobody answered. Deciders says whose answer
	// decides for the project. The policy of the project satisfies it.
	Version  string
	Deciders notice.Deciders

	// From says, by the flag of the human, where its effective value comes from — the policy of
	// the project, the file of the defaults of the installation or the program —, and
	// DefaultsVersion is the version of that file. The reason of an attempt names the file the
	// decision of the coordinator was taken by. A rule built without them, as the tests of the
	// dispatcher build it, names the policy alone.
	From            map[string]policy.Source
	DefaultsVersion string
	// FlagsVersion is the fold of the effective flags of the project — human.* and agent.* —
	// (policy.Policy.FlagsVersion). Every notice the dispatcher stores carries it with the two
	// versions, and a decision is checked against it before it acts (notice.Recheck): the same
	// policy under other effective flags asks the question anew. Empty in a rule built without
	// it: then a notice or a decision is checked by the policy alone.
	FlagsVersion string
}

// CoordinatorDecision starts the part of a reason that names the source of a decision of the
// coordinator: a flag of the human that is turned off, not a human. The panel reads the flag and
// the file of it.
const CoordinatorDecision = "решение КМ: human."

// DecidedBy names the source of the decision of the coordinator by a flag of the human that is
// turned off — not a human —, by the file the effective value of the flag comes from: the file
// of the defaults of the installation or the policy of the project, each by its version. The
// value built into the program is on for every flag of the human, so it decides nothing here.
func (e *Exception) DecidedBy(flag string) string {
	if e.From[flag] == policy.SourceDefaults {
		return "; " + CoordinatorDecision + flag + " = false (умолчания " + e.DefaultsVersion + ")"
	}
	return "; " + CoordinatorDecision + flag + " = false (политика " + e.Version + ")"
}

// coordinatorDecision names the source of the decision that ends an attempt without success:
// the coordinator by the flag human.exception, not a human.
func (e *Exception) coordinatorDecision() string {
	return e.DecidedBy(policy.FlagException)
}

// versionOf is the version of the object of the notice of the attempt: the commit of the pull
// request the attempt stands on, or — before there is a pull request — the revision of the body
// of the issue the attempt was reserved by.
func versionOf(attempt store.Attempt) string {
	if attempt.SHA != "" {
		return attempt.SHA
	}
	sum := sha256.Sum256([]byte(attempt.IssueBody))
	return hex.EncodeToString(sum[:])
}

// retried performs one action of the attempt — a step, a merge step or a check — with the
// limited repeat of its failure because GitHub was unavailable. Before the term of the next
// repeat the action is not repeated at all (ErrRetry), so a poll spends no repeat. An action
// that succeeds drops the count: the next failure starts it anew. A failure of another kind
// comes back as it is. A failure because GitHub is unavailable is counted (failed): within the
// limit the error comes back with the count and the term; at the limit the action is not
// repeated, and the attempt goes the way of an exception by the flag human.exception.
func (d *Dispatcher) retried(ctx context.Context, taskID int64, action func() (Result, error)) (Result, error) {
	attempt, err := d.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Result{}, err
	}
	if err := d.repeatDue(ctx, attempt); err != nil {
		return Result{}, err
	}
	result, err := action()
	if err == nil {
		// The count of the repeats stays with an attempt that ended without success: the panel
		// names how many were left.
		if attempt.Stage != store.StageUnsuccessful {
			if err := d.store.ClearRetry(ctx, attempt.ID); err != nil {
				return Result{}, err
			}
		}
		return result, nil
	}
	if !errors.Is(err, github.ErrUnavailable) {
		return Result{}, err
	}
	return d.failed(ctx, attempt, err)
}

// repeatDue refuses the action while the term of the next repeat has not come. Without a pause
// every call repeats at once.
func (d *Dispatcher) repeatDue(ctx context.Context, attempt store.Attempt) error {
	if d.config.RetryPause <= 0 {
		return nil
	}
	pending, err := d.store.Retry(ctx, attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !d.now().Before(pending.DueAt) {
		return nil
	}
	return fmt.Errorf("%w: %s; повтор %d из %d, следующий не раньше %s: %w", ErrRetry, pending.Cause, pending.Spent,
		pending.Repeats, pending.DueAt.UTC().Format(time.RFC3339), github.ErrUnavailable)
}

// failed counts the failure because GitHub was unavailable. A wait that is set by design — the
// wait for a decision of the human — is no exception, however long GitHub fails: the reading
// of its discussion is postponed and spends no repeat. Anywhere else the count grows up to the
// limit Retries; at the limit the attempt goes the way of an exception with the cause.
func (d *Dispatcher) failed(ctx context.Context, attempt store.Attempt, cause error) (Result, error) {
	pending, err := d.store.Retry(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	spent := pending.Spent + 1
	if spent > d.config.Retries {
		// The limit was reached before and the transition did not get recorded: the count
		// does not grow past the limit.
		spent = d.config.Retries
	}
	waiting := attempt.Stage == store.StageNeedsHuman
	if waiting {
		spent = pending.Spent
	}
	due := d.now().Add(d.config.RetryPause)
	if err := d.store.SaveRetry(ctx, store.Retry{AttemptID: attempt.ID, Spent: spent, Repeats: d.config.Retries,
		DueAt: due, Cause: cause.Error()}); err != nil {
		return Result{}, err
	}
	if waiting || spent < d.config.Retries {
		return Result{}, fmt.Errorf("%w; повтор %d из %d, следующий не раньше %s", cause, spent, d.config.Retries,
			due.UTC().Format(time.RFC3339))
	}
	return d.needsHuman(ctx, attempt, store.Call{}, fmt.Sprintf("исчерпан предел повторов: %d из %d; %v", spent,
		d.config.Retries, cause))
}

// needsHuman moves the attempt to the human with the cause of its exception. By the flag
// human.exception of the policy of the project the attempt either goes to the human — the issue
// gets its label, the notice with its delivery event is stored and the journal gets the stage —,
// or ends without success (unsuccessful). Without a policy the attempt goes to the human as in
// M1, without a notice. The notice comes before the stage: a process cut off between them finds
// the same open notice on the next step, since the cause is the same.
func (d *Dispatcher) needsHuman(ctx context.Context, attempt store.Attempt, call store.Call, cause string) (Result, error) {
	return d.toDecision(ctx, attempt, call, cause, d.exceptionNotice)
}

// toDecision leads the attempt to the human with the cause of its exception as needsHuman says;
// notice builds the notice of the cause — the one of every exception, or the one of a call that
// stopped by the rules of its role, whose question names what the human is to do.
func (d *Dispatcher) toDecision(ctx context.Context, attempt store.Attempt, call store.Call, cause string,
	notice func(store.Task, store.Attempt, string) store.Notice) (Result, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	if d.config.Exception != nil && !d.config.Exception.Human {
		return d.unsuccessful(ctx, attempt, call, cause+d.config.Exception.coordinatorDecision())
	}
	if err := d.toHumanLabel(ctx, task); err != nil {
		return Result{}, err
	}
	if d.config.Exception != nil {
		if _, _, err := d.store.WaitForDecision(ctx, notice(task, attempt, cause)); err != nil {
			return Result{}, err
		}
	}
	if _, err := d.setStage(ctx, attempt, store.StageNeedsHuman, cause, call); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageNeedsHuman, Reason: cause, SHA: attempt.SHA}, nil
}

// exceptionNotice is the notice of the exception of the attempt: the cause, one question and
// the two decisions for every exception. The texts depend on the cause alone, so every step
// that comes to the same exception finds the same open notice instead of replacing it; the
// answer is read in the discussion of the issue of the task and names the version of the attempt.
func (d *Dispatcher) exceptionNotice(task store.Task, attempt store.Attempt, cause string) store.Notice {
	return store.Notice{
		RepoID:    task.RepoID,
		AttemptID: attempt.ID,
		Kind:      ExceptionKind,
		Object:    fmt.Sprintf("issue #%d", task.Number),
		Version:   versionOf(attempt),
		Reason:    cause,
		Question:  "Работа над задачей остановлена. Продолжить работу над задачей или прекратить её?",
		Options: []store.Option{
			{Action: notice.ActionApprove, Title: "Продолжить работу над задачей: КМ вернёт попытку в прерванную " +
				"стадию и сделает один шаг сверх предела, который её остановил"},
			{Action: notice.ActionReject, Title: "Прекратить работу над задачей: попытка завершится без успеха, " +
				"потомки задачи останутся заблокированы"},
		},
		Number:          task.Number,
		Discussion:      task.URL,
		PolicyVersion:   d.config.Exception.Version,
		DefaultsVersion: d.config.Exception.DefaultsVersion,
		FlagsVersion:    d.config.Exception.FlagsVersion,
	}
}

// unsuccessful ends the attempt without success with the reason: the materials — the journal,
// the checks, the verdicts, the snapshot of the worktree and the calls — stay as they are,
// nothing is issued, the result is not confirmed, and the slot is free for another task. Every
// label of status leaves the issue first (clearStatus): the attempt may have got the label of
// the wait on the way here — by the wait for the unconfirmed stop of a call —, the ready label
// may have stayed since the issue was issued, and nobody is asked any more. An open notice is
// withdrawn. A call whose stop nobody confirmed keeps the slot, as any unknown stop does,
// until a check confirms it.
func (d *Dispatcher) unsuccessful(ctx context.Context, attempt store.Attempt, call store.Call,
	reason string) (Result, error) {
	if err := d.clearStatus(ctx, attempt); err != nil {
		return Result{}, err
	}
	opened, err := d.store.AttemptNotices(ctx, attempt.ID, store.NoticeOpen)
	if err != nil {
		return Result{}, err
	}
	for _, notice := range opened {
		if err := d.store.WithdrawNotice(ctx, notice.ID); err != nil {
			return Result{}, err
		}
	}
	switch err := d.store.ReleaseSlot(ctx, attempt.ID); {
	case err == nil, errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrCallActive):
	default:
		return Result{}, err
	}
	if _, err := d.setStage(ctx, attempt, store.StageUnsuccessful, reason, call); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageUnsuccessful, Reason: reason, SHA: attempt.SHA}, nil
}

// waited is the step of an attempt that waits for a human decision. Without a policy, and for
// a wait that has no notice the dispatcher reads — the unconfirmed stop of a call waits for
// Recheck —, the saved state comes back and nothing is read. With an open notice of an exception
// the discussion of the issue is read for the answer (notice.Answer): a comment of a call of a
// role of the coordinator is no answer, whatever it says. Without a valid answer the wait stands
// and Cause says why none was taken (unanswered); with one the decision is applied (decided). A
// notice whose decision was taken back before it could act asks anew. While the flag
// human.exception was turned off, the pending transition is evaluated anew under the policy that
// stands now: the coordinator decides by its rule. A notice of an approval of the merge — pr or
// protected — is read by waitedApproval: the question is about the commit of the pull request,
// and the answer comes from its discussion. A notice of the closing of the issue (close) is read
// by waitedClosing: the event of the closing in GitHub is the answer.
func (d *Dispatcher) waited(ctx context.Context, attempt store.Attempt) (Result, error) {
	saved := Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA}
	if d.config.Exception == nil {
		return saved, nil
	}
	notices, err := d.store.AttemptNotices(ctx, attempt.ID, "")
	if err != nil {
		return Result{}, err
	}
	var latest store.Notice
	for _, notice := range notices {
		if slices.Contains(readKinds, notice.Kind) {
			latest = notice
		}
	}
	if latest.ID == 0 {
		return saved, nil
	}
	switch latest.Kind {
	case CloseKind:
		// The closing of the issue is awaited: the event of GitHub answers, not the discussion.
		return d.waitedClosing(ctx, attempt, latest, saved)
	case ExceptionKind:
	default:
		return d.waitedApproval(ctx, attempt, latest, saved)
	}
	switch latest.State {
	case store.NoticeResolved:
		decision, err := d.store.Decision(ctx, latest.ID)
		if errors.Is(err, store.ErrNotFound) {
			return saved, nil
		}
		if err != nil {
			return Result{}, err
		}
		if !decision.RevokedAt.IsZero() {
			// The object or the policy changed before the decision could act: the wait asks
			// anew under what stands now.
			call, _, err := d.cameFrom(ctx, attempt)
			if err != nil {
				return Result{}, err
			}
			return d.needsHuman(ctx, attempt, call, attempt.Reason+"; решение отозвано: "+decision.RevokedBecause)
		}
		return d.decided(ctx, attempt, decision)
	case store.NoticeOpen:
	default:
		return saved, nil
	}
	if !d.config.Exception.Human {
		call, _, err := d.cameFrom(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		return d.unsuccessful(ctx, attempt, call, attempt.Reason+d.config.Exception.coordinatorDecision())
	}
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	calls, err := d.store.AllCalls(ctx)
	if err != nil {
		return Result{}, err
	}
	labels, err := d.github.IssueLabels(ctx, d.config.Repo, task.Number)
	if err != nil {
		return Result{}, err
	}
	got, err := notice.Answer(ctx, d.store, d.github, latest.ID, d.config.Repo, d.config.Exception.Deciders,
		notice.Standing{Version: versionOf(attempt), Labels: labels, Calls: notice.Spans(calls)})
	if err != nil {
		return Result{}, err
	}
	if got.Decision.ID != 0 {
		return d.decided(ctx, attempt, got.Decision)
	}
	return d.unanswered(ctx, saved, latest, got)
}

// unanswered ends the step of a wait whose discussion gave no answer the open notice takes: the
// stage and the reason of the attempt stand, and Cause says why no answer was taken. A refusal
// — a comment with a line of an answer that decides nothing, or the label of the wait taken
// off — is kept with the notice, for the panel to show the owner why it decides nothing; a
// discussion that holds no answer yet clears the cause. The record is written when the cause
// changed only: a poll writes nothing. An open notice under another version of the policy, or
// under other effective flags of the project — the file of the defaults was edited in a flag
// the project takes from it —, is issued anew under what stands now (reissue): its refusal is
// not kept — the former notice is closed, and the next step reads the discussion for the new
// one —, and Cause names the reissue.
func (d *Dispatcher) unanswered(ctx context.Context, saved Result, latest store.Notice,
	got notice.Result) (Result, error) {
	kept := Result{Stage: saved.Stage, Reason: saved.Reason, SHA: saved.SHA, Cause: got.Cause}
	if d.underTheRule(latest) {
		refusal := ""
		if got.Refused {
			refusal = got.Cause
		}
		if latest.Refusal != refusal {
			if err := d.store.RefuseAnswer(ctx, latest.ID, refusal); err != nil {
				return Result{}, err
			}
		}
		return kept, nil
	}
	reissued, created, err := d.reissue(ctx, latest)
	if err != nil {
		return Result{}, err
	}
	if created {
		kept.Cause += reissuedCause(latest, reissued)
	}
	return kept, nil
}

// underTheRule reports whether the open notice stands under the policy that stands now: under
// its version and under its effective flags, as the rule of the config names them. A notice
// without a fold — of a former version of the program — stands under any fold
// (store.SameFlags), so the update of the program alone issues nothing anew.
func (d *Dispatcher) underTheRule(latest store.Notice) bool {
	return latest.PolicyVersion == d.config.Exception.Version &&
		store.SameFlags(latest.FlagsVersion, d.config.Exception.FlagsVersion)
}

// reissue issues the open notice anew under the policy that stands now and returns it with
// true. The policy may change while the attempt waits — the owner edits the file of the policy,
// or the file of the defaults in a flag the project takes from it —, and the wait must not
// become unsolvable by that: the former notice is closed as superseded, and the same question —
// the object and its version, the cause, the decisions and the discussion — is stored with its
// own identifier and its delivery event under the current version of the policy, the current
// version of the defaults and the current fold of the flags; the cause names the version of the
// policy where it named the former one. The answer of the owner names the new identifier; an
// answer by the former one decides nothing. The discussion is read for the former notice before
// the notice comes here: an answer the owner wrote before is taken and checked by the rule of
// the policy (notice.Recheck) — a decision under another version of the policy or under other
// flags is taken back and asked anew —, and only without an answer is the notice issued anew.
// A notice that is not open, or that stands under the policy that stands now, is returned with
// false and nothing is stored.
func (d *Dispatcher) reissue(ctx context.Context, latest store.Notice) (store.Notice, bool, error) {
	if latest.State != store.NoticeOpen || d.underTheRule(latest) {
		return store.Notice{}, false, nil
	}
	n := latest
	n.ID, n.State, n.Refusal = 0, "", ""
	n.PolicyVersion, n.DefaultsVersion, n.FlagsVersion = d.config.Exception.Version,
		d.config.Exception.DefaultsVersion, d.config.Exception.FlagsVersion
	n.Reason = strings.ReplaceAll(latest.Reason, latest.PolicyVersion, n.PolicyVersion)
	return d.store.WaitForDecision(ctx, n)
}

// reissuedCause says in the cause of a step that the notice was issued anew because the policy
// or its effective flags changed: the former identifier, the version of the policy that stands
// now and the identifier the answer names from now on.
func reissuedCause(latest, reissued store.Notice) string {
	if latest.PolicyVersion == reissued.PolicyVersion {
		return fmt.Sprintf("; действующие флаги изменились: обращение %d переиздано как обращение %d",
			latest.ID, reissued.ID)
	}
	return fmt.Sprintf("; политика изменилась: обращение %d переиздано под версией %s как обращение %d",
		latest.ID, reissued.PolicyVersion, reissued.ID)
}

// decided applies the decision of the owner to the attempt whose exception it answers. Before
// anything follows, the decision is checked again against the policy and the object: a decision
// taken back decides nothing, and the next step asks anew under the version of the policy that
// stands now. The label of the wait leaves the issue first — while it stands, the attempt waits
// —: the refusal ends the attempt without success, and the approval returns the attempt to the
// stage the wait began in with one step past the limit that stopped it (store.Decided): a new
// budget is granted by an explicit decision alone. A wait for a pull request returns to the
// developer instead: a wait that ran out is not waited for again.
func (d *Dispatcher) decided(ctx context.Context, attempt store.Attempt, decision store.Decision) (Result, error) {
	stands, err := notice.Recheck(ctx, d.store, decision, d.config.Exception.Version, versionOf(attempt),
		d.config.Exception.FlagsVersion)
	if err != nil {
		return Result{}, err
	}
	if !stands {
		stored, err := d.store.Decision(ctx, decision.NoticeID)
		if err != nil {
			return Result{}, err
		}
		return Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA,
			Cause: "решение отозвано: " + stored.RevokedBecause}, nil
	}
	if decision.Action == notice.ActionReject {
		// The label leaves the issue inside unsuccessful, before any record.
		return d.unsuccessful(ctx, attempt, store.Call{}, fmt.Sprintf("%s; прекращено по решению %s (%s)", attempt.Reason,
			decision.Author, decision.CommentURL))
	}
	if err := d.unlabel(ctx, attempt); err != nil {
		return Result{}, err
	}
	_, former, err := d.cameFrom(ctx, attempt)
	if err != nil {
		return Result{}, err
	}
	if former == store.StageWaitingPR {
		former = store.StageDeveloping
	}
	reason := fmt.Sprintf("решение %s: продолжить работу над задачей (%s); один шаг сверх предела, который "+
		"остановил попытку, разрешён", decision.Author, decision.CommentURL)
	if _, err := d.store.Decided(ctx, attempt.ID, former, reason, attempt.SHA); err != nil {
		return Result{}, err
	}
	return Result{Stage: former, Reason: reason, SHA: attempt.SHA}, nil
}

// cameFrom returns the call the attempt waits for the human for — the one the last entry of the
// wait names, a call of ID 0 when no entry does — and the stage the attempt stood in before it
// went to wait for the human. Without a journal the attempt stood in developing, where every
// attempt begins.
func (d *Dispatcher) cameFrom(ctx context.Context, attempt store.Attempt) (store.Call, string, error) {
	call, former := store.Call{}, store.StageDeveloping
	events, err := d.store.Events(ctx, attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		return call, former, nil
	}
	if err != nil {
		return store.Call{}, "", err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Stage != store.StageNeedsHuman {
			former = events[i].Stage
			break
		}
	}
	for i := len(events) - 1; i >= 0; i-- {
		switch {
		case events[i].Stage != store.StageNeedsHuman:
			return store.Call{}, former, nil
		case events[i].CallID > 0:
			call, err = d.store.Call(ctx, events[i].CallID)
			return call, former, err
		}
	}
	return call, former, nil
}

// granted says whether the decision of the owner lets the step of the stage of the attempt run
// once past the limit that stopped it.
func (d *Dispatcher) granted(ctx context.Context, attempt store.Attempt) (bool, error) {
	granted, err := d.store.Granted(ctx, attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return granted, err
}
