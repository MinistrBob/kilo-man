package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
)

// The saving of the settings (record 006, section 5, point 15 — the part about the handler, the
// file and the codes; the page is drawn by the application, record 008-5): the POST of the form at
// the address of the page replaces the policy of the project or defaults.json, with the checks and
// the answers of the record. The fixtures are those of the models of the settings.

// tpPage is the address of the page of the settings of example/tp — the form is posted to the
// address of its page. The journal of the changes of the settings — settings-changes.jsonl in the
// directory of the data (record 006, section 5, point 10) — is written by every saving that
// replaced the file; the tests of it are in journal_test.go.
const tpPage = "/projects/example/tp/settings"

// versionNow is the version of the file at path as it stands — the SHA-256 of its bytes, as the
// model of the page names it; empty for a policy that is not there.
func versionNow(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return sha256Of(string(content))
}

// form is the body of the form of the settings: the version the page carried and the fields by the
// key, encoded as the application sends them.
func form(version string, fields map[string]string) string {
	values := url.Values{versionField: []string{version}}
	for key, value := range fields {
		values.Set(key, value)
	}
	return values.Encode()
}

// save posts the form of the settings with the version of the file at path — the one the page
// shows — to the address, behind the credentials of the fixtures.
func save(t *testing.T, handler http.Handler, address string, fields map[string]string, path string) *httptest.ResponseRecorder {
	t.Helper()
	return post(handler, address, form(versionNow(t, path), fields), nil, owner, password)
}

// post performs POST against the handler with the body — a form application/x-www-form-urlencoded
// unless the headers name another type — and the headers, with the credentials when they are given.
// The header Host names the host of the request, as the entry passes it.
func post(handler http.Handler, target, body string, headers map[string]string, credentials ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for name, value := range headers {
		if name == "Host" {
			request.Host = value
			continue
		}
		request.Header.Set(name, value)
	}
	if len(credentials) == 2 {
		request.SetBasicAuth(credentials[0], credentials[1])
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// multipartForm is the same form as curl -F sends it: multipart/form-data, one text part by field.
func multipartForm(t *testing.T, fields map[string]string) (string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.String(), writer.FormDataContentType()
}

// answer decodes the body of the answer into into and checks the code and the type: the answers
// 400, 409 and 200 of a saving are JSON for the application of the panel.
func answer(t *testing.T, got *httptest.ResponseRecorder, code int, into any) {
	t.Helper()
	if got.Code != code || got.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("= %d, %q, %q; want %d application/json", got.Code, got.Header().Get("Content-Type"), got.Body.String(), code)
	}
	if err := json.Unmarshal(got.Body.Bytes(), &into); err != nil {
		t.Fatalf("тело %s не читается как JSON: %v", got.Body.String(), err)
	}
}

// savedPolicy reads the policy at path as the program does: the file the panel wrote has to be
// read without an error, with the defaults next to the database at db.
func savedPolicy(t *testing.T, db, path, name string) policy.Policy {
	t.Helper()
	loaded, err := policy.LoadRegistered(db, path, name)
	if err != nil {
		t.Fatalf("LoadRegistered(%s) после сохранения error = %v; want действительная политика", path, err)
	}
	return loaded
}

// keysOf are the keys of the object at the top level of the file, in their order.
func keysOf(t *testing.T, content string) []string {
	t.Helper()
	object, err := parseOrdered([]byte(content))
	if err != nil {
		t.Fatalf("файл не является объектом JSON: %v\n%s", err, content)
	}
	var keys []string
	for _, m := range object {
		keys = append(keys, m.key)
	}
	return keys
}

// readFile is the content of the file at path.
func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// written is the file at path as an object of JSON, by the keys of its top level.
func written(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(readFile(t, path)), &object); err != nil {
		t.Fatalf("файл %s не читается как объект JSON: %v\n%s", path, err, readFile(t, path))
	}
	return object
}

// sameJSON reports whether both texts are the same value of JSON: the panel re-indents the file
// it writes, so a value carried over is compared by the value and not by the text.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("%q не читается как JSON: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("%q не читается как JSON: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

// assertUnwritten fails when the file at path differs from content or when a temporary file stays
// in its directory: a refused saving leaves everything as it was.
func assertUnwritten(t *testing.T, path, content string) {
	t.Helper()
	if got := readFile(t, path); got != content {
		t.Errorf("файл %s после отказа = %q; want прежний %q", path, got, content)
	}
	assertNoTemporary(t, filepath.Dir(path))
}

// assertNoTemporary fails when a temporary file — a dot before the name — stays in the directory.
func assertNoTemporary(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			t.Errorf("в каталоге %s остался временный файл %s", dir, entry.Name())
		}
	}
}

// hooks are the steps of the saving the tests replace — the point before the renaming, the point
// before the renaming of the journal and the journal itself —; nil keeps the step of the service.
type hooks struct {
	beforeRenaming   func(path, temporary string) error
	journalTemporary func(path, temporary string) error
	journal          func(settingsChange) error
}

// serviceHooks are the steps as the service runs them: afterTemporary and afterJournalTemporary
// nil, and journalEntry as journal.go initializes it.
var serviceHooks = hooks{journal: journalEntry}

