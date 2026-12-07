package runner

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// CallMark names the environment variable that carries the mark of the call to every process
// the call starts, unless a process drops its environment.
const CallMark = "KILO_MAN_CALL"

// waiting ends the reason of a call whose stop could not be confirmed.
const waiting = ". Задача ждёт решения человека"

// confirmedByCheck ends the reason of a call whose stop a later check has confirmed.
const confirmedByCheck = ". Остановка подтверждена повторной сверкой"

// leftover is a process of the call that is still running after the end of the call.
type leftover struct {
	pid int
	why string
}

func (l leftover) String() string {
	return fmt.Sprintf("pid %d (%s)", l.pid, l.why)
}

func list(found []leftover) string {
	names := make([]string, len(found))
	for i, process := range found {
		names[i] = process.String()
	}
	return strings.Join(names, ", ")
}

// leftovers lists the running processes of the call marked mark that may work in dir. A process
// counts when its environment carries the mark or its working directory lies inside dir. Limits:
// a process that left its process group, changed directory and dropped its environment stays
// unseen, as does a process of another user; a foreign process inside dir counts as left over.
func leftovers(mark, dir string) ([]leftover, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("чтение /proc: %w", err)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		root = dir
	}
	var found []leftover
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() || dead(pid) {
			continue
		}
		why := ""
		switch {
		case carries(mark, pid):
			why = "метка вызова"
		case inside(root, pid):
			why = "каталог worktree"
		}
		if why != "" {
			found = append(found, leftover{pid: pid, why: why})
		}
	}
	return found, nil
}

// remaining gives the processes of the group a moment to exit and returns the ones that stay.
func remaining(mark, dir string) ([]leftover, error) {
	var found []leftover
	var err error
	for wait := 0; wait < 10; wait++ {
		if found, err = leftovers(mark, dir); err != nil || len(found) == 0 {
			return found, err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return found, nil
}

// dead reports whether the process has exited: a zombie does no work and is reaped by its parent.
func dead(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(fields) == 0 || fields[0] == "Z" || fields[0] == "X"
}

// carries reports whether the environment of the process holds the mark of the call.
func carries(mark string, pid int) bool {
	if mark == "" {
		return false
	}
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return false
	}
	return bytes.Contains(environ, []byte(CallMark+"="+mark+"\x00"))
}

// inside reports whether the working directory of the process lies in root.
func inside(root string, pid int) bool {
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err != nil {
		return false
	}
	return cwd == root || strings.HasPrefix(cwd, root+string(filepath.Separator))
}
