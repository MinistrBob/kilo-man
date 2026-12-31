package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// putAt is the moment the label was put on the issue in the tests of the poll.
var putAt = time.Date(2026, 12, 16, 16, 0, 29, 0, time.UTC)

// labeled and unlabeled are the events of the label in the history of an issue, by their
// number, the account that caused them, the label and the time.
func labeled(id int, actor, label string, at time.Time) github.Event {
	return github.Event{ID: fmt.Sprintf("LE_%d", id), Kind: github.EventLabeled, Actor: actor, Label: label, At: at}
}

func unlabeled(id int, actor, label string, at time.Time) github.Event {
	return github.Event{ID: fmt.Sprintf("LE_%d", id), Kind: github.EventUnlabeled, Actor: actor, Label: label, At: at}
}

// pollStandIn is GitHub for the poll: the stand-in of the issue and the answers about the
// label, until the test changes them. An issue the maps do not name carries the default label
// and no predecessor, and its history is empty. The poll reads the issue and its predecessors
// twice — to verify them and right before the reserve —; from the second reading on the answers
// are what again and againBlockers make of them.
type pollStandIn struct {
	*standIn
	body          string
	bodies        map[int]string // the body of one issue by its number, before the body of all
	listed        []github.Issue
	listErr       error
	asked         string
	listCalls     int
	events        map[int][]github.Event
	eventsErr     error
	blockers      map[int][]github.Issue
	blockersErr   error
	labels        map[int][]string
	labelsErr     error
	labelCalls    int
	issueReads    int
	blockerReads  int
	again         func(issue github.Issue) github.Issue
	againBlockers func(blockers []github.Issue) []github.Issue
	unreadable    map[int]error
}

func (s *pollStandIn) Issue(ctx context.Context, repo string, number int) (github.Issue, error) {
	issue, err := s.standIn.Issue(ctx, repo, number)
	s.issueReads++
	if err != nil {
		return issue, err
	}
	if s.body != "" {
		issue.Body = s.body
	}
	if body, ok := s.bodies[number]; ok {
		issue.Body = body
	}
	if s.issueReads >= 2 && s.again != nil {
		issue = s.again(issue)
	}
	return issue, nil
}

func (s *pollStandIn) LabeledIssues(_ context.Context, _ string, label string) ([]github.Issue, error) {
	s.listCalls++
	s.asked = label
	return s.listed, s.listErr
}

func (s *pollStandIn) IssueEvents(_ context.Context, _ string, number int) ([]github.Event, error) {
	if err := s.unreadable[number]; err != nil {
		return nil, err
	}
	return s.events[number], s.eventsErr
}

// BlockedBy answers the predecessors the test named, and from the second reading on — the one
// the reserve makes right before it — what againBlockers makes of them.
func (s *pollStandIn) BlockedBy(_ context.Context, _ string, number int) ([]github.Issue, error) {
	s.blockerReads++
	blockers := s.blockers[number]
	if s.blockerReads >= 2 && s.againBlockers != nil {
		blockers = s.againBlockers(blockers)
	}
	return blockers, s.blockersErr
}

func (s *pollStandIn) IssueLabels(_ context.Context, _ string, number int) ([]string, error) {
	s.labelCalls++
	if labels, ok := s.labels[number]; ok {
		return labels, s.labelsErr
	}
	return []string{DefaultLabel}, s.labelsErr
}

// pollStandInOf returns GitHub for the poll over the project of the fixture: the old issue 7
// without a milestone is listed, with the label put by the initiator at putAt and the issue
// unchanged since.
func pollStandInOf(f *fixture) *pollStandIn {
	f.gh.updated = putAt
	return &pollStandIn{standIn: f.gh,
		listed: []github.Issue{{IssueID: "I_7", Number: 7, Title: "Старая issue без вехи",
			URL: "https://github.com/example/tp/issues/7", State: "open", UpdatedAt: putAt}},
		events: map[int][]github.Event{7: {labeled(1, "MinistrBob", DefaultLabel, putAt)}}}
}

// pollFixture prepares the project of the reserve with GitHub of the poll and the input that
// takes one slot by the default label.
func pollFixture(t *testing.T) (*fixture, *pollStandIn, PollInput) {
	t.Helper()
	f := reserveFixture(t, nil)
	return f, pollStandInOf(f), PollInput{Project: "example/tp", Slots: 1}
}

// empty tells whether the report carries neither a label nor an outcome: the poll returned an
// error and decided nothing.
func empty(report Report) bool {
	return report.Label == "" && report.Outcomes == nil
}

// pollOf polls the project of the fixture with one slot by the default label.
func pollOf(t *testing.T, f *fixture, gh *pollStandIn) (Report, error) {
	t.Helper()
	return Poll(context.Background(), f.st, gh, PollInput{Project: "example/tp", Slots: 1})
}

// inputOf reads the record of the input of the issue number with the default label.
func inputOf(t *testing.T, f *fixture, number int) store.Input {
	t.Helper()
	in, err := f.st.Input(context.Background(), "R_kgDOB", fmt.Sprintf("I_%d", number), DefaultLabel)
	if err != nil {
		t.Fatalf("Input(%d) error = %v", number, err)
	}
	return in
}

// listed adds the issue number to the list of GitHub with the label put by the initiator and
// the issue unchanged since.
func (s *pollStandIn) listedWithTheLabel(number int) {
	s.listed = append(s.listed, github.Issue{IssueID: fmt.Sprintf("I_%d", number), Number: number, State: "open",
		URL: fmt.Sprintf("https://github.com/example/tp/issues/%d", number), UpdatedAt: putAt})
	s.events[number] = []github.Event{labeled(number, "MinistrBob", DefaultLabel, putAt)}
}

