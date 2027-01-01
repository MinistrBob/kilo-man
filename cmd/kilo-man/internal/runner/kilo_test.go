package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testMark names the call of every stand-in run of the package: no other process carries it.
const testMark = "runner-test-call"

// TestKiloCLI is the Kilo CLI stand-in: fakeKilo runs this test binary through a wrapper script,
// the scenario is set by files in KILO_TEST_CLI.
func TestKiloCLI(t *testing.T) {
	if dir := os.Getenv("KILO_TEST_CLI"); dir != "" {
		os.Exit(fakeKiloMain(dir))
	}
}

// fakeKilo writes the wrapper script named kilo into a new directory and returns the directory.
func fakeKilo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nexec \"" + os.Args[0] + "\" -test.run=^TestKiloCLI$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "kilo"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KILO_TEST_CLI", dir)
	return dir
}

// scenario stores a stand-in setting.
func scenario(t *testing.T, dir, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}

// invocations returns every CLI call of the scenario directory as one line of arguments.
func invocations(t *testing.T, dir string) []string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "args"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(content)), "\n") {
		calls = append(calls, strings.ReplaceAll(line, "\x1f", " "))
	}
	return calls
}

func fakeKiloMain(dir string) int {
	args := fakeArgs()
	// The token of the coordinator must not reach a process of the CLI: the scenario keeps what came.
	presence := "absent"
	if os.Getenv(CoordinatorTokenEnv) != "" {
		presence = "present"
	}
	if file, err := os.OpenFile(filepath.Join(dir, "token"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
		fmt.Fprintf(file, "%s=%s\n", args[0], presence)
		file.Close()
	}
	if args[0] == "heartbeat" || args[0] == "escape" {
		if args[0] == "escape" {
			// Leave the process group and the worktree: the mark of the call stays in the environment.
			if _, err := syscall.Setsid(); err != nil {
				return 96
			}
			if err := os.Chdir("/"); err != nil {
				return 96
			}
		}
		for start := time.Now(); time.Since(start) < 2*time.Minute; {
			os.WriteFile(filepath.Join(dir, "heartbeat"), []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0644)
			time.Sleep(20 * time.Millisecond)
		}
		return 0
	}
	if args[0] == "middle" {
		// A member of the group of the role that leads to a descendant outside the group and
		// lives on until the group is killed.
		child := exec.Command(os.Args[0], "-test.run=^TestKiloCLI$", "--", "escape")
		child.Env = []string{"KILO_TEST_CLI=" + dir}
		if err := child.Start(); err != nil {
			return 98
		}
		namePid(dir, child.Process.Pid)
		for start := time.Now(); time.Since(start) < 2*time.Minute; {
			time.Sleep(time.Minute)
		}
		return 0
	}
	log, err := os.OpenFile(filepath.Join(dir, "args"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return 97
	}
	fmt.Fprintln(log, strings.Join(args, "\x1f"))
	log.Close()
	if cwd, err := os.Getwd(); err == nil {
		os.WriteFile(filepath.Join(dir, "cwd"), []byte(cwd), 0644)
	}
	if setting(dir, "broken") != "" {
		fmt.Fprintln(os.Stderr, "kilo: node: not found")
		return 127
	}
	if args[0] == "--version" && setting(dir, "hold") != "" {
		// The check of the CLI holds the call after the preparation and before the role until the
		// scenario says release: the stand was restarted between the two. The number of the
		// process goes into the scenario: the test waits for its end.
		os.WriteFile(filepath.Join(dir, "prepared"), []byte(strconv.Itoa(os.Getpid())), 0644)
		for start := time.Now(); setting(dir, "release") == ""; {
			if time.Since(start) > 2*time.Minute {
				return 0
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	switch args[0] {
	case "--version":
		if setting(dir, "version") != "" {
			fmt.Println(setting(dir, "version"))
		} else {
			fmt.Println("7.8.32-test")
		}
		return 0
	case "agent":
		// A project profile is found from the working directory: agents-dir names the one with roles.
		if profile := setting(dir, "agents-dir"); profile != "" {
			cwd, _ := os.Getwd()
			if real, err := filepath.EvalSymlinks(cwd); err != nil || real != profile {
				fmt.Println("code (primary)\n  {}")
				return 0
			}
		}
		if agents := setting(dir, "agents"); agents != "" {
			fmt.Println(agents)
		} else {
			fmt.Println("code (primary)\n  {}\ndeveloper (primary)\n  {}\nreviewer (all)\n  {}")
		}
		return 0
	case "run":
		return fakeRun(dir, args)
	}
	return 64
}

// fakeArgs returns the arguments of the stand-in: the ones after --.
func fakeArgs() []string {
	for i, arg := range os.Args {
		if arg == "--" {
			return os.Args[i+1:]
		}
	}
	return nil
}

func setting(dir, name string) string {
	content, _ := os.ReadFile(filepath.Join(dir, name))
	return strings.TrimSpace(string(content))
}

// namePid writes the pid of the descendant into the scenario directory in one step: a reader
// finds either no file or the whole number, never the empty file of a write under way. The
// descendant writes its pulse on its own, so under load the pulse may be seen before the role
// got to the pid; a pid cut by the kill of the group stays in the part file and names the
// descendant as not started.
func namePid(dir string, pid int) {
	file := filepath.Join(dir, "pids")
	if os.WriteFile(file+".part", []byte(strconv.Itoa(pid)), 0644) == nil {
		_ = os.Rename(file+".part", file)
	}
}

func fakeRun(dir string, args []string) int {
	session := fmt.Sprintf("ses_%d", os.Getpid())
	for i, arg := range args {
		if arg == "--session" {
			session = args[i+1]
			if setting(dir, "lost") != "" {
				fmt.Fprintln(os.Stderr, "Session not found")
				return 1
			}
		}
	}
	event := func(kind, extra string) {
		fmt.Printf(`{"type":%q,"timestamp":1,"sessionID":%q%s}`+"\n", kind, session, extra)
	}
	fmt.Println(`! agent "nobody" not found. Falling back to default agent`)
	event("text", `,"part":{"type":"text","text":"готово"}`)
	if other := setting(dir, "other-session"); other != "" {
		// A later event names another session, and the events go on naming it.
		session = other
		event("text", `,"part":{"type":"text","text":"ещё"}`)
	}
	if mode := setting(dir, "mode"); mode == "gate" {
		// The role ends when the test lets it: the scenario directory gets the file release. No
		// descendant starts, so the end of the role confirms the stop by itself.
		for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil || time.Since(start) > 2*time.Minute {
				return 0
			}
		}
	}
	if mode := setting(dir, "mode"); mode != "" {
		name := "heartbeat"
		var env []string
		var stdio bool
		switch mode {
		case "setsid":
			name = "escape"
		case "hold":
			// Escape and keep the output of the stand-in: the pipe stays open.
			name, stdio = "escape", true
		case "vanish":
			// Escape and drop the environment: no mark of the call remains.
			name, env = "escape", []string{"KILO_TEST_CLI=" + dir}
		case "vanish-hold":
			name, env, stdio = "escape", []string{"KILO_TEST_CLI=" + dir}, true
		case "vanish-leave":
			// As vanish, and the role ends by itself: the descendant is orphaned before the look.
			name, env = "escape", []string{"KILO_TEST_CLI=" + dir}
		case "vanish-through":
			// A member of the group leads to the vanished descendant; the role ends by itself.
			name = "middle"
		}
		child := exec.Command(os.Args[0], "-test.run=^TestKiloCLI$", "--", name)
		child.Env = env
		if stdio {
			child.Stdout, child.Stderr = os.Stdout, os.Stderr
		}
		if err := child.Start(); err != nil {
			return 98
		}
		namePid(dir, child.Process.Pid)
		// The descendant must be running before the role ends by itself or settles down to wait
		// for the timeout of the call, which counts from the start of the call and waits for nobody.
		for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "heartbeat")); err == nil || time.Since(start) > 5*time.Second {
				break
			}
		}
		// The role ends by itself in the modes that leave the descendant behind; in the others it
		// waits for the timeout.
		if mode != "leave" && mode != "vanish-leave" && mode != "vanish-through" {
			time.Sleep(time.Minute)
		}
	}
	if failure := setting(dir, "error"); failure != "" {
		event("error", `,"error":`+failure)
	}
	// The last event has no newline, as it may happen at the end of a stream.
	fmt.Print(`{"type":"step_finish","timestamp":2,"sessionID":"` + session + `"}`)
	if setting(dir, "error") != "" {
		return 1
	}
	if code, err := strconv.Atoi(setting(dir, "exit")); err == nil {
		return code
	}
	return 0
}

func TestRunArgsPassEveryValueSeparately(t *testing.T) {
	const message = "Выполни issue #9: роль, модель и каталог передаются отдельно"
	dir := t.TempDir()
	cmd := Command{Role: RoleDeveloper, Model: "provider/model", Reasoning: "high", Timeout: time.Minute,
		Worktree: dir, Branch: "feature/9-single-slot", Message: message}
	want := []string{"run", "--format", "json", "--agent", "developer", "--model", "provider/model",
		"--variant", "high", "--session", "ses_1", "--dir", dir, message}
	if got := runArgs(cmd, "ses_1"); strings.Join(got, "\x1f") != strings.Join(want, "\x1f") {
		t.Errorf("runArgs() = %q; want %q", got, want)
	}

	reviewer := Command{Role: RoleReviewer, Model: "provider/model", Worktree: dir, Message: message}
	want = []string{"run", "--format", "json", "--agent", "reviewer", "--model", "provider/model", "--dir", dir, message}
	if got := runArgs(reviewer, ""); strings.Join(got, "\x1f") != strings.Join(want, "\x1f") {
		t.Errorf("runArgs() без уровня рассуждения и сессии = %q; want %q", got, want)
	}
}

func TestRunReadsSessionAndFailureFromEvents(t *testing.T) {
	for _, tc := range []struct {
		name, session, failure, exit, wantSession, wantErr string
		newSession                                         bool
	}{
		{name: "role finished", session: "ses_1", wantSession: "ses_1"},
		{name: "fresh session", newSession: true},
		{name: "error text", failure: `"сбой модели"`, newSession: true, wantErr: "сбой модели"},
		{name: "error object", failure: `{"name":"ProviderError","data":{"message":"квота исчерпана"}}`,
			newSession: true, wantErr: "квота исчерпана"},
		{name: "exit code only", exit: "3", newSession: true, wantErr: "kilo run завершился с кодом возврата 3 без подробностей"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeKilo(t)
			for name, value := range map[string]string{"error": tc.failure, "exit": tc.exit} {
				if value != "" {
					scenario(t, dir, name, value)
				}
			}
			args := []string{"run", "--format", "json"}
			if tc.session != "" {
				args = append(args, "--session", tc.session)
			}
			var output bytes.Buffer
			outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), testMark, dir, args, &output, nil)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if tc.newSession && !strings.HasPrefix(outcome.Session, "ses_") {
				t.Errorf("Session = %q; want новый идентификатор ses_…", outcome.Session)
			}
			if !tc.newSession && outcome.Session != tc.wantSession {
				t.Errorf("Session = %q; want %q", outcome.Session, tc.wantSession)
			}
			if outcome.Err != tc.wantErr || !outcome.Stopped || outcome.TimedOut {
				t.Errorf("Run() = %+v; want Err %q, Stopped, без таймаута", outcome, tc.wantErr)
			}
			if full := output.String(); !strings.Contains(full, `"sessionID":"`+outcome.Session+`"`) ||
				!strings.Contains(full, "Falling back to default agent") {
				t.Errorf("полный вывод (%d байт) не сохранил события и предупреждение CLI: %q", len(full), full)
			}
		})
	}
}

