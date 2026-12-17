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

// mergeM is the commit GitHub named as the result of the merge of the pull request on B: with
// a squash it differs from the HEAD of the pull request.
const mergeM = "dddd000000000000000000000000000000000000"

// mergeAsk is one merge request the dispatcher sent to GitHub.
type mergeAsk struct {
	repo   string
	number int
	head   string
	method string
}

// targetKey is the CI of the push to the working branch on the commit of the merge.
var targetKey = github.CIKey{Repo: repo, Branch: base, Event: github.EventPush, SHA: mergeM}

// notStarted is the required check "check" nobody has started on the commit of the merge.
var notStarted = github.Check{Name: "check", State: github.CIPending}

const targetWait = TargetCIWait + base + " на " + mergeM

func (f *fixture) merge() MergeResult {
	f.t.Helper()
	result, err := f.d.Merge(context.Background(), f.task.ID)
	if err != nil {
		f.t.Fatalf("Merge() error = %v", err)
	}
	return result
}

// merged leads the attempt from the review to the wait for the checks of the push to the
// working branch on the commit of the merge: the checks have not started yet.
func (f *fixture) merged() {
	f.t.Helper()
	f.reviewedOn(headB, commentB, fixedOnB)
	f.setCI(mergeM, notStarted)
	if got := f.merge(); got.Stage != store.StageTargetCI || got.Merge != mergeM {
		f.t.Fatalf("Merge() = %+v; want %s на коммите мержа %s", got, store.StageTargetCI, mergeM)
	}
}

// restart reopens the store and the dispatcher on the same database, as the coordinator does
// after a restart. The fakes keep what GitHub and the executor know.
func (f *fixture) restart() {
	f.t.Helper()
	if err := f.st.Close(); err != nil {
		f.t.Fatalf("Close() error = %v", err)
	}
	st, err := store.Open(f.dbPath)
	if err != nil {
		f.t.Fatalf("Open() после перезапуска error = %v", err)
	}
	f.t.Cleanup(func() { st.Close() })
	f.st, f.roles.st = st, st
	if f.d, err = New(st, f.gh, f.roles, f.config); err != nil {
		f.t.Fatalf("New() после перезапуска error = %v", err)
	}
}

// lastEvent returns the last entry of the journal of the attempt.
func lastEvent(t *testing.T, f *fixture) store.Event {
	t.Helper()
	list := events(t, f)
	return list[len(list)-1]
}

// targetAsks counts the CI requests since reads that observe the push to the working branch on
// the commit of the merge, and fails when a request of the event of the push asks for another
// commit, branch or event. The requests of the event of the pull request belong to the
// admission and are not counted.
func targetAsks(t *testing.T, f *fixture, reads int) int {
	t.Helper()
	count := 0
	for _, key := range f.gh.keys[reads:] {
		switch {
		case key == targetKey:
			count++
		case key.Event == github.EventPush:
			t.Errorf("ключ CI = %+v; want %+v: push в %s на коммите мержа", key, targetKey, base)
		}
	}
	if count == 0 {
		t.Fatalf("CI целевой ветки не спрашивался; want запрос по ключу %+v", targetKey)
	}
	return count
}

// sameMerge reports whether two merge steps ended in the same place; the admission of the step
// is compared by its decision.
func sameMerge(a, b MergeResult) bool {
	if a.Result != b.Result || a.Merge != b.Merge {
		return false
	}
	if a.Admission == nil || b.Admission == nil {
		return a.Admission == nil && b.Admission == nil
	}
	return reflect.DeepEqual(*a.Admission, *b.Admission)
}

// checkOn returns the observation of the required checks of the attempt for the commit, or the
// zero check when the attempt has none for it.
func checkOn(t *testing.T, f *fixture, sha string) store.Check {
	t.Helper()
	observed, err := f.st.Checks(context.Background(), f.attempt.ID)
	if err != nil {
		t.Fatalf("Checks() error = %v", err)
	}
	for _, check := range observed {
		if check.SHA == sha {
			return check
		}
	}
	return store.Check{}
}

