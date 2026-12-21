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
	"sync"
	"syscall"
	"time"
)

// CallMark names the environment variable that carries the mark of the call to every process
// the call starts, unless a process drops its environment.
const CallMark = "KILO_MAN_CALL"

// waiting ends the reason of a call whose stop could not be confirmed.
const waiting = ". Задача ждёт решения человека"

// leftover is a process of the call that is still running after the end of the call.
type leftover struct {
	pid   int
	why   string
	start int64 // start time of the process when it is known, 0 otherwise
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

// living returns the processes of the list that still run. A process seen before the kill of
// the group may have ended since: its pid gone, a zombie or taken by a later process with
// another start time is positive evidence of its end.
func living(found []leftover) []leftover {
	var alive []leftover
	for _, process := range found {
		st, err := readStat(process.pid)
		if err != nil || st.state == "Z" || st.state == "X" || (process.start != 0 && st.start != process.start) {
			continue
		}
		alive = append(alive, process)
	}
	return alive
}

// stat is what /proc/<pid>/stat tells about a process.
type stat struct {
	state string
	ppid  int
	pgrp  int
	start int64 // time of the start since the boot of the system, in ticks
}

// readStat returns the state, the parent, the process group and the start time of the process.
func readStat(pid int) (stat, error) {
	content, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return stat{}, err
	}
	fields := strings.Fields(string(content[bytes.LastIndexByte(content, ')')+1:]))
	if len(fields) < 20 {
		return stat{}, fmt.Errorf("proc/%d/stat: короткая запись", pid)
	}
	st := stat{state: fields[0]}
	if st.ppid, err = strconv.Atoi(fields[1]); err != nil {
		return stat{}, fmt.Errorf("proc/%d/stat: родитель %q: %w", pid, fields[1], err)
	}
	if st.pgrp, err = strconv.Atoi(fields[2]); err != nil {
		return stat{}, fmt.Errorf("proc/%d/stat: группа %q: %w", pid, fields[2], err)
	}
	if st.start, err = strconv.ParseInt(fields[19], 10, 64); err != nil {
		return stat{}, fmt.Errorf("proc/%d/stat: время старта %q: %w", pid, fields[19], err)
	}
	return st, nil
}

// leaderRef names the leader of one call by pid and start time: the start time tells the process
// from a later one with the same pid.
type leaderRef struct {
	pid   int
	start int64
}

// leaders lists the leaders of the calls the executor is running. A leader is waited for by its
// own Run: it is neither an orphan of a call nor a zombie to collect.
type leaders struct {
	sync.Mutex
	live map[leaderRef]bool
}

var running = &leaders{live: map[leaderRef]bool{}}

func (l *leaders) add(leader leaderRef) {
	l.Lock()
	l.live[leader] = true
	l.Unlock()
}

func (l *leaders) remove(leader leaderRef) {
	l.Lock()
	delete(l.live, leader)
	l.Unlock()
}

func (l *leaders) has(leader leaderRef) bool {
	l.Lock()
	defer l.Unlock()
	return l.live[leader]
}

// prctlSetChildSubreaper is the option of prctl(2) that makes the calling process a subreaper;
// the standard library names neither the call nor the option.
const prctlSetChildSubreaper = 36

// adopt makes the executor a subreaper: a process of a call that outlives its parent is
// reparented to the executor instead of init and stays visible to outside after the leader of
// the call is gone. The zombies of the adopted processes are collected by reap.
func adopt() error {
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prctlSetChildSubreaper, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("исполнитель не стал принимать сирот вызовов: %w", errno)
	}
	return nil
}

// snapshot returns what /proc tells about every process of the system by pid. A process that
// left the system between the listing and the read of its record is not in the answer: its
// entry is gone by then (ENOENT), or the record was opened before it left and reads nothing
// anymore (ESRCH).
func snapshot() (map[int]stat, error) {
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
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue // the process has left the system
		}
		if err != nil {
			return nil, err
		}
		tree[pid] = st
	}
	return tree, nil
}

