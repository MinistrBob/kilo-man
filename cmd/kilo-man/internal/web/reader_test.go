package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The commits of the fixed database: the HEAD of the pull requests, the commit of the merge and
// the page of the job of the check that started.
const (
	head     = "bbbb000000000000000000000000000000000000"
	mergeSHA = "dddd000000000000000000000000000000000000"
	jobURL   = "https://github.com/example/tp/actions/runs/1/job/2"
)

// plan is the body of an issue the plan of the milestone M1 published.
const plan = "<!-- kilo-man-plan:M1 -->\n\n## Цель\n\nПоказать стадию задачи.\n"

// hostile is markup inside the data of the coordinator: a page shows it as text and never as
// a tag.
const hostile = " <script>alert(1)</script>"

// title15 is the title of the issue of task 15 and wait15 the reason of its wait, both with
// the markup.
const (
	title15 = "Задача 15" + hostile
	wait15  = "новый цикл проверок: HEAD " + head + hostile
)

// wait17 is the reason task 17 waits for the decision of the owner, and question17 what the
// owner is asked there, both with the markup.
const (
	wait17     = "две правки оставили ошибку повторного импорта" + hostile
	question17 = "При совпадении идентификатора обновлять существующий план или пропускать запись?" + hostile
)

// waitingStore fills a database as fixedStore does and makes task 17 wait for the decision of
// the owner: the stage of the wait with its reason and the open notice of the attempt. It
// returns the store with the path of its database.
func waitingStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	st, path := fixedStore(t)
	ctx := context.Background()
	if _, _, err := st.WaitForDecision(ctx, store.Notice{RepoID: "R", AttemptID: 3, Kind: "exception", Object: "issue 17",
		Version: head, Reason: wait17, Question: question17, Options: []store.Option{
			{Action: "approve", Title: "Продолжить"}, {Action: "reject", Title: "Прекратить"}}, Number: 17,
		Discussion: "https://github.com/example/tp/issues/17", PolicyVersion: "policy-1"}); err != nil {
		t.Fatalf("WaitForDecision(17) error = %v", err)
	}
	if _, err := st.SetStage(ctx, 3, store.StageNeedsHuman, wait17, head, 0, ""); err != nil {
		t.Fatalf("SetStage(needs-human) error = %v", err)
	}
	return st, path
}

// fixedStore fills a database with the state the tests read and returns it with its path.
func fixedStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kilo-man.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	fillStore(t, st)
	return st, path
}

// policyText is a valid policy of the project example/tp: the repository, the branches develop and
// main, one check of Actions, the allowed path cmd/ and the reviewer. A policy of another project
// is policyOf.
const policyText = `{
  "repo": "example/tp",
  "branches": {"working": "develop", "release": "main"},
  "checks": [{"source": "github-actions", "name": "ci"}],
  "paths": ["cmd/"],
  "reviewer": "reviewer-login"
}`

// policyOf writes a valid policy of the project name to policy/<file> in the directory of the
// database at db — the path policyPathOf names — and returns the path: the repository is the
// name, the rest is as in policyText. The panel reads the file of the policy of a registered
// project — to mark the project in the tree of the navigation and to show its settings (M2-40) —,
// so a project of the fixtures has a valid policy unless a test replaces the file.
func policyOf(t *testing.T, db, name, file string) string {
	t.Helper()
	path := policyPathOf(db, file)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatalf("каталог политик: %v", err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(policyText, `"example/tp"`, `"`+name+`"`, 1)), 0600); err != nil {
		t.Fatalf("файл политики %s: %v", path, err)
	}
	return path
}

// policyPathOf is the path of the file of a policy the fixtures write: policy/<file> next to the
// database at db — inside the directory of the data, where the service web can read it.
func policyPathOf(db, file string) string {
	return filepath.Join(filepath.Dir(db), "policy", file)
}

