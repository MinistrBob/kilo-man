package agentsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The agents of the doubles: Kilo keeps the reasoning, the second agent does not.
var (
	kilo   = Agent{Name: "kilo", Store: "kilo-sqlite", Reasons: true}
	other  = Agent{Name: "test-agent", Store: "test-files", Reasons: false}
	absent = Agent{Name: "absent-agent", Store: "absent-store", Reasons: false}
)

// fakeStore is a double of a store: it answers with the session or the error given and counts
// the requests. events, when set, gets a line for every request — the order of the lines is the
// order the registry asked the stores in.
type fakeStore struct {
	agent   Agent
	session Session
	err     error
	events  *[]string
	asked   int
}

func (f *fakeStore) Agent() Agent {
	return f.agent
}

func (f *fakeStore) Session(context.Context, Ref) (Session, error) {
	f.asked++
	if f.events != nil {
		*f.events = append(*f.events, "спрошено "+f.agent.Store)
	}
	if f.err != nil {
		return Session{}, f.err
	}
	return f.session, nil
}

// missing is a double without the session: the store answers ErrNotInStore.
func missing(agent Agent, events *[]string) *fakeStore {
	return &fakeStore{agent: agent, err: fmt.Errorf("сессия ses_1: %w", ErrNotInStore), events: events}
}

// failed is a double that could not be read: the store answers the error.
func failed(agent Agent, err error) *fakeStore {
	return &fakeStore{agent: agent, err: err}
}

// keeping is a double that has the session and answers with the entries given.
func keeping(agent Agent, entries ...Entry) *fakeStore {
	return &fakeStore{agent: agent, session: Session{Entries: entries, Outside: Outside{Before: 2, After: 1},
		Warnings: []string{"сообщение без времени: 1"}, Other: 3}}
}

// unavailable is the error of a store that cannot be read, as an implementation composes it.
func unavailable(agent Agent) error {
	return fmt.Errorf("хранилище %s: %w: нет файла по пути /data/%s", agent.Store, ErrStoreUnavailable, agent.Store)
}

// TestRegistryTakesTheSessionOfTheOneStoreThatAnswered covers the first outcome: one store
// answered, the others answered ErrNotInStore or failed — the session of the first one goes
// further with its agent, and the errors of the others are not shown.
func TestRegistryTakesTheSessionOfTheOneStoreThatAnswered(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first *fakeStore
	}{
		{name: "the other store has no session", first: missing(kilo, nil)},
		{name: "the other store is unavailable", first: failed(kilo, unavailable(kilo))},
		{name: "the other store is of an unknown format",
			first: failed(kilo, fmt.Errorf("хранилище %s: %w: ожидалась таблица session, найдено пусто", kilo.Store,
				ErrUnknownFormat))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			second := keeping(other, Entry{Kind: KindMessage, Role: "user", Text: "задание"})
			got, agent, err := NewRegistry(tc.first, second).Session(context.Background(),
				Ref{ID: "ses_1"}, 131)
			if err != nil || agent != other || len(got.Entries) != 1 || got.Entries[0].Text != "задание" ||
				got.Outside != (Outside{Before: 2, After: 1}) || len(got.Warnings) != 1 || got.Other != 3 {
				t.Fatalf("Session() = %+v, %+v, %v; want сессия и агент ответившего хранилища test-files", got,
					agent, err)
			}
			if tc.first.asked != 1 || second.asked != 1 {
				t.Errorf("хранилища спрошены %d и %d раз; want по одному разу каждое", tc.first.asked, second.asked)
			}
		})
	}
}

// TestRegistryAsksEveryStoreAfterTheFirstAnswered covers the order of the questions: the stores
// are asked one after another in the order of the registration, and a store registered later is
// asked after the first one has answered — the registry does not stop at the first answer.
func TestRegistryAsksEveryStoreAfterTheFirstAnswered(t *testing.T) {
	var events []string
	first := &fakeStore{agent: kilo, session: Session{Entries: []Entry{{Kind: KindMessage}}}, events: &events,
		err: nil}
	second := missing(other, &events)
	third := missing(absent, &events)
	registry := NewRegistry(first, second, third)
	if _, _, err := registry.Session(context.Background(), Ref{ID: "ses_1"}, 131); err != nil {
		t.Fatalf("Session() error = %v; want сессия первого хранилища", err)
	}
	want := []string{"спрошено kilo-sqlite", "спрошено test-files", "спрошено absent-store"}
	if strings.Join(events, "; ") != strings.Join(want, "; ") || first.asked != 1 || second.asked != 1 ||
		third.asked != 1 {
		t.Errorf("порядок опроса = %q, спрошено %d, %d и %d раз; want %q по одному разу: реестр не "+
			"останавливается на первой ответившей реализации", events, first.asked, second.asked, third.asked, want)
	}
}

