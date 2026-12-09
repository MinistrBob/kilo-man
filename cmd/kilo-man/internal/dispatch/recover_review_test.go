package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

func TestUnconfirmedStopSurvivesTheRefusedLabel(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	saved := f.attemptNow()
	before := events(t, f)
	interrupted := f.interrupt(runner.RoleDeveloper)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать",
		f.attempt.ID, store.ErrCallActive)

	// Отказ GitHub в постановке метки: ошибка, по хранилищу ничего не изменилось.
	f.gh.labelErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnauthorized)
	if _, err := f.d.Recover(ctx, f.task.ID); !errors.Is(err, github.ErrUnauthorized) {
		t.Fatalf("Recover() при отказе метки error = %v; want %v", err, github.ErrUnauthorized)
	}
	if got := f.attemptNow(); got != saved {
		t.Errorf("попытка = %+v; want без изменений %+v", got, saved)
	}
	if after := events(t, f); len(after) != len(before) {
		t.Errorf("Events() = %d записей, было %d; want без новых записей", len(after), len(before))
	}

	// Повторная сверка завершается: needs-human, одна запись о прерывании, ничего не выдано.
	f.gh.labelErr = nil
	result, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if result.Stage != store.StageNeedsHuman || result.SHA != headA || !strings.Contains(result.Reason, "не подтверждена") {
		t.Errorf("Recover() = %+v; want needs-human на %s с причиной сверки", result, headA)
	}
	f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
	if len(f.gh.labeled) != 1 || len(f.gh.labels) != 1 || len(f.roles.commands) != 2 {
		t.Errorf("меток %d, метка %v, команд %d; want одна метка и ничего не выдано",
			len(f.gh.labeled), f.gh.labels, len(f.roles.commands))
	}
	after := events(t, f)
	if len(after) != len(before)+2 || after[len(before)].Stage != store.StageRework ||
		after[len(before)].Kind != store.EventInterrupt || after[len(before)+1].Stage != store.StageNeedsHuman ||
		after[len(before)+1].Kind != store.EventInterrupt {
		t.Errorf("Events() = %+v; want стадия до сверки и ожидание человека, обе вида interrupt", after)
	}
	// Повторные сверки ту же причину не дублируют.
	for _, check := range []func() (Result, error){
		func() (Result, error) { return f.d.Recover(ctx, f.task.ID) },
		func() (Result, error) { return f.d.Recheck(ctx, f.task.ID) },
	} {
		if again, err := check(); err != nil || again != result {
			t.Errorf("повторная сверка = %+v, %v; want %+v", again, err, result)
		}
	}
	if got := f.interruptions(interrupted.ID); got != 1 || len(events(t, f)) != len(after) {
		t.Errorf("записей о прерывании %d, записей в журнале %d (было %d); want 1 и без дублирования",
			got, len(events(t, f)), len(after))
	}
}

func TestContinuationIsNotAnIssueOnANewCommit(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	// Доработка 1 прервана, исправление B отправлено: сверка сохраняет B.
	f.interrupt(runner.RoleDeveloper)
	f.openPull(headB)
	if result, err := f.d.Recover(ctx, f.task.ID); err != nil || result.Stage != store.StageWaitingPRCI ||
		result.SHA != headB {
		t.Fatalf("Recover() = %+v, %v; want %s на %s", result, err, store.StageWaitingPRCI, headB)
	}
	// Обязательный CI на B упал: на новом SHA цикл начинается заново.
	f.setCI(headB, github.Check{Name: "check", State: github.CIFailure, Status: "failure"})
	if result := f.step(); result.Stage != store.StageRework || result.SHA != headB {
		t.Fatalf("Step() после падения CI = %+v; want rework на %s", result, headB)
	}
	before := len(events(t, f))
	issued := f.step()
	var recorded bool
	for _, event := range events(t, f) {
		if event.Reason == "выдана доработка 2" && event.SHA == headB && event.Kind == "" {
			recorded = true
		}
	}
	if issued.Stage != store.StageRework || !recorded {
		t.Errorf("Step() = %+v, запись «выдана доработка 2» = %v; want новая выдача на %s", issued, recorded, headB)
	}
	// Прерванная доработка 1 выдана без записи команды стенда: в списке первая выдача, reviewer и доработка 2.
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer" {
		t.Errorf("роли = %q; want выдана доработка 2, а не продолжение доработки 1", roles)
	}
	if calls, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || calls != 2 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 2", calls, err)
	}
	for _, event := range events(t, f)[before:] {
		if event.Kind == store.EventResume {
			t.Errorf("на новом HEAD записано продолжение: %+v", event)
		}
	}
	if len(f.gh.labeled) != 0 {
		t.Errorf("меток %d; want без меток", len(f.gh.labeled))
	}
}

