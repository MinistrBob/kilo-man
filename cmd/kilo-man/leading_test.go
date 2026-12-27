package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// leadingPolicy is the policy of the project the service coordinator --lead starts with: the
// keys of the assignment and the extra keys of the settings of the application.
func leadingPolicy(extra string) func(repo, accepted string) string {
	return func(repo, accepted string) string {
		content := policyWithAssignment(repo, accepted)
		if extra == "" {
			return content
		}
		return strings.Replace(content, `"reviewer": "reviewer-bot"`, `"reviewer": "reviewer-bot", `+extra, 1)
	}
}

// refusedGitHub makes GitHub answer every request with 404: the services of these tests pass
// their project by and ask nothing.
func refusedGitHub(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv(githubAPIEnv, server.URL)
}

// leadService runs serveLead for the database with the flags until the test stops it. The
// executor of the roles is a stand-in: the rounds of these tests pass the project by.
func leadService(t *testing.T, db string, lead leadFlags) (*service, context.CancelFunc) {
	t.Helper()
	former := buildCalls
	buildCalls = func(*store.Store, runner.Containers, runner.ExecutorSpec, runner.Workspace, string, int, string) (dispatch.Roles, error) {
		return fixedRoles{}, nil
	}
	t.Cleanup(func() { buildCalls = former })
	ctx, cancel := context.WithCancel(context.Background())
	return startService(func(stderr *syncBuffer) int { return serveLead(ctx, db, lead, &executorFlags{}, stderr) }), cancel
}

// leadingFlags are the flags of the service for the project of the tests, with the parameters of
// the dispatcher the policy does not keep.
func leadingFlags(worktrees, model, label, method string, pause *time.Duration) leadFlags {
	return leadFlags{project: "example/tp", worktrees: worktrees, model: model, label: label, method: method,
		slots: 1, timeout: time.Minute, term: stepTerm, pause: pause}
}

// linesOf counts the lines of the text that contain the fragment.
func linesOf(text, fragment string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, fragment) {
			n++
		}
	}
	return n
}

// awaitLines waits until the journal holds at least n lines that contain the text.
func awaitLines(t *testing.T, written *syncBuffer, text string, n int) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if linesOf(written.String(), text) >= n {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("в журнале меньше %d строк с %q:\n%s", n, text, written.String())
		}
	}
}

