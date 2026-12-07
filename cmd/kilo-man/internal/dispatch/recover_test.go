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

// interrupt starts the call of the role for the attempt and leaves it unconfirmed, as a call
// the restart of the coordinator cut off.
func (f *fixture) interrupt(role string) store.Call {
	f.t.Helper()
	call, err := f.st.StartCall(context.Background(), f.attempt.ID, role, "mark-interrupted")
	if err != nil {
		f.t.Fatalf("StartCall(%s) error = %v", role, err)
	}
	return call
}

// interruptions counts the entries about the interrupted call in the journal of the attempt.
func (f *fixture) interruptions(callID int64) int {
	f.t.Helper()
	var count int
	for _, event := range events(f.t, f) {
		if event.Kind == store.EventInterrupt && event.CallID == callID {
			count++
		}
	}
	return count
}

func TestRecoverKeepsThePushedFixAndWaitsForItsChecks(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	before := events(t, f)
	pull, err := f.st.PullRequest(ctx, f.attempt.ID)
	if err != nil {
		t.Fatalf("PullRequest() error = %v", err)
	}
	workspace, err := f.st.Workspace(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Workspace() error = %v", err)
	}
	remarks, err := f.st.Remarks(ctx, f.attempt.ID)
	if err != nil {
		t.Fatalf("Remarks() error = %v", err)
	}

	// КМ перезапущен во время вызова доработки: developer успел отправить B, SQLite держит A.
	interrupted := f.interrupt(runner.RoleDeveloper)
	f.openPull(headB)
	f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
	f.trace = nil

	result, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if result.Stage != store.StageWaitingPRCI || result.SHA != headB || !strings.Contains(result.Reason, headB) {
		t.Errorf("Recover() = %+v; want %s на %s", result, store.StageWaitingPRCI, headB)
	}
	f.expectStage(store.StageWaitingPRCI, headB, headB)
	// Сверка идёт по порядку: прежний процесс, затем GitHub.
	if want := strings.Join([]string{"executor: check of the call", "github: pull request"}, " > "); strings.Join(f.trace, " > ") != want {
		t.Errorf("порядок запросов = %q; want %q", f.trace, want)
	}

	// Прежние issue, ветка, worktree, PR и история сохраняются.
	if task, err := f.st.TaskByID(ctx, f.task.ID); err != nil || task != f.task {
		t.Errorf("TaskByID() = %+v, %v; want прежняя задача %+v", task, err, f.task)
	}
	if saved, err := f.st.PullRequest(ctx, f.attempt.ID); err != nil || saved.Number != pull.Number ||
		saved.HeadSHA != headB || saved.HeadBranch != branch || saved.BaseBranch != base || saved.URL != prURL {
		t.Errorf("PullRequest() = %+v, %v; want PR %d в тех же ветках на %s", saved, err, pull.Number, headB)
	}
	if saved, err := f.st.Workspace(ctx, f.task.ID); err != nil || saved != workspace {
		t.Errorf("Workspace() = %+v, %v; want прежний %+v", saved, err, workspace)
	}
	if saved, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(saved) != 1 ||
		saved[0].Key != remarks[0].Key || saved[0].Status != Open {
		t.Errorf("Remarks() = %+v, %v; want прежние замечания %+v", saved, err, remarks)
	}
	// Прерванный вызов добавляет ровно одну запись: идентификатор вызова, роль, стадия «доработка».
	after := events(t, f)
	if len(after) != len(before)+2 {
		t.Fatalf("Events() = %d записей, было %d; want на 2 больше", len(after), len(before))
	}
	entry, cycle := after[len(before)], after[len(before)+1]
	if entry.Kind != store.EventInterrupt || entry.CallID != interrupted.ID || entry.Role != runner.RoleDeveloper ||
		entry.Stage != store.StageRework || entry.SHA != headA || !strings.Contains(entry.Reason, "прерван перезапуском") {
		t.Errorf("запись прерывания = %+v; want interrupt вызова %d developer в rework на %s", entry, interrupted.ID, headA)
	}
	if cycle.Stage != store.StageWaitingPRCI || cycle.SHA != headB || cycle.CallID != interrupted.ID ||
		cycle.Role != runner.RoleDeveloper || cycle.Kind != "" {
		t.Errorf("запись нового цикла = %+v; want %s на %s с тем же вызовом", cycle, store.StageWaitingPRCI, headB)
	}
	// Ничего не выдано.
	if len(f.roles.commands) != 2 || len(f.gh.labeled) != 0 {
		t.Errorf("команд %d, меток %d; want 2 команды и без меток: сверка ничего не выдаёт",
			len(f.roles.commands), len(f.gh.labeled))
	}

	// Повторная сверка той же попытки запись не дублирует и ничего не выдаёт.
	f.trace = nil
	again, err := f.d.Recover(ctx, f.task.ID)
	if err != nil || again != result || len(events(t, f)) != len(after) || len(f.roles.commands) != 2 ||
		len(f.trace) != 0 {
		t.Errorf("повторная Recover() = %+v, %v; записей %d, команд %d, запросов %q; want тот же результат без записей, выдачи и запросов",
			again, err, len(events(t, f)), len(f.roles.commands), f.trace)
	}
	if got := f.interruptions(interrupted.ID); got != 1 {
		t.Errorf("записей о прерывании = %d; want 1", got)
	}

	// Обе ветки CI: повторная доработка не выдаётся.
	if got := f.step(); got.Stage != store.StageWaitingPRCI || got.SHA != headB || len(f.roles.commands) != 2 {
		t.Errorf("Step() при идущем CI на B = %+v, команд %d; want ожидание без выдачи", got, len(f.roles.commands))
	}
	delete(f.gh.ci, headB)
	reviewed := f.step()
	if reviewed.Stage != store.StageReviewing || reviewed.SHA != headB || len(f.roles.commands) != 3 ||
		f.roles.commands[2].Role != runner.RoleReviewer || !strings.Contains(f.roles.commands[2].Message, "HEAD: "+headB) {
		t.Errorf("Step() после зелёного CI на B = %+v, команды %q; want новый reviewer на %s",
			reviewed, f.rolesOfCommands(), headB)
	}
	if issued, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: прерванная доработка не выдаётся повторно", issued, err)
	}
}

