package dispatch

import (
	"fmt"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
)

// coordinator is the account the coordinator writes to GitHub under: the owner of the project,
// whose token the roles work with.
const coordinator = "MinistrBob"

// closeAsk is one request to close the issue of the task the dispatcher sent to GitHub.
type closeAsk struct {
	repo   string
	number int
}

// closed makes GitHub show the issue of the task closed by the account at the moment: the
// state closed with the reason, and the event of the closing at the end of the history.
func (f *fakeGitHub) closed(actor, reason string, at time.Time) {
	f.issue.State, f.issue.StateReason = github.IssueStateClosed, reason
	f.events = append(f.events, github.Event{ID: fmt.Sprintf("CE_%d", len(f.events)+1), Kind: github.EventClosed,
		Actor: actor, At: at})
}

// reopened makes GitHub show the issue of the task opened again by the account at the moment:
// the state open, and the event of the reopening at the end of the history.
func (f *fakeGitHub) reopened(actor string, at time.Time) {
	f.issue.State, f.issue.StateReason = github.IssueStateOpen, github.IssueReopened
	f.events = append(f.events, github.Event{ID: fmt.Sprintf("CE_%d", len(f.events)+1), Kind: github.EventReopened,
		Actor: actor, At: at})
}
