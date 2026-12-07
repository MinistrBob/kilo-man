package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestInterruptedCallIsJournaledOnceAndItsContinuationIsNotAnIssue(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Доработка"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	if _, err := store.SetStage(ctx, attempt, StageRework, "reviewer: FAIL на aaaa0000", "aaaa0000", 0, ""); err != nil {
		t.Fatalf("SetStage(rework) error = %v", err)
	}
	stopped := func(role, mark string) Call {
		t.Helper()
		call, err := store.StartCall(ctx, attempt, role, mark)
		if err != nil {
			t.Fatalf("StartCall(%s) error = %v", role, err)
		}
		call.State = CallStopped
		if err := store.FinishCall(ctx, call); err != nil {
			t.Fatalf("FinishCall(%s) error = %v", role, err)
		}
		return call
	}
	interrupted := stopped("developer", "mark-1")

	// Прерывание: одна запись в стадии попытки с вызовом, стадия и HEAD прежние.
	const cause = "вызов доработки 1 developer прерван перезапуском: остановка подтверждена"
	entry, err := store.Interrupt(ctx, attempt, interrupted.ID, cause)
	if err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	if entry.ID == 0 || entry.AttemptID != attempt || entry.Stage != StageRework || entry.SHA != "aaaa0000" ||
		entry.CallID != interrupted.ID || entry.Role != "developer" || entry.Reason != cause ||
		entry.Kind != EventInterrupt || entry.CreatedAt.IsZero() {
		t.Errorf("Interrupt() = %+v; want прерывание вызова developer в rework на aaaa0000", entry)
	}
	current, err := store.ActiveAttempt(ctx, reserved.Task.ID)
	if err != nil || current.Stage != StageRework || current.Reason != cause || current.SHA != "aaaa0000" {
		t.Errorf("ActiveAttempt() = %+v, %v; want прежние rework и aaaa0000 с причиной прерывания", current, err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: прерванная доработка выдана", issued, err)
	}
	if pending, err := store.PendingResume(ctx, attempt, StageRework, "developer"); err != nil || pending != interrupted.ID {
		t.Errorf("PendingResume(rework, developer) = %d, %v; want вызов %d", pending, err, interrupted.ID)
	}
	if pending, err := store.PendingResume(ctx, attempt, StageReviewing, "developer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("PendingResume(reviewing, developer) = %d, %v; want %v", pending, err, ErrNotFound)
	}
	// Повторная запись того же прерывания отклоняется и ничего не меняет.
	if again, err := store.Interrupt(ctx, attempt, interrupted.ID, "ещё раз"); !errors.Is(err, ErrInvalid) || again != (Event{}) {
		t.Errorf("повторный Interrupt() = %+v, %v; want пустая запись и %v", again, err, ErrInvalid)
	}
	if events, err := store.Events(ctx, attempt); err != nil || len(events) != 2 || events[1].Kind != EventInterrupt ||
		events[0].Kind != "" {
		t.Errorf("Events() = %+v, %v; want переход и одна запись прерывания", events, err)
	}

	// Продолжение прерванного вызова — не новая выдача.
	continuation := stopped("developer", "mark-2")
	resumed, err := store.Resume(ctx, attempt, "", "доработка 1 продолжена, HEAD PR не изменился", "", continuation.ID, "developer")
	if err != nil {
		t.Fatalf("Resume() error = %v", err)
	}
	if resumed.Kind != EventResume || resumed.Stage != StageRework || resumed.CallID != continuation.ID ||
		resumed.SHA != "aaaa0000" {
		t.Errorf("Resume() = %+v; want продолжение вызова %d в rework на aaaa0000", resumed, continuation.ID)
	}
	if pending, err := store.PendingResume(ctx, attempt, StageRework, "developer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("PendingResume() после продолжения = %d, %v; want %v", pending, err, ErrNotFound)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: продолжение не расходует предел", issued, err)
	}
	if events, err := store.Events(ctx, attempt); err != nil || len(events) != 3 || events[2].Kind != EventResume {
		t.Errorf("Events() = %+v, %v; want три записи, последняя — продолжение", events, err)
	}

	// Следующая доработка считается, как и прежде.
	next := stopped("developer", "mark-3")
	if _, err := store.SetStage(ctx, attempt, StageRework, "выдана доработка 2", "aaaa0000", next.ID, "developer"); err != nil {
		t.Fatalf("SetStage(выдана доработка 2) error = %v", err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 2 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 2", issued, err)
	}
	for _, tc := range []struct {
		name            string
		attempt, callID int64
	}{
		{name: "unknown attempt", attempt: attempt + 99, callID: next.ID},
		{name: "unknown call", attempt: attempt, callID: next.ID + 99},
	} {
		if got, err := store.Interrupt(ctx, tc.attempt, tc.callID, "причина"); !errors.Is(err, ErrNotFound) || got != (Event{}) {
			t.Errorf("Interrupt(%s) = %+v, %v; want пустая запись и %v", tc.name, got, err, ErrNotFound)
		}
	}
	if got, err := store.Resume(ctx, attempt+99, "", "причина", "", next.ID, "developer"); !errors.Is(err, ErrNotFound) || got != (Event{}) {
		t.Errorf("Resume(неизвестная попытка) = %+v, %v; want пустая запись и %v", got, err, ErrNotFound)
	}
	if got, err := store.Interrupt(ctx, 0, next.ID, "причина"); !errors.Is(err, ErrInvalid) || got != (Event{}) {
		t.Errorf("Interrupt(попытка 0) = %+v, %v; want пустая запись и %v", got, err, ErrInvalid)
	}

	// Вызов без записи в журнале находится по записям вызовов, а не по журналу.
	if got, err := store.UnjournaledCall(ctx, attempt, "developer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UnjournaledCall(developer) = %+v, %v; want %v: у каждого вызова есть запись", got, err, ErrNotFound)
	}
	if got, err := store.UnjournaledCall(ctx, attempt, "reviewer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UnjournaledCall(reviewer) = %+v, %v; want %v", got, err, ErrNotFound)
	}
	lost, err := store.StartCall(ctx, attempt, "reviewer", "mark-4")
	if err != nil {
		t.Fatalf("StartCall(reviewer) error = %v", err)
	}
	if got, err := store.UnjournaledCall(ctx, attempt, "reviewer"); err != nil || got.ID != lost.ID {
		t.Errorf("UnjournaledCall(reviewer) = %+v, %v; want вызов %d без записи", got, err, lost.ID)
	}
	if got, err := store.UnjournaledCall(ctx, attempt+99, "reviewer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UnjournaledCall(чужой попытки) = %+v, %v; want %v", got, err, ErrNotFound)
	}
	lost.State = CallStopped
	if err := store.FinishCall(ctx, lost); err != nil {
		t.Fatalf("FinishCall(lost) error = %v", err)
	}
	if got, err := store.UnjournaledCall(ctx, attempt, "reviewer"); err != nil || got.ID != lost.ID {
		t.Errorf("UnjournaledCall(reviewer) после остановки = %+v, %v; want всё ещё вызов %d без записи", got, err, lost.ID)
	}

	// Свободный слот проверяется без резервирования.
	if free, err := store.FreeSlot(ctx, 1); err != nil || free {
		t.Errorf("FreeSlot(1) при занятом слоте = %v, %v; want false", free, err)
	}
	if _, _, _, slots := counts(t, store); slots != 1 {
		t.Errorf("после проверки в базе %d слотов; want 1: проверка ничего не резервирует", slots)
	}
	if err := store.ReleaseSlot(ctx, attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if free, err := store.FreeSlot(ctx, 1); err != nil || !free {
		t.Errorf("FreeSlot(1) после освобождения = %v, %v; want true", free, err)
	}
	if free, err := store.FreeSlot(ctx, 0); !errors.Is(err, ErrInvalid) || free {
		t.Errorf("FreeSlot(0) = %v, %v; want false и %v", free, err, ErrInvalid)
	}
}

