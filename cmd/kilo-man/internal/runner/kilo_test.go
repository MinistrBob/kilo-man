package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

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
	if args[0] == "heartbeat" {
		for {
			os.WriteFile(filepath.Join(dir, "heartbeat"), []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0644)
			time.Sleep(20 * time.Millisecond)
		}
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
	if mode := setting(dir, "mode"); mode != "" {
		child := exec.Command(os.Args[0], "-test.run=^TestKiloCLI$", "--", "heartbeat")
		if err := child.Start(); err != nil {
			return 98
		}
		os.WriteFile(filepath.Join(dir, "pids"), []byte(strconv.Itoa(child.Process.Pid)), 0644)
		// The descendant must be running before the process ends or the timeout starts to count.
		for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "heartbeat")); err == nil || time.Since(start) > 5*time.Second {
				break
			}
		}
		if mode == "sleep" {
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
			outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), dir, args, &output)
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
			if _, err := kilo.Run(context.Background(), dir, []string{"run", "--format", "json"}, &output); err != nil {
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var output bytes.Buffer
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(ctx, dir, []string{"run", "--format", "json"}, &output)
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
	outcome, err := NewKilo(filepath.Join(dir, "kilo")).Run(context.Background(), dir, []string{"run", "--format", "json"}, &output)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if outcome.Err != "" || !outcome.Stopped || outcome.TimedOut {
		t.Errorf("Run() = %+v; want завершённая роль без ошибки", outcome)
	}
	assertStopped(t, dir)
}

// assertStopped waits for the descendant the stand-in started and checks that it has stopped.
func assertStopped(t *testing.T, dir string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "pids"))
	if err != nil {
		t.Fatalf("потомок не успел начаться: %v", err)
	}
	pid, err := strconv.Atoi(string(content))
	if err != nil {
		t.Fatalf("pid потомка %q: %v", content, err)
	}
	beat := func() string {
		content, _ := os.ReadFile(filepath.Join(dir, "heartbeat"))
		return string(content)
	}
	// A write that the descendant had already started may land after Run has returned.
	time.Sleep(100 * time.Millisecond)
	first := beat()
	time.Sleep(400 * time.Millisecond)
	if second := beat(); second == "" || second != first {
		t.Fatalf("потомок %d не остановлен: пульс %q сменился на %q", pid, first, second)
	}
}
