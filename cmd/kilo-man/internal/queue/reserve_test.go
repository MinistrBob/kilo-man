package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// policyOfTheProject is the policy of the registered project of the tests with the two keys
// of the assignment: the trusted initiator and the accepted revision of the spec, checked in
// the branch accepted of the local clone.
const policyOfTheProject = `{
	"repo": "example/tp",
	"branches": {"working": "origin/develop", "release": "main"},
	"checks": [{"source": "github-actions", "name": "check"}],
	"paths": ["cmd/kilo-man/"],
	"reviewer": "reviewer-bot",
	"initiators": ["MinistrBob"],
	"spec": {"repo": "%s", "path": "docs/spec.md", "ref": "accepted", "accepted": "%s"}
}`

// specKey, initiatorsKey and acceptedKey match the keys of the assignment in policyOfTheProject.
var (
	specKey       = regexp.MustCompile(`,\n\t"spec": \{[^\n]*\}`)
	initiatorsKey = regexp.MustCompile(`,\n\t"initiators": \[[^\n]*\]`)
	acceptedKey   = regexp.MustCompile(`"accepted": "[0-9a-f]{40}"`)
)

// standIn answers every issue of the repository as open and written by the initiator, until
// the test changes the answer or the error. updated is the time of the last change of every
// issue it answers, zero — GitHub named none — unless the test sets it.
type standIn struct {
	repoID  string
	state   string
	author  string
	updated time.Time
	err     error
	calls   atomic.Int32
}

func (s *standIn) Issue(_ context.Context, repo string, number int) (github.Issue, error) {
	s.calls.Add(1)
	if s.err != nil {
		return github.Issue{}, s.err
	}
	return github.Issue{RepoID: s.repoID, IssueID: fmt.Sprintf("I_%d", number), Number: number, Title: "M2-05",
		Body: "## Критерии приёмки", URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, number),
		State: s.state, Author: s.author, UpdatedAt: s.updated}, nil
}

// fixture is the registered project with its local clone, the database of the coordinator and
// the stand-in of GitHub.
type fixture struct {
	db         string
	repo       string
	accepted   string
	changed    string
	policyPath string
	st         *store.Store
	gh         *standIn
	in         Input
}

