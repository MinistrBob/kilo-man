package store

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

// declaring returns the issue of the number whose body declares the keys in its section
// "Затрагивает".
func declaring(number int, keys ...string) github.Issue {
	item := github.Issue{RepoID: "R_kgDOB", IssueID: "I_" + strings.Repeat("x", number), Number: number,
		Title: "Задача", URL: "https://github.com/example/tp/issues/x"}
	for _, key := range keys {
		item.Body += "- `" + key + "`\n"
	}
	item.Body = "## Затрагивает\n\n" + item.Body
	return item
}

// TestReserveSerializesTheTasksThatCrossTheirDeclaredPathsAndSharedResources covers the fourth
// criterion at the level of the storage: the first task holds what its issue declares, and a
// task whose declaration crosses it — the same path, a file inside the declared directory or
// the same shared resource — is refused with ErrResourceHeld naming the holder, with nothing
// reserved. A task that declares nothing crossed takes the next slot.
func TestReserveSerializesTheTasksThatCrossTheirDeclaredPathsAndSharedResources(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	first, err := st.Reserve(ctx, declaring(7, "docs/", "стенд", "cmd/kilo-man/internal/queue/"), 3)
	if err != nil {
		t.Fatalf("Reserve(7) error = %v", err)
	}
	if holds, err := st.Holds(ctx, first.Attempt.ID); err != nil ||
		!reflect.DeepEqual(holds, []string{"docs", "стенд", "cmd/kilo-man/internal/queue"}) {
		t.Errorf("Holds(7) = %q, %v; want объявленные ключи без концевых слэшей", holds, err)
	}
	for _, tc := range []struct {
		name, key, want string
	}{
		{name: "the same directory", key: "docs/", want: "docs пересекается с docs"},
		{name: "a file inside the declared directory", key: "docs/deploy.md", want: "docs/deploy.md пересекается с docs"},
		{name: "a directory around a declared package", key: "cmd",
			want: "cmd пересекается с cmd/kilo-man/internal/queue"},
		{name: "the same shared resource", key: "стенд", want: "стенд пересекается с стенд"},
		{name: "a file inside a declared package", key: "cmd/kilo-man/internal/queue/poll.go",
			want: "cmd/kilo-man/internal/queue/poll.go пересекается с cmd/kilo-man/internal/queue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := st.Reserve(ctx, declaring(8, tc.key), 3)
			if !errors.Is(err, ErrResourceHeld) || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), "задачи #7 (попытка "+strconv.FormatInt(first.Attempt.ID, 10)+
					", стадия developing") {
				t.Errorf("Reserve(8, %q) error = %v; want %v с причиной %q о задаче #7", tc.key, err, ErrResourceHeld, tc.want)
			}
		})
	}
	if tasks, attempts, active, slots := counts(t, st); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после отказов задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1: отказ ничего не резервирует",
			tasks, attempts, active, slots)
	}
	if hold, err := st.Holder(ctx, "docs/deploy.md"); err != nil || hold.Key != "docs" || hold.Number != 7 ||
		hold.AttemptID != first.Attempt.ID || hold.TaskID != first.Task.ID || hold.Stage != StageDeveloping {
		t.Errorf("Holder(docs/deploy.md) = %+v, %v; want docs в задаче #7", hold, err)
	}

	// An independent task takes the next slot, and one that declares nothing too.
	for _, number := range []int{9, 10} {
		var item github.Issue
		if number == 9 {
			item = declaring(9, "cmd/x/", "queue")
		} else {
			item = declaring(10)
		}
		reserved, err := st.Reserve(ctx, item, 3)
		if err != nil || reserved.Slot.Number != number-7 {
			t.Errorf("Reserve(%d) = %+v, %v; want свободный слот %d", number, reserved, err, number-7)
		}
	}
	if _, err := st.Holder(ctx, "compose.yml"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Holder(compose.yml) error = %v; want %v: никто не объявляет compose.yml", err, ErrNotFound)
	}
}

