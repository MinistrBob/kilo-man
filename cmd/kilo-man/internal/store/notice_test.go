package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// The commit the notices of the tests are over and the time of the answer.
var (
	commitB  = "bbbb000000000000000000000000000000000000"
	commitC  = "cccc000000000000000000000000000000000000"
	answerAt = time.Date(2026, 12, 16, 18, 0, 29, 0, time.UTC)
)

// noticeOf returns the wait for the decision of the attempt of a reserved task of the project
// R_kgDOB, with the store it was reserved in: under the policy-1, the defaults-1 and the fold
// flags-1, as the dispatcher takes them from the policy of the project.
func noticeOf(t *testing.T, version string) (Notice, *Store) {
	t.Helper()
	st, _ := open(t)
	reserved, err := st.Reserve(context.Background(), issue("R_kgDOB", "I_12", 12, "Задача в ожидании"), 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	return Notice{
		RepoID:          "R_kgDOB",
		AttemptID:       reserved.Attempt.ID,
		Kind:            "pr",
		Object:          "PR #8",
		Version:         version,
		Reason:          "допуск к мержу ждёт решения владельца",
		Question:        "Выполнить мерж PR #8 на " + version + "?",
		Options:         []Option{{Action: "approve", Title: "Выполнить мерж"}, {Action: "reject", Title: "Вернуть на доработку"}},
		Number:          8,
		Discussion:      "https://github.com/example/tp/pull/8",
		PolicyVersion:   "policy-1",
		DefaultsVersion: "defaults-1",
		FlagsVersion:    "flags-1",
	}, st
}

// notices counts the notices by state and the delivery events and the decisions of the database.
func notices(t *testing.T, st *Store) (open, superseded, resolved, deliveries, decisions int) {
	t.Helper()
	err := st.db.QueryRow(`SELECT
		(SELECT count(*) FROM notices WHERE state = ?), (SELECT count(*) FROM notices WHERE state = ?),
		(SELECT count(*) FROM notices WHERE state = ?), (SELECT count(*) FROM deliveries),
		(SELECT count(*) FROM decisions)`, NoticeOpen, NoticeSuperseded, NoticeResolved).
		Scan(&open, &superseded, &resolved, &deliveries, &decisions)
	if err != nil {
		t.Fatalf("подсчёт обращений: %v", err)
	}
	return open, superseded, resolved, deliveries, decisions
}

// TestWaitForDecisionKeepsTheNoticeAndItsDeliveryInOneTransaction covers the transition to the
// wait for the human: the cause, the question, the possible decisions, the link to the
// discussion, the notice and its one delivery event are stored by one call, the event is
// pending and belongs to the notice, and the notice is read again with everything it was
// stored with. A database that refuses the event gets no notice either: both stand and fall
// together.
func TestWaitForDecisionKeepsTheNoticeAndItsDeliveryInOneTransaction(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	got, created, err := st.WaitForDecision(ctx, wait)
	if err != nil || !created {
		t.Fatalf("WaitForDecision() = %+v, %t, %v; want сохранённое обращение", got, created, err)
	}
	if got.ID < 1 || got.State != NoticeOpen || got.RepoID != "R_kgDOB" || got.AttemptID != wait.AttemptID ||
		got.Kind != "pr" || got.Object != "PR #8" || got.Version != commitB || got.Reason != wait.Reason ||
		got.Question != wait.Question || !reflect.DeepEqual(got.Options, wait.Options) || got.Number != 8 ||
		got.Discussion != wait.Discussion || got.PolicyVersion != "policy-1" || got.DefaultsVersion != "defaults-1" ||
		got.FlagsVersion != "flags-1" || got.CreatedAt.IsZero() || time.Since(got.CreatedAt) > time.Minute {
		t.Errorf("WaitForDecision() = %+v; want обращение с причиной, вопросом, решениями, ссылкой и тремя версиями", got)
	}
	if open, superseded, resolved, deliveries, decisions := notices(t, st); open != 1 || superseded != 0 ||
		resolved != 0 || deliveries != 1 || decisions != 0 {
		t.Errorf("в базе открыто %d, заменено %d, решено %d, событий доставки %d, решений %d; want 1, 0, 0, 1, 0",
			open, superseded, resolved, deliveries, decisions)
	}
	delivery, err := st.Delivery(ctx, got.ID)
	if err != nil || delivery.ID < 1 || delivery.NoticeID != got.ID || delivery.State != DeliveryPending ||
		delivery.MessageID != "" || !delivery.CreatedAt.Equal(got.CreatedAt) || delivery.UpdatedAt.IsZero() {
		t.Errorf("Delivery() = %+v, %v; want одно ожидаемое событие доставки обращения %d", delivery, err, got.ID)
	}
	stored, err := st.Notice(ctx, got.ID)
	if err != nil || !reflect.DeepEqual(stored, got) {
		t.Errorf("Notice() = %+v, %v; want %+v", stored, err, got)
	}
	if byKey, err := st.OpenNotice(ctx, "R_kgDOB", "pr", "PR #8"); err != nil || byKey.ID != got.ID {
		t.Errorf("OpenNotice() = %+v, %v; want открытое обращение %d", byKey, err, got.ID)
	}
	if ofAttempt, err := st.AttemptNotices(ctx, wait.AttemptID, NoticeOpen); err != nil ||
		!reflect.DeepEqual(ofAttempt, []Notice{got}) {
		t.Errorf("AttemptNotices(%d, open) = %+v, %v; want обращение попытки", wait.AttemptID, ofAttempt, err)
	}

	// Событие, которое база отказывается принять, оставляет без обращения: одна транзакция.
	_, refused := noticeOf(t, commitB)
	if _, err := refused.db.Exec(`CREATE TRIGGER refuse_delivery BEFORE INSERT ON deliveries
		BEGIN SELECT RAISE(ABORT, 'доставка отвергнута'); END`); err != nil {
		t.Fatalf("триггер отказа доставки: %v", err)
	}
	if _, _, err := refused.WaitForDecision(ctx, Notice{RepoID: "R_kgDOB", Kind: "close_issue", Object: "issue 12",
		Version: commitB, Reason: "причина", Question: "Закрыть issue #12?", Options: wait.Options, Number: 12,
		Discussion: "https://github.com/example/tp/issues/12", PolicyVersion: "policy-1"}); err == nil {
		t.Fatalf("WaitForDecision() при отказе базы error = nil; want ошибка")
	}
	if open, _, _, deliveries, _ := notices(t, refused); open != 0 || deliveries != 0 {
		t.Errorf("после отказа базы открыто %d обращений и %d событий; want 0 и 0: отказ откатывает обращение",
			open, deliveries)
	}
}

// TestWaitForDecisionRepeatedInTheSameStateKeepsTheNoticeAndItsEvent covers the repeated poll
// of the wait that did not change: the same notice comes back, with its identifier and its
// time, and no second notice and no second delivery event are stored.
func TestWaitForDecisionRepeatedInTheSameStateKeepsTheNoticeAndItsEvent(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	first, _, err := st.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	again, created, err := st.WaitForDecision(ctx, wait)
	if err != nil || created || again.ID != first.ID || !again.CreatedAt.Equal(first.CreatedAt) ||
		!again.UpdatedAt.Equal(first.UpdatedAt) || !reflect.DeepEqual(again.Options, first.Options) {
		t.Errorf("повторный WaitForDecision() = %+v, %t, %v; want обращение %+v без новой записи", again, created, err, first)
	}
	if open, _, _, deliveries, _ := notices(t, st); open != 1 || deliveries != 1 {
		t.Errorf("после повтора открыто %d обращений и %d событий; want 1 и 1", open, deliveries)
	}
	if byKey, err := st.OpenNotice(ctx, "R_kgDOB", "pr", "PR #8"); err != nil || byKey.ID != first.ID {
		t.Errorf("OpenNotice() после повтора = %+v, %v; want то же открытое обращение %d", byKey, err, first.ID)
	}
}

// TestWaitForDecisionWithAnotherQuestionReplacesTheOpenNotice covers another question for the
// same version: the open notice is closed as superseded and a new one is stored with its own
// identifier and exactly one new delivery event — the notice is never changed in place, so an
// answer by the former identifier decides nothing.
func TestWaitForDecisionWithAnotherQuestionReplacesTheOpenNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(n *Notice)
	}{
		{name: "another question", change: func(n *Notice) { n.Question = "Мерж после сверки с новой базой?" }},
		{name: "another cause", change: func(n *Notice) { n.Reason = "база develop продвинулась" }},
		{name: "other possible decisions", change: func(n *Notice) {
			n.Options = []Option{{Action: "approve", Title: "Да"}}
		}},
		{name: "another link", change: func(n *Notice) {
			n.Discussion = "https://github.com/example/tp/issues/12"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait, st := noticeOf(t, commitB)
			ctx := context.Background()
			first, _, err := st.WaitForDecision(ctx, wait)
			if err != nil {
				t.Fatalf("WaitForDecision() error = %v", err)
			}
			changed := wait
			tc.change(&changed)
			second, created, err := st.WaitForDecision(ctx, changed)
			if err != nil || !created || second.ID == first.ID || second.State != NoticeOpen ||
				second.Version != commitB || second.Question != changed.Question || second.Reason != changed.Reason ||
				!reflect.DeepEqual(second.Options, changed.Options) || second.Discussion != changed.Discussion ||
				!second.CreatedAt.After(first.CreatedAt) {
				t.Fatalf("WaitForDecision() с иным вопросом = %+v, %t, %v; want новое открытое обращение той же версии",
					second, created, err)
			}
			if open, superseded, resolved, deliveries, decisions := notices(t, st); open != 1 || superseded != 1 ||
				resolved != 0 || deliveries != 2 || decisions != 0 {
				t.Errorf("в базе открыто %d, заменено %d, решено %d, событий доставки %d, решений %d; want 1, 1, 0, 2, 0",
					open, superseded, resolved, deliveries, decisions)
			}
			if former, err := st.Notice(ctx, first.ID); err != nil || former.State != NoticeSuperseded ||
				former.Question != wait.Question || !former.UpdatedAt.After(first.CreatedAt) {
				t.Errorf("Notice(%d) = %+v, %v; want заменённое обращение с прежним вопросом", first.ID, former, err)
			}
			// Ответ по идентификатору заменённого обращения ничего не записывает.
			if decision, err := st.ResolveNotice(ctx, first.ID, Answer{Action: "approve", Author: "MinistrBob",
				CommentID: "IC_1", CommentURL: "u", At: answerAt}); !errors.Is(err, ErrNoticeClosed) ||
				decision != (Decision{}) {
				t.Errorf("ResolveNotice(заменённого) = %+v, %v; want пустая запись и %v", decision, err, ErrNoticeClosed)
			}
			if _, _, _, deliveries, decisions := notices(t, st); deliveries != 2 || decisions != 0 {
				t.Errorf("после ответа по прежнему идентификатору событий %d, решений %d; want 2 и 0",
					deliveries, decisions)
			}
			// Новое обращение получает своё событие доставки и решается по своему идентификатору.
			if delivery, err := st.Delivery(ctx, second.ID); err != nil || delivery.State != DeliveryPending ||
				delivery.NoticeID != second.ID {
				t.Errorf("Delivery(%d) = %+v, %v; want своё ожидаемое событие нового обращения", second.ID, delivery, err)
			}
			if decision, err := st.ResolveNotice(ctx, second.ID, Answer{Action: "approve", Author: "MinistrBob",
				CommentID: "IC_2", CommentURL: "u2", At: answerAt}); err != nil || decision.NoticeID != second.ID {
				t.Errorf("ResolveNotice(нового) = %+v, %v; want решение по новому обращению", decision, err)
			}
		})
	}
}

