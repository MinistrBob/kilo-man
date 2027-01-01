package web

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// TestTheListShowsTheAttemptCompletedByTheCoordinatorApartFromTheOneDoneByTheService covers the
// panel for the attempt the service completed by the records of GitHub after the coordinator
// merged the pull request and closed the issue by hand (issue #251): the stage is done, as for
// an attempt the service led to the end, and the status stands apart — «Завершено координатором»
// —, in the list and on the card, in the filter and in the counters of the navigation. An
// attempt done by the service keeps the stage for its status.
func TestTheListShowsTheAttemptCompletedByTheCoordinatorApartFromTheOneDoneByTheService(t *testing.T) {
	const (
		byTheCoordinator = dispatch.CompletedByCoordinator + ": PR #37 слит вне службы с HEAD " + head + " (коммит dddd0000), " +
			"обязательный CI в develop на dddd0000 успешен, результат стоит в ветке; issue #17 закрыта как выполненная; " +
			"обращения закрыты, метки статуса сняты"
		byTheService = "CI целевой ветки на dddd0000 успешен; issue закрыта как выполненная MinistrBob"
	)
	for _, tc := range []struct {
		name, reason, status, label string
	}{
		{name: "done by the service", reason: byTheService, status: store.StageDone, label: "Завершено"},
		{name: "done by the coordinator", reason: byTheCoordinator, status: StatusDoneByCoordinator,
			label: "Завершено координатором"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, path := fixedStore(t)
			ctx := context.Background()
			if _, err := st.Merged(ctx, 3, "dddd0000", store.StageDone, tc.reason, head); err != nil {
				t.Fatalf("Merged(done) error = %v", err)
			}
			if err := st.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			auth, err := NewAuth(owner, writePassword(t, password+"\n"))
			if err != nil {
				t.Fatalf("NewAuth() error = %v", err)
			}
			handler := Handler(readerOf(path), auth)

			// Список: стадия done у обеих, статус и подпись — свои.
			whole := overviewOf(t, handler, tpState)
			at := -1
			for i, task := range whole.Tasks {
				if task.Number == 17 {
					at = i
				}
			}
			if at < 0 || whole.Tasks[at].Stage != store.StageDone || whole.Tasks[at].Status != tc.status ||
				StageLabel(whole.Tasks[at].Status) != tc.label {
				t.Errorf("список = %+v; want задача 17 в стадии done со статусом %q и подписью %q", whole.Tasks,
					tc.status, tc.label)
			}
			// Фильтр по статусу открывает строку, фильтр соседнего исхода — нет.
			if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage="+tc.status).Tasks); len(numbers) != 1 ||
				numbers[0] != 17 {
				t.Errorf("список по стадии %s: задачи %v; want задача 17", tc.status, numbers)
			}
			other := StatusDoneByCoordinator
			if tc.status == StatusDoneByCoordinator {
				other = store.StageDone
			}
			if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage="+other).Tasks); len(numbers) != 0 {
				t.Errorf("список по стадии %s: задачи %v; want ни одной", other, numbers)
			}
			// Счётчики навигации: единица у своего пункта, ноль у соседнего — оба пункта на месте.
			counted := map[string]int{}
			for _, counter := range whole.Nav.Stages {
				counted[counter.Stage] += counter.Count
			}
			if counted[tc.status] != 1 || counted[other] != 0 || counted[StatusCancelled] != 0 ||
				len(whole.Nav.Stages) != len(stages) {
				t.Errorf("счётчики = %+v (%d пунктов); want 1 у %s, 0 у %s и %s, %d пунктов", whole.Nav.Stages,
					len(whole.Nav.Stages), tc.status, other, StatusCancelled, len(stages))
			}
			assertDocument(t, get(handler, tpTasks+"?stage="+tc.status, owner, password))

			// Карточка: та же стадия, тот же статус; история кончается записью done с причиной.
			card, err := readerOf(path).Card(ctx, 3)
			if err != nil || card.Stage != store.StageDone || card.Status != tc.status || card.Reason != tc.reason ||
				card.MergeSHA != "dddd0000" || card.Question != nil || card.Resolution != nil ||
				len(card.Events) == 0 || card.Events[len(card.Events)-1].Stage != store.StageDone {
				t.Fatalf("Card(17) = стадия %q, статус %q, вопрос %+v, разрешение %+v, %v; want done со статусом %q без вопроса и решения",
					card.Stage, card.Status, card.Question, card.Resolution, err, tc.status)
			}
			state := get(handler, "/tasks/3/state.json", owner, password)
			var shown Card
			if err := json.Unmarshal(state.Body.Bytes(), &shown); state.Code != http.StatusOK || err != nil ||
				shown.Stage != store.StageDone || shown.Status != tc.status || shown.Reason != tc.reason {
				t.Errorf("GET /tasks/3/state.json = %d, %s; want карточка done со статусом %q", state.Code,
					state.Body.String(), tc.status)
			}
			assertNoSecrets(t, state.Body.String())
		})
	}
}