func TestToHumanJournalsTheUnconfirmedStopAndItsWait(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Доработка"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	if _, err := store.SetStage(ctx, attempt, StageRework, "reviewer: FAIL на aaaa0000", "aaaa0000", 0, ""); err != nil {
		t.Fatalf("SetStage(rework) error = %v", err)
	}
	call, err := store.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	const cause = "сверка после перезапуска: остановка вызова не подтверждена: контейнер работает"

	// Одна транзакция: стадия до сверки в журнале, затем ожидание человека с тем же вызовом.
	waited, err := store.ToHuman(ctx, attempt, call.ID, cause)
	if err != nil {
		t.Fatalf("ToHuman() error = %v", err)
	}
	if waited.Stage != StageNeedsHuman || waited.Kind != EventInterrupt || waited.CallID != call.ID ||
		waited.Role != "developer" || waited.SHA != "aaaa0000" || waited.Reason != cause || waited.ID == 0 {
		t.Errorf("ToHuman() = %+v; want ожидание человека вида interrupt с вызовом %d", waited, call.ID)
	}
	current, err := store.ActiveAttempt(ctx, reserved.Task.ID)
	if err != nil || current.Stage != StageNeedsHuman || current.Reason != cause || current.SHA != "aaaa0000" {
		t.Errorf("ActiveAttempt() = %+v, %v; want needs-human на aaaa0000 с причиной сверки", current, err)
	}
	events, err := store.Events(ctx, attempt)
	if err != nil || len(events) != 3 || events[1].Stage != StageRework || events[1].Kind != EventInterrupt ||
		events[1].CallID != call.ID || events[1].SHA != "aaaa0000" || events[2].Stage != StageNeedsHuman ||
		events[2].Kind != EventInterrupt || events[2].Reason != cause {
		t.Errorf("Events() = %+v, %v; want прерывание в rework и ожидание человека вида interrupt", events, err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: прерванная доработка выдана", issued, err)
	}
	// Повторная запись того же прерывания отклоняется и ничего не меняет.
	if again, err := store.ToHuman(ctx, attempt, call.ID, "ещё раз"); !errors.Is(err, ErrInvalid) || again != (Event{}) {
		t.Errorf("повторный ToHuman() = %+v, %v; want пустая запись и %v", again, err, ErrInvalid)
	}
	if got, err := store.ToHuman(ctx, attempt+99, call.ID, cause); !errors.Is(err, ErrNotFound) || got != (Event{}) {
		t.Errorf("ToHuman(чужая попытка) = %+v, %v; want пустая запись и %v", got, err, ErrNotFound)
	}

	// Новая причина сверки обновляет ожидание: ещё одна запись needs-human того же вида.
	const fresh = "сверка после перезапуска: остановка вызова не подтверждена: остались процессы"
	note, err := store.Waited(ctx, attempt, call.ID, fresh)
	if err != nil || note.Kind != EventInterrupt || note.Stage != StageNeedsHuman || note.CallID != call.ID {
		t.Errorf("Waited() = %+v, %v; want запись ожидания вида interrupt с вызовом %d", note, err, call.ID)
	}
	if current, err := store.ActiveAttempt(ctx, reserved.Task.ID); err != nil || current.Reason != fresh ||
		current.Stage != StageNeedsHuman {
		t.Errorf("ActiveAttempt() после Waited() = %+v, %v; want needs-human с новой причиной", current, err)
	}
	if events, err := store.Events(ctx, attempt); err != nil || len(events) != 4 {
		t.Errorf("Events() = %d записей, %v; want 4", len(events), err)
	}
}

