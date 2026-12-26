package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrContainerMissing means Docker has no container of the call: nothing of the call ran.
var ErrContainerMissing = errors.New("контейнер отсутствует в Docker")

// ErrNameTaken means Docker refused to create the container: its name is taken.
var ErrNameTaken = errors.New("имя контейнера занято")

// EngineError is a refusal of the Docker Engine API with its status and message.
type EngineError struct {
	Status  int
	Message string
}

func (e *EngineError) Error() string {
	return fmt.Sprintf("Docker Engine API: статус %d: %s", e.Status, e.Message)
}

// Labels of the container of a call tell it from every other container.
const (
	LabelCall    = "kilo-man.call"
	LabelMark    = "kilo-man.mark"
	LabelAttempt = "kilo-man.attempt"
)

// ContainerName returns the name of the container of the call; the coordinator reaches the
// executor inside by this name in the internal network.
func ContainerName(callID int64) string {
	return fmt.Sprintf("kilo-man-call-%d", callID)
}

// SessionContainerName returns the name of the container of the export of the call: the executor
// in the mode --sessions-only that reads the session of the call for one request. The name is
// apart from the name of the container of the call, so the export neither takes the place of a
// container of a call nor touches one that runs under the same number.
func SessionContainerName(callID int64) string {
	return fmt.Sprintf("kilo-man-session-%d", callID)
}

// The image contract of the executor: ENTRYPOINT kilo-man executor with CMD --listen :8080
// --logs /var/log/kilo-man and the workdir /work. The container of a call runs with the
// hardening of the executor template of compose.yml: no capabilities at all and no way to
// gain them. The container of the export runs the same contract with --sessions-only.
var (
	executorEntrypoint = []string{"kilo-man", "executor"}
	executorCommand    = []string{"--listen", fmt.Sprintf(":%d", executorPort), "--logs", executorLogs}
	exportCommand      = []string{"--listen", fmt.Sprintf(":%d", executorPort), "--logs", executorLogs, "--sessions-only"}
	executorCapDrop    = []string{"ALL"}
	executorSecurity   = []string{"no-new-privileges:true"}
)

const (
	executorLogs    = "/var/log/kilo-man"
	executorWorkdir = "/work"
)

// ExecutorSpec is what every container of a call gets from the coordinator: the image of the
// executor, the user inside it, the internal network, the mounts and the environment of the role.
type ExecutorSpec struct {
	Image   string
	User    string   // uid:gid; empty leaves the user of the image
	Network string   // network of the Compose project
	Binds   []string // host:container[:mode]
	Env     []string // KEY=VALUE, the credentials of the role
}

// ContainerSpec is the container of one call: the executor with the identity of the call. With
// Export it is the container of the export of the call instead (SessionContainerName): the
// executor in the mode --sessions-only, with the image, the user, the network and the mounts of
// the containers of the calls and never the environment of the role — such a container takes no
// call, and the credentials of a task must not reach a plain executor of the network.
type ContainerSpec struct {
	Executor ExecutorSpec
	Call     int64
	Mark     string
	Attempt  int64
	Export   bool
}

// ContainerState is what an inspection tells about the container of a call.
type ContainerState struct {
	ID      string
	Running bool   // the container works: running or restarting
	Status  string // created | running | paused | restarting | exited | dead
	Call    string // label kilo-man.call
	Mark    string // label kilo-man.mark
}

// Containers creates, starts, inspects, stops and removes the containers of the calls.
type Containers interface {
	// Create makes the container of the call — or of its export, by the spec — without starting
	// it and returns the ID Docker gave it. ErrNameTaken means Docker refused the name.
	Create(ctx context.Context, spec ContainerSpec) (string, error)
	Start(ctx context.Context, name string) error
	// Inspect reports the state of the container; ErrContainerMissing when Docker has none.
	Inspect(ctx context.Context, name string) (ContainerState, error)
	// Kill stops the container at once; a container that does not run is left as it is.
	Kill(ctx context.Context, name string) error
	Remove(ctx context.Context, name string) error
}