func TestMergeAsksGitHubForTheReviewedHeadAndSavesTheCommitOfTheMerge(t *testing.T) {
	for _, method := range []string{github.MergeCommit, github.MergeSquash} {
		t.Run(method, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.reviewedOn(headB, commentB, fixedOnB)
			f.config.MergeMethod = method
			var err error
			if f.d, err = New(f.st, f.gh, f.roles, f.config); err != nil {
				t.Fatalf("New() error = %v", err)
			}
			f.setCI(mergeM, notStarted)
			before, commands, reads := len(events(t, f)), len(f.roles.commands), len(f.gh.keys)

			result := f.merge()
			// Запрос уходит один, с ожидаемым HEAD из решения о допуске и методом ТП.
			want := []mergeAsk{{repo: repo, number: 7, head: headB, method: method}}
			if !reflect.DeepEqual(f.gh.merges, want) {
				t.Errorf("запросы мержа = %+v; want %+v", f.gh.merges, want)
			}
			if result.Admission == nil || !result.Admission.Admitted || result.Admission.Expected != headB {
				t.Errorf("решение допуска = %+v; want допустим на %s", result.Admission, headB)
			}
			// M — фактический SHA из ответа GitHub — отличается от HEAD PR и сохранён отдельно.
			if mergeM == headB {
				t.Fatalf("коммит мержа %s совпадает с HEAD PR; want различные коммиты", mergeM)
			}
			if result.Stage != store.StageTargetCI || result.SHA != headB || result.Merge != mergeM ||
				!strings.HasPrefix(result.Reason, targetWait) {
				t.Errorf("Merge() = %+v; want %s на HEAD %s с коммитом мержа %s и ожиданием CI",
					result, store.StageTargetCI, headB, mergeM)
			}
			const reason = targetWait + ": PR #7 слит с HEAD " + headB
			f.expectStage(store.StageTargetCI, headB, "PR #7 слит с HEAD "+headB)
			if got := f.attemptNow(); got.Reason != reason || got.MergeSHA != mergeM {
				t.Errorf("попытка = %+v; want причина %q и коммит мержа %s", got, reason, mergeM)
			}
			// Журнал получил одну запись об ожидании с M, без вызова роли.
			after := events(t, f)
			if len(after) != before+1 {
				t.Fatalf("Events() = %d записей, было %d; want на 1 больше", len(after), before)
			}
			if entry := after[before]; entry.Stage != store.StageTargetCI || entry.Reason != reason ||
				entry.SHA != headB || entry.CallID != 0 || entry.Role != "" {
				t.Errorf("запись журнала = %+v; want %s с причиной %q", entry, store.StageTargetCI, reason)
			}
			// CI спрашивается по событию push рабочей ветки на M, и наблюдение сохранено.
			if asks := targetAsks(t, f, reads); asks != 1 || f.gh.keys[len(f.gh.keys)-1] != targetKey {
				t.Errorf("запросов CI целевой ветки = %d, последний ключ %+v; want один запрос %+v после допуска",
					asks, f.gh.keys[len(f.gh.keys)-1], targetKey)
			}
			if check := checkOn(t, f, mergeM); check.Event != github.EventPush || check.Branch != base ||
				check.State != github.CIPending || check.Number != 7 {
				t.Errorf("наблюдение на %s = %+v; want push в %s в состоянии pending", mergeM, check, base)
			}
			if len(f.roles.commands) != commands || len(f.gh.labeled) != 0 {
				t.Errorf("команд %d (было %d), меток %d; want ничего не выдано и не помечено",
					len(f.roles.commands), commands, len(f.gh.labeled))
			}
			// Пока CI целевой ветки не успешен, результат задачи не подтверждён.
			if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
				t.Errorf("Confirmed() при ожидающем CI целевой ветки = %v, %v; want false", confirmed, err)
			}
		})
	}
}

func TestMergeHeldByTheAdmissionSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		violate func(f *fixture)
		reason  string
	}{
		{"advanced base", func(f *fixture) { f.gh.branch = head(9) },
			"база продвинулась, нужна интеграция и новые проверки"},
		{"changed gate", func(f *fixture) { f.gh.files = append(f.gh.files, "Makefile") },
			"изменение гейтов — решение владельца: Makefile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.reviewedOn(headB, commentB, fixedOnB)
			tc.violate(f)
			count := len(events(t, f))

			result := f.merge()
			if result.Stage != store.StageReviewed || result.SHA != headB || result.Merge != "" ||
				!strings.HasPrefix(result.Reason, MergeHeld+": ") || !strings.Contains(result.Reason, tc.reason) {
				t.Errorf("Merge() = %+v; want %s с причинами удержания, в том числе %q",
					result, store.StageReviewed, tc.reason)
			}
			if result.Admission == nil || result.Admission.Admitted {
				t.Errorf("решение допуска = %+v; want удержан", result.Admission)
			}
			if len(f.gh.merges) != 0 {
				t.Errorf("запросов мержа = %d; want 0: удержанный мерж ничего не отправляет", len(f.gh.merges))
			}
			f.expectStage(store.StageReviewed, headB, MergeHeld)
			if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageReviewed ||
				last.Reason != result.Reason {
				t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись об удержании",
					len(events(t, f)), count, last)
			}
			// Повторный шаг повторяет допуск и не дублирует запись с теми же причинами.
			if again := f.merge(); !sameMerge(again, result) || len(events(t, f)) != count+1 || len(f.gh.merges) != 0 {
				t.Errorf("повторный Merge() = %+v, записей %d, запросов %d; want тот же результат без повтора",
					again, len(events(t, f)), len(f.gh.merges))
			}
		})
	}
}