// runOf carries the result of Run from its goroutine to the test.
type runOf struct {
	outcome Outcome
	err     error
}

func TestRunTellsTheSessionWhileTheRoleRuns(t *testing.T) {
	// The session ID leaves Run with the first event that names it and does not wait for the end
	// of the role: the executor answers with it while the role works and the coordinator keeps
	// it for a snapshot. A later event that names another session is told as well; the outcome
	// carries the number the events named last, as before.
	for _, tc := range []struct {
		name, other string
		want        []string
	}{
		{name: "one session", want: []string{"ses_1"}},
		{name: "a later event names another session", other: "ses_other", want: []string{"ses_1", "ses_other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeKilo(t)
			scenario(t, dir, "mode", "gate")
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "release"), []byte("yes"), 0644) })
			if tc.other != "" {
				scenario(t, dir, "other-session", tc.other)
			}
			toldCh := make(chan string, len(tc.want)+1)
			done := make(chan runOf, 1)
			var output bytes.Buffer
			tell := func(session string) { toldCh <- session }
			go func() {
				outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), testMark, dir,
					[]string{"run", "--format", "json", "--session", "ses_1"}, &output, tell)
				done <- runOf{outcome: outcome, err: err}
			}()
			var told []string
			for len(told) < len(tc.want) {
				select {
				case session := <-toldCh:
					told = append(told, session)
				case <-time.After(10 * time.Second):
					t.Fatalf("Run() за 10 с рассказал номера %q; want %q: номер выходит наружу с первым событием",
						told, tc.want)
				}
			}
			// The role still waits for its gate: Run has not returned and told no number twice.
			select {
			case back := <-done:
				t.Fatalf("Run() вернулся до конца роли: %+v", back)
			case session := <-toldCh:
				t.Fatalf("Run() рассказал номер %q ещё раз до конца роли; want одно сообщение на число", session)
			case <-time.After(100 * time.Millisecond):
			}
			scenario(t, dir, "release", "yes")
			var back runOf
			select {
			case back = <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("Run() не вернулся после конца роли; рассказал %q", told)
			}
			if back.err != nil {
				t.Fatalf("Run() error = %v", back.err)
			}
			last := tc.want[len(tc.want)-1]
			if back.outcome.Session != last || back.outcome.Err != "" || !back.outcome.Stopped || back.outcome.TimedOut {
				t.Errorf("Run() = %+v; want итог с номером %q, без ошибки и с подтверждённой остановкой", back.outcome, last)
			}
		})
	}
}

