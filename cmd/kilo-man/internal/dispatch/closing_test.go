package dispatch

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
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

// closingPolicy is the policy of the project as the closing of the issue needs it: the
// coordinator merges by its rule, and closes the issue by auto; the owner decides otherwise.
func closingPolicy(auto bool) *Exception {
	return &Exception{Human: true, AutoMerge: true, AutoClose: auto, Version: policyVersion, Deciders: theOwner}
}

// TestClosingByTheOwnerWaitsForTheEventAndClosesNothing covers the first criterion: with
// human.close_issue on the coordinator closes nothing. Once the result is confirmed the task
// goes to the human with the label, one notice of the kind close and its pending delivery
// event; a repeated step finds the same notice and sets no label again. The closing of the
// issue by the owner after the result is the answer (the fifth criterion): the notice is
// resolved by the event, the label leaves the issue, and only then the task is done and its
// result counts for the tasks that need it.
func TestClosingByTheOwnerWaitsForTheEventAndClosesNothing(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.config.Exception = closingPolicy(false)
	f.restart()
	f.merged()
	delete(f.gh.ci, mergeM)
	count := len(events(t, f))

	result := f.merge()
	const reason = ResultConfirmed + "CI целевой ветки в " + base + " на " + mergeM +
		" успешен; нужно закрытие issue владельцем (human.close_issue = true, политика " + policyVersion + ")"
	if result.Stage != store.StageNeedsHuman || result.Merge != mergeM || result.SHA != headB || result.Reason != reason ||
		len(f.gh.closes) != 0 {
		t.Fatalf("Merge() = %+v, запросов закрытия %d; want ожидание человека с причиной %q и ни одного запроса закрытия",
			result, len(f.gh.closes), reason)
	}
	f.expectStage(store.StageNeedsHuman, headB, "human.close_issue = true")
	if len(f.gh.labeled) != 1 || f.gh.labeled[0] != 11 || len(f.gh.labels) != 1 ||
		f.gh.labels[0] != store.LabelNeedsHuman {
		t.Fatalf("метки = %v %v; want %s на issue 11", f.gh.labeled, f.gh.labels, store.LabelNeedsHuman)
	}
	open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen)
	if err != nil || len(open) != 1 {
		t.Fatalf("открытые обращения = %+v, %v; want одно", open, err)
	}
	notice := open[0]
	if notice.Kind != CloseKind || notice.Object != "issue #11" || notice.Version != mergeM || notice.Number != 11 ||
		notice.Discussion != f.task.URL || notice.PolicyVersion != policyVersion || notice.Reason != reason ||
		notice.Question != "Закрыть issue #11 как выполненную после результата на "+mergeM+"?" || len(notice.Options) != 1 ||
		notice.Options[0].Action != "approve" {
		t.Errorf("обращение = %+v; want обращение вида close об issue 11 на коммите мержа с вопросом о закрытии", notice)
	}
	if delivery, err := f.st.Delivery(ctx, notice.ID); err != nil || delivery.State != store.DeliveryPending {
		t.Errorf("Delivery() = %+v, %v; want событие доставки в состоянии pending", delivery, err)
	}
	if last := lastEvent(t, f); len(events(t, f)) != count+2 || last.Stage != store.StageNeedsHuman ||
		last.Reason != reason || last.ID == 0 {
		t.Errorf("журнал = %d записей (было %d), последняя %+v; want записи о результате и об ожидании человека",
			len(events(t, f)), count, last)
	}
	if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() в ожидании закрытия = %v, %v; want false: потомки ждут подтверждения закрытия",
			confirmed, err)
	}

	// Повторный шаг читает GitHub, находит то же обращение и ждёт: ни новой метки, ни записи.
	if got := f.step(); got.Stage != store.StageNeedsHuman || !strings.Contains(got.Cause, "issue #11 ещё не закрыта") ||
		len(f.gh.closes) != 0 || len(f.gh.labeled) != 1 || len(events(t, f)) != count+2 {
		t.Errorf("Step() в ожидании = %+v, запросов закрытия %d, меток %d, записей %d; want то же ожидание без запроса",
			got, len(f.gh.closes), len(f.gh.labeled), len(events(t, f)))
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 1 ||
		open[0].ID != notice.ID {
		t.Errorf("открытые обращения после повтора = %+v, %v; want обращение %d без замены", open, err, notice.ID)
	}

	// Владелец закрыл issue после результата: событие закрывает обращение, метка уходит, задача выполнена.
	at := time.Now().Add(time.Minute).Truncate(time.Second)
	f.gh.closed("MinistrBob", github.IssueCompleted, at)
	done := f.step()
	if done.Stage != store.StageDone || done.SHA != headB || !strings.HasPrefix(done.Reason,
		"issue #11 закрыта после результата на "+mergeM+": событие CE_1 в ") {
		t.Errorf("Step() после закрытия issue владельцем = %+v; want %s по событию закрытия", done, store.StageDone)
	}
	if len(f.gh.closes) != 0 || len(f.gh.labeled) != 1 || len(f.gh.unlabeled) != 1 || len(f.gh.removed) != 1 ||
		f.gh.removed[0] != store.LabelNeedsHuman {
		t.Errorf("запросов закрытия %d, меток %d, снятий %v %v; want ни одного запроса и метка снята",
			len(f.gh.closes), len(f.gh.labeled), f.gh.unlabeled, f.gh.removed)
	}
	if last := lastEvent(t, f); len(events(t, f)) != count+3 || last.Stage != store.StageDone {
		t.Errorf("журнал = %d записей (было %d), последняя %+v; want одна запись о выполнении",
			len(events(t, f)), count, last)
	}
	decision, err := f.st.Decision(ctx, notice.ID)
	if err != nil || decision.Kind != CloseKind || decision.Object != "issue #11" || decision.Version != mergeM ||
		decision.Action != "approve" || decision.Author != "MinistrBob" || decision.CommentID != "CE_1" ||
		decision.CommentURL != f.task.URL || decision.PolicyVersion != policyVersion || !decision.CreatedAt.Equal(at) {
		t.Errorf("Decision() = %+v, %v; want решение владельца — само закрытие: событие CE_1 в %s", decision, err, at)
	}
	if closure, err := f.st.Closure(ctx, f.attempt.ID); err != nil || closure.EventID != "CE_1" ||
		closure.ClosedBy != "MinistrBob" || !closure.ClosedAt.Equal(at) || !closure.AskedAt.IsZero() {
		t.Errorf("Closure() = %+v, %v; want событие CE_1 от MinistrBob в %s и ни одного запроса КМ", closure, err, at)
	}
	if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || !confirmed {
		t.Errorf("Confirmed() после закрытия issue = %v, %v; want true", confirmed, err)
	}
	if again := f.step(); again != done || len(events(t, f)) != count+3 {
		t.Errorf("Step() в done = %+v, записей %d; want сохранённое состояние без новой записи", again, len(events(t, f)))
	}
}