func TestMergeRefusedByGitHubKeepsTheReviewAndIsRepeated(t *testing.T) {
	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.mergeErr = fmt.Errorf("PR %s#7: %w: Pull request is not mergeable.", repo, github.ErrMergeRefused)
	count := len(events(t, f))

	result := f.merge()
	if result.Stage != store.StageReviewed || result.SHA != headB || result.Merge != "" ||
		!strings.HasPrefix(result.Reason, MergeRefused+" (ожидаемый HEAD "+headB+"): ") ||
		!strings.Contains(result.Reason, "Pull request is not mergeable.") {
		t.Errorf("Merge() = %+v; want %s с причиной отказа GitHub", result, store.StageReviewed)
	}
	if len(f.gh.merges) != 1 {
		t.Fatalf("запросов мержа = %d; want 1", len(f.gh.merges))
	}
	f.expectStage(store.StageReviewed, headB, MergeRefused)
	if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageReviewed ||
		last.Reason != result.Reason {
		t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись об отказе",
			len(events(t, f)), count, last)
	}
	// Повторный шаг повторяет допуск и запрос; теперь GitHub вливает PR.
	f.gh.mergeErr = nil
	f.setCI(mergeM, notStarted)
	next := f.merge()
	if next.Stage != store.StageTargetCI || next.Merge != mergeM || len(f.gh.merges) != 2 ||
		f.gh.merges[1].head != headB {
		t.Errorf("повторный Merge() = %+v, запросы %+v; want %s после второго запроса с HEAD %s",
			next, f.gh.merges, store.StageTargetCI, headB)
	}
}