func TestPendingResumeStaysOnTheHeadOfTheInterruption(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()
	reserved, err := store.Reserve(ctx, issue("R", "I_1", 1, "Доработка"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	first, err := store.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	first.State = CallStopped
	if err := store.FinishCall(ctx, first); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if _, err := store.SetStage(ctx, attempt, StageRework, "reviewer: FAIL на aaaa0000", "aaaa0000", 0, ""); err != nil {
		t.Fatalf("SetStage(rework) error = %v", err)
	}
	if _, err := store.Interrupt(ctx, attempt, first.ID, "доработка прервана"); err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	// Тот же HEAD: продолжение ждёт вызова.
	if pending, err := store.PendingResume(ctx, attempt, StageRework, "developer"); err != nil || pending != first.ID {
		t.Errorf("PendingResume() на прежнем HEAD = %d, %v; want вызов %d", pending, err, first.ID)
	}
	// Прерывание продолжения на том же HEAD: оба вызова — одна доработка.
	second, err := store.StartCall(ctx, attempt, "developer", "mark-2")
	if err != nil {
		t.Fatalf("StartCall(продолжение) error = %v", err)
	}
	second.State = CallStopped
	if err := store.FinishCall(ctx, second); err != nil {
		t.Fatalf("FinishCall(продолжение) error = %v", err)
	}
	if _, err := store.Interrupt(ctx, attempt, second.ID, "продолжение доработки прервано"); err != nil {
		t.Fatalf("Interrupt(продолжение) error = %v", err)
	}
	if pending, err := store.PendingResume(ctx, attempt, StageRework, "developer"); err != nil || pending != second.ID {
		t.Errorf("PendingResume() после прерывания продолжения = %d, %v; want вызов %d", pending, err, second.ID)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 1 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 1: продолжение не выдача", issued, err)
	}
	// Новый цикл на другом HEAD: прерывание на прежнем HEAD ничего не продолжает.
	if _, err := store.SetStage(ctx, attempt, StageWaitingPRCI, "новый цикл: HEAD bbbb0000", "bbbb0000", second.ID, "developer"); err != nil {
		t.Fatalf("SetStage(waiting-pr-ci) error = %v", err)
	}
	if _, err := store.SetStage(ctx, attempt, StageRework, "обязательный CI не прошёл на bbbb0000", "bbbb0000", 0, ""); err != nil {
		t.Fatalf("SetStage(rework на bbbb0000) error = %v", err)
	}
	if pending, err := store.PendingResume(ctx, attempt, StageRework, "developer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("PendingResume() на новом HEAD = %d, %v; want %v", pending, err, ErrNotFound)
	}
	// Доработка на новом HEAD — новая выдача, даже если её прервали.
	third, err := store.StartCall(ctx, attempt, "developer", "mark-3")
	if err != nil {
		t.Fatalf("StartCall(доработка 2) error = %v", err)
	}
	third.State = CallStopped
	if err := store.FinishCall(ctx, third); err != nil {
		t.Fatalf("FinishCall(доработка 2) error = %v", err)
	}
	if _, err := store.SetStage(ctx, attempt, StageRework, "выдана доработка 2", "bbbb0000", third.ID, "developer"); err != nil {
		t.Fatalf("SetStage(выдана доработка 2) error = %v", err)
	}
	if issued, err := store.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || issued != 2 {
		t.Errorf("IssuedCalls(rework, developer) = %d, %v; want 2", issued, err)
	}
	if pending, err := store.PendingResume(ctx, attempt, StageRework, "developer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("PendingResume() после выдачи доработки 2 = %d, %v; want %v", pending, err, ErrNotFound)
	}
}

// formerRecoverySchema is the schema before the kind of the journal entries existed.
const formerRecoverySchema = `CREATE TABLE tasks (
	id         INTEGER PRIMARY KEY,
	repo_id    TEXT NOT NULL,
	issue_id   TEXT NOT NULL,
	number     INTEGER NOT NULL,
	title      TEXT NOT NULL,
	body       TEXT NOT NULL,
	url        TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE (repo_id, issue_id)
);
CREATE TABLE attempts (
	id         INTEGER PRIMARY KEY,
	task_id    INTEGER NOT NULL REFERENCES tasks(id),
	state      TEXT NOT NULL,
	created_at TEXT NOT NULL,
	stage      TEXT NOT NULL DEFAULT '',
	reason     TEXT NOT NULL DEFAULT '',
	sha        TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX attempts_active ON attempts(task_id) WHERE state = 'active';
CREATE TABLE calls (
	id          INTEGER PRIMARY KEY,
	attempt_id  INTEGER NOT NULL REFERENCES attempts(id),
	role        TEXT NOT NULL,
	mark        TEXT NOT NULL,
	state       TEXT NOT NULL,
	session_id  TEXT NOT NULL,
	output      TEXT NOT NULL,
	error       TEXT NOT NULL,
	started_at  TEXT NOT NULL,
	finished_at TEXT NOT NULL
);
CREATE TABLE events (
	id         INTEGER PRIMARY KEY,
	attempt_id INTEGER NOT NULL REFERENCES attempts(id),
	stage      TEXT NOT NULL,
	reason     TEXT NOT NULL,
	sha        TEXT NOT NULL,
	call_id    INTEGER REFERENCES calls(id),
	role       TEXT NOT NULL,
	created_at TEXT NOT NULL
);
`

func TestDatabaseBeforeRecoveryOpensWithJournalKind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	former, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open former database: %v", err)
	}
	stamp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := former.Exec(formerRecoverySchema); err != nil {
		t.Fatalf("create former schema: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO tasks (id, repo_id, issue_id, number, title, body, url, created_at, updated_at)
			VALUES (1, 'R_kgDOB', 'I_kwD', 11, 'Доработка', 'Тело', 'https://github.com/example/tp/issues/11', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO attempts (id, task_id, state, created_at, stage, reason, sha)
			VALUES (1, 1, 'active', '` + stamp + `', 'rework', 'reviewer: FAIL на aaaa0000', 'aaaa0000')`,
		`INSERT INTO calls (id, attempt_id, role, mark, state, session_id, output, error, started_at, finished_at)
			VALUES (1, 1, 'developer', 'mark-1', 'active', '', '', '', '` + stamp + `', '')`,
		`INSERT INTO events (id, attempt_id, stage, reason, sha, call_id, role, created_at)
			VALUES (1, 1, 'rework', 'reviewer: FAIL на aaaa0000', 'aaaa0000', NULL, '', '` + stamp + `')`,
	} {
		if _, err := former.Exec(statement); err != nil {
			t.Fatalf("former %q: %v", statement, err)
		}
	}
	if err := former.Close(); err != nil {
		t.Fatalf("close former database: %v", err)
	}

	// Обновление: база прежней схемы открывается, прежние записи читаются и прерывание записывается.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() прежней базы error = %v", err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	attempt, err := store.ActiveAttempt(ctx, 1)
	if err != nil || attempt.Stage != StageRework || attempt.SHA != "aaaa0000" || attempt.Reason != "reviewer: FAIL на aaaa0000" {
		t.Errorf("ActiveAttempt() после обновления = %+v, %v; want rework на aaaa0000 с прежней причиной", attempt, err)
	}
	events, err := store.Events(ctx, 1)
	if err != nil || len(events) != 1 || events[0].Kind != "" || events[0].Stage != StageRework {
		t.Errorf("Events() после обновления = %+v, %v; want прежняя запись без вида", events, err)
	}
	call, err := store.UnconfirmedCall(ctx, 1)
	if err != nil || call.ID != 1 || call.Role != "developer" || call.State != CallActive {
		t.Errorf("UnconfirmedCall() = %+v, %v; want прежний активный вызов 1", call, err)
	}
	entry, err := store.Interrupt(ctx, 1, 1, "вызов доработки прерван перезапуском")
	if err != nil {
		t.Fatalf("Interrupt() после обновления error = %v", err)
	}
	if entry.Kind != EventInterrupt || entry.Stage != StageRework || entry.CallID != 1 || entry.Role != "developer" {
		t.Errorf("Interrupt() = %+v; want прерывание вызова 1 в rework", entry)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("повторный Open() error = %v", err)
	}
	defer reopened.Close()
	if events, err := reopened.Events(ctx, 1); err != nil || len(events) != 2 || events[1].Kind != EventInterrupt {
		t.Errorf("Events() после повторного открытия = %+v, %v; want прежняя запись и прерывание", events, err)
	}
	if again, err := reopened.Interrupt(ctx, 1, 1, "ещё раз"); !errors.Is(err, ErrInvalid) || again != (Event{}) {
		t.Errorf("повторный Interrupt() после повторного открытия = %+v, %v; want пустая запись и %v",
			again, err, ErrInvalid)
	}
}