// journal lists the entries of the attempt, empty ones included.
func journal(t *testing.T, f *fixture) []store.Event {
	t.Helper()
	list, err := f.st.Events(context.Background(), f.attempt.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Events() error = %v", err)
	}
	return list
}

func TestRecoverEndsInTheHumanWhileTheStopIsUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		stage, role, sha string
		prepare          func(f *fixture)
	}{
		{stage: store.StageDeveloping, role: runner.RoleDeveloper, sha: "", prepare: func(f *fixture) {
			if _, err := f.roles.Assign(context.Background(), f.task.ID, f.config.Worktree, branch); err != nil {
				f.t.Fatalf("Assign() error = %v", err)
			}
		}},
		{stage: store.StageRework, role: runner.RoleDeveloper, sha: headA, prepare: func(f *fixture) {
			f.openPull(headA)
			f.step()
			f.failOn(headA, commentA)
		}},
		{stage: store.StageReviewing, role: runner.RoleReviewer, sha: headA, prepare: func(f *fixture) {
			f.openPull(headA)
			f.step()
			if _, err := f.st.SetStage(context.Background(), f.attempt.ID, store.StageReviewing,
				"обязательный CI успешен", headA, 0, ""); err != nil {
				f.t.Fatalf("SetStage(reviewing) error = %v", err)
			}
		}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			tc.prepare(f)
			f.expectStage(tc.stage, tc.sha, "")
			before := journal(t, f)
			// Слот удержан, как его держит исполнитель работающего вызова.
			slot, err := f.st.TakeSlot(ctx, f.attempt.ID, 1)
			if err != nil {
				t.Fatalf("TakeSlot() error = %v", err)
			}
			workspace, err := f.st.Workspace(ctx, f.task.ID)
			if err != nil {
				t.Fatalf("Workspace() error = %v", err)
			}
			interrupted := f.interrupt(tc.role)
			commands := len(f.roles.commands)
			f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова %d продолжает работать",
				f.attempt.ID, store.ErrCallActive, interrupted.ID)

			result, err := f.d.Recover(ctx, f.task.ID)
			if err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			want := fmt.Sprintf("вызова %d роли %s", interrupted.ID, tc.role)
			if result.Stage != store.StageNeedsHuman || result.SHA != tc.sha ||
				!strings.Contains(result.Reason, "не подтверждена") || !strings.Contains(result.Reason, want) ||
				!strings.Contains(result.Reason, "продолжает работать") {
				t.Errorf("Recover() = %+v; want needs-human на %q с причиной сверки (%s)", result, tc.sha, want)
			}
			f.expectStage(store.StageNeedsHuman, tc.sha, "не подтверждена")
			// Слот и worktree остаются удержанными, повторная выдача не выполняется.
			if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
				t.Errorf("Slot() = %+v, %v; want удержанный %+v", held, err, slot)
			}
			if saved, err := f.st.Workspace(ctx, f.task.ID); err != nil || saved != workspace {
				t.Errorf("Workspace() = %+v, %v; want удержанный %+v", saved, err, workspace)
			}
			if len(f.roles.commands) != commands {
				t.Errorf("команд %d, было %d; want ничего не выдано", len(f.roles.commands), commands)
			}
			if len(f.gh.labeled) != 1 || f.gh.labeled[0] != 11 || len(f.gh.labels) != 1 ||
				f.gh.labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
			}
			// Стадия до сверки запоминается в журнале, затем ожидание человека с причиной вызова.
			after := events(t, f)
			if len(after) != len(before)+2 {
				t.Fatalf("Events() = %d записей, было %d; want на 2 больше", len(after), len(before))
			}
			kept, waited := after[len(before)], after[len(before)+1]
			if kept.Kind != store.EventInterrupt || kept.Stage != tc.stage || kept.SHA != tc.sha ||
				kept.CallID != interrupted.ID || kept.Role != tc.role {
				t.Errorf("запись сверки = %+v; want interrupt вызова %d роли %s в стадии %s", kept, interrupted.ID, tc.role, tc.stage)
			}
			if waited.Stage != store.StageNeedsHuman || waited.Reason != result.Reason ||
				waited.CallID != interrupted.ID || waited.Role != tc.role {
				t.Errorf("запись ожидания = %+v; want needs-human с причиной сверки и вызовом %d", waited, interrupted.ID)
			}
			if call, err := f.st.Call(ctx, interrupted.ID); err != nil || call.State != store.CallActive {
				t.Errorf("Call() = %+v, %v; want вызов не тронут: причина вызова сохраняется", call, err)
			}

			// Повторная сверка без изменений ничего не освобождает и не дублирует.
			count := len(events(t, f))
			if again, err := f.d.Recover(ctx, f.task.ID); err != nil || again != result {
				t.Errorf("повторная Recover() = %+v, %v; want %+v", again, err, result)
			}
			checked, err := f.d.Recheck(ctx, f.task.ID)
			if err != nil || checked != result || len(events(t, f)) != count {
				t.Errorf("Recheck() без изменений = %+v, %v; записей %d, было %d; want тот же результат без новых записей",
					checked, err, len(events(t, f)), count)
			}
			if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot || len(f.gh.labeled) != 1 {
				t.Errorf("после повторных сверк Slot() = %+v, %v, меток %d; want слот удержан, одна метка",
					held, err, len(f.gh.labeled))
			}

			// Новая сверка обновляет причину вызова своим текстом.
			f.roles.recheckErr = fmt.Errorf("попытка %d: %w: остались процессы вызова pid 77", f.attempt.ID, store.ErrCallActive)
			updated, err := f.d.Recheck(ctx, f.task.ID)
			if err != nil || updated.Stage != store.StageNeedsHuman || updated.SHA != tc.sha ||
				!strings.Contains(updated.Reason, "процессы вызова pid 77") {
				t.Errorf("Recheck() с новой причиной = %+v, %v; want needs-human с текстом сверки", updated, err)
			}
			f.expectStage(store.StageNeedsHuman, tc.sha, "процессы вызова pid 77")
			last := events(t, f)
			if len(last) != count+1 || last[count].Stage != store.StageNeedsHuman || last[count].Reason != updated.Reason {
				t.Errorf("Events() = %d записей, было %d, последняя %+v; want одна новая запись needs-human с причиной",
					len(last), count, last[len(last)-1])
			}
			if got := f.interruptions(interrupted.ID); got != 1 {
				t.Errorf("записей о прерывании = %d; want 1", got)
			}
			if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
				t.Errorf("Slot() после обновления причины = %+v, %v; want всё ещё удержанный", held, err)
			}
		})
	}
}

