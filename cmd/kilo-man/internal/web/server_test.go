package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// owner is the name of the owner and password the content of the file with the password.
const (
	owner    = "owner"
	password = "secret-пароль"
)

// secrets are what must not reach the browser as is: the full output of a call, its session,
// its mark, the password of the owner and any markup that would become a tag. The failure text
// of a call is no secret: the dispatcher names it in the reason of the wait for the human.
var secrets = []string{"/var/log/kilo-man/call-1.log", "ses_secret_1", "mark-1", "mark-2",
	password, "<script"}

// refresh is the tag that reloads a page; the group holds the seconds.
var refresh = regexp.MustCompile(`<meta http-equiv="refresh" content="(\d+)">`)

// panelFixture returns the handler over the fixed database read through the source, with a
// sync in progress after one successful sync: the panel shows both marks at once. The second
// value is the path of the database.
func panelFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	st, path := fixedStore(t)
	ctx := context.Background()
	for _, mark := range []func(context.Context) error{st.CoordinatorStarted, st.SyncSucceeded, st.SyncStarted} {
		if err := mark(ctx); err != nil {
			t.Fatalf("отметка сверки error = %v", err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	return Handler(readerOf(path), auth), path
}

// stripColumns brings the database back to the former schema: without the columns the
// migration adds, without the index that needs one of them and without the table of the marks.
func stripColumns(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	for _, statement := range []string{
		`DROP INDEX IF EXISTS events_interrupt`,
		`DROP TABLE meta`,
		`ALTER TABLE events DROP COLUMN kind`,
		`ALTER TABLE pull_requests DROP COLUMN base_sha`,
		`ALTER TABLE attempts DROP COLUMN merge_sha`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// get performs the request against the handler, with the credentials when they are given.
func get(handler http.Handler, target string, credentials ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if len(credentials) == 2 {
		request.SetBasicAuth(credentials[0], credentials[1])
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// assertNoSecrets fails when the body carries what stays in the service storages.
func assertNoSecrets(t *testing.T, body string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Errorf("страница содержит %q", secret)
		}
	}
}

func TestEveryRouteAsksForTheCredentials(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, target := range []string{"/", "/tasks/1", "/state.json", "/tasks/1/state.json", "/assets/panel.css"} {
		anonymous := get(handler, target)
		if anonymous.Code != http.StatusUnauthorized ||
			!strings.Contains(anonymous.Header().Get("WWW-Authenticate"), `Basic realm="kilo-man"`) ||
			strings.Contains(anonymous.Body.String(), "Задача") {
			t.Errorf("GET %s без входа = %d, %q; want 401 с запросом входа и без содержимого",
				target, anonymous.Code, anonymous.Body.String())
		}
		for _, wrong := range [][2]string{{owner, "wrong"}, {"intruder", password}, {"", ""}} {
			if got := get(handler, target, wrong[0], wrong[1]); got.Code != http.StatusUnauthorized {
				t.Errorf("GET %s с %q = %d; want 401", target, wrong, got.Code)
			}
		}
		if got := get(handler, target, owner, password); got.Code != http.StatusOK {
			t.Errorf("GET %s с учётными данными = %d, %q; want 200", target, got.Code, got.Body.String())
		}
	}
}

func TestListPageShowsTheOverviewAndReloadsItself(t *testing.T) {
	handler, _ := panelFixture(t)
	got := get(handler, "/", owner, password)
	body := got.Body.String()
	if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET / = %d, %q; want 200 text/html", got.Code, got.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		"Идёт сверка с GitHub", "Последняя успешная сверка с GitHub",
		"Сведения GitHub могут быть устаревшими: стадия и SHA — последние известные.",
		"Активная веха: <strong>M1</strong>", "занято 2 из 3, свободно 1",
		"Текущие запуски", "reviewer", "#15 Задача 15 &lt;script&gt;alert(1)&lt;/script&gt;",
		"Ожидание CI в PR", "Ожидание CI в целевой ветке", `<a href="https://github.com/example/tp/pull/35" target="_blank" rel="noopener noreferrer">#35</a>`,
		"#18 Подключена, но не выдана", `href="/?milestone=M1"`, `href="/?stage=target-ci"`, `href="/?stage=queue"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("список не содержит %q:\n%s", want, body)
		}
	}
	assertNoSecrets(t, body)
	seconds := refresh.FindStringSubmatch(body)
	if seconds == nil {
		t.Fatalf("в списке нет автообновления:\n%s", body)
	}
	if interval, _ := strconv.Atoi(seconds[1]); interval <= 0 || interval > 30 {
		t.Errorf("автообновление списка через %d с; want не реже чем через 30 с", interval)
	}
	if got := get(handler, "/state.json", owner, password); got.Code != http.StatusOK ||
		!strings.Contains(got.Header().Get("Content-Type"), "application/json") {
		t.Errorf("GET /state.json = %d, %q; want 200 application/json", got.Code, got.Header().Get("Content-Type"))
	} else {
		var overview Overview
		if err := json.Unmarshal(got.Body.Bytes(), &overview); err != nil {
			t.Fatalf("state.json не читается: %v\n%s", err, got.Body.String())
		}
		if overview.Milestone != "M1" || len(overview.Tasks) != 4 || overview.Slots.Free != 1 ||
			len(overview.Runs) != 1 || !overview.Sync.Syncing || overview.Sync.LastOK.IsZero() {
			t.Errorf("state.json = %+v; want обзор с вехой M1, четырьмя задачами и сверкой в ходу", overview)
		}
		assertNoSecrets(t, got.Body.String())
	}
}

func TestListPageFiltersByMilestoneAndStage(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, tc := range []struct {
		target string
		shown  []string
		hidden []string
	}{
		{target: "/?stage=target-ci", shown: []string{`pull/36" target="_blank" rel="noopener noreferrer">#36`}, hidden: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, "#17", "#18"}},
		{target: "/?milestone=M1", shown: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `pull/36" target="_blank" rel="noopener noreferrer">#36`}, hidden: []string{"#17", "#18"}},
		{target: "/?milestone=M1&stage=waiting-pr-ci", shown: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `href="/?milestone=M1&amp;stage=target-ci"`}, hidden: []string{`pull/36" target="_blank" rel="noopener noreferrer">#36`, "#17", "#18"}},
		{target: "/?stage=queue", shown: []string{"#18 Подключена, но не выдана"}, hidden: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `pull/36" target="_blank" rel="noopener noreferrer">#36`, "#17"}},
		{target: "/?stage=developing", shown: []string{"#17 Задача 17"}, hidden: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `pull/36" target="_blank" rel="noopener noreferrer">#36`, "#18"}},
	} {
		got := get(handler, tc.target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusOK {
			t.Errorf("GET %s = %d; want 200", tc.target, got.Code)
			continue
		}
		for _, want := range tc.shown {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s не содержит %q", tc.target, want)
			}
		}
		for _, unwanted := range tc.hidden {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s содержит %q", tc.target, unwanted)
			}
		}
	}
}

