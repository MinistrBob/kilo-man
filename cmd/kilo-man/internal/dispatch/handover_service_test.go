package dispatch

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// manyGitHub is the fake GitHub of the service with more than one issue of the label: Issue,
// IssueEvents and IssueLabels answer by the number of the issue, and PullRequestByHead finds the
// pull request of the branch of the task. pulls holds the pull requests the developer opened, by
// the number of the issue of the task; labeled holds the issues the poll lists.
type manyGitHub struct {
	*serviceGitHub
	labeled  []int
	issues   map[int]github.Issue
	pulls    map[int]github.PullRequest
	blockers map[int][]github.Issue // the predecessors of an issue by its number
	bodies   map[int]string         // the body of an issue by its number, before the body of all
	events   map[int][]github.Event // the history of an issue by its number; without an entry — the label event alone
}

func (m *manyGitHub) issue(number int) github.Issue {
	issue := github.Issue{RepoID: "R_kgDOB", IssueID: fmt.Sprintf("I_%d", number), Number: number,
		Title: fmt.Sprintf("Задача %d", number), Body: issueBody}
	if body, ok := m.bodies[number]; ok {
		issue.Body = body
	}
	issue.URL = fmt.Sprintf("https://github.com/example/tp/issues/%d", number)
	issue.State, issue.Author, issue.UpdatedAt = "open", "MinistrBob", labeledAt
	return issue
}

func (m *manyGitHub) LabeledIssues(context.Context, string, string) ([]github.Issue, error) {
	listed := make([]github.Issue, 0, len(m.labeled))
	for _, number := range m.labeled {
		listed = append(listed, github.Issue{RepoID: "R_kgDOB", IssueID: fmt.Sprintf("I_%d", number), Number: number})
	}
	return listed, nil
}

func (m *manyGitHub) Issue(_ context.Context, _ string, number int) (github.Issue, error) {
	return m.issues[number], nil
}

// PullRequestState and IssueState answer by the number, as the fake with one task cannot: the
// state of the pull request opened for the issue of the number, or ErrNotFound before it was
// opened, and the state of that issue.
func (m *manyGitHub) PullRequestState(_ context.Context, _ string, number int) (github.PullRequest, error) {
	for _, pull := range m.pulls {
		if pull.Number == number {
			return pull, nil
		}
	}
	return github.PullRequest{}, fmt.Errorf("%w", github.ErrNotFound)
}

func (m *manyGitHub) IssueState(_ context.Context, _ string, number int) (github.Issue, error) {
	return m.issues[number], nil
}

func (m *manyGitHub) IssueEvents(_ context.Context, _ string, number int) ([]github.Event, error) {
	if events, ok := m.events[number]; ok {
		return events, nil
	}
	return []github.Event{{ID: "LE_1", Kind: github.EventLabeled, Actor: "MinistrBob", Label: queue.DefaultLabel,
		At: labeledAt}}, nil
}

func (m *manyGitHub) IssueLabels(context.Context, string, int) ([]string, error) {
	return []string{queue.DefaultLabel}, nil
}

// BlockedBy answers the predecessors the test named by the number of the issue.
func (m *manyGitHub) BlockedBy(_ context.Context, _ string, number int) ([]github.Issue, error) {
	if m.asked != nil {
		m.asked()
	}
	return m.blockers[number], nil
}

func (m *manyGitHub) PullRequestByHead(_ context.Context, _ string, head, base string) (github.PullRequest, error) {
	for number, pull := range m.pulls {
		if pull.HeadBranch == fmt.Sprintf("feature/%d-issue", number) && pull.BaseBranch == base {
			return pull, nil
		}
	}
	return github.PullRequest{}, fmt.Errorf("%w", github.ErrNotFound)
}

// handedFixture is the service fixture with an executor that hands its calls over to the executor
// of the call, as the runner does for the service, and with slots slots for as many issues.
func handedFixture(t *testing.T, slots int, issues ...int) (*serviceFixture, *manyGitHub) {
	t.Helper()
	s := serviceFixtureOf(t, nil, false)
	many := &manyGitHub{serviceGitHub: s.gh, labeled: issues, issues: map[int]github.Issue{},
		pulls: map[int]github.PullRequest{}, events: map[int][]github.Event{}}
	for _, number := range issues {
		many.issues[number] = many.issue(number)
	}
	s.cfg.Slots = slots
	s.roles.handed = true
	s.svc = s.serveWith(many, s.roles)
	return s, many
}

