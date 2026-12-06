package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/projectspec"
)

const checkSpecUsage = "kilo-man check-spec --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA>\n"
const connectUsage = "kilo-man connect --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA> --github <owner/name> --issue <номер>\n"
const usage = "kilo-man — координатор разработки\n\nkilo-man [--help]\n" + checkSpecUsage + connectUsage

// githubAPIEnv overrides the GitHub REST API base URL.
const githubAPIEnv = "KILO_MAN_GITHUB_API_URL"

type connectResult struct {
	Spec  projectspec.Result `json:"spec"`
	Issue github.Issue       `json:"issue"`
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

func githubAPIURL() string {
	if custom := strings.TrimSpace(os.Getenv(githubAPIEnv)); custom != "" {
		return custom
	}
	return "https://api.github.com"
}