func TestCardPageShowsTheTaskWithItsHistory(t *testing.T) {
	handler, _ := panelFixture(t)
	got := get(handler, "/tasks/1", owner, password)
	body := got.Body.String()
	if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET /tasks/1 = %d; want 200 text/html:\n%s", got.Code, body)
	}
	for _, want := range []string{
		`<nav aria-label="Хлебные крошки">`, `<a href="/">Задачи</a> › <span class="current">#15 Задача 15`,
		"Задача #15: Задача 15 &lt;script&gt;alert(1)&lt;/script&gt;",
		`href="https://github.com/example/tp/issues/15"`,
		"Идёт сверка с GitHub", "Ожидание CI в PR", "последняя известная", "последний известный",
		"новый цикл проверок: HEAD " + head + " &lt;script&gt;alert(1)&lt;/script&gt;", head,
		`href="https://github.com/example/tp/pull/35"`, "#35 в GitHub",
		"https://github.com/example/tp/commit/" + head + "/checks", jobURL, "проверки коммита в GitHub",
		"(прерывание)", "(продолжение)", "вызов доработки 1 developer прерван перезапуском КМ",
		"остановлен", "работает",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("карточка не содержит %q:\n%s", want, body)
		}
	}
	assertNoSecrets(t, body)
	if strings.Contains(body, "← Все задачи") {
		t.Errorf("карточка содержит прежнюю ссылку «← Все задачи» вместо крошек")
	}
	if seconds := refresh.FindStringSubmatch(body); seconds == nil {
		t.Errorf("в карточке нет автообновления")
	} else if interval, _ := strconv.Atoi(seconds[1]); interval <= 0 || interval > 30 {
		t.Errorf("автообновление карточки через %d с; want не реже чем через 30 с", interval)
	}

	merged := get(handler, "/tasks/2", owner, password).Body.String()
	for _, want := range []string{
		"Задача #16: Задача 16", "Ожидание CI в целевой ветке", "Ожидание CI в целевой ветке develop:",
		mergeSHA, "коммит, попавший в develop", "https://github.com/example/tp/commit/" + mergeSHA + "/checks",
	} {
		if !strings.Contains(merged, want) {
			t.Errorf("карточка после мержа не содержит %q:\n%s", want, merged)
		}
	}

	connected := get(handler, "/tasks/4", owner, password).Body.String()
	for _, want := range []string{"Задача #18: Подключена, но не выдана", "Очередь", "Записей истории ещё нет."} {
		if !strings.Contains(connected, want) {
			t.Errorf("карточка задачи без попытки не содержит %q:\n%s", want, connected)
		}
	}

	if got := get(handler, "/tasks/2/state.json", owner, password); got.Code != http.StatusOK {
		t.Errorf("GET /tasks/2/state.json = %d; want 200", got.Code)
	} else {
		var card Card
		if err := json.Unmarshal(got.Body.Bytes(), &card); err != nil {
			t.Fatalf("state.json карточки не читается: %v", err)
		}
		if card.MergeSHA != mergeSHA || card.Stage != store.StageTargetCI || len(card.Events) != 1 ||
			card.Pull == nil || card.Pull.Number != 36 {
			t.Errorf("карточка JSON = %+v; want ожидание CI в целевой ветке на коммите мержа", card)
		}
		assertNoSecrets(t, got.Body.String())
	}
}

