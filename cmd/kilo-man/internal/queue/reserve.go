// Package queue verifies the inputs of an assignment and reserves the task and a slot for it,
// for the command of the command line and for the background poll alike.
package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/projectspec"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// IssueReader reads one issue of a repository, as the adapter of GitHub does.
type IssueReader interface {
	Issue(ctx context.Context, repo string, number int) (github.Issue, error)
}

// Input selects the assignment: the registered project by its name owner/name, the number of
// its issue and the common limit of the simultaneously running agents.
type Input struct {
	Project string
	Issue   int
	Slots   int
}

// Reservation is the result of one reserve: the identifiers the work of the issue goes by.
// Slot is nil when the active attempt holds none, as while it waits for CI. Repeated tells
// that the active attempt existed before the call: nothing was created and no slot was taken.
type Reservation struct {
	Task     int64
	Attempt  int64
	Slot     *int
	Repeated bool
}

// Reserve verifies the inputs of the assignment of the issue number of the registered project
// and reserves the task and a slot in one transaction. The accepted revision of the spec from
// the policy is checked against the local clone before GitHub is asked, as the connection
// does; the issue must belong to the registered repository, be open and be written by a
// trusted initiator of the policy. A refusal names its cause and reserves nothing, and a busy
// slot leaves no partial reservation. When the task has an active attempt already — a
// repeated command or a race with the background poll —, the identifiers of that attempt are
// returned: no second attempt is created, and the slot is reported as absent when the attempt
// released it for a wait.
func Reserve(ctx context.Context, st *store.Store, gh IssueReader, in Input) (Reservation, error) {
	if in.Issue <= 0 {
		return Reservation{}, fmt.Errorf("%w: номер issue должен быть положительным, получен %d", store.ErrInvalid, in.Issue)
	}
	if in.Slots < 1 {
		return Reservation{}, fmt.Errorf("%w: предел слотов должен быть положительным, получен %d", store.ErrInvalid, in.Slots)
	}
	project, err := st.ProjectByName(ctx, in.Project)
	if err != nil {
		return Reservation{}, err
	}
	settings, err := policy.LoadRegistered(project.PolicyPath, project.Name)
	if err != nil {
		return Reservation{}, err
	}
	if settings.Spec == nil {
		return Reservation{}, fmt.Errorf("политика %s не называет принятую редакцию ТЗ (ключ spec): issue ТП %s не выдаётся",
			settings.Path, project.Name)
	}
	if len(settings.Initiators) == 0 {
		return Reservation{}, fmt.Errorf("политика %s не называет доверенных инициаторов (ключ initiators): issue ТП %s не выдаётся",
			settings.Path, project.Name)
	}
	if _, err := projectspec.Check(settings.Spec.Repo, settings.Spec.Path, settings.Spec.Ref, settings.Spec.Accepted); err != nil {
		return Reservation{}, err
	}
	issue, err := gh.Issue(ctx, project.Name, in.Issue)
	if err != nil {
		return Reservation{}, err
	}
	if issue.RepoID != project.RepoID {
		return Reservation{}, fmt.Errorf("issue %s#%d относится к репозиторию %s, а за ТП %s в базе зарегистрирован %s",
			project.Name, in.Issue, issue.RepoID, project.Name, project.RepoID)
	}
	if issue.State != "open" {
		return Reservation{}, fmt.Errorf("issue %s#%d не открыта: состояние %q, а выдаётся только открытая issue",
			project.Name, in.Issue, issue.State)
	}
	if issue.Author == "" {
		return Reservation{}, fmt.Errorf("issue %s#%d: ответ GitHub не называет автора, полномочия инициатора не проверить",
			project.Name, in.Issue)
	}
	if !settings.Initiates(issue.Author) {
		return Reservation{}, fmt.Errorf("issue %s#%d: автор %q не входит в доверенные инициаторы политики %s",
			project.Name, in.Issue, issue.Author, settings.Path)
	}
	reserved, err := st.Reserve(ctx, issue, in.Slots)
	if errors.Is(err, store.ErrAttemptActive) {
		return active(ctx, st, issue)
	}
	if err != nil {
		return Reservation{}, err
	}
	slot := reserved.Slot.Number
	return Reservation{Task: reserved.Task.ID, Attempt: reserved.Attempt.ID, Slot: &slot}, nil
}

// active returns the identifiers of the active attempt of the issue and of the slot it holds,
// if any. Nothing is created and no slot is taken.
func active(ctx context.Context, st *store.Store, issue github.Issue) (Reservation, error) {
	task, err := st.Task(ctx, issue.RepoID, issue.IssueID)
	if err != nil {
		return Reservation{}, err
	}
	attempt, err := st.ActiveAttempt(ctx, task.ID)
	if err != nil {
		return Reservation{}, err
	}
	reservation := Reservation{Task: task.ID, Attempt: attempt.ID, Repeated: true}
	if slot, err := st.Slot(ctx, attempt.ID); err == nil {
		reservation.Slot = &slot.Number
	} else if !errors.Is(err, store.ErrNotFound) {
		return Reservation{}, err
	}
	return reservation, nil
}
