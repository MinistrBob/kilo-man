// Package github reads the issue and pull request data the coordinator relies on.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound means GitHub answered that the repository or the issue does not exist.
var ErrNotFound = errors.New("объект отсутствует в GitHub")

// ErrUnauthorized means GitHub refused the credentials.
var ErrUnauthorized = errors.New("доступ к GitHub не разрешён")

// ErrUnavailable means no usable answer came from GitHub.
var ErrUnavailable = errors.New("GitHub недоступен")

// ErrUnverifiable means that GitHub answered, but the answer does not let what was asked be
// checked: an item of it lacks what the check needs or contradicts itself. Unlike
// ErrUnavailable it is not a failure of the request: asking again answers the same, and the
// caller decides what to do with the one item that cannot be checked.
var ErrUnverifiable = errors.New("ответ GitHub не позволяет проверить")

// Issue is one prepared issue with the identity SQLite uses. State is open or closed as
// GitHub answers it, StateReason the reason GitHub names for the state of a closed issue —
// completed or not_planned —, and Author the login of the account that created the issue; the
// three are empty when the answer carries none. UpdatedAt is the time GitHub names for the last
// change of the issue, zero when the answer names none; it is not printed by the commands. The
// items of the lists of issues name no repository.
type Issue struct {
	RepoID      string    `json:"repo_id"`
	IssueID     string    `json:"issue_id"`
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	URL         string    `json:"url"`
	State       string    `json:"state"`
	StateReason string    `json:"state_reason"`
	Author      string    `json:"author"`
	UpdatedAt   time.Time `json:"-"`
}

// Client calls the GitHub REST API.
type Client struct {
	api   string
	http  *http.Client
	token string
}

// NewClient returns a client for apiURL, the base URL of the GitHub REST API.
func NewClient(apiURL string, httpClient *http.Client) *Client {
	return &Client{api: strings.TrimRight(apiURL, "/"), http: httpClient}
}

// WithToken returns the client that sends token as the bearer of every request. Without a token
// the requests are anonymous: GitHub serves them under the limit of the anonymous access and
// refuses every write, such as the merge of a pull request or a label on an issue.
func (c *Client) WithToken(token string) *Client {
	c.token = token
	return c
}

// Issue reads the issue number from the repository owner/name.
func (c *Client) Issue(ctx context.Context, repo string, number int) (Issue, error) {
	if number <= 0 {
		return Issue{}, fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return Issue{}, err
	}

	var repository struct {
		ID string `json:"node_id"`
	}
	if err := c.get(ctx, prefix, &repository); err != nil {
		return Issue{}, fmt.Errorf("репозиторий %s: %w", repo, err)
	}
	if repository.ID == "" {
		return Issue{}, fmt.Errorf("репозиторий %s: %w: неполный ответ", repo, ErrUnavailable)
	}
	issue, err := c.issueAt(ctx, prefix, repo, number)
	if err != nil {
		return Issue{}, err
	}
	issue.RepoID = repository.ID
	return issue, nil
}

// IssueState reads the issue number from the repository owner/name with one request: whether it
// is open or closed and the reason GitHub names for the state of a closed one. The repository is
// not read, so RepoID stays empty: Issue gives it.
func (c *Client) IssueState(ctx context.Context, repo string, number int) (Issue, error) {
	if number <= 0 {
		return Issue{}, fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return Issue{}, err
	}
	return c.issueAt(ctx, prefix, repo, number)
}

// issueAt reads the issue number under the API path prefix of the repository owner/name and
// checks the answer, as Issue and IssueState do.
func (c *Client) issueAt(ctx context.Context, prefix, repo string, number int) (Issue, error) {
	raw, err := readIssue(c, ctx, prefix+"/issues/"+strconv.Itoa(number))
	if err != nil {
		return Issue{}, fmt.Errorf("issue %s#%d: %w", repo, number, err)
	}
	if raw.PullRequest != nil {
		return Issue{}, fmt.Errorf("issue %s#%d: %w: по этому номеру находится pull request", repo, number, ErrNotFound)
	}
	issue, err := issueOf(raw)
	if err != nil {
		return Issue{}, fmt.Errorf("issue %s#%d: %w", repo, number, err)
	}
	if issue.IssueID == "" || issue.Number != number || issue.URL == "" {
		return Issue{}, fmt.Errorf("issue %s#%d: %w: неполный ответ", repo, number, ErrUnavailable)
	}
	return issue, nil
}

func (c *Client) get(ctx context.Context, path string, target any) error {
	return c.do(ctx, http.MethodGet, path, nil, target)
}

