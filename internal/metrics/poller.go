// Package metrics polls /proc over SSH and keeps an in-memory ring per host.
package metrics

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/term"
	"github.com/mahdiyari/jumpdeck/internal/vault"
)

const (
	pollEvery  = 10 * time.Second
	reachEvery = 30 * time.Second
	// A poll may outlast pollEvery (s.polling skips ticks meanwhile): a loaded host answering slowly still gets
	// samples, and a fresh dial (sshpool dialTimeout 20s) fits.
	pollTimeout = 30 * time.Second
	// The furthest apart two successful polls in a row can be; further means polls failed, either side slept, or
	// the host rebooted, and the chart shows a gap instead of one rate averaged over all of it.
	maxGap  = pollEvery + 2*pollTimeout
	ringLen = 360 // 1 h
)

// Sample is one poll, or an average over a minute or 15 minutes in history. CPU is busy time (not idle or waiting for
// I/O) in percent; IOWait and Steal are percent too. Rates are bytes per second.
type Sample struct {
	T        int64   `json:"t"`
	CPU      float64 `json:"cpu"`
	IOWait   float64 `json:"iowait"`
	Steal    float64 `json:"steal"`
	MemUsed  uint64  `json:"memUsed"`
	MemTotal uint64  `json:"memTotal"`
	Load1    float64 `json:"load1"`
	RX       float64 `json:"rx"`
	TX       float64 `json:"tx"`
	DiskR    float64 `json:"diskR"`
	DiskW    float64 `json:"diskW"`
}

type HostMetrics struct {
	Status  string   `json:"status"` // ok | unsupported | error | off | pending
	Error   string   `json:"error,omitempty"`
	Samples []Sample `json:"samples"`
	Disks   []Disk   `json:"disks"`
	Nets    []Net    `json:"nets"`
	Info    *Info    `json:"info,omitempty"` // from the last successful poll
}

type hostState struct {
	status, err string
	reach       string
	ring        []Sample
	disks       []Disk
	nets        []Net
	info        *Info
	prev        raw
	polling     bool
}

type Poller struct {
	pool *sshpool.Pool
	st   *store.Store
	v    *vault.Vault

	nextQuarter time.Time // first interval not yet rolled up

	mu    sync.Mutex
	hosts map[int64]*hostState
}

func New(pool *sshpool.Pool, st *store.Store, v *vault.Vault) *Poller {
	p := &Poller{pool: pool, st: st, v: v, hosts: map[int64]*hostState{}}
	p.rollupQuarters(time.Now())
	return p
}

func (p *Poller) state(id int64) *hostState {
	h := p.hosts[id]
	if h == nil {
		h = &hostState{status: "pending", reach: "unknown"}
		p.hosts[id] = h
	}
	return h
}

func (p *Poller) Run(ctx context.Context) {
	poll := time.NewTicker(pollEvery)
	reach := time.NewTicker(reachEvery)
	roll := time.NewTicker(time.Minute)
	defer poll.Stop()
	defer reach.Stop()
	defer roll.Stop()
	p.tick(ctx, true)
	rolled := time.Now().Truncate(time.Minute) // the minute in progress at start is partial: not stored
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			p.tick(ctx, false)
		case <-reach.C:
			p.tick(ctx, true)
		case now := <-roll.C:
			for m := now.Truncate(time.Minute); rolled.Before(m); rolled = rolled.Add(time.Minute) {
				p.rollup(rolled)
			}
			p.rollupQuarters(rolled)
		}
	}
}

// History keeps minute averages for a day and 15-minute averages for 30 days.
const (
	minuteKeep  = 25 * time.Hour
	quarterKeep = 31 * 24 * time.Hour
)

