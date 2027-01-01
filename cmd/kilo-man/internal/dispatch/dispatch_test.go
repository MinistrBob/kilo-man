package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

const (
	repo     = "example/tp"
	base     = "develop"
	branch   = "feature/11-rework-same-pr"
	headA    = "aaaa000000000000000000000000000000000000"
	headB    = "bbbb000000000000000000000000000000000000"
	reviewer = "reviewer-bot"
	spec     = "https://github.com/example/tp/blob/644fba9/docs/spec.md"
	prURL    = "https://github.com/example/tp/pull/7"
	commentA = prURL + "#issuecomment-21"
	jobURL   = "https://github.com/example/tp/actions/runs/1/job/2"
)

const issueBody = "## Критерии приёмки\n\n- [ ] КМ сохраняет замечание и выдаёт доработку в прежней ветке и PR."

// baseHead is the commit the working branch stood on when the pull request was observed.
const baseHead = "cccc000000000000000000000000000000000000"

// fakeGitHub answers the dispatcher from memory. trace collects the order of the requests of
// one check next to the checks of the executor.
type fakeGitHub struct {
	pull      github.PullRequest
	ci        map[string]github.CI // by commit; a commit without an entry passed every check
	keys      []github.CIKey
	ciErr     error
	pullErr   error
	headErr   error
	labeled   []int
	labels    []string
	labelErr  error
	unlabeled []int
	removed   []string
	removeErr error
	trace     *[]string
	merges    []mergeAsk
	mergeSHA  string
	mergeErr  error
	files     []string
	renamed   []github.File
	filesErr  error
	issue     github.Issue
	issueErr  error
	// compared is what Compare answers of the working branch and the commit of the merge it is
	// compared with — the branch is that commit when none is set —; compareErr refuses the
	// comparison, and compares collects the ones asked for as "<repo> <base>...<head>".
	compared   github.Comparison
	compareErr error
	compares   []string
	// branch is the commit of the working branch as GitHub reports it now.
	branch     string
	branchErr  error
	branchRead []string
	// required are the checks every request of the CI asked for, in the order of the requests;
	// ciReads counts the requests, the refused ones included.
	required [][]github.Required
	ciReads  int
	// discussion is the discussion of the issue of the task for the wait for a human decision;
	// commentsErr refuses its reading, and issueLabels are the labels of the issue. commentReads
	// counts the readings.
	discussion     []github.Comment
	commentsErr    error
	commentReads   int
	issueLabels    []string
	issueLabelsErr error
	// events is the history of the issue of the task and commits the messages of the commits of
	// the pull request; closes are the requests to close the issue of the task, and closeErr
	// refuses them — of the kind ErrCloseUnknown it stands for a lost answer, and the issue is
	// closed all the same. issueReads counts the readings of the issue.
	events     []github.Event
	commits    []string
	closes     []closeAsk
	closeErr   error
	issueReads int
	// closeUnreached makes the request of the closing fail before GitHub gets it: the answer is
	// unknown and the issue stays open.
	closeUnreached bool
}

// Comments answers the discussion of the issue of the task.
func (f *fakeGitHub) Comments(context.Context, string, int) ([]github.Comment, error) {
	f.commentReads++
	if f.commentsErr != nil {
		return nil, f.commentsErr
	}
	return f.discussion, nil
}

// IssueLabels answers the labels of the issue of the task.
func (f *fakeGitHub) IssueLabels(context.Context, string, int) ([]string, error) {
	return f.issueLabels, f.issueLabelsErr
}

func (f *fakeGitHub) PullRequest(ctx context.Context, repo string, number int) (github.PullRequest, error) {
	if f.trace != nil {
		*f.trace = append(*f.trace, "github: pull request")
	}
	if f.pullErr != nil {
		return github.PullRequest{}, f.pullErr
	}
	return f.pull, nil
}

func (f *fakeGitHub) PullRequestByHead(ctx context.Context, repo, head, base string) (github.PullRequest, error) {
	if f.headErr != nil {
		return github.PullRequest{}, f.headErr
	}
	if f.pull.HeadBranch == "" {
		return github.PullRequest{}, fmt.Errorf("%w", github.ErrNotFound)
	}
	return f.pull, nil
}

// PullRequestState and IssueState answer the state of the pull request and of the issue of the
// task by their numbers, as GitHub does, and ErrNotFound for any other number: the fake knows
// one task. A reading is not traced: the dispatcher asks for the state before every step.
func (f *fakeGitHub) PullRequestState(_ context.Context, _ string, number int) (github.PullRequest, error) {
	if f.pullErr != nil {
		return github.PullRequest{}, f.pullErr
	}
	if f.pull.Number != number {
		return github.PullRequest{}, fmt.Errorf("%w", github.ErrNotFound)
	}
	return f.pull, nil
}

func (f *fakeGitHub) IssueState(_ context.Context, _ string, number int) (github.Issue, error) {
	if f.issueErr != nil {
		return github.Issue{}, f.issueErr
	}
	if f.issue.Number != number {
		return github.Issue{}, fmt.Errorf("%w", github.ErrNotFound)
	}
	return f.issue, nil
}

// Compare answers how the working branch stands towards the commit it is compared with: the
// comparison the test set, or the branch being that commit when none was set. compares collects
// the comparisons asked for, and compareErr refuses them.
func (f *fakeGitHub) Compare(_ context.Context, repo, base, head string) (github.Comparison, error) {
	f.compares = append(f.compares, repo+" "+base+"..."+head)
	if f.compareErr != nil {
		return github.Comparison{}, f.compareErr
	}
	if f.compared.Status == "" {
		return github.Comparison{Status: github.CompareIdentical, Commits: []github.Commit{}}, nil
	}
	return f.compared, nil
}

// PullRequestFiles answers the changed files: files by their paths, then the files the pull
// request renames (renamed) with their former paths.
func (f *fakeGitHub) PullRequestFiles(ctx context.Context, repo string, number int) ([]github.File, error) {
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	files := make([]github.File, 0, len(f.files)+len(f.renamed))
	for _, path := range f.files {
		files = append(files, github.File{Path: path})
	}
	return append(files, f.renamed...), nil
}

func (f *fakeGitHub) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	f.branchRead = append(f.branchRead, repo+" "+branch)
	if f.branchErr != nil {
		return "", f.branchErr
	}
	return f.branch, nil
}

