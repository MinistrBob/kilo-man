package agentsession

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Kinds of the lines of the document: the header and the five kinds of the entries.
const (
	KindHeader    = "header"
	KindMessage   = "message"
	KindReasoning = "reasoning"
	KindTool      = "tool"
	KindStep      = "step"
	KindError     = "error"
)

// Phases of the entry of a step and the role of the message the window of the call is checked
// against.
const (
	PhaseStart  = "start"
	PhaseFinish = "finish"
	RoleUser    = "user"
)

// Values of the field reasoning of the header.
const (
	ReasoningStored = "stored"
	ReasoningNone   = "none"
	ReasoningAbsent = "absent"
)

// Call is the call as its record keeps it: what the header takes from there. Log is the path to
// the log of the call — the field output of the record —, empty when the record has none.
type Call struct {
	ID         int64
	Task       int64
	Attempt    int64
	Role       string
	Session    string
	State      string
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
	Log        string
}

// Window is the window of the call: both ends are included.
type Window struct {
	From time.Time
	To   time.Time
}

// Outcome is the result of the call as its record keeps it; FinishedAt is nil while the record
// has none.
type Outcome struct {
	State      string
	Error      string
	StartedAt  time.Time
	FinishedAt *time.Time
}

// Counts gives the number of the entries of every kind — the entries of the child sessions count
// like the ones of the session of the call — and Other: the parts and messages the store has no
// entry for.
type Counts struct {
	Message   int `json:"message"`
	Reasoning int `json:"reasoning"`
	Tool      int `json:"tool"`
	Step      int `json:"step"`
	Error     int `json:"error"`
	Other     int `json:"other"`
}

// Header is the first line of the document. The fields of the record of the call — Call, Task,
// Attempt, Role, Session, Window, Outcome and Log — are given by the caller: FromCall takes them
// from the record, an executor takes the window from the request of the command. File is the path
// to the saved file of the export, nil when the file is not saved. The export adds the rest.
type Header struct {
	Format     string
	Kind       string
	Call       int64
	Task       int64
	Attempt    int64
	Role       string
	Session    string
	Agent      string
	Store      string
	ExportedAt time.Time
	Window     Window
	Outcome    Outcome
	Log        *string
	File       *string
	Reasoning  string
	Counts     Counts
	Outside    Outside
	Warnings   []string
}

// Document is the export of one call: the header and the entries.
type Document struct {
	Header  Header
	Entries []Entry
}

// FromCall returns the header with the fields the record of the call gives. The window opens and
// the outcome starts at StartedAt. The window closes at FinishedAt of a stopped call and at now —
// the time of the command — at any other one: a call that runs, or whose stop nobody confirmed,
// is exported as a snapshot, and the entries written later go to outside.after. FinishedAt of the
// outcome is the one of the record, nil while it is zero; the log is nil while the record has no
// path. An executor that takes the window from the request of the command as it is passes the
// end of the window of the request as now.
func FromCall(call Call, now time.Time) Header {
	head := Header{
		Call:    call.ID,
		Task:    call.Task,
		Attempt: call.Attempt,
		Role:    call.Role,
		Session: call.Session,
		Window:  Window{From: call.StartedAt},
		Outcome: Outcome{State: call.State, Error: call.Error, StartedAt: call.StartedAt},
	}
	head.Window.To = now
	if call.State == Stopped {
		head.Window.To = call.FinishedAt
	}
	if !call.FinishedAt.IsZero() {
		head.Outcome.FinishedAt = &call.FinishedAt
	}
	if call.Log != "" {
		head.Log = &call.Log
	}
	return head
}

