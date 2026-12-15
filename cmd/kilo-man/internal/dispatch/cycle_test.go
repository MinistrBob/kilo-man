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

const commentB = prURL + "#issuecomment-22"
const commentC = prURL + "#issuecomment-23"

// head returns a commit identity distinct for n.
func head(n int) string {
	return fmt.Sprintf("%036x%04d", n, n)
}

// failOn runs the checks of the commit with a confirmed FAIL of the reviewer: the attempt
// stands in the rework on the commit. The attempt must wait for the checks of the commit.
func (f *fixture) failOn(commit, link string) {
	f.t.Helper()
	fail := verdictBlock(Fail, commit, remarkScenario)
	delete(f.gh.ci, commit)
	f.publishComment(link, "IC_"+strings.ToUpper(commit[:4]), reviewer, fail,
		func(call store.Call) time.Time { return call.StartedAt })
	f.roles.nextOutput = reviewerOutput(fail, link)
	f.step()
	f.expectStage(store.StageRework, commit, "reviewer: FAIL")
}

func (f *fixture) rolesOfCommands() []string {
	var roles []string
	for _, cmd := range f.roles.commands {
		roles = append(roles, cmd.Role)
	}
	return roles
}

// pushDuringRework moves the HEAD of the pull request to commit while the next call of the
// developer runs, as the developer does in a rework.
func (f *fixture) pushDuringRework(commit string) {
	f.roles.afterCall = func(call store.Call) {
		f.roles.afterCall = nil
		if call.Role == runner.RoleDeveloper {
			f.openPull(commit)
		}
	}
}

func TestReworkIsIssuedInTheSamePlaceAndStartsANewCycle(t *testing.T) {
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)

	before := len(f.roles.commands)
	f.pushDuringRework(headB)
	result := f.step()
	if result.Stage != store.StageWaitingPRCI || result.SHA != headB || !strings.Contains(result.Reason, headB) {
		t.Errorf("Step() = %+v; want %s на %s", result, store.StageWaitingPRCI, headB)
	}
	if len(f.roles.commands) != before+1 {
		t.Fatalf("запущено %d вызовов; want %d", len(f.roles.commands), before+1)
	}
	cmd := f.roles.commands[before]
	if cmd.Role != runner.RoleDeveloper || cmd.Fresh || cmd.Worktree != f.config.Worktree ||
		cmd.Branch != branch || cmd.Model != "provider/model" {
		t.Errorf("команда доработки = %+v; want developer в прежних ветке и worktree, без новой сессии", cmd)
	}
	last := f.roles.calls[before]
	if last.Role != runner.RoleDeveloper || last.State != store.CallStopped {
		t.Errorf("вызов доработки = %+v; want остановленный вызов developer", last)
	}
	for _, want := range []string{"PR #7", prURL, "Проверенный SHA: " + headA, commentA + "#1",
		"при повторном запуске создаётся вторая запись", "статус: " + Open, "ответь комментарием в PR",
		f.config.Worktree, branch, base} {
		if !strings.Contains(cmd.Message, want) {
			t.Errorf("сообщение доработки не содержит %q:\n%s", want, cmd.Message)
		}
	}
	pull, err := f.st.PullRequest(context.Background(), f.attempt.ID)
	if err != nil || pull.Number != 7 || pull.HeadSHA != headB || pull.HeadBranch != branch || pull.BaseBranch != base {
		t.Errorf("PullRequest() = %+v, %v; want PR 7 на %s", pull, err, headB)
	}
	events, err := f.st.Events(context.Background(), f.attempt.ID)
	if err != nil || len(events) != 5 {
		t.Fatalf("Events() = %+v, %v; want 5 записей", events, err)
	}
	issued, cycle := events[3], events[4]
	if issued.Stage != store.StageRework || issued.CallID != last.ID || issued.Role != runner.RoleDeveloper ||
		issued.SHA != headA || issued.Reason != "выдана доработка 1" {
		t.Errorf("запись выдачи = %+v; want rework с вызовом developer %d на %s", issued, last.ID, headA)
	}
	if cycle.Stage != store.StageWaitingPRCI || cycle.CallID != last.ID || cycle.Role != runner.RoleDeveloper ||
		cycle.SHA != headB || !strings.Contains(cycle.Reason, headB) {
		t.Errorf("запись нового цикла = %+v; want waiting-pr-ci с тем же вызовом на %s", cycle, headB)
	}

	// Результаты A и B раздельны: успех A не засчитывается как проверка B.
	f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "queued"})
	result = f.step()
	if result.Stage != store.StageWaitingPRCI || result.SHA != headB {
		t.Errorf("Step() при идущем CI на B = %+v; want ожидание на %s", result, headB)
	}
	if key := f.gh.keys[len(f.gh.keys)-1]; key.SHA != headB || key.Event != github.EventPullRequest ||
		key.Branch != branch || key.Repo != repo {
		t.Errorf("ключ CI = %+v; want %s на %s по событию %s", key, headB, branch, github.EventPullRequest)
	}
	calls := len(f.roles.commands)
	delete(f.gh.ci, headB)
	result = f.step()
	if result.Stage != store.StageReviewing || result.SHA != headB || len(f.roles.commands) != calls+1 ||
		f.roles.commands[calls].Role != runner.RoleReviewer || !strings.Contains(f.roles.commands[calls].Message, "HEAD: "+headB) {
		t.Errorf("Step() после успеха CI на B = %+v, вызовов %d; want новый вызов reviewer на %s, а не прежний FAIL",
			result, len(f.roles.commands), headB)
	}
	reviews, err := f.st.Reviews(context.Background(), f.attempt.ID)
	if err != nil || len(reviews) != 1 || reviews[0].SHA != headA || reviews[0].Verdict != Fail {
		t.Errorf("Reviews() = %+v, %v; want только FAIL на %s, пока вердикт по B не подтверждён", reviews, err, headA)
	}
}

func TestReworkKeepsWaitingWhenTheHeadDoesNotMove(t *testing.T) {
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)

	result := f.step()
	if result.Stage != store.StageRework || result.SHA != headA || !strings.Contains(result.Reason, "не изменился") {
		t.Errorf("Step() = %+v; want rework на %s с причиной о прежнем HEAD", result, headA)
	}
	f.expectStage(store.StageRework, headA, "не изменился")
	// Выдача доработки и её результат без нового HEAD — две записи с вызовом developer.
	if events, err := f.st.Events(context.Background(), f.attempt.ID); err != nil || len(events) != 5 ||
		events[3].CallID == 0 || events[3].Role != runner.RoleDeveloper || events[4].CallID != events[3].CallID ||
		!strings.Contains(events[4].Reason, "не изменился") {
		t.Errorf("Events() = %+v, %v; want выдача доработки записана с вызовом developer", events, err)
	}
	// Developer запушил исправление позже: новый цикл начинается без новой выдачи.
	f.openPull(headB)
	calls := len(f.roles.commands)
	result = f.step()
	if result.Stage != store.StageWaitingPRCI || result.SHA != headB || len(f.roles.commands) != calls {
		t.Errorf("Step() = %+v, вызовов %d; want %s на %s без нового вызова", result, len(f.roles.commands),
			store.StageWaitingPRCI, headB)
	}
}

func TestFailedCheckSendsTheDeveloperToReworkWithTheCheck(t *testing.T) {
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	f.setCI(headA, github.Check{Name: "check", State: github.CIFailure, Status: "completed", Conclusion: "failure", URL: jobURL})
	f.step()
	f.expectStage(store.StageRework, headA, "упали проверки")
	f.pushDuringRework(headB)
	f.step()
	cmd := f.roles.commands[len(f.roles.commands)-1]
	for _, want := range []string{"check: failure " + jobURL, "Проверенный SHA: " + headA, "Замечания reviewer:\n- нет"} {
		if !strings.Contains(cmd.Message, want) {
			t.Errorf("сообщение доработки не содержит %q:\n%s", want, cmd.Message)
		}
	}
	f.expectStage(store.StageWaitingPRCI, headB, "")
	if reworks, err := f.st.IssuedCalls(context.Background(), f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || reworks != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1", reworks, err)
	}
}

func TestReworkLimitEndsInTheHuman(t *testing.T) {
	t.Run("limit of one", func(t *testing.T) {
		f := newFixture(t, 1)
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		f.pushDuringRework(headB)
		f.step() // доработка 1 выдана, новый цикл на B
		f.failOn(headB, commentB)

		calls := len(f.roles.commands)
		result := f.step()
		if result.Stage != store.StageNeedsHuman || result.SHA != headB ||
			!strings.Contains(result.Reason, "исчерпан предел доработок: 1 из 1") {
			t.Errorf("Step() = %+v; want needs-human на %s с исчерпанным пределом", result, headB)
		}
		if len(f.roles.commands) != calls {
			t.Errorf("запущено %d вызовов, было %d; want без новой выдачи", len(f.roles.commands), calls)
		}
		if got := f.gh.labeled; len(got) != 1 || got[0] != 11 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
			t.Errorf("метки = %v %v; want на issue 11 поставлена %s", got, f.gh.labels, store.LabelNeedsHuman)
		}
		events, err := f.st.Events(context.Background(), f.attempt.ID)
		if err != nil || events[len(events)-1].Stage != store.StageNeedsHuman ||
			!strings.Contains(events[len(events)-1].Reason, "исчерпан предел доработок") || events[len(events)-1].SHA != headB {
			t.Errorf("Events() в конце = %+v, %v; want needs-human с причиной в истории", events, err)
		}
		// Повторные запуски ничего не выдают.
		again := f.step()
		if again != result || len(f.roles.commands) != calls || len(f.gh.labeled) != 1 {
			t.Errorf("повторный Step() = %+v, вызовов %d, меток %d; want тот же результат без выдачи",
				again, len(f.roles.commands), len(f.gh.labeled))
		}
	})

	t.Run("default limit of three", func(t *testing.T) {
		f := newFixture(t, 0)
		if f.d.config.Reworks != DefaultReworks {
			t.Fatalf("предел доработок = %d; want по умолчанию %d", f.d.config.Reworks, DefaultReworks)
		}
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		for round := 1; round <= DefaultReworks; round++ {
			next := head(10 + round)
			f.pushDuringRework(next)
			f.step() // доработка round выдана, новый цикл на следующем коммите
			f.expectStage(store.StageWaitingPRCI, next, "")
			if reworks, err := f.st.IssuedCalls(context.Background(), f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil ||
				reworks != round {
				t.Fatalf("раунд %d: IssuedCalls(rework, developer) = %d, %v; want %d", round, reworks, err, round)
			}
			f.failOn(next, prURL+"#issuecomment-"+next[:2])
		}
		// FAIL после третьей доработки: предел исчерпан, новая выдача не начинается.
		f.expectStage(store.StageRework, head(10+DefaultReworks), "reviewer: FAIL")
		calls := len(f.roles.commands)
		result := f.step()
		if result.Stage != store.StageNeedsHuman ||
			!strings.Contains(result.Reason, fmt.Sprintf("исчерпан предел доработок: %d из %d", DefaultReworks, DefaultReworks)) {
			t.Errorf("Step() = %+v; want needs-human с пределом %d", result, DefaultReworks)
		}
		if len(f.roles.commands) != calls {
			t.Errorf("запущено %d вызовов, было %d; want без новой выдачи", len(f.roles.commands), calls)
		}
	})
}