func (f *fakeGitHub) Issue(ctx context.Context, repo string, number int) (github.Issue, error) {
	f.issueReads++
	if f.issueErr != nil {
		return github.Issue{}, f.issueErr
	}
	return f.issue, nil
}

// IssueEvents answers the history of the issue of the task.
func (f *fakeGitHub) IssueEvents(context.Context, string, int) ([]github.Event, error) {
	return f.events, nil
}

// PullRequestCommits answers the messages of the commits of the pull request.
func (f *fakeGitHub) PullRequestCommits(context.Context, string, int) ([]string, error) {
	return f.commits, nil
}

// CloseIssue records the request and closes the issue of the task as GitHub does — the state
// closed as completed and the event of the closing in the history of the issue —, unless
// closeErr refuses it; a closeErr of the kind ErrCloseUnknown stands for a lost answer, and the
// issue is closed all the same — unless closeUnreached says the request never reached GitHub.
func (f *fakeGitHub) CloseIssue(ctx context.Context, repo string, number int) error {
	if f.trace != nil {
		*f.trace = append(*f.trace, "github: close issue")
	}
	f.closes = append(f.closes, closeAsk{repo: repo, number: number})
	if lost := errors.Is(f.closeErr, github.ErrCloseUnknown); f.closeErr != nil && !lost {
		return f.closeErr
	}
	if !f.closeUnreached {
		f.closed(coordinator, github.IssueCompleted, time.Now())
	}
	return f.closeErr
}

func (f *fakeGitHub) RequiredChecks(ctx context.Context, key github.CIKey, required []github.Required) (github.CI, error) {
	f.keys = append(f.keys, key)
	f.required = append(f.required, required)
	f.ciReads++
	if f.ciErr != nil {
		return github.CI{}, f.ciErr
	}
	ci, ok := f.ci[key.SHA]
	if !ok {
		ci = github.CI{State: github.CISuccess}
		for _, check := range required {
			ci.Checks = append(ci.Checks, github.Check{Source: check.Source, Name: check.Name, State: github.CISuccess,
				Status: "completed", Conclusion: "success"})
		}
	}
	ci.Key = key
	return ci, nil
}

func (f *fakeGitHub) AddLabels(ctx context.Context, repo string, issue int, labels []string) error {
	if f.labelErr != nil {
		return f.labelErr
	}
	f.labeled = append(f.labeled, issue)
	f.labels = append(f.labels, labels...)
	return nil
}

func (f *fakeGitHub) RemoveLabels(ctx context.Context, repo string, issue int, labels []string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.unlabeled = append(f.unlabeled, issue)
	f.removed = append(f.removed, labels...)
	for i, label := range f.labels {
		if len(labels) > 0 && label == labels[0] {
			f.labels = append(f.labels[:i], f.labels[i+1:]...)
			break
		}
	}
	return nil
}

// Merge records the request and answers with the commit of the merge, or with mergeErr.
func (f *fakeGitHub) Merge(ctx context.Context, repo string, number int, expectedHead, method string) (string, error) {
	if f.trace != nil {
		*f.trace = append(*f.trace, "github: merge")
	}
	f.merges = append(f.merges, mergeAsk{repo: repo, number: number, head: expectedHead, method: method})
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	if f.mergeSHA == "" {
		f.mergeSHA = mergeM
	}
	return f.mergeSHA, nil
}

// fakeRoles records the commands of the dispatcher and creates the calls in the store as the
// executor does. Recheck confirms the stop of the call, or refuses it with recheckErr.
type fakeRoles struct {
	st         *store.Store
	dir        string
	trace      *[]string
	assigned   []string
	assignErr  error
	commands   []runner.Command
	calls      []store.Call
	rechecks   []int64
	recheckErr error
	// recheckOther makes the check name another call; recheckSilent confirms the stop without
	// keeping it in the store.
	recheckOther  int64
	recheckSilent bool
	refuse        error
	unknown       bool
	nextOutput    string
	afterCall     func(call store.Call)
	// updates collects the updates of the branch of the task the dispatcher asked for, as
	// "<branch>&lt;-<base>"; updateErr refuses one; afterUpdate answers the commit the branch
	// stands on after it, as the push left it.
	updates     []string
	updateErr   error
	afterUpdate func() string
	// failed ends the next call stopped with this error; bare also takes its session away, as a
	// failure before the role started does; posted hands the call to its executor first, as the
	// run in the container mode does once the executor takes the call; lost leaves that executor
	// without a report of the end, as after it lost the call or vanished.
	failed string
	bare   bool
	posted bool
	lost   bool
	// changes is what the question of the local diff answers for the worktree of the task;
	// changesErr refuses it. asked collects the worktrees the question was about.
	changes    runner.Changes
	changesErr error
	asked      []string

	// handed makes Call hand the call over to the executor of the call, as the runner does for
	// the service: the call comes back active and goes on until end ends it; handedCalls keeps
	// the calls handed over, as the runner keeps them for Launched.
	handed      bool
	handedCalls map[int64]bool
}

func (f *fakeRoles) Assign(ctx context.Context, taskID int64, path, branch string) (store.Workspace, error) {
	if f.assignErr != nil {
		return store.Workspace{}, f.assignErr
	}
	f.assigned = append(f.assigned, path+" на "+branch)
	if saved, err := f.st.Workspace(ctx, taskID); err == nil {
		return saved, nil
	}
	return f.st.SetWorkspace(ctx, taskID, path, branch)
}

