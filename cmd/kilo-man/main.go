package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/projectspec"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/web"
)

const checkSpecUsage = "kilo-man check-spec --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA>\n"
const connectUsage = "kilo-man connect --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA> --github <owner/name> --issue <номер>\n"
const executorFlagsUsage = "[--executor-image <образ> --executor-network <сеть> [--executor-user uid:gid] [--executor-binds host:container[:mode]]... [--executor-env-file <файл>]... [--docker <сокет>]]"
const runUsage = "kilo-man run --db <база SQLite> --task <id> --repo <репозиторий ТП> --worktree <путь> --branch <ветка> --role <роль> --model <модель> --timeout <длительность> --message <текст> " + executorFlagsUsage + "\n"
const dispatchUsage = "kilo-man dispatch --db <база SQLite> --task <id> --github <owner/name> --repo <репозиторий ТП> --worktree <путь> --branch <ветка> --spec <ссылка> --checks <имена через запятую> --reviewer <учётная запись> --model <модель> [--base <ветка ТП>] [--timeout <длительность>] [--reworks <предел>] [--kilo <путь>] [--slots <предел>] [--recover | --recheck] " + executorFlagsUsage + "\n"
const admitUsage = "kilo-man admit --db <база SQLite> --task <id> --github <owner/name> --checks <имена через запятую> --reviewer <учётная запись> --allow <путь> [--base <ветка ТП>] " + executorFlagsUsage + "\n"
const mergeUsage = "kilo-man merge --db <база SQLite> --task <id> --github <owner/name> --checks <имена через запятую> --reviewer <учётная запись> --allow <путь> [--base <ветка ТП>] [--merge-method <merge|squash|rebase>] " + executorFlagsUsage + "\n"
const executorUsage = "kilo-man executor --listen <адрес> --logs <каталог> [--kilo <путь>]\n"
const coordinatorUsage = "kilo-man coordinator --db <база SQLite> [--interval <длительность>] " + executorFlagsUsage + "\n"
const confirmUsage = "kilo-man confirm --db <база SQLite> --task <id> " + executorFlagsUsage + "\n"
const webUsage = "kilo-man web --db <база SQLite> --listen <адрес> --user <имя> --password-file <файл> [--slots <предел>]\n"

// usage is the general text of the usage with the line of every command of run. A merge lost
// web from it in PR #38; TestUsageListsEveryCommand catches such a loss.
const usage = "kilo-man — координатор разработки\n\nkilo-man [--help]\n" + checkSpecUsage + connectUsage + runUsage +
	dispatchUsage + admitUsage + mergeUsage + executorUsage + coordinatorUsage + confirmUsage + webUsage

// githubAPIEnv overrides the GitHub REST API base URL.
const githubAPIEnv = "KILO_MAN_GITHUB_API_URL"

// githubTokenEnv names the variable with the token of the coordinator for the GitHub API. Without
// it the requests are anonymous: a public repository is read under the limit of the anonymous
// access, and GitHub refuses every write, such as the merge of a pull request or a label. The
// runner keeps the variable out of the processes of the roles.
const githubTokenEnv = runner.CoordinatorTokenEnv

// roleTimeout is the time limit of one call when the role does not set its own.
const roleTimeout = 30 * time.Minute

// checkInterval is the pause between two rechecks of the coordinator service.
const checkInterval = 10 * time.Second

// dockerSocket is the socket of the Docker daemon on the host.
const dockerSocket = "/var/run/docker.sock"

// kiloPathEnv names the environment variable that names the Kilo CLI of the executor when the
// flag is not given: the operator sets it in executor.env without changing the command.
const kiloPathEnv = "KILO_MAN_KILO"

// kiloPath returns the path to the Kilo CLI of the executor: the variable of the environment of
// the role, or kilo from PATH.
func kiloPath() string {
	if path := strings.TrimSpace(os.Getenv(kiloPathEnv)); path != "" {
		return path
	}
	return "kilo"
}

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

