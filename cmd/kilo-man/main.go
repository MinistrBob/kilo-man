package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/projectspec"
)

const checkSpecUsage = "kilo-man check-spec --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA>\n"
const usage = "kilo-man — координатор разработки\n\nkilo-man [--help]\n" + checkSpecUsage

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if args[0] == "check-spec" {
		return runCheckSpec(args[1:], stdout, stderr)
	}

	fmt.Fprintf(stderr, "Неизвестный аргумент %q.\n", args[0])
	fmt.Fprint(stderr, usage)
	return 2
}

func runCheckSpec(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check-spec", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, checkSpecUsage) }
	repo := flags.String("repo", "", "локальный репозиторий Git")
	path := flags.String("path", "", "путь к ТЗ от корня репозитория")
	ref := flags.String("ref", "", "проверяемая ссылка Git")
	accepted := flags.String("accepted", "", "полный SHA принятого коммита")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *repo == "" || *path == "" || *ref == "" || *accepted == "" {
		fmt.Fprintln(stderr, "Укажите все четыре параметра check-spec без позиционных аргументов.")
		flags.Usage()
		return 2
	}

	result, err := projectspec.Check(*repo, *path, *ref, *accepted)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "ТЗ %q: не удалось вывести результат: %v\n", *path, err)
		return 1
	}
	return 0
}
