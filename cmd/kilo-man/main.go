package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/projectspec"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

const checkSpecUsage = "kilo-man check-spec --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA>\n"
const connectUsage = "kilo-man connect --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA> --github <owner/name> --issue <номер>\n"
const runUsage = "kilo-man run --db <база SQLite> --task <id> --repo <репозиторий ТП> --worktree <путь> --branch <ветка> --role <роль> --model <модель> --timeout <длительность> --message <текст>\n"
const dispatchUsage = "kilo-man dispatch --db <база SQLite> --task <id> --github <owner/name> --repo <репозиторий ТП> --worktree <путь> --branch <ветка> --spec <ссылка> --checks <имена через запятую> --reviewer <учётная запись> --model <модель> [--base <ветка ТП>] [--timeout <длительность>] [--reworks <предел>] [--kilo <путь>] [--slots <предел>] [--recover | --recheck]\n"
const admitUsage = "kilo-man admit --db <база SQLite> --task <id> --github <owner/name> --checks <имена через запятую> --reviewer <учётная запись> --allow <путь> [--base <ветка ТП>]\n"
const mergeUsage = "kilo-man merge --db <база SQLite> --task <id> --github <owner/name> --checks <имена через запятую> --reviewer <учётная запись> --allow <путь> [--base <ветка ТП>] [--merge-method <merge|squash|rebase>]\n"
const usage = "kilo-man — координатор разработки\n\nkilo-man [--help]\n" + checkSpecUsage + connectUsage + runUsage + dispatchUsage + admitUsage + mergeUsage

// githubAPIEnv overrides the GitHub REST API base URL.
const githubAPIEnv = "KILO_MAN_GITHUB_API_URL"

// roleTimeout is the time limit of one call when the role does not set its own.
const roleTimeout = 30 * time.Minute

type connectResult struct {
	Spec  projectspec.Result `json:"spec"`
	Issue github.Issue       `json:"issue"`
}