func TestCheckRunsBeforeTheCall(t *testing.T) {
	for _, tc := range []struct {
		name, role, agents, broken, want string
	}{
		{name: "primary role", role: "developer"},
		{name: "role for every mode", role: "reviewer"},
		{name: "subagent only", role: "planner", agents: "planner (subagent)\n  {}", want: "не предоставляет роль \"planner\""},
		{name: "role missing", role: "reviewer", agents: "code (primary)\n  {}", want: "не предоставляет роль \"reviewer\""},
		{name: "cli does not run", role: "developer", broken: "yes", want: "не ответил на --version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeKilo(t)
			for name, value := range map[string]string{"agents": tc.agents, "broken": tc.broken} {
				if value != "" {
					scenario(t, dir, name, value)
				}
			}
			kilo := NewKilo(filepath.Join(dir, "kilo"))
			err := kilo.Check(context.Background(), dir, tc.role)
			if tc.want != "" {
				if !errors.Is(err, ErrIncompatible) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Check() error = %v; want %v с текстом %q", err, ErrIncompatible, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Check() error = %v", err)
			}
			var output bytes.Buffer
			if _, err := kilo.Run(context.Background(), testMark, dir, []string{"run", "--format", "json"}, &output, nil); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			want := []string{"--version", "agent list", "run --format json"}
			if got := invocations(t, dir); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("вызовы CLI = %q; want %q: проверка до первого запуска", got, want)
			}
		})
	}
}

