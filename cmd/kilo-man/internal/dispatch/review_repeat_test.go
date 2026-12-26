package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// earlierVerdict publishes in the pull request the only comment of the account of the reviewer:
// the verdict of an earlier round, created a minute before the call of the reviewer that comes
// next. That call publishes nothing, as a reviewer that spent its steps on the commands the role
// refuses: its single candidate comment lies outside its interval.
func (f *fixture) earlierVerdict() {
	f.t.Helper()
	f.publishComment(commentA, "IC_AAAA", reviewer, verdictBlock(Fail, headA, remarkScenario),
		func(call store.Call) time.Time { return call.StartedAt.Add(-time.Minute) })
}

// unconfirmedReviews lists the entries of the journal that say a call of the reviewer ended
// without a confirmed verdict: the reviewing stage with the call and without a kind.
func unconfirmedReviews(t *testing.T, f *fixture) []store.Event {
	t.Helper()
	var entries []store.Event
	for _, event := range events(t, f) {
		if event.Stage == store.StageReviewing && event.Role == runner.RoleReviewer && event.Kind == "" &&
			event.CallID > 0 {
			entries = append(entries, event)
		}
	}
	return entries
}

func TestReviewWithoutAVerdictIsRepeatedOnTheSameHeadUpToTheLimit(t *testing.T) {
	// Предел повторов равен пределу доработок: пока вызовы reviewer на HEAD не дают вердикта,
	// повторный шаг вызывает нового reviewer на том же HEAD, за пределом ведёт к человеку.
	for _, tc := range []struct {
		reworks, limit int
	}{
		{reworks: 0, limit: DefaultReworks},
		{reworks: 2, limit: 2},
		{reworks: 1, limit: 1},
	} {
		t.Run(fmt.Sprintf("reworks %d", tc.reworks), func(t *testing.T) {
			f := newFixture(t, tc.reworks)
			f.openPull(headA)
			f.step()
			f.earlierVerdict()
			var calls []int64
			for k := 1; k <= tc.limit; k++ {
				result := f.step()
				spent := fmt.Sprintf("повторов ревью потрачено %d из %d", k, tc.limit)
				if result.Stage != store.StageReviewing || result.SHA != headA ||
					!strings.Contains(result.Reason, "вердикт reviewer не подтверждён: комментарий создан ") ||
					!strings.Contains(result.Reason, "вне интервала вызова") || !strings.Contains(result.Reason, spent) {
					t.Fatalf("шаг %d = %+v; want reviewing на %s с причиной вне интервала вызова и %q",
						k, result, headA, spent)
				}
				// Причина попытки — та, что панель показывает как причину ожидания.
				f.expectStage(store.StageReviewing, headA, spent)
				// Каждый шаг — новый вызов reviewer на том же HEAD; для исполнителя роль reviewer
				// всегда начинается в свежей сессии.
				if len(f.roles.commands) != k+1 || f.roles.commands[k].Role != runner.RoleReviewer ||
					!strings.Contains(f.roles.commands[k].Message, "HEAD: "+headA) {
					t.Fatalf("шаг %d: команды %q; want вызов reviewer на %s", k, f.rolesOfCommands(), headA)
				}
				calls = append(calls, f.roles.calls[k].ID)
			}
			for i, call := range calls {
				for _, other := range calls[i+1:] {
					if call == other {
						t.Errorf("вызовы reviewer %v повторяют вызов %d", calls, call)
					}
				}
			}
			// Одна запись на вызов: шаг в reviewing по остановленному вызову не повторяет ту же запись.
			entries := unconfirmedReviews(t, f)
			if len(entries) != tc.limit {
				t.Fatalf("записей без подтверждённого вердикта = %d (%+v); want по одной на каждый из %d вызовов",
					len(entries), entries, tc.limit)
			}
			for i, entry := range entries {
				if entry.CallID != calls[i] || entry.SHA != headA {
					t.Errorf("запись %d = %+v; want вызов %d на %s", i, entry, calls[i], headA)
				}
			}

			// Предел повторов исчерпан: к человеку с причиной и меткой, без нового reviewer.
			ended := f.step()
			exhausted := fmt.Sprintf("исчерпан предел повторов ревью: %d из %d", tc.limit, tc.limit)
			if ended.Stage != store.StageNeedsHuman || ended.SHA != headA ||
				!strings.Contains(ended.Reason, exhausted) ||
				!strings.Contains(ended.Reason, "вердикт reviewer не подтверждён: ") {
				t.Errorf("Step() за пределом = %+v; want needs-human на %s с %q и причиной вызова",
					ended, headA, exhausted)
			}
			if len(f.roles.commands) != tc.limit+1 || len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 ||
				f.gh.labels[0] != store.LabelNeedsHuman {
				t.Errorf("команд %d, метки %v %v; want %d команд и %s на issue",
					len(f.roles.commands), f.gh.labeled, f.gh.labels, tc.limit+1, store.LabelNeedsHuman)
			}
			// В ожидании человека повторные шаги ничего не выдают и не пишут, а сверка ожидание не
			// трогает: его причина — не неподтверждённая остановка вызова.
			count, before := len(events(t, f)), f.attemptNow()
			if again := f.step(); again != ended || len(f.roles.commands) != tc.limit+1 ||
				len(events(t, f)) != count {
				t.Errorf("повторный Step() = %+v, команд %d, записей %d (было %d); want то же ожидание без выдачи и записи",
					again, len(f.roles.commands), len(events(t, f)), count)
			}
			if _, err := f.d.Recheck(context.Background(), f.task.ID); !errors.Is(err, ErrNoInterruptedCall) ||
				f.attemptNow() != before || len(events(t, f)) != count {
				t.Errorf("Recheck() = %v, попытка %+v, записей %d; want %v без изменений",
					err, f.attemptNow(), len(events(t, f)), ErrNoInterruptedCall)
			}
		})
	}
}

