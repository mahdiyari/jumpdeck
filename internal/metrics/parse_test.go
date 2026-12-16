package metrics

import (
	"errors"
	"strings"
	"testing"
)

const fixture = `cpu  100 0 100 700 100 0 0 0 0 0
cpu0 50 0 50 350 50 0 0 0 0 0
cpu63 50 0 50 350 50 0 0 0 0 0
intr 12345 0 0
ctxt 999
@@
MemTotal:       16384000 kB
MemFree:         1000000 kB
MemAvailable:    4096000 kB
Buffers:          100000 kB
Cached:          2000000 kB
@@
1.25 0.80 0.50 2/345 6789
@@
Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 999999 10 0 0 0 0 0 0 999999 10 0 0 0 0 0 0
  eth0: 1000 10 0 0 0 0 0 0 2000 20 0 0 0 0 0 0
wlan0: 500 5 0 0 0 0 0 0 100 1 0 0 0 0 0 0
@@
Filesystem                 1024-blocks      Used Available Capacity Mounted on
/dev/nvme0n1p2               488245288 200000000 288245288      41% /
tmpfs                          8192000         0   8192000       0% /dev/shm
nas.lan:/export/media      7814026240 3907013120 3907013120      50% /mnt/My Media
/dev/nvme0n1p2               488245288 200000000 288245288      41% /var/lib/docker/btrfs
overlay                      488245288 200000000 288245288      41% /var/lib/docker/overlay2/x/merged
`

func TestParse(t *testing.T) {
	r, err := parse(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if r.cpuTotal != 1000 || r.cpuIdle != 800 {
		t.Errorf("cpu total/idle = %d/%d, want 1000/800", r.cpuTotal, r.cpuIdle)
	}
	if r.memTotal != 16384000*1024 || r.memAvail != 4096000*1024 {
		t.Errorf("mem = %d/%d", r.memTotal, r.memAvail)
	}
	if r.load1 != 1.25 {
		t.Errorf("load1 = %v", r.load1)
	}
	if r.rx != 1500 || r.tx != 2100 {
		t.Errorf("net = %d/%d, want 1500/2100 (lo excluded)", r.rx, r.tx)
	}
	want := []Disk{
		{Mount: "/", FS: "/dev/nvme0n1p2", Size: 488245288 * 1024, Used: 200000000 * 1024},
		{Mount: "/mnt/My Media", FS: "nas.lan:/export/media", Size: 7814026240 * 1024, Used: 3907013120 * 1024},
	}
	if len(r.disks) != len(want) {
		t.Fatalf("disks = %+v", r.disks)
	}
	for i := range want {
		if r.disks[i] != want[i] {
			t.Errorf("disk %d = %+v, want %+v", i, r.disks[i], want[i])
		}
	}
}

func TestParseOldKernelMem(t *testing.T) {
	s := strings.Replace(fixture, "MemAvailable:    4096000 kB\n", "", 1)
	r, err := parse(s)
	if err != nil {
		t.Fatal(err)
	}
	if r.memAvail != (1000000+100000+2000000)*1024 {
		t.Errorf("fallback memAvail = %d", r.memAvail)
	}
}

func TestParseUnsupported(t *testing.T) {
	// FreeBSD: no /proc, cat fails, df still prints.
	out := "@@\n@@\n@@\n@@\nFilesystem 1024-blocks Used Avail Capacity Mounted on\n/dev/ada0p2 100 50 50 50% /\n"
	if _, err := parse(out); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
	if _, err := parse(""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("empty: want ErrUnsupported, got %v", err)
	}
}
