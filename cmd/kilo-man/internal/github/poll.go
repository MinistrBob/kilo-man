package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// Kinds of the events of an issue the poll of the ready label reads, and of the closing of an
// issue the dispatcher confirms.
const (
	// EventLabeled is the event of a label put on the issue.
	EventLabeled = "labeled"
	// EventUnlabeled is the event of a label taken off the issue.
	EventUnlabeled = "unlabeled"
	// EventBlockedByAdded is the event of a predecessor put on the issue.
	EventBlockedByAdded = "blocked_by_added"
	// EventBlockedByRemoved is the event of a predecessor taken off the issue.
	EventBlockedByRemoved = "blocked_by_removed"
	// EventClosed is the event of the issue closed.
	EventClosed = "closed"
	// EventReopened is the event of a closed issue opened again.
	EventReopened = "reopened"
)

// Event is one event of the history of an issue as GitHub keeps it. ID identifies it, Kind
// is the name GitHub gives the event, Actor the login of the account that caused it, Label
// the name of the label of an event about a label, Subject the number of the predecessor of
// an event about the dependencies of the issue — 0 for the other events —, and At the time
// it happened.
type Event struct {
	ID      string
	Kind    string
	Actor   string
	Label   string
	Subject int
	At      time.Time
}

// incomplete makes the answer of GitHub unusable: something the poll needs to check is
// missing from it. GitHub answered; asking again would answer the same.
func incomplete(what string) error {
	return fmt.Errorf("%w: неполный ответ: %s", ErrUnverifiable, what)
}

// listIssue reads one item of a list of issues, as GitHub answers it, and leaves a pull
// request out: pull requests carry labels too and are not issues of the work.
func listIssue(item json.RawMessage, what string) (Issue, bool, error) {
	var raw issueShape
	if err := json.Unmarshal(item, &raw); err != nil {
		return Issue{}, false, fmt.Errorf("%w: не удалось разобрать %s: %v", ErrUnavailable, what, err)
	}
	if raw.PullRequest != nil {
		return Issue{}, true, nil
	}
	if raw.ID == "" || raw.Number < 1 || raw.URL == "" {
		return Issue{}, false, incomplete(what + " без идентичности, номера или ссылки")
	}
	issue, err := issueOf(&raw)
	if err != nil {
		return Issue{}, false, err
	}
	issue.RepoID = raw.Repository.ID
	return issue, false, nil
}

// LabeledIssues lists the open issues of the repository owner/name that carry the label,
// oldest first, page by page: the whole list, whatever milestone the issues belong to and
// however old they are. The items of the list name no repository: Issue does.
func (c *Client) LabeledIssues(ctx context.Context, repo, label string) ([]Issue, error) {
	if label == "" {
		return nil, fmt.Errorf("%w: имя метки пусто", ErrNotFound)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	query := url.Values{"state": {"open"}, "labels": {label}, "sort": {"created"}, "direction": {"asc"}}
	var issues []Issue
	err = c.forEachPage(ctx, prefix+"/issues", query, "", func(item json.RawMessage) error {
		issue, pull, err := listIssue(item, "issue списка")
		if err != nil || pull {
			return err
		}
		issues = append(issues, issue)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("открытые issues с меткой %q репозитория %s: %w", label, repo, err)
	}
	return issues, nil
}

// IssueLabels lists the names of the labels of the issue number of the repository
// owner/name, page by page: the labels the issue carries at the moment of the request.
func (c *Client) IssueLabels(ctx context.Context, repo string, number int) ([]string, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var labels []string
	err = c.forEachPage(ctx, prefix+"/issues/"+strconv.Itoa(number)+"/labels", nil, "", func(item json.RawMessage) error {
		var raw struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать метку: %v", ErrUnavailable, err)
		}
		if raw.Name == "" {
			return incomplete("метка без имени")
		}
		labels = append(labels, raw.Name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("метки issue %s#%d: %w", repo, number, err)
	}
	if labels == nil {
		// GitHub answered an empty list: the issue has no label, and that is an answer.
		labels = []string{}
	}
	return labels, nil
}

// IssueEvents lists the events of the issue number of the repository owner/name in the order
// GitHub keeps them, oldest first, page by page. The order is checked, not assumed: the time
// of an event that is earlier than the time of the one before it makes the answer
// unverifiable, as an event without an identity or without a time that parses does.
func (c *Client) IssueEvents(ctx context.Context, repo string, number int) ([]Event, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var events []Event
	err = c.forEachPage(ctx, prefix+"/issues/"+strconv.Itoa(number)+"/events", nil, "", func(item json.RawMessage) error {
		var raw struct {
			ID    string `json:"node_id"`
			Event string `json:"event"`
			Actor struct {
				Login string `json:"login"`
			} `json:"actor"`
			Label struct {
				Name string `json:"name"`
			} `json:"label"`
			BlockedBy struct {
				Number int `json:"number"`
			} `json:"blocked_by"`
			CreatedAt string `json:"created_at"`
		}
		if err := json.Unmarshal(item, &raw); err != nil {
			return fmt.Errorf("%w: не удалось разобрать событие: %v", ErrUnavailable, err)
		}
		if raw.ID == "" || raw.Event == "" || raw.CreatedAt == "" {
			return incomplete("событие без идентичности, вида или времени")
		}
		if (raw.Event == EventBlockedByAdded || raw.Event == EventBlockedByRemoved) && raw.BlockedBy.Number < 1 {
			return incomplete("событие зависимости без предшественника")
		}
		at, err := time.Parse(time.RFC3339, raw.CreatedAt)
		if err != nil {
			return incomplete("время события не разобралось: " + raw.CreatedAt)
		}
		events = append(events, Event{ID: raw.ID, Kind: raw.Event, Actor: raw.Actor.Login, Label: raw.Label.Name,
			Subject: raw.BlockedBy.Number, At: at})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("события issue %s#%d: %w", repo, number, err)
	}
	for i := 1; i < len(events); i++ {
		if events[i].At.Before(events[i-1].At) {
			return nil, fmt.Errorf("события issue %s#%d: %w: неполный ответ: события идут не по времени — %s в %s раньше "+
				"предыдущего в %s", repo, number, ErrUnverifiable, events[i].Kind, events[i].At.Format(time.RFC3339),
				events[i-1].At.Format(time.RFC3339))
		}
	}
	return events, nil
}

// BlockedBy lists the issues the issue number of the repository owner/name is blocked by,
// page by page, with the identity of their repository and of the issue, the number and the
// state as GitHub answers them.
func (c *Client) BlockedBy(ctx context.Context, repo string, number int) ([]Issue, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: номер issue должен быть положительным, получен %d", ErrNotFound, number)
	}
	prefix, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var blockers []Issue
	err = c.forEachPage(ctx, prefix+"/issues/"+strconv.Itoa(number)+"/dependencies/blocked_by", nil, "",
		func(item json.RawMessage) error {
			issue, _, err := listIssue(item, "предшественник")
			if err != nil {
				return err
			}
			if issue.State == "" {
				return incomplete("предшественник без состояния")
			}
			blockers = append(blockers, issue)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("предшественники issue %s#%d: %w", repo, number, err)
	}
	return blockers, nil
}

// HasLabel reports whether the names are the list of labels GitHub answered and it carries
// the label, by the exact name. A list that is nil is no answer: the labels of the issue
// could not be read, and that does not mean the issue has none.
func HasLabel(names []string, label string) bool {
	return names != nil && slices.Contains(names, label)
}
