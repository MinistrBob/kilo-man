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
	// BaseMovedKind is the hold of the admission because the working branch moved since the
	// pull request was last saved: the owner is asked whether the HEAD is to be checked against
	// the current base. It comes from no flag of the policy: the hold asks in the manual and in
	// the automatic mode alike.
	BaseMovedKind = "base-moved"
	// CriteriaEditedKind is the hold of the admission because the body of the issue changed since
	// the task was issued: the owner is asked to have the plan and the verdict looked through by
	// the edited criteria. It comes from no flag of the policy either.
	CriteriaEditedKind = "criteria-edited"
)

// readKinds are the kinds of the notices the dispatcher reads in the wait for the human.
var readKinds = []string{ExceptionKind, PRKind, ProtectedKind, CloseKind, BaseMovedKind, CriteriaEditedKind}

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
	if kind == BaseMovedKind || kind == CriteriaEditedKind {
		n = d.holdNotice(task, attempt, pull, kind, decision)
	}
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
	// A hold that asks the owner may be gone before any answer: the working branch is back at
	// the saved commit, or the body of the issue is the one the attempt was given again.
	if gone, err := d.holdGone(ctx, attempt, pull, latest); err != nil {
		return Result{}, err
	} else if gone != "" {
		return d.backToReview(ctx, attempt, latest, gone)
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
	switch latest.Kind {
	case BaseMovedKind:
		return d.baseAccepted(ctx, attempt, latest, decision)
	case CriteriaEditedKind:
		return d.criteriaAccepted(ctx, attempt, latest, decision)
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

// holdNotice is the notice of a hold of the admission that waits for nobody by itself — the
// working branch moved (base-moved) or the body of the issue changed (criteria-edited). The
// cause is the reason of the admission, so every step that comes to the same hold finds the
// same open notice instead of replacing it; the answer is read in the discussion of the pull
// request and names the commit of the attempt. The approval means what the kind asks: to check
// the HEAD against the current base, or to look the plan and the verdict through by the edited
// criteria.
func (d *Dispatcher) holdNotice(task store.Task, attempt store.Attempt, pull store.PullRequest, kind string,
	decision Decision) store.Notice {
	n := store.Notice{RepoID: task.RepoID, AttemptID: attempt.ID, Kind: kind,
		Object: fmt.Sprintf("PR #%d", pull.Number), Version: attempt.SHA, Number: pull.Number,
		Discussion: pull.URL, PolicyVersion: d.config.Exception.Version,
		Reason: strings.Join(decision.Reasons, "; ")}
	if kind == BaseMovedKind {
		n.Question = fmt.Sprintf("Перепроверить PR #%d с HEAD %s на текущей базе %s?", pull.Number, attempt.SHA, d.config.Base)
		n.Options = []store.Option{
			{Action: notice.ActionApprove, Title: "Перепроверить на новой базе: КМ повторит допуск на этом HEAD без " +
				"обновления ветки"},
			{Action: notice.ActionReject, Title: "Не перепроверять: попытка завершится без успеха, PR останется открытым"},
		}
		return n
	}
	n.Question = fmt.Sprintf("Пересмотреть план и вердикт PR #%d с HEAD %s по новым критериям issue #%d?",
		pull.Number, attempt.SHA, task.Number)
	n.Options = []store.Option{
		{Action: notice.ActionApprove, Title: "Пересмотреть: попытка вернётся к проверкам и новому ревью по текущим " +
			"критериям issue"},
		{Action: notice.ActionReject, Title: "Не пересматривать: попытка завершится без успеха, PR останется открытым"},
	}
	return n
}

// holdGone names why a hold that asks the owner is gone before any answer: the working branch
// is back at the commit saved with the pull request, or the body of the issue is the one the
// attempt was given again. The answer is empty while the hold stands.
func (d *Dispatcher) holdGone(ctx context.Context, attempt store.Attempt, pull store.PullRequest,
	latest store.Notice) (string, error) {
	switch latest.Kind {
	case BaseMovedKind:
		if pull.BaseSHA == "" {
			return "", nil
		}
		current, err := d.github.BranchHead(ctx, d.config.Repo, d.config.Base)
		if err != nil {
			return "", err
		}
		if current == pull.BaseSHA {
			return fmt.Sprintf("удержание снято: рабочая ветка %s снова на сохранённом коммите %s; допуск повторяется",
				d.config.Base, current), nil
		}
	case CriteriaEditedKind:
		task, err := d.store.TaskByID(ctx, attempt.TaskID)
		if err != nil {
			return "", err
		}
		issue, err := d.github.Issue(ctx, d.config.Repo, task.Number)
		if err != nil {
			return "", err
		}
		if len(criteria(task, attempt, issue)) == 0 {
			return fmt.Sprintf("удержание снято: тело issue #%d снова то, на котором выдана задача; допуск повторяется",
				task.Number), nil
		}
	}
	return "", nil
}

// baseAccepted applies the approval of the owner to the hold because the working branch moved:
// the current commit of the branch becomes the base the HEAD is checked against, the label
// leaves the issue, and the attempt returns to the reviewed stage, where the merge step repeats
// the admission on the same HEAD. The checks and the verdict of the HEAD stand — the HEAD did
// not move —; a branch that moved again holds the merge anew, with a new notice.
func (d *Dispatcher) baseAccepted(ctx context.Context, attempt store.Attempt, latest store.Notice,
	decision store.Decision) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.github.BranchHead(ctx, d.config.Repo, d.config.Base)
	if err != nil {
		return Result{}, err
	}
	pull.BaseSHA = current
	if err := d.store.SavePullRequest(ctx, pull); err != nil {
		return Result{}, err
	}
	if err := d.unlabel(ctx, attempt); err != nil {
		return Result{}, err
	}
	reason := fmt.Sprintf("решение %s: база %s принята на %s; допуск повторяется на HEAD %s без обновления ветки (%s)",
		decision.Author, d.config.Base, current, attempt.SHA, decision.CommentURL)
	if _, err := d.store.Decided(ctx, attempt.ID, store.StageReviewed, reason, attempt.SHA); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageReviewed, Reason: reason, SHA: attempt.SHA}, nil
}

// criteriaAccepted applies the approval of the owner to the hold because the body of the issue
// changed: the attempt takes the edited body as the one it works by, the label leaves the issue,
// and the attempt returns to the checks of its HEAD — the stage before the review —, where the
// next step calls the reviewer anew on the same commit with the current criteria. A FAIL of that
// review sends the attempt to the rework; a PASS brings it back to the admission, which now
// finds the criteria it knows.
func (d *Dispatcher) criteriaAccepted(ctx context.Context, attempt store.Attempt, latest store.Notice,
	decision store.Decision) (Result, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	issue, err := d.github.Issue(ctx, d.config.Repo, task.Number)
	if err != nil {
		return Result{}, err
	}
	if err := d.store.AcceptIssueBody(ctx, attempt.ID, issue.Body); err != nil {
		return Result{}, err
	}
	if err := d.unlabel(ctx, attempt); err != nil {
		return Result{}, err
	}
	reason := fmt.Sprintf("решение %s: критерии пересматриваются — PR #%d на %s возвращается к проверкам и новому ревью "+
		"по текущим критериям issue #%d (%s)", decision.Author, latest.Number, attempt.SHA, task.Number, decision.CommentURL)
	if _, err := d.store.Decided(ctx, attempt.ID, store.StageWaitingPRCI, reason, attempt.SHA); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageWaitingPRCI, Reason: reason, SHA: attempt.SHA}, nil
}
