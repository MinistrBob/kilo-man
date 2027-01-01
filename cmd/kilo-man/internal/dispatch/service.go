package dispatch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ServiceGitHub is what the service asks of GitHub: everything the dispatcher asks and
// everything the poll of the ready label asks. The adapter of GitHub is a ServiceGitHub.
type ServiceGitHub interface {
	GitHub
	queue.Source
}

// ServiceConfig is how the service leads the tasks of one registered project without a
// command of the operator. The trusted parameters — the repository, the working branch, the
// required checks, the reviewer, the allowed paths, the accepted revision of the spec and the
// flags of the human — come from the policy of the project, and the settings of the application
// — the label, the method of the merge, the pause between the rounds, the directory of the
// worktrees and the model of the roles — from their effective values, read anew before every
// round as change 003 says. The config names what neither file keeps: the parameters of the
// dispatcher, as the command dispatch takes them, and the model the flag of the service named
// for this run while no file names one.
type ServiceConfig struct {
	Project string        // registered project in the form owner/name
	Slots   int           // common limit of simultaneously running agents
	Model   string        // model of the roles while no file names one: the flag --model with no effective value
	Timeout time.Duration // time limit of one call
	Reworks int           // limit of reworks of the task, DefaultReworks when zero

	// RetryPause is how long the steps wait before they repeat an action that failed because
	// GitHub was unavailable, and Lease names the process of the service for the right to the
	// step of every task it leads.
	RetryPause time.Duration
	Lease      StepLease
}

// Service leads the tasks of one registered project from the poll of the label to the confirmed
// result: it issues the ready issues, performs the steps of the dispatcher, admits the pull
// requests and merges them, and reads the answer of the human where the policy waits for one.
// Every action on a task goes through Hold: the service and the commands of the command line
// share the right to the step, so they never act on one attempt at the same time.
type Service struct {
	store    *store.Store
	github   ServiceGitHub
	roles    Roles
	config   ServiceConfig
	project  store.Project
	settings policy.Policy

	// written is the version of the defaults of the installation the service reported last:
	// empty until its first round, so that the first round reports the file as the start does.
	written string
}

// NewService returns the service for the store, the GitHub adapter, the executor of the roles
// and the config. The registered project and its policy are read before the service starts: a
// project that is not registered, or a policy that cannot be read, is the error, and so is a
// project without an effective model while the config names none — until the service of many
// projects (M4-01) a project without a model does not start the service. A project whose policy
// does not turn the leading over to the service (agent.automation off or absent) is no error:
// the service starts and passes the project by in every round. An executor of the roles that
// hands its calls over (Launched) lets the service lead the tasks in parallel; one whose Call
// waits for the end of the call leads them one call at a time.
func NewService(st *store.Store, gh ServiceGitHub, roles Roles, config ServiceConfig) (*Service, error) {
	switch {
	case st == nil || gh == nil || roles == nil:
		return nil, fmt.Errorf("%w: хранилище, GitHub и исполнитель должны быть заданы", ErrInvalid)
	case config.Project == "":
		return nil, fmt.Errorf("%w: ТП службы должен быть назван", ErrInvalid)
	case config.Timeout <= 0:
		return nil, fmt.Errorf("%w: таймаут должен быть положительным, получен %s", ErrInvalid, config.Timeout)
	case config.Slots < 1:
		return nil, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", ErrInvalid, config.Slots)
	case config.Reworks < 0:
		return nil, fmt.Errorf("%w: предел доработок не может быть отрицательным, получен %d", ErrInvalid, config.Reworks)
	case config.RetryPause < 0:
		return nil, fmt.Errorf("%w: пауза повтора не может быть отрицательной, получен %s", ErrInvalid, config.RetryPause)
	case config.Lease.Owner == "" || config.Lease.Term <= 0:
		return nil, fmt.Errorf("%w: служба должна назвать себя владельцем права на шаг и срок права", ErrInvalid)
	}
	ctx := context.Background()
	project, err := st.ProjectByName(ctx, config.Project)
	if err != nil {
		return nil, err
	}
	settings, err := policy.LoadRegistered(st.Path(), project.PolicyPath, project.Name)
	if err != nil {
		return nil, err
	}
	if config.Model == "" {
		if err := settings.WithoutModel(); err != nil {
			return nil, err
		}
	}
	if config.Reworks == 0 {
		config.Reworks = DefaultReworks
	}
	return &Service{store: st, github: gh, roles: roles, config: config, project: project, settings: settings}, nil
}

