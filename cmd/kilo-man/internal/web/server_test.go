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
	// tpSettings is the model of the settings of the project; the page at the address without the
	// suffix — tpPage, saving_test.go — is the document the application draws by it (record 008-5).
	tpSettings = "/projects/example/tp/settings.json"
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
	return handlerOver(t, readerOf(path))
}

// handlerOver returns the handler over the reader with the owner of the fixtures.
func handlerOver(t *testing.T, reader *Reader) http.Handler {
	t.Helper()
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	return Handler(reader, auth)
}

// panelPage is the database of a fixture of the panel with one page it serves: the name of
// the page in the tests and its address.
type panelPage struct {
	name   string
	path   string
	target string
}

// panelPages returns every page of the panel over the databases of the fixtures: the fixture
// of two projects with a task without a project — the list of the first project, the card of the
// task 1, the stub of the new project and the two pages of the settings —, the installation of
// the mode M1 — the list of the tasks without a project — and the database without a project and
// without a task — the page «Проекты не зарегистрированы». A test builds the handler over the
// path by its own: panelOver serves the owner of the fixtures.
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
		{name: "project settings", path: projects, target: tpPage},
		{name: "program settings", path: projects, target: settingsAddress},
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

// assertDocument checks that the answer is the embedded document of the panel — the one HTML
// the addresses of the pages serve (record 008, section 3): 200 text/html, the body is the
// document with the bundle, and the page does not reload itself — the application re-reads the
// model.
func assertDocument(t *testing.T, got *httptest.ResponseRecorder) {
	t.Helper()
	body := got.Body.String()
	if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
		t.Errorf("= %d, %q; want 200 text/html — встроенный документ:\n%s", got.Code, got.Header().Get("Content-Type"), body)
		return
	}
	if body != string(indexHTML) {
		t.Errorf("тело ответа — не встроенный документ:\n%s", body)
	}
	for _, want := range []string{`<script type="module" src="/assets/main.js">`, `<link rel="stylesheet" href="/assets/main.css">`} {
		if !strings.Contains(body, want) {
			t.Errorf("документ не содержит %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `http-equiv="refresh"`) || strings.Contains(body, "<meta http-equiv") {
		t.Errorf("документ содержит тег обновления — страницы больше не перезагружаются:\n%s", body)
	}
	// Единственный скрипт документа — бандл приложения; иного JavaScript панель не несёт.
	if got := strings.Count(body, "<script"); got != 1 {
		t.Errorf("скриптов в документе %d; want один — бандл:\n%s", got, body)
	}
}

// assertText checks that the answer is the status with the text, and nothing of a page: the
// document is not served when the model of the address is not found or cannot be read.
func assertText(t *testing.T, got *httptest.ResponseRecorder, status int, text string) {
	t.Helper()
	if got.Code != status || !strings.Contains(got.Body.String(), text) ||
		strings.Contains(got.Body.String(), "<!DOCTYPE") || strings.Contains(got.Body.String(), "/assets/main.js") {
		t.Errorf("= %d, %q; want %d текстом %q без документа", got.Code, got.Body.String(), status, text)
	}
}

// sorted returns the numbers in the ascending order: a filter selects tasks, whatever order
// the model puts them in — the order has its own test.
func sorted(numbers []int) []int {
	ordered := append([]int(nil), numbers...)
	slices.Sort(ordered)
	return ordered
}

// TestEveryRouteAsksForTheCredentials covers every route of the panel: without the credentials
// of the owner — and with wrong ones — the answer is 401 with the request of the login and no
// content; with them the former address of the list answers 308, a project that is not
// registered — 404, and the rest — 200, the stub of the new project and the two pages of the
// settings included (record 008-5): they answer the document the application draws by the models
// of the settings. The assets are the bundle alone (record 008, section 2): main.js and main.css
// are 200, the former style sheet of the pages of the settings and any other name are 404 —
// behind the credentials, as the login is asked on every route, the ones that do not exist
// included.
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
		{target: tpSettings, code: http.StatusOK},
		{target: tpPage, code: http.StatusOK},
		{target: "/projects/new", code: http.StatusOK},
		{target: looseTasks, code: http.StatusOK},
		{target: looseTasks + "/state.json", code: http.StatusOK},
		{target: "/tasks/1", code: http.StatusOK},
		{target: "/tasks/1/state.json", code: http.StatusOK},
		{target: "/api/tree.json", code: http.StatusOK},
		{target: "/settings.json", code: http.StatusOK},
		{target: settingsAddress, code: http.StatusOK},
		{target: "/assets/panel.css", code: http.StatusNotFound},
		{target: "/assets/main.js", code: http.StatusOK},
		{target: "/assets/main.css", code: http.StatusOK},
		{target: "/projects/example/unknown/tasks", code: http.StatusNotFound},
		{target: "/projects/example/unknown/state.json", code: http.StatusNotFound},
		{target: "/projects/example/unknown/settings.json", code: http.StatusNotFound},
		{target: "/projects/example/unknown/settings", code: http.StatusNotFound},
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
	// The POST of the saving of the settings at the addresses of the pages asks for the login the
	// same way; with the credentials a form without the version is 409 by JSON (saving_test.go).
	for _, target := range []string{tpPage, settingsAddress} {
		for _, credentials := range [][2]string{{"", ""}, {owner, "wrong"}} {
			if got := post(handler, target, "label=%22x%22", nil, credentials[0], credentials[1]); got.Code != http.StatusUnauthorized {
				t.Errorf("POST %s без входа = %d, %q; want 401", target, got.Code, got.Body.String())
			}
		}
		if got := post(handler, target, "label=%22x%22", nil, owner, password); got.Code != http.StatusConflict {
			t.Errorf("POST %s с учётными данными = %d, %q; want 409 — форма без версии", target, got.Code, got.Body.String())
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
// with the parameters kept; their page and their tree — «Без проекта» with «Задачи» counting
// every task and «Настройки» of the program alone — the application draws by tree.json and the
// model (NavTree.test.ts and Tasks.test.ts of ui/). When there is neither a project nor a task,
// / answers the document — the application draws «Проекты не зарегистрированы» by the tree, with
// the text about the command connect and the link «Добавить новый проект» (NoProjects.test.ts)
// —, and /state.json is 404.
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
	assertDocument(t, get(handler, looseTasks, owner, password))
	state := get(handler, looseTasks+"/state.json", owner, password)
	if state.Code != http.StatusOK || !strings.Contains(state.Header().Get("Content-Type"), "application/json") {
		t.Errorf("GET %s/state.json = %d, %q; want 200 application/json", looseTasks, state.Code, state.Header().Get("Content-Type"))
	}

	empty, _ := emptyFixture(t)
	assertDocument(t, get(empty, "/", owner, password))
	// Дерево без проектов и задач: только «Настройки» программы — приложение рисует его по модели.
	tree := get(empty, "/api/tree.json", owner, password)
	var shown Tree
	if tree.Code != http.StatusOK || json.Unmarshal(tree.Body.Bytes(), &shown) != nil || len(shown.Projects) != 0 ||
		shown.Loose != 0 || shown.Project != "" {
		t.Errorf("GET /api/tree.json без проектов и задач = %d, %s; want дерево без проектов и без задач",
			tree.Code, tree.Body.String())
	}
	assertText(t, get(empty, "/state.json", owner, password), http.StatusNotFound, "Проект отсутствует")
}

// TestTheProjectOfTheAddressIsFoundIgnoringTheCase covers the project in the address: the name
// owner/name is looked up as the name of a repository of GitHub — ignoring the case —, at the
// address of the page and at the address of the model; the application builds the links by the
// name as the database spells it (addresses.test.ts of ui/). A project that is not registered is
// 404 with the text at both addresses — the document is not served —, as a task that does not
// exist is.
func TestTheProjectOfTheAddressIsFoundIgnoringTheCase(t *testing.T) {
	handler, _ := panelFixture(t)
	assertDocument(t, get(handler, "/projects/Example/TP/tasks", owner, password))
	state := get(handler, "/projects/EXAMPLE/tp/state.json", owner, password)
	if state.Code != http.StatusOK || !strings.HasPrefix(state.Header().Get("Content-Type"), "application/json") ||
		state.Body.String() != get(handler, tpState, owner, password).Body.String() {
		t.Errorf("GET /projects/EXAMPLE/tp/state.json = %d, %q; want модель проекта example/tp, как у %s",
			state.Code, state.Header().Get("Content-Type"), tpState)
	}
	for _, target := range []string{"/projects/example/unknown/tasks", "/projects/example/unknown/state.json"} {
		assertText(t, get(handler, target, owner, password), http.StatusNotFound, "Проект не зарегистрирован")
	}
}

// TestListPageIsTheDocumentAndItsModelCarriesTheOverview covers the address of the tasks of the
// project: the page is the document, and the model at its address carries the overview the
// application draws — the milestone, the slots, the running calls and the sync (Tasks.test.ts
// and SyncBar.test.ts of ui/); no secret reaches the owner.
func TestListPageIsTheDocumentAndItsModelCarriesTheOverview(t *testing.T) {
	handler, _ := panelFixture(t)
	assertDocument(t, get(handler, tpTasks, owner, password))
	got := get(handler, tpState, owner, password)
	if got.Code != http.StatusOK || !strings.Contains(got.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("GET %s = %d, %q; want 200 application/json", tpState, got.Code, got.Header().Get("Content-Type"))
	}
	var overview Overview
	if err := json.Unmarshal(got.Body.Bytes(), &overview); err != nil {
		t.Fatalf("state.json не читается: %v\n%s", err, got.Body.String())
	}
	if overview.Milestone != "M1" || len(overview.Tasks) != 4 || overview.Slots.Free != 1 ||
		len(overview.Runs) != 1 || !overview.Sync.Syncing || overview.Sync.LastOK.IsZero() || !overview.Sync.LastKnown {
		t.Errorf("state.json = %+v; want обзор с вехой M1, четырьмя задачами, запуском и сверкой в ходу", overview)
	}
	assertNoSecrets(t, got.Body.String())
}

// TestTheModelFiltersByMilestoneAndStage covers the filters of the model of the list — the page
// is filtered by the application from the same parameters (Tasks.test.ts of ui/): a task is in
// the model when its milestone and its stage pass the filters; the order is not the point here.
func TestTheModelFiltersByMilestoneAndStage(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, tc := range []struct {
		target  string
		numbers []int
	}{
		{target: tpState, numbers: []int{15, 16, 17, 18}},
		{target: tpState + "?stage=target-ci", numbers: []int{16}},
		{target: tpState + "?milestone=M1", numbers: []int{15, 16}},
		{target: tpState + "?milestone=M1&stage=waiting-pr-ci", numbers: []int{15}},
		{target: tpState + "?stage=queue", numbers: []int{18}},
		{target: tpState + "?stage=developing", numbers: []int{17}},
		{target: tpState + "?milestone=M9", numbers: []int{}},
	} {
		got := get(handler, tc.target, owner, password)
		var overview Overview
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &overview) != nil {
			t.Errorf("GET %s = %d, %s; want 200 с моделью", tc.target, got.Code, got.Body.String())
			continue
		}
		if numbers := sorted(issueNumbers(overview.Tasks)); !slices.Equal(numbers, tc.numbers) {
			t.Errorf("GET %s: задачи %v; want %v", tc.target, numbers, tc.numbers)
		}
		// Адрес страницы с теми же параметрами — документ, что и без них.
		assertDocument(t, get(handler, tpTasks+strings.TrimPrefix(tc.target, tpState), owner, password))
	}
}

// TestStateJSONOrdersTheTasksLikeThePage covers the model of the overview: the parameter sort is
// read by the same filterOf as the page — Sort is newest without the parameter and with an
// unknown or empty value, number with sort=number —, the tasks go in the order of the list
// — the only check of the order in Go: the switch of the order and its addresses are drawn by
// the application (addresses.test.ts and Tasks.test.ts of ui/) —, and every element carries
// the time of its appearance. The model of the tasks without a project reads the parameter at
// its own address the same way.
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
// its milestones and its runs alone, the model of a project carries neither the task of the
// other project nor the task without a project, and /tasks/state.json carries the tasks without
// a project alone — the pages are the document, and the application shows what the model holds
// (Tasks.test.ts of ui/). The sync with GitHub and the slots are those of the installation on
// every model. The panel shows a project whatever its policy is: the paths of the policies of
// the fixture name no file.
func TestTheProjectsAreKeptApartOnTheirPages(t *testing.T) {
	handler, path := projectsFixture(t)
	for _, target := range []string{kmTasks, tpTasks, looseTasks} {
		assertDocument(t, get(handler, target, owner, password))
	}
	var bodies string
	for _, tc := range []struct {
		target     string
		numbers    []int
		milestone  string
		milestones []string
		runs       []string
	}{
		{target: "/projects/MinistrBob/kilo-man/state.json", numbers: []int{7}, milestone: "M2", milestones: []string{"M2"}, runs: []string{"developer"}},
		{target: tpState, numbers: []int{7, 18, 17, 16, 15}, milestone: "M1", milestones: []string{"M1"}, runs: []string{"reviewer"}},
		{target: looseTasks + "/state.json", numbers: []int{7}, milestone: "", milestones: []string{}, runs: []string{}},
	} {
		got := get(handler, tc.target, owner, password)
		var overview Overview
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &overview) != nil {
			t.Errorf("GET %s = %d, %s; want 200 с моделью", tc.target, got.Code, got.Body.String())
			continue
		}
		var roles []string
		for _, run := range overview.Runs {
			roles = append(roles, run.Role)
		}
		if !reflect.DeepEqual(issueNumbers(overview.Tasks), tc.numbers) || overview.Milestone != tc.milestone ||
			!reflect.DeepEqual(overview.Milestones, tc.milestones) || len(roles) != len(tc.runs) ||
			overview.Slots.Limit != 3 || overview.Slots.Free != 0 {
			t.Errorf("GET %s: задачи %v, веха %q, вехи %q, запуски %v, слоты %+v; want %v, %q, %q, %v, заполненные слоты",
				tc.target, issueNumbers(overview.Tasks), overview.Milestone, overview.Milestones, roles, overview.Slots,
				tc.numbers, tc.milestone, tc.milestones, tc.runs)
		}
		// Вех без вехи — пустой массив, не null: приложение читает его как список.
		if len(overview.Milestones) == 0 && overview.Milestones == nil {
			t.Errorf("GET %s: вехи = null; want пустой массив", tc.target)
		}
		bodies += got.Body.String()
	}
	assertNoSecrets(t, bodies)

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

// TestEveryPageAddressIsTheDocument covers the addresses of the pages (record 008, section 3,
// point 8): behind the credentials each answers the embedded document — 200 text/html, the body
// carries /assets/main.js and /assets/main.css and no data of the pages: no number of a task,
// no name of a project, no text «Активная веха» —. The layout, the tree and the pages are drawn
// by the application from the models (App.test.ts, NavTree.test.ts, Tasks.test.ts,
// TaskCard.test.ts, NewProject.test.ts, NoProjects.test.ts and Settings.test.ts of ui/); without
// the credentials the document is not served — 401 —, as TestEveryRouteAsksForTheCredentials
// checks. The pages of the settings (record 008-5) read their model first, as the list and the
// card do: a project that is not registered is 404 by its text and a database that cannot be
// read is 503 with the cause — text, without the document; the application does not load.
func TestEveryPageAddressIsTheDocument(t *testing.T) {
	handler, _ := projectsFixture(t)
	for _, target := range []string{tpTasks, tpTasks + "?milestone=M1&stage=queue&sort=number", kmTasks, looseTasks,
		"/tasks/1", "/projects/new", tpPage, settingsAddress} {
		page := get(handler, target, owner, password)
		assertDocument(t, page)
		assertNoDataOfPages(t, page.Body.String())
	}
	// Страница настроек проекта, которого нет, — 404 текстом, как его модель: документ не отдаётся.
	assertText(t, get(handler, "/projects/example/unknown/settings", owner, password), http.StatusNotFound, "Проект не зарегистрирован")
	// Базы нет — 503 с причиной, как у модели: документ не отдаётся.
	absent := panelOver(t, filepath.Join(t.TempDir(), "later", "km.sqlite"))
	for _, target := range []string{tpPage, settingsAddress} {
		got := get(absent, target, owner, password)
		assertText(t, got, http.StatusServiceUnavailable, "База недоступна")
	}
	empty, _ := emptyFixture(t)
	assertDocument(t, get(empty, "/", owner, password))
	assertNoDataOfPages(t, string(indexHTML))
}

// assertNoDataOfPages fails when the body carries what only the model of a page knows, or what
// stays in the service storages — the markup of the data is not among the checks: the script of
// the document is the bundle, assertDocument counts it.
func assertNoDataOfPages(t *testing.T, body string) {
	t.Helper()
	for _, unwanted := range []string{"#15", "#16", "#17", "#18", "Задача 15", "Задача 7", kmName, tpName,
		"Активная веха", "Подключена, но не выдана", "/var/log/kilo-man/call-1.log", "ses_secret_1", "mark-1", "mark-2", password} {
		if strings.Contains(body, unwanted) {
			t.Errorf("документ содержит %q — данные страниц приходят моделями", unwanted)
		}
	}
}

// TestTheTasksWithoutAProjectReadTheFiltersAndTheOrder covers the parameters of the address of
// the tasks without a project on the installation of the mode M1: every task is without a
// project, the filters by the milestone and by the stage and the order by the number work there
// as on the address of a project — in the model the application draws the page by; the page at
// the same address is the document.
func TestTheTasksWithoutAProjectReadTheFiltersAndTheOrder(t *testing.T) {
	handler, _ := looseFixture(t)
	for _, tc := range []struct {
		target string
		want   []int
	}{
		{target: looseTasks + "/state.json", want: []int{18, 17, 16, 15}},
		{target: looseTasks + "/state.json?sort=number", want: []int{15, 16, 17, 18}},
		{target: looseTasks + "/state.json?milestone=M1", want: []int{16, 15}},
		{target: looseTasks + "/state.json?stage=queue", want: []int{18}},
		{target: looseTasks + "/state.json?milestone=M1&stage=queue&sort=number", want: nil},
	} {
		page := get(handler, tc.target, owner, password)
		var overview Overview
		if page.Code != http.StatusOK || json.Unmarshal(page.Body.Bytes(), &overview) != nil {
			t.Errorf("GET %s = %d, %s; want 200 с моделью", tc.target, page.Code, page.Body.String())
			continue
		}
		if rows := issueNumbers(overview.Tasks); !reflect.DeepEqual(rows, tc.want) {
			t.Errorf("GET %s: задачи %v; want %v", tc.target, rows, tc.want)
		}
		assertDocument(t, get(handler, looseTasks+strings.TrimPrefix(tc.target, looseTasks+"/state.json"), owner, password))
	}
}

// TestTheTasksWithoutAProjectWhenThereAreNone covers the address of the tasks without a project
// when there are none: the page answers the document and the model an empty list — the empty
// state is the application's (Tasks.test.ts of ui/) —, and the tree has no item «Без проекта»:
// the record 006 stands the item only while there are such tasks (NavTree.test.ts).
func TestTheTasksWithoutAProjectWhenThereAreNone(t *testing.T) {
	handler, _ := panelFixture(t)
	assertDocument(t, get(handler, looseTasks, owner, password))
	state := get(handler, looseTasks+"/state.json", owner, password)
	var overview Overview
	if state.Code != http.StatusOK || json.Unmarshal(state.Body.Bytes(), &overview) != nil || len(overview.Tasks) != 0 ||
		overview.Nav.Tasks != 0 {
		t.Errorf("GET %s/state.json без задач без проекта = %d, %s; want пустой список", looseTasks, state.Code, state.Body.String())
	}
	tree := get(handler, "/api/tree.json", owner, password)
	var shown Tree
	if tree.Code != http.StatusOK || json.Unmarshal(tree.Body.Bytes(), &shown) != nil || shown.Loose != 0 ||
		len(shown.Projects) != 1 {
		t.Errorf("GET /api/tree.json без задач без проекта = %d, %s; want дерево без «Без проекта»", tree.Code, tree.Body.String())
	}
}

// TestCardPageIsTheDocumentAndItsModelCarriesTheTask covers the address of the card: the page
// is the document, and the model at its address carries the card the application draws — the
// title, the stage with the mark of the last known, the checks, the history and the calls
// (TaskCard.test.ts of ui/) —: of the task that waits for the checks of its pull request, of
// the task after the merge and of the task that holds no attempt; no secret reaches the owner.
func TestCardPageIsTheDocumentAndItsModelCarriesTheTask(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, target := range []string{"/tasks/1", "/tasks/2", "/tasks/4"} {
		assertDocument(t, get(handler, target, owner, password))
	}
	card := func(target string) Card {
		t.Helper()
		got := get(handler, target, owner, password)
		var shown Card
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &shown) != nil {
			t.Fatalf("GET %s = %d, %s; want 200 с моделью карточки", target, got.Code, got.Body.String())
		}
		assertNoSecrets(t, got.Body.String())
		return shown
	}
	waiting := card("/tasks/1/state.json")
	if waiting.Number != 15 || waiting.Title != title15 || waiting.Stage != store.StageWaitingPRCI || waiting.Reason != wait15 ||
		waiting.SHA != head || !waiting.Sync.LastKnown || waiting.Pull == nil || waiting.Pull.Number != 35 ||
		len(waiting.Checks) != 1 || waiting.Checks[0].ChecksURL != "https://github.com/example/tp/commit/"+head+"/checks" ||
		len(waiting.Events) != 3 || waiting.Events[0].Kind != store.EventInterrupt || waiting.Events[1].Kind != store.EventResume ||
		len(waiting.Calls) != 2 {
		t.Errorf("карточка JSON = %+v; want ожидание CI в PR с историей прерывания и продолжения и двумя вызовами", waiting)
	}
	merged := card("/tasks/2/state.json")
	if merged.MergeSHA != mergeSHA || merged.Stage != store.StageTargetCI || merged.BaseBranch != "develop" ||
		len(merged.Events) != 1 || merged.Pull == nil || merged.Pull.Number != 36 || len(merged.Checks) != 1 ||
		merged.Checks[0].Event != "push" {
		t.Errorf("карточка JSON после мержа = %+v; want ожидание CI в целевой ветке на коммите мержа", merged)
	}
	connected := card("/tasks/4/state.json")
	if connected.Number != 18 || connected.Stage != "" || connected.Pull != nil || len(connected.Events) != 0 ||
		len(connected.Checks) != 0 || len(connected.Calls) != 0 || connected.Question != nil {
		t.Errorf("карточка JSON задачи без попытки = %+v; want очередь без PR, истории, CI и вызовов", connected)
	}
}

