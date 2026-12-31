package policy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The checks of the content of a file of the settings before the panel writes it (record 006,
// section 5, point 4; П1, П15): the same code and the same texts as the readings of the files, over
// the content, with the path of the file the owner is about to replace.

// guarded is the manual policy with a check of an application bound to it next to the job of
// Actions: valid only while the effective app_checks is on.
var guarded = edit(`"name": "check"}]`, `"name": "check"}`+guard)

// TestCheckPolicyReadsTheContentAsThePolicyAtThePath covers the check of a policy by its content:
// a valid one passes; one that cannot be used is refused with the text Load gives for a file of
// that content at the path — the path of the policy, not of a temporary file —; a policy of another
// project is refused as LoadRegistered refuses it; a file of the defaults that cannot be read today
// is the error of the defaults, as it is for Load.
func TestCheckPolicyReadsTheContentAsThePolicyAtThePath(t *testing.T) {
	db := bare(t)
	path := filepath.Join(t.TempDir(), "tp.json")
	if err := CheckPolicy(db, path, "example/tp", []byte(manual)); err != nil {
		t.Errorf("CheckPolicy() действительной политики error = %v; want nil", err)
	}
	for _, tc := range []struct{ name, content, cause string }{
		{name: "unknown key", content: edit(`"repo"`, `"lable": "status:ready", "repo"`), cause: `неизвестный ключ "lable"`},
		{name: "merge method", content: edit(`"repo"`, `"merge_method": "squosh", "repo"`), cause: "ключ merge_method"},
		{name: "check of an application", content: guarded, cause: "ключ app_checks"},
	} {
		err := CheckPolicy(db, path, "example/tp", []byte(tc.content))
		if !errors.Is(err, ErrInvalid) || !strings.HasPrefix(err.Error(), "политика "+path+": "+ErrInvalid.Error()+": ") ||
			!strings.Contains(err.Error(), tc.cause) {
			t.Errorf("%s: CheckPolicy() = %v; want отказ текстом policy о %s, называющий %s", tc.name, err, tc.cause, path)
		}
		// Тот же текст, что Load даёт для файла с таким содержимым по этому пути.
		if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		_, byLoad := load(t, path)
		if err == nil || byLoad == nil || err.Error() != byLoad.Error() {
			t.Errorf("%s: CheckPolicy() = %v; want текст Load по тому же пути: %v", tc.name, err, byLoad)
		}
	}
	// Политика другого ТП — как отказывает LoadRegistered.
	other := strings.Replace(manual, `"example/tp"`, `"other/tp"`, 1)
	if err := CheckPolicy(db, path, "example/tp", []byte(other)); err == nil ||
		!strings.Contains(err.Error(), "относится к ТП other/tp, а в базе зарегистрирован example/tp") {
		t.Errorf("CheckPolicy() политики другого ТП = %v; want отказ, называющий оба проекта", err)
	}
	// Умолчания, которые нельзя прочитать сегодня, — ошибка умолчаний, как у Load.
	broken := withDefaults(t, `{"foo": 1}`)
	if err := CheckPolicy(broken, path, "example/tp", []byte(manual)); !errors.Is(err, ErrDefaultsInvalid) ||
		!strings.HasPrefix(err.Error(), "умолчания "+DefaultsPath(broken)+": ") {
		t.Errorf("CheckPolicy() при недействительных умолчаниях = %v; want ошибка умолчаний, называющая их файл", err)
	}
}

// TestCheckDefaultsKeepsEveryPolicyThatIsValidTodayValid covers the check of the file of the
// defaults by its content: the rules of the file refuse an unknown key with the text LoadDefaults
// gives; a policy that is valid with the file as it stands and would be invalid with the content is
// BreaksPolicy, naming the project, its policy and what Load gives for it; a policy that is invalid
// today blocks nothing — one with a fault of its own, even when the content adds a second cause to
// it, one whose file cannot be read, and every one when the file of the defaults as it stands cannot
// be read (П15).
func TestCheckDefaultsKeepsEveryPolicyThatIsValidTodayValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "defaults.json")
	if err := CheckDefaults(bare(t), path, []byte(`{"model": "zai/glm"}`), nil); err != nil {
		t.Errorf("CheckDefaults() действительных умолчаний error = %v; want nil", err)
	}
	// Правила файла — тот же текст, что LoadDefaults даёт для файла с таким содержимым.
	broken := withDefaults(t, `{"foo": 1}`)
	_, byLoad := LoadDefaults(broken)
	err := CheckDefaults(bare(t), path, []byte(`{"foo": 1}`), nil)
	if !errors.Is(err, ErrDefaultsInvalid) || byLoad == nil ||
		err.Error() != strings.Replace(byLoad.Error(), DefaultsPath(broken), path, 1) {
		t.Errorf("CheckDefaults() неизвестного ключа = %v; want текст LoadDefaults, называющий %s: %v", err, path, byLoad)
	}

	// Сегодня умолчания включают учёт проверок приложений, и политика с такой проверкой действительна.
	db := withDefaults(t, `{"app_checks": true, "model": "zai/glm"}`)
	tp := Registered{Name: "example/tp", Path: write(t, "tp.json", guarded)}
	if _, err := LoadRegistered(db, tp.Path, tp.Name); err != nil {
		t.Fatalf("LoadRegistered() с app_checks: true error = %v; want действительная политика", err)
	}
	var breaks *BreaksPolicy
	err = CheckDefaults(db, path, []byte(`{"app_checks": false}`), []Registered{tp})
	if !errors.As(err, &breaks) || breaks.Name != tp.Name || breaks.Path != tp.Path ||
		!strings.HasPrefix(breaks.Err.Error(), "политика "+tp.Path+": "+ErrInvalid.Error()+": ") ||
		!strings.Contains(breaks.Err.Error(), "ключ app_checks") || !strings.HasPrefix(err.Error(), "ТП example/tp: политика ") {
		t.Errorf("CheckDefaults() = %#v; want BreaksPolicy проекта example/tp с отказом policy о app_checks", err)
	}
	// Та же правка при включённом учёте проходит — и с другой политикой, действительной сегодня.
	if err := CheckDefaults(db, path, []byte(`{"app_checks": true, "model": "other/model"}`), []Registered{tp}); err != nil {
		t.Errorf("CheckDefaults() с app_checks: true error = %v; want nil", err)
	}

	// Политика, недействительная сегодня, сохранение не блокирует — даже когда правка добавляет ей
	// вторую причину; файл, который нельзя прочитать, — тоже (П15).
	invalid := Registered{Name: "invalid/tp", Path: write(t, "invalid.json", edit(`"repo"`, `"lable": "x", "repo"`))}
	withSecondCause := Registered{Name: "second/tp", Path: write(t, "second.json",
		strings.Replace(guarded, `"repo"`, `"lable": "x", "repo"`, 1))}
	vanished := Registered{Name: "gone/tp", Path: filepath.Join(t.TempDir(), "gone.json")}
	if err := CheckDefaults(db, path, []byte(`{"app_checks": false}`), []Registered{invalid, withSecondCause, vanished}); err != nil {
		t.Errorf("CheckDefaults() при недействительных сегодня политиках = %v; want nil — не блокируют (П15)", err)
	}
	if err := CheckDefaults(db, path, []byte(`{"app_checks": false}`), []Registered{invalid, tp}); !errors.As(err, &breaks) ||
		breaks.Name != tp.Name {
		t.Errorf("CheckDefaults() = %v; want блокирует только действительная сегодня политика %s", err, tp.Name)
	}
	// Недействительные сегодня умолчания делают каждую политику недействительной: правка не блокируется.
	if err := CheckDefaults(broken, DefaultsPath(broken), []byte(`{"app_checks": false}`), []Registered{tp}); err != nil {
		t.Errorf("CheckDefaults() при недействительных сегодня умолчаниях = %v; want nil — панель чинит файл", err)
	}
}