func TestVerdictConfirmedOnTheRepeatedStepIsAppliedAtTheLimit(t *testing.T) {
	// Предел повторов исчерпан, но между шагами вердикт последнего вызова подтверждён: повторный
	// шаг применяет его, а не ведёт к человеку и не вызывает нового reviewer.
	f := newFixture(t, 1)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.earlierVerdict()
	f.step()
	fail := verdictBlock(Fail, headA, remarkScenario)
	published(f, "IC_BBBB", commentB, fail, f.roles.calls[1].StartedAt)

	result := f.step()
	if result.Stage != store.StageRework || result.SHA != headA ||
		!strings.Contains(result.Reason, "reviewer: FAIL на "+headA) {
		t.Fatalf("Step() = %+v; want rework по вердикту, подтверждённому на повторном шаге", result)
	}
	if reviews, err := f.st.Reviews(ctx, f.attempt.ID); err != nil || len(reviews) != 1 ||
		reviews[0].CallID != f.roles.calls[1].ID {
		t.Errorf("Reviews() = %+v, %v; want FAIL от вызова %d", reviews, err, f.roles.calls[1].ID)
	}
	if len(f.roles.commands) != 2 || len(f.gh.labels) != 0 {
		t.Errorf("команд %d, метки %v; want без нового reviewer и без метки", len(f.roles.commands), f.gh.labels)
	}
}