// model is the model of the roles the service calls them with: the effective value of the
// project as its last reading named it, and while no file names one, the model the flag of the
// service gave for this run.
func (s *Service) model() string {
	if s.settings.Model != "" {
		return s.settings.Model
	}
	return s.config.Model
}

// TaskStep is what one round did with one task: where its attempt stands, or why the round
// performed nothing. Held means another process of the coordinator holds the right to the step;
// Error is the cause of a step that failed and left the attempt where it stood.
type TaskStep struct {
	Task   int64  `json:"task"`
	Stage  string `json:"stage,omitempty"`
	Reason string `json:"reason,omitempty"`
	SHA    string `json:"sha,omitempty"`
	Held   bool   `json:"held"`
	Error  string `json:"error,omitempty"`
}

// RoundReport is the result of one round of the service: what the poll did with the issues of
// the label, why the poll could not ask GitHub, why the round passed the project by, what the
// round did with every task, how long the service waits after it and what it learned about the
// file of the defaults of the installation.
type RoundReport struct {
	Poll      *queue.Report `json:"poll,omitempty"`
	PollError string        `json:"poll_error,omitempty"`
	Skipped   string        `json:"skipped,omitempty"`
	Steps     []TaskStep    `json:"steps"`

	// Pause is how long the service waits after the round: the effective interval of the project
	// as the round knows it — the reading of this round, or the last one that succeeded when the
	// files cannot be read now. It is positive: every reading that gets here was checked.
	Pause time.Duration `json:"pause,omitempty"`

	// Defaults is the line of the journal about the file of the defaults of the installation when
	// this round read another version than the service reported last — the first round, and then
	// a file that changed, appeared or disappeared —; empty while the version stands.
	Defaults string `json:"defaults,omitempty"`
}

// Round polls the label of the project and performs one step under every task that has an
// active attempt — only while the policy of the project turns the leading over to the service
// (agent.automation): the policy is read anew before every round, and a project whose key is off
// or absent is passed by with the cause in the report — nothing is polled, reserved or issued,
// and the commands of the command line work for it as before. The settings of the application
// are read with the policy and act from the same round on: the label of the poll, the method of
// the merge, the directory of the worktrees and the model of the roles are the effective values
// of that reading, and so is the pause the service holds after the round. A policy or a file of
// the defaults that cannot be read keeps the round from acting with its cause, as it keeps
// every new action of the project. The poll asks GitHub outside any transaction of the storage,
// and so does every step: the storage is read and written in short transactions, and the right
// to the step is a record, not an open transaction. A task whose right another process holds is
// left to that process and reported as held. A step that fails names its cause and changes
// nothing: the attempt stands where it stood, and the next round asks again — so a step that
// would call a role while no file names the model is not performed with that cause. With an
// executor of the roles that hands its calls over to the executor of the call — as the runner
// does for the service —, a step that issued a call ends at once while the role works: the
// round goes on to the other tasks and to the next poll, and as many calls work at once as
// there are slots. A later round takes the result of the call up by its record. An executor
// whose Call waits for the end of the call leads the tasks one call at a time. Only a storage
// that cannot be read ends the round with an error.
func (s *Service) Round(ctx context.Context) (RoundReport, error) {
	report := RoundReport{}
	err := s.reload(ctx)
	// The pause stands even when the files cannot be read now: the service keeps the last
	// interval instead of turning rounds without a pause.
	report.Pause = s.settings.Interval
	if err != nil {
		report.PollError = err.Error()
		return report, nil
	}
	if s.settings.DefaultsVersion != s.written {
		report.Defaults = s.settings.DefaultsLine(s.written)
		s.written = s.settings.DefaultsVersion
	}
	if !s.settings.LeadsByItself() {
		report.Skipped = fmt.Sprintf("agent.automation выключен в политике ТП %s: служба задачи этого ТП не ведёт",
			s.config.Project)
		return report, nil
	}
	polled, err := queue.Poll(ctx, s.store, s.github, queue.PollInput{Project: s.config.Project, Slots: s.config.Slots,
		Label: s.settings.Label})
	switch {
	case err != nil:
		// GitHub could not be asked, or the project cannot issue: the tasks already reserved go on.
		report.PollError = err.Error()
	default:
		report.Poll = &polled
	}
	tasks, err := s.store.Tasks(ctx)
	if err != nil {
		return report, err
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		step, err := s.lead(ctx, task)
		if err != nil && !errors.Is(err, ErrStepTaken) && ctx.Err() == nil {
			step.Error = err.Error()
		}
		report.Steps = append(report.Steps, step)
	}
	return report, nil
}