func TestMergeWithAnUnknownOutcomeIsCheckedWithThePullRequestBeforeARepeat(t *testing.T) {
	unknown := fmt.Errorf("PR %s#7: %w: %w", repo, github.ErrMergeUnknown, github.ErrUnavailable)

	// Первый шаг в обоих вариантах: запрос отправлен, ответа нет — причина сохранена в журнале.
	refused := func(f *fixture) MergeResult {
		f.t.Helper()
		f.setCI(mergeM, notStarted)
		f.gh.mergeErr = unknown
		result := f.merge()
		if result.Stage != store.StageReviewed || result.SHA != headB || result.Merge != "" ||
			!strings.HasPrefix(result.Reason, MergeUnknown+" (ожидаемый HEAD "+headB+"): ") ||
			len(f.gh.merges) != 1 {
			f.t.Fatalf("Merge() = %+v, запросы %+v; want %s с причиной неизвестного результата",
				result, f.gh.merges, store.StageReviewed)
		}
		if last := lastEvent(f.t, f); last.Stage != store.StageReviewed || last.Reason != result.Reason {
			f.t.Errorf("последняя запись журнала = %+v; want %s с причиной неизвестного результата",
				last, store.StageReviewed)
		}
		return result
	}

	t.Run("merged after all", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		refused(f)

		// КМ перезапущен: состояние «запрос отправлен, результат неизвестен» сохранено.
		f.restart()
		f.expectStage(store.StageReviewed, headB, MergeUnknown)
		// GitHub подтверждает: PR слит на проверенном HEAD, коммит результата назван. Второго запроса нет.
		f.gh.pull.State, f.gh.pull.Merged, f.gh.pull.MergeSHA = "closed", true, mergeM
		f.trace = nil
		reads := len(f.gh.keys)
		next := f.merge()
		if next.Stage != store.StageTargetCI || next.Merge != mergeM || next.SHA != headB ||
			next.Admission != nil || len(f.gh.merges) != 1 {
			t.Errorf("Merge() = %+v, запросы %+v; want %s с коммитом %s без второго запроса и без нового допуска",
				next, f.gh.merges, store.StageTargetCI, mergeM)
		}
		if want := strings.Join([]string{"github: pull request"}, " > "); strings.Join(f.trace, " > ") != want {
			t.Errorf("порядок запросов = %q; want %q: сверка PR до любого повтора", f.trace, want)
		}
		f.expectStage(store.StageTargetCI, headB, "PR #7 слит с HEAD "+headB)
		if got := f.attemptNow(); got.MergeSHA != mergeM {
			t.Errorf("попытка = %+v; want коммит мержа %s", got, mergeM)
		}
		if asks := targetAsks(t, f, reads); asks != 1 || len(f.gh.keys)-reads != 1 {
			t.Errorf("запросов CI = %d, из них целевой ветки %d; want один запрос целевой ветки", len(f.gh.keys)-reads, asks)
		}
	})

	t.Run("not merged", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		refused(f)

		// КМ перезапущен, GitHub показывает PR открытым: следующий шаг сверяет PR, затем
		// повторяет допуск и запрос.
		f.restart()
		f.expectStage(store.StageReviewed, headB, MergeUnknown)
		f.gh.mergeErr = nil
		f.trace = nil
		next := f.merge()
		if next.Stage != store.StageTargetCI || next.Merge != mergeM || len(f.gh.merges) != 2 ||
			f.gh.merges[1].head != headB {
			t.Errorf("Merge() = %+v, запросы %+v; want повторный запрос с HEAD %s и %s",
				next, f.gh.merges, headB, store.StageTargetCI)
		}
		if next.Admission == nil || !next.Admission.Admitted {
			t.Errorf("решение допуска = %+v; want повторный допуск перед запросом", next.Admission)
		}
		if want := strings.Join([]string{"github: pull request", "github: pull request", "github: merge"}, " > "); strings.Join(f.trace, " > ") != want {
			t.Errorf("порядок запросов = %q; want %q: сначала сверка PR, затем допуск и запрос", f.trace, want)
		}
		f.expectStage(store.StageTargetCI, headB, "PR #7 слит с HEAD "+headB)
		if last := lastEvent(t, f); last.Stage != store.StageTargetCI ||
			last.Reason != targetWait+": PR #7 слит с HEAD "+headB {
			t.Errorf("последняя запись журнала = %+v; want %s с ожиданием CI на %s", last, store.StageTargetCI, mergeM)
		}
	})

	t.Run("merged from another head", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		refused(f)
		f.restart()
		// PR слит с чужим коммитом, который reviewer не проверял: результат не подтверждает ревью.
		f.gh.pull.State, f.gh.pull.Merged, f.gh.pull.MergeSHA, f.gh.pull.HeadSHA = "closed", true, mergeM, head(3)
		result := f.merge()
		want := "PR #7 слит с HEAD " + head(3) + ", а проверен и допущен " + headB + ": результат в " + base +
			" не подтверждает ревью"
		if result.Stage != store.StageNeedsHuman || result.SHA != headB || result.Merge != "" || result.Reason != want ||
			len(f.gh.merges) != 1 || len(f.gh.labels) != 1 {
			t.Errorf("Merge() = %+v, запросы %+v, метки %v; want %s с причиной %q, одним запросом и меткой у человека",
				result, f.gh.merges, f.gh.labels, store.StageNeedsHuman, want)
		}
		f.expectStage(store.StageNeedsHuman, headB, "не подтверждает ревью")
		if got := f.attemptNow(); got.MergeSHA != "" {
			t.Errorf("попытка = %+v; want без коммита мержа: чужой коммит не записывается как результат", got)
		}
	})

	t.Run("merged without the commit of the merge", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		refused(f)
		f.restart()
		saved := f.attemptNow()
		f.gh.pull.State, f.gh.pull.Merged = "closed", true
		if _, err := f.d.Merge(context.Background(), f.task.ID); !errors.Is(err, github.ErrMergeUnknown) {
			t.Errorf("Merge() error = %v; want %v: слитый PR без коммита результата не подтверждает мерж", err, github.ErrMergeUnknown)
		}
		if got := f.attemptNow(); got != saved || len(f.gh.merges) != 1 {
			t.Errorf("после ошибки попытка = %+v, запросы %d; want прежняя %+v без нового запроса", got, len(f.gh.merges), saved)
		}
	})
}