// runningCalls returns the calls of the store whose process is not confirmed stopped.
func (s *serviceFixture) runningCalls(t *testing.T) []store.Call {
	t.Helper()
	calls, err := s.st.UnconfirmedCalls(context.Background())
	if err != nil {
		t.Fatalf("UnconfirmedCalls() error = %v", err)
	}
	return calls
}

// attemptOfIssue returns the active attempt of the task of the issue of the number.
func (s *serviceFixture) attemptOfIssue(t *testing.T, number int) (store.Task, store.Attempt) {
	t.Helper()
	task, err := s.st.Task(context.Background(), "R_kgDOB", fmt.Sprintf("I_%d", number))
	if err != nil {
		t.Fatalf("Task(issue %d) error = %v", number, err)
	}
	attempt, err := s.st.ActiveAttempt(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("ActiveAttempt(issue %d) error = %v", number, err)
	}
	return task, attempt
}

func TestTheRoundEndsAtOnceWhileTheHandedOverCallWorks(t *testing.T) {
	// The step of the developing task hands the call over to the executor and ends at once;
	// the round reports the role as still working and goes on. Every later round ends as fast
	// while the call works and issues no second call. Once the executor ended the call and
	// opened the pull request, the round takes the result up as the result of the call the step
	// made: the journal names the call in the stage of the wait for its checks, with no entry
	// about an interruption and no second call of the developer.
	s, many := handedFixture(t, 3, 11)

	began := time.Now()
	first := s.round()
	if passed := time.Since(began); passed > 5*time.Second {
		t.Fatalf("раунд шёл %s; want конец сразу после передачи вызова", passed)
	}
	task, attempt := s.attemptOfIssue(t, 11)
	step := stepOfTask(t, first, task.ID)
	if step.Stage != store.StageDeveloping || step.Reason != RoleRunning {
		t.Fatalf("шаг = %+v; want %s с причиной %q", step, store.StageDeveloping, RoleRunning)
	}
	running := s.runningCalls(t)
	if len(running) != 1 || running[0].State != store.CallActive || running[0].Role != "developer" ||
		running[0].PostedAt.IsZero() {
		t.Fatalf("работающие вызовы = %+v; want один активный вызов developer со временем передачи", running)
	}
	for round := 0; round < 3; round++ {
		began = time.Now()
		again := s.round()
		if passed := time.Since(began); passed > 5*time.Second {
			t.Fatalf("раунд при работающем вызове шёл %s; want конец сразу", passed)
		}
		if step := stepOfTask(t, again, task.ID); step.Stage != store.StageDeveloping || step.Reason != RoleRunning {
			t.Fatalf("шаг при работающем вызове = %+v; want %s с причиной %q", step, store.StageDeveloping, RoleRunning)
		}
	}
	if commands := s.roles.commands; len(commands) != 1 {
		t.Fatalf("команды исполнителю = %+v; want одна: работающий вызов не выдаётся заново", commands)
	}
	if len(s.runningCalls(t)) != 1 {
		t.Fatalf("работающих вызовов %d; want 1", len(s.runningCalls(t)))
	}
	_, during := s.attemptOfIssue(t, 11)
	if during.ID != attempt.ID || during.Reason != "" {
		t.Fatalf("попытка во время вызова = %+v; want та же попытка без записи причины", during)
	}

	// The role ended and opened the pull request: the round takes the call up.
	many.pulls[11] = github.PullRequest{Number: 21, State: "open", HeadBranch: "feature/11-issue",
		BaseBranch: base, HeadSHA: headA, BaseSHA: baseHead, URL: prURL}
	call := running[0]
	if err := s.roles.end(call, "ses_developer", ""); err != nil {
		t.Fatalf("end() error = %v", err)
	}
	ended := s.round()
	step = stepOfTask(t, ended, task.ID)
	if step.Stage != store.StageWaitingPRCI || step.SHA != headA || !s.roles.Launched(call.ID) {
		t.Fatalf("шаг после конца вызова = %+v; want %s на %s: вызов подхвачен как результат шага",
			step, store.StageWaitingPRCI, headA)
	}
	if commands := s.roles.commands; len(commands) != 1 {
		t.Fatalf("команды исполнителю после конца вызова = %+v; want одна: второй developer не выдавался", commands)
	}
	events, err := s.st.Events(context.Background(), attempt.ID)
	if err != nil {
		t.Fatalf("Events() error = %v", err)
	}
	for _, event := range events {
		if event.Kind == store.EventInterrupt {
			t.Errorf("журнал = %+v; want без записи о прерывании: вызов не был прерван", events)
		}
	}
	if len(events) != 1 || events[0].CallID != call.ID || events[0].Stage != store.StageWaitingPRCI {
		t.Errorf("журнал = %+v; want одна запись %s с именем вызова %d", events, store.StageWaitingPRCI, call.ID)
	}
}