// reload reads the policy of the project anew before a round, together with the file of the
// defaults of the installation as every reader of a policy does: the owner may turn the leading
// of the project off in the file of the policy or change the defaults, and the service acts by
// the new values from the next round on. A file that cannot be read leaves the settings of the
// last reading in place and is the error of the round.
func (s *Service) reload(ctx context.Context) error {
	settings, err := policy.LoadRegistered(s.store.Path(), s.project.PolicyPath, s.project.Name)
	if err != nil {
		return err
	}
	s.settings = settings
	return nil
}

// lead performs one step of the task under the right to it: the dispatcher's step while the
// attempt develops, is reviewed or waits for the human, and the merge step — the admission, the
// request and the checks of the push to the working branch — once the review passed. A task
// without an active attempt, and an attempt that is done, gets no step; an attempt that ended
// without success gets the step that reads whether its task was completed or cancelled outside
// the service meanwhile (closedOutside), and nothing else moves it. A step that follows a step
// of a process that died with its right not freed begins with the check of the dispatcher: what
// the former step left behind — a call, a pull request, a merge request or an answer — is read
// from GitHub before anything is repeated.
func (s *Service) lead(ctx context.Context, task store.Task) (TaskStep, error) {
	attempt, err := s.store.ActiveAttempt(ctx, task.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return TaskStep{Task: task.ID}, nil
	case err != nil:
		return TaskStep{Task: task.ID}, err
	case attempt.Stage == store.StageDone:
		return s.stepOf(task.ID, attempt.Stage, attempt.Reason, attempt.SHA), nil
	}
	result, err := Hold(ctx, s.store, task.ID, s.config.Lease, s.underRight(task))
	if errors.Is(err, ErrStepTaken) {
		return TaskStep{Task: task.ID, Held: true}, err
	}
	return s.stepOf(task.ID, result.Stage, result.Reason, result.SHA), err
}

func (s *Service) stepOf(task int64, stage, reason, sha string) TaskStep {
	return TaskStep{Task: task, Stage: stage, Reason: reason, SHA: sha}
}

// underRight is the step the service performs while it holds the right to the attempt of the
// task. takenOver says the right came from a process whose term ran out: the check of the
// dispatcher runs first, and only then the step.
func (s *Service) underRight(task store.Task) func(context.Context, bool) (Result, error) {
	return func(ctx context.Context, takenOver bool) (Result, error) {
		lead, merger, err := s.dispatchers(ctx, task)
		if err != nil {
			return Result{}, err
		}
		if takenOver {
			if _, err := lead.Recover(ctx, task.ID); err != nil {
				return Result{}, err
			}
		}
		attempt, err := s.store.ActiveAttempt(ctx, task.ID)
		if err != nil {
			return Result{}, err
		}
		if mergeStep(attempt.Stage) {
			return s.merge(ctx, merger, task.ID)
		}
		result, err := lead.Step(ctx, task.ID)
		if err != nil || result.Stage != store.StageReviewed {
			return result, err
		}
		// The review passed in this very step: the admission and the merge follow without waiting
		// for another round.
		return s.merge(ctx, merger, task.ID)
	}
}

// mergeStep reports whether the attempt stands where the merge step acts: the review passed, the
// checks of the push to the working branch are waited for, or the issue is being closed.
func mergeStep(stage string) bool {
	return stage == store.StageReviewed || stage == store.StageTargetCI || stage == store.StageClosing
}

func (s *Service) merge(ctx context.Context, merger *Dispatcher, taskID int64) (Result, error) {
	merged, err := merger.Merge(ctx, taskID)
	return merged.Result, err
}