func TestCheckReadsProfileOfTheWorktree(t *testing.T) {
	dir := fakeKilo(t)
	worktree := t.TempDir()
	scenario(t, dir, "agents", "developer (primary)\n  {}")
	kilo := NewKilo(filepath.Join(dir, "kilo"))
	ctx := context.Background()

	// The role is defined by the project profile of the worktree only.
	scenario(t, dir, "agents-dir", worktree)
	if err := kilo.Check(ctx, worktree, "developer"); err != nil {
		t.Errorf("Check() в worktree с ролью error = %v; want допуск", err)
	}
	scenario(t, dir, "agents-dir", dir)
	if err := kilo.Check(ctx, worktree, "developer"); !errors.Is(err, ErrIncompatible) {
		t.Errorf("Check() в worktree без роли error = %v; want %v", err, ErrIncompatible)
	}
	scenario(t, dir, "agents-dir", worktree)
	if err := kilo.Check(ctx, worktree, "developer"); err != nil {
		t.Errorf("Check() после возврата роли error = %v; want допуск", err)
	}
	if cwd, err := os.ReadFile(filepath.Join(dir, "cwd")); err != nil || string(cwd) != worktree {
		t.Errorf("последний запрос шёл в каталоге %q, %v; want %s", cwd, err, worktree)
	}
}

func TestRunStopsProcessGroupOnTimeout(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "sleep")
	// The timeout counts from the start of the call and waits for nobody: on a loaded runner
	// the role gets to its descendant later than in 2 s, and a call ended before that has no
	// descendant to stop. So the timeout is the headroom, as in every scenario below that reads
	// the descendant after a call ended by the timeout.
	ctx, cancel := context.WithTimeout(context.Background(), headroom)
	defer cancel()

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(ctx, testMark, dir, []string{"run", "--format", "json"}, &output, nil)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !outcome.TimedOut || !outcome.Stopped || outcome.Err != "превышен таймаут вызова: процесс и его потомки остановлены" {
		t.Errorf("Run() = %+v; want таймаут с подтверждённой остановкой", outcome)
	}
	if outcome.Session == "" {
		t.Errorf("Session пуста; want идентификатор из событий до таймаута")
	}
	assertStopped(t, dir)
}

func TestRunStopsDescendantsLeftBehind(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "leave")

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), testMark, dir, []string{"run", "--format", "json"}, &output, nil)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if outcome.Err != "" || !outcome.Stopped || outcome.TimedOut {
		t.Errorf("Run() = %+v; want завершённая роль без ошибки", outcome)
	}
	assertStopped(t, dir)
}

func TestRunKeepsCallUnconfirmedWhileDescendantLeftTheGroup(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "setsid")
	ctx, cancel := context.WithTimeout(context.Background(), headroom)
	defer cancel()

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(ctx, testMark, dir, []string{"run", "--format", "json"}, &output, nil)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !outcome.TimedOut || outcome.Stopped || !strings.Contains(outcome.Err, "не подтверждена") ||
		!strings.Contains(outcome.Err, "метка вызова") || !strings.Contains(outcome.Err, "ждёт решения человека") {
		t.Errorf("Run() = %+v; want таймаут без подтверждения остановки из-за процесса с меткой вызова", outcome)
	}
	pid := escaped(t, dir)
	assertRunning(t, dir)
	if found, err := leftovers(testMark, dir); err != nil || len(found) != 1 || found[0].pid != pid {
		t.Errorf("leftovers() = %v, %v; want потомок %d", found, err, pid)
	}

	// Without the process of the call the search by the mark and the directory finds nothing.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
	if found, err := remaining(testMark, dir); err != nil || len(found) != 0 {
		t.Errorf("remaining() = %v, %v; want ни одного процесса вызова", found, err)
	}
}

