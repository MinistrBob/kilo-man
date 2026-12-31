package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
// prints the name of the owner nowhere: neither the document the application draws the top menu
// and the navigation by (Header.test.ts of ui/: «Login» is a text without a link, a button or a
// form, with the hint that the entry comes with its own record), nor the models it reads. No
// address of the panel holds the exit. The name of the owner here is a name no fixture holds —
// the fixtures spell owner in the branch of a task —, so its absence is seen for sure.
func TestTheNameOfTheOwnerIsNotPrintedAndLoginIsAStub(t *testing.T) {
	const named = "dmitry-owner-of-km"
	auth, err := NewAuth(named, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	for _, fixture := range panelPages(t) {
		t.Run(fixture.name, func(t *testing.T) {
			handler := Handler(readerOf(fixture.path), auth)
			got := get(handler, fixture.target, named, password)
			body := got.Body.String()
			if got.Code != http.StatusOK {
				t.Fatalf("GET %s = %d; want 200:\n%s", fixture.target, got.Code, body)
			}
			if strings.Contains(body, named) {
				t.Errorf("GET %s печатает имя владельца %q", fixture.target, named)
			}
			for _, unwanted := range []string{"Выйти", "/login", "/logout"} {
				if strings.Contains(body, unwanted) {
					t.Errorf("GET %s содержит %q; want вход прежний — диалог браузера", fixture.target, unwanted)
				}
			}
			// Модели, которые приложение читает на странице, имени владельца не несут.
			for _, model := range modelsOf(handler, fixture.target, named) {
				if strings.Contains(model, named) {
					t.Errorf("модель страницы %s печатает имя владельца %q", fixture.target, named)
				}
			}
		})
	}
}

// modelsOf returns the bodies of the models of the page at its address: the tree of the
// navigation and the model of the page itself when its address has one — the overview of the
// set for the list and the card, the settings of the project or of the program for the pages of
// the settings (record 008-5).
func modelsOf(handler http.Handler, target, named string) []string {
	tree := get(handler, "/api/tree.json", named, password).Body.String()
	address := strings.TrimSuffix(target, "/tasks") + "/state.json"
	if strings.HasSuffix(target, "/settings") {
		address = target + ".json"
	}
	model := get(handler, address, named, password)
	if model.Code != http.StatusOK {
		return []string{tree}
	}
	return []string{tree, model.Body.String()}
}
