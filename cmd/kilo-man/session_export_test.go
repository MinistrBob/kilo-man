package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// exporter is a stand-in for the request of the session through the container of the export: it
// keeps what the command passed and answers as the test set. A test puts it in exportSession and
// takes the former back at the end.
type exporter struct {
	calls      int
	containers runner.Containers
	spec       runner.ExecutorSpec
	call       store.Call
	session    string
	request    runner.SessionRequest

	document agentsession.Document
	warnings []string
	err      error
}

// exportSessionOf puts the stand-in in place of the request through the container of the export.
func exportSessionOf(t *testing.T) *exporter {
	t.Helper()
	stand := &exporter{}
	former := exportSession
	exportSession = func(_ context.Context, containers runner.Containers, spec runner.ExecutorSpec, call store.Call,
		session string, request runner.SessionRequest) (agentsession.Document, []string, error) {
		stand.calls++
		stand.containers, stand.spec, stand.call, stand.session, stand.request = containers, spec, call, session, request
		return stand.document, stand.warnings, stand.err
	}
	t.Cleanup(func() { exportSession = former })
	return stand
}

// executorFlagsOf the container mode as the coordinator passes them: the template $E with the
// env-file of the role among them.
var executorFlagsOf = []string{"--executor-image", "kilo-man-executor:test", "--executor-network", "kilo-man_internal",
	"--executor-user", "1000:1000", "--executor-binds", "/srv/work:/work", "--executor-binds",
	"/srv/kilo-data:/home/kilo/.local/share/kilo"}

// TestSessionGoesThroughTheContainerOfTheExportByTheExecutorFlags covers the third criterion:
// with the flags of the executor the session is asked of the container of the export — with the
// image, the user, the network and the mounts of the flags and never the environment of the role,
// the file of --executor-env-file being accepted and not read —; without them the command reads
// the stores in its own process and the container of the export is not asked. The request carries
// what the header takes from the record of the call, and save is false.
func TestSessionGoesThroughTheContainerOfTheExportByTheExecutorFlags(t *testing.T) {
	f := newSessionFixture(t)
	stand := exportSessionOf(t)
	stand.document = agentsession.Document{Header: agentsession.Header{Format: agentsession.Format,
		Kind: agentsession.KindHeader, Call: 1, Role: "developer", Session: "ses_1", Agent: "kilo",
		Store: "kilo-sqlite", Reasoning: agentsession.ReasoningStored}, Entries: []agentsession.Entry{}}
	id := f.saved(t, stopped)
	envFile := filepath.Join(t.TempDir(), "absent.env")

	code, stdout, stderr := f.session(id, append(append([]string{"--format", "json", "--docker",
		"http://docker.invalid"}, executorFlagsOf...), "--executor-env-file", envFile)...)
	if code != 0 || stderr != "" || stand.calls != 1 || !strings.HasPrefix(stdout, `{"format":"kilo-man.session/1","kind":"header","call":1,`) {
		t.Fatalf("session() в контейнерном режиме = %d, stdout = %q, stderr = %q, обращений к шву %d; want 0 и один запрос",
			code, stdout, stderr, stand.calls)
	}
	if stand.containers == nil || stand.spec.Image != "kilo-man-executor:test" || stand.spec.User != "1000:1000" ||
		stand.spec.Network != "kilo-man_internal" ||
		strings.Join(stand.spec.Binds, "|") != "/srv/work:/work|/srv/kilo-data:/home/kilo/.local/share/kilo" ||
		len(stand.spec.Env) != 0 {
		t.Errorf("граница исполнителя = %+v; want образ, пользователь, сеть и монтирования из флагов без окружения роли",
			stand.spec)
	}
	request, call := stand.request, stand.call
	if stand.session != "ses_1" || call.ID != id || call.Mark != "mark-1" || request.Call != id ||
		request.Task != f.task || request.Attempt != f.attempt(t) || request.Role != "developer" ||
		!request.From.Equal(startedAt) || !request.To.Equal(finishedAt) || request.State != store.CallStopped ||
		request.Error != "" || request.FinishedAt == nil || !request.FinishedAt.Equal(finishedAt) ||
		request.Log == nil || *request.Log != "/var/log/kilo-man/call-1.log" || request.Summary || request.Save {
		t.Errorf("запрос = %+v по вызову %+v, сессия %q; want поля записи вызова, save false", request, call, stand.session)
	}
	// The snapshot of the call that runs: the end of the window is the time of the command, the
	// end of the outcome is empty and summary goes to the executor with --format summary.
	running := f.saved(t, record{role: "developer", state: store.CallActive, session: "ses_1"})
	before := time.Now()
	if code, _, stderr = f.session(running, append([]string{"--format", "summary"}, executorFlagsOf...)...); code != 0 || stderr != "" {
		t.Fatalf("session() идущего вызова = %d, stderr = %q; want 0", code, stderr)
	}
	if request = stand.request; request.Call != running || request.State != store.CallActive || request.FinishedAt != nil ||
		request.Log != nil || !request.Summary || request.To.Before(before.Add(-time.Second)) ||
		request.To.After(time.Now().Add(time.Second)) {
		t.Errorf("запрос снимка = %+v; want состояние active, finished_at и log пустые, конец окна — время команды",
			request)
	}

	// Without the flags of the executor the command reads the stores itself: the stand-in is not
	// asked, and the document comes from the database of Kilo.
	calls := stand.calls
	code, stdout, stderr = f.session(id, "--format", "summary")
	if calls == 0 {
		t.Fatal("стенд не был вызван: дальше сравнивать не с чем")
	}
	if code != 0 || stderr != "" || stand.calls != calls || !strings.Contains(stdout, `"store":"kilo-sqlite"`) {
		t.Errorf("session() в локальном режиме = %d, stdout = %s, stderr = %q, обращений к шову %d; want 0 без контейнера выгрузки",
			code, stdout, stderr, stand.calls-calls)
	}
	// In the local mode the values of --executor-env-file are accepted alike and nothing is read.
	if code, _, stderr = f.session(id, "--executor-env-file", envFile); code != 0 || stderr != "" || stand.calls != calls {
		t.Errorf("session() с --executor-env-file в локальном режиме = %d, stderr = %q; want 0: файл не читается", code, stderr)
	}
}