// confirmResult is the answer of one recheck of a task.
type confirmResult struct {
	Call   int64  `json:"call"`
	State  string `json:"state"`
	Reason string `json:"reason"`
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
	case "executor":
		return runExecutor(args[1:], stdout, stderr)
	case "coordinator":
		return runCoordinator(args[1:], stdout, stderr)
	case "confirm":
		return runConfirm(args[1:], stdout, stderr)
	case "web":
		return runWeb(args[1:], stdout, stderr)
	}

	fmt.Fprintf(stderr, "Неизвестный аргумент %q.\n", args[0])
	fmt.Fprint(stderr, usage)
	return 2
}

// executorFlags are the flags that hand the calls of the roles to the executor in the container
// of each call. Without --executor-image the coordinator runs the roles itself.
type executorFlags struct {
	image, network, user, docker string
	binds, envFiles              []string
}

func parseExecutorFlags(flags *flag.FlagSet) *executorFlags {
	e := &executorFlags{}
	flags.StringVar(&e.image, "executor-image", "", "образ исполнителя: с ним каждый вызов идёт в своём контейнере")
	flags.StringVar(&e.network, "executor-network", "", "внутренняя сеть контейнеров вызовов")
	flags.StringVar(&e.user, "executor-user", "", "пользователь в контейнере вызова в виде uid:gid")
	flags.Func("executor-binds", "монтирование контейнера вызова host:container[:mode]; повторяется", func(value string) error {
		e.binds = append(e.binds, value)
		return nil
	})
	flags.Func("executor-env-file", "файл со строками KEY=VALUE — учётные данные роли; повторяется", func(value string) error {
		e.envFiles = append(e.envFiles, value)
		return nil
	})
	flags.StringVar(&e.docker, "docker", dockerSocket, "путь сокета Docker")
	return e
}

// boundary returns the containers of the calls and the settings of the executor, or nil when no
// image is named: the coordinator runs the roles itself.
func (e *executorFlags) boundary() (runner.Containers, runner.ExecutorSpec, error) {
	if e.image == "" {
		return nil, runner.ExecutorSpec{}, nil
	}
	if e.network == "" {
		return nil, runner.ExecutorSpec{}, fmt.Errorf("с --executor-image нужен --executor-network")
	}
	var env []string
	for _, name := range e.envFiles {
		file, err := os.Open(name)
		if err != nil {
			return nil, runner.ExecutorSpec{}, fmt.Errorf("файл окружения %s: %w", name, err)
		}
		values, err := runner.ReadEnv(file)
		file.Close()
		if err != nil {
			return nil, runner.ExecutorSpec{}, fmt.Errorf("файл окружения %s: %w", name, err)
		}
		env = append(env, values...)
	}
	return runner.NewDocker(e.docker), runner.ExecutorSpec{Image: e.image, User: e.user, Network: e.network,
		Binds: e.binds, Env: env}, nil
}

// callsOf returns the calls of the coordinator for the store: through the containers of the calls
// when the boundary is given, otherwise through the local Kilo CLI at kilo.
func callsOf(st *store.Store, containers runner.Containers, spec runner.ExecutorSpec, workspace runner.Workspace,
	kilo string, slots int, logDir string) (dispatch.Roles, error) {
	if containers != nil {
		return runner.NewContainerCalls(st, containers, spec, workspace, slots)
	}
	return runner.NewCalls(st, runner.NewKilo(kilo), workspace, slots, logDir)
}

// callsBuilder builds the executor of the roles for the store by the boundary of the calls, as
// callsOf does.
type callsBuilder func(st *store.Store, containers runner.Containers, spec runner.ExecutorSpec,
	workspace runner.Workspace, kilo string, slots int, logDir string) (dispatch.Roles, error)

