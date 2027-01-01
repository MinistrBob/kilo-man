package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// syncWindow is how long an access to GitHub may last before the panel takes the sync for
// interrupted: a coordinator that stopped in the middle of an access completes no mark.
const syncWindow = 2 * time.Minute

// interrupted is the cause of a sync the coordinator began and never completed.
const interrupted = "сверка прервана: координатор не завершил обращение к GitHub"

// planMarker opens the line of the body of an issue that names the milestone the plan of the
// target project published the task for.
const planMarker = "<!-- kilo-man-plan:"

// Queue is the value of the filter by stage for the tasks without an attempt.
const Queue = "queue"

// SortNewest is the order of the list by default: the task that appeared in the database last
// goes first.
const SortNewest = "newest"

// SortNumber is the order of the list by the number of the issue, the smallest first.
const SortNumber = "number"

// Statuses of an attempt the panel shows apart from the stage the dispatcher stores (issue
// #251): the owner reads four outcomes of an ended attempt — done, done by the coordinator,
// without success and cancelled —, and the dispatcher stores three stages for them. The status
// is the key of the label, the tone, the filter and the counters of the navigation; the stage
// stays in the model as the dispatcher stores it.
const (
	// StatusCancelled is an attempt that ended without success because the task was cancelled
	// outside the service: the issue of the task is closed as not planned.
	StatusCancelled = "cancelled"
	// StatusDoneByCoordinator is an attempt that ended done outside the service: the coordinator
	// merged the pull request and closed the issue by hand, and the service completed the
	// attempt by the records of GitHub.
	StatusDoneByCoordinator = "done-by-coordinator"
)

// Sync is what the panel knows about the sync of the coordinator with GitHub.
type Sync struct {
	// Syncing means an access to GitHub is in progress.
	Syncing bool
	// LastOK is the time of the last successful sync, zero when there was none.
	LastOK time.Time
	// Failure is the last sync that failed or was interrupted, nil when the last one succeeded.
	Failure *SyncFailure
	// LastKnown means the stage and the SHA are the last known ones: no sync with GitHub
	// confirmed them since the coordinator started.
	LastKnown bool
}

// SyncFailure is a sync with GitHub that failed or was interrupted: At the time, Cause what
// the coordinator reported.
type SyncFailure struct {
	At    time.Time
	Cause string
}

// Slots is the common limit of simultaneously running agents.
type Slots struct {
	Limit int
	Busy  int
	Free  int
}

// Run is one call of a role: CallID its identifier, TaskID and Number the task and its issue,
// Role developer or reviewer, State active, stopped or unknown, with the start and the end of
// the call, the end zero until the call ends. The output, the session and the mark of the call
// stay in the service storages.
type Run struct {
	CallID     int64
	TaskID     int64
	Number     int
	Title      string
	Role       string
	State      string
	StartedAt  time.Time
	FinishedAt time.Time
}

// Filter is what the list shows: the milestone and the stage, empty for every one, and the
// order of the tasks: SortNumber by the number of the issue, anything else — SortNewest among
// them — by the time the tasks appeared in the database, the newest first.
type Filter struct {
	Milestone string
	Stage     string
	Sort      string
}

// TaskRow is one task of the list: the issue, the milestone the body of the issue names, the
// time the task appeared in the database, the stage with its reason and its SHA, the status of
// the attempt as the owner reads it (Status), the time of the last transition and the pull
// request.
type TaskRow struct {
	TaskID    int64
	Number    int
	Title     string
	URL       string
	Milestone string
	CreatedAt time.Time
	Stage     string
	Status    string
	Reason    string
	SHA       string
	ChangedAt time.Time
	Pull      int
	PullURL   string
}

// StageCount is the counter of one item of the navigation by stage: the stage and the number
// of the tasks that open by the link of the item.
type StageCount struct {
	Stage string
	Count int
}

// Nav is the counters of the items of the navigation panel, counted within the scope of the
// overview — the project of the page or the tasks without a project. Tasks is the number of
// the tasks of the scope. Stages holds one counter for every item of the stage filter, in its
// order: the tasks of the stage that open by the link of the item — in the milestone of the
// filter when it names one, in all the milestones otherwise. A task on a stage no item names
// is in Tasks and in no counter; an item without tasks keeps the zero.
type Nav struct {
	Tasks  int
	Stages []StageCount
}