func (f *fakeRoles) Call(ctx context.Context, taskID int64, cmd runner.Command) (store.Call, error) {
	f.commands = append(f.commands, cmd)
	if f.refuse != nil {
		return store.Call{}, f.refuse
	}
	attempt, err := f.st.ActiveAttempt(ctx, taskID)
	if err != nil {
		return store.Call{}, err
	}
	call, err := f.st.StartCall(ctx, attempt.ID, cmd.Role, fmt.Sprintf("mark-%d", len(f.commands)))
	if err != nil {
		return store.Call{}, err
	}
	if f.posted {
		if err := f.st.PostCall(ctx, call.ID); err != nil {
			return store.Call{}, err
		}
	}
	if f.handed {
		// The executor took the call and works on it: the step that made it ends here.
		if !f.posted {
			if err := f.st.PostCall(ctx, call.ID); err != nil {
				return store.Call{}, err
			}
		}
		if f.handedCalls == nil {
			f.handedCalls = map[int64]bool{}
		}
		f.handedCalls[call.ID] = true
		return f.st.Call(ctx, call.ID)
	}
	call.State, call.Session = store.CallStopped, "ses_"+cmd.Role
	if f.unknown {
		call.State, call.Err = store.CallUnknown, "остановка процесса и его потомков не подтверждена"
	}
	if f.failed != "" {
		call.Err, f.failed = f.failed, ""
		if f.bare {
			call.Session = ""
		}
	}
	if f.nextOutput != "" {
		path := filepath.Join(f.dir, fmt.Sprintf("call-%d.log", call.ID))
		if err := os.WriteFile(path, []byte(f.nextOutput), 0644); err != nil {
			return store.Call{}, err
		}
		call.Output = path
		f.nextOutput = ""
	}
	// The executor tells how the call ended, as learn keeps it in the record; lost keeps it silent.
	if f.posted && !f.lost {
		if _, err := f.st.SaveCallReport(ctx, call); err != nil {
			return store.Call{}, err
		}
	}
	if err := f.st.FinishCall(ctx, call); err != nil {
		return store.Call{}, err
	}
	call, err = f.st.Call(ctx, call.ID)
	if err != nil {
		return store.Call{}, err
	}
	if f.afterCall != nil {
		f.afterCall(call)
	}
	f.calls = append(f.calls, call)
	return call, nil
}

func (f *fakeRoles) Recheck(ctx context.Context, call store.Call) (store.Call, error) {
	if f.trace != nil {
		*f.trace = append(*f.trace, "executor: check of the call")
	}
	f.rechecks = append(f.rechecks, call.ID)
	if f.recheckErr != nil {
		return store.Call{}, f.recheckErr
	}
	if f.recheckOther != 0 {
		return store.Call{ID: f.recheckOther, AttemptID: call.AttemptID, Role: call.Role, State: store.CallStopped}, nil
	}
	if f.recheckSilent {
		return call, nil
	}
	if f.handedCalls[call.ID] && call.State != store.CallStopped {
		// The run that handed the call over follows it: the check leaves the call to that run.
		return call, fmt.Errorf("%w: контейнер вызова %d не тронут", runner.ErrRoleRunning, call.ID)
	}
	// The executor confirms the stop and records it as the check of the runner does, with the time
	// of the check: the call ends and the slot of its attempt goes free.
	saved, err := f.st.Call(ctx, call.ID)
	if err != nil {
		return store.Call{}, err
	}
	saved.State = store.CallStopped
	if _, err := f.st.SettleCall(ctx, saved, true); err != nil {
		return store.Call{}, err
	}
	if err := f.st.ReleaseSlot(ctx, call.AttemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.Call{}, err
	}
	return f.st.Call(ctx, call.ID)
}

// end brings a handed-over call to its end as the run of the runner does: the report of the
// executor goes into the record, the stop is confirmed without a check, and the slot of the
// attempt goes free. An empty session and path make a call of a role that ended without a
// report, as one that failed before its process.
func (f *fakeRoles) end(call store.Call, session, output string) error {
	ctx := context.Background()
	saved, err := f.st.Call(ctx, call.ID)
	if err != nil {
		return err
	}
	reported := saved
	reported.Session, reported.Output = session, output
	if _, err := f.st.SaveCallReport(ctx, reported); err != nil {
		return err
	}
	saved.State = store.CallStopped
	if _, err := f.st.SettleCall(ctx, saved, false); err != nil {
		return err
	}
	if err := f.st.ReleaseSlot(ctx, saved.AttemptID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	ended, err := f.st.Call(ctx, saved.ID)
	if err != nil {
		return err
	}
	f.calls = append(f.calls, ended)
	return nil
}

// Launched reports the calls the stand-in handed over, as the runner does for the service.
func (f *fakeRoles) Launched(callID int64) bool {
	return f.handedCalls[callID]
}

func (f *fakeRoles) Changes(ctx context.Context, workspace store.Workspace) (runner.Changes, error) {
	f.asked = append(f.asked, workspace.Path)
	if f.changesErr != nil {
		return runner.Changes{}, f.changesErr
	}
	// The worktree stands on the assigned branch unless the test moves it.
	if f.changes.Branch == "" {
		f.changes.Branch = workspace.Branch
	}
	return f.changes, nil
}

type fixture struct {
	t       *testing.T
	st      *store.Store
	dbPath  string
	gh      *fakeGitHub
	roles   *fakeRoles
	d       *Dispatcher
	config  Config
	task    store.Task
	attempt store.Attempt
	trace   []string // the requests of the dispatcher to the executor and GitHub, in order
}

func newFixture(t *testing.T, reworks int) *fixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "kilo-man.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11,
		Title: "Доработка в том же PR", Body: issueBody, URL: "https://github.com/example/tp/issues/11"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	// The calls hold and release the slot themselves; the dispatcher does not need it held.
	if err := st.ReleaseSlot(ctx, reserved.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	// GitHub shows the issue as it was when the task was connected and a change inside the code.
	f := &fixture{t: t, st: st, dbPath: dbPath, gh: &fakeGitHub{ci: map[string]github.CI{},
		files: []string{"cmd/kilo-man/internal/store/history.go"}, branch: baseHead,
		issue: github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11, Title: reserved.Task.Title,
			Body: issueBody, URL: "https://github.com/example/tp/issues/11"}},
		roles: &fakeRoles{st: st, dir: t.TempDir()}, task: reserved.Task, attempt: reserved.Attempt}
	f.gh.trace, f.roles.trace = &f.trace, &f.trace
	f.config = Config{Repo: repo, Base: base, Worktree: filepath.Join(t.TempDir(), "issue-11"), Branch: branch,
		Spec: spec, Checks: github.Actions("check"), Allowed: []string{"cmd/kilo-man/"}, Reviewer: reviewer,
		Model: "provider/model", Timeout: time.Minute, Reworks: reworks, Slots: 1}
	if f.d, err = New(st, f.gh, f.roles, f.config); err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return f
}

func (f *fixture) step() Result {
	f.t.Helper()
	result, err := f.d.Step(context.Background(), f.task.ID)
	if err != nil {
		f.t.Fatalf("Step() error = %v", err)
	}
	return result
}