// fillStore is the fixed state. The project example/tp is registered for the repository R of the
// tasks with the file of a valid policy next to the database (policyOf). Task 15 waits for the
// checks of its pull request after an interrupted and continued rework and has a running call of
// the reviewer; the stopped call of the developer carries the data that must not reach the owner.
// Task 16 is merged and waits for the checks of the push to develop on the commit of the merge.
// Task 17 has no milestone and holds no slot: two of the three slots are busy. Task 18 is only
// connected: no attempt was ever reserved for it, so it stands in the queue.
func fillStore(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.RegisterProject(ctx, store.Project{RepoID: "R", Name: tpName,
		PolicyPath: policyOf(t, st.Path(), tpName, "tp.json")}); err != nil {
		t.Fatalf("RegisterProject(%s) error = %v", tpName, err)
	}
	reserve := func(number int, body string) store.Reservation {
		t.Helper()
		title := "Задача " + strconv.Itoa(number)
		if number == 15 {
			title = title15
		}
		link := "https://github.com/example/tp/issues/" + strconv.Itoa(number)
		reserved, err := st.Reserve(ctx, github.Issue{RepoID: "R", IssueID: "I_" + strconv.Itoa(number), Number: number,
			Title: title, Body: body, URL: link}, 3)
		if err != nil {
			t.Fatalf("Reserve(%d) error = %v", number, err)
		}
		return reserved
	}
	waiting, merged, plain := reserve(15, plan), reserve(16, plan), reserve(17, "Без вехи")
	if _, err := st.SaveTask(ctx, github.Issue{RepoID: "R", IssueID: "I_18", Number: 18,
		Title: "Подключена, но не выдана", Body: "Тело", URL: "https://github.com/example/tp/issues/18"}); err != nil {
		t.Fatalf("SaveTask(18) error = %v", err)
	}
	savePull := func(reserved store.Reservation, number int, branch string) {
		t.Helper()
		link := "https://github.com/example/tp/pull/" + strconv.Itoa(number)
		pull := store.PullRequest{AttemptID: reserved.Attempt.ID, Number: number, Repo: "example/tp",
			HeadBranch: branch, BaseBranch: "develop", HeadSHA: head, BaseSHA: "cccc0000", URL: link}
		if err := st.SavePullRequest(ctx, pull); err != nil {
			t.Fatalf("SavePullRequest(%d) error = %v", number, err)
		}
	}
	savePull(waiting, 35, "feature/15-owner-web-panel")
	savePull(merged, 36, "feature/14-merge-and-target-ci")
	attempt := waiting.Attempt.ID
	lost, err := st.StartCall(ctx, attempt, "developer", "mark-1")
	if err != nil {
		t.Fatalf("StartCall(developer) error = %v", err)
	}
	lost.State, lost.Session, lost.Output, lost.Err = store.CallStopped, "ses_secret_1",
		"/var/log/kilo-man/call-1.log", "секретный текст ошибки"
	if err := st.FinishCall(ctx, lost); err != nil {
		t.Fatalf("FinishCall(developer) error = %v", err)
	}
	if _, err := st.Interrupt(ctx, attempt, lost.ID, "вызов доработки 1 developer прерван перезапуском КМ"); err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	if _, err := st.Resume(ctx, attempt, "", "доработка 1 продолжена, HEAD PR не изменился", "", lost.ID, "developer"); err != nil {
		t.Fatalf("Resume() error = %v", err)
	}
	if _, err := st.SetStage(ctx, attempt, store.StageWaitingPRCI, wait15, head, lost.ID, "developer"); err != nil {
		t.Fatalf("SetStage(waiting-pr-ci) error = %v", err)
	}
	if err := st.SaveCheck(ctx, store.Check{AttemptID: attempt, Number: 35, Repo: "example/tp",
		Branch: "feature/15-owner-web-panel", Event: github.EventPullRequest, SHA: head, State: github.CIPending,
		Detail: `[{"name":"check","state":"pending","status":"in_progress","conclusion":"","url":""},` +
			`{"name":"lint","state":"success","status":"completed","conclusion":"success","url":"` + jobURL + `"}]`}); err != nil {
		t.Fatalf("SaveCheck(PR) error = %v", err)
	}
	if _, err := st.StartCall(ctx, attempt, "reviewer", "mark-2"); err != nil {
		t.Fatalf("StartCall(reviewer) error = %v", err)
	}
	if _, err := st.Merged(ctx, merged.Attempt.ID, mergeSHA, store.StageTargetCI,
		"Ожидание CI в develop на "+mergeSHA+": PR #36 слит с HEAD "+head, head); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if err := st.SaveCheck(ctx, store.Check{AttemptID: merged.Attempt.ID, Number: 36, Repo: "example/tp",
		Branch: "develop", Event: github.EventPush, SHA: mergeSHA, State: github.CIPending,
		Detail: `[{"name":"check","state":"pending","status":"queued","conclusion":"","url":""}]`}); err != nil {
		t.Fatalf("SaveCheck(push) error = %v", err)
	}
	if err := st.ReleaseSlot(ctx, plain.Attempt.ID); err != nil {
		t.Fatalf("ReleaseSlot(17) error = %v", err)
	}
}

// The tasks 7 of the fixture of two projects: the same number in each project and without a
// project, with titles that differ.
const (
	tp7Title    = "Задача 7 ТП"
	km7Title    = "Задача 7 КМ"
	loose7Title = "Задача 7 без проекта"
)