func TestSecondInterruptionOfAContinuationIsNotAnIssue(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	first := f.interrupt(runner.RoleDeveloper)
	if result, err := f.d.Recover(ctx, f.task.ID); err != nil || result.Stage != store.StageRework ||
		!strings.Contains(result.Reason, "не изменился") {
		t.Fatalf("Recover() = %+v, %v; want продолжение доработки 1", result, err)
	}
	// Второй перезапуск — во время продолжения: вызов продолжения активен, записи о нём нет.
	second := f.interrupt(runner.RoleDeveloper)
	f.trace = nil
	again, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() после второго прерывания error = %v", err)
	}
	if again.Stage != store.StageRework || again.SHA != headA ||
		!strings.Contains(again.Reason, "продолжение доработки 1") {
		t.Errorf("Recover() = %+v; want rework с продолжением доработки 1", again)
	}
	if calls, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || calls != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: продолжение не выдача", calls, err)
	}
	if got := f.interruptions(first.ID) + f.interruptions(second.ID); got != 2 {
		t.Errorf("записей о прерывании = %d; want по одной на вызов", got)
	}
	// Следующий шаг продолжает доработку 1, а не выдаёт доработку 2.
	continued := f.step()
	if continued.Stage != store.StageRework || !strings.Contains(continued.Reason, "доработка 1 продолжена") {
		t.Errorf("Step() = %+v; want продолжение доработки 1", continued)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer" {
		t.Errorf("роли = %q; want продолжение developer", roles)
	}
	if calls, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || calls != 1 {
		t.Errorf("IssuedCalls(rework, developer) после продолжения = %d, %v; want 1", calls, err)
	}
	// Завершённое продолжение не закрывает предел: доработка 2 выдаётся.
	issued := f.step()
	if issued.Stage != store.StageRework || len(f.roles.commands) != 4 {
		t.Errorf("Step() = %+v, команд %d; want выдача доработки 2", issued, len(f.roles.commands))
	}
	last := f.roles.calls[len(f.roles.calls)-1]
	var recorded bool
	for _, event := range events(t, f) {
		if event.Reason == "выдана доработка 2" && event.CallID == last.ID {
			recorded = true
		}
	}
	if !recorded {
		t.Errorf("в журнале нет записи «выдана доработка 2» с вызовом %d", last.ID)
	}
	if calls, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || calls != 2 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 2", calls, err)
	}
}

func TestRecheckLeavesAVerdictWaitAlone(t *testing.T) {
	// Reviewer прерван после публикации FAIL с вопросом владельцу: вердикт применён, попытка ждёт
	// человека по причине вердикта, а не неподтверждённой остановки.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewing) error = %v", err)
	}
	const question = "новое | NEEDS-HUMAN | повторять ли выдачу?"
	cutOff := f.cutOff(verdictBlock(Fail, headA, question), commentA, true)
	if result, err := f.d.Recover(ctx, f.task.ID); err != nil || result.Stage != store.StageNeedsHuman {
		t.Fatalf("Recover() = %+v, %v; needs-human по вердикту", result, err)
	}
	f.expectStage(store.StageNeedsHuman, headA, "повторять ли выдачу?")
	before := len(events(t, f))

	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
		t.Errorf("Recheck() error = %v; want %v: ожидание по вердикту не является неподтверждённой остановкой",
			err, ErrNoInterruptedCall)
	}
	f.expectStage(store.StageNeedsHuman, headA, "повторять ли выдачу?")
	if len(events(t, f)) != before || len(f.gh.unlabeled) != 0 || len(f.gh.labels) != 1 || len(f.roles.commands) != 1 {
		t.Errorf("после Recheck() записей %d (было %d), снятий %d, меток %d, команд %d; want без изменений, метка на месте, второго reviewer нет",
			len(events(t, f)), before, len(f.gh.unlabeled), len(f.gh.labels), len(f.roles.commands))
	}
	if got := f.interruptions(cutOff.ID); got != 1 {
		t.Errorf("записей о прерывании = %d; want 1", got)
	}
}

