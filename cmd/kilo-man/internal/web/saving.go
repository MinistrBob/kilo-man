package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The saving of the settings (record 006, section 5): the POST of the form of the settings of a
// project — its policy — or of the program — the defaults of the installation — at the address of
// the page. The panel writes the file the page shows and nothing else: the policy by the path of
// the registration and defaults.json next to the database, never a path of a request; the database
// stays open for reading only. The checks follow the order of the record (Б11): the method and
// Origin, the version of the form against the one of the file, the content by the code of policy,
// the rule «without a change — without a writing», the replacement, the journal.
//
// The answers carry the codes of the record, with bodies for the application of the panel (record
// 008, section 3, point 6): 303 — the saving succeeded, to the address of the page; 400, 409 and
// 200 — JSON with what the form showed before the application: the cause of policy, the values
// entered and the ones on the disk, the message about the journal that could not be written. 403,
// 405 and 503 are text, as the errors of the models are.

// Texts of the saving: the field of the version, the messages of the answers and the errors.
const (
	// versionField is the field of the form that carries the Version of the model — the version of
	// the file the page was opened with (record 006, section 5, point 6).
	versionField = "version"
	// foreignForm is the answer 403 to a POST from another origin (record 006, section 5, point 12).
	foreignForm = "Отправка отклонена: панель принимает форму настроек только со своей страницы"
	// outsideData is why the panel changes no file outside the directory of the data — the words
	// the page marks the keys with (record 006, section 5, point 2) —, and the next step after it.
	outsideData     = "файл вне каталога данных — панель его не меняет"
	outsideDataStep = "подключите ТП командой connect с файлом политики внутри каталога данных"
	// unwritable is the answer 503 when the file could not be replaced: the cause and the next
	// step (record 006, section 5, point 3).
	unwritable = "Файл не заменён: %v. Прежний файл на месте; проверьте, что каталог данных смонтирован " +
		"панели на запись, и повторите отправку"
	// conflictMessage is the message of the answer 409 (record 006, section 5, point 6).
	conflictMessage = "Файл изменён с тех пор, как открыта страница. Проверьте текущие значения и повторите"
	// replacedMessage is the message of the answer 200 (П4): the new version and the cause.
	replacedMessage = "Файл заменён — версия %s, — но запись журнала не удалась: %v. Сообщите оператору"
	// notJSON is the cause of the answer 400 for a field whose text is no value of JSON (record
	// 006, section 5, point 3): the value of a field is written in the notation of JSON.
	notJSON = "ключ %s: ожидается значение в записи JSON, а в поле %q"
)

// Refused is the answer 400 of a saving: nothing is written. Cause is the text of policy — what
// the code of policy says about the file with the content of the form —, about the file Path of the
// project Project: the policy of the page, or, for the defaults, the policy of the project that
// would become invalid; Project is empty when the rules of the defaults themselves are broken.
// Values are the fields the form sent, by the key, and Version the one it carried: the file stands
// as it was, so the form is shown again as it was sent.
type Refused struct {
	Cause   string
	Project string
	Path    string
	Values  map[string]string
	Version string
}

// Conflict is the answer 409 of a saving (record 006, section 5, point 6; Б8): the file on the
// disk is not the one the page was opened with, and nothing is written. Values are the fields the
// form sent; Current the values of the file on the disk for the keys whose sent values differ from
// them — the text of JSON, «не задано» when the file does not name the key —; Version the one on
// the disk, so that the form shown again passes the comparison of the version.
type Conflict struct {
	Message string
	Values  map[string]string
	Current map[string]string
	Version string
}

// Replaced is the answer 200 of a saving (record 006, section 5, point 10; П4): the file is
// replaced, but the entry of the journal could not be written. Message says so with the new
// version and the cause; Values and Version are those of the sent form — the former version —, so
// that a repeated POST of the same form is 409 and writes nothing (Б11).
type Replaced struct {
	Message string
	Values  map[string]string
	Version string
}

// settingsChange is what a saving changed — what the entry of the journal is written from (record
// 006, section 5, point 10): the file, the project — empty for the defaults —, the versions before
// and after, and the keys that changed with their values before and after. The author and the time
// are the journal's (M2-42).
type settingsChange struct {
	Path    string
	Project string
	Before  string
	After   string
	Changed []changedKey
}

