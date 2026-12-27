package notice

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The commit the notice of the fixture is opened on, the commit after it, the version of the
// policy, the version of the defaults of the installation and the fold of the effective flags.
const (
	headB         = "bbbb000000000000000000000000000000000000"
	headC         = "cccc000000000000000000000000000000000000"
	policyFirst   = "policy-1"
	defaultsFirst = "defaults-1"
	flagsFirst    = "flags-1"
	flagsNext     = "flags-2"
)

// owner, admin and stranger are the accounts of the discussion: the owner of the project, its
// administrator and an account that decides nothing.
const (
	owner    = "MinistrBob"
	admin    = "ops-admin"
	stranger = "stranger"
)

// theOwner is the policy of the project as the notice needs it: the owner and one administrator
// decide.
var theOwner = policy.Policy{Owner: owner, Admins: []string{admin}}

// talk is the discussion of GitHub as the tests write it: the comments it answers, the error of
// the reading and how many times it was read.
type talk struct {
	comments []github.Comment
	err      error
	reads    int
}

func (t *talk) Comments(context.Context, string, int) ([]github.Comment, error) {
	t.reads++
	return t.comments, t.err
}

// said is one comment of the discussion: the account, the body and the minute of the answer.
// The comments are identified by their minute.
func said(login, body string, minute int) github.Comment {
	at := time.Date(2026, 12, 16, 18, minute, 0, 0, time.UTC)
	return github.Comment{ID: "IC_" + strconv.Itoa(minute), Author: login, Body: body, CreatedAt: at,
		URL: "https://github.com/example/tp/pull/8#issuecomment-" + strconv.Itoa(minute)}
}

// line is the line of the answer to the notice, with the action and the version.
func line(notice int64, action, version string) string {
	return "kilo-man decision: " + strconv.FormatInt(notice, 10) + " " + action + " " + version
}

// waiting reserves a task and stores the wait for the decision of its merge, as the dispatcher
// does, and returns the open notice with the store. The notice is the first of its database.
func waiting(t *testing.T) (store.Notice, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "km.sqlite"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_12", Number: 12, Title: "Задача в ожидании",
		Body: "Тело", URL: "https://github.com/example/tp/issues/12"}, 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	notice, created, err := st.WaitForDecision(ctx, store.Notice{RepoID: "R_kgDOB", AttemptID: reserved.Attempt.ID,
		Kind: "pr", Object: "PR #8", Version: headB, Reason: "допуск к мержу ждёт решения владельца",
		Question: "Выполнить мерж PR #8?", Options: []store.Option{{Action: ActionApprove, Title: "Выполнить мерж"},
			{Action: ActionReject, Title: "Вернуть на доработку"}}, Number: 8,
		Discussion: "https://github.com/example/tp/pull/8", PolicyVersion: policyFirst, DefaultsVersion: defaultsFirst,
		FlagsVersion: flagsFirst})
	if err != nil || !created || notice.ID != 1 {
		t.Fatalf("WaitForDecision() = %+v, %t, %v; want первое сохранённое открытое обращение", notice, created, err)
	}
	return notice, st
}

// standingOn is the object as it stands on the commit: the label of the wait is on the issue.
func standingOn(version string) Standing {
	return Standing{Version: version, Labels: []string{store.LabelNeedsHuman}}
}

// decidedBy stores the valid approval of the account on the notice and returns its record.
func decidedBy(t *testing.T, st *store.Store, notice store.Notice, login string) store.Decision {
	t.Helper()
	got, err := Answer(context.Background(), st, &talk{comments: []github.Comment{
		said(login, line(notice.ID, ActionApprove, headB), 1)}}, notice.ID, "example/tp", theOwner, standingOn(headB))
	if err != nil || got.Decision.NoticeID != notice.ID {
		t.Fatalf("Answer() = %+v, %v; want решение по обращению %d", got, err, notice.ID)
	}
	return got.Decision
}

// assertNoDecision fails when the notice took a decision: it stays open and nothing allows an
// action.
func assertNoDecision(t *testing.T, st *store.Store, notice store.Notice) {
	t.Helper()
	ctx := context.Background()
	if after, err := st.Notice(ctx, notice.ID); err != nil || after.State != store.NoticeOpen {
		t.Errorf("Notice() = %+v, %v; want открытое обращение: задача не запускается", after, err)
	}
	if _, err := st.Decision(ctx, notice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Decision() error = %v; want %v: решения нет", err, store.ErrNotFound)
	}
}