func TestReturnFromTheHumanKeepsTheLabelWhileGitHubRefuses(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.interrupt(runner.RoleDeveloper)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать",
		f.attempt.ID, store.ErrCallActive)
	if _, err := f.d.Recover(ctx, f.task.ID); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
	before := len(events(t, f))
	saved := f.attemptNow()

	// Исполнитель подтвердил остановку, чтение PR отказало: метка остаётся, состояние без изменений.
	f.roles.recheckErr = nil
	f.gh.pullErr = fmt.Errorf("PR %s#7: %w", repo, github.ErrUnavailable)
	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
		t.Fatalf("Recheck() при отказе GitHub error = %v; want %v", err, github.ErrUnavailable)
	}
	if got := f.attemptNow(); got != saved || len(events(t, f)) != before || len(f.gh.unlabeled) != 0 ||
		len(f.gh.labels) != 1 {
		t.Errorf("после отказа GitHub попытка = %+v, записей %d (было %d), снятий %d, меток %d; want без изменений и метка на месте",
			got, len(events(t, f)), before, len(f.gh.unlabeled), len(f.gh.labels))
	}

	// GitHub снова доступен: возврат завершается, метка снята.
	f.gh.pullErr = nil
	result, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || result.Stage != store.StageRework || result.SHA != headA {
		t.Fatalf("Recheck() = %+v, %v; want возврат в rework на %s", result, err, headA)
	}
	if len(f.gh.unlabeled) != 1 || len(f.gh.labels) != 0 {
		t.Errorf("снятий %d, меток %d; want метка снята один раз", len(f.gh.unlabeled), len(f.gh.labels))
	}
}

func TestRecheckReturnsTheAttemptAfterAnUnconfirmedEndOfACall(t *testing.T) {
	// Вызов доработки завершился без подтверждения остановки: ожидание из issued() тоже
	// записывает прерывание, поэтому возврат переживает отказ GitHub.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.roles.unknown = true
	result := f.step()
	if result.Stage != store.StageNeedsHuman || !strings.Contains(result.Reason, "без подтверждения остановки") {
		t.Fatalf("Step() = %+v; want needs-human с причиной остановки", result)
	}
	call := f.roles.calls[len(f.roles.calls)-1]
	last := events(t, f)
	if last[len(last)-1].Stage != store.StageNeedsHuman || last[len(last)-1].Kind != store.EventInterrupt ||
		last[len(last)-2].Stage != store.StageRework || last[len(last)-2].Kind != store.EventInterrupt ||
		f.interruptions(call.ID) != 1 {
		t.Errorf("журнал в конце = %+v; want прерывание в rework и ожидание человека вида interrupt по вызову %d",
			last, call.ID)
	}
	if len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman {
		t.Errorf("метки = %v; want %s", f.gh.labels, store.LabelNeedsHuman)
	}
	// Оператор остановил контейнер и запросил сверку: снятие метки отказало.
	f.roles.unknown = false
	f.gh.removeErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnauthorized)
	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, github.ErrUnauthorized) {
		t.Fatalf("Recheck() при отказе снятия метки error = %v; want %v", err, github.ErrUnauthorized)
	}
	f.expectStage(store.StageNeedsHuman, headA, "без подтверждения остановки")
	if len(f.gh.labels) != 1 || len(f.gh.unlabeled) != 0 {
		t.Errorf("меток %d, снятий %d; want метка на месте", len(f.gh.labels), len(f.gh.unlabeled))
	}
	// Повторный Recheck завершает возврат — вызов не сверяется второй раз.
	f.trace = nil
	f.gh.removeErr = nil
	returned, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || returned.Stage != store.StageRework || returned.SHA != headA {
		t.Fatalf("Recheck() = %+v, %v; want возврат в rework на %s", returned, err, headA)
	}
	if len(f.gh.unlabeled) != 1 {
		t.Errorf("снятий %d; want 1", len(f.gh.unlabeled))
	}
	for _, request := range f.trace {
		if request == "executor: check of the call" {
			t.Errorf("запросы = %q; want без сверки вызова: остановка уже подтверждена", f.trace)
		}
	}
	// Следующий шаг продолжает доработку без расхода предела: пятый вызов — продолжение вызова R.
	if continued := f.step(); continued.Stage != store.StageRework || len(f.roles.commands) != 4 ||
		!strings.Contains(continued.Reason, "доработка 1 продолжена") {
		t.Errorf("Step() = %+v, команд %d; want продолжение доработки 1", continued, len(f.roles.commands))
	}
	if calls, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || calls != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: продолжение не расходует предел", calls, err)
	}
}