// TestWaitForDecisionForAnotherVersionReplacesTheOpenNotice covers the object that got another
// version: the open notice is closed as superseded, the new wait is stored with its own
// identifier and its own event, and one notice of the object stays open.
func TestWaitForDecisionForAnotherVersionReplacesTheOpenNotice(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	first, _, err := st.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	wait.Version, wait.Question = commitC, "Выполнить мерж PR #8 на "+commitC+"?"
	second, created, err := st.WaitForDecision(ctx, wait)
	if err != nil || !created || second.ID == first.ID || second.State != NoticeOpen {
		t.Fatalf("WaitForDecision() новой версии = %+v, %t, %v; want новое открытое обращение", second, created, err)
	}
	if former, err := st.Notice(ctx, first.ID); err != nil || former.State != NoticeSuperseded ||
		!former.UpdatedAt.After(first.CreatedAt) {
		t.Errorf("Notice(%d) = %+v, %v; want заменённое обращение со временем закрытия", first.ID, former, err)
	}
	if open, superseded, resolved, deliveries, decisions := notices(t, st); open != 1 || superseded != 1 ||
		resolved != 0 || deliveries != 2 || decisions != 0 {
		t.Errorf("в базе открыто %d, заменено %d, решено %d, событий доставки %d, решений %d; want 1, 1, 0, 2, 0",
			open, superseded, resolved, deliveries, decisions)
	}
	ofAttempt, err := st.AttemptNotices(ctx, wait.AttemptID, "")
	if err != nil || len(ofAttempt) != 2 || ofAttempt[0].ID != first.ID || ofAttempt[0].State != NoticeSuperseded ||
		ofAttempt[0].Version != commitB || !reflect.DeepEqual(ofAttempt[1], second) {
		t.Errorf("AttemptNotices(все) = %+v, %v; want заменённое и новое обращения попытки", ofAttempt, err)
	}
	if _, err := st.ResolveNotice(ctx, first.ID, Answer{Action: "approve", Author: "MinistrBob", CommentID: "IC_1",
		CommentURL: "u", At: answerAt}); !errors.Is(err, ErrNoticeClosed) {
		t.Errorf("ResolveNotice(заменённого) error = %v; want %v: ответ на прежний ID ничего не решает", err, ErrNoticeClosed)
	}
}

