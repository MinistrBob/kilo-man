package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// formats are the values of --format with the view of the document each one prints.
var formats = map[string]bool{"text": true, "json": true, "summary": true}

// sessionParams is the line that names the arguments the command session needs.
const sessionParams = "Укажите --db, положительный --call и --format text, json или summary без позиционных аргументов."

// exportSession asks the executor of the export for the session of the call through the container
// of the export, as runner.ExportSession does. A test replaces it to see the request the command
// made and to stand in for the executor of the export.
var exportSession = runner.ExportSession

// runSession prints the session of one call — with the reasoning of the model — from the store of
// the agent itself: the record of the call is read by --call from the database of the coordinator,
// which the command only reads — it takes no slot and no right to the step —, and GitHub is not
// asked. With the flags of the executor the session is read by the container of the export; without
// them the command reads the stores in its own process and assembles the header itself. The
// document goes to stdout in the view of --format; what does not hinder the export — the note about
// a call without the report of the executor, a container of the export that is not confirmed
// stopped — goes to stderr. A call without a session is refused with the cause its record gives.
// The exit code is 0 when the export is printed, 1 when there is none — the cause on one line of
// stderr and nothing on stdout —, 2 for wrong arguments.
func runSession(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("session", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, sessionUsage) }
	db := flags.String("db", "", "база SQLite КМ, только для чтения")
	callID := flags.Int64("call", 0, "номер вызова в базе")
	format := flags.String("format", "text", "вид вывода: text, json или summary")
	executor := parseExecutorFlags(flags)
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *db == "" || *callID <= 0 || !formats[*format] {
		fmt.Fprintln(stderr, sessionParams)
		flags.Usage()
		return 2
	}
	containers, spec, err := executor.boundaryOf()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	// The command only reads: the database is opened for reading only — a base that is missing is
	// not created, and one of a former schema is not migrated here.
	st, err := store.OpenReadonly(*db)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	call, err := st.Call(ctx, *callID)
	if errors.Is(err, store.ErrNotFound) {
		fmt.Fprintf(stderr, "вызов %d: не найден\n", *callID)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	// The session of the call: the number of its record, or — for a developer whose executor never
	// reported — the session of the role that the record of the task keeps; the note tells that
	// the call may have started a session of its own. A record without a session and without that
	// session of the task is refused by what it keeps, in the order of the table of the record:
	// the time of the report, then the time of the handover, then the end of the record.
	session := call.Session
	attempt, err := st.Attempt(ctx, call.AttemptID)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var notes []string
	if session == "" {
		switch {
		case !call.ReportedAt.IsZero():
			return sessionRefused(stderr, *callID, "сессии нет — роль не дошла до модели")
		case !call.PostedAt.IsZero():
			// The handover is recorded, so the executor got the call and may have worked: only a
			// developer continues the session of the task, and only when the task keeps one.
			saved, err := st.Session(ctx, attempt.TaskID, call.Role)
			if call.Role != runner.RoleDeveloper || errors.Is(err, store.ErrNotFound) {
				return sessionRefused(stderr, *callID, "сессия не известна: отчёт исполнителя не получен")
			}
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			session = saved.ID
			notes = append(notes, fmt.Sprintf("вызов %d: отчёта исполнителя не было — сессия взята из записи задачи; "+
				"вызов мог начать новую сессию — выгрузка по сессии задачи может быть пустой", *callID))
		case !call.FinishedAt.IsZero():
			cause := "сессии нет — роль не дошла до модели (вызов не передан исполнителю либо локальный)"
			if call.Err != "" {
				cause += ": " + call.Err
			}
			return sessionRefused(stderr, *callID, cause)
		default:
			return sessionRefused(stderr, *callID, "роль ещё не дошла до модели")
		}
	}
	// The window of the call: from its start to its recorded end when the call is stopped, else to
	// the time of the command — a snapshot of a call that runs or whose stop nobody confirmed.
	now := time.Now().UTC()
	head := agentsession.FromCall(agentsession.Call{ID: call.ID, Task: attempt.TaskID, Attempt: call.AttemptID,
		Role: call.Role, Session: session, State: call.State, Error: call.Err, StartedAt: call.StartedAt,
		FinishedAt: call.FinishedAt, Log: call.Output}, now)
	var document agentsession.Document
	// The warnings name what stayed in Docker — a container of the export not confirmed stopped.
	// They are printed whatever came of the request: the coordinator must learn of the container
	// when the request failed as well.
	var warnings []string
	if containers == nil {
		var stores *agentsession.Registry
		if stores, err = runner.SessionStores(""); err == nil {
			document, err = agentsession.Export(ctx, stores, head, now)
		}
	} else {
		request := runner.SessionRequest{Call: call.ID, Task: attempt.TaskID, Attempt: call.AttemptID, Role: call.Role,
			From: head.Window.From, To: head.Window.To, State: call.State, Error: call.Err,
			FinishedAt: head.Outcome.FinishedAt, Log: head.Log, Summary: *format == "summary"}
		document, warnings, err = exportSession(ctx, containers, spec, call, session, request)
	}
	if err != nil {
		fmt.Fprintf(stderr, "вызов %d: %v\n", call.ID, err)
		printLines(stderr, warnings)
		return 1
	}
	var body string
	switch *format {
	case "json":
		body, err = document.JSON()
	case "summary":
		body, err = document.Summary()
	default:
		body = document.Text()
	}
	if err == nil {
		_, err = io.WriteString(stdout, body)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Вызов %d: не удалось вывести результат: %v\n", call.ID, err)
		printLines(stderr, warnings)
		return 1
	}
	// The note about the session of the task goes with the export alone: it tells where the
	// printed document came from.
	printLines(stderr, notes)
	printLines(stderr, warnings)
	return 0
}

// printLines writes every line to stderr.
func printLines(stderr io.Writer, lines []string) {
	for _, line := range lines {
		fmt.Fprintln(stderr, line)
	}
}

// sessionRefused writes the cause of a call without a session as one line and returns the code of
// a command that got no export.
func sessionRefused(stderr io.Writer, callID int64, cause string) int {
	fmt.Fprintf(stderr, "вызов %d: %s\n", callID, cause)
	return 1
}
