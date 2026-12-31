package dispatch

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The labels of the status of a task on GitHub as the examples of #241 name them: the ready
// label the task was issued by, and a label put by hand next to it.
const (
	readyLabel  = "status:ready"
	reviewLabel = "status:review"
)

func TestOtherStatusLabelsNamesTheStatusesBesidesTheKeptOne(t *testing.T) {
	got := otherStatusLabels([]string{"bug", readyLabel, store.LabelNeedsHuman, reviewLabel, "Status:Ready", "status"},
		store.LabelNeedsHuman)
	if want := []string{readyLabel, reviewLabel}; !reflect.DeepEqual(got, want) {
		t.Errorf("otherStatusLabels() = %q; want %q: метки статуса кроме метки ожидания, в их порядке; имя точное", got, want)
	}
	for _, labels := range [][]string{nil, {}, {"bug", store.LabelNeedsHuman}} {
		if got := otherStatusLabels(labels, store.LabelNeedsHuman); got != nil {
			t.Errorf("otherStatusLabels(%q) = %q; want ничего", labels, got)
		}
	}
}

// TestTheIssueACoordinatorClosedCarriesNoLabelOfStatus covers the way of #196 and #197: the task
// was issued by status:ready, the label stayed on the issue through the whole attempt — the
// dispatcher took nothing off it —, and after the merge the coordinator closed the issue itself
// (human.close_issue off). The step that completes the task takes every label of status off the
// closed issue: the label of the wait, which was never put, and status:ready. A label of another
// kind stays.
func TestTheIssueACoordinatorClosedCarriesNoLabelOfStatus(t *testing.T) {
	f := newFixture(t, 0)
	f.config.Exception = closingPolicy(true)
	f.restart()
	f.merged()
	delete(f.gh.ci, mergeM)
	f.gh.issueLabels = []string{"bug", readyLabel}

	if got := f.merge(); got.Stage != store.StageDone {
		t.Fatalf("Merge() = %+v; want %s: вопрос владельцу не задавался, issue закрыта КМ", got, store.StageDone)
	}
	if len(f.gh.labeled) != 0 || !reflect.DeepEqual(f.gh.unlabeled, []int{11, 11}) ||
		!reflect.DeepEqual(f.gh.removed, []string{store.LabelNeedsHuman, readyLabel}) {
		t.Errorf("метки = %v, снятия %v %v; want ни одной метки, сняты %s и %s — bug осталась", f.gh.labeled, f.gh.unlabeled,
			f.gh.removed, store.LabelNeedsHuman, readyLabel)
	}
	f.expectStage(store.StageDone, headB, "задача выполнена")
}

// TestTheIssueShowsOneStatusAtTheWaitAndNoneOnceTheTaskIsDone covers the way of #126 and #199:
// with status:ready and status:review on the issue the attempt comes to wait for the owner to
// close the issue after the result (human.close_issue on). The transition to the wait puts the
// label of the wait and takes the other statuses off — a task shows one status at a time —, and
// the closing of the issue by the owner completes the task: the step takes the label of the wait
// off, and the issue carries no status.
func TestTheIssueShowsOneStatusAtTheWaitAndNoneOnceTheTaskIsDone(t *testing.T) {
	f := newFixture(t, 0)
	f.config.Exception = closingPolicy(false)
	f.restart()
	f.merged()
	delete(f.gh.ci, mergeM)
	f.gh.issueLabels = []string{"bug", readyLabel, reviewLabel}

	if got := f.merge(); got.Stage != store.StageNeedsHuman {
		t.Fatalf("Merge() = %+v; want %s: ожидание закрытия issue владельцем", got, store.StageNeedsHuman)
	}
	if !reflect.DeepEqual(f.gh.labeled, []int{11}) || !reflect.DeepEqual(f.gh.unlabeled, []int{11}) ||
		!reflect.DeepEqual(f.gh.removed, []string{readyLabel, reviewLabel}) {
		t.Errorf("переход к ожиданию: метки %v %v, снятия %v %v; want %s поставлена, %s и %s сняты", f.gh.labeled, f.gh.labels,
			f.gh.unlabeled, f.gh.removed, store.LabelNeedsHuman, readyLabel, reviewLabel)
	}
	// GitHub applied both requests: the issue carries bug and the label of the wait.
	f.gh.issueLabels = []string{"bug", store.LabelNeedsHuman}

	f.gh.closed("MinistrBob", github.IssueCompleted, time.Now().Add(time.Minute).Truncate(time.Second))
	if got := f.step(); got.Stage != store.StageDone {
		t.Fatalf("Step() после закрытия issue владельцем = %+v; want %s", got, store.StageDone)
	}
	if !reflect.DeepEqual(f.gh.unlabeled, []int{11, 11}) ||
		!reflect.DeepEqual(f.gh.removed, []string{readyLabel, reviewLabel, store.LabelNeedsHuman}) {
		t.Errorf("после закрытия: снятия %v %v; want к снятым при переходе добавлена %s и ничего больше",
			f.gh.unlabeled, f.gh.removed, store.LabelNeedsHuman)
	}
}

