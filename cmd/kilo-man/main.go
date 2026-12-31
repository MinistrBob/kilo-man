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
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/projectspec"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/web"
)

const checkSpecUsage = "kilo-man check-spec --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA>\n"
const connectUsage = "kilo-man connect --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA> --github <owner/name> --issue <номер> [--db <база SQLite> --policy <файл политики JSON>]\n"
const reserveUsage = "kilo-man reserve --db <база SQLite> --project <ТП> --issue <номер> [--slots <предел>]\n" +
	"Для зарегистрированного ТП доверенные инициаторы (initiators) и принятая редакция ТЗ (spec) reserve берёт из его политики.\n"
const executorFlagsUsage = "[--executor-image <образ> --executor-network <сеть> [--executor-user uid:gid] [--executor-binds host:container[:mode]]... [--executor-env-file <файл>]... [--docker <сокет>]]"
const runUsage = "kilo-man run --db <база SQLite> --task <id> --repo <репозиторий ТП> --worktree <путь> --branch <ветка> --role <роль> [--model <модель>] --timeout <длительность> --message <текст> [--base <ветка ТП>] " + executorFlagsUsage + "\n"
const dispatchUsage = "kilo-man dispatch --db <база SQLite> --task <id> [--github <owner/name>] --repo <репозиторий ТП> --worktree <путь> --branch <ветка> --spec <ссылка> [--model <модель>] [--checks <имена через запятую>] [--reviewer <учётная запись>] [--base <ветка ТП>] [--timeout <длительность>] [--reworks <предел>] [--kilo <путь>] [--slots <предел>] [--recover | --recheck] " + executorFlagsUsage + "\n"
const admitUsage = "kilo-man admit --db <база SQLite> --task <id> [--github <owner/name>] [--checks <имена через запятую>] [--reviewer <учётная запись>] [--allow <путь>] [--base <ветка ТП>] " + executorFlagsUsage + "\n"
const mergeUsage = "kilo-man merge --db <база SQLite> --task <id> [--github <owner/name>] [--checks <имена через запятую>] [--reviewer <учётная запись>] [--allow <путь>] [--base <ветка ТП>] [--merge-method <merge|squash|rebase>] [--repo <репозиторий ТП>] " + executorFlagsUsage + "\n"
const executorUsage = "kilo-man executor --listen <адрес> --logs <каталог> [--kilo <путь>] [--sessions-only]\n" +
	"С --sessions-only исполнитель только читает сессии — это режим контейнера выгрузки: роли он не запускает и не останавливает, Kilo CLI не запускает, пути /v1/calls отвечают 404, в покое завершается сам.\n"
const coordinatorUsage = "kilo-man coordinator --db <база SQLite> [--interval <длительность>] " + executorFlagsUsage + "\n" +
	"kilo-man coordinator --db <база SQLite> --lead --project <ТП> [--worktrees <каталог>] [--model <модель>] [--interval <длительность>] [--label <метка>] [--slots <предел>] [--timeout <длительность>] [--reworks <предел>] [--merge-method <merge|squash|rebase>] [--step-term <длительность>] " + executorFlagsUsage + "\n" +
	"С --lead служба ведёт задачи ТП, в политике которого agent.automation = true: опрашивает метку готовых issue, выполняет шаги диспетчера, допуск и мерж; репозиторий, рабочая ветка, проверки, reviewer, разрешённые пути, принятое ТЗ и флаги участия человека — из политики ТП, а метка, интервал, метод мержа, каталог worktree и модель ролей — из действующих значений. ТП с выключенным или не указанным agent.automation служба пропускает, ручные команды работают.\n"
const confirmUsage = "kilo-man confirm --db <база SQLite> --task <id> " + executorFlagsUsage + "\n"
const sessionUsage = "kilo-man session --db <база SQLite> --call <id> [--format <text|json|summary>] " + executorFlagsUsage + "\n" +
	"Печатает полную сессию вызова — с рассуждениями модели — из хранилища самого агента: базу КМ команда только читает, к GitHub не обращается. " +
	"С флагами исполнителя сессию читает контейнер выгрузки, без них — сама команда. " +
	"Результат бывает большим — перенаправляйте в файл на хосте. Рассуждения модели в GitHub не публикуются.\n"
const webUsage = "kilo-man web --db <база SQLite> --listen <адрес> --user <имя> --password-file <файл> [--slots <предел>]\n"

// policyCommandUsage is the usage line of the command policy. It is named apart from policyUsage
// below — the paragraph of the general usage about the policy of a registered project, which
// existed before the command and keeps its name.
const policyCommandUsage = "kilo-man policy --db <база SQLite> [--project <ТП>]\n"

// policyUsage says where the arguments in square brackets come from for a registered project: the
// trusted parameters from its policy, and the settings of the application — the model of the roles
// and the method of the merge, and for the service that leads the tasks also the interval, the
// label and the directory of the worktrees — from their effective values, as change 003 says.
// Without a registered project the flags are free, as in M1.
const policyUsage = "\nДля зарегистрированного ТП репозиторий, рабочая ветка, обязательные проверки, reviewer и разрешённые пути берутся из его политики: аргумент в квадратных скобках принимается, когда совпадает с ней или опущен, и отклоняется, когда расходится. Модель ролей, метод мержа, а у службы с --lead ещё интервал, метка и каталог worktree берутся из действующих значений — политики ТП, иначе файла умолчаний установки, иначе вшитых: опущенный флаг берёт действующее значение, совпавший принимается, расходящийся отклоняет команду или запуск службы с именем файла, где оно задано. Модель, которую не назвал ни один файл, флаг задаёт на этот запуск.\n"

// usage is the general text of the usage with the line of every command of run. A merge lost
// web from it in PR #38; TestUsageListsEveryCommand catches such a loss.
const usage = "kilo-man — координатор разработки\n\nkilo-man [--help]\n" + checkSpecUsage + connectUsage +
	runUsage + dispatchUsage + admitUsage + mergeUsage + executorUsage + coordinatorUsage +
	confirmUsage + sessionUsage + webUsage + reserveUsage + policyCommandUsage + policyUsage

// githubAPIEnv overrides the GitHub REST API base URL.
const githubAPIEnv = "KILO_MAN_GITHUB_API_URL"

