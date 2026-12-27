package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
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

// reviewedOn leads the attempt from the first FAIL on A to the confirmed verdict of the
// reviewer on commit, whose block carries the given items, and returns the result of that
// step: the attempt stands where the dispatcher put it.
func (f *fixture) reviewedOn(commit, link string, items ...string) Result {
	f.t.Helper()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.pushDuringRework(commit)
	f.step()
	f.expectStage(store.StageWaitingPRCI, commit, "")
	return f.verdictOn(commit, link, verdictBlock(Pass, commit, items...))
}

// verdictOn publishes the verdict block on commit from the reviewer's account during the next
// call of the reviewer and runs the checks with the output of that call naming the comment.
func (f *fixture) verdictOn(commit, link, block string) Result {
	f.t.Helper()
	f.publishComment(link, "IC_"+strings.ToUpper(commit[:4]), reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, link)
	return f.step()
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
		if result := f.reviewedOn(headB, commentB, fixedOnB); result.Stage != store.StageReviewed {
			t.Fatalf("Step() = %+v; want reviewed на %s", result, headB)
		}
		if got := f.admit(); !got.Admitted || got.Expected != headB || len(got.Reasons) != 0 {
			t.Errorf("Admit() = %+v; want допустим на %s без причин", got, headB)
		}
		// CI спрашивается для текущего HEAD по событию pull_request; голова рабочей ветки
		// читается отдельно от base.sha ответа о PR.
		if key := f.gh.keys[len(f.gh.keys)-1]; key.SHA != headB || key.Event != github.EventPullRequest ||
			key.Branch != branch || key.Repo != repo {
			t.Errorf("ключ CI = %+v; want %s на %s по событию %s", key, headB, branch, github.EventPullRequest)
		}
		if got := f.gh.branchRead[len(f.gh.branchRead)-1]; got != repo+" "+base {
			t.Errorf("голова ветки прочитана как %q; want %s %s", got, repo, base)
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
		{"advanced base", func(f *fixture) { f.gh.branch = head(9) }, headB,
			"база продвинулась, нужна интеграция и новые проверки: сохранён " + baseHead + ", текущий HEAD develop " + head(9)},
		{"advanced base behind a stale base.sha", func(f *fixture) {
			f.gh.branch = head(9)
			f.gh.pull.BaseSHA = baseHead
		}, headB, "база продвинулась, нужна интеграция и новые проверки: сохранён " + baseHead + ", текущий HEAD develop " + head(9)},
		{"closed pull request", func(f *fixture) { f.gh.pull.State = "closed" }, headB, `PR #7 не открыт: состояние "closed", не слит`},
		{"merged pull request", func(f *fixture) { f.gh.pull.State, f.gh.pull.Merged = "closed", true }, headB,
			`PR #7 не открыт: состояние "closed", слит`},
		{"another base", func(f *fixture) { f.gh.pull.BaseBranch = "main" }, headB,
			`база PR #7 — "main", а не рабочая ветка "develop"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			if result := f.reviewedOn(headB, commentB, fixedOnB); result.Stage != store.StageReviewed {
				t.Fatalf("Step() = %+v; want reviewed на %s", result, headB)
			}
			tc.violate(f)
			got := f.admit()
			if got.Admitted || got.Expected != tc.head || joined(got) != tc.reason {
				t.Errorf("Admit() = %+v; want удержан на %s с причинами:\n%s", got, tc.head, tc.reason)
			}
		})
	}

	// base.sha ответа о PR справочен: расхождение с ним при прежней голове ветки не удерживает.
	t.Run("stale base.sha with the branch unchanged", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		f.gh.pull.BaseSHA = head(9)
		if got := f.admit(); !got.Admitted || got.Expected != headB {
			t.Errorf("Admit() = %+v; want допустим: голова ветки не менялась, base.sha лишь справочен", got)
		}
	})

	// Тело задачи обновляется при каждом подключении issue; критерии сверяются с телом на
	// момент резервирования попытки.
	t.Run("issue reconnected with the same body", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		if _, err := f.st.SaveTask(context.Background(), f.gh.issue); err != nil {
			t.Fatalf("SaveTask() error = %v", err)
		}
		if got := f.admit(); !got.Admitted {
			t.Errorf("Admit() после повторного подключения issue = %+v; want допустим: тело не менялось", got)
		}
		f.gh.issue.Body += "\n- [ ] новый критерий"
		if _, err := f.st.SaveTask(context.Background(), f.gh.issue); err != nil {
			t.Fatalf("SaveTask() error = %v", err)
		}
		if got := f.admit(); got.Admitted || joined(got) != "тело issue #11 изменилось с момента выдачи задачи: критерии приёмки нужно сверить заново" {
			t.Errorf("Admit() после изменения тела issue = %+v; want удержан: задача и issue согласованы, но выдача была с другими критериями", got)
		}
	})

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
		f.gh.branch = head(9)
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
		// В обсуждении PR есть комментарий PASS от учётной записи reviewer, но вызова с таким
		// вердиктом не было, и комментарий написан до вызова reviewer: он не подтверждается.
		pass := verdictBlock(Pass, headA)
		f.gh.pull.Comments = append(f.gh.pull.Comments, github.Comment{ID: "IC_pass", Author: reviewer, Body: pass,
			URL: commentA, CreatedAt: f.roles.calls[1].StartedAt.Add(-time.Hour)})
		got := f.admit()
		if got.Admitted || got.Expected != headA || len(got.Reasons) != 1 || got.Reasons[0] !=
			"независимый PASS reviewer на "+headA+" отсутствует: комментарий с текстом PASS не считается" {
			t.Errorf("Admit() = %+v; want удержан на %s: нет вердикта запущенного reviewer", got, headA)
		}
		// Запись вердикта не появилась.
		if reviews, err := f.st.Reviews(context.Background(), f.attempt.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Reviews() после допуска = %+v, %v; want %v: неподтверждённый PASS не записывается", reviews, err, store.ErrNotFound)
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
	// Тексты без свидетельства: ни имени теста, ни коммита, ни ссылки на требование. Каждый
	// такой пункт запись не закрывает — reviewer оставил его открытым, и допуск это видит.
	for _, tc := range []struct{ name, item, missing string }{
		{"FIXED without evidence", commentA + "#1 | FIXED | исправлено", "reviewer назвал FIXED без проверяемого свидетельства"},
		{"FIXED mentions a test", commentA + "#1 | FIXED | тест добавлен", "reviewer назвал FIXED без проверяемого свидетельства"},
		{"DISMISSED says the check is not needed", commentA + "#1 | DISMISSED | проверка не нужна", "reviewer назвал DISMISSED без обоснования"},
		{"DISMISSED says the test is not needed", commentA + "#1 | DISMISSED | тест не нужен", "reviewer назвал DISMISSED без обоснования"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			ctx := context.Background()
			if result := f.reviewedOn(headB, commentB, tc.item); result.Stage != store.StageRework ||
				!strings.Contains(result.Reason, "с открытым пунктом трактован как FAIL") {
				t.Fatalf("Step() = %+v; want rework: решение без свидетельства не закрывает пункт", result)
			}
			got := f.admit()
			if got.Admitted || got.Expected != headB || joined(got) != "открытый пункт "+commentA+"#1" {
				t.Errorf("Admit() = %+v; want удержан открытым пунктом %s#1", got, commentA)
			}
			saved, err := f.st.Remarks(ctx, f.attempt.ID)
			if err != nil || len(saved) != 1 || saved[0].Status != Open || !strings.Contains(saved[0].Scenario, tc.missing) {
				t.Errorf("Remarks() = %+v, %v; want открытая запись с пометкой %q", saved, err, tc.missing)
			}
		})
	}

	t.Run("FIXED with the reproduction on the HEAD", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, commentA+"#1 | FIXED | воспроизведение сценария на "+headB+" прошло")
		if got := f.admit(); !got.Admitted {
			t.Errorf("Admit() = %+v; want допустим: FIXED называет коммит воспроизведения", got)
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

func TestFixedEvidenceAcceptsTheHeadsShortPrefixAndAReproduction(t *testing.T) {
	// Стенд повторного ревью: reviewer назвал короткий SHA исправления и команды воспроизведения
	// — `git show`, `git diff`, ссылка на запуск CI, — а допуск ждал имя теста или полный SHA.
	for _, tc := range []struct {
		name, scenario string
		head           string
		closed         bool
	}{
		{"short prefix of the current HEAD", "исправление в " + headB[:8], headB, true},
		{"seven digits are enough", "исправление в " + headB[:7], headB, true},
		{"six digits are too few", "исправление в " + headB[:6], headB, false},
		{"short prefix of another commit", "исправление в " + headB[:8], headA, false},
		{"full SHA", "исправление в " + headB, headB, true},
		{"git show", "git show " + headB[:8] + " убирает второй вызов", headB, true},
		{"git diff", "разница с базой: git diff origin/develop...HEAD", headB, true},
		{"go test with -run", "go test ./... -run TestSecond", headB, true},
		{"make check", "make check проходит", headB, true},
		{"CI run link", "обязательный CI прошёл: https://github.com/example/tp/actions/runs/4799", headB, true},
		{"CI job link", "https://github.com/example/tp/actions/runs/4799/job/147208805546 — success", headB, true},
		{"only words", "исправлено", headB, false},
		{"only a mention of a test", "тест добавлен", headB, false},
		{"a link that is not CI", "см. https://github.com/example/tp/pull/7#issuecomment-21", headB, false},
		{"another git command", "git status чист", headB, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _ := outcome(Remark{Status: Fixed, Scenario: tc.scenario}, tc.head)
			if closed := status == Fixed; closed != tc.closed {
				t.Errorf("outcome(FIXED %q) на %s = %s; want закрыт %v", tc.scenario, tc.head[:7], status, tc.closed)
			}
		})
	}

	// Допуск: пункт закрыт коротким префиксом HEAD с командой воспроизведения — мерж допускается.
	f := newFixture(t, 0)
	item := commentA + "#1 | FIXED | git show " + headB[:8] + " убирает второй вызов"
	if result := f.reviewedOn(headB, commentB, item); result.Stage != store.StageReviewed {
		t.Fatalf("Step() = %+v; want reviewed: FIXED с коротким SHA текущего HEAD закрывает пункт", result)
	}
	if got := f.admit(); !got.Admitted || got.Expected != headB || len(got.Reasons) != 0 {
		t.Errorf("Admit() = %+v; want допустим на %s без причин", got, headB)
	}

	// Короткий префикс чужого коммита пункт не закрывает: попытка идёт в доработку, допуск удержан.
	f = newFixture(t, 0)
	item = commentA + "#1 | FIXED | исправление в " + headA[:8] + " перенесено"
	if result := f.reviewedOn(headB, commentB, item); result.Stage != store.StageRework {
		t.Fatalf("Step() = %+v; want rework: префикс чужого SHA — не свидетельство на текущем HEAD", result)
	}
	if got := f.admit(); got.Admitted || joined(got) != "открытый пункт "+commentA+"#1" {
		t.Errorf("Admit() = %+v; want удержан открытым пунктом %s#1", got, commentA)
	}

	// Сообщение reviewer требует полный SHA головного коммита в свидетельстве FIXED.
	message := reviewMessage(store.Task{Number: 11, Title: "Т", Body: "критерий"}, store.PullRequest{Number: 7,
		URL: prURL, BaseBranch: base}, headB, Config{Reviewer: reviewer})
	for _, want := range []string{"полный SHA головного коммита PR", "имя теста или команду воспроизведения",
		"для FIXED — полный SHA головного коммита PR"} {
		if !strings.Contains(message, want) {
			t.Errorf("сообщение reviewer не содержит %q:\n%s", want, message)
		}
	}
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

// manual is a comment of a verdict the step of the dispatcher has not recorded.
const manual = prURL + "#issuecomment-31"

// failItem is an open item of a verdict FAIL.
const failItem = "новое | OPEN | повторный запуск нашёл непокрытый случай"

// reviewingOnB leads the attempt from the first FAIL on A to the call of the reviewer on B
// whose output carries no verdict: the attempt waits in the reviewing stage, and the store has
// no verdict on B. The call is returned: a verdict published during it has no record yet.
func (f *fixture) reviewingOnB() store.Call {
	f.t.Helper()
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.pushDuringRework(headB)
	f.step()
	f.expectStage(store.StageWaitingPRCI, headB, "")
	f.roles.nextOutput = ""
	f.step()
	f.expectStage(store.StageReviewing, headB, "не подтверждён")
	return f.roles.calls[len(f.roles.calls)-1]
}

// published adds a verdict comment of the discussion written by the reviewer's account at.
func published(f *fixture, id, link, body string, at time.Time) {
	f.gh.pull.Comments = append(f.gh.pull.Comments,
		github.Comment{ID: id, Author: reviewer, Body: body, URL: link, CreatedAt: at})
}

func TestAdmitReconcilesTheDiscussionWithTheStoredVerdicts(t *testing.T) {
	ctx := context.Background()
	reviewsOf := func(t *testing.T, f *fixture) []store.Review {
		t.Helper()
		reviews, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil {
			t.Fatalf("Reviews() error = %v", err)
		}
		return reviews
	}
	// reviewingOn returns the attempt reviewed on B with the stored PASS of its reviewer.
	reviewingOn := func(t *testing.T) (*fixture, store.Call) {
		t.Helper()
		f := newFixture(t, 0)
		if result := f.reviewedOn(headB, commentB, fixedOnB); result.Stage != store.StageReviewed {
			t.Fatalf("Step() = %+v; want reviewed на %s", result, headB)
		}
		return f, f.roles.calls[len(f.roles.calls)-1]
	}

	t.Run("FAIL outside every call holds the merge", func(t *testing.T) {
		f, last := reviewingOn(t)
		published(f, "IC_manual", manual, verdictBlock(Fail, headB, failItem), last.FinishedAt.Add(time.Hour))
		got := f.admit()
		if got.Admitted || got.Expected != headB || len(got.Reasons) != 1 ||
			!strings.HasPrefix(got.Reasons[0], "вердикт FAIL на "+headB+" в "+manual+" не подтверждён: комментарий создан ") ||
			!strings.HasSuffix(got.Reasons[0], "вне интервалов вызовов reviewer попытки") {
			t.Errorf("Admit() = %+v; want удержан несверенным FAIL на %s", got, headB)
		}
		// Ничего не записано: прежние вердикты и запись замечания на месте, попытка не тронута.
		if reviews := reviewsOf(t, f); len(reviews) != 2 || reviews[1].Verdict != Pass || reviews[1].CommentID != "IC_BBBB" {
			t.Errorf("Reviews() = %+v; want прежние FAIL на A и PASS на B", reviews)
		}
		if saved, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(saved) != 1 || saved[0].Status != Fixed {
			t.Errorf("Remarks() = %+v, %v; want одна закрытая запись", saved, err)
		}
		f.expectStage(store.StageReviewed, headB, "reviewer: PASS")
	})

	t.Run("FAIL from another account during a call", func(t *testing.T) {
		f, last := reviewingOn(t)
		f.gh.pull.Comments = append(f.gh.pull.Comments,
			github.Comment{ID: "IC_other", Author: "owner", Body: verdictBlock(Fail, headB, failItem), URL: manual,
				CreatedAt: last.StartedAt})
		want := "вердикт FAIL на " + headB + " в " + manual + " не подтверждён: автор комментария owner, настроенная учётная запись reviewer " + reviewer
		if got := f.admit(); got.Admitted || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан с причиной:\n%s", got, want)
		}
	})

	t.Run("FAIL of a former HEAD holds nothing", func(t *testing.T) {
		// Вердикт FAIL первого раунда на прежнем HEAD — без записи, как после замены его записи
		// вторым вердиктом на том же коммите, — не удерживает мерж: судят вердикт текущего HEAD.
		f, last := reviewingOn(t)
		published(f, "IC_old", manual, verdictBlock(Fail, headA, failItem), last.FinishedAt.Add(time.Hour))
		if got := f.admit(); !got.Admitted || got.Expected != headB || len(got.Reasons) != 0 {
			t.Errorf("Admit() = %+v; want допустим на %s: FAIL на %s не в счёт", got, headB, headA)
		}
		if reviews := reviewsOf(t, f); len(reviews) != 2 || reviews[0].Verdict != Fail || reviews[1].Verdict != Pass {
			t.Errorf("Reviews() = %+v; want прежние FAIL на A и PASS на B без записи о FAIL вне вызова", reviews)
		}
	})

	t.Run("FAIL of a former HEAD beside the current one names the current verdict", func(t *testing.T) {
		// Рядом с подтверждённым FAIL на текущем HEAD прежний FAIL ничего не добавляет: причина
		// удержания называет вердикт текущего HEAD и его пункты.
		f := newFixture(t, 0)
		call := f.reviewingOnB()
		published(f, "IC_fail", manual, verdictBlock(Fail, headB, failItem), call.StartedAt)
		published(f, "IC_old", prURL+"#issuecomment-33", verdictBlock(Fail, headA, failItem), call.FinishedAt.Add(time.Hour))
		want := "независимый вердикт reviewer на " + headB + " — FAIL (" + manual + ")\nоткрытый пункт " + commentA +
			"#1\nоткрытый пункт " + manual + "#1"
		if got := f.admit(); got.Admitted || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан вердиктом текущего HEAD с причиной:\n%s", got, want)
		}
	})

	t.Run("FAIL disagreeing with the output of its call", func(t *testing.T) {
		f, last := reviewingOn(t)
		published(f, "IC_aloud", manual, verdictBlock(Fail, headB, failItem), last.StartedAt)
		want := "вердикт FAIL на " + headB + " в " + manual + " не подтверждён: вывод вызова " +
			strconv.FormatInt(last.ID, 10) + " называет вердикт PASS на " + headB + ", а не FAIL на " + headB
		if got := f.admit(); got.Admitted || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан с причиной:\n%s", got, want)
		}
	})

	t.Run("confirmed FAIL is stored and holds the merge", func(t *testing.T) {
		f := newFixture(t, 0)
		call := f.reviewingOnB()
		published(f, "IC_fail", manual, verdictBlock(Fail, headB, failItem), call.StartedAt)
		got := f.admit()
		// Открытое замечание раунда 1 остаётся открытым рядом с новым пунктом.
		want := "независимый вердикт reviewer на " + headB + " — FAIL (" + manual + ")\nоткрытый пункт " + commentA +
			"#1\nоткрытый пункт " + manual + "#1"
		if got.Admitted || got.Expected != headB || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан подтверждённым FAIL с причиной:\n%s", got, want)
		}
		reviews := reviewsOf(t, f)
		if len(reviews) != 2 || reviews[1].Verdict != Fail || reviews[1].SHA != headB ||
			reviews[1].CallID != call.ID || reviews[1].CommentID != "IC_fail" || reviews[1].Author != reviewer {
			t.Errorf("Reviews() = %+v; want FAIL на %s от вызова %d с комментарием IC_fail", reviews, headB, call.ID)
		}
		saved, err := f.st.Remarks(ctx, f.attempt.ID)
		if err != nil || len(saved) != 2 || saved[0].Status != Open || saved[1].Status != Open ||
			saved[1].Key != manual+"#1" || saved[1].SHA != headB || saved[1].ReviewID != reviews[1].ID {
			t.Errorf("Remarks() = %+v, %v; want открытое замечание раунда 1 и новый открытый пункт от FAIL", saved, err)
		}
		// Запись создана: повторный вызов читает её и ничего не меняет.
		if again := f.admit(); !reflect.DeepEqual(again, got) {
			t.Errorf("повторный Admit() = %+v; want то же решение", again)
		}
	})

	t.Run("confirmed PASS is stored and judged by its remarks", func(t *testing.T) {
		f := newFixture(t, 0)
		call := f.reviewingOnB()
		published(f, "IC_pass", manual, verdictBlock(Pass, headB, commentA+"#1 | FIXED | исправлено"), call.StartedAt)
		got := f.admit()
		if got.Admitted || joined(got) != "открытый пункт "+commentA+"#1" {
			t.Errorf("Admit() = %+v; want удержан: записанный PASS назвал FIXED без свидетельства", got)
		}
		reviews := reviewsOf(t, f)
		if len(reviews) != 2 || reviews[1].Verdict != Pass || reviews[1].SHA != headB ||
			reviews[1].CallID != call.ID || reviews[1].CommentID != "IC_pass" {
			t.Errorf("Reviews() = %+v; want записанный PASS на %s от вызова %d", reviews, headB, call.ID)
		}
		if saved, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(saved) != 1 || saved[0].Status != Open ||
			!strings.Contains(saved[0].Scenario, "reviewer назвал FIXED без проверяемого свидетельства") {
			t.Errorf("Remarks() = %+v, %v; want запись %s#1 осталась открытой", saved, err, commentA)
		}
	})

	t.Run("confirmed PASS with evidence admits the merge", func(t *testing.T) {
		f := newFixture(t, 0)
		call := f.reviewingOnB()
		published(f, "IC_pass", manual, verdictBlock(Pass, headB, fixedOnB), call.StartedAt)
		if got := f.admit(); !got.Admitted || got.Expected != headB {
			t.Errorf("Admit() = %+v; want допустим после записи подтверждённого PASS", got)
		}
		if reviews := reviewsOf(t, f); len(reviews) != 2 || reviews[1].Verdict != Pass || reviews[1].CommentID != "IC_pass" {
			t.Errorf("Reviews() = %+v; want FAIL на A и записанный PASS на B", reviews)
		}
	})

	t.Run("two confirmed verdicts disagree on the commit", func(t *testing.T) {
		f := newFixture(t, 0)
		call := f.reviewingOnB()
		published(f, "IC_pass", manual, verdictBlock(Pass, headB, fixedOnB), call.StartedAt)
		if got := f.admit(); !got.Admitted {
			t.Fatalf("Admit() = %+v; want допустим до второго вердикта", got)
		}
		const second = prURL + "#issuecomment-32"
		published(f, "IC_again", second, verdictBlock(Fail, headB, failItem), call.StartedAt)
		want := "на " + headB + " расходятся вердикты: PASS (" + manual + ") и FAIL (" + second + ")"
		if got := f.admit(); got.Admitted || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан с причиной:\n%s", got, want)
		}
		// Прежняя запись не заменена, новый пункт не применён.
		if reviews := reviewsOf(t, f); len(reviews) != 2 || reviews[1].Verdict != Pass {
			t.Errorf("Reviews() = %+v; want прежний PASS на %s", reviews, headB)
		}
		if saved, err := f.st.Remarks(ctx, f.attempt.ID); err != nil || len(saved) != 1 {
			t.Errorf("Remarks() = %+v, %v; want одна запись", saved, err)
		}
	})
}

func TestAdmitCountsOnlyAVerdictOfAStoppedCallOfTheReviewer(t *testing.T) {
	ctx := context.Background()
	// replace хранит PASS на B за вызовом call: запись, какой её мог бы оставить не reviewer.
	replace := func(t *testing.T, f *fixture, callID int64) {
		t.Helper()
		pass, err := f.st.Reviews(ctx, f.attempt.ID)
		if err != nil || len(pass) != 2 {
			t.Fatalf("Reviews() = %+v, %v; want FAIL на A и PASS на B", pass, err)
		}
		if _, err := f.st.SaveReview(ctx, store.Review{AttemptID: f.attempt.ID, CallID: callID, Number: 7, SHA: headB,
			Verdict: Pass, CommentID: "IC_BBBB", CommentURL: commentB, Author: reviewer, CreatedAt: pass[1].CreatedAt}); err != nil {
			t.Fatalf("SaveReview() error = %v", err)
		}
	}

	t.Run("record of a developer call", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		developer := f.roles.calls[0]
		replace(t, f, developer.ID)
		want := "PASS на " + headB + " (" + commentB + ") принадлежит вызову " + strconv.FormatInt(developer.ID, 10) +
			` роли "developer" в состоянии "stopped", а не остановленному вызову reviewer`
		if got := f.admit(); got.Admitted || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан с причиной:\n%s", got, want)
		}
	})

	t.Run("record of an active call", func(t *testing.T) {
		f := newFixture(t, 0)
		f.reviewedOn(headB, commentB, fixedOnB)
		active, err := f.st.StartCall(ctx, f.attempt.ID, runner.RoleReviewer, "mark-active")
		if err != nil {
			t.Fatalf("StartCall() error = %v", err)
		}
		replace(t, f, active.ID)
		want := "PASS на " + headB + " (" + commentB + ") принадлежит вызову " + strconv.FormatInt(active.ID, 10) +
			` роли "reviewer" в состоянии "active", а не остановленному вызову reviewer`
		if got := f.admit(); got.Admitted || joined(got) != want {
			t.Errorf("Admit() = %+v; want удержан с причиной:\n%s", got, want)
		}
	})
}

// Пример контракта issue: общий PASS на B при открытом замечании раунда 1 — PR остаётся
// открытым.
func TestAdmitHoldsTheMergeWhenThePassDoesNotNameTheOpenItem(t *testing.T) {
	f := newFixture(t, 0)
	f.openPull(headA)
	f.step()
	f.failOn(headA, commentA)
	f.pushDuringRework(headB)
	f.step()
	f.expectStage(store.StageWaitingPRCI, headB, "")
	result := f.verdictOn(headB, commentB, verdictBlock(Pass, headB))
	f.expectStage(store.StageRework, headB, "с открытым пунктом")
	if result.SHA != headB {
		t.Fatalf("Step() = %+v; want rework на %s", result, headB)
	}
	got := f.admit()
	if got.Admitted || got.Expected != headB || joined(got) != "открытый пункт "+commentA+"#1" {
		t.Errorf("Admit() = %+v; want удержан открытым пунктом раунда 1", got)
	}
}

func TestNewAdmissionRejectsInvalidConfig(t *testing.T) {
	f := newFixture(t, 0)
	valid := AdmissionConfig{Repo: repo, Base: base, Checks: github.Actions("check"), Allowed: []string{"cmd/kilo-man/"},
		Reviewer: reviewer}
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
		{"no reviewer", func(c *AdmissionConfig) { c.Reviewer = "" }},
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
	if reasons := admission.paths([]github.File{{Path: "cmd/kilo-man/main.go"}, {Path: "cmd/kilo-man/x.go"}}); len(reasons) != 0 {
		t.Errorf("paths() внутри разрешённого = %q; want без причин", reasons)
	}
	if reasons := admission.paths([]github.File{{Path: "cmd/kilo-man-other/x.go"}, {Path: "docs/dev/note.md"}}); len(reasons) != 1 ||
		reasons[0] != "файлы вне разрешённых путей: cmd/kilo-man-other/x.go, docs/dev/note.md" {
		t.Errorf("paths() вне разрешённого = %q; want оба файла в одной причине", reasons)
	}
	none, err := NewAdmission(f.st, f.gh, AdmissionConfig{Repo: repo, Base: base, Checks: github.Actions("check"),
		Reviewer: reviewer})
	if err != nil {
		t.Fatalf("NewAdmission() без разрешённых путей error = %v", err)
	}
	if reasons := none.paths([]github.File{{Path: "cmd/kilo-man/main.go"}}); len(reasons) != 1 {
		t.Errorf("paths() без разрешённых путей = %q; want файл вне разрешённых", reasons)
	}
}
