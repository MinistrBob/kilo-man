package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestClosureKeepsTheResultTheRequestAndTheConfirmingEvent covers the record of the closing of
// the issue of an attempt (migration 6): it appears when the result is confirmed and keeps the
// commit of the merge and the moment of the result; the request of the coordinator is written
// once; the event that confirmed the closing is kept with its time and its author, a repeat of
// the same event changes nothing; a result confirmed anew starts the closing over. Everything
// survives the reopening of the database.
func TestClosureKeepsTheResultTheRequestAndTheConfirmingEvent(t *testing.T) {
	st, path := open(t)
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, issue("R", "I_64", 64, "Закрытие issue"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt := reserved.Attempt.ID
	if _, err := st.Closure(ctx, attempt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Closure() до подтверждения результата error = %v; want %v", err, ErrNotFound)
	}
	if err := st.ClosingAsked(ctx, attempt, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("ClosingAsked() до подтверждения результата error = %v; want %v", err, ErrNotFound)
	}
	result := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	if err := st.ResultConfirmed(ctx, attempt, "", result); !errors.Is(err, ErrInvalid) {
		t.Errorf("ResultConfirmed() без коммита мержа error = %v; want %v", err, ErrInvalid)
	}
	if err := st.ResultConfirmed(ctx, attempt, mergedAs, result); err != nil {
		t.Fatalf("ResultConfirmed() error = %v", err)
	}
	kept, err := st.Closure(ctx, attempt)
	if err != nil || kept.AttemptID != attempt || kept.MergeSHA != mergedAs || !kept.ResultAt.Equal(result) ||
		!kept.AskedAt.IsZero() || kept.EventID != "" || !kept.ClosedAt.IsZero() || kept.ClosedBy != "" {
		t.Fatalf("Closure() после результата = %+v, %v; want коммит %s, время результата %s и закрытие не начато",
			kept, err, mergedAs, result)
	}
	if other, err := st.Closure(ctx, attempt+99); !errors.Is(err, ErrNotFound) {
		t.Errorf("Closure() попытки без записи = %+v, %v; want %v", other, err, ErrNotFound)
	}
	if err := st.ResultConfirmed(ctx, attempt+99, mergedAs, result); err == nil {
		t.Errorf("ResultConfirmed() неизвестной попытки error = nil; want отказ: попытки нет")
	}

	// Запрос КМ пишется один раз: повтор с другим временем оставляет первое.
	asked := result.Add(time.Minute)
	if err := st.ClosingAsked(ctx, attempt, asked); err != nil {
		t.Fatalf("ClosingAsked() error = %v", err)
	}
	if err := st.ClosingAsked(ctx, attempt, asked.Add(time.Hour)); err != nil {
		t.Fatalf("ClosingAsked() повторно error = %v", err)
	}
	// Событие закрытия: то же событие повторно ничего не меняет, другое заменяет его.
	closed := asked.Add(time.Minute)
	if err := st.ClosingConfirmed(ctx, attempt, "CE_1", closed, "kilo-man"); err != nil {
		t.Fatalf("ClosingConfirmed() error = %v", err)
	}
	if err := st.ClosingConfirmed(ctx, attempt, "CE_1", closed.Add(time.Second), "somebody"); err != nil {
		t.Fatalf("ClosingConfirmed() тем же событием error = %v", err)
	}
	if got, err := st.Closure(ctx, attempt); err != nil || got.EventID != "CE_1" || !got.ClosedAt.Equal(closed) ||
		got.ClosedBy != "kilo-man" || !got.AskedAt.Equal(asked) {
		t.Errorf("Closure() после события = %+v, %v; want событие CE_1 в %s от kilo-man и запрос в %s",
			got, err, closed, asked)
	}
	if err := st.ClosingConfirmed(ctx, attempt, "", closed, "kilo-man"); !errors.Is(err, ErrInvalid) {
		t.Errorf("ClosingConfirmed() без события error = %v; want %v", err, ErrInvalid)
	}
	if err := st.ClosingConfirmed(ctx, attempt+99, "CE_9", closed, "kilo-man"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ClosingConfirmed() попытки без записи error = %v; want %v", err, ErrNotFound)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	t.Cleanup(func() { reopened.Close() })
	if got, err := reopened.Closure(ctx, attempt); err != nil || got.EventID != "CE_1" || !got.ClosedAt.Equal(closed) ||
		got.ClosedBy != "kilo-man" || !got.AskedAt.Equal(asked) || got.MergeSHA != mergedAs || !got.ResultAt.Equal(result) {
		t.Errorf("Closure() после перезапуска = %+v, %v; want та же запись", got, err)
	}

	// Результат подтверждён заново: закрытие начинается заново — прежний запрос и прежнее событие
	// принадлежат прежнему результату.
	anew := closed.Add(time.Hour)
	if err := reopened.ResultConfirmed(ctx, attempt, mergedAs, anew); err != nil {
		t.Fatalf("ResultConfirmed() повторно error = %v", err)
	}
	if got, err := reopened.Closure(ctx, attempt); err != nil || !got.ResultAt.Equal(anew) || !got.AskedAt.IsZero() ||
		got.EventID != "" || !got.ClosedAt.IsZero() || got.ClosedBy != "" {
		t.Errorf("Closure() после нового результата = %+v, %v; want время результата %s и закрытие не начато", got, err, anew)
	}
}