// TestWaitForDecisionReplacesTheOpenNoticeOnlyWhenTheFlagsChange covers change 003, section 7.4,
// for a repeated call under the version of the policy the notice was opened under: a call that
// names another version of the defaults alone finds the same notice — its identifier and its
// event of delivery stand, and the notice keeps the version the question was asked under —; a
// call that names another fold of the effective flags closes the notice as superseded and stores
// a new one with the values that act now, and an answer by the former identifier decides nothing.
// A notice without a fold — written by the former version of the program — stands under any fold,
// so the update of the program alone replaces no notice.
func TestWaitForDecisionReplacesTheOpenNoticeOnlyWhenTheFlagsChange(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stored   string
		call     string
		replaced bool
	}{
		{name: "the same fold", stored: "flags-1", call: "flags-1", replaced: false},
		{name: "another fold", stored: "flags-1", call: "flags-2", replaced: true},
		{name: "the notice of the former program without a fold", stored: "", call: "flags-2", replaced: false},
		{name: "both without a fold", stored: "", call: "", replaced: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait, st := noticeOf(t, commitB)
			ctx := context.Background()
			wait.FlagsVersion = tc.stored
			first, _, err := st.WaitForDecision(ctx, wait)
			if err != nil {
				t.Fatalf("WaitForDecision() error = %v", err)
			}
			// Правка файла умолчаний: иная его версия, тот же вопрос, иная свёртка — как говорит случай.
			wait.DefaultsVersion, wait.FlagsVersion = "defaults-2", tc.call
			second, created, err := st.WaitForDecision(ctx, wait)
			if err != nil || created != tc.replaced || (second.ID == first.ID) == tc.replaced {
				t.Fatalf("повторный WaitForDecision() = %+v, %t, %v; want заменено %t", second, created, err, tc.replaced)
			}
			if !tc.replaced {
				if second.DefaultsVersion != "defaults-1" || second.FlagsVersion != tc.stored ||
					!second.CreatedAt.Equal(first.CreatedAt) {
					t.Errorf("повторный WaitForDecision() = %+v; want обращение %+v с величинами, при которых задан вопрос",
						second, first)
				}
				if open, superseded, _, deliveries, _ := notices(t, st); open != 1 || superseded != 0 || deliveries != 1 {
					t.Errorf("в базе открыто %d, заменено %d, событий доставки %d; want 1, 0, 1: обращение не тронуто",
						open, superseded, deliveries)
				}
				return
			}
			if second.State != NoticeOpen || second.PolicyVersion != "policy-1" || second.DefaultsVersion != "defaults-2" ||
				second.FlagsVersion != "flags-2" || second.Version != commitB || !second.CreatedAt.After(first.CreatedAt) {
				t.Errorf("WaitForDecision() с иной свёрткой = %+v; want новое открытое обращение с текущими величинами",
					second)
			}
			if former, err := st.Notice(ctx, first.ID); err != nil || former.State != NoticeSuperseded ||
				former.FlagsVersion != "flags-1" || former.DefaultsVersion != "defaults-1" {
				t.Errorf("Notice(%d) = %+v, %v; want заменённое обращение с прежними величинами", first.ID, former, err)
			}
			if open, superseded, _, deliveries, _ := notices(t, st); open != 1 || superseded != 1 || deliveries != 2 {
				t.Errorf("в базе открыто %d, заменено %d, событий доставки %d; want 1, 1, 2", open, superseded, deliveries)
			}
			if delivery, err := st.Delivery(ctx, second.ID); err != nil || delivery.State != DeliveryPending {
				t.Errorf("Delivery(%d) = %+v, %v; want своё ожидаемое событие нового обращения", second.ID, delivery, err)
			}
			if _, err := st.ResolveNotice(ctx, first.ID, Answer{Action: "approve", Author: "MinistrBob",
				CommentID: "IC_1", CommentURL: "u", At: answerAt}); !errors.Is(err, ErrNoticeClosed) {
				t.Errorf("ResolveNotice(заменённого) error = %v; want %v: ответ на прежний ID ничего не решает", err,
					ErrNoticeClosed)
			}
			if decision, err := st.ResolveNotice(ctx, second.ID, Answer{Action: "approve", Author: "MinistrBob",
				CommentID: "IC_2", CommentURL: "u2", At: answerAt}); err != nil || decision.FlagsVersion != "flags-2" ||
				decision.DefaultsVersion != "defaults-2" {
				t.Errorf("ResolveNotice(нового) = %+v, %v; want решение с величинами нового обращения", decision, err)
			}
		})
	}
}

