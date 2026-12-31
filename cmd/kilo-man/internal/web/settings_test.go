package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The models of the settings (record 006, section 4, point 8 — the part about the model; the pages
// are drawn by the application, the record 008-5): the fixtures are the fixture of two projects with
// the file of the defaults of the installation next to the database and a file .env.

// defaultsText is the file of the defaults of the installation: the model, the pause and the flag
// human.pr — neither policy of the fixture names them, so both projects take them from here.
const defaultsText = `{
  "model": "zai/glm",
  "interval": "45s",
  "human": {"pr": false}
}`

// envText is the file .env of a stand: the variables of the display list with values, and the lines
// outside the list — the owner of the login, the directory of the secrets, the files of the keys
// and a line with a secret put there by chance —, a comment and an empty line.
const envText = `# Образцы после успешного CI.
KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator@sha256:aaa
KILO_MAN_EXECUTOR_IMAGE=kilo-man-executor@sha256:bbb
KILO_MAN_COORDINATOR_DATA=/opt/kilo-man/coordinator
KILO_MAN_EXECUTOR_DATA=/opt/kilo-man/executor
KILO_MAN_SECRETS_DIR=/opt/kilo-man/secrets
KILO_MAN_UID=1000
KILO_MAN_GID=1000
DOCKER_GID=104
KILO_MAN_WEB_HOST=kilo-man.example.ru
KILO_MAN_WEB_USER=owner
KILO_MAN_WEB_TLS_CERT=/opt/kilo-man/secrets/tls/kilo-man.crt
KILO_MAN_WEB_TLS_KEY=/opt/kilo-man/secrets/tls/kilo-man.key
KILO_MAN_WEB_LISTEN=127.0.0.1

KILO_MAN_WEB_PORT=9443
KILO_MAN_SLOTS=2
KILO_MAN_LEAD_PROJECT=example/tp
KILO_MAN_WEB_PASSWORD=secret-line
`

// envSecrets are the lines of envText outside the display list and the trap line: none of them
// reaches the browser (record 006, sections 4.3 and 4.7).
var envSecrets = []string{"KILO_MAN_WEB_USER", "/opt/kilo-man/secrets", "kilo-man.crt", "kilo-man.key",
	"KILO_MAN_WEB_PASSWORD", "secret-line"}

// invalidPolicyText is the policy of example/tp that cannot be used as it is written: an unknown
// key — the keys of the storage of the export of the sessions that M2-31 adds to the code later
// (record 006, section 9, point 3). brokenPolicyText is the same for MinistrBob/kilo-man.
const invalidPolicyText = `{
  "repo": "example/tp",
  "branches": {"working": "develop", "release": "main"},
  "checks": [{"source": "github-actions", "name": "ci"}],
  "paths": ["cmd/"],
  "reviewer": "reviewer-login",
  "session_export": true
}`

const brokenPolicyText = `{
  "repo": "MinistrBob/kilo-man",
  "session_export": true
}`

// writeFile writes the content to the file at path, making its directory when it is not there.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatalf("каталог %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("файл %s: %v", path, err)
	}
}

// sha256Of is the version of a file of the settings — the SHA-256 of its bytes — for the tests to
// compare with what the panel names.
func sha256Of(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// settingsFixture is projectsFixture with the file of the defaults of the installation next to the
// database (defaultsText) and a file .env (envText) in a directory of its own: the handler reads
// the block «Окружение стенда» from that file, as the service web reads the one Compose mounts it.
// It returns the handler, the path of the database and the path of the file .env.
func settingsFixture(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	_, path := projectsFixture(t)
	writeFile(t, policy.DefaultsPath(path), defaultsText)
	env := filepath.Join(t.TempDir(), "env")
	writeFile(t, env, envText)
	return panelWithEnv(t, path, env), path, env
}

// panelWithEnv is panelOver with the block «Окружение стенда» read from the file at env.
func panelWithEnv(t *testing.T, path, env string) http.Handler {
	t.Helper()
	reader := readerOf(path)
	reader.env = env
	return handlerOver(t, reader)
}

// brokenPolicyFixture is projectsFixture with the policy of MinistrBob/kilo-man replaced by a file
// that is invalid: the tree marks that project alone, and the settings of the project show the
// cause by the text of policy.
func brokenPolicyFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	_, path := projectsFixture(t)
	writeFile(t, policyPathOf(path, "km.json"), brokenPolicyText)
	return panelOver(t, path), path
}

// settingsRows are the keys of the settings of the application by their dotted name in the order
// of the code of policy — the rows of the page of the settings of the program —, and policyRows
// the rows of the page of a project: the keys of the project follow (record 006, section 4, point 2).
var (
	settingsRows = []string{"agent.automation", "agent.branch_autoupdate", "app_checks",
		"human.spec", "human.change", "human.plan", "human.pr", "human.close_issue", "human.exception",
		"human.milestone", "human.release", "human.protected", "human.production", "human.cleanup",
		"interval", "label", "merge_method", "model", "worktrees"}
	policyRows = append(slices.Clone(settingsRows), "admins", "automation", "branches.working",
		"branches.release", "checks", "gates", "initiators", "owner", "paths", "repo", "reviewer", "spec")
)

// policyRow returns the row of the key in the model of a project; the test fails when there is none.
func policyRow(t *testing.T, model ProjectSettings, key string) PolicyKey {
	t.Helper()
	for _, row := range model.Keys {
		if row.Name == key {
			return row
		}
	}
	t.Fatalf("в модели нет ключа %s: %q", key, policyKeyNames(model.Keys))
	return PolicyKey{}
}

// defaultsRow returns the row of the key in the model of the settings of the program.
func defaultsRow(t *testing.T, model DefaultsSettings, key string) DefaultsKey {
	t.Helper()
	for _, row := range model.Keys {
		if row.Name == key {
			return row
		}
	}
	t.Fatalf("в модели нет ключа %s: %q", key, defaultsKeyNames(model.Keys))
	return DefaultsKey{}
}

