package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// refusal is the error of a model that refused to go on: the call of the developer got its
// session and stopped with the error.
const refusal = "модель отказалась продолжать: исчерпан лимит запросов"

// stoppedCall leaves the first call of the developer in the store as a call of a role that
// worked and stopped with its session and the cause, its stop confirmed by another process of
// the coordinator, without an entry in the journal: the step that ended the call was cut off
// before its entry, or a restart cut the call off.
func (f *fixture) stoppedCall(cause string) store.Call {
	f.t.Helper()
	ctx := context.Background()
	// The worktree of the task was assigned before the call, as develop does.
	if _, err := f.roles.Assign(ctx, f.task.ID, f.config.Worktree, branch); err != nil {
		f.t.Fatalf("Assign() error = %v", err)
	}
	call, err := f.st.StartCall(ctx, f.attempt.ID, runner.RoleDeveloper, "mark-1")
	if err != nil {
		f.t.Fatalf("StartCall() error = %v", err)
	}
	report := call
	report.Session, report.Err = "ses_developer", cause
	if _, err := f.st.SaveCallReport(ctx, report); err != nil {
		f.t.Fatalf("SaveCallReport() error = %v", err)
	}
	call.State, call.Err = store.CallStopped, cause
	if _, err := f.st.SettleCall(ctx, call, true); err != nil {
		f.t.Fatalf("SettleCall() error = %v", err)
	}
	saved, err := f.st.Call(ctx, call.ID)
	if err != nil {
		f.t.Fatalf("Call() error = %v", err)
	}
	return saved
}

// clock replaces the time the dispatcher counts the limit of a wait by and returns the moment
// it stands at: the test moves it.
func (f *fixture) clock() *time.Time {
	moment := time.Now()
	f.d.now = func() time.Time { return moment }
	return &moment
}

// afterTheWait moves the clock to the moment the wait for the pull request of the attempt ends:
// the timeout of the target project after the end of the call.
func (f *fixture) afterTheWait(clock *time.Time, call store.Call) {
	f.t.Helper()
	saved, err := f.st.Call(context.Background(), call.ID)
	if err != nil {
		f.t.Fatalf("Call() error = %v", err)
	}
	*clock = saved.FinishedAt.Add(f.config.Timeout)
}

func TestStoppedDeveloperWithAPullRequestContinuesTheCycle(t *testing.T) {
	// Вызов developer остановлен с сессией и ошибкой модели, а PR в GitHub есть: обычный цикл —
	// PR и ветка сохранены, попытка ждёт CI этого коммита; повторной выдачи, метки и снимка нет.
	t.Run("direct step", func(t *testing.T) {
		f := newFixture(t, 0)
		f.roles.failed = refusal
		f.openPull(headA)
		result := f.step()
		if result.Stage != store.StageWaitingPRCI || result.SHA != headA {
			t.Fatalf("Step() = %+v; want %s на %s", result, store.StageWaitingPRCI, headA)
		}
		if len(f.roles.commands) != 1 || len(f.gh.labels) != 0 || len(f.roles.asked) != 0 {
			t.Errorf("команд %d, меток %v, вопросов о диффе %d; want 1, ни одной, ни одного",
				len(f.roles.commands), f.gh.labels, len(f.roles.asked))
		}
		pull, err := f.st.PullRequest(context.Background(), f.attempt.ID)
		if err != nil || pull.Number != 7 || pull.HeadBranch != branch || pull.BaseBranch != base || pull.HeadSHA != headA {
			t.Errorf("PullRequest() = %+v, %v; want PR 7 ветки %s на %s", pull, err, branch, headA)
		}
	})
	for _, way := range firstCallWays {
		t.Run(way.name, func(t *testing.T) {
			f := newFixture(t, 0)
			call := f.stoppedCall(refusal)
			f.openPull(headA)
			result, err := way.again(f)
			if err != nil || result.Stage != store.StageWaitingPRCI || result.SHA != headA || len(f.gh.labels) != 0 ||
				len(f.roles.commands) != 0 || len(f.roles.asked) != 0 {
				t.Errorf("%s() = %+v, %v, меток %v, команд %d, вопросов о диффе %d; want %s на %s без метки, выдачи и снимка",
					way.name, result, err, f.gh.labels, len(f.roles.commands), len(f.roles.asked), store.StageWaitingPRCI, headA)
			}
			if got := f.interruptions(call.ID); got != 1 {
				t.Errorf("записей о прерывании = %d; want 1", got)
			}
		})
	}
}