// TestSessionRefusesInTheContainerMode covers the refusals of the container mode: whatever the
// container of the export failed with — Docker at the creation or at the start, the name taken,
// the readiness or the deadline of the request, an answer cut off or no document, a refusal of
// the executor with its message — the code is 1, the cause stands on one line of stderr and
// nothing is printed on stdout. The texts are the ones runner.ExportSession answers, checked
// there with a shortened pace against the stands of Docker and of the executor.
func TestSessionRefusesInTheContainerMode(t *testing.T) {
	f := newSessionFixture(t)
	stand := exportSessionOf(t)
	id := f.saved(t, stopped)
	for _, tc := range []struct {
		name, want string
		warnings   []string
	}{
		{name: "the container is not created",
			want: "контейнер выгрузки не создан: Docker Engine API: статус 500: driver failed"},
		{name: "the container is not started",
			want: "контейнер выгрузки не запущен: Docker Engine API: статус 500: driver failed"},
		{name: "the executor did not answer within the readiness wait",
			want: "исполнитель выгрузки в контейнере kilo-man-session-" + strconv.FormatInt(id, 10) +
				" не ответил за 30s: исполнитель http://kilo-man-session-" + strconv.FormatInt(id, 10) +
				":8080: dial tcp: connection refused"},
		{name: "the former image of the executor", want: "исполнитель выгрузки в контейнере kilo-man-session-" +
			strconv.FormatInt(id, 10) + " не ответил за 30s: исполнитель http://kilo-man-session-" +
			strconv.FormatInt(id, 10) + ":8080: dial tcp: connection refused"},
		{name: "the session needs longer than its deadline",
			want: "исполнитель выгрузки в контейнере kilo-man-session-" + strconv.FormatInt(id, 10) +
				" не уложился в 5m0s: context deadline exceeded"},
		{name: "the name is taken by a container that is not ours to remove",
			want: "контейнер выгрузки не создан: имя контейнера занято kilo-man-session-" + strconv.FormatInt(id, 10) +
				": контейнер kilo-man-session-" + strconv.FormatInt(id, 10) + " помечен kilo-man.call=99 вместо номера вызова; контейнер не тронут"},
		{name: "the answer is no document",
			want: "исполнитель http://kilo-man-session-1:8080: /v1/sessions/ses_1: ответ не читается: заголовок выгрузки не читается: invalid character '<'"},
		{name: "the executor refuses the session",
			want: "исполнитель http://kilo-man-session-1:8080: /v1/sessions/ses_1: ответ 500: хранилище kilo-sqlite недоступно: /no/kilo.db"},
		{name: "the session is in no store",
			want: "исполнитель http://kilo-man-session-1:8080: /v1/sessions/ses_1: ответ 404: сессия ses_1 вызова " +
				strconv.FormatInt(id, 10) + " не найдена в хранилищах: kilo-sqlite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stand.err, stand.warnings = errors.New(tc.want), nil
			code, stdout, stderr := f.session(id, append([]string{"--format", "json"}, executorFlagsOf...)...)
			if code != 1 || stdout != "" || stderr != "вызов "+strconv.FormatInt(id, 10)+": "+tc.want+"\n" {
				t.Errorf("session() = %d, stdout = %q, stderr = %q; want 1 и одну строку с причиной %q", code, stdout,
					stderr, tc.want)
			}
		})
	}
	// The record of the call is refused before the container is made: the stand-in is not asked.
	calls := stand.calls
	if code, stdout, stderr := f.session(131, executorFlagsOf...); code != 1 || stdout != "" ||
		stderr != "вызов 131: не найден\n" || stand.calls != calls {
		t.Errorf("session(131) с флагами исполнителя = %d, stdout = %q, stderr = %q, обращений к шову %d; want отказ по записи до контейнера",
			code, stdout, stderr, stand.calls-calls)
	}
}

