package agentsession

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The call 131 of the examples of the record: a developer with reasoning, stopped.
var (
	call131 = Call{ID: 131, Task: 66, Attempt: 70, Role: "developer", Session: "ses_7f3a…", State: Stopped,
		StartedAt: at("2026-12-24T18:02:11Z"), FinishedAt: at("2026-12-24T18:31:47Z"),
		Log: "/var/log/kilo-man/call-131.log"}
	exported131 = at("2026-12-24T19:40:05.123Z")
)

// headerOfReasoning is the first example of section 2 of the record.
const headerOfReasoning = `{"format":"kilo-man.session/1","kind":"header","call":131,"task":66,"attempt":70,` +
	`"role":"developer","session":"ses_7f3a…","agent":"kilo","store":"kilo-sqlite",` +
	`"exported_at":"2026-12-24T19:40:05.123Z","window":{"from":"2026-12-24T18:02:11.000Z",` +
	`"to":"2026-12-24T18:31:47.000Z"},"outcome":{"state":"stopped","error":"",` +
	`"started_at":"2026-12-24T18:02:11.000Z","finished_at":"2026-12-24T18:31:47.000Z"},` +
	`"log":"/var/log/kilo-man/call-131.log","file":null,"reasoning":"stored","counts":{"message":4,` +
	`"reasoning":70,"tool":137,"step":142,"error":0,"other":0},"outside":{"before":0,"after":0},` +
	`"warnings":[]}` + "\n"

// headerOfAgentWithoutReasoning is the second example of section 2 of the record.
const headerOfAgentWithoutReasoning = `{"format":"kilo-man.session/1","kind":"header","call":45,"task":12,` +
	`"attempt":14,"role":"reviewer","session":"0f1e…","agent":"test-agent","store":"test-files",` +
	`"exported_at":"2026-12-24T20:01:10.000Z","window":{"from":"2026-12-24T19:50:00.000Z",` +
	`"to":"2026-12-24T19:58:30.000Z"},"outcome":{"state":"stopped","error":"",` +
	`"started_at":"2026-12-24T19:50:00.000Z","finished_at":"2026-12-24T19:58:30.000Z"},` +
	`"log":"/var/log/kilo-man/call-45.log","file":null,"reasoning":"absent","counts":{"message":6,` +
	`"reasoning":0,"tool":22,"step":0,"error":0,"other":0},"outside":{"before":0,"after":0},` +
	`"warnings":[]}` + "\n"

// at parses the time of the examples.
func at(stamp string) time.Time {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		panic(err)
	}
	return t
}

// timeOf returns the pointer to the time, as the entries carry it.
func timeOf(stamp string) *time.Time {
	t := at(stamp)
	return &t
}

// ms returns the pointer to the duration.
func ms(value int64) *int64 {
	return &value
}

// sessionOfKilo is the session behind the first example: the four entries of the example go
// first, the rest brings the counts to the ones of the header.
func sessionOfKilo() Session {
	entries := []Entry{
		{Kind: KindMessage, At: timeOf("2026-12-24T18:02:13.412Z"), Role: "user", Text: "<текст задания>"},
		{Kind: KindReasoning, At: timeOf("2026-12-24T18:02:15.001Z"), DurationMS: ms(3210),
			Text: "<рассуждение модели>"},
		{Kind: KindTool, At: timeOf("2026-12-24T18:02:19.900Z"), DurationMS: ms(400), Name: "bash",
			Status: "completed", Input: []byte(`{"command":"git status --short"}`), Output: "<вывод инструмента>"},
		{Kind: KindStep, At: timeOf("2026-12-24T18:02:20.100Z"), Phase: PhaseStart},
	}
	stamp := at("2026-12-24T18:03:00Z")
	for i := 0; i < 69; i++ {
		entries = append(entries, Entry{Kind: KindReasoning, At: &stamp, Text: "рассуждение"})
	}
	for i := 0; i < 136; i++ {
		entries = append(entries, Entry{Kind: KindTool, At: &stamp, Name: "read", Status: "completed"})
	}
	for i := 0; i < 141; i++ {
		entries = append(entries, Entry{Kind: KindStep, At: &stamp, Phase: PhaseFinish})
	}
	entries = append(entries,
		Entry{Kind: KindMessage, At: &stamp, Role: "assistant", Text: "ответ"},
		Entry{Kind: KindMessage, At: &stamp, Role: "user", Text: "замечание"},
		Entry{Kind: KindMessage, At: &stamp, Role: "assistant", Text: "правка"})
	return Session{Entries: entries}
}