// changedKey is a key the saving changed: its dotted name and its value before and after as the
// text of JSON — nil before when the file did not name the key, nil after when it is gone.
type changedKey struct {
	Name   string
	Before json.RawMessage
	After  json.RawMessage
}

// The steps of the saving the tests of the panel interrupt, as a failure of the disk would (record
// 006, section 5, point 15). The service runs with afterTemporary nil.
var (
	// afterTemporary stands between the temporary file — written, read back and given the rights
	// of the former file — and the last comparison of the version before the renaming (П5). Its
	// error ends the saving with the temporary file removed and the former file in place — 503 —;
	// a test that rewrites the file at path in it gets 409 at the comparison.
	afterTemporary func(path, temporary string) error
	// journalEntry is the step after the replacement: the entry of the journal of the changes of
	// the settings — settings-changes.jsonl in the directory of the data (record 006, section 5,
	// point 10). The file is written by M2-42; until then the step writes nothing. Its error is not
	// the saving's: the file is replaced already, and the answer is 200 by Replaced (П4).
	journalEntry = func(settingsChange) error { return nil }
)

// savingLock makes the savings one after another: two forms sent at once both compare their
// version with the file, and without the lock the second would replace the file the first had just
// written. The comparison before the renaming is repeated for the operator, who edits the file
// outside the panel; the lock closes the panel itself.
var savingLock sync.Mutex

// errChangedOnDisk is the refusal of the replacement when the file on the disk is no longer the one
// the form was compared with — the answer 409, as at the reception of the form.
var errChangedOnDisk = errors.New("файл изменён на диске с тех пор, как форма сверена с ним")

// savingTarget is what a POST of the form of the settings writes: the file — the policy of a
// registered project by the path of its registration, or the file of the defaults of the
// installation —, the keys of its page in the order of the code, the projects the new defaults are
// checked with, and the address of the page the success answers 303 to. db and data are filled by
// saveSettings from the database the target was read through.
type savingTarget struct {
	path    string
	project string
	address string
	rows    []string
	// registered are the projects whose policy the new defaults are checked with; nil for a policy.
	registered []policy.Registered
	// db is the database the target was read through — the policy is checked with the defaults
	// next to it —, and data the directory of the data: the directory of the database, the only one
	// the service web has for writing.
	db   string
	data string
}

// saving is one POST of the form of the settings on its way: the file as it stands on the disk
// when the form is compared with it, the fields that came, and what the form changes.
type saving struct {
	target savingTarget
	// form holds the fields of the editable keys by the key, as they came; a field naming another
	// key — one for reading only, a parent, an unknown name — is ignored (record 006, section 5,
	// point 1). version is the one the form carried.
	form    map[string]string
	version string
	// file is the file as it stands, and root its keys in their order — nil when it is no object
	// of JSON, so that not one key could be read.
	file    fileSettings
	root    ordered
	changed []changedKey
}

// newSaving takes from the fields of a POST what the form of the settings carries: the version and
// the values of the editable keys of the page, in the first value of each field.
func newSaving(target savingTarget, fields url.Values) *saving {
	s := &saving{target: target, form: map[string]string{}, changed: []changedKey{}, version: fields.Get(versionField)}
	for _, key := range target.rows {
		if editable, _ := access(key); editable {
			if text, named := fields[key]; named {
				s.form[key] = text[0]
			}
		}
	}
	return s
}

// read reads the file as it stands on the disk — the version, the content and the keys in their
// order — and returns the version. The defaults that are not there count as the file {} with its
// version, as the page shows them.
func (s *saving) read() string {
	s.file = readSettingsFile(s.target.path)
	if s.target.project == "" {
		s.file = readDefaultsFile(s.target.path)
	}
	s.root = nil
	if s.file.object != nil {
		s.root, _ = parseOrdered(s.file.content)
	}
	return s.file.version
}