// reserveFixture prepares the registered project: a local clone whose spec was accepted and
// then changed, the policy with edit applied to it, the database with the registration and the
// stand-in of GitHub with the open issue 7 of the initiator.
func reserveFixture(t *testing.T, edit func(content string) string) *fixture {
	t.Helper()
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	root := t.TempDir()
	f := &fixture{db: filepath.Join(root, "kilo-man.db"), repo: filepath.Join(root, "tp")}
	git(t, root, "init", "--quiet", "--template=", f.repo)
	if err := os.Mkdir(filepath.Join(f.repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	const path = "docs/spec.md"
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.repo, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		git(t, f.repo, "add", "--all")
		git(t, f.repo, "commit", "--quiet", "-m", message)
		return git(t, f.repo, "rev-parse", "HEAD")
	}
	write("# ТЗ\n\nПервая версия.\n")
	f.accepted = commit("accepted spec")
	git(t, f.repo, "branch", "accepted")
	write("# ТЗ\n\nИзменённая редакция.\n")
	f.changed = commit("change spec")

	content := fmt.Sprintf(policyOfTheProject, f.repo, f.accepted)
	if edit != nil {
		content = edit(content)
	}
	f.policyPath = filepath.Join(root, "policy.json")
	if err := os.WriteFile(f.policyPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(f.db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.RegisterProject(context.Background(), store.Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: f.policyPath}); err != nil {
		t.Fatalf("RegisterProject() error = %v", err)
	}
	f.st = st
	f.gh = &standIn{repoID: "R_kgDOB", state: "open", author: "MinistrBob"}
	f.in = Input{Project: "example/tp", Issue: 7, Slots: 1}
	return f
}

// git runs Git in dir with the identity of the tests and returns its output.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	config := []string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgSign=false", "-c", "core.autocrlf=false"}
	cmd := exec.Command("git", append(config, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// counts returns the number of the tasks, the attempts, the active attempts and the slots in
// the database, read by a connection of its own.
func counts(t *testing.T, db string) (tasks, attempts, active, slots int) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		t.Fatalf("open the database for reading: %v", err)
	}
	defer raw.Close()
	if err := raw.QueryRow(`SELECT (SELECT count(*) FROM tasks), (SELECT count(*) FROM attempts),
		(SELECT count(*) FROM attempts WHERE state = 'active'), (SELECT count(*) FROM slots)`).
		Scan(&tasks, &attempts, &active, &slots); err != nil {
		t.Fatalf("counts: %v", err)
	}
	return tasks, attempts, active, slots
}

// stored names what the database holds for a before/after comparison of a refusal.
func stored(t *testing.T, db string) string {
	t.Helper()
	tasks, attempts, active, slots := counts(t, db)
	return fmt.Sprintf("задачи %d, попытки %d, активные %d, слоты %d", tasks, attempts, active, slots)
}

// race calls Reserve for every input at the same moment and returns the results in the order
// of the inputs. Every caller opens the database itself, as the command and the service do.
func race(t *testing.T, db string, gh IssueReader, inputs ...Input) ([]Reservation, []error) {
	t.Helper()
	results, errs := make([]Reservation, len(inputs)), make([]error, len(inputs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, in := range inputs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := store.Open(db)
			if err != nil {
				errs[i] = err
				return
			}
			defer st.Close()
			<-start
			results[i], errs[i] = Reserve(context.Background(), st, gh, in)
		}()
	}
	close(start)
	wg.Wait()
	return results, errs
}

// sameIDs tells whether got names the task and the attempt of want in slot 1.
func sameIDs(got, want Reservation) bool {
	return got.Task == want.Task && got.Attempt == want.Attempt && got.Slot != nil && *got.Slot == 1
}

// TestReserveReturnsTheIdentifiersOfTheTaskTheAttemptAndTheSlot covers a successful reserve:
// the identifiers of the task, the attempt and the slot come back, and the database holds
// exactly them — the attempt is active and keeps the body of the issue.
func TestReserveReturnsTheIdentifiersOfTheTaskTheAttemptAndTheSlot(t *testing.T) {
	f := reserveFixture(t, nil)
	ctx := context.Background()
	reserved, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if reserved.Task < 1 || reserved.Attempt < 1 || reserved.Slot == nil || *reserved.Slot != 1 || reserved.Repeated {
		t.Errorf("Reserve() = %+v; want задача, попытка и слот 1 без повтора", reserved)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("в базе задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1", tasks, attempts, active, slots)
	}
	task, err := f.st.Task(ctx, "R_kgDOB", "I_7")
	if err != nil || task.ID != reserved.Task || task.Number != 7 || task.Title != "M2-05" {
		t.Errorf("Task() = %+v, %v; want задача %d issue 7", task, err, reserved.Task)
	}
	attempt, err := f.st.ActiveAttempt(ctx, reserved.Task)
	if err != nil || attempt.ID != reserved.Attempt || attempt.Stage != store.StageDeveloping ||
		attempt.IssueBody != "## Критерии приёмки" {
		t.Errorf("ActiveAttempt() = %+v, %v; want попытка %d в разработке с телом issue", attempt, err, reserved.Attempt)
	}
	slot, err := f.st.Slot(ctx, reserved.Attempt)
	if err != nil || slot.Number != 1 || slot.AttemptID != reserved.Attempt {
		t.Errorf("Slot() = %+v, %v; want слот 1 попытки %d", slot, err, reserved.Attempt)
	}
}

// TestReserveRefusesWhatIsNotAssignedAndReservesNothing covers the checks of the inputs: the
// registration and the policy of the project, the accepted revision of the spec, the answer of
// GitHub, the repository, the state and the author of the issue. Every refusal names its cause
// and leaves the database as it was. asked tells that GitHub was asked before the refusal;
// without it the refusal comes from the registration, the policy or the spec.
func TestReserveRefusesWhatIsNotAssignedAndReservesNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		want    string
		asked   bool
		edit    func(content string) string
		answer  func(f *fixture)
		wantErr error
	}{
		{name: "project not registered", want: "ТП example/other не зарегистрирован в этой базе",
			answer: func(f *fixture) { f.in.Project = "example/other" }},
		{name: "policy of another project", want: "относится к ТП example/other",
			edit: func(content string) string {
				return strings.Replace(content, `"repo": "example/tp"`, `"repo": "example/other"`, 1)
			}},
		{name: "policy without the accepted spec", want: "не называет принятую редакцию ТЗ (ключ spec)",
			edit: func(content string) string { return specKey.ReplaceAllString(content, "") }},
		{name: "policy without initiators", want: "не называет доверенных инициаторов (ключ initiators)",
			edit: func(content string) string { return initiatorsKey.ReplaceAllString(content, "") }},
		{name: "spec changed since it was accepted", want: "редакции не совпадают",
			edit: func(content string) string { return strings.Replace(content, `"ref": "accepted"`, `"ref": "HEAD"`, 1) }},
		{name: "accepted commit of the spec unknown", want: "не удалось разрешить принятый коммит",
			edit: func(content string) string {
				return acceptedKey.ReplaceAllString(content, `"accepted": "0000000000000000000000000000000000000000"`)
			}},
		{name: "issue missing", want: "issue example/tp#7", asked: true, wantErr: github.ErrNotFound,
			answer: func(f *fixture) { f.gh.err = fmt.Errorf("issue example/tp#7: %w", github.ErrNotFound) }},
		{name: "GitHub unavailable", want: "issue example/tp#7", asked: true, wantErr: github.ErrUnavailable,
			answer: func(f *fixture) { f.gh.err = fmt.Errorf("issue example/tp#7: %w", github.ErrUnavailable) }},
		{name: "issue of another repository", want: "относится к репозиторию R_other, а за ТП example/tp в базе зарегистрирован R_kgDOB",
			asked: true, answer: func(f *fixture) { f.gh.repoID = "R_other" }},
		{name: "issue closed", want: `не открыта: состояние "closed"`,
			asked: true, answer: func(f *fixture) { f.gh.state = "closed" }},
		{name: "state of the issue unknown", want: `не открыта: состояние ""`,
			asked: true, answer: func(f *fixture) { f.gh.state = "" }},
		{name: "author is a stranger", want: `автор "stranger" не входит в доверенные инициаторы`,
			asked: true, answer: func(f *fixture) { f.gh.author = "stranger" }},
		{name: "author unknown", want: "ответ GitHub не называет автора",
			asked: true, answer: func(f *fixture) { f.gh.author = "" }},
		{name: "issue number is not positive", wantErr: store.ErrInvalid,
			answer: func(f *fixture) { f.in.Issue = 0 }},
		{name: "slot limit is not positive", wantErr: store.ErrInvalid,
			answer: func(f *fixture) { f.in.Slots = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := reserveFixture(t, tc.edit)
			if tc.answer != nil {
				tc.answer(f)
			}
			got, err := Reserve(context.Background(), f.st, f.gh, f.in)
			if err == nil || got != (Reservation{}) {
				t.Fatalf("Reserve() = %+v, %v; want пустая резервация и отказ", got, err)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Reserve() error = %v; want причину %q", err, tc.want)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("Reserve() error = %v; want %v", err, tc.wantErr)
			}
			if tasks, attempts, active, slots := counts(t, f.db); tasks != 0 || attempts != 0 || active != 0 || slots != 0 {
				t.Errorf("после отказа задачи %d, попытки %d, активные %d, слоты %d; want 0, 0, 0, 0",
					tasks, attempts, active, slots)
			}
			// Before GitHub is asked the registration, the policy and the spec refuse without a request.
			want := int32(0)
			if tc.asked {
				want = 1
			}
			if got := f.gh.calls.Load(); got != want {
				t.Errorf("обращений к GitHub %d; want %d", got, want)
			}
		})
	}
}