// dispatchers builds the dispatcher of the steps of the task and the dispatcher of its merge
// steps, as the commands dispatch and merge do, from the policy of the project read before the
// round. The model of the roles and the method of the merge are the effective values of that
// reading, and so is the directory of the worktrees: the worktree and the branch are the task's
// own once the task has them; before the first assignment they are made from the number of the
// issue. Without a model no dispatcher is built: the step is not performed with the cause. The
// rule is one for every stage, the merge steps without a call of a role included: the merge step
// of a service that restarted needs the dispatcher of the steps for the check of the attempt,
// and the service of many projects (M4-01) is where a project without a model gets its own way.
func (s *Service) dispatchers(ctx context.Context, task store.Task) (*Dispatcher, *Dispatcher, error) {
	if s.model() == "" {
		return nil, nil, s.settings.WithoutModel()
	}
	worktree := filepath.Join(s.settings.Worktrees, fmt.Sprintf("issue-%d", task.Number))
	branch := fmt.Sprintf("feature/%d-issue", task.Number)
	if own, err := s.store.Workspace(ctx, task.ID); err == nil {
		worktree, branch = own.Path, own.Branch
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	exception := ExceptionOf(&s.settings)
	base := workingBranch(s.settings.Working)
	lead, err := New(s.store, s.github, s.roles, Config{Repo: s.settings.Repo, Base: base, Worktree: worktree,
		Branch: branch, Spec: specLink(s.settings), Checks: s.settings.Checks, Allowed: s.settings.Paths,
		Reviewer: s.settings.Reviewer, Model: s.model(), Timeout: s.config.Timeout, Reworks: s.config.Reworks,
		Slots: s.config.Slots, RetryPause: s.config.RetryPause, Exception: exception, MergeMethod: s.settings.MergeMethod})
	if err != nil {
		return nil, nil, err
	}
	merger, err := NewMerger(s.store, s.github, MergeConfig{Repo: s.settings.Repo, Base: base, Checks: s.settings.Checks,
		Reviewer: s.settings.Reviewer, Allowed: s.settings.Paths, Method: s.settings.MergeMethod,
		RetryPause: s.config.RetryPause, Exception: exception})
	if err != nil {
		return nil, nil, err
	}
	// The merge step updates the branch of the task through the executor when the working branch
	// moved, by itself under agent.branch_autoupdate or by the answer of the owner.
	merger = merger.WithExecutor(s.roles)
	return lead, merger, nil
}

// workingBranch names the base branch of the pull request for the working branch of the policy:
// the name of the branch without the name of its remote, as origin/develop gives develop.
func workingBranch(base string) string {
	if _, name, found := strings.Cut(base, "/"); found {
		return name
	}
	return base
}

// specLink is the link to the accepted revision of the spec the assignment of the task names:
// the spec of the policy at the commit the owner accepted.
func specLink(settings policy.Policy) string {
	if settings.Spec == nil {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/blob/%s/%s", settings.Repo, settings.Spec.Accepted, settings.Spec.Path)
}

// Serve runs rounds of the service until ctx ends and hands every round to report, with the
// pause of the project between them — the effective interval as the round read it, so that an
// edit of the files changes the pause from the next round on. A round that fails because the
// storage cannot be read ends the service with the cause; a step that fails or a right another
// process holds is part of the report and does not end the service. A service stopped in the
// middle of a round ends with nil: the step it did not finish is read anew by the next holder
// of the right.
func (s *Service) Serve(ctx context.Context, report func(RoundReport, error)) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		round, err := s.Round(ctx)
		if report != nil {
			report(round, err)
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(round.Pause):
		}
	}
}

// ExceptionOf is what the commands of the dispatcher and the service take from the policy of
// the registered project for an exception of the task, for the approvals of the merge and for
// the closing of the issue: the flags human.exception, human.pr, human.protected and
// human.close_issue — off means the coordinator decides by its rule instead of waiting for the
// human —, the changes of the gates the policy lists for the coordinator, the version of the
// policy, the version of the defaults of the installation, the fold of the effective flags of
// the project and who decides for the project. The rule also learns where the effective value of
// each of those flags comes from — the policy, the file of the defaults of the installation or
// the program —, so that a reason names the file the decision was taken by. An installation
// without a policy gets nil: there the attempt goes to the human as in M1, the merge waits for
// no approval, every change of the gates holds the merge and the operator closes the issue.
func ExceptionOf(settings *policy.Policy) *Exception {
	if settings == nil {
		return nil
	}
	rule := &Exception{Human: settings.WaitsForTheHuman(policy.FlagException),
		AutoMerge: !settings.WaitsForTheHuman(policy.FlagPR), AutoGates: !settings.WaitsForTheHuman(policy.FlagProtected),
		AutoClose: !settings.WaitsForTheHuman(policy.FlagCloseIssue), AutoUpdate: settings.UpdatesTheBranch(),
		Gates: settings.Gates, Version: settings.Version, Deciders: *settings,
		DefaultsVersion: settings.DefaultsVersion, FlagsVersion: settings.FlagsVersion(),
		From: map[string]policy.Source{}}
	for _, flag := range []string{ExceptionKind, PRKind, ProtectedKind, CloseKind} {
		rule.From[flag] = settings.Source("human." + flag)
	}
	return rule
}
