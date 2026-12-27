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
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// stepOfTask returns what the round did with the task.
func stepOfTask(t *testing.T, round RoundReport, task int64) TaskStep {
	t.Helper()
	if round.PollError != "" {
		t.Fatalf("опрос метки не выполнен: %s", round.PollError)
	}
	for _, step := range round.Steps {
		if step.Task == task {
			return step
		}
	}
	t.Fatalf("раунд = %+v; want шаг задачи %d", round, task)
	return TaskStep{}
}

// runningReview reserves another task of the project and leaves it in the reviewing with a call
// of the reviewer that goes on, as the review of another attempt runs on the stand while the
// first one waits for its repeat: the reservation holds one slot of the limit, and the step of
// that task only reports the role as still working. It returns the task and its running call.
func (s *serviceFixture) runningReview(t *testing.T, slots int) (store.Task, store.Call) {
	t.Helper()
	ctx := context.Background()
	other, err := s.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwDOther", Number: 12,
		Title: "Другая задача", Body: issueBody, URL: "https://github.com/example/tp/issues/12"}, slots)
	if err != nil {
		t.Fatalf("Reserve() другой задачи error = %v", err)
	}
	if _, err := s.st.SetStage(ctx, other.Attempt.ID, store.StageReviewing, "обязательный CI успешен", head(12), 0, ""); err != nil {
		t.Fatalf("SetStage(reviewing) другой задачи error = %v", err)
	}
	call, err := s.st.StartCall(ctx, other.Attempt.ID, runner.RoleReviewer, "mark-running")
	if err != nil {
		t.Fatalf("StartCall(reviewer) другой задачи error = %v", err)
	}
	s.roles.recheckErr = fmt.Errorf("попытка %d: %w", other.Attempt.ID, runner.ErrRoleRunning)
	return other.Task, call
}

// reviewedWithoutAVerdict leads the task of the fixture to the entry about a call of the reviewer
// that ended stopped without a verdict — as on the stand: «вердикт reviewer не подтверждён: в PR
// #7 нет комментария вердикта …; повторов ревью потрачено 1 из 3» —, with the service under the
// limit of slots given. It returns the fixture and the attempt of the task.
func reviewedWithoutAVerdict(t *testing.T, slots int) (*serviceFixture, store.Attempt) {
	t.Helper()
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	s.cfg.Slots = slots
	s.svc = s.serveWith(s.gh, s.roles)
	attempt := s.attempt
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s после первой выдачи", got, store.StageWaitingPRCI, headA)
	}
	first := stepOf(t, s.round())
	if first.Stage != store.StageReviewing || first.SHA != headA ||
		!strings.HasPrefix(first.Reason, unconfirmedReview+"в PR #7 нет комментария вердикта") ||
		!strings.HasSuffix(first.Reason, fmt.Sprintf("повторов ревью потрачено 1 из %d", DefaultReworks)) {
		t.Fatalf("шаг = %+v; want %s на %s с записью о вызове reviewer без вердикта", first, store.StageReviewing, headA)
	}
	if roles := f.rolesOfCommands(); len(roles) != 2 || roles[1] != runner.RoleReviewer ||
		f.roles.calls[1].State != store.CallStopped || len(f.gh.pull.Comments) != 0 {
		t.Fatalf("вызовы = %q %+v; want developer и остановленный reviewer, опубликовавший ничего",
			roles, f.roles.calls)
	}
	return s, attempt
}

// journalOf returns the journal of the attempt: the fixture of the service holds two tasks, so
// the journal is read by the attempt and not by the task the fixture adopted last.
func journalOf(t *testing.T, s *serviceFixture, attempt store.Attempt) []store.Event {
	t.Helper()
	entries, err := s.st.Events(context.Background(), attempt.ID)
	if err != nil {
		t.Fatalf("Events() error = %v", err)
	}
	return entries
}