func TestStoppedDeveloperWithoutAPullRequestWaitsNoLongerThanTheTimeout(t *testing.T) {
	const diff = "+незакоммиченная правка\n"

	t.Run("direct step", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		clock := f.clock()
		f.roles.failed = refusal
		f.roles.changes = runner.Changes{Branch: branch, Head: headA, Diff: diff}

		// Остановка с сессией и ошибкой, PR нет: ожидание PR с причиной вызова и границей по
		// таймауту ТП, снимок локального диффа связан с попыткой и вызовом, метки нет.
		result := f.step()
		call := f.roles.calls[0]
		if result.Stage != store.StageWaitingPR || result.SHA != "" || !strings.Contains(result.Reason, refusal) ||
			!strings.Contains(result.Reason, "не найден") || !strings.Contains(result.Reason, "таймаут ТП 1m0s") ||
			len(f.gh.labels) != 0 {
			t.Fatalf("Step() = %+v, метки %v; want ожидание PR с причиной вызова и границей по таймауту ТП",
				result, f.gh.labels)
		}
		kept, err := f.st.Snapshot(ctx, f.attempt.ID)
		if err != nil || kept.AttemptID != f.attempt.ID || kept.CallID != call.ID || kept.Branch != branch ||
			kept.Head != headA || kept.Diff != diff || kept.Note != "" || kept.TakenAt.IsZero() {
			t.Errorf("Snapshot() = %+v, %v; want снимок вызова %d с веткой, коммитом и диффом", kept, err, call.ID)
		}
		// До таймаута ожидание сохраняется: повторный шаг ничего не пишет и дифф не спрашивает снова.
		before := len(events(t, f))
		*clock = call.FinishedAt.Add(f.config.Timeout).Add(-time.Second)
		if got := f.step(); got != result || len(events(t, f)) != before || len(f.roles.asked) != 1 {
			t.Errorf("Step() до таймаута = %+v, записей %d (было %d), вопросов о диффе %d; want то же ожидание без записей",
				got, len(events(t, f)), before, len(f.roles.asked))
		}
		// Таймаут ТП истёк: разбор с исходной причиной — к человеку с причиной вызова, меткой и
		// без новой выдачи.
		f.afterTheWait(clock, call)
		ended := f.step()
		if ended.Stage != store.StageNeedsHuman || ended.SHA != "" || !strings.Contains(ended.Reason, refusal) ||
			!strings.Contains(ended.Reason, "таймаут ТП 1m0s") || !strings.Contains(ended.Reason, "дифф сохранён") {
			t.Errorf("Step() по таймауту = %+v; want needs-human с исходной причиной вызова", ended)
		}
		if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman ||
			len(f.roles.commands) != 1 {
			t.Errorf("метки = %v %v, команд %d; want %s один раз и без новой выдачи",
				f.gh.labeled, f.gh.labels, len(f.roles.commands), store.LabelNeedsHuman)
		}
		last := events(t, f)
		if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID ||
			entry.Role != runner.RoleDeveloper {
			t.Errorf("запись = %+v; want needs-human с вызовом %d роли developer", entry, call.ID)
		}
		// Повторные шаги и восстановление возвращают то же ожидание; сверка не считает его
		// ожиданием неподтвержденной остановки.
		if again := f.step(); again != ended || len(f.gh.labeled) != 1 || len(f.roles.commands) != 1 {
			t.Errorf("повторный Step() = %+v, меток %d, команд %d; want то же ожидание", again, len(f.gh.labeled),
				len(f.roles.commands))
		}
		if saved, err := f.d.Recover(ctx, f.task.ID); err != nil || saved != ended {
			t.Errorf("Recover() = %+v, %v; want сохранённый %+v", saved, err, ended)
		}
		if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
			t.Errorf("Recheck() error = %v; want %v: ожидание по таймауту — не неподтверждённая остановка",
				err, ErrNoInterruptedCall)
		}
	})

	t.Run("pull request opened before the timeout", func(t *testing.T) {
		// PR появился, пока ожидание не истекло: обычный цикл, а не разбор.
		f := newFixture(t, 0)
		clock := f.clock()
		f.roles.failed = refusal
		if first := f.step(); first.Stage != store.StageWaitingPR {
			t.Fatalf("Step() = %+v; want ожидание PR", first)
		}
		call := f.roles.calls[0]
		*clock = call.FinishedAt.Add(f.config.Timeout).Add(-time.Second)
		f.openPull(headA)
		if got := f.step(); got.Stage != store.StageWaitingPRCI || got.SHA != headA || len(f.gh.labels) != 0 {
			t.Errorf("Step() после открытия PR = %+v, метки %v; want %s на %s без метки", got, f.gh.labels,
				store.StageWaitingPRCI, headA)
		}
	})

	t.Run("after a restart", func(t *testing.T) {
		// Вызов оборван перезапуском, остановку подтвердил другой процесс КМ: сверка ведёт к
		// ожиданию PR со снимком диффа, а шаг по таймауту — к человеку с исходной причиной.
		f := newFixture(t, 0)
		ctx := context.Background()
		call := f.stoppedCall(refusal)
		f.roles.changes = runner.Changes{Branch: branch, Head: headA, Diff: diff}
		result, err := f.d.Recover(ctx, f.task.ID)
		if err != nil || result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "прерван перезапуском КМ") ||
			!strings.Contains(result.Reason, "таймаут ТП 1m0s") || len(f.gh.labels) != 0 || len(f.roles.commands) != 0 {
			t.Fatalf("Recover() = %+v, %v, метки %v, команд %d; want ожидание PR с границей по таймауту",
				result, err, f.gh.labels, len(f.roles.commands))
		}
		if kept, err := f.st.Snapshot(ctx, f.attempt.ID); err != nil || kept.Diff != diff || kept.CallID != call.ID {
			t.Errorf("Snapshot() = %+v, %v; want снимок с диффом вызова %d", kept, err, call.ID)
		}
		clock := f.clock()
		f.afterTheWait(clock, call)
		if ended := f.step(); ended.Stage != store.StageNeedsHuman || !strings.Contains(ended.Reason, refusal) ||
			len(f.gh.labeled) != 1 || len(f.roles.commands) != 0 {
			t.Errorf("Step() по таймауту = %+v, меток %d, команд %d; want needs-human с исходной причиной",
				ended, len(f.gh.labeled), len(f.roles.commands))
		}
	})
}