// withHooks runs the test with the steps of the saving replaced, as a failure of the disk would,
// and restores the three after it.
func withHooks(t *testing.T, h hooks) {
	t.Helper()
	saved := hooks{beforeRenaming: afterTemporary, journalTemporary: afterJournalTemporary, journal: journalEntry}
	afterTemporary, afterJournalTemporary = h.beforeRenaming, h.journalTemporary
	journalEntry = h.journal
	if journalEntry == nil {
		journalEntry = serviceHooks.journal
	}
	t.Cleanup(func() {
		afterTemporary, afterJournalTemporary, journalEntry = saved.beforeRenaming, saved.journalTemporary, saved.journal
	})
}

// TestSavingThePolicyReplacesTheFileAndAnswers303 covers the saving of a valid policy (record 006,
// section 5, points 3, 5, 8 and 15): the answer is 303 to the page; the file at the path of the
// registration is replaced and reads by LoadRegistered without an error; the version is the SHA-256
// of its bytes and is the one the model names; the file is an object with the indent of two spaces
// and the line break at the end, the keys in the order of the file and the new ones in the order of
// policy (П6); the temporary file is gone and the database is the same.
func TestSavingThePolicyReplacesTheFileAndAnswers303(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	before := []byte(readFile(t, db))
	got := save(t, handler, tpPage, map[string]string{"human.pr": "false", "label": `"status:custom"`,
		"reviewer": `"other-login"`, "initiators": "[\n  \"a\",\n  \"b\"\n]"}, path)
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != tpPage || got.Body.Len() != 0 {
		t.Fatalf("POST %s = %d, Location %q, %q; want 303 на %s без тела", tpPage, got.Code,
			got.Header().Get("Location"), got.Body.String(), tpPage)
	}
	content := readFile(t, path)
	if keys := keysOf(t, content); !reflect.DeepEqual(keys, []string{"repo", "branches", "checks", "paths",
		"reviewer", "human", "label", "initiators"}) {
		t.Errorf("порядок ключей = %q; want прежние ключи файла, затем новые в порядке списка policy (П6):\n%s", keys, content)
	}
	loaded := savedPolicy(t, db, path, tpName)
	if loaded.Human["pr"] || loaded.Label != "status:custom" || loaded.Reviewer != "other-login" ||
		!reflect.DeepEqual(loaded.Initiators, []string{"a", "b"}) || loaded.Working != "develop" ||
		loaded.Release != "main" || loaded.Repo != tpName || loaded.Version != sha256Of(content) {
		t.Errorf("прочитанная политика = %+v; want значения формы, прежние значения остальных ключей и версия файла", loaded)
	}
	if !strings.HasSuffix(content, "}\n") || !strings.HasPrefix(content, "{\n  \"repo\": \"example/tp\",\n") ||
		strings.Contains(content, "\t") || !strings.Contains(content, "\n    \"working\": \"develop\"") {
		t.Errorf("файл записан не с отступом в два пробела и переводом строки в конце:\n%s", content)
	}
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	if model.Version != sha256Of(content) || model.State != validPolicy || policyRow(t, model, "human.pr").InFile != "false" {
		t.Errorf("модель после сохранения = версия %q, состояние %q, human.pr %q; want новая версия, действительна, false",
			model.Version, model.State, policyRow(t, model, "human.pr").InFile)
	}
	assertNoTemporary(t, filepath.Dir(path))
	if after := readFile(t, db); after != string(before) {
		t.Error("база после сохранения изменилась")
	}
}