// TestClosingByTheCoordinatorHappensOnceAndIsCheckedAgainstGitHub covers the second criterion:
// with human.close_issue off the coordinator closes the issue as completed itself — once, after
// the checks of the push to the working branch passed —, reads the state back from GitHub and
// completes the task only on the event of the closing. A lost answer costs no second request:
// the next step — after a restart — reads the issue, finds it closed and confirms the closing.
// A request that never reached GitHub leaves the issue open, and the next step asks again.
func TestClosingByTheCoordinatorHappensOnceAndIsCheckedAgainstGitHub(t *testing.T) {
	t.Run("closed once and checked against GitHub", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.config.Exception = closingPolicy(true)
		f.restart()
		f.merged()
		delete(f.gh.ci, mergeM)
		count := len(events(t, f))

		result := f.merge()
		if result.Stage != store.StageDone || result.Merge != mergeM || result.SHA != headB || !strings.HasPrefix(
			result.Reason, "issue #11 закрыта после результата на "+mergeM+": событие CE_1 в ") ||
			!strings.HasSuffix(result.Reason, "(учётная запись MinistrBob) — задача выполнена") {
			t.Fatalf("Merge() = %+v; want %s по событию закрытия после одного запроса", result, store.StageDone)
		}
		if want := []closeAsk{{repo: repo, number: 11}}; !reflect.DeepEqual(f.gh.closes, want) {
			t.Errorf("запросы закрытия = %+v; want ровно один %+v", f.gh.closes, want)
		}
		if f.gh.issue.State != github.IssueStateClosed || f.gh.issue.StateReason != github.IssueCompleted {
			t.Errorf("issue = %+v; want закрыта как выполненная", f.gh.issue)
		}
		// Ни метки, ни обращения: вопрос владельцу не задавался; метка ожидания всё равно снимается
		// с закрытой issue.
		if len(f.gh.labeled) != 0 || len(f.gh.unlabeled) != 1 || len(f.gh.removed) != 1 {
			t.Errorf("метки = %v, снятия = %v; want ни одной метки и одно снятие после закрытия",
				f.gh.labeled, f.gh.unlabeled)
		}
		if notices, err := f.st.AttemptNotices(ctx, f.attempt.ID, ""); err != nil || len(notices) != 0 {
			t.Errorf("обращения = %+v, %v; want ни одного", notices, err)
		}
		if last := lastEvent(t, f); len(events(t, f)) != count+2 || last.Stage != store.StageDone ||
			events(t, f)[count].Stage != store.StageClosing {
			t.Errorf("журнал = %d записей (было %d), последняя %+v; want записи о результате и о выполнении",
				len(events(t, f)), count, last)
		}
		closure, err := f.st.Closure(ctx, f.attempt.ID)
		if err != nil || closure.AskedAt.IsZero() || closure.EventID != "CE_1" || closure.ClosedBy != coordinator ||
			closure.ClosedAt.Before(closure.ResultAt) || closure.MergeSHA != mergeM {
			t.Errorf("Closure() = %+v, %v; want запрос КМ и событие CE_1 после результата на %s", closure, err, mergeM)
		}
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || !confirmed {
			t.Errorf("Confirmed() после закрытия issue = %v, %v; want true", confirmed, err)
		}
		// Повторные шаги в done ничего не просят у GitHub.
		if again := f.merge(); again != result || len(f.gh.closes) != 1 {
			t.Errorf("повторный Merge() = %+v, запросов %d; want сохранённое состояние без нового запроса",
				again, len(f.gh.closes))
		}
	})

	t.Run("lost answer: the repeat reads the state and sends no second request", func(t *testing.T) {
		f := newFixture(t, 0)
		ctx := context.Background()
		f.config.Exception = closingPolicy(true)
		f.restart()
		f.merged()
		delete(f.gh.ci, mergeM)

		// Ответ GitHub на запрос закрытия потерян: исход неизвестен, задача не выполнена.
		f.gh.closeErr = fmt.Errorf("issue %s#11: %w: %w", repo, github.ErrCloseUnknown, github.ErrUnavailable)
		kept := f.merge()
		if kept.Stage != store.StageClosing || kept.Merge != mergeM || !strings.HasPrefix(kept.Reason, CloseUnknown+": issue #11: ") ||
			len(f.gh.closes) != 1 {
			t.Fatalf("Merge() при потерянном ответе = %+v, запросов %d; want %s с причиной о неизвестном исходе и один запрос",
				kept, len(f.gh.closes), store.StageClosing)
		}
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
			t.Errorf("Confirmed() при неизвестном исходе = %v, %v; want false", confirmed, err)
		}
		closure, err := f.st.Closure(ctx, f.attempt.ID)
		if err != nil || closure.AskedAt.IsZero() || closure.EventID != "" {
			t.Errorf("Closure() при неизвестном исходе = %+v, %v; want записанный запрос и ни одного события", closure, err)
		}

		// КМ перезапущен: первый шаг сверяет состояние с GitHub и подтверждает закрытие без второго запроса.
		f.restart()
		f.expectStage(store.StageClosing, headB, CloseUnknown)
		done := f.step()
		if done.Stage != store.StageDone || !strings.HasPrefix(done.Reason,
			"issue #11 закрыта после результата на "+mergeM+": событие CE_1 в ") || len(f.gh.closes) != 1 {
			t.Errorf("Step() после перезапуска = %+v, запросов %d; want %s по сверке без второго запроса",
				done, len(f.gh.closes), store.StageDone)
		}
		if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || !confirmed {
			t.Errorf("Confirmed() после сверки = %v, %v; want true", confirmed, err)
		}
	})

	t.Run("a request that did not reach GitHub is repeated", func(t *testing.T) {
		f := newFixture(t, 0)
		f.config.Exception = closingPolicy(true)
		f.restart()
		f.merged()
		delete(f.gh.ci, mergeM)
		f.gh.closeErr, f.gh.closeUnreached = fmt.Errorf("%w", github.ErrCloseUnknown), true

		if kept := f.merge(); kept.Stage != store.StageClosing || f.gh.issue.State == github.IssueStateClosed ||
			len(f.gh.closes) != 1 {
			t.Fatalf("Merge() = %+v, issue %+v, запросов %d; want ожидание с открытой issue после одного запроса",
				kept, f.gh.issue, len(f.gh.closes))
		}
		// GitHub получил второй запрос: закрытие выполнено и подтверждено событием.
		f.gh.closeErr, f.gh.closeUnreached = nil, false
		if done := f.merge(); done.Stage != store.StageDone || len(f.gh.closes) != 2 {
			t.Errorf("Merge() повторно = %+v, запросов %d; want %s после второго запроса", done, len(f.gh.closes),
				store.StageDone)
		}
	})
}

