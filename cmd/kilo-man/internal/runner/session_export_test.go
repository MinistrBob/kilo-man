package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// exportName is the container of the export of the call 131 of the tests.
const exportName = "kilo-man-session-131"

// exportSpec is the settings of the executor as the flags of the command give them: the mounts of
// the executor template of compose.yml — the config and the data of Kilo among them — and the
// environment of the role, which the export must not get.
var exportSpec = ExecutorSpec{
	Image:   "kilo-man-executor:test",
	User:    "1000:1000",
	Network: "kilo-man_internal",
	Binds: []string{"/srv/work:/work", "/srv/kilo-config:/home/kilo/.config/kilo",
		"/srv/kilo-data:/home/kilo/.local/share/kilo", "/srv/logs:/var/log/kilo-man"},
	Env: []string{"GITHUB_TOKEN=secret"},
}

// createdContainer is the body of POST /containers/create as the tests of the Engine API read it.
type createdContainer struct {
	Image      string
	User       string
	Env        []string
	Labels     map[string]string
	Entrypoint []string
	Cmd        []string
	WorkingDir string
	HostConfig struct {
		Binds         []string
		NetworkMode   string
		RestartPolicy struct {
			Name string
		}
		CapDrop     []string
		SecurityOpt []string
	}
	NetworkingConfig struct {
		EndpointsConfig map[string]map[string]any
	}
}

// creation reads the body of a request of the Engine API the stand recorded among its requests.
func creation(t *testing.T, asked string) createdContainer {
	t.Helper()
	var made createdContainer
	if err := json.Unmarshal([]byte(strings.Join(strings.Split(asked, " ")[2:], " ")), &made); err != nil {
		t.Fatalf("тело создания %q не читается: %v", asked, err)
	}
	return made
}

// TestTheExportNamesItsContainerApartFromTheContainerOfTheCall covers the name and the address of
// the container of the export: both come from its own name, apart from the name of the container
// of the call of the same number.
func TestTheExportNamesItsContainerApartFromTheContainerOfTheCall(t *testing.T) {
	if SessionContainerName(131) != "kilo-man-session-131" || ContainerName(131) != "kilo-man-call-131" {
		t.Errorf("SessionContainerName(131) = %q, ContainerName(131) = %q; want kilo-man-session-131 и kilo-man-call-131",
			SessionContainerName(131), ContainerName(131))
	}
	if got := ExportAddress(131); got != "http://kilo-man-session-131:8080" {
		t.Errorf("ExportAddress(131) = %q; want адрес контейнера выгрузки по его имени", got)
	}
	if got := ExecutorAddress(131); got != "http://kilo-man-call-131:8080" {
		t.Errorf("ExecutorAddress(131) = %q; want адрес контейнера вызова по его имени", got)
	}
}