// TestReserveRepeatedWhileTheAttemptIsActiveReturnsItsIdentifiers covers the repeated command:
// the identifiers of the task and the attempt are returned, the slot stays where it was, and
// no second attempt is created — after the coordinator opened the database again too.
func TestReserveRepeatedWhileTheAttemptIsActiveReturnsItsIdentifiers(t *testing.T) {
	f := reserveFixture(t, nil)
	ctx := context.Background()
	first, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	again, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil || !sameIDs(again, first) || !again.Repeated {
		t.Errorf("Reserve() повторно = %+v, %v; want задача %d, попытка %d и слот 1, повтор", again, err, first.Task, first.Attempt)
	}
	reopened, err := store.Open(f.db)
	if err != nil {
		t.Fatalf("store.Open() после резервирования error = %v", err)
	}
	defer reopened.Close()
	third, err := Reserve(ctx, reopened, f.gh, f.in)
	if err != nil || !sameIDs(third, first) || !third.Repeated {
		t.Errorf("Reserve() после перезапуска = %+v, %v; want задача %d, попытка %d и слот 1, повтор", third, err,
			first.Task, first.Attempt)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после повторов задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
			tasks, attempts, active, slots)
	}
}

// TestReserveRaceWithTheServiceLeavesOneActiveAttempt covers the race of the command with the
// background poll: eight callers with their own connection reserve the same issue at the same
// moment, one reservation is made, and every caller gets the identifiers of that attempt.
func TestReserveRaceWithTheServiceLeavesOneActiveAttempt(t *testing.T) {
	f := reserveFixture(t, nil)
	const callers = 8
	inputs := make([]Input, callers)
	for i := range inputs {
		inputs[i] = f.in
	}
	results, errs := race(t, f.db, f.gh, inputs...)
	fresh := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("вызов %d: Reserve() error = %v; want идентификаторы одной попытки", i, err)
		}
		if !sameIDs(results[i], results[0]) {
			t.Fatalf("вызов %d: Reserve() = %+v; want задача %d и попытка %d первого вызова", i, results[i],
				results[0].Task, results[0].Attempt)
		}
		if !results[i].Repeated {
			fresh++
		}
	}
	if fresh != 1 {
		t.Errorf("новых резерваций %d из %d одновременных вызовов; want 1", fresh, callers)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после гонки задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
			tasks, attempts, active, slots)
	}
}