func (f *fixture) attemptNow() store.Attempt {
	f.t.Helper()
	attempt, err := f.st.ActiveAttempt(context.Background(), f.task.ID)
	if err != nil {
		f.t.Fatalf("ActiveAttempt() error = %v", err)
	}
	return attempt
}

func (f *fixture) expectStage(stage, sha, reasonPart string) {
	f.t.Helper()
	attempt := f.attemptNow()
	if attempt.Stage != stage || attempt.SHA != sha || !strings.Contains(attempt.Reason, reasonPart) {
		f.t.Fatalf("попытка в стадии %q на %q с причиной %q; want %q на %q с %q",
			attempt.Stage, attempt.SHA, attempt.Reason, stage, sha, reasonPart)
	}
}

func (f *fixture) openPull(head string) {
	f.gh.pull = github.PullRequest{Number: 7, State: "open", HeadBranch: branch, BaseBranch: base, HeadSHA: head,
		BaseSHA: baseHead, URL: prURL}
}

func (f *fixture) setCI(sha string, checks ...github.Check) {
	f.gh.ci[sha] = github.CI{State: ciState(checks), Checks: checks}
}

func ciState(checks []github.Check) string {
	state := github.CISuccess
	for _, check := range checks {
		switch check.State {
		case github.CIFailure:
			return github.CIFailure
		case github.CIPending:
			state = github.CIPending
		}
	}
	return state
}

// verdictBlock is the block the reviewer publishes and prints.
func verdictBlock(kind, head string, remarks ...string) string {
	block := verdictMarker + "\nVERDICT: " + kind + "\nHEAD: " + head + "\nCI: passed\n\n" +
		"Критерии приёмки:\n- [x] КМ сохраняет замечание — TestFail, dispatch_test.go\n\nСущественные замечания:\n"
	if len(remarks) == 0 {
		return block + "нет\n"
	}
	for i, remark := range remarks {
		block += fmt.Sprintf("%d. %s\n", i+1, remark)
	}
	return block
}

// reviewerOutput is the full output of a call of the reviewer: the text event with the block
// and the link to the published comment.
func reviewerOutput(block, link string) string {
	event := struct {
		Type string `json:"type"`
		Part struct {
			Text string `json:"text"`
		} `json:"part"`
	}{Type: "text"}
	event.Part.Text = block + "\nКомментарий вердикта: " + link + "\n"
	line, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	return string(line) + "\n"
}

// publishComment adds the verdict comment with the link to the discussion of the pull request;
// stamp decides when it was created relative to the next call of the reviewer.
func (f *fixture) publishComment(link, id, author, body string, stamp func(call store.Call) time.Time) {
	f.gh.pull.Comments = append(f.gh.pull.Comments, github.Comment{ID: id, Author: author, Body: body, URL: link})
	index := len(f.gh.pull.Comments) - 1
	f.roles.afterCall = func(call store.Call) {
		f.roles.afterCall = nil
		f.gh.pull.Comments[index].CreatedAt = stamp(call)
	}
}

func TestFirstAssignmentMessageNamesIssueSpecAndWorkplace(t *testing.T) {
	f := newFixture(t, 0)
	result := f.step()
	if result.Stage != store.StageWaitingPR || result.SHA != "" {
		t.Errorf("Step() = %+v; want %s без SHA, пока PR нет", result, store.StageWaitingPR)
	}
	if len(f.roles.assigned) != 1 || f.roles.assigned[0] != f.config.Worktree+" на "+branch {
		t.Errorf("назначения = %q; want %s на %s", f.roles.assigned, f.config.Worktree, branch)
	}
	if len(f.roles.commands) != 1 {
		t.Fatalf("запущено %d вызовов; want 1", len(f.roles.commands))
	}
	got := f.roles.commands[0]
	if got.Role != runner.RoleDeveloper || got.Model != "provider/model" || got.Timeout != time.Minute ||
		got.Worktree != f.config.Worktree || got.Branch != branch || got.Fresh {
		t.Errorf("команда = %+v; want developer в модели provider/model на таймауте 1m в worktree задачи", got)
	}
	for _, want := range []string{
		"#11",
		"Доработка в том же PR",
		issueBody,
		spec,
		f.config.Worktree,
		"ожидаемая ветка: " + branch,
		"базовая ветка PR: " + base,
		"git rev-parse --show-toplevel",
		"git branch --show-current",
		"До первой правки сверь",
		// Ссылка на задачу нейтральная: строка решения без ключевого слова закрытия, и задание
		// запрещает такие ссылки — само оно их не несёт.
		"«Задача: #11»",
		"Ссылки закрытия в заголовке, описании и сообщениях коммитов PR запрещены",
	} {
		if !strings.Contains(got.Message, want) {
			t.Errorf("сообщение не содержит %q:\n%s", want, got.Message)
		}
	}
	if links := closingLink.FindAllString(got.Message, -1); len(links) != 0 {
		t.Errorf("задание несёт ссылки закрытия %q; want ни одной: задача завершается после закрытия issue КМ", links)
	}
	if !filepath.IsAbs(f.config.Worktree) {
		t.Errorf("путь worktree %q не абсолютный", f.config.Worktree)
	}
	event, err := f.st.Events(context.Background(), f.attempt.ID)
	if err != nil || len(event) != 1 || event[0].Stage != store.StageWaitingPR || event[0].CallID == 0 ||
		event[0].Role != runner.RoleDeveloper || event[0].SHA != "" {
		t.Errorf("Events() = %+v, %v; want переход в %s с вызовом developer", event, err, store.StageWaitingPR)
	}
	if workspace, err := f.st.Workspace(context.Background(), f.task.ID); err != nil ||
		workspace.Path != f.config.Worktree || workspace.Branch != branch {
		t.Errorf("Workspace() = %+v, %v; want %s на %s", workspace, err, f.config.Worktree, branch)
	}
}

