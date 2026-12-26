package kilosqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// storeOf returns the store of the database at path.
func storeOf(t *testing.T, path string) *Store {
	t.Helper()
	store, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// read reads the session of the call from the store in the window.
func read(t *testing.T, store *Store, ref agentsession.Ref) (agentsession.Session, error) {
	t.Helper()
	return store.Session(context.Background(), ref)
}

// mustRead reads the session of the call or fails the test.
func mustRead(t *testing.T, store *Store, ref agentsession.Ref) agentsession.Session {
	t.Helper()
	session, err := read(t, store, ref)
	if err != nil {
		t.Fatalf("Session() error = %v; want сессия %s", err, ref.ID)
	}
	return session
}

// signatures returns one short name per entry — the kind and what tells the entries apart — in
// their order: message:user, tool:bash:completed, step:start.
func signatures(entries []agentsession.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		s := e.Kind
		switch e.Kind {
		case agentsession.KindMessage:
			s += ":" + e.Role
		case agentsession.KindTool:
			s += ":" + e.Name + ":" + e.Status
		case agentsession.KindStep:
			s += ":" + e.Phase
		}
		out = append(out, s)
	}
	return out
}

// checksum returns the sum of the main file of the database: the files -wal and -shm are not
// compared — a connection mode=ro touches them.
func checksum(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// entryOf returns the entry number n of the session, counting from one.
func entryOf(t *testing.T, entries []agentsession.Entry, n int) agentsession.Entry {
	t.Helper()
	if n < 1 || n > len(entries) {
		t.Fatalf("записи номер %d нет: записей %d", n, len(entries))
	}
	return entries[n-1]
}

// atOf returns the time of the entry as the stamp of the document, or «-» when there is none.
func atOf(e agentsession.Entry) string {
	if e.At == nil {
		return "-"
	}
	return e.At.Format("2006-01-02T15:04:05.000Z")
}

// TestTheStoreOpensTheDatabaseForReadingOnly covers the first criterion and the third one of the
// child sessions: the file of the database is the same before and after the export — with the
// database closed and no Kilo running, and with a writer holding the database open —, the export
// is the same in both cases. The sample holds the child sessions, and the read whose checksum is
// compared takes them: the children are read from the same three tables.
func TestTheStoreOpensTheDatabaseForReadingOnly(t *testing.T) {
	s := sampleDB(t)
	store := storeOf(t, s.path)
	before := checksum(t, s.path)
	closed := mustRead(t, store, refCall)
	if after := checksum(t, s.path); after != before {
		t.Errorf("контрольная сумма базы закрытой изменилась после выгрузки: %s → %s", before, after)
	}
	if named := sessionsOf(closed.Entries); len(named) != 3 || !named[child] || !named[grandchild] || named[callSession] {
		t.Errorf("сессии записей = %v; want записи дочерних %s и %s с номером и записи %s без номера: "+
			"контрольная сумма проверена на выгрузке с дочерними", named, child, grandchild, callSession)
	}

	// A writer holds the database open without writing.
	writer, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	conn, err := writer.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	before = checksum(t, s.path)
	opened := mustRead(t, store, refCall)
	if after := checksum(t, s.path); after != before {
		t.Errorf("контрольная сумма базы при открытой записи изменилась после выгрузки: %s → %s", before, after)
	}
	if !reflect.DeepEqual(opened, closed) {
		t.Errorf("выгрузка при открытой записи = %v; want та же, что у закрытой базы %v", signatures(opened.Entries),
			signatures(closed.Entries))
	}
}

// sessionsOf returns the sessions the entries name in Session — the child sessions — as a set.
func sessionsOf(entries []agentsession.Entry) map[string]bool {
	named := map[string]bool{}
	for _, e := range entries {
		named[e.Session] = true
	}
	return named
}

// titled returns one line per entry: the session it names — «-» for the session of the call —,
// its signature, its time and its text — the output for a tool.
func titled(entries []agentsession.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		what := e.Text
		if e.Kind == agentsession.KindTool {
			what = e.Output
		}
		owner := e.Session
		if owner == "" {
			owner = "-"
		}
		out = append(out, owner+"|"+signatures([]agentsession.Entry{e})[0]+"|"+atOf(e)+"|"+what)
	}
	return out
}

