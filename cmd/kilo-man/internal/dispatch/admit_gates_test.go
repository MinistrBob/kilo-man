package dispatch

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// TestAdmitJudgesTheGatesByThePolicyOfTheProject covers the part of the fourth criterion that
// lies in the admission: without a policy every change of the gates is the decision of the
// owner; with human.protected on it waits for a separate approval of the owner that stands for
// the commit and the version of the policy — an approval of another commit is taken back and
// allows nothing —; with the flag off the coordinator lets the listed changes through and
// refuses the others. A file outside the allowed paths is never a change of the gates.
func TestAdmitJudgesTheGatesByThePolicyOfTheProject(t *testing.T) {
	const waiting = gatesWaitApprove + "Makefile"
	const refused = gatesRefused + "Makefile"
	t.Run("human.protected on", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, false)
		f.gh.files = append(f.gh.files, "Makefile")
		f.reviewedOn(headB, commentB, fixedOnB)
		if got := f.admit(); got.Admitted || joined(got) != waiting || !reflect.DeepEqual(got.Gates, []string{"Makefile"}) ||
			got.Refused != nil || got.besideTheGates() {
			t.Errorf("Admit() без одобрения = %+v; want удержан по гейтам, ожидающим владельца, и ни по чему более", got)
		}
		// Одобрение другого коммита: отзывается при чтении и ничего не разрешает.
		other := f.approved(t, headA)
		if got := f.admit(); got.Admitted || joined(got) != waiting || !reflect.DeepEqual(got.Gates, []string{"Makefile"}) {
			t.Errorf("Admit() с одобрением другого коммита = %+v; want удержан по гейтам", got)
		}
		if decision, err := f.st.Decision(context.Background(), other.ID); err != nil || decision.RevokedAt.IsZero() ||
			!strings.Contains(decision.RevokedBecause, "решение принято на "+headA+", сейчас "+headB) {
			t.Errorf("решение о другом коммите = %+v, %v; want отозвано с причиной", decision, err)
		}
		// Одобрение этого коммита: гейты покрыты, допуск чист.
		standing := f.approved(t, headB)
		if got := f.admit(); !got.Admitted || len(got.Reasons) != 0 || got.Gates != nil || got.Refused != nil {
			t.Errorf("Admit() с одобрением этого коммита = %+v; want допустим", got)
		}
		// Политика изменилась с момента решения: оно больше не стоит.
		f.config.Exception.Version = "policy-2"
		f.rebuild()
		if got := f.admit(); got.Admitted || joined(got) != waiting {
			t.Errorf("Admit() после смены политики = %+v; want удержан по гейтам: решение принято по прежней политике", got)
		}
		if decision, err := f.st.Decision(context.Background(), standing.ID); err != nil || decision.RevokedAt.IsZero() {
			t.Errorf("решение при другой политике = %+v, %v; want отозвано", decision, err)
		}
	})
	t.Run("human.protected off", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, true)
		f.gh.files = append(f.gh.files, "Makefile", "cmd/other/x.go")
		f.reviewedOn(headB, commentB, fixedOnB)
		want := []string{refused, "файлы вне разрешённых путей: cmd/other/x.go"}
		if got := f.admit(); got.Admitted || !reflect.DeepEqual(got.Reasons, want) ||
			!reflect.DeepEqual(got.Refused, []string{"Makefile"}) || got.Gates != nil {
			t.Errorf("Admit() с ничем не перечисленным = %+v; want отказ по гейтам и путь вне разрешённых", got)
		}
		// Одобрение владельца при выключенном флаге ничего не решает: решает список политики.
		f.approved(t, headB)
		if got := f.admit(); got.Admitted || !reflect.DeepEqual(got.Reasons, want) {
			t.Errorf("Admit() с одобрением при выключенном флаге = %+v; want отказ по списку, не по решению владельца", got)
		}
		// Список называет гейт: изменение пропускается, путь вне разрешённых остаётся удержанием.
		f.config.Exception.Gates = []string{"Makefile"}
		f.rebuild()
		want = []string{"файлы вне разрешённых путей: cmd/other/x.go"}
		if got := f.admit(); got.Admitted || !reflect.DeepEqual(got.Reasons, want) || got.Refused != nil || got.Gates != nil ||
			!got.besideTheGates() {
			t.Errorf("Admit() с перечисленным гейтом = %+v; want удержан одним путём вне разрешённых", got)
		}
		f.gh.files = []string{"cmd/kilo-man/internal/store/history.go", "Makefile", "docs/design/x.md"}
		f.config.Exception.Gates = []string{"Makefile", "docs/design"}
		f.rebuild()
		if got := f.admit(); !got.Admitted {
			t.Errorf("Admit() с перечисленными гейтами = %+v; want допустим", got)
		}
	})
	t.Run("without a policy", func(t *testing.T) {
		f := newFixture(t, 0)
		f.gh.files = append(f.gh.files, "Makefile")
		f.reviewedOn(headB, commentB, fixedOnB)
		if got := f.admit(); got.Admitted || joined(got) != gatesOfOwner+"Makefile" || got.Gates != nil || got.Refused != nil ||
			!got.besideTheGates() {
			t.Errorf("Admit() без политики = %+v; want удержан как решение владельца без полей политики", got)
		}
	})
}