// projectsStore fills the database as fixedStore does and brings it to the fixture of two
// projects with a task without a project: the second project MinistrBob/kilo-man — the
// repository R2, the first by name — gets task 7 reserved with a current run of the developer
// and the milestone M2 of its body, and a valid policy of its own next to the database (policyOf);
// example/tp gets task 7 too, only connected; and task 7 without a project belongs to a
// repository no project names. It returns the store with the path of its database.
func projectsStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	st, path := fixedStore(t)
	ctx := context.Background()
	if _, err := st.RegisterProject(ctx, store.Project{RepoID: "R2", Name: kmName,
		PolicyPath: policyOf(t, path, kmName, "km.json")}); err != nil {
		t.Fatalf("RegisterProject(%s) error = %v", kmName, err)
	}
	issue := func(repo, name, title, body string) github.Issue {
		return github.Issue{RepoID: repo, IssueID: "I_7_" + repo, Number: 7, Title: title, Body: body,
			URL: "https://github.com/" + name + "/issues/7"}
	}
	if _, err := st.SaveTask(ctx, issue("R", tpName, tp7Title, "Тело")); err != nil {
		t.Fatalf("SaveTask(7 ТП) error = %v", err)
	}
	other, err := st.Reserve(ctx, issue("R2", kmName, km7Title, "<!-- kilo-man-plan:M2 -->\n\n## Цель\n\nПоказать проект в панели.\n"), 3)
	if err != nil {
		t.Fatalf("Reserve(7 КМ) error = %v", err)
	}
	if _, err := st.StartCall(ctx, other.Attempt.ID, "developer", "mark-3"); err != nil {
		t.Fatalf("StartCall(developer) error = %v", err)
	}
	if _, err := st.SaveTask(ctx, issue("R_loose", "example/loose", loose7Title, "Тело")); err != nil {
		t.Fatalf("SaveTask(7 без проекта) error = %v", err)
	}
	return st, path
}

// tpScope is the scope of the project of the fixed database.
var tpScope = Scope{Project: tpName}

// readerOf returns the reader of the database at path with the limit of three slots, the owner of
// the fixtures as the author of the journal of the settings.
func readerOf(path string) *Reader {
	return New(NewSource(path), 3, nil, owner)
}

// syncOf returns the freshness the reader computes from the database now.
func syncOf(t *testing.T, reader *Reader) Sync {
	t.Helper()
	overview, _, err := reader.Overview(context.Background(), tpScope, Filter{})
	if err != nil {
		t.Fatalf("Overview() error = %v", err)
	}
	return overview.Sync
}

func TestOverviewReadsTheStoredState(t *testing.T) {
	_, path := fixedStore(t)
	overview, tree, err := readerOf(path).Overview(context.Background(), tpScope, Filter{})
	if err != nil {
		t.Fatalf("Overview() error = %v", err)
	}
	if overview.Sync.Syncing || !overview.Sync.LastOK.IsZero() || overview.Sync.Failure != nil ||
		!overview.Sync.LastKnown {
		t.Errorf("Sync = %+v; want без сверки в ходу, без успешной сверки и с последними известными", overview.Sync)
	}
	// Дерево навигации прочитано тем же соединением: проект фикстуры со своими четырьмя задачами, без задач без проекта.
	if want := (Tree{Projects: []Project{{Name: tpName, RepoID: "R", Tasks: 4}}, Project: tpName}); !reflect.DeepEqual(tree, want) {
		t.Errorf("дерево = %+v; want %+v", tree, want)
	}
	if overview.Milestone != "M1" || !reflect.DeepEqual(overview.Milestones, []string{"M1"}) {
		t.Errorf("веха = %q, вехи = %q; want активная M1 и список [M1]", overview.Milestone, overview.Milestones)
	}
	if overview.Slots != (Slots{Limit: 3, Busy: 2, Free: 1}) {
		t.Errorf("Slots = %+v; want 3, занято 2, свободно 1", overview.Slots)
	}
	if len(overview.Runs) != 1 || overview.Runs[0].Role != "reviewer" || overview.Runs[0].State != store.CallActive ||
		overview.Runs[0].Number != 15 || overview.Runs[0].Title != title15 || overview.Runs[0].TaskID != 1 ||
		overview.Runs[0].CallID != 2 || overview.Runs[0].StartedAt.IsZero() || !overview.Runs[0].FinishedAt.IsZero() {
		t.Errorf("Runs = %+v; want работающий вызов reviewer задачи 15", overview.Runs)
	}
	if len(overview.Tasks) != 4 {
		t.Fatalf("Tasks = %+v; want четыре задачи", overview.Tasks)
	}
	// По умолчанию — свежие сверху; в фикстуре время появления идёт по номеру.
	if got := issueNumbers(overview.Tasks); !reflect.DeepEqual(got, []int{18, 17, 16, 15}) {
		t.Errorf("Tasks = %v; want свежие сверху — 18, 17, 16, 15", got)
	}
	byNumber := map[int]TaskRow{}
	for _, row := range overview.Tasks {
		byNumber[row.Number] = row
	}
	first, second, third, connected := byNumber[15], byNumber[16], byNumber[17], byNumber[18]
	if first.Number != 15 || first.URL != "https://github.com/example/tp/issues/15" || first.Milestone != "M1" ||
		first.Stage != store.StageWaitingPRCI || first.Reason != wait15 || first.SHA != head ||
		first.Pull != 35 || first.PullURL != "https://github.com/example/tp/pull/35" || first.ChangedAt.IsZero() {
		t.Errorf("задача 15 = %+v; want ожидание CI в PR с PR #35", first)
	}
	if second.Stage != store.StageTargetCI || second.Pull != 36 || second.SHA != head {
		t.Errorf("задача 16 = %+v; want ожидание CI в целевой ветке", second)
	}
	if third.Stage != store.StageDeveloping || third.Milestone != "" || third.Pull != 0 || third.ChangedAt.IsZero() {
		t.Errorf("задача 17 = %+v; want выполнение без вехи и PR", third)
	}
	if connected.Number != 18 || connected.Stage != "" || connected.Pull != 0 || !connected.ChangedAt.IsZero() ||
		connected.TaskID != 4 || connected.Title != "Подключена, но не выдана" {
		t.Errorf("задача 18 = %+v; want задача без попытки в очереди", connected)
	}
}