func TestRecoverContinuesTheReworkWhenTheHeadDidNotMove(t *testing.T) {
	f := newFixture(t, 2)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	before := events(t, f)
	// КМ перезапущен во время вызова доработки, исправление не отправлено: HEAD PR остался на A.
	interrupted := f.interrupt(runner.RoleDeveloper)

	result, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if result.Stage != store.StageRework || result.SHA != headA || !strings.Contains(result.Reason, "HEAD PR не изменился") {
		t.Errorf("Recover() = %+v; want rework на %s с причиной о прежнем HEAD", result, headA)
	}
	f.expectStage(store.StageRework, headA, "HEAD PR не изменился")
	after := events(t, f)
	if len(after) != len(before)+1 {
		t.Fatalf("Events() = %d записей, было %d; want одна запись о прерывании", len(after), len(before))
	}
	if entry := after[len(before)]; entry.Kind != store.EventInterrupt || entry.CallID != interrupted.ID ||
		entry.Role != runner.RoleDeveloper || entry.Stage != store.StageRework || entry.SHA != headA {
		t.Errorf("запись прерывания = %+v; want interrupt вызова %d developer в rework на %s", entry, interrupted.ID, headA)
	}
	// Прежние замечания сохраняются.
	if remarks, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(remarks) != 1 || remarks[0].Key != commentA+"#1" ||
		remarks[0].Status != Open {
		t.Errorf("Remarks() = %+v, %v; want прежнее открытое замечание %s#1", remarks, err, commentA)
	}
	if issued, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1", issued, err)
	}

	// Следующий шаг продолжает прерванный вызов в той же ветке, PR и сессии.
	continued := f.step()
	if continued.Stage != store.StageRework || continued.SHA != headA {
		t.Errorf("Step() = %+v; want продолжение в rework на %s", continued, headA)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer" {
		t.Fatalf("роли = %q; want один дополнительный вызов developer", roles)
	}
	cmd := f.roles.commands[2]
	if cmd.Role != runner.RoleDeveloper || cmd.Fresh || cmd.Worktree != f.config.Worktree || cmd.Branch != branch ||
		!strings.Contains(cmd.Message, commentA+"#1") || !strings.Contains(cmd.Message, "статус: "+Open) {
		t.Errorf("команда продолжения = %+v; want developer в прежних ветке и worktree, без новой сессии, с прежними замечаниями",
			cmd)
	}
	f.expectStage(store.StageRework, headA, "продолжена после прерывания")
	call := f.roles.calls[2]
	last := events(t, f)
	if len(last) != len(after)+1 || last[len(last)-1].Kind != store.EventResume ||
		last[len(last)-1].CallID != call.ID || last[len(last)-1].Role != runner.RoleDeveloper ||
		last[len(last)-1].Stage != store.StageRework {
		t.Errorf("Events() в конце = %+v; want одна запись о продолжении с новым вызовом %d", last, call.ID)
	}
	if issued, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: продолжение не расходует предел", issued, err)
	}

	// Продолжение не расходует предел доработок сверх уже выданных: за ним идёт доработка 2 из 2.
	issued := f.step()
	if issued.Stage != store.StageRework || !strings.Contains(issued.Reason, "не изменился") {
		t.Errorf("Step() = %+v; want выдача доработки 2 без нового HEAD, а не исчерпанный предел", issued)
	}
	if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer reviewer developer developer" {
		t.Errorf("роли = %q; want вторая доработка выдана", roles)
	}
	var recorded bool
	for _, event := range events(t, f) {
		if event.Reason == "выдана доработка 2" && event.CallID == f.roles.calls[3].ID {
			recorded = true
		}
	}
	if !recorded {
		t.Errorf("в журнале нет записи «выдана доработка 2»; want выдача записана с новым вызовом")
	}
	if got, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || got != 2 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 2", got, err)
	}
	if ended := f.step(); ended.Stage != store.StageNeedsHuman ||
		!strings.Contains(ended.Reason, "исчерпан предел доработок: 2 из 2") {
		t.Errorf("Step() = %+v; want needs-human с исчерпанным пределом 2 из 2", ended)
	}
}

