package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// webPassword writes the password of the owner into a file outside the repository and returns
// its path.
func webPassword(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "web.passwd")
	if err := os.WriteFile(path, []byte(password), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// freeAddress returns an address that was free a moment ago.
func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	return address
}

// awaitPanel requests the page of target until the panel answers on the address. A redirect is
// answered as it is, not followed: the tests check where the former address of the list leads.
func awaitPanel(t *testing.T, address, target string, credentials bool) *http.Response {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for start := time.Now(); ; {
		request, err := http.NewRequest(http.MethodGet, "http://"+address+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if credentials {
			request.SetBasicAuth("owner", "secret")
		}
		response, err := client.Do(request)
		if err == nil {
			return response
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("панель не отвечает на %s: %v", address, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWebRefusesToStartWithoutCredentials(t *testing.T) {
	db, _ := reservedTask(t)
	password := webPassword(t, "secret\n")
	absent := filepath.Join(t.TempDir(), "absent", "web.passwd")
	full := []string{"--db", db, "--listen", "127.0.0.1:0", "--user", "owner", "--password-file", password}
	without := func(flag string) []string {
		var args []string
		for i := 0; i < len(full); i += 2 {
			if full[i] != flag {
				args = append(args, full[i], full[i+1])
			}
		}
		return args
	}
	for _, args := range [][]string{
		nil,
		without("--db"),
		without("--listen"),
		without("--user"),
		without("--password-file"),
		append(append([]string{}, full...), "extra"),
		append(append([]string{}, full...), "--slots", "0"),
		{"--db", db, "--listen", "127.0.0.1:0", "--user", "owner", "--password-file", absent},
		{"--db", db, "--listen", "127.0.0.1:0", "--user", "owner", "--password-file", webPassword(t, "\n")},
		{"--db", db, "--listen", "127.0.0.1:0", "--user", "", "--password-file", password},
		{"--db", db, "--listen", "127.0.0.1:0", "--user", "a:b", "--password-file", password},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(append([]string{"web"}, args...), &stdout, &stderr); code != 2 || stdout.Len() != 0 ||
			!strings.Contains(stderr.String(), "kilo-man web") {
			t.Errorf("web(%q) = %d, stdout = %q, stderr = %q; want 2 и справка", args, code, stdout.String(), stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"web", "--help"}, &stdout, &stderr); code != 0 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "--password-file") {
		t.Errorf("web --help = %d, stdout = %q, stderr = %q; want 0 и справка с --password-file", code, stdout.String(), stderr.String())
	}
}

func TestWebServesTheStoredStateUntilStopped(t *testing.T) {
	db, reserved := reservedTask(t)
	password := webPassword(t, "secret\n")
	address := freeAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveWeb(ctx, []string{"--db", db, "--listen", address, "--user", "owner",
			"--password-file", password}, io.Discard, stderr)
	})
	awaitText(t, service.stderr, "Панель слушает")
	// База фикстуры не регистрирует проект — установка режима M1: прежний адрес списка ведёт на
	// задачи без проекта, и страница приходит с того адреса.
	moved := awaitPanel(t, address, "/", true)
	moved.Body.Close()
	if moved.StatusCode != http.StatusPermanentRedirect || moved.Header.Get("Location") != "/tasks" {
		t.Errorf("GET / = %d, Location %q; want 308 на /tasks", moved.StatusCode, moved.Header.Get("Location"))
	}
	page := awaitPanel(t, address, "/tasks", true)
	body, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.Contains(string(body), "#"+strconv.Itoa(reserved.Task.Number)) ||
		!strings.Contains(string(body), `<meta http-equiv="refresh" content="20">`) {
		t.Errorf("GET /tasks = %d, %s; want 200 с задачей и автообновлением", page.StatusCode, body)
	}
	denied := awaitPanel(t, address, "/tasks", false)
	denied.Body.Close()
	if denied.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /tasks без входа = %d; want 401", denied.StatusCode)
	}
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("web завершился с кодом %d; want 0 после отмены", code)
	}
}

// The panel outlives a database that is not readable yet: it answers 503 with the cause, keeps
// running and answers with the stored state once the coordinator has opened the database.
func TestWebAnswers503UntilTheCoordinatorOpensTheDatabase(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "later", "km.sqlite")
	password := webPassword(t, "secret\n")
	address := freeAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveWeb(ctx, []string{"--db", absent, "--listen", address, "--user", "owner",
			"--password-file", password}, io.Discard, stderr)
	})
	awaitText(t, service.stderr, "База недоступна")
	unavailable := awaitPanel(t, address, "/", true)
	body, err := io.ReadAll(unavailable.Body)
	unavailable.Body.Close()
	if unavailable.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "запустите его") {
		t.Errorf("GET / без базы = %d, %s; want 503 с причиной", unavailable.StatusCode, body)
	}

	// Координатор открывает базу: следующий запрос панели отвечает сохранённым состоянием —
	// прежний адрес списка перенаправляет на задачи без проекта, там та же задача.
	if err := os.MkdirAll(filepath.Dir(absent), 0700); err != nil {
		t.Fatal(err)
	}
	coordinator, err := store.Open(absent)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	reserved, err := coordinator.Reserve(context.Background(), github.Issue{RepoID: "R", IssueID: "I_9",
		Number: 9, Title: "Один слот", Body: "Тело", URL: "https://github.com/example/tp/issues/9"}, 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	coordinator.Close()
	moved := awaitPanel(t, address, "/", true)
	moved.Body.Close()
	if moved.StatusCode != http.StatusPermanentRedirect || moved.Header.Get("Location") != "/tasks" {
		t.Errorf("GET / после создания базы = %d, Location %q; want 308 на /tasks", moved.StatusCode, moved.Header.Get("Location"))
	}
	page := awaitPanel(t, address, "/tasks", true)
	body, err = io.ReadAll(page.Body)
	page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.Contains(string(body), "#"+strconv.Itoa(reserved.Task.Number)) {
		t.Errorf("GET /tasks после создания базы = %d, %s; want 200 с задачей", page.StatusCode, body)
	}
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("web завершился с кодом %d; want 0 после отмены", code)
	}
}

// The start of the coordinator service is the restart of the coordinator for the panel.
func TestCoordinatorNamesItsStartForThePanel(t *testing.T) {
	db, reserved := reservedTask(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	if marks, err := st.Freshness(ctx); err != nil || !marks.Started.IsZero() {
		t.Errorf("Freshness() до старта сервиса = %+v, %v; want без отметки старта", marks, err)
	}
	unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	ctxService, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveCoordinator(ctxService, db, time.Nanosecond, &executorFlags{}, stderr)
	})
	awaitText(t, service.stderr, "вызов 1: ")
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("coordinator() завершился с кодом %d; want 0 после отмены", code)
	}
	st, err = store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() после сервиса error = %v", err)
	}
	defer st.Close()
	if marks, err := st.Freshness(ctx); err != nil || marks.Started.IsZero() || !marks.SyncStarted.IsZero() {
		t.Errorf("Freshness() после старта сервиса = %+v, %v; want отметка старта без сверки в ходу", marks, err)
	}
}