func TestCheckTrustsOnlyTheCallTheStoreKeepsStopped(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setUp func(f *fixture, call store.Call)
		want  string
	}{
		{name: "another call", want: "вместо", setUp: func(f *fixture, call store.Call) {
			f.roles.recheckOther = call.ID + 99
		}},
		{name: "stop not kept in the store", want: "в состоянии", setUp: func(f *fixture, call store.Call) {
			f.roles.recheckSilent = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.openPull(headA)
			f.step()
			f.failOn(headA, commentA)
			before := events(t, f)
			saved := f.attemptNow()
			interrupted := f.interrupt(runner.RoleDeveloper)
			tc.setUp(f, interrupted)
			f.openPull(headB)

			_, err := f.d.Recover(ctx, f.task.ID)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Recover() error = %v; want причину с %q", err, tc.want)
			}
			if got := f.attemptNow(); got != saved || len(events(t, f)) != len(before) || len(f.roles.commands) != 2 ||
				len(f.gh.labeled) != 0 {
				t.Errorf("после отказа попытка = %+v, записей %d (было %d), команд %d, меток %d; want без изменений",
					got, len(events(t, f)), len(before), len(f.roles.commands), len(f.gh.labeled))
			}
		})
	}
}

func TestReturnWithANewHeadKeepsTheLabelWhileGitHubRefuses(t *testing.T) {
	// Главный сценарий issue: push B, неподтверждённая остановка, подтверждение оператором.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	interrupted := f.interrupt(runner.RoleDeveloper)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать",
		f.attempt.ID, store.ErrCallActive)
	if _, err := f.d.Recover(ctx, f.task.ID); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
	saved := f.attemptNow()
	before := len(events(t, f))

	// Исполнитель подтвердил остановку, GitHub держит B, чтение головы базовой ветки отказало.
	f.openPull(headB)
	f.roles.recheckErr = nil
	f.gh.branchErr = fmt.Errorf("ветка %s: %w", base, github.ErrUnavailable)
	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
		t.Fatalf("Recheck() при отказе BranchHead error = %v; want %v", err, github.ErrUnavailable)
	}
	if got := f.attemptNow(); got != saved {
		t.Errorf("попытка = %+v; want без изменений %+v", got, saved)
	}
	if len(events(t, f)) != before || len(f.gh.unlabeled) != 0 || len(f.gh.labels) != 1 ||
		f.interruptions(interrupted.ID) != 1 {
		t.Errorf("после отказа BranchHead записей %d (было %d), снятий %d, меток %d, прерываний %d; want без изменений и метка на месте",
			len(events(t, f)), before, len(f.gh.unlabeled), len(f.gh.labels), f.interruptions(interrupted.ID))
	}

	// GitHub восстановился: возврат завершается, B сохранён с головой базовой ветки, метка снята один раз.
	f.gh.branchErr = nil
	result, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || result.Stage != store.StageWaitingPRCI || result.SHA != headB {
		t.Fatalf("Recheck() = %+v, %v; want %s на %s", result, err, store.StageWaitingPRCI, headB)
	}
	if pull, err := f.st.PullRequest(ctx, f.attempt.ID); err != nil || pull.HeadSHA != headB || pull.BaseSHA != baseHead {
		t.Errorf("PullRequest() = %+v, %v; want HEAD %s с базой %s", pull, err, headB, baseHead)
	}
	if len(f.gh.unlabeled) != 1 || len(f.gh.labels) != 0 {
		t.Errorf("снятий %d, меток %d; want метка снята один раз", len(f.gh.unlabeled), len(f.gh.labels))
	}
	if got := f.interruptions(interrupted.ID); got != 1 || len(f.roles.commands) != 2 {
		t.Errorf("прерываний %d, команд %d; want 1 и ничего не выдано", got, len(f.roles.commands))
	}
}