func TestThreeTasksRunThreeCallsAtOnce(t *testing.T) {
	// Three issues carry the label and three slots are free: one round reserves all three and
	// hands a call of the developer over for each — three calls work at once, each in its slot,
	// and the round ends without waiting for any of them.
	s, _ := handedFixture(t, 3, 11, 12, 13)

	round := s.round()
	if round.Poll == nil || len(round.Steps) != 3 {
		t.Fatalf("раунд = %+v; want опрос и три шага", round)
	}
	running := s.runningCalls(t)
	if len(running) != 3 {
		t.Fatalf("работающие вызовы = %+v; want три", running)
	}
	for _, number := range []int{11, 12, 13} {
		task, _ := s.attemptOfIssue(t, number)
		if step := stepOfTask(t, round, task.ID); step.Stage != store.StageDeveloping ||
			step.Reason != RoleRunning {
			t.Errorf("шаг задачи issue %d = %+v; want %s с причиной %q", number, step, store.StageDeveloping, RoleRunning)
		}
	}
	if commands := s.roles.commands; len(commands) != 3 {
		t.Errorf("команды исполнителю = %d; want три — по одной на задачу", len(commands))
	}
	slots := map[int]bool{}
	for _, call := range running {
		slot, err := s.st.Slot(context.Background(), call.AttemptID)
		if err != nil {
			t.Fatalf("Slot(попытка %d) error = %v", call.AttemptID, err)
		}
		if slots[slot.Number] {
			t.Errorf("слот %d занят двумя вызовами", slot.Number)
		}
		slots[slot.Number] = true
	}
}

func TestThePollReservesAnIssueWhileTheHandedOverCallsWork(t *testing.T) {
	// Two calls work when a third issue gets the label. The next round polls the label all the
	// same, finds the free third slot, reserves the issue and hands a call over for it: the
	// poll waits for no call, and a slot is taken as soon as it is free.
	s, many := handedFixture(t, 3, 11, 12)
	first := s.round()
	if running := s.runningCalls(t); len(running) != 2 {
		t.Fatalf("работающие вызовы после первого раунда = %+v; want два", running)
	}

	// The third issue gets the label while the two calls work.
	many.labeled = []int{11, 12, 13}
	many.issues[13] = many.issue(13)
	second := s.round()
	if second.Poll == nil {
		t.Fatalf("раунд = %+v; want опрос метки при работающих вызовах", second)
	}
	running := s.runningCalls(t)
	if len(running) != 3 {
		t.Fatalf("работающие вызовы = %+v; want три: issue 13 зарезервирован в свободный слот; опрос = %+v, раунд = %+v",
			running, second.Poll, second.Steps)
	}
	task, attempt := s.attemptOfIssue(t, 13)
	if step := stepOfTask(t, second, task.ID); step.Stage != store.StageDeveloping ||
		step.Reason != RoleRunning {
		t.Errorf("шаг issue 13 = %+v; want %s с причиной %q", step, store.StageDeveloping, RoleRunning)
	}
	if attempt.Stage != store.StageDeveloping {
		t.Errorf("попытка issue 13 = %+v; want %s", attempt, store.StageDeveloping)
	}
	// The fourth issue waits for a slot: all three are taken, and nothing is reserved for it.
	many.labeled = []int{11, 12, 13, 14}
	s.round()
	if len(s.runningCalls(t)) != 3 {
		t.Fatalf("работающие вызовы = %+v; want три: четвёртый issue ждёт слот", s.runningCalls(t))
	}
	if _, err := s.st.Task(context.Background(), "R_kgDOB", "I_14"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("задача issue 14 = %v; want %v: без свободного слота ничего не резервируется",
			err, store.ErrNotFound)
	}
	_ = first
}
