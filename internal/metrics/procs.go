package metrics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mahdiyari/jumpdeck/internal/sshpool"
)

// Process is one row of a host's process list.
type Process struct {
	PID  int     `json:"pid"`
	User string  `json:"user"`
	Name string  `json:"name"`
	Cmd  string  `json:"cmd"`
	CPU  float64 `json:"cpu"` // percent of one core over the last second
	Mem  uint64  `json:"mem"` // resident bytes
}

// procCommand reads every process's counters twice, a second apart, for CPU use as top shows it (ps reports the
// average since start). Owners come from /proc's directory listing, command lines from head's per-file headers.
// Only coreutils or BusyBox are needed. $$ is this shell, left out with its children (cat, sleep, ...).
const procCommand = `getconf PAGESIZE; getconf CLK_TCK; cat /proc/uptime; echo $$; echo @@; cat /proc/[0-9]*/stat 2>/dev/null; echo @@; ` +
	`sleep 1; cat /proc/uptime; echo @@; cat /proc/[0-9]*/stat 2>/dev/null; echo @@; ls -ln /proc; echo @@; cat /etc/passwd; echo @@; ` +
	`head -c 300 /proc/[0-9]*/cmdline 2>/dev/null`

// Processes lists the host's processes, busiest first. Kernel threads are left out. It refreshes on its own, so it
// waits out the host's retry delay like the poll.
func (p *Poller) Processes(ctx context.Context, id int64) ([]Process, error) {
	out, err := p.run(sshpool.Background(ctx), id, procCommand)
	if _, remote := errors.AsType[*RemoteError](err); err != nil && !remote { // a process exiting mid-read fails cat: expected
		return nil, err
	}
	return parseProcs(string(out))
}

// Signal asks a process on the host to end (TERM), or with force kills it (KILL), as the SSH user.
func (p *Poller) Signal(ctx context.Context, id int64, pid int, force bool) error {
	sig := "TERM"
	if force {
		sig = "KILL"
	}
	_, err := p.run(ctx, id, fmt.Sprintf("kill -s %s %d", sig, pid))
	return err
}

type procStat struct {
	name     string
	ppid     int
	ticks    uint64
	rssPages uint64
	kernel   bool
}

func parseProcs(out string) ([]Process, error) {
	sec := strings.Split(out, "@@\n")
	if len(sec) < 7 {
		return nil, ErrUnsupported
	}
	head := strings.Fields(sec[0])
	if len(head) < 5 { // PAGESIZE, CLK_TCK, uptime and idle time, $$
		return nil, ErrUnsupported
	}
	self, _ := strconv.Atoi(head[4])
	page, _ := strconv.ParseUint(head[0], 10, 64)
	hz, _ := strconv.ParseFloat(head[1], 64)
	up1, _ := strconv.ParseFloat(head[2], 64)
	var up2 float64
	if f := strings.Fields(sec[2]); len(f) > 0 {
		up2, _ = strconv.ParseFloat(f[0], 64)
	}
	if page == 0 || hz == 0 || up2 <= up1 {
		return nil, ErrUnsupported
	}
	before, after := parseProcStats(sec[1]), parseProcStats(sec[3])

	owner := map[int]string{} // pid -> uid
	for _, line := range strings.Split(sec[4], "\n") {
		f := strings.Fields(line)
		if len(f) >= 9 && strings.HasPrefix(f[0], "d") {
			if pid, err := strconv.Atoi(f[len(f)-1]); err == nil {
				owner[pid] = f[2]
			}
		}
	}
	users := map[string]string{} // uid -> name
	for _, line := range strings.Split(sec[5], "\n") {
		if f := strings.Split(line, ":"); len(f) >= 3 {
			users[f[2]] = f[0]
		}
	}
	cmds := parseCmdlines(sec[6])

	procs := make([]Process, 0, len(after))
	for pid, a := range after {
		if a.kernel || pid == self || a.ppid == self {
			continue
		}
		pr := Process{PID: pid, Name: a.name, Cmd: cmds[pid], Mem: a.rssPages * page}
		if b, ok := before[pid]; ok && a.ticks >= b.ticks {
			pr.CPU = float64(a.ticks-b.ticks) / hz / (up2 - up1) * 100
		}
		pr.User = users[owner[pid]]
		if pr.User == "" {
			pr.User = owner[pid]
		}
		procs = append(procs, pr)
	}
	slices.SortFunc(procs, func(x, y Process) int { return cmp.Or(cmp.Compare(y.CPU, x.CPU), cmp.Compare(y.Mem, x.Mem)) })
	return procs, nil
}

// parseProcStats reads /proc/PID/stat lines: "pid (comm) state ppid ...". comm may hold spaces and parentheses, so
// the fields after it start at the last ')'.
func parseProcStats(s string) map[int]procStat {
	m := map[int]procStat{}
	for _, line := range strings.Split(s, "\n") {
		open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
		if open < 1 || end < open || end+2 > len(line) {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line[:open]))
		f := strings.Fields(line[end+2:])
		if err != nil || len(f) < 22 {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		ut, _ := strconv.ParseUint(f[11], 10, 64)
		st, _ := strconv.ParseUint(f[12], 10, 64)
		rss, _ := strconv.ParseUint(f[21], 10, 64)
		m[pid] = procStat{name: line[open+1 : end], ppid: ppid, ticks: ut + st, rssPages: rss, kernel: pid == 2 || ppid == 2}
	}
	return m
}

// parseCmdlines splits head's "==> /proc/PID/cmdline <==" sections; arguments are NUL-separated.
func parseCmdlines(s string) map[int]string {
	m := map[int]string{}
	for _, part := range strings.Split(s, "==> /proc/")[1:] {
		id, rest, ok := strings.Cut(part, "/cmdline <==\n")
		pid, err := strconv.Atoi(id)
		if !ok || err != nil {
			continue
		}
		m[pid] = strings.TrimSpace(strings.ReplaceAll(rest, "\x00", " "))
	}
	return m
}
