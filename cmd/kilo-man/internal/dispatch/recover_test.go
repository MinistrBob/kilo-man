package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// interruptions counts the entries about the interrupted call in the journal of the attempt,
// the entries of the wait for the human apart.
func (f *fixture) interruptions(callID int64) int {
	f.t.Helper()
	var count int
	for _, event := range events(f.t, f) {
		if event.Kind == store.EventInterrupt && event.CallID == callID && event.Stage != store.StageNeedsHuman {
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

	// Обязательный CI на B прошёл, слот занят: ожидание ревью с нулём повторов на B, доработка
	// повторно не выдаётся.
	delete(f.gh.ci, headB)
	result := f.step()
	if result.Stage != store.StageWaitingReview || result.SHA != headB || result.Reason != slotWait(0, DefaultReworks) {
		t.Errorf("Step() = %+v; want %s на %s с причиной %q", result, store.StageWaitingReview, headB,
			slotWait(0, DefaultReworks))
	}
	f.expectStage(store.StageWaitingReview, headB, slotWait(0, DefaultReworks))
	// Опрос при занятом слоте не дублирует одинаковую запись ожидания.
	entries := len(events(t, f))
	if again := f.step(); again != result || len(f.roles.commands) != 2 || len(f.gh.labeled) != 0 ||
		len(events(t, f)) != entries {
		t.Errorf("повторный Step() = %+v, команд %d, меток %d, записей %d (было %d); want то же ожидание без выдачи и новой записи",
			again, len(f.roles.commands), len(f.gh.labeled), len(events(t, f)), entries)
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

// cutOff returns the call of the reviewer the restart of the coordinator cut off after the
// reviewer printed its verdict: the full output of the call holds the block with the link to
// the comment. The comment itself is published in the interval of the call when published says
// so, and missing otherwise. ended returns the same call after the reviewer left it, as when
// the coordinator stopped between the end of the call and its entry.
func (f *fixture) cutOff(block, link string, published bool) store.Call {
	f.t.Helper()
	return f.reviewCall(block, link, published, store.CallUnknown)
}

func (f *fixture) ended(block, link string, published bool) store.Call {
	f.t.Helper()
	return f.reviewCall(block, link, published, store.CallStopped)
}

func (f *fixture) reviewCall(block, link string, published bool, state string) store.Call {
	f.t.Helper()
	ctx := context.Background()
	call := f.interrupt(runner.RoleReviewer)
	path := filepath.Join(f.roles.dir, "call-review.log")
	if err := os.WriteFile(path, []byte(reviewerOutput(block, link)), 0644); err != nil {
		f.t.Fatalf("полный вывод вызова: %v", err)
	}
	call.State, call.Output = state, path
	if err := f.st.FinishCall(ctx, call); err != nil {
		f.t.Fatalf("FinishCall() error = %v", err)
	}
	if published {
		f.gh.pull.Comments = append(f.gh.pull.Comments, github.Comment{ID: "IC_cut", Author: reviewer,
			Body: block, URL: link, CreatedAt: call.StartedAt})
	}
	if saved, err := f.st.Call(ctx, call.ID); err != nil {
		f.t.Fatalf("Call() error = %v", err)
	} else {
		call = saved
	}
	return call
}

func TestRecoverUsesTheVerdictTheInterruptedReviewerPublished(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewing) error = %v", err)
	}
	// КМ перезапущен после того, как reviewer опубликовал вердикт, но до его обработки.
	fail := verdictBlock(Fail, headA, remarkScenario)
	cutOff := f.cutOff(fail, commentA, true)
	before := events(t, f)

	result, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if result.Stage != store.StageRework || result.SHA != headA ||
		!strings.Contains(result.Reason, "reviewer: FAIL на "+headA) || !strings.Contains(result.Reason, commentA) {
		t.Errorf("Recover() = %+v; want rework с вердиктом FAIL прерванного вызова", result)
	}
	reviews, err := f.st.Reviews(ctx, f.attempt.ID)
	if err != nil || len(reviews) != 1 || reviews[0].CallID != cutOff.ID || reviews[0].Verdict != Fail ||
		reviews[0].SHA != headA {
		t.Errorf("Reviews() = %+v, %v; want FAIL на %s от вызова %d", reviews, err, headA, cutOff.ID)
	}
	if remarks, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(remarks) != 1 ||
		remarks[0].Key != commentA+"#1" || remarks[0].Status != Open {
		t.Errorf("Remarks() = %+v, %v; want замечание вердикта %s#1", remarks, err, commentA)
	}
	after := events(t, f)
	if len(after) != len(before)+2 || after[len(before)].Kind != store.EventInterrupt ||
		after[len(before)].Stage != store.StageReviewing || after[len(before)].CallID != cutOff.ID ||
		after[len(before)].Role != runner.RoleReviewer || after[len(before)+1].CallID != cutOff.ID {
		t.Errorf("Events() = %+v; want запись прерывания в reviewing с вызовом %d и вердикт с тем же вызовом",
			after, cutOff.ID)
	}
	// Второго reviewer нет: следующий шаг выдаёт доработку по замечанию.
	if len(f.roles.commands) != 1 {
		t.Fatalf("команд %d; want 1: reviewer не запускался заново", len(f.roles.commands))
	}
	if got := f.step(); got.Stage != store.StageRework || len(f.roles.commands) != 2 ||
		f.roles.commands[1].Role != runner.RoleDeveloper {
		t.Errorf("Step() = %+v, роли %q; want доработка по замечанию, а не новый reviewer", got, f.rolesOfCommands())
	}
}

func TestRecoverCallsTheReviewerAgainWithoutAVerdict(t *testing.T) {
	for _, tc := range []struct {
		name   string
		busy   bool
		reason string
	}{
		{name: "free slot", reason: "вердикта нет"},
		// Прерванный перезапуском вызов повтор не расходует: в ожидании слота ноль потраченных.
		{name: "slot reserved", busy: true, reason: slotWait(0, DefaultReworks)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.openPull(headA)
			f.step()
			if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен",
				headA, 0, ""); err != nil {
				t.Fatalf("SetStage(reviewing) error = %v", err)
			}
			// КМ перезапущен во время вызова reviewer: вердикт не опубликован.
			cutOff := f.cutOff(verdictBlock(Pass, headA), commentA, false)
			var other store.Reservation
			if tc.busy {
				taken, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwDOther",
					Number: 12, Title: "Другая задача", Body: issueBody,
					URL: "https://github.com/example/tp/issues/12"}, 1)
				if err != nil {
					t.Fatalf("Reserve() другой задачи error = %v", err)
				}
				other = taken
			}
			before := events(t, f)

			result, err := f.d.Recover(ctx, f.task.ID)
			if err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			if result.Stage != store.StageWaitingReview || result.SHA != headA ||
				!strings.Contains(result.Reason, tc.reason) {
				t.Errorf("Recover() = %+v; want %s на %s с причиной %q", result, store.StageWaitingReview, headA, tc.reason)
			}
			f.expectStage(store.StageWaitingReview, headA, tc.reason)
			after := events(t, f)
			if len(after) != len(before)+2 || after[len(before)].Kind != store.EventInterrupt ||
				after[len(before)].CallID != cutOff.ID || after[len(before)].Stage != store.StageReviewing ||
				after[len(before)+1].Stage != store.StageWaitingReview || after[len(before)+1].CallID != 0 {
				t.Errorf("Events() = %+v; want запись прерывания вызова %d и ожидание ревью без вызова", after, cutOff.ID)
			}
			if _, err := f.st.Reviews(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Reviews() = %v; want %v: вывод без вердикта не является вердиктом", err, store.ErrNotFound)
			}
			if len(f.roles.commands) != 1 {
				t.Fatalf("команд %d; want 1: сверка ничего не выдаёт", len(f.roles.commands))
			}
			if tc.busy {
				// Слот занят: шаги ждут его, ничего не выдаётся.
				if got := f.step(); got != result || len(f.roles.commands) != 1 {
					t.Errorf("Step() при занятом слоте = %+v, команд %d; want ожидание без выдачи", got, len(f.roles.commands))
				}
				if err := f.st.ReleaseSlot(ctx, other.Attempt.ID); err != nil {
					t.Fatalf("ReleaseSlot() другой попытки error = %v", err)
				}
			}
			// Слот свободен: следующий шаг запускает reviewer заново в свежей сессии, стадия — reviewing.
			started := f.step()
			if started.Stage != store.StageReviewing || started.SHA != headA || len(f.roles.commands) != 2 ||
				f.roles.commands[1].Role != runner.RoleReviewer || !strings.Contains(f.roles.commands[1].Message, "HEAD: "+headA) {
				t.Errorf("Step() = %+v, команды %q; want новый reviewer на %s", started, f.rolesOfCommands(), headA)
			}
			if fresh := f.roles.calls[1]; fresh.ID == cutOff.ID || fresh.Role != runner.RoleReviewer {
				t.Errorf("новый вызов = %+v; want вызов, отличный от прерванного %d", fresh, cutOff.ID)
			}
			// Повторный шаг: вызов без вердикта — не ревью. Ту же запись он не повторяет, а запускает
			// нового reviewer на том же HEAD (#46).
			if got := f.step(); got.Stage != store.StageReviewing || got.SHA != headA ||
				len(f.roles.commands) != 3 || f.roles.commands[2].Role != runner.RoleReviewer ||
				!strings.Contains(f.roles.commands[2].Message, "HEAD: "+headA) {
				t.Errorf("повторный Step() = %+v, команды %q; want новый reviewer на %s", got, f.rolesOfCommands(), headA)
			}
			if got := unconfirmedReviews(t, f); len(got) != 2 || got[0].CallID == got[1].CallID {
				t.Errorf("записи без вердикта = %+v; want по одной записи на каждый из двух вызовов", got)
			}
		})
	}
}