func TestDeveloperThatEndedWithoutAPullRequestWaitsUntilTheTimeout(t *testing.T) {
	// Успешный выход developer без PR: до таймаута ТП ожидание сохраняется, после — разбор.
	f := newFixture(t, 0)
	clock := f.clock()
	result := f.step()
	call := f.roles.calls[0]
	if result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "не найден") ||
		strings.Contains(result.Reason, "с ошибкой") || len(f.gh.labels) != 0 {
		t.Fatalf("Step() = %+v, метки %v; want ожидание PR без ошибки и метки", result, f.gh.labels)
	}
	*clock = call.FinishedAt.Add(f.config.Timeout).Add(-time.Second)
	if got := f.step(); got != result || len(f.gh.labels) != 0 {
		t.Errorf("Step() до таймаута = %+v, метки %v; want то же ожидание", got, f.gh.labels)
	}
	f.afterTheWait(clock, call)
	ended := f.step()
	if ended.Stage != store.StageNeedsHuman || !strings.Contains(ended.Reason, "завершился без ошибки") ||
		!strings.Contains(ended.Reason, "незакоммиченных правок нет") || len(f.gh.labeled) != 1 {
		t.Errorf("Step() по таймауту = %+v, метки %v; want needs-human с причиной без ошибки", ended, f.gh.labeled)
	}
}