// TestSavingThePolicyIgnoresTheFieldsOfTheKeysForReadingOnly covers the decision В1 (record 006,
// section 5, points 1, 3 and 15): a field of the request that names a key for reading only — the
// identifier, the accepted spec, the gates, automation, human.protected and the other flags of the
// human —, a key of the code outside the table, a parent of the compound keys or an unknown name
// changes nothing: the keys are carried over by their value, and the panel cannot be made to change
// a gate through a field. The editable field of the same request is saved, and a request of such
// fields alone rewrites nothing.
func TestSavingThePolicyIgnoresTheFieldsOfTheKeysForReadingOnly(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	spec := `{"repo": "/tmp/tp", "path": "docs/spec.md", "ref": "HEAD", "accepted": "0123456789abcdef0123456789abcdef01234567"}`
	got := save(t, handler, tpPage, map[string]string{"repo": `"other/tp"`, "spec": spec, "gates": `["docs/design/x.md"]`,
		"automation": "true", "human.protected": "false", "human.plan": "false", "human.spec": "false",
		"session_export": "true", "foo": "1", "human": `{"pr": false, "protected": false}`, "agent": `{"automation": true}`,
		"branches": `{"working": "x", "release": "y"}`, "label": `"x"`}, path)
	if got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	file := written(t, path)
	for _, key := range []string{"spec", "gates", "automation", "human", "agent", "session_export", "foo"} {
		if _, named := file[key]; named {
			t.Errorf("в файле есть ключ %s — поле запроса не было проигнорировано: %s", key, file[key])
		}
	}
	if string(file["repo"]) != `"example/tp"` || string(file["label"]) != `"x"` ||
		!sameJSON(t, string(file["branches"]), `{"working": "develop", "release": "main"}`) {
		t.Errorf("файл = %v; want прежние repo и branches и метка x", file)
	}
	savedPolicy(t, db, path, tpName)

	// Запрос только с полями ключей только чтение ничего не меняет — и файл не переписывается.
	before := readFile(t, path)
	if got := save(t, handler, tpPage, map[string]string{"repo": `"other/tp"`, "gates": `[]`, "human.plan": "false"}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s с полями только чтение = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	if after := readFile(t, path); after != before {
		t.Error("файл переписан без изменения")
	}
}

// TestSavingThePolicyWithOneFieldKeepsTheOtherKeys covers the decision Б7 (record 006, section 5,
// points 3 and 15): a field the request does not name changes nothing — the request of curl with
// one field changes one key —, and a field equal to the current value changes nothing either, by
// the value after the parsing of JSON and not by the text.
func TestSavingThePolicyWithOneFieldKeepsTheOtherKeys(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	former := written(t, path)
	if got := save(t, handler, tpPage, map[string]string{"human.pr": "true"}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	file := written(t, path)
	if !sameJSON(t, string(file["human"]), `{"pr": true}`) {
		t.Errorf("ключ human = %s; want {\"pr\": true} — один ключ запроса", file["human"])
	}
	for key, value := range former {
		if !sameJSON(t, string(file[key]), string(value)) {
			t.Errorf("ключ %s = %s; want прежний %s", key, file[key], value)
		}
	}
	savedPolicy(t, db, path, tpName)
}

// TestSavingRefusesWhatPolicyRefuses covers the answer 400 (record 006, section 5, points 3, 4 and
// 15): the future file is checked by the code of policy before anything is written — an invalid
// value of an editable key, an empty field of a required key, a file invalid today that the form
// does not mend —, and the answer carries the text of policy with the name of the project and the
// path of its file; the file is byte for byte the former one. A field whose text is no JSON is
// refused with its key. The defaults are checked by their own rules the same way.
func TestSavingRefusesWhatPolicyRefuses(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	before := readFile(t, path)
	for _, tc := range []struct {
		name   string
		fields map[string]string
		cause  string
	}{
		{name: "merge method", fields: map[string]string{"merge_method": `"squosh"`}, cause: "ключ merge_method"},
		{name: "empty required key", fields: map[string]string{"checks": ""}, cause: "ключ checks: обязательный ключ отсутствует"},
		{name: "same branches", fields: map[string]string{"branches.working": `"main"`}, cause: "рабочая и релизная ветки совпадают"},
		{name: "no JSON", fields: map[string]string{"label": "x"}, cause: `ключ label: ожидается значение в записи JSON, а в поле "x"`},
	} {
		var refused Refused
		answer(t, save(t, handler, tpPage, tc.fields, path), http.StatusBadRequest, &refused)
		if !strings.Contains(refused.Cause, tc.cause) || refused.Project != tpName || refused.Path != path ||
			!reflect.DeepEqual(refused.Values, tc.fields) || refused.Version != sha256Of(before) {
			t.Errorf("%s: ответ 400 = %+v; want причина %q, проект, путь, введённые значения и версия формы", tc.name, refused, tc.cause)
		}
		if tc.name != "no JSON" && !strings.HasPrefix(refused.Cause, "политика "+path+": "+policy.ErrInvalid.Error()+": ") {
			t.Errorf("%s: причина = %q; want текст policy, называющий %s", tc.name, refused.Cause, path)
		}
		assertUnwritten(t, path, before)
	}

	// Файл, недействительный сегодня, форма не чинит: неизвестный ключ и human.plan: false остаются.
	planFalse := strings.Replace(policyText, `"reviewer": "reviewer-login"`, `"reviewer": "reviewer-login", "human": {"plan": false}`, 1)
	for content, cause := range map[string]string{invalidPolicyText: `неизвестный ключ "session_export"`, planFalse: "ключ human.plan"} {
		writeFile(t, path, content)
		var refused Refused
		answer(t, save(t, handler, tpPage, map[string]string{"label": `"x"`}, path), http.StatusBadRequest, &refused)
		if !strings.Contains(refused.Cause, cause) || refused.Project != tpName || refused.Path != path {
			t.Errorf("файл %q: ответ 400 = %+v; want причина %q, проект и путь", content, refused, cause)
		}
		assertUnwritten(t, path, content)
	}

	// Умолчания — тем же кодом по их правилам: пустая метка; поле ключа только чтение — не введённое
	// значение; файл прежний.
	defaults := policy.DefaultsPath(db)
	defaultsBefore := readFile(t, defaults)
	var refused Refused
	answer(t, save(t, handler, settingsAddress, map[string]string{"label": `""`, "human.plan": "false"}, defaults),
		http.StatusBadRequest, &refused)
	if !strings.HasPrefix(refused.Cause, "умолчания "+defaults+": "+policy.ErrDefaultsInvalid.Error()+": ") ||
		!strings.Contains(refused.Cause, "ключ label") || refused.Project != "" || refused.Path != defaults ||
		!reflect.DeepEqual(refused.Values, map[string]string{"label": `""`}) {
		t.Errorf("ответ 400 умолчаний = %+v; want причина текстом policy, путь умолчаний, без проекта, без поля только чтение", refused)
	}
	assertUnwritten(t, defaults, defaultsBefore)
}

// TestSavingWithoutAChangeWritesNothing covers the rule «without a change — without a writing»
// (record 006, section 5, points 3, 7 and 15; Б11): a saving whose editable keys keep their values
// answers 303 and leaves the file byte for byte — the values equal the ones of the file after the
// parsing of JSON: an array with other spaces and line breaks, an absent key named by an empty
// field. The rule stands after the check of policy: a form that changes nothing in a file invalid
// today is 400, not 303.
func TestSavingWithoutAChangeWritesNothing(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	before := readFile(t, path)
	got := save(t, handler, tpPage, map[string]string{
		"checks":     "[\n  {\n    \"source\": \"github-actions\",\n    \"name\": \"ci\"\n  }\n]",
		"reviewer":   `"reviewer-login"`,
		"initiators": "",
		"label":      "",
	}, path)
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != tpPage {
		t.Fatalf("POST %s без изменения = %d, Location %q, %q; want 303", tpPage, got.Code, got.Header().Get("Location"), got.Body.String())
	}
	assertUnwritten(t, path, before)
	// Записи журнала нет: журнал не создан.
	assertNoJournal(t, filepath.Join(filepath.Dir(db), journalFile))

	writeFile(t, path, invalidPolicyText)
	var refused Refused
	answer(t, save(t, handler, tpPage, map[string]string{"reviewer": `"reviewer-login"`}, path), http.StatusBadRequest, &refused)
	if !strings.Contains(refused.Cause, `неизвестный ключ "session_export"`) {
		t.Errorf("ответ без изменения в недействительном файле = %+v; want 400 с текстом policy — проверка идёт до правила", refused)
	}
	assertUnwritten(t, path, invalidPolicyText)
}

// TestSavingRemovesTheKeyOfAnEmptyField covers the empty field (record 006, section 5, point 3):
// it says that the key is not in the file — the key is gone after the saving, and a parent left
// without flags leaves the file; for a required key the empty field is 400 by the text of policy.
// A former file keeps its rights after the replacement.
func TestSavingRemovesTheKeyOfAnEmptyField(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	if got := save(t, handler, tpPage, map[string]string{"initiators": `["a"]`, "human.pr": "false"}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	if got := save(t, handler, tpPage, map[string]string{"initiators": "", "human.pr": ""}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s с пустыми полями = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	if keys := keysOf(t, readFile(t, path)); slices.Contains(keys, "initiators") || slices.Contains(keys, "human") {
		t.Errorf("ключи после пустых полей = %q; want без initiators и human", keys)
	}
	savedPolicy(t, db, path, tpName)
	var refused Refused
	answer(t, save(t, handler, tpPage, map[string]string{"reviewer": " "}, path), http.StatusBadRequest, &refused)
	if !strings.Contains(refused.Cause, "ключ reviewer") {
		t.Errorf("пустое поле обязательного ключа = %+v; want 400 с текстом policy о reviewer", refused)
	}

	// Права прежнего файла сохраняются.
	defaults := policy.DefaultsPath(db)
	if err := os.Chmod(defaults, 0640); err != nil {
		t.Fatal(err)
	}
	got := save(t, handler, settingsAddress, map[string]string{"label": `"x"`}, defaults)
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != settingsAddress {
		t.Fatalf("POST %s = %d, Location %q; want 303 на %s", settingsAddress, got.Code, got.Header().Get("Location"), settingsAddress)
	}
	if info, err := os.Stat(defaults); err != nil || info.Mode().Perm() != 0640 {
		t.Errorf("права умолчаний = %v, %v; want прежние 0640", info.Mode().Perm(), err)
	}
}

// TestSavingWithAnOldVersionAnswers409 covers the answer 409 (record 006, section 5, point 6; Б8,
// Б11): the version of the form is compared with the one of the file first — a form opened before
// the file changed on the disk is refused, nothing is written, and the answer carries the values
// entered, the current values of the keys that diverged and the version on the disk, so that the
// form shown again passes the comparison; a stale form is 409 even when its values equal the ones
// of the file.
func TestSavingWithAnOldVersionAnswers409(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	stale := versionNow(t, path)
	// Оператор правит файл на хосте, пока у владельца открыта форма.
	edited := strings.Replace(policyText, `"reviewer": "reviewer-login"`,
		`"reviewer": "reviewer-login",`+"\n  "+`"label": "status:op"`, 1)
	writeFile(t, path, edited)
	var conflict Conflict
	answer(t, post(handler, tpPage, form(stale, map[string]string{"label": `"status:mine"`}), nil, owner, password),
		http.StatusConflict, &conflict)
	if conflict.Message != conflictMessage || !reflect.DeepEqual(conflict.Values, map[string]string{"label": `"status:mine"`}) ||
		!reflect.DeepEqual(conflict.Current, map[string]string{"label": `"status:op"`}) || conflict.Version != sha256Of(edited) {
		t.Errorf("ответ 409 = %+v; want сообщение, введённые значения, текущее значение расходящегося ключа и версия с диска", conflict)
	}
	assertUnwritten(t, path, edited)

	// Устаревшая форма с теми же значениями — 409 (Б11); ни один ключ не разошёлся.
	var equal Conflict
	answer(t, post(handler, tpPage, form(stale, map[string]string{"reviewer": `"reviewer-login"`}), nil, owner, password),
		http.StatusConflict, &equal)
	if !reflect.DeepEqual(equal.Current, map[string]string{}) || equal.Version != sha256Of(edited) {
		t.Errorf("ответ 409 равных значений = %+v; want ни одного разошедшегося ключа и версия с диска", equal)
	}
	assertUnwritten(t, path, edited)

	// Форма с версией с диска проходит и записывает введённое значение.
	got := post(handler, tpPage, form(sha256Of(edited), map[string]string{"label": `"status:mine"`}), nil, owner, password)
	if got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s с версией с диска = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	if loaded := savedPolicy(t, db, path, tpName); loaded.Label != "status:mine" {
		t.Errorf("метка после сохранения = %q; want status:mine", loaded.Label)
	}
}

// TestSavingChecksTheOrigin covers the protection of the form (record 006, section 5, point 12;
// Б1): a POST with the Origin of another site is 403 and writes nothing; the Origin of the panel —
// the same scheme and the same name of the host as the request, the port aside — passes, whatever
// the case of the name; a request without Origin — not from a browser, the checks of the stand —
// passes; a scheme that differs and a null origin are refused.
func TestSavingChecksTheOrigin(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	before := readFile(t, path)
	for _, tc := range []struct{ origin, host string }{
		{origin: "https://evil.example", host: "kilo-man.example.ru"},
		{origin: "http://kilo-man.example.ru", host: "kilo-man.example.ru"},
		{origin: "https://kilo-man.example.ru.evil.example", host: "kilo-man.example.ru"},
		{origin: "null", host: "kilo-man.example.ru"},
	} {
		got := post(handler, tpPage, form(versionNow(t, path), map[string]string{"human.pr": "false"}),
			map[string]string{"Origin": tc.origin, "Host": tc.host, "X-Forwarded-Proto": "https"}, owner, password)
		if got.Code != http.StatusForbidden || got.Body.String() != foreignForm+"\n" {
			t.Errorf("POST с Origin %q = %d, %q; want 403 текстом %q", tc.origin, got.Code, got.Body.String(), foreignForm)
		}
	}
	assertUnwritten(t, path, before)
	for _, tc := range []struct{ origin, host string }{
		{origin: "https://kilo-man.example.ru:9443", host: "kilo-man.example.ru"},
		{origin: "HTTPS://KILO-MAN.EXAMPLE.RU", host: "kilo-man.example.ru"},
		{origin: "https://kilo-man.example.ru", host: "kilo-man.example.ru:8443"},
		{origin: "", host: "kilo-man.example.ru"},
	} {
		got := post(handler, tpPage, form(versionNow(t, path), map[string]string{"human.pr": "false"}),
			map[string]string{"Origin": tc.origin, "Host": tc.host, "X-Forwarded-Proto": "https"}, owner, password)
		if got.Code != http.StatusSeeOther {
			t.Errorf("POST с Origin %q и Host %q = %d, %q; want 303", tc.origin, tc.host, got.Code, got.Body.String())
		}
	}
	if loaded := savedPolicy(t, db, path, tpName); loaded.Human["pr"] {
		t.Error("human.pr после сохранения = true; want false")
	}
}

// TestAnotherMethodIs405 covers the methods of the addresses of the settings (record 006, section
// 5, point 12): GET answers 404 until the record 008-5 serves the document, and every other method
// but POST is 405 with the allowed ones named. HEAD follows GET, as in the service of HTTP.
func TestAnotherMethodIs405(t *testing.T) {
	handler, _, _ := settingsFixture(t)
	for _, address := range []string{tpPage, settingsAddress} {
		if got := get(handler, address, owner, password); got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404 до записи 008-5", address, got.Code)
		}
		for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
			request := httptest.NewRequest(method, address, nil)
			request.SetBasicAuth(owner, password)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			allow := recorder.Header().Get("Allow")
			if recorder.Code != http.StatusMethodNotAllowed || !strings.Contains(allow, "GET") || !strings.Contains(allow, "POST") {
				t.Errorf("%s %s = %d, Allow %q; want 405 с Allow: GET, POST", method, address, recorder.Code, allow)
			}
		}
	}
}

// TestSavingAPolicyOutsideTheDataDirectoryIs503 covers the file outside the directory of the data
// (record 006, section 5, point 2): the panel changes no file it has not for writing — the path
// of the registration outside the directory of the database is 503 with the cause and the next
// step, and the file is not touched.
func TestSavingAPolicyOutsideTheDataDirectoryIs503(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	outside := filepath.Join(t.TempDir(), "elsewhere", "tp.json")
	writeFile(t, outside, policyText)
	sqlDB := connect(t, db)
	defer sqlDB.Close()
	if _, err := sqlDB.Exec(`UPDATE projects SET policy_path = ? WHERE name = ?`, outside, tpName); err != nil {
		t.Fatalf("путь политики вне каталога данных: %v", err)
	}
	got := post(handler, tpPage, form(sha256Of(policyText), map[string]string{"label": `"x"`}), nil, owner, password)
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), outsideData) ||
		!strings.Contains(got.Body.String(), outside) || !strings.Contains(got.Body.String(), "connect") {
		t.Errorf("POST %s = %d, %q; want 503 с причиной %q и следующим шагом", tpPage, got.Code, got.Body.String(), outsideData)
	}
	assertUnwritten(t, outside, policyText)
}