// TestTheLeadingServiceFollowsTheRuleOfTheTrustedArgumentsForItsFlags covers change 003, section
// 10, for the command coordinator --lead: the five flags that repeat the settings of the
// application follow the rule of the trusted arguments over the effective values of the project.
// A flag left out takes the effective value — so --worktrees and --model are no longer asked for
// and come from the policy or from the file of the defaults —, one that names it counts as the
// same, and one that names another value keeps the service from starting with the name of the
// file the effective value is set in; worktrees has no exception. Without a model anywhere the
// service does not start and names both files; the flag --model alone is taken for this run.
func TestTheLeadingServiceFollowsTheRuleOfTheTrustedArgumentsForItsFlags(t *testing.T) {
	refusedGitHub(t)
	ofTheDefaults := `{"model": "provider/defaults", "interval": "20s", "label": "km:ready", "merge_method": "squash", "worktrees": "/work"}`
	ofThePolicy := `"model": "provider/policy", "interval": "25s", "label": "km:policy", "merge_method": "rebase", "worktrees": "/work"`
	pause := func(v time.Duration) *time.Duration { return &v }
	for _, tc := range []struct {
		name     string
		defaults string    // the content of the file of the defaults; empty for no file
		policy   string    // the keys of the settings the policy adds
		flags    leadFlags // the flags of the service
		refusal  string    // the cause of the refusal; empty when the service starts
	}{
		{name: "the flags left out take the defaults", defaults: ofTheDefaults, flags: leadingFlags("", "", "", "", nil)},
		{name: "the flags naming the defaults are taken", defaults: ofTheDefaults,
			flags: leadingFlags("/work", "provider/defaults", "km:ready", "squash", pause(20*time.Second))},
		{name: "the flags left out take the policy", policy: ofThePolicy, flags: leadingFlags("", "", "", "", nil)},
		{name: "the flags naming the values built in", flags: leadingFlags("/work/", "provider/model", "status:ready", "merge", pause(30*time.Second))},
		{name: "another interval", defaults: ofTheDefaults, flags: leadingFlags("", "", "", "", pause(30*time.Second)),
			refusal: `аргумент --interval "30s" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `},
		{name: "another label", defaults: ofTheDefaults, flags: leadingFlags("", "", "status:ready", "", nil),
			refusal: `аргумент --label "status:ready" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `},
		{name: "another method of the merge", defaults: ofTheDefaults, flags: leadingFlags("", "", "", "merge", nil),
			refusal: `аргумент --merge-method "merge" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `},
		{name: "another directory of the worktrees, with no exception", defaults: ofTheDefaults,
			flags:   leadingFlags("/other", "", "", "", nil),
			refusal: `аргумент --worktrees "/other" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `},
		{name: "another model", defaults: ofTheDefaults, flags: leadingFlags("", "provider/other", "", "", nil),
			refusal: `аргумент --model "provider/other" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `},
		{name: "another value than the policy names", policy: `"interval": "25s"`,
			flags:   leadingFlags("", "provider/model", "", "", pause(30*time.Second)),
			refusal: `аргумент --interval "30s" расходится с политикой ТП example/tp: в `},
		{name: "another directory of the worktrees than the value built in",
			flags:   leadingFlags("/other", "provider/model", "", "", nil),
			refusal: `аргумент --worktrees "/other" расходится с действующим для ТП example/tp значением "/work", вшитым в программу: `},
		{name: "no model anywhere", flags: leadingFlags("", "", "", "", nil),
			refusal: "не задана модель ролей: назовите model в файле умолчаний "},
		{name: "the model of the flag with no effective value", flags: leadingFlags("", "provider/flag", "", "", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			db := reserveProject(t, root, leadingPolicy(tc.policy))
			if tc.defaults != "" {
				defaultsOf(t, db, tc.defaults)
			}
			service, cancel := leadService(t, db, tc.flags)
			if tc.refusal == "" {
				awaitText(t, service.stderr, "опрос пропущен")
				if code := service.stop(t, cancel); code != 0 || strings.Contains(service.stderr.String(), "Служба не запущена") {
					t.Fatalf("coordinator --lead = %d, stderr = %q; want служба запущена и код 0 после отмены", code,
						service.stderr.String())
				}
				return
			}
			// The refusal comes before the first round: it is awaited, so that the stop of the
			// service does not cut the start short.
			awaitText(t, service.stderr, "Служба не запущена: ")
			if code := service.stop(t, cancel); code != 1 ||
				!strings.Contains(service.stderr.String(), "Служба не запущена: "+tc.refusal) {
				t.Fatalf("coordinator --lead = %d, stderr = %q; want 1 с причиной %q", code, service.stderr.String(), tc.refusal)
			}
		})
	}

	// The causes name the files: the missing model both files, a divergence the one that sets the
	// effective value with the value itself.
	t.Run("the causes name the files", func(t *testing.T) {
		root := t.TempDir()
		db := reserveProject(t, root, leadingPolicy(""))
		policyPath, defaultsPath := filepath.Join(root, "policy.json"), policy.DefaultsPath(db)
		service, cancel := leadService(t, db, leadingFlags("", "", "", "", nil))
		awaitText(t, service.stderr, "Служба не запущена: ")
		if code := service.stop(t, cancel); code != 1 || !strings.Contains(service.stderr.String(),
			"Служба не запущена: не задана модель ролей: назовите model в файле умолчаний "+defaultsPath+" или в политике ТП "+policyPath) {
			t.Errorf("coordinator --lead без модели = %d, stderr = %q; want 1 с причиной, называющей оба файла", code,
				service.stderr.String())
		}
		defaultsOf(t, db, `{"label": "km:ready"}`)
		service, cancel = leadService(t, db, leadingFlags("", "provider/model", "status:ready", "", nil))
		awaitText(t, service.stderr, "Служба не запущена: ")
		if code := service.stop(t, cancel); code != 1 || !strings.Contains(service.stderr.String(),
			`аргумент --label "status:ready" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний `+defaultsPath+` задано "km:ready"`) {
			t.Errorf("coordinator --lead с расходящейся меткой = %d, stderr = %q; want 1 с именем файла умолчаний", code,
				service.stderr.String())
		}
	})
}

