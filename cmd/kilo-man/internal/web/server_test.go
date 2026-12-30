package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The projects of the tests: example/tp is the project of the fixed database — the repository R
// of its tasks —, MinistrBob/kilo-man the second project of the fixture of two projects — the
// repository R2, the first by name. Their pages of tasks and the page of the tasks without a
// project have the addresses below.
const (
	tpName = "example/tp"
	kmName = "MinistrBob/kilo-man"

	tpTasks    = "/projects/example/tp/tasks"
	tpState    = "/projects/example/tp/state.json"
	kmTasks    = "/projects/MinistrBob/kilo-man/tasks"
	looseTasks = "/tasks"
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
	syncInProgress(t, st)
	return panelOver(t, path), path
}

// projectsFixture is panelFixture over the database of the two projects with a task without a
// project.
func projectsFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	st, path := projectsStore(t)
	syncInProgress(t, st)
	return panelOver(t, path), path
}

// syncInProgress brings the marks of a sync in progress after one successful sync and closes the
// store: the panel reads the database through its own connection.
func syncInProgress(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, mark := range []func(context.Context) error{st.CoordinatorStarted, st.SyncSucceeded, st.SyncStarted} {
		if err := mark(ctx); err != nil {
			t.Fatalf("отметка сверки error = %v", err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

// looseFixture is the installation of the mode M1: the fixed database without the registration
// of its project, so every task is without a project. It returns the handler and the path.
func looseFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	_, path := fixedStore(t)
	db := connect(t, path)
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM projects`); err != nil {
		t.Fatalf("снятие регистрации проекта: %v", err)
	}
	return panelOver(t, path), path
}

// emptyFixture returns the handler over a database without a project and without a task, and
// the path of the database.
func emptyFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kilo-man.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	path := st.Path()
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return panelOver(t, path), path
}

// panelOver returns the handler over the database at path read through the source.
func panelOver(t *testing.T, path string) http.Handler {
	t.Helper()
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	return Handler(readerOf(path), auth)
}

// panelPage is the database of a fixture of the panel with one page it serves: the name of
// the page in the tests and its address.
type panelPage struct {
	name   string
	path   string
	target string
}

// panelPages returns every page of the panel over the databases of the fixtures: the fixture
// of two projects with a task without a project — the list of the first project, the card of
// the task 1 and the stub of the new project —, the installation of the mode M1 — the list of
// the tasks without a project — and the database without a project and without a task — the
// page «Проекты не зарегистрированы». A test builds the handler over the path by its own:
// panelOver serves the owner of the fixtures.
func panelPages(t *testing.T) []panelPage {
	t.Helper()
	_, projects := projectsFixture(t)
	_, loose := looseFixture(t)
	_, empty := emptyFixture(t)
	return []panelPage{
		{name: "project list", path: projects, target: kmTasks},
		{name: "card", path: projects, target: "/tasks/1"},
		{name: "tasks without a project", path: loose, target: looseTasks},
		{name: "no project registered", path: empty, target: "/"},
		{name: "new project", path: projects, target: newProjectAddress},
	}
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

// TestEveryRouteAsksForTheCredentials covers every route of the panel: without the credentials
// of the owner — and with wrong ones — the answer is 401 with the request of the login and no
// content; with them the former address of the list answers 308, a project that is not
// registered — 404, and the rest — 200, the stub of the new project included.
func TestEveryRouteAsksForTheCredentials(t *testing.T) {
	handler, _ := projectsFixture(t)
	for _, tc := range []struct {
		target string
		code   int
	}{
		{target: "/", code: http.StatusPermanentRedirect},
		{target: "/state.json", code: http.StatusPermanentRedirect},
		{target: tpTasks, code: http.StatusOK},
		{target: tpState, code: http.StatusOK},
		{target: "/projects/new", code: http.StatusOK},
		{target: looseTasks, code: http.StatusOK},
		{target: looseTasks + "/state.json", code: http.StatusOK},
		{target: "/tasks/1", code: http.StatusOK},
		{target: "/tasks/1/state.json", code: http.StatusOK},
		{target: "/api/tree.json", code: http.StatusOK},
		{target: "/assets/panel.css", code: http.StatusOK},
		{target: "/assets/main.js", code: http.StatusOK},
		{target: "/assets/main.css", code: http.StatusOK},
		{target: "/projects/example/unknown/tasks", code: http.StatusNotFound},
		{target: "/projects/example/unknown/state.json", code: http.StatusNotFound},
	} {
		anonymous := get(handler, tc.target)
		if anonymous.Code != http.StatusUnauthorized ||
			!strings.Contains(anonymous.Header().Get("WWW-Authenticate"), `Basic realm="kilo-man"`) ||
			strings.Contains(anonymous.Body.String(), "Задача") {
			t.Errorf("GET %s без входа = %d, %q; want 401 с запросом входа и без содержимого",
				tc.target, anonymous.Code, anonymous.Body.String())
		}
		for _, wrong := range [][2]string{{owner, "wrong"}, {"intruder", password}, {"", ""}} {
			if got := get(handler, tc.target, wrong[0], wrong[1]); got.Code != http.StatusUnauthorized {
				t.Errorf("GET %s с %q = %d; want 401", tc.target, wrong, got.Code)
			}
		}
		if got := get(handler, tc.target, owner, password); got.Code != tc.code {
			t.Errorf("GET %s с учётными данными = %d, %q; want %d", tc.target, got.Code, got.Body.String(), tc.code)
		}
	}
}

// TestHomeLeadsToTheFirstProjectByTheName covers the former address of the list on the database
// of two projects: / answers 308 to the tasks of the first project by name — MinistrBob/kilo-man
// before example/tp —, keeping the filters and the order of the query, and /state.json — to the
// model of the same set. The model at the new address is the one of the first project.
func TestHomeLeadsToTheFirstProjectByTheName(t *testing.T) {
	handler, _ := projectsFixture(t)
	for _, tc := range []struct{ target, location string }{
		{target: "/", location: kmTasks},
		{target: "/?milestone=M1&stage=queue&sort=number", location: kmTasks + "?milestone=M1&stage=queue&sort=number"},
		{target: "/state.json", location: "/projects/MinistrBob/kilo-man/state.json"},
		{target: "/state.json?sort=number", location: "/projects/MinistrBob/kilo-man/state.json?sort=number"},
	} {
		got := get(handler, tc.target, owner, password)
		if got.Code != http.StatusPermanentRedirect || got.Header().Get("Location") != tc.location {
			t.Errorf("GET %s = %d, Location %q; want 308 на %q", tc.target, got.Code,
				got.Header().Get("Location"), tc.location)
		}
	}
	followed := get(handler, "/projects/MinistrBob/kilo-man/state.json", owner, password)
	var overview Overview
	if followed.Code != http.StatusOK || json.Unmarshal(followed.Body.Bytes(), &overview) != nil ||
		len(overview.Tasks) != 1 || overview.Tasks[0].Number != 7 || overview.Nav.Tasks != 1 {
		t.Errorf("модель по адресу перенаправления = %d, %s; want обзор первого проекта с его задачей 7",
			followed.Code, followed.Body.String())
	}
}

// TestHomeLeadsToTheTasksWithoutAProjectOrSaysNoProjectIsRegistered covers the former address of
// the list without a registered project. When there are tasks without a project — the
// installation of the mode M1 —, / answers 308 to /tasks and /state.json to /tasks/state.json
// with the parameters kept, and the tree shows «Без проекта» with «Задачи» counting every task
// and «Настройки» of the program alone. When there is neither a project nor a task, / shows the
// page «Проекты не зарегистрированы» in the layout — with the text about the command connect and
// the link «Добавить новый проект», without an item of the tree marked —, and /state.json is 404.
func TestHomeLeadsToTheTasksWithoutAProjectOrSaysNoProjectIsRegistered(t *testing.T) {
	handler, _ := looseFixture(t)
	for _, tc := range []struct{ target, location string }{
		{target: "/", location: looseTasks},
		{target: "/?milestone=M1&stage=queue&sort=number", location: looseTasks + "?milestone=M1&stage=queue&sort=number"},
		{target: "/state.json", location: looseTasks + "/state.json"},
	} {
		got := get(handler, tc.target, owner, password)
		if got.Code != http.StatusPermanentRedirect || got.Header().Get("Location") != tc.location {
			t.Errorf("GET %s = %d, Location %q; want 308 на %q", tc.target, got.Code,
				got.Header().Get("Location"), tc.location)
		}
	}
	body := get(handler, looseTasks, owner, password).Body.String()
	nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
	for _, want := range []string{`<span class="name">Без проекта</span>`,
		`<li><a href="/tasks" aria-current="page">Задачи<span class="count">4</span></a></li>`,
		`<li><a href="/settings">Настройки</a></li>`} {
		if !strings.Contains(nav, want) {
			t.Errorf("дерево без проектов не содержит %q:\n%s", want, nav)
		}
	}
	if strings.Count(nav, `<span class="name">`) != 1 || strings.Contains(nav, tpName) {
		t.Errorf("дерево без проектов содержит пункт проекта:\n%s", nav)
	}
	if line := firstLine(between(t, body, "<main>", "</main>")); line != "<h1>Задачи без проекта</h1>" {
		t.Errorf("первая строка рабочей области %q; want <h1>Задачи без проекта</h1>", line)
	}

	empty, _ := emptyFixture(t)
	page := get(empty, "/", owner, password)
	pageBody := page.Body.String()
	if page.Code != http.StatusOK || !strings.HasPrefix(page.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET / без проектов и задач = %d, %q; want 200 text/html", page.Code, page.Header().Get("Content-Type"))
	}
	for _, want := range []string{"<title>kilo-man — проекты не зарегистрированы</title>",
		"<h1>Проекты не зарегистрированы</h1>", "<code>kilo-man connect --db … --policy …</code>",
		`<a href="/projects/new">Добавить новый проект</a>`,
		`<link rel="stylesheet" href="/assets/panel.css">`} {
		if !strings.Contains(pageBody, want) {
			t.Errorf("страница «Проекты не зарегистрированы» не содержит %q:\n%s", want, pageBody)
		}
	}
	// Дерево — только «Настройки» программы: пунктов проектов и «Без проекта» нет, открытого пункта нет.
	emptyNav := between(t, pageBody, `<nav aria-label="Навигация">`, `</nav>`)
	if strings.TrimLeft(emptyNav, "\n") != "<ul>\n<li><a href=\"/settings\">Настройки</a></li>\n</ul>\n" {
		t.Errorf("дерево без проектов и задач = %q; want только «Настройки» программы", emptyNav)
	}
	if got := opened(t, pageBody); got != 0 {
		t.Errorf("открытых пунктов навигации на странице «Проекты не зарегистрированы» = %d; want ни одного", got)
	}
	if seconds := refresh.FindStringSubmatch(pageBody); seconds == nil {
		t.Errorf("на странице «Проекты не зарегистрированы» нет автообновления")
	}
	if line := firstLine(between(t, pageBody, "<main>", "</main>")); line != "<h1>Проекты не зарегистрированы</h1>" {
		t.Errorf("первая строка рабочей области %q; want заголовок страницы", line)
	}
	if strings.Contains(pageBody, `aria-label="Хлебные крошки"`) {
		t.Errorf("страница «Проекты не зарегистрированы» содержит хлебные крошки; want корневая страница")
	}
	if got := get(empty, "/state.json", owner, password); got.Code != http.StatusNotFound ||
		!strings.Contains(got.Body.String(), "Проект отсутствует") {
		t.Errorf("GET /state.json без проектов и задач = %d, %q; want 404 «Проект отсутствует»", got.Code, got.Body.String())
	}
}

// TestTheProjectOfTheAddressIsFoundIgnoringTheCase covers the project in the address: the name
// owner/name is looked up as the name of a repository of GitHub — ignoring the case —, and the
// links of the page are built by the name as the database spells it. A project that is not
// registered is 404 with the text, as a task that does not exist is.
func TestTheProjectOfTheAddressIsFoundIgnoringTheCase(t *testing.T) {
	handler, _ := panelFixture(t)
	page := get(handler, "/projects/Example/TP/tasks", owner, password)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<h1>Задачи — example/tp</h1>") ||
		!strings.Contains(page.Body.String(), `href="/projects/example/tp/tasks?sort=number"`) {
		t.Errorf("GET /projects/Example/TP/tasks = %d; want 200 со страницей проекта example/tp и его адресом в ссылках:\n%s",
			page.Code, page.Body.String())
	}
	if got := get(handler, "/projects/EXAMPLE/tp/state.json", owner, password); got.Code != http.StatusOK ||
		!strings.HasPrefix(got.Header().Get("Content-Type"), "application/json") {
		t.Errorf("GET /projects/EXAMPLE/tp/state.json = %d, %q; want 200 application/json", got.Code, got.Header().Get("Content-Type"))
	}
	for _, target := range []string{"/projects/example/unknown/tasks", "/projects/example/unknown/state.json"} {
		got := get(handler, target, owner, password)
		if got.Code != http.StatusNotFound || !strings.Contains(got.Body.String(), "Проект не зарегистрирован") ||
			strings.Contains(got.Body.String(), "<!DOCTYPE") {
			t.Errorf("GET %s = %d, %q; want 404 «Проект не зарегистрирован» текстом", target, got.Code, got.Body.String())
		}
	}
}

func TestListPageShowsTheOverviewAndReloadsItself(t *testing.T) {
	handler, _ := panelFixture(t)
	got := get(handler, tpTasks, owner, password)
	body := got.Body.String()
	if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET %s = %d, %q; want 200 text/html", tpTasks, got.Code, got.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		"Идёт сверка с GitHub", "Последняя успешная сверка с GitHub",
		"Сведения GitHub могут быть устаревшими: стадия и SHA — последние известные.",
		"Активная веха: <strong>M1</strong>", "занято 2 из 3, свободно 1",
		"Текущие запуски", "reviewer", "#15 Задача 15 &lt;script&gt;alert(1)&lt;/script&gt;",
		"Ожидание CI в PR", "Ожидание CI в целевой ветке", `<a href="https://github.com/example/tp/pull/35" target="_blank" rel="noopener noreferrer">#35</a>`,
		"#18 Подключена, но не выдана", `href="` + tpTasks + `?milestone=M1"`, `href="` + tpTasks + `?stage=target-ci"`, `href="` + tpTasks + `?stage=queue"`,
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
	if got := get(handler, tpState, owner, password); got.Code != http.StatusOK ||
		!strings.Contains(got.Header().Get("Content-Type"), "application/json") {
		t.Errorf("GET %s = %d, %q; want 200 application/json", tpState, got.Code, got.Header().Get("Content-Type"))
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
		{target: tpTasks + "?stage=target-ci", shown: []string{`pull/36" target="_blank" rel="noopener noreferrer">#36`}, hidden: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, "#17", "#18"}},
		{target: tpTasks + "?milestone=M1", shown: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `pull/36" target="_blank" rel="noopener noreferrer">#36`}, hidden: []string{"#17", "#18"}},
		{target: tpTasks + "?milestone=M1&stage=waiting-pr-ci", shown: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `href="` + tpTasks + `?milestone=M1&amp;stage=target-ci"`}, hidden: []string{`pull/36" target="_blank" rel="noopener noreferrer">#36`, "#17", "#18"}},
		{target: tpTasks + "?stage=queue", shown: []string{"#18 Подключена, но не выдана"}, hidden: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `pull/36" target="_blank" rel="noopener noreferrer">#36`, "#17"}},
		{target: tpTasks + "?stage=developing", shown: []string{"#17 Задача 17"}, hidden: []string{`pull/35" target="_blank" rel="noopener noreferrer">#35`, `pull/36" target="_blank" rel="noopener noreferrer">#36`, "#18"}},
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

// linked returns the identifier of the task the link of the list with the label leads to.
func linked(t *testing.T, body, label string) int64 {
	t.Helper()
	found := regexp.MustCompile(`<a href="/tasks/(\d+)">` + regexp.QuoteMeta(label) + `</a>`).FindStringSubmatch(body)
	if found == nil {
		t.Fatalf("страница не содержит ссылки на задачу %q:\n%s", label, body)
	}
	id, _ := strconv.ParseInt(found[1], 10, 64)
	return id
}

// TestListPageSwitchesTheOrderOfTheTasks covers the switch of the order over the table: by
// default — and with an unknown or empty sort — the rows go by the time of appearance, the
// newest first, and «По номеру» leads to the order by the number of the issue with the filters
// kept; there «Сначала новые» leads back. The switch and the links of the filters stand on the
// address of the project and carry the order, keeping the other filter; the item «Задачи» of
// the project leads to the list without filters and order and is the open one on every page
// of the list.
func TestListPageSwitchesTheOrderOfTheTasks(t *testing.T) {
	handler, path := panelFixture(t)
	retime(t, path, appeared)
	for _, tc := range []struct {
		target string
		link   string
		other  string
		want   []int
	}{
		{target: tpTasks, link: `<a href="` + tpTasks + `?sort=number">По номеру</a>`, other: "Сначала новые", want: []int{16, 18, 17, 15}},
		{target: tpTasks + "?sort=number", link: `<a href="` + tpTasks + `">Сначала новые</a>`, other: "По номеру", want: []int{15, 16, 17, 18}},
		{target: tpTasks + "?sort=other", link: `<a href="` + tpTasks + `?sort=number">По номеру</a>`, other: "Сначала новые", want: []int{16, 18, 17, 15}},
		{target: tpTasks + "?sort=", link: `<a href="` + tpTasks + `?sort=number">По номеру</a>`, other: "Сначала новые", want: []int{16, 18, 17, 15}},
		{target: tpTasks + "?milestone=M1&stage=queue", link: `<a href="` + tpTasks + `?milestone=M1&amp;stage=queue&amp;sort=number">По номеру</a>`,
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

	// Порядок «По номеру» несут переключатель и связки фильтров, сохраняя другой фильтр.
	byNumber := get(handler, tpTasks+"?milestone=M1&sort=number", owner, password).Body.String()
	for _, want := range []string{
		`<a href="` + tpTasks + `?milestone=M1">Сначала новые</a>`,
		`href="` + tpTasks + `?sort=number">Все вехи</a>`, `href="` + tpTasks + `?milestone=M1&amp;sort=number" class="active">Все стадии</a>`,
		`href="` + tpTasks + `?milestone=M1&amp;stage=queue&amp;sort=number">`,
	} {
		if !strings.Contains(byNumber, want) {
			t.Errorf("список по номеру не содержит %q", want)
		}
	}

	// По умолчанию ни одна связка порядка не несёт; переключатель предлагает порядок по номеру
	// и сохраняет веху.
	newest := get(handler, tpTasks+"?milestone=M1", owner, password).Body.String()
	for _, want := range []string{
		`<a href="` + tpTasks + `?milestone=M1&amp;sort=number">По номеру</a>`,
		`href="` + tpTasks + `?milestone=M1&amp;stage=queue">`, `href="` + tpTasks + `">Все вехи</a>`, `href="` + tpTasks + `?milestone=M1" class="active">Все стадии</a>`,
	} {
		if !strings.Contains(newest, want) {
			t.Errorf("список по умолчанию не содержит %q", want)
		}
	}

	// Пункт «Задачи» проекта не несёт ни фильтров, ни порядка, отмечен на каждой странице
	// списка и считает все задачи проекта; стадий и вех в навигации больше нет — они остались
	// фильтрами рабочей области.
	for _, page := range []string{byNumber, newest} {
		nav := between(t, page, `<nav aria-label="Навигация">`, `</nav>`)
		if active, hasCount, count := navItem(t, page, tpTasks); !active || !hasCount || count != "4" {
			t.Errorf("пункт «Задачи» проекта: открыт %v, счётчик %q (есть %v); want открыт со счётчиком 4", active, count, hasCount)
		}
		for _, unwanted := range []string{"stage=", "milestone=", "Очередь", "Выполнение", "M1"} {
			if strings.Contains(nav, unwanted) {
				t.Errorf("навигация содержит %q; want без пунктов стадий и вех", unwanted)
			}
		}
		if got := opened(t, page); got != 1 {
			t.Errorf("открытых пунктов навигации на странице списка = %d; want один", got)
		}
	}
}

// TestStateJSONOrdersTheTasksLikeThePage covers the model of the overview: the parameter sort is
// read by the same filterOf as the page — Sort is newest without the parameter and with an
// unknown or empty value, number with sort=number —, the tasks go in the order of the list,
// and every element carries the time of its appearance. The model of the tasks without a
// project reads the parameter at its own address the same way.
func TestStateJSONOrdersTheTasksLikeThePage(t *testing.T) {
	handler, path := panelFixture(t)
	retime(t, path, appeared)
	for _, tc := range []struct {
		target string
		sort   string
		want   []int
	}{
		{target: tpState, sort: SortNewest, want: []int{16, 18, 17, 15}},
		{target: tpState + "?sort=number", sort: SortNumber, want: []int{15, 16, 17, 18}},
		{target: tpState + "?sort=other", sort: SortNewest, want: []int{16, 18, 17, 15}},
		{target: tpState + "?sort=", sort: SortNewest, want: []int{16, 18, 17, 15}},
		{target: looseTasks + "/state.json?sort=number", sort: SortNumber, want: nil},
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
	if body := get(handler, tpState, owner, password).Body.String(); !strings.Contains(body,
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
// cause, as every error of reading is, whichever order is asked for — on every address that
// reads the tasks, the former address of the list included.
func TestUnreadableTimeOfAppearanceIs503WithTheCause(t *testing.T) {
	handler, path := panelFixture(t)
	db := connect(t, path)
	defer db.Close()
	if _, err := db.Exec(`UPDATE tasks SET created_at = 'не время' WHERE number = 15`); err != nil {
		t.Fatalf("created_at задачи 15: %v", err)
	}
	for _, target := range []string{"/", "/?sort=number", "/state.json", tpTasks, looseTasks, tpState} {
		got := get(handler, target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(body, "База недоступна") ||
			!strings.Contains(body, "чтение задач") || strings.Contains(body, "<!DOCTYPE") {
			t.Errorf("GET %s с неразбираемым временем = %d, %q; want 503 с причиной", target, got.Code, body)
		}
	}
}

// TestTheProjectsAreKeptApartOnTheirPages covers the fixture of two projects — a task with the
// number 7 in each — and a task without a project: the overview of a project holds its tasks,
// its milestones and its runs alone, the page of a project shows neither the task of the other
// project nor the task without a project, and /tasks shows the tasks without a project alone.
// The sync with GitHub and the slots are those of the installation on every page. The panel
// shows a project whatever its policy is: the paths of the policies of the fixture name no file.
func TestTheProjectsAreKeptApartOnTheirPages(t *testing.T) {
	handler, path := projectsFixture(t)
	first := get(handler, kmTasks, owner, password).Body.String()
	for _, want := range []string{"<h1>Задачи — MinistrBob/kilo-man</h1>", "#7 " + km7Title,
		"Активная веха: <strong>M2</strong>", "developer", "занято 3 из 3, свободно 0",
		"Последняя успешная сверка с GitHub"} {
		if !strings.Contains(first, want) {
			t.Errorf("страница первого проекта не содержит %q:\n%s", want, first)
		}
	}
	for _, unwanted := range []string{"#7 " + tp7Title, "#7 " + loose7Title, "M1", "reviewer", "Задача 15"} {
		if strings.Contains(first, unwanted) {
			t.Errorf("страница первого проекта содержит %q:\n%s", unwanted, first)
		}
	}
	second := get(handler, tpTasks, owner, password).Body.String()
	for _, want := range []string{"<h1>Задачи — example/tp</h1>", "#7 " + tp7Title, "#15 Задача 15", "#16 Задача 16",
		"#17 Задача 17", "#18 Подключена, но не выдана", "Активная веха: <strong>M1</strong>", "reviewer",
		"занято 3 из 3, свободно 0"} {
		if !strings.Contains(second, want) {
			t.Errorf("страница второго проекта не содержит %q:\n%s", want, second)
		}
	}
	for _, unwanted := range []string{"#7 " + km7Title, "#7 " + loose7Title, "M2", "developer"} {
		if strings.Contains(second, unwanted) {
			t.Errorf("страница второго проекта содержит %q:\n%s", unwanted, second)
		}
	}
	loose := get(handler, looseTasks, owner, password).Body.String()
	for _, want := range []string{"<h1>Задачи без проекта</h1>", "#7 " + loose7Title, "Активная веха: <strong>не названа</strong>",
		"Роли не запущены.", "занято 3 из 3, свободно 0"} {
		if !strings.Contains(loose, want) {
			t.Errorf("страница задач без проекта не содержит %q:\n%s", want, loose)
		}
	}
	for _, unwanted := range []string{"#7 " + km7Title, "#7 " + tp7Title, "#15", "#16", "#17", "#18", "M1", "M2"} {
		if strings.Contains(loose, unwanted) {
			t.Errorf("страница задач без проекта содержит %q:\n%s", unwanted, loose)
		}
	}
	assertNoSecrets(t, first+second+loose)

	// Модель чтения отбирает те же строки: обзор проекта — только его задачи, вехи и запуски;
	// дерево считает задачи каждого проекта и задачи без проекта.
	reader := readerOf(path)
	ctx := context.Background()
	km, tree, err := reader.Overview(ctx, Scope{Project: kmName}, Filter{})
	if err != nil || !reflect.DeepEqual(issueNumbers(km.Tasks), []int{7}) || km.Milestone != "M2" ||
		!reflect.DeepEqual(km.Milestones, []string{"M2"}) || len(km.Runs) != 1 || km.Runs[0].Role != "developer" ||
		km.Runs[0].Number != 7 || km.Nav.Tasks != 1 || tree.Project != kmName {
		t.Errorf("обзор %s = %+v, дерево %+v, %v; want задача 7, веха M2 и запуск developer одни", kmName, km, tree, err)
	}
	if !reflect.DeepEqual(tree, Tree{Projects: []Project{{Name: kmName, RepoID: "R2", Tasks: 1},
		{Name: tpName, RepoID: "R", Tasks: 5}}, Loose: 1, Project: kmName}) {
		t.Errorf("дерево = %+v; want два проекта по имени с их задачами и одна задача без проекта", tree)
	}
	tp, _, err := reader.Overview(ctx, Scope{Project: tpName}, Filter{})
	if err != nil || !reflect.DeepEqual(issueNumbers(tp.Tasks), []int{7, 18, 17, 16, 15}) ||
		!reflect.DeepEqual(tp.Milestones, []string{"M1"}) || len(tp.Runs) != 1 || tp.Runs[0].Role != "reviewer" ||
		tp.Nav.Tasks != 5 {
		t.Errorf("обзор %s: задачи %v, вехи %q, запуски %+v, %v; want пять задач, веха M1 и запуск reviewer", tpName,
			issueNumbers(tp.Tasks), tp.Milestones, tp.Runs, err)
	}
	without, tree, err := reader.Overview(ctx, Scope{}, Filter{})
	if err != nil || !reflect.DeepEqual(issueNumbers(without.Tasks), []int{7}) || len(without.Milestones) != 0 ||
		len(without.Runs) != 0 || without.Nav.Tasks != 1 || tree.Project != "" {
		t.Errorf("обзор задач без проекта: задачи %v, вехи %q, запуски %+v, проект %q, %v; want одна задача без вехи и запусков",
			issueNumbers(without.Tasks), without.Milestones, without.Runs, tree.Project, err)
	}
	if _, _, err := reader.Overview(ctx, Scope{Project: "example/unknown"}, Filter{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Обзор незарегистрированного проекта error = %v; want %v", err, store.ErrNotFound)
	}
}

// TestTheCardLeadsToTheTasksOfItsSetByTheBreadcrumbs covers the card of a task of a project and
// of a task without a project: the breadcrumbs name the project of the task and lead to its
// tasks; the card of a task without a project starts with the name of the page of these tasks.
func TestTheCardLeadsToTheTasksOfItsSetByTheBreadcrumbs(t *testing.T) {
	handler, _ := projectsFixture(t)
	list := get(handler, kmTasks, owner, password).Body.String() + get(handler, looseTasks, owner, password).Body.String()
	for _, tc := range []struct{ task, crumb string }{
		{task: "#7 " + km7Title, crumb: `<a href="` + kmTasks + `">MinistrBob/kilo-man</a> › <span class="current">#7 ` + km7Title},
		{task: "#7 " + loose7Title, crumb: `<a href="/tasks">Задачи без проекта</a> › <span class="current">#7 ` + loose7Title},
	} {
		page := get(handler, "/tasks/"+strconv.FormatInt(linked(t, list, tc.task), 10), owner, password)
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), tc.crumb) {
			t.Errorf("карточка %s = %d; want крошки %q:\n%s", tc.task, page.Code, tc.crumb, page.Body.String())
		}
	}
	card := get(handler, "/tasks/1", owner, password).Body.String()
	if !strings.Contains(card, `<a href="`+tpTasks+`">example/tp</a> › <span class="current">#15 Задача 15`) {
		t.Errorf("карточка задачи проекта не содержит крошек с именем проекта и ссылкой на его задачи:\n%s", card)
	}
}

// TestNavigationIsTheTreeOfTheProjectsAndCountsTheirTasks covers the tree of the navigation on
// the fixture of two projects with a task without a project: the caption «Проекты»; the names of
// the projects as texts — not links — with the items «Задачи», counting every task of the
// project, and «Настройки»; the item «Без проекта» with «Задачи» alone; «Настройки» of the
// program as the last item. The stages and the milestones left the tree for the filters of the
// working area. Exactly one item is marked as the open page on every page of the tree — «Задачи»
// of the project on its page and on the card of its task, «Задачи» of «Без проекта» on /tasks
// and on the card of a task without a project —, whatever the filters of the page are.
func TestNavigationIsTheTreeOfTheProjectsAndCountsTheirTasks(t *testing.T) {
	handler, _ := projectsFixture(t)
	body := get(handler, tpTasks, owner, password).Body.String()
	nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
	for _, want := range []string{
		`<p class="nav-caption">Проекты</p>`,
		`<li><span class="name">` + kmName + `</span>`,
		`<li><a href="` + kmTasks + `">Задачи<span class="count">1</span></a></li>`,
		`<li><a href="/projects/MinistrBob/kilo-man/settings">Настройки</a></li>`,
		`<li><span class="name">` + tpName + `</span>`,
		`<li><a href="` + tpTasks + `" aria-current="page">Задачи<span class="count">5</span></a></li>`,
		`<li><a href="/projects/example/tp/settings">Настройки</a></li>`,
		`<li><span class="name">Без проекта</span>`,
		`<li><a href="/tasks">Задачи<span class="count">1</span></a></li>`,
	} {
		if !strings.Contains(nav, want) {
			t.Errorf("дерево навигации не содержит %q:\n%s", want, nav)
		}
	}
	// Вложенные списки: список проектов, у каждого проекта и у «Без проекта» — свой список
	// подпунктов, и список с последним пунктом — «Настройки» программы. У «Без проекта» один
	// подпункт, настроек у него нет.
	if got := strings.Count(nav, "<ul>"); got != 5 || strings.Count(nav, "</ul>") != 5 || strings.Count(nav, "<li") != 9 {
		t.Errorf("в дереве списков %d и пунктов %d; want пять списков и девять пунктов:\n%s", got, strings.Count(nav, "<li"), nav)
	}
	if !strings.HasSuffix(nav, `</ul>`+"\n"+`<ul>`+"\n"+`<li><a href="/settings">Настройки</a></li>`+"\n</ul>"+"\n") {
		t.Errorf("дерево не заканчивается пунктом «Настройки» программы:\n%s", nav)
	}
	for _, unwanted := range []string{"Стадии", "Вехи", "/?stage=", "/?milestone=", `<a href="/projects/` + kmName + `"`,
		`<a href="/projects/` + tpName + `"`, `<a href="/tasks/settings">`} {
		if strings.Contains(nav, unwanted) {
			t.Errorf("дерево навигации содержит %q", unwanted)
		}
	}

	list := get(handler, kmTasks, owner, password).Body.String() + get(handler, looseTasks, owner, password).Body.String()
	kmID, looseID := linked(t, list, "#7 "+km7Title), linked(t, list, "#7 "+loose7Title)
	for _, tc := range []struct {
		target string
		open   string
		count  string
	}{
		{target: tpTasks, open: tpTasks, count: "5"},
		{target: tpTasks + "?milestone=M1&stage=queue&sort=number", open: tpTasks, count: "5"},
		{target: "/tasks/1", open: tpTasks, count: "5"},
		{target: kmTasks, open: kmTasks, count: "1"},
		{target: kmTasks + "?sort=number", open: kmTasks, count: "1"},
		{target: "/tasks/" + strconv.FormatInt(kmID, 10), open: kmTasks, count: "1"},
		{target: looseTasks, open: looseTasks, count: "1"},
		{target: looseTasks + "?stage=queue", open: looseTasks, count: "1"},
		{target: "/tasks/" + strconv.FormatInt(looseID, 10), open: looseTasks, count: "1"},
	} {
		page := get(handler, tc.target, owner, password).Body.String()
		active, hasCount, count := navItem(t, page, tc.open)
		if !active || !hasCount || count != tc.count {
			t.Errorf("пункт %s на %s: открыт %v, счётчик %q (есть %v); want открыт со счётчиком %s", tc.open, tc.target,
				active, count, hasCount, tc.count)
		}
		if got := opened(t, page); got != 1 {
			t.Errorf("открытых пунктов навигации на %s = %d; want один", tc.target, got)
		}
	}

	// Название программы ушло из панели навигации в верхнее меню своей записи: на базе одного
	// проекта в навигации нет строки «kilo-man».
	single, _ := panelFixture(t)
	nav = between(t, get(single, tpTasks, owner, password).Body.String(), `<nav aria-label="Навигация">`, `</nav>`)
	if strings.Contains(nav, "kilo-man") || strings.Contains(nav, "Без проекта") {
		t.Errorf("навигация на базе одного проекта содержит название программы или «Без проекта»:\n%s", nav)
	}
}

// markedItems returns the addresses of the items of the tree marked as the open page, in the
// order of the tree.
func markedItems(nav navigation) []string {
	var opened []string
	for _, project := range nav.Projects {
		for _, item := range []Item{project.Tasks, project.Settings} {
			if item.Active {
				opened = append(opened, item.URL)
			}
		}
	}
	if nav.Loose != nil && nav.Loose.Tasks.Active {
		opened = append(opened, nav.Loose.Tasks.URL)
	}
	if nav.Settings.Active {
		opened = append(opened, nav.Settings.URL)
	}
	return opened
}

// TestNavigationMarksTheItemOfTheOpenPageByItsAddress covers the open item of the tree by the
// address of the open page, for every item of the tree — the pages of the tasks and the cards
// are checked through the handler by TestNavigationIsTheTreeOfTheProjectsAndCountsTheirTasks;
// the pages of the settings and of the new project are served by their own records, so their
// marking is checked on the tree itself. Exactly one item is marked on a page of the tree —
// «Задачи» of its set, «Настройки» of its project or «Настройки» of the program —; a page
// outside the tree, as /projects/new, marks none.
func TestNavigationMarksTheItemOfTheOpenPageByItsAddress(t *testing.T) {
	tree := Tree{Projects: []Project{{Name: kmName, RepoID: "R2", Tasks: 1}, {Name: tpName, RepoID: "R", Tasks: 5}}, Loose: 1}
	for _, tc := range []struct {
		open   string
		marked []string
	}{
		{open: "/settings", marked: []string{"/settings"}},
		{open: "/projects/example/tp/settings", marked: []string{"/projects/example/tp/settings"}},
		{open: "/projects/MinistrBob/kilo-man/settings", marked: []string{"/projects/MinistrBob/kilo-man/settings"}},
		{open: tpTasks, marked: []string{tpTasks}},
		{open: kmTasks, marked: []string{kmTasks}},
		{open: looseTasks, marked: []string{looseTasks}},
		{open: "/projects/new", marked: nil},
		{open: "", marked: nil},
	} {
		if got := markedItems(navigationOf(tree, tc.open)); !reflect.DeepEqual(got, tc.marked) {
			t.Errorf("navigationOf(open %q) отметил %q; want %q", tc.open, got, tc.marked)
		}
	}
	// Без задач без проекта пункта «Без проекта» в дереве нет — и отметить его нельзя.
	without := navigationOf(Tree{Projects: tree.Projects}, looseTasks)
	if without.Loose != nil {
		t.Errorf("без задач без проекта дерево содержит пункт %+v; want пункта нет", without.Loose)
	}
	if got := markedItems(without); got != nil {
		t.Errorf("без задач без проекта на %s отмечены %q; want ни одного", looseTasks, got)
	}
}

// TestTheTasksWithoutAProjectReadTheFiltersAndTheOrder covers the parameters of the address of
// the tasks without a project on the installation of the mode M1: every task is without a
// project, the filters by the milestone and by the stage and the order by the number work there
// as on the address of a project, and the links of the page stand on /tasks.
func TestTheTasksWithoutAProjectReadTheFiltersAndTheOrder(t *testing.T) {
	handler, _ := looseFixture(t)
	for _, tc := range []struct {
		target string
		want   []int
	}{
		{target: looseTasks, want: []int{18, 17, 16, 15}},
		{target: looseTasks + "?sort=number", want: []int{15, 16, 17, 18}},
		{target: looseTasks + "?milestone=M1", want: []int{16, 15}},
		{target: looseTasks + "?stage=queue", want: []int{18}},
		{target: looseTasks + "?milestone=M1&stage=queue&sort=number", want: nil},
	} {
		page := get(handler, tc.target, owner, password)
		if page.Code != http.StatusOK {
			t.Errorf("GET %s = %d; want 200", tc.target, page.Code)
			continue
		}
		if rows := listed(t, page.Body.String()); !reflect.DeepEqual(rows, tc.want) {
			t.Errorf("GET %s: строки задач %v; want %v", tc.target, rows, tc.want)
		}
	}
	page := get(handler, looseTasks+"?milestone=M1&sort=number", owner, password).Body.String()
	for _, want := range []string{`<a href="` + looseTasks + `?milestone=M1">Сначала новые</a>`,
		`href="` + looseTasks + `?sort=number">Все вехи</a>`,
		`href="` + looseTasks + `?milestone=M1&amp;sort=number" class="active">Все стадии</a>`} {
		if !strings.Contains(page, want) {
			t.Errorf("GET %s?milestone=M1&sort=number не содержит %q", looseTasks, want)
		}
	}
}

// TestTheTasksWithoutAProjectWhenThereAreNone covers the address of the tasks without a project
// when there are none: the page answers 200 with an empty list, and the tree has no item «Без
// проекта» to mark — the record 006 stands the item only while there are such tasks —, so no
// item is marked there.
func TestTheTasksWithoutAProjectWhenThereAreNone(t *testing.T) {
	handler, _ := panelFixture(t)
	page := get(handler, looseTasks, owner, password)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "<h1>Задачи без проекта</h1>") ||
		!strings.Contains(body, "По фильтру задач нет.") || strings.Contains(body, `<a href="/tasks/`) {
		t.Errorf("GET %s без задач без проекта = %d; want 200 с пустым списком:\n%s", looseTasks, page.Code, body)
	}
	if nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`); strings.Contains(nav, "Без проекта") ||
		!strings.Contains(nav, `<a href="`+tpTasks+`">Задачи<span class="count">4</span></a>`) {
		t.Errorf("дерево без задач без проекта содержит «Без проекта» или не считает задачи проекта:\n%s", nav)
	}
	if got := opened(t, body); got != 0 {
		t.Errorf("открытых пунктов навигации на %s без задач без проекта = %d; want ни одного", looseTasks, got)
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
		`<nav aria-label="Хлебные крошки">`, `<a href="` + tpTasks + `">example/tp</a> › <span class="current">#15 Задача 15`,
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

	// Файла базы нет: 503 с причиной и следующим шагом, а не пустая страница и не паника —
	// на каждой странице, заглушка добавления проекта тоже читает дерево навигации.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/", "/tasks/1", "/state.json", tpTasks, looseTasks, "/projects/new"} {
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
	handler := panelOver(t, path)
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
	for _, target := range []string{"/", "/tasks/1", "/state.json", "/tasks/1/state.json", tpTasks, looseTasks} {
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
	if got := get(handler, tpTasks, owner, password); got.Code != http.StatusOK ||
		!strings.Contains(got.Body.String(), "#15 Задача 15") {
		t.Errorf("GET %s после миграции = %d; want 200 с задачами:\n%s", tpTasks, got.Code, got.Body.String())
	}
}

// A storage that cannot be opened costs 503 with the cause; the next request reads it once
// the coordinator has opened the database: the service never stops trying. The former address /
// leads to the tasks of the project the fixture registers then.
func TestStorageThatAppearsLaterIsReadOnTheNextRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	path := filepath.Join(dir, "km.sqlite")
	handler := panelOver(t, path)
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
	moved := get(handler, "/", owner, password)
	if moved.Code != http.StatusPermanentRedirect || moved.Header().Get("Location") != tpTasks {
		t.Errorf("GET / после создания базы = %d, Location %q; want 308 на %s", moved.Code, moved.Header().Get("Location"), tpTasks)
	}
	if got = get(handler, tpTasks, owner, password); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "#15 Задача 15") {
		t.Errorf("GET %s после создания базы = %d; want 200 с задачами:\n%s", tpTasks, got.Code, got.Body.String())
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

// TestPagesAreBuiltByOneLayout covers the layout: every page — the list of a project, the list
// of the tasks without a project and the card — is built by one layout with the top menu, the
// tree of the navigation and the working area; the page sets only the content of the working
// area. The tree begins with the caption «Проекты», the name of the program is not in the panel
// — it stands in the top menu, covered by its own test —; the titles of the pages stay. The
// pages of tasks are the root of the panel: they begin with their heading and have no
// breadcrumbs. There is no form of the exit and no word «Выйти»: the entry stays the dialogue
// of the browser.
func TestPagesAreBuiltByOneLayout(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, tc := range []struct{ target, title, heading string }{
		{tpTasks, "<title>kilo-man — задачи — example/tp</title>", "<h1>Задачи — example/tp</h1>"},
		{"/tasks/1", "<title>kilo-man — задача #15</title>", ""},
	} {
		body := get(handler, tc.target, owner, password).Body.String()
		if !strings.Contains(body, tc.title) {
			t.Errorf("GET %s не содержит %q", tc.target, tc.title)
		}
		if !strings.Contains(body, `<link rel="stylesheet" href="/assets/panel.css">`) {
			t.Errorf("GET %s не связывает таблицу стилей", tc.target)
		}
		for _, unwanted := range []string{"<form", "Выйти"} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s содержит %q; want без формы выхода и слова «Выйти»", tc.target, unwanted)
			}
		}
		nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
		if line := firstLine(nav); !strings.Contains(line, "Проекты") || strings.Contains(line, "<li") || strings.Contains(line, "kilo-man") {
			t.Errorf("GET %s: первая строка навигации %q; want подпись «Проекты» над пунктами, без названия программы", tc.target, line)
		}
		work := between(t, body, "<main>", "</main>")
		if navAt, mainAt := strings.Index(body, `<nav aria-label="Навигация">`), strings.Index(body, "<main>"); navAt < 0 || mainAt < 0 || navAt > mainAt {
			t.Errorf("GET %s: навигация не идёт перед рабочей областью", tc.target)
		}
		switch tc.target {
		case tpTasks:
			if line := firstLine(work); line != tc.heading {
				t.Errorf("GET %s: первая строка рабочей области %q; want %s", tc.target, line, tc.heading)
			}
			if strings.Contains(work, "kilo-man") {
				t.Errorf("GET %s: рабочая область повторяет название программы", tc.target)
			}
			if strings.Contains(body, `aria-label="Хлебные крошки"`) {
				t.Errorf("GET %s содержит хлебные крошки; want без них на корне панели", tc.target)
			}
		case "/tasks/1":
			if line := firstLine(work); !strings.HasPrefix(line, "<nav") || !strings.Contains(line, `aria-label="Хлебные крошки"`) {
				t.Errorf("GET %s: первая строка рабочей области %q; want хлебные крошки", tc.target, line)
			}
		}
	}
	// Страница задач без проекта — тоже корневая, со своим заголовком и названием в <title>.
	loose, _ := looseFixture(t)
	body := get(loose, looseTasks, owner, password).Body.String()
	work := between(t, body, "<main>", "</main>")
	if !strings.Contains(body, "<title>kilo-man — задачи без проекта</title>") || firstLine(work) != "<h1>Задачи без проекта</h1>" ||
		strings.Contains(body, `aria-label="Хлебные крошки"`) {
		t.Errorf("GET /tasks: заголовок или крошки не те; want корневая страница «Задачи без проекта»:\n%s", body)
	}
}

// TestTheTopMenuIsTheFirstElementOfTheBodyOnEveryPage covers the top menu on every page of the
// panel: <header> is the first element of the body and stands before the navigation panel and
// the working area; on the left it holds the name of the program — the link to / —, after it
// the menu «Проекты» — a details without JavaScript with the one item «Добавить новый проект»,
// the link to /projects/new —, and on the right the text «Login». The top menu is not the top
// bar of the record of the entry: it holds no breadcrumbs.
func TestTheTopMenuIsTheFirstElementOfTheBodyOnEveryPage(t *testing.T) {
	for _, fixture := range panelPages(t) {
		t.Run(fixture.name, func(t *testing.T) {
			got := get(panelOver(t, fixture.path), fixture.target, owner, password)
			if got.Code != http.StatusOK {
				t.Fatalf("GET %s = %d; want 200", fixture.target, got.Code)
			}
			assertTopMenu(t, got.Body.String())
		})
	}
}

// assertTopMenu checks the top menu of the page and returns it: <header> is the first element
// of the body — only the line break stands between it and <body> — and the only one; it stands
// before the navigation panel and the working area. From the left: the name of the program as
// the link to /, the menu «Проекты» — a details whose submenu holds the one link «Добавить
// новый проект» to /projects/new —, the text «Login» to the right of the menu. The two links
// are the only ones of the menu, and it holds no breadcrumbs — neither the element, nor the
// separator and the class of the last crumb.
func assertTopMenu(t *testing.T, body string) string {
	t.Helper()
	if at := strings.Index(body, "<body>"); at < 0 || !strings.HasPrefix(body[at:], "<body>\n<header>") {
		t.Errorf("тело страницы не начинается с <header>:\n%s", body)
	}
	if got := strings.Count(body, "<header"); got != 1 {
		t.Errorf("элементов <header> на странице %d; want один", got)
	}
	top, nav, main := strings.Index(body, "<header>"), strings.Index(body, `<nav aria-label="Навигация">`), strings.Index(body, "<main>")
	if top < 0 || nav < top || main < nav {
		t.Errorf("<header>, навигация и рабочая область стоят на %d, %d и %d; want верхнее меню раньше навигации и рабочей области",
			top, nav, main)
	}
	menu := between(t, body, "<header>", "</header>")
	name, details, login := strings.Index(menu, `<a href="/">kilo-man</a>`), strings.Index(menu, "<details>"), strings.Index(menu, "Login")
	if name < 0 || details < name || login < details {
		t.Errorf("название программы, меню «Проекты» и «Login» стоят на %d, %d и %d; want слева название, за ним меню, справа «Login»:\n%s",
			name, details, login, menu)
	}
	if item := between(t, menu, "<details>", "</details>"); !strings.Contains(item, "<summary>Проекты</summary>") ||
		!strings.Contains(item, `<a href="/projects/new">Добавить новый проект</a>`) {
		t.Errorf("подменю «Проекты» не содержит summary и ссылку «Добавить новый проект» на /projects/new:\n%s", item)
	}
	if got := strings.Count(menu, "<a "); got != 2 {
		t.Errorf("ссылок в верхнем меню %d; want две — название программы и «Добавить новый проект»:\n%s", got, menu)
	}
	for _, unwanted := range []string{`aria-label="Хлебные крошки"`, "›", `class="current"`} {
		if strings.Contains(menu, unwanted) {
			t.Errorf("верхнее меню содержит %q; want без хлебных крошек:\n%s", unwanted, menu)
		}
	}
	return menu
}

// TestTheNewProjectIsAStubThatNamesTheConnectCommand covers the address of the item «Добавить
// новый проект» of the top menu: the page is the stub in the layout — behind the credentials,
// as every route —, it says that the panel creates no project yet and names the command
// connect and the record that brings the creation, M4-08; it holds no form of the creation.
// The page stands in the layout with the tree of the registered projects and is outside the
// tree: no item is marked on it, whatever projects are registered, and it has no breadcrumbs —
// like the page that says no project is registered.
func TestTheNewProjectIsAStubThatNamesTheConnectCommand(t *testing.T) {
	handler, _ := projectsFixture(t)
	got := get(handler, newProjectAddress, owner, password)
	body := got.Body.String()
	if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET %s = %d, %q; want 200 text/html:\n%s", newProjectAddress, got.Code, got.Header().Get("Content-Type"), body)
	}
	for _, want := range []string{
		"<title>kilo-man — добавление проекта</title>", `<link rel="stylesheet" href="/assets/panel.css">`,
		"<h1>Добавление проекта</h1>",
		"Создание проекта в панели пока не реализовано. Чтобы подключить ТП, подготовьте файл политики и выполните команду " +
			"<code>kilo-man connect --db … --policy …</code> — порядок в docs/deploy.md. Создание проекта в панели — задача M4-08.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("заглушка не содержит %q:\n%s", want, body)
		}
	}
	assertTopMenu(t, body)
	if line := firstLine(between(t, body, "<main>", "</main>")); line != "<h1>Добавление проекта</h1>" {
		t.Errorf("первая строка рабочей области %q; want <h1>Добавление проекта</h1>", line)
	}
	if strings.Contains(body, `aria-label="Хлебные крошки"`) {
		t.Errorf("заглушка содержит хлебные крошки; want корневая страница")
	}
	for _, unwanted := range []string{"<form", "<input", "<button"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("заглушка содержит %q; want без формы создания — проект регистрирует команда connect", unwanted)
		}
	}
	// Дерево навигации — проекты фикстуры; страница вне дерева, отмеченного пункта нет.
	tree := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
	for _, want := range []string{kmName, tpName, "Без проекта"} {
		if !strings.Contains(tree, want) {
			t.Errorf("дерево навигации заглушки не содержит %q:\n%s", want, tree)
		}
	}
	if marked := opened(t, body); marked != 0 {
		t.Errorf("открытых пунктов навигации на заглушке %d; want ни одного", marked)
	}
	// Страница перезагружается, как остальные: дерево навигации на ней следует базе.
	if seconds := refresh.FindStringSubmatch(body); seconds == nil {
		t.Errorf("на заглушке нет автообновления:\n%s", body)
	}
	assertNoSecrets(t, body)
}

// TestCardPageShowsTheBreadcrumbsBeforeTheTask covers the breadcrumbs of the card: the first
// line of the working area, before the heading of the task, with the link to the tasks of the
// project of the task and the task as the last link — text; the former link «← Все задачи» is
// gone.
func TestCardPageShowsTheBreadcrumbsBeforeTheTask(t *testing.T) {
	handler, _ := panelFixture(t)
	body := get(handler, "/tasks/1", owner, password).Body.String()
	work := between(t, body, "<main>", "</main>")
	crumbs := between(t, body, `<nav aria-label="Хлебные крошки">`, `</nav>`)
	if !strings.Contains(crumbs, `<a href="`+tpTasks+`">example/tp</a> › <span class="current">#15 Задача 15`) {
		t.Errorf("крошки = %q; want «example/tp» ссылкой на задачи проекта и задача последним звеном-текстом", crumbs)
	}
	if heading := strings.Index(work, "<h1>"); heading < 0 || strings.Index(work, "Хлебные крошки") > heading {
		t.Errorf("крошки идут после заголовка задачи; want первой строкой рабочей области")
	}
	if strings.Contains(body, "← Все задачи") {
		t.Errorf("карточка содержит прежнюю ссылку «← Все задачи»")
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
	waiting := panelOver(t, path)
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
	for _, target := range []string{tpTasks, "/tasks", "/tasks/1", "/projects/new"} {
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

// TestTheBundleIsServedByThePanelBehindTheCredentials covers the bundle of the panel — the
// application the owner's browser runs, built from ui/ (record 008): main.js and main.css are
// answered by the panel with the headers of the pages and the bytes of the committed files;
// another name under /assets is 404, the embedded document of the bundle included. The bundle
// is self-sufficient: main.js names no http(s) address as a resource and imports nothing
// dynamically — the file is one —, main.css has no @import and no http address; neither has
// a web font, and main.js carries no <style> and no style= — the styles of the components
// leave as the external file, the policy allows no inline one.
func TestTheBundleIsServedByThePanelBehindTheCredentials(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, tc := range []struct{ target, contentType, file string }{
		{target: "/assets/main.js", contentType: "text/javascript; charset=utf-8", file: "static/main.js"},
		{target: "/assets/main.css", contentType: "text/css; charset=utf-8", file: "static/main.css"},
	} {
		got := get(handler, tc.target, owner, password)
		committed, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("файл бандла %s: %v", tc.file, err)
		}
		if got.Code != http.StatusOK || got.Header().Get("Content-Type") != tc.contentType ||
			got.Header().Get("Cache-Control") != "no-store" || got.Body.String() != string(committed) {
			t.Errorf("GET %s = %d, %q, %d байт; want 200 %s с заголовками страниц и байтами %s",
				tc.target, got.Code, got.Header().Get("Content-Type"), got.Body.Len(), tc.contentType, tc.file)
		}
	}
	for _, unwanted := range []string{`src="http`, `src='http`, `href="http`, `href='http`,
		"url(http", "url('http", `url("http`, "import(", "<style", "style="} {
		if strings.Contains(string(bundleScript), unwanted) {
			t.Errorf("main.js содержит %q; want без внешних ресурсов, динамических импортов и своего стиля", unwanted)
		}
	}
	for _, unwanted := range []string{"@import", "url(http", "@font-face"} {
		if strings.Contains(string(bundleStyle), unwanted) {
			t.Errorf("main.css содержит %q; want без внешних ресурсов и веб-шрифтов", unwanted)
		}
	}
	for _, other := range []string{"/assets/other.js", "/assets/index.html", "/assets/main.js.map"} {
		if got := get(handler, other, owner, password); got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", other, got.Code)
		}
	}
	if len(indexHTML) == 0 {
		t.Error("встроенный документ index.html не встроен")
	}
}

// modelAddresses are the addresses of the models the embedded document names: the tasks and the
// cards of a project and of the tasks without a project, and the models of the settings of the
// record 006. The ones with a placeholder are patterns the owner fills in; the panel answers
// the others as they are.
var modelAddresses = []string{"/projects/<owner>/<name>/state.json", "/tasks/state.json",
	"/tasks/<id>/state.json", "/projects/<owner>/<name>/settings.json", "/settings.json"}

// TestTheEmbeddedDocumentLoadsTheBundleAndNamesTheAddressesOfTheModels covers the embedded
// document of the bundle (record 008, sections 1, 2 and 4) — the one HTML the panel is to
// answer at the addresses of the pages: the record 008-4 and 008-5 put it there. It holds no
// data of the pages and no style or script of its own; it connects the style sheet and the
// module of the bundle; and it names the addresses of the models twice — in the root element,
// under the text the owner reads while the bundle has not loaded — the application replaces
// the content at its start —, and in <noscript>, for the browser with JavaScript off, with the
// text of the owner's decision. In the document and in main.js there is no <style> and no
// style=, so no inline style meets the policy that allows none; in the document the angles of
// the patterns are escaped, as the markup needs.
func TestTheEmbeddedDocumentLoadsTheBundleAndNamesTheAddressesOfTheModels(t *testing.T) {
	document := string(indexHTML)
	if !strings.HasPrefix(document, "<!DOCTYPE html>") {
		t.Errorf("встроенный документ начинается с %q; want <!DOCTYPE html>", firstLine(document))
	}
	head := between(t, document, "<head>", "</head>")
	for _, want := range []string{`<meta charset="utf-8">`, `<meta name="viewport"`, "<title>",
		`<link rel="stylesheet" href="/assets/main.css">`} {
		if !strings.Contains(head, want) {
			t.Errorf("<head> встроенного документа не содержит %q:\n%s", want, head)
		}
	}
	body := between(t, document, "<body>", "</body>")
	root := between(t, document, `<div id="app">`, "</div>")
	noscript := between(t, document, "<noscript>", "</noscript>")
	for _, want := range []string{"Загрузка панели…", "Данные открыты напрямую"} {
		if !strings.Contains(root, want) {
			t.Errorf("корневой элемент встроенного документа не содержит %q:\n%s", want, root)
		}
	}
	// Текст <noscript> — от первого слова до последнего: решение владельца записи 008 (В2).
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(noscript), "</p>"))
	if !strings.HasPrefix(text, "<p>Для работы панели нужен JavaScript. Данные открыты напрямую: "+
		"модели задач и карточек — по адресам ") ||
		!strings.HasSuffix(text, ". Правка настроек из панели без JavaScript недоступна.") {
		t.Errorf("<noscript> встроенного документа без текста решения владельца:\n%s", noscript)
	}
	// Адреса названы в экранированной форме: разметка не принимает уголки образца за тег.
	escaped := html.EscapeString
	for _, address := range modelAddresses {
		for _, part := range []string{root, noscript} {
			if !strings.Contains(part, escaped(address)) ||
				(escaped(address) != address && strings.Contains(part, address)) {
				t.Errorf("встроенный документ называет адрес модели %s не так, как требует разметка:\n%s", address, part)
			}
		}
	}
	if !strings.Contains(noscript, "&lt;owner&gt;") || !strings.Contains(noscript, "&lt;name&gt;") ||
		!strings.Contains(noscript, "&lt;id&gt;") {
		t.Errorf("<noscript> без экранированных уголков адресов:\n%s", noscript)
	}
	// Адреса ведут на модели: ссылка — на адрес без образца; моделей с образцом ссылка не имеет.
	for _, link := range regexp.MustCompile(`<a href="([^"]+)">`).FindAllStringSubmatch(document, -1) {
		if !slices.Contains(modelAddresses, link[1]) {
			t.Errorf("встроенный документ ссылается на %q; want адрес модели без образца", link[1])
		}
	}
	const script = `<script type="module" src="/assets/main.js">`
	if strings.Count(document, "<script") != 1 || !strings.Contains(body, script) ||
		strings.Index(body, script) < strings.Index(body, `</div>`) {
		t.Errorf("встроенный документ не подключивает %s после корневого элемента:\n%s", script, body)
	}
	// Ни в документе, ни в main.js нет своего стиля; в документе нет и внешнего ресурса.
	for _, unwanted := range []string{"<style", "style=", "http"} {
		if strings.Contains(document, unwanted) {
			t.Errorf("встроенный документ содержит %q; want без своего стиля и внешних ресурсов", unwanted)
		}
	}
	for _, unwanted := range []string{"<style", "style="} {
		if strings.Contains(string(bundleScript), unwanted) {
			t.Errorf("main.js содержит %q; want без <style> и style=", unwanted)
		}
	}
	// Данных страниц в документе нет: их рисует приложение по моделям.
	for _, data := range []string{"Активная веха", tpName, kmName, "Задача 15"} {
		if strings.Contains(document, data) {
			t.Errorf("встроенный документ содержит данные страниц %q", data)
		}
	}
}

