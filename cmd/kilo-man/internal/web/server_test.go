package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

// secrets are what must not reach the browser: the full output of a call, its session, its
// mark, the failure text of the call, the password of the owner and any script.
var secrets = []string{"/var/log/kilo-man/call-1.log", "ses_secret_1", "mark-1", "mark-2",
	"секретный текст ошибки", password, "<script"}

// refresh is the tag that reloads a page; the group holds the seconds.
var refresh = regexp.MustCompile(`<meta http-equiv="refresh" content="(\d+)">`)

// panelFixture returns the handler over the fixed database opened for reading only, with a
// sync in progress after one successful sync: the panel shows both marks at once. The second
// value is the connection the handler reads.
func panelFixture(t *testing.T) (http.Handler, *store.Store) {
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
	readonly, err := store.OpenReadonly(path)
	if err != nil {
		t.Fatalf("OpenReadonly() error = %v", err)
	}
	t.Cleanup(func() { readonly.Close() })
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	return Handler(New(readonly, 3, nil), auth), readonly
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
	for _, target := range []string{"/", "/tasks/1", "/state.json", "/tasks/1/state.json"} {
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
		"Текущие запуски", "reviewer", "#15 Задача 15",
		"Ожидание CI в PR", "Ожидание CI в целевой ветке", `<a href="https://github.com/example/tp/pull/35">#35</a>`,
		`href="/?milestone=M1"`, `href="/?stage=target-ci"`,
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
		if overview.Milestone != "M1" || len(overview.Tasks) != 3 || overview.Slots.Free != 1 ||
			len(overview.Runs) != 1 || !overview.Sync.Syncing || overview.Sync.LastOK.IsZero() {
			t.Errorf("state.json = %+v; want обзор с вехой M1, тремя задачами и сверкой в ходу", overview)
		}
	}
}

func TestListPageFiltersByMilestoneAndStage(t *testing.T) {
	handler, _ := panelFixture(t)
	for _, tc := range []struct {
		target string
		shown  []string
		hidden []string
	}{
		{target: "/?stage=target-ci", shown: []string{`pull/36">#36`}, hidden: []string{`pull/35">#35`, "#17"}},
		{target: "/?milestone=M1", shown: []string{`pull/35">#35`, `pull/36">#36`, `href="/?milestone=M1&amp;stage=target-ci"`}, hidden: []string{"#17"}},
		{target: "/?milestone=M1&stage=waiting-pr-ci", shown: []string{`pull/35">#35`},
			hidden: []string{`pull/36">#36`, "#17"}},
		{target: "/?stage=queue", shown: []string{"По фильтру задач нет."},
			hidden: []string{`pull/35">#35`, `pull/36">#36`, "#17"}},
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
		`<a href="/">← Все задачи</a>`, "Задача #15: Задача 15", `href="https://github.com/example/tp/issues/15"`,
		"Идёт сверка с GitHub", "Ожидание CI в PR", "последняя известная", "последний известный",
		"новый цикл проверок: HEAD " + head, head, `href="https://github.com/example/tp/pull/35"`, "#35 в GitHub",
		"https://github.com/example/tp/commit/" + head + "/checks", jobURL, "проверки коммита в GitHub",
		"(прерывание)", "(продолжение)", "вызов доработки 1 developer прерван перезапуском КМ",
		"остановлен", "работает",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("карточка не содержит %q:\n%s", want, body)
		}
	}
	assertNoSecrets(t, body)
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

func TestUnknownTaskIsNotFoundAndClosedStorageIsUnavailable(t *testing.T) {
	handler, readonly := panelFixture(t)
	for _, target := range []string{"/tasks/999", "/tasks/x", "/tasks/999/state.json", "/nowhere"} {
		if got := get(handler, target, owner, password); got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, %q; want 404", target, got.Code, got.Body.String())
		}
	}
	if err := readonly.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	for _, target := range []string{"/", "/tasks/1", "/state.json"} {
		if got := get(handler, target, owner, password); got.Code != http.StatusServiceUnavailable ||
			!strings.Contains(got.Body.String(), "Хранилище недоступно") {
			t.Errorf("GET %s при закрытом хранилище = %d, %q; want 503", target, got.Code, got.Body.String())
		}
	}
}