func TestRemarkForTheOwnerEndsInTheHumanInsteadOfRework(t *testing.T) {
	const question = "новое | NEEDS-HUMAN | повторять ли выдачу при ошибке записи?"
	// Открытое замечание и вопрос рядом: вопрос побеждает, доработка не выдаётся.
	for _, remarks := range [][]string{{remarkScenario, question}, {question}} {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		fail := verdictBlock(Fail, headA, remarks...)
		delete(f.gh.ci, headA)
		f.publishComment(commentA, "IC_AAAA", reviewer, fail, func(call store.Call) time.Time { return call.StartedAt })
		f.roles.nextOutput = reviewerOutput(fail, commentA)
		result := f.step()
		if result.Stage != store.StageNeedsHuman || result.SHA != headA ||
			!strings.Contains(result.Reason, "повторять ли выдачу при ошибке записи?") ||
			!strings.Contains(result.Reason, commentA) || strings.Contains(result.Reason, remarkScenario) {
			t.Errorf("Step() = %+v; want needs-human на %s с вопросом из пункта", result, headA)
		}
		ctx := context.Background()
		if len(f.roles.commands) != 2 || f.rolesOfCommands()[1] != runner.RoleReviewer {
			t.Errorf("роли вызовов = %q; want developer и reviewer, без доработки", f.rolesOfCommands())
		}
		if len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman || f.gh.labeled[0] != 11 {
			t.Errorf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
		}
		// Вердикт и замечания сохранены: вопрос и открытое замечание остаются в истории.
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil || len(reviews) != 1 || reviews[0].Verdict != Fail || reviews[0].SHA != headA {
			t.Errorf("Reviews() = %+v, %v; want FAIL на %s", reviews, err, headA)
		}
		saved, err := f.st.Remarks(ctx, f.attempt.ID)
		if err != nil || len(saved) != len(remarks) {
			t.Fatalf("Remarks() = %+v, %v; want %d замечания", saved, err, len(remarks))
		}
		if saved[len(saved)-1].Status != NeedsHuman || saved[len(saved)-1].ReviewID != reviews[0].ID {
			t.Errorf("вопрос = %+v; want %s от ревью %d", saved[len(saved)-1], NeedsHuman, reviews[0].ID)
		}
		events, err := f.st.Events(ctx, f.attempt.ID)
		last := events[len(events)-1]
		if err != nil || last.Stage != store.StageNeedsHuman ||
			last.CallID != f.roles.calls[1].ID || last.Role != runner.RoleReviewer || last.Reason != result.Reason {
			t.Errorf("Events() в конце = %+v, %v; want needs-human с вызовом reviewer и вопросом", events, err)
		}
		if again := f.step(); again != result || len(f.roles.commands) != 2 || len(f.gh.labels) != 1 {
			t.Errorf("повторный Step() = %+v, вызовов %d, меток %d; want тот же результат без выдачи",
				again, len(f.roles.commands), len(f.gh.labels))
		}
	}
}

func TestReworkIsNotIssuedWhileTheStopOfACallIsUnconfirmed(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)

	// Прежний вызов не подтверждён остановленным: исполнитель отказывает, слот и worktree
	// остаются удержанными прежним вызовом.
	slot, err := f.st.TakeSlot(ctx, f.attempt.ID, 1)
	if err != nil {
		t.Fatalf("TakeSlot() error = %v", err)
	}
	f.roles.refuse = fmt.Errorf("попытка %d: %w: остановка вызова 2 не подтверждена", f.attempt.ID, store.ErrCallActive)
	calls := len(f.roles.calls)
	result := f.step()
	if result.Stage != store.StageNeedsHuman || result.SHA != headA || !strings.Contains(result.Reason, "не выдан") ||
		!strings.Contains(result.Reason, "не подтверждена") {
		t.Errorf("Step() = %+v; want needs-human на %s с причиной отказа", result, headA)
	}
	if len(f.roles.calls) != calls {
		t.Errorf("запущено %d вызовов, было %d; want доработка не выдана", len(f.roles.calls), calls)
	}
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
		t.Errorf("Slot() = %+v, %v; want удержанный %+v", held, err, slot)
	}
	if workspace, err := f.st.Workspace(ctx, f.task.ID); err != nil || workspace.Path != f.config.Worktree ||
		workspace.Branch != branch {
		t.Errorf("Workspace() = %+v, %v; want удержанные %s на %s", workspace, err, f.config.Worktree, branch)
	}
	events, err := f.st.Events(ctx, f.attempt.ID)
	if err != nil || events[len(events)-1].Stage != store.StageNeedsHuman || events[len(events)-1].SHA != headA ||
		events[len(events)-1].Reason != result.Reason {
		t.Errorf("Events() в конце = %+v, %v; want needs-human с причиной попытки", events, err)
	}
	if len(f.gh.labeled) != 1 || f.gh.labeled[0] != 11 || len(f.gh.labels) != 1 ||
		f.gh.labels[0] != store.LabelNeedsHuman {
		t.Errorf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
	}
	// Повторные запуски в needs-human ничего не выдают, даже когда исполнитель снова доступен.
	f.roles.refuse = nil
	commands := len(f.roles.commands)
	again := f.step()
	if again != result || len(f.roles.commands) != commands || len(f.gh.labeled) != 1 {
		t.Errorf("повторный Step() = %+v, команд %d, меток %d; want тот же результат без выдачи",
			again, len(f.roles.commands), len(f.gh.labeled))
	}
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
		t.Errorf("Slot() после повторного шага = %+v, %v; want всё ещё удержанный", held, err)
	}

	t.Run("label refused keeps the stage", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		f.roles.refuse = fmt.Errorf("попытка %d: %w: остановка вызова 2 не подтверждена", f.attempt.ID, store.ErrCallActive)
		f.gh.labelErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnauthorized)
		if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnauthorized) {
			t.Fatalf("Step() error = %v; want %v", err, github.ErrUnauthorized)
		}
		f.expectStage(store.StageRework, headA, "reviewer: FAIL")
		// Метка не поставлена: переход не записан, журнал не заканчивается на needs-human.
		if events, err := f.st.Events(ctx, f.attempt.ID); err != nil || events[len(events)-1].Stage == store.StageNeedsHuman {
			t.Errorf("после отказа метки журнал заканчивается на needs-human: %+v, %v", events, err)
		}
		// GitHub снова доступен: тот же шаг переводит задачу к человеку.
		f.gh.labelErr = nil
		if result := f.step(); result.Stage != store.StageNeedsHuman {
			t.Errorf("Step() = %+v; want needs-human", result)
		}
		if len(f.gh.labeled) != 1 {
			t.Errorf("меток %d; want 1", len(f.gh.labeled))
		}
	})
}

func TestCallWithoutConfirmedStopEndsInTheHuman(t *testing.T) {
	for _, stage := range []string{store.StageDeveloping, store.StageRework, store.StageReviewing} {
		t.Run(stage, func(t *testing.T) {
			f := newFixture(t, 0)
			f.openPull(headA)
			var sha string
			switch stage {
			case store.StageDeveloping:
				sha = ""
			case store.StageRework:
				f.step()
				f.failOn(headA, commentA)
				sha = headA
			case store.StageReviewing:
				f.step()
				if _, err := f.st.SetStage(context.Background(), f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
					t.Fatalf("SetStage() error = %v", err)
				}
				sha = headA
			}
			f.roles.unknown = true
			result := f.step()
			if result.Stage != store.StageNeedsHuman || result.SHA != sha ||
				!strings.Contains(result.Reason, "без подтверждения остановки") {
				t.Errorf("Step() = %+v; want needs-human на %q с причиной остановки", result, sha)
			}
			call := f.roles.calls[len(f.roles.calls)-1]
			events, err := f.st.Events(context.Background(), f.attempt.ID)
			last := events[len(events)-1]
			if err != nil || last.Stage != store.StageNeedsHuman ||
				last.CallID != call.ID || last.Role != call.Role {
				t.Errorf("Events() в конце = %+v, %v; want needs-human с вызовом %d роли %s", events, err, call.ID, call.Role)
			}
			if len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v; want %s", f.gh.labels, store.LabelNeedsHuman)
			}
			// Вывод вызова без подтверждённой остановки — не вердикт: ревью не ссылается на него.
			reviews, err := f.st.Reviews(context.Background(), f.attempt.ID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("Reviews() error = %v", err)
			}
			for _, review := range reviews {
				if review.CallID == call.ID {
					t.Errorf("Reviews() ссылается на вызов %d с неподтверждённой остановкой: %+v", call.ID, review)
				}
			}
		})
	}
}

