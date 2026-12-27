package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// policyVersion is the version of the policy of the project in the tests of the exception, and
// theOwner is the policy itself: the owner of the project decides.
const policyVersion = "policy-1"

var theOwner = policy.Policy{Owner: "MinistrBob"}

// rebuild returns the dispatcher of the fixture with the config as the test changed it.
func (f *fixture) rebuild() {
	f.t.Helper()
	d, err := New(f.st, f.gh, f.roles, f.config)
	if err != nil {
		f.t.Fatalf("New() error = %v", err)
	}
	f.d = d
}

// withPolicy gives the fixture the policy of a registered project with the flag human.exception
// as the test names it. The merge of the pull request waits for no approval of the owner here
// (AutoMerge on, as if human.pr were off): the tests of the exception come to the merge without
// a notice of the kind pr, and the tests of the approval turn it off for themselves.
func (f *fixture) withPolicy(human bool) {
	f.t.Helper()
	f.config.Exception = &Exception{Human: human, AutoMerge: true, Version: policyVersion, Deciders: theOwner}
	f.rebuild()
}

// exhaustTheReview leads the attempt to the exhaustion of the review with one rework allowed:
// the pull request is open, its checks pass, and the reviewer ends without a verdict twice. The
// result is the step that brought the attempt to the exception.
func (f *fixture) exhaustTheReview() Result {
	f.t.Helper()
	f.openPull(headA)
	f.step()
	f.step()
	return f.step()
}

// waitsForTheOwner leads the attempt to the exception of the exhausted review with the flag
// human.exception on, and shows the label of the wait on the issue as GitHub does; the result is
// the open notice of the exception.
func (f *fixture) waitsForTheOwner() store.Notice {
	f.t.Helper()
	f.withPolicy(true)
	if ended := f.exhaustTheReview(); ended.Stage != store.StageNeedsHuman {
		f.t.Fatalf("Step() = %+v; want needs-human", ended)
	}
	f.gh.issueLabels = []string{store.LabelNeedsHuman}
	return noticesOf(f.t, f)[0]
}

// noticesOf returns every notice of the attempt of the fixture, oldest first.
func noticesOf(t *testing.T, f *fixture) []store.Notice {
	t.Helper()
	list, err := f.st.AttemptNotices(context.Background(), f.attempt.ID, "")
	if err != nil {
		t.Fatalf("AttemptNotices() error = %v", err)
	}
	return list
}

// answer is the comment of the account in the discussion of the issue of the task: the line of
// the answer to the notice, written at the moment.
func answer(notice int64, action, version, login string, at time.Time) github.Comment {
	return github.Comment{ID: fmt.Sprintf("IC_%d_%s", notice, action), Author: login,
		Body:      fmt.Sprintf("kilo-man decision: %d %s %s", notice, action, version),
		URL:       fmt.Sprintf("https://github.com/example/tp/issues/11#issuecomment-%d-%s", notice, action),
		CreatedAt: at}
}

// laterThanEveryCall is a moment no call of the fixture runs at: the comments of the owner stand
// clear of every call by more than the margin of the clocks.
func laterThanEveryCall(f *fixture) time.Time {
	latest := time.Now()
	for _, call := range f.roles.calls {
		if call.FinishedAt.After(latest) {
			latest = call.FinishedAt
		}
	}
	return latest.Add(time.Hour)
}

// reviewerCall returns the call of the reviewer of the fixture, the last one when there are many.
func reviewerCall(f *fixture) store.Call {
	var call store.Call
	for _, made := range f.roles.calls {
		if made.Role == runner.RoleReviewer {
			call = made
		}
	}
	return call
}

// TestTransientFailureIsRepeatedWithinTheLimitAndTheTermSurvivesTheRestart covers the first
// example of the contract: an action that failed because GitHub was unavailable is repeated
// within the limit. Every failure is counted with the term of the next repeat; before the term
// the step asks GitHub nothing and spends no repeat; the count and the term survive the restart
// of the coordinator; a success drops the count, and the next failure starts it anew.
func TestTransientFailureIsRepeatedWithinTheLimitAndTheTermSurvivesTheRestart(t *testing.T) {
	f := newFixture(t, 0)
	f.config.RetryPause = time.Minute
	f.rebuild()
	ctx := context.Background()
	clock := f.clock()
	f.openPull(headA)
	f.step()
	f.gh.ciErr = fmt.Errorf("CI %s: %w", headA, github.ErrUnavailable)

	// Первый сбой: попытка там же, счёт 1 из 3, срок — через паузу, причина сохранена.
	if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) || !strings.Contains(err.Error(), "повтор 1 из 3") {
		t.Fatalf("Step() при сбое error = %v; want %v со счётом 1 из 3", err, github.ErrUnavailable)
	}
	f.expectStage(store.StageWaitingPRCI, headA, "открыт PR")
	pending, err := f.st.Retry(ctx, f.attempt.ID)
	if err != nil || pending.AttemptID != f.attempt.ID || pending.Spent != 1 || pending.Repeats != DefaultRetries ||
		!pending.DueAt.Equal(clock.Add(time.Minute)) || !strings.Contains(pending.Cause, "CI "+headA) {
		t.Fatalf("Retry() = %+v, %v; want счёт 1 из %d со сроком через паузу и с причиной", pending, err, DefaultRetries)
	}

	// До срока шаг не повторяет действие: GitHub не спрашивается, счёт не растёт.
	*clock = clock.Add(30 * time.Second)
	asks := f.gh.ciReads
	due := clock.Add(30 * time.Second).UTC().Format(time.RFC3339)
	if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, ErrRetry) || !errors.Is(err, github.ErrUnavailable) ||
		!strings.Contains(err.Error(), "следующий не раньше "+due) {
		t.Fatalf("Step() до срока error = %v; want %v и %v со сроком повтора %s", err, ErrRetry, github.ErrUnavailable, due)
	}
	if f.gh.ciReads != asks {
		t.Errorf("CI спрошен %d раз (было %d); want без запроса до срока", f.gh.ciReads, asks)
	}
	if pending, _ = f.st.Retry(ctx, f.attempt.ID); pending.Spent != 1 {
		t.Errorf("Retry() до срока = %+v; want счёт прежний: опрос не расходует повтор", pending)
	}

	// Срок настал: действие повторено, новый сбой считает второй повтор с новым сроком.
	*clock = clock.Add(time.Minute)
	if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) || !strings.Contains(err.Error(), "повтор 2 из 3") {
		t.Fatalf("Step() после срока error = %v; want %v со счётом 2 из 3", err, github.ErrUnavailable)
	}
	if f.gh.ciReads != asks+1 {
		t.Errorf("CI спрошен %d раз (было %d); want +1 после срока", f.gh.ciReads, asks)
	}
	second, err := f.st.Retry(ctx, f.attempt.ID)
	if err != nil || second.Spent != 2 || !second.DueAt.Equal(clock.Add(time.Minute)) {
		t.Fatalf("Retry() после второго сбоя = %+v, %v; want счёт 2 из 3 со сроком ещё через паузу", second, err)
	}

	// Перезапуск КМ: срок и счёт переживают его. До срока не повторяет ни шаг, ни сверка.
	now := f.d.now
	f.restart()
	f.d.now = now
	if pending, err = f.st.Retry(ctx, f.attempt.ID); err != nil || pending != second {
		t.Fatalf("Retry() после перезапуска = %+v, %v; want %+v: счёт и срок пережили рестарт", pending, err, second)
	}
	if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, ErrRetry) {
		t.Errorf("Step() до срока после перезапуска error = %v; want %v", err, ErrRetry)
	}
	if _, err := f.d.Recover(ctx, f.task.ID); !errors.Is(err, ErrRetry) {
		t.Errorf("Recover() до срока error = %v; want %v: сверка тоже не расходует повтор", err, ErrRetry)
	}
	// После срока действие повторено; оно удалось — счёт сброшен, и следующий сбой считает заново.
	*clock = clock.Add(2 * time.Minute)
	f.gh.ciErr = nil
	if got := f.step(); got.Stage != store.StageReviewing {
		t.Fatalf("Step() после срока = %+v; want %s: CI прочтён и reviewer вызван", got, store.StageReviewing)
	}
	if _, err := f.st.Retry(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Retry() после успеха error = %v; want %v: счёт сброшен", err, store.ErrNotFound)
	}
	f.gh.pullErr = fmt.Errorf("PR %s#7: %w", repo, github.ErrUnavailable)
	if _, err := f.d.Step(ctx, f.task.ID); !strings.Contains(err.Error(), "повтор 1 из 3") {
		t.Errorf("Step() при новом сбое error = %v; want счёт заново: повтор 1 из 3", err)
	}
}