// unreadable is a worktree whose diff the executor cannot read as it is; note is what the
// snapshot says instead and cause the part of it the analysis gets.
type unreadable struct {
	name    string
	prepare func(f *fixture)
	note    string
	cause   string
}

func TestSnapshotOfTheWorktreeNamesWhatItCouldNotRead(t *testing.T) {
	// Дифф, который исполнитель не смог прочитать, не останавливает ожидание: снимок называет
	// причину, и разбор по таймауту получает её.
	refused := func(f *fixture) { f.roles.changesErr = errors.New("worktree задачи недоступен") }
	moved := func(f *fixture) {
		f.roles.changes = runner.Changes{Branch: "feature/11-other", Diff: "+правка\n"}
	}
	for _, tc := range []unreadable{
		{name: "diff unreadable", prepare: refused, note: "локальный дифф не получен: worktree задачи недоступен", cause: "локальный дифф не получен"},
		{name: "branch moved", prepare: moved, note: "фактическая ветка feature/11-other отличается от назначенной " + branch, cause: "отличается от назначенной"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			clock := f.clock()
			f.roles.failed = refusal
			tc.prepare(f)
			if result := f.step(); result.Stage != store.StageWaitingPR || len(f.gh.labels) != 0 {
				t.Fatalf("Step() = %+v, метки %v; want ожидание PR: непрочитанный дифф его не останавливает",
					result, f.gh.labels)
			}
			if kept, err := f.st.Snapshot(context.Background(), f.attempt.ID); err != nil || kept.Note != tc.note {
				t.Errorf("Snapshot() = %+v, %v; want снимок с причиной %q", kept, err, tc.note)
			}
			f.afterTheWait(clock, f.roles.calls[0])
			if ended := f.step(); ended.Stage != store.StageNeedsHuman || !strings.Contains(ended.Reason, refusal) ||
				!strings.Contains(ended.Reason, tc.cause) {
				t.Errorf("Step() по таймауту = %+v; want needs-human с причиной вызова и %q", ended, tc.cause)
			}
		})
	}
}