func TestRunStaysUnconfirmedWhileVanishedDescendantRuns(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "vanish")
	ctx, cancel := context.WithTimeout(context.Background(), headroom)
	defer cancel()

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(ctx, testMark, dir, []string{"run", "--format", "json"}, &output, nil)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	// The descendant left the group, the worktree and its environment: no search by the mark or
	// the directory sees it. It is seen by its parent while the tree of the call is intact, and
	// the call stays unconfirmed while it runs.
	pid := escaped(t, dir)
	assertRunning(t, dir)
	if !outcome.TimedOut || outcome.Stopped || !strings.Contains(outcome.Err, "не подтверждена") ||
		!strings.Contains(outcome.Err, "ждёт решения человека") || !strings.Contains(outcome.Err, fmt.Sprintf("pid %d", pid)) {
		t.Errorf("Run() = %+v; want таймаут без подтверждения остановки из-за потомка %d вне группы", outcome, pid)
	}
	if found, err := leftovers(testMark, dir); err != nil || len(found) != 0 {
		t.Errorf("leftovers() = %v, %v; want потомок не виден ни по метке, ни по каталогу", found, err)
	}
}

func TestRunStaysUnconfirmedWhileVanishedDescendantOutlivesTheRole(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "vanish-leave")

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), testMark, dir, []string{"run", "--format", "json"}, &output, nil)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	// The role ended by itself and its descendant was orphaned before any look: it left the group,
	// the worktree and its environment, and no search by the mark or the directory sees it. The
	// executor adopts the orphan, and the call stays unconfirmed while it runs.
	pid := escaped(t, dir)
	assertRunning(t, dir)
	if outcome.TimedOut || outcome.Stopped || !strings.Contains(outcome.Err, "не подтверждена") ||
		!strings.Contains(outcome.Err, "ждёт решения человека") || !strings.Contains(outcome.Err, fmt.Sprintf("pid %d", pid)) {
		t.Errorf("Run() = %+v; want роль без таймаута и без подтверждения остановки из-за потомка %d вне группы", outcome, pid)
	}
	if found, err := leftovers(testMark, dir); err != nil || len(found) != 0 {
		t.Errorf("leftovers() = %v, %v; want потомок не виден ни по метке, ни по каталогу", found, err)
	}
}

func TestRunStaysUnconfirmedWhileVanishedDescendantSitsBehindAMember(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "vanish-through")

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), testMark, dir, []string{"run", "--format", "json"}, &output, nil)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	// The role ended by itself and left a member of its group behind; the member leads to a
	// descendant outside the group that dropped its mark. The member dies with the group, the
	// descendant does not: the call stays unconfirmed while it runs.
	pid := escaped(t, dir)
	assertRunning(t, dir)
	if outcome.TimedOut || outcome.Stopped || !strings.Contains(outcome.Err, "не подтверждена") ||
		!strings.Contains(outcome.Err, "ждёт решения человека") || !strings.Contains(outcome.Err, fmt.Sprintf("pid %d", pid)) {
		t.Errorf("Run() = %+v; want роль без таймаута и без подтверждения остановки из-за потомка %d вне группы", outcome, pid)
	}
}

func TestRunReturnsWhileDescendantKeepsTheOutputPipes(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "hold")
	stopEscaped(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), headroom)
	defer cancel()

	var output bytes.Buffer
	got := bounded(t, hangBound, func() outcomeOf {
		outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(ctx, testMark, dir, []string{"run", "--format", "json"}, &output, nil)
		return outcomeOf{outcome: outcome, err: err}
	})
	if got.err != nil {
		t.Fatalf("Run() error = %v", got.err)
	}
	pid := escaped(t, dir)
	if !got.outcome.TimedOut || got.outcome.Stopped || !strings.Contains(got.outcome.Err, "не подтверждена") ||
		!strings.Contains(got.outcome.Err, fmt.Sprintf("pid %d", pid)) {
		t.Errorf("Run() = %+v; want таймаут без подтверждения остановки, потомок %d держит вывод", got.outcome, pid)
	}
	assertRunning(t, dir)
}

func TestRunReturnsWhileVanishedDescendantKeepsTheOutputPipes(t *testing.T) {
	dir := fakeKilo(t)
	scenario(t, dir, "mode", "vanish-hold")
	stopEscaped(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), headroom)
	defer cancel()

	var output bytes.Buffer
	got := bounded(t, hangBound, func() outcomeOf {
		outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(ctx, testMark, dir, []string{"run", "--format", "json"}, &output, nil)
		return outcomeOf{outcome: outcome, err: err}
	})
	if got.err != nil {
		t.Fatalf("Run() error = %v", got.err)
	}
	// The descendant keeps the output: the call must not wait for it, and the stop stays
	// unconfirmed even though the kill of the group has ended.
	pid := escaped(t, dir)
	if !got.outcome.TimedOut || got.outcome.Stopped || !strings.Contains(got.outcome.Err, "держат каналы вывода") ||
		!strings.Contains(got.outcome.Err, fmt.Sprintf("pid %d", pid)) || !strings.Contains(got.outcome.Err, "ждёт решения человека") {
		t.Errorf("Run() = %+v; want таймаут без подтверждения остановки из-за открытого вывода", got.outcome)
	}
	assertRunning(t, dir)
}