// issueShape is the shape of an issue in the answers of GitHub: the one issue and the items
// of its lists. Repository is named by the items of the list of the blockers of an issue
// alone.
type issueShape struct {
	ID          string          `json:"node_id"`
	Number      int             `json:"number"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	URL         string          `json:"html_url"`
	State       string          `json:"state"`
	StateReason string          `json:"state_reason"`
	UpdatedAt   string          `json:"updated_at"`
	PullRequest json.RawMessage `json:"pull_request"`
	Repository  struct {
		ID string `json:"node_id"`
	} `json:"repository"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

// readIssue reads the issue at path, as GitHub answers it.
func readIssue(c *Client, ctx context.Context, path string) (*issueShape, error) {
	var raw issueShape
	if err := c.get(ctx, path, &raw); err != nil {
		return nil, err
	}
	return &raw, nil
}

// issueOf turns the shape of the answer into the issue. UpdatedAt stays zero when the answer
// names no time, and a time that does not parse makes the answer incomplete.
func issueOf(raw *issueShape) (Issue, error) {
	issue := Issue{IssueID: raw.ID, Number: raw.Number, Title: raw.Title, Body: raw.Body, URL: raw.URL,
		State: raw.State, StateReason: raw.StateReason, Author: raw.User.Login}
	if raw.UpdatedAt == "" {
		return issue, nil
	}
	at, err := time.Parse(time.RFC3339, raw.UpdatedAt)
	if err != nil {
		return Issue{}, fmt.Errorf("%w: не удалось разобрать время изменения issue: %v", ErrUnavailable, err)
	}
	issue.UpdatedAt = at
	return issue, nil
}

// post sends the JSON body to path and reads the answer into target.
func (c *Client) post(ctx context.Context, path string, body []byte, target any) error {
	return c.do(ctx, http.MethodPost, path, body, target)
}

func (c *Client) do(ctx context.Context, method, path string, sent []byte, target any) error {
	status, header, body, err := c.send(ctx, method, path, sent)
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusOK || status == http.StatusNoContent:
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusUnauthorized:
		return fmt.Errorf("%w: статус %d", ErrUnauthorized, status)
	case status == http.StatusForbidden && !rateLimited(header, body):
		return fmt.Errorf("%w: статус %d", ErrUnauthorized, status)
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: статус %d, исчерпан лимит запросов", ErrUnavailable, status)
	default:
		return fmt.Errorf("%w: статус %d", ErrUnavailable, status)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		// An answer without a body, such as the one of a deletion, carries nothing to read.
		return nil
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("%w: не удалось разобрать ответ: %v", ErrUnavailable, err)
	}
	return nil
}

// send performs the request to path with the headers of the API and the JSON body sent, nil
// for none, and returns the status with the headers and the body of the answer. A request that
// did not reach GitHub or whose answer could not be read is ErrUnavailable.
func (c *Client) send(ctx context.Context, method, path string, sent []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, bytes.NewReader(sent))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if sent != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return resp.StatusCode, resp.Header, body, nil
}

// repoPath returns the escaped API path of the repository owner/name.
func repoPath(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return "", fmt.Errorf("%w: ожидался репозиторий в виде owner/name, получен %q", ErrNotFound, repo)
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}

// pageSize is the number of items of one page of a list of GitHub, the most it answers.
const pageSize = 100

// forEachPage reads the list at path, query being its fixed parameters, page by page
// of pageSize items and hands every item to fn in order. wrapper names the field that keeps
// the list in the answer, or is empty when the answer is the list itself. It stops at the
// first short page.
func (c *Client) forEachPage(ctx context.Context, path string, query url.Values, wrapper string, fn func(json.RawMessage) error) error {
	parameters := url.Values{}
	for name, values := range query {
		parameters[name] = values
	}
	parameters.Set("per_page", strconv.Itoa(pageSize))
	for page := 1; ; page++ {
		parameters.Set("page", strconv.Itoa(page))
		var answer json.RawMessage
		if err := c.get(ctx, path+"?"+parameters.Encode(), &answer); err != nil {
			return err
		}
		items, err := listItems(answer, wrapper)
		if err != nil {
			return fmt.Errorf("%w: не удалось разобрать ответ: %v", ErrUnavailable, err)
		}
		for _, item := range items {
			if err := fn(item); err != nil {
				return err
			}
		}
		if len(items) < pageSize {
			return nil
		}
	}
}

// listItems returns the list of one page of a list answer. The comments and reviews of a
// pull request are answered by the array itself. The Actions lists wrap the array into an
// object with its count, where the array sits under wrapper, workflow_runs or jobs.
func listItems(answer json.RawMessage, wrapper string) ([]json.RawMessage, error) {
	if wrapper != "" {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(answer, &object); err != nil {
			return nil, err
		}
		if answer = object[wrapper]; answer == nil {
			return nil, fmt.Errorf("в ответе нет поля %q", wrapper)
		}
	}
	var items []json.RawMessage
	return items, json.Unmarshal(answer, &items)
}

// rateLimited reports an exhausted GitHub limit, which GitHub signals with 403.
func rateLimited(header http.Header, body []byte) bool {
	return header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != "" ||
		strings.Contains(strings.ToLower(string(body)), "rate limit")
}