func TestStoredVerdictOfTheCallInReviewingIsApplied(t *testing.T) {
	// Допуск подтвердил и сохранил вердикт, опубликованный во время вызова reviewer, а попытка
	// осталась в reviewing. Следующий шаг применяет сохранённый вердикт — как всякий вердикт,
	// подтверждённый сверкой повторного шага, — и не вызывает второго reviewer.
	f := newFixture(t, 0)
	ctx := context.Background()
	call := f.reviewingOnB()
	published(f, "IC_fail", manual, verdictBlock(Fail, headB, failItem), call.StartedAt)
	if got := f.admit(); got.Admitted {
		t.Fatalf("Admit() = %+v; want удержан открытыми пунктами", got)
	}
	count := len(f.roles.commands)

	result := f.step()
	if result.Stage != store.StageRework || result.SHA != headB ||
		!strings.Contains(result.Reason, "reviewer: FAIL на "+headB) {
		t.Fatalf("Step() = %+v; want rework по сохранённому FAIL", result)
	}
	if reviews, err := f.st.Reviews(ctx, f.attempt.ID); err != nil || len(reviews) != 2 ||
		reviews[1].CallID != call.ID || reviews[1].Verdict != Fail {
		t.Errorf("Reviews() = %+v, %v; want FAIL на %s от вызова %d", reviews, err, headB, call.ID)
	}
	if len(f.roles.commands) != count {
		t.Errorf("команд %d (было %d); want без второго reviewer", len(f.roles.commands), count)
	}
}

func TestReviewWithoutAVerdictCountsTheCallsNotTheEntries(t *testing.T) {
	// Прежний диспетчер писал ту же запись на каждом шаге. По ним потрачен один повтор — вызов
	// один, — и попытка не летит к человеку с первого повторного шага.
	f := newFixture(t, 2)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.earlierVerdict()
	first := f.step()
	call := f.roles.calls[1]
	for i := 0; i < 3; i++ {
		if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, first.Reason, headA,
			call.ID, runner.RoleReviewer); err != nil {
			t.Fatalf("SetStage(reviewing) error = %v", err)
		}
	}

	result := f.step()
	spent := fmt.Sprintf("повторов ревью потрачено %d из %d", 2, 2)
	if result.Stage != store.StageReviewing || result.SHA != headA || !strings.Contains(result.Reason, spent) ||
		len(f.roles.commands) != 3 || f.roles.commands[2].Role != runner.RoleReviewer ||
		len(f.gh.labels) != 0 {
		t.Errorf("Step() = %+v, роли %q, метки %v; want новый reviewer на %s и %q в причине",
			result, f.rolesOfCommands(), f.gh.labels, headA, spent)
	}
}