func TestReviewCallWithoutAJournalEntryIsCheckedBeforeANewReviewer(t *testing.T) {
	t.Run("verdict published", func(t *testing.T) {
		// КМ остановился между завершением вызова reviewer и записью его результата.
		f := newFixture(t, 0)
		ctx := context.Background()
		f.openPull(headA)
		f.step()
		if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен",
			headA, 0, ""); err != nil {
			t.Fatalf("SetStage(reviewing) error = %v", err)
		}
		fail := verdictBlock(Fail, headA, remarkScenario)
		lost := f.ended(fail, commentA, true)
		if _, err := f.st.UnjournaledCall(ctx, f.attempt.ID, runner.RoleReviewer); err != nil {
			t.Fatalf("UnjournaledCall() до шага error = %v; want вызов без записи", err)
		}

		result := f.step()
		if result.Stage != store.StageRework || !strings.Contains(result.Reason, "reviewer: FAIL на "+headA) {
			t.Errorf("Step() = %+v; want rework с вердиктом вызова без записи", result)
		}
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer" {
			t.Errorf("роли = %q; want без второго reviewer: вызов найден по записям вызовов", roles)
		}
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil || len(reviews) != 1 || reviews[0].CallID != lost.ID {
			t.Errorf("Reviews() = %+v, %v; want вердикт вызова %d", reviews, err, lost.ID)
		}
		last := events(t, f)
		if last[len(last)-1].CallID != lost.ID || last[len(last)-1].Role != runner.RoleReviewer {
			t.Errorf("журнал в конце = %+v; want запись результата с вызовом %d", last, lost.ID)
		}
	})

	t.Run("no verdict", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.openPull(headA)
		f.step()
		if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен",
			headA, 0, ""); err != nil {
			t.Fatalf("SetStage(reviewing) error = %v", err)
		}
		lost := f.ended(verdictBlock(Pass, headA), commentA, false)

		result := f.step()
		if result.Stage != store.StageReviewing || !strings.Contains(result.Reason, "не подтверждён") {
			t.Errorf("Step() = %+v; want reviewing с неподтверждённым вердиктом вызова без записи", result)
		}
		if roles := f.rolesOfCommands(); strings.Join(roles, " ") != "developer" {
			t.Errorf("роли = %q; want второй reviewer не запускается вслепую", roles)
		}
		// Повторный шаг не повторяет ту же запись: вердикт по-прежнему не подтверждён, и на том же
		// HEAD вызывается новый reviewer (#46).
		again := f.step()
		if again.Stage != store.StageReviewing || again.SHA != headA ||
			!strings.Contains(again.Reason, "не подтверждён") || len(f.roles.commands) != 2 ||
			f.roles.commands[1].Role != runner.RoleReviewer ||
			!strings.Contains(f.roles.commands[1].Message, "HEAD: "+headA) {
			t.Fatalf("повторный Step() = %+v, команды %q; want новый reviewer на %s", again, f.rolesOfCommands(), headA)
		}
		fresh := f.roles.calls[len(f.roles.calls)-1]
		last := unconfirmedReviews(t, f)
		if len(last) != 2 || last[0].CallID != lost.ID || last[1].CallID != fresh.ID {
			t.Errorf("записи без вердикта = %+v; want по одной записи о вызове без записи %d и новом вызове %d",
				last, lost.ID, fresh.ID)
		}
	})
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

