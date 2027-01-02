package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// DefaultReworks is the limit of reworks of one task when the config sets none.
const DefaultReworks = 3

// ErrInvalid means the config cannot lead a task.
var ErrInvalid = errors.New("недопустимые параметры диспетчера")

// ErrNoInterruptedCall means the attempt has no call whose stop a check could confirm.
var ErrNoInterruptedCall = errors.New("по попытке нет вызова без подтверждения остановки")

// NoSlot leads the reason of the wait for a free slot for the reviewer. The reason ends with
// the repeats of the review already spent on the HEAD of the attempt, of the limit the reworks
// of the task set, with the same words as the entry about a call without a verdict.
const NoSlot = "Нет свободного слота"

// unconfirmedReview leads the entry of the journal about a call of the reviewer that ended
// without a confirmed verdict. The entry ends with the repeats of the review already spent on
// the commit, of the limit the reworks of the task set.
const unconfirmedReview = "вердикт reviewer не подтверждён: "

// GitHub is what the dispatcher needs from the GitHub adapter.
type GitHub interface {
	PullRequest(ctx context.Context, repo string, number int) (github.PullRequest, error)
	PullRequestByHead(ctx context.Context, repo, head, base string) (github.PullRequest, error)
	// PullRequestState and IssueState read the state of one pull request and of one issue with a
	// request each, without the discussion and without the repository: what every step asks first.
	PullRequestState(ctx context.Context, repo string, number int) (github.PullRequest, error)
	IssueState(ctx context.Context, repo string, number int) (github.Issue, error)
	// Compare reads how a branch stands towards a commit — whether the commit still is in the
	// branch and nothing after it reverts it —, with a request.
	Compare(ctx context.Context, repo, base, head string) (github.Comparison, error)
	PullRequestFiles(ctx context.Context, repo string, number int) ([]github.File, error)
	PullRequestCommits(ctx context.Context, repo string, number int) ([]string, error)
	BranchHead(ctx context.Context, repo string, branch string) (string, error)
	Issue(ctx context.Context, repo string, number int) (github.Issue, error)
	IssueEvents(ctx context.Context, repo string, number int) ([]github.Event, error)
	RequiredChecks(ctx context.Context, key github.CIKey, required []github.Required) (github.CI, error)
	Merge(ctx context.Context, repo string, number int, expectedHead, method string) (string, error)
	CloseIssue(ctx context.Context, repo string, number int) error
	AddLabels(ctx context.Context, repo string, issue int, labels []string) error
	RemoveLabels(ctx context.Context, repo string, issue int, labels []string) error
	Comments(ctx context.Context, repo string, number int) ([]github.Comment, error)
	IssueLabels(ctx context.Context, repo string, number int) ([]string, error)
}

// Roles is what the dispatcher needs from the executor of the roles. Call continues the saved
// session of the developer and starts the reviewer in a fresh one, and comes back with the call
// stopped when the call ran to its end. An executor that hands the call over to the executor of
// the call — as the runner does for the service — comes back with the call active at once: the
// step is over, and a later step takes the result up by the record (Launched). Recheck checks
// the stop of the process of the call: it returns the call in the state CallStopped when the stop
// is confirmed and keeps the call stopped in the store with its slot free; an error with
// store.ErrCallActive or runner.ErrNoContainer when the stop is not confirmed and only a human
// can confirm it; an error with runner.ErrRoleRunning when the role still works; and another
// error when the state of the process did not become known.
type Roles interface {
	Assign(ctx context.Context, taskID int64, path, branch string) (store.Workspace, error)
	Call(ctx context.Context, taskID int64, cmd runner.Command) (store.Call, error)
	Recheck(ctx context.Context, call store.Call) (store.Call, error)
}

// Changes is what the dispatcher asks of the executor of the roles, apart from Roles, to keep
// the local diff of the worktree of the task at the stop of a call. The executor of the runner
// satisfies it; a stand-in that does not leaves the snapshot of the attempt without the diff.
type Changes interface {
	Changes(ctx context.Context, workspace store.Workspace) (runner.Changes, error)
}

// Launched is what the dispatcher asks of the executor of the roles, apart from Roles, to tell
// a call the executor handed over to the executor of the call — a step of this process made it
// and went on while the role worked — from a call another process found without its entry. The
// record of the first is taken up as the result of a call the step made itself; the second is
// settled as an interrupted call with an entry about the interruption. The executor of the
// runner satisfies it for the service; an executor without it handed nothing over.
type Launched interface {
	Launched(callID int64) bool
}

// launched reports whether the executor of the roles handed the call over and its result is to be
// taken up by the step that found it.
func (d *Dispatcher) launched(call store.Call) bool {
	executor, ok := d.roles.(Launched)
	return ok && executor.Launched(call.ID)
}

// Config is how one task is led.
type Config struct {
	Repo     string            // GitHub owner/name of the target project
	Base     string            // working branch of the target project, the base of the pull request
	Worktree string            // absolute path of the worktree of the first assignment
	Branch   string            // branch of the task
	Spec     string            // link to the accepted edition of the spec
	Checks   []github.Required // required checks with their sources, observed on every commit
	Allowed  []string          // paths of the project the pull request of the task may change
	Reviewer string            // GitHub account that publishes the verdict of the reviewer
	Model    string            // model of the roles in the form provider/model
	Timeout  time.Duration     // time limit of one call, and of the wait for a pull request after a call that ended without one
	Reworks  int               // limit of reworks of the task, DefaultReworks when zero
	Slots    int               // common limit of simultaneously running agents

	// Retries is the limit of the failures of an action of the attempt because GitHub was
	// unavailable, DefaultRetries when zero, and RetryPause how long the dispatcher waits before
	// it repeats the action — at once when zero. At the limit the attempt goes the way of an
	// exception.
	Retries    int
	RetryPause time.Duration

	// Exception is what the policy of the registered project says of an exception of the task;
	// nil without a policy, where the attempt goes to the human as in M1 and nothing is counted.
	Exception *Exception

	MergeMethod string // merge, squash or rebase; the merge commit by default
}

// Result is where the attempt stands after a step. Cause says why the step issued nothing while
// it could have: the wait for a human decision goes on and no valid answer was taken.
type Result struct {
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
	SHA    string `json:"sha"`
	Cause  string `json:"cause,omitempty"`
}

// Dispatcher leads the tasks of one store through their attempts.
type Dispatcher struct {
	store  *store.Store
	github GitHub
	roles  Roles
	config Config
	admit  *Admission

	// now is the time the limit of a wait is counted by; workspace reads the worktree of the
	// task for the snapshot of its local diff. A test replaces them.
	now       func() time.Time
	workspace func(ctx context.Context, taskID int64) (store.Workspace, error)
}

