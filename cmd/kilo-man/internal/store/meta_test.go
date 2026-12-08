package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyncMarksKeepTheLastSuccessAndTheFailure(t *testing.T) {
	store, _ := open(t)
	ctx := context.Background()

	// До первой отметки всё пусто: successful сверки ещё не было.
	if got, err := store.Freshness(ctx); err != nil || got != (Freshness{}) {
		t.Errorf("Freshness() пустой базы = %+v, %v; want нулевые отметки", got, err)
	}
	if err := store.CoordinatorStarted(ctx); err != nil {
		t.Fatalf("CoordinatorStarted() error = %v", err)
	}
	if err := store.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() error = %v", err)
	}
	first, err := store.Freshness(ctx)
	if err != nil || first.Started.IsZero() || first.SyncStarted.IsZero() || !first.LastOK.IsZero() {
		t.Errorf("Freshness() во время сверки = %+v, %v; want старт координатора и сверка в ходу", first, err)
	}
	time.Sleep(time.Millisecond)

	// Успех: время последней успешной сверки, сверки в ходу нет, сбоя нет.
	if err := store.SyncSucceeded(ctx); err != nil {
		t.Fatalf("SyncSucceeded() error = %v", err)
	}
	ok, err := store.Freshness(ctx)
	if err != nil || !ok.SyncStarted.IsZero() || ok.LastOK.IsZero() || !ok.FailedAt.IsZero() ||
		ok.Failure != "" || ok.LastOK.Before(first.SyncStarted) {
		t.Errorf("Freshness() после успеха = %+v, %v; want время успеха без сверки в ходу и без сбоя", ok, err)
	}

	// Сбой: причина и время сбоя, прежние сведения и время успеха сохраняются.
	if err := store.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() перед сбоем error = %v", err)
	}
	time.Sleep(time.Millisecond)
	if err := store.SyncFailed(ctx, "GitHub недоступен: статус 503"); err != nil {
		t.Fatalf("SyncFailed() error = %v", err)
	}
	failed, err := store.Freshness(ctx)
	if err != nil || !failed.SyncStarted.IsZero() || failed.FailedAt.IsZero() ||
		failed.Failure != "GitHub недоступен: статус 503" || !failed.LastOK.Equal(ok.LastOK) ||
		failed.FailedAt.Before(ok.LastOK) {
		t.Errorf("Freshness() после сбоя = %+v, %v; want отметка сбоя с причиной и прежнее время успеха", failed, err)
	}

	// Следующий успех снимает отметку сбоя.
	if err := store.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() после сбоя error = %v", err)
	}
	if err := store.SyncSucceeded(ctx); err != nil {
		t.Fatalf("SyncSucceeded() после сбоя error = %v", err)
	}
	again, err := store.Freshness(ctx)
	if err != nil || !again.FailedAt.IsZero() || again.Failure != "" || again.LastOK.Before(ok.LastOK) ||
		!again.Started.Equal(first.Started) {
		t.Errorf("Freshness() после второго успеха = %+v, %v; want без сбоя, время успеха позднее, старт прежний", again, err)
	}

	// Старт нового процесса координатора: сверка в ходу прежнего процесса закончена.
	if err := store.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() перед перезапуском error = %v", err)
	}
	time.Sleep(time.Millisecond)
	if err := store.CoordinatorStarted(ctx); err != nil {
		t.Fatalf("CoordinatorStarted() повторно error = %v", err)
	}
	restarted, err := store.Freshness(ctx)
	if err != nil || !restarted.SyncStarted.IsZero() || restarted.Started.Before(again.Started) ||
		!restarted.LastOK.Equal(again.LastOK) {
		t.Errorf("Freshness() после перезапуска = %+v, %v; want новый старт без сверки в ходу и прежнее время успеха", restarted, err)
	}
}

// formerMetaSchema is the schema before the table of the marks existed.
const formerMetaSchema = `CREATE TABLE tasks (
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
`

func TestDatabaseBeforeMetaOpensAndReadOnlyNeverWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	former, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open former database: %v", err)
	}
	if _, err := former.Exec(formerMetaSchema); err != nil {
		t.Fatalf("create former schema: %v", err)
	}
	stamp := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := former.Exec(`INSERT INTO tasks (id, repo_id, issue_id, number, title, body, url, created_at, updated_at)
		VALUES (1, 'R', 'I_1', 15, 'Панель', 'Тело', 'https://github.com/example/tp/issues/15', '` + stamp + `', '` + stamp + `')`); err != nil {
		t.Fatalf("former task: %v", err)
	}
	if err := former.Close(); err != nil {
		t.Fatalf("close former database: %v", err)
	}

	// Панель открывает прежнюю базу чтением: задачи читаются, отметок нет, запись отвергается.
	readonly, err := OpenReadonly(path)
	if err != nil {
		t.Fatalf("OpenReadonly() прежней базы error = %v", err)
	}
	ctx := context.Background()
	tasks, err := readonly.Tasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].Number != 15 || tasks[0].Title != "Панель" {
		t.Errorf("Tasks() = %+v, %v; want прежняя задача", tasks, err)
	}
	if got, err := readonly.Freshness(ctx); err != nil || got != (Freshness{}) {
		t.Errorf("Freshness() прежней схемы = %+v, %v; want нулевые отметки без ошибки", got, err)
	}
	if _, err := readonly.SaveTask(ctx, issue("R", "I_2", 16, "Вторая")); err == nil ||
		!strings.Contains(err.Error(), "readonly") {
		t.Errorf("SaveTask() в соединении чтения error = %v; want отказ записи", err)
	}
	if err := readonly.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Координатор открывает ту же базу: таблица отметок добавляется и работает.
	coordinator, err := Open(path)
	if err != nil {
		t.Fatalf("Open() прежней базы error = %v", err)
	}
	t.Cleanup(func() { coordinator.Close() })
	if err := coordinator.SyncSucceeded(ctx); err != nil {
		t.Fatalf("SyncSucceeded() после обновления error = %v", err)
	}
	if got, err := coordinator.Freshness(ctx); err != nil || got.LastOK.IsZero() {
		t.Errorf("Freshness() после обновления = %+v, %v; want время успешной сверки", got, err)
	}

	// Файл чтения создаётся при записи координатора и читается соединением чтения при живом
	// писателе; несуществующий файл соединением чтения не создаётся.
	live, err := OpenReadonly(path)
	if err != nil {
		t.Fatalf("OpenReadonly() при живом писателе error = %v", err)
	}
	defer live.Close()
	if got, err := live.Freshness(ctx); err != nil || got.LastOK.IsZero() {
		t.Errorf("Freshness() при живом писателе = %+v, %v; want время успешной сверки", got, err)
	}
	if err := live.SyncStarted(ctx); err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Errorf("SyncStarted() в соединении чтения error = %v; want отказ записи", err)
	}
	absent := filepath.Join(t.TempDir(), "absent", "km.sqlite")
	if got, err := OpenReadonly(absent); err == nil {
		got.Close()
		t.Errorf("OpenReadonly() без файла = %+v; want ошибка", got)
	}
	if _, err := OpenReadonly(""); err == nil {
		t.Errorf("OpenReadonly(\"\") = nil; want ошибка")
	}
}
