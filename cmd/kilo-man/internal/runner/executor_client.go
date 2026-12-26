package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// ErrNoCall means the executor does not know the call: it was restarted or never got the call.
// Such a call is unknown, never stopped.
var ErrNoCall = errors.New("исполнителю неизвестен вызов")

// ErrExecutorBusy means the executor refused the call: it knows its number or runs another one.
var ErrExecutorBusy = errors.New("исполнитель занят")

// executorPort is the port of the interface inside the container of the executor.
const executorPort = 8080

// SessionTimeout bounds one request for the export of a session: a session can be big, so the
// request has a deadline of its own, apart from the timeout of the client.
var SessionTimeout = 5 * time.Minute

// ExecutorAddress returns the address of the executor of the call in the internal network: the
// container of the call is reached by its name. A test replaces it to serve the executor of every
// call from an address of its own.
var ExecutorAddress = func(callID int64) string {
	return containerAddress(ContainerName(callID))
}

// ExportAddress returns the address of the executor of the export in the internal network: the
// container of the export of the call is reached by its name. A test replaces it alike.
var ExportAddress = func(callID int64) string {
	return containerAddress(SessionContainerName(callID))
}

// containerAddress is the address of the interface of the executor inside the container of the name.
func containerAddress(name string) string {
	return fmt.Sprintf("http://%s:%d", name, executorPort)
}

// ExecutorClient calls the internal HTTP interface of the executor of one call.
type ExecutorClient struct {
	base   string
	client *http.Client
}

// NewExecutorClient returns the client of the executor at base, such as http://kilo-man-call-12:8080.
// Every request ends within timeout.
func NewExecutorClient(base string, timeout time.Duration) *ExecutorClient {
	return &ExecutorClient{base: strings.TrimRight(base, "/"), client: &http.Client{Timeout: timeout}}
}

// Start posts the call to the executor: it answers at once and runs the call on its own.
// ErrExecutorBusy means the executor refused the call.
func (c *ExecutorClient) Start(ctx context.Context, request CallRequest) (CallState, error) {
	return c.call(ctx, http.MethodPost, "/v1/calls", request)
}

// State returns what the executor knows about the call, or ErrNoCall when it knows nothing.
func (c *ExecutorClient) State(ctx context.Context, id int64) (CallState, error) {
	return c.call(ctx, http.MethodGet, fmt.Sprintf("/v1/calls/%d", id), nil)
}

// Stop asks the executor to cancel the call and returns its final local state, or ErrNoCall.
func (c *ExecutorClient) Stop(ctx context.Context, id int64) (CallState, error) {
	return c.call(ctx, http.MethodPost, fmt.Sprintf("/v1/calls/%d/stop", id), nil)
}

// Session asks the executor of the export — the executor in the mode --sessions-only — for the
// session of the call and returns the document it answered: the header and the entries, the
// header alone with summary. The request ends within SessionTimeout, a deadline of its own. A
// refusal of the executor — 400, 404 or 500 — is an error with the reason of its message, as is
// an answer that is cut off or is no document.
func (c *ExecutorClient) Session(ctx context.Context, session string, request SessionRequest) (
	agentsession.Document, error) {
	path := "/v1/sessions/" + session
	data, err := json.Marshal(request)
	if err != nil {
		return agentsession.Document{}, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(data))
	if err != nil {
		return agentsession.Document{}, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	client := *c.client // the request of a session has the deadline of its own, not the one of the client
	client.Timeout = SessionTimeout
	response, err := client.Do(httpRequest)
	if err != nil {
		return agentsession.Document{}, fmt.Errorf("исполнитель %s: %w", c.base, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusBadRequest {
		body, _ := io.ReadAll(response.Body)
		return agentsession.Document{}, fmt.Errorf("%w: исполнитель отклонил %s: %s", ErrInvalid, path, reason(body))
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		body, _ := io.ReadAll(response.Body)
		return agentsession.Document{}, c.refused(path, response.StatusCode, body)
	}
	document, err := agentsession.Read(response.Body)
	if err != nil {
		return agentsession.Document{}, fmt.Errorf("исполнитель %s: %s: ответ не читается: %w", c.base, path, err)
	}
	return document, nil
}

// call sends one request and reads the state or the refusal of the executor.
func (c *ExecutorClient) call(ctx context.Context, method, path string, body any) (CallState, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return CallState{}, err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return CallState{}, err
	}
	if reader != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.client.Do(request)
	if err != nil {
		return CallState{}, fmt.Errorf("исполнитель %s: %w", c.base, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return CallState{}, fmt.Errorf("исполнитель %s: ответ не читается: %w", c.base, err)
	}
	switch response.StatusCode {
	case http.StatusNotFound:
		return CallState{}, fmt.Errorf("%w: %s", ErrNoCall, path)
	case http.StatusConflict:
		return CallState{}, fmt.Errorf("%w: %s: %s", ErrExecutorBusy, path, reason(data))
	case http.StatusBadRequest:
		return CallState{}, fmt.Errorf("%w: исполнитель отклонил %s: %s", ErrInvalid, path, reason(data))
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return CallState{}, c.refused(path, response.StatusCode, data)
	}
	var state CallState
	if err := json.Unmarshal(data, &state); err != nil {
		return CallState{}, fmt.Errorf("исполнитель %s: %s: ответ не читается: %w", c.base, path, err)
	}
	return state, nil
}

// refused returns the error of an answer that is neither a state nor one of the refusions call
// knows apart: the status with the message of the body.
func (c *ExecutorClient) refused(path string, status int, body []byte) error {
	return fmt.Errorf("исполнитель %s: %s: ответ %d: %s", c.base, path, status, reason(body))
}

// reason reads the message of a refusal; an answer without one comes as it is.
func reason(data []byte) string {
	var refused refusal
	if json.Unmarshal(data, &refused) == nil && refused.Message != "" {
		return refused.Message
	}
	return strings.TrimSpace(string(data))
}