// Pull is the pull request of the attempt with the HEAD GitHub reported last.
type Pull struct {
	Number     int
	URL        string
	HeadBranch string
	BaseBranch string
	HeadSHA    string
	BaseSHA    string
}

// Check is one required check of an observation with the link to its job, empty when GitHub
// named none.
type Check struct {
	Name  string
	State string
	URL   string
}

// Observation is one saved observation of the required checks of a commit: the event and the
// branch of the workflow runs, the state of the observation and the link to the checks of the
// commit on GitHub.
type Observation struct {
	Event      string
	Branch     string
	SHA        string
	State      string
	ChecksURL  string
	ObservedAt time.Time
	Checks     []Check
}

// Event is one entry of the journal: the stage, the reason, the SHA and the role it belongs
// to; Kind marks the interruption of a call by a restart of the coordinator and its continuation.
type Event struct {
	ID        int64
	Stage     string
	Reason    string
	SHA       string
	Role      string
	Kind      string
	CreatedAt time.Time
}

// Question is the open notice of the attempt: what the owner is asked while the task waits for
// the decision, the decisions the answer may choose, the version of the object the answer has to
// name, the discussion where the owner answers, the version of the policy the wait began under
// and Refusal — why the last reading of the discussion took no answer, empty while the discussion
// holds none.
type Question struct {
	ID            int64
	Kind          string
	Reason        string
	Question      string
	Options       []store.Option
	Version       string
	Discussion    string
	PolicyVersion string
	Refusal       string
	CreatedAt     time.Time
}

// Attempts is the count of the repeats of an action of the attempt that failed because GitHub was
// unavailable: how many are spent of the limit, how many are left, when the next repeat is due
// and what failed last.
type Attempts struct {
	Spent   int
	Repeats int
	Left    int
	DueAt   time.Time
	Cause   string
}

// Resolution is who decided — or is deciding — how the task ends or waits, and where it is
// written. While the attempt waits for the owner, Source names the wait and Link the discussion
// the owner answers in. An attempt that ended without success names the owner and the action in
// the comment Link points to — the refusal to continue the task or the refusal of the approval
// of the merge —, or the coordinator deciding by the flag of the human the reason names —
// human.exception when it names none —, with where the value of the flag comes from: the policy
// of the project or the defaults of the application; then Link is the issue of the task. An
// attempt that ended because the pull request or the issue of the task was closed outside the
// service names that closing, and Link leads to what was closed.
type Resolution struct {
	Source string
	Link   string
}

// Card is one task with its active attempt for the owner. Stage and SHA are last known while
// Sync.LastKnown is set. MergeSHA is the commit GitHub named as the result of the merge, empty
// until the merge is confirmed. Question is the open notice of the wait for the decision, nil
// while the task waits for none. Attempts is the count of the repeats of a failed action, nil
// while none failed; Resolution is the decision over the exception of the task, nil while the
// task has none.
type Card struct {
	Sync       Sync
	TaskID     int64
	Number     int
	Title      string
	URL        string
	Milestone  string
	Stage      string
	Status     string
	Reason     string
	SHA        string
	MergeSHA   string
	BaseBranch string
	Pull       *Pull
	Checks     []Observation
	Events     []Event
	Calls      []Run
	Question   *Question
	Attempts   *Attempts
	Resolution *Resolution
}

// Scope is the tasks a page of the list shows: those of the project registered under the name
// owner/name — Project, found as store.ProjectByName finds it, ignoring the case —, or, when
// Project is empty, the tasks whose repository is not registered: the tasks without a project.
type Scope struct {
	Project string
}

// Project of the tree of the navigation is a registered project as the panel shows it: the
// name owner/name, the identity of its repository in GitHub — the tasks of the project carry
// it — and the number of its tasks. The panel shows a project whatever its policy is; when the
// policy cannot be read by the code of policy — the file is unavailable or invalid, the file of
// the defaults included —, PolicyInvalid is set and the tree marks the name with «политика
// недействительна» (record 006, section 2, point 2): the cause is seen on the settings of the
// project.
type Project struct {
	Name          string
	RepoID        string
	Tasks         int
	PolicyInvalid bool
}

// Tree is what the layout of every page reads about the projects. Projects are the registered
// ones by name, Loose is the number of the tasks without a project — the item «Без проекта»
// stands in the tree while there are any —, and Project is the project of the page: its name as
// the database spells it, empty for the tasks without a project and for a page that shows no
// set of tasks.
type Tree struct {
	Projects []Project
	Loose    int
	Project  string
}