// future builds the file the form makes of the one on the disk (record 006, section 5, points 3
// and 8): the keys for reading only are carried over by their value, and a field of the request
// naming one is ignored; an editable key comes from its field — a field naming the current value
// changes nothing, an empty one removes the key, a missing one leaves it —; a key that could not
// be read is not carried over (Б9). The keys keep their order and the new ones follow in the order
// of the code. A field whose text is no value of JSON is the error — the answer 400. The keys
// that changed are remembered for the journal.
func (s *saving) future() ([]byte, error) {
	root := slices.Clone(s.root)
	// A parent that is no object — the flags under it could not be read — starts empty: the form
	// alone fills it, and without a field under it the parent leaves the file.
	var emptied []string
	for _, parent := range parentsOf(s.target.rows) {
		if raw, named := root.get(parent); named {
			if _, err := parseOrdered(raw); err != nil {
				root.set(parent, json.RawMessage("{}"))
				emptied = append(emptied, parent)
			}
		}
	}
	for _, key := range s.target.rows {
		text, named := s.form[key]
		if !named {
			continue
		}
		var value json.RawMessage
		if strings.TrimSpace(text) != "" {
			if !json.Valid([]byte(text)) {
				return nil, fmt.Errorf(notJSON, key, text)
			}
			value = json.RawMessage(text)
		}
		before, _ := s.current(key)
		if sameValue(before, value) {
			continue
		}
		s.changed = append(s.changed, changedKey{Name: key, Before: before, After: value})
		root.put(key, value)
	}
	for _, parent := range emptied {
		raw, _ := root.get(parent)
		if flags, _ := parseOrdered(raw); len(flags) == 0 {
			root.remove(parent)
		}
	}
	return marshal(root)
}

// current is the value of the key in the file as it was read — the text of JSON —, and whether
// the file names it. A key under a parent that is no object is not named: it could not be read.
func (s *saving) current(key string) (json.RawMessage, bool) {
	name, flag, compound := strings.Cut(key, ".")
	raw, named := s.root.get(name)
	if !compound {
		return raw, named
	}
	parent, err := parseOrdered(raw)
	if err != nil {
		return nil, false
	}
	return parent.get(flag)
}

// check is the content checked by the code of policy before anything is written (record 006,
// section 5, point 4): the policy — with the defaults as they stand and against the registration —,
// or the defaults — by their rules and with the policy of every project that is valid today (П1).
func (s *saving) check(content []byte) error {
	if s.target.project != "" {
		return policy.CheckPolicy(s.target.db, s.target.path, s.target.project, content)
	}
	return policy.CheckDefaults(s.target.db, s.target.path, content, s.target.registered)
}

// replace puts the content over the file (record 006, section 5, point 5): a temporary file in
// the same directory with the rights 0600, read back to hold exactly the content that was checked;
// the rights of the former file, or 0600 for a new one; the version on the disk compared with the
// one of the form once more right before the renaming — another one is errChangedOnDisk, and the
// file on the disk stays —; then the renaming over the former file. A refusal on any step before
// leaves the former file in place and removes the temporary file; a reader sees either the former
// file or the new one, whole.
func (s *saving) replace(content []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(s.target.path), "."+filepath.Base(s.target.path)+".*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	read, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if !bytes.Equal(read, content) {
		return fmt.Errorf("временный файл %s читается иначе, чем записан", name)
	}
	info, err := os.Stat(s.target.path)
	switch {
	case err == nil:
		if err := os.Chmod(name, info.Mode().Perm()); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if afterTemporary != nil {
		if err := afterTemporary(s.target.path, name); err != nil {
			return err
		}
	}
	if onDisk := s.read(); onDisk != s.version {
		return fmt.Errorf("%w: на диске %s, а в форме %s", errChangedOnDisk, onDisk, s.version)
	}
	return os.Rename(name, s.target.path)
}

// conflict answers 409 (record 006, section 5, point 6; Б8): the file on the disk was read anew
// after the comparison failed, and Current and Version are its values now.
func (s *saving) conflict(w http.ResponseWriter) {
	current := map[string]string{}
	for key, text := range s.form {
		var entered json.RawMessage
		if strings.TrimSpace(text) != "" {
			entered = json.RawMessage(text)
		}
		if before, named := s.current(key); !named || !sameValue(before, entered) {
			inFile, _ := s.file.inFile(key)
			current[key] = inFile
		}
	}
	writeAnswer(w, http.StatusConflict, Conflict{Message: conflictMessage, Values: s.form,
		Current: current, Version: s.file.version})
}

// refused answers 400 with the cause of policy: about the file of the page, or — when the new
// defaults would break a policy that is valid today — about that policy and its project.
func (s *saving) refused(w http.ResponseWriter, err error) {
	cause, project, path := err.Error(), s.target.project, s.target.path
	var breaks *policy.BreaksPolicy
	if errors.As(err, &breaks) {
		cause, project, path = breaks.Err.Error(), breaks.Name, breaks.Path
	}
	writeAnswer(w, http.StatusBadRequest, Refused{Cause: cause, Project: project, Path: path,
		Values: s.form, Version: s.version})
}