// exportOfKilo exports call 131 through a double of the store of Kilo.
func exportOfKilo(t *testing.T, session Session) Document {
	t.Helper()
	stores := NewRegistry(&fakeStore{agent: kilo, session: session})
	got, err := Export(context.Background(), stores, FromCall(call131, at("2026-12-25T10:00:00Z")), exported131)
	if err != nil {
		t.Fatalf("Export() error = %v; want документ вызова 131", err)
	}
	return got
}

// TestFromCallTakesTheWindowAndTheOutcomeOfTheRecord covers the fields of the header that come
// from the record of the call: the window opens and the outcome starts at started_at; the window
// closes at finished_at of a stopped call and at the time of the command otherwise — the executor
// passes the end of the request as now and does not count it again; finished_at of the outcome
// is the one of the record, nil while it is zero; the log is the output of the record, nil while
// the path is not written.
func TestFromCallTakesTheWindowAndTheOutcomeOfTheRecord(t *testing.T) {
	now := at("2026-12-25T10:00:00Z")
	stopped := FromCall(call131, now)
	if stopped.Call != 131 || stopped.Task != 66 || stopped.Attempt != 70 || stopped.Role != "developer" ||
		stopped.Session != "ses_7f3a…" || !stopped.Window.From.Equal(call131.StartedAt) ||
		!stopped.Window.To.Equal(call131.FinishedAt) || stopped.Outcome.State != Stopped ||
		stopped.Outcome.Error != "" || !stopped.Outcome.StartedAt.Equal(call131.StartedAt) ||
		stopped.Outcome.FinishedAt == nil || !stopped.Outcome.FinishedAt.Equal(call131.FinishedAt) ||
		stopped.Log == nil || *stopped.Log != "/var/log/kilo-man/call-131.log" || stopped.File != nil {
		t.Errorf("FromCall() остановленного = %+v; want числа, роль, сессия, окно, итог и журнал из записи", stopped)
	}
	running := call131
	running.State = "active"
	running.FinishedAt = time.Time{}
	running.Log = ""
	head := FromCall(running, now)
	if !head.Window.To.Equal(now) || head.Outcome.FinishedAt != nil || head.Log != nil ||
		head.Outcome.State != "active" || !head.Outcome.StartedAt.Equal(call131.StartedAt) {
		t.Errorf("FromCall() идущего = %+v; want окно до времени команды, без finished_at и без журнала", head)
	}
	unknown := call131
	unknown.State = "unknown"
	head = FromCall(unknown, now)
	if !head.Window.To.Equal(now) || head.Outcome.FinishedAt == nil ||
		!head.Outcome.FinishedAt.Equal(call131.FinishedAt) {
		t.Errorf("FromCall() с неподтверждённой остановкой = %+v; want окно до времени команды, "+
			"finished_at итога — из записи", head)
	}
	// The executor takes the window from the request as it is: the end of the request is now.
	request := call131
	request.FinishedAt = call131.FinishedAt
	head = FromCall(request, at("2026-12-24T19:00:00Z"))
	if !head.Window.To.Equal(call131.FinishedAt) {
		t.Errorf("FromCall() по запросу: конец окна %s; want %s из записи, а не время исполнителя", head.Window.To,
			call131.FinishedAt)
	}
}