// buildCalls builds the executor of the roles for run, coordinator, confirm and dispatch. A test
// replaces it to see which mode the flags chose and to stand in for the executor of the roles.
var buildCalls callsBuilder = callsOf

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

	client := githubClient()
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
// through the slot of the task: locally, or in the container of the call when the image of the
// executor is named. The result of the call goes to stdout, a refusal to start and the failure
// of the role go to stderr.
func runCall(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, runUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	repo := flags.String("repo", "", "локальный репозиторий ТП; в контейнерном режиме — путь клона внутри контейнера")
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
	executor := parseExecutorFlags(flags)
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
	containers, spec, err := executor.boundary()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	calls, err := buildCalls(st, containers, spec, runner.Workspace{Repo: *repo, Base: *base}, *kilo, *slots,
		filepath.Join(filepath.Dir(*db), "logs"))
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

// runExecutor serves the internal interface of the executor until SIGINT or SIGTERM ends it.
func runExecutor(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveExecutor(ctx, args, stdout, stderr)
}

// serveExecutor serves the internal HTTP interface of the executor over the Kilo CLI at listen
// and writes the full outputs of the calls to the log directory, until ctx ends.
func serveExecutor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("executor", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, executorUsage) }
	listen := flags.String("listen", "", "адрес интерфейса, например :8080")
	logs := flags.String("logs", "", "каталог полных логов вызовов")
	kilo := flags.String("kilo", kiloPath(), "путь к Kilo CLI; без флага — из "+kiloPathEnv+", иначе kilo")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *listen == "" || *logs == "" {
		fmt.Fprintln(stderr, "Укажите --listen и --logs без позиционных аргументов.")
		flags.Usage()
		return 2
	}
	executor, err := runner.NewExecutor(runner.NewKilo(*kilo), *logs)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	server := &http.Server{Addr: *listen, Handler: executor}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	fmt.Fprintf(stderr, "Исполнитель слушает %s, Kilo CLI %s, полные логи в %s\n", *listen, *kilo, *logs)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "Исполнитель на %s: %v\n", *listen, err)
		return 1
	}
	return 0
}