// TestTheLeadingServiceNeedsItsProject covers change 003, section 10.2: --project stays necessary
// with --lead and names the project of the service; a project that is not registered in the
// database, or whose policy does not name the accepted spec, keeps the service from starting with
// the cause. --worktrees and --model are no longer asked for.
func TestTheLeadingServiceNeedsItsProject(t *testing.T) {
	refusedGitHub(t)
	db := reserveProject(t, t.TempDir(), leadingPolicy(""))
	plain, _, _ := registeredProject(t, t.TempDir(), policyOfTheProject)
	for _, tc := range []struct {
		name, db, project, cause string
		code                     int
	}{
		{name: "without --project", db: db, code: 2, cause: "С --lead укажите --project"},
		{name: "a project that is not registered", db: db, project: "example/other", code: 1,
			cause: "Служба не запущена: ТП example/other не зарегистрирован в этой базе или его политика не называет принятое ТЗ."},
		{name: "a project whose policy names no spec", db: plain, project: "example/tp", code: 1,
			cause: "Служба не запущена: ТП example/tp не зарегистрирован в этой базе или его политика не называет принятое ТЗ."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"coordinator", "--db", tc.db, "--lead"}
			if tc.project != "" {
				args = append(args, "--project", tc.project, "--model", "provider/model")
			}
			if code := run(args, &stdout, &stderr); code != tc.code || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), tc.cause) {
				t.Errorf("coordinator --lead = %d, stdout = %q, stderr = %q; want %d и причину %q", code, stdout.String(),
					stderr.String(), tc.code, tc.cause)
			}
		})
	}
}

// TestBothServicesWriteAboutTheDefaultsAtStart covers change 003, section 5.3, at the start of the
// services: with a registered project in the database both write one line about the file of the
// defaults — that it is absent, with the built-in values acting, or its path and version.
func TestBothServicesWriteAboutTheDefaultsAtStart(t *testing.T) {
	refusedGitHub(t)
	root := t.TempDir()
	db, _, _ := registeredProject(t, root, policyOfTheProject)
	// The policy of that project names no spec: the leading service needs one to start, so it
	// leads a project of another database with the same file of the defaults.
	leadingDB := reserveProject(t, t.TempDir(), leadingPolicy(""))
	coordinator := func() string {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		service := startService(func(stderr *syncBuffer) int {
			return serveCoordinator(ctx, db, time.Nanosecond, &executorFlags{}, stderr)
		})
		awaitText(t, service.stderr, "умолчания: ")
		if code := service.stop(t, cancel); code != 0 {
			t.Fatalf("coordinator завершился с кодом %d; want 0 после отмены", code)
		}
		return service.stderr.String()
	}
	lead := func() string {
		t.Helper()
		service, cancel := leadService(t, leadingDB, leadingFlags("", "provider/model", "", "", nil))
		// The first round comes at once and writes the line; the pause of 30 s holds the second.
		awaitLines(t, service.stderr, "опрос пропущен", 1)
		if code := service.stop(t, cancel); code != 0 {
			t.Fatalf("coordinator --lead завершился с кодом %d; want 0 после отмены", code)
		}
		return service.stderr.String()
	}

	absent := func(path string) string {
		return "умолчания: файл " + path + " отсутствует, действуют вшитые значения"
	}
	if said := coordinator(); linesOf(said, "умолчания: ") != 1 || !strings.Contains(said, absent(policy.DefaultsPath(db))) {
		t.Errorf("журнал coordinator без файла = %q; want одна строка %q", said, absent(policy.DefaultsPath(db)))
	}
	if said := lead(); linesOf(said, "умолчания: ") != 1 || !strings.Contains(said, absent(policy.DefaultsPath(leadingDB))) {
		t.Errorf("журнал coordinator --lead без файла = %q; want одна строка %q", said, absent(policy.DefaultsPath(leadingDB)))
	}

	const defaults = `{"interval": "5ms", "label": "km:ready"}`
	defaultsOf(t, db, defaults)
	defaultsOf(t, leadingDB, defaults)
	present := func(path string) string {
		return "умолчания: файл " + path + ", версия " + sha256Of(defaults)
	}
	if said := coordinator(); linesOf(said, "умолчания: ") != 1 || !strings.Contains(said, present(policy.DefaultsPath(db))) {
		t.Errorf("журнал coordinator с файлом = %q; want одна строка %q", said, present(policy.DefaultsPath(db)))
	}
	if said := lead(); linesOf(said, "умолчания: ") != 1 ||
		!strings.Contains(said, present(policy.DefaultsPath(leadingDB))) {
		t.Errorf("журнал coordinator --lead с файлом = %q; want одна строка %q", said, present(policy.DefaultsPath(leadingDB)))
	}
}