// TestRepeatsRunOutToAnException covers the limit of the repeats: within it the failure comes
// back with the count; at the limit the action is not repeated, and the attempt goes the way of
// an exception — without a policy to the human as in M1, without a notice; by the flag
// human.exception with one. The count stays at the limit for the panel, and a repeated step
// changes nothing.
func TestRepeatsRunOutToAnException(t *testing.T) {
	for _, tc := range []struct {
		name    string
		policy  bool
		human   bool
		stage   string
		labels  int
		notices int
	}{
		{name: "without a policy", stage: store.StageNeedsHuman, labels: 1},
		{name: "the flag on", policy: true, human: true, stage: store.StageNeedsHuman, labels: 1, notices: 1},
		{name: "the flag off", policy: true, stage: store.StageUnsuccessful},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			if tc.policy {
				f.config.Exception = &Exception{Human: tc.human, Version: policyVersion, Deciders: theOwner}
			}
			f.config.Retries = 2
			f.rebuild()
			ctx := context.Background()
			f.openPull(headA)
			f.step()
			f.gh.ciErr = fmt.Errorf("CI %s: %w", headA, github.ErrUnavailable)
			if _, err := f.d.Step(ctx, f.task.ID); !strings.Contains(err.Error(), "повтор 1 из 2") {
				t.Fatalf("Step() при первом сбое error = %v; want повтор 1 из 2", err)
			}
			result, err := f.d.Step(ctx, f.task.ID)
			if err != nil || result.Stage != tc.stage || !strings.Contains(result.Reason, "исчерпан предел повторов: 2 из 2; CI "+headA) {
				t.Fatalf("Step() при втором сбое = %+v, %v; want %s с причиной об исчерпанном пределе", result, err, tc.stage)
			}
			f.expectStage(tc.stage, headA, "исчерпан предел повторов: 2 из 2")
			if pending, err := f.st.Retry(ctx, f.attempt.ID); err != nil || pending.Spent != 2 || pending.Repeats != 2 {
				t.Errorf("Retry() = %+v, %v; want счёт 2 из 2: повторов не осталось", pending, err)
			}
			if len(f.gh.labeled) != tc.labels || len(noticesOf(t, f)) != tc.notices {
				t.Errorf("меток %d, обращений %d; want %d и %d", len(f.gh.labeled), len(noticesOf(t, f)), tc.labels, tc.notices)
			}
			if again := f.step(); again.Stage != result.Stage || again.Reason != result.Reason || again.SHA != result.SHA ||
				len(f.gh.labeled) != tc.labels {
				t.Errorf("повторный Step() = %+v, меток %d; want то же состояние без новой метки", again, len(f.gh.labeled))
			}
		})
	}
}

// TestRepeatsOfAMergeStepRunOutToAnException covers the merge step: a failure of the reading of
// the checks of the push to the working branch because GitHub is unavailable is counted like
// the failure of a step, and at the limit the attempt goes the way of an exception with the
// cause. The merge result carries the stage of the exception and nothing of a merge.
func TestRepeatsOfAMergeStepRunOutToAnException(t *testing.T) {
	f := newFixture(t, 0)
	f.withPolicy(false)
	f.config.Retries = 1
	f.rebuild()
	f.merged()
	f.gh.ciErr = fmt.Errorf("CI %s: %w", mergeM, github.ErrUnavailable)
	got, err := f.d.Merge(context.Background(), f.task.ID)
	if err != nil || got.Stage != store.StageUnsuccessful || got.Merge != "" || got.Admission != nil ||
		!strings.Contains(got.Reason, "исчерпан предел повторов: 1 из 1") {
		t.Fatalf("Merge() = %+v, %v; want попытка, завершённая без успеха по исчерпании повторов", got, err)
	}
	f.expectStage(store.StageUnsuccessful, headB, "исчерпан предел повторов: 1 из 1")
}

// TestTheExceptionWithTheFlagOffEndsTheAttemptWithoutSuccess covers the third example of the
// contract: with human.exception = false the attempt ends without success with the cause. The
// label and the notice are not made, the materials stay — the journal, the observation of the
// checks, the pull request and the calls —, the slot is free, an independent task goes on, the
// result is not done and not confirmed, and a repeated step, a check and a merge step return
// the saved state.
func TestTheExceptionWithTheFlagOffEndsTheAttemptWithoutSuccess(t *testing.T) {
	f := newFixture(t, 1)
	f.withPolicy(false)
	ctx := context.Background()
	ended := f.exhaustTheReview()
	if ended.Stage != store.StageUnsuccessful || ended.SHA != headA ||
		!strings.Contains(ended.Reason, "исчерпан предел повторов ревью: 1 из 1") ||
		!strings.Contains(ended.Reason, "решение КМ: human.exception = false (политика "+policyVersion+")") {
		t.Fatalf("Step() = %+v; want попытка, завершённая без успеха, с причиной и источником решения", ended)
	}
	if len(f.gh.labeled) != 0 || len(f.gh.labels) != 0 || len(f.gh.unlabeled) != 1 {
		t.Errorf("меток ставилось %d, на месте %v, снятий %d; want метки на issue нет: она не создавалась, а снятие при завершении всегда выполняется",
			len(f.gh.labeled), f.gh.labels, len(f.gh.unlabeled))
	}
	if notices := noticesOf(t, f); len(notices) != 0 {
		t.Errorf("обращения = %+v; want ни одного", notices)
	}
	// Материалы сохраняются: журнал с записями ревью, наблюдение CI, PR и вызовы на месте.
	entries := events(t, f)
	if len(entries) != 4 || entries[3].Stage != store.StageUnsuccessful {
		t.Errorf("журнал = %+v; want записи до исключения и запись о завершении без успеха", entries)
	}
	if checks, err := f.st.Checks(ctx, f.attempt.ID); err != nil || len(checks) != 1 || checks[0].SHA != headA {
		t.Errorf("Checks() = %+v, %v; want сохранённое наблюдение CI на %s", checks, err, headA)
	}
	if pull, err := f.st.PullRequest(ctx, f.attempt.ID); err != nil || pull.Number != 7 || pull.HeadSHA != headA {
		t.Errorf("PullRequest() = %+v, %v; want сохранённый PR", pull, err)
	}
	if calls, err := f.st.AttemptCalls(ctx, f.attempt.ID); err != nil || len(calls) != 2 || calls[1].Role != runner.RoleReviewer {
		t.Errorf("AttemptCalls() = %+v, %v; want сохранённые вызовы developer и reviewer", calls, err)
	}
	if _, err := f.st.Slot(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Slot() error = %v; want %v: слот свободен", err, store.ErrNotFound)
	}
	// Результат не done и не подтверждён: потомки задачи ждут.
	if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() = %t, %v; want false", confirmed, err)
	}
	if attempt := f.attemptNow(); attempt.MergeSHA != "" || attempt.Stage == store.StageDone {
		t.Errorf("попытка = %+v; want без коммита мержа и не done", attempt)
	}
	// Повторный шаг, сверка и шаг мержа возвращают сохранённое состояние.
	if again := f.step(); again != ended || len(f.roles.commands) != 2 {
		t.Errorf("повторный Step() = %+v, команд %d; want то же состояние без выдачи", again, len(f.roles.commands))
	}
	if saved, err := f.d.Recover(ctx, f.task.ID); err != nil || saved != ended {
		t.Errorf("Recover() = %+v, %v; want сохранённое состояние", saved, err)
	}
	if merged, err := f.d.Merge(ctx, f.task.ID); err != nil || merged.Result != ended {
		t.Errorf("Merge() = %+v, %v; want сохранённое состояние", merged, err)
	}
	// Независимая задача продолжает работу: слот один, и он достаётся ей.
	other, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_8", Number: 8, Title: "Независимая",
		Body: "Тело", URL: "https://github.com/example/tp/issues/8"}, 1)
	if err != nil {
		t.Fatalf("Reserve() независимой задачи error = %v; want слот свободен", err)
	}
	f.gh.pull = github.PullRequest{}
	if got, err := f.d.Step(ctx, other.Task.ID); err != nil || got.Stage != store.StageWaitingPR || len(f.roles.commands) != 3 {
		t.Errorf("Step() независимой задачи = %+v, %v, команд %d; want её первый вызов developer", got, err, len(f.roles.commands))
	}
}