// TestParseReadsTheLineOfTheAnswer covers the line of the answer: the words may be separated by
// any spaces and the line may stand among other text, while a quoted line, another spelling,
// another count of words, an identifier that is not a number and a second line of an answer
// are no answer.
func TestParseReadsTheLineOfTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       Reply
		wantErr    error
	}{
		{name: "the line alone", body: "kilo-man decision: 7 approve " + headB,
			want: Reply{Notice: 7, Action: ActionApprove, Version: headB}},
		{name: "among other text", body: "Смотрел diff.\n\nkilo-man decision: 7 approve " + headB + "\n\nКоммит проверил.",
			want: Reply{Notice: 7, Action: ActionApprove, Version: headB}},
		{name: "with the spaces of the keyboard", body: "kilo-man\u00a0decision:\u2003 7  approve\t" + headB + "\r\n",
			want: Reply{Notice: 7, Action: ActionApprove, Version: headB}},
		{name: "reject", body: "kilo-man decision: 7 reject " + headB,
			want: Reply{Notice: 7, Action: ActionReject, Version: headB}},
		{name: "a common comment", body: "Согласен, мержите.", wantErr: ErrNotAnAnswer},
		{name: "another spelling", body: "Kilo-man decision: 7 approve " + headB, wantErr: ErrNotAnAnswer},
		{name: "without the colon", body: "kilo-man decision 7 approve " + headB, wantErr: ErrNotAnAnswer},
		{name: "a quoted line", body: "> kilo-man decision: 7 approve " + headB, wantErr: ErrNotAnAnswer},
		{name: "the marker in the middle of a line", body: "ответ: kilo-man decision: 7 approve " + headB,
			wantErr: ErrNotAnAnswer},
		{name: "no version", body: "kilo-man decision: 7 approve", wantErr: ErrAmbiguous},
		{name: "a word too many", body: "kilo-man decision: 7 approve " + headB + " please", wantErr: ErrAmbiguous},
		{name: "an identifier that is not a number", body: "kilo-man decision: #7 approve " + headB, wantErr: ErrAmbiguous},
		{name: "the zero identifier", body: "kilo-man decision: 0 approve " + headB, wantErr: ErrAmbiguous},
		{name: "two lines of an answer",
			body: "kilo-man decision: 7 approve " + headB + "\nkilo-man decision: 7 reject " + headB, wantErr: ErrAmbiguous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.body)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Parse(%q) error = %v; want %v", tc.body, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("Parse(%q) = %+v; want %+v", tc.body, got, tc.want)
			}
		})
	}
}

// TestAnswerTakesTheValidDecisionOfTheOwner covers the valid decision: the owner and the
// administrator of the project answer the open notice by its identifier, with an action it
// offers and its version. The wait is over — the notice is closed —, and the record names the
// project, the kind of the decision, the object and its version, the author, the link to the
// comment and the version of the policy. The refusal is an answer too.
func TestAnswerTakesTheValidDecisionOfTheOwner(t *testing.T) {
	for _, login := range []string{owner, admin} {
		t.Run(login, func(t *testing.T) {
			notice, st := waiting(t)
			comment := said(login, line(notice.ID, ActionApprove, headB), 1)
			discussion := &talk{comments: []github.Comment{comment}}
			got, err := Answer(context.Background(), st, discussion, notice.ID, "example/tp", theOwner, standingOn(headB))
			if err != nil || got.Cause != "" || got.Decision.ID < 1 || got.Decision.NoticeID != notice.ID ||
				got.Decision.RepoID != "R_kgDOB" || got.Decision.Kind != "pr" || got.Decision.Object != "PR #8" ||
				got.Decision.Version != headB || got.Decision.Action != ActionApprove || got.Decision.Author != login ||
				got.Decision.CommentID != comment.ID || got.Decision.CommentURL != comment.URL ||
				got.Decision.PolicyVersion != policyFirst || got.Decision.DefaultsVersion != defaultsFirst ||
				got.Decision.FlagsVersion != flagsFirst || !got.Decision.CreatedAt.Equal(comment.CreatedAt) ||
				!got.Decision.RevokedAt.IsZero() {
				t.Fatalf("Answer() = %+v, %v; want решение с автором, ссылкой и тремя версиями", got, err)
			}
			if closed, err := st.Notice(context.Background(), notice.ID); err != nil ||
				closed.State != store.NoticeResolved {
				t.Errorf("Notice() после ответа = %+v, %v; want решённое обращение: ожидание снято", closed, err)
			}
			if discussion.reads != 1 {
				t.Errorf("обсуждение прочитано %d раз; want 1", discussion.reads)
			}
		})
	}

	notice, st := waiting(t)
	comment := said(owner, line(notice.ID, ActionReject, headB), 2)
	got, err := Answer(context.Background(), st, &talk{comments: []github.Comment{comment}}, notice.ID, "example/tp",
		theOwner, standingOn(headB))
	if err != nil || got.Decision.Action != ActionReject || got.Decision.Author != owner ||
		got.Decision.Version != headB || !got.Decision.CreatedAt.Equal(comment.CreatedAt) {
		t.Errorf("Answer() отказа = %+v, %v; want записанный отказ владельца", got, err)
	}
	if closed, _ := st.Notice(context.Background(), notice.ID); closed.State != store.NoticeResolved {
		t.Errorf("Notice() после отказа = %+v; want решённое обращение", closed)
	}
}