// TestTheLeadingServiceStopsItsRoundsWhileTheDefaultsCannotBeUsed covers change 003, section 6.2,
// in the journal of the command: a file of the defaults that becomes invalid while the service
// runs stops every round — the cause is in the journal and no round acts —, and the corrected
// file lets the rounds act again from the next one on, with the line about the new version.
func TestTheLeadingServiceStopsItsRoundsWhileTheDefaultsCannotBeUsed(t *testing.T) {
	refusedGitHub(t)
	root := t.TempDir()
	db := reserveProject(t, root, leadingPolicy(""))
	path := policy.DefaultsPath(db)
	// The pause of 5 ms of the defaults makes the rounds follow each other quickly.
	const quick = `{"interval": "5ms"}`
	defaultsOf(t, db, quick)
	service, cancel := leadService(t, db, leadingFlags("", "provider/model", "", "", nil))
	awaitText(t, service.stderr, "опрос пропущен")

	// The file becomes invalid: the rounds that follow are stopped with the cause and none acts.
	defaultsOf(t, db, `{"interval": "5ms", "lable": "status:ready"}`)
	stopped := "опрос метки не выполнен: умолчания " + path + `: недействительны: неизвестный ключ "lable"`
	awaitText(t, service.stderr, stopped)
	passthroughs := linesOf(service.stderr.String(), "опрос пропущен")
	awaitLines(t, service.stderr, stopped, 3)
	if said := service.stderr.String(); linesOf(said, "опрос пропущен") != passthroughs || strings.Contains(said, "задача ") {
		t.Errorf("журнал после порчи файла = %q; want раунды остановлены с причиной и ни одного действия", said)
	}

	// The corrected file lifts the stop from the next round on and is written about as a new version.
	const corrected = `{"interval": "5ms", "label": "km:ready"}`
	defaultsOf(t, db, corrected)
	awaitText(t, service.stderr, "умолчания: файл "+path+", версия "+sha256Of(corrected)+", было "+sha256Of(quick))
	awaitLines(t, service.stderr, "опрос пропущен", passthroughs+1)
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("coordinator --lead завершился с кодом %d; want 0 после отмены", code)
	}
}

// TestTheLeadingServiceDoesNotStartOnAFileOfTheDefaultsItCannotRead covers change 003, section 6.1,
// for the service: a file of the defaults that cannot be read at the start keeps the service
// from starting with the cause and the path, as a policy that cannot be read does; the start of
// the coordinator is not marked.
func TestTheLeadingServiceDoesNotStartOnAFileOfTheDefaultsItCannotRead(t *testing.T) {
	refusedGitHub(t)
	root := t.TempDir()
	db := reserveProject(t, root, leadingPolicy(""))
	path := defaultsOf(t, db, `{"label": "km:ready"}`)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	if code := serveLead(context.Background(), db, leadingFlags("", "provider/model", "", "", nil), &executorFlags{}, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "Конфигурация недействительна, служба не запущена") ||
		!strings.Contains(stderr.String(), path) || !strings.Contains(stderr.String(), "умолчания "+path+": недоступны") {
		t.Errorf("coordinator --lead с недоступным файлом умолчаний = %d, stderr = %q; want 1 с путём и причиной", code,
			stderr.String())
	}
}

// TestTheLeadingServiceTakesTheIntervalOfTheCommandLine covers change 003, section 10.1, through
// the command: --interval given on the command line follows the rule of the trusted arguments as
// the flags of serveLead do — the branch that tells a given --interval from the value built in
// for the service without --lead —, and the command is asked for neither --model nor
// --worktrees, which the files name.
func TestTheLeadingServiceTakesTheIntervalOfTheCommandLine(t *testing.T) {
	refusedGitHub(t)
	root := t.TempDir()
	db := reserveProject(t, root, leadingPolicy(""))
	path := defaultsOf(t, db, `{"model": "provider/defaults", "interval": "20s"}`)
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"coordinator", "--db", db, "--lead", "--project", "example/tp", "--interval", "30s"}, &stdout, &stderr)
	}()
	select {
	case <-time.After(10 * time.Second):
		t.Fatal("coordinator --lead с расходящимся --interval не завершился; want отказ до раундов")
	case code := <-done:
		cause := `Служба не запущена: аргумент --interval "30s" расходится с умолчаниями установки для ТП example/tp: в файле умолчаний ` +
			path + ` задано "20s"`
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), cause) {
			t.Errorf("coordinator --lead --interval 30s = %d, stdout = %q, stderr = %q; want 1 с причиной %q", code,
				stdout.String(), stderr.String(), cause)
		}
	}
}

