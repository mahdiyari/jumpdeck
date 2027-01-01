package metrics

import (
	"errors"
	"strconv"
	"strings"
)

// Command is the single exec per poll; sections are separated by "@@". The /sys listings name the physical disks
// and network cards: totals count only those, so partitions, device-mapper and LVM volumes, and container bridges
// and veth pairs don't count the same bytes twice. df -l skips network mounts, where a dead NFS server hangs df
// unkillably; BusyBox df has no -l and prints nothing, so plain df runs instead.
const Command = "cat /proc/stat; echo @@; cat /proc/meminfo; echo @@; cat /proc/loadavg; echo @@; cat /proc/net/dev; echo @@" +
	"; df -Pkl 2>/dev/null | grep . || df -Pk" +
	"; echo @@; cat /proc/uptime; echo @@; uname -r; echo @@; cat /etc/os-release; echo @@; cat /proc/diskstats" +
	"; echo @@; ls -d /sys/block/*/device; echo @@; ls -d /sys/class/net/*/device"

var ErrUnsupported = errors.New("unsupported (no /proc)")

type Disk struct {
	Mount string `json:"mount"`
	FS    string `json:"fs"`
	Size  uint64 `json:"size"`
	Used  uint64 `json:"used"`
}

// Net is one network interface's current traffic in bytes per second.
type Net struct {
	Name string  `json:"name"`
	RX   float64 `json:"rx"`
	TX   float64 `json:"tx"`
}

// Info is what the host is and how it is doing right now, beyond the sampled series.
type Info struct {
	OS        string     `json:"os"`     // PRETTY_NAME from /etc/os-release
	Kernel    string     `json:"kernel"` // uname -r
	Uptime    int64      `json:"uptime"` // seconds
	Cores     int        `json:"cores"`
	Load      [3]float64 `json:"load"` // 1, 5, 15 min
	SwapTotal uint64     `json:"swapTotal"`
	SwapUsed  uint64     `json:"swapUsed"`
}

// raw is one sample's counters before deltas.
type raw struct {
	cpuTotal, cpuIdle, cpuIOWait, cpuSteal uint64
	memTotal, memAvail                     uint64
	rx, tx                                 uint64
	diskR, diskW                           uint64  // bytes
	up                                     float64 // seconds since boot, suspend included
	nets                                   map[string][2]uint64
	disks                                  []Disk
	info                                   Info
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
	for i, f := range strings.Fields(sec[2]) {
		if i < 3 {
			r.info.Load[i], _ = strconv.ParseFloat(f, 64)
		}
	}
	r.disks = parseDF(sec[4])
	var nics map[string]bool
	if len(sec) >= 11 {
		if f := strings.Fields(sec[5]); len(f) > 0 {
			r.up, _ = strconv.ParseFloat(f[0], 64)
			r.info.Uptime = int64(r.up)
		}
		r.info.Kernel = strings.TrimSpace(sec[6])
		for _, line := range strings.Split(sec[7], "\n") {
			if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				r.info.OS = strings.Trim(v, `"'`)
			}
		}
		parseDiskstats(sec[8], sysNames(sec[9]), &r)
		nics = sysNames(sec[10])
	}
	parseNetDev(sec[3], nics, &r)
	// JSON has no NaN or infinity and SQLite no uint64: one such number would break the answer for every host.
	for _, v := range []float64{r.up, r.info.Load[0], r.info.Load[1], r.info.Load[2], float64(r.memTotal)} {
		if !(v >= 0 && v < 1<<60) {
			return r, errors.New("the host reports impossible numbers")
		}
	}
	return r, nil
}

// sysNames takes `ls -d /sys/.../*/device` output to the set of device names.
func sysNames(s string) map[string]bool {
	m := map[string]bool{}
	for _, line := range strings.Split(s, "\n") {
		if dir, ok := strings.CutSuffix(strings.TrimSpace(line), "/device"); ok {
			m[dir[strings.LastIndexByte(dir, '/')+1:]] = true
		}
	}
	return m
}

