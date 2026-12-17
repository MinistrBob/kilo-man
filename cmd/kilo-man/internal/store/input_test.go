package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// inputAt is a time of the tests of the inputs, without the reading of the monotonic clock.
var inputAt = time.Date(2026, 12, 16, 16, 0, 29, 0, time.UTC)

// TestSaveInputKeepsTheLastDecisionOfTheIssueAndTheLabel covers the record of an input: one
// for an issue and a label, replaced by the decision of the next poll, kept by another label
// of the same issue, and read after the database is opened again.
func TestSaveInputKeepsTheLastDecisionOfTheIssueAndTheLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "km.sqlite")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	ctx := context.Background()
	blocked := Input{RepoID: "R_kgDOB", IssueID: "I_7", Number: 7, Label: "status:ready", State: InputBlocked,
		Reason: "метку поставил посторонний stranger", Revision: "", EventID: "LE_1", EventAt: inputAt, Actor: "stranger"}
	if err := st.SaveInput(ctx, blocked); err != nil {
		t.Fatalf("SaveInput() error = %v", err)
	}
	got, err := st.Input(ctx, "R_kgDOB", "I_7", "status:ready")
	if err != nil || got.State != InputBlocked || got.Reason != blocked.Reason || got.EventID != "LE_1" ||
		got.Actor != "stranger" || got.Number != 7 || got.Label != "status:ready" || got.AttemptID != 0 ||
		!got.EventAt.Equal(inputAt) || got.UpdatedAt.IsZero() || time.Since(got.UpdatedAt) > time.Minute {
		t.Errorf("Input() = %+v, %v; want заблокированный вход с причиной и событием", got, err)
	}

	// The next poll of the same issue and label replaces the decision; another label stands apart.
	reserved := Input{RepoID: "R_kgDOB", IssueID: "I_7", Number: 7, Label: "status:ready", State: InputReserved,
		Revision: "a8614002f2d2fbf3a2cfbc0e3b1f8d1c", EventID: "LE_2", EventAt: inputAt.Add(time.Minute), Actor: "MinistrBob",
		AttemptID: 4}
	if err := st.SaveInput(ctx, reserved); err != nil {
		t.Fatalf("SaveInput() повторно error = %v", err)
	}
	other := reserved
	other.Label, other.State, other.AttemptID = "urgent", InputCancelled, 0
	other.Reason = "метка urgent снята до резерва"
	if err := st.SaveInput(ctx, other); err != nil {
		t.Fatalf("SaveInput() другой метки error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	t.Cleanup(func() { reopened.Close() })
	got, err = reopened.Input(ctx, "R_kgDOB", "I_7", "status:ready")
	if err != nil || got.State != InputReserved || got.Reason != "" || got.AttemptID != 4 || got.EventID != "LE_2" ||
		got.Actor != "MinistrBob" || got.Revision != reserved.Revision || !got.EventAt.Equal(inputAt.Add(time.Minute)) {
		t.Errorf("Input() после перезапуска = %+v, %v; want %+v", got, err, reserved)
	}
	if second, err := reopened.Input(ctx, "R_kgDOB", "I_7", "urgent"); err != nil || second.State != InputCancelled ||
		second.Reason != other.Reason || second.AttemptID != 0 {
		t.Errorf("Input() другой метки = %+v, %v; want %+v", second, err, other)
	}
}

// TestSaveInputRefusesWhatIsNotAnInput covers the records that cannot be stored: a missing
// identity, number, label or state, a state that is not known, a reserve without an attempt
// and a refusal with one. Nothing is stored by a refusal.
func TestSaveInputRefusesWhatIsNotAnInput(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "km.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	valid := Input{RepoID: "R_kgDOB", IssueID: "I_7", Number: 7, Label: "status:ready", State: InputBlocked,
		Reason: "причина"}
	for _, tc := range []struct {
		name   string
		change func(in *Input)
	}{
		{name: "without the repository", change: func(in *Input) { in.RepoID = "" }},
		{name: "without the issue", change: func(in *Input) { in.IssueID = "" }},
		{name: "without the number", change: func(in *Input) { in.Number = 0 }},
		{name: "without the label", change: func(in *Input) { in.Label = "" }},
		{name: "without the state", change: func(in *Input) { in.State = "" }},
		{name: "state that is not known", change: func(in *Input) { in.State = "started" }},
		{name: "reserve without an attempt", change: func(in *Input) { in.State = InputReserved }},
		{name: "cancelled with an attempt", change: func(in *Input) { in.State, in.AttemptID = InputCancelled, 3 }},
		{name: "negative attempt", change: func(in *Input) { in.AttemptID = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			tc.change(&in)
			if err := st.SaveInput(ctx, in); !errors.Is(err, ErrInvalid) {
				t.Errorf("SaveInput(%+v) error = %v; want %v", in, err, ErrInvalid)
			}
		})
	}
	if _, err := st.Input(ctx, "R_kgDOB", "I_7", "status:ready"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Input() после отказов = %v; want %v: отказы ничего не хранят", err, ErrNotFound)
	}
	for _, tc := range []struct{ repo, issue, label string }{{"", "I_7", "status:ready"}, {"R_kgDOB", "", "l"}, {"R", "I", ""}} {
		if _, err := st.Input(ctx, tc.repo, tc.issue, tc.label); !errors.Is(err, ErrInvalid) {
			t.Errorf("Input(%q, %q, %q) error = %v; want %v", tc.repo, tc.issue, tc.label, err, ErrInvalid)
		}
	}
}

// TestUpdateOfTheM1DatabaseGetsTheInputs covers the migration of the inputs: the copy of the
// database of M1 gets the table by version 2, the record of a decision survives the next
// opening, and the connection for reading only accepts the updated database.
func TestUpdateOfTheM1DatabaseGetsTheInputs(t *testing.T) {
	path := copyOfTheM1Database(t)
	ctx := context.Background()
	updated, err := Open(path)
	if err != nil {
		t.Fatalf("Open() базы M1 error = %v", err)
	}
	in := Input{RepoID: "R_kgDOB", IssueID: "I_11", Number: 11, Label: "status:ready", State: InputReserved,
		Revision: "bbbb", EventID: "LE_9", EventAt: inputAt, Actor: "MinistrBob", AttemptID: 1}
	if err := updated.SaveInput(ctx, in); err != nil {
		t.Fatalf("SaveInput() после обновления error = %v", err)
	}
	if err := updated.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	last, err := Open(path)
	if err != nil {
		t.Fatalf("Open() повторно error = %v", err)
	}
	t.Cleanup(func() { last.Close() })
	if got, err := last.Input(ctx, "R_kgDOB", "I_11", "status:ready"); err != nil || got.State != InputReserved ||
		got.AttemptID != 1 || got.EventID != "LE_9" || !got.EventAt.Equal(inputAt) {
		t.Errorf("Input() после повторного открытия = %+v, %v; want %+v", got, err, in)
	}
	if applied, err := last.Migrations(ctx); err != nil || len(applied) != 6 || applied[1].Version != 2 {
		t.Errorf("Migrations() = %+v, %v; want версии 1, 2, 3, 4, 5 и 6", applied, err)
	}
	live, err := OpenReadonly(path)
	if err != nil {
		t.Errorf("OpenReadonly() после обновления error = %v; want база читается", err)
	} else {
		live.Close()
	}
}