func TestUnknownStopHoldsTheSlotUntilTheStopIsConfirmed(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	clock := f.clock()
	// Слот удержан, как его держит запуск работающего вызова.
	slot, err := f.st.TakeSlot(ctx, f.attempt.ID, 1)
	if err != nil {
		t.Fatalf("TakeSlot() error = %v", err)
	}
	f.roles.unknown, f.roles.failed = true, refusal

	// Остановка неизвестна: к человеку, слот удержан, PR не ищется и дифф не спрашивается.
	blocked := f.step()
	call := f.roles.calls[0]
	if blocked.Stage != store.StageNeedsHuman || !strings.Contains(blocked.Reason, refusal) ||
		!strings.Contains(blocked.Reason, "без подтверждения остановки") {
		t.Fatalf("Step() = %+v; want needs-human с причиной остановки", blocked)
	}
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
		t.Errorf("Slot() при неизвестной остановке = %+v, %v; want удержанный %+v", held, err, slot)
	}
	for _, request := range f.trace {
		if request == "github: pull request" {
			t.Errorf("запросы = %q; want без поиска PR, пока остановка не подтверждена", f.trace)
		}
	}
	if len(f.roles.asked) != 0 {
		t.Errorf("вопросов о диффе = %d; want 0, пока остановка не подтверждена", len(f.roles.asked))
	}

	// Сверка без подтверждения оставляет всё как есть.
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать", f.attempt.ID, store.ErrCallActive)
	if again, err := f.d.Recheck(ctx, f.task.ID); err != nil || again.Stage != store.StageNeedsHuman {
		t.Fatalf("Recheck() без подтверждения = %+v, %v; want needs-human", again, err)
	}
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot || len(f.roles.asked) != 0 {
		t.Errorf("после сверки без подтверждения Slot() = %+v, %v, вопросов о диффе %d; want слот удержан, дифф не спрошен",
			held, err, len(f.roles.asked))
	}

	// Подтверждённая остановка освобождает слот: попытка возвращается к ожиданию PR, и теперь
	// снимок локального диффа связывается с попыткой.
	f.roles.recheckErr = nil
	f.roles.changes = runner.Changes{Branch: branch, Head: headA, Diff: "+правка\n"}
	returned, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || returned.Stage != store.StageWaitingPR || !strings.Contains(returned.Reason, "таймаут ТП") {
		t.Fatalf("Recheck() с подтверждением = %+v, %v; want ожидание PR с границей по таймауту", returned, err)
	}
	if _, err := f.st.Slot(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Slot() после подтверждения error = %v; want %v: слот освобождён", err, store.ErrNotFound)
	}
	if len(f.gh.unlabeled) != 1 || len(f.gh.labels) != 0 || len(f.roles.commands) != 1 || len(f.roles.asked) != 1 {
		t.Errorf("снятий %d, меток %v, команд %d, вопросов о диффе %d; want метка снята, без выдачи, один вопрос",
			len(f.gh.unlabeled), f.gh.labels, len(f.roles.commands), len(f.roles.asked))
	}
	if kept, err := f.st.Snapshot(ctx, f.attempt.ID); err != nil || kept.CallID != call.ID || kept.Diff != "+правка\n" {
		t.Errorf("Snapshot() = %+v, %v; want снимок вызова %d с диффом", kept, err, call.ID)
	}

	// Ожидание не навсегда: по таймауту — разбор с исходной причиной.
	f.afterTheWait(clock, call)
	if ended := f.step(); ended.Stage != store.StageNeedsHuman || !strings.Contains(ended.Reason, refusal) ||
		len(f.roles.commands) != 1 {
		t.Errorf("Step() по таймауту = %+v, команд %d; want needs-human с исходной причиной и без выдачи",
			ended, len(f.roles.commands))
	}
}

func TestGitHubFailureDoesNotEndTheWaitForAPullRequest(t *testing.T) {
	for _, way := range firstCallWays {
		t.Run(way.name, func(t *testing.T) {
			// Вызов остановлен с сессией и ошибкой, записи ожидания ещё нет, GitHub недоступен, а
			// таймаут ТП давно истёк.
			f := newFixture(t, 0)
			ctx := context.Background()
			call := f.stoppedCall(refusal)
			clock := f.clock()
			*clock = call.FinishedAt.Add(f.config.Timeout).Add(time.Hour)
			f.gh.headErr = fmt.Errorf("PR %s: %w", repo, github.ErrUnavailable)
			if _, err := way.again(f); !errors.Is(err, github.ErrUnavailable) {
				t.Fatalf("%s() при отказе GitHub error = %v; want %v", way.name, err, github.ErrUnavailable)
			}
			// Недоступность GitHub не доказывает отсутствие PR: попытка там же, без записей, метки
			// и снимка — таймаут не считается без ответа GitHub.
			f.expectStage(store.StageDeveloping, "", "")
			if entries := journal(t, f); len(entries) != 0 || len(f.gh.labels) != 0 || len(f.roles.asked) != 0 ||
				len(f.roles.commands) != 0 {
				t.Errorf("после отказа GitHub записей %d, меток %v, вопросов о диффе %d, команд %d; want ни одного",
					len(entries), f.gh.labels, len(f.roles.asked), len(f.roles.commands))
			}
			// GitHub снова доступен: та же команда ведёт к ожиданию PR с причиной, а не к человеку.
			f.gh.headErr = nil
			result, err := way.again(f)
			if err != nil || result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "не найден") ||
				len(f.gh.labels) != 0 {
				t.Fatalf("%s() после восстановления GitHub = %+v, %v, метки %v; want ожидание PR", way.name, result, err,
					f.gh.labels)
			}
			// Ожидание сохраняется и при новом отказе GitHub, даже когда таймаут истёк.
			f.gh.headErr = fmt.Errorf("PR %s: %w", repo, github.ErrUnavailable)
			if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
				t.Fatalf("Step() при отказе GitHub error = %v; want %v", err, github.ErrUnavailable)
			}
			f.expectStage(store.StageWaitingPR, "", "не найден")
			if _, err := f.st.Snapshot(ctx, f.attempt.ID); err != nil {
				t.Errorf("Snapshot() после отказа GitHub error = %v; want прежний снимок", err)
			}
			// Только ответ GitHub «PR нет» по истёкшем таймауте ведёт к человеку с исходной причиной.
			f.gh.headErr = nil
			if ended := f.step(); ended.Stage != store.StageNeedsHuman || !strings.Contains(ended.Reason, refusal) ||
				len(f.gh.labeled) != 1 {
				t.Errorf("Step() после ответа GitHub = %+v, меток %d; want needs-human с исходной причиной", ended,
					len(f.gh.labeled))
			}
		})
	}
}

