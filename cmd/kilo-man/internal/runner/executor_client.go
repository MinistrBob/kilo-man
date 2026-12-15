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
)

// ErrNoCall means the executor does not know the call: it was restarted or never got the call.
// Such a call is unknown, never stopped.
var ErrNoCall = errors.New("исполнителю неизвестен вызов")

// ErrExecutorBusy means the executor refused the call: it knows its number or runs another one.
var ErrExecutorBusy = errors.New("исполнитель занят")

// executorPort is the port of the interface inside the container of the executor.
const executorPort = 8080

// ExecutorAddress returns the address of the executor of the call in the internal network: the
// container of the call is reached by its name. A test replaces it to serve the executor of every
// call from an address of its own.
var ExecutorAddress = func(callID int64) string {
	return fmt.Sprintf("http://kilo-man-call-%d:%d", callID, executorPort)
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
		return CallState{}, fmt.Errorf("исполнитель %s: %s: ответ %d: %s", c.base, path, response.StatusCode, reason(data))
	}
	var state CallState
	if err := json.Unmarshal(data, &state); err != nil {
		return CallState{}, fmt.Errorf("исполнитель %s: %s: ответ не читается: %w", c.base, path, err)
	}
	return state, nil
}

// reason reads the message of a refusal; an answer without one comes as it is.
func reason(data []byte) string {
	var refused refusal
	if json.Unmarshal(data, &refused) == nil && refused.Message != "" {
		return refused.Message
	}
	return strings.TrimSpace(string(data))
}