// New returns the dispatcher for the store, the GitHub adapter, the executor of the roles and
// the config.
func New(st *store.Store, gh GitHub, roles Roles, config Config) (*Dispatcher, error) {
	switch {
	case st == nil || gh == nil || roles == nil:
		return nil, fmt.Errorf("%w: хранилище, GitHub и исполнитель должны быть заданы", ErrInvalid)
	case config.Repo == "" || config.Base == "" || config.Branch == "" || config.Spec == "" ||
		config.Reviewer == "" || config.Model == "":
		return nil, fmt.Errorf("%w: репозиторий, рабочая ветка, ветка задачи, ссылка на ТЗ, учётная запись reviewer и модель должны быть заполнены, получено %+v",
			ErrInvalid, config)
	case !filepath.IsAbs(config.Worktree):
		return nil, fmt.Errorf("%w: путь worktree должен быть абсолютным, получен %q", ErrInvalid, config.Worktree)
	case len(config.Checks) == 0:
		return nil, fmt.Errorf("%w: список обязательных проверок пуст", ErrInvalid)
	case config.Timeout <= 0:
		return nil, fmt.Errorf("%w: таймаут должен быть положительным, получен %s", ErrInvalid, config.Timeout)
	case config.Reworks < 0:
		return nil, fmt.Errorf("%w: предел доработок не может быть отрицательным, получен %d", ErrInvalid, config.Reworks)
	case config.Slots < 1:
		return nil, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, config.Slots)
	case config.Retries < 0:
		return nil, fmt.Errorf("%w: предел повторов не может быть отрицательным, получен %d", ErrInvalid, config.Retries)
	case config.RetryPause < 0:
		return nil, fmt.Errorf("%w: пауза повтора не может быть отрицательной, получен %s", ErrInvalid, config.RetryPause)
	case config.Exception != nil && config.Exception.Version == "":
		return nil, fmt.Errorf("%w: с политикой ТП нужна её версия", ErrInvalid)
	case config.Exception != nil && config.Exception.Deciders == nil:
		return nil, fmt.Errorf("%w: с политикой ТП нужно, кто решает за проект", ErrInvalid)
	}
	if config.Reworks == 0 {
		config.Reworks = DefaultReworks
	}
	if config.Retries == 0 {
		config.Retries = DefaultRetries
	}
	method, err := github.NormalizeMergeMethod(config.MergeMethod)
	if err != nil {
		return nil, fmt.Errorf("%w: метод мержа должен быть одним из %s, %s или %s",
			ErrInvalid, github.MergeCommit, github.MergeSquash, github.MergeRebase)
	}
	config.MergeMethod = method
	admit, err := NewAdmission(st, gh, AdmissionConfig{Repo: config.Repo, Base: config.Base,
		Checks: config.Checks, Allowed: config.Allowed, Reviewer: config.Reviewer, Gates: gateRule(config.Exception)})
	if err != nil {
		return nil, err
	}
	// The dispatcher and its admission share the adapter with the marks of the sync.
	return &Dispatcher{store: st, github: admit.github, roles: roles, config: config, admit: admit, now: time.Now,
		workspace: st.Workspace}, nil
}

// Step reads the stage of the active attempt of the task, checks GitHub and performs the next
// action: a call of a role, a saved observation or a transition. A step that fails leaves the
// attempt where it stood. Before anything else, a step of an attempt before the merge ends it
// without success when its pull request is closed and not merged, or its issue is closed before
// the result (closedOutside): the closing was the decision of the owner, and no stage goes on
// after it. The stages reviewed, unsuccessful and done issue nothing — the merge is asked for
// by Merge, and after it the step observes the checks of the push to the working branch —, and
// needs-human reads the discussion for the decision of the human (waited). A call of the attempt
// whose stop nobody confirmed is checked first, as after a restart: no role is issued before
// the check, and the attempt goes to the human only when the check did not confirm the stop. A
// call the executor of the roles was handed over and still works ends the step at once with the
// reason that the role still works, as a running role does; the call that ended since is taken
// up as the result of the call this step made. A failure because GitHub is unavailable is
// repeated with a limit (retried).
func (d *Dispatcher) Step(ctx context.Context, taskID int64) (Result, error) {
	return d.retried(ctx, taskID, func() (Result, error) { return d.step(ctx, taskID) })
}

// step is Step without the repeats of its failure.
func (d *Dispatcher) step(ctx context.Context, taskID int64) (Result, error) {
	attempt, err := d.store.ActiveAttempt(ctx, taskID)
	if err != nil {
		return Result{}, err
	}
	// The closing outside the service is read before anything the step was about to do; a zero
	// result says that nothing was closed.
	if ended, err := d.closedOutside(ctx, attempt); err != nil || ended.Stage != "" {
		return ended, err
	}
	switch attempt.Stage {
	case store.StageReviewed, store.StageUnsuccessful, store.StageDone:
		return Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA}, nil
	case store.StageNeedsHuman:
		return d.waited(ctx, attempt)
	}
	call, check, err := d.unsettled(ctx, attempt)
	switch {
	case err != nil:
		return Result{}, err
	case call.ID == 0:
	case check:
		return d.settle(ctx, attempt, call)
	case !d.launched(call):
		return d.settled(ctx, attempt, recovery{call: call})
	}
	// A call an earlier step handed over to the executor and that ended since is taken up here as
	// the result of a call the step made itself; without one call is empty.
	switch attempt.Stage {
	case store.StageDeveloping:
		return d.develop(ctx, attempt, call)
	case store.StageWaitingPR:
		return d.findPull(ctx, attempt, store.Call{})
	case store.StageWaitingPRCI, store.StageWaitingReview:
		// The wait for a slot observes the checks again: the HEAD may have moved meanwhile.
		return d.waitCI(ctx, attempt)
	case store.StageReviewing:
		return d.review(ctx, attempt)
	case store.StageRework:
		return d.rework(ctx, attempt, call)
	case store.StageTargetCI:
		// The wait for the checks of the push to the working branch goes on, as after a restart.
		result, err := d.targetCI(ctx, attempt, nil)
		return result.Result, err
	case store.StageClosing:
		// The result is confirmed: the closing of the issue is read again, as after a restart.
		result, err := d.closing(ctx, attempt, nil)
		return result.Result, err
	}
	return Result{}, fmt.Errorf("попытка %d: неизвестная стадия %q", attempt.ID, attempt.Stage)
}

// develop assigns the worktree of the task and calls the developer with the first assignment.
// handed is the call of that assignment an earlier step handed over to the executor: it is taken
// up instead of a new call, running or ended as its record says. A call that failed before the
// role produced anything, as when the worktree could not be prepared, sends the attempt to the
// human: another step would fail the same way, and no pull request will appear.
func (d *Dispatcher) develop(ctx context.Context, attempt store.Attempt, handed store.Call) (Result, error) {
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	workspace, err := d.roles.Assign(ctx, task.ID, d.config.Worktree, d.config.Branch)
	if err != nil {
		return Result{}, fmt.Errorf("задача %d: %w", task.ID, err)
	}
	call, done, err := d.issued(ctx, attempt, handed, "вызов developer первой выдачи",
		d.command(runner.RoleDeveloper, firstMessage(task, d.config), workspace))
	if err != nil || call.ID == 0 {
		return done, err
	}
	if failedBeforeStart(call) {
		return d.failedFirstCall(ctx, attempt, recovery{call: call})
	}
	if stop, ok := stopReportOf(call); ok {
		// The developer stopped by the rules of its role: the human is asked at once, and the
		// attempt does not wait for a pull request that will not appear.
		return d.needsCommand(ctx, attempt, call, stop)
	}
	return d.findPull(ctx, attempt, call)
}

// failedFirstCall sends the attempt to the human with the cause of its first call that failed
// before the role started. The step that saw the failure may not have got that far — GitHub
// refused the label, or the process was cut off after the call ended —, so the settled check
// that finds the call again comes here too. That check may come to an attempt that waits for the
// human already because the stop of the call was not confirmed: without a policy the label
// stands then, and only the cause changes, as long as it changed. An attempt that did not wait
// for the human gets the label and the entry, whatever the journal says of the call. With the
// policy of a project the exception goes its way again: by the flag human.exception the attempt
// ends without success, or the notice is stored for the cause and the label stands as it is.
func (d *Dispatcher) failedFirstCall(ctx context.Context, attempt store.Attempt, r recovery) (Result, error) {
	cause := "вызов developer первой выдачи завершён с ошибкой: " + r.call.Err
	if d.config.Exception != nil && !d.config.Exception.Human {
		// The coordinator decides by the rule of the policy; the label of the wait for the stop
		// leaves the issue inside unsuccessful.
		return d.unsuccessful(ctx, attempt, r.call, cause+d.config.Exception.coordinatorDecision())
	}
	if d.config.Exception != nil || attempt.Stage != store.StageNeedsHuman {
		return d.needsHuman(ctx, attempt, r.call, cause)
	}
	waited := Result{Stage: store.StageNeedsHuman, Reason: cause, SHA: attempt.SHA}
	if attempt.Reason == cause {
		return waited, nil
	}
	if _, err := d.store.Waited(ctx, attempt.ID, r.call.ID, cause); err != nil {
		return Result{}, err
	}
	return waited, nil
}