// TestUnknownTaskIsNotFoundAndAbsentStorageIsUnavailable covers a task that does not exist and
// a storage that cannot be opened: 404 and 503 with the texts — at the addresses of the pages
// as at the addresses of the models, without the document —, on every page; the stub of the new
// project reads the tree too.
func TestUnknownTaskIsNotFoundAndAbsentStorageIsUnavailable(t *testing.T) {
	handler, path := panelFixture(t)
	for _, target := range []string{"/tasks/999", "/tasks/999/state.json"} {
		assertText(t, get(handler, target, owner, password), http.StatusNotFound, "Задача отсутствует")
	}
	for _, target := range []string{"/tasks/x", "/nowhere"} {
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

// TestTheCardCarriesTheQuestionAndTheDiscussionLink covers the model of the card of the task
// that waits for the decision of the owner — the page is the document, the application draws
// the question, the possible decisions, the link to the discussion and the line the owner
// answers by (TaskCard.test.ts of ui/) —: the model carries the question with its options and
// the link to the discussion, and the source of the decision with the same link; the model of a
// task that waits for no decision has no question.
func TestTheCardCarriesTheQuestionAndTheDiscussionLink(t *testing.T) {
	st, path := waitingStore(t)
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	handler := panelOver(t, path)
	assertDocument(t, get(handler, "/tasks/3", owner, password))
	state := get(handler, "/tasks/3/state.json", owner, password)
	var card Card
	if state.Code != http.StatusOK || json.Unmarshal(state.Body.Bytes(), &card) != nil || card.Question == nil ||
		card.Question.Kind != "exception" || card.Question.Reason != wait17 || card.Question.Question != question17 ||
		card.Question.Discussion != "https://github.com/example/tp/issues/17" || card.Question.Version != head ||
		len(card.Question.Options) != 2 || card.Question.Options[0].Action != "approve" ||
		card.Question.Options[1].Title != "Прекратить" || card.Resolution == nil ||
		card.Resolution.Link != "https://github.com/example/tp/issues/17" {
		t.Errorf("state.json карточки = %s; want вопрос с двумя решениями и ссылкой на обсуждение", state.Body.String())
	}
	assertNoSecrets(t, state.Body.String())
	if plain := get(handler, "/tasks/1/state.json", owner, password); json.Unmarshal(plain.Body.Bytes(), &card) != nil ||
		card.Question != nil {
		t.Errorf("state.json карточки задачи без ожидания несёт вопрос: %s", plain.Body.String())
	}
}

// A database of the former schema is answered with 503 and the cause — not with a page of
// gaps and not with a failure of the service — until the coordinator of this version opens it.
func TestFormerSchemaAnswers503WithTheCause(t *testing.T) {
	handler, path := panelFixture(t)
	stripColumns(t, path)
	for _, target := range []string{"/", "/tasks/1", "/state.json", "/tasks/1/state.json", tpTasks, looseTasks,
		tpSettings, "/settings.json"} {
		got := get(handler, target, owner, password)
		body := got.Body.String()
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(body, "прежней схемой") ||
			!strings.Contains(body, "attempts.merge_sha") || !strings.Contains(body, "запустите координатор") ||
			strings.Contains(body, "<!DOCTYPE") {
			t.Errorf("GET %s прежней схемы = %d, %q; want 503 с причиной и указанием на координатора", target, got.Code, body)
		}
	}

	// Координатор открывает базу: схема дополняется, следующий запрос отвечает документом и моделью.
	coordinator, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() прежней базы error = %v", err)
	}
	coordinator.Close()
	assertDocument(t, get(handler, tpTasks, owner, password))
	assertModelOfTasks(t, handler, tpState, 4)
}

// assertModelOfTasks checks that the address answers the model of the overview with number tasks.
func assertModelOfTasks(t *testing.T, handler http.Handler, target string, number int) {
	t.Helper()
	var overview Overview
	got := get(handler, target, owner, password)
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &overview) != nil || len(overview.Tasks) != number {
		t.Errorf("GET %s = %d, %s; want 200 с моделью из %d задач", target, got.Code, got.Body.String(), number)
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
	assertDocument(t, get(handler, tpTasks, owner, password))
	assertModelOfTasks(t, handler, tpState, 4)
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

// TestTheNewProjectIsAStubThatNamesTheConnectCommand covers the address of the item «Добавить
// новый проект» of the top menu: the page is the document — behind the credentials, as every
// route —; the application draws the stub that says the panel creates no project yet and names
// the command connect and the record that brings the creation, M4-08, with the tree of the
// registered projects and no item of it marked — the page stands outside the tree
// (NewProject.test.ts and NavTree.test.ts of ui/). The document holds no form of the creation.
func TestTheNewProjectIsAStubThatNamesTheConnectCommand(t *testing.T) {
	handler, _ := projectsFixture(t)
	page := get(handler, newProjectAddress, owner, password)
	assertDocument(t, page)
	for _, unwanted := range []string{"<form", "<input", "<button"} {
		if strings.Contains(page.Body.String(), unwanted) {
			t.Errorf("документ содержит %q; want без формы создания — проект регистрирует команда connect", unwanted)
		}
	}
	// Дерево навигации — проекты фикстуры: приложение рисует его по модели.
	tree := get(handler, "/api/tree.json", owner, password)
	var shown Tree
	if tree.Code != http.StatusOK || json.Unmarshal(tree.Body.Bytes(), &shown) != nil || len(shown.Projects) != 2 ||
		shown.Loose != 1 || shown.Project != "" {
		t.Errorf("GET /api/tree.json = %d, %s; want дерево двух проектов и задача без проекта, без проекта страницы",
			tree.Code, tree.Body.String())
	}
}

// TestTheAssetsAreTheBundleAlone covers the white list of /assets (record 008, section 9 — the
// row of 005, 5.1; the record 008-5): the panel answers main.js and main.css of the bundle alone;
// the former style sheet of the pages of the settings, panel.css, is gone — 404, as any other
// name —. The document of every page carries no style of its own and no external resource; its
// one script is the bundle.
func TestTheAssetsAreTheBundleAlone(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, other := range []string{"/assets/panel.css", "/assets/other.css", "/assets/index.html"} {
		if got := get(handler, other, owner, password); got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404 — под /assets только бандл", other, got.Code)
		}
	}
	for _, target := range []string{tpTasks, "/tasks", "/tasks/1", "/projects/new", tpPage, settingsAddress} {
		body := get(handler, target, owner, password).Body.String()
		for _, unwanted := range []string{"<style", "style=", "src=\"http", `url(`, "<script src=\"http"} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET %s содержит %q; want без своего стиля, внешних ресурсов и чужих скриптов", target, unwanted)
			}
		}
		// Единственный скрипт документа — бандл приложения, тот же на каждом адресе страниц.
		if got := strings.Count(body, "<script"); got != 1 || !strings.Contains(body, `<script type="module" src="/assets/main.js"></script>`) {
			t.Errorf("GET %s: скриптов %d; want один — бандл /assets/main.js", target, got)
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
		"/projects/new", "/api/tree.json", tpSettings, "/settings.json", tpPage, settingsAddress,
		"/assets/main.js", "/assets/main.css", "/assets/panel.css", "/assets/other.css", "/tasks/999",
		"/projects/example/unknown/tasks", "/projects/example/unknown/settings.json", "/projects/example/unknown/settings"} {
		for _, got := range []*httptest.ResponseRecorder{get(handler, target), get(handler, target, owner, password)} {
			if got.Header().Get("Content-Security-Policy") != policy {
				t.Errorf("GET %s: CSP = %q; want %q", target, got.Header().Get("Content-Security-Policy"), policy)
			}
		}
	}
	// The answers of the saving carry it too: the text of 403 to a foreign Origin and the JSON of 409.
	for _, headers := range []map[string]string{{"Origin": "https://evil.example"}, nil} {
		got := post(handler, settingsAddress, "label=%22x%22", headers, owner, password)
		if got.Header().Get("Content-Security-Policy") != policy {
			t.Errorf("POST %s: CSP = %q; want %q", settingsAddress, got.Header().Get("Content-Security-Policy"), policy)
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
// the number of their tasks, the mark of a policy that cannot be read and the number of the tasks
// without a project, under the names of the fields of Go — and with no project of a page: the
// address shows no set of tasks. The composition is the one the tree of the navigation is built
// of, so the counters of the two do not diverge. The reading is the one of Reader.Tree — no new
// query of the store, one connection for reading only: the database is the same after the answer
// —, and the panel reaches no GitHub. A storage that cannot be opened is 503 with the cause, as
// on every page.
func TestTreeJSONCarriesTheTreeOfTheNavigation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture func(*testing.T) (http.Handler, string)
		want    string
	}{
		{name: "two projects and a task without a project", fixture: projectsFixture, want: `{"Projects":[` +
			`{"Name":"MinistrBob/kilo-man","RepoID":"R2","Tasks":1,"PolicyInvalid":false},` +
			`{"Name":"example/tp","RepoID":"R","Tasks":5,"PolicyInvalid":false}],"Loose":1,"Project":""}`},
		{name: "a project whose policy is invalid", fixture: brokenPolicyFixture, want: `{"Projects":[` +
			`{"Name":"MinistrBob/kilo-man","RepoID":"R2","Tasks":1,"PolicyInvalid":true},` +
			`{"Name":"example/tp","RepoID":"R","Tasks":5,"PolicyInvalid":false}],"Loose":1,"Project":""}`},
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

	// То же дерево, из которого приложение строит навигацию (NavTree.test.ts of ui/): проекты по
	// именам в том же порядке и с теми же счётчиками, задачи без проекта — их числом; проект
	// страницы не назван.
	handler, path := projectsFixture(t)
	tree, err := readerOf(path).Tree(context.Background())
	if err != nil {
		t.Fatalf("Tree() error = %v", err)
	}
	var model Tree
	if got := get(handler, "/api/tree.json", owner, password); json.Unmarshal(got.Body.Bytes(), &model) != nil ||
		!reflect.DeepEqual(model, tree) || model.Project != "" || len(model.Projects) != 2 || model.Loose != 1 {
		t.Errorf("GET /api/tree.json = %s; want дерево чтения %+v", got.Body.String(), tree)
	}

	// Базы нет: 503 с причиной и следующим шагом — как на страницах, текстом без разметки.
	absent := panelOver(t, filepath.Join(t.TempDir(), "later", "km.sqlite"))
	if got := get(absent, "/api/tree.json", owner, password); got.Code != http.StatusServiceUnavailable ||
		!strings.Contains(got.Body.String(), "База недоступна") || !strings.Contains(got.Body.String(), "запустите его") {
		t.Errorf("GET /api/tree.json без базы = %d, %q; want 503 с причиной", got.Code, got.Body.String())
	}
}