// snapshotRefusal is a way to make the snapshot of the worktree fail inside a check; install
// sets it up and returns the part of the cause the step names and what ends the refusal.
type snapshotRefusal struct {
	name    string
	install func(t *testing.T, f *fixture) (cause string, end func())
}

func TestFailedSnapshotInTheCheckLeavesTheCallToBeFoundAgain(t *testing.T) {
	// Отказ снимка внутри сверки — хранилище не сохраняет снимок или не отдаёт worktree — даёт
	// ошибку шага без единой записи; следующий Step находит тот же вызов и приходит к ожиданию
	// PR, а не ко второму developer. Повтор прямого шага идёт через ту же сверку.
	for _, refuse := range []snapshotRefusal{
		{name: "snapshots refused", install: refusedSnapshots},
		{name: "workspace unreadable", install: unreadableWorkspace},
	} {
		for _, way := range firstCallWays {
			t.Run(refuse.name+" "+way.name, func(t *testing.T) {
				f := newFixture(t, 0)
				call := f.stoppedCall(refusal)
				cause, end := refuse.install(t, f)
				if _, err := way.again(f); err == nil || !strings.Contains(err.Error(), cause) {
					t.Fatalf("%s() при отказе error = %v; want ошибка с %q", way.name, err, cause)
				}
				f.expectStage(store.StageDeveloping, "", "")
				if entries := journal(t, f); len(entries) != 0 || len(f.gh.labels) != 0 || len(f.roles.commands) != 0 {
					t.Fatalf("после отказа записей %d, меток %v, команд %d; want ни одной: отказ снимка не оставляет следов",
						len(entries), f.gh.labels, len(f.roles.commands))
				}
				end()
				returned := f.step()
				if returned.Stage != store.StageWaitingPR || len(f.roles.commands) != 0 ||
					f.interruptions(call.ID) != 1 {
					t.Errorf("Step() после отказа = %+v, команд %d, записей о прерывании %d; want ожидание PR без второй выдачи и с одной записью",
						returned, len(f.roles.commands), f.interruptions(call.ID))
				}
				if kept, err := f.st.Snapshot(context.Background(), f.attempt.ID); err != nil || kept.CallID != call.ID {
					t.Errorf("Snapshot() = %+v, %v; want снимок вызова %d, взятый повторным шагом", kept, err, call.ID)
				}
			})
		}
		t.Run(refuse.name+" direct step", func(t *testing.T) {
			// Шаг, которому вернулся вызов, не смог сохранить снимок: вызов остаётся без записи,
			// и следующий Step повторяет через ту же сверку.
			f := newFixture(t, 0)
			f.roles.failed = refusal
			cause, end := refuse.install(t, f)
			if _, err := f.d.Step(context.Background(), f.task.ID); err == nil || !strings.Contains(err.Error(), cause) {
				t.Fatalf("Step() при отказе error = %v; want ошибка с %q", err, cause)
			}
			f.expectStage(store.StageDeveloping, "", "")
			if entries := journal(t, f); len(entries) != 0 || len(f.roles.commands) != 1 {
				t.Fatalf("после отказа записей %d, команд %d; want ни одной записи и одна выдача", len(entries),
					len(f.roles.commands))
			}
			call := f.roles.calls[0]
			end()
			returned := f.step()
			if returned.Stage != store.StageWaitingPR || len(f.roles.commands) != 1 || f.interruptions(call.ID) != 1 {
				t.Errorf("Step() после отказа = %+v, команд %d, записей о прерывании %d; want ожидание PR без второй выдачи",
					returned, len(f.roles.commands), f.interruptions(call.ID))
			}
		})
	}
}