// failedBeforeStart says the call ended before the role produced anything and the next step
// would fail the same way: the call stopped with a failure and without a session, and either the
// run never handed it to the executor (store.Call.PostedAt is zero: the worktree could not be
// prepared, Docker did not make the container, the executor did not answer or take the call) or
// the executor itself told how the call ended (store.Call.ReportedAt): the preparation inside
// the executor failed before any process, or the CLI ended without a single event of a session.
// Whoever confirmed the stop — the run itself, a check of the service, of confirm or of the
// dispatcher — changes nothing. Not one is a call that reached its executor and whose executor
// never told how it ended — it lost the call, it vanished or a restart cut the run off: the role
// may have worked before that, and the attempt keeps its former way.
func failedBeforeStart(call store.Call) bool {
	if call.State != store.CallStopped || call.Err == "" || call.Session != "" {
		return false
	}
	return call.PostedAt.IsZero() || !call.ReportedAt.IsZero()
}

// findPull looks for the pull request of the task branch. Without one the attempt waits for it:
// the step that ended the call of the developer keeps the local diff of the worktree with the
// attempt and records the cause in the journal, and the entry of the wait says until when the
// attempt waits. An attempt that waits already is judged by waitedPull. Any other answer of
// GitHub ends the step before the attempt changes: an unreachable GitHub does not say that
// there is no pull request.
func (d *Dispatcher) findPull(ctx context.Context, attempt store.Attempt, call store.Call) (Result, error) {
	pull, err := d.github.PullRequestByHead(ctx, d.config.Repo, d.config.Branch, d.config.Base)
	if errors.Is(err, github.ErrNotFound) {
		if call.ID == 0 {
			return d.waitedPull(ctx, attempt)
		}
		reason := callEnded(call) + ", PR с веткой " + d.config.Branch + " в " + d.config.Base + " не найден"
		return d.waitingPull(ctx, attempt, call, reason)
	}
	if err != nil {
		return Result{}, err
	}
	return d.pullOpened(ctx, attempt, pull, call)
}

// callEnded says how the call of the developer ended, with its cause when it stopped with one:
// the step that saw the call end starts the wait for the pull request with it.
func callEnded(call store.Call) string {
	if call.Err == "" {
		return "вызов developer завершён"
	}
	return "вызов developer завершён с ошибкой: " + call.Err
}

// waitingPull keeps the attempt waiting for the pull request after the call of the developer
// ended without one. The local diff of the worktree is kept with the attempt as the material
// of the analysis should the wait end by the timeout, and the journal gets the entry of the
// wait. The wait is not for ever: waitedPull ends it.
func (d *Dispatcher) waitingPull(ctx context.Context, attempt store.Attempt, call store.Call, lead string) (Result, error) {
	if err := d.snapshot(ctx, attempt, call); err != nil {
		return Result{}, err
	}
	return d.waitPull(ctx, attempt, call, lead)
}

// waitPull writes the entry of the wait for the pull request: lead says what became of the
// call, and the entry ends with the time the wait lasts until.
func (d *Dispatcher) waitPull(ctx context.Context, attempt store.Attempt, call store.Call, lead string) (Result, error) {
	reason := lead + "; " + d.waitBound(call, d.now())
	if _, err := d.setStage(ctx, attempt, store.StageWaitingPR, reason, call); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageWaitingPR, Reason: reason, SHA: attempt.SHA}, nil
}

// snapshot keeps the local diff of the worktree of the task with the attempt, for the call that
// ended. A diff the executor could not read does not stop the wait: the snapshot names the cause
// instead, so that the analysis knows why the diff is absent.
func (d *Dispatcher) snapshot(ctx context.Context, attempt store.Attempt, call store.Call) error {
	workspace, err := d.workspace(ctx, attempt.TaskID)
	kept := store.Snapshot{AttemptID: attempt.ID, CallID: call.ID, Branch: workspace.Branch}
	switch {
	case errors.Is(err, store.ErrNotFound):
		kept.Note = "worktree задачи не назначен: дифф не спрашивался"
	case err != nil:
		return err
	default:
		d.fill(ctx, workspace, &kept)
	}
	return d.store.SaveSnapshot(ctx, kept)
}

// fill completes the snapshot of the worktree with what the executor read in it; a diff it could
// not read leaves the note of the snapshot instead.
func (d *Dispatcher) fill(ctx context.Context, workspace store.Workspace, kept *store.Snapshot) {
	changes, ok := d.roles.(Changes)
	if !ok {
		kept.Note = "исполнитель не сообщает локальный дифф"
		return
	}
	got, err := changes.Changes(ctx, workspace)
	if err != nil {
		kept.Note = "локальный дифф не получен: " + err.Error()
		return
	}
	kept.Branch, kept.Head, kept.Diff = got.Branch, got.Head, got.Diff
	if got.Branch != workspace.Branch {
		kept.Note = "фактическая ветка " + got.Branch + " отличается от назначенной " + workspace.Branch
	}
}

// waitedPull judges the attempt that waits for the pull request already. While the timeout of
// the target project has not run out since the end of the call of the developer, the wait
// stands as it is and nothing is written. Then the attempt goes to the human with the original
// cause of the call: a developer that stopped and a pull request that never came are a matter
// for the analysis, not a wait. The absence of a pull request is known here from the step that
// came here after GitHub said there is none; an unreachable GitHub ends the step before.
func (d *Dispatcher) waitedPull(ctx context.Context, attempt store.Attempt) (Result, error) {
	saved := Result{Stage: attempt.Stage, Reason: attempt.Reason, SHA: attempt.SHA}
	call, asked, err := d.waitedFor(ctx, attempt)
	if err != nil {
		return Result{}, err
	}
	// The wait is bounded by the end of the call. An entry of the wait that names no call,
	// which the dispatcher does not write, is bounded by the time of the entry itself; without
	// any entry there is nothing to count from, and the wait stands.
	if asked.IsZero() || d.now().Before(d.waitEnd(call, asked)) {
		return saved, nil
	}
	cause, err := d.pullWaitEnded(ctx, attempt.ID, call)
	if err != nil {
		return Result{}, err
	}
	return d.needsHuman(ctx, attempt, call, cause)
}

// waitedFor returns the call of the developer whose end started the wait of the attempt for the
// pull request, and the time the journal got its last entry. The last entry of the journal is
// the one of the wait and names the call, as waitPull writes it; an entry that names no call
// leaves a call of ID 0, and without any entry the time is zero.
func (d *Dispatcher) waitedFor(ctx context.Context, attempt store.Attempt) (store.Call, time.Time, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.Call{}, time.Time{}, err
	}
	if len(events) == 0 {
		return store.Call{}, time.Time{}, nil
	}
	entry := events[len(events)-1]
	if entry.CallID == 0 {
		return store.Call{}, entry.CreatedAt, nil
	}
	call, err := d.store.Call(ctx, entry.CallID)
	return call, entry.CreatedAt, err
}