// approved stores the approval of the owner of the gates of the commit for the attempt of the
// fixture and returns the decision.
func (f *fixture) approved(t *testing.T, commit string) store.Decision {
	t.Helper()
	n, _, err := f.st.WaitForDecision(context.Background(), store.Notice{RepoID: "R_kgDOB", AttemptID: f.attempt.ID,
		Kind: ProtectedKind, Object: "PR #7", Version: commit, Reason: "гейты", Question: "Разрешить?",
		Options: []store.Option{{Action: "approve", Title: "Да"}, {Action: "reject", Title: "Нет"}},
		Number:  7, Discussion: prURL, PolicyVersion: f.config.Exception.Version})
	if err != nil {
		t.Fatalf("WaitForDecision() error = %v", err)
	}
	decision, err := f.st.ResolveNotice(context.Background(), n.ID, store.Answer{Action: "approve", Author: "MinistrBob",
		CommentID: "IC_gates", CommentURL: prURL + "#issuecomment-90", At: time.Now()})
	if err != nil {
		t.Fatalf("ResolveNotice() error = %v", err)
	}
	return decision
}

// TestAdmitCountsTheCheckOfAnApplicationOnlyFromItsObservation covers the first criterion at the
// admission: the required check of an application from the policy is judged by the observation
// the adapter made for that application (M2-02), not by a name. A job of Actions of the same
// name that passed leaves the hold while the application reported nothing; the report of the
// application takes it away.
func TestAdmitCountsTheCheckOfAnApplicationOnlyFromItsObservation(t *testing.T) {
	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.config.Checks = []github.Required{{Source: github.SourceActions, Name: "check"},
		{Source: github.SourceApp, Name: "GitGuardian", App: "gitguardian"}}
	f.rebuild()
	passed := github.Check{Source: github.SourceActions, Name: "check", State: github.CISuccess, Status: "completed", Conclusion: "success"}
	// Задание Actions «GitGuardian» прошло, наблюдения от самого приложения нет.
	f.setCI(headB, passed, github.Check{Source: github.SourceActions, Name: "GitGuardian", State: github.CISuccess,
		Status: "completed", Conclusion: "success"}, github.Check{Source: github.SourceApp, Name: "GitGuardian",
		State: github.CIPending})
	if got := f.admit(); got.Admitted || joined(got) != "обязательный CI на "+headB+" не успешен: GitGuardian: отсутствует" {
		t.Errorf("Admit() с одноимённым заданием Actions = %+v; want удержан: проверка приложения не засчитана", got)
	}
	if f.gh.required[len(f.gh.required)-1][1] != (github.Required{Source: github.SourceApp, Name: "GitGuardian",
		App: "gitguardian"}) {
		t.Errorf("обязательные проверки у адаптера = %+v; want проверка приложения с его источником и приложением",
			f.gh.required[len(f.gh.required)-1])
	}
	// Отчёт самого приложения прошёл: проверка засчитана.
	f.setCI(headB, passed, github.Check{Source: github.SourceApp, Name: "GitGuardian", State: github.CISuccess,
		Status: "completed", Conclusion: "success"})
	if got := f.admit(); !got.Admitted {
		t.Errorf("Admit() с отчётом приложения = %+v; want допустим", got)
	}
}

