package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// retryAt is the moment the next repeat of the tests of the count is due.
var retryAt = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)

// reservedAttempt reserves a task in the store and returns the identifier of its attempt.
func reservedAttempt(t *testing.T, st *Store) int64 {
	t.Helper()
	reserved, err := st.Reserve(context.Background(), issue("R_kgDOB", "I_12", 12, "Задача с временным сбоем"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	return reserved.Attempt.ID
}

// TestRetryKeepsTheCountAndTheTermOverTheReopening covers the count of the repeats of a failed
// action: the count, the limit, the term of the next repeat and the cause are stored, the next
// count replaces the former one, and everything survives the reopening of the database — the
// coordinator that stopped counts on where it stood. A success drops the count, and the next
// failure starts anew.
func TestRetryKeepsTheCountAndTheTermOverTheReopening(t *testing.T) {
	st, path := open(t)
	attempt := reservedAttempt(t, st)
	ctx := context.Background()
	if _, err := st.Retry(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Retry() без сбоев error = %v; want %v", err, ErrNotFound)
	}
	first := Retry{AttemptID: attempt, Spent: 1, Repeats: 3, DueAt: retryAt, Cause: "CI 7f3e: GitHub недоступен: статус 502"}
	if err := st.SaveRetry(ctx, first); err != nil {
		t.Fatalf("SaveRetry() error = %v", err)
	}
	if got, err := st.Retry(ctx, attempt); err != nil || got.AttemptID != attempt || got.Spent != 1 || got.Repeats != 3 ||
		!got.DueAt.Equal(retryAt) || got.Cause != first.Cause || got.UpdatedAt.IsZero() {
		t.Fatalf("Retry() = %+v, %v; want счёт 1 из 3 со сроком %s", got, err, retryAt)
	}
	second := Retry{AttemptID: attempt, Spent: 2, Repeats: 3, DueAt: retryAt.Add(time.Minute),
		Cause: "CI 7f3e: GitHub недоступен: статус 503"}
	if err := st.SaveRetry(ctx, second); err != nil {
		t.Fatalf("SaveRetry() повторно error = %v", err)
	}
	var rows int
	if err := st.db.QueryRow(`SELECT count(*) FROM retries`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("записей о повторе %d, %v; want 1: попытка держит один счёт", rows, err)
	}

	// Перезапуск КМ: база открыта заново — счёт и срок стоят, и новая запись их продолжает.
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	t.Cleanup(func() { again.Close() })
	st = again
	if got, err := st.Retry(ctx, attempt); err != nil || !reflect.DeepEqual(countOf(got), countOf(second)) {
		t.Errorf("Retry() после перезапуска = %+v, %v; want %+v", got, err, second)
	}
	third := Retry{AttemptID: attempt, Spent: 3, Repeats: 3, DueAt: retryAt.Add(2 * time.Minute), Cause: second.Cause}
	if err := st.SaveRetry(ctx, third); err != nil {
		t.Fatalf("SaveRetry() третьим error = %v", err)
	}
	if got, err := st.Retry(ctx, attempt); err != nil || got.Spent != 3 || got.Repeats != 3 || !got.DueAt.Equal(third.DueAt) {
		t.Errorf("Retry() после третьего сбоя = %+v, %v; want счёт 3 из 3: повторов не осталось", got, err)
	}

	// Действие удалось: счёт сброшен, следующий сбой считает заново.
	if err := st.ClearRetry(ctx, attempt); err != nil {
		t.Fatalf("ClearRetry() error = %v", err)
	}
	if _, err := st.Retry(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Errorf("Retry() после успеха error = %v; want %v", err, ErrNotFound)
	}
	if err := st.ClearRetry(ctx, attempt); err != nil {
		t.Errorf("ClearRetry() без счёта error = %v; want nil: нечего сбрасывать", err)
	}
}

// countOf returns the count of the repeat without the time of its record, for a comparison.
func countOf(r Retry) Retry {
	r.UpdatedAt = time.Time{}
	return r
}

// TestRetryRefusesWhatIsNotIdentified covers the record that names nothing: no attempt, a count
// above the limit, no limit, no term, no cause, and an attempt that does not exist.
func TestRetryRefusesWhatIsNotIdentified(t *testing.T) {
	st, _ := open(t)
	attempt := reservedAttempt(t, st)
	ctx := context.Background()
	for name, r := range map[string]Retry{
		"no attempt":        {Spent: 1, Repeats: 3, DueAt: retryAt, Cause: "сбой"},
		"count over limit":  {AttemptID: attempt, Spent: 4, Repeats: 3, DueAt: retryAt, Cause: "сбой"},
		"negative count":    {AttemptID: attempt, Spent: -1, Repeats: 3, DueAt: retryAt, Cause: "сбой"},
		"no limit":          {AttemptID: attempt, Spent: 1, DueAt: retryAt, Cause: "сбой"},
		"no term":           {AttemptID: attempt, Spent: 1, Repeats: 3, Cause: "сбой"},
		"no cause":          {AttemptID: attempt, Spent: 1, Repeats: 3, DueAt: retryAt},
		"attempt not there": {AttemptID: attempt + 99, Spent: 1, Repeats: 3, DueAt: retryAt, Cause: "сбой"},
	} {
		if err := st.SaveRetry(ctx, r); name == "attempt not there" {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("SaveRetry(%s) error = %v; want %v", name, err, ErrNotFound)
			}
		} else if !errors.Is(err, ErrInvalid) {
			t.Errorf("SaveRetry(%s) error = %v; want %v", name, err, ErrInvalid)
		}
	}
	var rows int
	if err := st.db.QueryRow(`SELECT count(*) FROM retries`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("записей о повторе %d, %v; want 0: отказ ничего не хранит", rows, err)
	}
}

// TestUpdateOfTheM1DatabaseGetsTheRetries covers the migration of the count of the repeats: the
// copy of the database of M1 gets the table by version 4, and a count survives the next opening.
func TestUpdateOfTheM1DatabaseGetsTheRetries(t *testing.T) {
	path := copyOfTheM1Database(t)
	ctx := context.Background()
	updated, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы M1 error = %v", err)
	}
	count := Retry{AttemptID: 2, Spent: 1, Repeats: 3, DueAt: retryAt, Cause: "CI cccc: GitHub недоступен"}
	if err := updated.SaveRetry(ctx, count); err != nil {
		t.Fatalf("SaveRetry() после обновления error = %v", err)
	}
	if err := updated.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	last, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	t.Cleanup(func() { last.Close() })
	if got, err := last.Retry(ctx, 2); err != nil || !reflect.DeepEqual(countOf(got), countOf(count)) {
		t.Errorf("Retry() после повторного открытия = %+v, %v; want %+v", got, err, count)
	}
	if applied, err := last.Migrations(ctx); err != nil || len(applied) != 6 || applied[3].Version != 4 {
		t.Errorf("Migrations() = %+v, %v; want версии 1, 2, 3, 4, 5 и 6", applied, err)
	}
	live, err := OpenReadonly(path)
	if err != nil {
		t.Errorf("OpenReadonly() после обновления error = %v; want база читается", err)
	} else {
		live.Close()
	}
}