// waitEnd is the moment the wait for the pull request ends: the timeout of the target project
// after the end of the call, or after asked when the record of the call keeps no end or the
// wait names no call.
func (d *Dispatcher) waitEnd(call store.Call, asked time.Time) time.Time {
	if call.FinishedAt.IsZero() {
		return asked.Add(d.config.Timeout)
	}
	return call.FinishedAt.Add(d.config.Timeout)
}

// waitBound says how long the attempt waits for the pull request: until the end of the wait,
// with the limit it comes from.
func (d *Dispatcher) waitBound(call store.Call, asked time.Time) string {
	return "ожидание PR до " + d.waitEnd(call, asked).UTC().Format(time.RFC3339) +
		" (таймаут ТП " + d.config.Timeout.String() + " с конца вызова)"
}

// pullWaitEnded is the cause of the analysis that ends the wait for the pull request: the
// original cause of the call of the developer, the pull request GitHub did not have within the
// timeout of the target project, and what became of the local diff of the worktree.
func (d *Dispatcher) pullWaitEnded(ctx context.Context, attemptID int64, call store.Call) (string, error) {
	cause := "вызов developer завершился без ошибки"
	switch {
	case call.ID == 0:
		cause = "запись ожидания не называет вызова developer"
	case call.Err != "":
		cause = "вызов developer остановлен с ошибкой: " + call.Err
	}
	diff := "снимок worktree не сохранён"
	if kept, err := d.store.Snapshot(ctx, attemptID); err == nil {
		diff = "снимок worktree: " + keptDiff(kept)
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	return fmt.Sprintf("таймаут ТП %s с конца вызова, PR с веткой %s в %s не найден: %s; %s",
		d.config.Timeout, d.config.Branch, d.config.Base, cause, diff), nil
}

// keptDiff says what the snapshot of the worktree holds: why there is no diff, or that there
// are no uncommitted changes, or the size of the diff with the branch and the commit it was
// taken on.
func keptDiff(kept store.Snapshot) string {
	switch {
	case kept.Note != "":
		return kept.Note
	case kept.Diff == "":
		return "незакоммиченных правок нет (ветка " + kept.Branch + ", коммит " + kept.Head + ")"
	}
	return fmt.Sprintf("дифф сохранён, %d байт (ветка %s, коммит %s)", len(kept.Diff), kept.Branch, kept.Head)
}

// pullOpened saves the pull request with the HEAD GitHub reports and starts the wait for the
// checks of that commit.
func (d *Dispatcher) pullOpened(ctx context.Context, attempt store.Attempt, pull github.PullRequest, call store.Call) (Result, error) {
	branch, err := d.github.BranchHead(ctx, d.config.Repo, d.config.Base)
	if err != nil {
		return Result{}, err
	}
	return d.opened(ctx, attempt, pull, branch, call)
}

// opened saves the pull request with the commit base of the working branch, read before, and
// starts the wait for the checks of its HEAD: a recovery reads the branch before it changes
// anything, so that a refusal of GitHub leaves the attempt and its label as they are.
func (d *Dispatcher) opened(ctx context.Context, attempt store.Attempt, pull github.PullRequest, base string,
	call store.Call) (Result, error) {
	if err := d.pullSaved(ctx, attempt.ID, pull, base); err != nil {
		return Result{}, err
	}
	reason := fmt.Sprintf("открыт PR #%d, HEAD %s", pull.Number, pull.HeadSHA)
	if _, err := d.store.SetStage(ctx, attempt.ID, store.StageWaitingPRCI, reason, pull.HeadSHA, call.ID, call.Role); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageWaitingPRCI, Reason: reason, SHA: pull.HeadSHA}, nil
}

// waitCI observes the required checks of the current HEAD on the event of the pull request. A
// pending check keeps the wait, a success calls the reviewer, a failure sends the attempt to
// the rework with the failed checks.
func (d *Dispatcher) waitCI(ctx context.Context, attempt store.Attempt) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	ci, err := d.github.RequiredChecks(ctx, github.CIKey{Repo: pull.Repo, Branch: pull.HeadBranch,
		Event: github.EventPullRequest, SHA: attempt.SHA}, d.config.Checks)
	if err != nil {
		return Result{}, err
	}
	detail, err := json.Marshal(ci.Checks)
	if err != nil {
		return Result{}, fmt.Errorf("CI %s: не удалось собрать проверки: %w", attempt.SHA, err)
	}
	if err := d.store.SaveCheck(ctx, store.Check{AttemptID: attempt.ID, Number: pull.Number, Repo: pull.Repo,
		Branch: pull.HeadBranch, Event: github.EventPullRequest, SHA: attempt.SHA, State: ci.State,
		Detail: string(detail)}); err != nil {
		return Result{}, err
	}
	switch ci.State {
	case github.CIPending:
		return Result{Stage: store.StageWaitingPRCI, Reason: "обязательный CI идёт", SHA: attempt.SHA}, nil
	case github.CISuccess:
		// The developer may have pushed while the checks ran: a new HEAD starts its own cycle.
		current, err := d.currentPull(ctx, pull)
		if err != nil {
			return Result{}, err
		}
		if current.HeadSHA != attempt.SHA {
			return d.newCycle(ctx, attempt, current, store.Call{})
		}
		// The stage reviewing follows the start of the call: without a free slot the attempt
		// waits for one, and no rework is issued.
		free, err := d.slotFree(ctx, attempt.ID)
		if err != nil {
			return Result{}, err
		}
		if !free {
			spent, err := d.spentOnHead(ctx, attempt)
			if err != nil {
				return Result{}, err
			}
			return d.waitsForSlot(ctx, attempt, spent)
		}
		if _, err := d.setStage(ctx, attempt, store.StageReviewing, "обязательный CI успешен", store.Call{}); err != nil {
			return Result{}, err
		}
		attempt.Stage, attempt.Reason = store.StageReviewing, "обязательный CI успешен"
		return d.review(ctx, attempt)
	}
	failed := failedChecks(ci)
	reason := "упали проверки на " + attempt.SHA + ": " + strings.Join(failed, "; ")
	if _, err := d.setStage(ctx, attempt, store.StageRework, reason, store.Call{}); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageRework, Reason: reason, SHA: attempt.SHA}, nil
}

// waitsForSlot keeps the attempt waiting for a free slot for the reviewer: the stage reviewing
// follows the start of the call. spent is how many calls of the reviewer ended without a
// confirmed verdict on the HEAD of the attempt: the reason names them, of the limit of the
// reworks. The wait spends no repeat, so a poll that finds the slot taken again leaves the
// entry it wrote before.
func (d *Dispatcher) waitsForSlot(ctx context.Context, attempt store.Attempt, spent int) (Result, error) {
	reason := d.noSlot(spent)
	if attempt.Stage != store.StageWaitingReview || attempt.Reason != reason {
		if _, err := d.setStage(ctx, attempt, store.StageWaitingReview, reason, store.Call{}); err != nil {
			return Result{}, err
		}
	}
	return Result{Stage: store.StageWaitingReview, Reason: reason, SHA: attempt.SHA}, nil
}