// Export reads the session of the call from the stores and returns the document: the header head
// completed with the fields of the agent and of the session, and the entries of the session
// numbered in the order of the store. The entries of the child sessions count like the ones of
// the session of the call. An entry of a kind outside the five is no entry of the representation:
// it counts as other and is not written. The warnings of the store come first, then the warning
// about the cut of the window, when there is one. exportedAt is the time of the export. An error
// of the stores goes to the caller as it is.
func Export(ctx context.Context, stores *Registry, head Header, exportedAt time.Time) (Document, error) {
	ref := Ref{ID: head.Session, From: head.Window.From, To: head.Window.To}
	session, agent, err := stores.Session(ctx, ref, head.Call)
	if err != nil {
		return Document{}, err
	}
	head.Format = Format
	head.Kind = KindHeader
	head.Agent = agent.Name
	head.Store = agent.Store
	head.ExportedAt = exportedAt
	head.Outside = session.Outside
	head.Counts = Counts{Other: session.Other}
	entries := make([]Entry, 0, len(session.Entries))
	for _, entry := range session.Entries {
		if !count(&head.Counts, entry.Kind) {
			continue
		}
		entry.N = len(entries) + 1
		entries = append(entries, entry)
	}
	head.Warnings = make([]string, 0, len(session.Warnings)+1)
	head.Warnings = append(head.Warnings, session.Warnings...)
	if warning, cut := cutWarning(entries, session.Outside); cut {
		head.Warnings = append(head.Warnings, warning)
	}
	switch {
	case !agent.Reasons:
		head.Reasoning = ReasoningAbsent
	case head.Counts.Reasoning > 0:
		head.Reasoning = ReasoningStored
	default:
		head.Reasoning = ReasoningNone
	}
	return Document{Header: head, Entries: entries}, nil
}

// count adds the entry of the kind to the counts and reports whether the kind is one of the
// five; an entry of another kind counts as other.
func count(c *Counts, kind string) bool {
	switch kind {
	case KindMessage:
		c.Message++
	case KindReasoning:
		c.Reasoning++
	case KindTool:
		c.Tool++
	case KindStep:
		c.Step++
	case KindError:
		c.Error++
	default:
		c.Other++
		return false
	}
	return true
}

// cutWarning returns the warning about the window that could have cut the entries, and whether
// there is one: the window holds no entry while messages stand outside it, or the first entry of
// the window is not a message of the user. Messages outside the window alone warn about nothing:
// the next call of the developer always finds the messages of the former calls there.
func cutWarning(entries []Entry, outside Outside) (string, bool) {
	switch {
	case len(entries) == 0 && outside != (Outside{}):
		return fmt.Sprintf("окно могло срезать записи: в окне нет записей, вне окна сообщений %d (до окна %d, после %d)",
			outside.Before+outside.After, outside.Before, outside.After), true
	case len(entries) > 0 && (entries[0].Kind != KindMessage || entries[0].Role != RoleUser):
		first := "запись " + entries[0].Kind
		if entries[0].Role != "" {
			first += " роли " + entries[0].Role
		}
		return "окно могло срезать записи: первая запись окна — " + first + ", а не сообщение " + RoleUser, true
	}
	return "", false
}