func TestRecheckReturnsTheAttemptFromTheHumanOnceTheStopIsConfirmed(t *testing.T) {
	for _, tc := range []struct {
		stage, role string
		prepare     func(f *fixture)
	}{
		{stage: store.StageRework, role: runner.RoleDeveloper, prepare: func(f *fixture) {
			f.openPull(headA)
			f.step()
			f.failOn(headA, commentA)
		}},
		{stage: store.StageReviewing, role: runner.RoleReviewer, prepare: func(f *fixture) {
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
			slot, err := f.st.TakeSlot(ctx, f.attempt.ID, 1)
			if err != nil {
				t.Fatalf("TakeSlot() error = %v", err)
			}
			interrupted := f.interrupt(tc.role)
			f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова %d продолжает работать",
				f.attempt.ID, store.ErrCallActive, interrupted.ID)
			if _, err := f.d.Recover(ctx, f.task.ID); err != nil {
				t.Fatalf("Recover() error = %v", err)
			}
			f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
			if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
				t.Errorf("Slot() в needs-human = %+v, %v; want удержанный %+v", held, err, slot)
			}
			count := len(events(t, f))
			commands := len(f.roles.commands)

			// Оператор остановил нужный контейнер. Снятие метки отказано: исполнитель уже подтвердил
			// остановку и освободил слот, но попытка остаётся в needs-human без изменений.
			f.roles.recheckErr = nil
			f.gh.removeErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnauthorized)
			if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, github.ErrUnauthorized) {
				t.Fatalf("Recheck() при отказе GitHub error = %v; want %v", err, github.ErrUnauthorized)
			}
			f.expectStage(store.StageNeedsHuman, headA, "не подтверждена")
			if len(events(t, f)) != count || len(f.roles.commands) != commands || len(f.gh.labels) != 1 {
				t.Errorf("после отказа GitHub записей %d (было %d), команд %d (было %d), меток %d; want без изменений",
					len(events(t, f)), count, len(f.roles.commands), commands, len(f.gh.labels))
			}
			f.gh.removeErr = nil

			// Повторная сверка по запросу оператора завершает возврат: вызов не сверяется второй раз,
			// метка снята, попытка возвращается в прежнюю стадию.
			f.trace = nil
			result, err := f.d.Recheck(ctx, f.task.ID)
			if err != nil {
				t.Fatalf("Recheck() error = %v", err)
			}
			if result.SHA != headA || result.Stage == store.StageNeedsHuman {
				t.Errorf("Recheck() = %+v; want возврат из needs-human на %s", result, headA)
			}
			for _, request := range f.trace {
				if request == "executor: check of the call" {
					t.Errorf("запросы = %q; want без сверки вызова: остановка уже подтверждена исполнителем", f.trace)
				}
			}
			if _, err := f.st.Slot(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("Slot() после подтверждения = %v; want %v: слот освобождён исполнителем", err, store.ErrNotFound)
			}
			if len(f.gh.unlabeled) != 1 || f.gh.unlabeled[0] != 11 || len(f.gh.removed) != 1 ||
				f.gh.removed[0] != store.LabelNeedsHuman || len(f.gh.labels) != 0 {
				t.Errorf("снятия = %v %v, меток %v; want %s снята с issue 11", f.gh.unlabeled, f.gh.removed,
					f.gh.labels, store.LabelNeedsHuman)
			}
			if len(f.roles.commands) != commands || f.interruptions(interrupted.ID) != 1 {
				t.Errorf("команд %d (было %d), записей о прерывании %d; want без выдачи и без дублирования",
					len(f.roles.commands), commands, f.interruptions(interrupted.ID))
			}
			after := events(t, f)
			if len(after) != count+1 {
				t.Fatalf("Events() = %d записей (было %d); want одна запись возврата", len(after), count)
			}
			returned := after[count]
			if returned.Kind != "" || returned.SHA != headA {
				t.Errorf("запись возврата = %+v; want обычная запись на %s", returned, headA)
			}
			if tc.stage == store.StageRework && returned.CallID != interrupted.ID {
				t.Errorf("запись возврата = %+v; want с вызовом %d", returned, interrupted.ID)
			}
			if tc.stage == store.StageReviewing && (returned.CallID != 0 || returned.Stage != store.StageWaitingReview) {
				t.Errorf("запись возврата = %+v; want ожидание ревью без вызова: на ревью следует запуску reviewer",
					returned)
			}

			// Следующий штатный шаг продолжает работу — как продолжение, без новой записи о прерывании.
			if tc.stage == store.StageRework {
				if result.Stage != store.StageRework || !strings.Contains(result.Reason, "повторная сверка подтвердила остановку") {
					t.Errorf("Recheck() = %+v; want возврат в rework с причиной сверки", result)
				}
				continued := f.step()
				if continued.Stage != store.StageRework || len(f.roles.commands) != commands+1 ||
					f.roles.commands[commands].Role != runner.RoleDeveloper {
					t.Errorf("Step() = %+v, роли %q; want продолжение доработки", continued, f.rolesOfCommands())
				}
				if issued, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageRework, runner.RoleDeveloper); err != nil || issued != 1 {
					t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: продолжение не расходует предел", issued, err)
				}
				if last := events(t, f); last[len(last)-1].Kind != store.EventResume {
					t.Errorf("журнал в конце = %+v; want запись о продолжении", last)
				}
			} else {
				// На ревью следует фактическому запуску reviewer: возврат ждёт его, шаг запускает.
				if result.Stage != store.StageWaitingReview || !strings.Contains(result.Reason, "reviewer будет запущен заново") {
					t.Errorf("Recheck() = %+v; want ожидание запуска reviewer", result)
				}
				started := f.step()
				if started.Stage != store.StageReviewing || len(f.roles.commands) != commands+1 ||
					f.roles.commands[commands].Role != runner.RoleReviewer ||
					!strings.Contains(f.roles.commands[commands].Message, "HEAD: "+headA) {
					t.Errorf("Step() = %+v, роли %q; want запуск reviewer на %s", started, f.rolesOfCommands(), headA)
				}
			}
			if got := f.interruptions(interrupted.ID); got != 1 {
				t.Errorf("записей о прерывании после продолжения = %d; want 1", got)
			}
		})
	}
}

