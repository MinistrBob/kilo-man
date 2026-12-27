package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// labeledAt is the time the initiator put the label on the issue of the service tests.
var labeledAt = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// servicePolicy is the policy of the registered project of the service tests, with the two keys
// of the assignment, the owner who decides for the project, the key that turns the leading of
// the tasks over to the service, and the model of the roles and the directory of the worktrees
// the service takes from their effective values: the first %s is that directory, the second the
// clone of the spec and the third the commit accepted.
const servicePolicy = `{
	"repo": "example/tp",
	"branches": {"working": "origin/develop", "release": "main"},
	"checks": [{"source": "github-actions", "name": "check"}],
	"paths": ["cmd/kilo-man/"],
	"reviewer": "reviewer-bot",
	"initiators": ["MinistrBob"],
	"agent": {"automation": true},
	"owner": "MinistrBob",
	"model": "provider/model",
	"worktrees": "%s",
	"spec": {"repo": "%s", "path": "docs/spec.md", "ref": "accepted", "accepted": "%s"}
}`

// autoPolicy turns the merge and the closing of the issue over to the coordinator: human.pr and
// human.close_issue are off, as a project that wants no approval of the owner sets them.
func autoPolicy(content string) string {
	return strings.Replace(content, `"owner"`, `"human": {"pr": false, "close_issue": false}, "owner"`, 1)
}

// squashPolicy makes the project merge by squash: the key merge_method of its policy.
func squashPolicy(content string) string {
	return strings.Replace(content, `"owner"`, `"merge_method": "squash", "owner"`, 1)
}

// serviceGitHub is the fake GitHub of the dispatcher with what the poll of the label asks: the
// open issues with the label and the predecessors of an issue. asked, when set, runs at every
// request of the poll — the test of the storage writes while the poll is under way.
type serviceGitHub struct {
	*fakeGitHub
	listed []github.Issue
	asked  func()
}

func (s *serviceGitHub) LabeledIssues(context.Context, string, string) ([]github.Issue, error) {
	if s.asked != nil {
		s.asked()
	}
	return s.listed, nil
}

func (s *serviceGitHub) BlockedBy(context.Context, string, int) ([]github.Issue, error) {
	if s.asked != nil {
		s.asked()
	}
	return nil, nil
}

// serviceFixture is the registered project with its local clone of the spec, the database of the
// coordinator, the fakes of GitHub and of the executor, and the service over them. worktrees is
// the directory of the worktrees the policy of the project names.
type serviceFixture struct {
	*fixture
	svc       *Service
	gh        *serviceGitHub
	cfg       ServiceConfig
	worktrees string // the directory of the worktrees of the policy
	accepted  string // the commit of the accepted spec
}