// Overview is the state of one set of tasks for the owner: the tasks, the milestones, the
// counters of the navigation and the current runs are those of the scope alone, while the sync
// and the slots are those of the installation. Milestone is the active one: the milestone of
// the most recently changed task, or the one the filter names.
type Overview struct {
	Sync       Sync
	Milestone  string
	Milestones []string
	Slots      Slots
	Runs       []Run
	Filter     Filter
	Tasks      []TaskRow
	Nav        Nav
}

// Reader reads the stored state of the coordinator for the owner through the source, on
// every request anew. It writes nothing.
type Reader struct {
	source    *Source
	slotLimit int
	now       func() time.Time
	// env is the file of the parameters of the stand the block «Окружение стенда» reads — .env of
	// the directory of Compose: standEnv for the service, another file in the tests.
	env string
	// user is the name of the owner of the login — the flag --user —, the author of the entries of
	// the journal of the changes of the settings the saving writes (record 006, section 5, point 10).
	user string
}

// New returns the reader of the source with the common limit of the slots, the flag --slots of
// the dispatcher, and the name of the owner of the login — the flag --user —, the author of the
// journal of the settings. now is the clock of the reader, time.Now when nil.
func New(source *Source, slotLimit int, now func() time.Time, user string) *Reader {
	if slotLimit < 1 {
		slotLimit = 1
	}
	if now == nil {
		now = time.Now
	}
	return &Reader{source: source, slotLimit: slotLimit, now: now, env: standEnv, user: user}
}

// Overview returns the state of the scope for the owner — the sync with GitHub, the active
// milestone, the slots, the current runs and the tasks the filter selects — together with the
// tree of the navigation, everything read through one connection for reading only. The tasks
// go in the order the filter names: by the time of appearance, the newest first, unless it asks
// for the number of the issue. A project that is not registered is store.ErrNotFound.
func (r *Reader) Overview(ctx context.Context, scope Scope, filter Filter) (Overview, Tree, error) {
	var overview Overview
	var tree Tree
	err := r.source.read(func(st *store.Store) (err error) {
		overview, tree, err = r.overview(ctx, st, scope, filter)
		return err
	})
	return overview, tree, err
}

// Tree returns the tree of the navigation alone, for the pages that show no set of tasks:
// where the former address of the list leads, the page that says no project is registered and
// the stub of the new project. The projects are marked by their policies as in Overview.
func (r *Reader) Tree(ctx context.Context) (Tree, error) {
	var tree Tree
	err := r.source.read(func(st *store.Store) (err error) {
		var projects []store.Project
		var tasks []store.Task
		if projects, tasks, err = registered(ctx, st); err != nil {
			return err
		}
		tree = countOf(projects, tasks)
		markPolicies(st.Path(), projects, &tree)
		return nil
	})
	return tree, err
}