// TestAPassIsCountedOnlyFromTheCallOfTheReviewerOfTheAttemptOnTheCommit covers the sixth
// criterion at the admission — the second example of the contract: a comment with the text of a
// PASS counts only as the verdict of the call of the reviewer that the coordinator issued for
// this attempt on this commit. A PASS written by the reviewer's account during a call of the
// developer of the attempt, during a call of the reviewer of another attempt or outside every
// call decides nothing; a stored PASS bound to a call of another attempt decides nothing either.
// The forger is the account of the reviewer itself, since the roles of the coordinator write from
// the account of the owner.
func TestAPassIsCountedOnlyFromTheCallOfTheReviewerOfTheAttemptOnTheCommit(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(f *fixture, other *store.Call) store.Call
	}{
		{name: "written during a call of the developer of the attempt",
			call: func(f *fixture, _ *store.Call) store.Call { return f.roles.calls[0] }},
		{name: "written during a call of the reviewer of another attempt",
			call: func(_ *fixture, other *store.Call) store.Call { return *other }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.reviewedOn(headB, commentB, fixedOnB)
			other := f.callOfAnotherAttempt(t)
			// Ни записи, ни комментария настоящего вердикта: только поддельный комментарий.
			f.corrupt(`DELETE FROM reviews WHERE attempt_id = ?`)
			f.gh.pull.Comments = nil
			during := tc.call(f, &other)
			f.gh.pull.Comments = []github.Comment{{ID: "IC_forged", Author: reviewer, Body: verdictBlock(Pass, headB),
				URL: prURL + "#issuecomment-99", CreatedAt: during.StartedAt}}
			if got := f.admit(); got.Admitted || joined(got) !=
				"независимый PASS reviewer на "+headB+" отсутствует: комментарий с текстом PASS не считается" {
				t.Errorf("Admit() с PASS чужого вызова = %+v; want удержан: комментарий не даёт допуска", got)
			}
			if reviews, err := f.st.Reviews(context.Background(), f.attempt.ID); err == nil {
				t.Errorf("Reviews() = %+v; want ни одной записи: поддельный PASS не записывается", reviews)
			}
		})
	}
	t.Run("stored with the call of another attempt", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		other := f.callOfAnotherAttempt(t)
		f.gh.pull.Comments = nil
		f.corrupt(`UPDATE reviews SET call_id = ` + fmt.Sprint(other.ID) + ` WHERE attempt_id = ? AND sha = '` + headB + `'`)
		if got := f.admit(); got.Admitted || joined(got) != "PASS на "+headB+" ("+commentB+") принадлежит вызову "+
			fmt.Sprint(other.ID)+" попытки "+fmt.Sprint(other.AttemptID)+", а не попытке "+fmt.Sprint(f.attempt.ID) {
			t.Errorf("Admit() с PASS, связанным с вызовом другой попытки = %+v; want удержан с именем вызова и попытки", got)
		}
	})
	t.Run("on another commit", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.gh.pull.Comments = nil
		f.corrupt(`UPDATE reviews SET sha = 'eeee000000000000000000000000000000000000' WHERE attempt_id = ? AND sha = '` +
			headB + `'`)
		if got := f.admit(); got.Admitted || !strings.Contains(joined(got), "независимый PASS reviewer есть только на "+
			headA+" (FAIL), eeee000000000000000000000000000000000000 (PASS), текущий HEAD "+headB) {
			t.Errorf("Admit() с PASS на другом коммите = %+v; want удержан: новый коммит требует нового ревью", got)
		}
	})
}

// callOfAnotherAttempt reserves a second task of the repository with a stopped call of its
// reviewer and returns that call.
func (f *fixture) callOfAnotherAttempt(t *testing.T) store.Call {
	t.Helper()
	ctx := context.Background()
	other, err := f.st.Reserve(ctx, github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD_12", Number: 12,
		Title: "Другая задача", Body: issueBody, URL: "https://github.com/example/tp/issues/12"}, 1)
	if err != nil {
		t.Fatalf("Reserve() второй задачи error = %v", err)
	}
	call, err := f.st.StartCall(ctx, other.Attempt.ID, runner.RoleReviewer, "mark-other")
	if err != nil {
		t.Fatalf("StartCall() error = %v", err)
	}
	call.State = store.CallStopped
	if err := f.st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if call, err = f.st.Call(ctx, call.ID); err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	return call
}