// rollup stores the minute starting at m as each host's average of its samples.
func (p *Poller) rollup(m time.Time) {
	from, to := m.UnixMilli(), m.Add(time.Minute).UnixMilli()
	var rows []store.MetricRow
	p.mu.Lock()
	for id, h := range p.hosts {
		var sum Sample
		n := 0
		for _, s := range h.ring {
			if s.T >= from && s.T < to {
				sum.CPU, sum.IOWait, sum.Steal, sum.Load1 = sum.CPU+s.CPU, sum.IOWait+s.IOWait, sum.Steal+s.Steal, sum.Load1+s.Load1
				sum.RX, sum.TX, sum.DiskR, sum.DiskW = sum.RX+s.RX, sum.TX+s.TX, sum.DiskR+s.DiskR, sum.DiskW+s.DiskW
				sum.MemUsed += s.MemUsed
				sum.MemTotal = s.MemTotal
				n++
			}
		}
		if n == 0 {
			continue
		}
		f := float64(n)
		rows = append(rows, store.MetricRow{HostID: id, T: from, CPU: sum.CPU / f, IOWait: sum.IOWait / f, Steal: sum.Steal / f,
			MemUsed: sum.MemUsed / uint64(n), MemTotal: sum.MemTotal, Load1: sum.Load1 / f, RX: sum.RX / f, TX: sum.TX / f,
			DiskR: sum.DiskR / f, DiskW: sum.DiskW / f})
	}
	p.mu.Unlock()
	if err := p.st.AddMetrics(60, rows); err != nil {
		slog.Error("metrics: store", "err", err)
	}
}

// On startup, recover all completed quarters from retained minutes before pruning them.
func (p *Poller) rollupQuarters(now time.Time) {
	end := now.Truncate(15 * time.Minute)
	if !end.After(p.nextQuarter) {
		return
	}
	oldest := end.Add(-quarterKeep)
	if p.nextQuarter.Before(oldest) {
		p.nextQuarter = oldest
	}
	if err := p.st.RollupMetrics(60, 900, p.nextQuarter.UnixMilli(), end.UnixMilli()); err != nil {
		slog.Error("metrics: rollup", "err", err)
		return
	}
	p.nextQuarter = end
	if err := errors.Join(p.st.PruneMetrics(60, end.Add(-minuteKeep).UnixMilli()), p.st.PruneMetrics(900, oldest.UnixMilli())); err != nil {
		slog.Error("metrics: prune", "err", err)
	}
}

// Ranges the history serves: how far back and at which resolution.
var ranges = map[string]struct {
	span time.Duration
	res  int
}{"1h": {time.Hour, 60}, "24h": {24 * time.Hour, 60}, "7d": {7 * 24 * time.Hour, 900}, "30d": {30 * 24 * time.Hour, 900}}

var ErrRange = errors.New("unknown range")

// History returns a host's stored averages over rng (1h, 24h, 7d or 30d). 15-minute ranges end with the minutes not yet
// rolled up, so they reach the present.
func (p *Poller) History(id int64, rng string) ([]Sample, error) {
	r, ok := ranges[rng]
	if !ok {
		return nil, ErrRange
	}
	rows, err := p.st.Metrics(id, r.res, time.Now().Add(-r.span).UnixMilli())
	if err != nil {
		return nil, err
	}
	if r.res > 60 {
		since := time.Now().Add(-r.span).UnixMilli()
		if len(rows) > 0 {
			since = rows[len(rows)-1].T + int64(r.res)*1000
		}
		recent, err := p.st.Metrics(id, 60, since)
		if err != nil {
			return nil, err
		}
		rows = append(rows, recent...)
	}
	out := make([]Sample, len(rows))
	for i, r := range rows {
		out[i] = Sample{T: r.T, CPU: r.CPU, IOWait: r.IOWait, Steal: r.Steal, MemUsed: r.MemUsed, MemTotal: r.MemTotal,
			Load1: r.Load1, RX: r.RX, TX: r.TX, DiskR: r.DiskR, DiskW: r.DiskW}
	}
	return out, nil
}