// outside lists the running processes of the call that left its process group: they survive the
// kill of the group. The leader leads the group of its own pid. A process of the call is a
// member of the group, the child of a process of the call or an orphan the executor adopted.
// Every orphan of the call comes to the executor: the kernel gives a process that outlives its
// parent to the nearest subreaper among its ancestors, and the executor is one (adopt). The
// look is complete once the leader is waited for and the group is killed, on the way of the
// timeout and on the way of a role that ends by itself alike. A process that survived the kill
// hides from the executor only by joining the group of the executor itself or by belonging to
// another user: only a container boundary closes that.
func outside(leader leaderRef, mark string) ([]leftover, error) {
	tree, err := snapshot()
	if err != nil {
		return nil, err
	}
	call := map[int]bool{}
	if st, ok := tree[leader.pid]; ok && st.start == leader.start {
		call[leader.pid] = true
	}
	for pid, st := range tree {
		if st.pgrp == leader.pid || adopted(pid, st, leader, mark) {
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
		if call[pid] && pid != leader.pid && st.pgrp != leader.pid && st.state != "Z" && st.state != "X" {
			found = append(found, leftover{pid: pid, why: "потомок вне группы процессов", start: st.start})
		}
	}
	slices.SortFunc(found, func(a, b leftover) int { return cmp.Compare(a.pid, b.pid) })
	return found, nil
}

// adopted reports whether the process is an orphan of the call: it was reparented to the executor
// after the leader of the call started. The processes the executor starts for its own needs stay
// in its process group, the leaders of its other calls are listed and an orphan of another call
// carries the mark of that call. An orphan without a mark is attributed to every call that
// started before it: with several calls at once such an orphan keeps each of them unconfirmed.
func adopted(pid int, st stat, leader leaderRef, mark string) bool {
	if st.ppid != os.Getpid() || st.start < leader.start || st.pgrp == syscall.Getpgrp() ||
		running.has(leaderRef{pid: pid, start: st.start}) {
		return false
	}
	other := markOf(pid)
	return other == "" || other == mark
}

// markOf returns the mark of the call in the environment of the process, or "" when it carries
// none or its environment cannot be read.
func markOf(pid int) string {
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return ""
	}
	prefix := []byte(CallMark + "=")
	for _, entry := range bytes.Split(environ, []byte("\x00")) {
		if bytes.HasPrefix(entry, prefix) {
			return string(entry[len(prefix):])
		}
	}
	return ""
}

// reapDelay bounds the wait for the processes of the group of a call to leave the system.
const reapDelay = 2 * time.Second

// reapPause is the pause between two looks at the processes of the group of a call.
const reapPause = 20 * time.Millisecond

// reap collects the zombie children of the executor that it adopted from the calls: without it
// they stay in the system until the executor ends. group is the process group of the call whose
// leader has been waited for and whose processes have been killed. They end at their own pace:
// when the executor looks, one may still be ending, or show as a zombie while its other threads
// end, so that it is not to be collected yet. So the group is looked at again, by look — reapOnce
// looks at /proc —, until a look saw no process of it in the system or bound has run out. A look
// that fails tells nothing about the group: under load a process of the system may leave between
// the listing and the read of its record, so the look is repeated and not taken for an empty
// group. The leader of a running call is waited for by its own Run and a process the executor
// started for its own needs by its own caller: neither is touched, so no wait of the executor is
// disturbed.
func reap(group int, bound time.Duration, look func(group int) (left int, err error)) {
	for start := time.Now(); ; time.Sleep(reapPause) {
		left, err := look(group)
		if err == nil && left == 0 || time.Since(start) >= bound {
			return
		}
	}
}

// reapOnce is the look at /proc: it collects the zombies of the executor that nobody else waits
// for and reports how many processes of the group of the call are still in the system. An error
// means the look told nothing about the group.
func reapOnce(group int) (int, error) {
	tree, err := snapshot()
	if err != nil {
		return 0, err
	}
	left := 0
	for pid, st := range tree {
		collected := 0
		if st.ppid == os.Getpid() && st.state == "Z" && st.pgrp != syscall.Getpgrp() &&
			!running.has(leaderRef{pid: pid, start: st.start}) {
			collected, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
		}
		if st.pgrp == group && collected != pid {
			left++ // still ending, or a zombie that is not to be collected yet
		}
	}
	return left, nil
}

// leftovers lists the running processes of the call marked mark that may work in dir. A process
// counts when its environment carries the mark or its working directory lies inside dir. The
// search is not a confirmation of the stop: a process that left its process group, changed
// directory and dropped its environment is seen only as the orphan of the executor (see
// outside), and a process of another user is not seen at all; a foreign process inside dir
// counts as left over.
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
