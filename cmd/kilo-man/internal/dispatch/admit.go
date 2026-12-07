package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// gates are the paths of the project a pull request may never change on its own: the rules of
// the checks and the roles, and the requirements. Their change is the owner's decision.
var gates = []string{"Makefile", ".github/", "AGENTS.md", ".kilo/", "docs/spec.md", "docs/changes/", "docs/design/"}

// AdmissionConfig is what the admission of the merge reads from the target project.
type AdmissionConfig struct {
	Repo    string   // GitHub owner/name of the target project
	Base    string   // working branch of the target project, the base of the pull request
	Checks  []string // names of the required checks of the event of the pull request
	Allowed []string // paths a pull request may change: a file or a directory with its content
}

// Decision is the admission of one task for the current HEAD of its pull request.
type Decision struct {
	Admitted bool     `json:"admitted"`
	Expected string   `json:"expected"` // the HEAD the merge would be asked for
	Reasons  []string `json:"reasons"`  // why the merge is held; empty when admitted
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
	case config.Repo == "" || config.Base == "" || len(config.Checks) == 0:
		return nil, fmt.Errorf("%w: репозиторий, рабочая ветка и обязательные проверки должны быть заполнены, получено %+v",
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
	return &Admission{store: st, github: gh, config: config}, nil
}

// Admit decides whether the pull request of the task may be merged as it is now. The decision
// names the HEAD GitHub reports and every condition that is not met; a pull request is
// admitted only when all conditions of the spec hold for that commit. Nothing is sent to
// GitHub and nothing is stored: an unavailable GitHub comes back as the error, a history
// that cannot be read holds the merge with its cause.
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
	files, err := a.github.PullRequestFiles(ctx, saved.Repo, saved.Number)
	if err != nil {
		return Decision{}, err
	}
	reasons = append(reasons, a.paths(files)...)
	issue, err := a.github.Issue(ctx, a.config.Repo, task.Number)
	if err != nil {
		return Decision{}, err
	}
	reasons = append(reasons, criteria(task, issue)...)
	ci, err := a.github.RequiredChecks(ctx, github.CIKey{Repo: saved.Repo, Branch: current.HeadBranch,
		Event: github.EventPullRequest, SHA: head}, a.config.Checks)
	if err != nil {
		return Decision{}, err
	}
	reasons = append(reasons, checks(ci)...)
	reviews, err := a.store.Reviews(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return held(head, "история ревью недоступна: "+err.Error()), nil
	}
	verdict, err := a.verdict(ctx, reviews, head)
	if err != nil {
		return Decision{}, err
	}
	if verdict != "" {
		reasons = append(reasons, verdict)
	}
	remarks, err := a.store.Remarks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return held(head, "история замечаний недоступна: "+err.Error()), nil
	}
	reasons = append(reasons, remarkOutcomes(remarks, head)...)
	reasons = append(reasons, baseMoved(saved, current)...)
	if len(reasons) == 0 {
		reasons = []string{}
	}
	return Decision{Admitted: len(reasons) == 0, Expected: head, Reasons: reasons}, nil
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

// paths names the changed files the pull request may not contain: the gates, which are the
// owner's decision, and the files outside the allowed paths.
func (a *Admission) paths(files []string) []string {
	var changed, outside []string
	for _, file := range files {
		switch {
		case underAny(file, gates):
			changed = append(changed, file)
		case underAny(file, a.config.Allowed):
		default:
			outside = append(outside, file)
		}
	}
	var reasons []string
	if len(changed) > 0 {
		reasons = append(reasons, "изменение гейтов — решение владельца: "+strings.Join(changed, ", "))
	}
	if len(outside) > 0 {
		reasons = append(reasons, "файлы вне разрешённых путей: "+strings.Join(outside, ", "))
	}
	return reasons
}

// criteria names why the acceptance criteria of the task may have changed since its assignment.
func criteria(task store.Task, issue github.Issue) []string {
	if issue.Body == task.Body {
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

// verdict reports why the commit has no independent PASS of the reviewer the coordinator
// called, or nothing. A verdict counts only when the store keeps it with the stopped call of
// the reviewer that produced it: a comment with the text PASS alone is no verdict, and a
// verdict on another commit does not cover this one.
func (a *Admission) verdict(ctx context.Context, reviews []store.Review, head string) (string, error) {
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
		if call.Role != runner.RoleReviewer || call.State != store.CallStopped {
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
// the commit: the commit itself, as a reproduction, or a test.
func fixedEvidence(scenario, head string) bool {
	return strings.Contains(scenario, head) || namesCheck(scenario)
}

// reasoned reports whether the scenario of a DISMISSED remark refers to a requirement or a
// check: a link, a document of the project or a test.
func reasoned(scenario string) bool {
	return strings.Contains(scenario, "http") || strings.Contains(scenario, "docs/") || namesCheck(scenario)
}

// namesCheck reports whether the text names a test or a check.
func namesCheck(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(text, "Test") || strings.Contains(lower, "тест") || strings.Contains(lower, "провер")
}

// baseMoved names why the commit was not checked against the current base: the working branch
// moved since the pull request was last saved, or its commit was never saved.
func baseMoved(saved store.PullRequest, current github.PullRequest) []string {
	switch {
	case saved.BaseSHA != "" && saved.BaseSHA == current.BaseSHA:
		return nil
	case saved.BaseSHA == "":
		return []string{fmt.Sprintf("SHA рабочей ветки %s не сохранён, нужна интеграция и новые проверки", current.BaseBranch)}
	}
	return []string{fmt.Sprintf("база продвинулась, нужна интеграция и новые проверки: сохранён %s, текущий HEAD %s %s",
		saved.BaseSHA, current.BaseBranch, current.BaseSHA)}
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