// TestPollIssuesTheOldIssueWithoutMilestoneAtTheNextSuccessfulPoll covers the first example
// of the contract: the old issue without a milestone is issued at the nearest successful
// poll. While GitHub does not answer, the poll returns the error and decides nothing; when it
// answers, the issue is reserved and its input keeps the event the issue was confirmed by and
// the revision of the task.
func TestPollIssuesTheOldIssueWithoutMilestoneAtTheNextSuccessfulPoll(t *testing.T) {
	f, gh, in := pollFixture(t)
	ctx := context.Background()
	gh.listErr = github.ErrUnavailable
	if report, err := Poll(ctx, f.st, gh, in); !errors.Is(err, github.ErrUnavailable) || !empty(report) {
		t.Errorf("Poll() без ответа GitHub = %+v, %v; want пустой отчёт и %v", report, err, github.ErrUnavailable)
	}
	if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
		t.Errorf("без ответа GitHub задачи %d; want 0: опрос ничего не решает", tasks)
	}
	if _, err := f.st.Input(ctx, "R_kgDOB", "I_7", DefaultLabel); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Input() без ответа GitHub error = %v; want %v", err, store.ErrNotFound)
	}

	gh.listErr = nil
	report, err := pollOf(t, f, gh)
	if err != nil || report.Label != DefaultLabel || len(report.Outcomes) != 1 {
		t.Fatalf("Poll() = %+v, %v; want отчёт по метке %q с одним исходом", report, err, DefaultLabel)
	}
	outcome := report.Outcomes[0]
	if outcome.Number != 7 || outcome.State != OutcomeReserved || outcome.Reason != "" || outcome.Task != 1 ||
		outcome.Attempt != 1 || outcome.Slot == nil || *outcome.Slot != 1 {
		t.Errorf("Poll().Outcomes[0] = %+v; want issue 7 зарезервирована: задача 1, попытка 1, слот 1", outcome)
	}
	input := inputOf(t, f, 7)
	if input.State != store.InputReserved || input.Reason != "" || input.AttemptID != outcome.Attempt ||
		input.EventID != "LE_1" || !input.EventAt.Equal(putAt) || input.Actor != "MinistrBob" ||
		input.Label != DefaultLabel || input.Number != 7 || input.Revision != revision("## Критерии приёмки") {
		t.Errorf("Input(7) = %+v; want зарезервированный вход с событием LE_1 и редакцией тела issue", input)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после опроса задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
	}
}

// TestPollReadsTheWholeListOldestFirst covers the whole list: every issue of the list gets its
// outcome, oldest first; the issue that finds the slots busy is not issued and its input
// keeps the cause, and it is issued by the next poll once a slot is free, while the issue
// issued before is repeated and not created again.
func TestPollReadsTheWholeListOldestFirst(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	gh.listedWithTheLabel(8)
	gh.listedWithTheLabel(9)
	report, err := pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 3 {
		t.Fatalf("Poll() = %+v, %v; want три исхода", report, err)
	}
	first := report.Outcomes[0]
	if first.Number != 7 || first.State != OutcomeReserved || first.Slot == nil || *first.Slot != 1 {
		t.Errorf("Poll().Outcomes[0] = %+v; want issue 7 зарезервирована в слоте 1", first)
	}
	for i, outcome := range report.Outcomes[1:] {
		if outcome.Number != 8+i || outcome.State != OutcomeBlocked || !strings.Contains(outcome.Reason, "нет свободного слота") ||
			outcome.Task != 0 || outcome.Slot != nil {
			t.Errorf("Poll().Outcomes[%d] = %+v; want issue %d заблокирована занятым слотом", i+1, outcome, 8+i)
		}
	}
	if busy := inputOf(t, f, 8); busy.State != store.InputBlocked || !strings.Contains(busy.Reason, "нет свободного слота") ||
		busy.AttemptID != 0 || busy.EventID != "LE_8" {
		t.Errorf("Input(8) = %+v; want заблокированный вход с причиной и событием", busy)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после опроса задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
	}

	if err := f.st.ReleaseSlot(ctx, first.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	report, err = pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 3 {
		t.Fatalf("Poll() повторно = %+v, %v; want три исхода", report, err)
	}
	repeated, second, third := report.Outcomes[0], report.Outcomes[1], report.Outcomes[2]
	if repeated.State != OutcomeRepeated || repeated.Task != first.Task || repeated.Attempt != first.Attempt ||
		repeated.Slot != nil || repeated.Reason != "" {
		t.Errorf("Poll() повторно, issue 7 = %+v; want повтор задачи %d и попытки %d без слота", repeated, first.Task, first.Attempt)
	}
	if second.State != OutcomeReserved || second.Task == first.Task || second.Attempt == first.Attempt || second.Slot == nil ||
		*second.Slot != 1 {
		t.Errorf("Poll() повторно, issue 8 = %+v; want новая задача в слоте 1", second)
	}
	if third.State != OutcomeBlocked || !strings.Contains(third.Reason, "нет свободного слота") {
		t.Errorf("Poll() повторно, issue 9 = %+v; want заблокирована занятым слотом", third)
	}
	if issued := inputOf(t, f, 8); issued.State != store.InputReserved || issued.AttemptID != second.Attempt {
		t.Errorf("Input(8) после выдачи = %+v; want зарезервированный вход с попыткой %d", issued, second.Attempt)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 2 || attempts != 2 || active != 2 || slots != 1 {
		t.Errorf("после повторного опроса задачи %d, попытки %d, активные %d, слоты %d; want 2, 2, 2, 1", tasks, attempts, active, slots)
	}
}

// TestPollTakesTheIssuesByTheLabelOfTheProject covers the label the project names: the list is
// asked by that label, an issue is confirmed by an event of that label alone, and the record
// of the input names it. Without the label the poll takes the default one.
func TestPollTakesTheIssuesByTheLabelOfTheProject(t *testing.T) {
	f, gh, in := pollFixture(t)
	in.Label = "tp:go"
	gh.labels = map[int][]string{7: {"tp:go"}}

	// The event of the default label does not confirm an issue taken by another label.
	report, err := Poll(context.Background(), f.st, gh, in)
	if gh.asked != "tp:go" || report.Label != "tp:go" || err != nil || len(report.Outcomes) != 1 ||
		report.Outcomes[0].State != OutcomeBlocked || !strings.Contains(report.Outcomes[0].Reason, `метки "tp:go"`) {
		t.Errorf("Poll(метка tp:go) = %+v, %v по метке %q; want заблокированная issue 7 без события метки", report, err, gh.asked)
	}
	if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
		t.Errorf("без события метки задачи %d; want 0", tasks)
	}

	gh.events[7] = []github.Event{labeled(1, "MinistrBob", "tp:go", putAt)}
	report, err = Poll(context.Background(), f.st, gh, in)
	if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeReserved {
		t.Fatalf("Poll(метка tp:go) с событием = %+v, %v; want issue 7 зарезервирована", report, err)
	}
	if input, err := f.st.Input(context.Background(), "R_kgDOB", "I_7", "tp:go"); err != nil ||
		input.State != store.InputReserved || input.Label != "tp:go" {
		t.Errorf("Input(7, tp:go) = %+v, %v; want зарезервированный вход по метке tp:go", input, err)
	}
}

// TestThePollTakesTheIssuesByTheEffectiveLabelOfTheProject covers change 003, sections 1 and 3,
// for the label: the poll takes the issues by the effective label of the project when the input
// names none — the one its policy names, else the one the file of the defaults of the
// installation names, else the value built into the program —. The list is asked by it, the issue
// is confirmed by an event of it, the reserve checks it right before the task is created, and the
// record of the input names it alone. The label the input names stands over both files, as the
// flag of the service does.
func TestThePollTakesTheIssuesByTheEffectiveLabelOfTheProject(t *testing.T) {
	// withTheLabel adds the key label to the policy of the project.
	withTheLabel := func(label string) func(string) string {
		return func(content string) string {
			return strings.Replace(content, `"reviewer": "reviewer-bot",`,
				`"reviewer": "reviewer-bot",`+"\n\t"+`"label": "`+label+`",`, 1)
		}
	}
	for _, tc := range []struct {
		name     string
		policy   string // the label the policy of the project names; empty for no key
		defaults string // the content of the file of the defaults; empty for no file
		named    string // the label the input names; empty for none
		want     string
	}{
		{name: "the policy names it over the defaults", policy: "km:ready", defaults: `{"label": "km:defaults"}`,
			want: "km:ready"},
		{name: "the defaults name it", defaults: `{"label": "km:defaults"}`, want: "km:defaults"},
		{name: "neither file names it", want: DefaultLabel},
		{name: "the input names it over both", policy: "km:ready", defaults: `{"label": "km:defaults"}`, named: "tp:go",
			want: "tp:go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var edit func(string) string
			if tc.policy != "" {
				edit = withTheLabel(tc.policy)
			}
			f := reserveFixture(t, edit)
			if tc.defaults != "" {
				if err := os.WriteFile(policy.DefaultsPath(f.db), []byte(tc.defaults), 0644); err != nil {
					t.Fatal(err)
				}
			}
			gh := pollStandInOf(f)
			// The issue carries the label that acts and was confirmed by its event alone.
			gh.labels = map[int][]string{7: {tc.want}}
			gh.events[7] = []github.Event{labeled(1, "MinistrBob", tc.want, putAt)}
			in := PollInput{Project: "example/tp", Slots: 1, Label: tc.named}

			report, err := Poll(context.Background(), f.st, gh, in)
			if err != nil || gh.asked != tc.want || report.Label != tc.want || len(report.Outcomes) != 1 ||
				report.Outcomes[0].State != OutcomeReserved || gh.labelCalls != 1 {
				t.Fatalf("Poll() = %+v, %v по метке %q, чтений меток %d; want отчёт по метке %q и issue 7, зарезервированная "+
					"после проверки метки перед резервом", report, err, gh.asked, gh.labelCalls, tc.want)
			}
			input, err := f.st.Input(context.Background(), "R_kgDOB", "I_7", tc.want)
			if err != nil || input.State != store.InputReserved || input.Label != tc.want || input.EventID != "LE_1" {
				t.Errorf("Input(7, %s) = %+v, %v; want зарезервированный вход по метке %q с событием LE_1", tc.want, input, err, tc.want)
			}
			for _, other := range []string{"km:ready", "km:defaults", DefaultLabel} {
				if other == tc.want {
					continue
				}
				if _, err := f.st.Input(context.Background(), "R_kgDOB", "I_7", other); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("Input(7, %s) error = %v; want %v: запись входа одна — по действующей метке", other, err, store.ErrNotFound)
				}
			}
			if tasks, _, _, _ := counts(t, f.db); tasks != 1 {
				t.Errorf("задачи %d; want 1", tasks)
			}
		})
	}
}