// readWithin reads the session and fails the test when the read does not end within the limit:
// a walk of the children that does not end would hang the test otherwise.
func readWithin(t *testing.T, store *Store, ref agentsession.Ref, limit time.Duration) agentsession.Session {
	t.Helper()
	type answer struct {
		session agentsession.Session
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		session, err := read(t, store, ref)
		done <- answer{session: session, err: err}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			t.Fatalf("Session() error = %v; want сессия", a.err)
		}
		return a.session
	case <-time.After(limit):
	}
	t.Fatalf("Session() не закончилась за %s: обход дочерних сессий не завершается", limit)
	return agentsession.Session{}
}

// TestTheStoreReadsOnlyTheSessionOfTheCall covers the second criterion: no marker of the service
// table credential, of the big service table, of the foreign sessions and of auth.json is in the
// session; the export brings the rows of the session of the call — with its child sessions —
// and nothing else. The foreign sessions are no children of the call, though one of them has a
// parent_id of its own.
func TestTheStoreReadsOnlyTheSessionOfTheCall(t *testing.T) {
	s := sampleDB(t)
	session := mustRead(t, storeOf(t, s.path), refCall)
	body, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{markerCredential, markerService, markerForeign, markerAuth} {
		if strings.Contains(string(body), marker) {
			t.Errorf("в сессии есть метка %q: читается только сессия вызова", marker)
		}
	}
	if len(session.Entries) == 0 {
		t.Fatalf("записей %d; want записи сессии вызова", len(session.Entries))
	}
	for _, e := range session.Entries {
		if e.Session == callSession {
			t.Errorf("запись %d называет сессию вызова %q; want пусто: её номер называет заголовок", e.N, e.Session)
		}
	}
	// A session that is not in the database is ErrNotInStore, not an error of the store.
	_, err = read(t, storeOf(t, s.path), agentsession.Ref{ID: "ses_missing"})
	if !errors.Is(err, agentsession.ErrNotInStore) || errors.Is(err, agentsession.ErrStoreUnavailable) {
		t.Errorf("Session() без сессии error = %v; want %v", err, agentsession.ErrNotInStore)
	}
}

// TestTheStoreTakesTheChildSessionsAtAnyDepth covers the first and the second criteria of the
// child sessions on the sample with a tree two deep: the entries of the child and of the child
// of the child are in the session and name their session; the entries of the session of the
// call name none — their number is the one of the header —; the entries of the children stand
// among the entries of the session of the call by the time of their messages; the reasoning of
// the child counts in counts.reasoning and the messages of the child outside the window count
// in outside — both like the ones of the session of the call.
func TestTheStoreTakesTheChildSessionsAtAnyDepth(t *testing.T) {
	session := mustRead(t, storeOf(t, sampleDB(t).path), refCall)
	got := titled(session.Entries)
	if len(got) != 21 {
		t.Fatalf("записей %d; want 21: 16 сессии вызова и 5 дочерних", len(got))
	}
	// The last nine entries: the work of the session of the call ends at 18:02:30, the child
	// works at 18:10, the child of the child at 18:20, the call ends at 18:31:47.
	want := []string{
		"-|reasoning|2026-12-24T18:02:30.000Z|",
		"-|message:assistant|2026-12-24T18:02:30.000Z|после сжатия",
		child + "|message:user|2026-12-24T18:10:00.000Z|задание подагента",
		child + "|reasoning|2026-12-24T18:10:06.100Z|<рассуждение подагента>",
		child + "|tool:ls:completed|2026-12-24T18:10:08.000Z|a.txt",
		child + "|message:assistant|2026-12-24T18:10:09.000Z|ответ подагента",
		grandchild + "|message:user|2026-12-24T18:20:00.000Z|задание подагента подагента",
		"-|message:assistant|2026-12-24T18:31:47.000Z|итог",
		"-|message:assistant|2026-12-24T18:31:47.000Z|без своего времени",
	}
	if tail := got[len(got)-len(want):]; !reflect.DeepEqual(tail, want) {
		t.Errorf("последние записи = %q\nwant\n%q", tail, want)
	}
	// Before them: the entries of the session of the call alone, and they name no session.
	for n, line := range got[:len(got)-len(want)] {
		if !strings.HasPrefix(line, "-|") {
			t.Errorf("запись %d = %q; want запись сессии вызова: дочерние стоят по времени своих сообщений",
				n+1, line)
		}
	}
	if ls := entryOf(t, session.Entries, 17); ls.DurationMS == nil || *ls.DurationMS != 500 ||
		ls.Input == nil || string(ls.Input) != `{"path":"."}` {
		t.Errorf("инструмент ls дочерней = %+v; want 500 мс и ввод, как у сессии вызова", ls)
	}
	head := headerOf(t, session)
	wantCounts := agentsession.Counts{Message: 10, Reasoning: 3, Tool: 6, Step: 2, Error: 0, Other: 4}
	if head.Counts != wantCounts || head.Outside != (agentsession.Outside{Before: 2, After: 2}) {
		t.Errorf("counts = %+v, outside = %+v; want %+v и 2 до, 2 после: дочерние считаются наравне",
			head.Counts, head.Outside, wantCounts)
	}
}