func TestEnvironmentCarriesOnlyTheMarkOfTheCall(t *testing.T) {
	t.Setenv(CallMark, "mark-of-another-call")
	t.Setenv("KILO_MAN_TEST_VALUE", "kept")
	t.Setenv(CoordinatorTokenEnv, "secret-example")
	marks, kept := 0, false
	for _, entry := range environment("mark") {
		switch entry {
		case CallMark + "=mark":
			marks++
		case "KILO_MAN_TEST_VALUE=kept":
			kept = true
		case CoordinatorTokenEnv + "=secret-example":
			t.Errorf("environment() передаёт токен координатора роли: %q", entry)
		}
		if strings.HasPrefix(entry, CallMark+"=") && entry != CallMark+"=mark" {
			t.Errorf("environment() держит прежнюю метку %q", entry)
		}
	}
	if marks != 1 || !kept {
		t.Errorf("environment(): меток вызова %d, прочие переменные сохранены %t; want одна метка и прежние переменные", marks, kept)
	}
}

func TestTheCoordinatorTokenStaysOutOfTheProcessesOfTheCli(t *testing.T) {
	// В локальном режиме runner работает в окружении самого координатора, а токен КМ приходит в
	// него из KILO_MAN_GITHUB_TOKEN. Ни запрос проверки CLI, ни вызов роли не должны его получить:
	// у агентов нет учётных данных КМ.
	t.Setenv(CoordinatorTokenEnv, "secret-example")
	dir := fakeKilo(t)
	kilo := NewKilo(filepath.Join(dir, "kilo"))
	if err := kilo.Check(context.Background(), dir, RoleDeveloper); err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	var output bytes.Buffer
	if _, err := kilo.Run(context.Background(), testMark, dir, []string{"run", "--format", "json"}, &output, nil); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if seen, err := os.ReadFile(filepath.Join(dir, "token")); err != nil ||
		string(seen) != "--version=absent\nagent=absent\nrun=absent\n" {
		t.Errorf("токен координатора в окружении процессов CLI = %q, %v; want absent во всех трёх", seen, err)
	}
}

