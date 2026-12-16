package metrics

import (
	"errors"
	"strconv"
	"strings"
)

// Command is the single exec per poll; sections are separated by "@@".
const Command = "cat /proc/stat; echo @@; cat /proc/meminfo; echo @@; cat /proc/loadavg; echo @@; cat /proc/net/dev; echo @@; df -Pk"

var ErrUnsupported = errors.New("unsupported (no /proc)")

type Disk struct {
	Mount string `json:"mount"`
	FS    string `json:"fs"`
	Size  uint64 `json:"size"`
	Used  uint64 `json:"used"`
}

// raw is one sample's counters before deltas.
type raw struct {
	cpuTotal, cpuIdle  uint64
	memTotal, memAvail uint64
	load1              float64
	rx, tx             uint64
	disks              []Disk
}

func parse(out string) (raw, error) {
	var r raw
	sec := strings.Split(out, "@@\n")
	if len(sec) < 5 {
		return r, ErrUnsupported
	}
	if !parseStat(sec[0], &r) {
		return r, ErrUnsupported
	}
	parseMeminfo(sec[1], &r)
	if f := strings.Fields(sec[2]); len(f) > 0 {
		r.load1, _ = strconv.ParseFloat(f[0], 64)
	}
	parseNetDev(sec[3], &r)
	r.disks = parseDF(sec[4])
	return r, nil
}

func parseStat(s string, r *raw) bool {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		// user nice system idle iowait irq softirq steal (guest is already in user)
		for i := 1; i < len(f) && i <= 8; i++ {
			v, _ := strconv.ParseUint(f[i], 10, 64)
			r.cpuTotal += v
			if i == 4 || i == 5 {
				r.cpuIdle += v
			}
		}
		return true
	}
	return false
}

func parseMeminfo(s string, r *raw) {
	var free, buffers, cached uint64
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(f[1], 10, 64)
		v *= 1024
		switch f[0] {
		case "MemTotal:":
			r.memTotal = v
		case "MemAvailable:":
			r.memAvail = v
		case "MemFree:":
			free = v
		case "Buffers:":
			buffers = v
		case "Cached:":
			cached = v
		}
	}
	if r.memAvail == 0 { // kernels before 3.14
		r.memAvail = free + buffers + cached
	}
}

func parseNetDev(s string, r *raw) {
	for _, line := range strings.Split(s, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		f := strings.Fields(rest)
		if name == "lo" || len(f) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(f[0], 10, 64)
		tx, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 == nil && err2 == nil {
			r.rx += rx
			r.tx += tx
		}
	}
}

var pseudoFS = map[string]bool{"tmpfs": true, "devtmpfs": true, "udev": true, "none": true, "overlay": true,
	"shm": true, "run": true, "efivarfs": true, "cgroup": true, "proc": true, "sysfs": true}

func parseDF(s string) []Disk {
	out := []Disk{}
	seen := map[string]int{} // fs -> index in out; bind mounts repeat a device, keep the shortest mount
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		// Filesystem 1024-blocks Used Available Capacity Mounted-on (mount may contain spaces)
		if len(f) < 6 || f[0] == "Filesystem" || pseudoFS[f[0]] {
			continue
		}
		size, err1 := strconv.ParseUint(f[1], 10, 64)
		used, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil || size == 0 {
			continue
		}
		d := Disk{Mount: strings.Join(f[5:], " "), FS: f[0], Size: size * 1024, Used: used * 1024}
		if i, ok := seen[d.FS]; ok {
			if len(d.Mount) < len(out[i].Mount) {
				out[i] = d
			}
			continue
		}
		seen[d.FS] = len(out)
		out = append(out, d)
	}
	return out
}