// runCoordinator serves the coordinator until SIGINT or SIGTERM ends it.
func runCoordinator(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("coordinator", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, coordinatorUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	interval := flags.Duration("interval", checkInterval, "пауза между повторными сверками")
	executor := parseExecutorFlags(flags)
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *interval <= 0 {
		fmt.Fprintln(stderr, "Укажите --db и положительный --interval без позиционных аргументов.")
		flags.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveCoordinator(ctx, *db, *interval, executor, stderr)
}

// serveCoordinator checks the storage first and then rechecks every call whose stop is not
// confirmed, with a pause between the rounds, until ctx ends. Every result goes to stderr as
// one line. A failure of one call is such a line and does not end the service; only a storage
// that cannot be read does. A service stopped in the middle of a round ends with 0: the calls it
// did not report are checked again by the next start.
func serveCoordinator(ctx context.Context, db string, interval time.Duration, executor *executorFlags, stderr io.Writer) int {
	st, err := store.Open(db)
	if err != nil {
		return storageFailed(ctx, stderr, err)
	}
	defer st.Close()
	if _, err := st.UnconfirmedCalls(ctx); err != nil {
		return storageFailed(ctx, stderr, err)
	}
	// The start of the service is the restart of the coordinator for the panel: until its next
	// successful sync with GitHub the stage and the SHA are the last known ones.
	if err := st.CoordinatorStarted(ctx); err != nil {
		return storageFailed(ctx, stderr, err)
	}
	containers, spec, err := executor.boundary()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	calls, err := buildCalls(st, containers, spec, runner.Workspace{}, "kilo", 1, "")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for {
		pending, err := st.UnconfirmedCalls(ctx)
		if err != nil {
			return storageFailed(ctx, stderr, err)
		}
		for _, call := range pending {
			after, err := calls.Recheck(ctx, call)
			if ctx.Err() != nil {
				return 0 // stopped in the middle of the round: nothing more is decided here
			}
			if err != nil {
				fmt.Fprintf(stderr, "вызов %d: %v\n", after.ID, err)
			} else {
				fmt.Fprintf(stderr, "вызов %d: остановка подтверждена\n", after.ID)
			}
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(interval):
		}
	}
}

// storageFailed reports why the storage could not be read. A service that was stopped while
// reading did not see the storage fail and ends with 0 like any stopped service.
func storageFailed(ctx context.Context, stderr io.Writer, err error) int {
	if ctx.Err() != nil {
		return 0
	}
	fmt.Fprintf(stderr, "Хранилище недоступно: %v\n", err)
	return 1
}

// runWeb serves the panel of the owner until SIGINT or SIGTERM ends it.
func runWeb(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveWeb(ctx, args, stdout, stderr)
}

// serveWeb parses the flags and serves the panel over listen until ctx ends. The panel needs
// the credentials of the owner: without a name, without a readable password or with an empty
// one the service does not start. The database is opened for reading only on every request: a
// database that cannot be opened is reported, the panel answers 503 with the cause and tries
// again on the next request.
func serveWeb(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("web", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, webUsage) }
	db := flags.String("db", "", "база SQLite КМ, только для чтения")
	listen := flags.String("listen", "", "адрес панели, например :8080")
	user := flags.String("user", "", "имя владельца для входа")
	passwordFile := flags.String("password-file", "", "файл с паролем владельца вне Git")
	slots := flags.Int("slots", 1, "общий предел одновременно работающих агентов, как у dispatch")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *listen == "" || *user == "" || *passwordFile == "" || *slots < 1 {
		fmt.Fprintln(stderr, "Укажите --db, --listen, --user, --password-file и положительный --slots без позиционных аргументов: без учётных данных панель не стартует.")
		flags.Usage()
		return 2
	}
	auth, err := web.NewAuth(*user, *passwordFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		flags.Usage()
		return 2
	}
	source := web.NewSource(*db)
	if err := source.Available(); err != nil {
		// The service stays: the panel answers 503 with the cause and opens the database
		// again on every request, as soon as the coordinator makes it readable.
		fmt.Fprintf(stderr, "База недоступна: %v; панель отвечает 503 и повторит открытие при следующем запросе\n", err)
	}
	server := &http.Server{Addr: *listen, Handler: web.Handler(web.New(source, *slots, nil), auth),
		ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	fmt.Fprintf(stderr, "Панель слушает %s, база %s только для чтения\n", *listen, *db)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "Панель на %s: %v\n", *listen, err)
		return 1
	}
	return 0
}

