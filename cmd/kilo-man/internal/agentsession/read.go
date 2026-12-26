package agentsession

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// Read returns the document its JSON lines give — the header first, then one entry per line —,
// as JSON writes it: the times come back and the header keeps the counts and the warnings it
// carries. A stream that is no such document is an error: one that is cut off, not JSON, whose
// first line is no header of the format or that has a line which is no entry.
func Read(r io.Reader) (Document, error) {
	dec := json.NewDecoder(r)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return Document{}, fmt.Errorf("заголовок выгрузки не читается: %w", err)
	}
	var line headerJSON
	if err := json.Unmarshal(raw, &line); err != nil {
		return Document{}, fmt.Errorf("заголовок выгрузки не разбирается: %w", err)
	}
	if line.Format != Format || line.Kind != KindHeader {
		return Document{}, fmt.Errorf("первая строка — не заголовок %s: format %q, kind %q", Format,
			line.Format, line.Kind)
	}
	head, err := line.header()
	if err != nil {
		return Document{}, err
	}
	document := Document{Header: head, Entries: []Entry{}}
	for {
		// The lines are read to the end of the stream: a document cut off between its lines is
		// told by the error of the last read, which More alone leaves out.
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				return document, nil
			}
			return Document{}, fmt.Errorf("запись %d не читается: %w", len(document.Entries)+1, err)
		}
		var entry lineJSON
		if err := json.Unmarshal(raw, &entry); err != nil {
			return Document{}, fmt.Errorf("запись %d не разбирается: %w", len(document.Entries)+1, err)
		}
		if !known(entry.Kind) {
			return Document{}, fmt.Errorf("запись %d вида %q — не запись выгрузки", len(document.Entries)+1,
				entry.Kind)
		}
		read, err := entry.entry()
		if err != nil {
			return Document{}, fmt.Errorf("запись %d: %w", len(document.Entries)+1, err)
		}
		document.Entries = append(document.Entries, read)
	}
}

// known reports whether the kind is one of the five kinds of the entries.
func known(kind string) bool {
	switch kind {
	case KindMessage, KindReasoning, KindTool, KindStep, KindError:
		return true
	}
	return false
}

// header returns the header as the document keeps it; a time that does not parse is an error.
func (h headerJSON) header() (Header, error) {
	exportedAt, err := readStamp("exported_at", h.ExportedAt)
	if err != nil {
		return Header{}, err
	}
	from, err := readStamp("window.from", h.Window.From)
	if err != nil {
		return Header{}, err
	}
	to, err := readStamp("window.to", h.Window.To)
	if err != nil {
		return Header{}, err
	}
	startedAt, err := readStamp("outcome.started_at", h.Outcome.StartedAt)
	if err != nil {
		return Header{}, err
	}
	head := Header{
		Format:     h.Format,
		Kind:       h.Kind,
		Call:       h.Call,
		Task:       h.Task,
		Attempt:    h.Attempt,
		Role:       h.Role,
		Session:    h.Session,
		Agent:      h.Agent,
		Store:      h.Store,
		ExportedAt: exportedAt,
		Window:     Window{From: from, To: to},
		Outcome:    Outcome{State: h.Outcome.State, Error: h.Outcome.Error, StartedAt: startedAt},
		Log:        h.Log,
		File:       h.File,
		Reasoning:  h.Reasoning,
		Counts:     h.Counts,
		Outside:    h.Outside,
		Warnings:   h.Warnings,
	}
	if h.Outcome.FinishedAt != nil {
		finishedAt, err := readStamp("outcome.finished_at", *h.Outcome.FinishedAt)
		if err != nil {
			return Header{}, err
		}
		head.Outcome.FinishedAt = &finishedAt
	}
	return head, nil
}

// readStamp parses the time of a line of the document: RFC3339, as the stamps carry it.
func readStamp(name, value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s %q: %w", name, value, err)
	}
	return parsed, nil
}

// lineJSON is an entry as its line carries it: the fields of every kind beside one another —
// a kind leaves the fields of the other kinds out. The time is null when there is none.
type lineJSON struct {
	N          int64           `json:"n"`
	Kind       string          `json:"kind"`
	At         *string         `json:"at"`
	Session    string          `json:"session,omitempty"`
	Role       string          `json:"role,omitempty"`
	Text       string          `json:"text,omitempty"`
	DurationMS *int64          `json:"duration_ms,omitempty"`
	Name       string          `json:"name,omitempty"`
	Status     string          `json:"status,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Output     string          `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	Phase      string          `json:"phase,omitempty"`
}

// entry returns the entry of the line: the input of a tool that came as null is none, as the
// export keeps it. A time that does not parse is an error.
func (l lineJSON) entry() (Entry, error) {
	entry := Entry{
		N:          int(l.N),
		Kind:       l.Kind,
		Session:    l.Session,
		DurationMS: l.DurationMS,
		Role:       l.Role,
		Name:       l.Name,
		Status:     l.Status,
		Output:     l.Output,
		Error:      l.Error,
		Text:       l.Text,
		Phase:      l.Phase,
	}
	if string(l.Input) != "null" {
		entry.Input = l.Input
	}
	if l.At != nil {
		at, err := readStamp("at", *l.At)
		if err != nil {
			return Entry{}, err
		}
		entry.At = &at
	}
	return entry, nil
}