// labelled reports whether the stand-in issue still carries the label of the human.
func labelled(f *fixture) bool {
	for _, label := range f.gh.labels {
		if label == store.LabelNeedsHuman {
			return true
		}
	}
	return false
}

func TestReturnByAVerdictKeepsTheLabelWhileTheAttemptWaits(t *testing.T) {
	// Вердикт прерванного reviewer ведёт обратно в needs-human: метка не снимается зря.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен",
		headA, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewing) error = %v", err)
	}
	const question = "новое | NEEDS-HUMAN | повторять ли выдачу?"
	cutOff := f.cutOff(verdictBlock(Fail, headA, question), commentA, true)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать",
		f.attempt.ID, store.ErrCallActive)
	if _, err := f.d.Recover(ctx, f.task.ID); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
	before := len(events(t, f))

	// Исполнитель подтвердил остановку, вердикт применяется; постановка метки в этом окне отказала.
	f.roles.recheckErr = nil
	f.gh.labelErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnauthorized)
	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, github.ErrUnauthorized) {
		t.Fatalf("Recheck() при отказе AddLabels error = %v; want %v", err, github.ErrUnauthorized)
	}
	if len(f.gh.unlabeled) != 0 || !labelled(f) || len(events(t, f)) != before {
		t.Errorf("после отказа AddLabels снятий %d, метка на месте %v, записей %d (было %d); want без снятия и без изменений",
			len(f.gh.unlabeled), labelled(f), len(events(t, f)), before)
	}
	f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")

	// GitHub восстановился: вердикт ведёт в needs-human, метка ни разу не снималась.
	f.gh.labelErr = nil
	returned, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || returned.Stage != store.StageNeedsHuman || !strings.Contains(returned.Reason, "повторять ли выдачу") {
		t.Fatalf("Recheck() = %+v, %v; want needs-human по вопросу владельца", returned, err)
	}
	if len(f.gh.unlabeled) != 0 || !labelled(f) || f.interruptions(cutOff.ID) != 1 {
		t.Errorf("снятий %d, метка на месте %v, прерываний %d; want метка не тронута, одна запись о прерывании",
			len(f.gh.unlabeled), labelled(f), f.interruptions(cutOff.ID))
	}
}

func TestReturnByAVerdictAwayFromTheHumanTakesTheLabelOff(t *testing.T) {
	// Вердикт прерванного reviewer ведёт в доработку: метка снята один раз, без повторной постановки.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен",
		headA, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewing) error = %v", err)
	}
	cutOff := f.cutOff(verdictBlock(Fail, headA, remarkScenario), commentA, true)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать",
		f.attempt.ID, store.ErrCallActive)
	if _, err := f.d.Recover(ctx, f.task.ID); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
	labels := len(f.gh.labeled)

	f.roles.recheckErr = nil
	returned, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || returned.Stage != store.StageRework || !strings.Contains(returned.Reason, "reviewer: FAIL на "+headA) {
		t.Fatalf("Recheck() = %+v, %v; want rework по вердикту", returned, err)
	}
	if len(f.gh.unlabeled) != 1 || labelled(f) || len(f.gh.labeled) != labels || f.interruptions(cutOff.ID) != 1 {
		t.Errorf("снятий %d, метка на месте %v, постановок %d (было %d), прерываний %d; want метка снята один раз без повторной постановки",
			len(f.gh.unlabeled), labelled(f), len(f.gh.labeled), labels, f.interruptions(cutOff.ID))
	}
	if roles := f.rolesOfCommands(); len(roles) != 1 {
		t.Errorf("роли = %q; want без второго reviewer", roles)
	}
}

