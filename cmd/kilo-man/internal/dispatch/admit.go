package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Leads of the reason of the hold a change of the gates makes. Without the policy of the project
// the change is the decision of the owner; with the flag human.protected on it waits for a
// separate approval of the owner, with it off the coordinator refuses what the policy does not
// list.
const (
	gatesOfOwner     = "изменение гейтов — решение владельца: "
	gatesWaitApprove = "изменение гейтов — нужно отдельное одобрение владельца (human.protected = true): "
	gatesRefused     = "изменение гейтов отклонено КМ: операция не перечислена в политике (human.protected = false): "
)

// Patterns of a checkable evidence: a Go test by name, a `go test` invocation with -run, a
// command of reproduction, a run of CI by its link, a commit as git prints it shortly, a link
// and a path of the documents of the project.
var (
	testNamed    = regexp.MustCompile(`(^|[^A-Za-z0-9_])Test[A-Z][A-Za-z0-9_]*`)
	reproduction = regexp.MustCompile(`(^|[^A-Za-z0-9_./-])(git (show|diff|log|apply|cherry-pick|revert|bisect|grep)|go test|make (test|check|lint))($|[^A-Za-z0-9_])`)
	ciRun        = regexp.MustCompile(`https://github\.com/[^/\s]+/[^/\s]+/actions/(runs|job)/\d+`)
	linkGiven    = regexp.MustCompile(`https?://[^ \t\n\r]+`)
	docsNamed    = regexp.MustCompile(`(^|[^A-Za-z0-9_./-])docs/[A-Za-z0-9_.-]+`)
	shortHead    = regexp.MustCompile(`(^|[^0-9a-fA-F])([0-9a-fA-F]{7,40})($|[^0-9a-fA-F])`)
)

// GateRule is what the policy of the project says of a change of the gates of the pull request
// (policy.Protected). Without one — the installation without a policy — every change of the
// gates is the decision of the owner, and the merge stays held.
type GateRule struct {
	// Auto is the flag human.protected turned off: the coordinator decides by the list — a
	// change inside Allowed is let through, any other is refused.
	Auto bool
	// Allowed are the changes of the gates the policy lists: paths of the project.
	Allowed []string
	// Version is the version of the policy: an approval of the owner stands under the version it
	// was given for.
	Version string
	// FlagsVersion is the fold of the effective flags of the project — human.* and agent.* —
	// (policy.Policy.FlagsVersion): an approval of the owner stands under the fold it was given
	// for, as under the version of the policy. Empty in a rule built without it, as the tests of
	// the admission build it: then the approval is checked by the policy alone.
	FlagsVersion string
}

// AdmissionConfig is what the admission of the merge reads from the target project.
type AdmissionConfig struct {
	Repo     string            // GitHub owner/name of the target project
	Base     string            // working branch of the target project, the base of the pull request
	Checks   []github.Required // required checks with their sources, for the event of the pull request
	Allowed  []string          // paths a pull request may change: a file or a directory with its content
	Reviewer string            // GitHub account that publishes the verdicts of the reviewer
	Gates    *GateRule         // what the policy says of a change of the gates; nil without a policy
}

// Decision is the admission of one task for the current HEAD of its pull request.
type Decision struct {
	Admitted bool     `json:"admitted"`
	Expected string   `json:"expected"` // the HEAD the merge would be asked for
	Reasons  []string `json:"reasons"`  // why the merge is held; empty when admitted

	// Gates are the changed files of the gates that wait for a separate approval of the owner on
	// this commit — human.protected is on — and that the approval standing for the commit does
	// not cover; the dispatcher asks for the approval. Refused are the changed files of the gates
	// the coordinator refuses — human.protected is off and the policy does not list them; the
	// dispatcher ends the attempt without success. Both are named in Reasons.
	Gates   []string `json:"gates,omitempty"`
	Refused []string `json:"refused,omitempty"`

	// Hold is the kind of the notice the owner gets when the hold alone keeps the merge:
	// base-moved — the working branch moved since the pull request was last saved —, or
	// criteria-edited — the body of the issue changed since the task was issued. Empty when
	// neither holds or when something else holds beside them.
	Hold string `json:"hold,omitempty"`
}