// TestDockerMakesTheContainerOfTheExportByTheEngineAPI covers the specification of the container
// of the export at the Engine API: the name kilo-man-session-<id> and the labels of the record of
// the call; the image, the user, the network, the mounts, the workdir, the hardening and the fresh
// start — the same the container of the call gets of the same settings; the command of the image
// contract with --sessions-only; and no environment of the role, though the settings bring one.
func TestDockerMakesTheContainerOfTheExportByTheEngineAPI(t *testing.T) {
	engine := newFakeEngine(t)
	docker := NewDocker(engine.server.URL)
	ctx := context.Background()
	call := ContainerSpec{Executor: exportSpec, Call: 131, Mark: "m", Attempt: 70}
	export := call
	export.Export = true

	if _, err := docker.Create(ctx, call); err != nil {
		t.Fatalf("Create() контейнера вызова error = %v", err)
	}
	id, err := docker.Create(ctx, export)
	if err != nil || id != "abc123" {
		t.Fatalf("Create() контейнера выгрузки = %q, %v; want ID abc123", id, err)
	}
	asked := engine.asked()
	if len(asked) != 2 || !strings.HasPrefix(asked[0], "POST /containers/create?name=kilo-man-call-131 ") ||
		!strings.HasPrefix(asked[1], "POST /containers/create?name=kilo-man-session-131 ") {
		t.Fatalf("запросы Docker = %q; want контейнер вызова kilo-man-call-131 и контейнер выгрузки kilo-man-session-131", asked)
	}
	ofCall, ofExport := creation(t, asked[0]), creation(t, asked[1])
	if ofExport.Image != exportSpec.Image || ofExport.User != "1000:1000" ||
		ofExport.Image != ofCall.Image || ofExport.User != ofCall.User {
		t.Errorf("образ и пользователь = %q, %q; want %q, 1000:1000 — как у контейнера вызова",
			ofExport.Image, ofExport.User, exportSpec.Image)
	}
	// The credentials of the role never reach the export: the body names no environment at all,
	// while the container of the call of the same settings gets it.
	if ofExport.Env != nil || strings.Contains(asked[1], `"Env"`) {
		t.Errorf("окружение контейнера выгрузки = %q; want никакого: %q нет в теле", ofExport.Env, "Env")
	}
	if strings.Join(ofCall.Env, "|") != "GITHUB_TOKEN=secret" {
		t.Errorf("окружение контейнера вызова = %q; want KEY=VALUE из env-файла", ofCall.Env)
	}
	wantLabels := `{"kilo-man.attempt":"70","kilo-man.call":"131","kilo-man.mark":"m"}`
	if labels, _ := json.Marshal(ofExport.Labels); string(labels) != wantLabels {
		t.Errorf("метки = %s; want %s", labels, wantLabels)
	}
	if strings.Join(ofExport.Entrypoint, " ") != "kilo-man executor" ||
		strings.Join(ofExport.Cmd, " ") != "--listen :8080 --logs /var/log/kilo-man --sessions-only" ||
		ofExport.WorkingDir != "/work" {
		t.Errorf("Entrypoint = %q, Cmd = %q, WorkingDir = %q; want контракт образа с --sessions-only",
			ofExport.Entrypoint, ofExport.Cmd, ofExport.WorkingDir)
	}
	if strings.Join(ofCall.Cmd, " ") != "--listen :8080 --logs /var/log/kilo-man" {
		t.Errorf("Cmd контейнера вызова = %q; want контракт образа без --sessions-only", ofCall.Cmd)
	}
	hardening := func(made createdContainer) string {
		return strings.Join([]string{strings.Join(made.HostConfig.Binds, "|"), made.HostConfig.NetworkMode,
			made.HostConfig.RestartPolicy.Name, strings.Join(made.HostConfig.CapDrop, ","),
			strings.Join(made.HostConfig.SecurityOpt, ",")}, " ")
	}
	wantHardening := strings.Join([]string{strings.Join(exportSpec.Binds, "|"), "kilo-man_internal", "no", "ALL",
		"no-new-privileges:true"}, " ")
	if got := hardening(ofExport); got != wantHardening || hardening(ofCall) != wantHardening {
		t.Errorf("монтирования, сеть, перезапуск и защита = %q; want %q — как у контейнера вызова, с kilo-config",
			got, wantHardening)
	}
	if _, found := ofExport.NetworkingConfig.EndpointsConfig["kilo-man_internal"]; !found {
		t.Errorf("NetworkingConfig = %+v; want конечная точка kilo-man_internal", ofExport.NetworkingConfig)
	}

	// A name Docker refuses as taken comes back as ErrNameTaken with the name of the export.
	engine.refuse("/containers/create", http.StatusConflict,
		`{"message":"Conflict. The container name \"/kilo-man-session-131\" is already in use by container"}`)
	if _, err := docker.Create(ctx, export); !errors.Is(err, ErrNameTaken) || !strings.Contains(err.Error(), exportName) {
		t.Errorf("Create() при занятом имени error = %v; want %v с именем %s", err, ErrNameTaken, exportName)
	}
}

// exportContainers is the stand-in of Docker for the container of the export: it keeps the
// containers of the stand of the calls, and its Create makes the container of the export under its
// own name. refuse answers a creation with an error instead, or puts a container under the name
// in the way — it runs with no lock held; unlabelled is the name whose inspection reports no
// label kilo-man.call.
type exportContainers struct {
	*fakeContainers
	creates    int
	spec       ContainerSpec
	refuse     func(attempt int) error
	unlabelled string
}