func TestPullRequestFoundByTaskBranchAfterDeveloperCall(t *testing.T) {
	f := newFixture(t, 0)
	f.openPull(headA)
	result := f.step()
	if result.Stage != store.StageWaitingPRCI || result.SHA != headA || !strings.Contains(result.Reason, "PR #7") {
		t.Errorf("Step() = %+v; want %s на %s", result, store.StageWaitingPRCI, headA)
	}
	pull, err := f.st.PullRequest(context.Background(), f.attempt.ID)
	if err != nil || pull.Number != 7 || pull.Repo != repo || pull.HeadBranch != branch ||
		pull.BaseBranch != base || pull.HeadSHA != headA || pull.URL != prURL || pull.UpdatedAt.IsZero() {
		t.Errorf("PullRequest() = %+v, %v; want PR 7 репозитория %s, ветки %s → %s, HEAD %s",
			pull, err, repo, branch, base, headA)
	}
	f.expectStage(store.StageWaitingPRCI, headA, "открыт PR #7")
	events, err := f.st.Events(context.Background(), f.attempt.ID)
	if err != nil || len(events) != 1 || events[0].Stage != store.StageWaitingPRCI || events[0].SHA != headA ||
		events[0].CallID == 0 || events[0].Role != runner.RoleDeveloper || !strings.Contains(events[0].Reason, "открыт PR #7") {
		t.Errorf("Events() = %+v, %v; want переход в waiting-pr-ci на %s с вызовом developer", events, err, headA)
	}

	t.Run("pull request appears later", func(t *testing.T) {
		f := newFixture(t, 0)
		f.step()
		f.expectStage(store.StageWaitingPR, "", "не найден")
		pull, err := f.st.PullRequest(context.Background(), f.attempt.ID)
		if !errors.Is(err, store.ErrNotFound) || pull != (store.PullRequest{}) {
			t.Errorf("PullRequest() до открытия PR = %+v, %v; want %v", pull, err, store.ErrNotFound)
		}
		// Пока PR нет, повторный шаг ничего не выдаёт и не пишет в журнал.
		f.step()
		f.expectStage(store.StageWaitingPR, "", "не найден")
		if events, err := f.st.Events(context.Background(), f.attempt.ID); err != nil || len(events) != 1 {
			t.Errorf("Events() = %d записей, %v; want 1", len(events), err)
		}
		f.openPull(headA)
		result := f.step()
		if result.Stage != store.StageWaitingPRCI || result.SHA != headA {
			t.Errorf("Step() после открытия PR = %+v; want %s на %s", result, store.StageWaitingPRCI, headA)
		}
		if len(f.roles.commands) != 1 {
			t.Errorf("запущено %d вызовов; want 1: developer не повторяется", len(f.roles.commands))
		}
		if events, err := f.st.Events(context.Background(), f.attempt.ID); err != nil || len(events) != 2 ||
			events[1].Stage != store.StageWaitingPRCI || events[1].CallID != 0 || events[1].Role != "" {
			t.Errorf("Events() = %+v, %v; want переход без вызова, когда PR найден позже", events, err)
		}
	})

	t.Run("github refuses the search", func(t *testing.T) {
		f := newFixture(t, 0)
		f.gh.headErr = fmt.Errorf("PR %s: %w", repo, github.ErrUnauthorized)
		if _, err := f.d.Step(context.Background(), f.task.ID); !errors.Is(err, github.ErrUnauthorized) {
			t.Fatalf("Step() error = %v; want %v", err, github.ErrUnauthorized)
		}
		f.expectStage(store.StageDeveloping, "", "")
		if events, err := f.st.Events(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("после отказа в журнале есть записи: %+v, %v", events, err)
		}
		if pull, err := f.st.PullRequest(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("после отказа сохранён PR: %+v, %v", pull, err)
		}
	})
}

// TestTheChecksOfAnApplicationReachTheAdapterWithTheirSource leads a task whose required checks
// are a check of an application and a job of Actions: the dispatcher asks the adapter for them
// as the config names them, sources included, and keeps the source of every check in the
// observation it stores, as it does for a job of Actions.
func TestTheChecksOfAnApplicationReachTheAdapterWithTheirSource(t *testing.T) {
	f := newFixture(t, 0)
	f.config.Checks = []github.Required{{Source: github.SourceApp, Name: "GitGuardian"}, {Source: github.SourceActions, Name: "check"}}
	d, err := New(f.st, f.gh, f.roles, f.config)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	f.d = d
	f.openPull(headA)
	f.step()
	f.setCI(headA, github.Check{Source: github.SourceApp, Name: "GitGuardian", State: github.CIPending, Status: "queued"},
		github.Check{Source: github.SourceActions, Name: "check", State: github.CIPending, Status: "in_progress"})
	if result := f.step(); result.Stage != store.StageWaitingPRCI {
		t.Fatalf("Step() = %+v; want %s", result, store.StageWaitingPRCI)
	}
	if len(f.gh.required) != 1 || !slices.Equal(f.gh.required[0], f.config.Checks) {
		t.Errorf("запрошены проверки %+v; want %+v: список конфигурации с источниками", f.gh.required, f.config.Checks)
	}
	checks, err := f.st.Checks(context.Background(), f.attempt.ID)
	if err != nil || len(checks) != 1 || checks[0].State != github.CIPending {
		t.Fatalf("Checks() = %+v, %v; want одно наблюдение pending", checks, err)
	}
	for _, want := range []string{`"source":"github-app","name":"GitGuardian"`, `"source":"github-actions","name":"check"`} {
		if !strings.Contains(checks[0].Detail, want) {
			t.Errorf("Detail = %s; want %s: источник каждой проверки сохранён", checks[0].Detail, want)
		}
	}
}