// review calls the reviewer in a fresh session when the attempt has no call of the role whose
// verdict is to be checked, then checks the verdict of the call against GitHub. The HEAD
// of the pull request is read before the call and with the verdict: a HEAD that moved from
// the issued one starts the checks of the new cycle, and the verdict of the call is not used.
// A confirmed PASS ends the work on the commit unless an open item is stored, from this
// verdict or an earlier one: such a PASS counts as FAIL. An item whose FIXED names no
// checkable evidence, or whose DISMISSED names no reason, is stored open. A confirmed FAIL
// saves its remarks and sends the attempt to the rework. A remark with a question for the
// owner, an item that cannot be tied to its record, a FAIL without a single item and a FAIL
// without a single open item send the attempt to the human. A call that ended without a
// confirmed verdict leaves the attempt in the reviewing with an entry about the call; the
// next step checks the call once more and, while the verdict is not confirmed, calls the
// reviewer again on the same HEAD, until the calls without a verdict on it reach the limit of
// the reworks: then the attempt goes to the human.
func (d *Dispatcher) review(ctx context.Context, attempt store.Attempt) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	current, err := d.currentPull(ctx, pull)
	if err != nil {
		return Result{}, err
	}
	if current.HeadSHA != attempt.SHA {
		return d.newCycle(ctx, attempt, current, store.Call{})
	}
	call, entered, spent, err := d.unverifiedReview(ctx, attempt)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return d.callReviewer(ctx, attempt, pull, spent)
	case err != nil:
		return Result{}, err
	}
	return d.verdictOf(ctx, attempt, pull, call, spent, entered)
}

// callReviewer calls the reviewer in a fresh session on the current HEAD and checks the verdict
// of the call. spent is how many calls of the reviewer ended without a confirmed verdict on the
// HEAD before this one. After such a call the stage reviewing follows the start of the new one, as
// it does after the checks: without a free slot the attempt waits for one. The repeat is written
// to the journal before the call starts — the entry names no call and spends no repeat —, so the
// journal says that the repeat was issued, and while the call runs the cause of the attempt names
// the repeat and not the call whose verdict is not confirmed. A repeat the executor did not make
// leaves in the cause why it did not, apart from the ways that go to the human with their cause.
func (d *Dispatcher) callReviewer(ctx context.Context, attempt store.Attempt, pull store.PullRequest,
	spent int) (Result, error) {
	if spent > 0 {
		free, err := d.slotFree(ctx, attempt.ID)
		if err != nil {
			return Result{}, err
		}
		if !free {
			return d.waitsForSlot(ctx, attempt, spent)
		}
	}
	task, err := d.store.TaskByID(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	workspace, err := d.store.Workspace(ctx, attempt.TaskID)
	if err != nil {
		return Result{}, err
	}
	// After the owner decided to go on with the stopped attempt the message names the decision
	// and the cause of the wait it ended. The journal is read here, before the entry of a
	// repeat makes the decision stop being the last entry.
	anew, err := d.reviewAnew(ctx, attempt)
	if err != nil {
		return Result{}, err
	}
	what := "вызов reviewer"
	if spent > 0 {
		what = fmt.Sprintf("вызов reviewer, повтор ревью %d из %d", spent+1, d.config.Reworks)
		if err := d.noted(ctx, &attempt, what); err != nil {
			return Result{}, err
		}
	}
	call, done, err := d.issued(ctx, attempt, store.Call{}, what,
		d.command(runner.RoleReviewer, reviewMessage(task, pull, attempt.SHA, d.config)+anew, workspace))
	if err != nil || call.ID == 0 {
		if err != nil && spent > 0 && done.Stage == "" {
			// The repeat was not made and no way to the human was taken with its own cause: the
			// step fails with the cause of the executor, and the cause of the attempt names the
			// repeat that was not made and why — not the verdict that is not confirmed.
			if noteErr := d.noted(ctx, &attempt, what+" не выдан: "+err.Error()); noteErr != nil {
				return Result{}, noteErr
			}
		}
		return done, err
	}
	return d.verdictOf(ctx, attempt, pull, call, spent, false)
}

// noted moves the attempt to the reviewing stage with the cause unless it stands there with the
// cause already: a step that comes to the same entry again leaves the journal as it is. The
// entry names no call: it is the issue of a call and not a call that ended, so it spends no
// repeat of the review. attempt is the attempt as the step read it; it gets the stage and the
// cause the entry made, for the entries that follow in the same step.
func (d *Dispatcher) noted(ctx context.Context, attempt *store.Attempt, cause string) error {
	if attempt.Stage == store.StageReviewing && attempt.Reason == cause {
		return nil
	}
	if _, err := d.setStage(ctx, *attempt, store.StageReviewing, cause, store.Call{}); err != nil {
		return err
	}
	attempt.Stage, attempt.Reason = store.StageReviewing, cause
	return nil
}

// reviewAnew is what the message of a call of the reviewer gets after the owner decided to go
// on with the attempt that stopped: the cause of the wait the decision ended and the decision
// itself, so that the review answers the decision and does not repeat the verdict that stopped
// the attempt. Nothing when the step does not follow such a decision: the entry about the
// decision is not the last entry of the journal.
func (d *Dispatcher) reviewAnew(ctx context.Context, attempt store.Attempt) (string, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if len(events) == 0 || events[len(events)-1].Kind != store.EventDecision {
		return "", nil
	}
	cause := ""
	for i := len(events) - 2; i >= 0 && events[i].Stage == store.StageNeedsHuman; i-- {
		cause = events[i].Reason
		break
	}
	return "\n\nРабота над задачей останавливалась. Причина остановки: " + cause +
		"\nРешение владельца: " + events[len(events)-1].Reason +
		"\nОтвет владельца читай в его комментарии по ссылке из решения и опубликуй вердикт с его учётом.", nil
}

// verdictOf checks the verdict of the call of the reviewer against GitHub and moves the attempt
// by it, as review says. spent is how many calls of the reviewer ended without a confirmed
// verdict on the HEAD before this one. A call without a confirmed verdict leaves the attempt in
// the reviewing with an entry that also names the repeats of the review spent on the HEAD.
// entered says the journal holds that entry already, as the step that ended the call wrote it:
// the entry is not written again, and the reviewer is called again on the same HEAD unless the
// spent repeats reached the limit of the reworks, which sends the attempt to the human. After
// the owner decided to go on with the attempt, entered names the call the wait began with: a
// confirmed verdict that asks the owner makes the reviewer be called anew — the answer of the
// owner is what the next review needs —, and any other confirmed verdict is applied as it
// stands, without a new review of the same HEAD.
func (d *Dispatcher) verdictOf(ctx context.Context, attempt store.Attempt, pull store.PullRequest,
	call store.Call, spent int, entered bool) (Result, error) {
	if !entered {
		// A call the step takes up as ended, and that stopped by the rules of the reviewer, goes
		// to the human at once and spends no repeat of the review. A call the attempt comes back
		// to from the human is checked as it stands: its stop was the cause of the wait, and the
		// decision of the owner is what the next review needs.
		if stop, ok := stopReportOf(call); ok {
			return d.needsCommand(ctx, attempt, call, stop)
		}
	}
	check, err := d.confirm(ctx, pull, call, attempt.SHA)
	if err != nil {
		return Result{}, err
	}
	if check.pull.HeadSHA != "" && check.pull.HeadSHA != attempt.SHA {
		// The HEAD moved while the reviewer ran: the verdict of this call is not used, and the
		// entry of the new cycle keeps the call so the journal says what became of it.
		return d.newCycle(ctx, attempt, check.pull, call)
	}
	if check.reason == "" {
		if entered && asksTheOwner(check.verdict) {
			// The verdict asks the owner. Right after the owner decided to go on — the decision
			// is the last entry of the journal then —, the answer is what the next review needs:
			// the reviewer is called anew on the same HEAD, with the decision in its message.
			granted, err := d.granted(ctx, attempt)
			if err != nil {
				return Result{}, err
			}
			if granted {
				return d.callReviewer(ctx, attempt, pull, spent)
			}
		}
		return d.applyVerdict(ctx, attempt, pull, call, check, nil)
	}
	if entered {
		granted, err := d.granted(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		if spent >= d.config.Reworks && !granted {
			// The reviewer was called on this HEAD as many times as the reworks allow, and
			// nobody granted another call by an explicit decision: another call would end the
			// same way, and the cause of the last one is the human's to read.
			cause := fmt.Sprintf("исчерпан предел повторов ревью: %d из %d; ", spent, d.config.Reworks) +
				unconfirmedReview + check.reason
			return d.needsHuman(ctx, attempt, call, cause)
		}
		return d.callReviewer(ctx, attempt, pull, spent)
	}
	reason := unconfirmedReview + check.reason + "; " + d.repeatsSpent(spent+1)
	if _, err := d.setStage(ctx, attempt, store.StageReviewing, reason, call); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageReviewing, Reason: reason, SHA: attempt.SHA}, nil
}

// applyVerdict saves the verdict the call of the reviewer confirmed on the commit of the
// attempt, with its remarks, and moves the attempt by it as review says. The caller has made
// sure that the HEAD of the pull request is still the issued one. An attempt that comes back
// from the wait for the human hands the function the way to take its label off the issue: the
// label leaves only with a verdict that leads away from the human; a verdict that keeps the
// attempt waiting leaves the label where it is.
func (d *Dispatcher) applyVerdict(ctx context.Context, attempt store.Attempt, pull store.PullRequest,
	call store.Call, check confirmation, unlabel func(context.Context) error) (Result, error) {
	leaving := func() error {
		if unlabel == nil {
			return nil
		}
		return unlabel(ctx)
	}
	stored, err := d.store.Remarks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	// An item follows up on the earlier verdicts of the discussion, not only on the records: the
	// reviewer may follow up on a verdict the dispatcher did not store.
	earlier := verdictsBefore(check.pull.Comments, d.config.Reviewer, check.comment.URL)
	saved, err := recordVerdict(ctx, d.store, attempt.ID, pull.Number, call, check.verdict, check.comment, stored, earlier)
	if err != nil {
		return Result{}, err
	}
	if len(saved.ambiguous) > 0 {
		// The verdict is confirmed, but its items cannot be placed: nothing is applied to remarks.
		var items []string
		for _, remark := range saved.ambiguous {
			items = append(items, fmt.Sprintf("пункт %d (%s)", remark.Number, remark.Source))
		}
		return d.needsHuman(ctx, attempt, call, "reviewer: неоднозначные пункты вердикта, ключ не построен: "+
			strings.Join(items, "; ")+" ("+check.comment.URL+")")
	}
	// The outcome is decided by every stored remark of the attempt, not only by the items of
	// this verdict: an item of an earlier round that the verdict does not name keeps its status.
	stored, err = d.store.Remarks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	// A remark that carries a question for the owner waits for the human, also next to open ones.
	var questions []string
	open := 0
	for _, remark := range stored {
		switch remark.Status {
		case Open:
			open++
		case NeedsHuman:
			questions = append(questions, remark.Scenario)
		}
	}
	if len(questions) > 0 {
		return d.needsHuman(ctx, attempt, call, "reviewer: вопрос к владельцу на "+check.verdict.Head+" ("+
			check.comment.URL+"): "+strings.Join(questions, "; "))
	}
	if check.verdict.Kind == Fail && len(saved.remarks) == 0 {
		return d.needsHuman(ctx, attempt, call, "reviewer: FAIL на "+check.verdict.Head+
			" без разобранного пункта ("+check.comment.URL+")")
	}
	if check.verdict.Kind == Pass {
		if open == 0 {
			reason := "reviewer: PASS на " + check.verdict.Head + " (" + check.comment.URL + ")"
			if err := leaving(); err != nil {
				return Result{}, err
			}
			if _, err := d.setStage(ctx, attempt, store.StageReviewed, reason, call); err != nil {
				return Result{}, err
			}
			return Result{Stage: store.StageReviewed, Reason: reason, SHA: check.verdict.Head}, nil
		}
		// An open item goes to the rework whatever the verdict says.
		reason := fmt.Sprintf("reviewer: PASS на %s с открытым пунктом трактован как FAIL, замечаний %d (%s)",
			check.verdict.Head, open, check.comment.URL)
		if err := leaving(); err != nil {
			return Result{}, err
		}
		if _, err := d.setStage(ctx, attempt, store.StageRework, reason, call); err != nil {
			return Result{}, err
		}
		return Result{Stage: store.StageRework, Reason: reason, SHA: check.verdict.Head}, nil
	}
	if open == 0 {
		// A FAIL whose every stored item is resolved names nothing to rework: the verdict and the
		// records disagree, which is the human's to settle.
		return d.needsHuman(ctx, attempt, call, "reviewer: FAIL без открытого пункта на "+check.verdict.Head+" ("+check.comment.URL+")")
	}
	reason := fmt.Sprintf("reviewer: FAIL на %s, замечаний %d (%s)", check.verdict.Head, len(saved.remarks), check.comment.URL)
	if err := leaving(); err != nil {
		return Result{}, err
	}
	if _, err := d.setStage(ctx, attempt, store.StageRework, reason, call); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageRework, Reason: reason, SHA: check.verdict.Head}, nil
}

