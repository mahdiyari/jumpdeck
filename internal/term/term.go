// Package term runs server-side shell sessions that outlive the browser.
package term

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/sshpool"
)

const (
	scrollback  = 1 << 20
	detachedTTL = 30 * time.Minute
	chunkSize   = 32 << 10
	pingEvery   = 20 * time.Second
)

type Manager struct {
	pool *sshpool.Pool

	mu       sync.Mutex
	sessions map[string]*Session
}

type Session struct {
	ID      string
	HostID  int64
	Title   string
	Created time.Time

	ss      *ssh.Session
	stdin   io.Writer
	release func()
	done    chan struct{}
	exit    int

	mu         sync.Mutex
	ring       ring
	att        *attachment
	detachedAt time.Time
}

type Info struct {
	ID       string `json:"id"`
	HostID   int64  `json:"hostId"`
	Title    string `json:"title"`
	Created  int64  `json:"created"`
	Attached bool   `json:"attached"`
}

type attachment struct {
	ch     chan []byte
	gone   chan struct{}
	once   sync.Once
	kicked atomic.Bool
	paused atomic.Bool
	wake   chan struct{}
}

func (a *attachment) end() { a.once.Do(func() { close(a.gone) }) }

func NewManager(pool *sshpool.Pool) *Manager {
	m := &Manager{pool: pool, sessions: map[string]*Session{}}
	go m.janitor()
	return m
}

// Create starts a login shell with a PTY on the host.
func (m *Manager) Create(ctx context.Context, hostID int64, title string, cols, rows int, cwd string) (Info, error) {
	client, release, err := m.pool.Get(ctx, hostID)
	if err != nil {
		return Info{}, err
	}
	ss, err := client.NewSession()
	if err != nil {
		release()
		return Info{}, err
	}
	fail := func(err error) (Info, error) { ss.Close(); release(); return Info{}, err }
	if cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}
	if err := ss.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		return fail(err)
	}
	stdin, err := ss.StdinPipe()
	if err != nil {
		return fail(err)
	}
	stdout, err := ss.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	if err := ss.Shell(); err != nil {
		return fail(err)
	}
	if cwd != "" {
		io.WriteString(stdin, "cd -- "+shellQuote(cwd)+" && clear\n")
	}
	s := &Session{ID: newID(), HostID: hostID, Title: title, Created: time.Now(), ss: ss, stdin: stdin,
		release: release, done: make(chan struct{}), detachedAt: time.Now()}
	m.mu.Lock()
	m.sessions[s.ID] = s
	m.mu.Unlock()
	go m.pump(s, stdout)
	return s.info(), nil
}

// pump copies shell output into the scrollback ring and the attached socket.
// Blocking on a slow socket stops reading the SSH channel, so the remote side
// is throttled by SSH flow control instead of buffering here.
func (m *Manager) pump(s *Session, stdout io.Reader) {
	buf := make([]byte, chunkSize)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			s.mu.Lock()
			s.ring.write(chunk)
			a := s.att
			s.mu.Unlock()
			if a != nil {
				select {
				case a.ch <- chunk:
				case <-a.gone:
				}
			}
		}
		if err != nil {
			break
		}
	}
	err := s.ss.Wait()
	var ee *ssh.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		s.exit = ee.ExitStatus()
	default:
		s.exit = -1
	}
	s.ss.Close()
	s.release()
	m.mu.Lock()
	delete(m.sessions, s.ID)
	m.mu.Unlock()
	close(s.done)
}

func (s *Session) info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Info{ID: s.ID, HostID: s.HostID, Title: s.Title, Created: s.Created.Unix(), Attached: s.att != nil}
}

func (m *Manager) List() []Info {
	m.mu.Lock()
	out := make([]Info, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.info())
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Created < out[j].Created })
	return out
}

func (m *Manager) get(id string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

// Close kills a session; false if it does not exist.
func (m *Manager) Close(id string) bool {
	s := m.get(id)
	if s == nil {
		return false
	}
	s.ss.Close()
	return true
}

func (m *Manager) CloseHost(hostID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.HostID == hostID {
			s.ss.Close()
		}
	}
}