func TestTargetChecksCompleteTheTaskOnlyWhenTheyPass(t *testing.T) {
	t.Run("checks of the pull request are not the checks of the merge", func(t *testing.T) {
		f := newFixture(t, 0)
		f.merged()
		// CI на HEAD PR упал, а на коммите мержа ещё не запускался: ожидание сохраняется.
		f.setCI(headB, github.Check{Name: "check", State: github.CIFailure, Status: "completed", Conclusion: "failure", URL: jobURL})
		f.setCI(mergeM, notStarted)
		count, reads := len(events(t, f)), len(f.gh.keys)

		result := f.merge()
		if result.Stage != store.StageTargetCI || result.Merge != mergeM || result.SHA != headB ||
			result.Reason != targetWait+": обязательный CI идёт, ещё не запущен или отменён: check: отсутствует" {
			t.Errorf("Merge() = %+v; want ожидание %s с причиной о незапущенных проверках",
				result, store.StageTargetCI)
		}
		if len(f.gh.merges) != 1 || len(events(t, f)) != count || len(f.gh.labeled) != 0 {
			t.Errorf("запросов мержа %d, записей %d (было %d), меток %d; want без повтора и без новых записей",
				len(f.gh.merges), len(events(t, f)), count, len(f.gh.labeled))
		}
		if asks := targetAsks(t, f, reads); asks != 1 || len(f.gh.keys)-reads != 1 {
			t.Errorf("запросов CI = %d, из них целевой ветки %d; want один запрос целевой ветки", len(f.gh.keys)-reads, asks)
		}
	})

	t.Run("running checks keep the wait", func(t *testing.T) {
		f := newFixture(t, 0)
		f.merged()
		running := github.Check{Name: "check", State: github.CIPending, Status: "in_progress"}
		f.setCI(mergeM, running)
		reads := len(f.gh.keys)

		if got := f.step(); got.Stage != store.StageTargetCI || got.SHA != headB ||
			got.Reason != targetWait+": обязательный CI идёт, ещё не запущен или отменён: check: не завершена (in_progress)" {
			t.Errorf("Step() = %+v; want %s с причиной о идущих проверках", got, store.StageTargetCI)
		}
		if asks := targetAsks(t, f, reads); asks != 1 || len(f.gh.keys)-reads != 1 {
			t.Errorf("запросов CI = %d, из них целевой ветки %d; want один запрос целевой ветки", len(f.gh.keys)-reads, asks)
		}
	})

	t.Run("success confirms the result and waits for the closing of the issue", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.merged()
		delete(f.gh.ci, mergeM)
		count := len(events(t, f))

		result := f.merge()
		const confirmed = ResultConfirmed + "CI целевой ветки в " + base + " на " + mergeM + " успешен"
		if result.Stage != store.StageClosing || result.Merge != mergeM || result.SHA != headB || result.Reason != confirmed ||
			!strings.Contains(result.Cause, "issue #11 ещё не закрыта") {
			t.Errorf("Merge() = %+v; want %s с причиной %q: задача не выполнена, пока issue не закрыта после результата",
				result, store.StageClosing, confirmed)
		}
		f.expectStage(store.StageClosing, headB, "успешен")
		if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageClosing ||
			last.Reason != confirmed || last.CallID != 0 {
			t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись о подтверждённом результате",
				len(events(t, f)), count, last)
		}
		if check := checkOn(t, f, mergeM); check.Event != github.EventPush || check.State != github.CISuccess {
			t.Errorf("наблюдение на %s = %+v; want успешный push", mergeM, check)
		}
		// Результат подтверждён, но задача не выполнена: зависимые задачи ждут закрытия issue.
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
			t.Errorf("Confirmed() после успеха CI целевой ветки = %v, %v; want false: issue ещё не закрыта",
				confirmed, err)
		}
		// Без политики КМ ничего не закрывает: issue закрывает оператор, как в M1.
		if len(f.gh.merges) != 1 || len(f.gh.labeled) != 0 || len(f.gh.closes) != 0 {
			t.Errorf("запросов мержа %d, меток %d, запросов закрытия %d; want один запрос мержа, без меток и без закрытия",
				len(f.gh.merges), len(f.gh.labeled), len(f.gh.closes))
		}
		// Повторный шаг в closing читает GitHub и ждёт дальше.
		if again := f.merge(); !sameMerge(again, result) || again.Cause == "" || len(events(t, f)) != count+1 ||
			len(f.gh.closes) != 0 {
			t.Errorf("повторный Merge() = %+v, записей %d, запросов закрытия %d; want то же ожидание без новой записи",
				again, len(events(t, f)), len(f.gh.closes))
		}

		// Оператор закрыл issue после результата: задача выполнена, повторные шаги возвращают
		// сохранённое состояние.
		f.gh.closed("MinistrBob", github.IssueCompleted, time.Now().Add(time.Minute))
		done := f.merge()
		const closed = "issue #11 закрыта после результата на " + mergeM + ": событие CE_1 в "
		if done.Stage != store.StageDone || done.Merge != mergeM || done.SHA != headB ||
			!strings.HasPrefix(done.Reason, closed) || !strings.HasSuffix(done.Reason, "(учётная запись MinistrBob) — задача выполнена") {
			t.Errorf("Merge() после закрытия issue = %+v; want %s с причиной с %q", done, store.StageDone, closed)
		}
		f.expectStage(store.StageDone, headB, "задача выполнена")
		if last := lastEvent(t, f); len(events(t, f)) != count+2 || last.Stage != store.StageDone || last.CallID != 0 {
			t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись о выполнении",
				len(events(t, f)), count, last)
		}
		if closure, err := f.st.Closure(ctx, f.attempt.ID); err != nil || closure.MergeSHA != mergeM || closure.ResultAt.IsZero() ||
			closure.EventID != "CE_1" || closure.ClosedBy != "MinistrBob" || !closure.AskedAt.IsZero() {
			t.Errorf("Closure() = %+v, %v; want результат на %s, событие CE_1 от MinistrBob и ни одного запроса КМ",
				closure, err, mergeM)
		}
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || !confirmed {
			t.Errorf("Confirmed() после закрытия issue = %v, %v; want true", confirmed, err)
		}
		if again := f.merge(); again != done {
			t.Errorf("повторный Merge() = %+v; want %+v", again, done)
		}
		if got := f.step(); got.Stage != store.StageDone || got.Reason != done.Reason || len(events(t, f)) != count+2 {
			t.Errorf("Step() в done = %+v; want сохранённые стадия и причина без новой записи", got)
		}
	})

	t.Run("cancelled run keeps the wait", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.merged()
		f.setCI(mergeM, github.Check{Name: "check", State: github.CIPending, Status: "completed", Conclusion: "cancelled", URL: jobURL})
		count := len(events(t, f))

		result := f.merge()
		if result.Stage != store.StageTargetCI || result.Merge != mergeM || result.SHA != headB ||
			result.Reason != targetWait+": обязательный CI идёт, ещё не запущен или отменён: check: запуск отменён" {
			t.Errorf("Merge() = %+v; want ожидание %s с причиной об отменённом запуске", result, store.StageTargetCI)
		}
		// Отмена — не успех и не сбой: нового запуска ждут, к человеку не уходят.
		if len(events(t, f)) != count || len(f.gh.labeled) != 0 || len(f.gh.merges) != 1 {
			t.Errorf("записей %d (было %d), меток %d, запросов мержа %d; want без новых записей, меток и запросов",
				len(events(t, f)), count, len(f.gh.labeled), len(f.gh.merges))
		}
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
			t.Errorf("Confirmed() после отмены запуска = %v, %v; want false: отменённый запуск не успех", confirmed, err)
		}
	})

	for _, tc := range []struct {
		name   string
		check  github.Check
		failed string
	}{
		{"failure", github.Check{Name: "check", State: github.CIFailure, Status: "completed", Conclusion: "failure", URL: jobURL},
			"check: failure " + jobURL},
		{"timed out", github.Check{Name: "check", State: github.CIFailure, Status: "completed", Conclusion: "timed_out", URL: jobURL},
			"check: failure (timed_out) " + jobURL},
	} {
		t.Run(tc.name+" ends in the human", func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.merged()
			f.setCI(mergeM, tc.check)
			count := len(events(t, f))

			result := f.merge()
			want := TargetCIFailed + mergeM + " не прошёл: " + tc.failed
			if result.Stage != store.StageNeedsHuman || result.Merge != mergeM || result.SHA != headB ||
				result.Reason != want {
				t.Errorf("Merge() = %+v; want %s с причиной %q", result, store.StageNeedsHuman, want)
			}
			f.expectStage(store.StageNeedsHuman, headB, TargetCIFailed)
			if last := lastEvent(t, f); len(events(t, f)) != count+1 || last.Stage != store.StageNeedsHuman ||
				last.Reason != want {
				t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись об ожидании человека",
					len(events(t, f)), count, last)
			}
			if len(f.gh.labeled) != 1 || f.gh.labeled[0] != 11 || len(f.gh.labels) != 1 ||
				f.gh.labels[0] != store.LabelNeedsHuman {
				t.Errorf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
			}
			// Сбой CI целевой ветки останавливает следующую выдачу: результат не подтверждён.
			if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
				t.Errorf("Confirmed() после %s = %v, %v; want false", tc.name, confirmed, err)
			}
			if len(f.gh.merges) != 1 {
				t.Errorf("запросов мержа = %d; want 1", len(f.gh.merges))
			}
			if again := f.merge(); again != result {
				t.Errorf("повторный Merge() = %+v; want сохранённое %+v", again, result)
			}
		})
	}
}