// TestTheFlagOfTheClosingTurnedOffEndsTheWaitForTheOwner covers the change of the mode during
// the wait: the owner was waited for, and the flag human.close_issue was turned off in the
// policy. The next step withdraws the notice, takes the label off and returns the attempt to
// the stage closing, where the coordinator closes the issue by the rule of the policy.
func TestTheFlagOfTheClosingTurnedOffEndsTheWaitForTheOwner(t *testing.T) {
	f := newFixture(t, 0)
	ctx := context.Background()
	f.config.Exception = closingPolicy(false)
	f.restart()
	f.merged()
	delete(f.gh.ci, mergeM)
	if got := f.merge(); got.Stage != store.StageNeedsHuman {
		t.Fatalf("Merge() = %+v; want ожидание владельца", got)
	}

	f.config.Exception = closingPolicy(true)
	f.restart()
	returned := f.step()
	if returned.Stage != store.StageClosing || returned.SHA != headB || !strings.HasPrefix(returned.Reason, ResultConfirmed) ||
		!strings.Contains(returned.Reason, f.config.Exception.decidedBy(CloseKind)) || len(f.gh.closes) != 0 {
		t.Fatalf("Step() после смены флага = %+v, запросов %d; want возврат в %s с решением КМ", returned,
			len(f.gh.closes), store.StageClosing)
	}
	notices, err := f.st.AttemptNotices(ctx, f.attempt.ID, "")
	if err != nil || len(notices) != 1 || notices[0].Kind != CloseKind || notices[0].State != store.NoticeWithdrawn {
		t.Errorf("обращения = %+v, %v; want обращение вида close отозвано", notices, err)
	}
	if len(f.gh.removed) != 1 || f.gh.removed[0] != store.LabelNeedsHuman {
		t.Errorf("снятые метки = %v; want %s снята", f.gh.removed, store.LabelNeedsHuman)
	}
	if done := f.step(); done.Stage != store.StageDone || len(f.gh.closes) != 1 {
		t.Errorf("Step() в closing = %+v, запросов %d; want %s после одного запроса закрытия", done, len(f.gh.closes),
			store.StageDone)
	}
}