func TestFailedFirstCallEndsInTheHuman(t *testing.T) {
	// Первый вызов developer упал до запуска роли — на стенде так закончилась неудачная подготовка
	// worktree: вызов остановлен с причиной и без сессии. Повторный шаг упал бы так же, поэтому
	// попытка идёт к человеку с причиной вызова, а не ждёт PR, которого никто не откроет.
	const cause = "подготовка worktree не удалась: clone: exit status 128"
	t.Run("failure before the role started", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.roles.failed, f.roles.bare = cause, true
		f.openPull(headA) // even with the pull request there, the failed call goes to the human

		result := f.step()
		if result.Stage != store.StageNeedsHuman || result.SHA != "" || !strings.Contains(result.Reason, cause) ||
			!strings.Contains(result.Reason, "вызов developer первой выдачи") {
			t.Errorf("Step() = %+v; want needs-human с причиной вызова", result)
		}
		f.expectStage(store.StageNeedsHuman, "", cause)
		call := f.roles.calls[0]
		last := events(t, f)
		if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID ||
			entry.Role != runner.RoleDeveloper || entry.Reason != result.Reason {
			t.Errorf("запись в журнале = %+v; want needs-human с вызовом %d и причиной", entry, call.ID)
		}
		if len(f.gh.labeled) != 1 || f.gh.labeled[0] != 11 || len(f.gh.labels) != 1 ||
			f.gh.labels[0] != store.LabelNeedsHuman {
			t.Errorf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
		}
		// Повторные шаги ничего не выдают; сверка не считает ожидание неподтверждённой остановкой.
		if again := f.step(); again != result || len(f.roles.commands) != 1 {
			t.Errorf("повторный Step() = %+v, команд %d; want тот же результат без новой выдачи",
				again, len(f.roles.commands))
		}
		if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
			t.Errorf("Recheck() error = %v; want %v: ожидание по причине вызова — не неподтверждённая остановка",
				err, ErrNoInterruptedCall)
		}
	})

	t.Run("failure after the role started", func(t *testing.T) {
		// Вызов с сессией и причиной — не сбой до запуска роли: попытка ждёт PR, как прежде.
		f := newFixture(t, 0)
		f.roles.failed = cause
		result := f.step()
		if result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "не найден") || len(f.gh.labels) != 0 {
			t.Errorf("Step() = %+v, метки %v; want ожидание PR без метки", result, f.gh.labels)
		}
	})
}

func TestFailedFirstCallIsRecognizedWhenTheStepDidNotReachTheHuman(t *testing.T) {
	// Первый вызов упал до запуска роли, а переход к человеку не завершился: GitHub отказал на
	// метке либо процесс оборван между концом вызова и записью. Попытка осталась в developing
	// без записи о вызове, и повторный шаг находит вызов через UnjournaledCall — он должен
	// снова привести к человеку, а не в ожидание PR, которого никто не откроет.
	const cause = "подготовка worktree не удалась: clone: exit status 128"
	for _, tc := range []struct {
		name    string
		restart bool
	}{{"next Step", false}, {"Recover after the process was cut off", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.roles.failed, f.roles.bare = cause, true
			f.gh.labelErr = github.ErrUnavailable
			if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
				t.Fatalf("Step() при отказе на метке error = %v; want %v", err, github.ErrUnavailable)
			}
			f.expectStage(store.StageDeveloping, "", "")
			call := f.roles.calls[0]
			// The label comes before the entries: a refused label leaves no entry at all.
			if entries, err := f.st.Events(ctx, f.attempt.ID); err == nil && len(entries) != 0 {
				t.Errorf("записей %d после отказа на метке; want ни одной: метка ставится до записей", len(entries))
			}
			f.gh.labelErr = nil

			var result Result
			if tc.restart {
				var err error
				if result, err = f.d.Recover(ctx, f.task.ID); err != nil {
					t.Fatalf("Recover() error = %v", err)
				}
			} else {
				result = f.step()
			}
			if result.Stage != store.StageNeedsHuman || !strings.Contains(result.Reason, cause) {
				t.Errorf("результат = %+v; want needs-human с причиной вызова", result)
			}
			f.expectStage(store.StageNeedsHuman, "", cause)
			last := events(t, f)
			if entry := last[len(last)-1]; entry.CallID != call.ID || entry.Role != runner.RoleDeveloper {
				t.Errorf("запись = %+v; want needs-human с вызовом %d роли developer", entry, call.ID)
			}
			if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v %v; want %s", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
			}
			if len(f.roles.commands) != 1 {
				t.Errorf("команд %d; want 1: повторной выдачи нет", len(f.roles.commands))
			}
		})
	}

	t.Run("call confirmed by a check after a restart is not a failure before the start", func(t *testing.T) {
		// Вызов, оборванный перезапуском и подтверждённый сверкой (другим процессом КМ), тоже без
		// сессии, и его причина заканчивается подтверждением — как у вызова, упавшего до запуска
		// роли в контейнерном режиме. Различает их не текст причины и не время сверки, а запись
		// о передаче вызова исполнителю: этому вызову исполнитель был передан, роль могла
		// поработать — попытка ищет PR, а не идёт к человеку.
		f := newFixture(t, 0)
		ctx := context.Background()
		call := f.interrupt(runner.RoleDeveloper)
		if err := f.st.PostCall(ctx, call.ID); err != nil {
			t.Fatalf("PostCall() error = %v", err)
		}
		call.State, call.Err = store.CallStopped, "исполнитель не знает вызова; "+runner.ConfirmedStop+
			"контейнер вызова kilo-man-call-1 не работает"
		if written, err := f.st.SettleCall(ctx, call, true); err != nil || !written {
			t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
		}
		result, err := f.d.Recover(ctx, f.task.ID)
		if err != nil || result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "прерван перезапуском КМ") ||
			!strings.Contains(result.Reason, "не найден") || len(f.gh.labels) != 0 {
			t.Errorf("Recover() = %+v, %v, метки %v; want waiting-pr без метки: вызов не правилится как сбой до запуска",
				result, err, f.gh.labels)
		}
	})
}

// containerFailures are the ways the first call fails before the role starts in the container
// mode: the note the run that made the call writes about the step that failed, and the verdict of
// the inspection by which that run itself confirms the stop. No check takes part in it.
var containerFailures = []struct{ name, note, verdict string }{
	{name: "container not created", note: "контейнер вызова не создан: Docker Engine API: статус 500: driver failed",
		verdict: "контейнера вызова kilo-man-call-1 нет в Docker"},
	{name: "container not started", note: "контейнер вызова не запущен: Docker Engine API: статус 500: driver failed",
		verdict: "контейнер вызова kilo-man-call-1 не работает"},
	{name: "executor does not answer", note: "исполнитель не ответил: контейнер вызова не отвечает в окно готовности",
		verdict: "контейнер вызова kilo-man-call-1 не работает"},
	{name: "executor does not take the call", note: "исполнитель не принял вызов: статус 409: отказ стенда",
		verdict: "контейнер вызова kilo-man-call-1 не работает"},
}

func TestFailedFirstCallInTheContainerModeEndsInTheHuman(t *testing.T) {
	// В контейнерном режиме вызов, упавший до запуска роли, записывает сам запуск: он
	// останавливает контейнер вызова и осмотром подтверждает остановку, поэтому причина вызова
	// заканчивается подтверждением — как у вызова, оборванного перезапуском и подтверждённого
	// сверкой. Роль не запускалась: попытка идёт к человеку с причиной вызова на прямом шаге, на
	// повторном шаге и в сверке, а не ждёт PR, которого никто не откроет.
	for _, failure := range containerFailures {
		t.Run(failure.name, func(t *testing.T) {
			cause := failure.note + "; " + runner.ConfirmedStop + failure.verdict

			t.Run("direct step", func(t *testing.T) {
				f := newFixture(t, 0)
				f.roles.failed, f.roles.bare = cause, true
				f.openPull(headA) // even with the pull request there, the failed call goes to the human

				result := f.step()
				if result.Stage != store.StageNeedsHuman || result.SHA != "" || !strings.Contains(result.Reason, cause) ||
					!strings.Contains(result.Reason, "вызов developer первой выдачи") {
					t.Errorf("Step() = %+v; want needs-human с причиной вызова", result)
				}
				f.expectStage(store.StageNeedsHuman, "", cause)
				call := f.roles.calls[0]
				last := events(t, f)
				if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID ||
					entry.Role != runner.RoleDeveloper || entry.Reason != result.Reason {
					t.Errorf("запись в журнале = %+v; want needs-human с вызовом %d и причиной", entry, call.ID)
				}
				if len(f.gh.labeled) != 1 || f.gh.labeled[0] != 11 || len(f.gh.labels) != 1 ||
					f.gh.labels[0] != store.LabelNeedsHuman {
					t.Errorf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
				}
				if again := f.step(); again != result || len(f.roles.commands) != 1 {
					t.Errorf("повторный Step() = %+v, команд %d; want тот же результат без новой выдачи",
						again, len(f.roles.commands))
				}
				// Восстановление возвращает сохранённое состояние; сверка не считает ожидание по
				// причине вызова ожиданием неподтверждённой остановки.
				if saved, err := f.d.Recover(context.Background(), f.task.ID); err != nil || saved != result {
					t.Errorf("Recover() = %+v, %v; want сохранённый %+v", saved, err, result)
				}
				if _, err := f.d.Recheck(context.Background(), f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
					t.Errorf("Recheck() error = %v; want %v: ожидание по причине вызова — не неподтверждённая остановка",
						err, ErrNoInterruptedCall)
				}
			})

			// Первый переход к человеку не завершился: GitHub отказал на метке либо процесс оборван
			// между концом вызова и записью. Повторный шаг и обе сверки находят тот же вызов.
			for _, way := range []struct {
				name  string
				again func(f *fixture) (Result, error)
			}{
				{name: "next Step", again: func(f *fixture) (Result, error) {
					return f.d.Step(context.Background(), f.task.ID)
				}},
				{name: "Recover", again: func(f *fixture) (Result, error) {
					return f.d.Recover(context.Background(), f.task.ID)
				}},
				{name: "Recheck", again: func(f *fixture) (Result, error) {
					return f.d.Recheck(context.Background(), f.task.ID)
				}},
			} {
				t.Run(way.name, func(t *testing.T) {
					f := newFixture(t, 0)
					f.roles.failed, f.roles.bare = cause, true
					f.gh.labelErr = github.ErrUnavailable
					if _, err := f.d.Step(context.Background(), f.task.ID); !errors.Is(err, github.ErrUnavailable) {
						t.Fatalf("Step() при отказе на метке error = %v; want %v", err, github.ErrUnavailable)
					}
					f.expectStage(store.StageDeveloping, "", "")
					f.gh.labelErr = nil
					call := f.roles.calls[0]

					result, err := way.again(f)
					if err != nil || result.Stage != store.StageNeedsHuman || !strings.Contains(result.Reason, cause) {
						t.Errorf("%s() = %+v, %v; want needs-human с причиной вызова", way.name, result, err)
					}
					f.expectStage(store.StageNeedsHuman, "", cause)
					last := events(t, f)
					if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID ||
						entry.Role != runner.RoleDeveloper {
						t.Errorf("запись = %+v; want needs-human с вызовом %d роли developer", entry, call.ID)
					}
					if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
						t.Errorf("метки = %v %v; want %s", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
					}
					if len(f.roles.commands) != 1 {
						t.Errorf("команд %d; want 1: повторной выдачи нет", len(f.roles.commands))
					}
				})
			}
		})
	}
}