// TestWaitForDecisionRefusesWhatIsNotFilled covers the notices that cannot be stored: without
// the project, the kind, the object, the version, the cause, the question, the link, the number
// of the discussion or the version of the policy, with a negative attempt, with an attempt that
// does not exist and without a possible decision. A refusal stores nothing.
func TestWaitForDecisionRefusesWhatIsNotFilled(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(n *Notice)
		want   error
	}{
		{name: "without the project", change: func(n *Notice) { n.RepoID = "" }, want: ErrInvalid},
		{name: "without the kind", change: func(n *Notice) { n.Kind = "" }, want: ErrInvalid},
		{name: "without the object", change: func(n *Notice) { n.Object = "" }, want: ErrInvalid},
		{name: "without the version", change: func(n *Notice) { n.Version = "" }, want: ErrInvalid},
		{name: "without the cause", change: func(n *Notice) { n.Reason = "" }, want: ErrInvalid},
		{name: "without the question", change: func(n *Notice) { n.Question = "" }, want: ErrInvalid},
		{name: "without the link", change: func(n *Notice) { n.Discussion = "" }, want: ErrInvalid},
		{name: "without the number", change: func(n *Notice) { n.Number = 0 }, want: ErrInvalid},
		{name: "without the version of the policy", change: func(n *Notice) { n.PolicyVersion = "" }, want: ErrInvalid},
		{name: "negative attempt", change: func(n *Notice) { n.AttemptID = -1 }, want: ErrInvalid},
		{name: "attempt that does not exist", change: func(n *Notice) { n.AttemptID = 99 }, want: ErrNotFound},
		{name: "without a possible decision", change: func(n *Notice) { n.Options = nil }, want: ErrInvalid},
		{name: "possible decision without a title", change: func(n *Notice) {
			n.Options = []Option{{Action: "approve"}}
		}, want: ErrInvalid},
		{name: "possible decision repeated", change: func(n *Notice) {
			n.Options = []Option{{Action: "approve", Title: "Да"}, {Action: "approve", Title: "Нет"}}
		}, want: ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := wait
			tc.change(&n)
			if _, created, err := st.WaitForDecision(ctx, n); !errors.Is(err, tc.want) || created {
				t.Errorf("WaitForDecision() = %t, %v; want false и %v", created, err, tc.want)
			}
		})
	}
	if open, _, _, deliveries, _ := notices(t, st); open != 0 || deliveries != 0 {
		t.Errorf("после отказов открыто %d обращений и %d событий; want 0 и 0", open, deliveries)
	}
}