// TestPollRefusesTheLabelOfAStranger covers the author of the label: the label put by an
// account that is not a trusted initiator of the policy does not issue the issue, and the
// input keeps the cause with the author. A new label put by the initiator after that confirms
// the issue.
func TestPollRefusesTheLabelOfAStranger(t *testing.T) {
	f, gh, _ := pollFixture(t)
	gh.events[7] = []github.Event{labeled(1, "stranger", DefaultLabel, putAt)}
	report, err := pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
		!strings.Contains(report.Outcomes[0].Reason, "посторонний") || !strings.Contains(report.Outcomes[0].Reason, "stranger") {
		t.Errorf("Poll() с чужой меткой = %+v, %v; want issue 7 заблокирована причиной о постороннем stranger", report, err)
	}
	if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
		t.Errorf("после чужой метки задачи %d, попытки %d, слоты %d; want 0, 0, 0", tasks, attempts, slots)
	}
	if input := inputOf(t, f, 7); input.State != store.InputBlocked || input.Actor != "stranger" ||
		input.EventID != "LE_1" || input.Revision != "" || !strings.Contains(input.Reason, "посторонний") {
		t.Errorf("Input(7) = %+v; want заблокированный вход с автором stranger и причиной", input)
	}

	// The initiator takes the label off and puts it again: the last event confirms the issue.
	again := putAt.Add(2 * time.Minute)
	gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, putAt.Add(time.Minute)),
		labeled(3, "MinistrBob", DefaultLabel, again))
	gh.listed[0].UpdatedAt, f.gh.updated = again, again
	report, err = pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeReserved {
		t.Fatalf("Poll() после нового подтверждения = %+v, %v; want issue 7 зарезервирована", report, err)
	}
	if input := inputOf(t, f, 7); input.State != store.InputReserved || input.EventID != "LE_3" ||
		input.Actor != "MinistrBob" || !input.EventAt.Equal(again) {
		t.Errorf("Input(7) = %+v; want зарезервированный вход по событию LE_3 инициатора", input)
	}
}

// TestPollTakesTheIssueChangedOnlyBeforeTheConfirmation covers the revision of the task: the
// issue changed after the label was put is not issued — the change needs a new confirmation —,
// the one changed before or in the second of the label is issued, and the one whose time of
// change GitHub does not name is not: its revision cannot be checked.
func TestPollTakesTheIssueChangedOnlyBeforeTheConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changed time.Time
		want    string
		cause   string
	}{
		{name: "changed after the label", changed: putAt.Add(time.Second), want: OutcomeBlocked, cause: "нового подтверждения"},
		{name: "changed in the second of the label", changed: putAt, want: OutcomeReserved},
		{name: "changed before the label", changed: putAt.Add(-time.Hour), want: OutcomeReserved},
		{name: "time of the change unknown", changed: time.Time{}, want: OutcomeBlocked, cause: "не называет времени"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			f.gh.updated, gh.listed[0].UpdatedAt = tc.changed, tc.changed
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != tc.want {
				t.Fatalf("Poll() = %+v, %v; want issue 7 в состоянии %s", report, err, tc.want)
			}
			if tc.cause == "" {
				return
			}
			if !strings.Contains(report.Outcomes[0].Reason, tc.cause) ||
				!strings.Contains(inputOf(t, f, 7).Reason, tc.cause) {
				t.Errorf("причина = %q; want причину с %q в исходе и во входе", report.Outcomes[0].Reason, tc.cause)
			}
			if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
				t.Errorf("задачи %d; want 0: правка после события не выдаётся", tasks)
			}
		})
	}
}