// executorFailures are the records the run writes for the first call whose executor took it and
// never told how it ended, in the container mode: the executor lost the call (the runner keeps
// the same kind of record in TestContainerCallKeepsNoReportWhenTheExecutorLostTheCall) or
// vanished before its end. The run records only its inspection: no session and no report of the
// executor, and the role may have worked.
var executorFailures = []struct{ name, cause string }{
	{name: "executor lost the call", cause: "исполнитель не знает вызова до его конца; " +
		"остановка подтверждена: контейнер вызова kilo-man-call-1 не работает"},
	{name: "executor vanished", cause: "контейнер вызова kilo-man-call-1 не работает: исполнитель исчез до конца вызова; " +
		"последний ответ: соединение закрыто; остановка подтверждена: контейнер вызова kilo-man-call-1 не работает"},
}

func TestFirstCallWhoseExecutorNeverToldItsEndKeepsItsWay(t *testing.T) {
	// Контраст к вызовам, что идут к человеку (не дошёл до исполнителя; исполнитель сам отчитался
	// о конце без сессии): вызов был передан исполнителю, а исполнитель не отчитался о конце —
	// потерял его или исчез. По записи такого вызова не исключить, что роль поработала, поэтому
	// попытка остаётся на прежнем пути — ищет PR, а после сверки ждёт его с одной записью о
	// прерывании.
	t.Run("direct step", func(t *testing.T) {
		for _, failure := range executorFailures {
			t.Run(failure.name, func(t *testing.T) {
				f := newFixture(t, 0)
				f.roles.failed, f.roles.bare, f.roles.posted, f.roles.lost = failure.cause, true, true, true
				result := f.step()
				if result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "не найден") ||
					len(f.gh.labels) != 0 {
					t.Errorf("Step() = %+v, метки %v; want ожидание PR без метки, как прежде", result, f.gh.labels)
				}
				// Запись «передан, отчёта исполнителя о конце нет» — не запись вызова, который
				// исполнитель остановил сам.
				call := f.roles.calls[0]
				if stored, err := f.st.Call(context.Background(), call.ID); err != nil || stored.PostedAt.IsZero() ||
					!stored.ReportedAt.IsZero() || stored.Session != "" {
					t.Errorf("Call() = %+v, %v; want переданный вызов без отчёта исполнителя и без сессии", stored, err)
				}
			})
		}
	})
	prepare := func(t *testing.T) (*fixture, store.Call) {
		t.Helper()
		f := newFixture(t, 0)
		ctx := context.Background()
		call := f.interrupt(runner.RoleDeveloper)
		if err := f.st.PostCall(ctx, call.ID); err != nil {
			t.Fatalf("PostCall() error = %v", err)
		}
		waiting := call
		waiting.State, waiting.Err = store.CallUnknown, "остановка не подтверждена: контейнер вызова kilo-man-call-1 работает"
		if written, err := f.st.SettleCall(ctx, waiting, false); err != nil || !written {
			t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
		}
		return f, call
	}
	t.Run("confirmed from the developing stage", func(t *testing.T) {
		f, call := prepare(t)
		result, err := f.d.Recover(context.Background(), f.task.ID)
		if err != nil || result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "прерван перезапуском КМ") ||
			!strings.Contains(result.Reason, "не найден") || len(f.gh.labels) != 0 || f.interruptions(call.ID) != 1 ||
			len(f.roles.commands) != 0 {
			t.Errorf("Recover() = %+v, %v, метки %v, записей о прерывании %d, команд %d; "+
				"want waiting-pr с одной записью о прерывании, без метки и выдачи",
				result, err, f.gh.labels, f.interruptions(call.ID), len(f.roles.commands))
		}
	})
	t.Run("confirmed from the wait for the human", func(t *testing.T) {
		f, call := prepare(t)
		ctx := context.Background()
		f.roles.recheckErr = store.ErrCallActive
		if first, err := f.d.Recover(ctx, f.task.ID); err != nil || first.Stage != store.StageNeedsHuman ||
			len(f.gh.labels) != 1 {
			t.Fatalf("Recover() без подтверждения = %+v, %v; want needs-human с меткой", first, err)
		}
		f.roles.recheckErr = nil
		result, err := f.d.Recheck(ctx, f.task.ID)
		if err != nil || result.Stage != store.StageWaitingPR || !strings.Contains(result.Reason, "прерван перезапуском КМ") ||
			!strings.Contains(result.Reason, "не найден") || len(f.gh.labels) != 0 || len(f.gh.unlabeled) != 1 ||
			f.interruptions(call.ID) != 1 || len(f.roles.commands) != 0 {
			t.Errorf("Recheck() = %+v, %v, метки %v, снятия %v, записей о прерывании %d, команд %d; "+
				"want waiting-pr со снятой меткой и одной записью о прерывании",
				result, err, f.gh.labels, f.gh.unlabeled, f.interruptions(call.ID), len(f.roles.commands))
		}
	})
}

func TestCallOfARoleThatWorkedKeepsItsWayWhateverConfirmedItsStop(t *testing.T) {
	// Роль работала — у вызова есть сессия: это не сбой до её запуска, кто бы ни подтвердил
	// остановку вызова. Вызов, оборванный перезапуском, и вызов роли, завершённой с ошибкой,
	// ведут себя как прежде: запись о прерывании пишется один раз, повторной выдачи нет, PR ищется
	// как раньше. Успешный вызов — тоже.
	for _, tc := range []struct {
		name, cause string
		checked     bool // the stop was confirmed by another process of the coordinator
		active      bool // the stop is not confirmed yet: this very check confirms it
	}{
		{name: "successful call"},
		{name: "role ended with an error", cause: "kilo run завершился с кодом возврата 1"},
		{name: "role ended with an error, stop confirmed by another process", cause: "kilo run завершился с кодом возврата 1; " +
			runner.ConfirmedStop + "контейнер вызова kilo-man-call-1 не работает", checked: true},
		{name: "cut off by a restart, confirmed by this very check", active: true},
		{name: "cut off by a restart, confirmed by another process", cause: "исполнитель не знает вызова; " +
			runner.ConfirmedStop + "контейнер вызова kilo-man-call-1 не работает", checked: true},
	} {
		for _, pull := range []struct {
			name, stage, sha string
			opened           bool
		}{
			{name: "without a pull request", stage: store.StageWaitingPR},
			{name: "with the pull request", stage: store.StageWaitingPRCI, sha: headA, opened: true},
		} {
			prepare := func(t *testing.T) (*fixture, store.Call) {
				t.Helper()
				f := newFixture(t, 0)
				ctx := context.Background()
				call, err := f.st.StartCall(ctx, f.attempt.ID, runner.RoleDeveloper, "mark-1")
				if err != nil {
					t.Fatalf("StartCall() error = %v", err)
				}
				// The report of the executor is in the record, as learn keeps it.
				report := call
				report.Session, report.Err = "ses_developer", tc.cause
				if _, err := f.st.SaveCallReport(ctx, report); err != nil {
					t.Fatalf("SaveCallReport() error = %v", err)
				}
				if !tc.active {
					call.State, call.Err = store.CallStopped, tc.cause
					if _, err := f.st.SettleCall(ctx, call, tc.checked); err != nil {
						t.Fatalf("SettleCall() error = %v", err)
					}
				}
				if pull.opened {
					f.openPull(headA)
				}
				return f, call
			}
			for _, way := range []struct {
				name string
				lead func(f *fixture) (Result, error)
			}{
				{name: "Recover", lead: func(f *fixture) (Result, error) {
					return f.d.Recover(context.Background(), f.task.ID)
				}},
				{name: "Step", lead: func(f *fixture) (Result, error) {
					return f.d.Step(context.Background(), f.task.ID)
				}},
				{name: "Recheck", lead: func(f *fixture) (Result, error) {
					return f.d.Recheck(context.Background(), f.task.ID)
				}},
			} {
				t.Run(tc.name+" "+pull.name+" "+way.name, func(t *testing.T) {
					f, call := prepare(t)
					result, err := way.lead(f)
					if err != nil || result.Stage != pull.stage || result.SHA != pull.sha ||
						len(f.gh.labels) != 0 || len(f.roles.commands) != 0 {
						t.Errorf("%s() = %+v, %v, метки %v, команд %d; want %s без метки и без выдачи",
							way.name, result, err, f.gh.labels, len(f.roles.commands), pull.stage)
					}
					if got := f.interruptions(call.ID); got != 1 {
						t.Errorf("записей о прерывании = %d; want 1", got)
					}
				})
			}
		}
	}
}