func (e *exportContainers) Create(ctx context.Context, spec ContainerSpec) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err // the real client does not send a request of a stopped coordinator
	}
	name := SessionContainerName(spec.Call)
	e.mu.Lock()
	e.record("create " + name)
	e.creates++
	e.spec = spec
	attempt, refuse := e.creates, e.refuse
	e.mu.Unlock()
	if refuse != nil {
		if err := refuse(attempt); err != nil {
			return "", err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.down {
		return "", errDaemon
	}
	if container, found := e.containers[name]; found && !container.gone {
		return "", fmt.Errorf("%w %s: %w", ErrNameTaken, name,
			&EngineError{Status: http.StatusConflict, Message: "name is already in use"})
	}
	e.containers[name] = &fakeContainer{id: "id-" + name, number: spec.Call}
	return "id-" + name, nil
}

func (e *exportContainers) Inspect(ctx context.Context, name string) (ContainerState, error) {
	state, err := e.fakeContainers.Inspect(ctx, name)
	e.mu.Lock()
	unlabelled := e.unlabelled
	e.mu.Unlock()
	if err == nil && name == unlabelled {
		state.Call = "" // a container that carries no label of a call
	}
	return state, err
}

// occupied puts a container under the name of the export of the call, as one left by a former
// command or made by another: the label of the call when number is above zero, in the state.
func (e *exportContainers) occupied(number int64, status string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.containers[exportName] = &fakeContainer{id: "id-" + exportName, number: number, running: status == "running",
		status: status}
}

// left reports whether Docker still has the container of the name.
func (e *exportContainers) left(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	container, found := e.containers[name]
	return found && !container.gone
}

// unremoved stands in for a daemon that fails on every removal, as uncreated and unstarted do for
// the creation and the start: it answers instead of the stand and records nothing.
type unremoved struct {
	Containers
}

func (unremoved) Remove(context.Context, string) error {
	return &EngineError{Status: http.StatusInternalServerError, Message: "removal failed"}
}

// exportStand stands in for the executor of the export inside its container: the paths of the
// calls answer 404, as the mode --sessions-only does — after unanswered questions of the call went
// by, as before the executor listens —, and the request of the session is answered from the
// script. It keeps every request it got.
type exportStand struct {
	unanswered int           // the questions of the call that get no answer the client can read
	refusal    int           // the status the request of the session is refused with
	body       string        // the document of the answer to the request of the session
	wait       time.Duration // how long the answer to the request of the session takes

	mu       sync.Mutex
	asked    []string // method and path of every request, in order
	received []byte   // the body of the request of the session
	server   *httptest.Server
}

func newExportStand(t *testing.T) *exportStand {
	t.Helper()
	body, err := exportOfTheStandIn().JSON()
	if err != nil {
		t.Fatal(err)
	}
	stand := &exportStand{body: body}
	stand.server = httptest.NewServer(stand)
	t.Cleanup(stand.server.Close)
	return stand
}

func (s *exportStand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.asked = append(s.asked, r.Method+" "+r.URL.RequestURI())
	unanswered := s.unanswered > 0
	if unanswered {
		s.unanswered--
	}
	refusal, wait, answer := s.refusal, s.wait, s.body
	s.mu.Unlock()
	switch {
	case underCalls(r.URL.Path):
		if unanswered {
			return // the executor does not listen yet: nothing the client can read
		}
		fail(w, http.StatusNotFound, noRoles)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
		s.mu.Lock()
		s.received = body
		s.mu.Unlock()
		if wait > 0 {
			time.Sleep(wait)
		}
		if refusal != 0 {
			fail(w, refusal, "хранилище kilo-sqlite недоступно: /no/kilo.db")
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, answer)
	default:
		fail(w, http.StatusNotFound, "неизвестный путь "+r.URL.Path)
	}
}

// wasAsked returns every request the stand got: the method and the path, in order.
func (s *exportStand) wasAsked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

// wasSent returns the body of the request of the session the stand got.
func (s *exportStand) wasSent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.received)
}

// exportFixture prepares one request of the session of the call 131 through the container of the
// export: the stand-in of Docker, the executor of the export at an address of its own and the
// exporter with short waits.
type exportFixture struct {
	t          *testing.T
	containers *exportContainers
	stand      *exportStand
	exporter   *exporter
	call       store.Call
}

func newExportFixture(t *testing.T) *exportFixture {
	t.Helper()
	containers := &exportContainers{fakeContainers: newFakeContainers()}
	stand := newExportStand(t)
	exporter := &exporter{containers: containers, executor: exportSpec,
		address: func(int64) string { return stand.server.URL },
		pace:    pace{ready: 200 * time.Millisecond, stop: 300 * time.Millisecond, poll: 20 * time.Millisecond, request: 5 * time.Second}}
	return &exportFixture{t: t, containers: containers, stand: stand, exporter: exporter,
		call: store.Call{ID: 131, AttemptID: 70, Role: RoleDeveloper, Mark: "m", State: store.CallStopped,
			Session: "ses_7f3a"}}
}