// TestExportWritesTheHeaderOfTheExamplesByBytes covers the serialization of the header: with
// exported_at of the example the header is by bytes equal to each of the two examples of section
// 2 of the record — the session with reasoning and the agent that keeps no reasoning.
func TestExportWritesTheHeaderOfTheExamplesByBytes(t *testing.T) {
	got, err := exportOfKilo(t, sessionOfKilo()).Summary()
	if err != nil {
		t.Fatalf("Summary() error = %v", err)
	}
	if got != headerOfReasoning {
		t.Errorf("Summary() вызова 131 =\n%s\nwant по байтам\n%s", got, headerOfReasoning)
	}

	call45 := Call{ID: 45, Task: 12, Attempt: 14, Role: "reviewer", Session: "0f1e…", State: Stopped,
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
	stores := NewRegistry(&fakeStore{agent: other, session: Session{Entries: entries}})
	doc, err := Export(context.Background(), stores, FromCall(call45, at("2026-12-24T20:00:00Z")),
		at("2026-12-24T20:01:10Z"))
	if err != nil {
		t.Fatalf("Export() вызова 45 error = %v", err)
	}
	got, err = doc.Summary()
	if err != nil {
		t.Fatalf("Summary() вызова 45 error = %v", err)
	}
	if got != headerOfAgentWithoutReasoning {
		t.Errorf("Summary() вызова 45 =\n%s\nwant по байтам\n%s", got, headerOfAgentWithoutReasoning)
	}
}

// TestExportWritesTheEntriesOfTheExampleByBytes covers the entries after the header: one entry
// per line, with n, kind and at in the stamp of the record, duration_ms only when it is known,
// and the fields of every kind in the order of the example.
func TestExportWritesTheEntriesOfTheExampleByBytes(t *testing.T) {
	got, err := exportOfKilo(t, Session{Entries: sessionOfKilo().Entries[:4]}).JSON()
	if err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	want := headerOfReasoning +
		`{"n":1,"kind":"message","at":"2026-12-24T18:02:13.412Z","role":"user","text":"<текст задания>"}` + "\n" +
		`{"n":2,"kind":"reasoning","at":"2026-12-24T18:02:15.001Z","duration_ms":3210,` +
		`"text":"<рассуждение модели>"}` + "\n" +
		`{"n":3,"kind":"tool","at":"2026-12-24T18:02:19.900Z","duration_ms":400,"name":"bash",` +
		`"status":"completed","input":{"command":"git status --short"},"output":"<вывод инструмента>","error":""}` +
		"\n" +
		`{"n":4,"kind":"step","at":"2026-12-24T18:02:20.100Z","phase":"start"}` + "\n"
	// The header of this document counts four entries; the one of the example counts the whole
	// session — the header has its own test by bytes.
	want = want[strings.Index(want, "\n")+1:]
	entries := got[strings.Index(got, "\n")+1:]
	if entries != want {
		t.Errorf("JSON() записи =\n%s\nwant по байтам\n%s", entries, want)
	}
}

// TestExportLeavesOutWhatIsUnknown covers the optional fields of the entries: a missing time is
// null, an unknown duration and the session of a child session are left out, and the entry of
// the call itself does not name the session.
func TestExportLeavesOutWhatIsUnknown(t *testing.T) {
	session := Session{Entries: []Entry{
		{Kind: KindMessage, Role: RoleUser, Text: "сообщение без времени"},
		{Kind: KindReasoning, At: timeOf("2026-12-24T18:02:15.001Z"), Text: "без длительности"},
		{Kind: KindError, At: timeOf("2026-12-24T18:02:16Z"), Text: "ошибка вне инструмента"},
		{Kind: KindTool, At: timeOf("2026-12-24T18:02:17Z"), Name: "bash", Status: "error",
			Error: "exit status 1"},
		{Kind: KindStep, At: timeOf("2026-12-24T18:02:18Z"), Phase: PhaseFinish, Session: "ses_child"},
	}}
	got, err := exportOfKilo(t, session).JSON()
	if err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	want := []string{
		`{"n":1,"kind":"message","at":null,"role":"user","text":"сообщение без времени"}`,
		`{"n":2,"kind":"reasoning","at":"2026-12-24T18:02:15.001Z","text":"без длительности"}`,
		`{"n":3,"kind":"error","at":"2026-12-24T18:02:16.000Z","text":"ошибка вне инструмента"}`,
		`{"n":4,"kind":"tool","at":"2026-12-24T18:02:17.000Z","name":"bash","status":"error","input":null,` +
			`"output":"","error":"exit status 1"}`,
		`{"n":5,"kind":"step","at":"2026-12-24T18:02:18.000Z","session":"ses_child","phase":"finish"}`,
	}
	lines := strings.Split(got, "\n")
	if len(lines) != len(want)+2 {
		t.Fatalf("JSON() строк %d; want %d", len(lines), len(want)+1)
	}
	for i, line := range want {
		if lines[i+1] != line {
			t.Errorf("JSON() строка %d =\n%s\nwant\n%s", i+2, lines[i+1], line)
		}
	}
}

// TestExportChoosesReasoningByTheAgentAndTheCounter covers the field reasoning: an agent that
// keeps no reasoning gives absent whatever the entries are; one that keeps them gives stored or
// none by the counter of the entries of the reasoning.
func TestExportChoosesReasoningByTheAgentAndTheCounter(t *testing.T) {
	reasoned := Session{Entries: []Entry{{Kind: KindReasoning, Text: "рассуждение"}}}
	for _, tc := range []struct {
		name, want string
		agent      Agent
		entries    []Entry
	}{
		{name: "kept and present", want: ReasoningStored, agent: kilo, entries: reasoned.Entries},
		{name: "kept and absent in this call", want: ReasoningNone, agent: kilo},
		{name: "not kept by the agent", want: ReasoningAbsent, agent: other, entries: reasoned.Entries},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stores := NewRegistry(&fakeStore{agent: tc.agent, session: Session{Entries: tc.entries}})
			got, err := Export(context.Background(), stores, FromCall(call131, at("2026-12-25T10:00:00Z")),
				exported131)
			if err != nil || got.Header.Reasoning != tc.want || got.Header.Agent != tc.agent.Name ||
				got.Header.Store != tc.agent.Store {
				t.Errorf("Export() = %+v, %v; want reasoning %s, агент и хранилище %s", got.Header, err, tc.want,
					tc.agent.Name)
			}
		})
	}
}