// TestDecidedReturnsTheAttemptWithAGrantOnce covers the entry about the decision of the owner:
// it moves the attempt to the stage the decision returns it to, names no call and lets the step
// of the stage past the limit once — while it is the last entry. A later entry takes the grant
// back, the entry spends no repeat of a role, and an attempt without a journal has no grant.
func TestDecidedReturnsTheAttemptWithAGrantOnce(t *testing.T) {
	st, _ := open(t)
	attempt := reservedAttempt(t, st)
	ctx := context.Background()
	if _, err := st.Granted(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Granted() без журнала error = %v; want %v", err, ErrNotFound)
	}
	event, err := st.Decided(ctx, attempt, StageRework, "решение владельца: продолжить", commitB)
	if err != nil {
		t.Fatalf("Decided() error = %v", err)
	}
	if event.Stage != StageRework || event.Reason != "решение владельца: продолжить" || event.SHA != commitB ||
		event.CallID != 0 || event.Role != "" || event.Kind != EventDecision || event.AttemptID != attempt {
		t.Fatalf("Decided() = %+v; want запись о решении без вызова", event)
	}
	got, err := st.ActiveAttempt(ctx, 1)
	if err != nil || got.Stage != StageRework || got.Reason != event.Reason || got.SHA != commitB {
		t.Fatalf("ActiveAttempt() = %+v, %v; want попытка в доработке на %s с причиной решения", got, err, commitB)
	}
	if granted, err := st.Granted(ctx, attempt); err != nil || !granted {
		t.Fatalf("Granted() после решения = %t, %v; want true: один шаг сверх предела", granted, err)
	}
	if spent, err := st.IssuedCalls(ctx, attempt, StageRework, "developer"); err != nil || spent != 0 {
		t.Errorf("IssuedCalls(rework) = %d, %v; want 0: решение — не выдача роли", spent, err)
	}
	call, err := st.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	call.State = CallStopped
	if err := st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if _, err := st.SetStage(ctx, attempt, StageRework, "выдана доработка 4", commitB, call.ID, "developer"); err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	if granted, err := st.Granted(ctx, attempt); err != nil || granted {
		t.Errorf("Granted() после следующей записи = %t, %v; want false: разрешение потрачено", granted, err)
	}
	if _, err := st.Decided(ctx, attempt+99, StageRework, "решение", commitB); !errors.Is(err, ErrNotFound) {
		t.Errorf("Decided() неизвестной попытки error = %v; want %v", err, ErrNotFound)
	}
}