// TestSavingTheDefaultsKeepsEveryValidPolicyValid covers the saving of the defaults with the
// policy of every registered project (record 006, section 5, points 4 and 15; П1, П15): new
// defaults under which a policy that is valid today would be invalid are 400 with the text of
// policy, the name of that project and the path of its policy, and the file of the defaults is the
// former one; a policy that is invalid today blocks nothing; valid new defaults replace the file.
func TestSavingTheDefaultsKeepsEveryValidPolicyValid(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	defaults := policy.DefaultsPath(db)
	path := policyPathOf(db, "tp.json")
	// Сегодня умолчания включают учёт проверок приложений, и политика example/tp с такой проверкой действительна.
	guarded := strings.Replace(policyText, `"name": "ci"}]`, `"name": "ci"}, {"source": "github-app", "name": "Guard", "app": "guard"}]`, 1)
	writeFile(t, path, guarded)
	writeFile(t, defaults, `{"app_checks": true, "model": "zai/glm"}`)
	savedPolicy(t, db, path, tpName)
	before := readFile(t, defaults)
	var refused Refused
	answer(t, save(t, handler, settingsAddress, map[string]string{"app_checks": "false"}, defaults), http.StatusBadRequest, &refused)
	if !strings.HasPrefix(refused.Cause, "политика "+path+": "+policy.ErrInvalid.Error()+": ") ||
		!strings.Contains(refused.Cause, "ключ app_checks") || refused.Project != tpName || refused.Path != path ||
		!reflect.DeepEqual(refused.Values, map[string]string{"app_checks": "false"}) {
		t.Errorf("ответ 400 = %+v; want причина текстом policy о политике example/tp, её проект и путь", refused)
	}
	assertUnwritten(t, defaults, before)

	// Политика, недействительная сегодня, не блокирует — даже когда правка добавляет ей вторую причину (П15).
	writeFile(t, path, strings.Replace(guarded, `"reviewer": "reviewer-login"`, `"reviewer": "reviewer-login", "session_export": true`, 1))
	got := save(t, handler, settingsAddress, map[string]string{"app_checks": "false"}, defaults)
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != settingsAddress {
		t.Fatalf("POST %s = %d, Location %q; want 303 — недействительная сегодня политика не блокирует", settingsAddress,
			got.Code, got.Header().Get("Location"))
	}
	if loaded, err := policy.LoadDefaults(db); err != nil || loaded.AppChecks || loaded.Model != "zai/glm" {
		t.Errorf("умолчания после сохранения = %+v, %v; want app_checks выключен", loaded, err)
	}

	// Действительные новые умолчания заменяют файл; действительная сегодня политика остаётся действительной.
	writeFile(t, path, guarded)
	if got := save(t, handler, settingsAddress, map[string]string{"app_checks": "true", "model": `"other/model"`}, defaults); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", settingsAddress, got.Code, got.Body.String())
	}
	if content := readFile(t, defaults); !strings.HasPrefix(content, "{\n  \"app_checks\": true,\n  \"model\": \"other/model\"\n}\n") {
		t.Errorf("умолчания = %q; want объект с отступом в два пробела и новыми значениями", content)
	}
	savedPolicy(t, db, path, tpName)
}