// TestTheStoreEndsTheChildSessionsThatLeadBack covers the walk of the children on a link that
// leads back: the session of the call and its child name each other as parents. Every session
// is taken once, and the walk ends.
func TestTheStoreEndsTheChildSessionsThatLeadBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kilo.db")
	db := openForWriting(t, path)
	buildKilo(t, db)
	db.session(t, "ses_a", "ses_b", ms("2026-12-24T18:02:11Z"))
	db.session(t, "ses_b", "ses_a", ms("2026-12-24T18:02:11Z"))
	db.session(t, "ses_c", "ses_b", ms("2026-12-24T18:02:11Z"))
	db.session(t, "ses_d", "ses_a", ms("2026-12-24T18:02:11Z"))
	for _, id := range []string{"ses_a", "ses_b", "ses_c", "ses_d"} {
		db.message(t, id, "msg_"+id, ms("2026-12-24T18:02:13Z"), userMessage())
		db.part(t, id, "msg_"+id, "p_"+id, ms("2026-12-24T18:02:13Z"), textPart("текст "+id))
	}
	db.Close()
	session := readWithin(t, storeOf(t, path), agentsession.Ref{ID: "ses_a", From: windowFrom, To: windowTo},
		10*time.Second)
	if len(session.Entries) != 4 || len(textsOf(session.Entries)) != 4 {
		t.Errorf("записи = %q; want по одной записи каждой из четырёх сессий: ссылка назад ничего не добавляет",
			signatures(session.Entries))
	}
	want := map[string]bool{"": true, "ses_b": true, "ses_c": true, "ses_d": true}
	if named := sessionsOf(session.Entries); !reflect.DeepEqual(named, want) {
		t.Errorf("сессии записей = %v; want %v: записи самой сессии без номера, остальных трёх — с номером",
			named, want)
	}
}

// TestTheStoreHasNoWayToWriteOrToCopy covers the second criterion at the source: the store
// names no statement of writing, no way to copy or to open a file beside the database, and no
// service table or file of the directory of Kilo.
func TestTheStoreHasNoWayToWriteOrToCopy(t *testing.T) {
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		read++
		for _, forbidden := range []string{"INSERT ", "UPDATE ", "DELETE ", "REPLACE", "DROP ", "CREATE ", "ALTER ",
			"ATTACH ", "VACUUM", "os.Create", "os.WriteFile", "os.OpenFile", "os.ReadFile", "os.Open(", "os.ReadDir",
			"io.Copy", "credential", "auth.json", "service_log"} {
			if strings.Contains(string(src), forbidden) {
				t.Errorf("%s содержит %q: операторов записи, копирования базы и служебных таблиц в хранилище нет",
					name, forbidden)
			}
		}
	}
	if read == 0 {
		t.Errorf("исходников пакета прочитано %d; want хотя бы один: проверка не должна молчать", read)
	}
}