// gitOf runs Git in dir with the identity of the tests and returns its output.
func gitOf(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// serviceFixtureOf prepares the registered project: a local clone whose spec was accepted, the
// policy built from servicePolicy by edit, the registration in the database, and the fake of
// GitHub with the issue 11 labeled by the initiator. The policy names the model of the roles and
// the directory of the worktrees under the root of the test, so the config of the service names
// neither. With reserve the task is reserved already, as a command reserve or an earlier poll
// left it; otherwise the poll of the service reserves it. No file of the defaults is written:
// serviceFixtureWithDefaults does that before the service is built.
func serviceFixtureOf(t *testing.T, edit func(content string) string, reserve bool) *serviceFixture {
	t.Helper()
	return serviceFixtureWithDefaults(t, edit, reserve, nil)
}

// serviceFixtureWithDefaults is serviceFixtureOf with the file of the defaults of the installation
// written next to the database before the service is built: defaults names the content by the
// root of the test; nil writes no file.
func serviceFixtureWithDefaults(t *testing.T, edit func(content string) string, reserve bool, defaults func(root string) string) *serviceFixture {
	t.Helper()
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	root := t.TempDir()
	clone := filepath.Join(root, "tp")
	gitOf(t, root, "init", "--quiet", "--template=", clone)
	if err := os.Mkdir(filepath.Join(clone, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, "docs", "spec.md"), []byte("# ТЗ\n\nПервая версия.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOf(t, clone, "add", "--all")
	gitOf(t, clone, "commit", "--quiet", "-m", "accepted spec")
	gitOf(t, clone, "branch", "accepted")
	accepted := gitOf(t, clone, "rev-parse", "HEAD")
	worktrees := filepath.Join(root, "worktrees")
	content := fmt.Sprintf(servicePolicy, worktrees, clone, accepted)
	if edit != nil {
		content = edit(content)
	}
	policyPath := filepath.Join(root, "policy.json")
	if err := os.WriteFile(policyPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if defaults != nil {
		if err := os.WriteFile(filepath.Join(root, "defaults.json"), []byte(defaults(root)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	dbPath := filepath.Join(root, "kilo-man.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if _, err := st.RegisterProject(ctx, store.Project{RepoID: "R_kgDOB", Name: "example/tp", PolicyPath: policyPath}); err != nil {
		t.Fatalf("RegisterProject() error = %v", err)
	}
	issue := github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11, Title: "Доработка в том же PR", Body: issueBody,
		URL: "https://github.com/example/tp/issues/11", State: "open", Author: "MinistrBob", UpdatedAt: labeledAt}
	if reserve {
		if _, err := st.Reserve(ctx, issue, 2); err != nil {
			t.Fatalf("Reserve() error = %v", err)
		}
	}
	inner := &fakeGitHub{ci: map[string]github.CI{}, issue: issue}
	inner.files, inner.branch = []string{"cmd/kilo-man/internal/store/history.go"}, baseHead
	inner.events = []github.Event{{ID: "LE_1", Kind: github.EventLabeled, Actor: "MinistrBob", Label: queue.DefaultLabel, At: labeledAt}}
	inner.issueLabels = []string{queue.DefaultLabel}
	remote := &serviceGitHub{fakeGitHub: inner}
	remote.listed = []github.Issue{{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11}}
	s := &serviceFixture{worktrees: worktrees}
	s.fixture = &fixture{t: t, st: st, dbPath: dbPath, roles: &fakeRoles{st: st, dir: t.TempDir()}}
	s.gh = remote
	// The helpers of the fixture read and change the same fake GitHub through fixture.gh.
	s.fixture.gh = inner
	s.cfg = ServiceConfig{Project: "example/tp", Slots: 2, Timeout: time.Minute}
	s.cfg.Lease = StepLease{Owner: "service", Term: time.Minute}
	s.accepted = accepted
	s.gh.trace, s.roles.trace = &s.trace, &s.trace
	s.adopt()
	s.svc = s.serveWith(s.gh, s.roles)
	return s
}

// adopt gives the fixture the task and its active attempt, when the task is reserved already:
// the helpers of the fixture read the attempt through them.
func (s *serviceFixture) adopt() {
	s.t.Helper()
	tasks, err := s.st.Tasks(context.Background())
	if err != nil {
		s.t.Fatalf("Tasks() error = %v", err)
	}
	for _, task := range tasks {
		if attempt, err := s.st.ActiveAttempt(context.Background(), task.ID); err == nil {
			s.task, s.attempt = task, attempt
		}
	}
}

// serveWith builds the service of the fixture over the given GitHub adapter and executor of the
// roles.
func (s *serviceFixture) serveWith(gh ServiceGitHub, roles Roles) *Service {
	s.t.Helper()
	svc, err := NewService(s.st, gh, roles, s.cfg)
	if err != nil {
		s.t.Fatalf("NewService() error = %v", err)
	}
	return svc
}

// round performs one round of the service.
func (s *serviceFixture) round() RoundReport {
	s.t.Helper()
	round, err := s.svc.Round(context.Background())
	if err != nil {
		s.t.Fatalf("Round() error = %v", err)
	}
	s.adopt()
	return round
}

// stepOf returns what the round did with the only task of the fixture.
func stepOf(t *testing.T, round RoundReport) TaskStep {
	t.Helper()
	if round.PollError != "" || len(round.Steps) != 1 || round.Steps[0].Error != "" {
		t.Fatalf("раунд = %+v; want один шаг без ошибки и без отказа опроса", round)
	}
	return round.Steps[0]
}

// taskOf returns the only task of the fixture with its active attempt.
func (s *serviceFixture) taskOf() (store.Task, store.Attempt) {
	s.t.Helper()
	tasks, err := s.st.Tasks(context.Background())
	if err != nil || len(tasks) != 1 {
		s.t.Fatalf("Tasks() = %+v, %v; want одна задача", tasks, err)
	}
	attempt, err := s.st.ActiveAttempt(context.Background(), tasks[0].ID)
	if err != nil {
		s.t.Fatalf("ActiveAttempt() error = %v", err)
	}
	return tasks[0], attempt
}

// hookedRoles is an executor of the roles that runs inside at the start of every call, as a
// test needs to look at the storage while a role is called.
type hookedRoles struct {
	Roles
	inside func()
}

func (h hookedRoles) Call(ctx context.Context, taskID int64, cmd runner.Command) (store.Call, error) {
	h.inside()
	return h.Roles.Call(ctx, taskID, cmd)
}

// blockingRoles is an executor of the roles whose calls wait until the test releases them.
type blockingRoles struct {
	Roles
	entered chan struct{}
	release chan struct{}
}

func (b *blockingRoles) Call(ctx context.Context, taskID int64, cmd runner.Command) (store.Call, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.Roles.Call(ctx, taskID, cmd)
}

// TestTheServiceLeadsATaskFromTheReserveToTheConfirmedResult is the way of a task without one
// command of the operator: the poll reserves the issue, the service calls the developer, waits
// for the checks, calls the reviewer, admits the pull request after its PASS, asks GitHub for
// the merge and confirms the result by the checks of the push to the working branch on the
// commit of the merge. A later round repeats nothing.
func TestTheServiceLeadsATaskFromTheReserveToTheConfirmedResult(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, false)
	f := s.fixture
	f.openPull(headA)
	round := s.round()
	if round.Poll == nil || len(round.Poll.Outcomes) != 1 || round.Poll.Outcomes[0].State != queue.OutcomeReserved ||
		round.Poll.Outcomes[0].Number != 11 {
		t.Fatalf("опрос = %+v; want issue 11 зарезервирована", round.Poll)
	}
	if first := stepOf(t, round); first.Stage != store.StageWaitingPRCI || first.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s после первой выдачи", first, store.StageWaitingPRCI, headA)
	}
	if len(f.roles.commands) != 1 || f.roles.commands[0].Role != runner.RoleDeveloper || len(f.roles.assigned) != 1 {
		t.Fatalf("вызовы = %+v, назначения = %q; want один вызов developer в одном worktree", f.roles.commands, f.roles.assigned)
	}
	first := f.roles.commands[0]
	if first.Worktree != filepath.Join(s.worktrees, "issue-11") || first.Branch != "feature/11-issue" ||
		!strings.Contains(first.Message, "https://github.com/example/tp/blob/"+s.accepted+"/docs/spec.md") {
		t.Errorf("команда: worktree %q, ветка %q, ТЗ в задании %t; want worktree службы issue-11 на feature/11-issue со ссылкой на принятое ТЗ",
			first.Worktree, first.Branch, strings.Contains(first.Message, s.accepted))
	}

	// The checks pass and the reviewer publishes PASS during its call.
	block := verdictBlock(Pass, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, commentA)
	round = s.round()
	got := stepOf(t, round)
	_, attempt := s.taskOf()
	if attempt.Stage != store.StageClosing && attempt.Stage != store.StageDone || attempt.MergeSHA != mergeM ||
		got.Stage != attempt.Stage {
		t.Fatalf("попытка = %s %q на %s, шаг = %+v; want результат подтверждён, коммит мержа %s", attempt.Stage, attempt.Reason,
			attempt.SHA, got, mergeM)
	}
	closure, err := s.st.Closure(context.Background(), attempt.ID)
	if err != nil || closure.MergeSHA != mergeM || closure.ResultAt.IsZero() {
		t.Errorf("Closure() = %+v, %v; want результат подтверждён на %s", closure, err, mergeM)
	}
	want := []mergeAsk{{repo: repo, number: 7, head: headA, method: github.MergeCommit}}
	if !reflect.DeepEqual(f.gh.merges, want) {
		t.Errorf("запросы мержа = %+v; want %+v", f.gh.merges, want)
	}
	if roles := f.rolesOfCommands(); len(roles) != 2 || roles[0] != runner.RoleDeveloper || roles[1] != runner.RoleReviewer {
		t.Errorf("роли вызовов = %q; want developer, reviewer — по одному", roles)
	}

	// The next rounds repeat neither the merge nor a call.
	s.round()
	s.round()
	if len(f.gh.merges) != 1 || len(f.roles.commands) != 2 || len(f.gh.closes) > 1 {
		t.Errorf("после повторных раундов запросов мержа %d, вызовов %d, закрытий %d; want 1, 2 и не больше одного",
			len(f.gh.merges), len(f.roles.commands), len(f.gh.closes))
	}
	if _, err := s.st.StepHold(context.Background(), attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("StepHold() после раундов error = %v; want %v: право свободно", err, store.ErrNotFound)
	}
}

// TestTheServiceWaitsForTheHumanWhereThePolicyWaits covers the flags of the human: with the
// policy by default the merge waits for the approval of the owner. The service brings the task
// to that wait, asks nothing of GitHub for the merge, and further rounds neither merge nor ask
// again: one open notice stands until the owner answers.
func TestTheServiceWaitsForTheHumanWhereThePolicyWaits(t *testing.T) {
	s := serviceFixtureOf(t, nil, true)
	f := s.fixture
	f.openPull(headA)
	s.round()
	block := verdictBlock(Pass, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, commentA)
	got := stepOf(t, s.round())
	if got.Stage != store.StageNeedsHuman || got.SHA != headA || len(f.gh.merges) != 0 {
		t.Fatalf("шаг = %+v, запросы мержа = %+v; want %s на %s с ожиданием владельца без запроса мержа",
			got, f.gh.merges, store.StageNeedsHuman, headA)
	}
	open := noticesOf(t, f)
	if len(open) != 1 || open[0].Kind != PRKind || open[0].State != store.NoticeOpen {
		t.Fatalf("обращения = %+v; want одно открытое обращение о мерже", open)
	}
	for i := 0; i < 3; i++ {
		if again := stepOf(t, s.round()); again.Stage != store.StageNeedsHuman {
			t.Fatalf("раунд без ответа = %+v; want %s", again, store.StageNeedsHuman)
		}
	}
	if again := noticesOf(t, f); len(again) != 1 || again[0].ID != open[0].ID || len(f.gh.merges) != 0 ||
		len(f.roles.commands) != 2 {
		t.Errorf("обращения после раундов = %+v, запросы мержа = %+v, вызовов %d; want то же обращение, ни одного запроса, 2 вызова",
			again, f.gh.merges, len(f.roles.commands))
	}
}

// TestTheServiceStartsOnWhatItDidNotFinish covers the start after a restart: a reserve that
// got no call yet gets its first call — one worktree and no second one on a later round —, and
// an attempt whose call a dead process left without a confirmed stop is checked by the next
// holder of the right before anything is repeated: no second developer, the stop is checked.
func TestTheServiceStartsOnWhatItDidNotFinish(t *testing.T) {
	t.Run("reserve without a call", func(t *testing.T) {
		s := serviceFixtureOf(t, autoPolicy, true)
		f := s.fixture
		f.openPull(headA)
		if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
			t.Fatalf("шаг = %+v; want %s на %s", got, store.StageWaitingPRCI, headA)
		}
		if len(f.roles.commands) != 1 || len(f.roles.assigned) != 1 {
			t.Fatalf("вызовов %d, назначений %d; want 1 и 1: резерв до первого вызова восстанавливается одной выдачей",
				len(f.roles.commands), len(f.roles.assigned))
		}
		// The next round goes on with the review of the commit: the reviewer is called, the worktree
		// stays the one.
		s.round()
		if roles := f.rolesOfCommands(); len(roles) != 2 || roles[0] != runner.RoleDeveloper ||
			roles[1] != runner.RoleReviewer || len(f.roles.assigned) != 1 {
			t.Errorf("после второго раунда роли = %q, назначений %d; want developer и reviewer в одном worktree", roles, len(f.roles.assigned))
		}
	})

	t.Run("call of a dead holder", func(t *testing.T) {
		s := serviceFixtureOf(t, autoPolicy, true)
		f := s.fixture
		f.openPull(headA)
		ctx := context.Background()
		// The dead process had assigned the worktree of the task and started the developer there.
		if _, err := s.st.SetWorkspace(ctx, s.task.ID, filepath.Join(s.worktrees, "issue-11"), "feature/11-issue"); err != nil {
			t.Fatalf("SetWorkspace() error = %v", err)
		}
		attempt := s.attempt
		call, err := s.st.StartCall(ctx, attempt.ID, runner.RoleDeveloper, "mark-dead")
		if err != nil {
			t.Fatalf("StartCall() error = %v", err)
		}
		call.State, call.Err, call.Session = store.CallUnknown, "остановка процесса и его потомков не подтверждена", "ses_developer"
		if err := s.st.FinishCall(ctx, call); err != nil {
			t.Fatalf("FinishCall() error = %v", err)
		}
		// The former process died with its right not freed; its term runs out before the next one.
		// The clock of the store stands still and the test moves it to the end of the term.
		clock := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
		s.st.Now = func() time.Time { return clock }
		former, _, err := s.st.TakeStep(ctx, attempt.ID, "dead-service", time.Minute)
		if err != nil {
			t.Fatalf("TakeStep() error = %v", err)
		}
		clock = former.ExpiresAt
		if got := stepOf(t, s.round()); got.Stage != store.StageReviewing || got.SHA != headA {
			t.Fatalf("шаг = %+v; want %s на %s после сверки: PR найден, CI прошёл, выдан только reviewer", got, store.StageReviewing, headA)
		}
		if roles := f.rolesOfCommands(); len(roles) != 1 || roles[0] != runner.RoleReviewer ||
			!reflect.DeepEqual(f.roles.rechecks, []int64{call.ID}) {
			t.Errorf("вызовы = %q, сверки = %v; want ни одного нового developer, один reviewer и сверка вызова %d",
				roles, f.roles.rechecks, call.ID)
		}
		if hold, err := s.st.StepHold(ctx, attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("StepHold() = %+v, %v; want %v: право освобождено после сверки", hold, err, store.ErrNotFound)
		}
	})
}

// TestTheServiceAndACommandDoNotPerformOneStepTwice is the race of the service and a command of
// the command line over one attempt: while the service leads the step, the command gets
// ErrStepTaken and performs nothing; when the round is over, the command gets the right.
func TestTheServiceAndACommandDoNotPerformOneStepTwice(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	ctx := context.Background()
	roles := &blockingRoles{Roles: f.roles, entered: make(chan struct{}, 1), release: make(chan struct{})}
	svc := s.serveWith(s.gh, roles)
	f.openPull(headA)
	done := make(chan RoundReport, 1)
	go func() {
		round, _ := svc.Round(ctx)
		done <- round
	}()
	select {
	case <-roles.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("служба не дошла до вызова роли за 30 с")
		close(roles.release)
		return
	}
	task, _ := s.taskOf()
	// The slot of the task belongs to the call the service is running: it is held, and the round
	// gives it back when the step ends in a wait.
	if !slotHeld(t, s, task.ID) {
		t.Error("слот свободен во время вызова роли; want принадлежит вызову службы")
	}
	var performed bool
	_, err := Hold(ctx, s.st, task.ID, StepLease{Owner: "cli", Term: time.Minute},
		func(context.Context, bool) (Result, error) {
			performed = true
			return Result{Stage: store.StageDone}, nil
		})
	if !errors.Is(err, ErrStepTaken) || performed {
		t.Errorf("Hold() команды = %v, шаг выполнен %t; want %v и ничего не выполнено", err, performed, ErrStepTaken)
	}
	close(roles.release)
	var round RoundReport
	select {
	case round = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("раунд службы не завершился за 30 с")
		return
	}
	if got := stepOf(t, round); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s", got, store.StageWaitingPRCI, headA)
	}
	if len(f.roles.commands) != 1 {
		t.Errorf("вызовов %d; want 1", len(f.roles.commands))
	}
	if slotHeld(t, s, task.ID) {
		t.Error("слот занят после раунда; want свободен: ожидание PR его не держит")
	}
	// The round freed the right: the command of the command line gets it and performs its step.
	performed = false
	if _, err := Hold(ctx, s.st, task.ID, StepLease{Owner: "cli", Term: time.Minute},
		func(context.Context, bool) (Result, error) {
			performed = true
			return Result{Stage: store.StageWaitingPR}, nil
		}); err != nil || !performed {
		t.Errorf("Hold() команды после раунда = %v, шаг выполнен %t; want шаг выполнен", err, performed)
	}
}

// TestTheServiceKeepsTheStorageFreeWhileItAsksGitHubAndCallsARole covers that the poll and the
// steps hold no transaction of the storage while they ask GitHub or call a role: the right to
// the step is a record, and every read and write of the storage is a short transaction. Another
// connection writes to the storage during a request of the poll and during a call of a role,
// and gets its write done at once.
func TestTheServiceKeepsTheStorageFreeWhileItAsksGitHubAndCallsARole(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, false)
	other, err := store.Open(s.dbPath)
	if err != nil {
		t.Fatalf("Open() второго соединения error = %v", err)
	}
	t.Cleanup(func() { other.Close() })
	var during [2]int
	var failed []error
	write := func(i int) {
		write, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		// A write of its own: the start of the coordinator marks the storage.
		if err := other.CoordinatorStarted(write); err != nil {
			failed = append(failed, fmt.Errorf("запись %d: %w", i, err))
			return
		}
		during[i]++
	}
	s.gh.asked = func() { write(0) }
	f := s.fixture
	f.openPull(headA)
	s.svc = s.serveWith(s.gh, hookedRoles{Roles: f.roles, inside: func() { write(1) }})
	s.round()
	for _, err := range failed {
		t.Errorf("второе соединение не записало во время работы службы: %v", err)
	}
	if during[0] == 0 || during[1] != 1 {
		t.Errorf("записей во время опроса %d, во время вызова роли %d; want запросы опроса и один вызов", during[0], during[1])
	}
}

// TestTheServiceReportsAHeldStepAndAFailedOne covers the round when it cannot act: a task whose
// right another process holds is reported as held and nothing is performed for it, and a step
// that fails for a cause that is not repeated is reported with it and leaves the attempt where
// it stood; the right is free again and the next round goes on.
func TestTheServiceReportsAHeldStepAndAFailedOne(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	ctx := context.Background()
	_, attempt := s.taskOf()
	if _, _, err := s.st.TakeStep(ctx, attempt.ID, "another-process", time.Minute); err != nil {
		t.Fatalf("TakeStep() error = %v", err)
	}
	round := s.round()
	if got := stepOf(t, round); !got.Held || got.Stage != "" || len(f.roles.commands) != 0 {
		t.Fatalf("шаг = %+v, вызовов %d; want право у другого процесса и ничего не выполнено", got, len(f.roles.commands))
	}
	if err := s.st.ReleaseStep(ctx, attempt.ID, "another-process"); err != nil {
		t.Fatalf("ReleaseStep() error = %v", err)
	}

	f.gh.headErr = errors.New("ответ GitHub о PR не разобран")
	round, err := s.svc.Round(ctx)
	if err != nil {
		t.Fatalf("Round() error = %v", err)
	}
	got := round.Steps[0]
	if got.Held || got.Error == "" || !strings.Contains(got.Error, "не разобран") {
		t.Fatalf("шаг = %+v; want ошибка шага с причиной отказа GitHub", got)
	}
	if now, err := s.st.ActiveAttempt(ctx, attempt.ID); err != nil || now.Stage != store.StageDeveloping {
		t.Errorf("попытка = %+v, %v; want %s: сбой оставил попытку где она стояла", now, err, store.StageDeveloping)
	}
	if hold, err := s.st.StepHold(ctx, attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("StepHold() после сбоя = %+v, %v; want %v: право освобождено и после сбоя", hold, err, store.ErrNotFound)
	}

	// GitHub answers again: the next round performs the step.
	f.gh.headErr = nil
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI {
		t.Fatalf("шаг = %+v; want %s", got, store.StageWaitingPRCI)
	}
}