func (r *Reader) overview(ctx context.Context, st *store.Store, scope Scope, filter Filter) (Overview, Tree, error) {
	projects, tasks, err := registered(ctx, st)
	if err != nil {
		return Overview{}, Tree{}, err
	}
	tree := countOf(projects, tasks)
	markPolicies(st.Path(), projects, &tree)
	// The tasks of the page are those of the repository of its project, or — for the tasks
	// without a project — those of a repository no registered project names.
	var repo string
	if scope.Project != "" {
		project, err := st.ProjectByName(ctx, scope.Project)
		if err != nil {
			return Overview{}, Tree{}, err
		}
		repo, tree.Project = project.RepoID, project.Name
	}
	inScope := func(task store.Task) bool {
		if repo != "" {
			return task.RepoID == repo
		}
		_, ofProject := tree.indexOf(task.RepoID)
		return !ofProject
	}
	overview := Overview{Filter: filter, Slots: Slots{Limit: r.slotLimit}, Milestones: []string{},
		Runs: []Run{}, Tasks: []TaskRow{}, Nav: Nav{Stages: []StageCount{}}}
	for _, stage := range stages {
		overview.Nav.Stages = append(overview.Nav.Stages, StageCount{Stage: stage})
	}
	if overview.Sync, err = r.sync(ctx, st); err != nil {
		return Overview{}, Tree{}, err
	}
	slots, err := st.Slots(ctx)
	if err != nil {
		return Overview{}, Tree{}, err
	}
	overview.Slots.Busy = len(slots)
	if free := r.slotLimit - len(slots); free > 0 {
		overview.Slots.Free = free
	}
	var newest time.Time
	for _, task := range tasks {
		if !inScope(task) {
			continue
		}
		where, err := r.progress(ctx, st, task.ID)
		if err != nil {
			return Overview{}, Tree{}, err
		}
		row := TaskRow{TaskID: task.ID, Number: task.Number, Title: task.Title, URL: task.URL,
			Milestone: milestoneOf(task.Body), CreatedAt: task.CreatedAt, Stage: where.stage,
			Status:    where.status,
			Reason:    where.reason, SHA: where.sha, ChangedAt: where.changed, Pull: where.pull, PullURL: where.pullURL}
		if row.Milestone != "" && !contains(overview.Milestones, row.Milestone) {
			overview.Milestones = append(overview.Milestones, row.Milestone)
			if newest.IsZero() || row.ChangedAt.After(newest) {
				overview.Milestone, newest = row.Milestone, row.ChangedAt
			}
		}
		// The counters of the navigation come from the same rows as the list: every task of the
		// scope is in the number of «Задачи», and a task is in the counter of an item of a
		// stage when the link of the item opens the list with it.
		overview.Nav.Tasks++
		for i, stage := range stages {
			if matches(Filter{Milestone: filter.Milestone, Stage: stage}, row) {
				overview.Nav.Stages[i].Count++
			}
		}
		if matches(filter, row) {
			overview.Tasks = append(overview.Tasks, row)
		}
	}
	// The counters and the active milestone are counted over the rows as the database gives
	// them; the order of the list is set afterwards, over the rows the filter let through.
	orderTasks(filter.Sort, overview.Tasks)
	if filter.Milestone != "" {
		overview.Milestone = filter.Milestone
	}
	calls, err := st.ActiveCalls(ctx)
	if err != nil {
		return Overview{}, Tree{}, err
	}
	for _, call := range calls {
		task, err := r.taskOfCall(ctx, st, call)
		if err != nil {
			return Overview{}, Tree{}, err
		}
		if !inScope(task) {
			continue
		}
		overview.Runs = append(overview.Runs, runOf(call, task))
	}
	return overview, tree, nil
}

// registered reads the registered projects and every task of the database: the panel counts
// the tree of the navigation over them without a new query of the store.
func registered(ctx context.Context, st *store.Store) ([]store.Project, []store.Task, error) {
	projects, err := st.Projects(ctx)
	if err != nil {
		return nil, nil, err
	}
	tasks, err := st.Tasks(ctx)
	if err != nil {
		return nil, nil, err
	}
	return projects, tasks, nil
}

// countOf builds the tree over the registered projects — by name, as the store gives them — and
// the tasks: the tasks of a project are those of its repository, the tasks without a project —
// those of a repository no project names.
func countOf(projects []store.Project, tasks []store.Task) Tree {
	tree := Tree{Projects: []Project{}}
	for _, project := range projects {
		tree.Projects = append(tree.Projects, Project{Name: project.Name, RepoID: project.RepoID})
	}
	for _, task := range tasks {
		if at, ok := tree.indexOf(task.RepoID); ok {
			tree.Projects[at].Tasks++
		} else {
			tree.Loose++
		}
	}
	return tree
}

// indexOf returns the position of the project registered under the repository in Projects, and
// whether there is one.
func (t Tree) indexOf(repoID string) (int, bool) {
	for i, project := range t.Projects {
		if project.RepoID == repoID {
			return i, true
		}
	}
	return 0, false
}

// markPolicies sets PolicyInvalid on the projects of the tree whose policy cannot be read by the
// code of policy — LoadRegistered, as the service reads it before every round: the file is
// unavailable or invalid, the file of the defaults included, or it names another project —.
// The panel reads the files of the policies without an access to the clone of the project and
// to GitHub (record 006, section 2, point 2); a project whose policy cannot be read is shown
// all the same — its tasks are read from the database —, only marked. The projects of the tree
// stand in the order of the registered ones, as countOf builds them.
func markPolicies(db string, projects []store.Project, tree *Tree) {
	for i := range tree.Projects {
		_, err := policy.LoadRegistered(db, projects[i].PolicyPath, projects[i].Name)
		tree.Projects[i].PolicyInvalid = err != nil
	}
}