// besideTheGates reports whether the commit is held by anything but its gates. The gates take
// one reason of the decision or none; every other reason is a condition the owner decides
// nothing about, and while one stands the dispatcher asks for no approval.
func (d Decision) besideTheGates() bool {
	reasons := len(d.Reasons)
	if len(d.Gates)+len(d.Refused) > 0 {
		reasons--
	}
	return reasons > 0
}

// Admission checks the conditions of the merge of one task against GitHub and the store.
type Admission struct {
	store  *store.Store
	github GitHub
	config AdmissionConfig
}

// NewAdmission returns the admission for the store, the GitHub adapter and the config. Without
// allowed paths no file may change.
func NewAdmission(st *store.Store, gh GitHub, config AdmissionConfig) (*Admission, error) {
	switch {
	case st == nil || gh == nil:
		return nil, fmt.Errorf("%w: хранилище и GitHub должны быть заданы", ErrInvalid)
	case config.Repo == "" || config.Base == "" || config.Reviewer == "" || len(config.Checks) == 0:
		return nil, fmt.Errorf("%w: репозиторий, рабочая ветка, учётная запись reviewer и обязательные проверки должны быть заполнены, получено %+v",
			ErrInvalid, config)
	}
	allowed := make([]string, 0, len(config.Allowed))
	for _, path := range config.Allowed {
		path = strings.TrimSuffix(strings.TrimSpace(path), "/")
		if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
			return nil, fmt.Errorf("%w: разрешённый путь должен быть относительным путём в проекте, получено %q",
				ErrInvalid, path)
		}
		allowed = append(allowed, path)
	}
	config.Allowed = allowed
	if rule := config.Gates; rule != nil {
		// The policy of the project checks its list; the admission takes the list as any config.
		for _, gate := range rule.Allowed {
			if gate = strings.TrimSuffix(strings.TrimSpace(gate), "/"); gate == "" || strings.HasPrefix(gate, "/") ||
				strings.Contains(gate, "..") {
				return nil, fmt.Errorf("%w: изменение гейта должно быть относительным путём в проекте, получено %q",
					ErrInvalid, gate)
			}
		}
		if rule.Version == "" {
			return nil, fmt.Errorf("%w: с правилом гейтов нужна версия политики", ErrInvalid)
		}
	}
	return &Admission{store: st, github: syncGitHub(st, gh), config: config}, nil
}

