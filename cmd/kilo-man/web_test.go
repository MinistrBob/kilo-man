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

	// Хранилище недоступно: причина в stderr, код 1, сервис не слушает.
	var stderrClosed bytes.Buffer
	missing := []string{"--db", filepath.Join(t.TempDir(), "absent", "km.sqlite"), "--listen", "127.0.0.1:0",
		"--user", "owner", "--password-file", password}
	if code := serveWeb(context.Background(), missing, io.Discard, &stderrClosed); code != 1 ||
		!strings.Contains(stderrClosed.String(), "Хранилище недоступно") {
		t.Errorf("web без базы = %d, stderr = %q; want 1 и причину", code, stderrClosed.String())
	}
}

func TestWebServesTheStoredStateUntilStopped(t *testing.T) {
	db, reserved := reservedTask(t)
	password := webPassword(t, "secret\n")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveWeb(ctx, []string{"--db", db, "--listen", address, "--user", "owner",
			"--password-file", password}, io.Discard, stderr)
	})
	awaitText(t, service.stderr, "Панель слушает")
	client := &http.Client{Timeout: 5 * time.Second}
	open := func(credentials bool) (*http.Response, error) {
		request, err := http.NewRequest(http.MethodGet, "http://"+address+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if credentials {
			request.SetBasicAuth("owner", "secret")
		}
		return client.Do(request)
	}
	var page *http.Response
	for start := time.Now(); page == nil; {
		response, err := open(true)
		if err == nil {
			page = response
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("панель не отвечает на %s: %v", address, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	body, err := io.ReadAll(page.Body)
	page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.Contains(string(body), "#"+strconv.Itoa(reserved.Task.Number)) ||
		!strings.Contains(string(body), `<meta http-equiv="refresh" content="20">`) {
		t.Errorf("GET / = %d, %s; want 200 с задачей и автообновлением", page.StatusCode, body)
	}
	if denied, err := open(false); err != nil || denied.StatusCode != http.StatusUnauthorized {
		if err == nil {
			denied.Body.Close()
		}
		t.Errorf("GET / без входа = %v, %v; want 401", denied, err)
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