func (p *Poller) tick(ctx context.Context, reach bool) {
	hosts, err := p.st.Hosts()
	if err != nil {
		slog.Error("metrics: hosts", "err", err)
		return
	}
	live := map[int64]bool{}
	for _, h := range hosts {
		live[h.ID] = true
		p.mu.Lock()
		s := p.state(h.ID)
		switch {
		case !h.MetricsEnabled:
			s.status, s.err, s.reach, s.ring, s.disks, s.nets, s.info = "off", "", "unknown", nil, nil, nil, nil
		case !p.v.Unlocked():
			s.status = "pending"
		case !reach && !s.polling:
			s.polling = true
			go p.poll(ctx, h.ID)
		}
		p.mu.Unlock()
		if reach && h.MetricsEnabled && p.pool.State(h.ID) != "connected" {
			go p.probe(ctx, h)
		}
	}
	p.mu.Lock()
	for id := range p.hosts {
		if !live[id] {
			delete(p.hosts, id)
		}
	}
	p.mu.Unlock()
}

// probe is a plain TCP dial for hosts without an open SSH connection.
func (p *Poller) probe(ctx context.Context, h store.Host) {
	r := "unknown"
	if h.JumpHostID == nil {
		d := net.Dialer{Timeout: 5 * time.Second}
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(h.Hostname, strconv.Itoa(h.Port)))
		r = "up"
		if err != nil {
			r = "down"
		} else {
			c.Close()
		}
	}
	p.mu.Lock()
	p.state(h.ID).reach = r
	p.mu.Unlock()
}

