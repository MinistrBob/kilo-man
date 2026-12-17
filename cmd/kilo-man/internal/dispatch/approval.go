package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Kinds of the notices of the approvals of the merge. Each is the name of the flag human.* of
// the policy it comes from.
const (
	// PRKind is the approval of the merge of the pull request (human.pr): the owner approves the
	// HEAD of the pull request.
	PRKind = policy.FlagPR
	// ProtectedKind is the approval of a change of the gates of the pull request
	// (human.protected): a separate approval of the owner for this commit.
	ProtectedKind = policy.FlagProtected
)

// readKinds are the kinds of the notices the dispatcher reads in the wait for the human.
var readKinds = []string{ExceptionKind, PRKind, ProtectedKind, CloseKind}

// approval reports whether the approval of the owner stands for the commit: the latest notice of
// the kind about the pull request of the attempt was resolved by approve on this commit, under
// this version of the policy, and nobody took the decision back. A decision of another commit or
// of another version of the policy is taken back as it is read, and allows nothing.
func approval(ctx context.Context, st *store.Store, attemptID int64, kind, version, head string) (bool, error) {
	notices, err := st.AttemptNotices(ctx, attemptID, "")
	if err != nil {
		return false, err
	}
	var latest store.Notice
	for _, notice := range notices {
		if notice.Kind == kind {
			latest = notice
		}
	}
	if latest.ID == 0 || latest.State != store.NoticeResolved {
		return false, nil
	}
	decision, err := st.Decision(ctx, latest.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if decision.Action != notice.ActionApprove {
		return false, nil
	}
	return notice.Recheck(ctx, st, decision, version, head)
}

// gateRule is what the admission takes for the gates from what the config says of the policy of
// the project: nothing without a policy.
func gateRule(rule *Exception) *GateRule {
	if rule == nil {
		return nil
	}
	return &GateRule{Auto: rule.AutoGates, Allowed: rule.Gates, Version: rule.Version}
}

// approvalWaiting names the kind of the approval of the merge the attempt waits for by the
// policy, or nothing. Without a policy nothing waits. A change of the gates that waits for the
// owner comes first; then the merge of the pull request itself waits while human.pr is on and no
// approval of the owner stands for the commit of the decision.
func (d *Dispatcher) approvalWaiting(ctx context.Context, attemptID int64, decision Decision) (string, error) {
	rule := d.config.Exception
	if rule == nil {
		return "", nil
	}
	if len(decision.Gates) > 0 {
		return ProtectedKind, nil
	}
	if rule.AutoMerge {
		return "", nil
	}
	approved, err := approval(ctx, d.store, attemptID, PRKind, rule.Version, decision.Expected)
	if err != nil || approved {
		return "", err
	}
	return PRKind, nil
}

// approvalNotice is the notice of the approval of the merge of the kind: the cause, one question
// and the two decisions about the HEAD of the pull request. The texts depend on the stored state
// and the changed files alone, so every step that comes to the same wait finds the same open
// notice instead of replacing it; the answer is read in the discussion of the pull request and
// names the commit of the attempt.
func (d *Dispatcher) approvalNotice(task store.Task, attempt store.Attempt, pull store.PullRequest, kind string,
	decision Decision) store.Notice {
	n := store.Notice{RepoID: task.RepoID, AttemptID: attempt.ID, Kind: kind,
		Object: fmt.Sprintf("PR #%d", pull.Number), Version: attempt.SHA, Number: pull.Number,
		Discussion: pull.URL, PolicyVersion: d.config.Exception.Version}
	if kind == ProtectedKind {
		gates := strings.Join(slices.Sorted(slices.Values(decision.Gates)), ", ")
		n.Reason = fmt.Sprintf("PR #%d на %s изменяет гейты, нужно отдельное одобрение владельца (human.protected = true, "+
			"политика %s): %s", pull.Number, attempt.SHA, d.config.Exception.Version, gates)
		n.Question = fmt.Sprintf("Разрешить изменение гейтов в PR #%d на HEAD %s: %s?", pull.Number, attempt.SHA, gates)
		n.Options = []store.Option{
			{Action: notice.ActionApprove, Title: "Разрешить изменение гейтов на этом HEAD: дальше мерж решают остальные " +
				"условия допуска"},
			{Action: notice.ActionReject, Title: "Не разрешать: попытка завершится без успеха, PR останется открытым"},
		}
		return n
	}
	n.Reason = fmt.Sprintf("допуск к мержу выполнен: PR #%d на %s — обязательный CI успешен, независимый PASS reviewer, "+
		"исход каждого замечания подтверждён, база не менялась; нужно одобрение владельца (human.pr = true, политика %s)",
		pull.Number, attempt.SHA, d.config.Exception.Version)
	n.Question = fmt.Sprintf("Выполнить мерж PR #%d с HEAD %s в %s?", pull.Number, attempt.SHA, d.config.Base)
	n.Options = []store.Option{
		{Action: notice.ActionApprove, Title: "Слить PR с этим HEAD: КМ повторит допуск и отправит запрос мержа"},
		{Action: notice.ActionReject, Title: "Не сливать: попытка завершится без успеха, PR останется открытым"},
	}
	return n
}

// askApproval moves the attempt to the human for an approval of the merge of the kind, as
// needsHuman does for an exception: the issue gets its label first, then the notice with its
// delivery event is stored, then the journal gets the stage. The decision of the admission the
// step was based on goes with the result.
func (d *Dispatcher) askApproval(ctx context.Context, attempt store.Attempt, pull store.PullRequest, kind string,
	decision Decision) (MergeResult, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return MergeResult{}, err
	}
	n := d.approvalNotice(task, attempt, pull, kind, decision)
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
		Admission: &decision}, nil
}