// JSON returns the document as JSON lines: the header first, then one entry per line, in the
// order of the store.
func (d Document) JSON() (string, error) {
	var buf bytes.Buffer
	if err := writeLine(&buf, d.Header.json()); err != nil {
		return "", err
	}
	for i := range d.Entries {
		if err := writeLine(&buf, d.Entries[i].json()); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

// Summary returns the first line of the document alone — the header.
func (d Document) Summary() (string, error) {
	var buf bytes.Buffer
	err := writeLine(&buf, d.Header.json())
	return buf.String(), err
}

// stampFormat is RFC3339 in UTC with the milliseconds, as the examples of the record keep them.
const stampFormat = "2006-01-02T15:04:05.000Z07:00"

// stampOf returns the time in the stamp of the document.
func stampOf(t time.Time) string {
	return t.UTC().Format(stampFormat)
}

// stamp returns the time of the document as the lines carry it, nil when there is none.
func stamp(t *time.Time) *string {
	if t == nil {
		return nil
	}
	value := stampOf(*t)
	return &value
}

// oneLine returns the input of a tool as JSON on one line: nil when there is none, compact when
// it is JSON, and a JSON string when it is not — the text is kept, not lost.
func oneLine(input json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(input)) == 0 {
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, input); err != nil {
		quoted, _ := json.Marshal(string(input))
		return quoted
	}
	return compact.Bytes()
}

// writeLine writes the value as one JSON line, with its newline. The signs of the markup are not
// escaped: the document is read as it is and compared by bytes with the examples of the record.
func writeLine(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(value)
}

// windowJSON, outcomeJSON and headerJSON are the header as its line carries it: the times are
// the stamps of the document, a missing time or path is null.
type windowJSON struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type outcomeJSON struct {
	State      string  `json:"state"`
	Error      string  `json:"error"`
	StartedAt  string  `json:"started_at"`
	FinishedAt *string `json:"finished_at"`
}

type headerJSON struct {
	Format     string      `json:"format"`
	Kind       string      `json:"kind"`
	Call       int64       `json:"call"`
	Task       int64       `json:"task"`
	Attempt    int64       `json:"attempt"`
	Role       string      `json:"role"`
	Session    string      `json:"session"`
	Agent      string      `json:"agent"`
	Store      string      `json:"store"`
	ExportedAt string      `json:"exported_at"`
	Window     windowJSON  `json:"window"`
	Outcome    outcomeJSON `json:"outcome"`
	Log        *string     `json:"log"`
	File       *string     `json:"file"`
	Reasoning  string      `json:"reasoning"`
	Counts     Counts      `json:"counts"`
	Outside    Outside     `json:"outside"`
	Warnings   []string    `json:"warnings"`
}

func (h Header) json() headerJSON {
	outcome := outcomeJSON{
		State:      h.Outcome.State,
		Error:      h.Outcome.Error,
		StartedAt:  stampOf(h.Outcome.StartedAt),
		FinishedAt: stamp(h.Outcome.FinishedAt),
	}
	return headerJSON{
		Format:     h.Format,
		Kind:       h.Kind,
		Call:       h.Call,
		Task:       h.Task,
		Attempt:    h.Attempt,
		Role:       h.Role,
		Session:    h.Session,
		Agent:      h.Agent,
		Store:      h.Store,
		ExportedAt: stampOf(h.ExportedAt),
		Window:     windowJSON{From: stampOf(h.Window.From), To: stampOf(h.Window.To)},
		Outcome:    outcome,
		Log:        h.Log,
		File:       h.File,
		Reasoning:  h.Reasoning,
		Counts:     h.Counts,
		Outside:    h.Outside,
		Warnings:   h.Warnings,
	}
}

// entryJSON holds the fields every entry has; the kinds add theirs after them. A missing time is
// null, the session of a child session stands only in the entries of one.
type entryJSON struct {
	N       int64   `json:"n"`
	Kind    string  `json:"kind"`
	At      *string `json:"at"`
	Session string  `json:"session,omitempty"`
}

type messageJSON struct {
	entryJSON
	Role string `json:"role"`
	Text string `json:"text"`
}

type reasoningJSON struct {
	entryJSON
	DurationMS *int64 `json:"duration_ms,omitempty"`
	Text       string `json:"text"`
}

type toolJSON struct {
	entryJSON
	DurationMS *int64          `json:"duration_ms,omitempty"`
	Name       string          `json:"name"`
	Status     string          `json:"status"`
	Input      json.RawMessage `json:"input"`
	Output     string          `json:"output"`
	Error      string          `json:"error"`
}

type stepJSON struct {
	entryJSON
	Phase string `json:"phase"`
}

type errorJSON struct {
	entryJSON
	Text string `json:"text"`
}

// json returns the entry as the line of the document: the fields every entry has, then the
// fields of its kind. duration_ms is left out while it is unknown.
func (e Entry) json() any {
	common := entryJSON{N: int64(e.N), Kind: e.Kind, At: stamp(e.At), Session: e.Session}
	switch e.Kind {
	case KindMessage:
		return messageJSON{entryJSON: common, Role: e.Role, Text: e.Text}
	case KindReasoning:
		return reasoningJSON{entryJSON: common, DurationMS: e.DurationMS, Text: e.Text}
	case KindTool:
		return toolJSON{entryJSON: common, DurationMS: e.DurationMS, Name: e.Name, Status: e.Status,
			Input: oneLine(e.Input), Output: e.Output, Error: e.Error}
	case KindStep:
		return stepJSON{entryJSON: common, Phase: e.Phase}
	case KindError:
		return errorJSON{entryJSON: common, Text: e.Text}
	}
	return common
}

// Text returns the document in the text view. The first line names the call; then every field of
// the header stands on its own line as `name: value` — except format, kind and call —, the
// nested ones through a dot. An empty list is «нет»; empty strings and null are left out, as the
// empty fields of an entry. Every entry is a block: its first line is `## <n> · <at> · <kind>` —
// `-` for an entry without a time —, with the role for a message and the name and the status for
// a tool; then the fields of the entry, one per line: the input of a tool as JSON on one line,
// the texts and the outputs as they are, on as many lines as they have.
func (d Document) Text() string {
	var b strings.Builder
	h := &d.Header
	fmt.Fprintf(&b, "# Сессия вызова %d\n", h.Call)
	num(&b, "task", h.Task)
	num(&b, "attempt", h.Attempt)
	field(&b, "role", h.Role)
	field(&b, "session", h.Session)
	field(&b, "agent", h.Agent)
	field(&b, "store", h.Store)
	field(&b, "exported_at", stampOf(h.ExportedAt))
	field(&b, "window.from", stampOf(h.Window.From))
	field(&b, "window.to", stampOf(h.Window.To))
	field(&b, "outcome.state", h.Outcome.State)
	field(&b, "outcome.error", h.Outcome.Error)
	field(&b, "outcome.started_at", stampOf(h.Outcome.StartedAt))
	if h.Outcome.FinishedAt != nil {
		field(&b, "outcome.finished_at", stampOf(*h.Outcome.FinishedAt))
	}
	if h.Log != nil {
		field(&b, "log", *h.Log)
	}
	if h.File != nil {
		field(&b, "file", *h.File)
	}
	field(&b, "reasoning", h.Reasoning)
	num(&b, "counts.message", int64(h.Counts.Message))
	num(&b, "counts.reasoning", int64(h.Counts.Reasoning))
	num(&b, "counts.tool", int64(h.Counts.Tool))
	num(&b, "counts.step", int64(h.Counts.Step))
	num(&b, "counts.error", int64(h.Counts.Error))
	num(&b, "counts.other", int64(h.Counts.Other))
	num(&b, "outside.before", int64(h.Outside.Before))
	num(&b, "outside.after", int64(h.Outside.After))
	if len(h.Warnings) == 0 {
		field(&b, "warnings", "нет")
	}
	for _, warning := range h.Warnings {
		field(&b, "warnings", warning)
	}
	for _, e := range d.Entries {
		b.WriteByte('\n')
		at := "-"
		if e.At != nil {
			at = stampOf(*e.At)
		}
		title := fmt.Sprintf("## %d · %s · %s", e.N, at, e.Kind)
		switch e.Kind {
		case KindMessage:
			title += " · " + e.Role
		case KindTool:
			title += " · " + e.Name + " · " + e.Status
		}
		b.WriteString(title)
		b.WriteByte('\n')
		field(&b, "session", e.Session)
		switch e.Kind {
		case KindMessage, KindError:
			field(&b, "text", e.Text)
		case KindReasoning:
			duration(&b, e.DurationMS)
			field(&b, "text", e.Text)
		case KindTool:
			duration(&b, e.DurationMS)
			field(&b, "input", string(oneLine(e.Input)))
			field(&b, "output", e.Output)
			field(&b, "error", e.Error)
		case KindStep:
			field(&b, "phase", e.Phase)
		}
	}
	return b.String()
}

// field prints the line `name: value` of the text view; an empty value is left out.
func field(b *strings.Builder, name, value string) {
	if value != "" {
		b.WriteString(name)
		b.WriteString(": ")
		b.WriteString(value)
		b.WriteByte('\n')
	}
}

// num prints the line of a number: zero is a value too.
func num(b *strings.Builder, name string, value int64) {
	field(b, name, strconv.FormatInt(value, 10))
}

// duration prints the line with the duration of the entry; an unknown duration is left out.
func duration(b *strings.Builder, ms *int64) {
	if ms != nil {
		num(b, "duration_ms", *ms)
	}
}