func TestWaitForRequiredChecksOfThePullRequestCommit(t *testing.T) {
	key := github.CIKey{Repo: repo, Branch: branch, Event: github.EventPullRequest, SHA: headA}

	t.Run("pending keeps the wait", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.setCI(headA, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
		result := f.step()
		if result.Stage != store.StageWaitingPRCI || result.SHA != headA {
			t.Errorf("Step() = %+v; want %s на %s", result, store.StageWaitingPRCI, headA)
		}
		if len(f.gh.keys) != 1 || f.gh.keys[0] != key {
			t.Errorf("ключи CI = %+v; want %+v", f.gh.keys, key)
		}
		checks, err := f.st.Checks(context.Background(), f.attempt.ID)
		if err != nil || len(checks) != 1 || checks[0].SHA != headA || checks[0].State != github.CIPending ||
			checks[0].Event != github.EventPullRequest || checks[0].Branch != branch || checks[0].Number != 7 ||
			!strings.Contains(checks[0].Detail, `"name":"check"`) {
			t.Errorf("Checks() = %+v, %v; want наблюдение pending на %s", checks, err, headA)
		}
		if len(f.roles.commands) != 1 {
			t.Errorf("запущено %d вызовов; want 1: пока CI идёт, роли не запускаются", len(f.roles.commands))
		}
	})

	t.Run("success calls a fresh reviewer", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.step()
		if len(f.roles.commands) != 2 {
			t.Fatalf("запущено %d вызовов; want 2", len(f.roles.commands))
		}
		got := f.roles.commands[1]
		if got.Role != runner.RoleReviewer || got.Fresh || got.Worktree != f.config.Worktree || got.Branch != branch {
			t.Errorf("команда = %+v; want reviewer в worktree задачи", got)
		}
		for _, want := range []string{"PR #7", prURL, "HEAD: " + headA, base, issueBody, verdictMarker, "VERDICT: PASS | FAIL"} {
			if !strings.Contains(got.Message, want) {
				t.Errorf("сообщение reviewer не содержит %q:\n%s", want, got.Message)
			}
		}
		// Вывод вызова без вердикта: стадия reviewing, вердикт не записан.
		f.expectStage(store.StageReviewing, headA, "не подтверждён")
		if _, err := f.st.Reviews(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Reviews() без вердикта error = %v; want %v", err, store.ErrNotFound)
		}
		if events, err := f.st.Events(context.Background(), f.attempt.ID); err != nil || len(events) != 3 ||
			events[1].Stage != store.StageReviewing || events[1].Reason != "обязательный CI успешен" || events[1].CallID != 0 ||
			events[2].Stage != store.StageReviewing || events[2].CallID == 0 || events[2].Role != runner.RoleReviewer {
			t.Errorf("Events() = %+v, %v; want переход в reviewing без вызова, затем запись вызова reviewer", events, err)
		}
	})

	t.Run("failure goes to rework with the failed check", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.setCI(headA, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"},
			github.Check{Name: "lint", State: github.CIFailure, Status: "completed", Conclusion: "timed_out", URL: jobURL})
		result := f.step()
		if result.Stage != store.StageRework || result.SHA != headA || !strings.Contains(result.Reason, "lint") ||
			!strings.Contains(result.Reason, "failure (timed_out)") || !strings.Contains(result.Reason, jobURL) ||
			strings.Contains(result.Reason, "check:") {
			t.Errorf("Step() = %+v; want %s с именем, состоянием и ссылкой упавшей проверки", result, store.StageRework)
		}
		f.expectStage(store.StageRework, headA, "упали проверки")
		if events, err := f.st.Events(context.Background(), f.attempt.ID); err != nil || len(events) != 2 ||
			events[1].Stage != store.StageRework || events[1].CallID != 0 {
			t.Errorf("Events() = %+v, %v; want переход в rework без вызова", events, err)
		}
	})

	t.Run("github refuses the checks", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.gh.ciErr = fmt.Errorf("CI %s: %w", headA, github.ErrUnavailable)
		if _, err := f.d.Step(context.Background(), f.task.ID); !errors.Is(err, github.ErrUnavailable) {
			t.Fatalf("Step() error = %v; want %v", err, github.ErrUnavailable)
		}
		f.expectStage(store.StageWaitingPRCI, headA, "открыт PR #7")
		if _, err := f.st.Checks(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("после отказа сохранено наблюдение CI: %v; want %v", err, store.ErrNotFound)
		}
	})
}

func TestNewRejectsIncompleteConfig(t *testing.T) {
	f := newFixture(t, 0)
	for _, tc := range []struct {
		name   string
		change func(*Config)
	}{
		{"no repo", func(c *Config) { c.Repo = "" }},
		{"no base", func(c *Config) { c.Base = "" }},
		{"no branch", func(c *Config) { c.Branch = "" }},
		{"no spec", func(c *Config) { c.Spec = "" }},
		{"no reviewer", func(c *Config) { c.Reviewer = "" }},
		{"no model", func(c *Config) { c.Model = "" }},
		{"relative worktree", func(c *Config) { c.Worktree = "issue-11" }},
		{"no checks", func(c *Config) { c.Checks = nil }},
		{"zero timeout", func(c *Config) { c.Timeout = 0 }},
		{"negative reworks", func(c *Config) { c.Reworks = -1 }},
		{"no slots", func(c *Config) { c.Slots = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := f.config
			tc.change(&config)
			if _, err := New(f.st, f.gh, f.roles, config); !errors.Is(err, ErrInvalid) {
				t.Errorf("New() error = %v; want %v", err, ErrInvalid)
			}
		})
	}
	if _, err := New(nil, f.gh, f.roles, f.config); !errors.Is(err, ErrInvalid) {
		t.Errorf("New() без хранилища error = %v; want %v", err, ErrInvalid)
	}
	if d, err := New(f.st, f.gh, f.roles, f.config); err != nil || d.config.Reworks != DefaultReworks {
		t.Errorf("New() = %+v, %v; want предел доработок по умолчанию %d", d, err, DefaultReworks)
	}
}

func TestStepNeedsActiveAttemptAndIssuesNothingInTerminalStages(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	if _, err := f.d.Step(ctx, f.task.ID+99); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Step() неизвестной задачи error = %v; want %v", err, store.ErrNotFound)
	}
	for _, stage := range []string{store.StageReviewed, store.StageNeedsHuman} {
		if _, err := f.st.SetStage(ctx, f.attempt.ID, stage, "решение "+stage, headA, 0, ""); err != nil {
			t.Fatalf("SetStage(%s) error = %v", stage, err)
		}
		got, err := f.d.Step(ctx, f.task.ID)
		if err != nil || got != (Result{Stage: stage, Reason: "решение " + stage, SHA: headA}) {
			t.Errorf("Step() в %s = %+v, %v; want сохранённые стадия, причина и SHA", stage, got, err)
		}
	}
	if len(f.roles.commands) != 0 || len(f.gh.keys) != 0 || len(f.gh.labeled) != 0 {
		t.Errorf("в конечных стадиях что-то выдано: команды %d, CI %d, метки %d",
			len(f.roles.commands), len(f.gh.keys), len(f.gh.labeled))
	}
	if events, err := f.st.Events(ctx, f.attempt.ID); err != nil || len(events) != 2 {
		t.Errorf("Events() = %d записей, %v; want 2: шаги в конечных стадиях ничего не пишут", len(events), err)
	}
}