func (m *Manager) janitor() {
	for range time.Tick(time.Minute) {
		m.mu.Lock()
		for _, s := range m.sessions {
			s.mu.Lock()
			if s.att == nil && time.Since(s.detachedAt) > detachedTTL {
				s.ss.Close()
			}
			s.mu.Unlock()
		}
		m.mu.Unlock()
	}
}

func (s *Session) attach() (*attachment, []byte) {
	a := &attachment{ch: make(chan []byte, 16), gone: make(chan struct{}), wake: make(chan struct{}, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.att; old != nil {
		old.kicked.Store(true)
		old.end()
	}
	s.att = a
	return a, s.ring.bytes()
}

func (s *Session) detach(a *attachment) {
	s.mu.Lock()
	if s.att == a {
		s.att = nil
		s.detachedAt = time.Now()
	}
	s.mu.Unlock()
	a.end()
}

type control struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// ServeWS bridges a browser WebSocket to the session. Origin must match Host (websocket default).
func (m *Manager) ServeWS(w http.ResponseWriter, r *http.Request, id string) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	s := m.get(id)
	if s == nil {
		c.Close(4404, "session not found")
		return
	}
	c.SetReadLimit(8 << 20)
	a, replay := s.attach()
	defer s.detach(a)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := s.stdin.Write(data); err != nil {
					return
				}
				continue
			}
			var msg control
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "resize":
				if msg.Cols > 0 && msg.Rows > 0 {
					s.ss.WindowChange(msg.Rows, msg.Cols)
				}
			case "pause":
				a.paused.Store(true)
			case "resume":
				a.paused.Store(false)
				select {
				case a.wake <- struct{}{}:
				default:
				}
			case "ping":
				c.Write(ctx, websocket.MessageText, []byte(`{"type":"pong"}`))
			}
		}
	}()
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, pcancel := context.WithTimeout(ctx, pingEvery)
				err := c.Ping(pctx)
				pcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	for len(replay) > 0 {
		n := min(len(replay), 64<<10)
		if c.Write(ctx, websocket.MessageBinary, replay[:n]) != nil {
			return
		}
		replay = replay[n:]
	}
	for {
		if a.paused.Load() {
			select {
			case <-a.wake:
			case <-s.done:
				a.paused.Store(false)
			case <-a.gone:
			case <-ctx.Done():
				return
			}
		}
		select {
		case b := <-a.ch:
			if c.Write(ctx, websocket.MessageBinary, b) != nil {
				return
			}
		case <-a.gone:
			if a.kicked.Load() {
				c.Close(4000, "attached elsewhere")
			}
			return
		case <-s.done:
			for len(a.ch) > 0 {
				c.Write(ctx, websocket.MessageBinary, <-a.ch)
			}
			msg, _ := json.Marshal(map[string]any{"type": "exit", "code": s.exit})
			c.Write(ctx, websocket.MessageText, msg)
			c.Close(websocket.StatusNormalClosure, "exited")
			return
		case <-ctx.Done():
			return
		}
	}
}

// ring is a fixed-size scrollback buffer that grows lazily up to scrollback bytes.
type ring struct {
	buf []byte
	pos int // next write position once full
}

func (r *ring) write(p []byte) {
	if len(p) >= scrollback {
		r.buf = append(r.buf[:0], p[len(p)-scrollback:]...)
		r.pos = 0
		return
	}
	if room := scrollback - len(r.buf); room > 0 {
		n := min(room, len(p))
		r.buf = append(r.buf, p[:n]...)
		p = p[n:]
	}
	for len(p) > 0 {
		n := copy(r.buf[r.pos:], p)
		p = p[n:]
		r.pos = (r.pos + n) % scrollback
	}
}

func (r *ring) bytes() []byte {
	out := make([]byte, 0, len(r.buf))
	return append(append(out, r.buf[r.pos:]...), r.buf[:r.pos]...)
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
