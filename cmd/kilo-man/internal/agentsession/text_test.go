package agentsession

import (
	"strings"
	"testing"
)

// textOfReasoning is the example of the text view of section 6 of the record: the call 131 with
// its four entries, the file of the export is not saved — there is no line file.
const textOfReasoning = `# Сессия вызова 131
task: 66
attempt: 70
role: developer
session: ses_7f3a…
agent: kilo
store: kilo-sqlite
exported_at: 2026-12-24T19:40:05.123Z
window.from: 2026-12-24T18:02:11.000Z
window.to: 2026-12-24T18:31:47.000Z
outcome.state: stopped
outcome.started_at: 2026-12-24T18:02:11.000Z
outcome.finished_at: 2026-12-24T18:31:47.000Z
log: /var/log/kilo-man/call-131.log
reasoning: stored
counts.message: 4
counts.reasoning: 70
counts.tool: 137
counts.step: 142
counts.error: 0
counts.other: 0
outside.before: 0
outside.after: 0
warnings: нет

## 1 · 2026-12-24T18:02:13.412Z · message · user
text: <текст задания роли>

## 2 · 2026-12-24T18:02:15.001Z · reasoning
duration_ms: 3210
text: <рассуждение модели>

## 3 · 2026-12-24T18:02:19.900Z · tool · bash · completed
duration_ms: 400
input: {"command":"git status --short"}
output: <вывод инструмента>

## 4 · 2026-12-24T18:02:20.100Z · step
phase: start
`

// exampleEntries are the four entries of the examples, with the texts of the text view.
func exampleEntries() []Entry {
	return []Entry{
		{Kind: KindMessage, At: timeOf("2026-12-24T18:02:13.412Z"), Role: RoleUser, N: 1,
			Text: "<текст задания роли>"},
		{Kind: KindReasoning, At: timeOf("2026-12-24T18:02:15.001Z"), DurationMS: ms(3210), N: 2,
			Text: "<рассуждение модели>"},
		{Kind: KindTool, At: timeOf("2026-12-24T18:02:19.900Z"), DurationMS: ms(400), Name: "bash",
			Status: "completed", Input: []byte(`{"command":"git status --short"}`), Output: "<вывод инструмента>", N: 3},
		{Kind: KindStep, At: timeOf("2026-12-24T18:02:20.100Z"), Phase: PhaseStart, N: 4},
	}
}

// TestTextIsEqualToTheExampleByBytes covers the text view: with the header of the example and
// its four entries the text is by bytes equal to the example of section 6 of the record.
func TestTextIsEqualToTheExampleByBytes(t *testing.T) {
	head := exportOfKilo(t, sessionOfKilo()).Header
	got := Document{Header: head, Entries: exampleEntries()}.Text()
	if got != textOfReasoning {
		t.Errorf("Text() =\n%s\nwant по байтам\n%s", got, textOfReasoning)
	}
}

// TestTextFollowsTheRulesOfTheRecord covers the rules of the text view beyond the example: a
// line file appears only when the file is saved; empty strings and null are left out of the
// header while zero is a value; every warning stands on its own line; an entry without a time
// has `-` in its first line; a tool carries its name and status there and its error as a field;
// an entry of a child session names it; the fields of the other kinds are left out; empty fields
// are left out.
func TestTextFollowsTheRulesOfTheRecord(t *testing.T) {
	saved := "/var/log/kilo-man/call-7.session.jsonl"
	finished := at("2026-12-24T18:31:47Z")
	head := Header{
		Call: 7, Role: "reviewer", Session: "ses_1", Agent: "test-agent", Store: "test-files",
		ExportedAt: exported131,
		Window:     Window{From: call131.StartedAt, To: finished},
		Outcome:    Outcome{State: Stopped, StartedAt: call131.StartedAt, FinishedAt: &finished},
		File:       &saved,
		Reasoning:  ReasoningAbsent,
		Warnings:   []string{"сообщение без времени: 1", "части неизвестного типа file: 2"},
	}
	entries := []Entry{
		{Kind: KindMessage, Role: RoleUser, Text: "без времени", N: 1},
		{Kind: KindTool, Name: "bash", Status: "error", Error: "exit status 1", Session: "ses_child", N: 2},
		{Kind: KindError, Text: "ошибка", At: timeOf("2026-12-24T18:02:16Z"), N: 3},
		{Kind: KindStep, Phase: PhaseFinish, At: timeOf("2026-12-24T18:02:18Z"), N: 4},
	}
	got := Document{Header: head, Entries: entries}.Text()
	want := `# Сессия вызова 7
task: 0
attempt: 0
role: reviewer
session: ses_1
agent: test-agent
store: test-files
exported_at: 2026-12-24T19:40:05.123Z
window.from: 2026-12-24T18:02:11.000Z
window.to: 2026-12-24T18:31:47.000Z
outcome.state: stopped
outcome.started_at: 2026-12-24T18:02:11.000Z
outcome.finished_at: 2026-12-24T18:31:47.000Z
file: /var/log/kilo-man/call-7.session.jsonl
reasoning: absent
counts.message: 0
counts.reasoning: 0
counts.tool: 0
counts.step: 0
counts.error: 0
counts.other: 0
outside.before: 0
outside.after: 0
warnings: сообщение без времени: 1
warnings: части неизвестного типа file: 2

## 1 · - · message · user
text: без времени

## 2 · - · tool · bash · error
session: ses_child
error: exit status 1

## 3 · 2026-12-24T18:02:16.000Z · error
text: ошибка

## 4 · 2026-12-24T18:02:18.000Z · step
phase: finish
`
	if got != want {
		t.Errorf("Text() =\n%s\nwant\n%s", got, want)
	}
	if !strings.HasSuffix(got, "phase: finish\n") || strings.Contains(got, "\n\n\n") {
		t.Errorf("Text() должен кончаться одним переводом строки после последнего поля " +
			"и делить блоки одной пустой строкой")
	}
}

// TestSummaryIsTheHeaderLineAlone covers the mode of the summary: one line — the header of the
// document, by bytes the first line of the JSON of the document.
func TestSummaryIsTheHeaderLineAlone(t *testing.T) {
	doc := exportOfKilo(t, sessionOfKilo())
	summary, err := doc.Summary()
	if err != nil {
		t.Fatalf("Summary() error = %v", err)
	}
	full, err := doc.JSON()
	if err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if summary != headerOfReasoning || strings.Count(summary, "\n") != 1 || full[:len(summary)] != summary {
		t.Errorf("Summary() = %q; want одна строка-заголовок, равная первой строке JSON", summary)
	}
}