// mediaBlocks returns the bodies of the blocks @media of the style sheet — from the brace that
// opens the block to the one that closes it.
func mediaBlocks(css string) []string {
	var bodies []string
	for at := 0; ; {
		open := strings.Index(css[at:], "@media")
		if open < 0 {
			return bodies
		}
		from := strings.Index(css[at+open:], "{")
		if from < 0 {
			return bodies
		}
		from += at + open
		depth := 0
		for i := from; i < len(css); i++ {
			switch css[i] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					bodies = append(bodies, css[from+1:i])
					at = i + 1
				}
			}
			if depth == 0 {
				break
			}
		}
		if depth > 0 {
			return bodies
		}
	}
}

// TestTheStyleSheetLaysOutTheTopMenu covers the style sheet of the top menu: the rules of the
// menu, of its submenu and of the hint of «Login», shown on hover and on focus; the rule
// @media for <header> — from 360 CSS-pixels the menu needs no horizontal scrolling and the
// submenu opens downwards. The view itself is taken by the owner on the stand.
func TestTheStyleSheetLaysOutTheTopMenu(t *testing.T) {
	css := string(styleSheet)
	// Правило @media для <header>: селектор header стоит в теле блока, открывающегося @media.
	rule := false
	for _, block := range mediaBlocks(css) {
		if strings.Contains(block, "header") {
			rule = true
		}
	}
	if !rule {
		t.Errorf("в таблице стилей нет правила @media для <header>:\n%s", css)
	}
	for _, want := range []string{"header {", "header details ul", ".login:hover .hint", ".login:focus .hint"} {
		if !strings.Contains(css, want) {
			t.Errorf("таблица стилей не содержит %q — правило верхнего меню", want)
		}
	}
}