// Admit decides whether the pull request of the task may be merged as it is now. The decision
// names the HEAD GitHub reports and every condition that is not met; a pull request is
// admitted only when all conditions of the spec hold for that commit — among them that none of
// its texts links an issue for closing at the merge (closingLinks). Nothing is sent to
// GitHub. The only write is the reconciliation of the discussion: a verdict of the reviewer
// confirmed by the rules of the dispatcher that has no record yet gets stored with its
// remarks, as the step of the dispatcher would store it. An unavailable GitHub comes back as
// the error; a history that cannot be read holds the merge with its cause.
func (a *Admission) Admit(ctx context.Context, taskID int64) (Decision, error) {
	attempt, err := a.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Decision{}, err
	}
	task, err := a.store.TaskByID(ctx, taskID)
	if err != nil {
		return Decision{}, err
	}
	saved, err := a.store.PullRequest(ctx, attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		return held("", fmt.Sprintf("попытка %d: pull request задачи ещё не найден", attempt.ID)), nil
	}
	if err != nil {
		return Decision{}, err
	}
	current, err := a.github.PullRequest(ctx, saved.Repo, saved.Number)
	if errors.Is(err, github.ErrNotFound) {
		return held("", fmt.Sprintf("PR #%d отсутствует в %s", saved.Number, saved.Repo)), nil
	}
	if err != nil {
		return Decision{}, err
	}
	head := current.HeadSHA
	reasons := a.pullState(current)
	// A reference that would close an issue at the merge closes it before the result is
	// confirmed: GitHub reads the title, the description and the messages of the commits.
	messages, err := a.github.PullRequestCommits(ctx, saved.Repo, saved.Number)
	if err != nil {
		return Decision{}, err
	}
	if found := closingLinks(current, messages); len(found) > 0 {
		reasons = append(reasons, closingHold(saved.Number, found))
	}
	files, err := a.github.PullRequestFiles(ctx, saved.Repo, saved.Number)
	if err != nil {
		return Decision{}, err
	}
	gate, err := a.gates(ctx, attempt.ID, head, files)
	if err != nil {
		return Decision{}, err
	}
	if gate.reason != "" {
		reasons = append(reasons, gate.reason)
	}
	reasons = append(reasons, a.paths(files)...)
	issue, err := a.github.Issue(ctx, a.config.Repo, task.Number)
	if err != nil {
		return Decision{}, err
	}
	edited := criteria(task, attempt, issue)
	reasons = append(reasons, edited...)
	ci, err := a.github.RequiredChecks(ctx, github.CIKey{Repo: saved.Repo, Branch: current.HeadBranch,
		Event: github.EventPullRequest, SHA: head}, a.config.Checks)
	if err != nil {
		return Decision{}, err
	}
	reasons = append(reasons, checks(ci)...)
	// The base branch is read as it stands now: the base.sha of the pull request answer may
	// lag behind.
	branch, err := a.github.BranchHead(ctx, a.config.Repo, a.config.Base)
	if err != nil {
		return Decision{}, err
	}
	reviews, err := a.store.Reviews(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return held(head, "история ревью недоступна: "+err.Error()), nil
	}
	remarks, err := a.store.Remarks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return held(head, "история замечаний недоступна: "+err.Error()), nil
	}
	reconciled, changed, err := a.reconcile(ctx, attempt.ID, current, reviews, remarks, head)
	if err != nil {
		return Decision{}, err
	}
	reasons = append(reasons, reconciled...)
	if changed {
		if reviews, err = a.store.Reviews(ctx, attempt.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return held(head, "история ревью недоступна: "+err.Error()), nil
		}
		if remarks, err = a.store.Remarks(ctx, attempt.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return held(head, "история замечаний недоступна: "+err.Error()), nil
		}
	}
	verdict, err := a.verdict(ctx, attempt.ID, reviews, head)
	if err != nil {
		return Decision{}, err
	}
	if verdict != "" {
		reasons = append(reasons, verdict)
	}
	reasons = append(reasons, remarkOutcomes(remarks, head)...)
	moved := baseMoved(saved, a.config.Base, branch)
	reasons = append(reasons, moved...)
	// The two holds that wait for nobody by themselves — the working branch moved, the body of
	// the issue changed — name the notice the merge step asks the owner for. The edited criteria
	// come first: looked through anew, the plan ends in a new commit, which starts the checks
	// against the current base anyway.
	hold := ""
	switch {
	case len(edited) > 0:
		hold = CriteriaEditedKind
	case len(moved) > 0 && saved.BaseSHA != "":
		hold = BaseMovedKind
	}
	// The working branch takes one ordinary merge at a time: until the checks of the push on
	// the commit of an earlier merge pass, the next merge waits.
	waits, err := a.store.BranchWaits(ctx, saved.Repo, a.config.Base)
	if err != nil {
		return Decision{}, err
	}
	reasons = append(reasons, branchHold(a.config.Base, waits)...)
	if len(reasons) == 0 {
		reasons = []string{}
	}
	return Decision{Admitted: len(reasons) == 0, Expected: head, Reasons: reasons, Gates: gate.waiting,
		Refused: gate.refused, Hold: hold}, nil
}

// BranchBarrier is the lead of the reason of the hold the working branch makes: an earlier merge
// is confirmed by GitHub, and the checks of the push to the branch on its commit did not pass
// yet. It is the wait for an external check, not for a human: nothing is asked of the owner,
// and the next admission asks GitHub for the checks again.
const BranchBarrier = "целевая ветка ждёт подтверждения CI мержа"

// branchHold names the merges the working branch base waits for, one reason each.
func branchHold(base string, waits []store.BranchWait) []string {
	var reasons []string
	for _, wait := range waits {
		reasons = append(reasons, fmt.Sprintf("%s %s (PR #%d, попытка %d): следующий обычный мерж в %s не выполняется",
			BranchBarrier, wait.Merge, wait.Number, wait.AttemptID, base))
	}
	return reasons
}

// held is the decision that keeps the merge away from the HEAD with the reasons.
func held(head string, reasons ...string) Decision {
	return Decision{Expected: head, Reasons: reasons}
}

