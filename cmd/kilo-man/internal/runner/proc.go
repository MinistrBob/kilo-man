package runner

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CallMark names the environment variable that carries the mark of the call to every process
// the call starts, unless a process drops its environment.
const CallMark = "KILO_MAN_CALL"

// waiting ends the reason of a call whose stop could not be confirmed.
const waiting = ". Задача ждёт решения человека"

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

// missing returns the processes the list does not name yet.
func missing(list, processes []leftover) []leftover {
	var extra []leftover
	for _, process := range processes {
		if !slices.ContainsFunc(list, func(l leftover) bool { return l.pid == process.pid }) {
			extra = append(extra, process)
		}
	}
	return extra
}

// stat is what /proc/<pid>/stat tells about a process.
type stat struct {
	state string
	ppid  int
	pgrp  int
}

// readStat returns the state, the parent and the process group of the process.
func readStat(pid int) (stat, error) {
	content, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return stat{}, err
	}
	fields := strings.Fields(string(content[bytes.LastIndexByte(content, ')')+1:]))
	if len(fields) < 3 {
		return stat{}, fmt.Errorf("proc/%d/stat: короткая запись", pid)
	}
	st := stat{state: fields[0]}
	if st.ppid, err = strconv.Atoi(fields[1]); err != nil {
		return stat{}, fmt.Errorf("proc/%d/stat: родитель %q: %w", pid, fields[1], err)
	}
	if st.pgrp, err = strconv.Atoi(fields[2]); err != nil {
		return stat{}, fmt.Errorf("proc/%d/stat: группа %q: %w", pid, fields[2], err)
	}
	return st, nil
}

// outside lists the running processes of the call that left its process group: they survive the
// kill of the group. The leader leads the group of its own pid. The processes of the call are
// told from the rest of the system by their parents while the tree of the call is intact: a
// process of the call is the leader, a member of the group or a child of a process of the call.
// The call must be looked through before the kill, with the leader or the members of the group
// alive: a process whose ancestors have exited is led to init and is no longer seen by its
// parent. Such a process stays unseen when it also drops the mark and leaves the worktree: only
// a container boundary closes that gap.
func outside(leader int) ([]leftover, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("чтение /proc: %w", err)
	}
	tree := make(map[int]stat, len(entries))
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		st, err := readStat(pid)
		if errors.Is(err, os.ErrNotExist) {
			continue // the process has left the system
		}
		if err != nil {
			return nil, err
		}
		tree[pid] = st
	}
	call := map[int]bool{leader: true}
	for pid, st := range tree {
		if st.pgrp == leader {
			call[pid] = true
		}
	}
	// The children of the call are its descendants: repeat until no new one is found.
	for grew := true; grew; {
		grew = false
		for pid, st := range tree {
			if !call[pid] && call[st.ppid] {
				call[pid], grew = true, true
			}
		}
	}
	var found []leftover
	for pid, st := range tree {
		if call[pid] && pid != leader && st.pgrp != leader && st.state != "Z" && st.state != "X" {
			found = append(found, leftover{pid: pid, why: "потомок вне группы процессов"})
		}
	}
	slices.SortFunc(found, func(a, b leftover) int { return cmp.Compare(a.pid, b.pid) })
	return found, nil
}

// leftovers lists the running processes of the call marked mark that may work in dir. A process
// counts when its environment carries the mark or its working directory lies inside dir. The
// search is not a confirmation of the stop: a process that left its process group, changed
// directory and dropped its environment stays unseen (see outside), as does a process of another
// user; a foreign process inside dir counts as left over.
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
	st, err := readStat(pid)
	return err != nil || st.state == "Z" || st.state == "X"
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