// TestTheStoreKeepsTheWindowByTheTimeOfTheMessage covers the third and the fourth criteria: a
// message belongs to the window by the time of the message, both ends included, in UTC; the
// messages outside the window are not exported and Outside counts them by messages — of the
// session of the call and of its child sessions alike —; a message without a time belongs to
// the window, its entries go without a time and the warning names the number of such messages.
func TestTheStoreKeepsTheWindowByTheTimeOfTheMessage(t *testing.T) {
	store := storeOf(t, sampleDB(t).path)
	full := mustRead(t, store, refCall)
	session := full
	texts := textsOf(session.Entries)
	for _, text := range []string{"на границе from", "итог", "без времени", "задание подагента", "ответ подагента",
		"задание подагента подагента"} {
		if !texts[text] {
			t.Errorf("сообщения %q нет в окне; want оно: границы включены, сообщение без времени относится к окну, "+
				"дочерние — по общему окну", text)
		}
	}
	for _, text := range []string{"задание прежнего вызова", "замечание", "ещё одно",
		"задание прежнего вызова подагента", "замечание подагенту"} {
		if texts[text] {
			t.Errorf("сообщение %q выгружено; want вне окна", text)
		}
	}
	if session.Outside != (agentsession.Outside{Before: 2, After: 2}) {
		t.Errorf("outside = %+v; want 2 до и 2 после: по сообщениям, а не по частям, дочерние — наравне",
			session.Outside)
	}

	// One millisecond inside each end moves the messages of the ends outside.
	narrower := refOf(windowFrom.Add(time.Millisecond), windowTo.Add(-time.Millisecond))
	session = mustRead(t, store, narrower)
	texts = textsOf(session.Entries)
	if texts["на границе from"] || texts["итог"] || !texts["текст задания\nвторая строка задания"] {
		t.Errorf("в суженном окне границы = %v; want сообщения границ вне окна, задание — в окне", texts)
	}
	if session.Outside != (agentsession.Outside{Before: 3, After: 3}) {
		t.Errorf("outside суженного окна = %+v; want 3 и 3", session.Outside)
	}

	// The child asked for itself: it is the session of the call then — its entries name no
	// session —, and its own child names itself; the session of the call above is no parent of it.
	session = mustRead(t, store, agentsession.Ref{ID: child, From: windowFrom, To: windowTo})
	if got := titled(session.Entries); len(got) != 5 || !strings.HasPrefix(got[0], "-|") ||
		!strings.HasPrefix(got[4], grandchild+"|") || session.Outside != (agentsession.Outside{Before: 1, After: 1}) {
		t.Errorf("сессия дочерней = %q, outside = %+v; want её 4 записи без номера и запись её ребёнка с номером, "+
			"1 до и 1 после", got, session.Outside)
	}

	// The same instants in another zone are the same window.
	zoned := agentsession.Ref{ID: callSession, From: at("2026-12-24T21:02:11+03:00"),
		To: at("2026-12-24T21:31:47+03:00")}
	if got := signatures(mustRead(t, store, zoned).Entries); !reflect.DeepEqual(got, signatures(mustRead(t, store,
		refCall).Entries)) {
		t.Errorf("окно в другом поясе дало %v; want то же окно в UTC", got)
	}

	// A message without a time: its entry has no time and the warning counts it.
	first := entryOf(t, full.Entries, 1)
	if first.Role != roleUser || first.At != nil || first.Text != "без времени" {
		t.Errorf("первая запись = %+v; want сообщение user без времени, по порядку хранения", first)
	}
	if !warns(full.Warnings, "сообщение без времени: 1") {
		t.Errorf("warnings = %q; want предупреждение о числе сообщений без времени", full.Warnings)
	}
}

// textsOf returns the texts of the entries of the message by their text.
func textsOf(entries []agentsession.Entry) map[string]bool {
	texts := map[string]bool{}
	for _, e := range entries {
		if e.Kind == agentsession.KindMessage {
			texts[e.Text] = true
		}
	}
	return texts
}

// warns reports whether the warnings hold the line.
func warns(warnings []string, line string) bool {
	for _, warning := range warnings {
		if warning == line {
			return true
		}
	}
	return false
}