// TestTheExceptionWithTheFlagOnWaitsForTheOwnerWithANotice covers the second example of the
// contract: with human.exception = true the attempt goes to the human with a notice and waits.
// The notice carries the cause, the question, the two decisions, the link to the discussion of
// the issue, the version of the attempt and the version of the policy, with its delivery event;
// the issue has the label. A repeated step reads the discussion, creates no second notice and
// no second label; an independent task goes on; the wait survives the restart.
func TestTheExceptionWithTheFlagOnWaitsForTheOwnerWithANotice(t *testing.T) {
	f := newFixture(t, 1)
	notice := f.waitsForTheOwner()
	ended := Result{Stage: store.StageNeedsHuman, Reason: f.attemptNow().Reason, SHA: headA}
	ctx := context.Background()
	if len(noticesOf(t, f)) != 1 || notice.State != store.NoticeOpen || notice.Kind != ExceptionKind ||
		notice.RepoID != "R_kgDOB" || notice.AttemptID != f.attempt.ID || notice.Object != "issue #11" ||
		notice.Version != headA || notice.Reason != ended.Reason || notice.Number != 11 ||
		notice.Discussion != f.task.URL || notice.PolicyVersion != policyVersion {
		t.Fatalf("обращения = %+v; want одно открытое обращение об исключении с причиной, версией попытки и ссылкой", noticesOf(t, f))
	}
	if !strings.Contains(notice.Question, "Продолжить работу над задачей или прекратить её") || len(notice.Options) != 2 ||
		notice.Options[0].Action != "approve" || notice.Options[1].Action != "reject" ||
		!strings.Contains(notice.Options[0].Title, "один шаг сверх предела") {
		t.Errorf("вопрос = %q, решения = %+v; want вопрос и два решения", notice.Question, notice.Options)
	}
	if delivery, err := f.st.Delivery(ctx, notice.ID); err != nil || delivery.NoticeID != notice.ID ||
		delivery.State != store.DeliveryPending {
		t.Errorf("Delivery() = %+v, %v; want одно ожидаемое событие доставки", delivery, err)
	}
	if len(f.gh.labeled) != 1 || !labelled(f) {
		t.Errorf("меток %d, метка на месте %v; want %s один раз", len(f.gh.labeled), labelled(f), store.LabelNeedsHuman)
	}

	// Повторный шаг читает обсуждение, не пишет второй метки и второго обращения; без ответа
	// ожидание стоит, и причина говорит об этом.
	reads := f.gh.commentReads
	again := f.step()
	if again.Stage != store.StageNeedsHuman || again.Reason != ended.Reason ||
		!strings.Contains(again.Cause, "нет ответа на обращение "+fmt.Sprint(notice.ID)) {
		t.Errorf("повторный Step() = %+v; want то же ожидание с причиной об отсутствии ответа", again)
	}
	if f.gh.commentReads != reads+1 || len(f.gh.labeled) != 1 || len(noticesOf(t, f)) != 1 {
		t.Errorf("прочитано %d (было %d), меток %d, обращений %d; want +1 чтение, без новой метки и обращения",
			f.gh.commentReads, reads, len(f.gh.labeled), len(noticesOf(t, f)))
	}
	// Независимая задача движется, пока эта ждёт.
	other, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_8", Number: 8, Title: "Независимая",
		Body: "Тело", URL: "https://github.com/example/tp/issues/8"}, 1)
	if err != nil {
		t.Fatalf("Reserve() независимой задачи error = %v; want слот свободен", err)
	}
	f.gh.pull = github.PullRequest{}
	if got, err := f.d.Step(ctx, other.Task.ID); err != nil || got.Stage != store.StageWaitingPR || len(f.roles.commands) != 3 {
		t.Errorf("Step() независимой задачи = %+v, %v, команд %d; want её работа идёт, пока первая ждёт", got, err, len(f.roles.commands))
	}
	// Перезапуск КМ не теряет ожидание.
	f.restart()
	f.gh.pull = github.PullRequest{Number: 7, State: "open", HeadBranch: branch, BaseBranch: base, HeadSHA: headA}
	if got, err := f.d.Step(ctx, f.task.ID); err != nil || got.Stage != store.StageNeedsHuman || len(noticesOf(t, f)) != 1 {
		t.Errorf("Step() после перезапуска = %+v, %v, обращений %d; want то же ожидание", got, err, len(noticesOf(t, f)))
	}
}

// TestTheRefusalOfTheOwnerEndsTheAttemptWithoutSuccess covers the decision of the owner: a
// valid refusal in the discussion of the issue takes the label off, closes the notice, stores
// the decision, and ends the attempt without success with the cause and the source of the
// decision — the author and the link to the comment.
func TestTheRefusalOfTheOwnerEndsTheAttemptWithoutSuccess(t *testing.T) {
	f := newFixture(t, 1)
	notice := f.waitsForTheOwner()
	ctx := context.Background()
	f.gh.discussion = []github.Comment{answer(notice.ID, "reject", headA, "MinistrBob", laterThanEveryCall(f))}
	result := f.step()
	if result.Stage != store.StageUnsuccessful || !strings.Contains(result.Reason, "исчерпан предел повторов ревью: 1 из 1") ||
		!strings.Contains(result.Reason, "прекращено по решению MinistrBob") ||
		!strings.Contains(result.Reason, f.gh.discussion[0].URL) || result.Cause != "" {
		t.Fatalf("Step() = %+v; want попытка, завершённая без успеха по решению владельца, со ссылкой", result)
	}
	if len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Errorf("снятий %d, метка на месте %v; want метка снята", len(f.gh.unlabeled), labelled(f))
	}
	if closed, err := f.st.Notice(ctx, notice.ID); err != nil || closed.State != store.NoticeResolved {
		t.Errorf("Notice() = %+v, %v; want решённое обращение", closed, err)
	}
	if decision, err := f.st.Decision(ctx, notice.ID); err != nil || decision.Action != "reject" ||
		decision.Author != "MinistrBob" || decision.CommentURL != f.gh.discussion[0].URL || decision.PolicyVersion != policyVersion {
		t.Errorf("Decision() = %+v, %v; want записанный отказ владельца", decision, err)
	}
	if _, err := f.st.Slot(ctx, f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Slot() error = %v; want %v: слот свободен", err, store.ErrNotFound)
	}
	if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed {
		t.Errorf("Confirmed() = %t, %v; want false", confirmed, err)
	}
	if last := lastEvent(t, f); last.Stage != store.StageUnsuccessful || last.Kind != "" ||
		!strings.Contains(last.Reason, "прекращено по решению") {
		t.Errorf("последняя запись = %+v; want запись о завершении без успеха по решению", last)
	}
	if again := f.step(); again != result {
		t.Errorf("повторный Step() = %+v; want то же состояние", again)
	}
}

