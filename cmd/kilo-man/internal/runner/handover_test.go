package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// awaitStopped waits until the run of the coordinator brought the call to its end — the record
// says the call stopped and the slot of the attempt is free —, and returns the record: a
// handed-over call ends under a run of its own, and the test cannot see when.
func awaitStopped(t *testing.T, f *containerFixture, callID int64) store.Call {
	t.Helper()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		call, err := f.store.Call(context.Background(), callID)
		_, slot := f.store.Slot(context.Background(), f.reserved.Attempt.ID)
		if err == nil && call.State == store.CallStopped && errors.Is(slot, store.ErrNotFound) {
			return call
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("вызов %d не остановился за 10 с: %+v, %v, слот: %v", callID, call, err, slot)
		}
	}
}

func TestHandoverReturnsTheCallActiveAndEndsItUnderItsOwnRun(t *testing.T) {
	// The service hands the call over to the executor and gets it back active at once: the
	// container works, the slot stays with the call, no Stop was asked, and the run of the
	// coordinator follows the call. The check of the service leaves the call to that run —
	// Docker is not asked —, and the next call of the attempt gets neither the slot nor the
	// worktree. When the role ends, the run records the report of the executor, stops the
	// container, confirms the stop by its inspection without a check and gives the slot back.
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	report := CallState{ID: 1, State: store.CallStopped, Session: "ses_7f3a", Output: "/var/log/kilo-man/call-1.log"}
	f.executor.session("ses_7f3a")
	f.executor.script(report, true) // the call ends when the test tells the executor

	began := time.Now()
	call, err := Handover{f.calls}.Call(ctx, task, f.command)
	if passed := time.Since(began); passed > 5*time.Second {
		t.Fatalf("Call() шёл %s; want возврат сразу после передачи вызова исполнителю", passed)
	}
	if err != nil || call.State != store.CallActive || call.ID == 0 || call.Session != "" ||
		call.PostedAt.IsZero() || call.PostedAt.Before(call.StartedAt) || !call.ReportedAt.IsZero() ||
		!call.StopCheckedAt.IsZero() {
		t.Fatalf("Call() = %+v, %v; want активный вызов со временем передачи и без отчёта и сверки", call, err)
	}
	if !f.calls.Launched(call.ID) {
		t.Errorf("Launched(%d) = false; want true: вызов передан исполнителю этим процессом", call.ID)
	}
	f.slotHeld()
	if !f.containers.running("kilo-man-call-1") {
		t.Errorf("контейнер вызова не работает после передачи вызова")
	}
	if want := "create kilo-man-call-1|start kilo-man-call-1"; strings.Join(f.containers.asked(), "|") != want {
		t.Errorf("обращения к Docker = %q; want %q: запуск ничего не ждёт и ничего не останавливает",
			f.containers.asked(), want)
	}
	requests := f.executor.started()
	if len(requests) != 1 || requests[0].ID != call.ID || requests[0].Command.Message != f.command.Message {
		t.Errorf("запросы к исполнителю = %+v; want один вызов с сообщением команды", requests)
	}

	// While the role works, the check reports it as still working and touches nothing.
	after, err := f.calls.Recheck(ctx, call)
	if !errors.Is(err, ErrRoleRunning) || after.State != store.CallActive {
		t.Errorf("Recheck() при работающей роли = %+v, %v; want активный вызов с %v", after, err, ErrRoleRunning)
	}
	if len(f.containers.asked()) != 2 || f.executor.stops != 0 {
		t.Errorf("обращения к Docker = %q, Stop() %d; want сверка не тронула ни Docker, ни исполнителя",
			f.containers.asked(), f.executor.stops)
	}
	f.rejects(f.calls, call)

	// Another process of the coordinator knows nothing of the handover: its check asks the
	// executor, finds the role working and leaves the container alone as well.
	restarted := f.reopen()
	if restarted.Launched(call.ID) {
		t.Errorf("Launched(%d) после перезапуска = true; want false: знание живёт в процессе, который передал вызов",
			call.ID)
	}
	if after, err := restarted.Recheck(ctx, call); !errors.Is(err, ErrRoleRunning) || after.State != store.CallActive {
		t.Errorf("Recheck() другого процесса = %+v, %v; want активный вызов с %v", after, err, ErrRoleRunning)
	}
	if f.containers.asked()[len(f.containers.asked())-1] != "start kilo-man-call-1" {
		t.Errorf("сверки тронули Docker: %q", f.containers.asked())
	}

	// The role ended: the run brings the call to its end.
	f.executor.know(1, report, true)
	ended := awaitStopped(t, f, call.ID)
	if ended.Err != "" || ended.Session != "ses_7f3a" || ended.Output != report.Output ||
		ended.ReportedAt.IsZero() || ended.ReportedAt.Before(ended.StartedAt) || !ended.StopCheckedAt.IsZero() {
		t.Errorf("вызов после конца роли = %+v; want отчёт исполнителя целиком и без времени сверки: остановку подтвердил свой запуск",
			ended)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_7f3a" {
		t.Errorf("Session(developer) = %+v, %v; want ses_7f3a из отчёта", saved, err)
	}
	if f.executor.stops != 1 {
		t.Errorf("Stop() вызван %d раз; want 1: остановка в исполнителе идёт всегда", f.executor.stops)
	}
	want := []string{"create kilo-man-call-1", "start kilo-man-call-1", "inspect kilo-man-call-1",
		"kill kilo-man-call-1", "inspect kilo-man-call-1", "remove kilo-man-call-1"}
	if got := f.containers.asked(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("обращения к Docker =\n%s\n; want\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	f.slotFree()
	f.ranByNobody()
	// The call is launched still: a later step of the dispatcher takes its result up as the
	// result of a call the step made. A check of a stopped call changes nothing.
	if !f.calls.Launched(call.ID) {
		t.Errorf("Launched(%d) после конца роли = false; want true", call.ID)
	}
	if again, err := f.calls.Recheck(ctx, call); err != nil || again.State != store.CallStopped {
		t.Errorf("Recheck() остановленного вызова = %+v, %v; want тот же остановленный вызов", again, err)
	}
}

func TestHandoverRepeatsTheCallWithoutSessionWhenTheSavedOneIsUnavailable(t *testing.T) {
	// The first call reports its session, and the task keeps it. The next call continues that
	// session, and the executor cannot: under the handover the run of the coordinator calls the
	// role again without a session, in the former worktree with the same message, as the
	// one-shot run does, and the slot stays with the attempt until the repeat ended.
	f := newContainerFixture(t)
	ctx := context.Background()
	task := f.reserved.Task.ID
	handover := Handover{f.calls}
	const lost = "сессия ses_executor недоступна: kilo run завершился с кодом возврата 1 без подробностей"
	posts := 0
	f.executor.onStart = func() { // runs under the lock of the stand-in
		posts++
		switch posts {
		case 1:
			f.executor.final = CallState{ID: 1, State: store.CallStopped, Session: "ses_executor",
				Output: "/var/log/kilo-man/call-1.log"}
		case 2:
			f.executor.final = CallState{ID: 2, State: store.CallStopped, SessionUnavailable: true, Error: lost}
		default:
			f.executor.final = CallState{ID: 3, State: store.CallStopped, Session: "ses_fresh",
				Output: "/var/log/kilo-man/call-3.log"}
		}
	}
	if first, err := handover.Call(ctx, task, f.command); err != nil || first.State != store.CallActive {
		t.Fatalf("Call() = %+v, %v; want активный вызов", first, err)
	}
	if first := awaitStopped(t, f, 1); first.Err != "" || first.Session != "ses_executor" {
		t.Fatalf("первый вызов = %+v; want остановленный вызов с сессией ses_executor", first)
	}

	rework := f.command
	rework.Message = "Доработка по замечанию"
	second, err := handover.Call(ctx, task, rework)
	if err != nil || second.ID != 2 || second.State != store.CallActive {
		t.Fatalf("Call() при недоступной сессии = %+v, %v; want активный вызов 2", second, err)
	}
	third := awaitStopped(t, f, 3)
	if third.Err != "" || third.Session != "ses_fresh" || !third.StopCheckedAt.IsZero() || third.ReportedAt.IsZero() {
		t.Errorf("повторный вызов = %+v; want остановленный вызов 3 с новой сессией, отчётом исполнителя и без времени сверки",
			third)
	}
	if repeated := awaitStopped(t, f, 2); repeated.Err != lost {
		t.Errorf("вызов в недоступной сессии = %+v; want остановленный вызов с причиной %q", repeated, lost)
	}
	if !f.calls.Launched(2) || !f.calls.Launched(3) {
		t.Errorf("Launched(2), Launched(3) = %t, %t; want оба true: результат обоих вызовов входит в журнал как результат шага",
			f.calls.Launched(2), f.calls.Launched(3))
	}
	requests := f.executor.started()
	if len(requests) != 3 || requests[1].Command.Session != "ses_executor" ||
		requests[2].ID != 3 || requests[2].Command.Session != "" ||
		requests[2].Command.Message != rework.Message || requests[2].Command.Role != RoleDeveloper ||
		requests[2].Mark == requests[1].Mark {
		t.Errorf("запросы к исполнителю = %+v; want продолжение сессии, затем новый вызов без сессии с тем же сообщением",
			requests)
	}
	events := f.containers.asked()
	position := func(event string) int {
		for i, candidate := range events {
			if candidate == event {
				return i
			}
		}
		return -1
	}
	if position("remove kilo-man-call-2") < 0 || position("create kilo-man-call-3") < 0 ||
		position("remove kilo-man-call-2") > position("create kilo-man-call-3") {
		t.Errorf("обращения к Docker = %q; want контейнер вызова 2 убран до контейнера вызова 3", events)
	}
	if saved, err := f.store.Session(ctx, task, RoleDeveloper); err != nil || saved.ID != "ses_fresh" {
		t.Errorf("Session(developer) = %+v, %v; want ses_fresh", saved, err)
	}
	f.slotFree()
	f.ranByNobody()
}

func TestHandoverEndsACallThatCouldNotStartAtOnce(t *testing.T) {
	// A step of the launch fails before the executor took the call: no role can start, and the
	// call ends at once as the one-shot run ends it — stopped, with the cause and the
	// confirmation of the inspection —, and the slot goes back. Nothing is left to take up.
	for _, tc := range []struct {
		name, note string
		lead       func(f *containerFixture)
	}{
		{name: "container not created", note: "контейнер вызова не создан",
			lead: func(f *containerFixture) { f.calls.containers = uncreated{f.containers} }},
		{name: "executor never answers", note: "исполнитель не ответил",
			lead: func(f *containerFixture) {
				f.executor.server.Close()
				f.calls.pace.ready = 100 * time.Millisecond
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContainerFixture(t)
			tc.lead(f)

			call, err := Handover{f.calls}.Call(context.Background(), f.reserved.Task.ID, f.command)
			if err != nil || call.State != store.CallStopped || !strings.Contains(call.Err, tc.note) ||
				!strings.Contains(call.Err, "остановка подтверждена") || call.Session != "" {
				t.Errorf("Call() = %+v, %v; want остановленный вызов с причиной %q", call, err, tc.note)
			}
			if f.calls.Launched(call.ID) {
				t.Errorf("Launched(%d) = true; want false: вызов не дошёл до исполнителя", call.ID)
			}
			f.slotFree()
			f.ranByNobody()
		})
	}
}

func TestHandoverWaitsForTheCallInTheLocalMode(t *testing.T) {
	// Without containers the coordinator itself runs the process of the role and is the one to
	// stop it: the call ends as Call ends it.
	f := newFixture(t, 1)
	call, err := Handover{f.calls}.Call(context.Background(), f.reserved.Task.ID, f.command)
	if err != nil || call.State != store.CallStopped || call.Err != "" || !strings.HasPrefix(call.Session, "ses_") {
		t.Errorf("Call() в локальном режиме = %+v, %v; want остановленный вызов с сессией, как у Calls", call, err)
	}
	if f.calls.Launched(call.ID) {
		t.Errorf("Launched(%d) = true; want false: локальный вызов никто не принимал", call.ID)
	}
}

func TestHandoverRefusesTheCallTheAttemptIsNotReadyFor(t *testing.T) {
	// The preparation is the preparation of Call: a worktree that is not the task's own refuses
	// the call before any slot is taken or any call is recorded.
	f := newContainerFixture(t)
	elsewhere := f.command
	elsewhere.Worktree = f.worktree + "-other"

	call, err := Handover{f.calls}.Call(context.Background(), f.reserved.Task.ID, elsewhere)
	if !errors.Is(err, ErrWorkspaceMismatch) || call.ID != 0 {
		t.Errorf("Call() с чужим worktree = %+v, %v; want %v без вызова", call, err, ErrWorkspaceMismatch)
	}
	if got := f.containers.asked(); len(got) != 0 || len(f.executor.started()) != 0 {
		t.Errorf("обращения к Docker = %q, запросы = %+v; want ни одного", got, f.executor.started())
	}
}
