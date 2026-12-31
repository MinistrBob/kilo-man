package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
)

// The journal of the changes of the settings (record 006, section 5, points 10, 11 and 15 — the
// part about the journal; record 008, section 8): a saving of the panel that replaced the file
// adds one line of JSON to settings-changes.jsonl in the directory of the data — the author, the
// time, the object, the file, the versions and the keys —; the model of the settings shows the
// last entries of its object without the author and says when the file was changed outside the
// panel. The fixtures are those of the saving; the answer 200 of a journal that could not be
// written is TestAJournalThatCannotBeWrittenAnswers200.

// journalAt is the moment the clock of the reader stands at in the tests of the journal: every
// entry carries it, in UTC.
var journalAt = time.Date(2026, time.December, 31, 14, 0, 0, 0, time.UTC)

// journalFixture is settingsFixture with the clock of the reader stopped at journalAt and the
// author of the journal named apart from the owner of the fixtures — so that the model is checked
// not to carry the author. It returns the handler, the path of the database and the path of the
// journal.
func journalFixture(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	_, db := projectsFixture(t)
	writeFile(t, policy.DefaultsPath(db), defaultsText)
	reader := readerOf(db)
	reader.now = func() time.Time { return journalAt }
	reader.user = "автор-журнала"
	journal := filepath.Join(filepath.Dir(db), journalFile)
	return handlerOver(t, reader), db, journal
}

