package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// TestRefuseAnswerKeepsTheCauseWithTheOpenNotice covers the cause of the answer that was not
// taken: it is stored with the open notice and read with it, survives the reopening of the
// database, and an empty cause clears it. A closed notice stands as it is, an identifier that is
// no identifier is ErrInvalid and a notice that is gone is ErrNotFound.
func TestRefuseAnswerKeepsTheCauseWithTheOpenNotice(t *testing.T) {
	st, path := open(t)
	wait := Notice{RepoID: "R_kgDOB", Kind: "exception", Object: "issue #12", Version: commitB,
		Reason: "исчерпан предел повторов ревью: 3 из 3", Question: "Продолжить работу или прекратить?",
		Options: []Option{{Action: "approve", Title: "Продолжить"}, {Action: "reject", Title: "Прекратить"}}, Number: 12,
		Discussion: "https://github.com/example/tp/issues/12", PolicyVersion: "policy-1"}
	ctx := context.Background()
	opened, _, err := st.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	const cause = "комментарий https://github.com/example/tp/pull/8#issuecomment-4: написан во время вызова 5 роли reviewer"
	if err := st.RefuseAnswer(ctx, opened.ID, cause); err != nil {
		t.Fatalf("RefuseAnswer() error = %v", err)
	}
	stored, err := st.Notice(ctx, opened.ID)
	if err != nil || stored.Refusal != cause || stored.State != NoticeOpen || stored.UpdatedAt.Before(stored.CreatedAt) {
		t.Fatalf("Notice() = отказ %q, состояние %q, %v; want открытое обращение с причиной отказа", stored.Refusal,
			stored.State, err)
	}
	// Перезапуск: причина переживает открытие базы.
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	t.Cleanup(func() { again.Close() })
	st = again
	if stored, err = st.Notice(ctx, opened.ID); err != nil || stored.Refusal != cause {
		t.Errorf("Notice() после перезапуска: отказ %q, %v; want причина сохранена", stored.Refusal, err)
	}
	// В обсуждении больше нет строки ответа: причина сброшена.
	if err := st.RefuseAnswer(ctx, opened.ID, ""); err != nil {
		t.Fatalf("RefuseAnswer(\"\") error = %v", err)
	}
	if stored, _ = st.Notice(ctx, opened.ID); stored.Refusal != "" {
		t.Errorf("Notice().Refusal после сброса = %q; want пусто", stored.Refusal)
	}
	if err := st.RefuseAnswer(ctx, 0, cause); !errors.Is(err, ErrInvalid) {
		t.Errorf("RefuseAnswer(0) error = %v; want %v", err, ErrInvalid)
	}
	if err := st.RefuseAnswer(ctx, opened.ID+99, cause); !errors.Is(err, ErrNotFound) {
		t.Errorf("RefuseAnswer(%d) error = %v; want %v", opened.ID+99, err, ErrNotFound)
	}
	// Закрытое обращение причина не меняет: решение принято, показывать нечего.
	if _, err := st.ResolveNotice(ctx, opened.ID, Answer{Action: "approve", Author: "MinistrBob", CommentID: "IC_1",
		CommentURL: "https://github.com/example/tp/pull/8#issuecomment-1", At: answerAt}); err != nil {
		t.Fatalf("ResolveNotice() error = %v", err)
	}
	if err := st.RefuseAnswer(ctx, opened.ID, cause); err != nil {
		t.Errorf("RefuseAnswer() решённого error = %v; want nil", err)
	}
	if stored, _ = st.Notice(ctx, opened.ID); stored.Refusal != "" || stored.State != NoticeResolved {
		t.Errorf("Notice() решённого = %+v; want решённое без причины отказа", stored)
	}
}

// TestTheVersionOfTheColumnThatIsAlreadyThereIsOnlyRecorded covers the migration that adds a
// column: a database may carry the column without the record of the version — a test of the
// former schema drops the records and keeps the tables —, and the opening then only records the
// version instead of refusing with a duplicate column.
func TestTheVersionOfTheColumnThatIsAlreadyThereIsOnlyRecorded(t *testing.T) {
	st, path := open(t)
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open the database without the records: %v", err)
	}
	if _, err := raw.Exec(`DROP TABLE schema_migrations`); err != nil {
		t.Fatalf("drop schema_migrations: %v", err)
	}
	raw.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы без записей версий error = %v; want миграции применены повторно без отказа", err)
	}
	t.Cleanup(func() { again.Close() })
	if applied, err := again.Migrations(context.Background()); err != nil || len(applied) != 6 {
		t.Errorf("Migrations() = %+v, %v; want шесть записанных версий", applied, err)
	}
}

// TestUpdateOfTheM1DatabaseGetsTheRefusal covers migration 5: the copy of the database of M1
// gets the column of the cause of the answer that was not taken, and the cause survives the
// next opening.
func TestUpdateOfTheM1DatabaseGetsTheRefusal(t *testing.T) {
	path := copyOfTheM1Database(t)
	ctx := context.Background()
	updated, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы M1 error = %v", err)
	}
	wait := Notice{RepoID: "R_kgDOB", Kind: "pr", Object: "PR #8", Version: commitB, Reason: "мерж ждёт решения",
		Question: "Выполнить мерж?", Options: []Option{{Action: "approve", Title: "Выполнить мерж"}}, Number: 8,
		Discussion: "https://github.com/example/tp/pull/8", PolicyVersion: "policy-1"}
	opened, _, err := updated.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() после обновления error = %v", err)
	}
	if err := updated.RefuseAnswer(ctx, opened.ID, "комментарий: автор не владелец ТП"); err != nil {
		t.Fatalf("RefuseAnswer() после обновления error = %v", err)
	}
	if err := updated.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	last, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	t.Cleanup(func() { last.Close() })
	if stored, err := last.Notice(ctx, opened.ID); err != nil || stored.Refusal != "комментарий: автор не владелец ТП" {
		t.Errorf("Notice() после повторного открытия = отказ %q, %v; want причина сохранена", stored.Refusal, err)
	}
	if applied, err := last.Migrations(ctx); err != nil || len(applied) != 6 || applied[4].Version != 5 || applied[5].Version != 6 {
		t.Errorf("Migrations() = %+v, %v; want версии 1, 2, 3, 4, 5 и 6", applied, err)
	}
	live, err := OpenReadonly(path)
	if err != nil {
		t.Errorf("OpenReadonly() после обновления error = %v; want база читается", err)
	} else {
		live.Close()
	}
}
