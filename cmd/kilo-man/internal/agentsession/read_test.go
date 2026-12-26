package agentsession

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// TestReadReturnsTheDocumentJSONWrites covers the way back of the lines: a document JSON wrote
// — the header with its counts and warnings, the entries of every kind with and without their
// optional fields —, read anew, is the same document by its fields, and its lines, its summary
// and its text view are equal by bytes. A summary — the header alone — is a document without
// entries.
func TestReadReturnsTheDocumentJSONWrites(t *testing.T) {
	path := "/var/log/kilo-man/call-7.session.jsonl"
	head := Header{Format: Format, Kind: KindHeader, Call: 7, Session: "ses_7", Agent: kilo.Name,
		Store: kilo.Store, ExportedAt: at("2026-12-25T09:00:00.500Z"),
		Window:    Window{From: at("2026-12-25T08:00:00Z"), To: at("2026-12-25T08:30:00Z")},
		Outcome:   Outcome{State: "active", StartedAt: at("2026-12-25T08:00:00Z")},
		File:      &path,
		Reasoning: ReasoningNone,
		Counts:    Counts{Message: 1, Error: 1, Other: 2},
		Outside:   Outside{Before: 1},
		Warnings:  []string{"предупреждение"}}
	entries := []Entry{
		{Kind: KindMessage, N: 1, Role: RoleUser, Text: "без времени"},
		{Kind: KindTool, N: 2, At: timeOf("2026-12-25T08:00:01Z"), Session: "ses_child", DurationMS: ms(5),
			Name: "bash", Status: "error", Input: []byte(`{"a":1}`), Output: "вывод", Error: "ошибка"},
		{Kind: KindTool, N: 3, Name: "read", Status: "completed"},
		{Kind: KindError, N: 4, At: timeOf("2026-12-25T08:00:02Z"), Text: "ошибка вне инструмента"},
		{Kind: KindStep, N: 5, Phase: PhaseFinish},
		{Kind: KindReasoning, N: 6, At: timeOf("2026-12-25T08:00:03Z"), Text: "рассуждение без длительности"},
	}
	for _, tc := range []struct {
		name     string
		document Document
	}{
		{name: "the example of Kilo", document: exportOfKilo(t, sessionOfKilo())},
		{name: "the example of the agent without reasoning", document: exportOfTheOther(t)},
		{name: "every kind and its optional fields", document: Document{Header: head, Entries: entries}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			written, err := tc.document.JSON()
			if err != nil {
				t.Fatalf("JSON() error = %v", err)
			}
			read, err := Read(strings.NewReader(written))
			if err != nil {
				t.Fatalf("Read() error = %v; want документ", err)
			}
			if !reflect.DeepEqual(read, tc.document) {
				t.Errorf("Read(JSON()) = %+v; want тот же документ %+v", read, tc.document)
			}
			again, err := read.JSON()
			if err != nil || again != written {
				t.Errorf("JSON() прочитанного = %q, %v; want по байтам %q", again, err, written)
			}
			if text := read.Text(); text != tc.document.Text() {
				t.Errorf("Text() прочитанного =\n%s\nwant по байтам\n%s", text, tc.document.Text())
			}
			summary, err := Read(strings.NewReader(written[:strings.Index(written, "\n")+1]))
			if err != nil || !reflect.DeepEqual(summary.Header, tc.document.Header) || len(summary.Entries) != 0 {
				t.Errorf("Read(заголовок) = %+v, %v; want документ из одного заголовка %+v", summary, err,
					tc.document.Header)
			}
		})
	}
}

// exportOfTheOther exports call 45 — the second example of section 2 of the record — through a
// double of the store of the agent that keeps no reasoning.
func exportOfTheOther(t *testing.T) Document {
	t.Helper()
	call := Call{ID: 45, Task: 12, Attempt: 14, Role: "reviewer", Session: "0f1e…", State: Stopped,
		StartedAt: at("2026-12-24T19:50:00Z"), FinishedAt: at("2026-12-24T19:58:30Z"),
		Log: "/var/log/kilo-man/call-45.log"}
	entries := make([]Entry, 0, 28)
	stamp := at("2026-12-24T19:51:00Z")
	for i := 0; i < 6; i++ {
		entries = append(entries, Entry{Kind: KindMessage, At: &stamp, Role: "user", Text: "задание"})
	}
	for i := 0; i < 22; i++ {
		entries = append(entries, Entry{Kind: KindTool, At: &stamp, Name: "bash", Status: "completed"})
	}
	document, err := Export(context.Background(), NewRegistry(&fakeStore{agent: other,
		session: Session{Entries: entries}}), FromCall(call, at("2026-12-24T20:00:00Z")),
		at("2026-12-24T20:01:10Z"))
	if err != nil {
		t.Fatalf("Export() вызова 45 error = %v", err)
	}
	return document
}

// cut is a stream that ends with an error instead of the end of the document, as a connection
// that breaks between two lines.
type cut struct{}

func (cut) Read([]byte) (int, error) {
	return 0, errors.New("соединение оборвано")
}

// TestReadTellsWhatIsNoDocument covers the refusals: a stream that is empty, not JSON, not a
// header of the format first, cut off in a line or between the lines, or with a line that is no
// entry — each is an error naming the place, never a document.
func TestReadTellsWhatIsNoDocument(t *testing.T) {
	header, err := exportOfKilo(t, Session{}).Summary()
	if err != nil {
		t.Fatalf("Summary() error = %v", err)
	}
	replace := func(from, to string) string {
		return strings.Replace(header, from, to, 1)
	}
	for _, tc := range []struct {
		name string
		give io.Reader
		want string
	}{
		{name: "empty", give: strings.NewReader(""), want: "заголовок выгрузки не читается"},
		{name: "not JSON", give: strings.NewReader("not json\n"), want: "заголовок выгрузки не читается"},
		{name: "an array", give: strings.NewReader("[1,2]\n"), want: "заголовок выгрузки не разбирается"},
		{name: "an entry first", give: strings.NewReader(`{"n":1,"kind":"step","at":null,"phase":"start"}` + "\n"),
			want: `не заголовок kilo-man.session/1: format "", kind "step"`},
		{name: "another format", give: strings.NewReader(replace("kilo-man.session/1", "kilo-man.session/2")),
			want: `не заголовок kilo-man.session/1: format "kilo-man.session/2"`},
		{name: "a time that does not parse", give: strings.NewReader(replace("2026-12-24T19:40:05.123Z", "сейчас")),
			want: `exported_at "сейчас"`},
		{name: "a line that is not JSON", give: strings.NewReader(header + "not json\n"),
			want: "запись 1 не читается"},
		{name: "a line cut off", give: strings.NewReader(header + `{"n":1,"kind":"mess`),
			want: "запись 1 не читается"},
		{name: "a line of another kind", give: strings.NewReader(header + `{"n":1,"kind":"other"}` + "\n"),
			want: `запись 1 вида "other" — не запись выгрузки`},
		{name: "an entry whose time does not parse",
			give: strings.NewReader(header + `{"n":1,"kind":"error","at":"now"}` + "\n"), want: `запись 1: at "now"`},
		{name: "cut off inside the header", give: strings.NewReader(header[:len(header)-12]),
			want: "заголовок выгрузки не читается"},
		{name: "cut off between the lines", give: io.MultiReader(strings.NewReader(header), cut{}),
			want: "запись 1 не читается: соединение оборвано"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := Read(tc.give)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Read() = %+v, %v; want ошибка с %q", document, err, tc.want)
			}
		})
	}
}