// executorEnds are the records the run writes for the first call whose executor took it and told
// at once how it ended, before any session came, in the container mode: the preparation inside
// the executor failed before a process, or the CLI ended without a single event of a session.
var executorEnds = []struct{ name, cause string }{
	{name: "preparation inside the executor failed", cause: `профиль не предоставляет роль "developer"`},
	{name: "CLI ended without a session event", cause: "kilo run завершился с кодом возврата 1"},
}

func TestFirstCallTheExecutorEndedWithoutASessionEndsInTheHuman(t *testing.T) {
	// Исполнитель принял вызов и сам отчитался о конце — без сессии и с причиной: подготовка внутри
	// исполнителя упала до процесса либо CLI кончился без единого события сессии. Роль ничего не
	// дала, повторный шаг упадёт так же, PR никто не откроет: попытка идёт к человеку с причиной
	// вызова и меткой — на прямом шаге, на повторном шаге, в восстановлении и в сверке, как вызов,
	// который до исполнителя не дошёл. Запись отличается от записи потерянного вызова только
	// наличием отчёта исполнителя.
	t.Run("direct step", func(t *testing.T) {
		for _, end := range executorEnds {
			t.Run(end.name, func(t *testing.T) {
				f := newFixture(t, 0)
				f.roles.failed, f.roles.bare, f.roles.posted = end.cause, true, true
				f.openPull(headA) // even with the pull request there, the call goes to the human
				result := f.step()
				if result.Stage != store.StageNeedsHuman || result.SHA != "" ||
					!strings.Contains(result.Reason, end.cause) ||
					!strings.Contains(result.Reason, "вызов developer первой выдачи") {
					t.Errorf("Step() = %+v; want needs-human с причиной вызова", result)
				}
				f.expectStage(store.StageNeedsHuman, "", end.cause)
				// Запись «передан, отчёт исполнителя о конце есть, без сессии, с причиной».
				call := f.roles.calls[0]
				if stored, err := f.st.Call(context.Background(), call.ID); err != nil || stored.PostedAt.IsZero() ||
					stored.ReportedAt.IsZero() || stored.Session != "" || stored.Err != end.cause {
					t.Errorf("Call() = %+v, %v; want переданный вызов с отчётом исполнителя, без сессии и с причиной",
						stored, err)
				}
				last := events(t, f)
				if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID ||
					entry.Role != runner.RoleDeveloper || entry.Reason != result.Reason {
					t.Errorf("запись в журнале = %+v; want needs-human с вызовом %d и причиной", entry, call.ID)
				}
				if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
					t.Errorf("метки = %v %v; want %s", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
				}
				// Повторный шаг и восстановление возвращают то же ожидание, сверка не считает его
				// ожиданием неподтверждённой остановки.
				if again := f.step(); again != result || len(f.roles.commands) != 1 {
					t.Errorf("повторный Step() = %+v, команд %d; want тот же результат без новой выдачи",
						again, len(f.roles.commands))
				}
				if saved, err := f.d.Recover(context.Background(), f.task.ID); err != nil || saved != result {
					t.Errorf("Recover() = %+v, %v; want сохранённый %+v", saved, err, result)
				}
				if _, err := f.d.Recheck(context.Background(), f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
					t.Errorf("Recheck() error = %v; want %v: ожидание по причине вызова — не неподтверждённая остановка",
						err, ErrNoInterruptedCall)
				}
			})
		}
	})

	// Первый переход к человеку не завершился: GitHub отказал на метке. Повторный шаг,
	// восстановление и сверка находят тот же вызов и ведут к человеку с причиной и меткой.
	for _, way := range firstCallWays {
		t.Run("after the refused label, "+way.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.roles.failed, f.roles.bare, f.roles.posted = executorEnds[0].cause, true, true
			f.gh.labelErr = github.ErrUnavailable
			if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
				t.Fatalf("Step() при отказе на метке error = %v; want %v", err, github.ErrUnavailable)
			}
			f.expectStage(store.StageDeveloping, "", "")
			f.gh.labelErr = nil
			call := f.roles.calls[0]

			result, err := way.again(f)
			if err != nil || result.Stage != store.StageNeedsHuman ||
				!strings.Contains(result.Reason, executorEnds[0].cause) {
				t.Errorf("%s() = %+v, %v; want needs-human с причиной вызова", way.name, result, err)
			}
			f.expectStage(store.StageNeedsHuman, "", executorEnds[0].cause)
			last := events(t, f)
			if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID ||
				entry.Role != runner.RoleDeveloper {
				t.Errorf("запись = %+v; want needs-human с вызовом %d роли developer", entry, call.ID)
			}
			if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v %v; want %s", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
			}
			if len(f.roles.commands) != 1 || f.interruptions(call.ID) != 0 {
				t.Errorf("команд %d, записей о прерывании %d; want 1 и 0: выдачи и перезапуска не было",
					len(f.roles.commands), f.interruptions(call.ID))
			}
		})
	}

	// Перезапуск оборвал запуск между отчётом исполнителя и записью остановки: отчёт уже в записи,
	// остановку подтверждает сверка — вызов тоже идёт к человеку.
	t.Run("confirmed by this very check once the report is in the record", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		call := f.interrupt(runner.RoleDeveloper)
		if err := f.st.PostCall(ctx, call.ID); err != nil {
			t.Fatalf("PostCall() error = %v", err)
		}
		report := call
		report.Err = executorEnds[0].cause
		if written, err := f.st.SaveCallReport(ctx, report); err != nil || !written {
			t.Fatalf("SaveCallReport() = %t, %v; want записан", written, err)
		}
		result, err := f.d.Recover(ctx, f.task.ID)
		if err != nil || result.Stage != store.StageNeedsHuman ||
			!strings.Contains(result.Reason, executorEnds[0].cause) || len(f.gh.labels) != 1 ||
			len(f.roles.commands) != 0 || f.interruptions(call.ID) != 0 {
			t.Errorf("Recover() = %+v, %v, метки %v, команд %d, записей о прерывании %d; "+
				"want needs-human с причиной вызова, меткой, без выдачи и записи о прерывании",
				result, err, f.gh.labels, len(f.roles.commands), f.interruptions(call.ID))
		}
	})
}

// dockerDown is the record of the first call while Docker is not reached: the run could neither
// create the container of the call nor confirm the stop by its inspection.
const dockerDown = "контейнер вызова не создан: Docker Engine API: статус 500: driver failed; " +
	"остановка не подтверждена: осмотр контейнера вызова не удался: Docker Engine API: статус 500: driver failed"

// firstCallWays are the commands that find the first call again: the recovery after a restart,
// the check on request of the operator and the next step.
var firstCallWays = []struct {
	name  string
	again func(f *fixture) (Result, error)
}{
	{name: "Recover", again: func(f *fixture) (Result, error) {
		return f.d.Recover(context.Background(), f.task.ID)
	}},
	{name: "Recheck", again: func(f *fixture) (Result, error) {
		return f.d.Recheck(context.Background(), f.task.ID)
	}},
	{name: "Step", again: func(f *fixture) (Result, error) {
		return f.d.Step(context.Background(), f.task.ID)
	}},
}

func TestFailedFirstCallStaysWithTheHumanOnceACheckConfirmedItsStop(t *testing.T) {
	// Docker недоступен в момент запуска первого вызова: запуск не может ни создать контейнер, ни
	// осмотром подтвердить остановку. Вызов не был передан исполнителю, значит роль не запускалась,
	// и попытка идёт к человеку с причиной вызова. Затем Docker возвращается, и сверка — эта самая,
	// сервис coordinator или confirm — подтверждает остановку и ставит время сверки. Это не
	// перезапуск: попытка остаётся у человека, метка стоит, записи о прерывании нет, выдачи нет.
	stays := func(t *testing.T, f *fixture, call store.Call, before int, result Result, err error) {
		t.Helper()
		if err != nil || result.Stage != store.StageNeedsHuman || !strings.Contains(result.Reason, dockerDown) ||
			!strings.Contains(result.Reason, "вызов developer первой выдачи") {
			t.Errorf("результат = %+v, %v; want needs-human с причиной вызова: роль не запускалась", result, err)
		}
		f.expectStage(store.StageNeedsHuman, "", "вызов developer первой выдачи")
		if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman ||
			len(f.gh.unlabeled) != 0 || len(f.gh.removed) != 0 {
			t.Errorf("метки %v %v, снятия %v %v; want %s поставлена один раз и не снята",
				f.gh.labeled, f.gh.labels, f.gh.unlabeled, f.gh.removed, store.LabelNeedsHuman)
		}
		last := events(t, f)
		if entry := last[len(last)-1]; entry.Stage != store.StageNeedsHuman || entry.CallID != call.ID {
			t.Errorf("запись = %+v; want needs-human с вызовом %d", entry, call.ID)
		}
		// Запись о неподтверждённой остановке, что поставил прямой шаг, стоит; записи о прерывании
		// перезапуском не появилось.
		if kept := f.interruptions(call.ID); kept != before || len(f.roles.commands) != 1 {
			t.Errorf("записей о прерывании %d (было %d), команд %d; want без новых записей и 1 команда: перезапуска и выдачи не было",
				kept, before, len(f.roles.commands))
		}
		for _, entry := range events(t, f) {
			if strings.Contains(entry.Reason, "прерван перезапуском") {
				t.Errorf("запись о прерывании перезапуском = %+v; want ни одной: вызов не дошёл до исполнителя", entry)
			}
		}
	}

	t.Run("confirmed by this very check", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.roles.unknown, f.roles.failed, f.roles.bare = true, dockerDown, true
		if first := f.step(); first.Stage != store.StageNeedsHuman || !strings.Contains(first.Reason, dockerDown) {
			t.Fatalf("Step() = %+v; want needs-human с причиной вызова: остановка не подтверждена", first)
		}
		call := f.roles.calls[0]
		before := f.interruptions(call.ID)
		result, err := f.d.Recheck(ctx, f.task.ID)
		stays(t, f, call, before, result, err)
		if stored, err := f.st.Call(ctx, call.ID); err != nil || stored.State != store.CallStopped ||
			stored.StopCheckedAt.IsZero() {
			t.Errorf("Call() = %+v, %v; want остановленный вызов со временем сверки", stored, err)
		}
		count := len(events(t, f))
		for _, way := range firstCallWays {
			again, err := way.again(f)
			if err != nil || again != result || len(events(t, f)) != count {
				t.Errorf("%s() после сверки = %+v, %v, записей %d (было %d); want тот же результат без записей",
					way.name, again, err, len(events(t, f)), count)
			}
		}
	})

	t.Run("confirmed by another process of the coordinator", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.roles.unknown, f.roles.failed, f.roles.bare = true, dockerDown, true
		f.step()
		call := f.roles.calls[0]
		confirmed := call
		confirmed.State, confirmed.Err = store.CallStopped, dockerDown+"; "+runner.ConfirmedStop+
			"контейнер вызова kilo-man-call-1 не работает"
		if written, err := f.st.SettleCall(ctx, confirmed, true); err != nil || !written {
			t.Fatalf("SettleCall() = %t, %v; want записан", written, err)
		}
		before := f.interruptions(call.ID)
		result, err := f.d.Recheck(ctx, f.task.ID)
		stays(t, f, call, before, result, err)
		if len(f.roles.rechecks) != 0 {
			t.Errorf("сверок %d; want 0: остановку подтвердил другой процесс", len(f.roles.rechecks))
		}
		if saved, err := f.d.Recover(ctx, f.task.ID); err != nil || saved != result {
			t.Errorf("Recover() = %+v, %v; want сохранённый %+v", saved, err, result)
		}
	})

	// GitHub отказал на метке вместе с Docker: записи нет, попытка осталась в developing. Команда,
	// что находит вызов, ведёт к человеку, а не в ожидание PR.
	for _, way := range firstCallWays {
		t.Run("without the label, "+way.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.roles.unknown, f.roles.failed, f.roles.bare = true, dockerDown, true
			f.gh.labelErr = github.ErrUnavailable
			if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
				t.Fatalf("Step() при отказе на метке error = %v; want %v", err, github.ErrUnavailable)
			}
			f.expectStage(store.StageDeveloping, "", "")
			f.gh.labelErr = nil
			call := f.roles.calls[0]

			result, err := way.again(f)
			stays(t, f, call, 0, result, err)
		})
	}
}