// pullState names why the pull request is not an open one that is not merged into the working
// branch.
func (a *Admission) pullState(pull github.PullRequest) []string {
	var reasons []string
	if pull.State != "open" || pull.Merged {
		merged := "не слит"
		if pull.Merged {
			merged = "слит"
		}
		reasons = append(reasons, fmt.Sprintf("PR #%d не открыт: состояние %q, %s", pull.Number, pull.State, merged))
	}
	if pull.BaseBranch != a.config.Base {
		reasons = append(reasons, fmt.Sprintf("база PR #%d — %q, а не рабочая ветка %q",
			pull.Number, pull.BaseBranch, a.config.Base))
	}
	return reasons
}

// gateHold is how the changed files of the gates enter the decision of the admission.
type gateHold struct {
	reason  string   // the reason of the hold they make, empty when nothing waits for them
	waiting []string // the files that wait for a separate approval of the owner
	refused []string // the files the coordinator refuses by the policy
}

// gates judges the changed files of the gates — policy.Protected — by what the policy of the
// project says (GateRule). Both names of a change count, the new one and the former one of a
// renaming: the renaming takes the file away from the former path, so a gate is changed by a
// renaming out of it as by an edit, and a renaming into a gate changes it too. Without the
// policy the change is the decision of the owner. With the flag human.protected off the
// coordinator decides by the list: a change the policy lists is let through, any other is
// refused. With the flag on the change waits for a separate approval of the owner, unless the
// approval standing for the commit covers it already.
func (a *Admission) gates(ctx context.Context, attemptID int64, head string, files []github.File) (gateHold, error) {
	var changed []string
	for _, file := range files {
		if slices.ContainsFunc(touched(file), func(path string) bool {
			return underAny(path, policy.Protected) && !underAny(path, a.listed())
		}) {
			changed = append(changed, named(file))
		}
	}
	if len(changed) == 0 {
		return gateHold{}, nil
	}
	names := strings.Join(changed, ", ")
	rule := a.config.Gates
	switch {
	case rule == nil:
		return gateHold{reason: gatesOfOwner + names}, nil
	case rule.Auto:
		return gateHold{reason: gatesRefused + names, refused: changed}, nil
	}
	approved, err := approval(ctx, a.store, attemptID, ProtectedKind, rule.Version, head, rule.FlagsVersion)
	if err != nil {
		return gateHold{}, err
	}
	if approved {
		return gateHold{}, nil
	}
	return gateHold{reason: gatesWaitApprove + names, waiting: changed}, nil
}

// listed are the changes of the gates the policy lets the coordinator decide about: none while
// human.protected is on.
func (a *Admission) listed() []string {
	if rule := a.config.Gates; rule != nil && rule.Auto {
		return rule.Allowed
	}
	return nil
}

// paths names the changed files outside the allowed paths. The files of the gates are not among
// them: gates judges them apart. Both names of a change count here as well: a renaming into the
// allowed paths takes the file away from a path outside them, and that is a change of a file the
// pull request may not touch.
func (a *Admission) paths(files []github.File) []string {
	var outside []string
	for _, file := range files {
		for _, path := range touched(file) {
			if !underAny(path, policy.Protected) && !underAny(path, a.config.Allowed) {
				outside = append(outside, path)
			}
		}
	}
	if len(outside) == 0 {
		return nil
	}
	return []string{"файлы вне разрешённых путей: " + strings.Join(outside, ", ")}
}

// touched are the paths one changed file touches: its path and, when the pull request renames
// it, the path it had before.
func touched(file github.File) []string {
	if file.PreviousPath == "" {
		return []string{file.Path}
	}
	return []string{file.Path, file.PreviousPath}
}

// named is how a reason names the change of a file: its path, or the renaming from the former
// path to the new one.
func named(file github.File) string {
	if file.PreviousPath == "" {
		return file.Path
	}
	return file.PreviousPath + " → " + file.Path
}

