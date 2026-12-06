package main

import (
	"fmt"
	"io"
	"os"
)

const usage = "kilo-man — координатор разработки\n\nkilo-man [--help]\n"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		fmt.Fprint(stdout, usage)
		return 0
	}

	fmt.Fprintln(stderr, "Поддерживается только параметр --help.")
	fmt.Fprint(stderr, usage)
	return 2
}