func TestPassedChecksWaitForAFreeSlotBeforeTheReviewer(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.interrupt(runner.RoleDeveloper)
	f.openPull(headB)
	// Другая задача того же предела слотов держит единственный слот своей резервацией.
	other, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwDOther", Number: 12,
		Title: "Другая задача", Body: issueBody, URL: "https://github.com/example/tp/issues/12"}, 1)
	if err != nil {
		t.Fatalf("Reserve() другой задачи error = %v", err)
	}
	f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})

	if result, err := f.d.Recover(ctx, f.task.ID); err != nil || result.Stage != store.StageWaitingPRCI ||
		result.SHA != headB {
		t.Fatalf("Recover() = %+v, %v; want %s на %s", result, err, store.StageWaitingPRCI, headB)
	}
	if got := f.step(); got.Stage != store.StageWaitingPRCI || len(f.roles.commands) != 2 {
		t.Fatalf("Step() при идущем CI на B = %+v, команд %d; want ожидание без выдачи", got, len(f.roles.commands))
	}

	// Обязательный CI на B прошёл, слот занят: ожидание ревью, доработка повторно не выдаётся.
	delete(f.gh.ci, headB)
	result := f.step()
	if result.Stage != store.StageWaitingReview || result.SHA != headB || result.Reason != NoSlot {
		t.Errorf("Step() = %+v; want %s на %s с причиной %q", result, store.StageWaitingReview, headB, NoSlot)
	}
	f.expectStage(store.StageWaitingReview, headB, NoSlot)
	if again := f.step(); again != result || len(f.roles.commands) != 2 || len(f.gh.labeled) != 0 {
		t.Errorf("повторный Step() = %+v, команд %d, меток %d; want то же ожидание без выдачи",
			again, len(f.roles.commands), len(f.gh.labeled))
	}
	if issued, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: доработка не выдаётся повторно", issued, err)
	}

	// Чужая резервация снята: следующий шаг запускает reviewer на B, и стадия становится reviewing.
	if err := f.st.ReleaseSlot(ctx, other.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot() другой попытки error = %v", err)
	}
	started := f.step()
	if started.Stage != store.StageReviewing || started.SHA != headB || len(f.roles.commands) != 3 ||
		f.roles.commands[2].Role != runner.RoleReviewer || !strings.Contains(f.roles.commands[2].Message, "HEAD: "+headB) {
		t.Errorf("Step() после освобождения слота = %+v, команды %q; want запуск reviewer на %s",
			started, f.rolesOfCommands(), headB)
	}
	f.expectStage(store.StageReviewing, headB, "не подтверждён")
	last := journal(t, f)
	if len(last) < 2 || last[len(last)-2].Stage != store.StageReviewing ||
		last[len(last)-2].Reason != "обязательный CI успешен" || last[len(last)-2].CallID != 0 ||
		last[len(last)-1].CallID != f.roles.calls[2].ID || last[len(last)-1].Role != runner.RoleReviewer {
		t.Errorf("журнал в конце = %+v; want переход в reviewing без вызова перед записью вызова reviewer", last)
	}
}