// TestACancelledTaskIsCountedApartFromTheTasksEndedWithoutSuccess covers the addition of the
// owner of 31.12.2026: a task cancelled by hand — the issue closed as not planned — stays an
// attempt without success for the dispatcher, and the panel counts and shows it apart from the
// tasks the service failed: «Отменена», under its own item of the navigation, never under
// «Завершена без успеха». The reason of an attempt ended before the panel learned of the
// cancellation keeps the status of the stage: the service ends it as cancelled anew.
func TestACancelledTaskIsCountedApartFromTheTasksEndedWithoutSuccess(t *testing.T) {
	st, path := fixedStore(t)
	ctx := context.Background()
	const (
		cancelled = dispatch.TaskCancelled + ": issue #17 закрыта как отменённая (not planned) вне службы; PR #37 не слит"
		refused   = "исчерпан предел доработок: 1 из 1; прекращено по решению MinistrBob (https://github.com/example/tp/issues/17#issuecomment-1-reject)"
		legacy    = dispatch.IssueClosedOutside + ": issue #17 закрыта как отменённая (not planned) без результата службы; PR #37 не слит"
	)
	// Задача 17 отменена, задача 16 отказана владельцем: обе без успеха, статусы разные.
	if _, err := st.SetStage(ctx, 3, store.StageUnsuccessful, cancelled, head, 0, ""); err != nil {
		t.Fatalf("SetStage(cancelled) error = %v", err)
	}
	if _, err := st.SetStage(ctx, 2, store.StageUnsuccessful, refused, head, 0, ""); err != nil {
		t.Fatalf("SetStage(refused) error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	auth, err := NewAuth(owner, writePassword(t, password+"\n"))
	if err != nil {
		t.Fatalf("NewAuth() error = %v", err)
	}
	handler := Handler(readerOf(path), auth)

	whole := overviewOf(t, handler, tpState)
	statuses := map[int]string{}
	for _, task := range whole.Tasks {
		statuses[task.Number] = task.Status
	}
	if statuses[17] != StatusCancelled || statuses[16] != store.StageUnsuccessful {
		t.Errorf("статусы задач = %v; want 17 отменена, 16 без успеха", statuses)
	}
	if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage="+StatusCancelled).Tasks); len(numbers) != 1 ||
		numbers[0] != 17 {
		t.Errorf("список по статусу cancelled: задачи %v; want задача 17", numbers)
	}
	if numbers := issueNumbers(overviewOf(t, handler, tpState+"?stage=unsuccessful").Tasks); len(numbers) != 1 ||
		numbers[0] != 16 {
		t.Errorf("список по стадии unsuccessful: задачи %v; want задача 16 одна", numbers)
	}
	var counts []int
	for _, counter := range whole.Nav.Stages {
		if counter.Stage == store.StageUnsuccessful || counter.Stage == StatusCancelled {
			counts = append(counts, counter.Count)
		}
	}
	if !reflect.DeepEqual(counts, []int{1, 1}) {
		t.Errorf("счётчики без успеха и отменённых = %v; want [1 1]", counts)
	}
	assertDocument(t, get(handler, tpTasks+"?stage="+StatusCancelled, owner, password))

	card, err := readerOf(path).Card(ctx, 3)
	if err != nil || card.Stage != store.StageUnsuccessful || card.Status != StatusCancelled ||
		card.Resolution == nil || !strings.HasPrefix(card.Resolution.Source, "задача отменена") ||
		StageLabel(card.Status) != "Отменена" || StageLabel(store.StageUnsuccessful) != "Завершена без успеха" {
		t.Fatalf("Card(17) = стадия %q, статус %q, разрешение %+v, %v; want без успеха со статусом %q и источником отмены",
			card.Stage, card.Status, card.Resolution, err, StatusCancelled)
	}

	// Причина прежней записи — до того, как служба узнала об отмене: статус остаётся у стадии.
	if got := statusOf(store.StageUnsuccessful, legacy); got != store.StageUnsuccessful {
		t.Errorf("statusOf(unsuccessful, прежняя причина) = %q; want %q", got, store.StageUnsuccessful)
	}
	for _, tc := range []struct {
		stage, reason, want string
	}{
		{store.StageUnsuccessful, cancelled, StatusCancelled},
		{store.StageDone, dispatch.CompletedByCoordinator + ": …", StatusDoneByCoordinator},
		{store.StageDone, "CI целевой ветки успешен", store.StageDone},
		{store.StageNeedsHuman, dispatch.TaskCancelled + ": …", store.StageNeedsHuman},
		{store.StageUnsuccessful, dispatch.TaskCancelled, store.StageUnsuccessful},
		{"", "", ""},
	} {
		if got := statusOf(tc.stage, tc.reason); got != tc.want {
			t.Errorf("statusOf(%q, %q) = %q; want %q", tc.stage, tc.reason, got, tc.want)
		}
	}
}