// TestPollTakesANewConfirmationAfterAChange covers the way out of a change after the label: the
// label taken off and put again after the change confirms the new revision, and the input
// keeps the revision that was issued.
func TestPollTakesANewConfirmationAfterAChange(t *testing.T) {
	f, gh, _ := pollFixture(t)
	changed := putAt.Add(time.Hour)
	f.gh.updated, gh.listed[0].UpdatedAt = changed, changed
	report, err := pollOf(t, f, gh)
	if err != nil || report.Outcomes[0].State != OutcomeBlocked {
		t.Fatalf("Poll() после правки = %+v, %v; want заблокированная issue 7", report, err)
	}

	again := changed.Add(time.Hour)
	gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, changed.Add(time.Minute)),
		labeled(3, "MinistrBob", DefaultLabel, again))
	f.gh.updated, gh.listed[0].UpdatedAt = again, again
	gh.body = "## Критерии приёмки\n\n- новый критерий"
	report, err = pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeReserved {
		t.Fatalf("Poll() после нового подтверждения = %+v, %v; want issue 7 зарезервирована", report, err)
	}
	if input := inputOf(t, f, 7); input.EventID != "LE_3" || input.Revision != revision(gh.body) {
		t.Errorf("Input(7) = %+v; want событие LE_3 и редакция тела после нового подтверждения", input)
	}
}

// TestPollRefusesWhatCannotBeChecked covers the events that cannot confirm an issue: no event
// of the label, an event without an author, an event of another label. The issue is not
// issued and the input keeps the cause. When GitHub cannot be asked at all, the poll returns
// the error and keeps no decision.
func TestPollRefusesWhatCannotBeChecked(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []github.Event
		cause  string
	}{
		{name: "no event of the label", events: nil, cause: "нет события постановки метки"},
		{name: "event without an author", events: []github.Event{labeled(1, "", DefaultLabel, putAt)}, cause: "не называет автора"},
		{name: "event of another label", events: []github.Event{labeled(1, "MinistrBob", "status:review", putAt)},
			cause: "нет события постановки метки"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			gh.events[7] = tc.events
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
				!strings.Contains(report.Outcomes[0].Reason, tc.cause) {
				t.Errorf("Poll() = %+v, %v; want issue 7 заблокирована причиной %q", report, err, tc.cause)
			}
			if input := inputOf(t, f, 7); input.State != store.InputBlocked || !strings.Contains(input.Reason, tc.cause) {
				t.Errorf("Input(7) = %+v; want заблокированный вход с причиной %q", input, tc.cause)
			}
			if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
				t.Errorf("задачи %d; want 0", tasks)
			}
		})
	}

	f, gh, _ := pollFixture(t)
	for _, tc := range []struct {
		name   string
		refuse func()
	}{
		{name: "events cannot be read", refuse: func() { gh.eventsErr = github.ErrUnavailable }},
		{name: "predecessors cannot be read", refuse: func() { gh.blockersErr = github.ErrUnavailable }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.refuse()
			if report, err := pollOf(t, f, gh); !errors.Is(err, github.ErrUnavailable) || !empty(report) {
				t.Errorf("Poll() = %+v, %v; want пустой отчёт и %v", report, err, github.ErrUnavailable)
			}
			if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
				t.Errorf("задачи %d; want 0", tasks)
			}
			if _, err := f.st.Input(context.Background(), "R_kgDOB", "I_7", DefaultLabel); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Input(7) error = %v; want %v: без ответа GitHub решение не сохраняется", err, store.ErrNotFound)
			}
			tc.refuse()
		})
	}
}

// TestPollCancelsTheStartWhenTheLabelIsTakenOffBeforeTheReserve covers the second example of
// the contract: the label taken off before the reserve cancels the start, whether the history
// already shows the taking off or the list was read before it and the labels are read again
// right before the reserve. The cause is kept, and nothing is created.
func TestPollCancelsTheStartWhenTheLabelIsTakenOffBeforeTheReserve(t *testing.T) {
	for _, tc := range []struct {
		name  string
		taken func(gh *pollStandIn)
		calls int
	}{
		{name: "history shows the taking off", taken: func(gh *pollStandIn) {
			gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, putAt.Add(time.Minute)))
		}},
		{name: "labels are read again before the reserve", taken: func(gh *pollStandIn) {
			gh.labels = map[int][]string{7: {}}
		}, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			tc.taken(gh)
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeCancelled ||
				!strings.Contains(report.Outcomes[0].Reason, "снята до резерва") {
				t.Fatalf("Poll() = %+v, %v; want issue 7 отменена: метка снята до резерва", report, err)
			}
			if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
				t.Errorf("после снятия метки задачи %d, попытки %d, слоты %d; want 0, 0, 0: запуск отменён", tasks, attempts, slots)
			}
			if input := inputOf(t, f, 7); input.State != store.InputCancelled || input.AttemptID != 0 ||
				!strings.Contains(input.Reason, "снята до резерва") {
				t.Errorf("Input(7) = %+v; want отменённый вход с причиной", input)
			}
			if gh.labelCalls != tc.calls {
				t.Errorf("метки перед резервом прочитаны %d раз; want %d", gh.labelCalls, tc.calls)
			}
		})
	}
}