// TestEveryAnswerCarriesTheContentSecurityPolicy covers the header of the policy on every answer
// — the pages, the data, the style sheet, the bundle and the errors, with the credentials and
// without them: the style, the script and the connections of the panel come from the panel
// itself only — the bundle of the application (record 008) and the models it reads —, and no
// frame, foreign base or foreign form is allowed. The value is the one of the record, verbatim:
// a change of a directive fails here.
func TestEveryAnswerCarriesTheContentSecurityPolicy(t *testing.T) {
	handler, _ := panelFixture(t)
	const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	for _, target := range []string{"/", tpTasks, looseTasks, "/tasks/1", "/state.json", "/tasks/1/state.json",
		"/projects/new", "/api/tree.json", "/assets/panel.css", "/assets/main.js", "/assets/main.css",
		"/assets/other.css", "/tasks/999", "/projects/example/unknown/tasks"} {
		for _, got := range []*httptest.ResponseRecorder{get(handler, target), get(handler, target, owner, password)} {
			if got.Header().Get("Content-Security-Policy") != policy {
				t.Errorf("GET %s: CSP = %q; want %q", target, got.Header().Get("Content-Security-Policy"), policy)
			}
		}
	}
}

// TestStateJSONCarriesTheCountersOfTheNavigation covers the model of the overview on the fixture
// of two projects: beside the former fields — the set of the fields is the former one — it carries
// the counters of the navigation with the names of the fields of Go, as the models have no tags,
// and the counters are counted within the set of the page: the project, or the tasks without a
// project. Under a chosen milestone the counters of the stages count its tasks of the project.
func TestStateJSONCarriesTheCountersOfTheNavigation(t *testing.T) {
	handler, _ := projectsFixture(t)
	for _, tc := range []struct{ target, want string }{
		{target: tpState, want: `"Nav":{"Tasks":5,"Stages":[{"Stage":"queue","Count":2},{"Stage":"developing","Count":1},` +
			`{"Stage":"waiting-pr","Count":0},{"Stage":"waiting-pr-ci","Count":1}`},
		{target: tpState + "?milestone=M1", want: `"Nav":{"Tasks":5,"Stages":[{"Stage":"queue","Count":0},{"Stage":"developing","Count":0},` +
			`{"Stage":"waiting-pr","Count":0},{"Stage":"waiting-pr-ci","Count":1}`},
		{target: "/projects/MinistrBob/kilo-man/state.json", want: `"Nav":{"Tasks":1,"Stages":[{"Stage":"queue","Count":0},{"Stage":"developing","Count":1}`},
		{target: looseTasks + "/state.json", want: `"Nav":{"Tasks":1,"Stages":[{"Stage":"queue","Count":1},{"Stage":"developing","Count":0}`},
	} {
		got := get(handler, tc.target, owner, password)
		var model map[string]json.RawMessage
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &model) != nil {
			t.Errorf("GET %s = %d, %s; want 200 с моделью обзора", tc.target, got.Code, got.Body.String())
			continue
		}
		var fields []string
		for field := range model {
			fields = append(fields, field)
		}
		slices.Sort(fields)
		if !strings.Contains(got.Body.String(), tc.want) {
			t.Errorf("GET %s = %s; want счётчики навигации %q", tc.target, got.Body.String(), tc.want)
		}
		if !reflect.DeepEqual(fields, []string{"Filter", "Milestone", "Milestones", "Nav", "Runs", "Slots", "Sync", "Tasks"}) {
			t.Errorf("GET %s: поля модели %v; want прежний состав", tc.target, fields)
		}
	}
}