// first returns the scope the former address of the list leads to: the first project by name,
// or the tasks without a project when there are any and no project is registered. ok is false
// when there is neither.
func (t Tree) first() (scope Scope, ok bool) {
	if len(t.Projects) > 0 {
		return Scope{Project: t.Projects[0].Name}, true
	}
	if t.Loose > 0 {
		return Scope{}, true
	}
	return Scope{}, false
}

// orderTasks puts the rows of the list in the order the filter asks for: by the number of the
// issue when it is SortNumber, by the time of appearance otherwise — the newest first. Every
// order is complete: the number of the issue and the identifier of the task break the ties, so
// the order does not depend on the one the rows came from the database in.
func orderTasks(sort string, rows []TaskRow) {
	if sort == SortNumber {
		slices.SortFunc(rows, func(a, b TaskRow) int {
			if by := cmp.Compare(a.Number, b.Number); by != 0 {
				return by
			}
			return cmp.Compare(a.TaskID, b.TaskID)
		})
		return
	}
	slices.SortFunc(rows, func(a, b TaskRow) int {
		if by := b.CreatedAt.Compare(a.CreatedAt); by != 0 {
			return by
		}
		if by := cmp.Compare(b.Number, a.Number); by != 0 {
			return by
		}
		return cmp.Compare(b.TaskID, a.TaskID)
	})
}

// Card returns the task with its active attempt for the owner, or store.ErrNotFound. A task
// without an attempt has the queue for its stage and nothing else.
func (r *Reader) Card(ctx context.Context, taskID int64) (Card, error) {
	var card Card
	err := r.source.read(func(st *store.Store) (err error) {
		task, err := st.TaskByID(ctx, taskID)
		if err != nil {
			return err
		}
		card, err = r.card(ctx, st, task)
		return err
	})
	return card, err
}