func TestRecheckIsForTheUnconfirmedStopOnly(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	// Ожидание человека по другой причине — вопрос владельца в пункте вердикта.
	const question = "новое | NEEDS-HUMAN | повторять ли выдачу?"
	fail := verdictBlock(Fail, headA, question)
	delete(f.gh.ci, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, fail, func(call store.Call) time.Time { return call.StartedAt })
	f.roles.nextOutput = reviewerOutput(fail, commentA)
	f.step()
	f.expectStage(store.StageNeedsHuman, headA, "повторять ли выдачу?")
	count := len(events(t, f))

	if _, err := f.d.Recheck(ctx, f.task.ID); !errors.Is(err, ErrNoInterruptedCall) {
		t.Errorf("Recheck() error = %v; want %v: вопрос владельца не является неподтверждённой остановкой", err, ErrNoInterruptedCall)
	}
	if len(events(t, f)) != count || len(f.gh.unlabeled) != 0 || len(f.gh.labels) != 1 || len(f.roles.commands) != 2 {
		t.Errorf("после Recheck() записей %d (было %d), снятий %d, меток %d, команд %d; want без изменений",
			len(events(t, f)), count, len(f.gh.unlabeled), len(f.gh.labels), len(f.roles.commands))
	}
}

func TestStepChecksTheUnconfirmedCallBeforeAnythingElse(t *testing.T) {
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.interrupt(runner.RoleDeveloper)
	f.openPull(headB)
	f.trace = nil

	// Штатный шаг сначала сверяет: не выдаёт роль вслепую и не ставит needs-human.
	result := f.step()
	if result.Stage != store.StageWaitingPRCI || result.SHA != headB || len(f.roles.commands) != 2 ||
		len(f.gh.labeled) != 0 {
		t.Errorf("Step() = %+v, команд %d, меток %d; want сверка с сохранением B без выдачи и метки",
			result, len(f.roles.commands), len(f.gh.labeled))
	}
	if want := strings.Join([]string{"executor: check of the call", "github: pull request"}, " > "); strings.Join(f.trace, " > ") != want {
		t.Errorf("порядок запросов = %q; want %q", f.trace, want)
	}
	f.expectStage(store.StageWaitingPRCI, headB, headB)

	// Когда сверка не подтвердила остановку — needs-human, как и прежде.
	refused := newFixture(t, 0)
	refused.openPull(headA)
	refused.step()
	refused.failOn(headA, commentA)
	refused.interrupt(runner.RoleDeveloper)
	refused.openPull(headB)
	refused.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать",
		refused.attempt.ID, store.ErrCallActive)
	blocked := refused.step()
	if blocked.Stage != store.StageNeedsHuman || blocked.SHA != headA || !strings.Contains(blocked.Reason, "не подтверждена") ||
		len(refused.roles.commands) != 2 || len(refused.gh.labels) != 1 {
		t.Errorf("Step() без подтверждения = %+v, команд %d, меток %d; want needs-human с причиной и без выдачи",
			blocked, len(refused.roles.commands), len(refused.gh.labels))
	}
}