// TestTheSavingEndsCleanlyWhenTheWritingFails covers the atomic replacement (record 006, section
// 5, point 5; П5): a saving interrupted after the temporary file leaves the former file in place
// and no temporary file, with 503; a file rewritten on the disk after the check of the temporary
// file and before the renaming stays as it was rewritten — 409 —, and the temporary file is gone.
// During the writing the temporary file lies in the same directory with the rights 0600.
func TestTheSavingEndsCleanlyWhenTheWritingFails(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	before := readFile(t, path)
	withHooks(t, hooks{beforeRenaming: func(target, temporary string) error {
		info, err := os.Stat(temporary)
		if filepath.Dir(temporary) != filepath.Dir(target) || err != nil || info.Mode().Perm() != 0600 {
			t.Errorf("временный файл = %s, права %v, %v; want в каталоге %s с правами 0600", temporary, info.Mode().Perm(), err, filepath.Dir(target))
		}
		return errors.New("диск переполнен")
	}})
	got := save(t, handler, tpPage, map[string]string{"label": `"x"`}, path)
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "диск переполнен") ||
		!strings.Contains(got.Body.String(), "Прежний файл на месте") {
		t.Errorf("POST %s с оборванной записью = %d, %q; want 503 с причиной и следующим шагом", tpPage, got.Code, got.Body.String())
	}
	assertUnwritten(t, path, before)

	// Файл перезаписан на диске после проверки временного файла и до переименования: остаётся файл оператора.
	edited := strings.Replace(policyText, `"example/tp"`, `"example/tp", "label": "status:op"`, 1)
	withHooks(t, hooks{beforeRenaming: func(target, _ string) error {
		writeFile(t, target, edited)
		return nil
	}})
	var conflict Conflict
	answer(t, save(t, handler, tpPage, map[string]string{"label": `"status:mine"`}, path), http.StatusConflict, &conflict)
	if conflict.Version != sha256Of(edited) || !reflect.DeepEqual(conflict.Current, map[string]string{"label": `"status:op"`}) {
		t.Errorf("ответ 409 = %+v; want версия и значение файла оператора", conflict)
	}
	assertUnwritten(t, path, edited)
}