func parseStat(s string, r *raw) bool {
	found := false
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		if f[0] != "cpu" { // cpu0, cpu1, ...
			r.info.Cores++
			continue
		}
		// user nice system idle iowait irq softirq steal (guest is already in user)
		for i := 1; i < len(f) && i <= 8; i++ {
			v, _ := strconv.ParseUint(f[i], 10, 64)
			r.cpuTotal += v
			switch i {
			case 4:
				r.cpuIdle += v
			case 5:
				r.cpuIdle += v
				r.cpuIOWait = v
			case 8:
				r.cpuSteal = v
			}
		}
		found = true
	}
	return found
}

func parseMeminfo(s string, r *raw) {
	var free, buffers, cached, swapFree uint64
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
		case "SwapTotal:":
			r.info.SwapTotal = v
		case "SwapFree:":
			swapFree = v
		}
	}
	r.info.SwapUsed = r.info.SwapTotal - min(swapFree, r.info.SwapTotal)
	if r.memAvail == 0 { // kernels before 3.14
		r.memAvail = free + buffers + cached
	}
}

// maxListed bounds the disks and interfaces kept of one host: every open page shows them all.
const maxListed = 256

// parseNetDev keeps every interface but lo and container veth ends for the per-interface list; the totals count
// the physical cards (nics), or every kept interface where /sys names none (containers, some virtual machines).
func parseNetDev(s string, nics map[string]bool, r *raw) {
	r.nets = map[string][2]uint64{}
	for _, line := range strings.Split(s, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		f := strings.Fields(rest)
		if name == "lo" || strings.HasPrefix(name, "veth") || len(f) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(f[0], 10, 64)
		tx, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		if len(r.nets) < maxListed {
			r.nets[name] = [2]uint64{rx, tx}
		}
		if len(nics) == 0 || nics[name] {
			r.rx += rx
			r.tx += tx
		}
	}
}

// parseDiskstats sums the bytes read and written by the physical disks (sectors are 512 bytes in diskstats).
func parseDiskstats(s string, disks map[string]bool, r *raw) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || !disks[f[2]] {
			continue
		}
		rd, _ := strconv.ParseUint(f[5], 10, 64)
		wr, _ := strconv.ParseUint(f[9], 10, 64)
		r.diskR += rd * 512
		r.diskW += wr * 512
	}
}

var pseudoFS = map[string]bool{"tmpfs": true, "devtmpfs": true, "udev": true, "none": true, "overlay": true,
	"shm": true, "run": true, "efivarfs": true, "cgroup": true, "proc": true, "sysfs": true}

// noise skips what isn't a disk anyone manages: snap images and CDs (always full), files Docker binds into a container.
func noise(fs, mount string) bool {
	return pseudoFS[fs] || strings.HasPrefix(fs, "/dev/loop") || strings.HasPrefix(fs, "/dev/sr") ||
		strings.HasPrefix(mount, "/snap/") || strings.HasPrefix(mount, "/etc/")
}

func parseDF(s string) []Disk {
	out := []Disk{}
	seen := map[string]int{} // fs -> index in out; bind mounts repeat a device, keep the shortest mount
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		// Filesystem 1024-blocks Used Available Capacity Mounted-on (mount may contain spaces)
		if len(f) < 6 || f[0] == "Filesystem" {
			continue
		}
		size, err1 := strconv.ParseUint(f[1], 10, 64)
		used, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil || size == 0 {
			continue
		}
		d := Disk{Mount: strings.Join(f[5:], " "), FS: f[0], Size: size * 1024, Used: used * 1024}
		if noise(d.FS, d.Mount) {
			continue
		}
		if i, ok := seen[d.FS]; ok {
			if len(d.Mount) < len(out[i].Mount) {
				out[i] = d
			}
			continue
		}
		seen[d.FS] = len(out)
		out = append(out, d)
	}
	return out[:min(len(out), maxListed)]
}