func (r *Reader) card(ctx context.Context, st *store.Store, task store.Task) (Card, error) {
	card := Card{TaskID: task.ID, Number: task.Number, Title: task.Title, URL: task.URL,
		Milestone: milestoneOf(task.Body), Checks: []Observation{}, Events: []Event{}, Calls: []Run{}}
	var err error
	if card.Sync, err = r.sync(ctx, st); err != nil {
		return Card{}, err
	}
	attempt, err := st.ActiveAttempt(ctx, task.ID)
	if errors.Is(err, store.ErrNotFound) {
		return card, nil
	}
	if err != nil {
		return Card{}, err
	}
	card.Stage, card.Reason, card.SHA, card.MergeSHA = attempt.Stage, attempt.Reason, attempt.SHA, attempt.MergeSHA
	card.Status = statusOf(attempt.Stage, attempt.Reason)
	saved, err := st.PullRequest(ctx, attempt.ID)
	if err == nil {
		card.Pull = &Pull{Number: saved.Number, URL: saved.URL, HeadBranch: saved.HeadBranch,
			BaseBranch: saved.BaseBranch, HeadSHA: saved.HeadSHA, BaseSHA: saved.BaseSHA}
		card.BaseBranch = saved.BaseBranch
	} else if !errors.Is(err, store.ErrNotFound) {
		return Card{}, err
	}
	checks, err := st.Checks(ctx, attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Card{}, err
	}
	for _, check := range checks {
		card.Checks = append(card.Checks, observation(check, task.URL))
	}
	events, err := st.Events(ctx, attempt.ID)
	if err == nil {
		for _, event := range events {
			card.Events = append(card.Events, Event{ID: event.ID, Stage: event.Stage, Reason: event.Reason,
				SHA: event.SHA, Role: event.Role, Kind: event.Kind, CreatedAt: event.CreatedAt})
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return Card{}, err
	}
	calls, err := st.AttemptCalls(ctx, attempt.ID)
	if err != nil {
		return Card{}, err
	}
	for _, call := range calls {
		card.Calls = append(card.Calls, runOf(call, task))
	}
	// The task that waits for the decision of the owner shows what it is asked and where to
	// answer: the open notice of the attempt, the latest one when there are several.
	open, err := st.AttemptNotices(ctx, attempt.ID, store.NoticeOpen)
	if err != nil {
		return Card{}, err
	}
	if len(open) > 0 {
		notice := open[len(open)-1]
		card.Question = &Question{ID: notice.ID, Kind: notice.Kind, Reason: notice.Reason, Question: notice.Question,
			Options: notice.Options, Version: notice.Version, Discussion: notice.Discussion,
			PolicyVersion: notice.PolicyVersion, Refusal: notice.Refusal, CreatedAt: notice.CreatedAt}
	}
	if card.Resolution, err = r.resolution(ctx, st, attempt, task.URL, saved.URL, card.Question); err != nil {
		return Card{}, err
	}
	// The repeats of an action that failed because GitHub was unavailable are counted until an
	// action succeeds, or left at the limit for an attempt that ended without success.
	retry, err := st.Retry(ctx, attempt.ID)
	switch {
	case err == nil:
		card.Attempts = &Attempts{Spent: retry.Spent, Repeats: retry.Repeats, Left: retry.Repeats - retry.Spent,
			DueAt: retry.DueAt, Cause: retry.Cause}
	case !errors.Is(err, store.ErrNotFound):
		return Card{}, err
	}
	return card, nil
}

// resolution names the decision over how the task ended or waits. An attempt that waits for the
// owner shows the wait and the discussion. An attempt that ended without success shows the owner
// and the action when a decision of the owner stands — the latest notice of the exception, or
// the latest notice of an approval of the merge the owner refused; an approval of the merge
// alone ended nothing — with a decision that was not taken back —, and the coordinator by the
// flag of the human otherwise, with the file the value of the flag comes from: no notice was
// ever made, or the wait ended without a decision. An attempt the dispatcher ended because the
// pull request or the issue of the task was closed outside the service shows that closing: no
// notice and no flag stands behind it, and the lead of the reason says which of the two was
// closed. pullURL is the link of the pull request of the attempt, empty when it has none. Any
// other attempt has none.
func (r *Reader) resolution(ctx context.Context, st *store.Store, attempt store.Attempt, issueURL, pullURL string,
	question *Question) (*Resolution, error) {
	if question != nil {
		return &Resolution{Source: fmt.Sprintf("ожидание решения владельца: обращение #%d, политика %s",
			question.ID, question.PolicyVersion), Link: question.Discussion}, nil
	}
	if attempt.Stage != store.StageUnsuccessful {
		return nil, nil
	}
	switch {
	case strings.HasPrefix(attempt.Reason, dispatch.TaskCancelled+":"):
		return &Resolution{Source: "задача отменена — issue закрыта как отменённая (not planned) вне службы; попытку завершил КМ",
			Link: issueURL}, nil
	case strings.HasPrefix(attempt.Reason, dispatch.PullClosedOutside+":"):
		return &Resolution{Source: "PR задачи закрыт вне службы без вливания — попытку завершил КМ", Link: pullURL}, nil
	case strings.HasPrefix(attempt.Reason, dispatch.IssueClosedOutside+":"):
		return &Resolution{Source: "issue задачи закрыта вне службы без результата — попытку завершил КМ",
			Link: issueURL}, nil
	}
	notices, err := st.AttemptNotices(ctx, attempt.ID, "")
	if err != nil {
		return nil, err
	}
	for i := len(notices) - 1; i >= 0; i-- {
		kind := notices[i].Kind
		if kind != dispatch.ExceptionKind && kind != dispatch.PRKind && kind != dispatch.ProtectedKind &&
			kind != dispatch.BaseMovedKind && kind != dispatch.CriteriaEditedKind {
			continue
		}
		decision, err := st.Decision(ctx, notices[i].ID)
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			return nil, err
		}
		if decision.RevokedAt.IsZero() {
			if kind != dispatch.ExceptionKind && decision.Action != "reject" {
				continue
			}
			return &Resolution{Source: fmt.Sprintf("решение владельца %s: %s", decision.Author, decision.Action),
				Link: decision.CommentURL}, nil
		}
		break
	}
	flag, from := decidedBy(attempt.Reason)
	return &Resolution{Source: "решение КМ по правилу human." + flag + " = false " + from, Link: issueURL}, nil
}

// Sources of a decision of the coordinator as the card names them: the policy of the project or
// the file of the defaults of the installation — the panel reads it out of the text of the reason
// and does not read the file of the defaults itself.
const (
	ofThePolicy   = "политики ТП"
	ofTheDefaults = "умолчаний приложения"
)