// policyKeyNames and defaultsKeyNames are the names of the rows, in their order.
func policyKeyNames(rows []PolicyKey) []string {
	var names []string
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

func defaultsKeyNames(rows []DefaultsKey) []string {
	var names []string
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

// unreadNames are the names of the unread keys, in their order.
func unreadNames(keys []UnreadKey) []string {
	var names []string
	for _, key := range keys {
		names = append(names, key.Name)
	}
	return names
}

// settingsModel performs GET on the address and decodes the model into into.
func settingsModel(t *testing.T, handler http.Handler, address string, into any) string {
	t.Helper()
	got := get(handler, address, owner, password)
	if err := json.Unmarshal(got.Body.Bytes(), into); err != nil || got.Code != http.StatusOK ||
		got.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("GET %s = %d, %q, %s; want 200 application/json с моделью: %v", address, got.Code,
			got.Header().Get("Content-Type"), got.Body.String(), err)
	}
	return got.Body.String()
}

// TestTheSettingsModelsAreJSONBehindTheCredentials covers the addresses of the models of the
// settings (record 006, section 4; record 008, section 3, point 8): behind the credentials both
// answer 200 application/json with the headers of the pages and the names of the fields of Go;
// without the credentials — and with wrong ones — 401 with the request of the login; a project that
// is not registered is 404 with its text, as the model of its tasks is, and the project is looked up
// ignoring the case. The pages of the settings (record 008-5) answer the embedded document behind
// the credentials — the application draws them by these models —, and 401 without the credentials;
// the page of a project that is not registered is 404 by its text, as its model. A storage that
// cannot be opened is 503 with the cause, as at every model — at the page too: the document is not
// served —; the database is the same after the answers — the panel opens it for reading only —,
// and no secret reaches the owner.
func TestTheSettingsModelsAreJSONBehindTheCredentials(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("база до запроса: %v", err)
	}
	for _, tc := range []struct{ address, into, field string }{
		{address: tpSettings, into: "настроек проекта", field: `"Project":"example/tp","RepoID":"R","Path":"`},
		{address: "/settings.json", into: "настроек программы", field: `"Broken":false,"Keys":[`},
	} {
		got := get(handler, tc.address, owner, password)
		if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
			got.Header().Get("Cache-Control") != "no-store" || !strings.Contains(got.Body.String(), tc.field) {
			t.Errorf("GET %s = %d, %q, %s; want 200 application/json с моделью %s и полями Go", tc.address, got.Code,
				got.Header().Get("Content-Type"), got.Body.String(), tc.into)
		}
		// Журнала ещё нет: модель показывает пустой список записей и признак того, что панель файл
		// ещё не записывала (запись 006, раздел 5, пункт 11).
		if !strings.Contains(got.Body.String(), `"Changes":[],"ChangedOutside":true`) {
			t.Errorf("GET %s не несёт пустой журнал с признаком внешнего изменения:\n%s", tc.address, got.Body.String())
		}
		assertNoSecrets(t, got.Body.String())
		for _, secret := range envSecrets {
			if strings.Contains(got.Body.String(), secret) {
				t.Errorf("GET %s несёт %q — строку вне списка показа", tc.address, secret)
			}
		}
		if strings.Contains(got.Body.String(), "/var/log/kilo-man") {
			t.Errorf("GET %s называет путь к журналам агентов", tc.address)
		}
		anonymous := get(handler, tc.address)
		if anonymous.Code != http.StatusUnauthorized ||
			!strings.Contains(anonymous.Header().Get("WWW-Authenticate"), `Basic realm="kilo-man"`) {
			t.Errorf("GET %s без входа = %d, %q; want 401 с запросом входа", tc.address, anonymous.Code, anonymous.Body.String())
		}
		if wrong := get(handler, tc.address, owner, "wrong"); wrong.Code != http.StatusUnauthorized {
			t.Errorf("GET %s с неверным паролем = %d; want 401", tc.address, wrong.Code)
		}
	}
	// Имя проекта в адресе — без учёта регистра, как у модели задач.
	other := get(handler, "/projects/EXAMPLE/TP/settings.json", owner, password).Body.String()
	if plain := get(handler, tpSettings, owner, password).Body.String(); other != plain {
		t.Errorf("GET /projects/EXAMPLE/TP/settings.json = %s; want модель проекта example/tp, как у %s", other, tpSettings)
	}
	// Незарегистрированный проект — 404 своим текстом, как у модели задач; страница — тем же текстом.
	assertText(t, get(handler, "/projects/example/unknown/settings.json", owner, password), http.StatusNotFound, "Проект не зарегистрирован")
	assertText(t, get(handler, "/projects/example/unknown/settings", owner, password), http.StatusNotFound, "Проект не зарегистрирован")
	// Страницы настроек за входом — встроенный документ без данных страниц (запись 008-5): то же
	// тело, что у списка и карточки, ни значения ключей, ни строки окружения в нём нет. Секреты
	// проверяет assertNoDataOfPages по документу; assertNoSecrets ищет и «<script» — бандл его несёт.
	for _, address := range []string{tpPage, settingsAddress, "/projects/EXAMPLE/TP/settings"} {
		page := get(handler, address, owner, password)
		assertDocument(t, page)
		assertNoDataOfPages(t, page.Body.String())
		if got := get(handler, address); got.Code != http.StatusUnauthorized {
			t.Errorf("GET %s без входа = %d; want 401", address, got.Code)
		}
	}
	if got := get(handler, "/projects/example/unknown/settings.json"); got.Code != http.StatusUnauthorized {
		t.Errorf("GET /projects/example/unknown/settings.json без входа = %d; want 401", got.Code)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("база после ответов изменилась: %v", err)
	}

	// Базы нет: 503 с причиной и следующим шагом — текстом, без документа; страница — тем же.
	absent := panelOver(t, filepath.Join(t.TempDir(), "later", "km.sqlite"))
	for _, address := range []string{tpSettings, "/settings.json", tpPage, settingsAddress} {
		if got := get(absent, address, owner, password); got.Code != http.StatusServiceUnavailable ||
			!strings.Contains(got.Body.String(), "База недоступна") || !strings.Contains(got.Body.String(), "запустите его") ||
			strings.Contains(got.Body.String(), "<!DOCTYPE") {
			t.Errorf("GET %s без базы = %d, %q; want 503 с причиной", address, got.Code, got.Body.String())
		}
	}
}