func TestCheckWithoutAContainerEndsInTheHuman(t *testing.T) {
	// Локальный режим: у вызова нет контейнера, остановку подтверждает только человек.
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	before := events(t, f)
	slot, err := f.st.TakeSlot(ctx, f.attempt.ID, 1)
	if err != nil {
		t.Fatalf("TakeSlot() error = %v", err)
	}
	interrupted := f.interrupt(runner.RoleDeveloper)
	f.openPull(headB)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w (вызов %d)", f.attempt.ID, runner.ErrNoContainer, interrupted.ID)

	result, err := f.d.Recover(ctx, f.task.ID)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if result.Stage != store.StageNeedsHuman || result.SHA != headA ||
		!strings.Contains(result.Reason, "не подтверждена") || !strings.Contains(result.Reason, "нет контейнера") {
		t.Errorf("Recover() = %+v; want needs-human на %s с причиной вызова без контейнера", result, headA)
	}
	f.expectStage(store.StageNeedsHuman, headA, "нет контейнера")
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
		t.Errorf("Slot() = %+v, %v; want удержанный %+v", held, err, slot)
	}
	if len(f.gh.labels) != 1 || f.gh.labels[0] != store.LabelNeedsHuman || len(f.roles.commands) != 2 {
		t.Errorf("метки = %v, команд %d; want %s и ничего не выдано", f.gh.labels, len(f.roles.commands), store.LabelNeedsHuman)
	}
	after := events(t, f)
	if len(after) != len(before)+2 || after[len(before)].Kind != store.EventInterrupt ||
		after[len(before)].Stage != store.StageRework || after[len(before)].CallID != interrupted.ID ||
		after[len(before)+1].Stage != store.StageNeedsHuman {
		t.Errorf("Events() = %+v; want стадия до сверки в журнале и needs-human с вызовом %d", after, interrupted.ID)
	}
	// Повторная сверка без изменений ничего не освобождает и не дублирует.
	checked, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || checked != result || len(events(t, f)) != len(after) {
		t.Errorf("Recheck() = %+v, %v; записей %d, было %d; want тот же результат без новых записей",
			checked, err, len(events(t, f)), len(after))
	}
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
		t.Errorf("Slot() после Recheck = %+v, %v; want всё ещё удержанный", held, err)
	}
}

