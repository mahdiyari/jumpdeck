// Package tunnel supervises SSH port forwards (L, R, D/SOCKS5).
package tunnel

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
)

const maxBackoff = 60 * time.Second

type Supervisor struct {
	pool *sshpool.Pool
	st   *store.Store

	mu      sync.Mutex
	running map[int64]*runner
}

type runner struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	status string
	reason string
}

func (r *runner) set(status, reason string) {
	r.mu.Lock()
	r.status, r.reason = status, reason
	r.mu.Unlock()
}

func New(pool *sshpool.Pool, st *store.Store) *Supervisor {
	return &Supervisor{pool: pool, st: st, running: map[int64]*runner{}}
}

// Status is up | retrying | stopped, plus the last error when retrying.
func (s *Supervisor) Status(id int64) (string, string) {
	s.mu.Lock()
	r := s.running[id]
	s.mu.Unlock()
	if r == nil {
		return "stopped", ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status, r.reason
}

func (s *Supervisor) Start(id int64) error {
	return s.start(id, true)
}

func (s *Supervisor) start(id int64, manual bool) error {
	t, err := s.st.Tunnel(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[id] != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{cancel: cancel, done: make(chan struct{}), status: "retrying", reason: "starting"}
	s.running[id] = r
	go s.run(ctx, t, r, manual)
	return nil
}

// Stop cancels the tunnel and waits until its listener is closed.
func (s *Supervisor) Stop(id int64) {
	s.mu.Lock()
	r := s.running[id]
	delete(s.running, id)
	s.mu.Unlock()
	if r != nil {
		r.cancel()
		<-r.done
	}
}

func (s *Supervisor) StartAutostart() {
	ts, err := s.st.Tunnels()
	if err != nil {
		slog.Error("autostart tunnels", "err", err)
		return
	}
	for _, t := range ts {
		if t.Autostart {
			s.start(t.ID, false)
		}
	}
}

func (s *Supervisor) run(ctx context.Context, t store.Tunnel, r *runner, manual bool) {
	defer close(r.done)
	retry := sshpool.Background(ctx)
	if !manual {
		ctx = retry
	}
	backoff := time.Second
	for {
		wasUp, err := s.once(ctx, t, r)
		ctx = retry
		if ctx.Err() != nil {
			return
		}
		if wasUp {
			backoff = time.Second
		} else if sshpool.NetworkFailure(err) {
			backoff = min(backoff, 10*time.Second)
		}
		slog.Warn("tunnel down", "id", t.ID, "err", err, "retry", backoff)
		r.set("retrying", err.Error())
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s *Supervisor) once(ctx context.Context, t store.Tunnel, r *runner) (bool, error) {
	client, lost, release, err := s.pool.Tunnel(ctx, t.HostID)
	if err != nil {
		return false, err
	}
	defer release()
	bind := net.JoinHostPort(t.BindAddr, strconv.Itoa(t.BindPort))
	dest := net.JoinHostPort(t.DestHost, strconv.Itoa(t.DestPort))
	var ln net.Listener
	if t.Kind == "R" {
		ln, err = client.Listen("tcp", bind)
	} else {
		ln, err = net.Listen("tcp", bind)
	}
	if err != nil {
		return false, err
	}
	closed := make(chan struct{})
	defer func() {
		ln.Close()
		close(closed)
	}()
	ctx, cancel := context.WithCancel(ctx) // ends the open connections with the tunnel
	defer cancel()
	r.set("up", "")
	slog.Info("tunnel up", "id", t.ID, "kind", t.Kind, "bind", bind)
	failed := make(chan error, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if t.Kind != "R" {
					failed <- err
					return
				}
				// One broken connection or a closed listener, both say EOF. Go on until ln.Close is done: while a
				// connection waits here, x/crypto holds a lock that ln.Close and the whole SSH connection need.
				select {
				case <-closed:
					return
				case <-time.After(10 * time.Millisecond):
				}
				continue
			}
			switch t.Kind {
			case "L":
				go forward(ctx, c, func() (net.Conn, error) { return client.Dial("tcp", dest) })
			case "R":
				go forward(ctx, c, func() (net.Conn, error) { return net.DialTimeout("tcp", dest, 10*time.Second) })
			case "D":
				go socks5(ctx, c, client.Dial)
			}
		}
	}()
	select {
	case <-ctx.Done():
		return true, ctx.Err()
	case err := <-failed:
		return true, err
	case <-lost:
	}
	return true, fmt.Errorf("ssh connection lost: %w", client.Wait())
}

func forward(ctx context.Context, c net.Conn, dial func() (net.Conn, error)) {
	rc, err := dial()
	if err != nil {
		c.Close()
		return
	}
	pipe(ctx, c, rc)
}

// pipe copies both ways until both are done. One side's EOF is passed on as a half-close: a client that shuts down
// writing still gets its reply. An error ends both, and so does the end of ctx.
func pipe(ctx context.Context, a, b net.Conn) {
	defer context.AfterFunc(ctx, func() { a.Close(); b.Close() })()
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); err != nil || !ok || cw.CloseWrite() != nil {
			a.Close()
			b.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
	a.Close()
	b.Close()
}

// socks5 serves one SOCKS5 CONNECT request (no auth) by dialing through SSH.
func socks5(ctx context.Context, c net.Conn, dial func(network, addr string) (net.Conn, error)) {
	reply := func(code byte) { c.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0}) }
	c.SetDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 256)
	if _, err := io.ReadFull(c, buf[:2]); err != nil || buf[0] != 5 {
		c.Close()
		return
	}
	if _, err := io.ReadFull(c, buf[:buf[1]]); err != nil {
		c.Close()
		return
	}
	c.Write([]byte{5, 0})
	if _, err := io.ReadFull(c, buf[:4]); err != nil {
		c.Close()
		return
	}
	if buf[1] != 1 { // only CONNECT
		reply(7)
		c.Close()
		return
	}
	var host string
	switch buf[3] {
	case 1, 4:
		n := 4
		if buf[3] == 4 {
			n = 16
		}
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			c.Close()
			return
		}
		host = net.IP(buf[:n]).String()
	case 3:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			c.Close()
			return
		}
		n := int(buf[0])
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			c.Close()
			return
		}
		host = string(buf[:n])
	default:
		reply(8)
		c.Close()
		return
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		c.Close()
		return
	}
	port := binary.BigEndian.Uint16(buf[:2])
	rc, err := dial("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
	if err != nil {
		reply(5)
		c.Close()
		return
	}
	reply(0)
	c.SetDeadline(time.Time{})
	pipe(ctx, c, rc)
}
