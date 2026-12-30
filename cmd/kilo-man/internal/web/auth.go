// Package web reads the stored state of the coordinator for the owner and serves it as pages.
package web

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// ErrCredentials means the credentials of the owner are missing or unreadable, so the panel
// does not start.
var ErrCredentials = errors.New("учётные данные владельца не заданы")

// Auth checks the credentials of the owner on every page.
type Auth struct {
	// sum is the SHA-256 of «name:password»; the password itself is not kept.
	sum [sha256.Size]byte
}

// NewAuth returns the credentials from the name and the file with the password. The file holds
// the password on one line; the line break at its end is dropped. An empty name or password,
// a colon in the name, or a file that cannot be read, is ErrCredentials.
func NewAuth(user, passwordFile string) (*Auth, error) {
	content, err := os.ReadFile(passwordFile)
	if err != nil {
		return nil, fmt.Errorf("%w: файл пароля %s: %v", ErrCredentials, passwordFile, err)
	}
	password := strings.TrimRight(string(content), "\r\n")
	switch {
	case user == "" || password == "":
		return nil, fmt.Errorf("%w: имя и пароль должны быть заполнены, файл пароля %s", ErrCredentials, passwordFile)
	case strings.Contains(user, ":"):
		// The credentials travel as «name:password»: a colon in the name would split them
		// differently and let another pair of them in.
		return nil, fmt.Errorf("%w: имя владельца не должно содержать двоеточия, получено %q", ErrCredentials, user)
	}
	return &Auth{sum: sha256.Sum256([]byte(user + ":" + password))}, nil
}

// allows reports whether the request carries the credentials of the owner. Name and password
// are compared at once, by the SHA-256 of «name:password» in constant time.
func (a *Auth) allows(r *http.Request) bool {
	user, password, ok := r.BasicAuth()
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(user + ":" + password))
	return subtle.ConstantTimeCompare(sum[:], a.sum[:]) == 1
}

// wrap passes the request to the next handler only with the credentials of the owner; without
// them the answer is 401 and the browser asks for them. No answer is stored by a cache.
//
// The policy of the content on every answer (record 008, section 4) lets the browser run the
// script of the bundle and connect to the panel for its models — both from this origin only —
// and keeps the rest closed: no other resource, no frame, no foreign base or form, no inline
// script or style. TestEveryAnswerCarriesTheContentSecurityPolicy fixes the value verbatim.
func (a *Auth) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Cache-Control", "no-store")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		if !a.allows(r) {
			header.Set("WWW-Authenticate", `Basic realm="kilo-man", charset="UTF-8"`)
			http.Error(w, "Требуется вход владельца", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