// TestAnIssueClosedBeforeTheResultGoesToTheHuman covers the fourth criterion for a closing that
// came too early: an issue closed while the checks of the push to the working branch do not
// pass yet goes to the human at once — by the flag human.exception as a notice or as the end
// without success —, and the task is not complete: nothing is closed by the coordinator, and
// the result is not confirmed for the tasks that need it.
func TestAnIssueClosedBeforeTheResultGoesToTheHuman(t *testing.T) {
	for _, tc := range []struct {
		name  string
		human bool
		want  string
		stage string
		// notice says that the exception of the task makes an open notice of its kind.
		notice bool
	}{
		{"wait for the human", true, TargetCIClosed, store.StageNeedsHuman, true},
		{"end without success", false, TargetCIClosed + ": issue #11 закрыта, а " + targetWait +
			" ещё не успешен; откройте issue и закройте её после результата либо прекратите задачу" +
			(&Exception{Version: policyVersion}).coordinatorDecision(),
			store.StageUnsuccessful, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			f.config.Exception = &Exception{Human: tc.human, AutoMerge: true, AutoClose: true, Version: policyVersion,
				Deciders: theOwner}
			f.restart()
			f.merged()
			count := len(events(t, f))
			// Issue закрыта — автоматически по ссылке закрытия при мерже или человеком, — а CI целевой
			// ветки ещё идёт.
			f.gh.closed("MinistrBob", github.IssueCompleted, time.Now())

			got := f.merge()
			if got.Stage != tc.stage || got.Merge != mergeM || !strings.HasPrefix(got.Reason, tc.want) || len(f.gh.closes) != 0 {
				t.Fatalf("Merge() = %+v, запросов закрытия %d; want %s с причиной %q и ни одного запроса закрытия",
					got, len(f.gh.closes), tc.stage, tc.want)
			}
			notices, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen)
			if want := map[bool]int{true: 1, false: 0}[tc.notice]; err != nil || len(notices) != want ||
				tc.notice && notices[0].Kind != ExceptionKind {
				t.Errorf("обращения = %+v, %v; want %d открытых обращений об исключении", notices, err, want)
			}
			if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
				t.Errorf("Confirmed() после раннего закрытия = %v, %v; want false: потомки не разблокированы",
					confirmed, err)
			}
			if len(events(t, f)) != count+1 {
				t.Errorf("записей %d (было %d); want одна новая запись", len(events(t, f)), count)
			}
			// Повторный шаг ничего не закрывает.
			if again := f.merge(); again.Stage != tc.stage || len(f.gh.closes) != 0 {
				t.Errorf("повторный Merge() = %+v, запросов %d; want то же состояние без запроса закрытия",
					again, len(f.gh.closes))
			}
		})
	}
}