func TestTheServiceRepeatsTheReviewAfterACallThatEndedWithoutAVerdict(t *testing.T) {
	issue := fmt.Sprintf("вызов reviewer, повтор ревью 2 из %d", DefaultReworks)

	t.Run("a free slot issues the repeat", func(t *testing.T) {
		// Служба запущена с --slots 3, одну строку слота держит другая задача: повтор выдан в
		// следующем раунде на том же HEAD, и в журнале — «вызов reviewer, повтор ревью N из M».
		s, attempt := reviewedWithoutAVerdict(t, 3)
		f := s.fixture
		other, running := s.runningReview(t, 3)
		ctx := context.Background()
		if taken, err := s.st.Slots(ctx); err != nil || len(taken) != 1 || taken[0].Number != 1 ||
			taken[0].AttemptID != running.AttemptID {
			t.Fatalf("Slots() = %+v, %v; want одна строка — слот 1 другой попытки, как на стенде", taken, err)
		}
		var during store.Attempt
		f.roles.afterCall = func(call store.Call) {
			f.roles.afterCall = nil
			saved, err := s.st.Attempt(ctx, attempt.ID)
			if err != nil {
				t.Errorf("Attempt() во время вызова error = %v", err)
				return
			}
			during = saved
		}

		round := s.round()
		if len(round.Steps) != 2 {
			t.Fatalf("раунд = %+v; want шаги двух задач", round)
		}
		got := stepOfTask(t, round, attempt.TaskID)
		if got.Error != "" || got.Stage != store.StageReviewing || got.SHA != headA ||
			!strings.HasSuffix(got.Reason, fmt.Sprintf("повторов ревью потрачено 2 из %d", DefaultReworks)) {
			t.Fatalf("шаг = %+v; want %s на %s со вторым потраченным повтором без ошибки шага",
				got, store.StageReviewing, headA)
		}
		if roles := f.rolesOfCommands(); len(roles) != 3 || roles[2] != runner.RoleReviewer ||
			!strings.Contains(f.roles.commands[2].Message, "HEAD: "+headA) ||
			!strings.Contains(f.roles.commands[1].Message, "HEAD: "+headA) {
			t.Fatalf("роли = %q; want второй reviewer на том же HEAD %s", roles, headA)
		}
		if during.Stage != store.StageReviewing || during.Reason != issue {
			t.Errorf("попытка во время повторного вызова = %+v; want %s с причиной %q", during, store.StageReviewing, issue)
		}
		entries := journalOf(t, s, attempt)
		if len(entries) != 5 || entries[3].Stage != store.StageReviewing || entries[3].Reason != issue ||
			entries[3].SHA != headA || entries[3].CallID != 0 || entries[3].Role != "" ||
			entries[4].CallID != f.roles.calls[2].ID || !strings.HasPrefix(entries[4].Reason, unconfirmedReview) {
			t.Errorf("журнал = %+v; want запись %q перед записью о втором вызове reviewer", entries, issue)
		}
		// Другая задача нового вызова не получила: её вызов идёт, и служба его не трогает.
		if step := stepOfTask(t, round, other.ID); step.Error != "" || step.Stage != store.StageReviewing ||
			step.Reason != RoleRunning {
			t.Errorf("шаг другой задачи = %+v; want %s с %q", step, store.StageReviewing, RoleRunning)
		}
		if rechecks := f.roles.rechecks; len(rechecks) != 1 || rechecks[0] != running.ID {
			t.Errorf("сверки = %v; want сверка одного работающего вызова %d другой задачи", rechecks, running.ID)
		}
	})

	t.Run("no free slot names the wait", func(t *testing.T) {
		// Слота нет: повтор не выдан, а причина попытки говорит о слоте — не о вердикте.
		s, attempt := reviewedWithoutAVerdict(t, 1)
		f := s.fixture
		s.runningReview(t, 1)

		got := stepOfTask(t, s.round(), attempt.TaskID)
		want := slotWait(1, DefaultReworks)
		if got.Error != "" || got.Stage != store.StageWaitingReview || got.SHA != headA || got.Reason != want {
			t.Fatalf("шаг = %+v; want %s на %s с причиной %q", got, store.StageWaitingReview, headA, want)
		}
		if strings.Contains(got.Reason, unconfirmedReview) || len(f.roles.commands) != 2 || len(f.gh.labels) != 0 {
			t.Errorf("шаг = %+v, команд %d, меток %v; want причина ожидания слота без выдачи и без метки",
				got, len(f.roles.commands), f.gh.labels)
		}
	})

	t.Run("a refusal of the executor names the cause", func(t *testing.T) {
		// Исполнитель отказал: раунд сообщает отказ, попытка остаётся в reviewing, и причина
		// попытки называет повтор и отказ. Когда исполнитель снова принимает вызовы, следующий
		// раунд выдаёт повтор.
		const failure = "исполнитель не ответил: соединение отклонено"
		s, attempt := reviewedWithoutAVerdict(t, 3)
		f := s.fixture
		s.runningReview(t, 3)
		f.roles.refuse = errors.New(failure)

		got := stepOfTask(t, s.round(), attempt.TaskID)
		if got.Error == "" || !strings.Contains(got.Error, failure) || got.Stage != "" || got.Held {
			t.Fatalf("шаг = %+v; want шаг с ошибкой исполнителя %q", got, failure)
		}
		want := issue + " не выдан: " + failure
		saved, err := s.st.Attempt(context.Background(), attempt.ID)
		if err != nil || saved.Stage != store.StageReviewing || saved.SHA != headA || saved.Reason != want {
			t.Fatalf("попытка после отказа = %+v, %v; want %s на %s с причиной %q", saved, err, store.StageReviewing, headA, want)
		}
		if len(f.roles.calls) != 2 || len(f.gh.labels) != 0 {
			t.Fatalf("вызовов %d, меток %v; want 2 вызова и ни одной метки: отказ не ведёт к человеку",
				len(f.roles.calls), f.gh.labels)
		}

		f.roles.refuse = nil
		got = stepOfTask(t, s.round(), attempt.TaskID)
		if got.Error != "" || got.Stage != store.StageReviewing || len(f.roles.calls) != 3 ||
			f.roles.calls[2].Role != runner.RoleReviewer ||
			!strings.Contains(f.roles.commands[len(f.roles.commands)-1].Message, "HEAD: "+headA) {
			t.Fatalf("шаг после восстановления = %+v, вызовы %+v; want повтор на %s", got, f.roles.calls, headA)
		}
		entries := journalOf(t, s, attempt)
		if len(entries) != 7 || entries[3].Reason != issue || entries[4].Reason != want || entries[5].Reason != issue ||
			entries[5].CallID != 0 || entries[6].CallID != f.roles.calls[2].ID ||
			!strings.HasPrefix(entries[6].Reason, unconfirmedReview) {
			t.Errorf("журнал = %+v; want выдача, отказ %q, снова запись %q и запись о вызове %d",
				entries, want, issue, f.roles.calls[2].ID)
		}
	})
}