// TestTheApprovalOfTheOwnerGrantsOneStepPastTheLimit covers the approval: the attempt returns to
// the stage the exception began in, the label leaves the issue, and the next step runs once past
// the limit that stopped it — one more call of the reviewer. That one step is all the approval
// grants: when the call ends without a verdict again, the limit is reached again, and the attempt
// asks the owner anew with a new notice. No budget is extended automatically.
func TestTheApprovalOfTheOwnerGrantsOneStepPastTheLimit(t *testing.T) {
	f := newFixture(t, 1)
	notice := f.waitsForTheOwner()
	ended := Result{Stage: store.StageNeedsHuman, Reason: notice.Reason, SHA: headA}
	ctx := context.Background()
	calls := len(f.roles.commands)
	f.gh.discussion = []github.Comment{answer(notice.ID, "approve", headA, "MinistrBob", laterThanEveryCall(f))}
	returned := f.step()
	if returned.Stage != store.StageReviewing || returned.SHA != headA ||
		!strings.Contains(returned.Reason, "решение MinistrBob: продолжить работу над задачей") ||
		!strings.Contains(returned.Reason, f.gh.discussion[0].URL) || returned.Cause != "" {
		t.Fatalf("Step() = %+v; want возврат в reviewing с записью о решении владельца", returned)
	}
	if len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Errorf("снятий %d, метка на месте %v; want метка снята", len(f.gh.unlabeled), labelled(f))
	}
	if granted, err := f.st.Granted(ctx, f.attempt.ID); err != nil || !granted {
		t.Errorf("Granted() = %t, %v; want true: один шаг сверх предела", granted, err)
	}
	if spent, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageReviewing, runner.RoleReviewer); err != nil || spent != 1 {
		t.Errorf("IssuedCalls() = %d, %v; want 1: решение — не выдача, счёт прежний", spent, err)
	}
	// Один шаг сверх предела: второй вызов reviewer на том же HEAD.
	next := f.step()
	if next.Stage != store.StageReviewing || len(f.roles.commands) != calls+1 {
		t.Fatalf("Step() после решения = %+v, команд %d (было %d); want ещё один вызов reviewer", next, len(f.roles.commands), calls)
	}
	if granted, _ := f.st.Granted(ctx, f.attempt.ID); granted {
		t.Errorf("Granted() после шага = true; want false: разрешение потрачено")
	}
	if spent, err := f.st.IssuedCalls(ctx, f.attempt.ID, store.StageReviewing, runner.RoleReviewer); err != nil || spent != 2 {
		t.Errorf("IssuedCalls() после шага = %d, %v; want 2: один вызов сверх предела", spent, err)
	}
	// Новый вызов тоже без вердикта: предел достигнут снова, и владелец спрошен заново.
	again := f.step()
	if again.Stage != store.StageNeedsHuman || !strings.Contains(again.Reason, "исчерпан предел повторов ревью: 2 из 1") ||
		again.Reason == ended.Reason {
		t.Fatalf("Step() после исчерпания = %+v; want needs-human с новой причиной: 2 из 1", again)
	}
	notices := noticesOf(t, f)
	if len(notices) != 2 || notices[0].State != store.NoticeResolved || notices[1].State != store.NoticeOpen ||
		notices[1].Reason != again.Reason || len(f.gh.labeled) != 2 {
		t.Errorf("обращения = %+v, меток %d; want решённое и новое открытое, метка поставлена снова", notices, len(f.gh.labeled))
	}
	if len(f.roles.commands) != calls+1 {
		t.Errorf("команд %d; want без третьего вызова: бюджет не продлевается сам", len(f.roles.commands))
	}
}

// TestTheApprovalReturnsTheWaitForAPullRequestToTheDeveloper covers the exception of the wait for
// a pull request that ran out: the notice names the revision of the issue as its version —
// there is no commit yet —, and the approval returns the attempt to the developer, who is called
// again in the same session; the wait starts anew.
func TestTheApprovalReturnsTheWaitForAPullRequestToTheDeveloper(t *testing.T) {
	f := newFixture(t, 0)
	f.withPolicy(true)
	ctx := context.Background()
	clock := f.clock()
	f.roles.failed = refusal
	f.roles.changes = runner.Changes{Branch: branch, Head: headA, Diff: "+правка\n"}
	if first := f.step(); first.Stage != store.StageWaitingPR {
		t.Fatalf("Step() = %+v; want ожидание PR", first)
	}
	call := f.roles.calls[0]
	f.afterTheWait(clock, call)
	if ended := f.step(); ended.Stage != store.StageNeedsHuman || len(f.gh.labeled) != 1 {
		t.Fatalf("Step() по таймауту = %+v, меток %d; want needs-human с меткой", ended, len(f.gh.labeled))
	}
	notice := noticesOf(t, f)[0]
	if notice.Version != versionOf(f.attemptNow()) || len(notice.Version) != 64 || notice.Object != "issue #11" ||
		notice.Reason != f.attemptNow().Reason {
		t.Fatalf("обращение = %+v; want версия — редакция тела issue", notice)
	}
	f.gh.issueLabels = []string{store.LabelNeedsHuman}
	f.gh.discussion = []github.Comment{answer(notice.ID, "approve", notice.Version, "MinistrBob", laterThanEveryCall(f))}
	if returned := f.step(); returned.Stage != store.StageDeveloping || len(f.gh.unlabeled) != 1 {
		t.Fatalf("Step() после решения = %+v, снятий %d; want возврат в developing и метка снята", returned, len(f.gh.unlabeled))
	}
	if kept, err := f.st.Snapshot(ctx, f.attempt.ID); err != nil || kept.CallID != call.ID || kept.Diff != "+правка\n" {
		t.Errorf("Snapshot() = %+v, %v; want снимок ожидания сохранён", kept, err)
	}
	if next := f.step(); next.Stage != store.StageWaitingPR || len(f.roles.commands) != 2 {
		t.Errorf("Step() после возврата = %+v, команд %d; want новый вызов developer и ожидание PR заново", next, len(f.roles.commands))
	}
}