// runConfirm makes one recheck of the task: the call of its active attempt whose stop is not
// confirmed gets its container inspected. The result goes to stdout as JSON; the exit code is 0
// only when the stop is confirmed.
func runConfirm(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("confirm", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, confirmUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	executor := parseExecutorFlags(flags)
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *task <= 0 {
		fmt.Fprintln(stderr, "Укажите --db и положительный --task без позиционных аргументов.")
		flags.Usage()
		return 2
	}
	containers, spec, err := executor.boundary()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	attempt, err := st.ActiveAttempt(ctx, *task)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	call, err := st.UnconfirmedCall(ctx, attempt.ID)
	if errors.Is(err, store.ErrNotFound) {
		if err := report(stdout, confirmResult{Reason: "у задачи нет вызова с неподтверждённой остановкой"}); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	calls, err := buildCalls(st, containers, spec, runner.Workspace{}, "kilo", 1, "")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	after, err := calls.Recheck(ctx, call)
	result := confirmResult{Call: after.ID, State: after.State, Reason: after.Err}
	code := 0
	if err != nil {
		result.Reason, code = err.Error(), 1
	}
	if err := report(stdout, result); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return code
}

// report writes the result as JSON to stdout.
func report(stdout io.Writer, result confirmResult) error {
	return json.NewEncoder(stdout).Encode(result)
}

func githubAPIURL() string {
	if custom := strings.TrimSpace(os.Getenv(githubAPIEnv)); custom != "" {
		return custom
	}
	return "https://api.github.com"
}

// githubClient returns the client of the GitHub API for the coordinator, with the base URL of
// githubAPIURL and the token of KILO_MAN_GITHUB_TOKEN when the variable is set.
func githubClient() *github.Client {
	return github.NewClient(githubAPIURL(), &http.Client{Timeout: 30 * time.Second}).
		WithToken(strings.TrimSpace(os.Getenv(githubTokenEnv)))
}

// runDispatch performs one step of the dispatcher for the task. The result goes to stdout as
// JSON with the stage, the reason and the HEAD; a failed step leaves the attempt where it
// stood and names the cause on stderr. With --recover the step is the check of the attempt
// after a restart of the coordinator, with --recheck its repetition on request of the operator;
// both issue no role. With the flags of the executor the roles run in the containers of the
// executor and the check confirms the stop of the call by its container; without them the roles
// run through the local Kilo CLI and the check leaves the stop to the human.
func runDispatch(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, dispatchUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	task := flags.Int64("task", 0, "идентификатор задачи в базе")
	githubRepo := flags.String("github", "", "репозиторий GitHub ТП в виде owner/name")
	repo := flags.String("repo", "", "локальный репозиторий ТП; в контейнерном режиме — путь клона внутри контейнера")
	base := flags.String("base", "origin/develop", "рабочая ветка ТП в виде origin/develop или develop; с «/» в имени — вместе с удалённым хранилищем, как origin/e2e/m1")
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
	executor := parseExecutorFlags(flags)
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
	containers, boundary, err := executor.boundary()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	calls, err := buildCalls(st, containers, boundary, runner.Workspace{Repo: *repo, Base: *base},
		*kilo, *slots, filepath.Join(filepath.Dir(*db), "logs"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	dispatcher, err := dispatch.New(st, githubClient(),
		calls, dispatch.Config{Repo: *githubRepo, Base: prBranch(*base), Worktree: *worktree, Branch: *branch,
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
	base := flags.String("base", "origin/develop", "рабочая ветка ТП в виде origin/develop или develop; с «/» в имени — вместе с удалённым хранилищем, как origin/e2e/m1")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	var allowed []string
	flags.Func("allow", "разрешённый путь ТП, файл или каталог; повторяется для каждого пути", func(path string) error {
		allowed = append(allowed, path)
		return nil
	})
	// The admission issues no role and needs no executor: the flags are only accepted, so that
	// one set of them serves every command of the dispatcher.
	parseExecutorFlags(flags)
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
	admission, err := dispatch.NewAdmission(st, githubClient(),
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
	base := flags.String("base", "origin/develop", "рабочая ветка ТП в виде origin/develop или develop; с «/» в имени — вместе с удалённым хранилищем, как origin/e2e/m1")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	method := flags.String("merge-method", github.MergeCommit, "метод мержа: merge, squash или rebase")
	var allowed []string
	flags.Func("allow", "разрешённый путь ТП, файл или каталог; повторяется для каждого пути", func(path string) error {
		allowed = append(allowed, path)
		return nil
	})
	// The merge step issues no role and needs no executor: the flags are only accepted, so that
	// one set of them serves every command of the dispatcher.
	parseExecutorFlags(flags)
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
	merger, err := dispatch.NewMerger(st, githubClient(),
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
// project: the branch without the name of its remote, as Git is given the working branch.
// origin/develop and origin/e2e/m1 give develop and e2e/m1; a name without a slash stays as it
// is. The first component of a name with a slash is taken for the remote: a branch whose own
// name has a slash is named with its remote, as origin/release/1.0.
func prBranch(base string) string {
	if _, name, found := strings.Cut(base, "/"); found {
		return name
	}
	return base
}
