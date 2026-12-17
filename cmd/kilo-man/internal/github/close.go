package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// State of an issue and the reasons GitHub names for it: a closed issue was closed as
// completed or as not planned, and a reopened one carries the reason reopened while it is open.
const (
	IssueStateOpen   = "open"
	IssueStateClosed = "closed"
	IssueCompleted   = "completed"
	IssueNotPlanned  = "not_planned"
	IssueReopened    = "reopened"
)

// ErrCloseRefused means GitHub did not close the issue and said why: the issue is locked, the
// repository has its issues disabled or the reason of the closing was not accepted. Nothing was
// closed.
var ErrCloseRefused = errors.New("GitHub отклонил закрытие issue")

// ErrCloseUnknown means the outcome of the request to close the issue is not known: no usable
// answer came back. The issue may be closed, so its state is read before the request is
// repeated.
var ErrCloseUnknown = errors.New("результат запроса закрытия issue неизвестен")

// CloseIssue asks GitHub to close the issue number of the repository owner/name as completed —
// the task is done, not cancelled. A refusal is ErrCloseRefused, and nothing was closed. A
// transport failure, a timeout, a failure of the server or an answer that cannot be read — or
// one that does not show the issue closed — is ErrCloseUnknown: the request may have been
// fulfilled. Credentials, a missing issue and an exhausted limit are reported as everywhere: the
// limit stops the request before GitHub handles it.
func (c *Client) CloseIssue(ctx context.Context, repo string, number int) error {
	if number <= 0 {
		return fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		State       string `json:"state"`
		StateReason string `json:"state_reason"`
	}{IssueStateClosed, IssueCompleted})
	if err != nil {
		return fmt.Errorf("%w: не удалось собрать запрос: %v", ErrUnavailable, err)
	}
	status, header, answer, err := c.send(ctx, http.MethodPatch, prefix+"/issues/"+strconv.Itoa(number), body)
	if err != nil {
		// The request may have reached GitHub before the failure: the outcome is not known.
		return fmt.Errorf("issue %s#%d: %w: %w", repo, number, ErrCloseUnknown, err)
	}
	switch {
	case status == http.StatusOK:
		var raw struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(answer, &raw); err != nil || raw.State != IssueStateClosed {
			return fmt.Errorf("issue %s#%d: %w: GitHub не показал issue закрытой", repo, number, ErrCloseUnknown)
		}
		return nil
	case status == http.StatusUnprocessableEntity, status == http.StatusMethodNotAllowed,
		status == http.StatusConflict:
		return fmt.Errorf("issue %s#%d: %w: %s", repo, number, ErrCloseRefused, answerMessage(answer))
	case status == http.StatusNotFound:
		return fmt.Errorf("issue %s#%d: %w", repo, number, ErrNotFound)
	case status == http.StatusUnauthorized:
		return fmt.Errorf("%w: статус %d", ErrUnauthorized, status)
	case status == http.StatusForbidden && !rateLimited(header, answer):
		return fmt.Errorf("%w: статус %d", ErrUnauthorized, status)
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: статус %d, исчерпан лимит запросов", ErrUnavailable, status)
	}
	// A failure of the server or a status the endpoint does not document: the answer says
	// nothing about the issue, so its state is read before a repeat.
	return fmt.Errorf("issue %s#%d: %w: статус %d: %s", repo, number, ErrCloseUnknown, status, answerMessage(answer))
}

// PullRequestCommits returns the messages of the commits of the pull request number of the
// repository owner/name, oldest first, as Git keeps them — the subject with the body. The
// admission reads them for the references that would close an issue when the pull request is
// merged.
func (c *Client) PullRequestCommits(ctx context.Context, repo string, number int) ([]string, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер pull request должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var messages []string
	if err := c.forEachPage(ctx, prefix+"/pulls/"+strconv.Itoa(number)+"/commits", nil, "", func(item json.RawMessage) error {
		var raw struct {
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать коммит: %v", ErrUnavailable, err)
		}
		messages = append(messages, raw.Commit.Message)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("PR %s#%d: коммиты: %w", repo, number, err)
	}
	return messages, nil
}
