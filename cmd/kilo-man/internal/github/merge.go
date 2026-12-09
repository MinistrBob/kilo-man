package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Methods of the merge of a pull request. MergeCommit asks for a merge commit and is the default.
const (
	MergeCommit = "merge"
	MergeSquash = "squash"
	MergeRebase = "rebase"
)

// ErrMergeRefused means GitHub did not merge the pull request and said why: it is not
// mergeable, a rule holds the branch or its HEAD is not the expected one.
var ErrMergeRefused = errors.New("GitHub отклонил запрос мержа")

// ErrMergeUnknown means the outcome of the merge request is not known: no usable answer came
// back. The pull request may be merged, so its state is read before the request is repeated.
var ErrMergeUnknown = errors.New("результат запроса мержа неизвестен")

// ErrMergeMethod means the method is not one of the methods of the merge GitHub knows.
var ErrMergeMethod = fmt.Errorf("%w: метод мержа должен быть одним из %s, %s, %s",
	ErrNotFound, MergeCommit, MergeSquash, MergeRebase)

// NormalizeMergeMethod returns the method GitHub is asked for: MergeCommit for an empty one,
// and ErrMergeMethod for a method GitHub does not know.
func NormalizeMergeMethod(method string) (string, error) {
	switch method = strings.TrimSpace(method); method {
	case "":
		return MergeCommit, nil
	case MergeCommit, MergeSquash, MergeRebase:
		return method, nil
	}
	return "", ErrMergeMethod
}

// Merge asks GitHub to merge the pull request number of the repository owner/name by the
// method, a merge commit by default, only when its HEAD is expectedHead. It returns the commit
// GitHub names as the result of the merge: with a squash it differs from expectedHead. A
// refusal — the pull request is not mergeable, a rule holds the branch or the HEAD is not the
// expected one — is ErrMergeRefused, and nothing was merged. A transport failure, a timeout, a
// failure of the server or an answer that cannot be read is ErrMergeUnknown: the request may
// have been fulfilled. Credentials and a missing pull request are reported as everywhere.
func (c *Client) Merge(ctx context.Context, repo string, number int, expectedHead, method string) (string, error) {
	if number <= 0 {
		return "", fmt.Errorf("%w: номер pull request должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if expectedHead == "" {
		return "", fmt.Errorf("%w: ожидаемый HEAD pull request должен быть заполнен", ErrNotFound)
	}
	how, err := NormalizeMergeMethod(method)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(struct {
		SHA    string `json:"sha"`
		Method string `json:"merge_method"`
	}{expectedHead, how})
	if err != nil {
		return "", fmt.Errorf("%w: не удалось собрать запрос: %v", ErrUnavailable, err)
	}
	status, header, answer, err := c.send(ctx, http.MethodPut, prefix+"/pulls/"+strconv.Itoa(number)+"/merge", body)
	if err != nil {
		// The request may have reached GitHub before the failure: the outcome is not known.
		return "", fmt.Errorf("PR %s#%d: %w: %w", repo, number, ErrMergeUnknown, err)
	}
	switch {
	case status == http.StatusOK:
		var raw struct {
			Merged bool   `json:"merged"`
			SHA    string `json:"sha"`
		}
		if err := json.Unmarshal(answer, &raw); err != nil || !raw.Merged || raw.SHA == "" {
			return "", fmt.Errorf("PR %s#%d: %w: GitHub не назвал коммит результата", repo, number, ErrMergeUnknown)
		}
		return raw.SHA, nil
	case status == http.StatusMethodNotAllowed, status == http.StatusConflict:
		return "", fmt.Errorf("PR %s#%d: %w: %s", repo, number, ErrMergeRefused, answerMessage(answer))
	case status == http.StatusNotFound:
		return "", fmt.Errorf("PR %s#%d: %w", repo, number, ErrNotFound)
	case status == http.StatusUnauthorized:
		return "", fmt.Errorf("%w: статус %d", ErrUnauthorized, status)
	case status == http.StatusForbidden && !rateLimited(header, answer):
		return "", fmt.Errorf("%w: статус %d", ErrUnauthorized, status)
	case status == http.StatusForbidden:
		// The limit stopped the request before GitHub handled it: nothing was merged.
		return "", fmt.Errorf("%w: статус %d, исчерпан лимит запросов", ErrUnavailable, status)
	}
	// A failure of the server or a status the endpoint does not document: the answer says
	// nothing about the pull request, so its state is read before a repeat.
	return "", fmt.Errorf("PR %s#%d: %w: статус %d: %s", repo, number, ErrMergeUnknown, status, answerMessage(answer))
}

// answerMessage returns the message of an error answer of GitHub, or the answer itself when it
// has none, cut to a readable length.
func answerMessage(answer []byte) string {
	var raw struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(answer, &raw); err == nil && strings.TrimSpace(raw.Message) != "" {
		return raw.Message
	}
	text := strings.TrimSpace(string(answer))
	if len(text) > 200 {
		text = text[:200] + "…"
	}
	return text
}