// stuckRoles is an executor of the roles whose check never confirms the stop of the call: the
// call comes back as it was, with the cause.
type stuckRoles struct{ err error }

func (s stuckRoles) Assign(context.Context, int64, string, string) (store.Workspace, error) {
	return store.Workspace{}, s.err
}

func (s stuckRoles) Call(context.Context, int64, runner.Command) (store.Call, error) {
	return store.Call{}, s.err
}

func (s stuckRoles) Recheck(_ context.Context, call store.Call) (store.Call, error) {
	return call, s.err
}

// TestTheLeadingServiceRechecksTheStopsEveryTenSecondsWhateverTheIntervalOfTheProject covers
// change 003, section 11.5: the pause between the rechecks of the calls whose stop is not
// confirmed stays at ten seconds — the pause of the rounds of the leading service is the interval
// of the project, five milliseconds here, and does not reach the rechecks: with an unconfirmed
// call in the database the journal holds one line of the recheck in a second while the rounds
// go by, and the next line comes no earlier than ten seconds after the first.
func TestTheLeadingServiceRechecksTheStopsEveryTenSecondsWhateverTheIntervalOfTheProject(t *testing.T) {
	// The pause of the rechecks is the value built in: ten seconds, not the interval of the project.
	if checkInterval != 10*time.Second {
		t.Fatalf("пауза сверки остановок = %s; want 10s", checkInterval)
	}
	refusedGitHub(t)
	root := t.TempDir()
	db := reserveProject(t, root, leadingPolicy(""))
	// A task with an attempt and a call whose stop is not confirmed, as a developer leaves when
	// the coordinator was stopped in the middle of its call.
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11,
		Title: "Доработка в том же PR", Body: "Тело", URL: "https://github.com/example/tp/issues/11"}, 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	call := unconfirmed(t, st, reserved.Attempt.ID, "остановка не подтверждена")
	st.Close()
	const quick = `{"interval": "5ms"}`
	defaultsOf(t, db, quick)
	former := buildCalls
	buildCalls = func(*store.Store, runner.Containers, runner.ExecutorSpec, runner.Workspace, string, int, string) (dispatch.Roles, error) {
		return stuckRoles{err: errors.New("остановка не подтверждена")}, nil
	}
	t.Cleanup(func() { buildCalls = former })
	ctx, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveLead(ctx, db, leadingFlags("", "provider/model", "", "", nil), &executorFlags{}, stderr)
	})
	recheck := fmt.Sprintf("вызов %d: остановка не подтверждена", call.ID)
	awaitText(t, service.stderr, recheck)
	// A second of the service: the rounds pass the project by every five milliseconds, and the
	// recheck of the stop keeps its pause of ten seconds.
	awaitLines(t, service.stderr, "опрос пропущен", 20)
	time.Sleep(time.Second)
	said := service.stderr.String()
	if got := linesOf(said, recheck); got != 1 {
		t.Errorf("строк сверки за первую секунду %d; want одна: пауза сверки 10s, а не интервал 5ms ТП", got)
	}
	if got := linesOf(said, "опрос пропущен"); got < 20 {
		t.Errorf("раундов за первую секунду %d; want не меньше двадцати: раунды идут с паузой 5ms из умолчаний", got)
	}
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("coordinator --lead завершился с кодом %d; want 0 после отмены", code)
	}
}

// openGitHub is a GitHub with no issue labeled and with the issue 11 open: the poll of the label
// reserves nothing, and the step of the task of issue 11 goes on to the call of the role.
func openGitHub(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example/tp/issues/11":
			io.WriteString(w, `{"node_id":"I_kwD","number":11,"title":"Доработка в том же PR","body":"Тело",`+
				`"html_url":"https://github.com/example/tp/issues/11","state":"open","user":{"login":"MinistrBob"}}`)
		case r.Method == http.MethodGet:
			io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv(githubAPIEnv, server.URL)
}

