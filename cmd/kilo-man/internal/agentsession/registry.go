package agentsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Registry keeps the stores of the agents in the order of their registration and finds a session
// by its ID: the request names no agent, the stores are asked in turn.
type Registry struct {
	stores []Store
}

// NewRegistry returns a registry of the stores in the order given — the order of the registration.
func NewRegistry(stores ...Store) *Registry {
	return &Registry{stores: stores}
}

// Session asks every store in the order of the registration, one after another, and goes on to
// the next whatever the answer was: a session found in two stores must not stay unnoticed. A
// store that answers ErrNotInStore or with an error leads to the next one. One store answered —
// its session goes to the export together with its agent, and the errors of the others are not
// shown. Nobody answered and a store failed — the error of the first that failed in the order of
// the registration. Two or more answered — the error of the ambiguity, ErrFoundInSeveralStores.
// Nobody answered and nobody failed — the error of the search, ErrNotFoundInStores. Both name
// the session, the call and the stores — by the field store of their agents, not by the name of
// the agent.
func (r *Registry) Session(ctx context.Context, ref Ref, call int64) (Session, Agent, error) {
	var (
		found    []Session
		agents   []Agent
		names    []string
		answered []string
		failure  error
	)
	for _, store := range r.stores {
		agent := store.Agent()
		names = append(names, agent.Store)
		session, err := store.Session(ctx, ref)
		switch {
		case errors.Is(err, ErrNotInStore):
		case err != nil:
			if failure == nil {
				failure = err
			}
		default:
			found = append(found, session)
			agents = append(agents, agent)
			answered = append(answered, agent.Store)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], agents[0], nil
	case len(found) == 0 && failure != nil:
		return Session{}, Agent{}, failure
	case len(found) == 0:
		return Session{}, Agent{}, fmt.Errorf("сессия %s вызова %d %w: %s", ref.ID, call, ErrNotFoundInStores,
			strings.Join(names, ", "))
	}
	return Session{}, Agent{}, fmt.Errorf("сессия %s вызова %d %w: %s", ref.ID, call, ErrFoundInSeveralStores,
		strings.Join(answered, ", "))
}