// TestAnswerReadsTheValidAnswerThoughTheLabelIsTakenOff covers the label of the wait taken off
// the issue: it keeps the answer of the owner from being taken no more than the label on does —
// the wait is over and the decision is stored. Taken off without a valid answer it starts
// nothing: the notice stays open, and the cause names the label.
func TestAnswerReadsTheValidAnswerThoughTheLabelIsTakenOff(t *testing.T) {
	ctx := context.Background()
	takenOff := Standing{Version: headB, Labels: []string{}}
	for _, login := range []string{owner, admin} {
		t.Run(login, func(t *testing.T) {
			notice, st := waiting(t)
			comment := said(login, line(notice.ID, ActionApprove, headB), 1)
			discussion := &talk{comments: []github.Comment{comment}}
			got, err := Answer(ctx, st, discussion, notice.ID, "example/tp", theOwner, takenOff)
			if err != nil || got.Cause != "" || got.Decision.NoticeID != notice.ID || got.Decision.Action != ActionApprove ||
				got.Decision.Author != login || got.Decision.Version != headB || got.Decision.PolicyVersion != policyFirst {
				t.Fatalf("Answer() = %+v, %v; want решение %q, записанное как при стоящей метке", got, err, login)
			}
			if closed, _ := st.Notice(ctx, notice.ID); closed.State != store.NoticeResolved {
				t.Errorf("Notice() после ответа без метки = %+v; want решённое обращение: ожидание снято", closed)
			}
		})
	}

	notice, st := waiting(t)
	got, err := Answer(ctx, st, &talk{}, notice.ID, "example/tp", theOwner, takenOff)
	if err != nil || got.Decision != (store.Decision{}) || !strings.Contains(got.Cause,
		"метка "+store.LabelNeedsHuman+" снята с issue") {
		t.Errorf("Answer() без метки и без ответа = %+v, %v; want без решения и с причиной о снятой метке", got, err)
	}
	assertNoDecision(t, st, notice)
	strangerAnswer := &talk{comments: []github.Comment{said(stranger, line(notice.ID, ActionApprove, headB), 1)}}
	got, err = Answer(ctx, st, strangerAnswer, notice.ID, "example/tp", theOwner, takenOff)
	if err != nil || got.Decision != (store.Decision{}) || !strings.Contains(got.Cause, `автор "stranger"`) ||
		!strings.Contains(got.Cause, "метка "+store.LabelNeedsHuman+" снята с issue") {
		t.Errorf("Answer() без метки и с чужим ответом = %+v, %v; want без решения и с обеими причинами", got, err)
	}
	assertNoDecision(t, st, notice)
}

