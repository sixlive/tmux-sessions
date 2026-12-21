package procs

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// psFormat is portable across macOS and Linux.
const psFormat = "pid=,ppid=,pgid=,tpgid=,args="

// Process is one row of the process table.
type Process struct {
	PID, PPID int
	PGID      int // process group
	TPGID     int // foreground process group of the process's terminal
	Argv      []string
}

// Table is a snapshot of the system's processes.
type Table struct {
	procs    map[int]Process
	children map[int][]int // ppid -> pids, ascending
}

// LoadTable runs ps once and parses its output.
func LoadTable(ctx context.Context) (*Table, error) {
	out, err := runPS(ctx)
	if err != nil {
		return nil, err
	}
	return parseTable(out), nil
}

func runPS(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", psFormat).Output()
	if err != nil {
		return "", fmt.Errorf("ps: %w", err)
	}
	return string(out), nil
}

// parseTable parses ps output. Each line is "pid ppid pgid tpgid args...".
// Lines that do not start with four integers are skipped. argv is the args
// column split on whitespace; this is lossy (an argument containing spaces
// is split), which matches what tmux-resurrect did.
func parseTable(out string) *Table {
	t := &Table{procs: map[int]Process{}, children: map[int][]int{}}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		var nums [4]int
		ok := true
		for i := range nums {
			n, err := strconv.Atoi(f[i])
			nums[i], ok = n, ok && err == nil
		}
		p := Process{PID: nums[0], PPID: nums[1], PGID: nums[2], TPGID: nums[3], Argv: f[4:]}
		if !ok || p.PID <= 0 {
			continue
		}
		if _, dup := t.procs[p.PID]; dup {
			continue
		}
		t.procs[p.PID] = p
		t.children[p.PPID] = append(t.children[p.PPID], p.PID)
	}
	for _, c := range t.children {
		slices.Sort(c)
	}
	return t
}

// HasChildren reports whether pid has any child process.
func (t *Table) HasChildren(pid int) bool {
	return len(t.children[pid]) > 0
}

// descendants returns the descendants of root (not root itself) in
// breadth-first order, ascending PID within a level. Cycles are tolerated.
func (t *Table) descendants(root int) []int {
	seen := map[int]bool{root: true}
	var out []int
	queue := []int{root}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range t.children[cur] {
			if seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
			queue = append(queue, c)
		}
	}
	return out
}

// foreground returns the program running in the foreground of the pane
// whose process is root: the descendant that leads the terminal's
// foreground process group (pid == pgid == tpgid). Background jobs lead
// other groups, so they never qualify. When root itself is in the
// foreground (a shell at its prompt) there is no foreground program. The
// shallowest match wins, so a program's own inner terminal (vim's
// :terminal, say) does not hide it.
func (t *Table) foreground(root int) (Process, bool) {
	for _, pid := range t.descendants(root) {
		if p := t.procs[pid]; p.PID == p.PGID && p.PGID == p.TPGID {
			return p, true
		}
	}
	return Process{}, false
}