// TestTheCommentOfACallOfARoleIsNoAnswer covers the last criterion: the roles work under the
// account of the owner of the project, so a comment of that account with a valid line of an
// answer means nothing when it was written while a call of a role ran — or after a call whose
// stop nobody confirmed. The cause names the comment and the call; the notice stays open, the
// label stands and nothing is issued. The cause is kept with the notice for the panel, and a
// discussion without a line of an answer clears it. The same line written once no role runs
// decides.
func TestTheCommentOfACallOfARoleIsNoAnswer(t *testing.T) {
	// Комментарий учётной записи владельца, написанный во время вызова reviewer, — комментарий
	// роли: причина называет его и вызов, обращение открыто, метка стоит, ничего не выдано.
	f := newFixture(t, 1)
	notice := f.waitsForTheOwner()
	ctx := context.Background()
	call := reviewerCall(f)
	f.gh.discussion = []github.Comment{answer(notice.ID, "approve", headA, "MinistrBob", call.StartedAt.Add(time.Second))}
	held := f.step()
	if held.Stage != store.StageNeedsHuman || !strings.Contains(held.Cause,
		"написан во время вызова "+fmt.Sprint(call.ID)+" роли reviewer") ||
		!strings.Contains(held.Cause, f.gh.discussion[0].URL) {
		t.Fatalf("Step() с комментарием вызова = %+v; want ожидание с причиной о комментарии вызова роли", held)
	}
	if len(f.gh.unlabeled) != 0 || !labelled(f) || len(f.roles.commands) != 2 {
		t.Errorf("снятий %d, метка на месте %v, команд %d; want метка стоит и ничего не выдано",
			len(f.gh.unlabeled), labelled(f), len(f.roles.commands))
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 1 {
		t.Errorf("открытых обращений = %+v, %v; want обращение открыто", open, err)
	}
	if _, err := f.st.Decision(ctx, notice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Decision() error = %v; want %v: решения нет", err, store.ErrNotFound)
	}
	// Причина отказа сохранена с обращением — панель покажет её владельцу.
	stored, err := f.st.Notice(ctx, notice.ID)
	if err != nil || stored.Refusal != held.Cause || !strings.Contains(stored.Refusal,
		"повторите ответ, когда ни одна роль КМ не работает") {
		t.Errorf("Notice().Refusal = %q, %v; want причина отклонённого ответа: %q", stored.Refusal, err, held.Cause)
	}

	// В обсуждении больше нет строки ответа: сохранённая причина сброшена, ожидание стоит.
	f.gh.discussion = nil
	quiet := f.step()
	if quiet.Stage != store.StageNeedsHuman || !strings.Contains(quiet.Cause, "нет ответа на обращение") {
		t.Errorf("Step() без строки ответа = %+v; want ожидание с причиной об отсутствии ответа", quiet)
	}
	if stored, _ := f.st.Notice(ctx, notice.ID); stored.Refusal != "" || stored.State != store.NoticeOpen {
		t.Errorf("Notice() = отказ %q, состояние %q; want открытое обращение без причины отказа", stored.Refusal, stored.State)
	}

	// Тот же комментарий после вызова — ответ владельца: ожидание кончается возвратом в ревью.
	f.gh.discussion = []github.Comment{answer(notice.ID, "approve", headA, "MinistrBob", laterThanEveryCall(f))}
	if returned := f.step(); returned.Stage != store.StageReviewing || len(f.gh.unlabeled) != 1 {
		t.Errorf("Step() с ответом после вызова = %+v, снятий %d; want возврат из ожидания по ответу владельца",
			returned, len(f.gh.unlabeled))
	}
}

// TestTheFlagOffTakesTheLabelOffAfterAnUnconfirmedStopOfTheReviewer covers the first remark of the
// review: the call of the reviewer is cut off and its stop is not confirmed at first, so the
// attempt goes to the human with the label and without a notice, whatever the flag says. Once a
// check confirms the stop and the verdict leads to the human again, the flag turned off ends the
// attempt without success — and the label leaves the issue: it was put on the way there, and
// nobody is asked any more. No notice is made.
func TestTheFlagOffTakesTheLabelOffAfterAnUnconfirmedStopOfTheReviewer(t *testing.T) {
	f := newFixture(t, 0)
	f.withPolicy(false)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageReviewing, "обязательный CI успешен", headA, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewing) error = %v", err)
	}
	// Reviewer прерван после публикации вердикта с вопросом владельцу; остановка не подтверждена.
	commands := len(f.roles.commands)
	cutOff := f.cutOff(verdictBlock(Fail, headA, "новое | NEEDS-HUMAN | повторять ли выдачу?"), commentA, true)
	f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать", f.attempt.ID, store.ErrCallActive)
	held, err := f.d.Recover(ctx, f.task.ID)
	if err != nil || held.Stage != store.StageNeedsHuman || !strings.Contains(held.Reason, "не подтверждена") {
		t.Fatalf("Recover() без подтверждения = %+v, %v; want needs-human с причиной остановки", held, err)
	}
	if len(f.gh.labels) != 1 || !labelled(f) || len(noticesOf(t, f)) != 0 {
		t.Fatalf("после Recover(): метки на месте %v, обращений %d; want метка на issue и ни одного обращения, пока остановка не подтверждена",
			f.gh.labels, len(noticesOf(t, f)))
	}
	// Сверка подтверждает остановку: вердикт с вопросом ведёт к человеку, а флаг выключен.
	f.roles.recheckErr = nil
	ended, err := f.d.Recheck(ctx, f.task.ID)
	if err != nil || ended.Stage != store.StageUnsuccessful || !strings.Contains(ended.Reason, "повторять ли выдачу?") ||
		!strings.Contains(ended.Reason, "решение КМ: human.exception = false") {
		t.Fatalf("Recheck() с подтверждением = %+v, %v; want попытка без успеха по вердикту с вопросом", ended, err)
	}
	if labelled(f) || len(f.gh.labels) != 0 || len(f.gh.unlabeled) != 1 {
		t.Errorf("метка на месте %v, меток %d, снятий %d; want метки на issue нет: снята один раз", labelled(f),
			len(f.gh.labels), len(f.gh.unlabeled))
	}
	if notices := noticesOf(t, f); len(notices) != 0 {
		t.Errorf("обращения = %+v; want ни одного", notices)
	}
	if confirmed, err := f.st.Confirmed(ctx, f.task.ID); err != nil || confirmed || f.interruptions(cutOff.ID) != 1 {
		t.Errorf("Confirmed() = %t, %v, прерываний %d; want false и одна запись о прерывании", confirmed, err,
			f.interruptions(cutOff.ID))
	}
	if again := f.step(); again != ended || len(f.roles.commands) != commands {
		t.Errorf("повторный Step() = %+v, команд %d (было %d); want то же состояние без выдачи", again,
			len(f.roles.commands), commands)
	}
}

// TestTheFlagTurnedOffWhileTheAttemptWaitedEndsItByTheRule covers the change of the policy while
// the attempt waited for the owner: under the flag turned off the pending transition is evaluated
// anew, the coordinator decides by its rule — the attempt ends without success —, the label
// leaves the issue and the notice is withdrawn: nobody is asked any more.
func TestTheFlagTurnedOffWhileTheAttemptWaitedEndsItByTheRule(t *testing.T) {
	f := newFixture(t, 1)
	notice := f.waitsForTheOwner()
	ctx := context.Background()
	f.withPolicy(false)
	result := f.step()
	if result.Stage != store.StageUnsuccessful ||
		!strings.Contains(result.Reason, "решение КМ: human.exception = false (политика "+policyVersion+")") {
		t.Fatalf("Step() после смены флага = %+v; want попытка, завершённая без успеха по правилу политики", result)
	}
	if closed, err := f.st.Notice(ctx, notice.ID); err != nil || closed.State != store.NoticeWithdrawn {
		t.Errorf("Notice() = %+v, %v; want отозванное обращение", closed, err)
	}
	if len(f.gh.unlabeled) != 1 || labelled(f) {
		t.Errorf("снятий %d, метка на месте %v; want метка снята", len(f.gh.unlabeled), labelled(f))
	}
	if _, err := f.st.Decision(ctx, notice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Decision() error = %v; want %v", err, store.ErrNotFound)
	}
}

// TestAWaitThatIsSetByDesignIsNoExceptionHoweverLongGitHubFails covers the sixth criterion: the
// wait for a decision of the human is set by design, and a failure of the reading of its
// discussion because GitHub is unavailable is no exception — the reading is postponed, spends
// no repeat and never ends the attempt, beyond the limit of the repeats.
func TestAWaitThatIsSetByDesignIsNoExceptionHoweverLongGitHubFails(t *testing.T) {
	f := newFixture(t, 1)
	f.withPolicy(true)
	f.config.Retries, f.config.RetryPause = 1, time.Minute
	f.rebuild()
	notice := f.waitsForTheOwner()
	clock := f.clock()
	ctx := context.Background()
	f.gh.commentsErr = fmt.Errorf("обсуждение example/tp#11: %w", github.ErrUnavailable)
	for i := 1; i <= 4; i++ {
		*clock = clock.Add(time.Minute)
		if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
			t.Fatalf("Step() №%d при отказе GitHub error = %v; want %v", i, err, github.ErrUnavailable)
		}
		f.expectStage(store.StageNeedsHuman, headA, "исчерпан предел повторов ревью: 1 из 1")
	}
	if pending, err := f.st.Retry(ctx, f.attempt.ID); err != nil || pending.Spent != 0 || pending.Repeats != 1 {
		t.Errorf("Retry() = %+v, %v; want счёт 0 из 1: ожидание не расходует повторы", pending, err)
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 1 || open[0].ID != notice.ID {
		t.Errorf("открытых обращений = %+v, %v; want то же открытое обращение", open, err)
	}
	if len(f.gh.unlabeled) != 0 || len(f.gh.labeled) != 1 {
		t.Errorf("меток %d, снятий %d; want метка стоит", len(f.gh.labeled), len(f.gh.unlabeled))
	}
}