// TestRegistryAnswersTheFirstFailureByTheOrderOfRegistration covers the second outcome: nobody
// answered and a store failed — the error of the first that failed in the order of the
// registration goes to the caller as it is, with its cause.
func TestRegistryAnswersTheFirstFailureByTheOrderOfRegistration(t *testing.T) {
	first := missing(kilo, nil)
	broken := failed(other, unavailable(other))
	worse := failed(absent, fmt.Errorf("хранилище %s: %w: нашли иное", absent.Store, ErrUnknownFormat))
	_, _, err := NewRegistry(first, broken, worse).Session(context.Background(), Ref{ID: "ses_1"}, 131)
	if !errors.Is(err, ErrStoreUnavailable) || !strings.Contains(err.Error(), "/data/test-files") {
		t.Fatalf("Session() error = %v; want ошибка первой ошибшейся реализации test-files с причиной", err)
	}
	if errors.Is(err, ErrUnknownFormat) || errors.Is(err, ErrNotInStore) {
		t.Errorf("Session() error = %v; want только недоступное хранилище, не формат и не отсутствие сессии", err)
	}
	_, _, err = NewRegistry(broken, worse, first).Session(context.Background(), Ref{ID: "ses_1"}, 131)
	if err == nil || err.Error() != broken.err.Error() {
		t.Errorf("Session() второй порядок error = %v; want %v", err, broken.err)
	}
}

// TestRegistryRefusesTheSessionFoundInSeveralStores covers the third outcome: two or more stores
// answered — the error of the ambiguity names the session, the call and the stores that answered
// by the field store of their agents, not by the name of the agent.
func TestRegistryRefusesTheSessionFoundInSeveralStores(t *testing.T) {
	first := keeping(kilo)
	second := keeping(other, Entry{Kind: KindMessage})
	_, _, err := NewRegistry(missing(absent, nil), first, second).Session(context.Background(),
		Ref{ID: "ses_7f3a"}, 131)
	want := "сессия ses_7f3a вызова 131 найдена в нескольких хранилищах: kilo-sqlite, test-files"
	if err == nil || err.Error() != want || !errors.Is(err, ErrFoundInSeveralStores) {
		t.Errorf("Session() error = %v; want %q", err, want)
	}
}

// TestRegistryRefusesTheSessionThatNoStoreKeeps covers the fourth outcome: nobody answered and
// nobody failed — the error of the search names the session, the call and every registered
// store by the field store, in the order of the registration.
func TestRegistryRefusesTheSessionThatNoStoreKeeps(t *testing.T) {
	_, _, err := NewRegistry(missing(kilo, nil), missing(other, nil)).Session(context.Background(),
		Ref{ID: "ses_7f3a"}, 131)
	want := "сессия ses_7f3a вызова 131 не найдена в хранилищах: kilo-sqlite, test-files"
	if err == nil || err.Error() != want || !errors.Is(err, ErrNotFoundInStores) {
		t.Errorf("Session() error = %v; want %q", err, want)
	}
	if errors.Is(err, ErrNotInStore) {
		t.Errorf("Session() error = %v; want ошибка поиска, а не отсутствие сессии в одном хранилище", err)
	}
}

// TestTheStoreErrorsAreSeparate covers the errors of the interface: a missing session, an
// unavailable store and an unknown format are three different errors, and the latter two carry
// the cause of the implementation.
func TestTheStoreErrorsAreSeparate(t *testing.T) {
	unknown := fmt.Errorf("хранилище %s: %w: ожидался JSON, найдено <html>", kilo.Store, ErrUnknownFormat)
	if errors.Is(unavailable(kilo), ErrUnknownFormat) || errors.Is(unknown, ErrStoreUnavailable) ||
		errors.Is(unavailable(kilo), ErrNotInStore) || errors.Is(unknown, ErrNotInStore) ||
		errors.Is(fmt.Errorf("%w", ErrNotInStore), ErrStoreUnavailable) {
		t.Errorf("недоступное хранилище, неопознанный формат и отсутствие сессии должны быть разными ошибками")
	}
	if !errors.Is(unavailable(kilo), ErrStoreUnavailable) || !errors.Is(unknown, ErrUnknownFormat) {
		t.Errorf("ошибки реализации должны находить своё значение пакета через errors.Is")
	}
}
