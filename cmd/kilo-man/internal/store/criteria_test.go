package store

import (
	"context"
	"errors"
	"testing"
)

// TestAcceptIssueBodyKeepsTheEditedCriteriaOfTheAttempt covers the body of the issue the attempt
// works by after the owner decided to look the plan and the verdict through by the edited
// criteria: the attempt keeps the new body over the reopening of the database, and nothing
// without an attempt or a body is accepted.
func TestAcceptIssueBodyKeepsTheEditedCriteriaOfTheAttempt(t *testing.T) {
	st, path := open(t)
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, issue("R_kgDOB", "I_14", 14, "Правка критериев"), 1)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	attempt, task := reserved.Attempt.ID, reserved.Task.ID
	const edited = "## Критерии приёмки\n\n- [ ] новый критерий"
	if err := st.AcceptIssueBody(ctx, attempt, edited); err != nil {
		t.Fatalf("AcceptIssueBody() error = %v", err)
	}
	if got, err := st.ActiveAttempt(ctx, task); err != nil || got.IssueBody != edited {
		t.Errorf("ActiveAttempt().IssueBody = %q, %v; want %q", got.IssueBody, err, edited)
	}
	for name, call := range map[string]func() error{
		"no attempt": func() error { return st.AcceptIssueBody(ctx, 0, edited) },
		"no body":    func() error { return st.AcceptIssueBody(ctx, attempt, "") },
		"not there":  func() error { return st.AcceptIssueBody(ctx, attempt+99, edited) },
	} {
		want := ErrInvalid
		if name == "not there" {
			want = ErrNotFound
		}
		if err := call(); !errors.Is(err, want) {
			t.Errorf("%s: error = %v; want %v", name, err, want)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("Open() после перезапуска error = %v", err)
	}
	defer again.Close()
	if got, err := again.ActiveAttempt(ctx, task); err != nil || got.IssueBody != edited {
		t.Errorf("ActiveAttempt() после перезапуска = %q, %v; want %q", got.IssueBody, err, edited)
	}
}