// TestAClosingThatDoesNotStandGoesToTheHuman covers the fourth criterion once the result is
// confirmed: a closing that was taken back — the issue was closed and opened again after the
// result —, a closing as cancelled (not planned) and a closing by an account that decides
// nothing for the project confirm nothing. They go to the human by the existing way of an
// exception: an open notice while human.exception is on, the end without success when it is
// off. The task is not complete, and the coordinator closes nothing.
func TestAClosingThatDoesNotStandGoesToTheHuman(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(f *fixture)
		want    string
	}{
		{"closed and opened again after the result", func(f *fixture) {
			f.gh.closed("MinistrBob", github.IssueCompleted, time.Now())
			f.gh.reopened("MinistrBob", time.Now())
		}, "issue #11 закрыта и открыта снова после результата на " + mergeM},
		{"closed as not planned", func(f *fixture) { f.gh.closed("MinistrBob", github.IssueNotPlanned, time.Now()) },
			"issue #11 закрыта как отменённая (not planned)"},
		{"closed by an account that decides nothing", func(f *fixture) {
			f.gh.closed("stranger", github.IssueCompleted, time.Now())
		}, "issue #11 закрыта учётной записью, которая не решает за проект"},
	} {
		for _, human := range []bool{true, false} {
			way := "end without success"
			if human {
				way = "wait for the human"
			}
			t.Run(tc.name+"/"+way, func(t *testing.T) {
				f := newFixture(t, 0)
				ctx := context.Background()
				f.config.Exception = &Exception{Human: human, AutoMerge: true, Version: policyVersion, Deciders: theOwner}
				f.restart()
				f.merged()
				delete(f.gh.ci, mergeM)
				if got := f.merge(); got.Stage != store.StageNeedsHuman {
					t.Fatalf("Merge() = %+v; want ожидание закрытия issue владельцем", got)
				}
				tc.arrange(f)

				got := f.step()
				stage, tail := store.StageUnsuccessful, (&Exception{Version: policyVersion}).coordinatorDecision()
				if human {
					stage, tail = store.StageNeedsHuman, ""
				}
				if got.Stage != stage || !strings.HasPrefix(got.Reason, tc.want) || !strings.HasSuffix(got.Reason, tail) ||
					len(f.gh.closes) != 0 {
					t.Fatalf("Step() = %+v, запросов закрытия %d; want %s с причиной %q%s и ни одного запроса закрытия",
						got, len(f.gh.closes), stage, tc.want, tail)
				}
				f.expectStage(stage, headB, "issue #11")
				notices, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen)
				switch {
				case !human:
					if err != nil || len(notices) != 0 {
						t.Errorf("обращения = %+v, %v; want ни одного открытого: попытка завершена без успеха", notices, err)
					}
				case err != nil || len(notices) != 2 || notices[0].Kind != CloseKind || notices[1].Kind != ExceptionKind:
					t.Errorf("обращения = %+v, %v; want обращение вида close и обращение об исключении", notices, err)
				}
				if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
					t.Errorf("Confirmed() = %v, %v; want false: потомки не разблокированы", confirmed, err)
				}
				if closure, err := f.st.Closure(ctx, f.attempt.ID); err != nil || closure.EventID != "" {
					t.Errorf("Closure() = %+v, %v; want ни одного подтвердившего события", closure, err)
				}
			})
		}
	}
}