// decidedBy names the flag of the human the coordinator decided by, as the reason of the attempt
// names it after the lead the dispatcher writes, and where the effective value of the flag comes
// from: the file of the defaults of the installation when the reason names it so, the policy of
// the project otherwise. The flag is the exception when the reason names none.
func decidedBy(reason string) (flag, from string) {
	_, rest, found := strings.Cut(reason, dispatch.CoordinatorDecision)
	if !found {
		return dispatch.ExceptionKind, ofThePolicy
	}
	flag, tail, off := strings.Cut(rest, " = false")
	if !off || flag == "" {
		return dispatch.ExceptionKind, ofThePolicy
	}
	if strings.HasPrefix(tail, " (умолчания ") {
		return flag, ofTheDefaults
	}
	return flag, ofThePolicy
}

// sync returns what the store knows about the sync with GitHub. An access that began and was
// not completed counts as in progress within syncWindow and as interrupted after it. The stage
// and the SHA are the last known ones while a sync is in progress, after a failure, before the
// first successful sync and until the first successful sync after a start of the coordinator.
func (r *Reader) sync(ctx context.Context, st *store.Store) (Sync, error) {
	marks, err := st.Freshness(ctx)
	if err != nil {
		return Sync{}, err
	}
	sync := Sync{LastOK: marks.LastOK}
	switch {
	case marks.SyncStarted.IsZero():
	case r.now().Sub(marks.SyncStarted) <= syncWindow:
		sync.Syncing = true
	default:
		sync.Failure = &SyncFailure{At: marks.SyncStarted, Cause: interrupted}
	}
	if sync.Failure == nil && !marks.FailedAt.IsZero() {
		sync.Failure = &SyncFailure{At: marks.FailedAt, Cause: marks.Failure}
	}
	sync.LastKnown = sync.Syncing || sync.Failure != nil || sync.LastOK.IsZero() ||
		sync.LastOK.Before(marks.Started)
	return sync, nil
}

// progress is where a task stands apart from its identity: the time of its last transition,
// the stage with its reason, the checked SHA and its pull request.
type progress struct {
	changed time.Time
	stage   string
	status  string
	reason  string
	sha     string
	pull    int
	pullURL string
}

// progress returns where the task stands, zero values for a task without an attempt.
func (r *Reader) progress(ctx context.Context, st *store.Store, taskID int64) (progress, error) {
	attempt, err := st.ActiveAttempt(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return progress{}, nil
	}
	if err != nil {
		return progress{}, err
	}
	where := progress{changed: attempt.CreatedAt, stage: attempt.Stage, status: statusOf(attempt.Stage, attempt.Reason),
		reason: attempt.Reason, sha: attempt.SHA}
	if events, err := st.Events(ctx, attempt.ID); err == nil && len(events) > 0 {
		where.changed = events[len(events)-1].CreatedAt
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return progress{}, err
	}
	if pull, err := st.PullRequest(ctx, attempt.ID); err == nil {
		where.pull, where.pullURL = pull.Number, pull.URL
	} else if !errors.Is(err, store.ErrNotFound) {
		return progress{}, err
	}
	return where, nil
}

// taskOfCall returns the task the call was made for, through its attempt: the overview keeps
// the call when the task is in its scope.
func (r *Reader) taskOfCall(ctx context.Context, st *store.Store, call store.Call) (store.Task, error) {
	attempt, err := st.Attempt(ctx, call.AttemptID)
	if err != nil {
		return store.Task{}, err
	}
	return st.TaskByID(ctx, attempt.TaskID)
}

// runOf returns the call with the task it was made for.
func runOf(call store.Call, task store.Task) Run {
	return Run{CallID: call.ID, TaskID: task.ID, Number: task.Number, Title: task.Title, Role: call.Role,
		State: call.State, StartedAt: call.StartedAt, FinishedAt: call.FinishedAt}
}

// observation turns the saved observation into what the owner sees: the checks with the links
// to their jobs and the link to the checks of the commit on GitHub.
func observation(check store.Check, issueURL string) Observation {
	seen := Observation{Event: check.Event, Branch: check.Branch, SHA: check.SHA, State: check.State,
		ChecksURL: checksURL(issueURL, check.SHA), ObservedAt: check.ObservedAt, Checks: []Check{}}
	var details []github.Check
	if json.Unmarshal([]byte(check.Detail), &details) != nil {
		return seen
	}
	for _, detail := range details {
		seen.Checks = append(seen.Checks, Check{Name: detail.Name, State: detail.State, URL: detail.URL})
	}
	return seen
}