// criteria names why the acceptance criteria of the task may have changed since the attempt
// was reserved. The body of the task is refreshed by every connection of the issue, so it is
// the body the attempt was reserved with that counts; an attempt of the former schema kept
// none, and the body of the task stands in for it.
func criteria(task store.Task, attempt store.Attempt, issue github.Issue) []string {
	assigned := attempt.IssueBody
	if assigned == "" {
		assigned = task.Body
	}
	if issue.Body == assigned {
		return nil
	}
	return []string{fmt.Sprintf("тело issue #%d изменилось с момента выдачи задачи: критерии приёмки нужно сверить заново",
		task.Number)}
}

// checks names why the required checks of the commit did not all succeed: a check nobody has
// started, a running one and a cancelled one keep the merge as well as a failed one.
func checks(ci github.CI) []string {
	var open []string
	for _, check := range ci.Checks {
		if check.State != github.CISuccess {
			open = append(open, check.Name+": "+checkDetail(check))
		}
	}
	if len(open) == 0 {
		return nil
	}
	return []string{"обязательный CI на " + ci.Key.SHA + " не успешен: " + strings.Join(open, "; ")}
}

// checkDetail describes one check that did not succeed by what GitHub reported.
func checkDetail(check github.Check) string {
	switch {
	case check.Status == "":
		return "отсутствует"
	case check.State == github.CIFailure && check.URL != "":
		return "упала (" + check.Conclusion + ") " + check.URL
	case check.State == github.CIFailure:
		return "упала (" + check.Conclusion + ")"
	default:
		return "не завершена (" + strings.TrimSpace(check.Status+" "+check.Conclusion) + ")"
	}
}

// reconcile checks the verdicts the discussion of the pull request carries against the stored
// records. A verdict of the reviewer's account written during a stopped call of the reviewer
// of this attempt, on the current HEAD, that has no record yet is confirmed and stored with
// its remarks; it then counts like any stored verdict. A FAIL on the current HEAD that cannot
// be confirmed, and two confirmed verdicts that disagree on one commit, hold the merge. A FAIL
// on a former HEAD — the round the rework answered — holds nothing: the commit it was given on
// is not the one to merge, and the verdict of the current HEAD is judged apart (verdict). A
// PASS that cannot be confirmed is no verdict. changed says whether a record was stored.
func (a *Admission) reconcile(ctx context.Context, attemptID int64, pull github.PullRequest,
	reviews []store.Review, remarks []store.Remark, head string) (reasons []string, changed bool, err error) {
	calls, err := a.store.Calls(ctx, attemptID, runner.RoleReviewer)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	known := map[string]bool{}
	for _, review := range reviews {
		known[review.CommentID] = true
	}
	for _, comment := range pull.Comments {
		verdict, ok := parseVerdict(comment.Body)
		if !ok || known[comment.ID] {
			continue
		}
		call, why := a.confirmComment(comment, verdict, calls, head)
		if why != "" {
			if verdict.Kind == Fail && verdict.Head == head {
				reasons = append(reasons, fmt.Sprintf("вердикт FAIL на %s в %s не подтверждён: %s",
					verdict.Head, comment.URL, why))
			}
			continue
		}
		if stored := reviewOn(reviews, head); stored != nil {
			if stored.Verdict != verdict.Kind {
				reasons = append(reasons, fmt.Sprintf("на %s расходятся вердикты: %s (%s) и %s (%s)",
					head, stored.Verdict, stored.CommentURL, verdict.Kind, comment.URL))
			}
			continue
		}
		// An item follows up on the earlier verdicts of the discussion, not only on the records.
		earlier := verdictsBefore(pull.Comments, a.config.Reviewer, comment.URL)
		saved, err := recordVerdict(ctx, a.store, attemptID, pull.Number, call, verdict, comment, remarks, earlier)
		if err != nil {
			return nil, changed, err
		}
		changed = true
		reviews = append(reviews, saved.review)
		remarks = append(remarks, saved.remarks...)
		if len(saved.ambiguous) > 0 {
			var items []string
			for _, remark := range saved.ambiguous {
				items = append(items, fmt.Sprintf("пункт %d (%s)", remark.Number, remark.Source))
			}
			reasons = append(reasons, "неоднозначные пункты вердикта "+comment.URL+", ключ не построен: "+
				strings.Join(items, "; "))
		}
	}
	return reasons, changed, nil
}