// TestAJournalThatCannotBeWrittenAnswers200 covers the answer 200 (record 006, section 5, points
// 10 and 15; П4, Б11): when the entry of the journal cannot be written, the file is replaced
// already and stays so; the answer is 200 with the message naming the new version and the cause,
// the values of the form and the version the form carried — the former one —, so that a repeated
// POST of the same form is 409 and changes neither the file nor the journal. The journal gets the
// change with the keys that changed, the author of the login and the time; the entry is not there,
// so the model says the file was changed outside the panel (П4).
func TestAJournalThatCannotBeWrittenAnswers200(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	former := versionNow(t, path)
	var change settingsChange
	withHooks(t, hooks{journal: func(got settingsChange) error {
		change = got
		return errors.New("диск переполнен")
	}})
	body := form(former, map[string]string{"human.pr": "false"})
	var replaced Replaced
	answer(t, post(handler, tpPage, body, nil, owner, password), http.StatusOK, &replaced)
	content := readFile(t, path)
	if replaced.Message != "Файл заменён — версия "+sha256Of(content)+
		", — но запись журнала не удалась: диск переполнен. Сообщите оператору" ||
		!reflect.DeepEqual(replaced.Values, map[string]string{"human.pr": "false"}) || replaced.Version != former {
		t.Errorf("ответ 200 = %+v; want сообщение с новой версией и причиной, значения формы и её версия", replaced)
	}
	if change.Path != path || change.Project != tpName || change.Before != former || change.After != sha256Of(content) ||
		change.User != owner || change.At.IsZero() || change.data != filepath.Dir(db) ||
		!reflect.DeepEqual(change.Changed, []ChangedKey{{Name: "human.pr", After: json.RawMessage("false")}}) {
		t.Errorf("запись журнала = %+v; want путь, проект, версии прежде и после, автор, время и изменившийся ключ human.pr", change)
	}
	assertNoJournal(t, filepath.Join(filepath.Dir(db), journalFile))
	// Модель: файла после записи журнала нет — надпись о правке вне панели (П4).
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	if !model.ChangedOutside || len(model.Changes) != 0 {
		t.Errorf("модель после неудачи журнала = записи %v, ChangedOutside %v; want ни одной записи и признак внешнего изменения", model.Changes, model.ChangedOutside)
	}
	// Повторная отправка той же формы — 409: версия из ответа прежняя; файл и журнал без изменений.
	var conflict Conflict
	answer(t, post(handler, tpPage, body, nil, owner, password), http.StatusConflict, &conflict)
	if conflict.Version != sha256Of(content) {
		t.Errorf("повторный POST = %+v; want 409 с версией с диска", conflict)
	}
	assertUnwritten(t, path, content)
	assertNoJournal(t, filepath.Join(filepath.Dir(db), journalFile))
}