// change is what the saving changed with the content.
func (s *saving) change(content []byte) settingsChange {
	return settingsChange{Path: s.target.path, Project: s.target.project, Before: s.version,
		After: versionOf(content), Changed: s.changed}
}

// saveSettings handles the POST of the form of the settings of the target that of reads from the
// database through one connection for reading only, as the models do: a project that is not
// registered is 404 by the text missing, as its model is. The checks follow the order of the
// record (Б11) — Origin first, then the path of the file inside the directory of the data, then
// the version, the content, the replacement and the journal.
func (p *panel) saveSettings(w http.ResponseWriter, r *http.Request,
	of func(context.Context, *store.Store) (savingTarget, error), missing string) {
	if foreignOrigin(r) {
		http.Error(w, foreignForm, http.StatusForbidden)
		return
	}
	fields, err := formOf(r)
	if err != nil {
		http.Error(w, "Форма не прочитана: "+err.Error(), http.StatusBadRequest)
		return
	}
	var target savingTarget
	if err := p.reader.source.read(func(st *store.Store) (err error) {
		if target, err = of(r.Context(), st); err != nil {
			return err
		}
		target.db, target.data = st.Path(), filepath.Dir(st.Path())
		return nil
	}); err != nil {
		failed(w, err, missing)
		return
	}
	if !insideData(target.data, target.path) {
		http.Error(w, "Сохранение невозможно: "+target.path+" — "+outsideData+"; "+outsideDataStep+" "+
			target.data+".", http.StatusServiceUnavailable)
		return
	}
	savingLock.Lock()
	defer savingLock.Unlock()
	s := newSaving(target, fields)
	if s.read() != s.version {
		s.conflict(w)
		return
	}
	content, err := s.future()
	if err != nil {
		writeAnswer(w, http.StatusBadRequest, Refused{Cause: err.Error(), Project: target.project,
			Path: target.path, Values: s.form, Version: s.version})
		return
	}
	if err := s.check(content); err != nil {
		s.refused(w, err)
		return
	}
	if sameValue(content, s.file.content) {
		// Nothing changed: the file is not rewritten and the journal has no entry — the open
		// notices of the project are not replaced (record 006, section 5, point 7).
		saved(w, r, target.address)
		return
	}
	if err := s.replace(content); err != nil {
		if errors.Is(err, errChangedOnDisk) {
			s.read()
			s.conflict(w)
			return
		}
		http.Error(w, fmt.Sprintf(unwritable, err), http.StatusServiceUnavailable)
		return
	}
	if err := journalEntry(s.change(content)); err != nil {
		writeAnswer(w, http.StatusOK, Replaced{Message: fmt.Sprintf(replacedMessage, versionOf(content), err),
			Values: s.form, Version: s.version})
		return
	}
	saved(w, r, target.address)
}

// formOf reads the fields of the POST from the body: application/x-www-form-urlencoded — what the
// application of the panel sends (record 008, section 3, point 6) — or multipart/form-data — what
// curl -F sends, the checks of the stand (record 006, section 5, point 15). The parameters of the
// query string are not fields of the form.
func formOf(r *http.Request) (url.Values, error) {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		return r.PostForm, r.ParseMultipartForm(1 << 20)
	}
	return r.PostForm, r.ParseForm()
}

// foreignOrigin reports whether the POST came from another origin than the panel's (record 006,
// section 5, point 12; Б1): the Origin of a browser is compared with the scheme and the name of
// the host of the request — X-Forwarded-Proto and Host, as the entry passes them —, the port
// aside. A request without Origin is not from a browser — the checks of the stand — and passes.
func foreignOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	scheme := r.Header.Get("X-Forwarded-Proto")
	if scheme == "" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	}
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	u, err := url.Parse(origin)
	return err != nil || !strings.EqualFold(u.Scheme, scheme) || !strings.EqualFold(u.Hostname(), host)
}