// TestAnswerAfterTheQuestionWasReplacedRefusesTheFormerIdentifier covers the question replaced
// for the same version: the former notice is superseded, and the answer of the owner by its
// identifier — written for the question he read — decides nothing for the new notice. The
// answer by the identifier of the new notice decides.
func TestAnswerAfterTheQuestionWasReplacedRefusesTheFormerIdentifier(t *testing.T) {
	notice, st := waiting(t)
	ctx := context.Background()
	replaced := notice
	replaced.ID, replaced.State, replaced.Question = 0, "", "Мерж PR #8 после сверки с новой базой?"
	second, created, err := st.WaitForDecision(ctx, replaced)
	if err != nil || !created || second.ID == notice.ID || second.Version != headB {
		t.Fatalf("WaitForDecision() с иным вопросом = %+v, %t, %v; want новое обращение той же версии", second, created, err)
	}
	if former, _ := st.Notice(ctx, notice.ID); former.State != store.NoticeSuperseded {
		t.Fatalf("Notice() прежнего обращения = %+v; want заменённое обращение", former)
	}
	formerAnswer := &talk{comments: []github.Comment{said(owner, line(notice.ID, ActionApprove, headB), 1)}}
	got, err := Answer(ctx, st, formerAnswer, second.ID, "example/tp", theOwner, standingOn(headB))
	if err != nil || got.Decision != (store.Decision{}) || !strings.Contains(got.Cause, "идентификатор устарел") {
		t.Errorf("Answer() по идентификатору заменённого обращения = %+v, %v; want без решения и с причиной", got, err)
	}
	assertNoDecision(t, st, second)

	// Ответ по идентификатору нового обращения — вопрос которого владелец читал — решает его.
	both := &talk{comments: []github.Comment{formerAnswer.comments[0],
		said(owner, line(second.ID, ActionApprove, headB), 2)}}
	got, err = Answer(ctx, st, both, second.ID, "example/tp", theOwner, standingOn(headB))
	if err != nil || got.Cause != "" || got.Decision.NoticeID != second.ID || got.Decision.Action != ActionApprove {
		t.Errorf("Answer() по идентификатору нового обращения = %+v, %v; want решение по новому обращению", got, err)
	}
	if _, err := st.Decision(ctx, notice.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Decision() заменённого обращения error = %v; want %v: его вопрос никто не решил", err, store.ErrNotFound)
	}
}

// TestAnswerRefusesWhatIsNotAValidDecision covers what does not start the task: a common
// comment, an answer of another account, an answer to another — outdated — identifier, an
// action the notice does not offer, another version, a line that cannot be read, the label taken
// off the issue without an answer and the object that changed. The notice stays open and no
// decision is stored; the cause names what was refused. The label taken off keeps the
// discussion being read; on a changed object it is not read at all.
func TestAnswerRefusesWhatIsNotAValidDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		comments []github.Comment
		standing Standing
		want     string
		reads    int
	}{
		{name: "a common comment", comments: []github.Comment{said(owner, "Согласен, мержите.", 1)},
			standing: standingOn(headB), want: "нет ответа на обращение 1", reads: 1},
		{name: "another account", comments: []github.Comment{said(stranger, line(1, ActionApprove, headB), 1)},
			standing: standingOn(headB), want: `автор "stranger" не владелец и не администратор ТП`, reads: 1},
		{name: "the account that is gone", comments: []github.Comment{said("", line(1, ActionApprove, headB), 1)},
			standing: standingOn(headB), want: `автор "учётная запись удалена" не владелец и не администратор ТП`, reads: 1},
		{name: "an outdated identifier", comments: []github.Comment{said(owner, line(2, ActionApprove, headB), 1)},
			standing: standingOn(headB), want: "ответ на обращение 2, а открыто 1: идентификатор устарел", reads: 1},
		{name: "an action the notice does not offer",
			comments: []github.Comment{said(owner, line(1, "merge", headB), 1)}, standing: standingOn(headB),
			want: `действие "merge" не из возможных решений обращения`, reads: 1},
		{name: "another version", comments: []github.Comment{said(owner, line(1, ActionApprove, headC), 1)},
			standing: standingOn(headB), want: "названа версия " + headC + ", а обращение открыто на " + headB, reads: 1},
		{name: "a line that cannot be read", comments: []github.Comment{said(owner, "kilo-man decision: approve "+headB, 1)},
			standing: standingOn(headB), want: "строка ответа не разбирается", reads: 1},
		{name: "the label taken off the issue without an answer", standing: Standing{Version: headB, Labels: []string{}},
			want: "метка " + store.LabelNeedsHuman + " снята с issue: снятие метки ответом не является", reads: 1},
		{name: "the object changed", standing: standingOn(headC),
			want: "объект изменился с момента обращения 1: было " + headB + ", стало " + headC, reads: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice, st := waiting(t)
			discussion := &talk{comments: tc.comments}
			got, err := Answer(context.Background(), st, discussion, notice.ID, "example/tp", theOwner, tc.standing)
			if err != nil || got.Decision != (store.Decision{}) || !strings.Contains(got.Cause, tc.want) {
				t.Fatalf("Answer() = %+v, %v; want без решения и с причиной %q", got, err, tc.want)
			}
			assertNoDecision(t, st, notice)
			if discussion.reads != tc.reads {
				t.Errorf("обсуждение прочитано %d раз; want %d", discussion.reads, tc.reads)
			}
		})
	}
}

