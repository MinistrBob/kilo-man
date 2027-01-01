package dispatch

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// StopFormat is the block the role prints at the end of its call when it stops by its rules:
// the command it needs to finish its work is forbidden to it by the permissions of the role.
// The dispatcher reads the block and moves the attempt to the human at once, instead of
// issuing the role again up to the limit of the reworks.
const StopFormat = `<!-- pipeline-stop -->
STOP: needs-command
COMMAND: <команда, которая нужна роли и которую запрещают её права>`

// stopMarker opens the block of the stop format.
const stopMarker = "<!-- pipeline-stop -->"

// stopNeedsCommand is the only kind of the stop format: the role needs a command its
// permissions forbid.
const stopNeedsCommand = "NEEDS-COMMAND"

// stopDemand is what the message of every role says of the stop format: a role that needs a
// forbidden command ends its call with the block instead of spending its steps on the ways
// around the rule.
const stopDemand = "Если для завершения работы тебе нужна команда, которую запрещают права роли, " +
	"не обходи запрет и не трать шаги на попытки: заверши вызов отчётом об остановке — последними " +
	"строками вывода в формате:\n" + StopFormat + "\nКМ переведёт задачу к ожиданию решения человека, " +
	"не расходуя доработки, и после решения вернёт её в работу."

// stopReport is the block of the stop format at the end of a call of a role: the command the
// role needs and cannot run.
type stopReport struct {
	Command string
}

// stopReportOf reads the stop format at the end of the call from its full output. A call without
// output — a file the executor could not keep, as in the container mode — is a call that did
// not stop by its rules: the attempt keeps its former way.
func stopReportOf(call store.Call) (stopReport, bool) {
	if call.Output == "" {
		return stopReport{}, false
	}
	content, err := os.ReadFile(call.Output)
	if err != nil {
		return stopReport{}, false
	}
	return parseStop(outputText(content))
}

// parseStop reads the last block of the stop format in text. ok is false when the text has no
// block of the known kind with a command.
func parseStop(text string) (stopReport, bool) {
	at := strings.LastIndex(text, stopMarker)
	if at < 0 {
		return stopReport{}, false
	}
	var report stopReport
	kind := ""
	for _, line := range strings.Split(text[at+len(stopMarker):], "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "STOP:"):
			kind = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "STOP:")))
		case strings.HasPrefix(line, "COMMAND:"):
			report.Command = strings.TrimSpace(strings.TrimPrefix(line, "COMMAND:"))
		}
	}
	if kind != stopNeedsCommand || report.Command == "" {
		return stopReport{}, false
	}
	return report, true
}

// cause is the reason of the wait for the human after a call stopped by the rules of its role:
// the command the role needs comes first, then the call and what a repeated call would change.
func (r stopReport) cause(call store.Call) string {
	return fmt.Sprintf("нужна команда %q: вызов %d роли %s остановлен по правилам роли — её права запрещают эту "+
		"команду, повторный вызов без неё ничего не изменит", r.Command, call.ID, call.Role)
}

// needsCommand moves the attempt to the human because the call of the role ended by the rules
// of the role: the role reported the command it needs and cannot run. The attempt goes the way
// of an exception — the label, the notice and the stage, or the end without success by the flag
// human.exception —, with a question that names what the human is to do: run the command for
// the role or give the role the right, then let the work go on. The call is not entered in the
// journal as an issue of its stage, so it spends no rework: the approval of the owner returns
// the attempt to the stage the wait began in, and the role is called again within the former
// budget.
func (d *Dispatcher) needsCommand(ctx context.Context, attempt store.Attempt, call store.Call,
	stop stopReport) (Result, error) {
	return d.toDecision(ctx, attempt, call, stop.cause(call), d.commandNotice)
}

// commandNotice is the notice of the exception of a call that stopped by the rules of its role:
// the question names the command the role needs, and the approval says that the human ran the
// command or gave the role the right.
func (d *Dispatcher) commandNotice(task store.Task, attempt store.Attempt, cause string) store.Notice {
	n := d.exceptionNotice(task, attempt, cause)
	n.Question = "Роль не может выполнить нужную ей команду: её запрещают права роли. Выполните команду в ветке " +
		"задачи или дайте роли это право и продолжите работу — или прекратите задачу."
	n.Options[0].Title = "Продолжить работу над задачей: команда выполнена или право дано, КМ вернёт попытку в " +
		"прерванную стадию и вызовет роль снова; остановка по правилам доработки не расходует"
	return n
}