func TestRestartContinuesTheWaitForTheTargetChecksWithoutASecondRequest(t *testing.T) {
	f := newFixture(t, 0)
	f.merged()
	// КМ перезапущен после мержа: M и стадия сохранены, запуск CI целевой ветки ещё не появился.
	f.restart()
	f.expectStage(store.StageTargetCI, headB, "PR #7 слит с HEAD "+headB)
	if got := f.attemptNow(); got.MergeSHA != mergeM {
		t.Errorf("попытка = %+v; want коммит мержа %s", got, mergeM)
	}
	for name, step := range map[string]func() (string, string){
		"Step":  func() (string, string) { got := f.step(); return got.Stage, "" },
		"Merge": func() (string, string) { got := f.merge(); return got.Stage, got.Merge },
	} {
		reads := len(f.gh.keys)
		stage, merge := step()
		if stage != store.StageTargetCI || len(f.gh.merges) != 1 {
			t.Errorf("%s() после перезапуска = стадия %q, запросов %d; want %s без повторного запроса",
				name, stage, len(f.gh.merges), store.StageTargetCI)
		}
		if name == "Merge" && merge != mergeM {
			t.Errorf("Merge() после перезапуска называет коммит %q; want %s", merge, mergeM)
		}
		if asks := targetAsks(t, f, reads); asks != 1 || len(f.gh.keys)-reads != 1 {
			t.Errorf("%s: запросов CI = %d, из них целевой ветки %d; want один запрос целевой ветки",
				name, len(f.gh.keys)-reads, asks)
		}
	}

	// Обязательные проверки push на M прошли: результат подтверждён, задача ждёт закрытия issue
	// после результата; запроса мержа больше нет.
	delete(f.gh.ci, mergeM)
	if got := f.step(); got.Stage != store.StageClosing || got.SHA != headB || len(f.gh.merges) != 1 {
		t.Errorf("Step() после успеха CI целевой ветки = %+v, запросов %d; want %s без повторного запроса",
			got, len(f.gh.merges), store.StageClosing)
	}
	if confirmed, err := f.st.Confirmed(context.Background(), f.task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() до закрытия issue = %v, %v; want false: закрытие ещё не подтверждено", confirmed, err)
	}

	// Оператор закрыл issue после результата, затем КМ перезапущен: запись результата переживает
	// перезапуск, и первый же шаг сверяет закрытие с GitHub и завершает задачу.
	f.gh.closed("MinistrBob", github.IssueCompleted, time.Now().Add(time.Minute))
	f.restart()
	f.expectStage(store.StageClosing, headB, "результат подтверждён")
	done := f.step()
	if done.Stage != store.StageDone || done.SHA != headB || len(f.gh.merges) != 1 ||
		len(f.gh.closes) != 0 || !strings.HasPrefix(done.Reason, "issue #11 закрыта после результата на "+mergeM+": событие CE_1") {
		t.Errorf("Step() после перезапуска = %+v, запросов %d; want %s по событию закрытия без повторного запроса",
			done, len(f.gh.merges), store.StageDone)
	}
	if confirmed, err := f.st.Confirmed(context.Background(), f.task.ID); err != nil || !confirmed {
		t.Errorf("Confirmed() = %v, %v; want true", confirmed, err)
	}
	// Повторный перезапуск в done ничего не читает и не меняет.
	f.restart()
	if again := f.step(); again.Stage != store.StageDone || again.Reason != done.Reason || len(f.gh.closes) != 0 {
		t.Errorf("Step() в done после перезапуска = %+v; want сохранённое состояние", again)
	}
}

