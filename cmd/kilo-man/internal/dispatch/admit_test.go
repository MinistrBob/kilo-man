package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// fixedOnB is the item of the second round that resolves the remark of the first one on B
// with a checkable evidence.
const fixedOnB = commentA + "#1 | FIXED | тест TestSecond проходит на " + headB

// duringCall stamps a verdict comment with the start of the call of the reviewer it belongs to.
func duringCall(call store.Call) time.Time {
	return call.StartedAt
}

func (f *fixture) admit() Decision {
	f.t.Helper()
	decision, err := f.d.Admit(context.Background(), f.task.ID)
	if err != nil {
		f.t.Fatalf("Admit() error = %v", err)
	}
	return decision
}

// joined is the reasons of the decision as one text.
func joined(decision Decision) string {
	return strings.Join(decision.Reasons, "\n")
}

// reviewedOn leads the attempt from the first FAIL on A to the PASS of the reviewer on commit,
// whose verdict carries the given items: the attempt stands in the reviewed stage on commit.
func (f *fixture) reviewedOn(commit, link string, items ...string) {
	f.t.Helper()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.pushDuringRework(commit)
	f.step()
	f.expectStage(store.StageWaitingPRCI, commit, "")
	pass := verdictBlock(Pass, commit, items...)
	f.publishComment(link, "IC_"+strings.ToUpper(commit[:4]), reviewer, pass, duringCall)
	f.roles.nextOutput = reviewerOutput(pass, link)
	f.step()
	f.expectStage(store.StageReviewed, commit, "reviewer: PASS")
}

// corrupt breaks one stored time of the attempt through a second connection, so that the
// history of the attempt cannot be read.
func (f *fixture) corrupt(statement string) {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(f.dbPath)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		f.t.Fatalf("открытие базы %s: %v", f.dbPath, err)
	}
	defer db.Close()
	if _, err := db.Exec(statement, f.attempt.ID); err != nil {
		f.t.Fatalf("повреждение базы %q: %v", statement, err)
	}
}