func TestOverviewFiltersByMilestoneAndStage(t *testing.T) {
	_, path := fixedStore(t)
	reader := readerOf(path)
	for _, tc := range []struct {
		name   string
		filter Filter
		want   []int
	}{
		{name: "milestone", filter: Filter{Milestone: "M1"}, want: []int{16, 15}},
		{name: "stage after merge", filter: Filter{Stage: store.StageTargetCI}, want: []int{16}},
		{name: "stage in pull request", filter: Filter{Stage: store.StageWaitingPRCI}, want: []int{15}},
		{name: "stage developing", filter: Filter{Stage: store.StageDeveloping}, want: []int{17}},
		{name: "stage without attempt", filter: Filter{Stage: Queue}, want: []int{18}},
		{name: "both", filter: Filter{Milestone: "M1", Stage: store.StageWaitingPRCI}, want: []int{15}},
		{name: "unknown milestone", filter: Filter{Milestone: "M2"}, want: []int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overview, _, err := reader.Overview(context.Background(), tpScope, tc.filter)
			if err != nil {
				t.Fatalf("Overview(%+v) error = %v", tc.filter, err)
			}
			var numbers []int
			for _, row := range overview.Tasks {
				numbers = append(numbers, row.Number)
			}
			if len(numbers) != len(tc.want) || (len(tc.want) > 0 && !reflect.DeepEqual(numbers, tc.want)) ||
				overview.Filter != tc.filter {
				t.Errorf("Tasks = %v, фильтр = %+v; want %v", numbers, overview.Filter, tc.want)
			}
			if tc.filter.Milestone != "" && overview.Milestone != tc.filter.Milestone {
				t.Errorf("веха = %q; want выбранная фильтром %q", overview.Milestone, tc.filter.Milestone)
			}
		})
	}
}

// appeared is the time of the appearance of the tasks of the fixed database for the tests of
// the order, by the number of the issue: the time does not follow the number — #16 appeared
// the last, #18 before it, #17 next and #15 before all.
var appeared = map[int]string{
	15: "2026-12-26T10:00:00Z",
	16: "2026-12-26T10:05:00Z",
	17: "2026-12-26T10:01:00Z",
	18: "2026-12-26T10:03:00Z",
}

// issueNumbers returns the numbers of the issues of the rows in their order.
func issueNumbers(rows []TaskRow) []int {
	var numbers []int
	for _, row := range rows {
		numbers = append(numbers, row.Number)
	}
	return numbers
}

// TestOverviewOrdersTheTasksByTheirAppearance covers the order of the list: without Sort and
// with an empty or unknown one the tasks go by the time of their appearance in the database,
// the newest first — #18, a task without an attempt, among the others —, and with SortNumber
// by the number of the issue. The filters of the milestone and the stage keep the order, and
// every row carries the time of its appearance.
func TestOverviewOrdersTheTasksByTheirAppearance(t *testing.T) {
	_, path := fixedStore(t)
	retime(t, path, appeared)
	reader := readerOf(path)
	for _, tc := range []struct {
		name   string
		filter Filter
		want   []int
	}{
		{name: "no sort", filter: Filter{}, want: []int{16, 18, 17, 15}},
		{name: "newest", filter: Filter{Sort: SortNewest}, want: []int{16, 18, 17, 15}},
		{name: "other sort", filter: Filter{Sort: "other"}, want: []int{16, 18, 17, 15}},
		{name: "number", filter: Filter{Sort: SortNumber}, want: []int{15, 16, 17, 18}},
		{name: "milestone", filter: Filter{Milestone: "M1"}, want: []int{16, 15}},
		{name: "milestone by number", filter: Filter{Milestone: "M1", Sort: SortNumber}, want: []int{15, 16}},
		{name: "queue", filter: Filter{Stage: Queue}, want: []int{18}},
		{name: "stage in the milestone", filter: Filter{Milestone: "M1", Stage: store.StageWaitingPRCI}, want: []int{15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overview, _, err := reader.Overview(context.Background(), tpScope, tc.filter)
			if err != nil {
				t.Fatalf("Overview(%+v) error = %v", tc.filter, err)
			}
			if got := issueNumbers(overview.Tasks); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Tasks = %v; want %v", got, tc.want)
			}
			for _, row := range overview.Tasks {
				want, err := time.Parse(time.RFC3339Nano, appeared[row.Number])
				if err != nil || !row.CreatedAt.Equal(want) {
					t.Errorf("задача %d: CreatedAt = %v; want %s из tasks.created_at", row.Number, row.CreatedAt,
						appeared[row.Number])
				}
			}
		})
	}
}

