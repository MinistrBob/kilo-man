package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// engineAnswer is one canned answer of the stand-in of the Docker Engine API.
type engineAnswer struct {
	status int
	body   string
}

// fakeEngine speaks the protocol of the Docker Engine API for the container of call 12 and
// records every request. An answer set for a path replaces the default one.
type fakeEngine struct {
	mu       sync.Mutex
	requests []string
	answers  map[string]engineAnswer
	server   *httptest.Server
}

const inspected = `{"Id":"abc123","Name":"/kilo-man-call-12","Created":"2026-12-07T16:00:00Z",` +
	`"State":{"Status":"running","Running":true,"Paused":false,"Restarting":false,"Pid":123,"ExitCode":0},` +
	`"Config":{"Labels":{"kilo-man.call":"12","kilo-man.mark":"mark-12","kilo-man.attempt":"3"},` +
	`"Env":["GITHUB_TOKEN=secret"]},"NetworkSettings":{"Networks":{"kilo-man_internal":{"IPAddress":"172.18.0.5"}}}}`

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	engine := &fakeEngine{answers: map[string]engineAnswer{}}
	engine.server = httptest.NewServer(engine)
	t.Cleanup(engine.server.Close)
	return engine
}

// serveUnix serves the same stand-in on a unix socket and returns its path.
func (e *fakeEngine) serveUnix(t *testing.T) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: e}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return socket
}

// refuse makes the path answer with the status and the body.
func (e *fakeEngine) refuse(path string, status int, body string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.answers[path] = engineAnswer{status: status, body: body}
}

// asked returns every request as one line: method, path with query and body.
func (e *fakeEngine) asked() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.requests...)
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	e.requests = append(e.requests, r.Method+" "+r.URL.RequestURI()+" "+string(body))
	answer, custom := e.answers[r.URL.Path]
	e.mu.Unlock()
	if !custom {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			answer = engineAnswer{status: http.StatusCreated, body: `{"Id":"abc123","Warnings":[]}`}
		case strings.HasSuffix(r.URL.Path, "/json"):
			answer = engineAnswer{status: http.StatusOK, body: inspected}
		default:
			answer = engineAnswer{status: http.StatusNoContent}
		}
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write([]byte(answer.body))
}

