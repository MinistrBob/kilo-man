package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// stoppedWithoutSuccess reserves the issue number as the reserve command does and ends its
// attempt without success, as the dispatcher does by the flag human.exception turned off; the
// slot of the attempt is free again. It returns the reservation of the task.
func stoppedWithoutSuccess(t *testing.T, f *fixture, number int) Reservation {
	t.Helper()
	ctx := context.Background()
	other, err := Reserve(ctx, f.st, f.gh, Input{Project: "example/tp", Issue: number, Slots: 1})
	if err != nil {
		t.Fatalf("Reserve(%d) error = %v", number, err)
	}
	if _, err := f.st.SetStage(ctx, other.Attempt, store.StageUnsuccessful,
		"исчерпан предел доработок: 3 из 3; решение КМ: human.exception = false", "", 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) error = %v", err)
	}
	if err := f.st.ReleaseSlot(ctx, other.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	return other
}

// TestAPredecessorStoppedWithoutSuccessStandsInTheWay covers the fifth criterion for the
// descendants: a task whose attempt ended without success is not confirmed, so the issue that
// needs it is not issued while the predecessor is open — and not after it is closed either, for
// its result never reached the stage done. The record of the input names the stage.
func TestAPredecessorStoppedWithoutSuccessStandsInTheWay(t *testing.T) {
	for _, tc := range []struct{ name, state, want string }{
		{name: "open predecessor", state: "open", want: "активный предшественник #59"},
		{name: "closed predecessor", state: "closed",
			want: "предшественник #59 закрыт, но результат не подтверждён: попытка в стадии unsuccessful"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			other := stoppedWithoutSuccess(t, f, 59)
			if confirmed, err := f.st.Confirmed(context.Background(), other.Task); err != nil || confirmed {
				t.Errorf("Confirmed(%d) = %t, %v; want false: результат не подтверждён", other.Task, confirmed, err)
			}
			gh.blockers = map[int][]github.Issue{7: {{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: tc.state}}}
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
				!strings.Contains(report.Outcomes[0].Reason, tc.want) || report.Outcomes[0].Task != 0 {
				t.Fatalf("Poll() = %+v, %v; want issue 7 заблокирована причиной %q", report, err, tc.want)
			}
			if input := inputOf(t, f, 7); input.State != store.InputBlocked || !strings.Contains(input.Reason, tc.want) {
				t.Errorf("Input(7) = %+v; want заблокированный вход с причиной %q", input, tc.want)
			}
			if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
				t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0: потомок не выдан", tasks, attempts,
					active, slots)
			}
		})
	}
}