// TestTheIssueOfATaskStoppedWithoutSuccessCarriesNoLabelOfStatus: with human.exception off the
// repeats that ran out end the attempt without success, and the step takes every label of status
// off the issue — status:ready, standing next to the label of the wait, included — before the
// stage is written.
func TestTheIssueOfATaskStoppedWithoutSuccessCarriesNoLabelOfStatus(t *testing.T) {
	f := newFixture(t, 0)
	f.withPolicy(false)
	f.config.Retries = 1
	f.rebuild()
	f.merged()
	f.gh.issueLabels = []string{readyLabel, store.LabelNeedsHuman}
	f.gh.ciErr = fmt.Errorf("CI %s: %w", mergeM, github.ErrUnavailable)

	got, err := f.d.Merge(context.Background(), f.task.ID)
	if err != nil || got.Stage != store.StageUnsuccessful || !strings.Contains(got.Reason, "исчерпан предел повторов: 1 из 1") {
		t.Fatalf("Merge() = %+v, %v; want %s по исчерпании повторов", got, err, store.StageUnsuccessful)
	}
	if len(f.gh.labeled) != 0 || !reflect.DeepEqual(f.gh.unlabeled, []int{11, 11}) ||
		!reflect.DeepEqual(f.gh.removed, []string{store.LabelNeedsHuman, readyLabel}) {
		t.Errorf("метки = %v, снятия %v %v; want ни одной метки, сняты %s и %s", f.gh.labeled, f.gh.unlabeled, f.gh.removed,
			store.LabelNeedsHuman, readyLabel)
	}
	f.expectStage(store.StageUnsuccessful, headB, "исчерпан предел повторов: 1 из 1")
}

// TestARefusedReadingOfTheLabelsIsTheTransitionNotSaved: when GitHub refuses to name the labels
// of the issue at the transition to the human, the step fails as it does when GitHub refuses the
// label itself — the notice and the stage of the wait are not written —, and the next step makes
// the transition: the label is put again, idempotently, and the wait stands.
func TestARefusedReadingOfTheLabelsIsTheTransitionNotSaved(t *testing.T) {
	f := newFixture(t, 0)
	f.config.Exception = closingPolicy(false)
	f.restart()
	f.merged()
	delete(f.gh.ci, mergeM)
	ctx := context.Background()
	count := len(events(t, f))

	f.gh.issueLabelsErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnavailable)
	if _, err := f.d.Merge(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) ||
		!strings.Contains(err.Error(), "переход к ожиданию человека не сохранён, задача ") {
		t.Fatalf("Merge() при отказе чтения меток error = %v; want %v: переход не сохранён", err, github.ErrUnavailable)
	}
	if attempt := f.attemptNow(); attempt.Stage == store.StageNeedsHuman {
		t.Errorf("попытка = %+v; want не в %s: стадия ожидания не записана", attempt, store.StageNeedsHuman)
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 0 ||
		len(events(t, f)) != count+1 {
		t.Errorf("открытые обращения = %+v, %v, записей %d (было %d); want ни одного обращения и одна запись о результате",
			open, err, len(events(t, f)), count)
	}
	if !reflect.DeepEqual(f.gh.labeled, []int{11}) {
		t.Errorf("метки = %v; want метка ожидания поставлена до отказа: запрос метки идёт первым", f.gh.labeled)
	}

	f.gh.issueLabelsErr = nil
	if got := f.merge(); got.Stage != store.StageNeedsHuman || !reflect.DeepEqual(f.gh.labeled, []int{11, 11}) {
		t.Errorf("Merge() после отказа = %+v, метки %v; want %s: метка поставлена снова и ожидание стоит", got, f.gh.labeled,
			store.StageNeedsHuman)
	}
	f.expectStage(store.StageNeedsHuman, headB, "human.close_issue = true")
}