// confirmComment checks a verdict comment of the discussion that has no record by the rules
// the dispatcher confirms a verdict with: the author is the configured account of the reviewer,
// the comment was written during a stopped call of the reviewer of the attempt, and its HEAD
// is the current HEAD. The output of that call, when it carries a verdict, must agree with
// the comment. call is the call the comment belongs to; reason says what did not match.
func (a *Admission) confirmComment(comment github.Comment, verdict Verdict, calls []store.Call,
	head string) (call store.Call, reason string) {
	switch {
	case comment.Author != a.config.Reviewer:
		return store.Call{}, fmt.Sprintf("автор комментария %s, настроенная учётная запись reviewer %s",
			comment.Author, a.config.Reviewer)
	case verdict.Head != head:
		return store.Call{}, fmt.Sprintf("HEAD вердикта %s отличается от текущего HEAD %s", verdict.Head, head)
	}
	for _, candidate := range calls {
		// GitHub names the second of the creation, so the start of the call is compared by seconds.
		if candidate.State == store.CallStopped && !comment.CreatedAt.Before(candidate.StartedAt.Truncate(time.Second)) &&
			!comment.CreatedAt.After(candidate.FinishedAt) {
			call = candidate
			break
		}
	}
	if call.ID == 0 {
		return store.Call{}, fmt.Sprintf("комментарий создан %s вне интервалов вызовов reviewer попытки",
			comment.CreatedAt.UTC().Format(time.RFC3339))
	}
	if content, err := os.ReadFile(call.Output); err == nil {
		if published, ok := parseVerdict(outputText(content)); ok &&
			(published.Kind != verdict.Kind || published.Head != verdict.Head) {
			return store.Call{}, fmt.Sprintf("вывод вызова %d называет вердикт %s на %s, а не %s на %s",
				call.ID, published.Kind, published.Head, verdict.Kind, verdict.Head)
		}
	}
	return call, ""
}

// reviewOn returns the stored verdict of the commit, or nil when the commit has none.
func reviewOn(reviews []store.Review, head string) *store.Review {
	for i := range reviews {
		if reviews[i].SHA == head {
			return &reviews[i]
		}
	}
	return nil
}

// verdict reports why the commit has no independent PASS of the reviewer the coordinator
// called, or nothing. A verdict counts only when the store keeps it with the stopped call of
// the reviewer of this attempt that produced it: a comment with the text PASS alone is no
// verdict, a verdict on another commit does not cover this one, and a call of another attempt
// does not cover this one. The pull request is bound by the attempt: the comment of the verdict
// is read from the discussion of the pull request saved for it (reconcile).
func (a *Admission) verdict(ctx context.Context, attemptID int64, reviews []store.Review, head string) (string, error) {
	var others []string
	for _, review := range reviews {
		if review.SHA != head {
			others = append(others, review.SHA+" ("+review.Verdict+")")
			continue
		}
		if review.Verdict != Pass {
			return fmt.Sprintf("независимый вердикт reviewer на %s — %s (%s)", head, review.Verdict, review.CommentURL), nil
		}
		call, err := a.store.Call(ctx, review.CallID)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Sprintf("PASS на %s (%s) не связан с запущенным вызовом reviewer", head, review.CommentURL), nil
		}
		if err != nil {
			return "", err
		}
		switch {
		case call.AttemptID != attemptID:
			return fmt.Sprintf("PASS на %s (%s) принадлежит вызову %d попытки %d, а не попытке %d",
				head, review.CommentURL, call.ID, call.AttemptID, attemptID), nil
		case call.Role != runner.RoleReviewer || call.State != store.CallStopped:
			return fmt.Sprintf("PASS на %s (%s) принадлежит вызову %d роли %q в состоянии %q, а не остановленному вызову reviewer",
				head, review.CommentURL, call.ID, call.Role, call.State), nil
		}
		return "", nil
	}
	if len(others) > 0 {
		return fmt.Sprintf("независимый PASS reviewer есть только на %s, текущий HEAD %s: новый коммит требует нового ревью",
			strings.Join(others, ", "), head), nil
	}
	return "независимый PASS reviewer на " + head + " отсутствует: комментарий с текстом PASS не считается", nil
}