// mergedIntoTheStage reserves the issue number as the reserve command does and leads its attempt
// to the stage after the merge with the commit of the merge kept, as the dispatcher does once
// the pull request is merged; the slot of the attempt is free again. It returns the reservation
// of the task.
func mergedIntoTheStage(t *testing.T, f *fixture, number int, stage, reason string) Reservation {
	t.Helper()
	ctx := context.Background()
	other, err := Reserve(ctx, f.st, f.gh, Input{Project: "example/tp", Issue: number, Slots: 1})
	if err != nil {
		t.Fatalf("Reserve(%d) error = %v", number, err)
	}
	if _, err := f.st.Merged(ctx, other.Attempt, "dddd000000000000000000000000000000000000", stage, reason,
		"bbbb000000000000000000000000000000000000"); err != nil {
		t.Fatalf("Merged(%s) error = %v", stage, err)
	}
	if err := f.st.ReleaseSlot(ctx, other.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	return other
}

// TestAClosedPredecessorWhoseIssueIsNotConfirmedClosedStandsInTheWay covers the fourth criterion
// for the descendants: a predecessor whose issue is closed in GitHub is confirmed only when its
// attempt reached done — the closing confirmed by an event that came after the result. An attempt
// that still waits for the closing (closing), waits for the human after a closing that came too
// early or was taken back (needs-human), or ended without success keeps the issue that needs it
// blocked, the issue of the predecessor being closed or not. Once the attempt stands in done,
// the descendant is issued.
func TestAClosedPredecessorWhoseIssueIsNotConfirmedClosedStandsInTheWay(t *testing.T) {
	for _, tc := range []struct{ name, state, stage, want string }{
		{name: "closing awaited, predecessor open", state: "open", stage: store.StageClosing,
			want: "активный предшественник #59"},
		{name: "closing awaited, predecessor closed", state: "closed", stage: store.StageClosing,
			want: "предшественник #59 закрыт, но результат не подтверждён: попытка в стадии closing"},
		{name: "premature closing goes to the human", state: "closed", stage: store.StageNeedsHuman,
			want: "предшественник #59 закрыт, но результат не подтверждён: попытка в стадии needs-human"},
		{name: "cancelled closing ends without success", state: "closed", stage: store.StageUnsuccessful,
			want: "предшественник #59 закрыт, но результат не подтверждён: попытка в стадии unsuccessful"},
		{name: "checks of the merge awaited, predecessor closed", state: "closed", stage: store.StageTargetCI,
			want: "предшественник #59 закрыт, но результат не подтверждён: попытка в стадии target-ci"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gh, _ := pollFixture(t)
			other := mergedIntoTheStage(t, f, 59, tc.stage, "issue #59 закрыта до подтверждения результата")
			if confirmed, err := f.st.Confirmed(context.Background(), other.Task); err != nil || confirmed {
				t.Errorf("Confirmed(%d) = %t, %v; want false: закрытие issue не подтверждено", other.Task, confirmed, err)
			}
			gh.blockers = map[int][]github.Issue{7: {{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: tc.state}}}
			report, err := pollOf(t, f, gh)
			if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
				!strings.Contains(report.Outcomes[0].Reason, tc.want) || report.Outcomes[0].Task != 0 {
				t.Fatalf("Poll() = %+v, %v; want issue 7 заблокирована причиной %q", report, err, tc.want)
			}
			if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
				t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0: потомок не выдан", tasks, attempts,
					active, slots)
			}
		})
	}

	// Closing confirmed — the attempt stands in done: the descendant is issued.
	f, gh, _ := pollFixture(t)
	done := mergedIntoTheStage(t, f, 59, store.StageDone, "issue #59 закрыта после результата: задача выполнена")
	if confirmed, err := f.st.Confirmed(context.Background(), done.Task); err != nil || !confirmed {
		t.Errorf("Confirmed(%d) = %t, %v; want true: результат и закрытие подтверждены", done.Task, confirmed, err)
	}
	gh.blockers = map[int][]github.Issue{7: {{RepoID: "R_kgDOB", IssueID: "I_59", Number: 59, State: "closed"}}}
	if report, err := pollOf(t, f, gh); err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeReserved {
		t.Errorf("Poll() с подтверждённым предшественником = %+v, %v; want issue 7 выдана", report, err)
	}
}

// TestTheLabelDoesNotRestartTheInputStoppedWithoutSuccess covers the fourth criterion: the label
// of the ready input stays on the issue of the task whose attempt ended without success, and
// the polls keep listing it; no second attempt is made, no slot is taken and no budget is
// extended — the stage and the reason of the attempt stand as they were. The reserve command
// repeats the task the same way.
func TestTheLabelDoesNotRestartTheInputStoppedWithoutSuccess(t *testing.T) {
	f, gh, _ := pollFixture(t)
	ctx := context.Background()
	issued, err := pollOf(t, f, gh)
	if err != nil || len(issued.Outcomes) != 1 || issued.Outcomes[0].State != OutcomeReserved {
		t.Fatalf("Poll() = %+v, %v; want issue 7 выдана", issued, err)
	}
	first := issued.Outcomes[0]
	if _, err := f.st.SetStage(ctx, first.Attempt, store.StageUnsuccessful,
		"исчерпан предел повторов: 3 из 3; CI: GitHub недоступен; решение КМ: human.exception = false", "", 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) error = %v", err)
	}
	// Слот свободен: повторной выдачи мешает не слот, а исчерпанный вход.
	if err := f.st.ReleaseSlot(ctx, first.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	input := inputOf(t, f, 7)
	for i := 1; i <= 3; i++ {
		report, err := pollOf(t, f, gh)
		if err != nil || len(report.Outcomes) != 1 {
			t.Fatalf("Poll() №%d = %+v, %v; want один исход", i, report, err)
		}
		outcome := report.Outcomes[0]
		if outcome.State != OutcomeRepeated || outcome.Task != first.Task || outcome.Attempt != first.Attempt ||
			outcome.Slot != nil || outcome.Reason != "" {
			t.Errorf("Poll() №%d = %+v; want повтор задачи %d и попытки %d без слота", i, outcome, first.Task, first.Attempt)
		}
	}
	again, err := Reserve(ctx, f.st, f.gh, Input{Project: "example/tp", Issue: 7, Slots: 1})
	if err != nil || !again.Repeated || again.Task != first.Task || again.Attempt != first.Attempt || again.Slot != nil {
		t.Errorf("Reserve(7) = %+v, %v; want повтор задачи %d и попытки %d без слота", again, err, first.Task, first.Attempt)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
		t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0: повторной выдачи нет", tasks, attempts,
			active, slots)
	}
	attempt, err := f.st.ActiveAttempt(ctx, first.Task)
	if err != nil || attempt.Stage != store.StageUnsuccessful ||
		!strings.Contains(attempt.Reason, "исчерпан предел повторов: 3 из 3") || attempt.MergeSHA != "" {
		t.Errorf("ActiveAttempt() = %+v, %v; want та же попытка без успеха с прежней причиной: бюджет не продлён", attempt, err)
	}
	if after := inputOf(t, f, 7); after.State != store.InputReserved || after.EventID != input.EventID ||
		after.AttemptID != first.Attempt {
		t.Errorf("Input(7) = %+v; want прежний зарезервированный вход %+v", after, input)
	}
}