type callResult struct {
	ID      int64  `json:"id"`
	State   string `json:"state"`
	Session string `json:"session"`
	Output  string `json:"output"`
	Error   string `json:"error"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "check-spec":
		return runCheckSpec(args[1:], stdout, stderr)
	case "connect":
		return runConnect(args[1:], stdout, stderr)
	case "run":
		return runCall(args[1:], stdout, stderr)
	case "dispatch":
		return runDispatch(args[1:], stdout, stderr)
	case "admit":
		return runAdmit(args[1:], stdout, stderr)
	case "merge":
		return runMerge(args[1:], stdout, stderr)
	}

	fmt.Fprintf(stderr, "Неизвестный аргумент %q.\n", args[0])
	fmt.Fprint(stderr, usage)
	return 2
}

type specFlags struct {
	repo, path, ref, accepted string
}

func parseSpecFlags(flags *flag.FlagSet) *specFlags {
	s := &specFlags{}
	flags.StringVar(&s.repo, "repo", "", "локальный репозиторий Git")
	flags.StringVar(&s.path, "path", "", "путь к ТЗ от корня репозитория")
	flags.StringVar(&s.ref, "ref", "", "проверяемая ссылка Git")
	flags.StringVar(&s.accepted, "accepted", "", "полный SHA принятого коммита")
	return s
}

func (s specFlags) missing() bool {
	return s.repo == "" || s.path == "" || s.ref == "" || s.accepted == ""
}

func runCheckSpec(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check-spec", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, checkSpecUsage) }
	spec := parseSpecFlags(flags)
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || spec.missing() {
		fmt.Fprintln(stderr, "Укажите все четыре параметра check-spec без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	result, err := projectspec.Check(spec.repo, spec.path, spec.ref, spec.accepted)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "ТЗ %q: не удалось вывести результат: %v\n", spec.path, err)
		return 1
	}
	return 0
}

func runConnect(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, connectUsage) }
	spec := parseSpecFlags(flags)
	githubRepo := flags.String("github", "", "репозиторий GitHub в виде owner/name")
	issue := flags.Int("issue", 0, "номер подготовленной issue")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || spec.missing() || *githubRepo == "" || *issue <= 0 {
		fmt.Fprintln(stderr, "Укажите --repo, --path, --ref, --accepted, --github и положительный --issue без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	checked, err := projectspec.Check(spec.repo, spec.path, spec.ref, spec.accepted)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	client := github.NewClient(githubAPIURL(), &http.Client{Timeout: 30 * time.Second})
	prepared, err := client.Issue(context.Background(), *githubRepo, *issue)
	if err != nil {
		fmt.Fprintf(stderr, "Подключение остановлено: %v.\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(connectResult{Spec: checked, Issue: prepared}); err != nil {
		fmt.Fprintf(stderr, "ТЗ %q: не удалось вывести результат: %v\n", spec.path, err)
		return 1
	}
	return 0
}

// runCall prepares the worktree of the task when it has none and runs one call of the role
// through the slot of the task. The result of the call goes to stdout, a refusal to start
// and the failure of the role go to stderr.
func runCall(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, runUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	repo := flags.String("repo", "", "локальный репозиторий ТП")
	base := flags.String("base", "origin/develop", "ветка ТП, от которой задача начинает свою")
	worktree := flags.String("worktree", "", "абсолютный путь worktree задачи")
	branch := flags.String("branch", "", "ветка задачи")
	role := flags.String("role", "", "роль, например developer или reviewer")
	model := flags.String("model", "", "модель в виде provider/model")
	variant := flags.String("variant", "", "поддерживаемый моделью уровень рассуждения")
	timeout := flags.Duration("timeout", roleTimeout, "предел времени вызова")
	message := flags.String("message", "", "сообщение по issue")
	fresh := flags.Bool("fresh", false, "новая сессия даже у developer")
	kilo := flags.String("kilo", "kilo", "путь к Kilo CLI")
	slots := flags.Int("slots", 1, "общий предел одновременно работающих агентов")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *task <= 0 || *repo == "" || *worktree == "" || *branch == "" ||
		*role == "" || *model == "" || *message == "" {
		fmt.Fprintln(stderr, "Укажите --db, положительный --task, --repo, --worktree, --branch, --role, --model и --message без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	calls, err := runner.NewCalls(st, runner.NewKilo(*kilo), runner.Workspace{Repo: *repo, Base: *base},
		*slots, filepath.Join(filepath.Dir(*db), "logs"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx := context.Background()
	if _, err := calls.Assign(ctx, *task, *worktree, *branch); err != nil {
		fmt.Fprintf(stderr, "Запуск остановлен до правок: %v.\n", err)
		return 1
	}
	call, err := calls.Call(ctx, *task, runner.Command{Role: *role, Model: *model, Reasoning: *variant,
		Timeout: *timeout, Worktree: *worktree, Branch: *branch, Message: *message, Fresh: *fresh})
	if err != nil {
		fmt.Fprintf(stderr, "Запуск остановлен до правок: %v.\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(callResult{ID: call.ID, State: call.State, Session: call.Session,
		Output: call.Output, Error: call.Err}); err != nil {
		fmt.Fprintf(stderr, "Вызов %d: не удалось вывести результат: %v\n", call.ID, err)
		return 1
	}
	if call.State != store.CallStopped || call.Err != "" {
		fmt.Fprintf(stderr, "Вызов %d: %s: %s\n", call.ID, call.State, call.Err)
		return 1
	}
	return 0
}

func githubAPIURL() string {
	if custom := strings.TrimSpace(os.Getenv(githubAPIEnv)); custom != "" {
		return custom
	}
	return "https://api.github.com"
}

// localRoles is the executor of this build for the dispatcher. The executor runs the roles
// without containers here, so it cannot look into the process of a call of a former process:
// its check does not confirm the stop of such a call, and the task waits for the human. The
// wrapper stands in until the executor learns to check the call by its container; then
// dispatch gets the executor itself, whose Recheck confirms the stop by the container.
type localRoles struct {
	*runner.Calls
}

func (l localRoles) Recheck(ctx context.Context, call store.Call) (store.Call, error) {
	return store.Call{}, fmt.Errorf("попытка %d: %w (вызов %d)", call.AttemptID, store.ErrNoContainer, call.ID)
}

// runDispatch performs one step of the dispatcher for the task. The result goes to stdout as
// JSON with the stage, the reason and the HEAD; a failed step leaves the attempt where it
// stood and names the cause on stderr. With --recover the step is the check of the attempt
// after a restart of the coordinator, with --recheck its repetition on request of the operator;
// both issue no role.
func runDispatch(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, dispatchUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	githubRepo := flags.String("github", "", "репозиторий GitHub ТП в виде owner/name")
	repo := flags.String("repo", "", "локальный репозиторий ТП")
	base := flags.String("base", "origin/develop", "рабочая ветка ТП в виде origin/develop или develop")
	worktree := flags.String("worktree", "", "абсолютный путь worktree первой выдачи")
	branch := flags.String("branch", "", "ветка задачи")
	spec := flags.String("spec", "", "ссылка на принятую редакцию ТЗ")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	model := flags.String("model", "", "модель в виде provider/model")
	timeout := flags.Duration("timeout", roleTimeout, "предел времени вызова")
	reworks := flags.Int("reworks", 0, "предел доработок задачи, по умолчанию 3")
	kilo := flags.String("kilo", "kilo", "путь к Kilo CLI")
	slots := flags.Int("slots", 1, "общий предел одновременно работающих агентов")
	recover := flags.Bool("recover", false, "сверить попытку после перезапуска КМ до повторной выдачи")
	recheck := flags.Bool("recheck", false, "повторить сверку вызова без подтверждения остановки по запросу оператора")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *recover && *recheck {
		fmt.Fprintln(stderr, "Укажите --recover или --recheck, но не оба вместе.")
		flags.Usage()
		return 2
	}
	names := checkNames(*checks)
	if flags.NArg() != 0 || *db == "" || *task <= 0 || *githubRepo == "" || *repo == "" || *worktree == "" ||
		*branch == "" || *spec == "" || *reviewer == "" || *model == "" || len(names) == 0 {
		fmt.Fprintln(stderr, "Укажите --db, положительный --task, --github, --repo, --worktree, --branch, --spec, --checks, --reviewer и --model без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	calls, err := runner.NewCalls(st, runner.NewKilo(*kilo), runner.Workspace{Repo: *repo, Base: *base},
		*slots, filepath.Join(filepath.Dir(*db), "logs"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	dispatcher, err := dispatch.New(st, github.NewClient(githubAPIURL(), &http.Client{Timeout: 30 * time.Second}),
		localRoles{calls},
		dispatch.Config{Repo: *githubRepo, Base: prBranch(*base), Worktree: *worktree, Branch: *branch,
			Spec: *spec, Checks: names, Reviewer: *reviewer, Model: *model, Timeout: *timeout, Reworks: *reworks,
			Slots: *slots})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	lead, what, undone := dispatcher.Step, "Шаг", "не выполнен"
	if *recover || *recheck {
		lead, what, undone = dispatcher.Recheck, "Сверка", "не выполнена"
		if *recover {
			lead = dispatcher.Recover
		}
	}
	result, err := lead(context.Background(), *task)
	if err != nil {
		fmt.Fprintf(stderr, "%s диспетчера %s, прежнее состояние сохранено: %v.\n", what, undone, err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "Задача %d: не удалось вывести результат: %v\n", *task, err)
		return 1
	}
	return 0
}

// runAdmit checks the merge admission of the task for the current HEAD of its pull request.
// The decision goes to stdout as JSON with the expected HEAD and the reasons of the hold; a
// pull request that is held is a successful check. A verdict of the reviewer published in the
// discussion and confirmed by the rules of the dispatcher is stored, as the step would store
// it. When GitHub is unavailable nothing is decided: the cause names itself on stderr and no
// decision claims admission.
func runAdmit(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("admit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, admitUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	githubRepo := flags.String("github", "", "репозиторий GitHub ТП в виде owner/name")
	base := flags.String("base", "origin/develop", "рабочая ветка ТП в виде origin/develop или develop")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	var allowed []string
	flags.Func("allow", "разрешённый путь ТП, файл или каталог; повторяется для каждого пути", func(path string) error {
		allowed = append(allowed, path)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	names := checkNames(*checks)
	if flags.NArg() != 0 || *db == "" || *task <= 0 || *githubRepo == "" || *reviewer == "" || len(names) == 0 {
		fmt.Fprintln(stderr, "Укажите --db, положительный --task, --github, --checks и --reviewer без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	admission, err := dispatch.NewAdmission(st, github.NewClient(githubAPIURL(), &http.Client{Timeout: 30 * time.Second}),
		dispatch.AdmissionConfig{Repo: *githubRepo, Base: prBranch(*base), Checks: names, Allowed: allowed, Reviewer: *reviewer})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	decision, err := admission.Admit(context.Background(), *task)
	if err != nil {
		fmt.Fprintf(stderr, "Допуск к мержу не проверен, прежнее состояние сохранено: %v.\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(decision); err != nil {
		fmt.Fprintf(stderr, "Задача %d: не удалось вывести решение: %v\n", *task, err)
		return 1
	}
	return 0
}

// runMerge performs one merge step of the task: the admission for the current HEAD of its pull
// request, the request to GitHub and the observation of the checks of the push to the working
// branch. The result goes to stdout as JSON with the stage, the reason, the HEAD of the pull
// request, the commit of the merge and the decision of the admission; a failed step leaves the
// attempt where it stood and names the cause on stderr.
func runMerge(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("merge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, mergeUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	githubRepo := flags.String("github", "", "репозиторий GitHub ТП в виде owner/name")
	base := flags.String("base", "origin/develop", "рабочая ветка ТП в виде origin/develop или develop")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	method := flags.String("merge-method", github.MergeCommit, "метод мержа: merge, squash или rebase")
	var allowed []string
	flags.Func("allow", "разрешённый путь ТП, файл или каталог; повторяется для каждого пути", func(path string) error {
		allowed = append(allowed, path)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	names := checkNames(*checks)
	if flags.NArg() != 0 || *db == "" || *task <= 0 || *githubRepo == "" || *reviewer == "" || len(names) == 0 {
		fmt.Fprintln(stderr, "Укажите --db, положительный --task, --github, --checks и --reviewer без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	merger, err := dispatch.NewMerger(st, github.NewClient(githubAPIURL(), &http.Client{Timeout: 30 * time.Second}),
		dispatch.MergeConfig{Repo: *githubRepo, Base: prBranch(*base), Checks: names, Reviewer: *reviewer,
			Allowed: allowed, Method: *method})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	result, err := merger.Merge(context.Background(), *task)
	if err != nil {
		fmt.Fprintf(stderr, "Шаг мержа диспетчера не выполнен, прежнее состояние сохранено: %v.\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "Задача %d: не удалось вывести результат: %v\n", *task, err)
		return 1
	}
	return 0
}

// checkNames splits the comma-separated names of the required checks and drops the empty ones.
func checkNames(checks string) []string {
	var names []string
	for _, name := range strings.Split(checks, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// prBranch names the base branch of the pull request for the working branch of the target
// project: origin/develop gives develop, a name without a remote stays as it is.
func prBranch(base string) string {
	if _, name, found := strings.Cut(base, "/"); found && !strings.Contains(name, "/") {
		return name
	}
	return base
}