// TestJudgeClosingCountsOnlyAClosingAfterTheResult covers the fifth and the fourth criteria at
// the rule itself: the closing of the issue confirms the task only by an event of closing that
// came after the result — by the time GitHub names for both —, closed the issue as completed
// and was made by an account that may close it. An earlier closing, a cancelled one — closed as
// not planned, closed and opened again —, a closing by anybody else while the owner is waited
// for, or a closed issue without the event in its history go to the human; an open issue waits.
func TestJudgeClosingCountsOnlyAClosingAfterTheResult(t *testing.T) {
	result := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	before, after := result.Add(-time.Minute), result.Add(time.Minute)
	closure := store.IssueClosure{AttemptID: 1, MergeSHA: mergeM, ResultAt: result}
	owner := func(account string) bool { return account == "MinistrBob" }
	closedBy := func(actor string, at time.Time) []github.Event {
		return []github.Event{{ID: "CE_1", Kind: github.EventClosed, Actor: actor, At: at}}
	}
	const (
		closed  = github.IssueStateClosed
		opened  = github.IssueStateOpen
		waiting = ""
	)
	for _, tc := range []struct {
		name     string
		issue    github.Issue
		events   []github.Event
		deciders func(string) bool
		want     string
	}{
		{
			name:     "open, no history",
			issue:    github.Issue{State: opened},
			deciders: owner,
			want:     waiting,
		},
		{
			name:     "closed by the owner after the result",
			issue:    github.Issue{State: closed, StateReason: github.IssueCompleted},
			events:   closedBy("MinistrBob", after),
			deciders: owner,
			want:     "CE_1",
		},
		{
			name:   "closed at the very moment of the result",
			issue:  github.Issue{State: closed, StateReason: github.IssueCompleted},
			events: closedBy("MinistrBob", result),
			want:   "CE_1",
		},
		{
			// The coordinator asked for the closing: any account's event answers the request.
			name:   "closed by any account when the coordinator asked",
			issue:  github.Issue{State: closed, StateReason: github.IssueCompleted},
			events: closedBy("kilo-man[bot]", after),
			want:   "CE_1",
		},
		{
			// Without a policy the operator closes the issue, whoever it is.
			name:     "closed by anybody without a policy",
			issue:    github.Issue{State: closed, StateReason: github.IssueCompleted},
			events:   closedBy("somebody", after),
			deciders: nil,
			want:     "CE_1",
		},
		{
			name:     "closed by a stranger while the owner is waited for",
			issue:    github.Issue{State: closed, StateReason: github.IssueCompleted},
			events:   closedBy("stranger", after),
			deciders: owner,
			want:     "issue #11 закрыта учётной записью, которая не решает за проект",
		},
		{
			name:     "closed before the result",
			issue:    github.Issue{State: closed, StateReason: github.IssueCompleted},
			events:   closedBy("MinistrBob", before),
			deciders: owner,
			want:     "issue #11 закрыта до подтверждения результата на " + mergeM,
		},
		{
			name:     "closed as not planned",
			issue:    github.Issue{State: closed, StateReason: github.IssueNotPlanned},
			events:   closedBy("MinistrBob", after),
			deciders: owner,
			want:     "issue #11 закрыта как отменённая",
		},
		{
			name:  "closed and opened again after the result",
			issue: github.Issue{State: opened, StateReason: github.IssueReopened},
			events: []github.Event{{ID: "CE_1", Kind: github.EventClosed, Actor: "MinistrBob", At: result.Add(30 * time.Second)},
				{ID: "CE_2", Kind: github.EventReopened, Actor: "MinistrBob", At: after}},
			deciders: owner,
			want:     "issue #11 закрыта и открыта снова после результата",
		},
		{
			// Closed and opened again before the result: the issue is open, and nothing stands.
			name:  "closed and opened again before the result",
			issue: github.Issue{State: opened, StateReason: github.IssueReopened},
			events: []github.Event{{ID: "CE_1", Kind: github.EventClosed, Actor: "MinistrBob", At: before},
				{ID: "CE_2", Kind: github.EventReopened, Actor: "MinistrBob", At: result.Add(-time.Second)}},
			deciders: owner,
			want:     waiting,
		},
		{
			name:     "closed without the event in the history",
			issue:    github.Issue{State: closed, StateReason: github.IssueCompleted},
			deciders: owner,
			want:     "issue #11 закрыта, но история issue не называет события закрытия",
		},
		{
			// The history is read after the issue and is the fresher answer.
			name:     "the history is fresher than the issue",
			issue:    github.Issue{State: opened},
			events:   closedBy("MinistrBob", after),
			deciders: owner,
			want:     "CE_1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := judgeClosing(store.Task{Number: 11}, tc.issue, tc.events, closure, tc.deciders)
			switch {
			case tc.want == waiting:
				if got.cause != "" || got.event.ID != "" {
					t.Errorf("judgeClosing() = %+v; want ожидание: ни события, ни причины", got)
				}
			case tc.want == "CE_1":
				if got.cause != "" || got.event.ID != tc.want {
					t.Errorf("judgeClosing() = %+v; want подтверждение событием %s", got, tc.want)
				}
			default:
				if got.event.ID != "" || !strings.HasPrefix(got.cause, tc.want) {
					t.Errorf("judgeClosing() = %+v; want на разбор с причиной %q", got, tc.want)
				}
			}
		})
	}
}