// TestSavingAMissingOrUnreadPolicyOrDefaults covers the files that could not be read (record 006,
// sections 4, point 5 and 5, point 3; Б9): a policy that is not there, or that is not an object of
// JSON, cannot be mended — the keys for reading only have no source —, and the saving is 400 by
// the text of policy with the file as it was; a policy whose parent of the compound keys is no
// object is mended: the flags that could not be read are not carried over and the ones of the form
// are written; a file of the defaults that is not an object is replaced with the content of the
// form, and the defaults that are not there are written as a new file with the rights 0600.
func TestSavingAMissingOrUnreadPolicyOrDefaults(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	var refused Refused
	writeFile(t, path, "[1, 2]\n")
	answer(t, save(t, handler, tpPage, map[string]string{"label": `"x"`}, path), http.StatusBadRequest, &refused)
	if !strings.Contains(refused.Cause, "ключ repo: обязательный ключ отсутствует") {
		t.Errorf("файл без единого прочитанного ключа = %+v; want 400 от policy об отсутствии repo", refused)
	}
	assertUnwritten(t, path, "[1, 2]\n")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	answer(t, save(t, handler, tpPage, map[string]string{"label": `"x"`}, path), http.StatusBadRequest, &refused)
	if !strings.Contains(refused.Cause, "ключ repo: обязательный ключ отсутствует") {
		t.Errorf("файла нет = %+v; want 400 от policy об отсутствии repo", refused)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("файл политики после отказа = %v; want файла нет", err)
	}

	// Родитель составного ключа — не объект: флаги под ним не переносятся, флаги формы записываются.
	unread := strings.Replace(policyText, `"reviewer": "reviewer-login"`,
		`"reviewer": "reviewer-login",`+"\n  "+`"agent": "on",`+"\n  "+`"human": {"pr": true, "protected": true}`, 1)
	writeFile(t, path, unread)
	if got := save(t, handler, tpPage, map[string]string{"human.pr": "false", "agent.automation": "true"}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303 — файл починен", tpPage, got.Code, got.Body.String())
	}
	loaded := savedPolicy(t, db, path, tpName)
	if loaded.Human["pr"] || !loaded.Human["protected"] || !loaded.Agent["automation"] || loaded.Agent["branch_autoupdate"] {
		t.Errorf("прочитанная политика = human %v, agent %v; want human.pr false, human.protected true, agent.automation true, branch_autoupdate false",
			loaded.Human, loaded.Agent)
	}
	if keys := keysOf(t, readFile(t, path)); !reflect.DeepEqual(keys, []string{"repo", "branches", "checks", "paths", "reviewer", "agent", "human"}) {
		t.Errorf("ключи починенного файла = %q; want agent и human на местах объектов", keys)
	}
	// Флаг, которого нет ни в файле, ни в форме, под не прочитанным родителем удаляется и без поля.
	writeFile(t, path, unread)
	if got := save(t, handler, tpPage, map[string]string{"label": `"x"`}, path); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", tpPage, got.Code, got.Body.String())
	}
	if keys := keysOf(t, readFile(t, path)); slices.Contains(keys, "agent") || !slices.Contains(keys, "human") {
		t.Errorf("ключи = %q; want без agent — не прочитанный родитель без поля удалён (Б9), — и с human — объект читался", keys)
	}

	// Умолчания: файл, который не разобран, заменяется содержимым формы; файла нет — пишется новый.
	defaults := policy.DefaultsPath(db)
	writeFile(t, defaults, "not json")
	if got := save(t, handler, settingsAddress, map[string]string{"model": `"zai/glm"`}, defaults); got.Code != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, %q; want 303", settingsAddress, got.Code, got.Body.String())
	}
	if content := readFile(t, defaults); content != "{\n  \"model\": \"zai/glm\"\n}\n" {
		t.Errorf("умолчания = %q; want содержимое формы", content)
	}
	if err := os.Remove(defaults); err != nil {
		t.Fatal(err)
	}
	// Форма страницы без файла умолчаний несёт версию {} — как её показывает модель.
	got := post(handler, settingsAddress, form(versionOf([]byte("{}")), map[string]string{"label": `"x"`}), nil, owner, password)
	if got.Code != http.StatusSeeOther || got.Header().Get("Location") != settingsAddress {
		t.Fatalf("POST %s без файла умолчаний = %d, %q; want 303", settingsAddress, got.Code, got.Body.String())
	}
	info, err := os.Stat(defaults)
	if err != nil || info.Mode().Perm() != 0600 || !strings.Contains(readFile(t, defaults), `"label": "x"`) {
		t.Errorf("новые умолчания = права %v, %v; want файл с правами 0600 и меткой x", info.Mode().Perm(), err)
	}
}