// TestAnswerTakesTheFirstValidAnswerAndIgnoresTheRepeatedOne covers the repeated answer: of
// several answers in the discussion the first valid one decides, and the ones after it change
// nothing. A repeated read for the notice that was decided is store.ErrNoticeClosed and stores no
// second decision. After the object got another version, the answer by the former identifier
// decides nothing for the new notice.
func TestAnswerTakesTheFirstValidAnswerAndIgnoresTheRepeatedOne(t *testing.T) {
	notice, st := waiting(t)
	comments := []github.Comment{
		said(stranger, line(1, ActionApprove, headB), 1),
		said(owner, line(1, ActionApprove, headB), 2),
		said(owner, line(1, ActionReject, headB), 3),
		said(admin, line(1, ActionApprove, headB), 4),
	}
	discussion := &talk{comments: comments}
	ctx := context.Background()
	got, err := Answer(ctx, st, discussion, notice.ID, "example/tp", theOwner, standingOn(headB))
	if err != nil || got.Cause != "" || got.Decision.Action != ActionApprove || got.Decision.Author != owner ||
		!got.Decision.CreatedAt.Equal(comments[1].CreatedAt) {
		t.Fatalf("Answer() = %+v, %v; want первый действительный ответ — владельца на второй минуте", got, err)
	}
	again, err := Answer(ctx, st, discussion, notice.ID, "example/tp", theOwner, standingOn(headB))
	if !errors.Is(err, store.ErrNoticeClosed) || again != (Result{}) {
		t.Errorf("повторный Answer() = %+v, %v; want пустой результат и %v", again, err, store.ErrNoticeClosed)
	}
	if stored, err := st.Decision(ctx, notice.ID); err != nil || stored != got.Decision {
		t.Errorf("Decision() = %+v, %v; want одно решение %+v", stored, err, got.Decision)
	}

	// Ответ по устаревшему идентификатору не решает новое обращение новой версии объекта.
	next := notice
	next.Version, next.Reason, next.Question, next.State = headC, "HEAD PR сменился", "Мерж на новом HEAD?", ""
	next.ID = 0
	stored, created, err := st.WaitForDecision(ctx, next)
	if err != nil || !created || stored.ID == notice.ID || stored.ID != 2 {
		t.Fatalf("WaitForDecision() новой версии = %+v, %t, %v; want новое открытое обращение 2", stored, created, err)
	}
	stale := &talk{comments: []github.Comment{said(owner, line(1, ActionApprove, headC), 5)}}
	got, err = Answer(ctx, st, stale, stored.ID, "example/tp", theOwner, standingOn(headC))
	if err != nil || got.Decision != (store.Decision{}) || !strings.Contains(got.Cause, "идентификатор устарел") {
		t.Errorf("Answer() по устаревшему идентификатору = %+v, %v; want без решения и с причиной", got, err)
	}
	assertNoDecision(t, st, stored)
	if former, _ := st.Notice(ctx, notice.ID); former.State != store.NoticeResolved {
		t.Errorf("Notice() прежнего обращения = %+v; want решённое: его решение не отменяется ответом по его ID",
			former)
	}
}

// TestAnswerReportsTheDiscussionThatCannotBeRead covers a discussion GitHub did not answer: the
// error comes back, and the notice stays open without a decision.
func TestAnswerReportsTheDiscussionThatCannotBeRead(t *testing.T) {
	notice, st := waiting(t)
	unreadable := errors.New("GitHub недоступен")
	_, err := Answer(context.Background(), st, &talk{err: unreadable}, notice.ID, "example/tp", theOwner, standingOn(headB))
	if !errors.Is(err, unreadable) || !strings.Contains(err.Error(), "обсуждение example/tp#8") {
		t.Errorf("Answer() при недоступном обсуждении error = %v; want %v с обсуждением", err, unreadable)
	}
	assertNoDecision(t, st, notice)
}

// TestAnswerRefusesWhatIsNotIdentified covers the input that names nothing: the notice that is
// not there and the object without a version.
func TestAnswerRefusesWhatIsNotIdentified(t *testing.T) {
	notice, st := waiting(t)
	ctx := context.Background()
	if _, err := Answer(ctx, st, &talk{}, 999, "example/tp", theOwner, standingOn(headB)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Answer(999) error = %v; want %v", err, store.ErrNotFound)
	}
	if _, err := Answer(ctx, st, &talk{}, notice.ID, "example/tp", theOwner, Standing{}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Answer() без версии объекта error = %v; want %v", err, store.ErrInvalid)
	}
	assertNoDecision(t, st, notice)
}