// TestExportCountsTheEntriesAndKeepsTheOutside covers counts, outside and warnings: every kind
// is counted with the entries of the child sessions alike, the parts and messages without an
// entry are other, and an entry of a kind outside the five counts as other and is not written;
// outside comes from the session — a message without a time is not counted there; the warnings
// of the store go to the header before the warning about the cut.
func TestExportCountsTheEntriesAndKeepsTheOutside(t *testing.T) {
	stamp := at("2026-12-24T18:10:00Z")
	session := Session{
		Entries: []Entry{
			{Kind: KindMessage, At: &stamp, Role: RoleUser},
			{Kind: KindMessage, At: &stamp, Role: "assistant", Session: "ses_child"},
			{Kind: KindReasoning, At: &stamp, Session: "ses_child"},
			{Kind: KindTool, At: &stamp, Name: "bash", Status: "completed"},
			{Kind: KindStep, At: &stamp, Phase: PhaseStart, Session: "ses_child"},
			{Kind: KindError, At: &stamp},
			{Kind: "file", At: &stamp},
		},
		Outside:  Outside{Before: 3, After: 2},
		Warnings: []string{"сообщение без времени: 1", "части неизвестного типа file: 2"},
		Other:    2,
	}
	got := exportOfKilo(t, session)
	h := got.Header
	want := Counts{Message: 2, Reasoning: 1, Tool: 1, Step: 1, Error: 1, Other: 3}
	if h.Counts != want || h.Outside != (Outside{Before: 3, After: 2}) {
		t.Errorf("counts = %+v, outside = %+v; want %+v и %+v: дочерние считаются наравне, прочее — в other",
			h.Counts, h.Outside, want, session.Outside)
	}
	if len(got.Entries) != 6 || got.Entries[5].N != 6 {
		t.Errorf("записей %d, последняя с n = %d; want 6 записей с номерами по порядку, без записи иного вида",
			len(got.Entries), len(got.Entries))
	}
	if got.Entries[0].Session != "" || got.Entries[1].Session != "ses_child" || got.Entries[3].Session != "" {
		t.Errorf("session записей = %q, %q, %q; want пусто у записей самой сессии и номер у дочерней",
			got.Entries[0].Session, got.Entries[1].Session, got.Entries[3].Session)
	}
	if len(h.Warnings) != 2 || h.Warnings[0] != "сообщение без времени: 1" {
		t.Errorf("warnings = %q; want предупреждения хранилища в их порядке, без предупреждения о срезе: "+
			"первая запись — сообщение user", h.Warnings)
	}
}