// TestOverviewBreaksTheTiesByNumberAndTask covers the ties: the tasks that appeared at the same
// time go by the number of the issue, the greater first, and the tasks with the same number —
// two issues of one number in one project — by the identifier of the task; in the order by
// number both are ascending. So the order does not depend on the one the rows came from the
// database in.
func TestOverviewBreaksTheTiesByNumberAndTask(t *testing.T) {
	_, path := fixedStore(t)
	retime(t, path, map[int]string{15: "2026-12-26T10:00:00Z", 16: "2026-12-26T10:00:00Z",
		17: "2026-12-26T09:00:00Z", 18: "2026-12-26T10:00:00Z"})
	db := connect(t, path)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO tasks (repo_id, issue_id, number, title, body, url, created_at, updated_at)
		VALUES ('R', 'I_16_again', 16, 'Задача 16 повторно', '', '', '2026-12-26T10:00:00Z', '2026-12-26T10:00:00Z')`); err != nil {
		t.Fatalf("вставка второй задачи 16: %v", err)
	}
	reader := readerOf(path)
	for _, tc := range []struct {
		sort    string
		numbers []int
		taskIDs []int64
	}{
		{sort: SortNewest, numbers: []int{18, 16, 16, 15, 17}, taskIDs: []int64{4, 5, 2, 1, 3}},
		{sort: SortNumber, numbers: []int{15, 16, 16, 17, 18}, taskIDs: []int64{1, 2, 5, 3, 4}},
	} {
		overview, _, err := reader.Overview(context.Background(), tpScope, Filter{Sort: tc.sort})
		if err != nil {
			t.Fatalf("Overview(Sort %q) error = %v", tc.sort, err)
		}
		var numbers []int
		var taskIDs []int64
		for _, row := range overview.Tasks {
			numbers, taskIDs = append(numbers, row.Number), append(taskIDs, row.TaskID)
		}
		if !reflect.DeepEqual(numbers, tc.numbers) || !reflect.DeepEqual(taskIDs, tc.taskIDs) {
			t.Errorf("Sort %q: задачи %v с идентификаторами %v; want %v и %v", tc.sort, numbers, taskIDs,
				tc.numbers, tc.taskIDs)
		}
	}
}

// navOf returns the counters of the navigation for the number of all the tasks and the counts
// by the stage; an item not in the counts keeps the zero.
func navOf(tasks int, counts map[string]int) Nav {
	nav := Nav{Tasks: tasks}
	for _, stage := range stages {
		nav.Stages = append(nav.Stages, StageCount{Stage: stage, Count: counts[stage]})
	}
	return nav
}

// TestOverviewCountsTheTasksOfTheNavigation covers the counters of the navigation: «Задачи»
// counts every task of the project; an item of a stage counts the tasks that open by its
// link — of its stage, in the milestone of the filter when it names one and in all the
// milestones otherwise —, so a task without a milestone is not counted under a chosen
// milestone and an item without tasks keeps the zero. A task on a stage no item names stays in
// the list and in the number of «Задачи», and no counter of a stage counts it. The counters
// come from the rows the list is built of: the order of the tasks does not change.
func TestOverviewCountsTheTasksOfTheNavigation(t *testing.T) {
	st, path := fixedStore(t)
	ctx := context.Background()
	reader := readerOf(path)
	plain := navOf(4, map[string]int{Queue: 1, store.StageDeveloping: 1, store.StageWaitingPRCI: 1, store.StageTargetCI: 1})
	overview, _, err := reader.Overview(ctx, tpScope, Filter{})
	if err != nil || !reflect.DeepEqual(overview.Nav, plain) {
		t.Fatalf("Overview() без фильтра = %+v, %v; want счётчики %+v", overview.Nav, err, plain)
	}

	// Задача 17 — на стадии, которой нет среди пунктов: в списке есть, в «Задачи» входит,
	// ни в один счётчик стадии не входит.
	if _, err := st.SetStage(ctx, 3, "legacy-stage", "стадия прежней версии КМ", head, 0, ""); err != nil {
		t.Fatalf("SetStage(legacy-stage) error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	overview, _, err = reader.Overview(ctx, tpScope, Filter{})
	if err != nil {
		t.Fatalf("Overview() после смены стадии error = %v", err)
	}
	if want := navOf(4, map[string]int{Queue: 1, store.StageWaitingPRCI: 1, store.StageTargetCI: 1}); !reflect.DeepEqual(overview.Nav, want) {
		t.Errorf("Nav = %+v; want %+v: стадия вне пунктов ни в один счётчик не входит", overview.Nav, want)
	}
	var numbers []int
	var legacy bool
	for _, row := range overview.Tasks {
		numbers = append(numbers, row.Number)
		if row.Number == 17 && row.Stage == "legacy-stage" {
			legacy = true
		}
	}
	if !reflect.DeepEqual(numbers, []int{18, 17, 16, 15}) || !legacy {
		t.Errorf("Tasks = %v, задача 17 на прежней стадии %v; want свежие сверху с задачей 17 в списке", numbers, legacy)
	}

	// Выбрана веха: счётчики стадий считают только её задачи, «Задачи» — все.
	overview, _, err = reader.Overview(ctx, tpScope, Filter{Milestone: "M1"})
	if want := navOf(4, map[string]int{store.StageWaitingPRCI: 1, store.StageTargetCI: 1}); err != nil || !reflect.DeepEqual(overview.Nav, want) {
		t.Errorf("Nav с вехой M1 = %+v, %v; want %+v", overview.Nav, err, want)
	}
}

func TestCardShowsTheAttemptWithItsHistoryAndChecks(t *testing.T) {
	_, path := fixedStore(t)
	reader := readerOf(path)
	ctx := context.Background()
	card, err := reader.Card(ctx, 1)
	if err != nil {
		t.Fatalf("Card(15) error = %v", err)
	}
	if card.Number != 15 || card.Title != title15 || card.URL != "https://github.com/example/tp/issues/15" ||
		card.Milestone != "M1" || card.Stage != store.StageWaitingPRCI || card.Reason != wait15 ||
		card.SHA != head || card.MergeSHA != "" || card.BaseBranch != "develop" {
		t.Errorf("Card(15) = %+v; want задача 15 в ожидании CI в PR на HEAD PR", card)
	}
	if card.Pull == nil || card.Pull.Number != 35 || card.Pull.URL != "https://github.com/example/tp/pull/35" ||
		card.Pull.HeadSHA != head || card.Pull.HeadBranch != "feature/15-owner-web-panel" || card.Pull.BaseBranch != "develop" {
		t.Errorf("PR = %+v; want PR #35 с HEAD PR", card.Pull)
	}
	if len(card.Checks) != 1 {
		t.Fatalf("Checks = %+v; want одно наблюдение", card.Checks)
	}
	seen := card.Checks[0]
	if seen.Event != github.EventPullRequest || seen.SHA != head || seen.State != github.CIPending ||
		seen.ChecksURL != "https://github.com/example/tp/commit/"+head+"/checks" || seen.ObservedAt.IsZero() ||
		!reflect.DeepEqual(seen.Checks, []Check{{Name: "check", State: github.CIPending}, {Name: "lint",
			State: github.CISuccess, URL: jobURL}}) {
		t.Errorf("наблюдение CI = %+v; want проверки с ссылкой на задание и на проверки коммита", seen)
	}
	if len(card.Events) != 3 || card.Events[0].Kind != store.EventInterrupt || card.Events[0].Reason !=
		"вызов доработки 1 developer прерван перезапуском КМ" || card.Events[1].Kind != store.EventResume ||
		card.Events[2].Stage != store.StageWaitingPRCI || card.Events[2].SHA != head || card.Events[2].Role != "developer" {
		t.Errorf("Events = %+v; want прерывание, продолжение и новый цикл проверок", card.Events)
	}
	if len(card.Calls) != 2 || card.Calls[0].Role != "developer" || card.Calls[0].State != store.CallStopped ||
		card.Calls[0].FinishedAt.IsZero() || card.Calls[1].Role != "reviewer" || card.Calls[1].State != store.CallActive ||
		!card.Calls[1].FinishedAt.IsZero() {
		t.Errorf("Calls = %+v; want остановленный developer и работающий reviewer", card.Calls)
	}
	shown, err := json.Marshal(card)
	if err != nil {
		t.Fatalf("Marshal(card) error = %v", err)
	}
	for _, secret := range []string{"/var/log/kilo-man/call-1.log", "ses_secret_1", "mark-1", "mark-2", "<script>"} {
		if strings.Contains(string(shown), secret) {
			t.Errorf("карточка содержит %q: %s", secret, shown)
		}
	}

	merged, err := reader.Card(ctx, 2)
	if err != nil {
		t.Fatalf("Card(16) error = %v", err)
	}
	if merged.Stage != store.StageTargetCI || merged.SHA != head || merged.MergeSHA != mergeSHA ||
		merged.BaseBranch != "develop" || merged.Pull == nil || merged.Pull.Number != 36 {
		t.Errorf("Card(16) = %+v; want ожидание CI в целевой ветке с SHA после мержа", merged)
	}
	if len(merged.Checks) != 1 || merged.Checks[0].Event != github.EventPush ||
		merged.Checks[0].ChecksURL != "https://github.com/example/tp/commit/"+mergeSHA+"/checks" ||
		merged.Checks[0].State != github.CIPending {
		t.Errorf("наблюдения CI = %+v; want ожидание CI push на коммите мержа со ссылкой", merged.Checks)
	}

	plain, err := reader.Card(ctx, 3)
	if err != nil || plain.Stage != store.StageDeveloping || plain.Pull != nil || len(plain.Checks) != 0 {
		t.Errorf("Card(17) = %+v, %v; want выполнение без PR и CI", plain, err)
	}
	connected, err := reader.Card(ctx, 4)
	if err != nil || connected.Stage != "" || connected.Pull != nil || len(connected.Events) != 0 || len(connected.Calls) != 0 {
		t.Errorf("Card(18) = %+v, %v; want задача без попытки", connected, err)
	}
	if _, err := reader.Card(ctx, 999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Card(999) error = %v; want %v", err, store.ErrNotFound)
	}
	if _, err := reader.Card(ctx, 0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Card(0) error = %v; want %v", err, store.ErrInvalid)
	}
}

// TestCardShowsTheQuestionOfTheWaitForTheDecision covers the task that waits for the decision of
// the owner: the card carries the open notice — the identifier, the question, the possible
// decisions, the version of the object and the link to the discussion. A task that waits for no
// decision has no question.
func TestCardShowsTheQuestionOfTheWaitForTheDecision(t *testing.T) {
	_, path := waitingStore(t)
	card, err := readerOf(path).Card(context.Background(), 3)
	if err != nil || card.Number != 17 || card.Stage != store.StageNeedsHuman || card.Reason != wait17 {
		t.Fatalf("Card(17) = %+v, %v; want задача 17 в ожидании решения владельца", card, err)
	}
	question := card.Question
	if question == nil || question.ID != 1 || question.Kind != "exception" || question.Reason != wait17 ||
		question.Question != question17 || len(question.Options) != 2 || question.Options[0].Action != "approve" ||
		question.Options[0].Title != "Продолжить" || question.Options[1].Action != "reject" ||
		question.Version != head || question.Discussion != "https://github.com/example/tp/issues/17" ||
		question.CreatedAt.IsZero() {
		t.Errorf("Card(17).Question = %+v; want открытое обращение с вопросом, решениями и ссылкой на обсуждение", question)
	}
	if plain, err := readerOf(path).Card(context.Background(), 1); err != nil || plain.Question != nil {
		t.Errorf("Card(15).Question = %+v, %v; want nil: задача не ждёт решения", plain.Question, err)
	}
}

func TestSyncMarksReadAsFreshness(t *testing.T) {
	st, path := fixedStore(t)
	reader := readerOf(path)
	ctx := context.Background()
	if got := syncOf(t, reader); got.Syncing || !got.LastOK.IsZero() || got.Failure != nil || !got.LastKnown {
		t.Errorf("свежесть без отметок = %+v; want последних известных данных без сверки", got)
	}

	// Рестарт до первой сверки: сверка идёт, успешной ещё не было, стадия и SHA — последние известные.
	if err := st.CoordinatorStarted(ctx); err != nil {
		t.Fatalf("CoordinatorStarted() error = %v", err)
	}
	if err := st.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() error = %v", err)
	}
	if got := syncOf(t, reader); !got.Syncing || !got.LastOK.IsZero() || got.Failure != nil || !got.LastKnown {
		t.Errorf("свежесть во время сверки = %+v; want сверка в ходу и последние известные", got)
	}
	if err := st.SyncSucceeded(ctx); err != nil {
		t.Fatalf("SyncSucceeded() error = %v", err)
	}
	ok := syncOf(t, reader)
	if ok.Syncing || ok.LastOK.IsZero() || ok.Failure != nil || ok.LastKnown {
		t.Errorf("свежесть после успеха = %+v; want время успеха и подтверждённые сведения", ok)
	}

	// Сбой GitHub: прежние данные с временем успеха помечаются устаревшими.
	if err := st.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() перед сбоем error = %v", err)
	}
	if err := st.SyncFailed(ctx, "GitHub недоступен: статус 503"); err != nil {
		t.Fatalf("SyncFailed() error = %v", err)
	}
	if got := syncOf(t, reader); got.Syncing || !got.LastKnown || got.Failure == nil ||
		got.Failure.Cause != "GitHub недоступен: статус 503" || got.Failure.At.IsZero() || !got.LastOK.Equal(ok.LastOK) {
		t.Errorf("свежесть после сбоя = %+v; want устаревшие данные, отметка сбоя и прежнее время успеха", got)
	}
	if err := st.SyncSucceeded(ctx); err != nil {
		t.Fatalf("SyncSucceeded() после сбоя error = %v", err)
	}
	if got := syncOf(t, reader); got.Failure != nil || got.LastKnown || !got.LastOK.After(ok.LastOK) {
		t.Errorf("свежесть после нового успеха = %+v; want сбой снят", got)
	}

	// Перезапуск после успешной сверки: до следующей успешной сведения последние известные.
	time.Sleep(time.Millisecond)
	if err := st.CoordinatorStarted(ctx); err != nil {
		t.Fatalf("CoordinatorStarted() после успеха error = %v", err)
	}
	if got := syncOf(t, reader); !got.LastKnown || got.Syncing || got.Failure != nil {
		t.Errorf("свежесть после перезапуска = %+v; want последние известные без сверки в ходу", got)
	}
	if err := st.SyncSucceeded(ctx); err != nil {
		t.Fatalf("SyncSucceeded() после перезапуска error = %v", err)
	}
	if got := syncOf(t, reader); got.LastKnown {
		t.Errorf("свежесть после первой сверки перезапуска = %+v; want подтверждённые сведения", got)
	}

	// Сверка, которую координатор не завершил: в пределах окна идёт, после окна — прервана.
	if err := st.SyncStarted(ctx); err != nil {
		t.Fatalf("SyncStarted() перед обрывом error = %v", err)
	}
	marks, err := st.Freshness(ctx)
	if err != nil {
		t.Fatalf("Freshness() error = %v", err)
	}
	if got := syncOf(t, New(NewSource(path), 3, time.Now, owner)); !got.Syncing || !got.LastKnown {
		t.Errorf("свежесть в окне сверки = %+v; want сверка в ходу", got)
	}
	late := New(NewSource(path), 3, func() time.Time { return time.Now().Add(syncWindow + time.Minute) }, owner)
	if got := syncOf(t, late); got.Syncing || got.Failure == nil || got.Failure.Cause != interrupted ||
		!got.Failure.At.Equal(marks.SyncStarted) || !got.LastKnown {
		t.Errorf("свежесть после окна сверки = %+v; want сверка прервана в %s", got, marks.SyncStarted)
	}
}

// A database of the former schema is refused with the cause until the coordinator of this
// version opens it: the panel does not migrate it.
func TestFormerSchemaIsRefusedUntilTheCoordinatorMigrates(t *testing.T) {
	_, path := fixedStore(t)
	stripColumns(t, path)
	reader := readerOf(path)
	_, _, err := reader.Overview(context.Background(), tpScope, Filter{})
	if !errors.Is(err, store.ErrSchema) || !strings.Contains(err.Error(), "attempts.merge_sha") ||
		!strings.Contains(err.Error(), "координатор") {
		t.Errorf("Overview() прежней схемы error = %v; want %v с именем столбца и указанием на координатора", err, store.ErrSchema)
	}
	if _, err := reader.Card(context.Background(), 1); !errors.Is(err, store.ErrSchema) {
		t.Errorf("Card(15) прежней схемы error = %v; want %v", err, store.ErrSchema)
	}

	// Координатор открывает базу: схема дополняется, следующий запрос читается.
	coordinator, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() прежней базы error = %v", err)
	}
	coordinator.Close()
	overview, _, err := reader.Overview(context.Background(), tpScope, Filter{})
	if err != nil || len(overview.Tasks) != 4 {
		t.Errorf("Overview() после миграции = %+v, %v; want четыре задачи", overview.Tasks, err)
	}
}

// A database of the schema before migration 8 — without the columns of the version of the
// defaults and of the fold of the flags in notices and in decisions — is refused with the cause
// until the coordinator of this version opens it, as at every migration: the panel of the new
// version answers 503 and names the column. The coordinator adds the columns, and the notice of
// the former program reads with empty values and shows its question as before.
func TestTheDatabaseBeforeTheVersionsOfTheNoticeIsRefusedUntilTheCoordinatorMigrates(t *testing.T) {
	_, path := waitingStore(t)
	db := connect(t, path)
	for _, statement := range []string{
		`ALTER TABLE notices DROP COLUMN defaults_version`, `ALTER TABLE notices DROP COLUMN flags_version`,
		`ALTER TABLE decisions DROP COLUMN defaults_version`, `ALTER TABLE decisions DROP COLUMN flags_version`,
		`DELETE FROM schema_migrations WHERE version = 8`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	db.Close()
	reader := readerOf(path)
	_, _, err := reader.Overview(context.Background(), tpScope, Filter{})
	if !errors.Is(err, store.ErrSchema) || !strings.Contains(err.Error(), "decisions.defaults_version") ||
		!strings.Contains(err.Error(), "координатор") {
		t.Errorf("Overview() прежней схемы error = %v; want %v с именем столбца и указанием на координатора", err,
			store.ErrSchema)
	}
	if _, err := reader.Card(context.Background(), 3); !errors.Is(err, store.ErrSchema) {
		t.Errorf("Card(17) прежней схемы error = %v; want %v", err, store.ErrSchema)
	}

	// Координатор открывает базу: столбцы добавлены, карточка читается с вопросом.
	coordinator, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() прежней базы error = %v", err)
	}
	coordinator.Close()
	card, err := readerOf(path).Card(context.Background(), 3)
	if err != nil || card.Question == nil || card.Question.ID != 1 || card.Question.Question != question17 {
		t.Errorf("Card(17) после миграции = %+v (вопрос %+v), %v; want карточка с вопросом прежней программы", card,
			card.Question, err)
	}
}

// A database that is not there yet is refused with the cause and read once the coordinator
// has created it: the source opens it anew on every request.
func TestSourceReadsOnceTheCoordinatorOpensTheDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	path := filepath.Join(dir, "km.sqlite")
	reader := readerOf(path)
	_, _, err := reader.Overview(context.Background(), tpScope, Filter{})
	if err == nil || errors.Is(err, store.ErrSchema) || !strings.Contains(err.Error(), "unable to open database file") {
		t.Errorf("Overview() без базы error = %v; want ошибка открытия", err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	coordinator, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	fillStore(t, coordinator)
	coordinator.Close()
	overview, _, err := reader.Overview(context.Background(), tpScope, Filter{})
	if err != nil || len(overview.Tasks) != 4 || overview.Milestone != "M1" {
		t.Errorf("Overview() после создания базы = %+v, %v; want обзор с вехой M1", overview.Tasks, err)
	}
}