// refusedSnapshots makes the database refuse every write to the table of the snapshots, as a
// storage that fails does; end removes the refusal.
func refusedSnapshots(t *testing.T, f *fixture) (string, func()) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(f.dbPath)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open %s: %v", f.dbPath, err)
	}
	drop := func() {
		for _, event := range []string{"INSERT", "UPDATE"} {
			if _, err := db.Exec(`DROP TRIGGER IF EXISTS refuse_snapshots_` + event); err != nil {
				t.Errorf("DROP TRIGGER error = %v", err)
			}
		}
	}
	for _, event := range []string{"INSERT", "UPDATE"} {
		if _, err := db.Exec(`CREATE TRIGGER refuse_snapshots_` + event + ` BEFORE ` + event + ` ON snapshots
			BEGIN SELECT RAISE(ABORT, 'снимки недоступны'); END`); err != nil {
			t.Fatalf("CREATE TRIGGER error = %v", err)
		}
	}
	t.Cleanup(func() {
		drop()
		db.Close()
	})
	return "снимки недоступны", drop
}

// unreadableWorkspace makes the reading of the worktree of the task fail, as a storage that
// fails does: the dispatcher reads the worktree through its function; end restores it.
func unreadableWorkspace(t *testing.T, f *fixture) (string, func()) {
	t.Helper()
	former := f.d.workspace
	const cause = "хранилище недоступно"
	f.d.workspace = func(context.Context, int64) (store.Workspace, error) {
		return store.Workspace{}, errors.New(cause)
	}
	t.Cleanup(func() { f.d.workspace = former })
	return cause, func() { f.d.workspace = former }
}

func TestWaitingEntryWithoutACallEndsByTheTimeoutOfTheEntry(t *testing.T) {
	// Запись ожидания без вызова через диспетчер не возникает; если она есть, ожидание всё равно
	// ограничено — временем самой записи плюс таймаут ТП.
	f := newFixture(t, 0)
	ctx := context.Background()
	const reason = "вызов developer завершён, PR с веткой feature/11 в develop не найден"
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageWaitingPR, reason, "", 0, ""); err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	entries := journal(t, f)
	if len(entries) != 1 {
		t.Fatalf("записей = %d; want одна запись ожидания", len(entries))
	}
	clock := f.clock()
	*clock = entries[0].CreatedAt.Add(f.config.Timeout).Add(-time.Second)
	if kept := f.step(); kept.Stage != store.StageWaitingPR || kept.Reason != reason || len(f.gh.labels) != 0 {
		t.Fatalf("Step() до границы = %+v, метки %v; want ожидание как было", kept, f.gh.labels)
	}
	*clock = entries[0].CreatedAt.Add(f.config.Timeout)
	ended := f.step()
	if ended.Stage != store.StageNeedsHuman || !strings.Contains(ended.Reason, "не называет вызова") ||
		!strings.Contains(ended.Reason, "таймаут ТП") || !strings.Contains(ended.Reason, "снимок worktree не сохранён") {
		t.Errorf("Step() после границы = %+v; want needs-human с причиной записи без вызова", ended)
	}
	if len(f.gh.labeled) != 1 || len(f.roles.commands) != 0 {
		t.Errorf("меток %d, команд %d; want метка один раз и без выдачи", len(f.gh.labeled), len(f.roles.commands))
	}
}