func TestReviewRepeatKeepsTheVerdictAndTheRunningCallAsBefore(t *testing.T) {
	const item = "новое | OPEN | повторный вызов нашёл непокрытый случай"
	fail := verdictBlock(Fail, headA, item)

	t.Run("verdict with an open item goes to the rework", func(t *testing.T) {
		// Повторный вызов reviewer публикует FAIL с открытым пунктом: доработка, как у любого ревью.
		f := newFixture(t, 2)
		ctx := context.Background()
		f.openPull(headA)
		f.step()
		f.earlierVerdict()
		if first := f.step(); first.Stage != store.StageReviewing {
			t.Fatalf("Step() = %+v; want reviewing после вызова без вердикта", first)
		}
		f.publishComment(commentB, "IC_BBBB", reviewer, fail, func(call store.Call) time.Time {
			return call.StartedAt
		})
		f.roles.nextOutput = reviewerOutput(fail, commentB)

		result := f.step()
		if result.Stage != store.StageRework || result.SHA != headA ||
			!strings.Contains(result.Reason, "reviewer: FAIL на "+headA) {
			t.Fatalf("Step() = %+v; want rework по FAIL повторного вызова", result)
		}
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil || len(reviews) != 1 || reviews[0].Verdict != Fail ||
			reviews[0].CallID != f.roles.calls[2].ID {
			t.Errorf("Reviews() = %+v, %v; want FAIL от повторного вызова %d", reviews, err, f.roles.calls[2].ID)
		}
		if remarks, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(remarks) != 1 ||
			remarks[0].Key != commentB+"#1" || remarks[0].Status != Open {
			t.Errorf("Remarks() = %+v, %v; want открытый пункт %s#1", remarks, err, commentB)
		}
		if entries := unconfirmedReviews(t, f); len(entries) != 1 || entries[0].CallID != f.roles.calls[1].ID {
			t.Errorf("записи без вердикта = %+v; want одна — по первому вызову %d", entries, f.roles.calls[1].ID)
		}
		if len(f.gh.labels) != 0 {
			t.Errorf("метки = %v; want без метки", f.gh.labels)
		}
	})

	t.Run("running call is left alone", func(t *testing.T) {
		// Повторный вызов reviewer ещё работает у исполнителя — как после перезапуска КМ посреди
		// него: шаг и сверки сообщают об этом, ничего не выдаётся и не записывается.
		f := newFixture(t, 2)
		ctx := context.Background()
		f.openPull(headA)
		f.step()
		f.earlierVerdict()
		f.step()
		running := f.interrupt(runner.RoleReviewer)
		saved := f.attemptNow()
		count := len(events(t, f))
		f.roles.recheckErr = fmt.Errorf("попытка %d: %w", f.attempt.ID, runner.ErrRoleRunning)
		want := Result{Stage: saved.Stage, Reason: RoleRunning, SHA: saved.SHA}
		for name, check := range map[string]func() (Result, error){
			"Recover": func() (Result, error) { return f.d.Recover(ctx, f.task.ID) },
			"Recheck": func() (Result, error) { return f.d.Recheck(ctx, f.task.ID) },
			"Step":    func() (Result, error) { return f.d.Step(ctx, f.task.ID) },
		} {
			if got, err := check(); err != nil || got != want {
				t.Errorf("%s() = %+v, %v; want %+v: работающий вызов не трогается", name, got, err, want)
			}
		}
		if got := f.attemptNow(); got != saved || len(events(t, f)) != count || len(f.roles.commands) != 2 ||
			len(f.gh.labeled) != 0 {
			t.Errorf("после сверк попытка = %+v, записей %d (было %d), команд %d, меток %d; want без изменений",
				got, len(events(t, f)), count, len(f.roles.commands), len(f.gh.labeled))
		}

		// Роль закончила и опубликовала FAIL с открытым пунктом: сверка применяет вердикт, и
		// попытка идёт в доработку без третьего reviewer.
		f.gh.pull.Comments = append(f.gh.pull.Comments, github.Comment{ID: "IC_BBBB", Author: reviewer,
			Body: fail, URL: commentB, CreatedAt: running.StartedAt})
		f.roles.recheckErr = nil
		result, err := f.d.Recheck(ctx, f.task.ID)
		if err != nil || result.Stage != store.StageRework || result.SHA != headA ||
			!strings.Contains(result.Reason, "reviewer: FAIL на "+headA) {
			t.Fatalf("Recheck() = %+v, %v; want rework по вердикту с открытым пунктом", result, err)
		}
		if reviews, err := f.st.Reviews(ctx, f.attempt.ID); err != nil || len(reviews) != 1 ||
			reviews[0].CallID != running.ID {
			t.Errorf("Reviews() = %+v, %v; want FAIL от вызова %d", reviews, err, running.ID)
		}
		if len(f.roles.commands) != 2 {
			t.Errorf("команд %d; want 2: без третьего reviewer", len(f.roles.commands))
		}
	})
}