// TestTheStoreMapsThePartsOfTheDatabase covers the fifth criterion, by every row of the table
// of section 4 of the record: a user message with its texts through a newline, a text of the
// assistant in the place of its part, a message of another role not exported as a whole, the
// reasoning, the tool with status, input, output and error, the steps, a part of another type.
func TestTheStoreMapsThePartsOfTheDatabase(t *testing.T) {
	session := mustRead(t, storeOf(t, sampleDB(t).path), refCall)
	got := signatures(session.Entries)
	// From the message without a time: the user on the end of the window; the task — its file
	// is other; the work with its step, reasoning, two tools, text and finish; the message with
	// compaction and two tools without a field, a part of an unknown type and a tool whose output
	// changed its type; then the child session with its reasoning and its tool and the child of
	// the child; the end of the window with a text without a time of its own. The message of the
	// system role is other, with its parts.
	want := []string{
		"message:user",
		"message:user",
		"message:user",
		"step:start",
		"reasoning",
		"tool:bash:completed",
		"tool:read:error",
		"message:assistant",
		"step:finish",
		"tool:grep:",
		"tool::completed",
		"tool:write:completed",
		"reasoning",
		"message:assistant",
		"message:user",
		"reasoning",
		"tool:ls:completed",
		"message:assistant",
		"message:user",
		"message:assistant",
		"message:assistant",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("записи = %v\nwant\n%v", got, want)
	}
	if session.Other != 4 {
		t.Errorf("other = %d; want 4: часть file сообщения user, часть compaction, сообщение роли system, "+
			"часть new-part", session.Other)
	}

	// A message of the user: the texts of its parts text in their order, through a newline.
	user := entryOf(t, session.Entries, 3)
	if user.Text != "текст задания\nвторая строка задания" || atOf(user) != "2026-12-24T18:02:13.412Z" {
		t.Errorf("сообщение user = %+v; want тексты частей через перевод строки и время сообщения", user)
	}
	// The reasoning: its text and its duration.
	reasoning := entryOf(t, session.Entries, 5)
	if reasoning.Text != "<рассуждение модели>" || reasoning.DurationMS == nil || *reasoning.DurationMS != 3210 ||
		atOf(reasoning) != "2026-12-24T18:02:15.001Z" {
		t.Errorf("рассуждение = %+v; want текст, 3210 мс и своё время", reasoning)
	}
	// A tool that completed: status, input, output, no error, its duration and its own time.
	bash := entryOf(t, session.Entries, 6)
	if bash.Input == nil || string(bash.Input) != `{"command":"git status --short"}` || bash.Output != "<вывод инструмента>" ||
		bash.Error != "" || bash.DurationMS == nil || *bash.DurationMS != 400 ||
		atOf(bash) != "2026-12-24T18:02:19.500Z" {
		t.Errorf("инструмент bash = %+v; want ввод, вывод, без ошибки, 400 мс, своё время", bash)
	}
	// A tool that failed: the error stays in the entry of the tool; the duration is unknown.
	failed := entryOf(t, session.Entries, 7)
	if failed.Status != "error" || failed.Error != "нет файла" || failed.DurationMS != nil ||
		string(failed.Input) != `{"path":"nope"}` {
		t.Errorf("инструмент read = %+v; want статус error с ошибкой, без длительности", failed)
	}
	// The text of the assistant stands in the place of its part, with the time of the part.
	answer := entryOf(t, session.Entries, 8)
	if answer.Text != "ответ роли" || atOf(answer) != "2026-12-24T18:02:21.000Z" {
		t.Errorf("текст assistant = %+v; want на месте части с её временем", answer)
	}
	// A record without a field goes with the empty field and a warning.
	noState := entryOf(t, session.Entries, 10)
	if noState.Name != "grep" || noState.Status != "" || noState.Input != nil {
		t.Errorf("инструмент без state = %+v; want пустые поля состояния", noState)
	}
	noName := entryOf(t, session.Entries, 11)
	if noName.Name != "" || noName.Status != "completed" || noName.Output != "ok" {
		t.Errorf("инструмент без tool = %+v; want пустое имя, остальное на месте", noName)
	}
	// A tool whose output is no string: the entry stands with the empty output and a warning.
	changed := entryOf(t, session.Entries, 12)
	if changed.Name != "write" || changed.Status != "completed" || changed.Output != "" {
		t.Errorf("инструмент с иным типом output = %+v; want запись с пустым выводом, а не отказ", changed)
	}
	wantWarnings := []string{
		"записи без поля state: 1",
		"записи без поля text: 1",
		"записи без поля tool: 1",
		"записи с иным типом поля output: 1",
		"сообщение без времени: 1",
		"сообщение роли system: 1",
		"части иного типа в сообщении user: file: 1",
		"части неизвестного типа compaction: 1",
		"части неизвестного типа new-part: 1",
	}
	sort.Strings(wantWarnings)
	if !reflect.DeepEqual(session.Warnings, wantWarnings) {
		t.Errorf("warnings = %q\nwant\n%q", session.Warnings, wantWarnings)
	}
	// A reasoning without its text: the record goes with the empty text, not without a record.
	noText := entryOf(t, session.Entries, 13)
	if noText.Kind != agentsession.KindReasoning || noText.Text != "" || noText.DurationMS == nil ||
		*noText.DurationMS != 1000 {
		t.Errorf("рассуждение без text = %+v; want запись с пустым text и своей длительностью", noText)
	}
}