// TestSavingNeedsTheCredentialsAndTheProjectAndReadsTheBodyOfCurl covers the routes of the saving
// (record 006, sections 5, points 12 and 15): without the credentials — and with wrong ones —
// every route answers 401 with the request of the login; a project that is not registered is 404
// by its text; a database that cannot be opened is 503 with the cause; the body of curl -F —
// multipart/form-data — is read as the form, as the checks of the stand send it; the parameters of
// the query string are not fields of the form.
func TestSavingNeedsTheCredentialsAndTheProjectAndReadsTheBodyOfCurl(t *testing.T) {
	handler, db, _ := settingsFixture(t)
	path := policyPathOf(db, "tp.json")
	for _, address := range []string{tpPage, settingsAddress} {
		if got := post(handler, address, form(versionNow(t, path), nil), nil); got.Code != http.StatusUnauthorized ||
			!strings.Contains(got.Header().Get("WWW-Authenticate"), `Basic realm="kilo-man"`) {
			t.Errorf("POST %s без входа = %d, %q; want 401 с запросом входа", address, got.Code, got.Body.String())
		}
		if got := post(handler, address, "", nil, owner, "wrong"); got.Code != http.StatusUnauthorized {
			t.Errorf("POST %s с неверным паролем = %d; want 401", address, got.Code)
		}
	}
	assertText(t, post(handler, "/projects/example/unknown/settings", form("", map[string]string{"label": `"x"`}), nil, owner, password),
		http.StatusNotFound, "Проект не зарегистрирован")
	absent := panelOver(t, filepath.Join(t.TempDir(), "later", "km.sqlite"))
	if got := post(absent, settingsAddress, form("", nil), nil, owner, password); got.Code != http.StatusServiceUnavailable ||
		!strings.Contains(got.Body.String(), "База недоступна") {
		t.Errorf("POST %s без базы = %d, %q; want 503 с причиной", settingsAddress, got.Code, got.Body.String())
	}

	// curl -F: тело multipart/form-data, без Origin.
	body, contentType := multipartForm(t, map[string]string{versionField: versionNow(t, path), "human.pr": "false"})
	request := httptest.NewRequest(http.MethodPost, tpPage, strings.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	request.SetBasicAuth(owner, password)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != tpPage {
		t.Fatalf("curl -F на %s = %d, Location %q, %q; want 303", tpPage, recorder.Code, recorder.Header().Get("Location"), recorder.Body.String())
	}
	if loaded := savedPolicy(t, db, path, tpName); loaded.Human["pr"] {
		t.Error("human.pr после curl -F = true; want false")
	}
	// Параметры строки запроса — не поля формы.
	defaults := policy.DefaultsPath(db)
	before := readFile(t, defaults)
	if got := post(handler, settingsAddress+"?model="+url.QueryEscape(`"evil/model"`), form(versionNow(t, defaults), nil), nil, owner, password); got.Code != http.StatusSeeOther {
		t.Errorf("POST %s с параметром запроса = %d, %q; want 303", settingsAddress, got.Code, got.Body.String())
	}
	if after := readFile(t, defaults); after != before || !strings.Contains(before, `"zai/glm"`) {
		t.Errorf("умолчания = %q; want прежние %q", after, before)
	}
}