// dockerSocket is the socket of the Docker daemon on the host.
const dockerSocket = "/var/run/docker.sock"

// dockerTimeout bounds one request to the Docker daemon.
const dockerTimeout = 30 * time.Second

// Docker talks to the Docker Engine API: over the unix socket at address, or over HTTP when
// the address is a URL (a stand-in of the Engine API in tests). The paths carry no version of
// the API: the daemon answers with its current one, checked on Docker 29.9.2 (API 1.56). The
// answers of a daemon of another version may differ; the version goes into the paths then.
type Docker struct {
	address string
	base    string
	client  *http.Client
}

// NewDocker returns the client of the Docker daemon at the socket, such as /var/run/docker.sock.
func NewDocker(address string) *Docker {
	if strings.HasPrefix(address, "http://") || strings.HasPrefix(address, "https://") {
		return &Docker{address: address, base: strings.TrimRight(address, "/"), client: &http.Client{Timeout: dockerTimeout}}
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", address)
		},
	}
	return &Docker{address: address, base: "http://localhost", client: &http.Client{Transport: transport, Timeout: dockerTimeout}}
}

// Create makes the container of the call: the image of the executor with the entrypoint and the
// command of the image contract, the user, the mounts and the environment from the settings of
// the coordinator, the labels of the call, the internal network, a fresh start only, and without
// capabilities or a way to gain them as the executor template of compose.yml. The container of
// the export (Export) is made the same way under its own name, with the command of --sessions-only
// and without the environment of the role, whatever environment the spec brings: the export runs
// no role.
func (d *Docker) Create(ctx context.Context, spec ContainerSpec) (string, error) {
	name := ContainerName(spec.Call)
	body := createBody{
		Image:      spec.Executor.Image,
		User:       spec.Executor.User,
		Env:        spec.Executor.Env,
		Labels:     map[string]string{LabelCall: strconv.FormatInt(spec.Call, 10), LabelMark: spec.Mark, LabelAttempt: strconv.FormatInt(spec.Attempt, 10)},
		Entrypoint: executorEntrypoint,
		Cmd:        executorCommand,
		WorkingDir: executorWorkdir,
		HostConfig: hostConfig{
			Binds:         spec.Executor.Binds,
			NetworkMode:   spec.Executor.Network,
			RestartPolicy: restartPolicy{Name: "no"},
			CapDrop:       executorCapDrop,
			SecurityOpt:   executorSecurity,
		},
	}
	if spec.Export {
		name, body.Env, body.Cmd = SessionContainerName(spec.Call), nil, exportCommand
	}
	if spec.Executor.Network != "" {
		body.NetworkingConfig = &networkingConfig{EndpointsConfig: map[string]endpointConfig{spec.Executor.Network: {}}}
	}
	status, data, err := d.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), body)
	if err != nil {
		return "", err
	}
	if err := refused(status, data, false); err != nil {
		if status == http.StatusConflict {
			return "", fmt.Errorf("%w %s: %w", ErrNameTaken, name, err)
		}
		return "", err
	}
	var created struct {
		ID       string   `json:"Id"`
		Warnings []string `json:"Warnings"`
	}
	if err := json.Unmarshal(data, &created); err != nil || created.ID == "" {
		return "", fmt.Errorf("Docker не назвал ID контейнера %s: ответ %q", name, data)
	}
	return created.ID, nil
}

// Start starts the created container. A container that runs already is left as it is.
func (d *Docker) Start(ctx context.Context, name string) error {
	status, data, err := d.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/start", nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotModified {
		return nil // the container runs already
	}
	return refused(status, data, true)
}