// insideData reports whether the file at path lies inside the directory dir — the directory of
// the data, the only one the service web has for writing.
func insideData(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// writeAnswer answers the model as JSON with the code of the answer.
func writeAnswer(w http.ResponseWriter, code int, model any) {
	w.WriteHeader(code)
	writeJSON(w, model)
}

// saved answers that the saving succeeded: 303 to the page of the settings, without a body — the
// application reads the model anew (record 006, section 5, point 3). Unlike the 308 of the moved
// addresses, the 303 does not put the POST in the bookmarks of the browser.
func saved(w http.ResponseWriter, r *http.Request, page string) {
	w.Header().Set("Location", page)
	w.WriteHeader(http.StatusSeeOther)
}

// sameValue reports whether both texts are the same value of JSON — the spaces, the order of the
// keys of an object and the notation of a number do not matter —, or whether both name no value.
// The form is compared with the file by the value and not by the text (record 006, section 5,
// point 3): a text that is no JSON is never the same.
func sameValue(a, b []byte) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// ordered is an object of JSON whose keys keep their order: the file of the settings as the panel
// writes it (record 006, section 5, point 8; П6) — the keys stand as they stood in the file, and a
// new one comes after them, in the order of the code of policy, as the form is read. json.Marshal
// of a map would put them alphabetically.
type ordered []member

// member is one key of an ordered object with its value — the text of JSON.
type member struct {
	key   string
	value json.RawMessage
}

// MarshalJSON writes the object compactly and in order; the saving indents it as a whole.
func (o ordered) MarshalJSON() ([]byte, error) {
	var text bytes.Buffer
	text.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			text.WriteByte(',')
		}
		key, _ := json.Marshal(m.key)
		text.Write(key)
		text.WriteByte(':')
		text.Write(m.value)
	}
	text.WriteByte('}')
	return text.Bytes(), nil
}

// text is the object as the text of JSON, compact.
func (o ordered) text() json.RawMessage {
	text, _ := json.Marshal(o)
	return text
}

// get is the value under the key, and whether the object names it.
func (o ordered) get(key string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.key == key {
			return m.value, true
		}
	}
	return nil, false
}

// set puts the value under the key: in the place of the key when the object names it — a key
// named twice keeps one place and the last value, as json.Unmarshal of a map reads it —, after
// the other keys when it is new.
func (o *ordered) set(key string, value json.RawMessage) {
	kept := (*o)[:0]
	named := false
	for _, m := range *o {
		if m.key != key {
			kept = append(kept, m)
			continue
		}
		if named {
			continue
		}
		named = true
		kept = append(kept, member{key: key, value: value})
	}
	*o = kept
	if !named {
		*o = append(*o, member{key: key, value: value})
	}
}

// remove takes the key out of the object.
func (o *ordered) remove(key string) {
	kept := (*o)[:0]
	for _, m := range *o {
		if m.key != key {
			kept = append(kept, m)
		}
	}
	*o = kept
}

// put sets the key of the object — removes it when the value is nil. A key under a parent sets
// the flag of the parent: the parent keeps its place, or comes after the other keys when the file
// does not name it as an object; a parent left without flags leaves the file.
func (o *ordered) put(key string, value json.RawMessage) {
	name, flag, compound := strings.Cut(key, ".")
	if !compound {
		if value == nil {
			o.remove(name)
		} else {
			o.set(name, value)
		}
		return
	}
	raw, _ := o.get(name)
	parent, _ := parseOrdered(raw)
	if value == nil {
		parent.remove(flag)
	} else {
		parent.set(flag, value)
	}
	if len(parent) == 0 {
		o.remove(name)
		return
	}
	o.set(name, parent.text())
}

// parseOrdered reads the content as an object of JSON with its keys in order; content that is no
// object is the error.
func parseOrdered(content []byte) (ordered, error) {
	decoder := json.NewDecoder(bytes.NewReader(content))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("ожидается объект JSON")
	}
	var o ordered
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		o.set(fmt.Sprint(token), value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return o, nil
}

// parentsOf are the objects whose flags the rows name — human, agent and branches —, each once, in
// the order of the rows.
func parentsOf(rows []string) []string {
	var parents []string
	for _, row := range rows {
		if name, _, compound := strings.Cut(row, "."); compound && !slices.Contains(parents, name) {
			parents = append(parents, name)
		}
	}
	return parents
}

// marshal writes the object as the panel writes a file of the settings (record 006, section 5,
// point 8): an object with the indent of two spaces and the line break at the end, without the
// escaping of the characters of markup — the file is read by the program, not shown as a page.
func marshal(o ordered) ([]byte, error) {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(o); err != nil {
		return nil, err
	}
	return text.Bytes(), nil
}