// TestPollLeavesTheAttemptAloneWhenTheLabelIsTakenOffAfterTheReserve covers the rest of the
// second example: after the reserve the label no longer concerns the work. A list that still
// names the issue repeats the identifiers of the active attempt, a list without the issue
// decides nothing, and in both the attempt, its slot and the record of the input stand.
func TestPollLeavesTheAttemptAloneWhenTheLabelIsTakenOffAfterTheReserve(t *testing.T) {
	f, gh, _ := pollFixture(t)
	first, err := pollOf(t, f, gh)
	if err != nil || len(first.Outcomes) != 1 || first.Outcomes[0].State != OutcomeReserved {
		t.Fatalf("Poll() = %+v, %v; want issue 7 зарезервирована", first, err)
	}
	before := stored(t, f.db)
	gh.labels = map[int][]string{7: {}}
	gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, putAt.Add(time.Minute)))

	stale, err := pollOf(t, f, gh)
	if err != nil || len(stale.Outcomes) != 1 || stale.Outcomes[0].State != OutcomeRepeated ||
		stale.Outcomes[0].Task != first.Outcomes[0].Task || stale.Outcomes[0].Attempt != first.Outcomes[0].Attempt ||
		stale.Outcomes[0].Reason != "" || stale.Outcomes[0].Slot == nil {
		t.Errorf("Poll() с устаревшим списком = %+v, %v; want повтор попытки %d со слотом", stale, err, first.Outcomes[0].Attempt)
	}

	gh.listed = nil
	absent, err := pollOf(t, f, gh)
	if err != nil || len(absent.Outcomes) != 0 || absent.Label != DefaultLabel {
		t.Errorf("Poll() без issue в списке = %+v, %v; want отчёт без исходов", absent, err)
	}
	if got := stored(t, f.db); got != before {
		t.Errorf("после снятия метки %s; want %s: снятие после резерва не прерывает работу", got, before)
	}
	if input := inputOf(t, f, 7); input.State != store.InputReserved || input.AttemptID != first.Outcomes[0].Attempt ||
		input.Reason != "" {
		t.Errorf("Input(7) = %+v; want прежний зарезервированный вход", input)
	}
}