// TestTheServiceMergesAfterTheSecondRoundFollowsUpOnAVerdictItDidNotStore covers two rounds
// of verdicts as they went on the stand of 27.12.2026 (PR #177): the FAIL of the first review
// comes out after its call and is not confirmed; the repeat follows up on both items of the
// first comment by the link to it, and the FAIL goes to the rework; the rework pushes a new
// HEAD, and the second round's PASS marks the same items FIXED by the same links. The service
// reads every item by the discussion of the pull request, not only by what it stored itself,
// and the attempt goes on to the merge.
func TestTheServiceMergesAfterTheSecondRoundFollowsUpOnAVerdictItDidNotStore(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, true)
	f := s.fixture
	ctx := context.Background()
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headA {
		t.Fatalf("шаг = %+v; want %s на %s после первой выдачи", got, store.StageWaitingPRCI, headA)
	}
	// Раунд 1: FAIL выходит на секунду позже конца вызова reviewer — не подтверждён.
	first := verdictBlock(Fail, headA, itemOne, itemTwo)
	f.publishComment(commentA, "IC_AAAA", reviewer, first, func(call store.Call) time.Time {
		return call.FinishedAt.Add(time.Second)
	})
	f.roles.nextOutput = reviewerOutput(first, commentA)
	if got := stepOf(t, s.round()); got.Stage != store.StageReviewing || !strings.HasPrefix(got.Reason, unconfirmedReview) {
		t.Fatalf("шаг = %+v; want %s с записью о неподтверждённом вердикте", got, store.StageReviewing)
	}
	// Раунд 2: повтор следует на оба пункта первого комментария — FAIL ведёт в доработку.
	next := verdictBlock(Fail, headA, commentA+", пункт 1"+stands, commentA+", пункт 2"+stands)
	f.publishComment(commentB, "IC_BBBB", reviewer, next, duringCall)
	f.roles.nextOutput = reviewerOutput(next, commentB)
	if got := stepOf(t, s.round()); got.Stage != store.StageRework || strings.Contains(got.Reason, "неоднозначные") {
		t.Fatalf("шаг = %+v; want %s по FAIL повторного ревью, а не неоднозначные пункты", got, store.StageRework)
	}
	// Доработка отправляет исправление; проверки нового HEAD проходят; PASS второго раунда
	// помечает оба пункта FIXED теми же ссылками — попытка идёт к мержу.
	f.pushDuringRework(headB)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || got.SHA != headB {
		t.Fatalf("шаг = %+v; want новый цикл на %s", got, headB)
	}
	pass := verdictBlock(Pass, headB, commentA+", пункт 1"+fixed, commentA+", пункт 2"+fixed)
	f.publishComment(commentC, "IC_CCCC", reviewer, pass, duringCall)
	f.roles.nextOutput = reviewerOutput(pass, commentC)
	got := stepOf(t, s.round())
	_, attempt := s.taskOf()
	if attempt.Stage != store.StageClosing && attempt.Stage != store.StageDone || attempt.MergeSHA != mergeM {
		t.Fatalf("попытка = %s %q на %s, шаг = %+v; want результат подтверждён после PASS, коммит мержа %s",
			attempt.Stage, attempt.Reason, attempt.SHA, got, mergeM)
	}
	want := []mergeAsk{{repo: repo, number: 7, head: headB, method: github.MergeCommit}}
	if !reflect.DeepEqual(f.gh.merges, want) {
		t.Errorf("запросы мержа = %+v; want %+v", f.gh.merges, want)
	}
	if roles := f.rolesOfCommands(); len(roles) != 5 || roles[0] != runner.RoleDeveloper ||
		roles[1] != runner.RoleReviewer || roles[2] != runner.RoleReviewer || roles[3] != runner.RoleDeveloper ||
		roles[4] != runner.RoleReviewer {
		t.Errorf("роли вызовов = %q; want developer, reviewer, reviewer, developer, reviewer — без лишних ревью", roles)
	}
	remarks, err := f.st.Remarks(ctx, attempt.ID)
	if err != nil || len(remarks) != 2 {
		t.Fatalf("Remarks() = %+v, %v; want две записи пунктов первого комментария", remarks, err)
	}
	for _, remark := range remarks {
		if remark.Key != commentA+"#1" && remark.Key != commentA+"#2" || remark.Status != Fixed || remark.SHA != headB {
			t.Errorf("запись = %+v; want пункт первого комментария FIXED на %s", remark, headB)
		}
	}
	if len(f.gh.labeled) != 0 {
		t.Errorf("меток %d; want ни одной: неоднозначных пунктов не было", len(f.gh.labeled))
	}
}
