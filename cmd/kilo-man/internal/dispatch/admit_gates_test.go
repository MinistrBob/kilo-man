package dispatch

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// TestAdmitJudgesTheGatesByThePolicyOfTheProject covers the part of the fourth criterion that
// lies in the admission: without a policy every change of the gates is the decision of the
// owner; with human.protected on it waits for a separate approval of the owner that stands for
// the commit — an approval of another commit is taken back and allows nothing, and the version
// of the policy it was taken under takes nothing back —; with the flag off the coordinator lets
// the listed changes through and refuses the others. A file outside the allowed paths is never a
// change of the gates.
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
		// Политика изменилась с момента решения, а коммит тот же: одобрение стоит — смена политики
		// сама по себе решение не отменяет (#173).
		f.config.Exception.Version = "policy-2"
		f.rebuild()
		if got := f.admit(); !got.Admitted || len(got.Reasons) != 0 || got.Gates != nil || got.Refused != nil {
			t.Errorf("Admit() после смены политики = %+v; want допустим: одобрение этого коммита стоит и при иной политике",
				got)
		}
		if decision, err := f.st.Decision(context.Background(), standing.ID); err != nil || !decision.RevokedAt.IsZero() ||
			decision.RevokedBecause != "" {
			t.Errorf("решение при другой политике = %+v, %v; want не отозвано", decision, err)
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

// TestARenamedFileIsJudgedByBothNames covers the first remark of the review of PR #110: a
// renaming changes two paths — the file leaves the former one and appears at the new one —, and
// the admission judges both. A gate counts by the former name as by the new one: without a policy
// the hold names the renaming, with human.protected on it waits for a separate approval of the
// owner, with it off the coordinator refuses it unless the policy lists the gate. A renaming
// from a path outside the allowed ones into them is held: the pull request takes the file away
// from a path it may not touch. A renaming inside the allowed paths between files that are no
// gates hinders nothing.
func TestARenamedFileIsJudgedByBothNames(t *testing.T) {
	const renamed = "AGENTS.md → cmd/kilo-man/AGENTS.md"
	const by = "; решение КМ: human.protected = false (политика " + policyVersion + ")"
	gate := func(f *fixture) {
		f.gh.renamed = []github.File{{Path: "cmd/kilo-man/AGENTS.md", PreviousPath: "AGENTS.md"}}
	}
	t.Run("without a policy", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		gate(f)
		if got := f.merge(); got.Stage != store.StageReviewed || !strings.HasPrefix(got.Reason, MergeHeld+": "+gatesOfOwner+
			renamed) || got.Admission == nil || len(got.Admission.Reasons) != 1 || len(f.gh.merges) != 0 {
			t.Errorf("Merge() = %+v; want удержан: переименование файла гейта — решение владельца", got)
		}
	})
	t.Run("human.protected on", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, false)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.setCI(mergeM, notStarted)
		gate(f)
		_, open := f.asksFor(ProtectedKind)
		if open.Reason != "PR #7 на "+headB+" изменяет гейты, нужно отдельное одобрение владельца (human.protected = true, "+
			"политика "+policyVersion+"): "+renamed || open.Question != "Разрешить изменение гейтов в PR #7 на HEAD "+headB+
			": "+renamed+"?" {
			t.Fatalf("обращение = %+v; want вопрос об отдельном одобрении с именем переименования %q", open, renamed)
		}
		f.answered(open, notice.ActionApprove, headB, "MinistrBob")
		if decided := f.step(); decided.Stage != store.StageReviewed {
			t.Fatalf("Step() с одобрением = %+v; want reviewed", decided)
		}
		if result := f.merge(); result.Stage != store.StageTargetCI || result.Merge != mergeM || len(f.gh.merges) != 1 {
			t.Errorf("Merge() после одобрения = %+v; want мерж: переименование гейта покрыто решением владельца", result)
		}
	})
	t.Run("human.protected off", func(t *testing.T) {
		f := newFixture(t, 0)
		f.approvalPolicy(true, true)
		f.reviewedOn(headB, commentB, fixedOnB)
		gate(f)
		got := f.merge()
		if got.Stage != store.StageUnsuccessful || got.Reason != gatesRefused+renamed+by || got.Admission == nil ||
			!reflect.DeepEqual(got.Admission.Refused, []string{renamed}) || len(f.gh.merges) != 0 || len(f.gh.labeled) != 0 {
			t.Errorf("Merge() = %+v; want %s: переименование файла гейта не перечислено в политике", got, store.StageUnsuccessful)
		}
		// Гейт назван в списке — переименование из него проходит; переименование в гейт, которого
		// нет в списке, отклоняется.
		listed, into := newFixture(t, 0), newFixture(t, 0)
		listed.approvalPolicy(true, true, "AGENTS.md")
		listed.reviewedOn(headB, commentB, fixedOnB)
		listed.setCI(mergeM, notStarted)
		gate(listed)
		if got := listed.merge(); got.Stage != store.StageTargetCI || got.Merge != mergeM {
			t.Errorf("Merge() с перечисленным гейтом = %+v; want мерж", got)
		}
		into.approvalPolicy(true, true, "AGENTS.md")
		into.reviewedOn(headB, commentB, fixedOnB)
		into.gh.renamed = []github.File{{Path: ".github/workflows/ci.yml", PreviousPath: "cmd/kilo-man/ci.yml"}}
		if got := into.merge(); got.Stage != store.StageUnsuccessful ||
			got.Reason != gatesRefused+"cmd/kilo-man/ci.yml → .github/workflows/ci.yml"+by || len(into.gh.merges) != 0 {
			t.Errorf("Merge() с переименованием в неперечисленный гейт = %+v; want %s", got, store.StageUnsuccessful)
		}
	})
	t.Run("from outside the allowed paths", func(t *testing.T) {
		for _, policy := range []bool{false, true} {
			f := newFixture(t, 0)
			if policy {
				f.approvalPolicy(true, true)
			}
			f.reviewedOn(headB, commentB, fixedOnB)
			f.gh.renamed = []github.File{{Path: "cmd/kilo-man/x.go", PreviousPath: "cmd/other/x.go"}}
			got := f.merge()
			if got.Stage != store.StageReviewed || !strings.HasPrefix(got.Reason, MergeHeld+
				": файлы вне разрешённых путей: cmd/other/x.go") || got.Admission == nil || len(got.Admission.Reasons) != 1 ||
				len(f.gh.merges) != 0 || len(f.gh.labeled) != 0 {
				t.Errorf("Merge() с политикой %t = %+v; want удержан: файл убран из пути вне разрешённых", policy, got)
			}
		}
	})
	t.Run("inside the allowed paths", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.gh.renamed = []github.File{{Path: "cmd/kilo-man/b.go", PreviousPath: "cmd/kilo-man/a.go"}}
		if got := f.admit(); !got.Admitted {
			t.Errorf("Admit() с переименованием внутри разрешённых путей = %+v; want допустим", got)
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