// TestPollRefusesTheIssueWithAPredecessorInTheWay covers the predecessors: an open one and one
// whose state GitHub does not name stand in the way; a closed one stands in the way only while
// the coordinator has not confirmed its result, and one done outside the coordinator is
// confirmed by the closing as completed — the evidence GitHub keeps. A closing without a reason
// is no evidence, and a closing as cancelled waits for the analysis.
func TestPollRefusesTheIssueWithAPredecessorInTheWay(t *testing.T) {
	for _, tc := range []struct {
		name      string
		blocker   github.Issue
		want      string
		preparing func(t *testing.T, f *fixture)
	}{
		{name: "open predecessor", blocker: github.Issue{IssueID: "I_59", Number: 59, State: "open"},
			want: "активный предшественник #59"},
		{name: "state of the predecessor not named", blocker: github.Issue{IssueID: "I_59", Number: 59}, want: "не названо"},
		{name: "predecessor closed as completed outside the coordinator",
			blocker: github.Issue{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed",
				StateReason: github.IssueCompleted},
			want: OutcomeReserved},
		{name: "predecessor closed outside the coordinator without a reason",
			blocker: github.Issue{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed"},
			want:    "причина закрытия не названа"},
		{name: "predecessor closed as cancelled",
			blocker: github.Issue{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed",
				StateReason: github.IssueNotPlanned},
			want: "закрыт как отменённый (not_planned)"},
		{name: "closed predecessor whose result is not confirmed",
			blocker: github.Issue{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed",
				StateReason: github.IssueCompleted},
			want: "результат не подтверждён", preparing: func(t *testing.T, f *fixture) {
				other, err := Reserve(context.Background(), f.st, f.gh, Input{Project: "example/tp", Issue: 59, Slots: 1})
				if err != nil {
					t.Fatalf("Reserve(59) error = %v", err)
				}
				if err := f.st.ReleaseSlot(context.Background(), other.Attempt); err != nil {
					t.Fatalf("ReleaseSlot() error = %v", err)
				}
			}},
		{name: "closed predecessor confirmed by the coordinator",
			blocker: github.Issue{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed",
				StateReason: github.IssueCompleted},
			want: OutcomeReserved, preparing: func(t *testing.T, f *fixture) {
				other, err := Reserve(context.Background(), f.st, f.gh, Input{Project: "example/tp", Issue: 59, Slots: 1})
				if err != nil {
					t.Fatalf("Reserve(59) error = %v", err)
				}
				if _, err := f.st.Merged(context.Background(), other.Attempt, "dddd0000", store.StageDone,
					"CI в develop прошёл", "bbbb0000"); err != nil {
					t.Fatalf("Merged() error = %v", err)
				}
				if err := f.st.ReleaseSlot(context.Background(), other.Attempt); err != nil {
					t.Fatalf("ReleaseSlot() error = %v", err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			if tc.preparing != nil {
				tc.preparing(t, f)
			}
			gh.blockers = map[int][]github.Issue{7: {tc.blocker}}
			before := stored(t, f.db)
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != tc.want &&
				!strings.Contains(report.Outcomes[0].Reason, tc.want) {
				t.Fatalf("Poll() = %+v, %v; want issue 7 в состоянии или с причиной %q", report, err, tc.want)
			}
			input := inputOf(t, f, 7)
			if tc.want != OutcomeReserved {
				if input.State != store.InputBlocked || !strings.Contains(input.Reason, tc.want) || stored(t, f.db) != before {
					t.Errorf("Input(7) = %+v, база %s; want заблокированный вход с причиной %q и база %s", input, stored(t, f.db),
						tc.want, before)
				}
				return
			}
			if input.State != store.InputReserved {
				t.Errorf("Input(7) = %+v; want зарезервированный вход", input)
			}
		})
	}
}

// TestPollLetsThePolicyDecideAndNotTheLabel covers the last criterion: the label does not set
// the policy. With the label put by the initiator the issue of an author who is not a trusted
// initiator is not issued, and the body of the issue does not widen the policy: nine slots and
// a stranger named in the body change neither the one slot of the input nor the initiators.
func TestPollLetsThePolicyDecideAndNotTheLabel(t *testing.T) {
	f, gh, _ := pollFixture(t)
	gh.body = "## Критерии приёмки\n\ninitiators: [\"stranger\"], slots: 9"

	f.gh.author = "stranger"
	report, err := pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
		!strings.Contains(report.Outcomes[0].Reason, "не входит в доверенные инициаторы") {
		t.Errorf("Poll() с автором-посторонним = %+v, %v; want issue 7 заблокирована причиной политики", report, err)
	}
	if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
		t.Errorf("задачи %d; want 0", tasks)
	}

	f.gh.author = "MinistrBob"
	gh.listedWithTheLabel(8)
	report, err = pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 2 || report.Outcomes[0].State != OutcomeReserved ||
		report.Outcomes[1].State != OutcomeBlocked || !strings.Contains(report.Outcomes[1].Reason, "нет свободного слота") {
		t.Errorf("Poll() = %+v, %v; want одна выдача и одна блокировка: тело issue не задаёт политику", report, err)
	}
	if tasks, _, _, slots := counts(t, f.db); tasks != 1 || slots != 1 {
		t.Errorf("задачи %d, слоты %d; want 1, 1", tasks, slots)
	}
}

// TestPollRefusesTheProjectWhosePolicyIssuesNothing covers the policy that cannot issue: the
// poll stops before the list is read and the cause is returned, as for the reserve.
func TestPollRefusesTheProjectWhosePolicyIssuesNothing(t *testing.T) {
	f := reserveFixture(t, func(content string) string {
		return initiatorsKey.ReplaceAllString(content, "")
	})
	gh := &pollStandIn{standIn: f.gh}
	if report, err := Poll(context.Background(), f.st, gh, PollInput{Project: "example/tp", Slots: 1}); err == nil ||
		!empty(report) || !strings.Contains(err.Error(), "не называет доверенных инициаторов") {
		t.Errorf("Poll() с политикой без инициаторов = %+v, %v; want пустой отчёт и причина политики", report, err)
	}
	if gh.listCalls != 0 {
		t.Errorf("список прочитан %d раз; want 0: политика отказала до опроса", gh.listCalls)
	}
	if tasks, _, _, _ := counts(t, f.db); tasks != 0 {
		t.Errorf("задачи %d; want 0", tasks)
	}
}

// TestReserveOfTheBackgroundPathChecksTheLabelBeforeIt covers the label of the input of the
// reserve: with it the issue has to carry the label right before the reserve, or the start is
// cancelled with ErrLabelRemoved and nothing is created. After a reserve the label no longer
// concerns the work: the identifiers of the active attempt are returned. Labels that cannot be
// read are an error of GitHub, not a removed label, and an adapter that reads no labels cannot
// take the background path.
func TestReserveOfTheBackgroundPathChecksTheLabelBeforeIt(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	in := Input{Project: "example/tp", Issue: 7, Slots: 1, Label: DefaultLabel}

	gh.labels = map[int][]string{7: {}}
	if reserved, err := Reserve(ctx, f.st, gh, in); !errors.Is(err, ErrLabelRemoved) || reserved != (Reservation{}) {
		t.Errorf("Reserve() без метки = %+v, %v; want пустая резервация и %v", reserved, err, ErrLabelRemoved)
	}
	if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
		t.Errorf("после отмены задачи %d, попытки %d, слоты %d; want 0, 0, 0", tasks, attempts, slots)
	}

	gh.labelsErr = github.ErrUnavailable
	if _, err := Reserve(ctx, f.st, gh, in); !errors.Is(err, github.ErrUnavailable) || errors.Is(err, ErrLabelRemoved) {
		t.Errorf("Reserve() с нечитаемыми метками error = %v; want %v и не %v", err, github.ErrUnavailable, ErrLabelRemoved)
	}
	gh.labelsErr = nil
	if _, err := Reserve(ctx, f.st, f.gh, in); err == nil || !strings.Contains(err.Error(), "не читает метки") {
		t.Errorf("Reserve() с адаптером без меток error = %v; want причину о адаптере, который не читает метки", err)
	}

	// The label stands: the reserve passes, and after it the label is no longer needed.
	gh.labels = nil
	first, err := Reserve(ctx, f.st, gh, in)
	if err != nil || first.Repeated || first.Slot == nil {
		t.Fatalf("Reserve() с меткой = %+v, %v; want резервация в слоте", first, err)
	}
	gh.labels = map[int][]string{7: {}}
	again, err := Reserve(ctx, f.st, gh, in)
	if err != nil || !again.Repeated || again.Task != first.Task || again.Attempt != first.Attempt || again.Slot == nil ||
		*again.Slot != *first.Slot {
		t.Errorf("Reserve() после снятия метки = %+v, %v; want повтор попытки %d со слотом: после резерва метка не нужна",
			again, err, first.Attempt)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после повтора задачи %d, попытки %d, active %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
	}
}

// TestPollRefusesTheInputThatIsNotAssigned covers the input of the poll: the slot limit has to
// be positive, as for the reserve.
func TestPollRefusesTheInputThatIsNotAssigned(t *testing.T) {
	f, gh, in := pollFixture(t)
	in.Slots = 0
	if report, err := Poll(context.Background(), f.st, gh, in); !errors.Is(err, store.ErrInvalid) || !empty(report) {
		t.Errorf("Poll() без слотов = %+v, %v; want пустой отчёт и %v", report, err, store.ErrInvalid)
	}
	if gh.listCalls != 0 {
		t.Errorf("список прочитан %d раз; want 0", gh.listCalls)
	}
}

// TestPollRefusesTheIssueChangedBetweenTheReadings covers remark 1 of the review of #107: the
// issue is changed after the reading the poll verified and before the reserve — the body with
// a later time of change, the body alone, as a change in the very second of the label, or the
// time alone, as a comment leaves it. The reading of the reserve does not stand as verified:
// the issue is blocked, the cause is kept, and no task keeps the unconfirmed body.
func TestPollRefusesTheIssueChangedBetweenTheReadings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again func(issue github.Issue) github.Issue
		cause string
	}{
		{name: "other body, changed after the label", cause: "изменена", again: func(issue github.Issue) github.Issue {
			issue.Body, issue.UpdatedAt = "## Критерии приёмки\n\n- чужой критерий", putAt.Add(time.Hour)
			return issue
		}},
		{name: "other body in the second of the label", cause: "тело issue", again: func(issue github.Issue) github.Issue {
			issue.Body = "## Критерии приёмки\n\n- чужой критерий"
			return issue
		}},
		{name: "time of change later, as a comment", cause: "изменена", again: func(issue github.Issue) github.Issue {
			issue.UpdatedAt = putAt.Add(time.Hour)
			return issue
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			gh.again = tc.again
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
				!strings.Contains(report.Outcomes[0].Reason, tc.cause) || report.Outcomes[0].Task != 0 {
				t.Fatalf("Poll() = %+v, %v; want issue 7 заблокирована причиной %q", report, err, tc.cause)
			}
			if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
				t.Errorf("задачи %d, попытки %d, слоты %d; want 0, 0, 0: неподтверждённое тело не выдаётся", tasks, attempts, slots)
			}
			if input := inputOf(t, f, 7); input.State != store.InputBlocked || input.Revision != "" ||
				!strings.Contains(input.Reason, "нового подтверждения") {
				t.Errorf("Input(7) = %+v; want заблокированный вход с причиной и без редакции", input)
			}
			if gh.issueReads != 2 {
				t.Errorf("issue прочитана %d раз; want 2: проверка и чтение перед резервом", gh.issueReads)
			}
		})
	}
}