// TestTreeJSONCarriesTheTreeOfTheNavigation covers the model of the tree of the navigation at
// its own address (record 008, section 3, point 2): the application of the panel draws the tree
// and the top menu on every page by it, so the address answers 200 application/json behind the
// credentials with the model Tree as every page reads it — the registered projects by name with
// the number of their tasks and the number of the tasks without a project, under the names of
// the fields of Go — and with no project of a page: the address shows no set of tasks. The
// composition is the one the tree of the navigation is built of, so the counters of the two do
// not diverge. The reading is the one of Reader.Tree — no new query of the store, one
// connection for reading only: the database is the same after the answer —, and the panel
// reaches no GitHub. A storage that cannot be opened is 503 with the cause, as on every page.
func TestTreeJSONCarriesTheTreeOfTheNavigation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture func(*testing.T) (http.Handler, string)
		want    string
	}{
		{name: "two projects and a task without a project", fixture: projectsFixture, want: `{"Projects":[` +
			`{"Name":"MinistrBob/kilo-man","RepoID":"R2","Tasks":1},{"Name":"example/tp","RepoID":"R","Tasks":5}],"Loose":1,"Project":""}`},
		{name: "no project registered", fixture: looseFixture, want: `{"Projects":[],"Loose":4,"Project":""}`},
		{name: "neither project nor task", fixture: emptyFixture, want: `{"Projects":[],"Loose":0,"Project":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, path := tc.fixture(t)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("база до запроса: %v", err)
			}
			got := get(handler, "/api/tree.json", owner, password)
			if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
				got.Header().Get("Cache-Control") != "no-store" || got.Body.String() != tc.want+"\n" {
				t.Fatalf("GET /api/tree.json = %d, %q, %s; want 200 application/json с деревом %s", got.Code,
					got.Header().Get("Content-Type"), got.Body.String(), tc.want)
			}
			// Соединение только для чтения: файл базы после ответа тот же.
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Errorf("база после GET /api/tree.json изменилась: %v, %d байт до и %d после", err, len(before), len(after))
			}
		})
	}

	// То же дерево, из которого страницы строят навигацию: проекты по именам в том же порядке и
	// с теми же счётчиками, задачи без проекта — их числом; проект страницы не назван.
	handler, path := projectsFixture(t)
	tree, err := readerOf(path).Tree(context.Background())
	if err != nil {
		t.Fatalf("Tree() error = %v", err)
	}
	var model Tree
	if got := get(handler, "/api/tree.json", owner, password); json.Unmarshal(got.Body.Bytes(), &model) != nil ||
		!reflect.DeepEqual(model, tree) {
		t.Errorf("GET /api/tree.json = %s; want дерево чтения %+v", got.Body.String(), tree)
	}
	nav := navigationOf(tree, "")
	if len(model.Projects) != len(nav.Projects) || (nav.Loose != nil) != (model.Loose > 0) {
		t.Fatalf("дерево JSON %+v не сходится с навигацией %+v", model, nav)
	}
	for i, project := range nav.Projects {
		if project.Name != model.Projects[i].Name || project.Tasks.Count != model.Projects[i].Tasks {
			t.Errorf("проект навигации %q с %d задачами; want %q с %d — как в дереве JSON", project.Name,
				project.Tasks.Count, model.Projects[i].Name, model.Projects[i].Tasks)
		}
	}

	// Базы нет: 503 с причиной и следующим шагом — как на страницах, текстом без разметки.
	absent := panelOver(t, filepath.Join(t.TempDir(), "later", "km.sqlite"))
	if got := get(absent, "/api/tree.json", owner, password); got.Code != http.StatusServiceUnavailable ||
		!strings.Contains(got.Body.String(), "База недоступна") || !strings.Contains(got.Body.String(), "запустите его") {
		t.Errorf("GET /api/tree.json без базы = %d, %q; want 503 с причиной", got.Code, got.Body.String())
	}
}
