package kilosqlite

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// Types of the parts of the database of Kilo and the roles of its messages that the store
// exports; a part of another type and a message of another role are counted as other.
const (
	roleUser      = "user"
	roleAssistant = "assistant"

	typeText       = "text"
	typeReasoning  = "reasoning"
	typeTool       = "tool"
	typeStepStart  = "step-start"
	typeStepFinish = "step-finish"
)

// span is a period in the data of a part: its start and end in milliseconds of the epoch; a
// missing end is nil.
type span struct {
	Start *int64 `json:"start"`
	End   *int64 `json:"end"`
}

// at returns the start of the period, nil when there is none.
func (s *span) at() *time.Time {
	if s == nil {
		return nil
	}
	return timeOf(s.Start)
}

// duration returns the length of the period in milliseconds, nil when it is unknown.
func (s *span) duration() *int64 {
	if s == nil || s.Start == nil || s.End == nil || *s.End < *s.Start {
		return nil
	}
	ms := *s.End - *s.Start
	return &ms
}

// timeOf returns the time of the milliseconds of the epoch, nil when there are none.
func timeOf(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := time.UnixMilli(*ms).UTC()
	return &t
}

// messageData is the data of a row of the table message: the role of the message among what the
// store reads.
type messageData struct {
	Role string `json:"role"`
}

// partData is the data of a row of the table part: the type tells which of the other fields
// carry something. State belongs to a tool.
type partData struct {
	Type  string     `json:"type"`
	Text  string     `json:"text"`
	Time  *span      `json:"time"`
	Tool  string     `json:"tool"`
	State *toolState `json:"state"`
}

// toolState is the state of a call of a tool: its status, input, output, error and time.
type toolState struct {
	Status string          `json:"status"`
	Input  json.RawMessage `json:"input"`
	Output string          `json:"output"`
	Error  string          `json:"error"`
	Time   *span           `json:"time"`
}

// message is a row of the table message of the session: its time — nil when the row has none —,
// the parsed data and the warnings of what it did not export.
type message struct {
	id       string
	at       *time.Time
	data     messageData
	warnings map[string]int
}

// part is a row of the table part: its time — nil when the row has none — and the parsed data.
type part struct {
	id   string
	at   *time.Time
	data partData
}

// parseMessage reads the data of the message; data that is not a JSON object is the error of the
// unknown format.
func parseMessage(id, data string) (message, error) {
	var parsed messageData
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		return message{}, unknownFormat("ожидался объект в data сообщения "+id, found(data))
	}
	return message{id: id, data: parsed, warnings: map[string]int{}}, nil
}

// parsePart reads the data of the part; data that is not a JSON object is the error of the
// unknown format.
func parsePart(id, data string) (part, error) {
	var parsed partData
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		return part{}, unknownFormat("ожидался объект в data части "+id, found(data))
	}
	return part{id: id, data: parsed}, nil
}

// time returns the time of the part: its own — the start the data keeps, else the time of its
// row —, without it the time of the message.
func (p *part) time(ofMessage *time.Time) *time.Time {
	if at := p.data.Time.at(); at != nil {
		return at
	}
	if p.data.State != nil {
		if at := p.data.State.Time.at(); at != nil {
			return at
		}
	}
	if p.at != nil {
		return p.at
	}
	return ofMessage
}

// entries returns the entries of the message — inside it the record of the message stands before
// the parts of the user, or every part of the assistant stands in its place — and the number of
// the parts and the messages without an entry. What was not exported is named in the warnings
// of the message: by the type of the part, by the role of the message, by the missing field.
func (m *message) entries(parts []part) ([]agentsession.Entry, int) {
	switch m.data.Role {
	case roleUser:
		return m.user(parts)
	case roleAssistant:
		return m.assistant(parts)
	}
	role := m.data.Role
	if role == "" {
		role = "без роли"
	}
	m.warnings["сообщение роли "+role]++
	return nil, 1
}

// user returns the entries of a message of the user: one record of the message with the texts of
// its parts text in their order, through a newline. The parts of other types of the message make
// no record: each is one unit of other and is named with its type.
func (m *message) user(parts []part) ([]agentsession.Entry, int) {
	var (
		texts []string
		other int
	)
	for i := range parts {
		p := &parts[i]
		if p.data.Type == typeText {
			texts = append(texts, p.data.Text)
			continue
		}
		other++
		m.warnings["части иного типа в сообщении user: "+typeName(p.data.Type)]++
	}
	entry := agentsession.Entry{Kind: agentsession.KindMessage, At: m.at, Role: roleUser,
		Text: strings.Join(texts, "\n")}
	return []agentsession.Entry{entry}, other
}

// assistant returns the entries of a message of the assistant: every part stands in its place —
// text as a record of the message, reasoning, tool and step as themselves; a part of another
// type makes no record: it is one unit of other, named with its type. A record without an
// expected field goes with the empty field and a warning.
func (m *message) assistant(parts []part) ([]agentsession.Entry, int) {
	entries := make([]agentsession.Entry, 0, len(parts))
	other := 0
	for i := range parts {
		p := &parts[i]
		switch p.data.Type {
		case typeText:
			entries = append(entries, agentsession.Entry{Kind: agentsession.KindMessage, At: p.time(m.at),
				Role: roleAssistant, Text: p.data.Text})
		case typeReasoning:
			entries = append(entries, agentsession.Entry{Kind: agentsession.KindReasoning, At: p.time(m.at),
				DurationMS: p.data.Time.duration(), Text: p.data.Text})
		case typeTool:
			entries = append(entries, m.tool(p))
		case typeStepStart, typeStepFinish:
			phase := agentsession.PhaseStart
			if p.data.Type == typeStepFinish {
				phase = agentsession.PhaseFinish
			}
			entries = append(entries, agentsession.Entry{Kind: agentsession.KindStep, At: p.time(m.at),
				Phase: phase})
		default:
			other++
			m.warnings["части неизвестного типа "+typeName(p.data.Type)]++
		}
	}
	return entries, other
}

// tool returns the entry of a call of a tool: its name, status, input, output, error and
// duration; a missing name or state leaves the field empty and is named in the warnings.
func (m *message) tool(p *part) agentsession.Entry {
	entry := agentsession.Entry{Kind: agentsession.KindTool, At: p.time(m.at), Name: p.data.Tool}
	if p.data.Tool == "" {
		m.warnings["записи без поля tool"]++
	}
	if state := p.data.State; state != nil {
		entry.Status = state.Status
		entry.Input = state.Input
		entry.Output = state.Output
		entry.Error = state.Error
		if state.Time != nil {
			if at := state.Time.at(); at != nil {
				entry.At = at
			}
			entry.DurationMS = state.Time.duration()
		}
		if state.Status == "" {
			m.warnings["записи без поля status"]++
		}
	} else {
		m.warnings["записи без поля state"]++
	}
	return entry
}

// typeName names the type of a part in a warning: the type, or «без type» when the data has none.
func typeName(typ string) string {
	if typ == "" {
		return "без type"
	}
	return typ
}
