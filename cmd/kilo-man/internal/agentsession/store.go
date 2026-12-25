// Package agentsession is the one representation of the session of an agent — the header and the
// entries of one call —, the base interface of a store of sessions and the registry of the stores.
// The coordinator and its commands read the representation only: a store translates the place and
// the format of its own agent into it. The package knows no agent — no path, no table, no part
// type of Kilo —; an implementation is imported by the assembly of the stores alone.
package agentsession

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Format names the document of the export; its first line carries it.
const Format = "kilo-man.session/1"

// Stopped is the state of a call whose record keeps the end of the call: from then on the window
// of the call is closed.
const Stopped = "stopped"

// Agent names the agent and its store; Reasons tells whether the store keeps the reasoning of the model.
type Agent struct {
	Name    string // kilo
	Store   string // kilo-sqlite
	Reasons bool
}

// Ref is one session of one call: the ID the call record keeps and the window of the call.
type Ref struct {
	ID   string
	From time.Time
	To   time.Time
}

// Store is the base interface of a store of sessions: every agent implements it for its own place
// and format. The interface reads one session in a given window — together with its child
// sessions, which the implementation knows: their depth is not visible here —; it has no list of
// sessions and no reading without an ID. Both ends of the window are included, the times are
// compared in UTC; a message without a time belongs to the window and is not counted in Outside.
type Store interface {
	Agent() Agent
	// Session returns the entries written inside the window by the session ref.ID and by its
	// child sessions, at any depth, or ErrNotInStore when the store has no session with this ID.
	// An entry of a child session names it in Session; an entry of ref.ID leaves the field empty.
	Session(ctx context.Context, ref Ref) (Session, error)
}

// ErrNotInStore means the store has no session with this ID: the agent or a human deleted it, or
// the sessions of the agent of the call are kept by another store. It is no failure of the store.
var ErrNotInStore = errors.New("сессии в этом хранилище нет")

// ErrNotFoundInStores means no registered store has the session.
var ErrNotFoundInStores = errors.New("не найдена в хранилищах")

// ErrFoundInSeveralStores means two or more registered stores answered with the session.
var ErrFoundInSeveralStores = errors.New("найдена в нескольких хранилищах")

// ErrStoreUnavailable means the store cannot be read: its place is missing or busy longer than the
// implementation waits. The error of the implementation wraps this value and carries the cause;
// its text names the store and the cause: хранилище <store> недоступно: <причина>.
var ErrStoreUnavailable = errors.New("хранилище недоступно")

// ErrUnknownFormat means the place is read, but not in the format the implementation knows: what
// it expected to read is not there. The error of the implementation wraps this value and carries
// the cause; its text names the store, the expected and the found:
// хранилище <store>: формат не опознан: <что ожидалось>, найдено <что>.
var ErrUnknownFormat = errors.New("формат не опознан")

// Session is what a store read of one call. Entries stand in the order of the store. Outside
// counts the messages of the session of the call and of its child sessions outside the window.
// Warnings tell what the store did not export or could not represent — a message without a time
// by the number of such messages, a part of an unknown type, a message of another role, a record
// without an expected field —, one line each; whether the window itself could have cut the
// entries is judged by the export. Other is the number of the parts and messages the store has no
// entry for.
type Session struct {
	Entries  []Entry
	Outside  Outside
	Warnings []string
	Other    int
}

// Outside counts the messages outside the window: Before — earlier than its start, After — later
// than its end. A message without a time belongs to the window and is not counted.
type Outside struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

// Entry is one record of the session: KindMessage — a message of the dialogue, with Role and
// Text; KindReasoning — a reasoning of the model, with Text and DurationMS; KindTool — a call of
// a tool, with Name, Status, Input, Output, Error and DurationMS; KindStep — the border of a
// step, with Phase; KindError — a record of the agent about an error outside a call of a tool,
// with Text. The fields of the other kinds stay zero. An error of a tool stays in its entry:
// Status "error" and Error. At is the time of the message or of the part, nil when the store gave
// none. Session names the child session the entry belongs to and stays empty for the entries of
// the session of the call itself. DurationMS is nil while unknown. Input is the JSON of the input
// of the tool. N is the number of the entry in the document: the export numbers the entries, a
// store leaves it zero.
type Entry struct {
	Kind       string
	At         *time.Time
	Session    string
	DurationMS *int64
	Role       string
	Name       string
	Status     string
	Input      json.RawMessage
	Output     string
	Error      string
	Text       string
	Phase      string
	N          int
}