// export makes the one request of the session of the call through the container of the export.
func (f *exportFixture) export() (agentsession.Document, []string, error) {
	f.t.Helper()
	return f.exporter.export(context.Background(), f.call, f.call.Session, sessionRequest())
}

// gone checks that Docker has no container of the export: it was removed, not merely stopped.
func (f *exportFixture) gone() {
	f.t.Helper()
	if f.containers.left(exportName) {
		f.t.Errorf("контейнер %s остался в Docker; want удалён", exportName)
	}
}

// endedWith checks that the events of Docker end with the given ones.
func (f *exportFixture) endedWith(want ...string) {
	f.t.Helper()
	got := f.containers.asked()
	if len(got) < len(want) || strings.Join(got[len(got)-len(want):], "|") != strings.Join(want, "|") {
		f.t.Errorf("обращения к Docker = %q; want в конце %q", got, want)
	}
}

// TestExportSessionAsksTheSessionThroughItsOwnContainerAndRemovesIt covers the success through
// the entry point of the command: the container kilo-man-session-131 is made once from the record
// of the call and the settings of the executor without the environment of the role, started,
// asked and removed; the executor got the question of the call — repeated until it answered — and
// the request of the session alone, and no call was posted to it; the document it answered comes
// back without warnings.
func TestExportSessionAsksTheSessionThroughItsOwnContainerAndRemovesIt(t *testing.T) {
	f := newExportFixture(t)
	former := ExportAddress
	ExportAddress = func(int64) string { return f.stand.server.URL }
	t.Cleanup(func() { ExportAddress = former })
	f.stand.unanswered = 1 // the executor listens from the second question on

	document, warnings, err := ExportSession(context.Background(), f.containers, exportSpec, f.call,
		f.call.Session, sessionRequest())
	if err != nil || document.Header.Session != "ses_7f3a" || document.Header.Call != 131 ||
		len(document.Entries) != 2 {
		t.Fatalf("ExportSession() = %+v, %v; want документ сессии ses_7f3a вызова 131", document, err)
	}
	if len(warnings) != 0 {
		t.Errorf("предупреждения = %q; want нет: контейнер остановлен и удалён", warnings)
	}
	want := []string{"GET /v1/calls/131", "GET /v1/calls/131", "POST /v1/sessions/ses_7f3a"}
	if got := f.stand.wasAsked(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("запросы к исполнителю выгрузки = %q; want вопрос вызова до ответа и запрос сессии, без POST /v1/calls", got)
	}
	if sent := f.stand.wasSent(); sent != sessionBody(t, sessionRequest()) {
		t.Errorf("тело запроса сессии = %s; want %s", sent, sessionBody(t, sessionRequest()))
	}
	spec := f.containers.spec
	wantExecutor := ExecutorSpec{Image: exportSpec.Image, User: exportSpec.User, Network: exportSpec.Network,
		Binds: exportSpec.Binds}
	if f.containers.creates != 1 || spec.Call != 131 || spec.Mark != "m" || spec.Attempt != 70 || !spec.Export ||
		fmt.Sprint(spec.Executor) != fmt.Sprint(wantExecutor) {
		t.Errorf("контейнер создан %d раз по спецификации %+v; want один раз по %+v: без окружения роли",
			f.containers.creates, spec, ContainerSpec{Executor: wantExecutor, Call: 131, Mark: "m", Attempt: 70, Export: true})
	}
	f.endedWith("create "+exportName, "start "+exportName, "inspect "+exportName, "kill "+exportName,
		"inspect "+exportName, "remove "+exportName)
	f.gone()
}