// TestPollRefusesThePredecessorsChangedBetweenTheReadings covers remark 2 of the review of
// #107: the dependencies of the issue are changed after the reading the poll verified and
// before the reserve — a predecessor appears or disappears, whatever the time of change of the
// issue names. The list read right before the reserve has to name the same predecessors as the
// verified one; otherwise the issue is blocked with the cause kept and no task is created. The
// same list in another order is issued, and a predecessor opened again stands in the way.
func TestPollRefusesThePredecessorsChangedBetweenTheReadings(t *testing.T) {
	closed := github.Issue{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed",
		StateReason: github.IssueCompleted}
	other := github.Issue{RepoID: "R_kgDOB", IssueID: "I_63", Number: 63, State: "closed",
		StateReason: github.IssueCompleted}
	for _, tc := range []struct {
		name          string
		verified      []github.Issue
		againBlockers func(blockers []github.Issue) []github.Issue
		want          string
		cause         string
	}{
		{name: "predecessor appeared", againBlockers: func(blockers []github.Issue) []github.Issue {
			return append(blockers, closed)
		}, want: OutcomeBlocked, cause: "список предшественников изменился"},
		{name: "predecessor disappeared", verified: []github.Issue{closed}, againBlockers: func(blockers []github.Issue) []github.Issue {
			return nil
		}, want: OutcomeBlocked, cause: "список предшественников изменился"},
		{name: "same predecessors in another order", verified: []github.Issue{closed, other},
			againBlockers: func(blockers []github.Issue) []github.Issue {
				return []github.Issue{other, closed}
			}, want: OutcomeReserved},
		{name: "predecessor opened again", verified: []github.Issue{closed},
			againBlockers: func(blockers []github.Issue) []github.Issue {
				reopened := closed
				reopened.State = "open"
				return []github.Issue{reopened}
			}, want: OutcomeBlocked, cause: "активный предшественник #59"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			gh.blockers = map[int][]github.Issue{7: tc.verified}
			gh.againBlockers = tc.againBlockers
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != tc.want ||
				!strings.Contains(report.Outcomes[0].Reason, tc.cause) {
				t.Fatalf("Poll() = %+v, %v; want issue 7 в состоянии %s с причиной %q", report, err, tc.want, tc.cause)
			}
			if gh.blockerReads != 2 {
				t.Errorf("предшественники прочитаны %d раз; want 2: проверка и чтение перед резервом", gh.blockerReads)
			}
			if tc.want == OutcomeReserved {
				if tasks, _, _, _ := counts(t, f.db); tasks != 1 {
					t.Errorf("задачи %d; want 1: тот же список предшественников выдаётся", tasks)
				}
				return
			}
			if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
				t.Errorf("задачи %d, попытки %d, слоты %d; want 0, 0, 0: изменённые зависимости не выдаются", tasks, attempts, slots)
			}
			if input := inputOf(t, f, 7); input.State != store.InputBlocked || !strings.Contains(input.Reason, tc.cause) {
				t.Errorf("Input(7) = %+v; want заблокированный вход с причиной %q", input, tc.cause)
			}
		})
	}
}

// labelsOnly is GitHub that reads the issue and its labels and no predecessors.
type labelsOnly struct {
	*standIn
}

func (labelsOnly) IssueLabels(context.Context, string, int) ([]string, error) {
	return []string{DefaultLabel}, nil
}