// TestSessionKeepsTheResultWhenTheExportContainerIsNotStopped covers the container of the export
// that the inspection does not confirm stopped: the code follows the request — 0 with the
// document, 1 with the cause — and the warning names the container with its cause on stderr.
func TestSessionKeepsTheResultWhenTheExportContainerIsNotStopped(t *testing.T) {
	f := newSessionFixture(t)
	stand := exportSessionOf(t)
	stand.document = agentsession.Document{Header: agentsession.Header{Format: agentsession.Format,
		Kind: agentsession.KindHeader, Call: 1, Session: "ses_1", Reasoning: agentsession.ReasoningStored},
		Entries: []agentsession.Entry{}}
	id := f.saved(t, stopped)
	const warning = "контейнер kilo-man-session-1 не остановлен: контейнер выгрузки kilo-man-session-1 работает"
	stand.warnings = []string{warning}
	code, stdout, stderr := f.session(id, append([]string{"--format", "json"}, executorFlagsOf...)...)
	if code != 0 || stdout == "" || stderr != warning+"\n" {
		t.Errorf("session() без подтверждения остановки = %d, stdout = %q, stderr = %q; want 0, документ и предупреждение",
			code, stdout, stderr)
	}
	// The request failed and the killed container runs on: the code is 1, nothing is printed on
	// stdout, and stderr names the cause and then the container that stayed in Docker — the
	// coordinator learns of it whatever came of the request.
	stand.err = errors.New("исполнитель http://kilo-man-session-1:8080: /v1/sessions/ses_1: ответ 500: хранилище kilo-sqlite недоступно: /no/kilo.db")
	code, stdout, stderr = f.session(id, append([]string{"--format", "json"}, executorFlagsOf...)...)
	if code != 1 || stdout != "" || stderr != "вызов "+strconv.FormatInt(id, 10)+": "+stand.err.Error()+"\n"+warning+"\n" {
		t.Errorf("session() при отказе с неподтверждённой остановкой = %d, stdout = %q, stderr = %q; want 1, пустой stdout, причина и предупреждение",
			code, stdout, stderr)
	}
}