func TestLivingNamesOnlyTheProcessesStillRunning(t *testing.T) {
	self, err := readStat(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ended := exec.Command(os.Args[0], "-test.run=^$") // the test binary runs no test and exits
	if err := ended.Start(); err != nil {
		t.Fatal(err)
	}
	before, err := readStat(ended.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := ended.Wait(); err != nil {
		t.Fatal(err)
	}
	// A process seen outside the group keeps the call unconfirmed only while it runs: one that
	// has ended, or whose pid a later process took, is not named anymore.
	seen := []leftover{
		{pid: os.Getpid(), why: "текущий процесс"},
		{pid: os.Getpid(), why: "pid занят позже", start: self.start + 1},
		{pid: ended.Process.Pid, why: "завершившийся процесс", start: before.start},
	}
	if got := living(seen); len(got) != 1 || got[0].pid != os.Getpid() {
		t.Errorf("living() = %v; want только текущий процесс", got)
	}
}

func TestAdoptedTellsTheOrphansOfTheCallFromTheRest(t *testing.T) {
	self, err := readStat(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	// The test binary started before every process below: its start time stands for the one of
	// the leader of the call, whose pid does not matter to adopted.
	leader := leaderRef{pid: os.Getpid(), start: self.start}
	start := func(group bool, env ...string) int {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestKiloCLI$", "--", "heartbeat")
		cmd.Env = env
		if group {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		})
		return cmd.Process.Pid
	}
	ours := start(true, "KILO_TEST_CLI=/nonexistent", CallMark+"=ours")
	theirs := start(true, "KILO_TEST_CLI=/nonexistent", CallMark+"=theirs")
	bare := start(true, "KILO_TEST_CLI=/nonexistent")
	own := start(false, "KILO_TEST_CLI=/nonexistent", CallMark+"=ours") // in the group of the executor
	ofOurs, err := readStat(ours)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		pid    int
		mark   string
		leader int64
		want   bool
	}{
		{name: "orphan of the call", pid: ours, mark: "ours", leader: self.start, want: true},
		{name: "orphan without a mark", pid: bare, mark: "ours", leader: self.start, want: true},
		{name: "orphan of another call", pid: theirs, mark: "ours", leader: self.start},
		{name: "process of the executor itself", pid: own, mark: "ours", leader: self.start},
		{name: "process older than the call", pid: ours, mark: "ours", leader: ofOurs.start + 1},
	} {
		st, err := readStat(tc.pid)
		if err != nil {
			t.Fatal(err)
		}
		if got := adopted(tc.pid, st, leaderRef{pid: leader.pid, start: tc.leader}, tc.mark); got != tc.want {
			t.Errorf("adopted(%s) = %t; want %t", tc.name, got, tc.want)
		}
	}
	// The leader of a running call is no orphan, whatever its mark says.
	running.add(leaderRef{pid: ours, start: ofOurs.start})
	if adopted(ours, ofOurs, leader, "ours") {
		t.Errorf("adopted(лидер выполняющегося вызова) = true; want false")
	}
	running.remove(leaderRef{pid: ours, start: ofOurs.start})
}

// TestReapWaitsForTheGroupOfTheCallToEnd covers the end of the kill of a call: the processes of
// the group end at their own pace, and the one that is still in the system when the executor
// looks is collected once it has ended, so reap returns only when the group has left the system.
// A process of the group that stays ends the wait at the bound and is left alone.
func TestReapWaitsForTheGroupOfTheCallToEnd(t *testing.T) {
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestKiloCLI$", "--", "heartbeat")
		cmd.Env = []string{"KILO_TEST_CLI=/nonexistent"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	// The process of the group ends while reap already looks: nobody waits for it but reap.
	slow := start()
	defer func() { syscall.Kill(slow.Process.Pid, syscall.SIGKILL); _ = slow.Wait() }()
	seenInItsGroup(t, slow.Process.Pid)
	returned := make(chan time.Time, 1)
	go func() {
		reap(slow.Process.Pid, reapDelay, reapOnce)
		returned <- time.Now()
	}()
	time.Sleep(300 * time.Millisecond)
	if dead(slow.Process.Pid) {
		t.Fatal("процесс группы закончился до сигнала")
	}
	// What /proc shows of the group before the signal and after the return is the diagnosis of a
	// reap that returned too early: a group seen there was in the system all along.
	before := groupInProc(slow.Process.Pid)
	killed := time.Now()
	if err := syscall.Kill(slow.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	at := <-returned
	after := groupInProc(slow.Process.Pid)
	if at.Before(killed) {
		t.Errorf("reap() вернулся в %s, до конца процесса группы; want после того, как группа покинула систему.\n"+
			"группа в /proc до сигнала: %s\nгруппа в /proc после возврата: %s",
			at.Format(time.RFC3339Nano), before, after)
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", slow.Process.Pid)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("процесс группы %d остаётся у исполнителя как зомби: %v; группа в /proc после возврата: %s",
			slow.Process.Pid, err, after)
	}

	// A process of the group that stays: the wait ends at the bound and the process is left alone.
	stays := start()
	defer func() { syscall.Kill(stays.Process.Pid, syscall.SIGKILL); _ = stays.Wait() }()
	seenInItsGroup(t, stays.Process.Pid)
	const bound = 100 * time.Millisecond
	at = time.Now()
	reap(stays.Process.Pid, bound, reapOnce)
	if waited := time.Since(at); waited < bound {
		t.Errorf("reap() ждал %s; want не меньше предела %s; группа в /proc: %s", waited, bound, groupInProc(stays.Process.Pid))
	}
	if st, err := readStat(stays.Process.Pid); err != nil || dead(stays.Process.Pid) {
		t.Errorf("процесс группы после ожидания = %+v, %v; want работающий процесс, его никто не трогал", st, err)
	}
}

// TestReapKeepsLookingAfterAFailedLook covers a look that tells nothing: under load a process of
// the system leaves between the listing of /proc and the read of its record, and the look fails.
// Such a look is not an empty group: the wait goes on until a look saw no process of the group,
// or until the bound ran out.
func TestReapKeepsLookingAfterAFailedLook(t *testing.T) {
	const group = 1
	failure := errors.New("чтение /proc: proc/1/stat: no such process")
	answers := []struct {
		left int
		err  error
	}{{0, failure}, {0, failure}, {1, nil}, {0, failure}, {0, nil}}
	calls := 0
	look := func(int) (int, error) {
		if calls >= len(answers) {
			return 1, nil // a reap that went on looking would still find the group there
		}
		answer := answers[calls]
		calls++
		return answer.left, answer.err
	}
	at := time.Now()
	reap(group, time.Second, look)
	wantIn := time.Duration(len(answers)-1) * reapPause
	waited := time.Since(at)
	if calls != len(answers) || waited < wantIn {
		t.Errorf("reap() сделал %d взглядов за %s; want %d не быстрее чем за %s: взгляд с ошибкой не значит пустую группу",
			calls, waited, len(answers), wantIn)
	}

	// Looks that keep failing are waited for up to the bound, like a group that stays.
	calls = 0
	failing := func(int) (int, error) {
		calls++
		return 0, failure
	}
	at = time.Now()
	const bound = 100 * time.Millisecond
	reap(group, bound, failing)
	waited = time.Since(at)
	if calls < 2 || waited < bound {
		t.Errorf("reap() при взглядах с ошибкой сделал %d взглядов за %s; want ожидание до предела %s", calls, waited, bound)
	}
}

// seenInItsGroup waits until /proc shows the process in the process group of its own pid: the
// process gets the group at its start, and the looks at /proc must find it there from the first
// one, whatever the pace of the runner.
func seenInItsGroup(t *testing.T, pid int) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		st, err := readStat(pid)
		if err == nil && st.pgrp == pid {
			return
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("процесс %d не виден в /proc в группе своего pid: %+v, %v", pid, st, err)
		}
	}
}