// TestReserveRaceForTheLastSlotLeavesOneReservation covers the race for the only slot: callers
// of two issues reserve at the same moment, one issue gets the slot, every caller of the other
// is refused with a busy slot, and the database holds the one reservation.
func TestReserveRaceForTheLastSlotLeavesOneReservation(t *testing.T) {
	f := reserveFixture(t, nil)
	other := f.in
	other.Issue = 8
	inputs := []Input{f.in, other, f.in, other, f.in, other}
	results, errs := race(t, f.db, f.gh, inputs...)
	var served []int
	for i, err := range errs {
		switch {
		case err == nil:
			served = append(served, i)
		case errors.Is(err, store.ErrSlotBusy):
		default:
			t.Fatalf("вызов %d (issue %d): Reserve() error = %v; want резервация или %v", i, inputs[i].Issue, err, store.ErrSlotBusy)
		}
	}
	if len(served) == 0 || len(served) == len(inputs) {
		t.Fatalf("резерваций %d из %d вызовов; want ровно одна issue с резервацией, другая без слота", len(served), len(inputs))
	}
	first := results[served[0]]
	fresh := 0
	for _, i := range served {
		if inputs[i].Issue != inputs[served[0]].Issue || !sameIDs(results[i], first) {
			t.Fatalf("вызов %d (issue %d): Reserve() = %+v; want задача %d и попытка %d issue %d", i, inputs[i].Issue,
				results[i], first.Task, first.Attempt, inputs[served[0]].Issue)
		}
		if !results[i].Repeated {
			fresh++
		}
	}
	if fresh != 1 {
		t.Errorf("новых резерваций %d; want 1", fresh)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 1 {
		t.Errorf("после гонки задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 1",
			tasks, attempts, active, slots)
	}
}

// TestReserveBusySlotLeavesNoPartialReservation covers the busy slot: the refusal names it,
// the database keeps the one reservation it had, the refused issue gets no task, and the issue
// of the active attempt still gets its identifiers.
func TestReserveBusySlotLeavesNoPartialReservation(t *testing.T) {
	f := reserveFixture(t, nil)
	ctx := context.Background()
	first, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	before := stored(t, f.db)
	other := f.in
	other.Issue = 8
	if got, err := Reserve(ctx, f.st, f.gh, other); !errors.Is(err, store.ErrSlotBusy) || got != (Reservation{}) {
		t.Errorf("Reserve() при занятом слоте = %+v, %v; want пустая резервация и %v", got, err, store.ErrSlotBusy)
	}
	if after := stored(t, f.db); after != before {
		t.Errorf("после отказа %s; want как было: %s", after, before)
	}
	if _, err := f.st.Task(ctx, "R_kgDOB", "I_8"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("после отказа задача второй issue читается: %v; want %v", err, store.ErrNotFound)
	}
	again, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil || !sameIDs(again, first) || !again.Repeated {
		t.Errorf("Reserve() повторно при занятом слоте = %+v, %v; want задача %d, попытка %d и слот 1, повтор", again, err,
			first.Task, first.Attempt)
	}
}

// TestReserveRepeatedAfterTheSlotWasReleasedShowsNoSlot covers the repeat after the dispatcher
// freed the slot for a wait: the identifiers of the task and the attempt are returned, the slot
// is reported as absent and is not taken — it goes to the next task that asks for it.
func TestReserveRepeatedAfterTheSlotWasReleasedShowsNoSlot(t *testing.T) {
	f := reserveFixture(t, nil)
	ctx := context.Background()
	first, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if err := f.st.ReleaseSlot(ctx, first.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	again, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil || again.Task != first.Task || again.Attempt != first.Attempt || !again.Repeated || again.Slot != nil {
		t.Errorf("Reserve() после освобождения слота = %+v, %v; want задача %d и попытка %d без слота, повтор", again, err,
			first.Task, first.Attempt)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 1 || attempts != 1 || active != 1 || slots != 0 {
		t.Errorf("после повтора задачи %d, попытки %d, активные %d, слоты %d; want 1, 1, 1, 0: повтор слот не захватывает",
			tasks, attempts, active, slots)
	}
	other := f.in
	other.Issue = 8
	third, err := Reserve(ctx, f.st, f.gh, other)
	if err != nil || third.Repeated || third.Slot == nil || *third.Slot != 1 || third.Task == first.Task {
		t.Errorf("Reserve() другой issue = %+v, %v; want новая задача в слоте 1", third, err)
	}
	if tasks, attempts, active, slots := counts(t, f.db); tasks != 2 || attempts != 2 || active != 2 || slots != 1 {
		t.Errorf("после второй выдачи задачи %d, попытки %d, активные %d, слоты %d; want 2, 2, 2, 1",
			tasks, attempts, active, slots)
	}
}

// TestReserveRepeatedAfterTheAcceptedResultCreatesNoWork covers the repeat after the result of
// the issue was accepted — the attempt reached the stage done with the commit of the merge and
// the issue is still open —, as change 001 asks: a repeat for an accepted result creates no
// work. The identifiers of the task and of that attempt come back, no slot is taken and no
// second attempt appears, while the label of the issue still stands.
func TestReserveRepeatedAfterTheAcceptedResultCreatesNoWork(t *testing.T) {
	f := reserveFixture(t, nil)
	ctx := context.Background()
	first, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if _, err := f.st.Merged(ctx, first.Attempt, "dddd0000", store.StageDone, "CI в develop прошёл", "bbbb0000"); err != nil {
		t.Fatalf("Merged() error = %v", err)
	}
	if err := f.st.ReleaseSlot(ctx, first.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	if confirmed, err := f.st.Confirmed(ctx, first.Task); err != nil || !confirmed {
		t.Fatalf("Confirmed() = %t, %v; want true: результат принят", confirmed, err)
	}
	before := stored(t, f.db)

	again, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil || !again.Repeated || again.Task != first.Task || again.Attempt != first.Attempt || again.Slot != nil {
		t.Errorf("Reserve() после принятого результата = %+v, %v; want задача %d, попытка %d, без слота, повтор", again, err,
			first.Task, first.Attempt)
	}
	if got := stored(t, f.db); got != before {
		t.Errorf("после повтора %s; want %s: повтор принятого результата не создаёт работу", got, before)
	}
	if attempt, err := f.st.ActiveAttempt(ctx, first.Task); err != nil || attempt.ID != first.Attempt ||
		attempt.Stage != store.StageDone || attempt.MergeSHA != "dddd0000" {
		t.Errorf("ActiveAttempt() = %+v, %v; want прежняя завершённая попытка", attempt, err)
	}
}

// TestTheReserveAndThePollReadTheDefaultsWithThePolicy covers change 003, section 5.1, for the
// queue: the reserve and the poll of the label read the file of the defaults of the installation
// next to the database in the same moment as the policy, by the same code. A file that cannot be
// used refuses both before GitHub is asked, with its path and its cause, and leaves the database
// as it was — the built-in values do not step in. A file that can be used reaches the policy:
// the project takes human.pr = false from the file, and a check of an application its policy
// lists is valid only over a file that turns app_checks on.
func TestTheReserveAndThePollReadTheDefaultsWithThePolicy(t *testing.T) {
	ctx := context.Background()
	f := reserveFixture(t, nil)
	path := policy.DefaultsPath(f.db)
	if err := os.WriteFile(path, []byte(`{"human": {"pr": false}, "lable": "status:ready"}`), 0644); err != nil {
		t.Fatal(err)
	}
	before := stored(t, f.db)
	cause := fmt.Sprintf("умолчания %s: недействительны: неизвестный ключ %q", path, "lable")
	if got, err := Reserve(ctx, f.st, f.gh, f.in); err == nil || got != (Reservation{}) ||
		!errors.Is(err, policy.ErrDefaultsInvalid) || !strings.Contains(err.Error(), cause) {
		t.Errorf("Reserve() = %+v, %v; want пустую резервацию и причину %q", got, err, cause)
	}
	gh := &pollStandIn{standIn: f.gh}
	if report, err := Poll(ctx, f.st, gh, PollInput{Project: "example/tp", Slots: 1}); err == nil || !empty(report) ||
		!strings.Contains(err.Error(), cause) {
		t.Errorf("Poll() = %+v, %v; want пустой отчёт и причину %q", report, err, cause)
	}
	if f.gh.calls.Load() != 0 || gh.listCalls != 0 {
		t.Errorf("обращений к GitHub: issue %d, список %d; want 0 и 0: файл отказал до опроса",
			f.gh.calls.Load(), gh.listCalls)
	}
	if got := stored(t, f.db); got != before {
		t.Errorf("после отказа %s; want %s", got, before)
	}

	// Исправленный файл читается вместе с политикой: действующий human.pr приходит из файла.
	if err := os.WriteFile(path, []byte(`{"human": {"pr": false}}`), 0644); err != nil {
		t.Fatal(err)
	}
	_, settings, err := prepare(ctx, f.st, "example/tp")
	if err != nil || settings.WaitsForTheHuman(policy.FlagPR) || settings.Source("human.pr") != policy.SourceDefaults ||
		settings.DefaultsPath != path {
		t.Errorf("prepare() = human.pr %t из %s, путь %q, %v; want false из умолчаний %s", settings.WaitsForTheHuman(policy.FlagPR),
			settings.Source("human.pr"), settings.DefaultsPath, err, path)
	}
	if reserved, err := Reserve(ctx, f.st, f.gh, f.in); err != nil || reserved.Task < 1 {
		t.Errorf("Reserve() над файлом = %+v, %v; want резервация", reserved, err)
	}

	// Политика с проверкой приложения без ключа app_checks действительна только над файлом,
	// который включает ключ: резервирование отказывает без файла и проходит над ним.
	guarded := reserveFixture(t, func(content string) string {
		return strings.Replace(content, `"name": "check"}]`,
			`"name": "check"}, {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]`, 1)
	})
	refusal := "политика " + guarded.policyPath + ": недействительна: ключ app_checks"
	if got, err := Reserve(ctx, guarded.st, guarded.gh, guarded.in); err == nil || got != (Reservation{}) ||
		!strings.Contains(err.Error(), refusal) {
		t.Errorf("Reserve() с проверкой приложения без файла = %+v, %v; want отказ с причиной политики", got, err)
	}
	if err := os.WriteFile(policy.DefaultsPath(guarded.db), []byte(`{"app_checks": true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := Reserve(ctx, guarded.st, guarded.gh, guarded.in); err != nil || got.Task < 1 || got.Slot == nil {
		t.Errorf("Reserve() с проверкой приложения над файлом = %+v, %v; want резервация", got, err)
	}
}

// TestTheReserveOfTheBackgroundPathTakesTheEffectiveLabel covers the label for the reserve, as
// change 003, section 3, gives it to the project: the reserve of the command line asks for no
// label, whatever the project names; the reserve of the background path that names no label
// takes the effective label of the project — here the one its policy names — and the issue has
// to carry it right before the reserve, or the start is cancelled; the one that names a label
// checks that label.
func TestTheReserveOfTheBackgroundPathTakesTheEffectiveLabel(t *testing.T) {
	f := reserveFixture(t, func(content string) string {
		return strings.Replace(content, `"reviewer": "reviewer-bot",`,
			`"reviewer": "reviewer-bot",`+"\n\t"+`"label": "km:ready",`, 1)
	})
	ctx := context.Background()
	// Команда командной строки: метка не нужна и не читается — адаптер без чтения меток проходит.
	command, err := Reserve(ctx, f.st, f.gh, f.in)
	if err != nil || command.Task < 1 || command.Slot == nil {
		t.Fatalf("Reserve() команды = %+v, %v; want резервация без метки", command, err)
	}
	if err := f.st.ReleaseSlot(ctx, command.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	// Фоновый путь без метки во входе: действует метка политики km:ready, а issue несёт только
	// вшитую status:ready — запуск отменён, ничего не зарезервировано.
	f.gh.updated = putAt
	gh := &pollStandIn{standIn: f.gh, labels: map[int][]string{8: {DefaultLabel}}}
	background := Input{Project: "example/tp", Issue: 8, Slots: 1,
		Checked: &Checked{Body: "## Критерии приёмки", EventID: "LE_1", EventAt: putAt}}
	before := stored(t, f.db)
	if got, err := Reserve(ctx, f.st, gh, background); got != (Reservation{}) || !errors.Is(err, ErrLabelRemoved) ||
		!strings.Contains(err.Error(), `меткой "km:ready"`) || gh.labelCalls != 1 {
		t.Errorf("Reserve() без метки km:ready = %+v, %v, чтений меток %d; want отмена с ErrLabelRemoved о метке km:ready",
			got, err, gh.labelCalls)
	}
	if got := stored(t, f.db); got != before {
		t.Errorf("после отмены %s; want %s", got, before)
	}
	// Issue несёт метку политики: резерв фонового пути проходит, метка прочитана перед ним.
	gh.labels[8] = []string{"km:ready"}
	reserved, err := Reserve(ctx, f.st, gh, background)
	if err != nil || reserved.Task < 1 || reserved.Slot == nil || gh.labelCalls != 2 {
		t.Fatalf("Reserve() с меткой km:ready = %+v, %v, чтений меток %d; want резервация после чтения метки", reserved, err,
			gh.labelCalls)
	}
	if err := f.st.ReleaseSlot(ctx, reserved.Attempt); err != nil {
		t.Fatalf("ReleaseSlot() error = %v", err)
	}
	// Вход, называющий метку, проверяет её: метка входа — как флаг службы — старше политики.
	named := Input{Project: "example/tp", Issue: 9, Slots: 1, Label: DefaultLabel}
	if got, err := Reserve(ctx, f.st, gh, named); err != nil || got.Task < 1 || gh.labelCalls != 3 {
		t.Errorf("Reserve() с меткой %s = %+v, %v, чтений меток %d; want резервацию: метка входа стоит над меткой политики",
			DefaultLabel, got, err, gh.labelCalls)
	}

	// Метка из файла умолчаний установки: политика её не называет, а резерв фонового пути без
	// метки во входе берёт её оттуда.
	g := reserveFixture(t, nil)
	if err := os.WriteFile(policy.DefaultsPath(g.db), []byte(`{"label": "km:defaults"}`), 0644); err != nil {
		t.Fatal(err)
	}
	g.gh.updated = putAt
	fromDefaults := &pollStandIn{standIn: g.gh, labels: map[int][]string{8: {DefaultLabel}}}
	if got, err := Reserve(ctx, g.st, fromDefaults, background); got != (Reservation{}) || !errors.Is(err, ErrLabelRemoved) ||
		!strings.Contains(err.Error(), `меткой "km:defaults"`) {
		t.Errorf("Reserve() без метки km:defaults = %+v, %v; want отмена с ErrLabelRemoved о метке km:defaults из файла умолчаний",
			got, err)
	}
	fromDefaults.labels[8] = []string{"km:defaults"}
	if got, err := Reserve(ctx, g.st, fromDefaults, background); err != nil || got.Task < 1 || got.Slot == nil {
		t.Errorf("Reserve() с меткой km:defaults = %+v, %v; want резервация фонового пути", got, err)
	}
}
