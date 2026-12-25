package agentsession

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestTheInterfaceKnowsNoAgent covers the first criterion at the interface: Store has exactly the
// two methods of the record — no list of sessions and no reading without an ID —, a store of an
// agent other than Kilo, with another place and format, satisfies it with its own types alone,
// and no source of the package names the place, the tables or the part types of Kilo.
func TestTheInterfaceKnowsNoAgent(t *testing.T) {
	typ := reflect.TypeOf((*Store)(nil)).Elem()
	var methods []string
	for i := 0; i < typ.NumMethod(); i++ {
		method := typ.Method(i)
		methods = append(methods, method.Name)
		if method.Name == "Session" {
			want := []reflect.Type{reflect.TypeOf((*context.Context)(nil)).Elem(), reflect.TypeOf(Ref{}),
				reflect.TypeOf(Session{}), reflect.TypeOf((*error)(nil)).Elem()}
			got := []reflect.Type{}
			for j := 0; j < method.Type.NumIn(); j++ {
				got = append(got, method.Type.In(j))
			}
			for j := 0; j < method.Type.NumOut(); j++ {
				got = append(got, method.Type.Out(j))
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Store.Session принимает и возвращает %v; want %v", got, want)
			}
		}
	}
	if !reflect.DeepEqual(methods, []string{"Agent", "Session"}) {
		t.Errorf("методы Store = %q; want ровно Agent и Session: списка сессий и чтения без номера у интерфейса нет",
			methods)
	}

	// A store of the second agent: another place and format — one file per session —, no child
	// sessions, its own types only.
	files := &fileStore{dir: t.TempDir(), sessions: map[string]string{"ses_1": "user: задание\ntool: bash ok\n"}}
	var store Store = files
	session, err := store.Session(context.Background(), Ref{ID: "ses_1"})
	if err != nil || len(session.Entries) != 2 || session.Entries[1].Name != "bash" {
		t.Errorf("Session() хранилища второго агента = %+v, %v; want две записи из его формата", session, err)
	}
	if _, err := store.Session(context.Background(), Ref{ID: "ses_2"}); !errors.Is(err, ErrNotInStore) {
		t.Errorf("Session() без сессии error = %v; want %v", err, ErrNotInStore)
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		read++
		for _, known := range []string{"kilo.db", "parent_id", "step-start", "step-finish", "auth.json",
			"credential", "SELECT"} {
			if strings.Contains(string(src), known) {
				t.Errorf("%s знает %q: путь, таблица или тип частей Kilo не принадлежат пакету представления", name,
					known)
			}
		}
	}
	if read == 0 {
		t.Errorf("исходников пакета прочитано %d; want хотя бы один: проверка не должна молчать", read)
	}
}

// fileStore is a double of the store of a second agent: every session is one text file, a line
// `kind: text` is one entry; it knows no child sessions.
type fileStore struct {
	dir      string
	sessions map[string]string
}

func (f *fileStore) Agent() Agent {
	return other
}

func (f *fileStore) Session(_ context.Context, ref Ref) (Session, error) {
	body, ok := f.sessions[ref.ID]
	if !ok {
		return Session{}, ErrNotInStore
	}
	entries := []Entry{}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		kind, text, _ := strings.Cut(line, ": ")
		switch kind {
		case "user":
			entries = append(entries, Entry{Kind: KindMessage, Role: RoleUser, Text: text})
		case "tool":
			name, _, _ := strings.Cut(text, " ")
			entries = append(entries, Entry{Kind: KindTool, Name: name, Status: "completed", Output: text})
		}
	}
	return Session{Entries: entries}, nil
}