// recordingRoles is an executor of the roles that gives the task its worktree, records every
// command it is asked to call and performs none: the call fails with the cause, so the attempt
// stands where it stood and the next round asks again.
type recordingRoles struct {
	st    *store.Store
	mu    sync.Mutex
	calls []runner.Command
}

func (r *recordingRoles) Assign(ctx context.Context, taskID int64, path, branch string) (store.Workspace, error) {
	if saved, err := r.st.Workspace(ctx, taskID); err == nil {
		return saved, nil
	}
	return r.st.SetWorkspace(ctx, taskID, path, branch)
}

func (r *recordingRoles) Call(_ context.Context, _ int64, cmd runner.Command) (store.Call, error) {
	r.mu.Lock()
	r.calls = append(r.calls, cmd)
	r.mu.Unlock()
	return store.Call{}, errors.New("стенд: вызов роли не выполняется")
}

func (*recordingRoles) Recheck(_ context.Context, call store.Call) (store.Call, error) {
	return call, nil
}

func (r *recordingRoles) asked() []runner.Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runner.Command(nil), r.calls...)
}

// TestTheLeadingServiceStopsTheCallOfTheRoleWhenTheFileStopsNamingAModel covers change 003,
// section 11.8, through the command: coordinator --lead without --model, the leading turned on
// in the policy and the model named by the file of the defaults alone; the file deleted while
// the service runs — the step that would call a role is not performed with the cause of the
// missing model, the stand-in gets no call any more, and the attempt stands where it stood. The
// config of the service keeps the model of the command line alone: the effective model the check
// of the flags read from the file does not outlive the file.
func TestTheLeadingServiceStopsTheCallOfTheRoleWhenTheFileStopsNamingAModel(t *testing.T) {
	openGitHub(t)
	root := t.TempDir()
	// The pause of the rounds is 5 ms by the policy, so that the rounds follow each other quickly
	// whatever happens to the file of the defaults.
	db := reserveProject(t, root, leadingPolicy(`"agent": {"automation": true}, "interval": "5ms"`))
	policyPath := filepath.Join(root, "policy.json")
	// A task with an active attempt, as the poll of an earlier round left it.
	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: "R_kgDOB", IssueID: "I_kwD", Number: 11,
		Title: "Доработка в том же PR", Body: "Тело", URL: "https://github.com/example/tp/issues/11"}, 2)
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	st.Close()
	path := defaultsOf(t, db, `{"model": "provider/defaults"}`)
	roles := &recordingRoles{}
	former := buildCalls
	buildCalls = func(opened *store.Store, _ runner.Containers, _ runner.ExecutorSpec, _ runner.Workspace, _ string, _ int, _ string) (dispatch.Roles, error) {
		roles.st = opened
		return roles, nil
	}
	t.Cleanup(func() { buildCalls = former })
	ctx, cancel := context.WithCancel(context.Background())
	service := startService(func(stderr *syncBuffer) int {
		return serveLead(ctx, db, leadingFlags("", "", "", "", nil), &executorFlags{}, stderr)
	})
	// The model of the file reaches the call of the role.
	step := fmt.Sprintf("задача %d: шаг не выполнен", reserved.Task.ID)
	awaitText(t, service.stderr, step)
	if calls := roles.asked(); len(calls) == 0 || calls[0].Model != "provider/defaults" {
		t.Fatalf("вызовы двойника = %+v; want вызов роли с моделью provider/defaults из файла", calls)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	missing := fmt.Sprintf("задача %d: шаг не выполнен, прежнее состояние сохранено: не задана модель ролей: назовите model в файле умолчаний ",
		reserved.Task.ID) + path + " или в политике ТП " + policyPath
	awaitText(t, service.stderr, missing)
	asked := len(roles.asked())
	awaitLines(t, service.stderr, missing, 3)
	if got := len(roles.asked()); got != asked {
		t.Errorf("вызовов у двойника после удаления файла %d, было %d; want ни одного нового", got, asked)
	}
	if code := service.stop(t, cancel); code != 0 {
		t.Errorf("coordinator --lead завершился с кодом %d; want 0 после отмены", code)
	}
	if st, err = store.Open(db); err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	defer st.Close()
	if attempt, err := st.ActiveAttempt(context.Background(), reserved.Task.ID); err != nil || attempt.Stage != store.StageDeveloping {
		t.Errorf("попытка = %+v, %v; want стоит в %s", attempt, err, store.StageDeveloping)
	}
}