// Inspect reads the state of the container and the labels that tell the call.
func (d *Docker) Inspect(ctx context.Context, name string) (ContainerState, error) {
	status, data, err := d.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil)
	if err != nil {
		return ContainerState{}, err
	}
	if err := refused(status, data, true); err != nil {
		return ContainerState{}, err
	}
	var inspected struct {
		ID    string `json:"Id"`
		State struct {
			Status     string
			Running    bool
			Restarting bool
		}
		Config struct {
			Labels map[string]string
		}
	}
	if err := json.Unmarshal(data, &inspected); err != nil {
		return ContainerState{}, fmt.Errorf("Docker не описал контейнер %s: %w", name, err)
	}
	// An answer of another shape must not pass for a container that does not run.
	if inspected.ID == "" || !knownStatus(inspected.State.Status) {
		return ContainerState{}, fmt.Errorf("Docker не описал контейнер %s: ответ %q", name, data)
	}
	return ContainerState{ID: inspected.ID, Running: inspected.State.Running || inspected.State.Restarting,
		Status: inspected.State.Status, Call: inspected.Config.Labels[LabelCall], Mark: inspected.Config.Labels[LabelMark]}, nil
}

// knownStatus reports whether Docker named a state it documents for a container.
func knownStatus(status string) bool {
	switch status {
	case "created", "running", "paused", "restarting", "exited", "dead":
		return true
	}
	return false
}

// Kill sends SIGKILL to the container. A container that does not run is left as it is.
func (d *Docker) Kill(ctx context.Context, name string) error {
	status, data, err := d.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(name)+"/kill?signal=SIGKILL", nil)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		return nil // the container does not run
	}
	return refused(status, data, true)
}

// Remove deletes the container; a running one is refused by Docker.
func (d *Docker) Remove(ctx context.Context, name string) error {
	status, data, err := d.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	return refused(status, data, true)
}

// do sends one request to the Engine API and returns the status and the body. An error means
// the daemon was not reached or did not answer.
func (d *Docker) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, d.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if reader != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := d.client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("Docker %s: %w", d.address, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("Docker %s: ответ не читается: %w", d.address, err)
	}
	return response.StatusCode, data, nil
}

// refused turns the status of the Engine API into an error; missing tells whether a 404 may
// mean that the container is gone. It means so only when the daemon itself says it: a 404 with
// another body, as from a proxy in front of Docker, is a refusal and never a confirmation.
func refused(status int, data []byte, missing bool) error {
	message, engine := engineRefusal(data)
	switch {
	case status >= 200 && status <= 299:
		return nil
	case status == http.StatusNotFound && missing && engine:
		return fmt.Errorf("%w: %s", ErrContainerMissing, message)
	}
	return &EngineError{Status: status, Message: message}
}

// engineRefusal reads the error of the Engine API in the body of an answer. engine tells whether
// the body is such an error at all; another body comes as it is.
func engineRefusal(data []byte) (message string, engine bool) {
	var reported struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &reported) != nil || reported.Message == "" {
		return strings.TrimSpace(string(data)), false
	}
	return reported.Message, true
}

// engineMessage reads the message of an error of the Engine API; another body comes as it is.
func engineMessage(data []byte) string {
	message, _ := engineRefusal(data)
	return message
}

// createBody is the body of POST /containers/create.
type createBody struct {
	Image            string            `json:"Image"`
	User             string            `json:"User,omitempty"`
	Env              []string          `json:"Env,omitempty"`
	Labels           map[string]string `json:"Labels"`
	Entrypoint       []string          `json:"Entrypoint"`
	Cmd              []string          `json:"Cmd"`
	WorkingDir       string            `json:"WorkingDir"`
	HostConfig       hostConfig        `json:"HostConfig"`
	NetworkingConfig *networkingConfig `json:"NetworkingConfig,omitempty"`
}

type hostConfig struct {
	Binds         []string      `json:"Binds,omitempty"`
	NetworkMode   string        `json:"NetworkMode,omitempty"`
	RestartPolicy restartPolicy `json:"RestartPolicy"`
	CapDrop       []string      `json:"CapDrop,omitempty"`
	SecurityOpt   []string      `json:"SecurityOpt,omitempty"`
}

type restartPolicy struct {
	Name string `json:"Name"`
}

type networkingConfig struct {
	EndpointsConfig map[string]endpointConfig `json:"EndpointsConfig"`
}

type endpointConfig struct{}