func TestReviewRepeatWaitsForAFreeSlot(t *testing.T) {
	// На ревью следует фактическому запуску reviewer: повтор без свободного слота ждёт его.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.earlierVerdict()
	f.step()
	// Другая задача того же предела слотов держит единственный слот своей резервацией.
	other, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwDOther", Number: 12,
		Title: "Другая задача", Body: issueBody, URL: "https://github.com/example/tp/issues/12"}, 1)
	if err != nil {
		t.Fatalf("Reserve() другой задачи error = %v", err)
	}

	// Причина ожидания называет и потраченные повторы: один вызов без вердикта на HEAD.
	waited := f.step()
	reason := slotWait(1, DefaultReworks)
	if waited.Stage != store.StageWaitingReview || waited.SHA != headA || waited.Reason != reason ||
		len(f.roles.commands) != 2 {
		t.Fatalf("Step() при занятом слоте = %+v, команд %d; want %s с причиной %q без выдачи",
			waited, len(f.roles.commands), store.StageWaitingReview, reason)
	}
	f.expectStage(store.StageWaitingReview, headA, reason)
	// Опрос при занятом слоте не дублирует запись ожидания.
	count := len(events(t, f))
	if again := f.step(); again != waited || len(events(t, f)) != count {
		t.Errorf("повторный Step() = %+v, записей %d (было %d); want то же ожидание без новой записи",
			again, len(events(t, f)), count)
	}

	// Слот свободен: новый reviewer на том же HEAD, счётчик повторов сохраняется.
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

// repeatIssues lists the entries of the journal about the repeated call of the reviewer that a
// step set out to issue: the reviewing stage without a call, so an entry spends no repeat. The
// entries name the issue itself and, when the call could not be made, the cause.
func repeatIssues(t *testing.T, f *fixture) []store.Event {
	t.Helper()
	var entries []store.Event
	for _, event := range events(t, f) {
		if event.Stage == store.StageReviewing && event.CallID == 0 && event.Role == "" &&
			strings.HasPrefix(event.Reason, "вызов reviewer, повтор ревью ") {
			entries = append(entries, event)
		}
	}
	return entries
}

// reviewWithoutAVerdict opens the pull request on A, runs the developer and lets the first call
// of the reviewer end stopped without a verdict, as on the stand: the attempt stands in the
// reviewing with the entry about the call and one repeat spent.
func reviewWithoutAVerdict(f *fixture) Result {
	f.t.Helper()
	f.openPull(headA)
	f.step()
	unconfirmed := f.step()
	if unconfirmed.Stage != store.StageReviewing || !strings.Contains(unconfirmed.Reason,
		unconfirmedReview+"в PR #7 нет комментария вердикта") ||
		!strings.Contains(unconfirmed.Reason, fmt.Sprintf("повторов ревью потрачено 1 из %d", DefaultReworks)) {
		f.t.Fatalf("Step() = %+v; want %s с записью о вызове reviewer без вердикта и одним потраченным повтором",
			unconfirmed, store.StageReviewing)
	}
	if calls := f.rolesOfCommands(); len(calls) != 2 || calls[1] != runner.RoleReviewer ||
		f.roles.calls[1].State != store.CallStopped {
		f.t.Fatalf("вызовы = %q %+v; want developer и остановленный reviewer", calls, f.roles.calls)
	}
	return unconfirmed
}