func TestHistoryLinksBothCommitsRolesAndStagesOfOneAttempt(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()

	// Первая выдача: developer открывает PR на A, CI сначала идёт, затем успешен.
	f.openPull(headA)
	f.step()
	f.setCI(headA, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
	f.step()
	delete(f.gh.ci, headA)
	// Независимый FAIL на A с замечанием.
	f.failOn(headA, commentA)
	// Доработка в той же ветке, worktree, PR и сессии: developer отправляет B.
	f.pushDuringRework(headB)
	f.step()
	// Новый цикл на B: CI и ревью учитываются отдельно от A. PASS называет прежний пункт со
	// свидетельством на B: общий PASS без него открытое замечание не закрывает.
	fixed := commentA + "#1 | FIXED | тест TestHistory проходит на " + headB
	pass := verdictBlock(Pass, headB, fixed)
	f.publishComment(commentB, "IC_BBBB", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
	f.roles.nextOutput = reviewerOutput(pass, commentB)
	result := f.step()
	if result.Stage != store.StageReviewed || result.SHA != headB {
		t.Fatalf("Step() = %+v; want reviewed на %s", result, headB)
	}

	events, err := f.st.Events(ctx, f.attempt.ID)
	if err != nil || len(events) != 7 {
		t.Fatalf("Events() = %+v, %v; want 7 записей", events, err)
	}
	var stages, commits, roles []string
	var calls []int64
	for _, event := range events {
		if event.AttemptID != f.attempt.ID {
			t.Errorf("запись %+v относится к другой попытке", event)
		}
		stages = append(stages, event.Stage)
		commits = append(commits, event.SHA)
		roles = append(roles, event.Role)
		calls = append(calls, event.CallID)
	}
	if want := strings.Join([]string{store.StageWaitingPRCI, store.StageReviewing, store.StageRework,
		store.StageRework, store.StageWaitingPRCI, store.StageReviewing, store.StageReviewed}, " "); strings.Join(stages, " ") != want {
		t.Errorf("стадии = %q; want %q", stages, want)
	}
	if strings.Join(commits, " ") != strings.Join([]string{headA, headA, headA, headA, headB, headB, headB}, " ") {
		t.Errorf("коммиты = %q; want A, A, A, A, B, B, B", commits)
	}
	if want := strings.Join([]string{runner.RoleDeveloper, "", runner.RoleReviewer, runner.RoleDeveloper,
		runner.RoleDeveloper, "", runner.RoleReviewer}, " "); strings.Join(roles, " ") != want {
		t.Errorf("роли = %q; want %q", roles, want)
	}
	developer, reviewerA, developerB, reviewerB := f.roles.calls[0], f.roles.calls[1], f.roles.calls[2], f.roles.calls[3]
	if want := fmt.Sprint([]int64{developer.ID, 0, reviewerA.ID, developerB.ID, developerB.ID, 0, reviewerB.ID}); fmt.Sprint(calls) != want {
		t.Errorf("вызовы = %v; want %s", calls, want)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer reviewer" {
		t.Errorf("порядок ролей = %q", roles)
	}

	// Проверяемый сценарий: замечание с ключом на A от ревью FAIL; ревью PASS на B закрыло его
	// со свидетельством — запись хранит текст решения reviewer, а не исходный сценарий.
	remarks, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil || len(remarks) != 1 || remarks[0].Key != commentA+"#1" || remarks[0].Status != Fixed ||
		remarks[0].SHA != headB || remarks[0].Scenario != "тест TestHistory проходит на "+headB {
		t.Fatalf("Remarks() = %+v, %v; want запись %s#1 со статусом FIXED на %s и текстом решения", remarks, err, commentA, headB)
	}
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 2 {
		t.Fatalf("Reviews() = %+v, %v; want FAIL на A и PASS на B", reviews, err)
	}
	// FAIL на A от первого вызова reviewer, PASS на B от второго; запись замечания — от ревью на B.
	if reviews[1].ID != remarks[0].ReviewID || reviews[0].CallID != reviewerA.ID || reviews[0].SHA != headA ||
		reviews[0].Verdict != Fail || reviews[0].CommentURL != commentA || reviews[1].CallID != reviewerB.ID ||
		reviews[1].SHA != headB || reviews[1].Verdict != Pass || reviews[1].CommentURL != commentB {
		t.Errorf("Reviews() = %+v; want A от вызова %d, B от вызова %d, замечание от ревью B", reviews, reviewerA.ID, reviewerB.ID)
	}
	checks, err := f.st.Checks(ctx, f.attempt.ID)
	if err != nil || len(checks) != 2 || checks[0].SHA != headA || checks[0].State != github.CISuccess ||
		checks[1].SHA != headB || checks[1].State != github.CISuccess {
		t.Errorf("Checks() = %+v, %v; want по одному наблюдению успеха на A и на B", checks, err)
	}
	for _, key := range f.gh.keys {
		if key.Event != github.EventPullRequest || key.Branch != branch || key.Repo != repo ||
			(key.SHA != headA && key.SHA != headB) {
			t.Errorf("ключ CI = %+v; want событие pull_request на ветке %s для A или B", key, branch)
		}
	}
	if len(f.gh.keys) != 3 {
		t.Errorf("CI запрошен %d раз; want 3: дважды для A (идёт, успех) и один раз для B", len(f.gh.keys))
	}
	if pull, err := f.st.PullRequest(ctx, f.attempt.ID); err != nil || pull.HeadSHA != headB || pull.Number != 7 {
		t.Errorf("PullRequest() = %+v, %v; want PR 7 на %s", pull, err, headB)
	}
}

func TestFollowUpRemarkLandsOnTheOriginalItem(t *testing.T) {
	const itemX = "новое | OPEN | пункт X: при повторном запуске создаётся вторая запись"
	const itemY = "новое | OPEN | пункт Y: тест не различает две причины"
	const c21 = prURL + "#issuecomment-21"
	const c22 = prURL + "#issuecomment-22"
	inCall := func(call store.Call) time.Time { return call.StartedAt }

	// Раунд 1: FAIL на A с двумя пунктами одного комментария, доработка и новый цикл на B.
	start := func(t *testing.T) *fixture {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		fail := verdictBlock(Fail, headA, itemX, itemY)
		f.publishComment(c21, "IC_AAAA", reviewer, fail, inCall)
		f.roles.nextOutput = reviewerOutput(fail, c21)
		f.step()
		f.pushDuringRework(headB)
		f.step()
		f.expectStage(store.StageWaitingPRCI, headB, "")
		return f
	}
	// Раунд 2: вердикт на B, нумерация пунктов в нём начинается заново.
	followUp := func(f *fixture, items ...string) {
		fail := verdictBlock(Fail, headB, items...)
		f.publishComment(c22, "IC_BBBB", reviewer, fail, inCall)
		f.roles.nextOutput = reviewerOutput(fail, c22)
		f.step()
	}
	records := func(t *testing.T, f *fixture) (map[string]store.Remark, []store.Review) {
		t.Helper()
		ctx := context.Background()
		remarks, err := f.st.Remarks(ctx, f.attempt.ID)
		if err != nil || len(remarks) != 2 {
			t.Fatalf("Remarks() = %+v, %v; want 2 записи и без третьей", remarks, err)
		}
		byKey := map[string]store.Remark{}
		for _, remark := range remarks {
			byKey[remark.Key] = remark
		}
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil || len(reviews) != 2 {
			t.Fatalf("Reviews() = %+v, %v; want FAIL на A и FAIL на B", reviews, err)
		}
		return byKey, reviews
	}

	// FIXED называет тест: решение без свидетельства запись не закрывает.
	const fixY = "FIXED | тест TestY проходит на " + headB
	t.Run("in another order", func(t *testing.T) {
		f := start(t)
		followUp(f, c21+"#2 | "+fixY, c21+"#1 | OPEN | сценарий X")
		f.expectStage(store.StageRework, headB, "FAIL")
		byKey, reviews := records(t, f)
		// Нумерация раунда 2 обратная исходной: статус каждого пункта пришёл в его запись.
		if x, y := byKey[c21+"#1"], byKey[c21+"#2"]; x.Status != Open || x.Scenario != "сценарий X" ||
			y.Status != Fixed || y.Scenario != "тест TestY проходит на "+headB || x.ReviewID != reviews[1].ID ||
			y.ReviewID != reviews[1].ID || y.SHA != headB {
			t.Errorf("X = %+v, Y = %+v; want FIXED у Y (запись #2), OPEN у X (запись #1), оба от раунда 2", x, y)
		}
	})

	t.Run("with one item", func(t *testing.T) {
		f := start(t)
		followUp(f, c21+" п. 2 | "+fixY)
		byKey, reviews := records(t, f)
		if x, y := byKey[c21+"#1"], byKey[c21+"#2"]; x.Status != Open || x.Scenario != "пункт X: при повторном запуске создаётся вторая запись" ||
			x.ReviewID != reviews[0].ID || y.Status != Fixed || y.ReviewID != reviews[1].ID {
			t.Errorf("X = %+v, Y = %+v; want статус пришёл исходному пункту Y, X не тронут", x, y)
		}
	})

	t.Run("number outside the records", func(t *testing.T) {
		// «URL#7» у комментария с двумя записями не создаёт третью: пункт неоднозначен.
		f := start(t)
		followUp(f, c21+"#7 | FIXED | сценарий Y")
		f.expectStage(store.StageNeedsHuman, headB, "неоднозначные пункты вердикта")
		byKey, reviews := records(t, f)
		if x, y := byKey[c21+"#1"], byKey[c21+"#2"]; x.Status != Open || y.Status != Open ||
			x.ReviewID != reviews[0].ID || y.ReviewID != reviews[0].ID {
			t.Errorf("X = %+v, Y = %+v; want обе записи прежними, без третьей", x, y)
		}
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer reviewer" || len(f.gh.labels) != 1 {
			t.Errorf("роли = %q, метки = %v; want без доработки, с меткой needs-human", roles, f.gh.labels)
		}
	})

	t.Run("ambiguous link", func(t *testing.T) {
		f := start(t)
		followUp(f, c21+" | FIXED | сценарий Y")
		f.expectStage(store.StageNeedsHuman, headB, "неоднозначные пункты вердикта")
		byKey, reviews := records(t, f)
		if x, y := byKey[c21+"#1"], byKey[c21+"#2"]; x.Status != Open || y.Status != Open ||
			x.ReviewID != reviews[0].ID || y.ReviewID != reviews[0].ID || y.Scenario != "пункт Y: тест не различает две причины" {
			t.Errorf("X = %+v, Y = %+v; want обе записи прежними: вердикт по неоднозначному пункту не применён", x, y)
		}
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer reviewer" || len(f.gh.labels) != 1 {
			t.Errorf("роли = %q, метки = %v; want без доработки, с меткой needs-human", roles, f.gh.labels)
		}
	})
}