// TestResolveNoticeClosesTheNoticeAndKeepsItsDelivery covers the valid decision: the record
// names the target project, the kind of the decision, the object and its version, the author,
// the link to the comment and the version of the policy — and, as the notice does, the version
// of the defaults and the fold of the flags, copied from the notice: the values the question was
// asked under are the values the answer was given under; the notice is closed, and the event of
// the delivery stands as it was — pending. A second answer to the notice is ErrNoticeClosed and
// stores no second decision.
func TestResolveNoticeClosesTheNoticeAndKeepsItsDelivery(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	notice, _, err := st.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	answer := Answer{Action: "approve", Author: "MinistrBob", CommentID: "IC_kwD1",
		CommentURL: "https://github.com/example/tp/pull/8#issuecomment-1", At: answerAt}
	decision, err := st.ResolveNotice(ctx, notice.ID, answer)
	if err != nil {
		t.Fatalf("ResolveNotice() error = %v", err)
	}
	want := Decision{ID: decision.ID, NoticeID: notice.ID, RepoID: "R_kgDOB", Kind: "pr", Object: "PR #8",
		Version: commitB, Action: "approve", Author: "MinistrBob", CommentID: "IC_kwD1",
		CommentURL: answer.CommentURL, PolicyVersion: "policy-1", DefaultsVersion: "defaults-1",
		FlagsVersion: "flags-1", CreatedAt: answerAt}
	if decision.ID < 1 || decision != want {
		t.Errorf("ResolveNotice() = %+v; want %+v", decision, want)
	}
	if stored, err := st.Decision(ctx, notice.ID); err != nil || stored != want {
		t.Errorf("Decision() = %+v, %v; want %+v", stored, err, want)
	}
	if closed, err := st.Notice(ctx, notice.ID); err != nil || closed.State != NoticeResolved ||
		!closed.UpdatedAt.After(notice.CreatedAt) {
		t.Errorf("Notice() после решения = %+v, %v; want решённое обращение", closed, err)
	}
	if open, _, resolved, deliveries, decisions := notices(t, st); open != 0 || resolved != 1 || deliveries != 1 ||
		decisions != 1 {
		t.Errorf("в базе открыто %d, решено %d, событий доставки %d, решений %d; want 0, 1, 1, 1", open, resolved,
			deliveries, decisions)
	}
	if delivery, err := st.Delivery(ctx, notice.ID); err != nil || delivery.State != DeliveryPending {
		t.Errorf("Delivery() после решения = %+v, %v; want прежнее ожидаемое событие", delivery, err)
	}
	// Повторный ответ на то же обращение ничего не записывает.
	repeated := Answer{Action: "reject", Author: "admin", CommentID: "IC_kwD2", CommentURL: "u2", At: answerAt}
	if again, err := st.ResolveNotice(ctx, notice.ID, repeated); !errors.Is(err, ErrNoticeClosed) || again != (Decision{}) {
		t.Errorf("повторный ResolveNotice() = %+v, %v; want пустая запись и %v", again, err, ErrNoticeClosed)
	}
	if _, _, _, _, decisions := notices(t, st); decisions != 1 {
		t.Errorf("после повторного ответа решений %d; want 1", decisions)
	}
	if _, err := st.ResolveNotice(ctx, 999, answer); !errors.Is(err, ErrNotFound) {
		t.Errorf("ResolveNotice(999) error = %v; want %v", err, ErrNotFound)
	}
	for _, tc := range []struct {
		name   string
		change func(a *Answer)
	}{
		{name: "without the action", change: func(a *Answer) { a.Action = "" }},
		{name: "without the author", change: func(a *Answer) { a.Author = "" }},
		{name: "without the comment", change: func(a *Answer) { a.CommentID = "" }},
		{name: "without the link", change: func(a *Answer) { a.CommentURL = "" }},
		{name: "without the time", change: func(a *Answer) { a.At = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Answer{Action: "approve", Author: "MinistrBob", CommentID: "IC_kwD1", CommentURL: "u", At: answerAt}
			tc.change(&a)
			if _, err := st.ResolveNotice(ctx, notice.ID, a); !errors.Is(err, ErrInvalid) {
				t.Errorf("ResolveNotice(%+v) error = %v; want %v", a, err, ErrInvalid)
			}
		})
	}
}