// TestTheStoreOrdersTheEntriesAsTheStoreDoes covers the sixth criterion: the messages by their
// time, a message without a time by the order of storage, the record of the user before the
// parts of its message, the parts in their order; at of a message is the time of the message,
// at of a part its own time, without it the time of its message, without it null.
func TestTheStoreOrdersTheEntriesAsTheStoreDoes(t *testing.T) {
	session := mustRead(t, storeOf(t, sampleDB(t).path), refCall)
	for n, want := range map[int]string{
		2:  "2026-12-24T18:02:11.000Z", // сообщение на границе from
		4:  "2026-12-24T18:02:14.000Z", // step-start: своё время
		9:  "2026-12-24T18:02:21.000Z", // step-finish: своё время — начало периода
		13: "2026-12-24T18:02:30.000Z", // рассуждение без text
		14: "2026-12-24T18:02:30.000Z", // после сжатия
		16: "2026-12-24T18:10:06.100Z", // рассуждение подагента: время сообщения 18:10:05, своё — 18:10:06.100
		20: "2026-12-24T18:31:47.000Z", // итог
		21: "2026-12-24T18:31:47.000Z", // текст без своего времени: время сообщения
	} {
		if got := atOf(entryOf(t, session.Entries, n)); got != want {
			t.Errorf("at записи %d = %s; want %s", n, got, want)
		}
	}
	// The part without a time of its own — neither in the data nor in the row — takes the time
	// of its message, which has one.
	timeless := entryOf(t, session.Entries, 21)
	if timeless.Text != "без своего времени" || timeless.Role != roleAssistant || timeless.At == nil ||
		!timeless.At.Equal(at("2026-12-24T18:31:47Z")) {
		t.Errorf("часть без своего времени = %+v; want текст сообщения со временем, at — время сообщения",
			timeless)
	}
	var numbers []int
	for _, e := range session.Entries {
		numbers = append(numbers, e.N)
	}
	for i, n := range numbers {
		if n != 0 {
			t.Errorf("запись %d несёт n = %d; want 0: записи нумерует выгрузка", i, n)
		}
	}
}

// TestTheStoreTellsWhetherTheCallHasReasoning covers the seventh criterion at the level of the
// store: with a reasoning in the window the store keeps them and the counter of the reasoning
// equals the number of the parts reasoning of the window — of the session of the call and of
// its child sessions —; with none in the window the counter is zero and it is no error.
func TestTheStoreTellsWhetherTheCallHasReasoning(t *testing.T) {
	store := storeOf(t, sampleDB(t).path)
	stored := mustRead(t, store, refCall)
	if agent := store.Agent(); !agent.Reasons {
		t.Errorf("Agent() = %+v; want Reasons: хранилище хранит рассуждения", agent)
	}
	if got := countOf(stored.Entries, agentsession.KindReasoning); got != 3 {
		t.Errorf("рассуждений в окне %d; want 3 — сколько частей reasoning в окне, подагент считает наравне", got)
	}
	// The window ends before the message with the reasoning: nothing failed, nothing counted.
	early := refOf(windowFrom, at("2026-12-24T18:02:13.412Z"))
	none, err := read(t, store, early)
	if err != nil {
		t.Fatalf("Session() без рассуждений error = %v; want сессия без ошибки", err)
	}
	if got := countOf(none.Entries, agentsession.KindReasoning); got != 0 {
		t.Errorf("рассуждений в окне без них %d; want 0", got)
	}
	for _, tc := range []struct {
		name    string
		session agentsession.Session
		want    string
	}{
		{name: "kept and present", session: stored, want: agentsession.ReasoningStored},
		{name: "kept and absent in this call", session: none, want: agentsession.ReasoningNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := headerOf(t, tc.session)
			if head.Reasoning != tc.want || head.Store != StoreName || head.Agent != AgentName {
				t.Errorf("заголовок: reasoning %q, store %q, agent %q; want %q, %q, %q", head.Reasoning, head.Store,
					head.Agent, tc.want, StoreName, AgentName)
			}
		})
	}
}

