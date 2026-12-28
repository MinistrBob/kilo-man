package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writePassword writes the password of the owner into a file and returns its path.
func writePassword(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "web.passwd")
	if err := os.WriteFile(path, []byte(password), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAuthComparesTheCredentialsOfTheOwner(t *testing.T) {
	auth, err := NewAuth("owner", writePassword(t, "пароль\r\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	for _, tc := range []struct {
		name     string
		user     string
		password string
		want     bool
	}{
		{name: "owner", user: "owner", password: "пароль", want: true},
		{name: "password with the line break of the file", user: "owner", password: "пароль\r\n"},
		{name: "another name", user: "intruder", password: "пароль"},
		{name: "another password", user: "owner", password: "Пароль"},
		{name: "empty", user: "", password: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.SetBasicAuth(tc.user, tc.password)
			if got := auth.allows(request); got != tc.want {
				t.Errorf("allows(%q, %q) = %v; want %v", tc.user, tc.password, got, tc.want)
			}
		})
	}
	bare := httptest.NewRequest(http.MethodGet, "/", nil)
	if auth.allows(bare) {
		t.Errorf("allows(без заголовка) = true; want false")
	}
	// Имя и пароль сравниваются одним значением: чужое имя с верным паролем даёт иную сумму.
	other := httptest.NewRequest(http.MethodGet, "/", nil)
	other.SetBasicAuth("ownerx", "пароль")
	if auth.allows(other) {
		t.Errorf("allows(чуть иное имя) = true; want false")
	}

	// Без имени или пароля, с двоеточием в имени, с нечитаемым файлом панель не стартует.
	for _, tc := range []struct {
		name     string
		user     string
		password string
	}{
		{name: "no name", user: "", password: writePassword(t, "пароль\n")},
		{name: "colon in name", user: "a:b", password: writePassword(t, "c\n")},
		{name: "empty password", user: "owner", password: writePassword(t, "\n")},
		{name: "absent file", user: "owner", password: filepath.Join(t.TempDir(), "absent", "web.passwd")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewAuth(tc.user, tc.password)
			if !errors.Is(err, ErrCredentials) || got != nil {
				t.Errorf("NewAuth() = %v, %v; want nil и %v", got, err, ErrCredentials)
			}
		})
	}
}

// TestTheNameOfTheOwnerIsNotPrintedAndLoginIsAStub covers the entry beside the top menu on
// every page: the entry is the former one — the dialogue of the browser —, so the panel
// prints the name of the owner nowhere, neither in the top menu nor in the navigation panel;
// no page holds the exit, and «Login» of the top menu is a text that leads nowhere — no link,
// no button and no form —, with the hint saying that the entry comes with its own record; the
// element receives the focus, so the hint is shown on it. The name of the owner here is a name
// no fixture holds — the fixtures spell owner in the branch of a task —, so its absence is
// seen for sure.
func TestTheNameOfTheOwnerIsNotPrintedAndLoginIsAStub(t *testing.T) {
	const named = "dmitry-owner-of-km"
	auth, err := NewAuth(named, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	for _, fixture := range panelPages(t) {
		t.Run(fixture.name, func(t *testing.T) {
			got := get(Handler(readerOf(fixture.path), auth), fixture.target, named, password)
			body := got.Body.String()
			if got.Code != http.StatusOK {
				t.Fatalf("GET %s = %d; want 200:\n%s", fixture.target, got.Code, body)
			}
			if strings.Contains(body, named) {
				t.Errorf("GET %s печатает имя владельца %q", fixture.target, named)
			}
			top := between(t, body, "<header>", "</header>")
			nav := between(t, body, `<nav aria-label="Навигация">`, `</nav>`)
			if strings.Contains(top, "Выйти") || strings.Contains(nav, "Выйти") {
				t.Errorf("GET %s: «Выйти» стоит в верхнем меню или в навигации", fixture.target)
			}
			for _, unwanted := range []string{"/login", "/logout"} {
				if strings.Contains(body, unwanted) {
					t.Errorf("GET %s содержит адрес %q; want вход прежний — диалог браузера", fixture.target, unwanted)
				}
			}
			for _, unwanted := range []string{"<form", "<button", "<input"} {
				if strings.Contains(top, unwanted) {
					t.Errorf("GET %s: верхнее меню содержит %q; want «Login» — текст без действия", fixture.target, unwanted)
				}
			}
			if !strings.Contains(top, `tabindex="0">Login<span class="hint">Вход и имя владельца появятся с записью о входе</span>`) {
				t.Errorf("GET %s: «Login» без фокуса или без подсказки о записи входа:\n%s", fixture.target, top)
			}
			for _, link := range regexp.MustCompile(`<a [^>]*>.*?</a>`).FindAllString(top, -1) {
				if strings.Contains(link, "Login") {
					t.Errorf("GET %s: «Login» — ссылка %q; want текст без ссылки", fixture.target, link)
				}
			}
		})
	}
}
