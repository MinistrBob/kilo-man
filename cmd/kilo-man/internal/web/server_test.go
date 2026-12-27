package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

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

// connect opens the database at path for writing: the tests bring the fixed database to the
// state the coordinator does not make itself.
func connect(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	return db
}

// retime sets the time of the appearance of the tasks by the number of their issue: the fixture
// stores the tasks one after another, so their time follows the number, and the tests of the
// order give the tasks another one.
func retime(t *testing.T, path string, created map[int]string) {
	t.Helper()
	db := connect(t, path)
	defer db.Close()
	for number, stamp := range created {
		if _, err := db.Exec(`UPDATE tasks SET created_at = ? WHERE number = ?`, stamp, number); err != nil {
			t.Fatalf("created_at задачи %d: %v", number, err)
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

// listed returns the numbers of the issues in the order the rows of the table of the tasks
// name them — the table is the last one of the page —, and nothing when the table is empty.
func listed(t *testing.T, body string) []int {
	t.Helper()
	from := strings.LastIndex(body, "<table")
	if from < 0 {
		t.Fatalf("страница не содержит таблицы задач:\n%s", body)
	}
	var numbers []int
	for _, row := range regexp.MustCompile(`<a href="/tasks/\d+">#(\d+) `).FindAllStringSubmatch(body[from:], -1) {
		number, _ := strconv.Atoi(row[1])
		numbers = append(numbers, number)
	}
	return numbers
}

// TestListPageSwitchesTheOrderOfTheTasks covers the switch of the order over the table: by
// default — and with an unknown or empty sort — the rows go by the time of appearance, the
// newest first, and «По номеру» leads to the order by the number of the issue with the filters
// kept; there «Сначала новые» leads back. Under the order by number the items of the
// navigation and the filters carry it and keep the other filter; «Задачи» resets everything.
func TestListPageSwitchesTheOrderOfTheTasks(t *testing.T) {
	handler, path := panelFixture(t)
	retime(t, path, appeared)
	for _, tc := range []struct {
		target string
		link   string
		other  string
		want   []int
	}{
		{target: "/", link: `<a href="/?sort=number">По номеру</a>`, other: "Сначала новые", want: []int{16, 18, 17, 15}},
		{target: "/?sort=number", link: `<a href="/">Сначала новые</a>`, other: "По номеру", want: []int{15, 16, 17, 18}},
		{target: "/?sort=other", link: `<a href="/?sort=number">По номеру</a>`, other: "Сначала новые", want: []int{16, 18, 17, 15}},
		{target: "/?sort=", link: `<a href="/?sort=number">По номеру</a>`, other: "Сначала новые", want: []int{16, 18, 17, 15}},
		{target: "/?milestone=M1&stage=queue", link: `<a href="/?milestone=M1&amp;stage=queue&amp;sort=number">По номеру</a>`,
			other: "Сначала новые", want: nil},
	} {
		got := get(handler, tc.target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusOK {
			t.Errorf("GET %s = %d; want 200", tc.target, got.Code)
			continue
		}
		// Переключатель стоит над таблицей задач — последней таблицей страницы.
		if at := strings.Index(body, tc.link); at < 0 || at > strings.LastIndex(body, "<table") {
			t.Errorf("GET %s: переключатель %q не над таблицей", tc.target, tc.link)
		}
		if strings.Contains(body, tc.other) {
			t.Errorf("GET %s содержит %q — подпись другого порядка", tc.target, tc.other)
		}
		if rows := listed(t, body); !reflect.DeepEqual(rows, tc.want) {
			t.Errorf("GET %s: строки задач %v; want %v", tc.target, rows, tc.want)
		}
	}

	// Порядок «По номеру» несут переключатель, пункты навигации и связки фильтров, сохраняя
	// другой фильтр; «Задачи» сбрасывает фильтры и порядок.
	byNumber := get(handler, "/?milestone=M1&sort=number", owner, password).Body.String()
	for _, want := range []string{
		`<a href="/?milestone=M1">Сначала новые</a>`,
		`href="/?sort=number">Все вехи</a>`, `href="/?milestone=M1&amp;sort=number" class="active">Все стадии</a>`,
		`href="/?milestone=M1&amp;stage=queue&amp;sort=number">`,
	} {
		if !strings.Contains(byNumber, want) {
			t.Errorf("список по номеру не содержит %q", want)
		}
	}
	if active, hasCount, href := navItemLabelled(t, byNumber, "M1"); !active || hasCount || href != "/?milestone=M1&amp;sort=number" {
		t.Errorf("пункт вехи M1 по номеру: открыт %v, счётчик есть %v, адрес %q; want открыт с порядком", active, hasCount, href)
	}
	if active, hasCount, count := navItem(t, byNumber, "/"); active || !hasCount || count != "4" {
		t.Errorf("пункт «Задачи» по номеру: открыт %v, счётчик %q (есть %v); want закрыт со счётчиком 4", active, count, hasCount)
	}

	// По умолчанию ни один пункт навигации и ни одна связка порядка не несут; переключатель
	// предлагает порядок по номеру и сохраняет веху.
	newest := get(handler, "/?milestone=M1", owner, password).Body.String()
	for _, want := range []string{
		`<a href="/?milestone=M1&amp;sort=number">По номеру</a>`,
		`href="/?milestone=M1&amp;stage=queue">`, `href="/">Все вехи</a>`, `href="/?milestone=M1" class="active">Все стадии</a>`,
	} {
		if !strings.Contains(newest, want) {
			t.Errorf("список по умолчанию не содержит %q", want)
		}
	}
	if active, hasCount, href := navItemLabelled(t, newest, "M1"); !active || hasCount || href != "/?milestone=M1" {
		t.Errorf("пункт вехи M1 по умолчанию: открыт %v, счётчик есть %v, адрес %q; want открыт без порядка", active, hasCount, href)
	}
}

// TestStateJSONOrdersTheTasksLikeThePage covers the model of the overview: the parameter sort is
// read by the same filterOf as the page — Sort is newest without the parameter and with an
// unknown or empty value, number with sort=number —, the tasks go in the order of the list,
// and every element carries the time of its appearance.
func TestStateJSONOrdersTheTasksLikeThePage(t *testing.T) {
	handler, path := panelFixture(t)
	retime(t, path, appeared)
	for _, tc := range []struct {
		target string
		sort   string
		want   []int
	}{
		{target: "/state.json", sort: SortNewest, want: []int{16, 18, 17, 15}},
		{target: "/state.json?sort=number", sort: SortNumber, want: []int{15, 16, 17, 18}},
		{target: "/state.json?sort=other", sort: SortNewest, want: []int{16, 18, 17, 15}},
		{target: "/state.json?sort=", sort: SortNewest, want: []int{16, 18, 17, 15}},
	} {
		got := get(handler, tc.target, owner, password)
		var overview Overview
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &overview) != nil {
			t.Errorf("GET %s = %d, %s; want 200 с моделью обзора", tc.target, got.Code, got.Body.String())
			continue
		}
		if overview.Filter.Sort != tc.sort || !reflect.DeepEqual(issueNumbers(overview.Tasks), tc.want) {
			t.Errorf("GET %s: Sort = %q, задачи %v; want %q и %v", tc.target, overview.Filter.Sort,
				issueNumbers(overview.Tasks), tc.sort, tc.want)
		}
		// Имя поля в JSON — имя поля Go, как у прочих полей модели, без тегов.
		if !strings.Contains(got.Body.String(), `"Sort":"`+tc.sort+`"`) {
			t.Errorf("GET %s не несёт %q", tc.target, `"Sort":"`+tc.sort+`"`)
		}
		for _, row := range overview.Tasks {
			want, err := time.Parse(time.RFC3339Nano, appeared[row.Number])
			if err != nil || !row.CreatedAt.Equal(want) {
				t.Errorf("GET %s: задача %d с CreatedAt %v; want %s", tc.target, row.Number, row.CreatedAt,
					appeared[row.Number])
			}
		}
	}
	// Поле времени появления в элементе tasks названо по полю Go, как прочие поля модели.
	if body := get(handler, "/state.json", owner, password).Body.String(); !strings.Contains(body,
		`"CreatedAt":"2026-12-26T10:05:00Z"`) {
		t.Errorf("state.json не несёт CreatedAt у элемента tasks:\n%s", body)
	}
}

// TestSortParameterIsReadByTheListAlone covers the bounds of the order: the parameter sort
// changes neither the card nor its model, and the order has no address of its own.
func TestSortParameterIsReadByTheListAlone(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, target := range []string{"/tasks/1", "/tasks/1/state.json"} {
		plain := get(handler, target, owner, password)
		ordered := get(handler, target+"?sort=number", owner, password)
		if plain.Code != http.StatusOK || ordered.Code != http.StatusOK || ordered.Body.String() != plain.Body.String() {
			t.Errorf("GET %s?sort=number = %d, %q; want ответ GET %s = %d без изменений", target, ordered.Code,
				ordered.Body.String(), target, plain.Code)
		}
	}
	if got := get(handler, "/by-number", owner, password); got.Code != http.StatusNotFound {
		t.Errorf("GET /by-number = %d; want 404: у порядка нет своего адреса", got.Code)
	}
}

// A time of appearance that does not parse is an error of reading the database: 503 with the
// cause, as every error of reading is, whichever order is asked for.
func TestUnreadableTimeOfAppearanceIs503WithTheCause(t *testing.T) {
	handler, path := panelFixture(t)
	db := connect(t, path)
	defer db.Close()
	if _, err := db.Exec(`UPDATE tasks SET created_at = 'не время' WHERE number = 15`); err != nil {
		t.Fatalf("created_at задачи 15: %v", err)
	}
	for _, target := range []string{"/", "/?sort=number", "/state.json"} {
		got := get(handler, target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(body, "База недоступна") ||
			!strings.Contains(body, "чтение задач") || strings.Contains(body, "<!DOCTYPE") {
			t.Errorf("GET %s с неразбираемым временем = %d, %q; want 503 с причиной", target, got.Code, body)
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

// between returns the part of the body from the first start to the end after it; the test
// fails when the body has no such part.
func between(t *testing.T, body, start, end string) string {
	t.Helper()
	from := strings.Index(body, start)
	if from < 0 {
		t.Fatalf("страница не содержит %q:\n%s", start, body)
	}
	rest := body[from+len(start):]
	if to := strings.Index(rest, end); to >= 0 {
		return rest[:to]
	}
	t.Fatalf("страница после %q не содержит %q:\n%s", start, end, body)
	return ""
}

// firstLine returns the first line of the text without the leading space.
func firstLine(text string) string {
	text = strings.TrimLeft(text, " \t\r\n")
	if to := strings.IndexByte(text, '\n'); to >= 0 {
		return text[:to]
	}
	return text
}

// navItem returns the item of the navigation leading to the address of the page: whether it is
// marked as the open page, and the counter it shows — hasCount is false when it shows none.
func navItem(t *testing.T, body, href string) (active, hasCount bool, count string) {
	t.Helper()
	nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
	found := regexp.MustCompile(`<a href="` + regexp.QuoteMeta(href) + `"([^>]*)>(.*?)</a>`).FindStringSubmatch(nav)
	if found == nil {
		t.Fatalf("навигация не содержит пункт с адресом %s:\n%s", href, nav)
	}
	active = strings.Contains(found[1], `aria-current="page"`)
	if shown := regexp.MustCompile(`<span class="count">(\d+)</span>`).FindStringSubmatch(found[2]); shown != nil {
		hasCount, count = true, shown[1]
	}
	return active, hasCount, count
}

// opened counts the items of the navigation marked as the open page.
func opened(t *testing.T, body string) int {
	t.Helper()
	return strings.Count(between(t, body, `<nav aria-label="Навигация">`, `</nav>`), `aria-current="page"`)
}

// TestPagesAreBuiltByOneLayout covers the layout: every page — the list and the card — is built
// by one layout with the panel of the navigation and the working area; the page sets only the
// content of the working area. The name of the panel is the first line of the navigation, over
// its items, and is not repeated in the working area of the list; the titles of the pages stay.
// There is no top bar, no form of the exit and no word «Выйти»: the entry stays the dialogue
// of the browser.
func TestPagesAreBuiltByOneLayout(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, tc := range []struct{ target, title string }{
		{"/", "<title>kilo-man — задачи</title>"},
		{"/tasks/1", "<title>kilo-man — задача #15</title>"},
	} {
		body := get(handler, tc.target, owner, password).Body.String()
		if !strings.Contains(body, tc.title) {
			t.Errorf("GET %s не содержит %q", tc.target, tc.title)
		}
		if !strings.Contains(body, `<link rel="stylesheet" href="/assets/panel.css">`) {
			t.Errorf("GET %s не связывает таблицу стилей", tc.target)
		}
		for _, unwanted := range []string{"<form", "Выйти", "<header"} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s содержит %q; want без верхней полосы и выхода", tc.target, unwanted)
			}
		}
		nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
		if line := firstLine(nav); !strings.Contains(line, "kilo-man") || strings.Contains(line, "<li") {
			t.Errorf("GET %s: первая строка навигации %q; want название панели над пунктами", tc.target, line)
		}
		work := between(t, body, "<main>", "</main>")
		switch tc.target {
		case "/":
			if navAt, mainAt := strings.Index(body, `<nav aria-label="Навигация">`), strings.Index(body, "<main>"); navAt < 0 || mainAt < 0 || navAt > mainAt {
				t.Errorf("GET /: навигация не идёт перед рабочей областью")
			}
			if line := firstLine(work); line != "<h1>Задачи</h1>" {
				t.Errorf("GET /: первая строка рабочей области %q; want <h1>Задачи</h1>", line)
			}
			if strings.Contains(work, "kilo-man") {
				t.Errorf("GET /: рабочая область повторяет название панели")
			}
			if strings.Contains(body, `aria-label="Хлебные крошки"`) {
				t.Errorf("GET / содержит хлебные крошки; want без них на корне панели")
			}
		case "/tasks/1":
			if line := firstLine(work); !strings.HasPrefix(line, "<nav") || !strings.Contains(line, `aria-label="Хлебные крошки"`) {
				t.Errorf("GET %s: первая строка рабочей области %q; want хлебные крошки", tc.target, line)
			}
		}
	}
}

// TestCardPageShowsTheBreadcrumbsBeforeTheTask covers the breadcrumbs of the card: the first
// line of the working area, before the heading of the task, with the link to the list and the
// task as the last link — text; the former link «← Все задачи» is gone.
func TestCardPageShowsTheBreadcrumbsBeforeTheTask(t *testing.T) {
	handler, _ := panelFixture(t)
	body := get(handler, "/tasks/1", owner, password).Body.String()
	work := between(t, body, "<main>", "</main>")
	crumbs := between(t, body, `<nav aria-label="Хлебные крошки">`, `</nav>`)
	if !strings.Contains(crumbs, `<a href="/">Задачи</a> › <span class="current">#15 Задача 15`) {
		t.Errorf("крошки = %q; want «Задачи» ссылкой на / и задача последним звеном-текстом", crumbs)
	}
	if heading := strings.Index(work, "<h1>"); heading < 0 || strings.Index(work, "Хлебные крошки") > heading {
		t.Errorf("крошки идут после заголовка задачи; want первой строкой рабочей области")
	}
	if strings.Contains(body, "← Все задачи") {
		t.Errorf("карточка содержит прежнюю ссылку «← Все задачи»")
	}
}

// navItemLabelled returns the item of the navigation with the label: whether it is marked as
// the open page, the counter it shows and its address.
func navItemLabelled(t *testing.T, body, label string) (active, hasCount bool, href string) {
	t.Helper()
	nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
	found := regexp.MustCompile(`<a href="([^"]*)"([^>]*)>` + regexp.QuoteMeta(label) +
		`(?:<span class="count">\d+</span>)?</a>`).FindStringSubmatch(nav)
	if found == nil {
		t.Fatalf("навигация не содержит пункт %q:\n%s", label, nav)
	}
	return strings.Contains(found[2], `aria-current="page"`), strings.Contains(found[0], `<span class="count">`), found[1]
}

// TestNavigationLeadsToTheFiltersAndCountsTheTasks covers the items of the navigation: «Задачи»
// leads to the list without filters and counts every task of the database, «Очередь» and the
// stages lead to the list with the stage, the milestones — with the milestone; the links keep
// the other filter, as the links of the filters do. The open items are the chosen values of the
// filter, and «Задачи» on the card. The counter of a stage counts the tasks that open by its
// link — in the chosen milestone, so a task without a milestone is not counted there —, and an
// item without tasks keeps the zero.
func TestNavigationLeadsToTheFiltersAndCountsTheTasks(t *testing.T) {
	handler, _ := panelFixture(t)
	body := get(handler, "/", owner, password).Body.String()
	for _, tc := range []struct {
		href   string
		active bool
		count  string
	}{
		{href: "/", active: true, count: "4"},
		{href: "/?stage=queue", count: "1"},
		{href: "/?stage=waiting-pr-ci", count: "1"},
		{href: "/?stage=target-ci", count: "1"},
		{href: "/?stage=developing", count: "1"},
		{href: "/?stage=done", count: "0"},
		{href: "/?milestone=M1", active: false},
	} {
		active, hasCount, count := navItem(t, body, tc.href)
		if active != tc.active {
			t.Errorf("пункт %s открыт = %v; want %v", tc.href, active, tc.active)
		}
		if tc.count == "" && hasCount {
			t.Errorf("пункт %s показывает счётчик %q; want без счётчика", tc.href, count)
		}
		if tc.count != "" && (!hasCount || count != tc.count) {
			t.Errorf("пункт %s: счётчик %q (есть %v); want %q", tc.href, count, hasCount, tc.count)
		}
	}
	for _, stage := range stages {
		if active, hasCount, _ := navItem(t, body, "/?stage="+stage); active || !hasCount {
			t.Errorf("пункт стадии %s: открыт %v, счётчик есть %v; want закрыт со счётчиком", stage, active, hasCount)
		}
	}
	if got := opened(t, body); got != 1 {
		t.Errorf("открытых пунктов навигации на / = %d; want один", got)
	}

	filtered := get(handler, "/?milestone=M1&stage=queue", owner, password).Body.String()
	for _, tc := range []struct {
		href   string
		active bool
		count  string
	}{
		{href: "/"},
		{href: "/?milestone=M1&amp;stage=queue", active: true, count: "0"},
		{href: "/?milestone=M1&amp;stage=waiting-pr-ci", count: "1"},
		{href: "/?milestone=M1&amp;stage=developing", count: "0"},
	} {
		active, hasCount, count := navItem(t, filtered, tc.href)
		if active != tc.active || (tc.count != "" && (!hasCount || count != tc.count)) {
			t.Errorf("пункт %s: открыт %v, счётчик %q (есть %v); want открыт %v, счётчик %q",
				tc.href, active, count, hasCount, tc.active, tc.count)
		}
	}
	if active, hasCount, count := navItemLabelled(t, filtered, "M1"); !active || hasCount || count != "/?milestone=M1&amp;stage=queue" {
		t.Errorf("пункт вехи M1: открыт %v, счётчик есть %v, адрес %q; want открыт без счётчика на /?milestone=M1&amp;stage=queue",
			active, hasCount, count)
	}
	if got := opened(t, filtered); got != 2 {
		t.Errorf("открытых пунктов навигации на /?milestone=M1&stage=queue = %d; want два: «Очередь» и M1", got)
	}
	for _, want := range []string{`<a href="/?stage=queue" class="active">Все вехи</a>`, `<a href="/?milestone=M1" class="active">Все стадии</a>`} {
		if strings.Contains(filtered, want) {
			t.Errorf("связка %q отмечена активной при выбранном фильтре; want не активна", want)
		}
	}
	for _, want := range []string{`href="/?stage=queue">Все вехи</a>`, `href="/?milestone=M1">Все стадии</a>`} {
		if !strings.Contains(filtered, want) {
			t.Errorf("связки фильтров не содержат %q: «Все вехи» и «Все стадии» сохраняют другой фильтр", want)
		}
	}

	card := get(handler, "/tasks/1", owner, password).Body.String()
	if active, hasCount, count := navItem(t, card, "/"); !active || !hasCount || count != "4" {
		t.Errorf("пункт «Задачи» на карточке: открыт %v, счётчик %q (есть %v); want открыт со счётчиком 4", active, count, hasCount)
	}
	if active, _, _ := navItem(t, card, "/?stage=queue"); active {
		t.Errorf("пункт «Очередь» на карточке открыт; want закрыт")
	}
	if got := opened(t, card); got != 1 {
		t.Errorf("открытых пунктов навигации на карточке = %d; want один: «Задачи»", got)
	}
}

// TestCardPageShowsTheTableOfContentsOfItsSections covers the table of contents at the start
// of the card: it lists only the sections the card has, by the fragments of the same page —
// every fragment has its section and every section is in the table; the sections have no
// addresses of their own.
func TestCardPageShowsTheTableOfContentsOfItsSections(t *testing.T) {
	handler, _ := panelFixture(t)
	contents := func(body string) []string {
		t.Helper()
		var links []string
		for _, link := range regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(
			between(t, body, `<nav aria-label="Оглавление">`, `</nav>`), -1) {
			links = append(links, link[1])
		}
		return links
	}
	plain := get(handler, "/tasks/1", owner, password).Body.String()
	if got := contents(plain); strings.Join(got, " ") != "#ci #calls #history" {
		t.Errorf("оглавление карточки без вопроса = %q; want CI, запуски ролей и история", got)
	}
	st, path := waitingStore(t)
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	waiting := Handler(readerOf(path), auth)
	body := get(waiting, "/tasks/3", owner, password).Body.String()
	if got := contents(body); strings.Join(got, " ") != "#question #resolution #ci #calls #history" {
		t.Errorf("оглавление карточки с вопросом = %q; want пять разделов", got)
	}
	for _, target := range []string{plain, body} {
		for _, fragment := range contents(target) {
			if !strings.HasPrefix(fragment, "#") || !strings.Contains(target, `id="`+strings.TrimPrefix(fragment, "#")+`"`) {
				t.Errorf("ссылка оглавления %q ведёт не в раздел той же страницы", fragment)
			}
		}
		if sections, links := strings.Count(target, `<section id="`), len(contents(target)); sections != links {
			t.Errorf("разделов %d, ссылок оглавления %d; want поровну", sections, links)
		}
	}
}

// TestStyleSheetIsServedByThePanelBehindTheCredentials covers the one style sheet of the pages:
// it is answered by the panel with the headers of the pages and carries the states of the links
// and the items of the navigation, the scale of the values and the rule for a narrow window;
// another name under /assets is 404. The pages carry no style of their own, no external
// resource and no script.
func TestStyleSheetIsServedByThePanelBehindTheCredentials(t *testing.T) {
	handler, _ := panelFixture(t)
	got := get(handler, "/assets/panel.css", owner, password)
	css := got.Body.String()
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "text/css; charset=utf-8" ||
		got.Header().Get("Cache-Control") != "no-store" || css != string(styleSheet) {
		t.Fatalf("GET /assets/panel.css = %d, %q; want 200 text/css с заголовками страниц и таблицей из образа",
			got.Code, got.Header().Get("Content-Type"))
	}
	for _, want := range []string{":hover", ":focus-visible", "@media", ":root", "--"} {
		if !strings.Contains(css, want) {
			t.Errorf("таблица стилей не содержит %q", want)
		}
	}
	for _, unwanted := range []string{"@import", "url(http", "url('http", `url("http`} {
		if strings.Contains(css, unwanted) {
			t.Errorf("таблица стилей содержит %q; want без внешних ресурсов", unwanted)
		}
	}
	if other := get(handler, "/assets/other.css", owner, password); other.Code != http.StatusNotFound {
		t.Errorf("GET /assets/other.css = %d; want 404", other.Code)
	}
	for _, target := range []string{"/", "/tasks/1"} {
		body := get(handler, target, owner, password).Body.String()
		for _, unwanted := range []string{"<style", "style=", "<script", "src=\"http", `url(`} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s содержит %q; want без своего стиля, внешних ресурсов и скриптов", target, unwanted)
			}
		}
		for _, link := range regexp.MustCompile(`<link[^>]*href="([^"]+)"`).FindAllStringSubmatch(body, -1) {
			if strings.HasPrefix(link[1], "http:") || strings.HasPrefix(link[1], "https:") {
				t.Errorf("GET %s грузит внешний ресурс %q", target, link[1])
			}
		}
	}
}

// TestEveryAnswerCarriesTheContentSecurityPolicy covers the header of the policy on every answer
// — the pages, the data, the style sheet and the errors: the style comes from the panel itself
// only, and neither script nor frame nor a foreign base or form is allowed.
func TestEveryAnswerCarriesTheContentSecurityPolicy(t *testing.T) {
	handler, _ := panelFixture(t)
	const policy = "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	for _, target := range []string{"/", "/tasks/1", "/state.json", "/tasks/1/state.json", "/assets/panel.css",
		"/assets/other.css", "/tasks/999"} {
		for _, got := range []*httptest.ResponseRecorder{get(handler, target), get(handler, target, owner, password)} {
			if got.Header().Get("Content-Security-Policy") != policy {
				t.Errorf("GET %s: CSP = %q; want %q", target, got.Header().Get("Content-Security-Policy"), policy)
			}
		}
	}
}

// TestStateJSONCarriesTheCountersOfTheNavigation covers the model of the overview: beside the
// former fields it carries the counters of the navigation with the names of the fields of Go,
// as the models have no tags.
func TestStateJSONCarriesTheCountersOfTheNavigation(t *testing.T) {
	handler, _ := panelFixture(t)
	got := get(handler, "/state.json", owner, password)
	if want := `"Nav":{"Tasks":4,"Stages":[{"Stage":"queue","Count":1},{"Stage":"developing","Count":1}`; got.Code != http.StatusOK ||
		!strings.Contains(got.Body.String(), want) {
		t.Errorf("GET /state.json = %d, %s; want счётчики навигации %q", got.Code, got.Body.String(), want)
	}
}