func TestDockerRunsTheContainerOfTheCallByTheEngineAPI(t *testing.T) {
	engine := newFakeEngine(t)
	docker := NewDocker(engine.server.URL)
	ctx := context.Background()
	spec := ContainerSpec{
		Executor: ExecutorSpec{
			Image:   "kilo-man-executor@sha256:abc",
			User:    "1000:1000",
			Network: "kilo-man_internal",
			Binds:   []string{"/opt/kilo-man/executor/work:/work", "/opt/kilo-man/executor/logs:/var/log/kilo-man:ro"},
			Env:     []string{"GITHUB_TOKEN=secret", "KILO_MAN_VALUE=kept"},
		},
		Call:    12,
		Mark:    "mark-12",
		Attempt: 3,
	}

	id, err := docker.Create(ctx, spec)
	if err != nil || id != "abc123" {
		t.Fatalf("Create() = %q, %v; want ID abc123", id, err)
	}
	asked := engine.asked()
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "POST /containers/create?name=kilo-man-call-12 ") {
		t.Fatalf("запросы Docker = %q; want создание контейнера kilo-man-call-12", asked)
	}
	var created struct {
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
	if err := json.Unmarshal([]byte(strings.Join(strings.Split(asked[0], " ")[2:], " ")), &created); err != nil {
		t.Fatalf("тело создания не читается: %v", err)
	}
	if created.Image != spec.Executor.Image || created.User != "1000:1000" {
		t.Errorf("образ и пользователь = %q, %q; want %q, 1000:1000", created.Image, created.User, spec.Executor.Image)
	}
	if strings.Join(created.Env, "|") != "GITHUB_TOKEN=secret|KILO_MAN_VALUE=kept" {
		t.Errorf("окружение = %q; want KEY=VALUE из env-файла", created.Env)
	}
	wantLabels := `{"kilo-man.attempt":"3","kilo-man.call":"12","kilo-man.mark":"mark-12"}`
	if labels, _ := json.Marshal(created.Labels); string(labels) != wantLabels {
		t.Errorf("метки = %s; want %s", labels, wantLabels)
	}
	if strings.Join(created.Entrypoint, " ") != "kilo-man executor" ||
		strings.Join(created.Cmd, " ") != "--listen :8080 --logs /var/log/kilo-man" || created.WorkingDir != "/work" {
		t.Errorf("Entrypoint = %q, Cmd = %q, WorkingDir = %q; want контракт образа", created.Entrypoint, created.Cmd, created.WorkingDir)
	}
	if strings.Join(created.HostConfig.Binds, "|") != strings.Join(spec.Executor.Binds, "|") ||
		created.HostConfig.NetworkMode != "kilo-man_internal" || created.HostConfig.RestartPolicy.Name != "no" {
		t.Errorf("HostConfig = %+v; want монтирования, сеть %s и RestartPolicy no", created.HostConfig, spec.Executor.Network)
	}
	// The roles work in these containers: they get no capabilities at all and no way to gain
	// them, as the executor template of compose.yml.
	if strings.Join(created.HostConfig.CapDrop, ",") != "ALL" ||
		strings.Join(created.HostConfig.SecurityOpt, ",") != "no-new-privileges:true" {
		t.Errorf("CapDrop = %q, SecurityOpt = %q; want [ALL] и [no-new-privileges:true]",
			created.HostConfig.CapDrop, created.HostConfig.SecurityOpt)
	}
	if _, found := created.NetworkingConfig.EndpointsConfig["kilo-man_internal"]; !found {
		t.Errorf("NetworkingConfig = %+v; want конечная точка kilo-man_internal", created.NetworkingConfig)
	}

	if err := docker.Start(ctx, "kilo-man-call-12"); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	state, err := docker.Inspect(ctx, "kilo-man-call-12")
	if err != nil || state.ID != "abc123" || !state.Running || state.Status != "running" ||
		state.Call != "12" || state.Mark != "mark-12" {
		t.Fatalf("Inspect() = %+v, %v; want работающий контейнер вызова 12", state, err)
	}
	if err := docker.Kill(ctx, "kilo-man-call-12"); err != nil {
		t.Fatalf("Kill() error = %v", err)
	}
	if err := docker.Remove(ctx, "kilo-man-call-12"); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	want := []string{
		"POST /containers/create?name=kilo-man-call-12",
		"POST /containers/kilo-man-call-12/start",
		"GET /containers/kilo-man-call-12/json",
		"POST /containers/kilo-man-call-12/kill?signal=SIGKILL",
		"DELETE /containers/kilo-man-call-12",
	}
	var got []string
	for _, request := range engine.asked() {
		fields := strings.Fields(request)
		got = append(got, fields[0]+" "+fields[1])
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("запросы Docker =\n%s\n; want\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDockerReachesTheDaemonOverTheUnixSocket(t *testing.T) {
	engine := newFakeEngine(t)
	docker := NewDocker(engine.serveUnix(t))
	state, err := docker.Inspect(context.Background(), "kilo-man-call-12")
	if err != nil || !state.Running || state.Call != "12" {
		t.Fatalf("Inspect() через сокет = %+v, %v; want работающий контейнер", state, err)
	}
	// A socket without a daemon is a daemon that was not reached, not a missing container.
	_, err = NewDocker(filepath.Join(t.TempDir(), "absent.sock")).Inspect(context.Background(), "kilo-man-call-12")
	if err == nil || errors.Is(err, ErrContainerMissing) || !strings.Contains(err.Error(), "absent.sock") {
		t.Errorf("Inspect() без демона error = %v; want ошибка связи с путём сокета", err)
	}
}

func TestDockerTellsRefusalsApart(t *testing.T) {
	const name = "kilo-man-call-12"
	// op names the request to the daemon; want is the sentinel the error carries; engine means
	// the daemon refused with its status; broken means the answer could not be read.
	for _, tc := range []struct {
		name   string
		op     string
		path   string
		status int
		body   string
		want   error
		engine bool
		broken bool
	}{
		{name: "name taken", op: "create", path: "/containers/create", status: http.StatusConflict,
			body: `{"message":"Conflict. The container name \"/kilo-man-call-12\" is already in use by container"}`,
			want: ErrNameTaken, engine: true},
		{name: "image missing", op: "create", path: "/containers/create", status: http.StatusNotFound,
			body: `{"message":"No such image: kilo-man-executor@sha256:abc"}`, engine: true},
		{name: "daemon failed on create", op: "create", path: "/containers/create",
			status: http.StatusInternalServerError, body: `{"message":"driver failed"}`, engine: true},
		{name: "start of missing container", op: "start", path: "/containers/" + name + "/start",
			status: http.StatusNotFound, body: `{"message":"No such container"}`,
			want: ErrContainerMissing},
		{name: "start of container that runs already", op: "start", path: "/containers/" + name + "/start",
			status: http.StatusNotModified},
		{name: "inspection of missing container", op: "inspect", path: "/containers/" + name + "/json",
			status: http.StatusNotFound, body: `{"message":"No such container"}`,
			want: ErrContainerMissing},
		{name: "inspection answers a foreign 404", op: "inspect", path: "/containers/" + name + "/json",
			status: http.StatusNotFound, body: `<html><body>Not Found</body></html>`, engine: true},
		{name: "daemon failed on inspection", op: "inspect", path: "/containers/" + name + "/json",
			status: http.StatusInternalServerError, body: `{"message":"plugin failed"}`, engine: true},
		{name: "inspection answers HTML", op: "inspect", path: "/containers/" + name + "/json",
			status: http.StatusOK, body: `<html><body>proxy</body></html>`, broken: true},
		{name: "inspection answers another JSON", op: "inspect", path: "/containers/" + name + "/json",
			status: http.StatusOK, body: `{"message":"ok"}`, broken: true},
		{name: "inspection names an unknown state", op: "inspect", path: "/containers/" + name + "/json",
			status: http.StatusOK, body: `{"Id":"abc123","State":{"Status":"halting","Running":false},"Config":{"Labels":{}}}`,
			broken: true},
		{name: "kill of running container", op: "kill", path: "/containers/" + name + "/kill",
			status: http.StatusNoContent},
		{name: "kill of container that does not run", op: "kill", path: "/containers/" + name + "/kill",
			status: http.StatusConflict, body: `{"message":"container is not running"}`},
		{name: "kill of missing container", op: "kill", path: "/containers/" + name + "/kill",
			status: http.StatusNotFound, body: `{"message":"No such container"}`,
			want: ErrContainerMissing},
		{name: "daemon failed on kill", op: "kill", path: "/containers/" + name + "/kill",
			status: http.StatusInternalServerError, body: `{"message":"cannot kill"}`, engine: true},
		{name: "remove of missing container", op: "remove", path: "/containers/" + name,
			status: http.StatusNotFound, body: `{"message":"No such container"}`,
			want: ErrContainerMissing},
		{name: "remove of running container", op: "remove", path: "/containers/" + name,
			status: http.StatusConflict, body: `{"message":"You cannot remove a running container"}`, engine: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := newFakeEngine(t)
			engine.refuse(tc.path, tc.status, tc.body)
			docker := NewDocker(engine.server.URL)
			ctx := context.Background()
			var err error
			switch tc.op {
			case "create":
				_, err = docker.Create(ctx, ContainerSpec{Call: 12})
			case "start":
				err = docker.Start(ctx, name)
			case "inspect":
				_, err = docker.Inspect(ctx, name)
			case "kill":
				err = docker.Kill(ctx, name)
			case "remove":
				err = docker.Remove(ctx, name)
			}
			var refusal *EngineError
			switch {
			case tc.engine:
				if !errors.As(err, &refusal) || refusal.Status != tc.status ||
					tc.body != "" && refusal.Message != engineMessage([]byte(tc.body)) {
					t.Errorf("error = %v; want отказ Engine API со статусом %d и его сообщением", err, tc.status)
				}
				if errors.Is(err, ErrContainerMissing) {
					t.Errorf("error = %v; отказ со статусом %d не означает, что контейнера нет", err, tc.status)
				}
			case tc.broken:
				if err == nil || errors.Is(err, ErrContainerMissing) || errors.As(err, &refusal) {
					t.Errorf("error = %v; want нечитаемый ответ, отличимый от отсутствия контейнера и от отказа", err)
				}
			case tc.want != nil:
				if !errors.Is(err, tc.want) {
					t.Errorf("error = %v; want %v", err, tc.want)
				}
			case err != nil:
				t.Errorf("error = %v; want успех", err)
			}
		})
	}
	// A daemon that is not reached is neither a missing container nor a confirmation.
	_, err := NewDocker("http://127.0.0.1:1").Inspect(context.Background(), name)
	if err == nil || errors.Is(err, ErrContainerMissing) {
		t.Errorf("Inspect() без демона error = %v; want ошибка связи", err)
	}
}

func TestDockerReportsRestartingContainerAsRunning(t *testing.T) {
	engine := newFakeEngine(t)
	engine.refuse("/containers/kilo-man-call-12/json", http.StatusOK,
		`{"Id":"abc123","State":{"Status":"restarting","Running":false,"Restarting":true},"Config":{"Labels":{"kilo-man.call":"12"}}}`)
	state, err := NewDocker(engine.server.URL).Inspect(context.Background(), "kilo-man-call-12")
	if err != nil || !state.Running || state.Status != "restarting" {
		t.Errorf("Inspect() = %+v, %v; want работающий (перезапускающийся) контейнер", state, err)
	}
}

func TestDockerBoundsTheRequestToTheDaemon(t *testing.T) {
	blocking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-time.After(2 * time.Second)
	}))
	defer blocking.Close()
	docker := NewDocker(blocking.URL)
	docker.client.Timeout = 50 * time.Millisecond
	if _, err := docker.Inspect(context.Background(), "kilo-man-call-12"); err == nil || errors.Is(err, ErrContainerMissing) {
		t.Errorf("Inspect() у молчащего демона error = %v; want ошибка связи", err)
	}
}