// currentPull reads the pull request of the task branch from GitHub as it is now.
func (d *Dispatcher) currentPull(ctx context.Context, pull store.PullRequest) (github.PullRequest, error) {
	return d.github.PullRequestByHead(ctx, pull.Repo, pull.HeadBranch, pull.BaseBranch)
}

// rework calls the developer with the open remarks and the failed checks in the same branch,
// worktree, pull request and session, up to the limit of reworks. A new HEAD of the pull
// request starts the checks of the new cycle; the same HEAD leaves the attempt in the rework.
// A rework the restart interrupted continues as the issue it already was: the call is made
// again without a new issue, and its result is journalled as a continuation. handed is the
// call of the rework an earlier step handed over to the executor: it was issued under the
// limit, and its result is taken up instead of a new call.
func (d *Dispatcher) rework(ctx context.Context, attempt store.Attempt, handed store.Call) (Result, error) {
	pull, err := d.store.PullRequest(ctx, attempt.ID)
	if err != nil {
		return Result{}, err
	}
	// The developer may have pushed the rework before the step could see it.
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return Result{}, err
	}
	if current.HeadSHA != attempt.SHA {
		return d.newCycle(ctx, attempt, current, handed)
	}
	// A rework the restart interrupted continues in the same branch, pull request and session:
	// it is the issue that was already counted, not a new one.
	pending, err := d.store.PendingResume(ctx, attempt.ID, store.StageRework, runner.RoleDeveloper)
	resuming := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Result{}, err
	}
	reworks, err := d.store.IssuedCalls(ctx, attempt.ID, store.StageRework, runner.RoleDeveloper)
	if err != nil {
		return Result{}, err
	}
	if handed.ID == 0 {
		granted, err := d.granted(ctx, attempt)
		if err != nil {
			return Result{}, err
		}
		if !resuming && reworks >= d.config.Reworks && !granted {
			// The reworks of the task are spent, and nobody granted another one by an explicit
			// decision: another step would spend nothing and change nothing.
			return d.needsHuman(ctx, attempt, store.Call{}, fmt.Sprintf("исчерпан предел доработок: %d из %d",
				reworks, d.config.Reworks))
		}
	}
	var workspace store.Workspace
	if workspace, err = d.store.Workspace(ctx, attempt.TaskID); err != nil {
		return Result{}, err
	}
	remarks, failed, verdict, err := d.reworkInputs(ctx, attempt)
	if err != nil {
		return Result{}, err
	}
	what := fmt.Sprintf("вызов доработки %d developer", reworks+1)
	if resuming {
		what = fmt.Sprintf("продолжение доработки %d developer после прерывания (вызов %d)", reworks, pending)
	}
	call, done, err := d.issued(ctx, attempt, handed, what,
		d.command(runner.RoleDeveloper, reworkMessage(pull, attempt.SHA, verdict, remarks, failed, d.config), workspace))
	if err != nil || call.ID == 0 {
		return done, err
	}
	if stop, ok := stopReportOf(call); ok {
		// The developer stopped by the rules of its role: the human is asked at once. The call
		// gets no entry of the rework, so it spends none of them.
		return d.needsCommand(ctx, attempt, call, stop)
	}
	if resuming {
		return d.continued(ctx, attempt, pull, call, reworks)
	}
	if _, err := d.setStage(ctx, attempt, store.StageRework, fmt.Sprintf("выдана доработка %d", reworks+1), call); err != nil {
		return Result{}, err
	}
	current, err = d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return Result{}, err
	}
	if current.HeadSHA == attempt.SHA {
		reason := "доработка выдана, HEAD PR не изменился"
		if _, err := d.setStage(ctx, attempt, store.StageRework, reason, call); err != nil {
			return Result{}, err
		}
		return Result{Stage: store.StageRework, Reason: reason, SHA: attempt.SHA}, nil
	}
	return d.newCycle(ctx, attempt, current, call)
}