// TestSessionReadsTheSessionThroughTheExportContainerEndToEnd runs the container mode through the
// real boundary: the stand-in of Docker makes and starts the container kilo-man-session-<id> with
// the image contract and without the environment of the role, the real executor of the export —
// served by the test at the address it hands to the command — reads the session from the stores,
// and the container is removed. The document printed is the one the local mode prints.
func TestSessionReadsTheSessionThroughTheExportContainerEndToEnd(t *testing.T) {
	f := newSessionFixture(t)
	docker := newFakeDocker(t)
	docker.started, docker.exited = true, true
	executor, err := runner.NewSessionsOnly("", filepath.Join(t.TempDir(), "logs"), 0)
	if err != nil {
		t.Fatalf("NewSessionsOnly() error = %v", err)
	}
	served := httptest.NewServer(executor)
	t.Cleanup(served.Close)
	former := runner.ExportAddress
	runner.ExportAddress = func(int64) string { return served.URL }
	t.Cleanup(func() { runner.ExportAddress = former })
	id := f.saved(t, stopped)
	envFile := filepath.Join(t.TempDir(), "role.env")
	if err := os.WriteFile(envFile, []byte("GITHUB_TOKEN=secret-example\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, local, _ := f.session(id, "--format", "json")
	before := tablesOf(t, f.db)
	code2, through, stderr := f.session(id, append(append([]string{"--format", "json", "--docker", docker.server.URL},
		executorFlagsOf...), "--executor-env-file", envFile)...)
	if code != 0 || code2 != 0 || stderr != "" {
		t.Fatalf("session() = %d и %d через контейнер, stderr = %q; want 0 и 0", code, code2, stderr)
	}
	// exported_at is the time of the command or of the executor: the rest of the document is
	// the same in both modes.
	withoutStamp := func(document string) string {
		line := strings.SplitN(document, "\n", 2)[0]
		start := strings.Index(line, `"exported_at":"`) + len(`"exported_at":"`)
		end := start + strings.Index(line[start:], `"`)
		return line[:start] + line[end:] + "\n" + strings.SplitN(document, "\n", 2)[1]
	}
	if withoutStamp(through) != withoutStamp(local) {
		t.Errorf("документ через контейнер отличается от локального:\n%s\nwant\n%s", through, local)
	}
	docker.mu.Lock()
	body, asked := docker.body, strings.Join(docker.requests, "|")
	docker.mu.Unlock()
	want := "POST /containers/create?name=kilo-man-session-" + strconv.FormatInt(id, 10) + "|POST /containers/kilo-man-session-" +
		strconv.FormatInt(id, 10) + "/start|GET /containers/kilo-man-session-" + strconv.FormatInt(id, 10) +
		"/json|DELETE /containers/kilo-man-session-" + strconv.FormatInt(id, 10)
	if asked != want {
		t.Errorf("Docker = %q; want %q", asked, want)
	}
	var created struct {
		Image      string
		Env        []string
		Labels     map[string]string
		Entrypoint []string
		Cmd        []string
		HostConfig struct {
			Binds       []string
			NetworkMode string
		}
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("тело создания не читается: %v", err)
	}
	if created.Image != "kilo-man-executor:test" || created.Env != nil || strings.Contains(body, `"Env"`) ||
		strings.Contains(body, "secret-example") || created.HostConfig.NetworkMode != "kilo-man_internal" ||
		strings.Join(created.HostConfig.Binds, "|") != "/srv/work:/work|/srv/kilo-data:/home/kilo/.local/share/kilo" ||
		strings.Join(created.Entrypoint, " ") != "kilo-man executor" ||
		strings.Join(created.Cmd, " ") != "--listen :8080 --logs /var/log/kilo-man --sessions-only" ||
		created.Labels["kilo-man.call"] != strconv.FormatInt(id, 10) || created.Labels["kilo-man.attempt"] != "1" ||
		created.Labels["kilo-man.mark"] != "mark-1" {
		t.Errorf("контейнер выгрузки = %s; want контракт образа с --sessions-only, метки записи и окружение роли не передано", body)
	}
	if after := tablesOf(t, f.db); !reflect.DeepEqual(after, before) {
		t.Errorf("таблицы базы КМ изменились после команды в контейнерном режиме")
	}
}