// countOf returns the number of the entries of the kind.
func countOf(entries []agentsession.Entry, kind string) int {
	n := 0
	for _, e := range entries {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// headerOf exports the call 131 with the session of one read of the store and returns the
// header the export assembles.
func headerOf(t *testing.T, session agentsession.Session) agentsession.Header {
	t.Helper()
	double := &fixedStore{agent: agent, session: session}
	call := agentsession.Call{ID: 131, Session: callSession, State: agentsession.Stopped, StartedAt: windowFrom,
		FinishedAt: windowTo}
	doc, err := agentsession.Export(context.Background(), agentsession.NewRegistry(double),
		agentsession.FromCall(call, windowTo), windowTo)
	if err != nil {
		t.Fatalf("Export() error = %v; want документ вызова 131", err)
	}
	return doc.Header
}

// fixedStore is a double that answers with the session of one read of the store.
type fixedStore struct {
	agent   agentsession.Agent
	session agentsession.Session
}

func (f *fixedStore) Agent() agentsession.Agent {
	return f.agent
}

func (f *fixedStore) Session(context.Context, agentsession.Ref) (agentsession.Session, error) {
	return f.session, nil
}

// TestTheStoreRefusesTheFormatItDoesNotKnow covers the eighth criterion on the three examples
// of the contract: no table part, no column session.parent_id, data of a part that is not JSON —
// the error of the unknown format names the store, what was expected and what was found.
func TestTheStoreRefusesTheFormatItDoesNotKnow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, db *database)
		want  string
	}{
		{name: "no table part", build: func(t *testing.T, db *database) {
			db.exec(t, ddlProject)
			db.exec(t, ddlSession)
			db.exec(t, ddlMessage)
		}, want: "ожидалась таблица part, найдено пусто: таблицы нет"},
		{name: "no column session.parent_id", build: func(t *testing.T, db *database) {
			db.exec(t, ddlProject)
			db.exec(t, `CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, slug text NOT NULL)`)
			db.exec(t, ddlMessage)
			db.exec(t, ddlPart)
		}, want: "ожидался столбец parent_id таблицы session, найдено столбцы id, project_id, slug"},
		{name: "data of a part is not JSON", build: func(t *testing.T, db *database) {
			buildKilo(t, db)
			db.session(t, callSession, "", ms("2026-12-24T18:02:11Z"))
			db.message(t, callSession, "msg_user", ms("2026-12-24T18:02:13Z"), userMessage())
			db.part(t, callSession, "msg_user", "p_broken", ms("2026-12-24T18:02:13Z"), `<html>не json</html>`)
		}, want: `ожидался JSON в data части p_broken, найдено "<html>не json</html>"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kilo.db")
			db := openForWriting(t, path)
			tc.build(t, db)
			db.Close()
			_, err := read(t, storeOf(t, path), refCall)
			if !errors.Is(err, agentsession.ErrUnknownFormat) ||
				!strings.HasPrefix(err.Error(), "хранилище kilo-sqlite: формат не опознан: ") ||
				!strings.HasSuffix(err.Error(), tc.want) {
				t.Errorf("Session() error = %v; want формат не опознан: %s", err, tc.want)
			}
			if errors.Is(err, agentsession.ErrStoreUnavailable) || errors.Is(err, agentsession.ErrNotInStore) {
				t.Errorf("Session() error = %v; want только ошибка формата", err)
			}
		})
	}
}

// buildKilo creates the three tables of the database of Kilo.
func buildKilo(t *testing.T, db *database) {
	t.Helper()
	for _, ddl := range []string{ddlProject, ddlSession, ddlMessage, ddlPart} {
		db.exec(t, ddl)
	}
}

// TestTheStoreRefusesWhenItIsUnavailable covers the ninth criterion on the three examples of the
// contract: the file is missing, it cannot be read, the database is busy longer than the five
// seconds of waiting — the error names the store and the path and wraps ErrStoreUnavailable.
func TestTheStoreRefusesWhenItIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "kilo.db")
	unreadable := filepath.Join(dir, "dir.db")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "no file", path: missing},
		{name: "not readable", path: unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := read(t, storeOf(t, tc.path), refCall)
			if !errors.Is(err, agentsession.ErrStoreUnavailable) {
				t.Fatalf("Session() error = %v; want недоступное хранилище", err)
			}
			if want := "хранилище kilo-sqlite недоступно: " + tc.path + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("Session() error = %q; want префикс %q", err.Error(), want)
			}
		})
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("база создана чтением: %v; want файла нет — соединение только для чтения", err)
	}

	// A writer holds an exclusive lock on a database without WAL: the store waits five seconds.
	s := sampleDB(t)
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, statement := range []string{`PRAGMA journal_mode = DELETE`, `BEGIN EXCLUSIVE`} {
		if _, err := conn.ExecContext(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	started := time.Now()
	_, err = read(t, storeOf(t, s.path), refCall)
	if waited := time.Since(started); waited < 5*time.Second {
		t.Errorf("ожидание занятой базы %s; want не дольше 5 секунд ожидания", waited)
	}
	if !errors.Is(err, agentsession.ErrStoreUnavailable) || !strings.HasPrefix(err.Error(),
		"хранилище kilo-sqlite недоступно: "+s.path+": ") {
		t.Errorf("Session() error = %v; want недоступное хранилище с путём", err)
	}
}

// TestTheStoreKeepsTheChangedPartOfTheFormat covers the tenth criterion: the tables are read,
// but there are parts of an unknown type, messages of another role and records without an
// expected field — the session is returned, the unknown is counted in other and named in the
// warnings, a record without a field goes with the empty field and a warning.
func TestTheStoreKeepsTheChangedPartOfTheFormat(t *testing.T) {
	session := mustRead(t, storeOf(t, sampleDB(t).path), refCall)
	if len(session.Entries) != 21 || session.Other != 4 {
		t.Errorf("записей %d, other = %d; want 21 запись и 4 прочих", len(session.Entries), session.Other)
	}
	for _, line := range []string{
		"части неизвестного типа compaction: 1",
		"части неизвестного типа new-part: 1",
		"записи без поля text: 1",
		"записи с иным типом поля output: 1",
		"сообщение роли system: 1",
		"части иного типа в сообщении user: file: 1",
		"записи без поля state: 1",
		"записи без поля tool: 1",
	} {
		if !warns(session.Warnings, line) {
			t.Errorf("в warnings %q нет %q", session.Warnings, line)
		}
	}
	if texts := textsOf(session.Entries); texts["служебное"] || texts["тоже служебное"] {
		t.Errorf("сообщение роли system выгружено с частями; want не выгружается целиком")
	}
}

// TestTheStoreNamesItsAgent covers the eleventh criterion: the agent is kilo, the store is
// kilo-sqlite, it keeps the reasoning.
func TestTheStoreNamesItsAgent(t *testing.T) {
	store := storeOf(t, "any.db")
	want := agentsession.Agent{Name: "kilo", Store: "kilo-sqlite", Reasons: true}
	if got := store.Agent(); got != want {
		t.Errorf("Agent() = %+v; want %+v", got, want)
	}
	// The default path is the data directory of the user: XDG_DATA_HOME, else the home directory.
	t.Setenv("XDG_DATA_HOME", "/data/xdg")
	store, err := New("")
	if err != nil || store.path != "/data/xdg/kilo/kilo.db" {
		t.Errorf("New(\"\") = %+v, %v; want база из каталога данных Kilo пользователя", store, err)
	}
}