// continued saves how the continuation of the interrupted rework ended: the HEAD of the pull
// request did not move and the rework keeps waiting, or the continuation pushed its fix and
// the checks of the new commit start. Both entries say that the call continued the former one,
// so the rework is not issued again.
func (d *Dispatcher) continued(ctx context.Context, attempt store.Attempt, pull store.PullRequest,
	call store.Call, reworks int) (Result, error) {
	current, err := d.github.PullRequest(ctx, pull.Repo, pull.Number)
	if err != nil {
		return Result{}, err
	}
	if current.HeadSHA == attempt.SHA {
		reason := fmt.Sprintf("доработка %d продолжена после прерывания, HEAD PR не изменился", reworks)
		if _, err := d.store.Resume(ctx, attempt.ID, "", reason, "", call.ID, runner.RoleDeveloper); err != nil {
			return Result{}, err
		}
		return Result{Stage: store.StageRework, Reason: reason, SHA: attempt.SHA}, nil
	}
	if err := d.savePull(ctx, attempt.ID, current); err != nil {
		return Result{}, err
	}
	reason := "новый цикл проверок: HEAD " + current.HeadSHA
	if _, err := d.store.Resume(ctx, attempt.ID, store.StageWaitingPRCI, reason, current.HeadSHA, call.ID,
		runner.RoleDeveloper); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageWaitingPRCI, Reason: reason, SHA: current.HeadSHA}, nil
}

// reworkInputs collects the remarks of the attempt, the checks that failed on its current
// commit and the comment of the verdict on that commit for the message of the rework.
func (d *Dispatcher) reworkInputs(ctx context.Context, attempt store.Attempt) ([]store.Remark, []string, string, error) {
	remarks, err := d.store.Remarks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, "", err
	}
	open := make([]store.Remark, 0, len(remarks))
	for _, remark := range remarks {
		if remark.Status == Open {
			open = append(open, remark)
		}
	}
	if len(open) == 0 {
		open = remarks
	}
	checks, err := d.store.Checks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, "", err
	}
	var failed []string
	for _, check := range checks {
		if check.SHA != attempt.SHA {
			continue
		}
		var observed []github.Check
		if err := json.Unmarshal([]byte(check.Detail), &observed); err != nil {
			return nil, nil, "", fmt.Errorf("CI %s: не удалось прочитать проверки: %w", attempt.SHA, err)
		}
		failed = append(failed, failedChecks(github.CI{Checks: observed})...)
	}
	reviews, err := d.store.Reviews(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, "", err
	}
	verdict := ""
	for _, review := range reviews {
		if review.SHA == attempt.SHA {
			verdict = review.CommentURL
		}
	}
	return open, failed, verdict, nil
}

// newCycle saves the new HEAD of the pull request and starts the wait for its checks. The
// results of the former HEAD stay apart: checks and verdicts are kept per commit.
func (d *Dispatcher) newCycle(ctx context.Context, attempt store.Attempt, pull github.PullRequest, call store.Call) (Result, error) {
	branch, err := d.github.BranchHead(ctx, d.config.Repo, d.config.Base)
	if err != nil {
		return Result{}, err
	}
	return d.cycle(ctx, attempt, pull, branch, call)
}

// cycle starts the wait for the checks of the new HEAD of the pull request with the commit base
// of the working branch, read before: a recovery reads the branch before it changes anything.
func (d *Dispatcher) cycle(ctx context.Context, attempt store.Attempt, pull github.PullRequest, base string,
	call store.Call) (Result, error) {
	if err := d.pullSaved(ctx, attempt.ID, pull, base); err != nil {
		return Result{}, err
	}
	reason := "новый цикл проверок: HEAD " + pull.HeadSHA
	if _, err := d.store.SetStage(ctx, attempt.ID, store.StageWaitingPRCI, reason, pull.HeadSHA, call.ID, call.Role); err != nil {
		return Result{}, err
	}
	return Result{Stage: store.StageWaitingPRCI, Reason: reason, SHA: pull.HeadSHA}, nil
}

// issued calls the role for the task, or takes up handed — the call of that role an earlier
// step handed over to the executor and that ended since: the step goes on from its result as
// from a call it made itself. When the executor hands a new call over instead of waiting for
// its end, the call comes back active and the step is over: no call comes back, only a result
// that says the role still works, as a check of a running call says. When the call is refused
// because the attempt has a call whose stop is not confirmed, or when the call ends without a
// confirmed stop, the attempt goes to the human with the cause: no call comes back, and the slot
// and the worktree stay held.
func (d *Dispatcher) issued(ctx context.Context, attempt store.Attempt, handed store.Call, what string,
	cmd runner.Command) (store.Call, Result, error) {
	call := handed
	if call.ID == 0 {
		var err error
		if call, err = d.roles.Call(ctx, attempt.TaskID, cmd); errors.Is(err, store.ErrCallActive) {
			done, err := d.needsHuman(ctx, attempt, store.Call{}, what+" не выдан: "+err.Error())
			return store.Call{}, done, err
		} else if err != nil {
			return store.Call{}, Result{}, err
		}
		if call.State == store.CallActive {
			// The call goes on at the executor: the step ends here, and a later step takes the
			// call up by its record.
			return store.Call{}, running(attempt), nil
		}
	}
	// A handed call comes here stopped: step leaves a call that still works to the check (settle).
	if call.State != store.CallStopped {
		// The entry of the interruption lets a later Recheck tell this wait from one for another reason.
		done, err := d.toHuman(ctx, attempt, call, what+" завершён без подтверждения остановки: "+call.Err)
		return store.Call{}, done, err
	}
	return call, Result{}, nil
}

// running is the result of a step that found the call of the role still working: the stage of the
// attempt and its reason stand as they are, and nothing is entered in the journal.
func running(attempt store.Attempt) Result {
	return Result{Stage: attempt.Stage, Reason: RoleRunning, SHA: attempt.SHA}
}