// TestConfirmDeliveryDoesNotCloseTheNotice covers the confirmation of the delivery: only the
// event changes — it is sent and names its message —, the notice stays open and gets no
// decision, and the second confirmation of the same event changes nothing.
func TestConfirmDeliveryDoesNotCloseTheNotice(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	notice, _, err := st.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	delivery, err := st.ConfirmDelivery(ctx, notice.ID, "42")
	if err != nil || delivery.NoticeID != notice.ID || delivery.State != DeliverySent || delivery.MessageID != "42" ||
		!delivery.CreatedAt.Equal(notice.CreatedAt) || !delivery.UpdatedAt.After(notice.CreatedAt) {
		t.Errorf("ConfirmDelivery() = %+v, %v; want отправленное событие с сообщением 42", delivery, err)
	}
	if after, err := st.Notice(ctx, notice.ID); err != nil || after.State != NoticeOpen ||
		!after.UpdatedAt.Equal(notice.UpdatedAt) {
		t.Errorf("Notice() после подтверждения доставки = %+v, %v; want открытое обращение без изменений", after, err)
	}
	if _, err := st.Decision(ctx, notice.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Decision() после подтверждения доставки error = %v; want %v: доставка — не решение", err, ErrNotFound)
	}
	if open, _, resolved, _, decisions := notices(t, st); open != 1 || resolved != 0 || decisions != 0 {
		t.Errorf("после подтверждения доставки открыто %d, решено %d, решений %d; want 1, 0, 0", open, resolved, decisions)
	}
	if again, err := st.ConfirmDelivery(ctx, notice.ID, "43"); err != nil || again != delivery {
		t.Errorf("повторный ConfirmDelivery() = %+v, %v; want %+v: первое подтверждение стоит", again, err, delivery)
	}
	if _, err := st.ConfirmDelivery(ctx, notice.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("ConfirmDelivery(без сообщения) error = %v; want %v", err, ErrInvalid)
	}
	if _, err := st.ConfirmDelivery(ctx, 999, "42"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ConfirmDelivery(999) error = %v; want %v", err, ErrNotFound)
	}
}