// TestAHoldLastsUntilTheMergeOrTheEndWithoutSuccessAndSurvivesTheRestart covers the fourth and
// the fifth criteria: the slot is freed for the wait of the checks while the hold stands — it
// leaves with the confirmed merge or with the end without success —, and it is read the same
// after the database is opened again.
func TestAHoldLastsUntilTheMergeOrTheEndWithoutSuccessAndSurvivesTheRestart(t *testing.T) {
	st, path := open(t)
	ctx := context.Background()
	first, err := st.Reserve(ctx, declaring(7, "docs/"), 2)
	if err != nil {
		t.Fatalf("Reserve(7) error = %v", err)
	}
	if err := st.ReleaseSlot(ctx, first.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if hold, err := st.Holder(ctx, "docs/deploy.md"); err != nil || hold.Number != 7 {
		t.Errorf("Holder() без слота = %+v, %v; want задача #7: ожидание CI слот освобождает, ресурс держит", hold, err)
	}
	if _, err := st.Reserve(ctx, declaring(8, "docs/deploy.md"), 2); !errors.Is(err, ErrResourceHeld) {
		t.Errorf("Reserve(8) при свободном слоте error = %v; want %v", err, ErrResourceHeld)
	}

	// The restart of the coordinator: the same database opened again reads the same hold.
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	t.Cleanup(func() { again.Close() })
	st = again
	if hold, err := st.Holder(ctx, "docs/deploy.md"); err != nil || hold.AttemptID != first.Attempt.ID {
		t.Errorf("Holder() после перезапуска = %+v, %v; want попытка %d", hold, err, first.Attempt.ID)
	}
	if _, err := st.Reserve(ctx, declaring(8, "docs/deploy.md"), 2); !errors.Is(err, ErrResourceHeld) {
		t.Errorf("Reserve(8) после перезапуска error = %v; want %v", err, ErrResourceHeld)
	}

	// A wait for the human keeps the hold; the merge confirmed releases it.
	if _, err := st.SetStage(ctx, first.Attempt.ID, StageNeedsHuman, "вопрос владельцу", "", 0, ""); err != nil {
		t.Fatalf("SetStage(needs-human) error = %v", err)
	}
	if holds, err := st.Holds(ctx, first.Attempt.ID); err != nil || len(holds) != 1 {
		t.Errorf("Holds() в ожидании человека = %q, %v; want docs", holds, err)
	}
	if _, err := st.Merged(ctx, first.Attempt.ID, "dddd0000", StageTargetCI, "мерж подтверждён", "bbbb0000"); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if holds, err := st.Holds(ctx, first.Attempt.ID); err != nil || holds != nil {
		t.Errorf("Holds() после мержа = %q, %v; want ничего", holds, err)
	}
	if _, err := st.Holder(ctx, "docs"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Holder(docs) после мержа error = %v; want %v", err, ErrNotFound)
	}
	second, err := st.Reserve(ctx, declaring(8, "docs/deploy.md"), 2)
	if err != nil {
		t.Fatalf("Reserve(8) после мержа error = %v", err)
	}

	// The end without success releases the hold as well, and the issue given anew takes it anew.
	if _, err := st.SetStage(ctx, second.Attempt.ID, StageUnsuccessful, "исчерпан предел доработок", "", 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) error = %v", err)
	}
	if _, err := st.Holder(ctx, "docs/deploy.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Holder() после конца без успеха error = %v; want %v", err, ErrNotFound)
	}
	if _, err := st.Reissue(ctx, declaring(8, "docs/deploy.md"), 2, second.Attempt.ID); err != nil {
		t.Fatalf("Reissue(8) error = %v", err)
	}
	if hold, err := st.Holder(ctx, "docs"); err != nil || hold.Number != 8 {
		t.Errorf("Holder(docs) после повторной выдачи = %+v, %v; want задача #8", hold, err)
	}
}

// TestReserveRaceForACrossedResourceLeavesOneHolder covers the race of two processes of the
// coordinator — the poll and the command of the command line — for two issues that cross each
// other: each opens the database by itself, and one reserve leaves one holder and one refusal.
func TestReserveRaceForACrossedResourceLeavesOneHolder(t *testing.T) {
	_, path := open(t)
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for _, number := range []int{7, 8} {
		wg.Add(1)
		go func(number int) {
			defer wg.Done()
			st, err := Open(path)
			if err != nil {
				outcomes <- err
				return
			}
			defer st.Close()
			_, err = st.Reserve(context.Background(), declaring(number, "cmd/kilo-man/", "стенд"), 2)
			outcomes <- err
		}(number)
	}
	wg.Wait()
	close(outcomes)
	var held, taken int
	for err := range outcomes {
		switch {
		case err == nil:
			taken++
		case errors.Is(err, ErrResourceHeld):
			held++
		default:
			t.Errorf("Reserve() в гонке error = %v", err)
		}
	}
	if taken != 1 || held != 1 {
		t.Errorf("в гонке выдач %d, отказов %v %d; want 1 и 1", taken, ErrResourceHeld, held)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if tasks, attempts, active, slots := counts(t, st); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после гонки задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
	}
	if hold, err := st.Holder(ctx, "cmd/kilo-man/main.go"); err != nil || (hold.Number != 7 && hold.Number != 8) {
		t.Errorf("Holder() после гонки = %+v, %v; want одна из двух задач", hold, err)
	}
}