func TestRecoverKeepsTheStateWhileTheExecutorOrGitHubFails(t *testing.T) {
	t.Run("github unavailable", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		before := events(t, f)
		saved := f.attemptNow()
		interrupted := f.interrupt(runner.RoleDeveloper)
		f.gh.pullErr = fmt.Errorf("PR %s#7: %w", repo, github.ErrUnavailable)
		f.trace = nil

		if _, err := f.d.Recover(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
			t.Fatalf("Recover() error = %v; want %v", err, github.ErrUnavailable)
		}
		// Прежний процесс сверен до запроса к GitHub.
		if want := strings.Join([]string{"executor: check of the call", "github: pull request"}, " > "); strings.Join(f.trace, " > ") != want {
			t.Errorf("порядок запросов = %q; want %q", f.trace, want)
		}
		// Прежнее состояние сохраняется без изменений, ничего не выдаётся.
		if got := f.attemptNow(); got != saved {
			t.Errorf("попытка = %+v; want без изменений %+v", got, saved)
		}
		if after := events(t, f); len(after) != len(before) {
			t.Errorf("Events() = %d записей, было %d; want без новых записей", len(after), len(before))
		}
		if len(f.roles.commands) != 2 || len(f.gh.labeled) != 0 || len(f.gh.unlabeled) != 0 {
			t.Errorf("команд %d, меток %d, снятий %d; want ничего не выдано и не помечено",
				len(f.roles.commands), len(f.gh.labeled), len(f.gh.unlabeled))
		}

		// GitHub снова доступен: та же сверка завершается, вызов не сверяется второй раз.
		f.gh.pullErr = nil
		f.openPull(headB)
		f.trace = nil
		result, err := f.d.Recover(ctx, f.task.ID)
		if err != nil || result.Stage != store.StageWaitingPRCI || result.SHA != headB {
			t.Errorf("Recover() после восстановления GitHub = %+v, %v; want %s на %s", result, err, store.StageWaitingPRCI, headB)
		}
		if want := strings.Join([]string{"github: pull request"}, " > "); strings.Join(f.trace, " > ") != want {
			t.Errorf("порядок запросов = %q; want %q: остановка уже подтверждена", f.trace, want)
		}
		if after := events(t, f); len(after) != len(before)+2 || f.interruptions(interrupted.ID) != 1 {
			t.Errorf("Events() = %d записей, было %d, прерываний %d; want запись прерывания и новый цикл",
				len(after), len(before), f.interruptions(interrupted.ID))
		}
		f.expectStage(store.StageWaitingPRCI, headB, headB)
	})

	t.Run("executor unavailable", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		before := events(t, f)
		saved := f.attemptNow()
		f.interrupt(runner.RoleDeveloper)
		f.roles.recheckErr = errors.New("исполнитель недоступен: соединение закрыто")

		if _, err := f.d.Recover(ctx, f.task.ID); err == nil || !strings.Contains(err.Error(), "соединение закрыто") {
			t.Fatalf("Recover() error = %v; want причина исполнителя", err)
		}
		if got := f.attemptNow(); got != saved {
			t.Errorf("попытка = %+v; want без изменений %+v", got, saved)
		}
		if after := events(t, f); len(after) != len(before) || len(f.gh.labeled) != 0 || len(f.roles.commands) != 2 {
			t.Errorf("после отказа исполнителя записей %d (было %d), меток %d, команд %d; want без изменений",
				len(after), len(before), len(f.gh.labeled), len(f.roles.commands))
		}
	})
}