func TestUnknownTaskIsNotFoundAndAbsentStorageIsUnavailable(t *testing.T) {
	handler, path := panelFixture(t)
	for _, target := range []string{"/tasks/999", "/tasks/x", "/tasks/999/state.json", "/nowhere"} {
		if got := get(handler, target, owner, password); got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, %q; want 404", target, got.Code, got.Body.String())
		}
	}

	// Файла базы нет: 503 с причиной и следующим шагом, а не пустая страница и не паника.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/", "/tasks/1", "/state.json"} {
		got := get(handler, target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(body, "База недоступна") ||
			!strings.Contains(body, "запустите его") || strings.Contains(body, "<!DOCTYPE") {
			t.Errorf("GET %s без базы = %d, %q; want 503 с причиной", target, got.Code, body)
		}
	}
}

// TestCardPageShowsTheQuestionAndTheDiscussionLink covers the card of the task that waits for
// the decision of the owner: the page shows the question, the possible decisions and the link
// to the discussion with the line the owner answers by, and the model of the card carries the
// same. The card of a task that waits for no decision has no question.
func TestCardPageShowsTheQuestionAndTheDiscussionLink(t *testing.T) {
	st, path := waitingStore(t)
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	handler := Handler(readerOf(path), auth)
	got := get(handler, "/tasks/3", owner, password)
	body := got.Body.String()
	if got.Code != http.StatusOK {
		t.Fatalf("GET /tasks/3 = %d; want 200:\n%s", got.Code, body)
	}
	escape := func(text string) string {
		return strings.ReplaceAll(strings.ReplaceAll(text, "<", "&lt;"), ">", "&gt;")
	}
	for _, want := range []string{
		"Задача #17: Задача 17", "Ожидание решения владельца", "Вопрос владельцу", "#1 (exception)",
		escape(wait17), escape(question17), "<code>approve</code> — Продолжить;", "<code>reject</code> — Прекратить;",
		head, `<a href="https://github.com/example/tp/issues/17" target="_blank" rel="noopener noreferrer">ответить в обсуждении GitHub</a>`,
		"<code>kilo-man decision: 1 approve &lt;версия объекта&gt;</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("карточка не содержит %q:\n%s", want, body)
		}
	}
	assertNoSecrets(t, body)
	if plain := get(handler, "/tasks/1", owner, password).Body.String(); strings.Contains(plain, "Вопрос владельцу") {
		t.Errorf("карточка задачи без ожидания содержит вопрос:\n%s", plain)
	}
	state := get(handler, "/tasks/3/state.json", owner, password)
	var card Card
	if state.Code != http.StatusOK || json.Unmarshal(state.Body.Bytes(), &card) != nil || card.Question == nil ||
		card.Question.Question != question17 || card.Question.Discussion != "https://github.com/example/tp/issues/17" ||
		len(card.Question.Options) != 2 {
		t.Errorf("state.json карточки = %s; want вопрос со ссылкой на обсуждение и двумя решениями", state.Body.String())
	}
	assertNoSecrets(t, state.Body.String())
}

