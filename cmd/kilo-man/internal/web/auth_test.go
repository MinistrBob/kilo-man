package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