func TestPassWithAnOpenItemCountsAsFail(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	pass := verdictBlock(Pass, headA, remarkScenario)
	result := f.reviewing(reviewerOutput(pass, commentA), func() {
		f.publishComment(commentA, "IC_pass", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
	})
	if result.Stage != store.StageRework || result.SHA != headA ||
		!strings.Contains(result.Reason, "с открытым пунктом трактован как FAIL") {
		t.Errorf("Step() = %+v; want rework на %s: PASS с открытым пунктом трактован как FAIL", result, headA)
	}
	f.expectStage(store.StageRework, headA, "с открытым пунктом трактован как FAIL")
	// Вердикт хранится как есть, замечание — открытым.
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 1 || reviews[0].Verdict != Pass || reviews[0].SHA != headA {
		t.Errorf("Reviews() = %+v, %v; want PASS вызова reviewer на %s", reviews, err, headA)
	}
	remarks, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil || len(remarks) != 1 || remarks[0].Status != Open || remarks[0].Key != commentA+"#1" || remarks[0].ReviewID != reviews[0].ID {
		t.Errorf("Remarks() = %+v, %v; want открытый пункт %s#1", remarks, err, commentA)
	}
	if len(f.gh.labels) != 0 {
		t.Errorf("метки = %v; want без метки: это не вопрос к человеку", f.gh.labels)
	}
	// Доработка получает открытый пункт и ссылку на комментарий вердикта.
	f.pushDuringRework(headB)
	f.step()
	f.expectStage(store.StageWaitingPRCI, headB, "")
	for _, want := range []string{"Проверенный SHA: " + headA, "Комментарий вердикта reviewer: " + commentA,
		commentA + "#1", "статус: " + Open, "при повторном запуске создаётся вторая запись"} {
		if !strings.Contains(f.roles.commands[2].Message, want) {
			t.Errorf("сообщение доработки не содержит %q:\n%s", want, f.roles.commands[2].Message)
		}
	}
}

func TestFailWithoutAnItemEndsInTheHuman(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	fail := verdictBlock(Fail, headA)
	result := f.reviewing(reviewerOutput(fail, commentA), func() {
		f.publishComment(commentA, "IC_AAAA", reviewer, fail, func(call store.Call) time.Time { return call.StartedAt })
	})
	if result.Stage != store.StageNeedsHuman || result.SHA != headA ||
		!strings.Contains(result.Reason, "без разобранного пункта") || !strings.Contains(result.Reason, commentA) {
		t.Errorf("Step() = %+v; want needs-human на %s: FAIL без разобранного пункта", result, headA)
	}
	if reviews, err := f.st.Reviews(ctx, f.attempt.ID); err != nil || len(reviews) != 1 || reviews[0].Verdict != Fail {
		t.Errorf("Reviews() = %+v, %v; want подтверждённый FAIL", reviews, err)
	}
	if _, err := f.st.Remarks(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Remarks() = %v; want %v", err, store.ErrNotFound)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer" || len(f.gh.labels) != 1 {
		t.Errorf("роли = %q, метки = %v; want без доработки, с меткой needs-human", roles, f.gh.labels)
	}
}

func TestHeadMovedFromTheIssuedOneStartsANewCycle(t *testing.T) {
	ctx := context.Background()
	noVerdict := func(t *testing.T, f *fixture) {
		t.Helper()
		if reviews, err := f.st.Reviews(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Reviews() = %+v, %v; want %v: вердикт не выданному SHA не подтверждается", reviews, err, store.ErrNotFound)
		}
		if pull, err := f.st.PullRequest(ctx, f.attempt.ID); err != nil || pull.HeadSHA != headB {
			t.Errorf("PullRequest() = %+v, %v; want PR на %s", pull, err, headB)
		}
		f.expectStage(store.StageWaitingPRCI, headB, "")
	}

	t.Run("before the reviewer is called", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
			t.Fatalf("SetStage() error = %v", err)
		}
		f.openPull(headB)
		f.step()
		noVerdict(t, f)
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer" {
			t.Errorf("роли = %q; want reviewer не вызывается на устаревшем коммите", roles)
		}
	})

	// publishAndMove публикует комментарий вердикта и смещает HEAD PR на B во время вызова
	// reviewer: комментарий создаётся в интервале вызова.
	publishAndMove := func(f *fixture, link, id, body string) {
		f.gh.pull.Comments = append(f.gh.pull.Comments, github.Comment{ID: id, Author: reviewer, Body: body, URL: link})
		index := len(f.gh.pull.Comments) - 1
		f.roles.afterCall = func(call store.Call) {
			f.roles.afterCall = nil
			f.gh.pull.Comments[index].CreatedAt = call.StartedAt
			f.gh.pull.HeadSHA = headB
		}
	}

	// secondReview идёт после зелёного CI на B: вызов reviewer на A не переиспользуется —
	// запускается второй вызов reviewer на B, и его PASS на B подтверждается.
	secondReview := func(t *testing.T, f *fixture) store.Call {
		t.Helper()
		pass := verdictBlock(Pass, headB)
		f.publishComment(commentC, "IC_CCCC", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
		f.roles.nextOutput = reviewerOutput(pass, commentC)
		f.step()
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer reviewer" {
			t.Fatalf("роли = %q; want второй вызов reviewer на B, а не переиспользование вызова на A", roles)
		}
		first, second := f.roles.calls[1], f.roles.calls[2]
		if second.ID == first.ID || second.Role != runner.RoleReviewer ||
			!strings.Contains(f.roles.commands[2].Message, "HEAD: "+headB) {
			t.Errorf("вызовы reviewer = %d и %d, команда %+v; want новый вызов на %s", first.ID, second.ID, f.roles.commands[2], headB)
		}
		f.expectStage(store.StageReviewed, headB, "reviewer: PASS")
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil || len(reviews) != 1 || reviews[0].SHA != headB || reviews[0].CallID != second.ID || reviews[0].Verdict != Pass {
			t.Errorf("Reviews() = %+v, %v; want один PASS на %s от второго вызова %d", reviews, err, headB, second.ID)
		}
		// Событие нового цикла связано с вызовом, чей вердикт не использован.
		events, err := f.st.Events(ctx, f.attempt.ID)
		if err != nil || len(events) < 3 || events[2].Stage != store.StageWaitingPRCI || events[2].SHA != headB ||
			events[2].CallID != first.ID || events[2].Role != runner.RoleReviewer {
			t.Errorf("Events()[2] = %+v, %v; want новый цикл на %s с вызовом reviewer %d", events, err, headB, first.ID)
		}
		return second
	}

	t.Run("while the reviewer ran", func(t *testing.T) {
		// Reviewer запущен на A, но разобрал фактический HEAD B и опубликовал PASS на B.
		f := newFixture(t, 0)
		pass := verdictBlock(Pass, headB)
		f.reviewing(reviewerOutput(pass, commentB), func() {
			publishAndMove(f, commentB, "IC_BBBB", pass)
		})
		noVerdict(t, f)
		secondReview(t, f)
	})

	t.Run("verdict of the issued commit after a push", func(t *testing.T) {
		// Reviewer подтвердил A, но PR уже на B: у B нет зелёного CI, вердикт не используется.
		f := newFixture(t, 0)
		pass := verdictBlock(Pass, headA)
		f.reviewing(reviewerOutput(pass, commentA), func() {
			publishAndMove(f, commentA, "IC_AAAA", pass)
		})
		noVerdict(t, f)
		// Зелёный CI на B: второй reviewer в свежей сессии на B, попытка не застревает в reviewing.
		secondReview(t, f)
	})

	t.Run("while the checks ran", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.openPull(headB)
		f.step()
		noVerdict(t, f)
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer" {
			t.Errorf("роли = %q; want reviewer не вызывается на устаревшем коммите", roles)
		}
		// Успех A остаётся в истории отдельно от проверок B.
		checks, err := f.st.Checks(ctx, f.attempt.ID)
		if err != nil || len(checks) != 1 || checks[0].SHA != headA || checks[0].State != github.CISuccess {
			t.Errorf("Checks() = %+v, %v; want успех на %s", checks, err, headA)
		}
		if key := f.gh.keys[len(f.gh.keys)-1]; key.SHA != headA {
			t.Errorf("ключ CI = %+v; want %s: B ещё не проверялся", key, headA)
		}
	})
}