func TestMergeRefusesAnAttemptOutsideTheMergeStages(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	if _, err := f.d.Merge(ctx, f.task.ID); !errors.Is(err, ErrNotReviewed) || !strings.Contains(err.Error(), store.StageDeveloping) {
		t.Errorf("Merge() в %s error = %v; want %v со стадией попытки", store.StageDeveloping, err, ErrNotReviewed)
	}
	if len(f.gh.merges) != 0 {
		t.Errorf("запросов мержа = %d; want 0", len(f.gh.merges))
	}
	f.expectStage(store.StageDeveloping, "", "")

	// Ожидание человека и выполненная задача возвращают сохранённое состояние, ничего не спрашивая.
	reads := len(f.gh.keys)
	for _, stage := range []string{store.StageNeedsHuman, store.StageDone} {
		if _, err := f.st.SetStage(ctx, f.attempt.ID, stage, "решение "+stage, headA, 0, ""); err != nil {
			t.Fatalf("SetStage(%s) error = %v", stage, err)
		}
		want := MergeResult{Result: Result{Stage: stage, Reason: "решение " + stage, SHA: headA}}
		if got, err := f.d.Merge(ctx, f.task.ID); err != nil || got != want {
			t.Errorf("Merge() в %s = %+v, %v; want сохранённые %+v", stage, got, err, want)
		}
	}
	if len(f.gh.keys) != reads || len(f.gh.merges) != 0 || len(f.roles.commands) != 0 {
		t.Errorf("обращения к CI %d, запросов мержа %d, команд %d; want без обращений",
			len(f.gh.keys)-reads, len(f.gh.merges), len(f.roles.commands))
	}
}