// TestReserveOfTheBackgroundPathHoldsTheVerifiedReading covers the reserve with a verified
// reading at the level of the operation: it reads the issue and the predecessors again and
// refuses with ErrInputChanged what differs from the reading — nothing is reserved; the
// reading that stands is reserved with its body; an adapter that reads no predecessors cannot
// take the background path, and predecessors that cannot be read are an error of GitHub.
func TestReserveOfTheBackgroundPathHoldsTheVerifiedReading(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	verified := Checked{Body: "## Критерии приёмки", EventID: "LE_1", EventAt: putAt}
	in := Input{Project: "example/tp", Issue: 7, Slots: 1, Label: DefaultLabel, Checked: &verified}

	other := verified
	other.Body = "## Критерии приёмки\n\n- прежний критерий"
	in.Checked = &other
	if reserved, err := Reserve(ctx, f.st, gh, in); !errors.Is(err, ErrInputChanged) ||
		!strings.Contains(err.Error(), "тело issue") || reserved != (Reservation{}) {
		t.Errorf("Reserve() с иным проверенным телом = %+v, %v; want пустая резервация и %v о теле", reserved, err, ErrInputChanged)
	}
	withPredecessor := verified
	withPredecessor.Blockers = []github.Issue{{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed"}}
	in.Checked = &withPredecessor
	if _, err := Reserve(ctx, f.st, gh, in); !errors.Is(err, ErrInputChanged) ||
		!strings.Contains(err.Error(), "список предшественников изменился") {
		t.Errorf("Reserve() с иным списком предшественников error = %v; want %v о списке", err, ErrInputChanged)
	}
	if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
		t.Errorf("после отказов задачи %d, попытки %d, слоты %d; want 0, 0, 0", tasks, attempts, slots)
	}
	if _, err := Reserve(ctx, f.st, labelsOnly{f.gh}, in); err == nil || !strings.Contains(err.Error(), "не читает предшественников") {
		t.Errorf("Reserve() с адаптером без предшественников error = %v; want причину о адаптере", err)
	}
	gh.blockersErr = github.ErrUnavailable
	if _, err := Reserve(ctx, f.st, gh, in); !errors.Is(err, github.ErrUnavailable) || errors.Is(err, ErrInputChanged) {
		t.Errorf("Reserve() с нечитаемыми предшественниками error = %v; want %v и не %v", err, github.ErrUnavailable,
			ErrInputChanged)
	}

	gh.blockersErr = nil
	in.Checked = &verified
	reserved, err := Reserve(ctx, f.st, gh, in)
	if err != nil || reserved.Repeated || reserved.Slot == nil {
		t.Fatalf("Reserve() с чтением, равным проверенному = %+v, %v; want резервация", reserved, err)
	}
	attempt, err := f.st.ActiveAttempt(ctx, reserved.Task)
	if err != nil || attempt.IssueBody != "## Критерии приёмки" {
		t.Errorf("ActiveAttempt() = %+v, %v; want попытка с проверенным телом", attempt, err)
	}
}

// blockedBy is an event of the dependencies of an issue by its number: the predecessor was put
// on the issue or taken off it.
func blockedBy(id int, kind string, predecessor int, at time.Time) github.Event {
	return github.Event{ID: fmt.Sprintf("BBAE_%d", id), Kind: kind, Actor: "MinistrBob", Subject: predecessor, At: at}
}

// TestPollRefusesTheDependenciesChangedAfterTheConfirmation covers remark 2 of the second
// review of #107: a predecessor put on the issue or taken off it after the confirmation is a
// change of the task without a new confirmation, read from the events and not from the time
// of the change — the issue stays blocked even when that time did not move. The events of the
// dependencies before the confirmation belong to the confirmed revision, a label put again
// after the change confirms it, and an issue made to block another one did not change its own
// dependencies.
func TestPollRefusesTheDependenciesChangedAfterTheConfirmation(t *testing.T) {
	later := putAt.Add(time.Hour)
	for _, tc := range []struct {
		name    string
		events  []github.Event
		changed time.Time
		want    string
		cause   string
	}{
		{name: "predecessor taken off after the label, the time of change the same", changed: putAt,
			events: []github.Event{labeled(1, "MinistrBob", DefaultLabel, putAt),
				blockedBy(2, github.EventBlockedByRemoved, 59, later)},
			want: OutcomeBlocked, cause: "зависимости изменены после подтверждения"},
		{name: "predecessor put on after the label, the time of change the same", changed: putAt,
			events: []github.Event{labeled(1, "MinistrBob", DefaultLabel, putAt),
				blockedBy(2, github.EventBlockedByAdded, 63, later)},
			want: OutcomeBlocked, cause: "зависимости изменены после подтверждения"},
		{name: "predecessor put on after the label, the time of change later", changed: later,
			events: []github.Event{labeled(1, "MinistrBob", DefaultLabel, putAt),
				blockedBy(2, github.EventBlockedByAdded, 63, later)},
			want: OutcomeBlocked, cause: "добавлен предшественник #63"},
		{name: "predecessor taken off after the label, the time of change later", changed: later,
			events: []github.Event{labeled(1, "MinistrBob", DefaultLabel, putAt),
				blockedBy(2, github.EventBlockedByRemoved, 59, later)},
			want: OutcomeBlocked, cause: "снят предшественник #59"},
		{name: "put on and taken off before the label", changed: putAt,
			events: []github.Event{blockedBy(1, github.EventBlockedByAdded, 59, putAt.Add(-time.Hour)),
				blockedBy(2, github.EventBlockedByRemoved, 59, putAt.Add(-time.Minute)),
				labeled(3, "MinistrBob", DefaultLabel, putAt)},
			want: OutcomeReserved},
		{name: "taken off, then the label put again", changed: later.Add(time.Hour),
			events: []github.Event{labeled(1, "MinistrBob", DefaultLabel, putAt),
				blockedBy(2, github.EventBlockedByRemoved, 59, later),
				unlabeled(3, "MinistrBob", DefaultLabel, later.Add(time.Minute)),
				labeled(4, "MinistrBob", DefaultLabel, later.Add(time.Hour))},
			want: OutcomeReserved},
		{name: "the issue made to block another one, not its own dependency", changed: putAt,
			events: []github.Event{labeled(1, "MinistrBob", DefaultLabel, putAt),
				{ID: "BAE_2", Kind: "blocking_added", Actor: "MinistrBob", Subject: 65, At: later}},
			want: OutcomeReserved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			gh.events[7], f.gh.updated, gh.listed[0].UpdatedAt = tc.events, tc.changed, tc.changed
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != tc.want ||
				!strings.Contains(report.Outcomes[0].Reason, tc.cause) {
				t.Fatalf("Poll() = %+v, %v; want issue 7 в состоянии %s с причиной %q", report, err, tc.want, tc.cause)
			}
			if tc.want == OutcomeReserved {
				if tasks, _, _, _ := counts(t, f.db); tasks != 1 {
					t.Errorf("задачи %d; want 1: события зависимостей до подтверждения не блокируют", tasks)
				}
				return
			}
			if tasks, attempts, _, slots := counts(t, f.db); tasks != 0 || attempts != 0 || slots != 0 {
				t.Errorf("задачи %d, попытки %d, слоты %d; want 0, 0, 0: изменённые зависимости не выдаются", tasks, attempts, slots)
			}
			if input := inputOf(t, f, 7); input.State != store.InputBlocked || input.Revision != "" ||
				!strings.Contains(input.Reason, tc.cause) {
				t.Errorf("Input(7) = %+v; want заблокированный вход с причиной %q и без редакции", input, tc.cause)
			}
		})
	}
}

// TestPollBlocksTheIssueWhoseHistoryCannotBeReadAndIssuesTheOthers covers the recommendation
// of the second review of #107: an answer about the history that cannot be used — the events
// out of order or an event without what the check needs — is ErrUnverifiable, and it blocks
// that issue alone with the cause kept; the next issue of the list is issued. GitHub that
// cannot be asked at all still stops the poll.
func TestPollBlocksTheIssueWhoseHistoryCannotBeReadAndIssuesTheOthers(t *testing.T) {
	for _, tc := range []struct {
		name, answer, cause string
	}{
		{name: "events out of order", cause: "не по времени",
			answer: "неполный ответ: события идут не по времени — labeled в 2026-12-16T15:00:00Z раньше предыдущего в 2026-12-16T16:00:00Z"},
		{name: "event without a time", cause: "неполный ответ", answer: "неполный ответ: событие без идентичности, вида или времени"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			gh.listedWithTheLabel(8)
			gh.unreadable = map[int]error{7: fmt.Errorf("события issue example/tp#7: %w: %s", github.ErrUnverifiable, tc.answer)}
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 2 {
				t.Fatalf("Poll() = %+v, %v; want отчёт с двумя исходами: опрос не остановлен", report, err)
			}
			first, second := report.Outcomes[0], report.Outcomes[1]
			if first.Number != 7 || first.State != OutcomeBlocked || !strings.Contains(first.Reason, tc.cause) ||
				first.Task != 0 {
				t.Errorf("Poll(), issue 7 = %+v; want заблокирована причиной %q", first, tc.cause)
			}
			if second.Number != 8 || second.State != OutcomeReserved || second.Slot == nil || *second.Slot != 1 {
				t.Errorf("Poll(), issue 8 = %+v; want выдана в слоте 1: соседняя issue не пострадала", second)
			}
			if tasks, attempts, _, slots := counts(t, f.db); tasks != 1 || attempts != 1 || slots != 1 {
				t.Errorf("задачи %d, попытки %d, слоты %d; want 1, 1, 1", tasks, attempts, slots)
			}
			if input := inputOf(t, f, 7); input.State != store.InputBlocked || !strings.Contains(input.Reason, tc.cause) {
				t.Errorf("Input(7) = %+v; want заблокированный вход с причиной %q", input, tc.cause)
			}
			if issued := inputOf(t, f, 8); issued.State != store.InputReserved || issued.AttemptID != second.Attempt {
				t.Errorf("Input(8) = %+v; want зарезервированный вход", issued)
			}
		})
	}
}