func TestAdmitAllowsTheMergeOnlyWhenEveryConditionHolds(t *testing.T) {
	t.Run("every condition holds", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		if got := f.admit(); !got.Admitted || got.Expected != headB || len(got.Reasons) != 0 {
			t.Errorf("Admit() = %+v; want допустим на %s без причин", got, headB)
		}
		// CI спрашивается для текущего HEAD по событию pull_request.
		if key := f.gh.keys[len(f.gh.keys)-1]; key.SHA != headB || key.Event != github.EventPullRequest ||
			key.Branch != branch || key.Repo != repo {
			t.Errorf("ключ CI = %+v; want %s на %s по событию %s", key, headB, branch, github.EventPullRequest)
		}
	})

	t.Run("dismissed with a reason", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, commentA+"#1 | DISMISSED | docs/spec.md шаг 6 требует иного, тест TestSecond проверяет")
		if got := f.admit(); !got.Admitted || got.Expected != headB {
			t.Errorf("Admit() = %+v; want допустим: DISMISSED с обоснованием закрывает пункт", got)
		}
	})

	for _, tc := range []struct {
		name    string
		violate func(f *fixture)
		head    string
		reason  string
	}{
		{"HEAD moved", func(f *fixture) { f.openPull(head(3)) }, head(3),
			"независимый PASS reviewer есть только на " + headA + " (FAIL), " + headB + " (PASS), текущий HEAD " + head(3) +
				": новый коммит требует нового ревью\nFIXED по пункту " + commentA + "#1 подтверждён reviewer на " + headB +
				", текущий HEAD " + head(3) + ": новый коммит требует новых свидетельств"},
		{"missing check", func(f *fixture) {
			f.setCI(headB, github.Check{Name: "check", State: github.CIPending})
		}, headB, "обязательный CI на " + headB + " не успешен: check: отсутствует"},
		{"running check", func(f *fixture) {
			f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
		}, headB, "обязательный CI на " + headB + " не успешен: check: не завершена (in_progress)"},
		{"cancelled check", func(f *fixture) {
			f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "completed", Conclusion: "cancelled"})
		}, headB, "обязательный CI на " + headB + " не успешен: check: не завершена (completed cancelled)"},
		{"failed check", func(f *fixture) {
			f.setCI(headB, github.Check{Name: "check", State: github.CIFailure, Status: "completed", Conclusion: "failure", URL: jobURL})
		}, headB, "обязательный CI на " + headB + " не успешен: check: упала (failure) " + jobURL},
		{"changed gate", func(f *fixture) { f.gh.files = append(f.gh.files, "Makefile") }, headB,
			"изменение гейтов — решение владельца: Makefile"},
		{"changed requirement", func(f *fixture) { f.gh.files = append(f.gh.files, "docs/design/x.md") }, headB,
			"изменение гейтов — решение владельца: docs/design/x.md"},
		{"file outside the allowed paths", func(f *fixture) { f.gh.files = append(f.gh.files, "cmd/other/x.go") }, headB,
			"файлы вне разрешённых путей: cmd/other/x.go"},
		{"changed issue body", func(f *fixture) { f.gh.issue.Body += "\n- [ ] новый критерий" }, headB,
			"тело issue #11 изменилось с момента выдачи задачи: критерии приёмки нужно сверить заново"},
		{"advanced base", func(f *fixture) { f.gh.pull.BaseSHA = head(9) }, headB,
			"база продвинулась, нужна интеграция и новые проверки: сохранён " + baseHead + ", текущий HEAD develop " + head(9)},
		{"closed pull request", func(f *fixture) { f.gh.pull.State = "closed" }, headB, `PR #7 не открыт: состояние "closed", не слит`},
		{"merged pull request", func(f *fixture) { f.gh.pull.State, f.gh.pull.Merged = "closed", true }, headB,
			`PR #7 не открыт: состояние "closed", слит`},
		{"another base", func(f *fixture) { f.gh.pull.BaseBranch = "main" }, headB,
			`база PR #7 — "main", а не рабочая ветка "develop"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.reviewedOn(headB, commentB, fixedOnB)
			tc.violate(f)
			got := f.admit()
			if got.Admitted || got.Expected != tc.head || joined(got) != tc.reason {
				t.Errorf("Admit() = %+v; want удержан на %s с причинами:\n%s", got, tc.head, tc.reason)
			}
		})
	}

	t.Run("base commit never saved", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.corrupt(`UPDATE pull_requests SET base_sha = '' WHERE attempt_id = ?`)
		got := f.admit()
		if got.Admitted || !strings.Contains(joined(got), "SHA рабочей ветки develop не сохранён, нужна интеграция и новые проверки") {
			t.Errorf("Admit() = %+v; want удержан: коммит базы не сохранён", got)
		}
	})

	t.Run("every failed condition names its reason", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.gh.files = append(f.gh.files, "Makefile", "cmd/other/x.go")
		f.gh.issue.Body += "\n- [ ] новый критерий"
		f.gh.pull.BaseSHA = head(9)
		f.setCI(headB, github.Check{Name: "check", State: github.CIPending, Status: "in_progress"})
		got := f.admit()
		if got.Admitted || len(got.Reasons) != 5 {
			t.Fatalf("Admit() = %+v; want удержан с пятью причинами: гейт, путь, критерии, CI, база", got)
		}
		for _, want := range []string{"изменение гейтов — решение владельца: Makefile", "файлы вне разрешённых путей: cmd/other/x.go",
			"тело issue #11 изменилось", "обязательный CI на " + headB + " не успешен: check: не завершена (in_progress)",
			"база продвинулась, нужна интеграция и новые проверки"} {
			if !strings.Contains(joined(got), want) {
				t.Errorf("причины не содержат %q:\n%s", want, joined(got))
			}
		}
	})
}

func TestAdmitHoldsTheMergeWithoutAnIndependentVerdict(t *testing.T) {
	t.Run("comment with the text PASS alone", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.step()
		f.expectStage(store.StageReviewing, headA, "не подтверждён")
		// В обсуждении PR есть комментарий PASS от учётной записи reviewer, но вызова с
		// таким вердиктом нет: комментарий сам по себе не удостоверяет запуск.
		pass := verdictBlock(Pass, headA)
		f.gh.pull.Comments = append(f.gh.pull.Comments, github.Comment{ID: "IC_pass", Author: reviewer, Body: pass,
			URL: commentA, CreatedAt: time.Now()})
		got := f.admit()
		if got.Admitted || got.Expected != headA || len(got.Reasons) != 1 || got.Reasons[0] !=
			"независимый PASS reviewer на "+headA+" отсутствует: комментарий с текстом PASS не считается" {
			t.Errorf("Admit() = %+v; want удержан на %s: нет вердикта запущенного reviewer", got, headA)
		}
	})

	t.Run("open remark of the first round", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		got := f.admit()
		if got.Admitted || got.Expected != headA {
			t.Fatalf("Admit() = %+v; want удержан на %s", got, headA)
		}
		for _, want := range []string{"независимый вердикт reviewer на " + headA + " — FAIL (" + commentA + ")",
			"открытый пункт " + commentA + "#1"} {
			if !strings.Contains(joined(got), want) {
				t.Errorf("причины не содержат %q:\n%s", want, joined(got))
			}
		}
	})

	t.Run("pull request not yet found", func(t *testing.T) {
		f := newFixture(t, 0)
		got := f.admit()
		if got.Admitted || got.Expected != "" || len(got.Reasons) != 1 || got.Reasons[0] != "попытка 1: pull request задачи ещё не найден" {
			t.Errorf("Admit() до открытия PR = %+v; want удержан без HEAD", got)
		}
		if len(f.gh.keys) != 0 {
			t.Errorf("без PR CI запрошен %d раз; want 0", len(f.gh.keys))
		}
	})

	t.Run("pull request gone from GitHub", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.gh.pullErr = fmt.Errorf("PR %s#7: %w", repo, github.ErrNotFound)
		got := f.admit()
		if got.Admitted || got.Expected != "" || joined(got) != "PR #7 отсутствует в "+repo {
			t.Errorf("Admit() без PR в GitHub = %+v; want удержан с причиной об отсутствии", got)
		}
	})
}

func TestAdmitChecksTheEvidenceOfResolvedRemarks(t *testing.T) {
	t.Run("FIXED without evidence", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, commentA+"#1 | FIXED | исправлено")
		got := f.admit()
		if got.Admitted || len(got.Reasons) != 1 || got.Reasons[0] !=
			"FIXED по пункту "+commentA+"#1 без проверяемого свидетельства (тест или воспроизведение) на "+headB {
			t.Errorf("Admit() = %+v; want удержан: FIXED без свидетельства не закрывает пункт", got)
		}
	})

	t.Run("FIXED with the reproduction on the HEAD", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, commentA+"#1 | FIXED | воспроизведение сценария на "+headB+" прошло")
		if got := f.admit(); !got.Admitted {
			t.Errorf("Admit() = %+v; want допустим: FIXED называет коммит воспроизведения", got)
		}
	})

	t.Run("DISMISSED without a reason", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, commentA+"#1 | DISMISSED | не считается замечанием")
		got := f.admit()
		if got.Admitted || len(got.Reasons) != 1 || got.Reasons[0] !=
			"DISMISSED по пункту "+commentA+"#1 без обоснования (ссылка на требование или проверку)" {
			t.Errorf("Admit() = %+v; want удержан: DISMISSED без обоснования не закрывает пункт", got)
		}
	})

	t.Run("DISMISSED with a link to the requirement", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, commentA+"#1 | DISMISSED | по https://github.com/example/tp/blob/644fba9/docs/spec.md шаг 6 это не требуется")
		if got := f.admit(); !got.Admitted {
			t.Errorf("Admit() = %+v; want допустим: DISMISSED со ссылкой на требование закрывает пункт", got)
		}
	})

	// Решение подтверждено на B, а HEAD уже C: прежние свидетельства не покрывают новый коммит.
	t.Run("FIXED on another HEAD", func(t *testing.T) {
		f := newFixture(t, 0)
		f.openPull(headA)
		f.step()
		f.failOn(headA, commentA)
		f.pushDuringRework(headB)
		f.step()
		// Раунд 2 на B: пункт X закрыт со свидетельством, новый пункт Z открыт — доработка.
		fail := verdictBlock(Fail, headB, fixedOnB, "новое | OPEN | пункт Z: тест не различает две причины")
		f.publishComment(commentB, "IC_BBBB", reviewer, fail, duringCall)
		f.roles.nextOutput = reviewerOutput(fail, commentB)
		f.step()
		f.expectStage(store.StageRework, headB, "reviewer: FAIL")
		// Раунд 3 на C: пункт Z закрыт, X не назван — его запись остаётся с решением на B.
		next := head(5)
		link := prURL + "#issuecomment-25"
		f.pushDuringRework(next)
		f.step()
		f.expectStage(store.StageWaitingPRCI, next, "")
		pass := verdictBlock(Pass, next, commentB+"#2 | FIXED | тест TestReasons проходит на "+next)
		f.publishComment(link, "IC_0005", reviewer, pass, duringCall)
		f.roles.nextOutput = reviewerOutput(pass, link)
		f.step()
		f.expectStage(store.StageReviewed, next, "reviewer: PASS")

		got := f.admit()
		if got.Admitted || got.Expected != next || len(got.Reasons) != 1 || got.Reasons[0] != "FIXED по пункту "+commentA+
			"#1 подтверждён reviewer на "+headB+", текущий HEAD "+next+": новый коммит требует новых свидетельств" {
			t.Errorf("Admit() = %+v; want удержан: решение на B не закрывает пункт на C", got)
		}
	})
}

func TestAdmitHoldsTheMergeWhenAHistoryIsUnavailable(t *testing.T) {
	t.Run("remarks", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.corrupt(`UPDATE remarks SET updated_at = 'broken' WHERE attempt_id = ?`)
		got := f.admit()
		if got.Admitted || got.Expected != headB || len(got.Reasons) != 1 ||
			!strings.HasPrefix(got.Reasons[0], "история замечаний недоступна: ") {
			t.Errorf("Admit() = %+v; want удержан с причиной о недоступной истории замечаний", got)
		}
	})

	t.Run("reviews", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.corrupt(`UPDATE reviews SET created_at = 'broken' WHERE attempt_id = ?`)
		got := f.admit()
		if got.Admitted || got.Expected != headB || len(got.Reasons) != 1 ||
			!strings.HasPrefix(got.Reasons[0], "история ревью недоступна: ") {
			t.Errorf("Admit() = %+v; want удержан с причиной о недоступной истории ревью", got)
		}
	})
}

func TestAdmitChangesNothingInTheStoreAndIssuesNothing(t *testing.T) {
	f := newFixture(t, 0)
	f.reviewedOn(headB, commentB, fixedOnB)
	f.gh.files = append(f.gh.files, "Makefile")
	ctx := context.Background()
	snapshot := func() string {
		attempt := f.attemptNow()
		events := events(t, f)
		pull, _ := f.st.PullRequest(ctx, f.attempt.ID)
		checks, _ := f.st.Checks(ctx, f.attempt.ID)
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil {
			t.Fatalf("Reviews() error = %v", err)
		}
		remarks, err := f.st.Remarks(ctx, f.attempt.ID)
		if err != nil {
			t.Fatalf("Remarks() error = %v", err)
		}
		return fmt.Sprint(attempt, "\n", events, "\n", pull, "\n", checks, "\n", reviews, "\n", remarks, "\n",
			len(f.roles.commands), len(f.gh.labeled), len(f.gh.labels))
	}
	before, reads := snapshot(), len(f.gh.keys)
	first := f.admit()
	second := f.admit()
	if after := snapshot(); before != after {
		t.Errorf("повторный вызов Admit изменил хранилище:\nбыло\n%s\nстало\n%s", before, after)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("Admit() повторно = %+v; want то же решение %+v", second, first)
	}
	// От GitHub только читают: одно наблюдение CI текущего HEAD на вызов, без меток и вызовов.
	if len(f.gh.keys)-reads != 2 || len(f.gh.labeled) != 0 {
		t.Errorf("обращения к CI = %d, меток = %d; want 2 чтения и без меток", len(f.gh.keys)-reads, len(f.gh.labeled))
	}
}

func TestAdmitReportsUnavailableGitHub(t *testing.T) {
	for _, tc := range []struct {
		name   string
		refuse func(f *fixture)
	}{
		{"pull request", func(f *fixture) { f.gh.pullErr = fmt.Errorf("PR %s#7: %w", repo, github.ErrUnavailable) }},
		{"files", func(f *fixture) { f.gh.filesErr = fmt.Errorf("PR %s#7: %w", repo, github.ErrUnavailable) }},
		{"issue", func(f *fixture) { f.gh.issueErr = fmt.Errorf("issue %s#11: %w", repo, github.ErrUnauthorized) }},
		{"checks", func(f *fixture) { f.gh.ciErr = fmt.Errorf("CI %s: %w", headB, github.ErrUnavailable) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.reviewedOn(headB, commentB, fixedOnB)
			tc.refuse(f)
			got, err := f.d.Admit(context.Background(), f.task.ID)
			want := github.ErrUnavailable
			if tc.name == "issue" {
				want = github.ErrUnauthorized
			}
			if !errors.Is(err, want) || !reflect.DeepEqual(got, Decision{}) {
				t.Errorf("Admit() = %+v, %v; want ошибка %v и нулевое решение, не «допустим»", got, err, want)
			}
			f.expectStage(store.StageReviewed, headB, "reviewer: PASS")
		})
	}
}

func TestNewAdmissionRejectsInvalidConfig(t *testing.T) {
	f := newFixture(t, 0)
	valid := AdmissionConfig{Repo: repo, Base: base, Checks: []string{"check"}, Allowed: []string{"cmd/kilo-man/"}}
	if _, err := NewAdmission(nil, f.gh, valid); !errors.Is(err, ErrInvalid) {
		t.Errorf("NewAdmission() без хранилища error = %v; want %v", err, ErrInvalid)
	}
	for _, tc := range []struct {
		name   string
		change func(*AdmissionConfig)
	}{
		{"no repo", func(c *AdmissionConfig) { c.Repo = "" }},
		{"no base", func(c *AdmissionConfig) { c.Base = "" }},
		{"no checks", func(c *AdmissionConfig) { c.Checks = nil }},
		{"absolute path", func(c *AdmissionConfig) { c.Allowed = []string{"/etc"} }},
		{"path above the project", func(c *AdmissionConfig) { c.Allowed = []string{"../other"} }},
		{"blank path", func(c *AdmissionConfig) { c.Allowed = []string{"  "} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := valid
			tc.change(&config)
			if _, err := NewAdmission(f.st, f.gh, config); !errors.Is(err, ErrInvalid) {
				t.Errorf("NewAdmission() error = %v; want %v", err, ErrInvalid)
			}
		})
	}
	// Концевой слеш пути отбрасывается; без разрешённых путей ни один файл не разрешён.
	admission, err := NewAdmission(f.st, f.gh, valid)
	if err != nil || !reflect.DeepEqual(admission.config.Allowed, []string{"cmd/kilo-man"}) {
		t.Errorf("NewAdmission() = %+v, %v; want путь cmd/kilo-man без слеша", admission, err)
	}
	if reasons := admission.paths([]string{"cmd/kilo-man/main.go", "cmd/kilo-man/x.go"}); len(reasons) != 0 {
		t.Errorf("paths() внутри разрешённого = %q; want без причин", reasons)
	}
	if reasons := admission.paths([]string{"cmd/kilo-man-other/x.go", "docs/dev/note.md"}); len(reasons) != 1 ||
		reasons[0] != "файлы вне разрешённых путей: cmd/kilo-man-other/x.go, docs/dev/note.md" {
		t.Errorf("paths() вне разрешённого = %q; want оба файла в одной причине", reasons)
	}
	none, err := NewAdmission(f.st, f.gh, AdmissionConfig{Repo: repo, Base: base, Checks: []string{"check"}})
	if err != nil {
		t.Fatalf("NewAdmission() без разрешённых путей error = %v", err)
	}
	if reasons := none.paths([]string{"cmd/kilo-man/main.go"}); len(reasons) != 1 {
		t.Errorf("paths() без разрешённых путей = %q; want файл вне разрешённых", reasons)
	}
}