// TestRevokeDecisionTakesTheDecisionBackOnce covers the decision taken back before the action
// it allowed: the time and the cause are stored with it, and a second taking back leaves the
// first cause as it is.
func TestRevokeDecisionTakesTheDecisionBackOnce(t *testing.T) {
	wait, st := noticeOf(t, commitB)
	ctx := context.Background()
	notice, _, err := st.WaitForDecision(ctx, wait)
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	decision, err := st.ResolveNotice(ctx, notice.ID, Answer{Action: "approve", Author: "MinistrBob",
		CommentID: "IC_kwD1", CommentURL: "u", At: answerAt})
	if err != nil {
		t.Fatalf("ResolveNotice() error = %v", err)
	}
	revoked, err := st.RevokeDecision(ctx, decision.ID, "HEAD PR сменился: было "+commitB+", стало "+commitC)
	if err != nil || revoked.RevokedAt.IsZero() || revoked.RevokedBecause == "" || revoked.RevokedAt.Before(answerAt) ||
		revoked.Action != "approve" || revoked.Version != commitB {
		t.Errorf("RevokeDecision() = %+v, %v; want решение со временем и причиной отмены", revoked, err)
	}
	if stored, err := st.Decision(ctx, notice.ID); err != nil || stored != revoked {
		t.Errorf("Decision() = %+v, %v; want %+v", stored, err, revoked)
	}
	if again, err := st.RevokeDecision(ctx, decision.ID, "иная причина"); err != nil || again != revoked {
		t.Errorf("повторный RevokeDecision() = %+v, %v; want %+v: первая причина стоит", again, err, revoked)
	}
	if _, err := st.RevokeDecision(ctx, 999, "причина"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RevokeDecision(999) error = %v; want %v", err, ErrNotFound)
	}
	if _, err := st.RevokeDecision(ctx, decision.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("RevokeDecision(без причины) error = %v; want %v", err, ErrInvalid)
	}
}

