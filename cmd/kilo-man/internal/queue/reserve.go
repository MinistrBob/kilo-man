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

// LabelReader reads the labels one issue carries at the moment of the request, as the adapter
// of GitHub does.
type LabelReader interface {
	IssueLabels(ctx context.Context, repo string, number int) ([]string, error)
}

// ErrLabelRemoved means that the issue carried the label of the background path when the poll
// took it and carries it no more at the reserve: the start is cancelled.
var ErrLabelRemoved = errors.New("метка снята до резерва")

// Input selects the assignment: the registered project by its name owner/name, the number of
// its issue and the common limit of the simultaneously running agents. Label is the label of
// the background path, empty for the command of the command line: with a label the issue has
// to carry it right before the reserve, or the start is cancelled.
type Input struct {
	Project string
	Issue   int
	Slots   int
	Label   string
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
// trusted initiator of the policy. With the label of the background path the issue has to
// carry the label at the reserve, as change 001 says; when it carries it no more, the start
// is cancelled with ErrLabelRemoved — unless the task has an active attempt already, which
// the label no longer concerns. A refusal names its cause and reserves nothing, and a busy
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
	project, settings, err := prepare(ctx, st, in.Project)
	if err != nil {
		return Reservation{}, err
	}
	issue, err := gh.Issue(ctx, project.Name, in.Issue)
	if err != nil {
		return Reservation{}, err
	}
	if err := admitted(project, settings, issue); err != nil {
		return Reservation{}, err
	}
	if in.Label != "" {
		if err := labelStands(ctx, gh, project.Name, issue.Number, in.Label); err != nil {
			if !errors.Is(err, ErrLabelRemoved) {
				return Reservation{}, err
			}
			// After a reserve the label is no longer needed: the active attempt keeps running.
			if task, taskErr := st.Task(ctx, issue.RepoID, issue.IssueID); taskErr == nil {
				if _, attemptErr := st.ActiveAttempt(ctx, task.ID); attemptErr == nil {
					return active(ctx, st, issue)
				}
			}
			return Reservation{}, err
		}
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

// prepare reads the registered project by its name owner/name and its policy, and refuses a
// policy that cannot issue: one without the accepted revision of the spec, without trusted
// initiators or with a revision that is not the one of the local clone.
func prepare(ctx context.Context, st *store.Store, name string) (store.Project, policy.Policy, error) {
	project, err := st.ProjectByName(ctx, name)
	if err != nil {
		return store.Project{}, policy.Policy{}, err
	}
	settings, err := policy.LoadRegistered(project.PolicyPath, project.Name)
	if err != nil {
		return store.Project{}, policy.Policy{}, err
	}
	if settings.Spec == nil {
		return store.Project{}, policy.Policy{}, fmt.Errorf("политика %s не называет принятую редакцию ТЗ (ключ spec): issue ТП %s не выдаётся",
			settings.Path, project.Name)
	}
	if len(settings.Initiators) == 0 {
		return store.Project{}, policy.Policy{}, fmt.Errorf("политика %s не называет доверенных инициаторов (ключ initiators): issue ТП %s не выдаётся",
			settings.Path, project.Name)
	}
	if _, err := projectspec.Check(settings.Spec.Repo, settings.Spec.Path, settings.Spec.Ref, settings.Spec.Accepted); err != nil {
		return store.Project{}, policy.Policy{}, err
	}
	return project, settings, nil
}

// admitted refuses the issue the registered project does not issue: one of another repository,
// a closed one, one without an author or one whose author is not a trusted initiator of the
// policy.
func admitted(project store.Project, settings policy.Policy, issue github.Issue) error {
	if issue.RepoID != project.RepoID {
		return fmt.Errorf("issue %s#%d относится к репозиторию %s, а за ТП %s в базе зарегистрирован %s",
			project.Name, issue.Number, issue.RepoID, project.Name, project.RepoID)
	}
	if issue.State != "open" {
		return fmt.Errorf("issue %s#%d не открыта: состояние %q, а выдаётся только открытая issue",
			project.Name, issue.Number, issue.State)
	}
	if issue.Author == "" {
		return fmt.Errorf("issue %s#%d: ответ GitHub не называет автора, полномочия инициатора не проверить",
			project.Name, issue.Number)
	}
	if !settings.Initiates(issue.Author) {
		return fmt.Errorf("issue %s#%d: автор %q не входит в доверенные инициаторы политики %s",
			project.Name, issue.Number, issue.Author, settings.Path)
	}
	return nil
}

// labelStands reads the labels of the issue right before the reserve and refuses with
// ErrLabelRemoved when the label is not among them. A list that could not be read is an
// error of GitHub, not a removed label: the two are not confused.
func labelStands(ctx context.Context, gh IssueReader, repo string, number int, label string) error {
	reader, ok := gh.(LabelReader)
	if !ok {
		return fmt.Errorf("issue %s#%d: адаптер не читает метки, наличие метки %q перед резервом не проверить",
			repo, number, label)
	}
	labels, err := reader.IssueLabels(ctx, repo, number)
	if err != nil {
		return fmt.Errorf("issue %s#%d: метка %q перед резервом не прочитана: %w", repo, number, label, err)
	}
	if !github.HasLabel(labels, label) {
		return fmt.Errorf("%w: issue %s#%d в списке с меткой %q, а при повторной проверке перед резервом её нет: запуск отменён",
			ErrLabelRemoved, repo, number, label)
	}
	return nil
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