// TestExportSessionRemovesTheContainerAtEveryOutcome covers the end of the container whatever came
// of the request: the executor refuses the session, answers no document, never comes up within the
// readiness wait or needs longer than the deadline of the session. In each case the cause comes
// back, no document and no warning, and Docker has no container of the export anymore.
func TestExportSessionRemovesTheContainerAtEveryOutcome(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		lead func(t *testing.T, f *exportFixture)
	}{
		{name: "the executor refuses the session", want: "ответ 500: хранилище kilo-sqlite недоступно",
			lead: func(t *testing.T, f *exportFixture) { f.stand.refusal = http.StatusInternalServerError }},
		{name: "the answer is no document", want: "ответ не читается",
			lead: func(t *testing.T, f *exportFixture) { f.stand.body = "<html>ошибка</html>\n" }},
		{name: "the executor never comes up", want: "не ответил за 200ms: ",
			lead: func(t *testing.T, f *exportFixture) { f.stand.server.Close() }},
		{name: "the session needs longer than its deadline", want: "не уложился в 100ms: ",
			lead: func(t *testing.T, f *exportFixture) {
				former := SessionTimeout
				SessionTimeout = 100 * time.Millisecond
				t.Cleanup(func() { SessionTimeout = former })
				f.stand.wait = 400 * time.Millisecond
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExportFixture(t)
			tc.lead(t, f)

			document, warnings, err := f.export()
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(document.Entries) != 0 {
				t.Fatalf("export() = %+v, %v; want ошибка с причиной %q", document, err, tc.want)
			}
			// The term names the container it ran out in.
			if strings.Contains(tc.want, "200ms") || strings.Contains(tc.want, "100ms") {
				if !strings.Contains(err.Error(), exportName) {
					t.Errorf("error = %v; want имя контейнера %s в причине срока", err, exportName)
				}
			}
			if len(warnings) != 0 {
				t.Errorf("предупреждения = %q; want нет: контейнер остановлен и удалён", warnings)
			}
			f.endedWith("kill "+exportName, "inspect "+exportName, "remove "+exportName)
			f.gone()
		})
	}
}

// TestExportSessionRemovesTheStoppedContainerOfTheCallUnderTheNameAndCreatesOnceMore covers the
// name taken by a container of this call that does not run — the export of a former command whose
// executor ended by itself: it is removed by its name and the creation is repeated, once. When
// the second creation fails — Docker fails it, or the name is taken again —, the cause comes back
// and nothing is made a third time.
func TestExportSessionRemovesTheStoppedContainerOfTheCallUnderTheNameAndCreatesOnceMore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string // the state of the container under the name
		refuse func(f *exportFixture, attempt int) error
		stays  bool   // a container is left under the name
		want   string // empty when the export goes on
	}{
		{name: "the container of the export ended", status: "exited"},
		{name: "the container of the export was made but never started", status: "created"},
		{name: "the second creation fails", status: "exited", want: "driver failed",
			refuse: func(_ *exportFixture, attempt int) error {
				if attempt == 2 {
					return &EngineError{Status: http.StatusInternalServerError, Message: "driver failed"}
				}
				return nil
			}},
		{name: "the name is taken again at the second creation", status: "exited", stays: true,
			want: "имя контейнера занято " + exportName,
			refuse: func(f *exportFixture, attempt int) error {
				if attempt == 2 {
					f.containers.occupied(131, "exited") // another container stands under the name by now
				}
				return nil
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExportFixture(t)
			f.containers.occupied(131, tc.status)
			if tc.refuse != nil {
				f.containers.refuse = func(attempt int) error { return tc.refuse(f, attempt) }
			}

			document, warnings, err := f.export()
			events := f.containers.asked()
			// The container under the name is looked at by the name and removed, then made once more.
			if len(events) < 4 || strings.Join(events[:4], "|") !=
				strings.Join([]string{"create " + exportName, "inspect " + exportName, "remove " + exportName,
					"create " + exportName}, "|") || f.containers.creates != 2 {
				t.Fatalf("обращения к Docker = %q, создано %d; want осмотр и удаление по имени, затем второе создание",
					events, f.containers.creates)
			}
			if tc.want == "" {
				if err != nil || document.Header.Session != "ses_7f3a" || len(warnings) != 0 {
					t.Errorf("export() = %+v, %q, %v; want документ после повторного создания", document, warnings, err)
				}
				f.gone()
				return
			}
			if err == nil || !strings.Contains(err.Error(), "контейнер выгрузки не создан: ") ||
				!strings.Contains(err.Error(), tc.want) || len(document.Entries) != 0 || len(warnings) != 0 {
				t.Errorf("export() = %+v, %q, %v; want отказ с причиной %q", document, warnings, err, tc.want)
			}
			if tc.stays {
				if !f.containers.left(exportName) {
					t.Errorf("контейнер, занявший имя при втором создании, исчез; want не тронут")
				}
			} else {
				f.gone() // the stale container is gone, and the refused one was never made
			}
			if got := f.stand.wasAsked(); len(got) != 0 {
				t.Errorf("запросы к исполнителю = %q; want ни одного: контейнер не создан и не запущен", got)
			}
		})
	}
}