// waitedApproval is the step of an attempt that waits for an approval of the merge. The question
// is about the HEAD of the pull request: a HEAD that moved ends the wait — the checks of the new
// commit start, and nothing of the former one covers it —, and a pull request merged by hand
// ends it as well, since the merge step confirms what stands. While the flag of the kind was
// turned off the coordinator decides: the notice is withdrawn and the attempt returns to the
// reviewed stage, where the merge step judges by the rule of the policy. Otherwise the discussion
// of the pull request is read for the answer as the exception of the task reads the issue
// (notice.Answer): without a valid answer the wait stands and Cause says why none was taken,
// with one the decision is applied (decidedApproval).
func (d *Dispatcher) waitedApproval(ctx context.Context, attempt store.Attempt, latest store.Notice,
	saved Result) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return Result{}, err
	}
	if current.HeadSHA != attempt.SHA {
		if err := d.closeApproval(ctx, latest); err != nil {
			return Result{}, err
		}
		if err := d.unlabel(ctx, attempt); err != nil {
			return Result{}, err
		}
		return d.newCycle(ctx, attempt, current, store.Call{})
	}
	if current.Merged {
		return d.backToReview(ctx, attempt, latest,
			fmt.Sprintf("PR #%d слит вне КМ: вопрос об одобрении снят, мерж подтверждается шагом мержа", pull.Number))
	}
	if d.coordinatorDecides(latest.Kind) {
		return d.backToReview(ctx, attempt, latest, latest.Reason+decidedBy(latest.Kind,
			d.config.Exception.Version)+"; одобрение не требуется, шаг мержа оценит допуск по правилу политики")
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
			// The commit or the policy changed before the decision could act: the merge step asks
			// anew under what stands now.
			return d.backToReview(ctx, attempt, latest, "решение отозвано: "+decision.RevokedBecause)
		}
		return d.decidedApproval(ctx, attempt, latest, decision)
	case store.NoticeOpen:
	default:
		return saved, nil
	}
	calls, err := d.store.AllCalls(ctx)
	if err != nil {
		return Result{}, err
	}
	got, err := notice.Answer(ctx, d.store, d.github, latest.ID, d.config.Repo, d.config.Exception.Deciders,
		notice.Standing{Version: attempt.SHA, Calls: notice.Spans(calls)})
	if err != nil {
		return Result{}, err
	}
	if got.Decision.ID == 0 {
		refusal := ""
		if got.Refused {
			refusal = got.Cause
		}
		if latest.Refusal != refusal {
			if err := d.store.RefuseAnswer(ctx, latest.ID, refusal); err != nil {
				return Result{}, err
			}
		}
		return Result{Stage: saved.Stage, Reason: saved.Reason, SHA: saved.SHA, Cause: got.Cause}, nil
	}
	return d.decidedApproval(ctx, attempt, latest, got.Decision)
}