// remarkOutcomes reports why the substantial remarks of every round of the pull request are
// not resolved on the commit. FIXED needs a checkable evidence on the commit, a test or a
// reproduction, and DISMISSED a reason that refers to a requirement or a check. Both count
// only when a confirmed verdict set them on the commit: a decision on another commit does
// not close the item, and neither does a verdict that does not name the item.
func remarkOutcomes(remarks []store.Remark, head string) []string {
	var reasons []string
	for _, remark := range remarks {
		switch remark.Status {
		case Open:
			reasons = append(reasons, "открытый пункт "+remark.Key)
		case NeedsHuman:
			reasons = append(reasons, "пункт "+remark.Key+" ждёт решения владельца")
		case Fixed, Dismissed:
			if remark.SHA != head {
				reasons = append(reasons, fmt.Sprintf("%s по пункту %s подтверждён reviewer на %s, текущий HEAD %s: новый коммит требует новых свидетельств",
					remark.Status, remark.Key, remark.SHA, head))
			} else if remark.Status == Fixed && !fixedEvidence(remark.Scenario, head) {
				reasons = append(reasons, "FIXED по пункту "+remark.Key+" без проверяемого свидетельства (тест или воспроизведение) на "+head)
			} else if remark.Status == Dismissed && !reasoned(remark.Scenario) {
				reasons = append(reasons, "DISMISSED по пункту "+remark.Key+" без обоснования (ссылка на требование или проверку)")
			}
		default:
			reasons = append(reasons, fmt.Sprintf("пункт %s в неизвестном статусе %q", remark.Key, remark.Status))
		}
	}
	return reasons
}

// fixedEvidence reports whether the scenario of a FIXED remark names a checkable evidence on
// the commit: the commit itself, by its full SHA or by a short prefix of at least seven
// hexadecimal digits; a test by name, or a `go test` invocation with -run; or a reproduction — a
// command of git that shows the change, `go test`, `make test`, `check` or `lint`, or a run of
// CI by its link. A text that merely mentions a test, such as «тест добавлен», names none.
func fixedEvidence(scenario, head string) bool {
	return headNamed(scenario, head) || testNamed.MatchString(scenario) || strings.Contains(scenario, "-run") ||
		reproduction.MatchString(scenario) || ciRun.MatchString(scenario)
}

// headNamed reports whether the text names the commit head: by its full SHA or by a prefix of
// it of at least seven hexadecimal digits, as git prints it. The short form of another commit
// names nothing.
func headNamed(text, head string) bool {
	if strings.Contains(text, head) {
		return true
	}
	head = strings.ToLower(head)
	for _, run := range shortHead.FindAllStringSubmatch(text, -1) {
		if strings.HasPrefix(head, strings.ToLower(run[2])) {
			return true
		}
	}
	return false
}

// reasoned reports whether the scenario of a DISMISSED remark refers to a requirement or a
// check by a link or a path of the documents of the project. A text that merely says the
// check is not needed refers to nothing.
func reasoned(scenario string) bool {
	return linkGiven.MatchString(scenario) || docsNamed.MatchString(scenario)
}

// baseMoved names why the commit was not checked against the current base: the working branch
// moved since the pull request was last saved, or its commit was never saved. current is the
// commit of the working branch as GitHub reports it now.
func baseMoved(saved store.PullRequest, branch, current string) []string {
	switch {
	case saved.BaseSHA != "" && saved.BaseSHA == current:
		return nil
	case saved.BaseSHA == "":
		return []string{fmt.Sprintf("SHA рабочей ветки %s не сохранён, нужна интеграция и новые проверки", branch)}
	}
	return []string{fmt.Sprintf("база продвинулась, нужна интеграция и новые проверки: сохранён %s, текущий HEAD %s %s",
		saved.BaseSHA, branch, current)}
}

// underAny reports whether the file is one of the paths or lies below one of them.
func underAny(file string, paths []string) bool {
	for _, path := range paths {
		path = strings.TrimSuffix(path, "/")
		if file == path || strings.HasPrefix(file, path+"/") {
			return true
		}
	}
	return false
}

// Admit decides whether the pull request of the task may be merged as it is now.
func (d *Dispatcher) Admit(ctx context.Context, taskID int64) (Decision, error) {
	return d.admit.Admit(ctx, taskID)
}