// TestAWaitForADecisionOfAnotherKindIsNoExceptionWithTheFlagOff covers the second half of the
// sixth criterion: a wait that the dispatcher sets by design for a decision of another kind —
// the wait for the decision about the merge — is not an exception of the task. With the flag
// human.exception off the attempt keeps waiting: no label is taken off, the discussion is read
// for the answer to the notice about the merge alone, and the attempt does not end without
// success.
func TestAWaitForADecisionOfAnotherKindIsNoExceptionWithTheFlagOff(t *testing.T) {
	f := newFixture(t, 0)
	f.withPolicy(false)
	f.config.Exception.AutoMerge = false
	f.rebuild()
	ctx := context.Background()
	f.openPull(headA)
	if err := f.st.SavePullRequest(ctx, store.PullRequest{AttemptID: f.attempt.ID, Number: 7, Repo: repo,
		HeadBranch: branch, BaseBranch: base, HeadSHA: headA, BaseSHA: baseHead, URL: prURL}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	if _, err := f.st.SetStage(ctx, f.attempt.ID, store.StageNeedsHuman, "допуск к мержу ждёт решения владельца", headA, 0, ""); err != nil {
		t.Fatalf("SetStage() error = %v", err)
	}
	if _, _, err := f.st.WaitForDecision(ctx, store.Notice{RepoID: "R_kgDOB", AttemptID: f.attempt.ID,
		Kind: "pr", Object: "PR #7", Version: headA, Reason: "допуск к мержу ждёт решения владельца",
		Question: "Выполнить мерж PR #7?", Options: []store.Option{{Action: "approve", Title: "Выполнить мерж"}},
		Number: 7, Discussion: prURL, PolicyVersion: policyVersion}); err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	saved := Result{Stage: store.StageNeedsHuman, Reason: "допуск к мержу ждёт решения владельца", SHA: headA}
	before := len(events(t, f))
	got := f.step()
	if got.Stage != saved.Stage || got.Reason != saved.Reason || got.SHA != saved.SHA || len(f.gh.unlabeled) != 0 ||
		f.gh.commentReads != 1 || !strings.Contains(got.Cause, "нет ответа на обращение") {
		t.Errorf("Step() в ожидании решения о мерже = %+v, снятий %d, чтений %d; want сохранённое состояние, "+
			"одно чтение обсуждения PR без ответа и без снятия метки", got, len(f.gh.unlabeled), f.gh.commentReads)
	}
	if open, err := f.st.AttemptNotices(ctx, f.attempt.ID, store.NoticeOpen); err != nil || len(open) != 1 || open[0].Kind != "pr" {
		t.Errorf("открытых обращений = %+v, %v; want то же открытое обращение о мерже", open, err)
	}
	if after := events(t, f); len(after) != before || after[len(after)-1].Stage != store.StageNeedsHuman {
		t.Errorf("записей %d (было %d); want без новых записей", len(after), before)
	}
}

// TestTheFirstCallThatFailedBeforeTheStartFollowsTheFlagOnceItsStopIsConfirmed covers the first
// call that failed before the role started and whose stop nobody confirmed at first: the attempt
// goes to the human because of the stop — with the label and without a notice, whatever the flag
// says —, and once a check confirms the stop, the failure is an exception: by the flag off the
// attempt ends without success and the label leaves the issue; by the flag on the notice is
// stored for the cause and the label stands.
func TestTheFirstCallThatFailedBeforeTheStartFollowsTheFlagOnceItsStopIsConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		human   bool
		stage   string
		notices int
	}{{name: "the flag off", stage: store.StageUnsuccessful}, {name: "the flag on", human: true, stage: store.StageNeedsHuman, notices: 1}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.withPolicy(tc.human)
			ctx := context.Background()
			f.roles.unknown, f.roles.failed, f.roles.bare = true, refusal, true
			if held := f.step(); held.Stage != store.StageNeedsHuman || len(f.gh.labeled) != 1 || len(noticesOf(t, f)) != 0 {
				t.Fatalf("Step() = %+v, меток %d, обращений %d; want needs-human с меткой и без обращения, пока остановка не подтверждена",
					held, len(f.gh.labeled), len(noticesOf(t, f)))
			}
			f.roles.recheckErr = fmt.Errorf("попытка %d: %w: контейнер вызова продолжает работать", f.attempt.ID, store.ErrCallActive)
			if _, err := f.d.Recheck(ctx, f.task.ID); err != nil {
				t.Fatalf("Recheck() без подтверждения error = %v", err)
			}
			f.roles.recheckErr = nil
			returned, err := f.d.Recheck(ctx, f.task.ID)
			if err != nil || returned.Stage != tc.stage || !strings.Contains(returned.Reason, refusal) {
				t.Fatalf("Recheck() с подтверждением = %+v, %v; want %s с причиной вызова", returned, err, tc.stage)
			}
			if notices := noticesOf(t, f); len(notices) != tc.notices {
				t.Errorf("обращений = %+v; want %d", notices, tc.notices)
			}
			if tc.human {
				if len(f.gh.unlabeled) != 0 || !labelled(f) {
					t.Errorf("снятий %d, метка на месте %v; want метка стоит, пока владелец не решил", len(f.gh.unlabeled), labelled(f))
				}
			} else if len(f.gh.unlabeled) != 1 || labelled(f) {
				t.Errorf("снятий %d, метка на месте %v; want метка снята", len(f.gh.unlabeled), labelled(f))
			}
			if len(f.roles.commands) != 1 {
				t.Errorf("команд %d; want 1: повторной выдачи нет", len(f.roles.commands))
			}
		})
	}
}

// TestTheTransitionToTheHumanWithAPolicyPutsTheLabelFirst covers the order of the transition:
// the label comes first, so while GitHub refuses it no notice is stored and the journal gets
// no entry; the step that follows makes the transition.
func TestTheTransitionToTheHumanWithAPolicyPutsTheLabelFirst(t *testing.T) {
	f := newFixture(t, 1)
	f.withPolicy(true)
	ctx := context.Background()
	f.openPull(headA)
	f.step()
	f.step()
	f.gh.labelErr = github.ErrUnavailable
	if _, err := f.d.Step(ctx, f.task.ID); !errors.Is(err, github.ErrUnavailable) {
		t.Fatalf("Step() при отказе на метке error = %v; want %v", err, github.ErrUnavailable)
	}
	f.expectStage(store.StageReviewing, headA, "не подтверждён")
	if entries, err := f.st.Events(ctx, f.attempt.ID); err != nil || len(entries) != 3 {
		t.Errorf("записей = %+v, %v; want три записи до исключения и ни одной об ожидании", entries, err)
	}
	if notices := noticesOf(t, f); len(notices) != 0 {
		t.Errorf("обращения = %+v; want ни одного: метка ставится до обращения", notices)
	}
	f.gh.labelErr = nil
	if done := f.step(); done.Stage != store.StageNeedsHuman || len(noticesOf(t, f)) != 1 {
		t.Errorf("Step() после восстановления GitHub = %+v; want needs-human с обращением", done)
	}
}

// TestNewValidatesTheRepeatsAndTheException covers the config of the repeats and of the
// exception: the limit and the pause cannot be negative, the limit is DefaultRetries when zero,
// and an exception needs the version of the policy and who decides.
func TestNewValidatesTheRepeatsAndTheException(t *testing.T) {
	f := newFixture(t, 0)
	if f.d.config.Retries != DefaultRetries || f.d.config.RetryPause != 0 {
		t.Errorf("по умолчанию повторов %d, пауза %s; want %d и без паузы", f.d.config.Retries, f.d.config.RetryPause, DefaultRetries)
	}
	for _, tc := range []struct {
		name   string
		change func(*Config)
	}{
		{"negative limit", func(c *Config) { c.Retries = -1 }},
		{"negative pause", func(c *Config) { c.RetryPause = -time.Second }},
		{"exception without version", func(c *Config) { c.Exception = &Exception{Human: true, Deciders: theOwner} }},
		{"exception without deciders", func(c *Config) { c.Exception = &Exception{Human: true, Version: policyVersion} }},
	} {
		config := f.config
		tc.change(&config)
		if _, err := New(f.st, f.gh, f.roles, config); !errors.Is(err, ErrInvalid) {
			t.Errorf("New(%s) error = %v; want %v", tc.name, err, ErrInvalid)
		}
	}
}