func TestMainLineFromFailOnAToPassOnB(t *testing.T) {
	// FAIL на A с замечанием → доработка → B → зелёный CI → второй reviewer на B → PASS на B
	// с «URL#1 | FIXED» → reviewed.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.pushDuringRework(headB)
	f.step()
	f.expectStage(store.StageWaitingPRCI, headB, "")

	fixed := commentA + "#1 | FIXED | тест TestSecond проходит на " + headB
	pass := verdictBlock(Pass, headB, fixed)
	f.publishComment(commentB, "IC_BBBB", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
	f.roles.nextOutput = reviewerOutput(pass, commentB)
	result := f.step()
	if result.Stage != store.StageReviewed || result.SHA != headB {
		t.Fatalf("Step() = %+v; want reviewed на %s", result, headB)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer reviewer" {
		t.Errorf("роли = %q; want на B новый вызов reviewer, всего два вызова reviewer", roles)
	}
	if first, second := f.roles.calls[1], f.roles.calls[3]; first.ID == second.ID ||
		!strings.Contains(f.roles.commands[3].Message, "HEAD: "+headB) {
		t.Errorf("вызовы reviewer = %d и %d; want два разных вызова, второй на %s", first.ID, second.ID, headB)
	}
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 2 || reviews[0].SHA != headA || reviews[0].Verdict != Fail ||
		reviews[1].SHA != headB || reviews[1].Verdict != Pass || reviews[1].CallID != f.roles.calls[3].ID {
		t.Errorf("Reviews() = %+v, %v; want FAIL на A и PASS на B от разных вызовов", reviews, err)
	}
	remarks, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil || len(remarks) != 1 || remarks[0].Key != commentA+"#1" || remarks[0].Status != Fixed ||
		remarks[0].SHA != headB || remarks[0].ReviewID != reviews[1].ID {
		t.Errorf("Remarks() = %+v, %v; want прежняя запись %s#1 со статусом FIXED от ревью на B", remarks, err, commentA)
	}
	var stages, commits []string
	for _, event := range events(t, f) {
		stages = append(stages, event.Stage)
		commits = append(commits, event.SHA)
	}
	if want := strings.Join([]string{store.StageWaitingPRCI, store.StageReviewing, store.StageRework, store.StageRework,
		store.StageWaitingPRCI, store.StageReviewing, store.StageReviewed}, " "); strings.Join(stages, " ") != want {
		t.Errorf("стадии = %q; want %q", stages, want)
	}
	if want := strings.Join([]string{headA, headA, headA, headA, headB, headB, headB}, " "); strings.Join(commits, " ") != want {
		t.Errorf("коммиты = %q; want A до доработки и B после неё", commits)
	}
}

func TestFailWithoutAnOpenItemEndsInTheHuman(t *testing.T) {
	// FAIL на A, единственный пункт FIXED: дорабатывать нечего, вердикт и записи расходятся.
	f := newFixture(t, 0)
	ctx := context.Background()
	fail := verdictBlock(Fail, headA, "новое | FIXED | тест TestSecond проходит на "+headA)
	result := f.reviewing(reviewerOutput(fail, commentA), func() {
		f.publishComment(commentA, "IC_AAAA", reviewer, fail, func(call store.Call) time.Time { return call.StartedAt })
	})
	if result.Stage != store.StageNeedsHuman || result.SHA != headA ||
		!strings.Contains(result.Reason, "FAIL без открытого пункта") || !strings.Contains(result.Reason, commentA) {
		t.Errorf("Step() = %+v; want needs-human на %s: FAIL без открытого пункта", result, headA)
	}
	// Вердикт и решение сохранены как есть; доработка не выдана, метка поставлена.
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 1 || reviews[0].Verdict != Fail || reviews[0].SHA != headA {
		t.Errorf("Reviews() = %+v, %v; want FAIL на %s", reviews, err, headA)
	}
	saved, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil || len(saved) != 1 || saved[0].Status != Fixed || saved[0].Key != commentA+"#1" {
		t.Errorf("Remarks() = %+v, %v; want пункт %s#1 со статусом FIXED", saved, err, commentA)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer" || len(f.gh.labels) != 1 {
		t.Errorf("роли = %q, метки = %v; want без доработки, с меткой needs-human", roles, f.gh.labels)
	}
	if again := f.step(); again != result {
		t.Errorf("повторный Step() = %+v; want тот же результат", again)
	}
}

func TestPassThatNamesNoOpenItemKeepsTheRework(t *testing.T) {
	// Открытое замечание раунда 1 на A; PASS раунда 2 на B без пунктов — запись остаётся
	// открытой: общий PASS не закрывает то, что не названо.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.pushDuringRework(headB)
	f.step()
	f.expectStage(store.StageWaitingPRCI, headB, "")
	pass := verdictBlock(Pass, headB)
	f.publishComment(commentB, "IC_BBBB", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
	f.roles.nextOutput = reviewerOutput(pass, commentB)
	result := f.step()
	if result.Stage != store.StageRework || result.SHA != headB ||
		!strings.Contains(result.Reason, "с открытым пунктом трактован как FAIL") {
		t.Errorf("Step() = %+v; want rework на %s: PASS с открытым пунктом прежнего раунда", result, headB)
	}
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 2 || reviews[0].Verdict != Fail || reviews[1].Verdict != Pass {
		t.Fatalf("Reviews() = %+v, %v; want FAIL на A и PASS на B", reviews, err)
	}
	saved, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil || len(saved) != 1 || saved[0].Status != Open || saved[0].Key != commentA+"#1" ||
		saved[0].ReviewID != reviews[0].ID || saved[0].SHA != headA {
		t.Errorf("Remarks() = %+v, %v; want запись %s#1 по-прежнему открытая от раунда 1", saved, err, commentA)
	}
	// Доработка получает прежний открытый пункт и комментарий нового вердикта.
	f.pushDuringRework(head(4))
	f.step()
	message := f.roles.commands[len(f.roles.commands)-1].Message
	for _, want := range []string{"Проверенный SHA: " + headB, "Комментарий вердикта reviewer: " + commentB,
		commentA + "#1", "статус: " + Open} {
		if !strings.Contains(message, want) {
			t.Errorf("сообщение доработки не содержит %q:\n%s", want, message)
		}
	}
}

func TestPassWithAnUnprovenDecisionKeepsTheItemOpen(t *testing.T) {
	// Тот же суд, что у допуска к мержу: FIXED без свидетельства и DISMISSED без обоснования
	// запись не закрывают. Пункт хранится открытым с пометкой о недостающем, доработка получает
	// его, а попытка не попадает в reviewed, откуда автоматического пути нет.
	for _, tc := range []struct{ item, scenario, missing string }{
		{"новое | FIXED | тест добавлен", "тест добавлен",
			"reviewer назвал FIXED без проверяемого свидетельства: нужен тест или воспроизведение на " + headA},
		{"новое | DISMISSED | проверка не нужна", "проверка не нужна",
			"reviewer назвал DISMISSED без обоснования: нужна ссылка на требование или проверку"},
	} {
		t.Run(tc.item, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			pass := verdictBlock(Pass, headA, tc.item)
			result := f.reviewing(reviewerOutput(pass, commentA), func() {
				f.publishComment(commentA, "IC_AAAA", reviewer, pass, func(call store.Call) time.Time { return call.StartedAt })
			})
			if result.Stage != store.StageRework || result.SHA != headA ||
				!strings.Contains(result.Reason, "с открытым пунктом трактован как FAIL") {
				t.Errorf("Step() = %+v; want rework на %s: решение без свидетельства не закрывает пункт", result, headA)
			}
			saved, err := f.st.Remarks(ctx, f.attempt.ID)
			want := tc.scenario + " (" + tc.missing + ")"
			if err != nil || len(saved) != 1 || saved[0].Status != Open || saved[0].Key != commentA+"#1" ||
				saved[0].Scenario != want || saved[0].SHA != headA {
				t.Errorf("Remarks() = %+v, %v; want открытая запись %s#1 с текстом %q", saved, err, commentA, want)
			}
			f.pushDuringRework(headB)
			f.step()
			message := f.roles.commands[len(f.roles.commands)-1].Message
			for _, want := range []string{"статус: " + Open, tc.missing} {
				if !strings.Contains(message, want) {
					t.Errorf("сообщение доработки не содержит %q:\n%s", want, message)
				}
			}
		})
	}
}

func events(t *testing.T, f *fixture) []store.Event {
	t.Helper()
	list, err := f.st.Events(context.Background(), f.attempt.ID)
	if err != nil {
		t.Fatalf("Events() error = %v", err)
	}
	return list
}
