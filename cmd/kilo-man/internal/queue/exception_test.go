package queue

import (
	"context"
	"strings"
	"testing"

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