// TestExportSessionRefusesTheNameTakenByWhatIsNotOursToRemove covers the name taken by a container
// that is not ours to remove: one of this call that runs — the export of a command still at
// work —, one with another label and one without the label, which counts as another one; and a
// container Docker cannot describe. Each is left as it is — neither killed nor removed nor made
// over —, and the refusal names the cause with ErrNameTaken; the running one names the term after
// which it ends by itself.
func TestExportSessionRefusesTheNameTakenByWhatIsNotOursToRemove(t *testing.T) {
	for _, tc := range []struct {
		name    string
		number  int64  // the label kilo-man.call of the container under the name
		status  string // running, or a state that does not work
		unlabel bool   // the container under the name carries no label
		blind   bool   // Docker cannot describe the container under the name
		want    string
	}{
		{name: "the export of a command still at work", number: 131, status: "running",
			want: "работает выгрузка прежней команды — она завершится сама не позже чем " +
				"через 10 минут после конца последнего запроса; контейнер не тронут"},
		{name: "a container of another call", number: 99, status: "exited",
			want: "контейнер " + exportName + " помечен kilo-man.call=99 вместо номера вызова; контейнер не тронут"},
		{name: "a container without the label", number: 131, status: "exited", unlabel: true,
			want: "контейнер " + exportName + " без метки kilo-man.call; контейнер не тронут"},
		{name: "a container Docker cannot describe", number: 131, status: "exited", blind: true,
			want: "осмотр не удался: Docker Engine API: статус 500: inspect failed; контейнер не тронут"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExportFixture(t)
			f.containers.occupied(tc.number, tc.status)
			if tc.unlabel {
				f.containers.unlabelled = exportName
			}
			f.containers.blind = tc.blind

			document, warnings, err := f.export()
			if err == nil || !errors.Is(err, ErrNameTaken) || len(document.Entries) != 0 || len(warnings) != 0 ||
				!strings.Contains(err.Error(), "контейнер выгрузки не создан: имя контейнера занято "+exportName+": "+
					tc.want) {
				t.Fatalf("export() = %+v, %q, %v; want отказ %v с причиной %q", document, warnings, err, ErrNameTaken, tc.want)
			}
			// One look by the name, and nothing else: the container is as it was.
			want := []string{"create " + exportName, "inspect " + exportName}
			if got := f.containers.asked(); strings.Join(got, "|") != strings.Join(want, "|") ||
				f.containers.creates != 1 {
				t.Errorf("обращения к Docker = %q; want создание и один осмотр по имени: контейнер не тронут", got)
			}
			if running := f.containers.running(exportName); running != (tc.status == "running") {
				t.Errorf("контейнер под именем работает = %v; want %v: его не останавливали и не запускали",
					running, tc.status == "running")
			}
			if got := f.stand.wasAsked(); len(got) != 0 {
				t.Errorf("запросы к исполнителю = %q; want ни одного", got)
			}
		})
	}
}

// TestExportSessionRefusesWhenTheStoppedContainerOfTheCallIsNotRemoved covers the name taken by a
// container of this call that does not run, which Docker then fails to remove: the cause comes
// back, nothing is made over it, and the container stays.
func TestExportSessionRefusesWhenTheStoppedContainerOfTheCallIsNotRemoved(t *testing.T) {
	f := newExportFixture(t)
	f.containers.occupied(131, "exited")
	f.exporter.containers = unremoved{f.containers}

	_, _, err := f.export()
	if err == nil || !errors.Is(err, ErrNameTaken) ||
		!strings.Contains(err.Error(), "не работающий контейнер с меткой вызова не удалён: Docker Engine API: статус 500: removal failed") {
		t.Errorf("export() error = %v; want отказ %v с причиной неудаления", err, ErrNameTaken)
	}
	// The wrapper stands in for the removal itself, so the stand recorded up to the look by name.
	if got := f.containers.asked(); strings.Join(got, "|") != "create "+exportName+"|inspect "+exportName ||
		f.containers.creates != 1 {
		t.Errorf("обращения к Docker = %q; want создание и осмотр по имени, без второго создания", got)
	}
	if !f.containers.left(exportName) {
		t.Errorf("контейнер под именем исчез, хотя удаление не удалось")
	}
}

