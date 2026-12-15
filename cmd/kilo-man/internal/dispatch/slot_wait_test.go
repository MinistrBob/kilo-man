package dispatch

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// slotWait is the reason of the wait for a free slot for the reviewer: the repeats of the
// review spent on the HEAD of the attempt, of the limit of the reworks of the task.
func slotWait(spent, limit int) string {
	return fmt.Sprintf("%s; повторов ревью потрачено %d из %d", NoSlot, spent, limit)
}

// takeSlot reserves the only slot for another task of the same limit, as the work that goes
// on while the attempt waits for the reviewer, and returns its reservation.
func (f *fixture) takeSlot() store.Reservation {
	f.t.Helper()
	other, err := f.st.Reserve(context.Background(), github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwDOther", Number: 12,
		Title: "Другая задача", Body: issueBody, URL: "https://github.com/example/tp/issues/12"}, 1)
	if err != nil {
		f.t.Fatalf("Reserve() другой задачи error = %v", err)
	}
	return other
}

// slotWaits lists the entries of the wait for a free slot in the journal of the attempt.
func slotWaits(t *testing.T, f *fixture) []store.Event {
	t.Helper()
	var waits []store.Event
	for _, event := range events(t, f) {
		if event.Stage == store.StageWaitingReview {
			waits = append(waits, event)
		}
	}
	return waits
}

