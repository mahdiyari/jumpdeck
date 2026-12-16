// Package metrics polls /proc over SSH and keeps an in-memory ring per host.
package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/vault"
)

const (
	pollEvery  = 10 * time.Second
	reachEvery = 30 * time.Second
	ringLen    = 360 // 1 h
)

type Sample struct {
	T        int64   `json:"t"`
	CPU      float64 `json:"cpu"`
	MemUsed  uint64  `json:"memUsed"`
	MemTotal uint64  `json:"memTotal"`
	Load1    float64 `json:"load1"`
	RX       float64 `json:"rx"`
	TX       float64 `json:"tx"`
}

type HostMetrics struct {
	Status  string   `json:"status"` // ok | unsupported | error | off | pending
	Error   string   `json:"error,omitempty"`
	Samples []Sample `json:"samples"`
	Disks   []Disk   `json:"disks"`
}

type hostState struct {
	status, err string
	reach       string
	ring        []Sample
	disks       []Disk
	prev        raw
	prevT       time.Time
	polling     bool
}

type Poller struct {
	pool *sshpool.Pool
	st   *store.Store
	v    *vault.Vault

	mu    sync.Mutex
	hosts map[int64]*hostState
}

func New(pool *sshpool.Pool, st *store.Store, v *vault.Vault) *Poller {
	return &Poller{pool: pool, st: st, v: v, hosts: map[int64]*hostState{}}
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
	defer poll.Stop()
	defer reach.Stop()
	p.tick(ctx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			p.tick(ctx, false)
		case <-reach.C:
			p.tick(ctx, true)
		}
	}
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
			s.status, s.err, s.ring, s.disks = "off", "", nil, nil
		case !p.v.Unlocked():
			s.status = "pending"
		case !reach && !s.polling:
			s.polling = true
			go p.poll(ctx, h.ID)
		}
		p.mu.Unlock()
		if reach && p.pool.State(h.ID) != "connected" {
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
	ctx, cancel := context.WithTimeout(ctx, pollEvery-time.Second)
	defer cancel()
	out, err := p.exec(ctx, id)
	now := time.Now()
	var r raw
	if err == nil {
		r, err = parse(out)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.state(id)
	s.polling = false
	switch {
	case errors.Is(err, ErrUnsupported):
		s.status, s.err, s.reach = "unsupported", "", "up"
		return
	case err != nil:
		s.status, s.err = "error", err.Error()
		var ne net.Error
		if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
			s.reach = "down"
		}
		return
	}
	s.status, s.err, s.reach, s.disks = "ok", "", "up", r.disks
	if !s.prevT.IsZero() && r.cpuTotal >= s.prev.cpuTotal {
		dt := now.Sub(s.prevT).Seconds()
		smp := Sample{T: now.UnixMilli(), MemTotal: r.memTotal, MemUsed: r.memTotal - min(r.memAvail, r.memTotal),
			Load1: r.load1}
		if d := r.cpuTotal - s.prev.cpuTotal; d > 0 {
			smp.CPU = 100 * (1 - float64(r.cpuIdle-s.prev.cpuIdle)/float64(d))
		}
		if r.rx >= s.prev.rx && r.tx >= s.prev.tx && dt > 0 {
			smp.RX, smp.TX = float64(r.rx-s.prev.rx)/dt, float64(r.tx-s.prev.tx)/dt
		}
		if len(s.ring) == ringLen {
			s.ring = append(s.ring[:0], s.ring[1:]...)
		}
		s.ring = append(s.ring, smp)
	}
	s.prev, s.prevT = r, now
}

func (p *Poller) exec(ctx context.Context, id int64) (string, error) {
	client, release, err := p.pool.Get(ctx, id)
	if err != nil {
		return "", err
	}
	defer release()
	ss, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer ss.Close()
	go func() { <-ctx.Done(); ss.Close() }()
	out, _ := ss.Output(Command) // non-zero exit is expected when /proc is missing
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return string(out), nil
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
	m := HostMetrics{Status: h.status, Error: h.err, Samples: append([]Sample{}, ring...), Disks: h.disks}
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