// TestTheLabelPutOnAgainAfterTheAttemptStoppedWithoutSuccessIssuesTheTaskAnew covers the
// explicit new input of change 001 as the owner read it on #173: the label taken off and put on
// again after the attempt ended without success issues the task anew — the former attempt is
// superseded, a new attempt takes the slot, and the record of the input names the new
// confirmation —, and the polls that follow repeat the new attempt. The label put on again
// before the attempt ended is no new input; one put on again by a stranger confirms nothing; a
// label taken off again before the reserve cancels the new input.
func TestTheLabelPutOnAgainAfterTheAttemptStoppedWithoutSuccessIssuesTheTaskAnew(t *testing.T) {
	// stopped reserves the issue by the poll and ends its attempt without success, as the
	// dispatcher does by the refusal of the owner; the slot of the attempt is free again.
	stopped := func(t *testing.T) (*fixture, *pollStandIn, Outcome) {
		t.Helper()
		f, gh, _ := pollFixture(t)
		issued, err := pollOf(t, f, gh)
		if err != nil || len(issued.Outcomes) != 1 || issued.Outcomes[0].State != OutcomeReserved {
			t.Fatalf("Poll() = %+v, %v; want issue 7 выдана", issued, err)
		}
		first := issued.Outcomes[0]
		if _, err := f.st.SetStage(context.Background(), first.Attempt, store.StageUnsuccessful,
			"исчерпан предел повторов: 3 из 3; прекращено по решению MinistrBob", "", 0, ""); err != nil {
			t.Fatalf("SetStage(unsuccessful) error = %v", err)
		}
		if err := f.st.ReleaseSlot(context.Background(), first.Attempt); err != nil {
			t.Fatalf("ReleaseSlot() error = %v", err)
		}
		return f, gh, first
	}
	const cause = "исчерпан предел повторов: 3 из 3; прекращено по решению MinistrBob"

	f, gh, first := stopped(t)
	ctx := context.Background()
	ended, err := f.st.AttemptEnded(ctx, first.Attempt)
	if err != nil {
		t.Fatalf("AttemptEnded() error = %v", err)
	}
	later := ended.Add(time.Minute)
	// The owner took the label off and put it again after the attempt ended.
	gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, later),
		labeled(3, "MinistrBob", DefaultLabel, later.Add(time.Minute)))

	report, err := pollOf(t, f, gh)
	if err != nil || len(report.Outcomes) != 1 {
		t.Fatalf("Poll() после новой постановки метки = %+v, %v; want один исход", report, err)
	}
	outcome := report.Outcomes[0]
	if outcome.State != OutcomeReserved || outcome.Number != 7 || outcome.Task != first.Task ||
		outcome.Attempt == first.Attempt || outcome.Slot == nil || *outcome.Slot != 1 {
		t.Fatalf("Poll() после новой постановки метки = %+v; want задача %d выдана снова новой попыткой в слоте 1",
			outcome, first.Task)
	}
	former, err := f.st.Attempt(ctx, first.Attempt)
	if err != nil || former.State != store.StateSuperseded || former.Stage != store.StageUnsuccessful ||
		former.Reason != cause {
		t.Errorf("Attempt(прежняя) = %+v, %v; want заменённая попытка в стадии unsuccessful с прежней причиной", former, err)
	}
	active, err := f.st.ActiveAttempt(ctx, first.Task)
	if err != nil || active.ID != outcome.Attempt || active.State != store.StateActive ||
		active.Stage != store.StageDeveloping {
		t.Errorf("ActiveAttempt() = %+v, %v; want новая попытка %d в стадии %s", active, err, outcome.Attempt,
			store.StageDeveloping)
	}
	if input := inputOf(t, f, 7); input.State != store.InputReserved || input.EventID != "LE_3" ||
		input.AttemptID != outcome.Attempt {
		t.Errorf("Input(7) = %+v; want зарезервированный вход с событием LE_3 и новой попыткой %d", input, outcome.Attempt)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 2 || active != 1 || slots != 1 {
		t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 2, 1, 1: задача выдана снова", tasks, attempts,
			active, slots)
	}
	// The polls that follow, and the reserve command, repeat the new attempt.
	for i := 1; i <= 2; i++ {
		report, err := pollOf(t, f, gh)
		if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeRepeated ||
			report.Outcomes[0].Task != first.Task || report.Outcomes[0].Attempt != outcome.Attempt {
			t.Errorf("Poll() №%d = %+v, %v; want повтор задачи %d и попытки %d", i, report, err, first.Task, outcome.Attempt)
		}
	}
	if again, err := Reserve(ctx, f.st, gh, Input{Project: "example/tp", Issue: 7, Slots: 1}); err != nil || !again.Repeated ||
		again.Task != first.Task || again.Attempt != outcome.Attempt {
		t.Errorf("Reserve(7) = %+v, %v; want повтор задачи %d и попытки %d", again, err, first.Task, outcome.Attempt)
	}

	t.Run("the label put on again before the attempt ended is no new input", func(t *testing.T) {
		f, gh, first := stopped(t)
		gh.events[7] = append(gh.events[7][:1], unlabeled(2, "MinistrBob", DefaultLabel, putAt.Add(time.Minute)),
			labeled(3, "MinistrBob", DefaultLabel, putAt.Add(2*time.Minute)))
		report, err := pollOf(t, f, gh)
		if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeRepeated ||
			report.Outcomes[0].Attempt != first.Attempt {
			t.Errorf("Poll() = %+v, %v; want повтор попытки %d: подтверждение раньше конца попытки", report, err, first.Attempt)
		}
		if input := inputOf(t, f, 7); input.State != store.InputReserved || input.EventID != "LE_1" ||
			input.AttemptID != first.Attempt {
			t.Errorf("Input(7) = %+v; want прежний вход с событием LE_1", input)
		}
		if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
			t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0", tasks, attempts, active, slots)
		}
	})

	t.Run("the label put on again by a stranger confirms nothing", func(t *testing.T) {
		f, gh, first := stopped(t)
		ended, err := f.st.AttemptEnded(context.Background(), first.Attempt)
		if err != nil {
			t.Fatalf("AttemptEnded() error = %v", err)
		}
		gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, ended.Add(time.Minute)),
			labeled(3, "stranger", DefaultLabel, ended.Add(2*time.Minute)))
		report, err := pollOf(t, f, gh)
		if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeBlocked ||
			!strings.Contains(report.Outcomes[0].Reason, `метку "status:ready" поставил посторонний "stranger"`) {
			t.Errorf("Poll() = %+v, %v; want issue 7 заблокирована причиной о постороннем инициаторе", report, err)
		}
		if attempt, err := f.st.ActiveAttempt(context.Background(), first.Task); err != nil || attempt.ID != first.Attempt ||
			attempt.State != store.StateActive || attempt.Stage != store.StageUnsuccessful {
			t.Errorf("ActiveAttempt() = %+v, %v; want прежняя попытка %d на месте", attempt, err, first.Attempt)
		}
	})

	t.Run("the label taken off again before the reserve cancels the new input", func(t *testing.T) {
		f, gh, first := stopped(t)
		ended, err := f.st.AttemptEnded(context.Background(), first.Attempt)
		if err != nil {
			t.Fatalf("AttemptEnded() error = %v", err)
		}
		gh.events[7] = append(gh.events[7], unlabeled(2, "MinistrBob", DefaultLabel, ended.Add(time.Minute)),
			labeled(3, "MinistrBob", DefaultLabel, ended.Add(2*time.Minute)))
		// The label is on in the history, but off when the reserve asks right before it.
		gh.labels = map[int][]string{7: nil}
		report, err := pollOf(t, f, gh)
		if err != nil || len(report.Outcomes) != 1 || report.Outcomes[0].State != OutcomeCancelled ||
			!strings.Contains(report.Outcomes[0].Reason, "метка снята до резерва") {
			t.Errorf("Poll() = %+v, %v; want issue 7 отменена причиной о снятой метке", report, err)
		}
		if input := inputOf(t, f, 7); input.State != store.InputCancelled {
			t.Errorf("Input(7) = %+v; want отменённый вход", input)
		}
		if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
			t.Errorf("задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0: повторной выдачи нет", tasks,
				attempts, active, slots)
		}
	})
}