// TestWithdrawNoticeClosesTheOpenNoticeWithoutADecision covers the notice whose wait ended
// another way: it is closed without a decision, nothing is open for its object any more, and a
// repeated withdrawal — or one of a resolved notice — changes nothing.
func TestWithdrawNoticeClosesTheOpenNoticeWithoutADecision(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	opened, created, err := st.WaitForDecision(ctx, wait)
	if err != nil || !created {
		t.Fatalf("WaitForDecision() = %+v, %t, %v; want сохранённое обращение", opened, created, err)
	}
	if err := st.WithdrawNotice(ctx, opened.ID); err != nil {
		t.Fatalf("WithdrawNotice() error = %v", err)
	}
	if got, err := st.Notice(ctx, opened.ID); err != nil || got.State != NoticeWithdrawn || got.ID != opened.ID ||
		!got.UpdatedAt.After(got.CreatedAt) {
		t.Errorf("Notice() после отзыва = %+v, %v; want отозванное обращение", got, err)
	}
	if _, err := st.OpenNotice(ctx, "R_kgDOB", "pr", "PR #8"); !errors.Is(err, ErrNotFound) {
		t.Errorf("OpenNotice() после отзыва error = %v; want %v: объект ни от кого не ждёт решения", err, ErrNotFound)
	}
	if _, err := st.Decision(ctx, opened.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Decision() отозванного обращения error = %v; want %v", err, ErrNotFound)
	}
	if err := st.WithdrawNotice(ctx, opened.ID); err != nil {
		t.Errorf("WithdrawNotice() повторно error = %v; want nil", err)
	}
	if err := st.WithdrawNotice(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("WithdrawNotice(999) error = %v; want %v", err, ErrNotFound)
	}
	if err := st.WithdrawNotice(ctx, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("WithdrawNotice(0) error = %v; want %v", err, ErrInvalid)
	}
	// Решённое обращение отзыв не трогает: его решение стоит.
	next, other := noticeOf(t, commitB)
	opened, _, err = other.WaitForDecision(ctx, next)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	if _, err := other.ResolveNotice(ctx, opened.ID, Answer{Action: "approve", Author: "MinistrBob", CommentID: "IC_1",
		CommentURL: "https://github.com/example/tp/pull/8#issuecomment-1", At: answerAt}); err != nil {
		t.Fatalf("ResolveNotice() error = %v", err)
	}
	if err := other.WithdrawNotice(ctx, opened.ID); err != nil {
		t.Errorf("WithdrawNotice() решённого error = %v; want nil", err)
	}
	if got, _ := other.Notice(ctx, opened.ID); got.State != NoticeResolved {
		t.Errorf("Notice() после отзыва решённого = %+v; want решённое", got)
	}
}

// TestAllCallsListsTheCallsOfEveryAttempt covers the list the exclusion of the comments of the
// roles reads: every call of every attempt, oldest first, and an empty list before any call.
func TestAllCallsListsTheCallsOfEveryAttempt(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	calls, err := st.AllCalls(ctx)
	if err != nil || len(calls) != 0 {
		t.Fatalf("AllCalls() без вызовов = %+v, %v; want пустой список", calls, err)
	}
	var ids []int64
	for i, number := range []int{12, 13} {
		reserved, err := st.Reserve(ctx, issue("R_kgDOB", fmt.Sprintf("I_%d", number), number, "Задача"), 2)
		if err != nil {
			t.Fatalf("Reserve(%d) error = %v", number, err)
		}
		call, err := st.StartCall(ctx, reserved.Attempt.ID, "developer", fmt.Sprintf("mark-%d", i))
		if err != nil {
			t.Fatalf("StartCall(%d) error = %v", number, err)
		}
		ids = append(ids, call.ID)
	}
	calls, err = st.AllCalls(ctx)
	if err != nil || len(calls) != 2 || calls[0].ID != ids[0] || calls[1].ID != ids[1] || calls[0].State != CallActive {
		t.Errorf("AllCalls() = %+v, %v; want вызовы %+v по порядку", calls, err, ids)
	}
}