// TestExportWarnsAboutTheCutOfTheWindow covers the warning about the cut: it stands only when
// the window holds no entry while messages are outside it, or when the first entry of the window
// is not a message of the user. Messages outside the window alone warn about nothing — the next
// call of the developer finds the messages of the former calls before the window.
func TestExportWarnsAboutTheCutOfTheWindow(t *testing.T) {
	stamp := at("2026-12-24T18:10:00Z")
	user := Entry{Kind: KindMessage, At: &stamp, Role: RoleUser, Text: "задание"}
	for _, tc := range []struct {
		name, want string
		entries    []Entry
		outside    Outside
	}{
		{name: "the next call of the developer: messages of the former calls before the window",
			entries: []Entry{user}, outside: Outside{Before: 12}},
		{name: "no entries and nothing outside", entries: nil},
		{name: "the window is empty while messages stand outside it", entries: nil,
			outside: Outside{Before: 3, After: 2},
			want:    "окно могло срезать записи: в окне нет записей, вне окна сообщений 5 (до окна 3, после 2)"},
		{name: "the first entry is a message of the assistant",
			entries: []Entry{{Kind: KindMessage, At: &stamp, Role: "assistant"}},
			want: "окно могло срезать записи: первая запись окна — запись message роли assistant, а не " +
				"сообщение user"},
		{name: "the first entry is a reasoning",
			entries: []Entry{{Kind: KindReasoning, At: &stamp}, user},
			want:    "окно могло срезать записи: первая запись окна — запись reasoning, а не сообщение user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := exportOfKilo(t, Session{Entries: tc.entries, Outside: tc.outside}).Header
			if tc.want == "" && len(h.Warnings) != 0 {
				t.Errorf("warnings = %q; want без предупреждения о срезе", h.Warnings)
			}
			if tc.want != "" && (len(h.Warnings) != 1 || h.Warnings[0] != tc.want) {
				t.Errorf("warnings = %q; want %q", h.Warnings, tc.want)
			}
		})
	}
}

// TestExportCutsNothing covers the sixth point of section 2: the texts, the inputs and the
// outputs of the tools go whole, on as many lines as they have — in both views; the input of a
// tool stands on one line as JSON even when the store kept it on several lines.
func TestExportCutsNothing(t *testing.T) {
	output := "первая строка\nвторая строка\n\nчетвёртая после пустой\n" + strings.Repeat("длинная строка\n", 200)
	input := []byte("{\n  \"command\": \"git status --short\",\n  \"path\": \"<файл>\"\n}")
	session := Session{Entries: []Entry{{Kind: KindTool, Name: "bash", Status: "completed", Input: input,
		Output: output}}}
	doc := exportOfKilo(t, session)
	jsonDoc, err := doc.JSON()
	if err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if strings.Count(jsonDoc, "\n") != 2 || !strings.Contains(jsonDoc, `"input":{"command":"git status --short","path":"<файл>"}`) {
		t.Errorf("JSON() переносов строк %d; want 2: заголовок и одна запись, ввод — JSON одной строкой",
			strings.Count(jsonDoc, "\n"))
	}
	var decoded struct {
		Output string
	}
	line := strings.Split(jsonDoc, "\n")[1]
	if err := json.Unmarshal([]byte(line), &decoded); err != nil || decoded.Output != output {
		t.Errorf("JSON() вывод инструмента = %q, %v; want целиком, без усечения", decoded.Output, err)
	}
	if text := doc.Text(); !strings.Contains(text, "output: "+output+"\n") ||
		!strings.Contains(text, "input: {\"command\":\"git status --short\",\"path\":\"<файл>\"}\n") {
		t.Errorf("Text() без многострочного вывода и ввода одной строкой:\n%s", text)
	}
}