// TestProjectSettingsCarriesThePolicyByTheCodeOfPolicy covers the model of the settings of a
// project whose policy is valid (record 006, section 4, points 1, 2 and 4): the name and the
// repository of the project, the path of the policy and its version — the SHA-256 of the bytes of
// the file —, the state; every key of the code of policy by its dotted name in the order of the
// code, with its value in the file as the text of JSON or «не задано»; for the settings of the
// application the effective value with its source — the policy, the defaults or the program —; the
// keys for reading only with their reason and the editable keys without one; the mark of the action
// of every key — the next round of the service, for the table of the startup keys is empty.
func TestProjectSettingsCarriesThePolicyByTheCodeOfPolicy(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	var model ProjectSettings
	body := settingsModel(t, handler, tpSettings, &model)
	policyPath := policyPathOf(path, "tp.json")
	if model.Project != tpName || model.RepoID != "R" || model.Path != policyPath ||
		model.Version != sha256Of(policyText) || model.State != validPolicy || !model.Valid ||
		model.BecauseOfDefaults || model.Broken || len(model.Unread) != 0 {
		t.Errorf("модель = %+v; want проект example/tp с путём и версией политики, действительной", model)
	}
	if names := policyKeyNames(model.Keys); !reflect.DeepEqual(names, policyRows) {
		t.Fatalf("ключи = %q; want %q", names, policyRows)
	}
	// Каждый ключ кода policy назван строкой — новый ключ кода попадает на страницу (П2).
	for _, key := range policy.Keys() {
		if !slices.Contains(policyRows, key) && !slices.ContainsFunc(policyRows, func(row string) bool { return strings.HasPrefix(row, key+".") }) {
			t.Errorf("ключ кода %q не назван ни одной строкой", key)
		}
	}
	for _, row := range model.Keys {
		if row.Editable != (row.ReadOnly == "") || row.Action != actsNextRound {
			t.Errorf("ключ %s: Editable = %v, ReadOnly = %q, Action = %q; want редактируемый без причины либо только чтение с причиной, и пометка раунда",
				row.Name, row.Editable, row.ReadOnly, row.Action)
		}
	}
	for _, tc := range []struct {
		key      string
		inFile   string
		readOnly string
	}{
		{key: "repo", inFile: `"example/tp"`, readOnly: "идентификатор ТП"},
		{key: "spec", inFile: notSet, readOnly: "принятая редакция"},
		{key: "gates", inFile: notSet, readOnly: "гейт"},
		{key: "human.protected", inFile: notSet, readOnly: "гейт"},
		{key: "human.cleanup", inFile: notSet, readOnly: "решение КМ по флагу не реализовано"},
		{key: "automation", inFile: notSet, readOnly: "единственное допустимое значение"},
		{key: "human.pr", inFile: notSet},
		{key: "human.exception", inFile: notSet},
		{key: "human.close_issue", inFile: notSet},
		{key: "agent.automation", inFile: notSet},
		{key: "agent.branch_autoupdate", inFile: notSet},
		{key: "app_checks", inFile: notSet},
		{key: "label", inFile: notSet},
		{key: "merge_method", inFile: notSet},
		{key: "interval", inFile: notSet},
		{key: "model", inFile: notSet},
		{key: "worktrees", inFile: notSet},
		{key: "admins", inFile: notSet},
		{key: "branches.working", inFile: `"develop"`},
		{key: "branches.release", inFile: `"main"`},
		{key: "checks", inFile: `[{"source": "github-actions", "name": "ci"}]`},
		{key: "paths", inFile: `["cmd/"]`},
		{key: "reviewer", inFile: `"reviewer-login"`},
		{key: "initiators", inFile: notSet},
		{key: "owner", inFile: notSet},
	} {
		row := policyRow(t, model, tc.key)
		if row.InFile != tc.inFile || row.Editable != (tc.readOnly == "") || !strings.HasPrefix(row.ReadOnly, tc.readOnly) {
			t.Errorf("ключ %s = %+v; want значение в файле %s, редактируемый %v, причина %q", tc.key, row, tc.inFile, tc.readOnly == "", tc.readOnly)
		}
	}
	// Действующие значения с источником — у настроек приложения; у ключей проекта их нет.
	for _, tc := range []struct {
		key    string
		value  any
		source policy.Source
	}{
		{key: "label", value: policy.DefaultLabel, source: policy.SourceBuiltIn},
		{key: "merge_method", value: policy.DefaultMergeMethod, source: policy.SourceBuiltIn},
		{key: "interval", value: "45s", source: policy.SourceDefaults},
		{key: "model", value: "zai/glm", source: policy.SourceDefaults},
		{key: "human.pr", value: false, source: policy.SourceDefaults},
		{key: "human.cleanup", value: true, source: policy.SourceBuiltIn},
		{key: "human.protected", value: true, source: policy.SourceBuiltIn},
		{key: "agent.automation", value: false, source: policy.SourceBuiltIn},
		{key: "agent.branch_autoupdate", value: false, source: policy.SourceBuiltIn},
		{key: "app_checks", value: false, source: policy.SourceBuiltIn},
		{key: "worktrees", value: policy.DefaultWorktrees, source: policy.SourceBuiltIn},
	} {
		row := policyRow(t, model, tc.key)
		if row.Effective == nil || row.Effective.Value != tc.value || row.Effective.Source != tc.source {
			t.Errorf("действующее значение %s = %+v; want %v из %s", tc.key, row.Effective, tc.value, tc.source)
		}
	}
	for _, key := range policyRows[len(settingsRows):] {
		if row := policyRow(t, model, key); row.Effective != nil {
			t.Errorf("ключ проекта %s несёт действующее значение %+v; want nil", key, row.Effective)
		}
	}
	// Источник — словами policy: policy, defaults или built-in.
	for _, want := range []string{`"Effective":{"Value":"zai/glm","Source":"defaults"}`, `"Source":"built-in"`, `"Unread":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET %s не несёт %s:\n%s", tpSettings, want, body)
		}
	}
	if strings.Contains(body, `"Source":"policy"`) {
		t.Errorf("GET %s называет источник policy у ключа, которого политика не задаёт:\n%s", tpSettings, body)
	}
}

// TestProjectSettingsOfAPolicyThatNamesASettingCarriesThePolicyAsTheSource covers the source of
// the effective value: a setting the policy of the project names comes from the policy, whatever the
// defaults say.
func TestProjectSettingsOfAPolicyThatNamesASettingCarriesThePolicyAsTheSource(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	writeFile(t, policyPathOf(path, "tp.json"), strings.Replace(policyText, `"reviewer": "reviewer-login"`,
		`"reviewer": "reviewer-login",`+"\n  "+`"interval": "1m0s",`+"\n  "+`"human": {"pr": true}`, 1))
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	for _, tc := range []struct {
		key    string
		value  any
		inFile string
		source policy.Source
	}{
		{key: "interval", value: "1m0s", inFile: `"1m0s"`, source: policy.SourcePolicy},
		{key: "human.pr", value: true, inFile: `true`, source: policy.SourcePolicy},
		// Флаг, которого нет ни в политике, ни в умолчаниях, — вшитое значение.
		{key: "human.close_issue", value: true, inFile: notSet, source: policy.SourceBuiltIn},
		{key: "model", value: "zai/glm", inFile: notSet, source: policy.SourceDefaults},
	} {
		row := policyRow(t, model, tc.key)
		if row.InFile != tc.inFile || row.Effective == nil || row.Effective.Value != tc.value || row.Effective.Source != tc.source {
			t.Errorf("ключ %s = %+v; want значение в файле %s и действующее %v из %s", tc.key, row, tc.inFile, tc.value, tc.source)
		}
	}
}

// TestProjectSettingsOfAnInvalidPolicyShowsTheCauseAndTheValuesRead covers a policy that is parsed
// but cannot be used as it is written (record 006, section 4, point 5; Б9): the model is not closed
// — the state is the cause by the text of policy, the values that could be read are in their place,
// there are no effective values and no unread key, and the version is the one of the bytes.
func TestProjectSettingsOfAnInvalidPolicyShowsTheCauseAndTheValuesRead(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	writeFile(t, policyPathOf(path, "tp.json"), invalidPolicyText)
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	if model.State == "" || !strings.HasPrefix(model.State, "политика "+policyPathOf(path, "tp.json")+": "+policy.ErrInvalid.Error()) ||
		!strings.Contains(model.State, `неизвестный ключ "session_export"`) || model.Valid || model.BecauseOfDefaults || model.Broken {
		t.Errorf("состояние = %q, Valid = %v, BecauseOfDefaults = %v, Broken = %v; want причина текстом policy об неизвестном ключе",
			model.State, model.Valid, model.BecauseOfDefaults, model.Broken)
	}
	if model.Version != sha256Of(invalidPolicyText) || model.Path != policyPathOf(path, "tp.json") {
		t.Errorf("путь = %q, версия = %q; want путь регистрации и версия байтов файла", model.Path, model.Version)
	}
	if row := policyRow(t, model, "repo"); row.InFile != `"example/tp"` || row.Effective != nil {
		t.Errorf("ключ repo = %+v; want прочитанное значение в файле без действующего", row)
	}
	if row := policyRow(t, model, "label"); row.InFile != notSet || row.Effective != nil {
		t.Errorf("ключ label = %+v; want «не задано» без действующего значения", row)
	}
	if len(model.Unread) != 0 || !slices.Equal(policyKeyNames(model.Keys), policyRows) {
		t.Errorf("не прочитанные ключи = %q, строки = %q; want ни одного и вся строка кода", unreadNames(model.Unread), policyKeyNames(model.Keys))
	}
}

// TestProjectSettingsOfAPolicyInvalidByTheDefaultsNamesTheDefaultsFile covers the cause of a policy
// that is invalid because of the file of the defaults of the installation (record 006, section 4,
// point 1): the cause names that file and BecauseOfDefaults is set — the page links to the settings
// of the program; a project is still shown by the tree, marked.
func TestProjectSettingsOfAPolicyInvalidByTheDefaultsNamesTheDefaultsFile(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	writeFile(t, policy.DefaultsPath(path), `{"model": "zai/glm", "foo": 1}`)
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	if !strings.HasPrefix(model.State, "умолчания "+policy.DefaultsPath(path)+": "+policy.ErrDefaultsInvalid.Error()) ||
		!strings.Contains(model.State, `неизвестный ключ "foo"`) || model.Valid || !model.BecauseOfDefaults || model.Broken {
		t.Errorf("состояние = %q, Valid = %v, BecauseOfDefaults = %v, Broken = %v; want причина текстом policy, называющая файл умолчаний",
			model.State, model.Valid, model.BecauseOfDefaults, model.Broken)
	}
	if row := policyRow(t, model, "repo"); row.InFile != `"example/tp"` || row.Effective != nil {
		t.Errorf("ключ repo = %+v; want прочитанное значение в файле без действующего", row)
	}
	tree := get(handler, "/api/tree.json", owner, password)
	if !strings.Contains(tree.Body.String(), `{"Name":"MinistrBob/kilo-man","RepoID":"R2","Tasks":1,"PolicyInvalid":true}`) ||
		!strings.Contains(tree.Body.String(), `{"Name":"example/tp","RepoID":"R","Tasks":5,"PolicyInvalid":true}`) {
		t.Errorf("GET /api/tree.json = %s; want оба проекта помечены — умолчания недействительны", tree.Body.String())
	}
}

// TestProjectSettingsOfAPolicyOfAnotherProjectShowsTheCause covers the policy that names another
// repository than the one registered under the name: LoadRegistered refuses it, and the cause says
// so; the tree marks the project.
func TestProjectSettingsOfAPolicyOfAnotherProjectShowsTheCause(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	writeFile(t, policyPathOf(path, "tp.json"), strings.Replace(policyText, `"example/tp"`, `"other/tp"`, 1))
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	if !strings.Contains(model.State, "относится к ТП other/tp, а в базе зарегистрирован example/tp") || model.Valid ||
		model.BecauseOfDefaults || model.Broken {
		t.Errorf("состояние = %q, Valid = %v; want причина о политике другого ТП", model.State, model.Valid)
	}
	tree := get(handler, "/api/tree.json", owner, password)
	if !strings.Contains(tree.Body.String(), `{"Name":"example/tp","RepoID":"R","Tasks":5,"PolicyInvalid":true}`) {
		t.Errorf("GET /api/tree.json = %s; want example/tp помечен", tree.Body.String())
	}
}

// TestProjectSettingsListsTheKeysThatCouldNotBeRead covers a file where the parent of a compound key
// is not an object (record 006, section 4, points 5 and 8; Б9): the policy is invalid with the cause
// of policy, the keys under the parent are listed as unread — with the warning that a saving deletes
// them —, their values are empty, and the other keys are in their place.
func TestProjectSettingsListsTheKeysThatCouldNotBeRead(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	writeFile(t, policyPathOf(path, "tp.json"), strings.Replace(policyText, `"reviewer": "reviewer-login"`,
		`"reviewer": "reviewer-login",`+"\n  "+`"agent": "on",`+"\n  "+`"human": {"pr": true}`, 1))
	var model ProjectSettings
	settingsModel(t, handler, tpSettings, &model)
	if !strings.Contains(model.State, "ключ agent: ожидается объект, а в файле строка") || model.Valid || model.Broken {
		t.Errorf("состояние = %q, Valid = %v, Broken = %v; want причина текстом policy о ключе agent", model.State, model.Valid, model.Broken)
	}
	if got := unreadNames(model.Unread); !reflect.DeepEqual(got, []string{"agent.automation", "agent.branch_autoupdate"}) {
		t.Errorf("не прочитанные ключи = %q; want agent.automation, agent.branch_autoupdate", got)
	}
	for _, key := range model.Unread {
		if key.Warning != willBeDeleted {
			t.Errorf("не прочитанный ключ %s с признаком %q; want %q", key.Name, key.Warning, willBeDeleted)
		}
	}
	for _, key := range []string{"agent.automation", "agent.branch_autoupdate"} {
		if row := policyRow(t, model, key); row.InFile != "" || row.Effective != nil {
			t.Errorf("ключ %s = %+v; want пустое значение в файле без действующего", key, row)
		}
	}
	if row := policyRow(t, model, "human.pr"); row.InFile != `true` {
		t.Errorf("ключ human.pr = %+v; want прочитанное значение true", row)
	}
	if row := policyRow(t, model, "repo"); row.InFile != `"example/tp"` {
		t.Errorf("ключ repo = %+v; want прочитанное значение", row)
	}
	// Тот же файл в умолчаниях: не прочитанные флаги human перечислены по именам.
	writeFile(t, policy.DefaultsPath(path), `{"model": "zai/glm", "human": "yes"}`)
	var defaults DefaultsSettings
	settingsModel(t, handler, "/settings.json", &defaults)
	want := []string{"human.spec", "human.change", "human.plan", "human.pr", "human.close_issue", "human.exception",
		"human.milestone", "human.release", "human.protected", "human.production", "human.cleanup"}
	if got := unreadNames(defaults.Unread); !reflect.DeepEqual(got, want) {
		t.Errorf("не прочитанные ключи умолчаний = %q; want %q", got, want)
	}
	if !strings.Contains(defaults.State, "ключ human: ожидается объект, а в файле строка") || defaults.Valid || defaults.Broken {
		t.Errorf("состояние умолчаний = %q, Valid = %v, Broken = %v; want причина текстом policy, не повреждён", defaults.State, defaults.Valid, defaults.Broken)
	}
	if row := defaultsRow(t, defaults, "model"); row.InFile != `"zai/glm"` || row.BuiltIn != noBuiltIn {
		t.Errorf("ключ model = %+v; want прочитанное значение и «вшитого значения нет»", row)
	}
}

// TestProjectSettingsOfABrokenOrMissingPolicySaysTheFileIsBroken covers a file of the policy from
// which not one key can be read (record 006, section 4, point 5; Б9): a file that is not an object
// of JSON, and a file that is not there. The model is not closed: the path stays, the version is
// the one of the bytes — empty when there are none —, the state is the cause by the text of policy,
// every key is listed as unread with an empty value, and Broken says the file is damaged: the panel
// cannot mend the policy, it has to be corrected on the host.
func TestProjectSettingsOfABrokenOrMissingPolicySaysTheFileIsBroken(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	policyPath := policyPathOf(path, "tp.json")
	writeFile(t, policyPath, "[1, 2]\n")
	var broken ProjectSettings
	settingsModel(t, handler, tpSettings, &broken)
	if !broken.Broken || broken.Valid || broken.Version != sha256Of("[1, 2]\n") || broken.Path != policyPath ||
		!strings.Contains(broken.State, "ожидается объект с ключами настроек, получено массив") {
		t.Errorf("модель = %+v; want файл повреждён — не объект JSON — с версией его байтов и причиной policy", broken)
	}
	if got := unreadNames(broken.Unread); !slices.Equal(got, policyRows) {
		t.Errorf("не прочитанные ключи = %q; want вся строка кода %q", got, policyRows)
	}
	for _, row := range broken.Keys {
		if row.InFile != "" || row.Effective != nil {
			t.Errorf("ключ %s = %+v; want пустое значение без действующего", row.Name, row)
		}
	}
	if row := policyRow(t, broken, "repo"); row.Editable || row.ReadOnly == "" {
		t.Errorf("ключ repo = %+v; want только чтение с причиной и у повреждённого файла", row)
	}

	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	var missing ProjectSettings
	settingsModel(t, handler, tpSettings, &missing)
	if !missing.Broken || missing.Valid || missing.Version != "" || missing.Path != policyPath ||
		!strings.HasPrefix(missing.State, "политика "+policyPath+": "+policy.ErrUnavailable.Error()) ||
		!slices.Equal(unreadNames(missing.Unread), policyRows) {
		t.Errorf("модель = %+v; want файл повреждён — файла нет — с путём, без версии и с причиной недоступности", missing)
	}
	tree := get(handler, "/api/tree.json", owner, password)
	if !strings.Contains(tree.Body.String(), `{"Name":"example/tp","RepoID":"R","Tasks":5,"PolicyInvalid":true}`) ||
		!strings.Contains(tree.Body.String(), `{"Name":"MinistrBob/kilo-man","RepoID":"R2","Tasks":1,"PolicyInvalid":false}`) {
		t.Errorf("GET /api/tree.json = %s; want example/tp помечен, MinistrBob/kilo-man нет", tree.Body.String())
	}
}

// TestAKeyOfTheCodeOutsideTheTableIsReadOnlyWithTheReason covers the decision П2: a key of the code
// of policy that stands in no table of the editable keys is shown for reading only with the reason
// «ключ не отнесён к редактируемым» — until the task that added it puts it into the table; and every
// key of the code today is in a table.
func TestAKeyOfTheCodeOutsideTheTableIsReadOnlyWithTheReason(t *testing.T) {
	if editable, reason := access("session_export"); editable || reason != unassignedKey {
		t.Errorf("access(session_export) = %v, %q; read-only с причиной %q", editable, reason, unassignedKey)
	}
	for _, key := range policyRows {
		if editable, reason := access(key); editable == (reason != "") {
			t.Errorf("access(%s) = %v, %q; want либо редактируемый без причины, либо только чтение с причиной", key, editable, reason)
		}
	}
	if editable, reason := access("human.foo"); editable || reason != unassignedKey {
		t.Errorf("access(human.foo) = %v, %q; want read-only с причиной %q", editable, reason, unassignedKey)
	}
}

// TestTheMarkOfActionFollowsTheTableOfTheStartupKeys covers the marks of the action (record 006,
// section 4, point 4): a key of the table of the startup keys carries the mark of the restart of
// the service leader, every other key — the mark of the next round. The table is empty since M2-17
// (PR #187) — the service reads every key anew before a round —; the task that changes the
// distribution edits it, and this test with it.
func TestTheMarkOfActionFollowsTheTableOfTheStartupKeys(t *testing.T) {
	if len(startupKeys) != 0 {
		t.Errorf("таблица стартовых ключей = %q; want пустая — служба читает каждый ключ перед раундом (dispatch/service.go, ServiceConfig)", startupKeys)
	}
	saved := startupKeys
	startupKeys = []string{"model", "human.pr"}
	defer func() { startupKeys = saved }()
	for _, tc := range []struct {
		key  string
		want string
	}{
		{key: "model", want: needsRestart},
		{key: "human.pr", want: needsRestart},
		{key: "human.plan", want: actsNextRound},
		{key: "label", want: actsNextRound},
		{key: "repo", want: actsNextRound},
		{key: "checks", want: actsNextRound},
	} {
		if got := actionOf(tc.key); got != tc.want {
			t.Errorf("actionOf(%s) = %q; want %q", tc.key, got, tc.want)
		}
	}
	// Строка модели несёт ту же пометку.
	_, path, _ := settingsFixture(t)
	model := policySettings(path, storeProject(t, path, tpName))
	if row := policyRow(t, model, "model"); row.Action != needsRestart {
		t.Errorf("пометка действия model = %q; want %q", row.Action, needsRestart)
	}
	if row := policyRow(t, model, "label"); row.Action != actsNextRound {
		t.Errorf("пометка действия label = %q; want %q", row.Action, actsNextRound)
	}
	defaults := defaultsSettings(path, nil, filepath.Join(t.TempDir(), "absent"))
	if row := defaultsRow(t, defaults, "model"); row.Action != needsRestart {
		t.Errorf("пометка действия model умолчаний = %q; want %q", row.Action, needsRestart)
	}
}

// storeProject returns the registration of the project by name, as the store gives it.
func storeProject(t *testing.T, db, name string) store.Project {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	defer st.Close()
	project, err := st.ProjectByName(context.Background(), name)
	if err != nil {
		t.Fatalf("ProjectByName(%s) error = %v", name, err)
	}
	return project
}

// TestDefaultsSettingsCarriesTheFileByTheCodeOfPolicy covers the model of the settings of the
// program (record 006, section 4, point 3): the path and the version of defaults.json and the state
// of the file; every key of the settings of the application by its dotted name in the order of the
// code — the value in the file or «не задано», the value built into the program («вшитого значения
// нет» at model), the projects that take the key from the defaults, the access by the table and the
// mark of the action —; and the block «Окружение стенда» — line by line, only the variables of the
// display list and in their order, with the text of the line, the mark of the operator and the note
// of the variables KILO_MAN_LEAD_* (В6, Б4, П3, П17). No line outside the list reaches the owner.
func TestDefaultsSettingsCarriesTheFileByTheCodeOfPolicy(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	// Политика MinistrBob/kilo-man задаёт свою паузу: паузу из умолчаний берёт один example/tp.
	kmPolicy := strings.Replace(policyText, `"example/tp"`, `"`+kmName+`"`, 1)
	writeFile(t, policyPathOf(path, "km.json"), strings.Replace(kmPolicy, `"reviewer": "reviewer-login"`,
		`"reviewer": "reviewer-login",`+"\n  "+`"interval": "1m0s"`, 1))
	var model DefaultsSettings
	body := settingsModel(t, handler, "/settings.json", &model)
	if model.Path != policy.DefaultsPath(path) || model.Version != sha256Of(defaultsText) ||
		model.State != validDefaults || !model.Valid || model.Absent || model.Broken || len(model.Unread) != 0 {
		t.Errorf("модель = %+v; want путь и версия defaults.json, файл действителен", model)
	}
	if names := defaultsKeyNames(model.Keys); !reflect.DeepEqual(names, settingsRows) {
		t.Fatalf("ключи = %q; want %q", names, settingsRows)
	}
	for _, row := range model.Keys {
		if row.Editable != (row.ReadOnly == "") || row.Action != actsNextRound || row.Projects == nil {
			t.Errorf("ключ %s: Editable = %v, ReadOnly = %q, Action = %q, Projects = %v; want редактируемый без причины либо только чтение с причиной, пометка раунда и список проектов",
				row.Name, row.Editable, row.ReadOnly, row.Action, row.Projects)
		}
	}
	for _, tc := range []struct {
		key      string
		inFile   string
		builtIn  any
		projects []string
		readOnly string
	}{
		{key: "model", inFile: `"zai/glm"`, builtIn: noBuiltIn, projects: []string{kmName, tpName}},
		{key: "interval", inFile: `"45s"`, builtIn: "30s", projects: []string{tpName}},
		{key: "human.pr", inFile: `false`, builtIn: true, projects: []string{kmName, tpName}},
		{key: "label", inFile: notSet, builtIn: policy.DefaultLabel, projects: []string{}},
		{key: "merge_method", inFile: notSet, builtIn: policy.DefaultMergeMethod, projects: []string{}},
		{key: "worktrees", inFile: notSet, builtIn: policy.DefaultWorktrees, projects: []string{}},
		{key: "app_checks", inFile: notSet, builtIn: false, projects: []string{}},
		{key: "agent.automation", inFile: notSet, builtIn: false, projects: []string{}},
		{key: "agent.branch_autoupdate", inFile: notSet, builtIn: false, projects: []string{}},
		{key: "human.close_issue", inFile: notSet, builtIn: true, projects: []string{}},
		{key: "human.exception", inFile: notSet, builtIn: true, projects: []string{}},
		{key: "human.spec", inFile: notSet, builtIn: true, readOnly: "решение КМ по флагу не реализовано"},
		{key: "human.protected", inFile: notSet, builtIn: true, readOnly: "гейт"},
	} {
		row := defaultsRow(t, model, tc.key)
		if row.InFile != tc.inFile || row.BuiltIn != tc.builtIn || !slices.Equal(row.Projects, tc.projects) ||
			row.Editable != (tc.readOnly == "") || !strings.HasPrefix(row.ReadOnly, tc.readOnly) {
			t.Errorf("ключ %s = %+v; want значение в файле %s, вшитое %v, проекты %q, причина %q", tc.key, row, tc.inFile,
				tc.builtIn, tc.projects, tc.readOnly)
		}
	}
	for _, want := range []string{`"BuiltIn":"вшитого значения нет"`, `"Projects":["MinistrBob/kilo-man","example/tp"]`,
		`"Editable":true,"ReadOnly":""`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /settings.json не несёт %s:\n%s", want, body)
		}
	}

	// «Окружение стенда» — построчно только из списка показа, в порядке списка; переменной нет в
	// файле — строки блока нет.
	if model.Stand.State != "" {
		t.Errorf("состояние блока = %q; want пустое — файл .env прочитан", model.Stand.State)
	}
	var lines []string
	var notes []string
	for _, line := range model.Stand.Lines {
		lines = append(lines, line.Name+"="+line.Value)
		notes = append(notes, line.Name+": "+line.Note)
		if line.Mark != standMark {
			t.Errorf("строка %s с пометкой %q; want %q", line.Name, line.Mark, standMark)
		}
	}
	want := []string{
		"KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator@sha256:aaa",
		"KILO_MAN_EXECUTOR_IMAGE=kilo-man-executor@sha256:bbb",
		"KILO_MAN_COORDINATOR_DATA=/opt/kilo-man/coordinator",
		"KILO_MAN_EXECUTOR_DATA=/opt/kilo-man/executor",
		"KILO_MAN_UID=1000",
		"KILO_MAN_GID=1000",
		"DOCKER_GID=104",
		"KILO_MAN_SLOTS=2",
		"KILO_MAN_WEB_HOST=kilo-man.example.ru",
		"KILO_MAN_WEB_PORT=9443",
		"KILO_MAN_WEB_LISTEN=127.0.0.1",
		"KILO_MAN_LEAD_PROJECT=example/tp",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("строки блока = %q; want %q", lines, want)
	}
	if !slices.Contains(notes, "KILO_MAN_LEAD_PROJECT: до M4-01 передаётся службе leader флагом --project; "+
		"после M4-01 уходит из Compose задачей M4-01") || !slices.Contains(notes, "KILO_MAN_SLOTS: ") {
		t.Errorf("заметки строк блока = %q; want заметка у KILO_MAN_LEAD_PROJECT и пустая у остальных", notes)
	}
	for _, secret := range envSecrets {
		if strings.Contains(body, secret) {
			t.Errorf("GET /settings.json несёт %q — строку вне списка показа", secret)
		}
	}
}

// TestTheStandNotesTheVariablesThatWentOutOfCompose covers the note of the five variables
// KILO_MAN_LEAD_* that went out of Compose with M2-20 (Б4): a line of .env that still names one is
// shown with the note to delete it.
func TestTheStandNotesTheVariablesThatWentOutOfCompose(t *testing.T) {
	_, path, _ := settingsFixture(t)
	env := filepath.Join(t.TempDir(), "env")
	writeFile(t, env, "KILO_MAN_LEAD_MODEL=some/model\nKILO_MAN_LEAD_WORKTREES=/work\nKILO_MAN_LEAD_LABEL=x\n"+
		"KILO_MAN_LEAD_MERGE_METHOD=squash\nKILO_MAN_LEAD_INTERVAL=30s\nKILO_MAN_SLOTS=3\n")
	var model DefaultsSettings
	settingsModel(t, panelWithEnv(t, path, env), "/settings.json", &model)
	// Строки — в порядке списка показа, а не файла: KILO_MAN_SLOTS в списке раньше KILO_MAN_LEAD_*.
	var names, values []string
	for _, line := range model.Stand.Lines {
		names = append(names, line.Name)
		values = append(values, line.Value)
		if line.Mark != standMark {
			t.Errorf("строка %s с пометкой %q; want %q", line.Name, line.Mark, standMark)
		}
	}
	if want := []string{"KILO_MAN_SLOTS", "KILO_MAN_LEAD_WORKTREES", "KILO_MAN_LEAD_MODEL", "KILO_MAN_LEAD_INTERVAL",
		"KILO_MAN_LEAD_LABEL", "KILO_MAN_LEAD_MERGE_METHOD"}; !slices.Equal(names, want) {
		t.Fatalf("строки блока = %q; want %q", names, want)
	}
	if want := []string{"3", "/work", "some/model", "30s", "x", "squash"}; !slices.Equal(values, want) {
		t.Errorf("значения строк = %q; want текст строки файла %q", values, want)
	}
	if model.Stand.Lines[0].Note != "" {
		t.Errorf("KILO_MAN_SLOTS с заметкой %q; want без заметки", model.Stand.Lines[0].Note)
	}
	for _, line := range model.Stand.Lines[1:] {
		if line.Note != leadGone {
			t.Errorf("строка %s с заметкой %q; want %q", line.Name, line.Note, leadGone)
		}
	}
}

// TestDefaultsWithoutTheFileShowTheBuiltInValues covers the installation without defaults.json
// (record 006, section 4, points 3, 5 and 8): the model says the file is not there — the built-in
// values act —, with the version policy gives the defaults that are absent, every key is «не задано»
// with its built-in value and no project taking it, and the page is 200. The block «Окружение стенда»
// without the file .env mounted says so and the rest of the model stands (П16).
func TestDefaultsWithoutTheFileShowTheBuiltInValues(t *testing.T) {
	_, path := projectsFixture(t)
	handler := panelWithEnv(t, path, filepath.Join(t.TempDir(), "absent", "env"))
	var model DefaultsSettings
	settingsModel(t, handler, "/settings.json", &model)
	loaded, err := policy.LoadDefaults(path)
	if err != nil {
		t.Fatalf("LoadDefaults() error = %v", err)
	}
	if model.State != absentDefaults || !model.Absent || !model.Valid || model.Broken || model.Version != loaded.DefaultsVersion ||
		model.Path != policy.DefaultsPath(path) || len(model.Unread) != 0 {
		t.Errorf("модель = %+v; want файла нет — действуют вшитые значения, версия %q", model, loaded.DefaultsVersion)
	}
	for _, row := range model.Keys {
		if row.InFile != notSet || len(row.Projects) != 0 || row.BuiltIn == nil {
			t.Errorf("ключ %s = %+v; want «не задано», без проектов и вшитое значение", row.Name, row)
		}
	}
	if row := defaultsRow(t, model, "label"); row.BuiltIn != policy.DefaultLabel || row.Projects == nil {
		t.Errorf("ключ label = %+v; want вшитое %q и пустой список проектов", row, policy.DefaultLabel)
	}
	if model.Stand.State != standUnavailable || len(model.Stand.Lines) != 0 {
		t.Errorf("блок = %+v; want файл .env недоступен без строк", model.Stand)
	}
}

// TestDefaultsOfAFileThatCannotBeUsedShowsTheCauseAndTheValuesRead covers defaults.json that is
// invalid, broken or unread in part (record 006, section 4, point 5): the model is not closed —
// the state is the cause by the text of policy, the values that could be read are in their place,
// the built-in values are shown, no project takes a key from such a file, and the keys that could
// not be read are listed; a file that is not an object of JSON is broken — it has no required key,
// a saving replaces it with the content of the form.
func TestDefaultsOfAFileThatCannotBeUsedShowsTheCauseAndTheValuesRead(t *testing.T) {
	handler, path, _ := settingsFixture(t)
	defaultsPath := policy.DefaultsPath(path)
	read := func(content string) DefaultsSettings {
		t.Helper()
		writeFile(t, defaultsPath, content)
		var model DefaultsSettings
		settingsModel(t, handler, "/settings.json", &model)
		return model
	}
	invalid := read(`{"model": "x/y", "foo": 1}`)
	if !strings.HasPrefix(invalid.State, "умолчания "+defaultsPath+": "+policy.ErrDefaultsInvalid.Error()) ||
		!strings.Contains(invalid.State, `неизвестный ключ "foo"`) || invalid.Valid || invalid.Absent || invalid.Broken ||
		invalid.Version != sha256Of(`{"model": "x/y", "foo": 1}`) || len(invalid.Unread) != 0 {
		t.Errorf("модель = %+v; want причина текстом policy об неизвестном ключе, не повреждён", invalid)
	}
	if row := defaultsRow(t, invalid, "model"); row.InFile != `"x/y"` || row.BuiltIn != noBuiltIn || len(row.Projects) != 0 {
		t.Errorf("ключ model = %+v; want прочитанное значение, «вшитого значения нет» и ни одного проекта", row)
	}
	if row := defaultsRow(t, invalid, "label"); row.InFile != notSet || row.BuiltIn != policy.DefaultLabel || len(row.Projects) != 0 {
		t.Errorf("ключ label = %+v; want «не задано», вшитое значение и ни одного проекта", row)
	}
	for _, content := range []string{"not json", "[]", ""} {
		broken := read(content)
		if !broken.Broken || broken.Valid || broken.Absent || broken.Version != sha256Of(content) ||
			!slices.Equal(unreadNames(broken.Unread), settingsRows) || !strings.Contains(broken.State, defaultsPath) {
			t.Errorf("файл %q: модель = %+v; want повреждён — ни одного прочитанного ключа", content, broken)
		}
		for _, row := range broken.Keys {
			if row.InFile != "" || row.BuiltIn == nil {
				t.Errorf("файл %q: ключ %s = %+v; want пустое значение в файле и вшитое значение", content, row.Name, row)
			}
		}
	}
	if !read("{").Broken {
		t.Error("файл с незакрытым объектом не назван повреждённым")
	}
}

// TestTheBuiltInValuesAreTheOnesOfPolicy keeps the built-in values the page of the defaults shows to
// the code of policy, which the program acts by: the settings LoadDefaults returns for an
// installation without the file are built in, and each equals builtIn for its key — but the model,
// which has no built-in value and is named so.
func TestTheBuiltInValuesAreTheOnesOfPolicy(t *testing.T) {
	loaded, err := policy.LoadDefaults(filepath.Join(t.TempDir(), "km.sqlite"))
	if err != nil {
		t.Fatalf("LoadDefaults() error = %v", err)
	}
	settings := loaded.Settings()
	for key, setting := range settings {
		if setting.Source != policy.SourceBuiltIn {
			t.Errorf("%s без файла: источник %q; want %q", key, setting.Source, policy.SourceBuiltIn)
		}
		want := builtIn(key)
		if key == "model" {
			if setting.Value != nil || want != noBuiltIn {
				t.Errorf("model без файла: значение %v, вшитое %v; want nil и %q", setting.Value, want, noBuiltIn)
			}
			continue
		}
		if setting.Value != want {
			t.Errorf("%s: вшитое значение %v, у policy %v", key, want, setting.Value)
		}
	}
	for _, key := range leaves(policy.SettingKeys()) {
		if _, known := settings[key]; !known {
			t.Errorf("ключ %s страницы умолчаний не входит в настройки приложения policy", key)
		}
	}
}

// TestTheDisplayListCoversTheExampleOfTheStand keeps the display list of the block «Окружение стенда»
// to .env.example (record 006, section 4, point 3; П3): every variable of the example is either
// shown or excluded by name — the directory of the secrets, the files of the keys and the name of the
// owner of the login —, and an excluded one is never shown. A new variable of the example fails here
// until the task that added it decides whether the panel shows it.
func TestTheDisplayListCoversTheExampleOfTheStand(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".env.example"))
	if err != nil {
		t.Fatalf(".env.example: %v", err)
	}
	shown := map[string]bool{}
	for _, variable := range standVariables {
		shown[variable.name] = true
	}
	outside := []string{"KILO_MAN_SECRETS_DIR", "KILO_MAN_WEB_TLS_CERT", "KILO_MAN_WEB_TLS_KEY", "KILO_MAN_WEB_USER"}
	for _, name := range outside {
		if shown[name] {
			t.Errorf("переменная %s стоит в списке показа; want вне списка", name)
		}
	}
	for _, line := range strings.Split(string(example), "\n") {
		name, _, set := strings.Cut(strings.TrimSpace(line), "=")
		if !set || strings.HasPrefix(name, "#") || !(strings.HasPrefix(name, "KILO_MAN_") || name == "DOCKER_GID") {
			continue
		}
		if !shown[name] && !slices.Contains(outside, name) {
			t.Errorf("переменная %s из .env.example ни в списке показа, ни среди исключённых", name)
		}
	}
	if len(shown) != 18 {
		t.Errorf("в списке показа %d переменных; want 18 — как в записи 006, раздел 4, пункт 3", len(shown))
	}
}

// TestTheTreeMarksTheProjectWhosePolicyCannotBeRead covers the mark of the tree of the navigation
// in the reader (record 006, section 2, point 2; Б12): the tree of Overview is the tree of Tree, and
// both mark the projects whose policy cannot be read by the code of policy — the file invalid, of
// another project or missing, or the file of the defaults invalid — and mark nothing when every
// policy is read. The tasks are read from the database all the same.
func TestTheTreeMarksTheProjectWhosePolicyCannotBeRead(t *testing.T) {
	_, path := projectsFixture(t)
	ctx := context.Background()
	reader := readerOf(path)
	marked := func(step string, want ...string) {
		t.Helper()
		tree, err := reader.Tree(ctx)
		if err != nil {
			t.Fatalf("%s: Tree() error = %v", step, err)
		}
		_, fromOverview, err := reader.Overview(ctx, Scope{Project: tpName}, Filter{})
		// Overview names the project of the page in its tree; Tree shows no set of tasks.
		fromOverview.Project = ""
		if err != nil || !reflect.DeepEqual(tree, fromOverview) {
			t.Errorf("%s: дерево Overview = %+v, %v; want дерево Tree %+v", step, fromOverview, err, tree)
		}
		var names []string
		for _, project := range tree.Projects {
			if project.PolicyInvalid {
				names = append(names, project.Name)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s: помечены %q; want %q", step, names, want)
		}
	}
	marked("две действительные политики")
	kmPolicy := policyPathOf(path, "km.json")
	writeFile(t, kmPolicy, brokenPolicyText)
	marked("файл недействителен", kmName)
	writeFile(t, kmPolicy, strings.Replace(policyText, `"example/tp"`, `"other/x"`, 1))
	marked("политика другого ТП", kmName)
	if err := os.Remove(kmPolicy); err != nil {
		t.Fatal(err)
	}
	marked("файла нет", kmName)
	policyOf(t, path, kmName, "km.json")
	marked("файл возвращён")
	writeFile(t, policy.DefaultsPath(path), `{"foo": 1}`)
	marked("умолчания недействительны", kmName, tpName)
	if err := os.Remove(policy.DefaultsPath(path)); err != nil {
		t.Fatal(err)
	}
	marked("умолчаний нет")
}