// TestACallWithTheSessionOfAPollIsNoCallThatFailedBeforeTheStart pins the rule of the first call
// that failed before the start of the role (failedBeforeStart) for a record whose session number
// came from a poll of the executor while the role ran, and not from a report: the number says
// the role reached the model, and without a report of the executor the call keeps its former
// way. Only a call with neither a number nor a report of the executor — never handed over, or
// ended without a session by the word of the executor — goes to the human.
func TestACallWithTheSessionOfAPollIsNoCallThatFailedBeforeTheStart(t *testing.T) {
	const cause = "исполнитель не знает вызова до его конца; " + runner.ConfirmedStop +
		"контейнер вызова kilo-man-call-1 не работает"
	told := store.Call{State: store.CallStopped, Err: cause, ReportedAt: time.Now()} // ended without a session
	polled := store.Call{State: store.CallStopped, Err: cause, Session: "ses_7f3a", PostedAt: time.Now()}
	reported := polled
	reported.ReportedAt = time.Now()
	for _, tc := range []struct {
		name string
		call store.Call
		want bool
	}{
		{name: "no number, never handed to the executor: failed before the start",
			call: store.Call{State: store.CallStopped, Err: cause}, want: true},
		{name: "no number, the executor told the end: failed before the start", call: told, want: true},
		{name: "the number of a poll, no report: the role reached the model", call: polled},
		{name: "the number of a poll and the report of the executor", call: reported},
		{name: "the number of a poll, stop not confirmed",
			call: store.Call{State: store.CallUnknown, Err: cause, Session: "ses_7f3a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := failedBeforeStart(tc.call); got != tc.want {
				t.Errorf("failedBeforeStart(%+v) = %t; want %t", tc.call, got, tc.want)
			}
		})
	}
}

// stageRefused is the text of the refusal of the entry of a stage that refusedStageEntry installs.
const stageRefused = "запись стадии недоступна"