// TestAnswerRefusesTheCommentOfACallOfARole covers the exclusion of the comments of the calls of
// the roles: the roles work under the account of the owner of the project, so a line of an
// answer written while a call ran — or after a call whose stop nobody confirmed — decides
// nothing, whatever the body says and whoever is named its author. The notice stays open and the
// cause names the comment and the call. Outside every call, with a minute for the clocks, the
// same line of the same account decides; without the spans every comment is read as before.
func TestAnswerRefusesTheCommentOfACallOfARole(t *testing.T) {
	const minute = time.Minute
	from := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC)
	to := from.Add(20 * minute)
	stopped := Span{ID: 5, Role: "developer", From: from, To: to}
	unknown := Span{ID: 6, Role: "reviewer", From: to, To: time.Time{}}
	for _, tc := range []struct {
		name  string
		spans []Span
		at    time.Time
		want  string
	}{
		{name: "during the stopped call", spans: []Span{stopped}, at: from.Add(5 * minute), want: "вызова 5 роли developer"},
		{name: "in the second of the start", spans: []Span{stopped}, at: from, want: "вызова 5 роли developer"},
		{name: "in the second of the end", spans: []Span{stopped}, at: to, want: "вызова 5 роли developer"},
		{name: "a minute before the start", spans: []Span{stopped}, at: from.Add(-minute), want: "вызова 5 роли developer"},
		{name: "a minute after the end", spans: []Span{stopped}, at: to.Add(minute), want: "вызова 5 роли developer"},
		{name: "after the call of the unknown stop", spans: []Span{unknown}, at: to.Add(3 * time.Hour),
			want: "вызова 6 роли reviewer"},
		{name: "two minutes before the start", spans: []Span{stopped}, at: from.Add(-2 * minute)},
		{name: "two minutes after the end", spans: []Span{stopped}, at: to.Add(2 * minute)},
		{name: "no spans", spans: nil, at: from.Add(5 * minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice, st := waiting(t)
			comment := said(owner, line(notice.ID, ActionApprove, headB), 1)
			comment.CreatedAt = tc.at
			discussion := &talk{comments: []github.Comment{comment}}
			got, err := Answer(context.Background(), st, discussion, notice.ID, "example/tp", theOwner,
				Standing{Version: headB, Labels: []string{store.LabelNeedsHuman}, Calls: tc.spans})
			if err != nil {
				t.Fatalf("Answer() error = %v", err)
			}
			if tc.want == "" {
				if got.Cause != "" || got.Decision.Action != ActionApprove || got.Decision.Author != owner ||
					!got.Decision.CreatedAt.Equal(tc.at) {
					t.Fatalf("Answer() вне вызовов = %+v; want решение владельца", got)
				}
				return
			}
			if got.Decision != (store.Decision{}) || !got.Refused || !strings.Contains(got.Cause, tc.want) ||
				!strings.Contains(got.Cause, comment.URL) || !strings.Contains(got.Cause, "ответом владельца не является") ||
				!strings.Contains(got.Cause, "повторите ответ, когда ни одна роль КМ не работает") {
				t.Fatalf("Answer() во время вызова = %+v; want без решения, с отказом и с причиной о %s", got, tc.want)
			}
			assertNoDecision(t, st, notice)
		})
	}

	// Комментарий роли с той же строкой, что пишет владелец, не отличается телом: отличие — во
	// времени вызова. Ответ владельца после вызова решает, хотя строка та же.
	notice, st := waiting(t)
	during := said(owner, line(notice.ID, ActionApprove, headB), 1)
	during.CreatedAt = from.Add(5 * minute)
	after := said(owner, line(notice.ID, ActionApprove, headB), 2)
	after.CreatedAt = to.Add(3 * time.Hour)
	got, err := Answer(context.Background(), st, &talk{comments: []github.Comment{during, after}}, notice.ID,
		"example/tp", theOwner, Standing{Version: headB, Calls: []Span{stopped}})
	if err != nil || got.Decision.Action != ActionApprove || !got.Decision.CreatedAt.Equal(after.CreatedAt) ||
		strings.Contains(got.Cause, "вызова") {
		t.Errorf("Answer() после вызова = %+v, %v; want решение по комментарию после вызова", got, err)
	}
}