// journalLines reads the journal at path as its entries, in their order; a journal that is not
// there has none. A line that does not read fails the test: the panel writes whole lines only.
func journalLines(t *testing.T, path string) []settingsChange {
	t.Helper()
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || len(content) == 0 {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var entries []settingsChange
	for _, line := range strings.Split(strings.TrimRight(string(content), "\n"), "\n") {
		var entry settingsChange
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("строка журнала %q не читается: %v", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

// sameEntry reports whether both values are the same entry of the journal: they marshal to the
// same JSON. The nil before of a key the file did not name and the null read back from the
// journal are one value, as are the time of the clock and the one read from JSON — DeepEqual
// would tell them apart.
func sameEntry(t *testing.T, got, want any) bool {
	t.Helper()
	a, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Errorf("запись = %s; want %s", a, b)
		return false
	}
	return true
}

// assertNoJournal fails when the journal at path is there.
func assertNoJournal(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("журнал %s = %v; want файла нет", path, err)
	}
}

// TestSavingAppendsTheJournalThatTheModelShowsWithoutTheAuthor covers the journal (record 006,
// section 5, points 10 and 11; Б3, П4): a saving that replaced the file adds one line to
// settings-changes.jsonl in the directory of the data — the time in UTC, the author, the object,
// the file, the versions before and after and the keys that changed with their values —; the
// journal and its temporary file lie with the rights 0600; the model of the settings shows the
// same entry without the author and says the file is the one after the last entry. The entries of
// the defaults belong to the settings of the program alone: the model of the project does not
// show them.
func TestSavingAppendsTheJournalThatTheModelShowsWithoutTheAuthor(t *testing.T) {
	handler, db, journal := journalFixture(t)
	data := filepath.Dir(db)
	path := policyPathOf(db, "tp.json")
	// Временный файл журнала лежит в каталоге данных с правами 0600 (П4).
	withHooks(t, hooks{journalTemporary: func(target, temporary string) error {
		info, err := os.Stat(temporary)
		if target != journal || filepath.Dir(temporary) != data || err != nil || info.Mode().Perm() != 0600 {
			t.Errorf("временный файл журнала = %s, права %v, %v; want в каталоге %s с правами 0600", temporary, info.Mode().Perm(), err, data)
		}
		return nil
	}})
	before := versionNow(t, path)
	if got := save(t, handler, tpPage, map[string]string{"human.pr": "false", "label": `"status:custom"`}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	content := readFile(t, path)
	want := settingsChange{At: journalAt, User: "автор-журнала", Project: tpName, Path: path, Before: before,
		After: sha256Of(content), Changed: []ChangedKey{{Name: "human.pr", After: json.RawMessage("false")},
			{Name: "label", After: json.RawMessage(`"status:custom"`)}}}
	sameEntry(t, journalLines(t, journal), []settingsChange{want})
	raw := readFile(t, journal)
	for _, text := range []string{`"At":"2026-12-31T14:00:00Z"`, `"User":"автор-журнала"`, `"Project":"example/tp"`,
		`"Path":"` + path + `"`, `"Before":"` + before + `"`, `"After":"` + sha256Of(content) + `"`,
		`{"Name":"human.pr","Before":null,"After":false}`, `{"Name":"label","Before":null,"After":"status:custom"}`} {
		if !strings.Contains(raw, text) {
			t.Errorf("журнал не несёт %s:\n%s", text, raw)
		}
	}
	if !strings.HasSuffix(raw, "}\n") || strings.Count(raw, "\n") != 1 {
		t.Errorf("журнал = %q; want одна строка JSON с переводом строки в конце", raw)
	}
	if info, err := os.Stat(journal); err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("права журнала = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	assertNoTemporary(t, data)
	// В модели — та же запись без имени автора (Б3); файл — тот, что после последней записи.
	var model ProjectSettings
	body := settingsModel(t, handler, tpSettings, &model)
	sameEntry(t, model.Changes, []Change{{At: journalAt, Path: path, Before: before,
		After: sha256Of(content), Changed: want.Changed}})
	if model.ChangedOutside {
		t.Errorf("ChangedOutside = %v после сохранения; want файл после последней записи", model.ChangedOutside)
	}
	for _, author := range []string{"автор-журнала", `"User"`, `"user"`} {
		if strings.Contains(body, author) {
			t.Errorf("GET %s несёт %q — имя автора есть только в файле журнала (Б3):\n%s", tpSettings, author, body)
		}
	}

	// Умолчания — другой объект: их запись не попадает в модель проекта, а в модель программы
	// попадает, с пустым проектом.
	defaults := policy.DefaultsPath(db)
	if got := save(t, handler, settingsAddress, map[string]string{"label": `"x"`}, defaults); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", settingsAddress, got.Code, got.Body.String())
	}
	lines := journalLines(t, journal)
	if len(lines) != 2 {
		t.Fatalf("журнал после умолчаний = %+v; want две записи", lines)
	}
	if lines[1].Project != "" || lines[1].Path != defaults || lines[1].User != "автор-журнала" ||
		!lines[1].At.Equal(journalAt) || lines[1].Before != sha256Of(defaultsText) || lines[1].After != versionNow(t, defaults) {
		t.Errorf("вторая запись журнала = %+v; want запись об умолчаниях без проекта, с автором и версиями", lines[1])
	}
	sameEntry(t, lines[1].Changed, []ChangedKey{{Name: "label", After: json.RawMessage(`"x"`)}})
	settingsModel(t, handler, tpSettings, &model)
	if len(model.Changes) != 1 || model.ChangedOutside {
		t.Errorf("записи проекта после умолчаний = %+v, ChangedOutside = %v; want одна запись проекта, файл после неё",
			model.Changes, model.ChangedOutside)
	}
	var program DefaultsSettings
	settingsModel(t, handler, "/settings.json", &program)
	sameEntry(t, program.Changes, []Change{{At: journalAt, Path: defaults, Before: sha256Of(defaultsText),
		After: versionNow(t, defaults), Changed: lines[1].Changed}})
	if program.ChangedOutside {
		t.Errorf("ChangedOutside программы = %v; want файл после последней записи", program.ChangedOutside)
	}
}

// TestTheModelSaysTheFileWasChangedOutsideThePanel covers the sign of the edit outside the panel
// (record 006, section 5, point 11): a file whose version is not the one after the last entry of
// the journal of its object — or that has no entry — is reported as changed outside the panel:
// before the first saving, and after the operator rewrote the file on the host, which leaves no
// entry; the case of a saving whose entry could not be written is
// TestAJournalThatCannotBeWrittenAnswers200. The model shows the last 20 entries of its object,
// the newest last, passes over a line that does not read, and a new entry never glues to a journal
// the operator cut the end off.
func TestTheModelSaysTheFileWasChangedOutsideThePanel(t *testing.T) {
	handler, db, journal := journalFixture(t)
	path := policyPathOf(db, "tp.json")
	var model ProjectSettings
	// Панель файл ещё не записывала — записей нет, признак стоит.
	settingsModel(t, handler, tpSettings, &model)
	if model.Changes == nil || len(model.Changes) != 0 || !model.ChangedOutside {
		t.Errorf("до первой записи: записи = %v, ChangedOutside = %v; want пустой список и признак",
			model.Changes, model.ChangedOutside)
	}
	// Сохранение из панели: запись есть, версия файла — после неё.
	if got := save(t, handler, tpPage, map[string]string{"human.pr": "false"}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	settingsModel(t, handler, tpSettings, &model)
	if len(model.Changes) != 1 || model.ChangedOutside {
		t.Errorf("после сохранения: записи = %v, ChangedOutside = %v; want одна запись и файл после неё",
			model.Changes, model.ChangedOutside)
	}
	// Оператор правит файл на хосте: в журнал запись не попадает, признак возвращается.
	edited := strings.Replace(policyText, `"reviewer": "reviewer-login"`, `"reviewer": "reviewer-login", "label": "status:op"`, 1)
	writeFile(t, path, edited)
	settingsModel(t, handler, tpSettings, &model)
	if len(model.Changes) != 1 || !model.ChangedOutside || model.Version != sha256Of(edited) {
		t.Errorf("после правки оператора: записи = %v, ChangedOutside = %v, версия %q; want одна запись, признак и версия файла с хоста",
			model.Changes, model.ChangedOutside, model.Version)
	}
	if lines := journalLines(t, journal); len(lines) != 1 {
		t.Errorf("правка оператора оставила запись в журнале: %+v", lines)
	}

	// Последние 20 записей умолчаний — в модели программы, свежие в конце.
	defaults := policy.DefaultsPath(db)
	for i := 0; i < journalLimit+2; i++ {
		got := save(t, handler, settingsAddress, map[string]string{"label": `"n` + strconv.Itoa(i) + `"`}, defaults)
		if got.Code != http.StatusSeeOther {
			t.Fatalf("POST %s № %d = %d, %q; want 303", settingsAddress, i, got.Code, got.Body.String())
		}
	}
	var program DefaultsSettings
	settingsModel(t, handler, "/settings.json", &program)
	if len(program.Changes) != journalLimit || program.ChangedOutside {
		t.Fatalf("записи программы = %d, ChangedOutside = %v; want %d записей и файл после последней",
			len(program.Changes), program.ChangedOutside, journalLimit)
	}
	for i, change := range program.Changes {
		if change.Path != defaults || len(change.Changed) != 1 || change.Changed[0].Name != "label" ||
			string(change.Changed[0].After) != `"n`+strconv.Itoa(i+2)+`"` || change.Before == change.After {
			t.Errorf("запись %d = %+v; want запись умолчаний с меткой n%d и разными версиями", i, change, i+2)
		}
	}
	// Строка, которая не читается, и запись другого объекта пропускаются.
	writeFile(t, journal, "not json\n"+`{"At":"2026-12-31T14:00:00Z","User":"someone","Project":"other/proj",`+
		`"Path":"/p","Before":"a","After":"b"}`+"\n"+readFile(t, journal))
	settingsModel(t, handler, "/settings.json", &program)
	if len(program.Changes) != journalLimit || program.ChangedOutside {
		t.Errorf("записи программы с испорченной строкой = %d, ChangedOutside = %v; want %d записей и файл после последней",
			len(program.Changes), program.ChangedOutside, journalLimit)
	}
	for _, change := range program.Changes {
		if change.Path != defaults {
			t.Errorf("в модели запись другого объекта: %+v", change)
		}
	}
	// Модель проекта — по-прежнему одна запись своего объекта и признак правки оператора.
	settingsModel(t, handler, tpSettings, &model)
	if len(model.Changes) != 1 || model.Changes[0].Path != path || !model.ChangedOutside {
		t.Errorf("записи проекта = %+v, ChangedOutside = %v; want одна запись проекта и признак правки оператора",
			model.Changes, model.ChangedOutside)
	}

	// Журнал без перевода строки в конце — оператор обрезал файл: новая запись не приклеивается
	// к последней строке.
	writeFile(t, journal, `{"At":"2026-12-31T14:00:00Z","User":"someone","Project":"other/proj","Path":"/p","Before":"a","After":"b"}`)
	if got := save(t, handler, settingsAddress, map[string]string{"label": `"n-final"`}, defaults); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s в обрезанный журнал = %d, %q; want 303", settingsAddress, got.Code, got.Body.String())
	}
	lines := journalLines(t, journal)
	if len(lines) != 2 || lines[0].Project != "other/proj" || lines[1].Project != "" ||
		string(lines[1].Changed[0].After) != `"n-final"` {
		t.Errorf("записи в журнале = %+v; want прежняя строка другого проекта целой и новая запись умолчаний с меткой n-final", lines)
	}
	settingsModel(t, handler, "/settings.json", &program)
	if len(program.Changes) != 1 || program.ChangedOutside || string(program.Changes[0].Changed[0].After) != `"n-final"` {
		t.Errorf("записи программы = %+v, ChangedOutside = %v; want одна запись с меткой n-final и файл после неё",
			program.Changes, program.ChangedOutside)
	}
}