func TestRunningRoleIsReportedWithoutAChange(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	saved := f.attemptNow()
	before := events(t, f)
	slot, err := f.st.TakeSlot(ctx, f.attempt.ID, 1)
	if err != nil {
		t.Fatalf("TakeSlot() error = %v", err)
	}
	f.interrupt(runner.RoleDeveloper)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w", f.attempt.ID, runner.ErrRoleRunning)
	want := Result{Stage: saved.Stage, Reason: RoleRunning, SHA: saved.SHA}

	// Роль вызова ещё работает у исполнителя: не ошибка и не смена состояния, ничего не выдаётся.
	for name, check := range map[string]func() (Result, error){
		"Recover": func() (Result, error) { return f.d.Recover(ctx, f.task.ID) },
		"Recheck": func() (Result, error) { return f.d.Recheck(ctx, f.task.ID) },
		"Step":    func() (Result, error) { return f.d.Step(ctx, f.task.ID) },
	} {
		if got, err := check(); err != nil || got != want {
			t.Errorf("%s() = %+v, %v; want %+v без ошибки", name, got, err, want)
		}
	}
	if got := f.attemptNow(); got != saved {
		t.Errorf("попытка = %+v; want без изменений %+v", got, saved)
	}
	if after := events(t, f); len(after) != len(before) {
		t.Errorf("Events() = %d записей, было %d; want без новых записей", len(after), len(before))
	}
	if held, err := f.st.Slot(ctx, f.attempt.ID); err != nil || held != slot {
		t.Errorf("Slot() = %+v, %v; want удержанный %+v", held, err, slot)
	}
	if len(f.roles.commands) != 2 || len(f.gh.labeled) != 0 || len(f.gh.unlabeled) != 0 {
		t.Errorf("команд %d, меток %d, снятий %d; want ничего не выдано и не помечено",
			len(f.roles.commands), len(f.gh.labeled), len(f.gh.unlabeled))
	}
}