// TestSpansLeaveTheCallThatIsNotStoppedOpen covers the spans of the calls of the store: a
// stopped call ends when it stopped, and a call that runs or whose stop is unknown goes on
// without an end.
func TestSpansLeaveTheCallThatIsNotStoppedOpen(t *testing.T) {
	from := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC)
	spans := Spans([]store.Call{
		{ID: 1, Role: "developer", State: store.CallStopped, StartedAt: from, FinishedAt: from.Add(time.Minute)},
		{ID: 2, Role: "reviewer", State: store.CallActive, StartedAt: from, FinishedAt: from.Add(time.Minute)},
		{ID: 3, Role: "reviewer", State: store.CallUnknown, StartedAt: from, FinishedAt: from.Add(time.Minute)},
	})
	if len(spans) != 3 || spans[0].To != from.Add(time.Minute) || !spans[1].To.IsZero() || !spans[2].To.IsZero() ||
		spans[2].ID != 3 || spans[2].Role != "reviewer" || !spans[2].From.Equal(from) {
		t.Errorf("Spans() = %+v; want остановленный вызов со концом и два открытых", spans)
	}
	if len(Spans(nil)) != 0 {
		t.Errorf("Spans(nil) = %+v; want пустой список", Spans(nil))
	}
}

// TestResultNamesTheRefusedAnswer covers the difference the panel makes: a discussion without a
// line of an answer is no refusal — nothing is to be explained —, while a comment with a line
// that decides nothing, or the label of the wait taken off, is a refusal with its cause.
func TestResultNamesTheRefusedAnswer(t *testing.T) {
	notice, st := waiting(t)
	ctx := context.Background()
	silent := &talk{comments: []github.Comment{said(owner, "Смотрю diff.", 1)}}
	if got, err := Answer(ctx, st, silent, notice.ID, "example/tp", theOwner, standingOn(headB)); err != nil ||
		got.Refused || !strings.Contains(got.Cause, "нет ответа на обращение 1") {
		t.Fatalf("Answer() без строки ответа = %+v, %v; want без отказа: ответа ещё нет", got, err)
	}
	refused := &talk{comments: []github.Comment{said(stranger, line(notice.ID, ActionApprove, headB), 2)}}
	if got, err := Answer(ctx, st, refused, notice.ID, "example/tp", theOwner, standingOn(headB)); err != nil ||
		!got.Refused || !strings.Contains(got.Cause, "не владелец и не администратор ТП") {
		t.Fatalf("Answer() с чужим ответом = %+v, %v; want отказ с причиной", got, err)
	}
	if got, err := Answer(ctx, st, silent, notice.ID, "example/tp", theOwner,
		Standing{Version: headB, Labels: []string{}}); err != nil || !got.Refused ||
		!strings.Contains(got.Cause, "снятие метки ответом не является") {
		t.Fatalf("Answer() со снятой меткой = %+v, %v; want отказ с причиной о метке", got, err)
	}
}

// TestRecheckTakesBackTheDecisionOfAnotherVersion covers the check before the action: the
// decision stands while the object, the policy and the flags are as they were; the object that
// got another version — the candidate changed — or the policy that got another one takes the
// decision back with the cause, and a decision taken back allows nothing any more.
func TestRecheckTakesBackTheDecisionOfAnotherVersion(t *testing.T) {
	ctx := context.Background()
	notice, st := waiting(t)
	decision := decidedBy(t, st, notice, owner)
	if stands, err := Recheck(ctx, st, decision, policyFirst, headB, flagsFirst); err != nil || !stands {
		t.Errorf("Recheck() без изменений = %t, %v; want решение стоит", stands, err)
	}
	if after, _ := st.Decision(ctx, notice.ID); !after.RevokedAt.IsZero() {
		t.Errorf("Decision() после сверки без изменений = %+v; want решение не отменено", after)
	}
	if stands, err := Recheck(ctx, st, decision, policyFirst, headC, flagsFirst); err != nil || stands {
		t.Errorf("Recheck() с иным объектом = %t, %v; want решение отменено: изменение кандидата отменяет одобрение",
			stands, err)
	}
	revoked, err := st.Decision(ctx, notice.ID)
	if err != nil || revoked.RevokedAt.IsZero() || revoked.RevokedBecause != "объект изменился: решение принято на "+headB+
		", сейчас "+headC {
		t.Errorf("Decision() после сверки с иным объектом = %+v, %v; want отменённое решение с причиной", revoked, err)
	}
	if stands, err := Recheck(ctx, st, decision, policyFirst, headB, flagsFirst); err != nil || stands {
		t.Errorf("Recheck() отменённого решения = %t, %v; want false: отменённое решение ничего не разрешает", stands, err)
	}

	second, other := waiting(t)
	decision = decidedBy(t, other, second, admin)
	if stands, err := Recheck(ctx, other, decision, "policy-2", headB, flagsFirst); err != nil || stands {
		t.Errorf("Recheck() с иной политикой = %t, %v; want решение отменено", stands, err)
	}
	if revoked, _ := other.Decision(ctx, second.ID); revoked.RevokedBecause != "политика изменилась: решение принято по версии "+
		policyFirst+", сейчас policy-2" {
		t.Errorf("Decision() после сверки с иной политикой = %+v; want причина об изменении политики", revoked)
	}
	if stands, err := Recheck(ctx, other, decision, "policy-2", headB, flagsFirst); err != nil || stands {
		t.Errorf("повторный Recheck() по прежней копии записи = %t, %v; want false: отменённое решение не разрешает действия",
			stands, err)
	}
}