// groupInProc names the processes of the group as /proc shows them now, for the diagnosis of a
// reap that returned too early: a group that is seen was in the system all along.
func groupInProc(group int) string {
	tree, err := snapshot()
	if err != nil {
		return "снимок /proc не удался: " + err.Error()
	}
	var found []string
	for pid, st := range tree {
		if st.pgrp == group {
			found = append(found, fmt.Sprintf("pid %d (состояние %s, родитель %d)", pid, st.state, st.ppid))
		}
	}
	if len(found) == 0 {
		return "группа в /proc не видна"
	}
	slices.Sort(found)
	return strings.Join(found, ", ")
}

// outcomeOf carries the result of Run through bounded.
type outcomeOf struct {
	outcome Outcome
	err     error
}

// bounded runs the call in its own goroutine and fails the test when it does not return within
// the bound: a hang must be reported, not waited for.
func bounded[T any](t *testing.T, bound time.Duration, call func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- call() }()
	select {
	case value := <-done:
		return value
	case <-time.After(bound):
		var zero T
		t.Fatalf("вызов не вернулся за %s", bound)
		return zero
	}
}

// stopEscaped stops the descendant of the stand-in after the test even when the test fails
// before the pid has been read.
func stopEscaped(t *testing.T, dir string) {
	t.Cleanup(func() {
		content, err := os.ReadFile(filepath.Join(dir, "pids"))
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(string(content)); err == nil {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

// assertStopped checks that the descendant the stand-in started has stopped and, as the adopted
// zombie of the executor, has been collected.
func assertStopped(t *testing.T, dir string) {
	t.Helper()
	pid := escaped(t, dir)
	if !dead(pid) {
		t.Fatalf("потомок %d остаётся в системе", pid)
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("потомок %d остаётся у исполнителя как зомби: %v", pid, err)
	}
	// A write that the descendant had already started may land after Run has returned.
	time.Sleep(100 * time.Millisecond)
	first := heartbeat(dir)
	time.Sleep(400 * time.Millisecond)
	if second := heartbeat(dir); second != first {
		t.Fatalf("потомок %d не остановлен: пульс %q сменился на %q", pid, first, second)
	}
}

// heartbeat returns the last pulse of the descendant of the stand-in.
func heartbeat(dir string) string {
	content, _ := os.ReadFile(filepath.Join(dir, "heartbeat"))
	return string(content)
}

// escaped returns the pid of the descendant the stand-in started and stops it after the test.
// A descendant that has not started is reported with what the scenario directory holds at the
// moment: the files the role wrote show how far it got.
func escaped(t *testing.T, dir string) int {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "pids"))
	if err != nil {
		t.Fatalf("потомок не успел начаться: %v; %s", err, standListing(dir))
	}
	pid, err := strconv.Atoi(string(content))
	if err != nil {
		t.Fatalf("pid потомка %q: %v", content, err)
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

// standListing names what the scenario directory of the stand-in holds at the moment, each file
// with its size and age, and how long ago the stand-in was made: the diagnosis of a descendant
// that has not started. The oldest file is the wrapper script, written when the stand-in was
// made; the age of the files the role wrote tells when it ran.
func standListing(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "каталог стенда не читается: " + err.Error()
	}
	now, made := time.Now(), time.Time{}
	var found []string
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			found = append(found, entry.Name()+" (не читается)")
			continue
		}
		if made.IsZero() || info.ModTime().Before(made) {
			made = info.ModTime()
		}
		found = append(found, fmt.Sprintf("%s (%d Б, %s назад)", entry.Name(), info.Size(),
			now.Sub(info.ModTime()).Round(time.Millisecond)))
	}
	if len(found) == 0 {
		return "каталог стенда пуст"
	}
	slices.Sort(found)
	listing := "в каталоге стенда: " + strings.Join(found, ", ")
	if made.IsZero() {
		return listing
	}
	return fmt.Sprintf("стенд создан %s назад; %s", now.Sub(made).Round(time.Millisecond), listing)
}

// assertRunning waits for a new heartbeat of the descendant: the descendant is alive.
func assertRunning(t *testing.T, dir string) {
	t.Helper()
	first := heartbeat(dir)
	for start := time.Now(); heartbeat(dir) == first; {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("потомок не работает: пульс %q не меняется", first)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// gone waits until the process has left the system or has become a zombie.
func gone(t *testing.T, pid int) {
	t.Helper()
	for start := time.Now(); !dead(pid); {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("процесс %d остаётся в системе", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