func TestACallLeftWithoutAnEntryIsNotCalledInterrupted(t *testing.T) {
	// Первый вызов developer завершился штатно, шаг упал на запросе к GitHub: сверки не было.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.gh.headErr = fmt.Errorf("PR по ветке: %w", github.ErrUnavailable)
	if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
		t.Fatalf("Step() при отказе GitHub error = %v; want %v", err, github.ErrUnavailable)
	}
	call := f.roles.calls[0]
	if saved, err := f.st.Call(ctx, call.ID); err != nil || saved.State != store.CallStopped {
		t.Fatalf("Call() = %+v, %v; want штатно завершённый вызов", saved, err)
	}
	f.gh.headErr = nil
	f.openPull(headA)
	f.trace = nil

	result := f.step()
	if result.Stage != store.StageWaitingPRCI || result.SHA != headA || len(f.roles.commands) != 1 {
		t.Fatalf("Step() = %+v, команд %d; want %s на %s без новой выдачи", result, len(f.roles.commands),
			store.StageWaitingPRCI, headA)
	}
	// Вызов найден по записям вызовов; в журнале — нейтральная запись без слова «прерван».
	var kept store.Event
	for _, event := range events(t, f) {
		if event.CallID == call.ID && event.Kind == store.EventInterrupt {
			kept = event
		}
	}
	if kept.ID == 0 || kept.Stage != store.StageDeveloping || strings.Contains(kept.Reason, "прерван") ||
		!strings.Contains(kept.Reason, "шаг повторён после сбоя") {
		t.Errorf("запись о вызове без записи = %+v; want нейтральная запись «шаг повторён после сбоя»", kept)
	}
	for _, request := range f.trace {
		if request == "executor: check of the call" {
			t.Errorf("запросы = %q; want без сверки: вызов завершился штатно", f.trace)
		}
	}
}

func TestCheckAfterARestartNamesAStoppedCallWithoutEntryAnInterruption(t *testing.T) {
	// Вызов остановлен, записи в журнале нет. Так выглядит вызов, остановку которого после
	// перезапуска КМ подтвердил другой его процесс — сервис coordinator раньше dispatch
	// --recover, — и вызов, за которым шаг упал на запросе к GitHub. Сверка после перезапуска
	// называет его прерыванием; шаг без сверки — повтором после сбоя.
	settled := func(t *testing.T, afterRestart bool) (store.Event, Result) {
		t.Helper()
		f := newFixture(t, 0)
		ctx := context.Background()
		f.gh.headErr = fmt.Errorf("PR по ветке: %w", github.ErrUnavailable)
		if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
			t.Fatalf("Step() при отказе GitHub error = %v; want %v", err, github.ErrUnavailable)
		}
		call := f.roles.calls[0]
		f.gh.headErr = nil
		f.openPull(headA)
		var result Result
		if afterRestart {
			var err error
			if result, err = f.d.Recover(ctx, f.task.ID); err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
		} else {
			result = f.step()
		}
		if result.Stage != store.StageWaitingPRCI || result.SHA != headA || len(f.roles.commands) != 1 {
			t.Fatalf("после перезапуска %v: %+v, команд %d; want %s на %s без новой выдачи",
				afterRestart, result, len(f.roles.commands), store.StageWaitingPRCI, headA)
		}
		var kept store.Event
		for _, event := range events(t, f) {
			if event.CallID == call.ID && event.Kind == store.EventInterrupt {
				kept = event
			}
		}
		return kept, result
	}
	if kept, _ := settled(t, true); kept.ID == 0 || kept.Stage != store.StageDeveloping ||
		!strings.Contains(kept.Reason, "вызов developer первой выдачи прерван перезапуском КМ") ||
		!strings.Contains(kept.Reason, "остановка подтверждена сверкой (другим процессом КМ)") ||
		strings.Contains(kept.Reason, "шаг повторён после сбоя") {
		t.Errorf("запись после сверки = %+v; want прерывание перезапуском, подтверждённое другим процессом КМ", kept)
	}
	if kept, _ := settled(t, false); kept.ID == 0 || kept.Stage != store.StageDeveloping ||
		!strings.Contains(kept.Reason, "шаг повторён после сбоя") || strings.Contains(kept.Reason, "прерван") {
		t.Errorf("запись после шага без сверки = %+v; want нейтральная запись «шаг повторён после сбоя»", kept)
	}
}