// githubTokenEnv names the variable with the token of the coordinator for the GitHub API. Without
// it the requests are anonymous: a public repository is read under the limit of the anonymous
// access, and GitHub refuses every write, such as the merge of a pull request or a label. The
// runner keeps the variable out of the processes of the roles.
const githubTokenEnv = runner.CoordinatorTokenEnv

// roleTimeout is the time limit of one call when the role does not set its own.
const roleTimeout = 30 * time.Minute

// checkInterval is the pause between two rechecks of the coordinator service, and the default
// of the flag --interval without --lead. The pause between the rounds of the service that leads
// the tasks is the effective interval of the project (policy.DefaultInterval), as change 003
// says: the rechecks keep this pause whatever the files name.
const checkInterval = 10 * time.Second

// stepTerm is how long the right of a process of the coordinator to the step of an attempt lives
// without a renewal. It is counted in minutes, not in the time a step takes: the renewal is a
// write to the storage, and a term comparable to a write that waits for a busy storage lets the
// right run out under load (dispatch.StepLease).
const stepTerm = time.Minute

// processOwner names this process of the coordinator among the holders of the right to the step
// of an attempt: every process gets its own name, so the commands of the command line and the
// service tell each other apart.
var processOwner = fmt.Sprintf("kilo-man:%d:%d", os.Getpid(), time.Now().UnixNano())

// cliLease is the right a command of the command line takes for the step of an attempt.
var cliLease = dispatch.StepLease{Owner: processOwner, Term: stepTerm}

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

// connectResult is the answer of connect. Project and Policy stand there only when the
// command registered the project in the database.
type connectResult struct {
	Spec    projectspec.Result `json:"spec"`
	Issue   github.Issue       `json:"issue"`
	Project *store.Project     `json:"project,omitempty"`
	Policy  *policy.Policy     `json:"policy,omitempty"`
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

// reserveResult is the answer of reserve: the identifiers the work of the issue goes by. Slot
// is null when the active attempt holds none, as while it waits for CI. Repeated tells that
// the active attempt existed before the command: nothing was created and no slot was taken.
type reserveResult struct {
	Task     int64 `json:"task"`
	Attempt  int64 `json:"attempt"`
	Slot     *int  `json:"slot"`
	Repeated bool  `json:"repeated"`
}

// policyResult is the answer of policy: the file of the defaults of the installation — its path,
// its version and the effective value of every setting of the application with its source —, and
// with --project the registered project before them: its repository and the path and the version
// of its policy.
type policyResult struct {
	Repo            string                    `json:"repo,omitempty"`
	PolicyPath      string                    `json:"policy_path,omitempty"`
	PolicyVersion   string                    `json:"policy_version,omitempty"`
	DefaultsPath    string                    `json:"defaults_path"`
	DefaultsVersion string                    `json:"defaults_version"`
	Settings        map[string]policy.Setting `json:"settings"`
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
	case "reserve":
		return runReserve(args[1:], stdout, stderr)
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
	case "session":
		return runSession(args[1:], stdout, stderr)
	case "web":
		return runWeb(args[1:], stdout, stderr)
	case "policy":
		return runPolicy(args[1:], stdout, stderr)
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
	containers, spec, err := e.boundaryOf()
	if err != nil || containers == nil {
		return containers, spec, err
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
	spec.Env = env
	return containers, spec, nil
}

// boundaryOf returns the containers and the settings of the executor without the environment of
// the role, or nil when no image is named. The command of the export of a session uses it: the
// values of --executor-env-file are accepted so that one set of the flags serves every command,
// but neither read nor passed on — the container of the export gets no credentials of a role.
func (e *executorFlags) boundaryOf() (runner.Containers, runner.ExecutorSpec, error) {
	if e.image == "" {
		return nil, runner.ExecutorSpec{}, nil
	}
	if e.network == "" {
		return nil, runner.ExecutorSpec{}, fmt.Errorf("с --executor-image нужен --executor-network")
	}
	return runner.NewDocker(e.docker), runner.ExecutorSpec{Image: e.image, User: e.user, Network: e.network,
		Binds: e.binds}, nil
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

// runConnect checks the accepted revision of the spec and reads the prepared issue. With
// --db and --policy it also registers the target project in the database: the policy is
// read and checked — together with the file of the defaults of the installation next to the
// database — before GitHub is asked, and the registration keeps the path of its file. A
// settings the project takes from the file of the defaults that lets the coordinator act alone
// is said on stderr; the exit code does not change.
func runConnect(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, connectUsage) }
	spec := parseSpecFlags(flags)
	githubRepo := flags.String("github", "", "репозиторий GitHub в виде owner/name")
	issue := flags.Int("issue", 0, "номер подготовленной issue")
	db := flags.String("db", "", "база SQLite КМ, в которой регистрируется ТП; вместе с --policy")
	policyFile := flags.String("policy", "", "файл политики ТП в JSON вне рабочей копии ролей; вместе с --db")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	register := *db != "" || *policyFile != ""
	if register && (*db == "" || *policyFile == "") {
		fmt.Fprintln(stderr, "Укажите --db и --policy вместе, без позиционных аргументов: регистрация ТП хранит путь к его политике в базе.")
		flags.Usage()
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
	var settings *policy.Policy
	if register {
		// The policy is checked before GitHub is asked: a configuration that cannot be used
		// stops the connection here, and the path is kept absolute for the registration.
		path, err := filepath.Abs(*policyFile)
		if err != nil {
			fmt.Fprintf(stderr, "Файл политики %s: %v\n", *policyFile, err)
			return 1
		}
		loaded, err := policy.Load(*db, path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if !strings.EqualFold(loaded.Repo, *githubRepo) {
			fmt.Fprintf(stderr, "Подключение остановлено: политика %s относится к ТП %s, а подключается %s.\n",
				loaded.Path, loaded.Repo, *githubRepo)
			return 1
		}
		settings = &loaded
		for _, warning := range takenFromDefaults(loaded) {
			fmt.Fprintln(stderr, warning)
		}
	}

	client := githubClient()
	prepared, err := client.Issue(context.Background(), *githubRepo, *issue)
	if err != nil {
		fmt.Fprintf(stderr, "Подключение остановлено: %v.\n", err)
		return 1
	}
	result := connectResult{Spec: checked, Issue: prepared}
	if register {
		st, err := store.Open(*db)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer st.Close()
		project, err := st.RegisterProject(context.Background(), store.Project{RepoID: prepared.RepoID,
			Name: *githubRepo, PolicyPath: settings.Path})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		result.Project, result.Policy = &project, settings
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "ТЗ %q: не удалось вывести результат: %v\n", spec.path, err)
		return 1
	}
	return 0
}

// endedWaits are the flags of the human that end a wait when they are off, with what the
// project gets then; the flags of the agent hand an action over when they are on.
var endedWaits = map[string]string{
	policy.FlagPR:         "мерж после PASS и остальных проверок пройдёт без одобрения владельца",
	policy.FlagProtected:  "изменения гейтов из списка gates КМ пропустит сам, любое другое завершит попытку",
	policy.FlagCloseIssue: "issue задачи с подтверждённым результатом КМ закроет сам",
	policy.FlagException:  "исключение задачи КМ завершит попытку без обращения к владельцу",
}

// takenOver is endedWaits for the flags of the agent.
var takenOver = map[string]string{
	policy.FlagAutomation:       "служба будет вести задачи ТП сама",
	policy.FlagBranchAutoupdate: "ветку задачи после ухода рабочей ветки КМ обновит сам, без обращения к владельцу",
}

// takenFromDefaults names the settings the policy takes from the file of the defaults of the
// installation with a value that hands an action over to the coordinator or ends a wait for the
// human: the project did not choose them, and they let the coordinator act alone. connect
// writes them about the project it registers, as «ТП example/tp-a: agent.automation = true из
// файла умолчаний <путь> — служба будет вести задачи ТП сама».
func takenFromDefaults(settings policy.Policy) []string {
	var lines []string
	for _, flag := range policy.HumanFlags {
		if settings.WaitsForTheHuman(flag) || settings.Source("human."+flag) != policy.SourceDefaults {
			continue
		}
		lines = append(lines, fmt.Sprintf("ТП %s: human.%s = false из файла умолчаний %s — %s",
			settings.Repo, flag, settings.DefaultsPath, endedWaits[flag]))
	}
	for _, flag := range policy.AgentKeys {
		if !settings.Agent[flag] || settings.Source("agent."+flag) != policy.SourceDefaults {
			continue
		}
		lines = append(lines, fmt.Sprintf("ТП %s: agent.%s = true из файла умолчаний %s — %s",
			settings.Repo, flag, settings.DefaultsPath, takenOver[flag]))
	}
	return lines
}

// runPolicy describes the configuration of the installation — and, with --project, of one
// registered project —, as change 003, section 10.5, says: the path and the version of the file
// of the defaults and, with the project, of its policy, and the effective value of every setting
// of the application with its source — policy, defaults or built-in. The command only reads: the
// database is opened for reading only, GitHub is not asked and nothing is changed. The exit code
// is 0 when the configuration can be used and 1 with the cause — the path and the text of
// section 6 for a file that cannot be read or cannot be used, the project that is not registered
// and the policy that names another repository —; 2 for wrong arguments.
func runPolicy(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("policy", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, policyCommandUsage) }
	db := flags.String("db", "", "база SQLite КМ, только для чтения")
	project := flags.String("project", "", "зарегистрированный ТП в виде owner/name")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" {
		fmt.Fprintln(stderr, "Укажите --db без позиционных аргументов.")
		flags.Usage()
		return 2
	}
	// The command only reads: the database is opened for reading only — a base that is missing is
	// not created, and one of a former schema is not migrated here. The file of the defaults is
	// told by the directory of the base alone, but a base that is not there refuses the command
	// all the same: a wrong path must not answer with the built-in values in silence.
	st, err := store.OpenReadonly(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	var result policyResult
	if *project == "" {
		defaults, err := policy.LoadDefaults(*db)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		result = policyResult{DefaultsPath: defaults.DefaultsPath, DefaultsVersion: defaults.DefaultsVersion,
			Settings: defaults.Settings()}
	} else {
		registered, err := st.ProjectByName(context.Background(), *project)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		loaded, err := policyOf(st, registered)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		result = policyResult{Repo: loaded.Repo, PolicyPath: loaded.Path, PolicyVersion: loaded.Version,
			DefaultsPath: loaded.DefaultsPath, DefaultsVersion: loaded.DefaultsVersion, Settings: loaded.Settings()}
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "Не удалось вывести настройки: %v\n", err)
		return 1
	}
	return 0
}