// TestExportSessionKeepsTheResultWhenTheInspectionDoesNotConfirmTheStop covers the stop of the
// container of the export that the inspection does not confirm: the killed container runs on, or
// another container stands under the name by its label — of another call, or without a label,
// which counts as another one. The result of the request stands — the document, or the cause of
// the executor —, the warning names the container that is not stopped with the cause, and
// nothing is removed. A container of another call is not even killed: the label is checked first.
func TestExportSessionKeepsTheResultWhenTheInspectionDoesNotConfirmTheStop(t *testing.T) {
	const notStopped = "контейнер " + exportName + " не остановлен: "
	const running = notStopped + "контейнер выгрузки " + exportName + " работает"
	for _, tc := range []struct {
		name    string
		survive bool   // the killed container runs on
		foreign string // the label the inspection reports instead of the number
		unlabel string // the name whose inspection reports no label
		refuse  int    // the status the stand refuses the session with; its cause stands instead of the document
		kill    bool   // the kill was sent before the stop was found unconfirmed
		want    string
	}{
		{name: "the killed container runs on", survive: true, kill: true, want: running},
		{name: "the killed container runs on and the executor refused the session", survive: true, kill: true,
			refuse: http.StatusInternalServerError, want: running},
		{name: "the container under the name is of another call", foreign: "99",
			want: notStopped + "контейнер " + exportName + " помечен kilo-man.call=99 вместо номера вызова"},
		{name: "the container under the name has no label", unlabel: exportName,
			want: notStopped + "контейнер " + exportName + " помечен kilo-man.call= вместо номера вызова"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExportFixture(t)
			f.containers.survives = tc.survive
			f.containers.foreign = tc.foreign
			f.containers.unlabelled = tc.unlabel
			f.stand.refusal = tc.refuse

			document, warnings, err := f.export()
			if tc.refuse != 0 {
				if err == nil || !strings.Contains(err.Error(), "ответ 500: хранилище kilo-sqlite недоступно") {
					t.Fatalf("export() error = %v; want причина исполнителя", err)
				}
			} else if err != nil || document.Header.Session != "ses_7f3a" || len(document.Entries) != 2 {
				t.Fatalf("export() = %+v, %v; want документ: результат запроса стоит, что бы ни стало с контейнером",
					document, err)
			}
			if len(warnings) != 1 || warnings[0] != tc.want {
				t.Errorf("предупреждения = %q; want одно %q", warnings, tc.want)
			}
			// Nothing is removed; a container of another call is not even killed.
			untouched := "удаления"
			if !tc.kill {
				untouched = "остановки и удаления"
			}
			for _, event := range f.containers.asked() {
				if strings.HasPrefix(event, "remove") || (!tc.kill && strings.HasPrefix(event, "kill")) {
					t.Errorf("обращения к Docker содержат %q; want без %s: контейнер не нашего вызова не трогают", event,
						untouched)
				}
			}
			if tc.kill && !f.containers.running(exportName) {
				t.Errorf("контейнер выгрузки не работает, хотя осмотр не подтвердил остановку")
			}
			if !f.containers.left(exportName) {
				t.Errorf("контейнер выгрузки удалён, хотя остановка не подтверждена")
			}
		})
	}
}

// TestExportSessionWarnsWhenTheStoppedContainerIsNotRemoved covers a removal Docker fails after
// the inspection confirmed the stop: the document stands, and the warning names the container
// that stays in Docker, stopped.
func TestExportSessionWarnsWhenTheStoppedContainerIsNotRemoved(t *testing.T) {
	f := newExportFixture(t)
	f.exporter.containers = unremoved{f.containers}

	document, warnings, err := f.export()
	if err != nil || document.Header.Session != "ses_7f3a" {
		t.Fatalf("export() = %+v, %v; want документ: удаление не условие результата", document, err)
	}
	want := []string{"контейнер " + exportName + " не удалён: Docker Engine API: статус 500: removal failed"}
	if strings.Join(warnings, "|") != strings.Join(want, "|") {
		t.Errorf("предупреждения = %q; want %q", warnings, want)
	}
	// The wrapper stands in for the removal itself: the stand recorded the stop and the look that
	// confirmed it, and the container stays in Docker, not running.
	f.endedWith("kill "+exportName, "inspect "+exportName)
	if f.containers.running(exportName) || !f.containers.left(exportName) {
		t.Errorf("контейнер %s работает или исчез; want остановленный и оставшийся в Docker", exportName)
	}
}