// refusedStageEntry makes the database refuse every plain entry of a stage in the journal, as a
// coordinator that stopped right before that entry does: the attempt and the journal stay as
// they were after the entry before it. The entries of other kinds — the entry about the
// interruption among them — pass. end removes the refusal.
func refusedStageEntry(t *testing.T, f *fixture) func() {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(f.dbPath)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open %s: %v", f.dbPath, err)
	}
	drop := func() {
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS refuse_stage_entry`); err != nil {
			t.Errorf("DROP TRIGGER error = %v", err)
		}
	}
	if _, err := db.Exec(`CREATE TRIGGER refuse_stage_entry BEFORE INSERT ON events
		WHEN NEW.kind = '' BEGIN SELECT RAISE(ABORT, '` + stageRefused + `'); END`); err != nil {
		t.Fatalf("CREATE TRIGGER error = %v", err)
	}
	t.Cleanup(func() {
		drop()
		db.Close()
	})
	return drop
}

// expectTheWaitForThePullRequest checks the state every way out of the cut-off check ends in:
// the attempt waits for the pull request of the one call of the developer, the journal names
// the interruption of the call once in the developing and the wait after it — the entries of
// the wait for the human apart —, the label of the human is off the issue after unlabeled
// requests to take it off, and the local diff of the call is kept.
func expectTheWaitForThePullRequest(t *testing.T, f *fixture, call store.Call, unlabeled int) {
	t.Helper()
	f.expectStage(store.StageWaitingPR, "", "не найден")
	if len(f.roles.commands) != 0 || f.interruptions(call.ID) != 1 {
		t.Errorf("команд %d, записей о прерывании %d; want без второй выдачи и с одной записью",
			len(f.roles.commands), f.interruptions(call.ID))
	}
	entries := journal(t, f)
	var kept, waited int
	for _, entry := range entries {
		if entry.CallID != call.ID {
			t.Errorf("запись журнала = %+v; want с вызовом %d", entry, call.ID)
			continue
		}
		switch {
		case entry.Kind == store.EventInterrupt && entry.Stage == store.StageDeveloping:
			kept++
		case entry.Kind == "" && entry.Stage == store.StageWaitingPR:
			waited++
		}
	}
	if kept != 1 || waited != 1 || len(entries) == 0 || entries[len(entries)-1].Stage != store.StageWaitingPR {
		t.Errorf("журнал = %+v; want запись о прерывании в developing и последняя запись ожидания PR, по одной с вызовом %d",
			entries, call.ID)
	}
	if len(f.gh.labels) != 0 || len(f.gh.unlabeled) != unlabeled {
		t.Errorf("метки %v, снятий %v; want метки нет и %d снятий", f.gh.labels, f.gh.unlabeled, unlabeled)
	}
	if diff, err := f.st.Snapshot(context.Background(), f.attempt.ID); err != nil || diff.CallID != call.ID {
		t.Errorf("Snapshot() = %+v, %v; want снимок вызова %d", diff, err, call.ID)
	}
}

// waitedForTheHuman leaves the attempt of the first call of the developer waiting for the human:
// the call was active, the check after the restart could not confirm its stop, the label is on
// the issue, and the journal keeps the entry about the interruption in the developing and the
// entry of the wait. The executor confirms the stop from now on, as after the operator stopped
// the container.
func waitedForTheHuman(t *testing.T, f *fixture) store.Call {
	t.Helper()
	ctx := context.Background()
	if _, err := f.roles.Assign(ctx, f.task.ID, f.config.Worktree, branch); err != nil {
		t.Fatalf("Assign() error = %v", err)
	}
	if _, err := f.st.TakeSlot(ctx, f.attempt.ID, 1); err != nil {
		t.Fatalf("TakeSlot() error = %v", err)
	}
	call := f.interrupt(runner.RoleDeveloper)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова %d продолжает работать",
		f.attempt.ID, store.ErrCallActive, call.ID)
	if _, err := f.d.Recover(ctx, f.task.ID); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	f.expectStage(store.StageNeedsHuman, "", "не подтверждена")
	if len(f.gh.labels) != 1 {
		t.Fatalf("метки = %v; want метка ожидания человека", f.gh.labels)
	}
	f.roles.recheckErr = nil
	return call
}

// TestACutOffBetweenTheInterruptionAndTheWaitIssuesNoSecondDeveloper pins the window of the
// settled check between the entry about the interruption and the entry of the wait for the pull
// request: a coordinator that stopped there leaves the attempt in the developing with the entry
// about the call, and UnjournaledCall no longer knows the call. The next check — the one after
// the restart, the one on request of the operator or the next step — finds the call by that
// entry: the entry is not written twice, the label is not touched and no second developer is
// issued. Without the fix every of the nine ways issues the second developer or keeps the
// attempt in the developing.
func TestACutOffBetweenTheInterruptionAndTheWaitIssuesNoSecondDeveloper(t *testing.T) {
	for _, first := range firstCallWays {
		for _, next := range firstCallWays {
			t.Run(first.name+" cut off, then "+next.name, func(t *testing.T) {
				f := newFixture(t, 0)
				call := f.stoppedCall(refusal)
				end := refusedStageEntry(t, f)
				if _, err := first.again(f); err == nil || !strings.Contains(err.Error(), stageRefused) {
					t.Fatalf("%s() до записи стадии error = %v; want отказ записи стадии", first.name, err)
				}
				// Что осталось после обрыва: попытка в developing с одной записью о прерывании вызова.
				f.expectStage(store.StageDeveloping, "", "")
				if entries := journal(t, f); len(entries) != 1 || entries[0].Kind != store.EventInterrupt ||
					entries[0].Stage != store.StageDeveloping || entries[0].CallID != call.ID {
					t.Fatalf("журнал после обрыва = %+v; want одна запись о прерывании вызова %d в developing", entries, call.ID)
				}
				if _, err := f.st.UnjournaledCall(context.Background(), f.attempt.ID, runner.RoleDeveloper); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("UnjournaledCall() после обрыва error = %v; want %v: у вызова уже есть запись", err, store.ErrNotFound)
				}
				end()

				result, err := next.again(f)
				if err != nil || result.Stage != store.StageWaitingPR {
					t.Fatalf("%s() после обрыва = %+v, %v; want ожидание PR", next.name, result, err)
				}
				expectTheWaitForThePullRequest(t, f, call, 0)

				// Штатный шаг продолжает ожидание, ничего не выдавая.
				if kept := f.step(); kept != result {
					t.Errorf("Step() после сверки = %+v; want %+v", kept, result)
				}
				expectTheWaitForThePullRequest(t, f, call, 0)
			})
		}
	}
}

// TestACutOffAtAnyStepOfTheCheckLeavesOneStateToRecover goes over the sequence of the settled
// check of the first call of the developer — on the way back from the human the label comes off
// first, then the entry about the interruption is written where it was not there yet, then the
// entry of the stage follows — and stops the coordinator after each of its steps. The check
// after the restart brings every state to the same one — the wait for the pull request of the
// one call, with one entry about its interruption, the label off and no second developer —,
// finds the call by the journal and not by the executor, and the step after it keeps the state.
// The check is the one on request of the operator for an attempt that waits for the human, as
// only it repeats the check there, and the one after the restart otherwise.
func TestACutOffAtAnyStepOfTheCheckLeavesOneStateToRecover(t *testing.T) {
	for _, tc := range []struct {
		name    string
		waited  bool     // the attempt waited for the human before the check: its label is on
		refused bool     // the entry of the stage is refused: the coordinator stopped before it
		stage   string   // where the attempt stands after the cut
		kinds   []string // the kinds of the entries of the journal after the cut
		off     int      // the requests to take the label off made before the cut
	}{
		{name: "after the label came off", waited: true, refused: true, stage: store.StageNeedsHuman,
			kinds: []string{store.EventInterrupt, store.EventInterrupt}, off: 1},
		{name: "after the entry about the interruption", refused: true, stage: store.StageDeveloping,
			kinds: []string{store.EventInterrupt}},
		{name: "after the entry of the stage", stage: store.StageWaitingPR,
			kinds: []string{store.EventInterrupt, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			onRequest := func() (Result, error) { return f.d.Recheck(ctx, f.task.ID) }
			afterRestart := func() (Result, error) { return f.d.Recover(ctx, f.task.ID) }
			cut, again := afterRestart, afterRestart
			var call store.Call
			if tc.waited {
				call = waitedForTheHuman(t, f)
				cut, again = onRequest, onRequest
			} else {
				call = f.stoppedCall(refusal)
			}
			var end func() = func() {}
			if tc.refused {
				end = refusedStageEntry(t, f)
			}
			result, err := cut()
			end()
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), stageRefused) {
					t.Fatalf("сверка до записи стадии error = %v; want отказ записи стадии", err)
				}
			} else if err != nil || result.Stage != store.StageWaitingPR {
				t.Fatalf("сверка = %+v, %v; want ожидание PR", result, err)
			}

			// Что осталось после обрыва на этом шаге.
			f.expectStage(tc.stage, "", "")
			entries := journal(t, f)
			kinds := make([]string, len(entries))
			for i, entry := range entries {
				kinds[i] = entry.Kind
			}
			if !slices.Equal(kinds, tc.kinds) || len(f.gh.labels) != 0 || len(f.gh.unlabeled) != tc.off {
				t.Fatalf("после обрыва журнал = %+v, метки %v, снятий %v; want записи видов %q, метки нет, снятий %d",
					entries, f.gh.labels, f.gh.unlabeled, tc.kinds, tc.off)
			}
			checks := len(f.roles.rechecks)

			// Сверка завершает решение по журналу, без сверки вызова исполнителем.
			after, err := again()
			if err != nil || after.Stage != store.StageWaitingPR {
				t.Fatalf("сверка после обрыва = %+v, %v; want ожидание PR", after, err)
			}
			if len(f.roles.rechecks) != checks {
				t.Errorf("сверок вызова исполнителем %d, было %d; want вызов найден журналом, без сверки",
					len(f.roles.rechecks), checks)
			}
			off := tc.off
			if tc.waited {
				// The label that was taken off before the cut is asked off again on the way back.
				off++
			}
			expectTheWaitForThePullRequest(t, f, call, off)
			if kept := f.step(); kept != after {
				t.Errorf("Step() после сверки = %+v; want %+v", kept, after)
			}
			expectTheWaitForThePullRequest(t, f, call, off)
		})
	}
}