// TestClosingLinksReadsWhatGitHubLinksAnIssueBy covers the third criterion at the texts of the
// pull request: every keyword of closing GitHub knows — with the number of the issue, with the
// repository and the number, or with the link of the issue —, in the title, in the description
// or in the message of a commit, the subject with its body, is a reference of closing. A neutral
// reference and a keyword in another sense link nothing.
func TestClosingLinksReadsWhatGitHubLinksAnIssueBy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pull    github.PullRequest
		commits []string
		want    []string
	}{
		{
			name: "neutral references",
			pull: github.PullRequest{Number: 7, Title: "M2-10: закрытие issue по флагу",
				Body: "Задача: #11\n\nRef #11, see #11, part of #11. Fixes: none."},
			want: nil,
		},
		{
			name: "every keyword with the number",
			pull: github.PullRequest{Body: "Closes #11, closes #12, CLOSED #13; fix #14, fixes #15, fixed #16; " +
				"resolve #17, resolves #18, resolved #19."},
			want: []string{`в описании PR: "Closes #11"`, `в описании PR: "closes #12"`, `в описании PR: "CLOSED #13"`,
				`в описании PR: "fix #14"`, `в описании PR: "fixes #15"`, `в описании PR: "fixed #16"`,
				`в описании PR: "resolve #17"`, `в описании PR: "resolves #18"`, `в описании PR: "resolved #19"`},
		},
		{
			name: "the repository with the number",
			pull: github.PullRequest{Body: "Fixes example/tp#11 and resolves MinistrBob/kilo-man#64."},
			want: []string{`в описании PR: "Fixes example/tp#11"`, `в описании PR: "resolves MinistrBob/kilo-man#64"`},
		},
		{
			name: "the link of the issue",
			pull: github.PullRequest{Body: "Fixed https://github.com/example/tp/issues/11."},
			want: []string{`в описании PR: "Fixed https://github.com/example/tp/issues/11"`},
		},
		{
			name: "a colon or a comma between the keyword and the reference",
			pull: github.PullRequest{Body: "Close: #11 and resolve, #12"},
			want: []string{`в описании PR: "Close: #11"`, `в описании PR: "resolve, #12"`},
		},
		{
			name: "keywords in another sense",
			pull: github.PullRequest{Body: "fixed the parser, see #11; closed the loop in #12; prefix #13; unresolved #14; " +
				"fixes bug#15."},
			want: nil,
		},
		{
			name: "the title",
			pull: github.PullRequest{Title: "fix #11: доработка", Body: "Задача: #11"},
			want: []string{`в заголовке PR: "fix #11"`},
		},
		{
			name:    "the messages of the commits, the subject with the body",
			pull:    github.PullRequest{Body: "Задача: #11"},
			commits: []string{"feat: работа", "fix: замечание\n\nResolves example/tp#11", "Fixed\n\n#11"},
			want:    []string{`в сообщении коммита 2: "Resolves example/tp#11"`, `в сообщении коммита 3: "Fixed\n\n#11"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := closingLinks(tc.pull, tc.commits); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("closingLinks() = %q; want %q", got, tc.want)
			}
		})
	}
}

// TestAdmissionHoldsAMergeThatWouldCloseAnIssue covers the third criterion at the admission: a
// reference of closing in the title, in the description or in a commit of the pull request
// holds the merge with the cause, and the merge step sends nothing to GitHub. The hold stands
// as the texts stand; once they link nothing the admission passes.
func TestAdmissionHoldsAMergeThatWouldCloseAnIssue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *fixture)
		want   string
	}{
		{"description", func(f *fixture) { f.gh.pull.Body = "Задача: #11\n\nCloses #11" },
			`в описании PR: "Closes #11"`},
		{"title", func(f *fixture) { f.gh.pull.Title = "fix #11: доработка" },
			`в заголовке PR: "fix #11"`},
		{"commit message", func(f *fixture) {
			f.gh.commits = []string{"feat: работа", "fix: замечание\n\nResolves example/tp#11"}
		}, `в сообщении коммита 2: "Resolves example/tp#11"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.reviewedOn(headB, commentB, fixedOnB)
			tc.change(f)
			got := f.admit()
			if got.Admitted || got.Expected != headB || len(got.Reasons) != 1 ||
				!strings.HasPrefix(got.Reasons[0], "ссылка закрытия в PR #7") || !strings.Contains(got.Reasons[0], tc.want) {
				t.Errorf("Admit() = %+v; want удержан одной причиной со ссылкой %q", got, tc.want)
			}
			// Шаг мержа удерживает попытку в reviewed и ничего не отправляет в GitHub.
			count := len(events(t, f))
			merged := f.merge()
			if merged.Stage != store.StageReviewed || merged.Merge != "" || merged.Admission == nil ||
				!strings.HasPrefix(merged.Reason, MergeHeld+": ") || !strings.Contains(merged.Reason, tc.want) ||
				len(f.gh.merges) != 0 || len(events(t, f)) != count+1 {
				t.Errorf("Merge() = %+v, запросы %+v, записей %d (было %d); want удержан в reviewed без запроса мержа",
					merged, f.gh.merges, len(events(t, f)), count)
			}
			// Ссылки закрытия ушли из текстов: допуск проходит.
			f.gh.pull.Title, f.gh.pull.Body, f.gh.commits = "", "Задача: #11", nil
			if passed := f.admit(); !passed.Admitted || len(passed.Reasons) != 0 {
				t.Errorf("Admit() после правки текстов = %+v; want допустим", passed)
			}
		})
	}
}
