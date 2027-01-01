// Package queue verifies the inputs of an assignment and reserves the task and a slot for it,
// for the command of the command line and for the background poll alike.
package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

// PredecessorReader reads the issues an issue is blocked by, as the adapter of GitHub does.
type PredecessorReader interface {
	BlockedBy(ctx context.Context, repo string, number int) ([]github.Issue, error)
}

// ErrLabelRemoved means that the issue carried the label of the background path when the poll
// took it and carries it no more at the reserve: the start is cancelled.
var ErrLabelRemoved = errors.New("метка снята до резерва")

// ErrInputChanged means that the issue of the background path or its predecessors changed
// between the reading the poll verified and the reading right before the reserve: the change
// needs a new confirmation, and nothing is reserved.
var ErrInputChanged = errors.New("вход изменился после проверки")

// Checked is the issue of the background path as the poll verified it: the body it read, the
// event that confirmed the issue and the predecessors it found, all at one reading. With it
// the reserve reads the issue and the predecessors again and issues only what stands as
// verified. Reissue is the active attempt of the task that ended without success and is issued
// anew by the confirmation of this reading — the label was put on the issue again after the
// attempt ended —; zero for a plain reserve.
type Checked struct {
	Body     string
	EventID  string
	EventAt  time.Time
	Blockers []github.Issue
	Reissue  int64
}

// Input selects the assignment: the registered project by its name owner/name, the number of
// its issue and the common limit of the simultaneously running agents. Label is the label of
// the background path, empty for the command of the command line: with a label the issue has
// to carry it right before the reserve, or the start is cancelled. Checked belongs to the
// background path too: the reserve compares its own reading with it, and a reserve of that
// path that names no label takes the effective label of the project.
type Input struct {
	Project string
	Issue   int
	Slots   int
	Label   string
	Checked *Checked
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
// carry the label at the reserve, as change 001 says — the label the input names, or the
// effective label of the project for a reserve of that path that names none —; when it carries
// it no more, the start is cancelled with ErrLabelRemoved — unless the task has an active
// attempt already, which the label no longer concerns. With Checked the reserve reads the issue
// and its predecessors again and refuses with ErrInputChanged what differs from the verified
// reading, so that the attempt keeps exactly the body that was confirmed; with Checked.Reissue
// the attempt that ended without success gives the task away to a new attempt instead of a
// repeated answer. A refusal names its cause and reserves nothing, and a busy slot leaves no
// partial reservation. A path or a shared resource of the section "Затрагивает" of the issue
// that an active attempt of another task holds — the very key, or a file inside a declared
// directory — refuses the reserve with store.ErrResourceHeld naming the holder: crossing tasks
// go one after another, while an independent task takes the free slot. When the task has an
// active attempt already — a repeated command or a
// race with the background poll —, the identifiers of that attempt are returned: no second
// attempt is created, and the slot is reported as absent when the attempt released it for a
// wait.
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
	if in.Checked != nil {
		in.Label = labelOf(in.Label, settings)
	}
	issue, err := gh.Issue(ctx, project.Name, in.Issue)
	if err != nil {
		return Reservation{}, err
	}
	if err := admitted(project, settings, issue); err != nil {
		return Reservation{}, err
	}
	var reissue int64
	if in.Checked != nil {
		reissue = in.Checked.Reissue
	}
	if in.Label != "" {
		if err := labelStands(ctx, gh, project.Name, issue.Number, in.Label); err != nil {
			if !errors.Is(err, ErrLabelRemoved) {
				return Reservation{}, err
			}
			// After a reserve the label is no longer needed: the active attempt keeps running.
			// An attempt that ended without success does not: the label taken off again cancels
			// the new input, and nothing is issued.
			if reissue == 0 {
				if task, taskErr := st.Task(ctx, issue.RepoID, issue.IssueID); taskErr == nil {
					if _, attemptErr := st.ActiveAttempt(ctx, task.ID); attemptErr == nil {
						return active(ctx, st, issue)
					}
				}
			}
			return Reservation{}, err
		}
	}
	if in.Checked != nil {
		if err := stands(ctx, st, gh, project.Name, issue, *in.Checked); err != nil {
			return Reservation{}, err
		}
	}
	var reserved store.Reservation
	if reissue > 0 {
		reserved, err = st.Reissue(ctx, issue, in.Slots, reissue)
	} else {
		reserved, err = st.Reserve(ctx, issue, in.Slots)
	}
	if errors.Is(err, store.ErrAttemptActive) {
		return active(ctx, st, issue)
	}
	if err != nil {
		return Reservation{}, err
	}
	slot := reserved.Slot.Number
	return Reservation{Task: reserved.Task.ID, Attempt: reserved.Attempt.ID, Slot: &slot}, nil
}