// TestNewMergerTakesThePauseAndTheException covers the dispatcher of the merge steps: it gets
// the pause of the repeats, the limit by default and the exception of the policy of the project,
// and refuses what New refuses for them.
func TestNewMergerTakesThePauseAndTheException(t *testing.T) {
	f := newFixture(t, 0)
	config := MergeConfig{Repo: repo, Base: base, Checks: github.Actions("check"), Reviewer: reviewer,
		RetryPause: time.Minute, Exception: &Exception{Human: false, Version: policyVersion, Deciders: theOwner}}
	d, err := NewMerger(f.st, f.gh, config)
	if err != nil {
		t.Fatalf("NewMerger() error = %v", err)
	}
	if d.config.RetryPause != time.Minute || d.config.Retries != DefaultRetries || d.config.Exception != config.Exception ||
		d.now == nil {
		t.Errorf("конфигурация мержа = %+v; want пауза 1m, предел %d и исключение политики", d.config, DefaultRetries)
	}
	for _, tc := range []struct {
		name   string
		change func(*MergeConfig)
	}{
		{"negative pause", func(c *MergeConfig) { c.RetryPause = -time.Second }},
		{"exception without version", func(c *MergeConfig) { c.Exception = &Exception{Human: true, Deciders: theOwner} }},
		{"exception without deciders", func(c *MergeConfig) { c.Exception = &Exception{Human: true, Version: policyVersion} }},
	} {
		broken := config
		tc.change(&broken)
		if _, err := NewMerger(f.st, f.gh, broken); !errors.Is(err, ErrInvalid) {
			t.Errorf("NewMerger(%s) error = %v; want %v", tc.name, err, ErrInvalid)
		}
	}
}

// TestTheDecisionOfTheCoordinatorNamesTheFileTheFlagComesFrom covers change 003, section 7.6, in
// the dispatcher: the reason of an attempt the coordinator decided names the file the effective
// value of the flag comes from. A flag the project takes from the file of the defaults of the
// installation is named with that file and its version — «решение КМ: human.exception = false
// (умолчания <версия>)» —; a flag the policy of the project names keeps «(политика <версия>)»,
// as does a rule that knows no source. It holds for the exception that ends the attempt without
// success and for the wait for the approval of the merge that the flag turned off ends.
func TestTheDecisionOfTheCoordinatorNamesTheFileTheFlagComesFrom(t *testing.T) {
	const defaultsVersion = "defaults-7"
	// overTheDefaults is the rule of withPolicy(false) of a project that takes the flag from
	// the file of the defaults of the installation.
	overTheDefaults := func(flag string) *Exception {
		return &Exception{Human: false, AutoMerge: true, Version: policyVersion, Deciders: theOwner,
			DefaultsVersion: defaultsVersion, From: map[string]policy.Source{flag: policy.SourceDefaults}}
	}
	if got, want := overTheDefaults(ExceptionKind).coordinatorDecision(),
		"; "+CoordinatorDecision+"exception = false (умолчания "+defaultsVersion+")"; got != want {
		t.Errorf("решение КМ по исключению из умолчаний = %q; want %q", got, want)
	}
	if got, want := overTheDefaults(PRKind).DecidedBy(PRKind),
		"; "+CoordinatorDecision+"pr = false (умолчания "+defaultsVersion+")"; got != want {
		t.Errorf("решение КМ по мержу из умолчаний = %q; want %q", got, want)
	}
	// Флаг, названный политикой, и правило без источника называют политику.
	if got, want := overTheDefaults(ExceptionKind).DecidedBy(PRKind),
		"; "+CoordinatorDecision+"pr = false (политика "+policyVersion+")"; got != want {
		t.Errorf("решение КМ по флагу из политики = %q; want %q", got, want)
	}
	if got, want := (&Exception{Version: policyVersion}).coordinatorDecision(),
		"; "+CoordinatorDecision+"exception = false (политика "+policyVersion+")"; got != want {
		t.Errorf("решение КМ правила без источника = %q; want %q", got, want)
	}

	// Исключение задачи: попытка завершается решением КМ с источником — умолчания установки.
	f := newFixture(t, 1)
	f.config.Exception = overTheDefaults(ExceptionKind)
	f.rebuild()
	ended := f.exhaustTheReview()
	tail := "; решение КМ: human.exception = false (умолчания " + defaultsVersion + ")"
	if ended.Stage != store.StageUnsuccessful || !strings.HasSuffix(ended.Reason, tail) ||
		strings.Contains(ended.Reason, "(политика ") || len(noticesOf(t, f)) != 0 {
		t.Fatalf("Step() = %+v, обращения %+v; want попытка без успеха с причиной, кончающейся %q, и без обращения",
			ended, noticesOf(t, f), tail)
	}
	f.expectStage(store.StageUnsuccessful, headA, tail)

	// Ожидание одобрения мержа, пока флаг пришёл из умолчаний: обращение отозвано, попытка
	// вернулась в reviewed с решением КМ, называющим умолчания, и шаг мержа мержит по правилу.
	g := newFixture(t, 0)
	g.approvalPolicy(false, false)
	g.reviewedOn(headB, commentB, fixedOnB)
	g.asksFor(PRKind)
	g.config.Exception.AutoMerge = true
	g.config.Exception.DefaultsVersion = defaultsVersion
	g.config.Exception.From = map[string]policy.Source{PRKind: policy.SourceDefaults}
	g.rebuild()
	back := g.step()
	if back.Stage != store.StageReviewed || back.SHA != headB ||
		!strings.Contains(back.Reason, "решение КМ: human.pr = false (умолчания "+defaultsVersion+")") ||
		strings.Contains(back.Reason, "(политика "+policyVersion+")") || len(g.gh.unlabeled) != 1 {
		t.Fatalf("Step() после выключения флага = %+v, снятий %d; want reviewed с решением КМ из умолчаний и снятой меткой",
			back, len(g.gh.unlabeled))
	}
	g.setCI(mergeM, notStarted)
	if merged := g.merge(); merged.Stage != store.StageTargetCI || merged.Merge != mergeM {
		t.Errorf("Merge() после выключения флага = %+v; want мерж по правилу политики", merged)
	}
}

