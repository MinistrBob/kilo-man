package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// These are the commits of the pull request of the tests of the merge of a registered project,
// and the answer of GitHub about the files it changes: one file inside the allowed paths.
const (
	policyHead  = "bbbb000000000000000000000000000000000000"
	policyBase  = "cccc000000000000000000000000000000000000"
	policyMerge = "dddd000000000000000000000000000000000000"
	plainFiles  = `[{"filename":"cmd/kilo-man/main.go","status":"modified"}]`
)

// reviewedProject registers the project under root with its policy — the manual defaults, so
// that human.pr is on and the owner MinistrBob decides — and prepares the task as TestMergeCommand
// does: the pull request 7 is saved on the commit, the PASS of the reviewer is bound to the
// stopped call of the reviewer, and the attempt stands in the reviewed stage. It returns the
// database and the identifier of the task.
func reviewedProject(t *testing.T, root string) (string, int64) {
	t.Helper()
	db, task, _ := registeredProject(t, root, withPolicy(`"reviewer": "reviewer-bot"`,
		`"reviewer": "reviewer-bot", "owner": "MinistrBob"`))
	attempt := attemptOf(t, db, task).ID
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	ctx := context.Background()
	if err := st.ReleaseSlot(ctx, attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if err := st.SavePullRequest(ctx, store.PullRequest{AttemptID: attempt, Number: 7, Repo: "example/tp",
		HeadBranch: "feature/11-with-policy", BaseBranch: "develop", HeadSHA: policyHead, BaseSHA: policyBase,
		URL: "https://github.com/example/tp/pull/7"}); err != nil {
		t.Fatalf("SavePullRequest() error = %v", err)
	}
	call, err := st.StartCall(ctx, attempt, "reviewer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall(reviewer) error = %v", err)
	}
	call.State = store.CallStopped
	if err := st.FinishCall(ctx, call); err != nil {
		t.Fatalf("FinishCall() error = %v", err)
	}
	if call, err = st.Call(ctx, call.ID); err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if _, err := st.SaveReview(ctx, store.Review{AttemptID: attempt, CallID: call.ID, Number: 7, SHA: policyHead,
		Verdict: dispatch.Pass, CommentID: "IC_1", CommentURL: "https://github.com/example/tp/pull/7#issuecomment-21",
		Author: "reviewer-bot", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("SaveReview() error = %v", err)
	}
	if _, err := st.SetStage(ctx, attempt, store.StageReviewed, "reviewer: PASS на "+policyHead, policyHead, 0, ""); err != nil {
		t.Fatalf("SetStage(reviewed) error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return db, task
}

// TestRegisteredProjectMergesAfterTheApprovalAndTouchesNoProductionPath leads the merge of a task
// of a registered project through the CLI with the policy as the manual defaults give it —
// human.pr on. The merge step asks for the approval of the owner and sends no request of the
// merge; the step of the dispatcher reads the approval in the discussion of the pull request; the
// next merge step repeats the admission and sends the request with the approved HEAD alone. The
// eighth criterion of the admission: over the whole flow GitHub gets no request by a path able to
// start the deployment to production — a reference, a tag or a release —, and the only writes
// are the label of the wait on and off and the merge of the pull request. After the merge the
// checks of the push to the working branch pass, and the task waits for the owner to close its
// issue (human.close_issue on): the label and the notice again, no request of the closing, and
// the event of the closing completes the task. A pull request based
// on the release branch is held and never merged: the merge into main is not the step's to take.
func TestRegisteredProjectMergesAfterTheApprovalAndTouchesNoProductionPath(t *testing.T) {
	var remote struct {
		paths  []string
		merges []string
		merged bool
		answer string // the discussion of the pull request; empty while the owner has not answered
		base   string
		files  string // the answer about the changed files of the pull request
		closed bool   // the owner closed the issue of the task after the result
	}
	remote.base = "develop"
	remote.files = plainFiles
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.paths = append(remote.paths, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
			sent, _ := io.ReadAll(r.Body)
			remote.merges = append(remote.merges, string(sent))
			remote.merged = true
			io.WriteString(w, `{"sha":"`+policyMerge+`","merged":true,"message":"Pull Request successfully merged"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			io.WriteString(w, `[{"name":"status:needs-human"}]`)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/repos/example/tp":
			io.WriteString(w, `{"id":123,"node_id":"R_kgDOB","full_name":"example/tp"}`)
		case r.URL.Path == "/repos/example/tp/pulls/7":
			state, merged := "open", "false"
			if remote.merged {
				state, merged = "closed", "true"
			}
			io.WriteString(w, `{"id":1,"node_id":"PR_kwD","number":7,"state":"`+state+`","merged":`+merged+
				`,"merge_commit_sha":"`+policyMerge+`","html_url":"https://github.com/example/tp/pull/7","head":{"ref":"`+
				"feature/11-with-policy"+`","sha":"`+policyHead+`"},"base":{"ref":"`+remote.base+`","sha":"`+policyBase+`"}}`)
		case r.URL.Path == "/repos/example/tp/issues/7/comments":
			if remote.answer == "" {
				io.WriteString(w, `[]`)
			} else {
				io.WriteString(w, remote.answer)
			}
		case r.URL.Path == "/repos/example/tp/pulls/7/reviews":
			io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/example/tp/pulls/7/commits":
			io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/example/tp/pulls/7/files":
			io.WriteString(w, remote.files)
		case r.URL.Path == "/repos/example/tp/branches/develop":
			io.WriteString(w, `{"name":"develop","commit":{"sha":"`+policyBase+`"}}`)
		case r.URL.Path == "/repos/example/tp/issues/11":
			// The state of the issue: open, or closed as completed once the owner closed it.
			state, reason := "open", ""
			if remote.closed {
				state, reason = "closed", `,"state_reason":"completed"`
			}
			io.WriteString(w, `{"id":456,"node_id":"I_11","number":11,"title":"Мерж","body":"## Критерии приёмки","state":"`+
				state+`"`+reason+`,"html_url":"https://github.com/example/tp/issues/11"}`)
		case r.URL.Path == "/repos/example/tp/issues/11/events":
			// The history of the issue carries the closing of the owner, after the result.
			if remote.closed {
				io.WriteString(w, `[{"node_id":"CE_1","event":"closed","actor":{"login":"MinistrBob"},"created_at":"`+
					time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}]`)
				return
			}
			io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/example/tp/actions/runs":
			switch {
			case r.URL.Query().Get("event") == "pull_request":
				io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":1,"event":"pull_request","head_branch":`+
					`"feature/11-with-policy","head_sha":"`+policyHead+`"}]}`)
			case remote.merged:
				io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":2,"event":"push","head_branch":"develop",`+
					`"head_sha":"`+policyMerge+`"}]}`)
			default:
				io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			io.WriteString(w, `{"total_count":1,"jobs":[{"id":1,"name":"check","status":"completed","conclusion":"success",`+
				`"html_url":""}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer server.Close()
	t.Setenv(githubAPIEnv, server.URL)

	merge := func(db string, task int64) dispatch.MergeResult {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"merge", "--db", db, "--task", strconv.FormatInt(task, 10)}, &stdout, &stderr)
		var result dispatch.MergeResult
		if code != 0 || json.Unmarshal(stdout.Bytes(), &result) != nil {
			t.Fatalf("merge() = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
		}
		return result
	}
	step := func(db string, task int64, root string) dispatch.Result {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"dispatch", "--db", db, "--task", strconv.FormatInt(task, 10), "--repo", "tp",
			"--worktree", filepath.Join(root, "issue-11"), "--branch", "feature/11", "--spec", "spec",
			"--model", "provider/model"}, &stdout, &stderr)
		var result dispatch.Result
		if code != 0 || json.Unmarshal(stdout.Bytes(), &result) != nil {
			t.Fatalf("dispatch() = %d, stdout = %q, stderr = %q; want JSON результата", code, stdout.String(), stderr.String())
		}
		return result
	}
	// writes returns the requests that change something on GitHub, in their order, and fails on a
	// request by a path able to start the deployment to production.
	writes := func() []string {
		t.Helper()
		var sent []string
		for _, path := range remote.paths {
			for _, able := range []string{"git/refs", "/releases", "/tags"} {
				if strings.Contains(path, able) {
					t.Errorf("GitHub получил запрос %q; want до M6-03 ничего способного запустить прод-деплой: тег, релиз, ссылка", path)
				}
			}
			if strings.HasPrefix(path, "PUT ") || strings.HasPrefix(path, "POST ") || strings.HasPrefix(path, "PATCH ") ||
				strings.HasPrefix(path, "DELETE ") {
				sent = append(sent, path)
			}
		}
		return sent
	}

	t.Run("merged after the approval of the owner", func(t *testing.T) {
		root := t.TempDir()
		db, task := reviewedProject(t, root)

		// human.pr включён: шаг мержа спрашивает одобрения и не отправляет запрос мержа.
		asked := merge(db, task)
		if asked.Stage != store.StageNeedsHuman || asked.SHA != policyHead || asked.Merge != "" || asked.Admission == nil ||
			!asked.Admission.Admitted || asked.Admission.Expected != policyHead || len(remote.merges) != 0 ||
			!strings.Contains(asked.Reason, "нужно одобрение владельца (human.pr = true, политика ") {
			t.Fatalf("merge() = %+v, запросы %+v; want needs-human с обращением о мерже PR #7 на %s и без запроса",
				asked, remote.merges, policyHead)
		}
		if got := writes(); !reflect.DeepEqual(got, []string{"POST /repos/example/tp/issues/11/labels"}) {
			t.Errorf("записи в GitHub = %q; want только метка status:needs-human на задаче", got)
		}
		remote.paths = nil

		// Шаг диспетчера читает обсуждение PR: без ответа ожидание стоит.
		if quiet := step(db, task, root); quiet.Stage != store.StageNeedsHuman ||
			!strings.Contains(quiet.Cause, "нет ответа на обращение 1") {
			t.Errorf("dispatch() без ответа = %+v; want needs-human с причиной без ответа", quiet)
		}
		if got := writes(); len(got) != 0 {
			t.Errorf("записи в GitHub без ответа = %q; want ничего", got)
		}

		// Владелец одобряет HEAD в обсуждении PR: метка снята, попытка вернулась в reviewed.
		remote.answer = `[{"id":31,"node_id":"IC_31","user":{"login":"MinistrBob"},"body":"kilo-man decision: 1 approve ` +
			policyHead + `","html_url":"https://github.com/example/tp/pull/7#issuecomment-31","created_at":"` +
			time.Now().Add(2*time.Minute).UTC().Format(time.RFC3339) + `"}]`
		decided := step(db, task, root)
		if decided.Stage != store.StageReviewed || decided.SHA != policyHead ||
			!strings.HasPrefix(decided.Reason, "решение MinistrBob: одобрен мерж PR #7 на "+policyHead+" (") {
			t.Fatalf("dispatch() с одобрением = %+v; want reviewed с решением владельца", decided)
		}
		if got := writes(); !reflect.DeepEqual(got, []string{"DELETE /repos/example/tp/issues/11/labels/status:needs-human"}) {
			t.Errorf("записи в GitHub с одобрением = %q; want только снятие метки", got)
		}
		remote.paths = nil

		// Шаг мержа повторяет допуск и отправляет один запрос с одобренным HEAD; CI push прошёл:
		// результат подтверждён, задача ждёт закрытия issue владельцем (human.close_issue включён) —
		// метка и обращение вида close, без запроса закрытия.
		waiting := merge(db, task)
		if waiting.Stage != store.StageNeedsHuman || waiting.SHA != policyHead || waiting.Merge != policyMerge ||
			waiting.Admission == nil || !waiting.Admission.Admitted ||
			!strings.Contains(waiting.Reason, "нужно закрытие issue владельцем (human.close_issue = true, политика ") {
			t.Errorf("merge() после одобрения = %+v; want needs-human: вопрос о закрытии issue после результата на %s",
				waiting, policyMerge)
		}
		if want := []string{`{"sha":"` + policyHead + `","merge_method":"merge"}`}; !reflect.DeepEqual(remote.merges, want) {
			t.Errorf("запросы мержа = %q; want %q: ожидаемый HEAD и метод, без обхода правил ветки", remote.merges, want)
		}
		if got := writes(); !reflect.DeepEqual(got, []string{"PUT /repos/example/tp/pulls/7/merge",
			"POST /repos/example/tp/issues/11/labels"}) {
			t.Errorf("записи в GitHub за шаг мержа = %q; want запрос мержа PR и метка ожидания закрытия", got)
		}
		if attempt := attemptOf(t, db, task); attempt.Stage != store.StageNeedsHuman || attempt.MergeSHA != policyMerge {
			t.Errorf("попытка = %+v; want needs-human с коммитом мержа %s", attempt, policyMerge)
		}
		remote.paths = nil

		// Владелец закрывает issue после результата: событие закрытия отвечает на обращение, метка
		// снята, шаг диспетчера завершает задачу.
		remote.closed = true
		done := step(db, task, root)
		if done.Stage != store.StageDone || done.SHA != policyHead ||
			!strings.HasPrefix(done.Reason, "issue #11 закрыта после результата на "+policyMerge+": событие CE_1 в ") {
			t.Errorf("dispatch() после закрытия issue = %+v; want done по событию закрытия", done)
		}
		if got := writes(); !reflect.DeepEqual(got, []string{"DELETE /repos/example/tp/issues/11/labels/status:needs-human"}) {
			t.Errorf("записи в GitHub за шаг закрытия = %q; want только снятие метки", got)
		}
		if attempt := attemptOf(t, db, task); attempt.Stage != store.StageDone || attempt.MergeSHA != policyMerge {
			t.Errorf("попытка = %+v; want %s с коммитом мержа %s", attempt, store.StageDone, policyMerge)
		}
		remote.closed = false
	})

	t.Run("a pull request to the release branch is held", func(t *testing.T) {
		root := t.TempDir()
		db, task := reviewedProject(t, root)
		remote.paths, remote.merges, remote.merged, remote.answer, remote.base = nil, nil, false, "", "main"
		remote.files = plainFiles
		held := merge(db, task)
		if held.Stage != store.StageReviewed || held.SHA != policyHead || held.Merge != "" || held.Admission == nil ||
			held.Admission.Admitted || len(held.Admission.Reasons) != 1 ||
			held.Admission.Reasons[0] != `база PR #7 — "main", а не рабочая ветка "develop"` {
			t.Errorf("merge() с базой main = %+v; want удержан: мерж в релизную ветку — не шаг допуска", held)
		}
		if got := writes(); len(got) != 0 || len(remote.merges) != 0 {
			t.Errorf("записи в GitHub = %q, запросы мержа %q; want ничего: удержанный мерж не пишет", got, remote.merges)
		}
	})

	t.Run("a renamed gate file waits for the approval", func(t *testing.T) {
		// The first remark of the review of PR #110: the adapter reads the former name of a renamed
		// file, and the admission judges it as the gate it takes the file away from.
		root := t.TempDir()
		db, task := reviewedProject(t, root)
		remote.paths, remote.merges, remote.merged, remote.answer, remote.base = nil, nil, false, "", "develop"
		remote.files = `[{"filename":"cmd/kilo-man/AGENTS.md","previous_filename":"AGENTS.md","status":"renamed"}]`
		asked := merge(db, task)
		if asked.Stage != store.StageNeedsHuman || asked.SHA != policyHead || asked.Merge != "" || asked.Admission == nil ||
			asked.Admission.Admitted || len(remote.merges) != 0 ||
			!strings.Contains(asked.Reason, "нужно отдельное одобрение владельца (human.protected = true, политика ") ||
			!strings.Contains(asked.Reason, "AGENTS.md → cmd/kilo-man/AGENTS.md") {
			t.Errorf("merge() = %+v, запросы %+v; want needs-human: переименование файла гейта замечено по прежнему имени",
				asked, remote.merges)
		}
		if got := writes(); !reflect.DeepEqual(got, []string{"POST /repos/example/tp/issues/11/labels"}) {
			t.Errorf("записи в GitHub = %q; want только метка status:needs-human на задаче", got)
		}
		remote.files = plainFiles
	})
}