func (p *Poller) poll(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(sshpool.Background(ctx), pollTimeout)
	defer cancel()
	// A stuck command (a dead mount) is reported at pollTimeout, but polling stays set until it ends: each new one would
	// take another of the connection's sessions.
	done := make(chan struct{})
	defer func() {
		<-done
		p.mu.Lock()
		p.state(id).polling = false
		p.mu.Unlock()
	}()
	out, err := sshpool.Await(ctx, func() ([]byte, error) {
		defer close(done)
		return p.run(ctx, id, Command)
	})
	if re, remote := errors.AsType[*RemoteError](err); remote || err == nil {
		err = nil // a non-zero exit is expected when /proc is missing
		if !bytes.Contains(out, []byte("@@\n")) {
			err = notRun(re, out)
		} else if len(out) > 1<<20 { // what parse keeps, every open page gets with each refresh
			err = errors.New("the host's answer is too long")
		}
	}
	now := time.Now()
	var r raw
	if err == nil {
		r, err = parse(string(out))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.state(id)
	switch {
	case errors.Is(err, ErrUnsupported):
		s.status, s.err, s.reach = "unsupported", "", "up"
		return
	case errors.Is(err, context.DeadlineExceeded): // also net timeouts (dial, handshake)
		s.status, s.err = "error", sshpool.ErrSlow.Error()
		if p.pool.State(id) != "connected" { // else only the command is stuck
			s.reach = "down"
		}
		return
	case err != nil:
		s.status, s.err = "error", err.Error()
		if _, ok := errors.AsType[net.Error](err); ok {
			s.reach = "down"
		}
		return
	}
	s.status, s.err, s.reach, s.disks, s.info = "ok", "", "up", r.disks, &r.info
	// The host's uptime times the counters: unlike Jumpdeck's monotonic clock it keeps counting while either machine
	// sleeps, and SSH latency doesn't skew it.
	if dt := r.up - s.prev.up; s.prev.up > 0 && dt >= 1 && dt <= maxGap.Seconds() && r.cpuTotal >= s.prev.cpuTotal {
		smp := Sample{T: now.UnixMilli(), MemTotal: r.memTotal, MemUsed: r.memTotal - min(r.memAvail, r.memTotal),
			Load1: r.info.Load[0]}
		if d := float64(r.cpuTotal - s.prev.cpuTotal); d > 0 {
			// Idle can step back when a CPU goes offline (/proc/stat switches it to another counter).
			smp.CPU = 100 * (1 - float64(r.cpuIdle-min(s.prev.cpuIdle, r.cpuIdle))/d)
			smp.IOWait = 100 * float64(r.cpuIOWait-min(s.prev.cpuIOWait, r.cpuIOWait)) / d
			smp.Steal = 100 * float64(r.cpuSteal-min(s.prev.cpuSteal, r.cpuSteal)) / d
		}
		rate := func(cur, prev uint64) float64 { // counters reset when a device or interface comes back
			if cur < prev {
				return 0
			}
			return float64(cur-prev) / dt
		}
		smp.RX, smp.TX = rate(r.rx, s.prev.rx), rate(r.tx, s.prev.tx)
		smp.DiskR, smp.DiskW = rate(r.diskR, s.prev.diskR), rate(r.diskW, s.prev.diskW)
		s.nets = s.nets[:0]
		for name, c := range r.nets {
			if pc, ok := s.prev.nets[name]; ok {
				s.nets = append(s.nets, Net{Name: name, RX: rate(c[0], pc[0]), TX: rate(c[1], pc[1])})
			}
		}
		sort.Slice(s.nets, func(i, j int) bool { return s.nets[i].Name < s.nets[j].Name })
		if len(s.ring) == ringLen {
			s.ring = append(s.ring[:0], s.ring[1:]...)
		}
		s.ring = append(s.ring, smp)
	}
	s.prev = r
}

// RemoteError is a command that ran on the host and failed; Msg is its stderr.
type RemoteError struct{ Msg string }

func (e *RemoteError) Error() string { return e.Msg }

// notRun is the error for a command that did not run at all (an SFTP-only account, a restricted shell): what the host
// said instead. re is its failure, if it failed.
func notRun(re *RemoteError, out []byte) error {
	msg := strings.TrimSpace(string(out[:min(len(out), 300)])) // sshd says "This service allows sftp connections only." on stdout
	if re != nil && re.Msg != "" {
		msg = re.Msg
	}
	return &RemoteError{cmp.Or(msg, "the host did not run the command")}
}

// run executes cmd on the host's pooled connection and returns its stdout.
func (p *Poller) run(ctx context.Context, id int64, cmd string) ([]byte, error) {
	client, release, err := p.pool.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	ss, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer ss.Close()
	defer context.AfterFunc(ctx, func() { ss.Close() })()
	var out, stderr sshpool.Output
	ss.Stdout, ss.Stderr = &out, &stderr
	// The commands are POSIX sh; the login shell may not be (fish has no $$). exec keeps the shell's PID.
	err = ss.Run("exec sh -c " + term.ShellQuote(cmd))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if _, ok := errors.AsType[*ssh.ExitError](err); ok {
		err = &RemoteError{strings.TrimSpace(string(stderr[:min(len(stderr), 1000)]))}
	}
	return out, err
}

// Reach is up | down | unknown.
func (p *Poller) Reach(id int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.hosts[id]; h != nil {
		return h.reach
	}
	return "unknown"
}

// Get returns the last n samples (n <= 0: all).
func (p *Poller) Get(id int64, n int) HostMetrics {
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.hosts[id]
	if h == nil {
		return HostMetrics{Status: "pending", Samples: []Sample{}, Disks: []Disk{}}
	}
	ring := h.ring
	if n > 0 && len(ring) > n {
		ring = ring[len(ring)-n:]
	}
	m := HostMetrics{Status: h.status, Error: h.err, Samples: append([]Sample{}, ring...), Disks: h.disks,
		Nets: append([]Net{}, h.nets...), Info: h.info}
	if m.Disks == nil {
		m.Disks = []Disk{}
	}
	return m
}

func (p *Poller) All(n int) map[int64]HostMetrics {
	p.mu.Lock()
	ids := make([]int64, 0, len(p.hosts))
	for id := range p.hosts {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	out := make(map[int64]HostMetrics, len(ids))
	for _, id := range ids {
		out[id] = p.Get(id, n)
	}
	return out
}