// checksURL returns the link to the checks of the commit on GitHub, derived from the link to
// the issue of the task; empty when the issue names no repository or the commit is empty.
func checksURL(issueURL, sha string) string {
	base, _, found := strings.Cut(issueURL, "/issues/")
	if !found || sha == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/commit/" + sha + "/checks"
}

// milestoneOf returns the milestone the body of the issue names, empty when it names none.
func milestoneOf(body string) string {
	_, rest, found := strings.Cut(body, planMarker)
	if !found {
		return ""
	}
	name, _, _ := strings.Cut(rest, "-->")
	return strings.TrimSpace(name)
}

// matches reports whether the task passes the filter: the milestone as the body of its issue
// names it, the stage as the status of the attempt — the stage the dispatcher stores, or the
// status of an attempt the panel shows apart from it —, Queue for a task without an attempt.
func matches(filter Filter, row TaskRow) bool {
	stage := filter.Stage
	if stage == Queue {
		stage = ""
	}
	return (filter.Milestone == "" || filter.Milestone == row.Milestone) &&
		(filter.Stage == "" || stage == row.Status)
}

// statusOf returns the status of an attempt as the owner reads it: the stage the dispatcher
// stores, apart from an attempt cancelled outside the service and one the service completed by
// the records of GitHub after the coordinator finished the task by hand — the panel reads
// both by the lead of the reason (dispatch.TaskCancelled, dispatch.CompletedByCoordinator).
func statusOf(stage, reason string) string {
	switch {
	case stage == store.StageUnsuccessful && strings.HasPrefix(reason, dispatch.TaskCancelled+":"):
		return StatusCancelled
	case stage == store.StageDone && strings.HasPrefix(reason, dispatch.CompletedByCoordinator+":"):
		return StatusDoneByCoordinator
	}
	return stage
}

// contains reports whether the list holds the value.
func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// StageLabel names the stage of the attempt for the owner, and the status of an attempt the
// panel shows apart from its stage: cancelled, or completed by the coordinator outside the
// service. The empty stage is the queue: a task without an attempt. A stage the panel does not
// know is named as it is stored.
func StageLabel(stage string) string {
	switch stage {
	case "":
		return "Очередь"
	case store.StageDeveloping:
		return "Выполнение"
	case store.StageWaitingPR:
		return "Ожидание PR"
	case store.StageWaitingPRCI:
		return "Ожидание CI в PR"
	case store.StageWaitingReview:
		return "Ожидание ревью"
	case store.StageReviewing:
		return "На ревью"
	case store.StageRework:
		return "Доработка"
	case store.StageReviewed:
		return "Ревью пройдено, ожидание мержа"
	case store.StageNeedsHuman:
		return "Ожидание решения владельца"
	case store.StageTargetCI:
		return "Ожидание CI в целевой ветке"
	case store.StageClosing:
		return "Ожидание закрытия issue"
	case store.StageUnsuccessful:
		return "Завершена без успеха"
	case StatusCancelled:
		return "Отменена"
	case store.StageDone:
		return "Завершено"
	case StatusDoneByCoordinator:
		return "Завершено координатором"
	}
	return stage
}

// KindLabel names the kind of an entry of the journal: the interruption of a call by a restart
// of the coordinator, the continuation of such a call, or the decision of the owner that lets
// the work of the attempt go on. A common transition names none.
func KindLabel(kind string) string {
	switch kind {
	case store.EventInterrupt:
		return "прерывание"
	case store.EventResume:
		return "продолжение"
	case store.EventDecision:
		return "решение владельца"
	}
	return ""
}

// StateLabel names the state of an observation of the required checks.
func StateLabel(state string) string {
	switch state {
	case github.CISuccess:
		return "успешен"
	case github.CIPending:
		return "идёт или не запущен"
	case github.CIFailure:
		return "не прошёл"
	}
	return state
}

// CallStateLabel names the state of the process of a call.
func CallStateLabel(state string) string {
	switch state {
	case store.CallActive:
		return "работает"
	case store.CallStopped:
		return "остановлен"
	case store.CallUnknown:
		return "состояние неизвестно"
	}
	return state
}