func TestReviewRepeatIsJournaledWhenTheStepIssuesIt(t *testing.T) {
	// Шаг, который выдаёт повтор, записывает его в журнал до вызова — «вызов reviewer, повтор
	// ревью N из M» без вызова, так что запись не тратит повтор. Пока вызов идёт, причина
	// попытки называет выданный повтор, а не прежний неподтверждённый вердикт.
	f := newFixture(t, 0)
	reviewWithoutAVerdict(f)
	var during store.Attempt
	f.roles.afterCall = func(call store.Call) {
		f.roles.afterCall = nil
		during = f.attemptNow()
	}

	repeated := f.step()
	issue := fmt.Sprintf("вызов reviewer, повтор ревью 2 из %d", DefaultReworks)
	if repeated.Stage != store.StageReviewing || repeated.SHA != headA ||
		!strings.Contains(repeated.Reason, fmt.Sprintf("повторов ревью потрачено 2 из %d", DefaultReworks)) {
		t.Fatalf("Step() = %+v; want %s на %s со счётчиком 2 из %d", repeated, store.StageReviewing, headA, DefaultReworks)
	}
	if roles := f.rolesOfCommands(); len(roles) != 3 || roles[2] != runner.RoleReviewer ||
		!strings.Contains(f.roles.commands[2].Message, "HEAD: "+headA) ||
		!strings.Contains(f.roles.commands[1].Message, "HEAD: "+headA) {
		t.Fatalf("роли = %q; want второй reviewer на том же HEAD %s", roles, headA)
	}
	if during.Stage != store.StageReviewing || during.Reason != issue {
		t.Errorf("попытка во время повторного вызова = %+v; want %s с причиной %q", during, store.StageReviewing, issue)
	}
	all := events(t, f)
	if len(all) != 5 || all[3].Stage != store.StageReviewing || all[3].Reason != issue || all[3].SHA != headA ||
		all[3].CallID != 0 || all[3].Role != "" {
		t.Errorf("журнал = %+v; want запись %q без вызова между записями о двух вызовах без вердикта", all, issue)
	}
	if entries := unconfirmedReviews(t, f); len(entries) != 2 {
		t.Errorf("записей без подтверждённого вердикта = %d (%+v); want 2: запись о выдаче не тратит повтор",
			len(entries), entries)
	}
	if issues := repeatIssues(t, f); len(issues) != 1 || issues[0].Reason != issue {
		t.Errorf("записи выдачи = %+v; want одна %q", issues, issue)
	}
}

func TestReviewRepeatNamesTheCauseWhenTheCallIsNotMade(t *testing.T) {
	// Повтор выдать нельзя. Причина называет повтор и то, что помешало, — а не запись о
	// неподтверждённом вердикте; нового вызова нет.
	t.Run("executor refuses the call", func(t *testing.T) {
		// У попытки есть вызов без подтверждённой остановки: исполнитель отказывает, и попытка
		// идёт к человеку с причиной отказа.
		f := newFixture(t, 0)
		ctx := context.Background()
		reviewWithoutAVerdict(f)
		if _, err := f.st.TakeSlot(ctx, f.attempt.ID, 1); err != nil {
			t.Fatalf("TakeSlot() error = %v", err)
		}
		f.roles.refuse = fmt.Errorf("попытка %d: %w: остановка вызова %d не подтверждена", f.attempt.ID, store.ErrCallActive,
			f.roles.calls[1].ID)

		result := f.step()
		if result.Stage != store.StageNeedsHuman || result.SHA != headA ||
			!strings.HasPrefix(result.Reason, "вызов reviewer, повтор ревью 2 из "+fmt.Sprint(DefaultReworks)+" не выдан: ") ||
			!strings.Contains(result.Reason, "остановка вызова") || strings.Contains(result.Reason, unconfirmedReview) {
			t.Fatalf("Step() = %+v; want %s на %s с причиной повторного вызова, который не выдан",
				result, store.StageNeedsHuman, headA)
		}
		if len(f.roles.calls) != 2 || len(f.gh.labels) != 1 {
			t.Errorf("вызовов %d, метки %v; want 2 вызова и %s: повтор не выдан, попытка у человека",
				len(f.roles.calls), f.gh.labels, store.LabelNeedsHuman)
		}
	})

	t.Run("call fails", func(t *testing.T) {
		// Вызов не удался по другой причине: шаг возвращает её, попытка остаётся в reviewing, и
		// причина попытки называет повтор и сбой. Когда исполнитель снова принимает вызовы,
		// следующий шаг выдаёт повтор.
		const failure = "исполнитель не ответил: соединение отклонено"
		f := newFixture(t, 0)
		reviewWithoutAVerdict(f)
		f.roles.refuse = errors.New(failure)

		if _, err := f.d.Step(context.Background(), f.task.ID); err == nil || !strings.Contains(err.Error(), failure) {
			t.Fatalf("Step() error = %v; want сбой вызова %q", err, failure)
		}
		want := "вызов reviewer, повтор ревью 2 из " + fmt.Sprint(DefaultReworks) + " не выдан: " + failure
		if got := f.attemptNow(); got.Stage != store.StageReviewing || got.SHA != headA || got.Reason != want {
			t.Fatalf("попытка после сбоя = %+v; want %s на %s с причиной %q", got, store.StageReviewing, headA, want)
		}
		if len(f.roles.calls) != 2 || len(f.gh.labels) != 0 {
			t.Errorf("вызовов %d, метки %v; want 2 вызова и ни одной метки: сбой шага не ведёт к человеку",
				len(f.roles.calls), f.gh.labels)
		}
		issue := "вызов reviewer, повтор ревью 2 из " + fmt.Sprint(DefaultReworks)
		if issues := repeatIssues(t, f); len(issues) != 2 || issues[0].Reason != issue || issues[1].Reason != want {
			t.Errorf("записи выдачи = %+v; want %q и следом %q", issues, issue, want)
		}

		f.roles.refuse = nil
		repeated := f.step()
		if repeated.Stage != store.StageReviewing || len(f.roles.calls) != 3 || f.roles.calls[2].Role != runner.RoleReviewer ||
			!strings.Contains(f.roles.commands[len(f.roles.commands)-1].Message, "HEAD: "+headA) {
			t.Fatalf("Step() после восстановления = %+v, вызовы %+v; want повтор на %s", repeated, f.roles.calls, headA)
		}
		all := events(t, f)
		if last, before := all[len(all)-1], all[len(all)-2]; last.CallID != f.roles.calls[2].ID ||
			!strings.HasPrefix(last.Reason, unconfirmedReview) || before.Reason != issue {
			t.Errorf("журнал в конце = %+v; want запись выдачи %q перед записью о вызове %d",
				all, issue, f.roles.calls[2].ID)
		}
	})
}

