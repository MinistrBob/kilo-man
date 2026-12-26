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

// object is the data of a row as the store reads it: field by field, each on its own. A field
// of another type than expected is not an error of the format — the format changed in part —:
// it is read as missing and named in the warnings, and the rest of the record is exported.
type object map[string]json.RawMessage

// str returns the string of the field; ok is false when the field is missing or is not a string.
func (o object) str(name string) (string, bool) {
	var value string
	raw, here := o[name]
	if !here || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// raw returns the field as it is — the input of a tool —; nil when it is missing or is null.
func (o object) raw(name string) json.RawMessage {
	raw, here := o[name]
	if !here || string(raw) == "null" {
		return nil
	}
	return raw
}

// obj returns the object of the field; ok is false when the field is missing or is not an object.
func (o object) obj(name string) (object, bool) {
	var value object
	raw, here := o[name]
	if !here || json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	return value, true
}

// num returns the integer of the field, nil when the field is missing or is not a number.
func (o object) num(name string) *int64 {
	var value int64
	raw, here := o[name]
	if !here || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return &value
}

// parseObject reads the data of a row as an object; data that is not a JSON object is the error
// of the unknown format.
func parseObject(data string) (object, error) {
	var fields object
	if err := json.Unmarshal([]byte(data), &fields); err != nil {
		return nil, err
	}
	return fields, nil
}

// span is a period in the data of a part: its start and end in milliseconds of the epoch; a
// missing end is nil.
type span struct {
	Start *int64
	End   *int64
}

// spanOf reads the period from the field of the object; ok is false without a readable period.
func spanOf(o object, name string) (*span, bool) {
	field, ok := o.obj(name)
	if !ok {
		return nil, false
	}
	return &span{Start: field.num("start"), End: field.num("end")}, true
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

// messageData is what the store reads of the data of a row of the table message: the role of the
// message, empty when the data has none.
type messageData struct {
	Role string
}

// partData is what the store reads of the data of a row of the table part: the type tells which
// of the other fields mean something; State belongs to a tool.
type partData struct {
	Type  string
	Text  string
	Time  *span
	Tool  string
	State *toolState
}

// toolState is the state of a call of a tool: its status, input, output, error and time.
type toolState struct {
	Status string
	Input  json.RawMessage
	Output string
	Error  string
	Time   *span
}

// message is a row of the table message of the session: its time — nil when the row has none —,
// the parsed data and the warnings of what it did not export. Session names the child session
// the message belongs to and stays empty for a message of the session of the call itself.
type message struct {
	id       string
	session  string
	at       *time.Time
	data     messageData
	warnings map[string]int
}

// part is a row of the table part: its time — nil when the row has none —, the parsed data and
// the warnings of the fields that were not as expected.
type part struct {
	id       string
	at       *time.Time
	data     partData
	warnings map[string]int
}

// parseMessage reads the role of the message; the type of a part is read apart from its other
// fields, and so is the role. Data that is not a JSON object is the error of the unknown format.
func parseMessage(id, data string) (message, error) {
	fields, err := parseObject(data)
	if err != nil {
		return message{}, unknownFormat("ожидался объект в data сообщения "+id, found(data))
	}
	role, _ := fields.str("role")
	return message{id: id, data: messageData{Role: role}, warnings: map[string]int{}}, nil
}

// parsePart reads the type of the part apart from its other fields, then only the fields its
// type needs. A field of another type than expected is not read and is named in the warnings of
// the part; a part of a type the store does not know is read by its type alone.
func parsePart(id, data string) (part, error) {
	fields, err := parseObject(data)
	if err != nil {
		return part{}, unknownFormat("ожидался объект в data части "+id, found(data))
	}
	p := part{id: id, warnings: map[string]int{}}
	p.data.Type, _ = fields.str("type")
	switch p.data.Type {
	case typeText, typeReasoning:
		p.data.Text = p.text(fields, "text")
		if p.data.Type == typeReasoning {
			p.data.Time = p.period(fields)
		}
	case typeTool:
		p.data.Tool = p.text(fields, "tool")
		p.data.State = p.state(fields)
	case typeStepStart, typeStepFinish:
		p.data.Time = p.period(fields)
	}
	return p, nil
}

// text reads the string of the field — text of a text or a reasoning, the name of a tool. A
// missing field is named in the warnings, as a record without an expected field; so is a field
// of another type.
func (p *part) text(fields object, name string) string {
	value, ok := fields.str(name)
	if _, here := fields[name]; !here {
		p.warnings["записи без поля "+name]++
	} else if !ok {
		p.mistyped(fields, name)
	}
	return value
}

// period reads the time of the part; a field of another type is named in the warnings.
func (p *part) period(fields object) *span {
	span, ok := spanOf(fields, "time")
	if !ok {
		p.mistyped(fields, "time")
		return nil
	}
	return span
}

// state reads the state of a tool field by field; a field of another type is named in the
// warnings and stays empty.
func (p *part) state(fields object) *toolState {
	field, ok := fields.obj("state")
	if !ok {
		p.mistyped(fields, "state")
		return nil
	}
	state := &toolState{Input: field.raw("input")}
	if state.Status, ok = field.str("status"); !ok {
		p.mistyped(field, "status")
	}
	if state.Output, ok = field.str("output"); !ok {
		p.mistyped(field, "output")
	}
	if state.Error, ok = field.str("error"); !ok {
		p.mistyped(field, "error")
	}
	if state.Time, ok = spanOf(field, "time"); !ok {
		p.mistyped(field, "time")
	}
	return state
}

// mistyped names the field of another type than expected in the warnings of the part; a field
// that is missing names nothing here: the entries name it.
func (p *part) mistyped(fields object, name string) {
	if _, here := fields[name]; here {
		p.warnings["записи с иным типом поля "+name]++
	}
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
	for i := range parts {
		for warning, n := range parts[i].warnings {
			m.warnings[warning] += n
		}
	}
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
// duration; a missing name was named in the warnings when the part was read, a missing status
// or state is named here — the field stays empty.
func (m *message) tool(p *part) agentsession.Entry {
	entry := agentsession.Entry{Kind: agentsession.KindTool, At: p.time(m.at), Name: p.data.Tool}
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