// runReserve verifies the inputs of the assignment of the issue of the registered project and
// reserves the task and a slot for it through the operation the background poll uses. The
// identifiers go to stdout as JSON. A refusal — the project is not registered, its policy or
// the accepted spec cannot be used, GitHub is unavailable, the issue is closed or written by a
// stranger, every slot is busy — names the cause on stderr and reserves nothing. A command
// repeated while the attempt is active answers with the identifiers of that attempt.
func runReserve(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("reserve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, reserveUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	project := flags.String("project", "", "зарегистрированный ТП в виде owner/name")
	issue := flags.Int("issue", 0, "номер открытой issue ТП")
	slots := flags.Int("slots", 1, "общий предел одновременно работающих агентов")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *project == "" || *issue <= 0 || *slots < 1 {
		fmt.Fprintln(stderr, "Укажите --db, --project и положительные --issue и --slots без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	reserved, err := queue.Reserve(context.Background(), st, githubClient(),
		queue.Input{Project: *project, Issue: *issue, Slots: *slots})
	if err != nil {
		fmt.Fprintf(stderr, "Резервирование не выполнено, состояние не изменено: %v.\n", err)
		return 1
	}
	result := reserveResult{Task: reserved.Task, Attempt: reserved.Attempt, Slot: reserved.Slot, Repeated: reserved.Repeated}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "Задача %d: не удалось вывести результат: %v\n", result.Task, err)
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
	base := flags.String("base", "", "ветка ТП, от которой задача начинает свою; по умолчанию origin/develop, для зарегистрированного ТП — из политики")
	worktree := flags.String("worktree", "", "абсолютный путь worktree задачи")
	branch := flags.String("branch", "", "ветка задачи")
	role := flags.String("role", "", "роль, например developer или reviewer")
	model := flags.String("model", "", "модель в виде provider/model; для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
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
	// The model is required from the command line alone for an installation without a
	// registered project; the project of the task decides below.
	if flags.NArg() != 0 || *db == "" || *task <= 0 || *repo == "" || *worktree == "" || *branch == "" ||
		*role == "" || *message == "" {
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
	// For a registered project the working branch and the model come from their effective
	// values: an argument that names another one refuses the call before the worktree is
	// touched. The model has no value built in: without one in the policy or the file of the
	// defaults the call needs the flag, as an installation without a registered project does.
	settings, err := projectOf(context.Background(), st, *task)
	if err != nil {
		return refused(stderr, err)
	}
	if settings != nil {
		if err := (governed{base: base, model: model}).take(settings); err != nil {
			return refused(stderr, err)
		}
	} else if *model == "" {
		fmt.Fprintln(stderr, "Укажите --db, положительный --task, --repo, --worktree, --branch, --role, --model и --message без позиционных аргументов.")
		flags.Usage()
		return 2
	}
	if *base == "" {
		*base = defaultBase
	}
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
// and writes the full outputs of the calls to the log directory, until ctx ends. With
// --sessions-only it is the executor of the export: it reads the sessions alone and ends by
// itself once it served no request for executorIdle.
func serveExecutor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("executor", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, executorUsage) }
	listen := flags.String("listen", "", "адрес интерфейса, например :8080")
	logs := flags.String("logs", "", "каталог полных логов вызовов")
	kilo := flags.String("kilo", kiloPath(), "путь к Kilo CLI; без флага — из "+kiloPathEnv+", иначе kilo")
	sessionsOnly := flags.Bool("sessions-only", false, "только чтение сессий: роли не запускаются, Kilo CLI не запускается")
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
	var executor *runner.Executor
	var err error
	if *sessionsOnly {
		executor, err = runner.NewSessionsOnly("", *logs, executorIdle)
	} else {
		executor, err = runner.NewExecutor(runner.NewKilo(*kilo), *logs)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	server := &http.Server{Addr: *listen, Handler: executor}
	go func() {
		select {
		case <-ctx.Done():
		case <-executor.Idle():
		}
		_ = server.Close()
	}()
	if *sessionsOnly {
		fmt.Fprintf(stderr, "Исполнитель слушает %s, только чтение сессий, полные логи в %s\n", *listen, *logs)
	} else {
		fmt.Fprintf(stderr, "Исполнитель слушает %s, Kilo CLI %s, полные логи в %s\n", *listen, *kilo, *logs)
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "Исполнитель на %s: %v\n", *listen, err)
		return 1
	}
	return 0
}

// executorIdle is how long the executor of the export serves no request before it ends by itself
// with the code 0 — from its start when there was no request: a container left by a broken
// command does not live forever.
var executorIdle = 10 * time.Minute

// runCoordinator serves the coordinator until SIGINT or SIGTERM ends it: without --lead it
// rechecks the calls whose stop is not confirmed; with --lead it also leads the tasks of one
// registered project from the poll of the label to the confirmed result. With --lead the flags
// that repeat the settings of the application follow the rule of the trusted arguments over the
// effective values of the project in serveLead, so --worktrees and --model are no longer asked
// for here: their values come from the policy of the project or from the file of the defaults of
// the installation.
func runCoordinator(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("coordinator", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, coordinatorUsage) }
	db := flags.String("db", "", "база SQLite КМ")
	interval := flags.Duration("interval", checkInterval, "пауза между повторными сверками; со --lead — между раундами службы, для зарегистрированного ТП — действующее значение")
	lead := flags.Bool("lead", false, "вести задачи ТП без команд оператора: опрос метки, шаги диспетчера, допуск и мерж")
	leading := leadFlags{}
	flags.StringVar(&leading.project, "project", "", "зарегистрированный ТП в виде owner/name; с --lead")
	flags.StringVar(&leading.worktrees, "worktrees", "", "абсолютный каталог worktree задач; с --lead для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
	flags.StringVar(&leading.model, "model", "", "модель ролей в виде provider/model; с --lead для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
	flags.StringVar(&leading.label, "label", "", "метка готовых issue; с --lead для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
	flags.IntVar(&leading.slots, "slots", 1, "общий предел одновременно работающих агентов; с --lead")
	flags.DurationVar(&leading.timeout, "timeout", roleTimeout, "предел времени вызова; с --lead")
	flags.IntVar(&leading.reworks, "reworks", 0, "предел доработок задачи, по умолчанию 3; с --lead")
	flags.StringVar(&leading.method, "merge-method", "", "метод мержа: merge, squash или rebase; с --lead для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
	flags.DurationVar(&leading.term, "step-term", stepTerm, "срок права на шаг без продления; с --lead")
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
	if *lead && (leading.project == "" || leading.slots < 1 || leading.timeout <= 0 || leading.reworks < 0 || leading.term <= 0) {
		fmt.Fprintln(stderr, "С --lead укажите --project, положительные --slots, --timeout и --step-term и неотрицательный --reworks: --worktrees и --model зарегистрированный ТП берёт из своей политики или из файла умолчаний установки.")
		flags.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *lead {
		if named(flags, "interval") {
			leading.pause = interval
		}
		return serveLead(ctx, *db, leading, executor, stderr)
	}
	return serveCoordinator(ctx, *db, *interval, executor, stderr)
}

// named reports whether the command line gave the flag: the value of a flag alone does not say
// whether it was given when the flag has a value built in, as --interval has for the service
// without --lead.
func named(flags *flag.FlagSet, name string) bool {
	given := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == name {
			given = true
		}
	})
	return given
}

// leadFlags are the parameters of the service that leads the tasks of a project: the policy of
// the project keeps the trusted ones, and the flags that repeat the settings of the application
// — the model, the method of the merge, the label, the directory of the worktrees and the pause —
// follow the rule of the trusted arguments over their effective values in serveLead. The service
// acts by the effective values as it reads them anew before every round, so the flags are only
// checked against them — except the model, which the config of the service keeps as the command
// line named it: the stand-in for a run while no file names a model.
type leadFlags struct {
	project, worktrees, model, label, method string
	slots, reworks                           int
	timeout, term                            time.Duration

	// pause is --interval as the command line named it; nil when the flag was left out.
	pause *time.Duration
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
	// The configuration of every registered project is checked before the service starts: a
	// policy that cannot be read or cannot be used keeps the service from starting, with the
	// cause. An installation without a registered project has nothing to check — and no policy
	// to read the file of the defaults with, so there is nothing to write about it either.
	policies, err := configuration(ctx, st)
	if err != nil {
		return configurationFailed(ctx, stderr, err)
	}
	if len(policies) > 0 {
		fmt.Fprintln(stderr, policies[0].DefaultsLine(""))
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
	return recheckLoop(ctx, st, calls, interval, stderr)
}

// recheckLoop rechecks every call whose stop is not confirmed, with a pause between the rounds,
// until ctx ends. Every result goes to stderr as one line. A failure of one call is such a line
// and does not end the loop; only a storage that cannot be read does. A loop stopped in the
// middle of a round ends with 0: the calls it did not report are checked again by the next
// start.
func recheckLoop(ctx context.Context, st *store.Store, calls dispatch.Roles, interval time.Duration, stderr io.Writer) int {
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

// leading is the executor of the roles for the service that leads the tasks: in the container
// mode every call is handed over to the executor of the call, and the step of the task ends
// while the role works — the round goes on to the other tasks and as many calls run at once as
// there are slots. The commands of the command line get the calls as they are and wait for the
// end of every call. A stand-in that is not the executor of the runner is passed by unchanged.
func leading(calls dispatch.Roles) dispatch.Roles {
	if run, ok := calls.(*runner.Calls); ok {
		return runner.Handover{Calls: run}
	}
	return calls
}

// serveLead serves the coordinator that leads the tasks of one registered project until SIGINT
// or SIGTERM ends it. The storage and the configuration are checked as serveCoordinator checks
// them, and the flags that repeat the settings of the application — the model, the method of the
// merge, the label, the directory of the worktrees and the pause — follow the rule of the
// trusted arguments over the effective values of the project: a flag left out takes the
// effective value, one that names it counts as the same, and one that names another value keeps
// the service from starting with the name of the file the effective value is set in. Without a
// model anywhere the service does not start either; the flag --model alone is taken for this
// run. The service then acts by the effective values as it reads them anew before every round,
// so an edit of the files changes its settings from the next round on, without a restart. The
// rounds go with the pause of the project between them: the poll of the label and one step
// under every task with an active attempt, each under the right to the step. In the container
// mode a call is handed over to the executor and the step that made it ends at once, so a round
// takes seconds however long the calls work. The calls whose stop is not confirmed keep being
// rechecked by their own loop, as by the coordinator without --lead: the wait because of an
// unconfirmed stop is checked by that loop alone. Every round goes to stderr: the line about the
// file of the defaults when its version changed, and one line per task. A step that fails or a
// right another process holds is such a line and does not end the service; only a storage that
// cannot be read does. A service stopped in the middle of a round ends with 0: the right to the
// step it held is freed and the next holder reads the attempt anew.
func serveLead(ctx context.Context, db string, lead leadFlags, executor *executorFlags, stderr io.Writer) int {
	st, err := store.Open(db)
	if err != nil {
		return storageFailed(ctx, stderr, err)
	}
	defer st.Close()
	if _, err := st.UnconfirmedCalls(ctx); err != nil {
		return storageFailed(ctx, stderr, err)
	}
	policies, err := configuration(ctx, st)
	if err != nil {
		return configurationFailed(ctx, stderr, err)
	}
	// The clone of the project and its working branch come from the policy: the calls of the
	// roles are made in that clone, as the command dispatch makes them in --repo.
	var settings *policy.Policy
	for i := range policies {
		if strings.EqualFold(policies[i].Repo, lead.project) {
			settings = &policies[i]
		}
	}
	if settings == nil || settings.Spec == nil {
		fmt.Fprintf(stderr, "Служба не запущена: ТП %s не зарегистрирован в этой базе или его политика не называет принятое ТЗ.\n", lead.project)
		return 1
	}
	// The flags follow the rule over the effective values. The model is checked through a copy:
	// the check fills the effective value into what the flag left out, as the commands need it,
	// while the service acts by the values as it reads them anew before every round — so the
	// config keeps the model of the command line alone, the one that stands in for a run while
	// no file names a model, and a file that stops naming one stops the steps from the next
	// round on.
	model := lead.model
	if err := (governed{model: &model, method: &lead.method, label: &lead.label, worktrees: &lead.worktrees,
		interval: lead.pause}).take(settings); err != nil {
		fmt.Fprintf(stderr, "Служба не запущена: %v.\n", err)
		return 1
	}
	if err := st.CoordinatorStarted(ctx); err != nil {
		return storageFailed(ctx, stderr, err)
	}
	containers, spec, err := executor.boundary()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	calls, err := buildCalls(st, containers, spec, runner.Workspace{Repo: settings.Spec.Repo, Base: settings.Working},
		kiloPath(), lead.slots, filepath.Join(filepath.Dir(db), "logs"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	service, err := dispatch.NewService(st, githubClient(), leading(calls), dispatch.ServiceConfig{Project: lead.project,
		Slots: lead.slots, Model: lead.model, Timeout: lead.timeout, Reworks: lead.reworks, RetryPause: retryPause,
		Lease: dispatch.StepLease{Owner: processOwner, Term: lead.term}})
	if err != nil {
		fmt.Fprintf(stderr, "Служба не запущена: %v.\n", err)
		return 1
	}
	go recheckLoop(ctx, st, leading(calls), checkInterval, stderr)
	report := func(round dispatch.RoundReport, err error) {
		if round.Defaults != "" {
			fmt.Fprintln(stderr, round.Defaults)
		}
		switch {
		case round.Skipped != "":
			fmt.Fprintf(stderr, "опрос пропущен: %s\n", round.Skipped)
		case round.PollError != "":
			fmt.Fprintf(stderr, "опрос метки не выполнен: %s\n", round.PollError)
		}
		for _, step := range round.Steps {
			switch {
			case step.Held:
				fmt.Fprintf(stderr, "задача %d: шаг выполняет другой процесс КМ\n", step.Task)
			case step.Error != "":
				fmt.Fprintf(stderr, "задача %d: шаг не выполнен, прежнее состояние сохранено: %s\n", step.Task, step.Error)
			default:
				fmt.Fprintf(stderr, "задача %d: %s %s\n", step.Task, step.Stage, step.Reason)
			}
		}
	}
	if err := service.Serve(ctx, report); err != nil {
		return storageFailed(ctx, stderr, err)
	}
	return 0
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

// configurationFailed reports why the configuration of the registered projects cannot be
// used, as storageFailed does for the storage.
func configurationFailed(ctx context.Context, stderr io.Writer, err error) int {
	if ctx.Err() != nil {
		return 0
	}
	fmt.Fprintf(stderr, "Конфигурация недействительна, служба не запущена: %v\n", err)
	return 1
}

// configuration reads the policy of every registered project — each together with the file of
// the defaults of the installation, as every reader of a policy does — for the start of the
// service and returns the policies in the order of the projects. The first policy or file of
// the defaults that cannot be read or cannot be used is the error, with the project, the path
// and the cause.
func configuration(ctx context.Context, st *store.Store) ([]policy.Policy, error) {
	projects, err := st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	policies := make([]policy.Policy, 0, len(projects))
	for _, project := range projects {
		loaded, err := policyOf(st, project)
		if err != nil {
			return nil, fmt.Errorf("ТП %s: %w", project.Name, err)
		}
		policies = append(policies, loaded)
	}
	return policies, nil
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
	server := &http.Server{Addr: *listen, Handler: web.Handler(web.New(source, *slots, nil, *user), auth),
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
	base := flags.String("base", "", "рабочая ветка ТП в виде origin/develop или develop; с «/» в имени — вместе с удалённым хранилищем, как origin/e2e/m1; по умолчанию origin/develop, для зарегистрированного ТП — из политики")
	worktree := flags.String("worktree", "", "абсолютный путь worktree первой выдачи")
	branch := flags.String("branch", "", "ветка задачи")
	spec := flags.String("spec", "", "ссылка на принятую редакцию ТЗ")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	model := flags.String("model", "", "модель в виде provider/model; для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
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
	if flags.NArg() != 0 || *db == "" || *task <= 0 {
		fmt.Fprintln(stderr, dispatchParams)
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
	ctx := context.Background()
	// For a registered project the trusted parameters come from its policy and the model from
	// its effective value; the installation without one takes them from the arguments as in M1.
	settings, err := projectOf(ctx, st, *task)
	if err != nil {
		return refused(stderr, err)
	}
	if settings != nil {
		if *repo == "" || *worktree == "" || *branch == "" || *spec == "" {
			fmt.Fprintln(stderr, dispatchProjectParams)
			flags.Usage()
			return 2
		}
		if err := (governed{repo: githubRepo, base: base, checks: checks, reviewer: reviewer, model: model}).take(settings); err != nil {
			return refused(stderr, err)
		}
	} else {
		if names := checkNames(*checks); *githubRepo == "" || *repo == "" || *worktree == "" || *branch == "" ||
			*spec == "" || *reviewer == "" || *model == "" || len(names) == 0 {
			fmt.Fprintln(stderr, dispatchParams)
			flags.Usage()
			return 2
		}
	}
	names := checkNames(*checks)
	if *base == "" {
		*base = defaultBase
	}
	calls, err := buildCalls(st, containers, boundary, runner.Workspace{Repo: *repo, Base: *base},
		*kilo, *slots, filepath.Join(filepath.Dir(*db), "logs"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	dispatcher, err := dispatch.New(st, githubClient(),
		calls, dispatch.Config{Repo: *githubRepo, Base: prBranch(*base), Worktree: *worktree, Branch: *branch,
			Spec: *spec, Checks: requiredChecks(settings, names), Reviewer: *reviewer, Model: *model, Timeout: *timeout, Reworks: *reworks,
			Slots: *slots, RetryPause: retryPause, Exception: exceptionOf(settings)})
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
	// The step goes under the right to it: the service that leads the tasks and another command
	// of the command line take the same right, so no step is performed twice.
	var result dispatch.Result
	_, err = dispatch.Hold(context.Background(), st, *task, cliLease, func(ctx context.Context, _ bool) (dispatch.Result, error) {
		result, err = lead(ctx, *task)
		return result, err
	})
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
	base := flags.String("base", "", "рабочая ветка ТП в виде origin/develop или develop; с «/» в имени — вместе с удалённым хранилищем, как origin/e2e/m1; по умолчанию origin/develop, для зарегистрированного ТП — из политики")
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
	if flags.NArg() != 0 || *db == "" || *task <= 0 {
		fmt.Fprintln(stderr, admitParams)
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	settings, err := projectOf(context.Background(), st, *task)
	if err != nil {
		return refused(stderr, err)
	}
	if settings != nil {
		if err := (governed{repo: githubRepo, base: base, checks: checks, reviewer: reviewer, allowed: &allowed}).take(settings); err != nil {
			return refused(stderr, err)
		}
	} else if names := checkNames(*checks); *githubRepo == "" || *reviewer == "" || len(names) == 0 {
		fmt.Fprintln(stderr, admitParams)
		flags.Usage()
		return 2
	}
	names := checkNames(*checks)
	if *base == "" {
		*base = defaultBase
	}
	admission, err := dispatch.NewAdmission(st, githubClient(),
		dispatch.AdmissionConfig{Repo: *githubRepo, Base: prBranch(*base), Checks: requiredChecks(settings, names), Allowed: allowed,
			Reviewer: *reviewer, Gates: gateRuleOf(settings)})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var decision dispatch.Decision
	_, err = dispatch.Hold(context.Background(), st, *task, cliLease, func(ctx context.Context, _ bool) (dispatch.Result, error) {
		decision, err = admission.Admit(ctx, *task)
		return dispatch.Result{}, err
	})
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
	base := flags.String("base", "", "рабочая ветка ТП в виде origin/develop или develop; с «/» в имени — вместе с удалённым хранилищем, как origin/e2e/m1; по умолчанию origin/develop, для зарегистрированного ТП — из политики")
	checks := flags.String("checks", "", "имена обязательных проверок через запятую")
	reviewer := flags.String("reviewer", "", "учётная запись GitHub роли reviewer")
	method := flags.String("merge-method", "", "метод мержа: merge, squash или rebase; по умолчанию merge, для зарегистрированного ТП — действующее значение политики или файла умолчаний установки")
	var allowed []string
	flags.Func("allow", "разрешённый путь ТП, файл или каталог; повторяется для каждого пути", func(path string) error {
		allowed = append(allowed, path)
		return nil
	})
	// The merge step issues no role: the flags of the executor are only accepted, so that one set
	// of them serves every command of the dispatcher. The clone of the project is needed for one
	// thing — the update of the branch of the task when the working branch moved after the PASS
	// and the policy or the owner says to update it.
	repo := flags.String("repo", "", "локальный клон ТП, чтобы КМ обновил ветку задачи, когда рабочая ветка ушла после PASS; для зарегистрированного ТП — из политики")
	executor := parseExecutorFlags(flags)
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *task <= 0 {
		fmt.Fprintln(stderr, admitParams)
		flags.Usage()
		return 2
	}

	st, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	settings, err := projectOf(context.Background(), st, *task)
	if err != nil {
		return refused(stderr, err)
	}
	// For a registered project the trusted parameters come from its policy and the method of
	// the merge from its effective value; the installation without one takes them from the
	// arguments as in M1, where the method without a flag is a merge commit.
	if settings != nil {
		if err := (governed{repo: githubRepo, base: base, checks: checks, reviewer: reviewer, allowed: &allowed,
			method: method}).take(settings); err != nil {
			return refused(stderr, err)
		}
	} else if names := checkNames(*checks); *githubRepo == "" || *reviewer == "" || len(names) == 0 {
		fmt.Fprintln(stderr, admitParams)
		flags.Usage()
		return 2
	}
	names := checkNames(*checks)
	if *base == "" {
		*base = defaultBase
	}
	merger, err := dispatch.NewMerger(st, githubClient(),
		dispatch.MergeConfig{Repo: *githubRepo, Base: prBranch(*base), Checks: requiredChecks(settings, names), Reviewer: *reviewer,
			Allowed: allowed, Method: *method, RetryPause: retryPause, Exception: exceptionOf(settings)})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	clone := *repo
	if settings != nil && settings.Spec != nil {
		clone = settings.Spec.Repo
	}
	containers, spec, err := executor.boundary()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	calls, err := buildCalls(st, containers, spec, runner.Workspace{Repo: clone, Base: *base}, kiloPath(), 1, "")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	merger = merger.WithExecutor(calls)
	var merged dispatch.MergeResult
	_, err = dispatch.Hold(context.Background(), st, *task, cliLease, func(ctx context.Context, _ bool) (dispatch.Result, error) {
		merged, err = merger.Merge(ctx, *task)
		return merged.Result, err
	})
	if err != nil {
		fmt.Fprintf(stderr, "Шаг мержа диспетчера не выполнен, прежнее состояние сохранено: %v.\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(merged); err != nil {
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

// requiredChecks are the checks the commands of the dispatcher observe: those of the policy of
// a registered project, with their sources, or the jobs of GitHub Actions the flag --checks
// names, as in the installation without a policy.
func requiredChecks(settings *policy.Policy, names []string) []github.Required {
	if settings != nil {
		return settings.Checks
	}
	return github.Actions(names...)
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

// defaultBase is the working branch of the target project when neither the command line nor
// the policy names it, as in M1.
const defaultBase = "origin/develop"

const dispatchParams = "Укажите --db, положительный --task, --github, --repo, --worktree, --branch, --spec, --checks, --reviewer и --model без позиционных аргументов."
const dispatchProjectParams = "Укажите --repo, --worktree, --branch и --spec без позиционных аргументов: --github, --base, --checks и --reviewer зарегистрированный ТП берёт из своей политики, --model — из политики ТП или файла умолчаний установки."
const admitParams = "Укажите --db, положительный --task, --github, --checks и --reviewer без позиционных аргументов."

// governed are the arguments of the commands of the dispatcher that the policy of a
// registered project sets: the repository, the working branch, the names of the required
// checks, the account of the reviewer and the paths a pull request may change; and the
// settings of the application a flag repeats — the model of the roles, the method of the
// merge, the label, the directory of the worktrees and the pause of the service —, whose
// effective values the policy, the file of the defaults of the installation or the program
// names. Every pointer is nil for a command without that flag: run passes the branch and the
// model; dispatch everything but the method and the allowed paths; admit everything but the
// model and the method; merge everything but the model; the service coordinator --lead the
// model, the method, the label, the worktrees and the interval alone, for the trusted
// parameters are the policy's and no command line repeats them there.
type governed struct {
	repo      *string
	base      *string
	checks    *string
	reviewer  *string
	allowed   *[]string
	model     *string
	method    *string
	label     *string
	worktrees *string
	interval  *time.Duration
}

// take fills the arguments the command left out with the values of the policy and refuses an
// argument that names another value: the policy is the source, and the command line can only
// repeat it. An argument that repeats the policy in another form — another case of the name,
// the branch without its remote, another order of the names, a path with a trailing slash —
// counts as the same. The settings of the application follow the rule of the trusted arguments
// over their effective values, as setting says; the worktrees have no exception, since their
// value is built in and a flag left out always takes the effective one.
func (g governed) take(pol *policy.Policy) error {
	if g.repo != nil {
		if *g.repo != "" && !strings.EqualFold(*g.repo, pol.Repo) {
			return substitution(pol, "--github", *g.repo, pol.Repo)
		}
		*g.repo = pol.Repo
	}
	if g.base != nil {
		if *g.base != "" && prBranch(*g.base) != prBranch(pol.Working) {
			return substitution(pol, "--base", *g.base, pol.Working)
		}
		*g.base = pol.Working
	}
	if g.checks != nil {
		if *g.checks != "" && !policy.SameSet(checkNames(*g.checks), pol.CheckNames()) {
			return substitution(pol, "--checks", *g.checks, strings.Join(pol.CheckNames(), ", "))
		}
		*g.checks = strings.Join(pol.CheckNames(), ", ")
	}
	if g.reviewer != nil {
		if *g.reviewer != "" && !strings.EqualFold(*g.reviewer, pol.Reviewer) {
			return substitution(pol, "--reviewer", *g.reviewer, pol.Reviewer)
		}
		*g.reviewer = pol.Reviewer
	}
	if g.allowed != nil {
		if len(*g.allowed) != 0 && !policy.SameSet(*g.allowed, pol.Paths) {
			return substitution(pol, "--allow", strings.Join(*g.allowed, ", "), strings.Join(pol.Paths, ", "))
		}
		*g.allowed = pol.Paths
	}
	if g.model != nil {
		if err := setting(pol, "--model", "model", g.model, pol.Model); err != nil {
			return err
		}
		if *g.model == "" {
			return pol.WithoutModel()
		}
	}
	if g.method != nil {
		if err := setting(pol, "--merge-method", "merge_method", g.method, pol.MergeMethod); err != nil {
			return err
		}
	}
	if g.label != nil {
		if err := setting(pol, "--label", "label", g.label, pol.Label); err != nil {
			return err
		}
	}
	if g.worktrees != nil {
		if *g.worktrees != "" {
			*g.worktrees = filepath.Clean(*g.worktrees)
		}
		if err := setting(pol, "--worktrees", "worktrees", g.worktrees, pol.Worktrees); err != nil {
			return err
		}
	}
	if g.interval != nil {
		if err := settingDuration(pol, g.interval, pol.Interval); err != nil {
			return err
		}
	}
	return nil
}

// setting is the rule of the trusted arguments for a flag that repeats a setting of the
// application — the model of the roles by the key model, the method of the merge by
// merge_method, the label, the directory of the worktrees — over its effective value for the
// registered project: the one the policy names, else the one the file of the defaults of the
// installation names, else the value built into the program. A flag left out takes the
// effective value; one that names it counts as the same; one that names another value refuses
// the command and names the file the effective value is set in. The model has no value built
// in: while nobody names it, the flag acts for this run alone.
func setting(pol *policy.Policy, flag, key string, given *string, effective string) error {
	switch {
	case *given == "":
		*given = effective
		return nil
	case effective == "", *given == effective:
		return nil
	}
	return divergence(pol, flag, key, *given, effective)
}

// settingDuration is setting for the flag of a duration — the pause of the service by the key
// interval —, where zero means the flag was left out.
func settingDuration(pol *policy.Policy, given *time.Duration, effective time.Duration) error {
	switch {
	case *given == 0:
		*given = effective
		return nil
	case *given == effective:
		return nil
	}
	return divergence(pol, "--interval", "interval", given.String(), effective.String())
}

// divergence is the refusal of a flag that repeats a setting of the application with another
// value than the effective one for the registered project. The cause names the file the
// effective value is set in; for the value built into the program it names both files where the
// project can set it instead.
func divergence(pol *policy.Policy, flag, key, given, effective string) error {
	switch pol.Source(key) {
	case policy.SourceDefaults:
		return fmt.Errorf("аргумент %s %q расходится с умолчаниями установки для ТП %s: в файле умолчаний %s задано %q",
			flag, given, pol.Repo, pol.DefaultsPath, effective)
	case policy.SourcePolicy:
		return substitution(pol, flag, given, effective)
	}
	return fmt.Errorf("аргумент %s %q расходится с действующим для ТП %s значением %q, вшитым в программу: "+
		"назовите %s в политике %s или в файле умолчаний %s, чтобы его изменить",
		flag, given, pol.Repo, effective, key, pol.Path, pol.DefaultsPath)
}

// substitution is the refusal of an argument of the command line that names another value
// than the policy of the registered project does.
func substitution(pol *policy.Policy, flag, given, wanted string) error {
	return fmt.Errorf("аргумент %s %q расходится с политикой ТП %s: в %s задано %q", flag, given, pol.Repo, pol.Path, wanted)
}

// policyOf reads the policy of the registered project — together with the file of the defaults
// of the installation next to the database at st — and checks that it still names the
// registered repository.
func policyOf(st *store.Store, project store.Project) (policy.Policy, error) {
	return policy.LoadRegistered(st.Path(), project.PolicyPath, project.Name)
}

// retryPause is how long the commands of the dispatcher wait before they repeat an action of an
// attempt that failed because GitHub was unavailable.
const retryPause = time.Minute

// exceptionOf is what the commands of the dispatcher take from the policy of the registered
// project: dispatch.ExceptionOf.
func exceptionOf(settings *policy.Policy) *dispatch.Exception {
	return dispatch.ExceptionOf(settings)
}

// gateRuleOf is what the admission of the merge takes from the policy of the registered project
// for a change of the gates; nil without a policy, where the change is the owner's decision.
func gateRuleOf(settings *policy.Policy) *dispatch.GateRule {
	if exception := exceptionOf(settings); exception != nil {
		return &dispatch.GateRule{Auto: exception.AutoGates, Allowed: exception.Gates, Version: exception.Version,
			FlagsVersion: exception.FlagsVersion}
	}
	return nil
}

// projectOf returns the policy of the registered project the task belongs to — read together
// with the file of the defaults of the installation, as every reader of a policy reads it —, or
// nil for an installation without a single registered project: its commands take the trusted
// parameters from the arguments as in M1 and read neither file. In an installation with
// registered projects a task of a repository that is not registered gets no policy — the mode
// without a policy is reserved for the installation without registered projects —, and a policy
// or a file of the defaults that cannot be read or cannot be used blocks the action. Both are
// errors that name the cause.
func projectOf(ctx context.Context, st *store.Store, taskID int64) (*policy.Policy, error) {
	projects, err := st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		return nil, nil
	}
	task, err := st.TaskByID(ctx, taskID)
	if err != nil {
		return nil, err
	}
	for _, project := range projects {
		if project.RepoID != task.RepoID {
			continue
		}
		loaded, err := policyOf(st, project)
		if err != nil {
			return nil, err
		}
		return &loaded, nil
	}
	return nil, fmt.Errorf("репозиторий %s задачи %d не зарегистрирован в этой базе: в установке с зарегистрированными ТП действия без политики недоступны",
		task.RepoID, taskID)
}

// refused reports a command that was not performed, so that the state of the task stands as
// it was, and names the cause.
func refused(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "Команда отклонена, состояние не изменено: %v.\n", err)
	return 1
}