// A database of the former schema is answered with 503 and the cause — not with a page of
// gaps and not with a failure of the service — until the coordinator of this version opens it.
func TestFormerSchemaAnswers503WithTheCause(t *testing.T) {
	handler, path := panelFixture(t)
	stripColumns(t, path)
	for _, target := range []string{"/", "/tasks/1", "/state.json", "/tasks/1/state.json"} {
		got := get(handler, target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(body, "прежней схемой") ||
			!strings.Contains(body, "attempts.merge_sha") || !strings.Contains(body, "запустите координатор") ||
			strings.Contains(body, "<!DOCTYPE") || strings.Contains(body, "Задача 15") {
			t.Errorf("GET %s прежней схемы = %d, %q; want 503 с причиной и указанием на координатора", target, got.Code, body)
		}
	}

	// Координатор открывает базу: схема дополняется, следующий запрос отвечает страницей.
	coordinator, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() прежней базы error = %v", err)
	}
	coordinator.Close()
	if got := get(handler, "/", owner, password); got.Code != http.StatusOK ||
		!strings.Contains(got.Body.String(), "#15 Задача 15") {
		t.Errorf("GET / после миграции = %d; want 200 с задачами:\n%s", got.Code, got.Body.String())
	}
}

// A storage that cannot be opened costs 503 with the cause; the next request reads it once
// the coordinator has opened the database: the service never stops trying.
func TestStorageThatAppearsLaterIsReadOnTheNextRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	path := filepath.Join(dir, "km.sqlite")
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	handler := Handler(New(NewSource(path), 3, nil), auth)
	got := get(handler, "/", owner, password)
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "База недоступна") {
		t.Errorf("GET / без базы = %d, %q; want 503 с причиной", got.Code, got.Body.String())
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	coordinator, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	fillStore(t, coordinator)
	coordinator.Close()
	got = get(handler, "/", owner, password)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "#15 Задача 15") {
		t.Errorf("GET / после создания базы = %d; want 200 с задачами:\n%s", got.Code, got.Body.String())
	}
}