// prepare reads the registered project by its name owner/name and its policy — together with
// the file of the defaults of the installation next to the database, as every reader of a policy
// does —, and refuses a policy that cannot issue: one without the accepted revision of the
// spec, without trusted initiators or with a revision that is not the one of the local clone.
func prepare(ctx context.Context, st *store.Store, name string) (store.Project, policy.Policy, error) {
	project, err := st.ProjectByName(ctx, name)
	if err != nil {
		return store.Project{}, policy.Policy{}, err
	}
	settings, err := policy.LoadRegistered(st.Path(), project.PolicyPath, project.Name)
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

// labelOf names the label of the background path of the project: the one the input names — as
// the flag of the service does —, else the effective label of the project: the one its policy
// names, else the one the file of the defaults of the installation names, else the value built
// into the program.
func labelOf(named string, settings policy.Policy) string {
	if named != "" {
		return named
	}
	return settings.Label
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

// stands compares the reading of the issue and of its predecessors right before the reserve
// with the one the poll verified, and refuses with ErrInputChanged what does not stand as
// verified: an issue changed after the confirmation — by its time of change or by its body,
// which tells a change in the very second of the label apart —, a list of predecessors that
// grew or shrank, or a predecessor that stands in the way now. A list that could not be read
// is an error of GitHub, not a change.
func stands(ctx context.Context, st *store.Store, gh IssueReader, repo string, issue github.Issue, checked Checked) error {
	if reason := unchanged(issue, github.Event{ID: checked.EventID, At: checked.EventAt}); reason != "" {
		return fmt.Errorf("%w: %s", ErrInputChanged, reason)
	}
	if issue.Body != checked.Body {
		return fmt.Errorf("%w: тело issue %s#%d изменилось после проверки входа: правка задания после доверенного события требует "+
			"нового подтверждения — снимите и поставьте метку снова", ErrInputChanged, repo, issue.Number)
	}
	reader, ok := gh.(PredecessorReader)
	if !ok {
		return fmt.Errorf("issue %s#%d: адаптер не читает предшественников, список предшественников перед резервом не проверить",
			repo, issue.Number)
	}
	blockers, err := reader.BlockedBy(ctx, repo, issue.Number)
	if err != nil {
		return fmt.Errorf("issue %s#%d: предшественники перед резервом не прочитаны: %w", repo, issue.Number, err)
	}
	if reason := sameBlockers(checked.Blockers, blockers); reason != "" {
		return fmt.Errorf("%w: %s", ErrInputChanged, reason)
	}
	for _, blocker := range blockers {
		if reason := predecessorStands(ctx, st, blocker); reason != "" {
			return fmt.Errorf("%w: %s", ErrInputChanged, reason)
		}
	}
	return nil
}

// sameBlockers reports why the lists of predecessors differ, by the identity of the repository
// and of each predecessor, or empty when they name the same ones. The order of GitHub does not
// matter; a predecessor that appeared or disappeared does.
func sameBlockers(verified, read []github.Issue) string {
	names := make(map[string]bool, len(verified))
	for _, blocker := range verified {
		names[blocker.RepoID+"/"+blocker.IssueID] = true
	}
	same := len(verified) == len(read)
	for _, blocker := range read {
		if !names[blocker.RepoID+"/"+blocker.IssueID] {
			same = false
		}
	}
	if same {
		return ""
	}
	return fmt.Sprintf("список предшественников изменился после проверки входа: был %s, стал %s: "+
		"правка зависимостей требует нового подтверждения — снимите и поставьте метку снова",
		listOf(verified), listOf(read))
}

// listOf names the predecessors of a list by their numbers, or the empty list.
func listOf(blockers []github.Issue) string {
	switch len(blockers) {
	case 0:
		return "пуст"
	case 1:
		return fmt.Sprintf("#%d", blockers[0].Number)
	}
	numbers := make([]string, 0, len(blockers))
	for _, blocker := range blockers {
		numbers = append(numbers, fmt.Sprintf("#%d", blocker.Number))
	}
	return strings.Join(numbers, ", ")
}

// predecessorStands reports why a predecessor of the issue still stands in the way, or empty
// when it does not: an open predecessor, one whose state GitHub does not name, or one closed
// as cancelled — not planned —, whose result nobody accepts and whose descendants wait for the
// analysis. A closed predecessor is confirmed by the coordinator when its attempt reached done
// with the commit of the merge; one done outside the coordinator has no such record, and the
// evidence of the acceptance of its result is the closing by GitHub as completed. A closing
// without a reason named is no evidence: the issue waits for an explicit trusted decision on
// the dependency.
func predecessorStands(ctx context.Context, st *store.Store, blocker github.Issue) string {
	switch blocker.State {
	case "open":
		return fmt.Sprintf("активный предшественник #%d", blocker.Number)
	case "closed":
		if blocker.StateReason == github.IssueNotPlanned {
			return fmt.Sprintf("предшественник #%d закрыт как отменённый (%s): отменённый результат не принят, "+
				"потомки ждут разбора", blocker.Number, github.IssueNotPlanned)
		}
	default:
		return fmt.Sprintf("состояние предшественника #%d не названо", blocker.Number)
	}
	if blocker.RepoID == "" || blocker.IssueID == "" {
		return ""
	}
	task, err := st.Task(ctx, blocker.RepoID, blocker.IssueID)
	if errors.Is(err, store.ErrNotFound) {
		// The predecessor was done outside the coordinator: its closing as completed is the
		// evidence GitHub keeps; anything else keeps the issue waiting.
		if blocker.StateReason == github.IssueCompleted {
			return ""
		}
		return fmt.Sprintf("предшественник #%d закрыт вне КМ, а причина закрытия не названа (%q): нет проверяемого "+
			"свидетельства принятия результата — нужно явное доверенное решение о зависимости", blocker.Number,
			blocker.StateReason)
	}
	if err != nil {
		return ""
	}
	attempt, err := st.ActiveAttempt(ctx, task.ID)
	if err != nil || attempt.Stage == store.StageDone && attempt.MergeSHA != "" {
		return ""
	}
	return fmt.Sprintf("предшественник #%d закрыт, но результат не подтверждён: попытка в стадии %s",
		blocker.Number, attempt.Stage)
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