func TestSlotWaitNamesTheRepeatsSpentOnTheHead(t *testing.T) {
	// При занятом слоте для reviewer причина содержит «Нет свободного слота» и число
	// потраченных повторов из лимита на текущем HEAD: ноль после проверок CI, один после
	// вызова reviewer без вердикта. Запись журнала называет ту же стадию, HEAD и причину.
	for _, tc := range []struct {
		name    string
		spent   int
		prepare func(f *fixture)
	}{
		{name: "after the checks", spent: 0, prepare: func(*fixture) {}},
		{name: "after a call without a verdict", spent: 1, prepare: func(f *fixture) {
			// Обязательный CI успешен, слот свободен: вызов reviewer без вердикта расходует повтор.
			if first := f.step(); first.Stage != store.StageReviewing {
				f.t.Fatalf("Step() = %+v; want reviewing после вызова без вердикта", first)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.openPull(headA)
			f.step()
			tc.prepare(f)
			other := f.takeSlot()

			want := slotWait(tc.spent, DefaultReworks)
			waited := f.step()
			if waited.Stage != store.StageWaitingReview || waited.SHA != headA || waited.Reason != want {
				t.Fatalf("Step() при занятом слоте = %+v; want %s на %s с причиной %q",
					waited, store.StageWaitingReview, headA, want)
			}
			// Причина попытки — та, что панель показывает как причину ожидания.
			f.expectStage(store.StageWaitingReview, headA, want)
			waits := slotWaits(t, f)
			if len(waits) != 1 || waits[0].SHA != headA || waits[0].Reason != want || waits[0].CallID != 0 {
				t.Errorf("записи ожидания слота = %+v; want одна на %s с причиной %q без вызова", waits, headA, want)
			}
			if len(f.roles.commands) != 1+tc.spent {
				t.Errorf("команд %d; want %d: пока слот занят, reviewer не запускается", len(f.roles.commands), 1+tc.spent)
			}

			// Два опроса подряд: та же стадия, причина и N, без новой записи.
			count := len(events(t, f))
			if again := f.step(); again != waited || len(events(t, f)) != count || len(f.roles.commands) != 1+tc.spent {
				t.Errorf("повторный Step() = %+v, записей %d (было %d), команд %d; want то же ожидание с %q без новой записи",
					again, len(events(t, f)), count, len(f.roles.commands), want)
			}

			// Слот свободен: reviewer запускается на том же HEAD, ожидание кончилось.
			if err := f.st.ReleaseSlot(ctx, other.Attempt.ID); err != nil {
				t.Fatalf("ReleaseSlot() другой попытки error = %v", err)
			}
			started := f.step()
			if started.Stage != store.StageReviewing || started.SHA != headA || len(f.roles.commands) != 2+tc.spent ||
				f.roles.commands[1+tc.spent].Role != runner.RoleReviewer ||
				!strings.Contains(f.roles.commands[1+tc.spent].Message, "HEAD: "+headA) {
				t.Errorf("Step() после освобождения слота = %+v, роли %q; want запуск reviewer на %s",
					started, f.rolesOfCommands(), headA)
			}
		})
	}
}

func TestSlotWaitKeepsTheRepeatsOverTheRestartAndTheWait(t *testing.T) {
	// Рестарт и ожидание не расходуют повтор: вызов reviewer, прерванный перезапуском КМ, идёт
	// через запись о прерывании, и ожидание слота после сверки называет прежнее число
	// потраченных повторов. Новый reviewer после ожидания — второй повтор, не третий.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.step()
	// КМ перезапущен во время повторного вызова reviewer: вердикт не опубликован. Другая задача
	// того же предела слотов держит единственный слот.
	f.cutOff(verdictBlock(Pass, headA), commentB, false)
	other := f.takeSlot()

	want := slotWait(1, DefaultReworks)
	recovered, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if recovered.Stage != store.StageWaitingReview || recovered.SHA != headA || recovered.Reason != want {
		t.Fatalf("Recover() при занятом слоте = %+v; want %s на %s с причиной %q",
			recovered, store.StageWaitingReview, headA, want)
	}
	f.expectStage(store.StageWaitingReview, headA, want)
	// Ожидание не расходует повтор: опросы дают ту же причину без записи и выдачи.
	count := len(events(t, f))
	for i := 1; i <= 2; i++ {
		if again := f.step(); again != recovered || len(events(t, f)) != count || len(f.roles.commands) != 2 {
			t.Errorf("опрос %d = %+v, записей %d (было %d), команд %d; want то же ожидание с %q",
				i, again, len(events(t, f)), count, len(f.roles.commands), want)
		}
	}

	// Слот свободен: прерванный вызов не потрачен, новый reviewer — повтор 2 из 3.
	if err := f.st.ReleaseSlot(ctx, other.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() другой попытки error = %v", err)
	}
	started := f.step()
	spent := fmt.Sprintf("повторов ревью потрачено %d из %d", 2, DefaultReworks)
	if started.Stage != store.StageReviewing || started.SHA != headA || !strings.Contains(started.Reason, spent) ||
		len(f.roles.commands) != 3 || f.roles.commands[2].Role != runner.RoleReviewer ||
		!strings.Contains(f.roles.commands[2].Message, "HEAD: "+headA) {
		t.Errorf("Step() после освобождения слота = %+v, роли %q; want новый reviewer на %s и %q",
			started, f.rolesOfCommands(), headA, spent)
	}
}

func TestSlotWaitStartsTheCountAnewOnANewHead(t *testing.T) {
	// Новый HEAD обнуляет N: пока попытка ждёт слот на A с одним потраченным повтором, HEAD PR
	// сменился; ожидание слота на новом HEAD начинается с нуля, а счётчик A остаётся в истории.
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	f.step()
	f.takeSlot()
	before := slotWait(1, DefaultReworks)
	if waited := f.step(); waited.Stage != store.StageWaitingReview || waited.SHA != headA || waited.Reason != before {
		t.Fatalf("Step() при занятом слоте на %s = %+v; want %s с причиной %q",
			headA, waited, store.StageWaitingReview, before)
	}

	// HEAD PR сменился: новый цикл проверок на новом HEAD, ожидание слота — с нулём на нём.
	newHead := head(3)
	f.openPull(newHead)
	if cycle := f.step(); cycle.Stage != store.StageWaitingPRCI || cycle.SHA != newHead {
		t.Fatalf("Step() после смены HEAD = %+v; want %s на %s", cycle, store.StageWaitingPRCI, newHead)
	}
	anew := slotWait(0, DefaultReworks)
	if waited := f.step(); waited.Stage != store.StageWaitingReview || waited.SHA != newHead ||
		waited.Reason != anew {
		t.Fatalf("Step() при занятом слоте на %s = %+v; want %s с причиной %q",
			newHead, waited, store.StageWaitingReview, anew)
	}
	// Счётчик прежнего HEAD сохранён в истории, счётчик нового начинается с нуля.
	waits := slotWaits(t, f)
	if len(waits) != 2 || waits[0].SHA != headA || waits[0].Reason != before ||
		waits[1].SHA != newHead || waits[1].Reason != anew {
		t.Errorf("записи ожидания слота = %+v; want на %s %q, затем на %s %q", waits, headA, before, newHead, anew)
	}
	if len(f.roles.commands) != 2 {
		t.Errorf("команд %d; want 2: пока слот занят, reviewer не запускается", len(f.roles.commands))
	}
}

func TestSlotWaitCountsTheCallsNotTheEntries(t *testing.T) {
	// Учёт уникальных вызовов reviewer без вердикта сохранён и в причине ожидания слота:
	// прежний диспетчер писал ту же запись на каждом шаге, по записям потрачено четыре повтора,
	// а по вызовам — один.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	first := f.step()
	call := f.roles.calls[1]
	for i := 0; i < 3; i++ {
		if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, first.Reason, headA,
			call.ID, runner.RoleReviewer); err != nil {
			t.Fatalf("SetStage(reviewing) error = %v", err)
		}
	}
	f.takeSlot()

	want := slotWait(1, DefaultReworks)
	if waited := f.step(); waited.Stage != store.StageWaitingReview || waited.SHA != headA || waited.Reason != want {
		t.Errorf("Step() при занятом слоте = %+v; want %s на %s с причиной %q: один вызов — один повтор",
			waited, store.StageWaitingReview, headA, want)
	}
}