// TestAnAutomaticMergeAndClosingNameTheDecisionInTheirReason covers the first row of the table of
// the contract of change 003, section 4, by the decision of the owner: when the policy of the
// project turns human.pr off, the merge step merges by its rule and the reason of the attempt
// — the result of the step and the journal — names the decision of the coordinator with the file
// the flag comes from. The same for the closing of the issue by human.close_issue off. Without
// the flag off — the merge after the approval of the owner, or no policy at all — the reason
// names no decision.
func TestAnAutomaticMergeAndClosingNameTheDecisionInTheirReason(t *testing.T) {
	const defaultsVersion = "defaults-7"
	for _, tc := range []struct {
		name   string
		source policy.Source
		named  string
	}{
		{name: "the defaults of the installation", source: policy.SourceDefaults, named: " (умолчания " + defaultsVersion + ")"},
		{name: "the policy of the project", source: policy.SourcePolicy, named: " (политика " + policyVersion + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.config.Exception = &Exception{Human: true, AutoMerge: true, Version: policyVersion, Deciders: theOwner,
				DefaultsVersion: defaultsVersion, From: map[string]policy.Source{PRKind: tc.source, CloseKind: tc.source}}
			f.rebuild()
			f.reviewedOn(headB, commentB, fixedOnB)
			f.setCI(mergeM, notStarted)
			merged := f.merge()
			decision := "; решение КМ: human.pr = false" + tc.named
			if merged.Stage != store.StageTargetCI || !strings.HasSuffix(merged.Reason, decision) || len(f.gh.merges) != 1 {
				t.Fatalf("Merge() = %+v, запросы %+v; want мерж по правилу КМ с причиной, кончающейся %q", merged, f.gh.merges, decision)
			}
			f.expectStage(store.StageTargetCI, headB, decision)
			if last := lastEvent(t, f); last.Stage != store.StageTargetCI || !strings.HasSuffix(last.Reason, decision) {
				t.Errorf("последняя запись журнала = %+v; want ожидание CI с решением КМ %q", last, decision)
			}
		})
	}
	// human.close_issue выключен: подтверждённый результат ведёт к закрытию issue КМ, и причина
	// стадии closing называет решение с источником.
	const closingDecision = "; решение КМ: human.close_issue = false (умолчания " + defaultsVersion + ")"
	f := newFixture(t, 0)
	f.config.Exception = &Exception{Human: true, AutoMerge: true, AutoClose: true, Version: policyVersion, Deciders: theOwner,
		DefaultsVersion: defaultsVersion, From: map[string]policy.Source{CloseKind: policy.SourceDefaults}}
	f.rebuild()
	f.merged()
	delete(f.gh.ci, mergeM)
	if done := f.merge(); done.Stage != store.StageDone || len(f.gh.closes) != 1 {
		t.Fatalf("Merge() после успеха CI = %+v, запросы закрытия %d; want закрытие issue КМ", done, len(f.gh.closes))
	}
	found := false
	for _, entry := range events(t, f) {
		if entry.Stage == store.StageClosing && strings.HasSuffix(entry.Reason, closingDecision) {
			found = true
		}
	}
	if !found {
		t.Errorf("журнал = %+v; want запись о стадии closing с решением КМ %q", events(t, f), closingDecision)
	}

	// Флаг включён — мерж после одобрения владельца: причина ожидания CI без решения КМ.
	g := newFixture(t, 0)
	g.approvalPolicy(false, false)
	if reviewed := g.reviewedOn(headB, commentB, fixedOnB); reviewed.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want reviewed на %s", reviewed, headB)
	}
	_, open := g.asksFor(PRKind)
	g.answered(open, notice.ActionApprove, headB, "MinistrBob")
	if decided := g.step(); decided.Stage != store.StageReviewed {
		t.Fatalf("Step() с одобрением = %+v; want reviewed", decided)
	}
	g.setCI(mergeM, notStarted)
	if merged := g.merge(); merged.Stage != store.StageTargetCI || strings.Contains(merged.Reason, CoordinatorDecision) {
		t.Errorf("Merge() после одобрения = %+v; want ожидание CI без решения КМ: мерж решил владелец", merged)
	}
}

// TestTheRuleOfTwoProjectsLeadsTheAttemptByTheirOwnFlags covers the examples of the two projects
// of change 003, section 4, through the rule the commands and the service take from the policy
// (ExceptionOf). Project A, whose policy has no key human, keeps human.exception built in: its
// exception goes to the human with a notice. Project B, whose policy turns human.exception off
// and agent.branch_autoupdate on, ends the attempt by the decision of the coordinator that names
// the policy by its version; after the PASS its merge waits for the approval of the owner —
// human.pr is on in its policy —, and the working branch that moved after the PASS is updated by
// the coordinator without a notice of the kind base-moved, within change 002.
func TestTheRuleOfTwoProjectsLeadsTheAttemptByTheirOwnFlags(t *testing.T) {
	projectA := policy.Policy{Path: "/data/km/tp-a.json", Version: "policy-a", Owner: "MinistrBob"}
	projectB := policy.Policy{Path: "/data/km/tp-b.json", Version: "policy-b", Owner: "MinistrBob",
		Human: map[string]bool{policy.FlagPR: true, policy.FlagException: false},
		Agent: map[string]bool{policy.FlagBranchAutoupdate: true}}

	t.Run("project A goes to the human", func(t *testing.T) {
		f := newFixture(t, 1)
		f.config.Exception = ExceptionOf(&projectA)
		f.rebuild()
		if rule := f.config.Exception; !rule.Human || rule.AutoMerge || rule.AutoUpdate ||
			rule.From[ExceptionKind] != policy.SourceBuiltIn {
			t.Fatalf("правило ТП A = %+v; want ожидание человека по вшитому human.exception", rule)
		}
		ended := f.exhaustTheReview()
		if ended.Stage != store.StageNeedsHuman || len(noticesOf(t, f)) != 1 || len(f.gh.labeled) != 1 {
			t.Fatalf("Step() = %+v, обращения %+v, метки %+v; want ожидание человека с обращением и меткой",
				ended, noticesOf(t, f), f.gh.labeled)
		}
	})
	t.Run("project B ends the attempt by the decision of the coordinator", func(t *testing.T) {
		f := newFixture(t, 1)
		f.config.Exception = ExceptionOf(&projectB)
		f.rebuild()
		// The sources of the flags are read by policy.Load from the files; a policy built by
		// hand knows none, and the reason then names the policy — as the files of project B do.
		if rule := f.config.Exception; rule.Human || rule.AutoMerge || !rule.AutoUpdate {
			t.Fatalf("правило ТП B = %+v; want решение КМ по исключению, вопрос о мерже и обновление ветки КМ", rule)
		}
		ended := f.exhaustTheReview()
		if tail := "; решение КМ: human.exception = false (политика policy-b)"; ended.Stage != store.StageUnsuccessful ||
			!strings.HasSuffix(ended.Reason, tail) || len(noticesOf(t, f)) != 0 || len(f.gh.labeled) != 0 {
			t.Fatalf("Step() = %+v, обращения %+v, метки %+v; want попытка без успеха с причиной, кончающейся %q, "+
				"без обращения и метки", ended, noticesOf(t, f), f.gh.labeled, tail)
		}
	})
	t.Run("project B waits for the approval and updates the moved branch by itself", func(t *testing.T) {
		f := newFixture(t, 0)
		f.config.Exception = ExceptionOf(&projectB)
		f.rebuild()
		f.reviewedOn(headB, commentB, fixedOnB)
		f.gh.branch = newBase
		f.updateTo(head(3))
		got := f.merge()
		if got.Stage != store.StageWaitingPRCI || got.SHA != head(3) || len(f.gh.merges) != 0 || len(f.gh.labeled) != 0 ||
			len(f.roles.updates) != 1 || f.roles.updates[0] != branch+"<-origin/develop" || len(noticesOf(t, f)) != 0 {
			t.Fatalf("Merge() с ушедшей базой = %+v, запросы %+v, метки %+v, обновления %+v, обращения %+v; want новый цикл "+
				"на %s после одного обновления ветки КМ, без обращения base-moved и без запроса мержа", got, f.gh.merges,
				f.gh.labeled, f.roles.updates, noticesOf(t, f), head(3))
		}
		// Новый коммит прошёл ревью: мерж ждёт одобрения владельца — human.pr включён в политике ТП B.
		if reviewed := f.step(); reviewed.Stage != store.StageReviewing || reviewed.SHA != head(3) {
			t.Fatalf("Step() = %+v; want %s на %s: новое ревью", reviewed, store.StageReviewing, head(3))
		}
		passedOn(f, head(3), prURL+"#issuecomment-97", commentA+"#1 | FIXED | тест TestSecond проходит на "+head(3))
		if reviewed := f.step(); reviewed.Stage != store.StageReviewed || reviewed.SHA != head(3) {
			t.Fatalf("Step() после PASS = %+v; want %s на %s", reviewed, store.StageReviewed, head(3))
		}
		asked := f.merge()
		if asked.Stage != store.StageNeedsHuman || asked.SHA != head(3) || len(f.gh.merges) != 0 ||
			!strings.Contains(asked.Reason, "нужно одобрение владельца (human.pr = true, политика policy-b)") ||
			len(noticesOf(t, f)) != 1 || noticesOf(t, f)[0].Kind != PRKind {
			t.Fatalf("Merge() после PASS = %+v, запросы %+v, обращения %+v; want ожидание одобрения владельца по human.pr "+
				"из политики ТП B и без запроса мержа", asked, f.gh.merges, noticesOf(t, f))
		}
	})
}