// TestRecheckTakesBackTheDecisionOfOtherFlags covers change 003, section 7.5, for the effective
// flags of the project: the decision that was taken under another fold of human.* and agent.* is
// taken back before it acts with the cause naming both folds, while the object and the policy
// stand; a decision taken back allows nothing any more. The version of the defaults decides
// nothing by itself — the check takes no version of the defaults, only the fold of the values
// that act. A decision of the former version of the program carries no fold and is not checked
// by the flags: it stands under any fold, so the waiting decisions are not taken back at the
// first check after the update.
func TestRecheckTakesBackTheDecisionOfOtherFlags(t *testing.T) {
	ctx := context.Background()
	notice, st := waiting(t)
	decision := decidedBy(t, st, notice, owner)
	if decision.FlagsVersion != flagsFirst || decision.DefaultsVersion != defaultsFirst {
		t.Fatalf("Decision() = %+v; want свёртка %s и версия умолчаний %s, скопированные из обращения", decision,
			flagsFirst, defaultsFirst)
	}
	if stands, err := Recheck(ctx, st, decision, policyFirst, headB, flagsNext); err != nil || stands {
		t.Errorf("Recheck() с иной свёрткой = %t, %v; want решение отменено: действующие флаги изменились", stands, err)
	}
	revoked, err := st.Decision(ctx, notice.ID)
	if want := "действующие флаги изменились: решение принято при свёртке " + flagsFirst + ", сейчас " + flagsNext; err != nil ||
		revoked.RevokedAt.IsZero() || revoked.RevokedBecause != want {
		t.Errorf("Decision() после сверки с иной свёрткой = %+v, %v; want отменённое решение с причиной %q", revoked, err, want)
	}
	if stands, err := Recheck(ctx, st, decision, policyFirst, headB, flagsNext); err != nil || stands {
		t.Errorf("повторный Recheck() отменённого решения = %t, %v; want false", stands, err)
	}

	// Решение прежней версии программы — без свёртки: по флагам не сверяется и не снимается.
	// Запись, какую оставляет прежняя программа: без версии умолчаний и без свёртки.
	legacy, former := waiting(t)
	legacy.ID, legacy.State, legacy.DefaultsVersion, legacy.FlagsVersion = 0, "", "", ""
	if legacy, _, err = former.WaitForDecision(ctx, legacy); err != nil {
		t.Fatalf("WaitForDecision() записи прежней программы error = %v", err)
	}
	decision = decidedBy(t, former, legacy, owner)
	if decision.FlagsVersion != "" || decision.DefaultsVersion != "" {
		t.Fatalf("Decision() прежней программы = %+v; want без свёртки и без версии умолчаний", decision)
	}
	if stands, err := Recheck(ctx, former, decision, policyFirst, headB, flagsNext); err != nil || !stands {
		t.Errorf("Recheck() решения без свёртки = %t, %v; want решение стоит: по флагам не сверяется", stands, err)
	}
	if after, _ := former.Decision(ctx, legacy.ID); !after.RevokedAt.IsZero() {
		t.Errorf("Decision() после сверки без свёртки = %+v; want решение не отменено", after)
	}
	// По объекту и политике решение прежней программы сверяется, как прежде.
	if stands, err := Recheck(ctx, former, decision, policyFirst, headC, flagsNext); err != nil || stands {
		t.Errorf("Recheck() решения без свёртки с иным объектом = %t, %v; want решение отменено", stands, err)
	}
}

// TestRecheckOfTheDecisionThatIsNotThere covers the identifier of a decision that was never stored.
func TestRecheckOfTheDecisionThatIsNotThere(t *testing.T) {
	_, st := waiting(t)
	_, err := Recheck(context.Background(), st, store.Decision{ID: 999, Version: headB, PolicyVersion: policyFirst},
		policyFirst, headC, flagsFirst)
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Recheck() без решения error = %v; want %v", err, store.ErrNotFound)
	}
}