// TestExportSessionLeavesTheRunningContainerOfTheCallAlone covers the export of a call whose
// container of the call still runs — a snapshot of a role at work, or a call whose stop is not
// confirmed: the container of the export goes under its own name, and the container of the call,
// labelled with the same number, is neither inspected nor stopped.
func TestExportSessionLeavesTheRunningContainerOfTheCallAlone(t *testing.T) {
	f := newExportFixture(t)
	f.containers.set("kilo-man-call-131", true)

	document, warnings, err := f.export()
	if err != nil || document.Header.Session != "ses_7f3a" || len(warnings) != 0 {
		t.Fatalf("export() = %+v, %q, %v; want документ без предупреждений", document, warnings, err)
	}
	if !f.containers.running("kilo-man-call-131") {
		t.Errorf("контейнер вызова kilo-man-call-131 остановлен выгрузкой")
	}
	for _, event := range f.containers.asked() {
		if strings.Contains(event, "kilo-man-call-") {
			t.Errorf("контейнер вызова тронут выгрузкой: %q", event)
		}
	}
	f.gone()
}

// TestExportSessionReturnsTheRefusalsOfDocker covers the failures of Docker at the creation and at
// the start of the container of the export and the absence of the boundary: each comes back with
// its cause and no document. A container that was made but not started is removed all the same;
// nothing is started when nothing was made.
func TestExportSessionReturnsTheRefusalsOfDocker(t *testing.T) {
	t.Run("not created", func(t *testing.T) {
		f := newExportFixture(t)
		f.exporter.containers = uncreated{f.containers}

		document, _, err := f.export()
		if err == nil || !strings.Contains(err.Error(), "контейнер выгрузки не создан: ") ||
			!strings.Contains(err.Error(), "статус 500: driver failed") || len(document.Entries) != 0 {
			t.Fatalf("export() = %+v, %v; want отказ с причиной Docker", document, err)
		}
		// The wrapper stands in for the creation itself: nothing reached the stand.
		if got := f.containers.asked(); len(got) != 0 {
			t.Errorf("обращения к Docker = %q; want ни одного: нечего ни запускать, ни убирать", got)
		}
	})
	t.Run("not started", func(t *testing.T) {
		f := newExportFixture(t)
		f.exporter.containers = unstarted{f.containers}

		document, warnings, err := f.export()
		if err == nil || !strings.Contains(err.Error(), "контейнер выгрузки не запущен: ") ||
			!strings.Contains(err.Error(), "статус 500: driver failed") || len(document.Entries) != 0 {
			t.Fatalf("export() = %+v, %v; want отказ с причиной Docker", document, err)
		}
		if len(warnings) != 0 {
			t.Errorf("предупреждения = %q; want нет: сделанный контейнер убран", warnings)
		}
		// The container was made and never ran: it is inspected and removed without a kill. The
		// wrapper stands in for the start itself, so the stand recorded no start.
		want := []string{"create " + exportName, "inspect " + exportName, "remove " + exportName}
		if got := f.containers.asked(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("обращения к Docker = %q; want создание, осмотр и удаление без остановки", got)
		}
		f.gone()
	})
	t.Run("daemon is not reached", func(t *testing.T) {
		f := newExportFixture(t)
		f.containers.setDown(true)

		_, _, err := f.export()
		if err == nil || !strings.Contains(err.Error(), "контейнер выгрузки не создан: "+errDaemon.Error()) {
			t.Errorf("export() error = %v; want отказ с причиной связи с Docker", err)
		}
		f.endedWith("create " + exportName)
	})
	t.Run("no boundary of the containers", func(t *testing.T) {
		f := newExportFixture(t)
		_, _, err := ExportSession(context.Background(), nil, exportSpec, f.call, f.call.Session, sessionRequest())
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("ExportSession() без границы error = %v; want %v", err, ErrInvalid)
		}
		if _, _, err := ExportSession(context.Background(), f.containers, ExecutorSpec{}, f.call, f.call.Session,
			sessionRequest()); !errors.Is(err, ErrInvalid) {
			t.Errorf("ExportSession() без образа и сети error = %v; want %v", err, ErrInvalid)
		}
	})
}