func TestNoticeReadersRefuseWhatIsNotIdentified(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if _, err := st.Notice(ctx, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("Notice(0) error = %v; want %v", err, ErrInvalid)
	}
	if _, err := st.Notice(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Notice(1) error = %v; want %v", err, ErrNotFound)
	}
	if _, err := st.OpenNotice(ctx, "", "pr", "PR #8"); !errors.Is(err, ErrInvalid) {
		t.Errorf("OpenNotice(без ТП) error = %v; want %v", err, ErrInvalid)
	}
	if _, err := st.OpenNotice(ctx, "R_kgDOB", "pr", "PR #8"); !errors.Is(err, ErrNotFound) {
		t.Errorf("OpenNotice(без обращения) error = %v; want %v", err, ErrNotFound)
	}
	if _, err := st.AttemptNotices(ctx, 0, NoticeOpen); !errors.Is(err, ErrInvalid) {
		t.Errorf("AttemptNotices(0) error = %v; want %v", err, ErrInvalid)
	}
	if got, err := st.AttemptNotices(ctx, 1, NoticeOpen); err != nil || len(got) != 0 {
		t.Errorf("AttemptNotices(1) = %+v, %v; want пустой список", got, err)
	}
	if _, err := st.Delivery(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delivery(1) error = %v; want %v", err, ErrNotFound)
	}
	if _, err := st.Decision(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Decision(1) error = %v; want %v", err, ErrNotFound)
	}
}