// unverifiedReview returns the call of the reviewer whose verdict the attempt has to check on
// the current commit, or ErrNotFound when the commit has no such call. A call of the reviewer
// belongs to the commit of the entry of the reviewing stage that names it: a call issued on
// another commit is not reused, a new commit needs a new call. The entry about an interrupted
// call names no verdict to check: the reviewer is called again. A call whose entry is missing,
// as after a stop between the end of the call and its entry, is read from the records of the
// calls, so no second reviewer starts blindly; it is the latest call and comes before a call
// with its entry. Next comes the call the attempt waited for the human for when the owner
// decided to go on and returned the attempt to the reviewing (returnedBy): its verdict is
// checked again, and the reviewer is called anew only when the verdict cannot be applied.
// entered says the journal holds an entry that makes the step check the returned call before
// it calls the reviewer: the one that says the verdict is not confirmed, as the step that
// ended the call wrote it, or the entry about the decision of the owner. spent is how many
// calls of the reviewer ended without a confirmed verdict on the commit.
func (d *Dispatcher) unverifiedReview(ctx context.Context, attempt store.Attempt) (store.Call, bool, int, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.Call{}, false, 0, err
	}
	spent := spentReviews(events, attempt.SHA)
	lost, err := d.unentered(ctx, attempt, events)
	if err == nil {
		return lost, false, spent, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Call{}, false, 0, err
	}
	// The attempt came back from the human by the decision of the owner: the verdict of the call
	// the wait began with is checked again before any new call, as the entry about a verdict
	// that is not confirmed makes the step check the call it names.
	returned, err := d.returnedBy(ctx, attempt, events)
	if err != nil {
		return store.Call{}, false, 0, err
	}
	if returned.ID > 0 {
		return returned, true, spent, nil
	}
	var issued store.Event
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Stage == store.StageReviewing && events[i].Role == runner.RoleReviewer && events[i].CallID > 0 &&
			events[i].Kind != store.EventInterrupt {
			issued = events[i]
			break
		}
	}
	if issued.ID == 0 || issued.SHA != attempt.SHA {
		return store.Call{}, false, spent, fmt.Errorf("попытка %d на %s: %w", attempt.ID, attempt.SHA, store.ErrNotFound)
	}
	call, err := d.store.Call(ctx, issued.CallID)
	if err != nil {
		return store.Call{}, false, 0, err
	}
	return call, true, spent, nil
}

// returnedBy returns the call of the reviewer the attempt waited for the human for before the
// owner decided to go on, when that decision is the last entry of the journal and returned the
// attempt to the reviewing: the call the entries of the wait that precede the decision name.
// The verdict of that call stands in the discussion, and the step in the reviewing checks it
// again instead of calling the reviewer on the same HEAD. Without such a decision, or when the
// wait names no call of the reviewer, the call is empty.
func (d *Dispatcher) returnedBy(ctx context.Context, attempt store.Attempt, events []store.Event) (store.Call, error) {
	if len(events) == 0 {
		return store.Call{}, nil
	}
	last := events[len(events)-1]
	if last.Kind != store.EventDecision || last.Stage != store.StageReviewing {
		return store.Call{}, nil
	}
	for i := len(events) - 2; i >= 0 && events[i].Stage == store.StageNeedsHuman; i-- {
		if events[i].CallID > 0 && events[i].Role == runner.RoleReviewer {
			return d.store.Call(ctx, events[i].CallID)
		}
	}
	return store.Call{}, nil
}

// spentReviews counts the calls of the reviewer that ended without a confirmed verdict on the
// commit: each left its entry in the reviewing stage, as verdictOf writes it, and a call counts
// once however many entries name it. A call the restart of the coordinator interrupted has an
// entry of the kind of the interruption and spends nothing: the reviewer is called again for it.
func spentReviews(events []store.Event, sha string) int {
	var calls []int64
	for _, event := range events {
		if event.Stage != store.StageReviewing || event.Role != runner.RoleReviewer || event.CallID == 0 ||
			event.Kind != "" || event.SHA != sha {
			continue
		}
		known := false
		for _, call := range calls {
			known = known || call == event.CallID
		}
		if !known {
			calls = append(calls, event.CallID)
		}
	}
	return len(calls)
}

// spentOnHead is how many calls of the reviewer ended without a confirmed verdict on the HEAD
// of the attempt, as spentReviews counts them by the journal.
func (d *Dispatcher) spentOnHead(ctx context.Context, attempt store.Attempt) (int, error) {
	events, err := d.store.Events(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	return spentReviews(events, attempt.SHA), nil
}

// noSlot is the reason of the wait for a free slot for the reviewer: the repeats of the review
// spent on the current HEAD, of the limit of the reworks. The wait itself spends none, and on
// a new HEAD the journal has no call without a verdict yet, so the count starts at zero.
func (d *Dispatcher) noSlot(spent int) string {
	return NoSlot + "; " + d.repeatsSpent(spent)
}

// repeatsSpent names the repeats of the review spent on a commit, of the limit of the reworks.
func (d *Dispatcher) repeatsSpent(spent int) string {
	return fmt.Sprintf("повторов ревью потрачено %d из %d", spent, d.config.Reworks)
}

// unentered returns the last call of the reviewer that no entry of the journal names when it
// started after the last entry: the coordinator stopped between the end of the call and its
// entry, and the call belongs to the current commit. It is the latest call, so it is checked
// before a call that has its entry. Otherwise, or without such a call, the commit has no call
// to check and ErrNotFound comes back.
func (d *Dispatcher) unentered(ctx context.Context, attempt store.Attempt, events []store.Event) (store.Call, error) {
	lost, err := d.store.UnjournaledCall(ctx, attempt.ID, runner.RoleReviewer)
	if errors.Is(err, store.ErrNotFound) {
		return store.Call{}, fmt.Errorf("попытка %d на %s: %w", attempt.ID, attempt.SHA, store.ErrNotFound)
	}
	if err != nil {
		return store.Call{}, err
	}
	for _, event := range events {
		if event.CreatedAt.After(lost.StartedAt) {
			// The attempt moved on after the call started: the call belongs to a former commit.
			return store.Call{}, fmt.Errorf("попытка %d на %s: %w", attempt.ID, attempt.SHA, store.ErrNotFound)
		}
	}
	return lost, nil
}

// command is the call of the role in the worktree of the task.
func (d *Dispatcher) command(role, message string, workspace store.Workspace) runner.Command {
	return runner.Command{Role: role, Model: d.config.Model, Timeout: d.config.Timeout,
		Worktree: workspace.Path, Branch: workspace.Branch, Message: message}
}

// setStage moves the attempt to the stage with the HEAD it stands on and the call that caused
// the move, if any.
func (d *Dispatcher) setStage(ctx context.Context, attempt store.Attempt, stage, reason string, call store.Call) (store.Event, error) {
	return d.store.SetStage(ctx, attempt.ID, stage, reason, attempt.SHA, call.ID, call.Role)
}

// savePull stores the pull request of the attempt with the commit the working branch of the
// target project stands on, read as GitHub reports it now.
func (d *Dispatcher) savePull(ctx context.Context, attemptID int64, pull github.PullRequest) error {
	branch, err := d.github.BranchHead(ctx, d.config.Repo, d.config.Base)
	if err != nil {
		return err
	}
	return d.pullSaved(ctx, attemptID, pull, branch)
}

// pullSaved stores the pull request of the attempt with the commit base of the working branch.
func (d *Dispatcher) pullSaved(ctx context.Context, attemptID int64, pull github.PullRequest, base string) error {
	return d.store.SavePullRequest(ctx, store.PullRequest{AttemptID: attemptID, Number: pull.Number, Repo: d.config.Repo,
		HeadBranch: pull.HeadBranch, BaseBranch: pull.BaseBranch, HeadSHA: pull.HeadSHA, BaseSHA: base, URL: pull.URL})
}

// failedChecks names the checks of the observation that completed with a failure: the name,
// the state with the GitHub conclusion and the link to the job.
func failedChecks(ci github.CI) []string {
	var failed []string
	for _, check := range ci.Checks {
		if check.State != github.CIFailure {
			continue
		}
		detail := check.State
		if check.Conclusion != "" && check.Conclusion != check.State {
			detail += " (" + check.Conclusion + ")"
		}
		failed = append(failed, strings.TrimSpace(check.Name+": "+detail+" "+check.URL))
	}
	return failed
}