// coordinatorDecides reports whether the coordinator decides the approval of the kind by the rule
// of the policy as it stands now: the flag of the kind is off.
func (d *Dispatcher) coordinatorDecides(kind string) bool {
	switch kind {
	case PRKind:
		return d.config.Exception.AutoMerge
	case ProtectedKind:
		return d.config.Exception.AutoGates
	case CloseKind:
		return d.config.Exception.AutoClose
	}
	return false
}

// closeApproval ends the wait for the approval without a decision acting: an open notice is
// withdrawn, so an answer to it decides nothing; a resolved one keeps its decision, which the
// commit it names no longer covers.
func (d *Dispatcher) closeApproval(ctx context.Context, latest store.Notice) error {
	if latest.State != store.NoticeOpen {
		return nil
	}
	return d.store.WithdrawNotice(ctx, latest.ID)
}

// backToReview ends the wait for an approval without a decision of the owner acting: the notice
// is closed, the label leaves the issue and the attempt returns to the reviewed stage with the
// reason, where the merge step judges anew under the policy that stands now.
func (d *Dispatcher) backToReview(ctx context.Context, attempt store.Attempt, latest store.Notice,
	reason string) (Result, error) {
	if err := d.closeApproval(ctx, latest); err != nil {
		return Result{}, err
	}
	if err := d.unlabel(ctx, attempt); err != nil {
		return Result{}, err
	}
	if _, err := d.setStage(ctx, attempt, store.StageReviewed, reason, store.Call{}); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageReviewed, Reason: reason, SHA: attempt.SHA}, nil
}

// decidedApproval applies the decision of the owner to the attempt whose approval of the merge
// it answers. Before anything follows, the decision is checked again against the policy and the
// commit (notice.Recheck): a decision taken back decides nothing, and the next step ends the wait
// so that the merge step asks anew. The refusal ends the attempt without success; the approval
// takes the label off the issue and returns the attempt to the reviewed stage, where the merge
// step repeats the admission before it asks GitHub for the merge. The record of the decision
// (store.Decided) is the entry of the journal.
func (d *Dispatcher) decidedApproval(ctx context.Context, attempt store.Attempt, latest store.Notice,
	decision store.Decision) (Result, error) {
	stands, err := notice.Recheck(ctx, d.store, decision, d.config.Exception.Version, attempt.SHA)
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
		return d.unsuccessful(ctx, attempt, store.Call{}, fmt.Sprintf("%s; прекращено по решению %s (%s)", attempt.Reason,
			decision.Author, decision.CommentURL))
	}
	if err := d.unlabel(ctx, attempt); err != nil {
		return Result{}, err
	}
	what := "одобрен мерж"
	if latest.Kind == ProtectedKind {
		what = "разрешено изменение гейтов"
	}
	reason := fmt.Sprintf("решение %s: %s PR #%d на %s (%s); допуск повторяется перед запросом мержа", decision.Author,
		what, latest.Number, attempt.SHA, decision.CommentURL)
	if _, err := d.store.Decided(ctx, attempt.ID, store.StageReviewed, reason, attempt.SHA); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageReviewed, Reason: reason, SHA: attempt.SHA}, nil
}