func TestMergeMethodOfTheConfigIsValidated(t *testing.T) {
	f := newFixture(t, 0)
	config := f.config
	config.MergeMethod = "force"
	if _, err := New(f.st, f.gh, f.roles, config); !errors.Is(err, ErrInvalid) {
		t.Errorf("New() с неизвестным методом error = %v; want %v", err, ErrInvalid)
	}
	if f.d.config.MergeMethod != github.MergeCommit {
		t.Errorf("метод по умолчанию = %q; want %s", f.d.config.MergeMethod, github.MergeCommit)
	}
	config.MergeMethod = " squash "
	if d, err := New(f.st, f.gh, f.roles, config); err != nil || d.config.MergeMethod != github.MergeSquash {
		t.Errorf("New() со squash = %+v, %v; want метод %s", d, err, github.MergeSquash)
	}

	// Шаг мержа не нуждается в исполнителе: NewMerger собирает его из параметров допуска и метода.
	if _, err := NewMerger(nil, f.gh, MergeConfig{Repo: repo, Base: base, Checks: github.Actions("check"), Reviewer: reviewer}); !errors.Is(err, ErrInvalid) {
		t.Errorf("NewMerger() без хранилища error = %v; want %v", err, ErrInvalid)
	}
	for _, tc := range []struct {
		name   string
		change func(*MergeConfig)
	}{
		{"no repo", func(c *MergeConfig) { c.Repo = "" }},
		{"no base", func(c *MergeConfig) { c.Base = "" }},
		{"no checks", func(c *MergeConfig) { c.Checks = nil }},
		{"no reviewer", func(c *MergeConfig) { c.Reviewer = "" }},
		{"absolute path", func(c *MergeConfig) { c.Allowed = []string{"/etc"} }},
		{"unknown method", func(c *MergeConfig) { c.Method = "force" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := MergeConfig{Repo: repo, Base: base, Checks: github.Actions("check"), Reviewer: reviewer,
				Allowed: []string{"cmd/kilo-man/"}}
			tc.change(&config)
			if _, err := NewMerger(f.st, f.gh, config); !errors.Is(err, ErrInvalid) {
				t.Errorf("NewMerger() error = %v; want %v", err, ErrInvalid)
			}
		})
	}
	f.reviewedOn(headB, commentB, fixedOnB)
	f.setCI(mergeM, notStarted)
	merger, err := NewMerger(f.st, f.gh, MergeConfig{Repo: repo, Base: base, Checks: github.Actions("check"), Reviewer: reviewer,
		Allowed: []string{"cmd/kilo-man/"}, Method: github.MergeRebase})
	if err != nil {
		t.Fatalf("NewMerger() error = %v", err)
	}
	got, err := merger.Merge(context.Background(), f.task.ID)
	if err != nil || got.Stage != store.StageTargetCI || got.Merge != mergeM || len(f.gh.merges) != 1 ||
		f.gh.merges[0].method != github.MergeRebase {
		t.Errorf("Merge() сборщика = %+v, %v, запросы %+v; want %s с запросом методом %s",
			got, err, f.gh.merges, store.StageTargetCI, github.MergeRebase)
	}
}