func TestRepeatReviewCallWithoutAnEntryIsCheckedBeforeAnotherReviewer(t *testing.T) {
	// Повторный вызов reviewer завершился, а шаг не дошёл до записи о нём. Следующий шаг сверяет
	// этот вызов — последний по записям вызовов, — а не прежний с записью, и не запускает третьего
	// reviewer вслепую.
	for _, published := range []bool{true, false} {
		t.Run(fmt.Sprintf("verdict published %v", published), func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.openPull(headA)
			f.step()
			f.earlierVerdict()
			f.step()
			lost := f.ended(verdictBlock(Fail, headA, remarkScenario), commentB, published)

			result := f.step()
			if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer" {
				t.Errorf("роли = %q; want без третьего reviewer: вызов без записи сверен первым", roles)
			}
			if !published {
				// Вердикта нет: одна новая запись — об этом вызове, со счётчиком повторов.
				spent := fmt.Sprintf("повторов ревью потрачено %d из %d", 2, DefaultReworks)
				f.expectStage(store.StageReviewing, headA, spent)
				entries := unconfirmedReviews(t, f)
				if len(entries) != 2 || entries[1].CallID != lost.ID {
					t.Errorf("записи без вердикта = %+v; want записи о двух вызовах, вторая — %d", entries, lost.ID)
				}
				return
			}
			if result.Stage != store.StageRework || !strings.Contains(result.Reason, "reviewer: FAIL на "+headA) {
				t.Fatalf("Step() = %+v; want rework по вердикту вызова без записи", result)
			}
			if reviews, err := f.st.Reviews(ctx, f.attempt.ID); err != nil || len(reviews) != 1 ||
				reviews[0].CallID != lost.ID {
				t.Errorf("Reviews() = %+v, %v; want FAIL от вызова без записи %d", reviews, err, lost.ID)
			}
			if entries := unconfirmedReviews(t, f); len(entries) != 1 {
				t.Errorf("записи без вердикта = %+v; want одна — по первому вызову", entries)
			}
		})
	}
}
