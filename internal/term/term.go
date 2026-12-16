// Package term runs server-side shell sessions that outlive the browser.
//
// On hosts with tmux, sessions live in Jumpdeck's own tmux server and survive Jumpdeck restarts and SSH
// drops; every attach is a fresh SSH channel running a tmux client. Elsewhere a session is one SSH
// channel kept here, with a scrollback ring replayed on reattach.
package term

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
)

const (
	scrollback  = 1 << 20
	detachedTTL = 30 * time.Minute
	chunkSize   = 32 << 10
	pingEvery   = 20 * time.Second
	killTimeout = 5 * time.Second
)

// Close codes of the session WebSocket.
const (
	closeNotFound    = 4404
	closeKicked      = 4000
	closeUnreachable = 4502
)

type Manager struct {
	pool *sshpool.Pool
	st   *store.Store

	mu       sync.Mutex
	sessions map[string]*Session
}

type Session struct {
	ID         string
	HostID     int64
	Title      string
	Created    time.Time
	Persistent bool // tmux-backed

	// Plain sessions only.
	ss      *ssh.Session
	stdin   io.Writer
	release func()
	done    chan struct{}
	exit    int

	mu         sync.Mutex
	launch     string // tmux: command creating the session, run by the first attach
	ring       ring
	modes      modeScanner
	att        *attachment
	detachedAt time.Time
}

type Info struct {
	ID         string `json:"id"`
	HostID     int64  `json:"hostId"`
	Title      string `json:"title"`
	Created    int64  `json:"created"`
	Attached   bool   `json:"attached"`
	Persistent bool   `json:"persistent"`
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

// NewManager loads the tmux-backed sessions saved by earlier runs.
func NewManager(pool *sshpool.Pool, st *store.Store) (*Manager, error) {
	rows, err := st.TermSessions()
	if err != nil {
		return nil, err
	}
	m := &Manager{pool: pool, st: st, sessions: map[string]*Session{}}
	for _, t := range rows {
		m.sessions[t.ID] = &Session{ID: t.ID, HostID: t.HostID, Title: t.Title, Created: time.Unix(t.Created, 0), Persistent: true}
	}
	go m.janitor()
	return m, nil
}

// Create starts a login shell on the host: inside tmux when the host has it, else on a plain PTY channel.
func (m *Manager) Create(ctx context.Context, hostID int64, title string, cols, rows int, cwd string) (Info, error) {
	client, release, err := m.pool.Get(ctx, hostID)
	if err != nil {
		return Info{}, err
	}
	r, perr := m.prepare(ctx, client, hostID)
	if perr != nil {
		slog.Warn("shell integration unavailable", "host", hostID, "err", perr)
	}
	s := &Session{ID: newID(), HostID: hostID, Title: title, Created: time.Now(), detachedAt: time.Now()}

	if perr == nil && r.tmux {
		m.prune(client, hostID)
		release()
		s.Persistent = true
		// Re-source first: the config may have changed while the server kept running.
		s.launch = tmuxCmd + ` source-file "$HOME/.jumpdeck/tmux.conf" 2>/dev/null; ` +
			tmuxCmd + " new-session -A -s " + tmuxName(s.ID)
		if cwd != "" {
			s.launch += " -c " + shellQuote(cwd)
		}
		// No TMUX in the shell: Jumpdeck's tmux is invisible, so `tmux` and tmux-aware tools act as over plain SSH.
		// JUMPDECK_TMUX tells the shell integration to use tmux passthrough instead.
		s.launch += " " + shellQuote("env -u TMUX -u TMUX_PANE JUMPDECK_TMUX=1 "+r.launch)
		if err := m.st.AddTermSession(store.TermSession{ID: s.ID, HostID: hostID, Title: title, Created: s.Created.Unix()}); err != nil {
			return Info{}, err
		}
		m.mu.Lock()
		m.sessions[s.ID] = s
		m.mu.Unlock()
		return s.info(), nil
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
	if perr != nil {
		err = ss.Shell()
	} else {
		cmd := "exec " + r.launch
		if cwd != "" {
			cmd = "cd -- " + shellQuote(cwd) + " 2>/dev/null; " + cmd
		}
		err = ss.Start(cmd)
	}
	if err != nil {
		return fail(err)
	}
	s.ss, s.stdin, s.release, s.done = ss, stdin, release, make(chan struct{})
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
			s.modes.feed(chunk)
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
	return Info{ID: s.ID, HostID: s.HostID, Title: s.Title, Created: s.Created.Unix(), Attached: s.att != nil, Persistent: s.Persistent}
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

// forget drops a tmux-backed session whose tmux session is gone or being killed.
func (m *Manager) forget(s *Session) {
	m.mu.Lock()
	if m.sessions[s.ID] == s {
		delete(m.sessions, s.ID)
	}
	m.mu.Unlock()
	if err := m.st.DeleteTermSession(s.ID); err != nil {
		slog.Error("delete term session", "id", s.ID, "err", err)
	}
}

// Close kills a session; false if it does not exist.
func (m *Manager) Close(id string) bool {
	s := m.get(id)
	if s == nil {
		return false
	}
	if !s.Persistent {
		s.ss.Close()
		return true
	}
	m.forget(s)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
		defer cancel()
		m.kill(ctx, s.HostID, s.ID)
	}()
	return true
}

// CloseHost kills the host's sessions. Call it before deleting the host: tmux needs the connection.
func (m *Manager) CloseHost(hostID int64) {
	var ids []string
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.HostID != hostID {
			continue
		}
		if s.Persistent {
			ids = append(ids, s.ID)
			delete(m.sessions, s.ID)
		} else {
			s.ss.Close()
		}
	}
	m.mu.Unlock()
	if len(ids) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
		defer cancel()
		m.kill(ctx, hostID, ids...) // rows go with the host (ON DELETE CASCADE)
	}
}

func (m *Manager) janitor() {
	for range time.Tick(time.Minute) {
		m.mu.Lock()
		for _, s := range m.sessions {
			s.mu.Lock()
			if !s.Persistent && s.att == nil && time.Since(s.detachedAt) > detachedTTL {
				s.ss.Close()
			}
			s.mu.Unlock()
		}
		m.mu.Unlock()
	}
}

// attach makes a the session's only attachment. Plain sessions also return their replay and whether
// the alternate screen is active.
func (s *Session) attach() (a *attachment, replay []byte, alt bool) {
	a = &attachment{ch: make(chan []byte, 16), gone: make(chan struct{}), wake: make(chan struct{}, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.att; old != nil {
		old.kicked.Store(true)
		old.end()
	}
	s.att = a
	if s.Persistent {
		return a, nil, false
	}
	return a, append(s.ring.bytes(), s.modes.restore()...), s.modes.alt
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
	Type string          `json:"type"`
	Cols int             `json:"cols"`
	Rows int             `json:"rows"`
	T    json.RawMessage `json:"t"`
}

// closeErr is a WebSocket close the attach could not get past.
type closeErr struct {
	code   websocket.StatusCode
	reason string
}

func (e *closeErr) Error() string { return e.reason }

func unreachable(err error) *closeErr {
	reason := err.Error()
	if len(reason) > 120 { // close reasons are limited to 123 bytes
		reason = strings.ToValidUTF8(reason[:120], "")
	}
	return &closeErr{closeUnreachable, reason}
}

// attachTmux opens a tmux client channel for the attachment and pipes its output into a.ch.
// It returns the channel, its stdin, a channel closed when its output ends, and the history snapshot.
func (m *Manager) attachTmux(ctx context.Context, s *Session, a *attachment, cols, rows int) (*ssh.Session, io.Writer, chan struct{}, []byte, *closeErr) {
	client, release, err := m.pool.Get(ctx, s.HostID)
	if err != nil {
		return nil, nil, nil, nil, unreachable(err)
	}
	defer release()
	s.mu.Lock()
	cmd := s.launch
	s.mu.Unlock()
	var snapshot []byte
	if cmd == "" {
		cmd = tmuxCmd + " attach-session -d -t " + tmuxName(s.ID)
		out, err := output(client, tmuxCmd+" capture-pane -p -e -J -S -3000 -E -1 -t "+tmuxName(s.ID))
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			m.forget(s)
			return nil, nil, nil, nil, &closeErr{closeNotFound, "session ended"}
		}
		if err != nil {
			return nil, nil, nil, nil, unreachable(err)
		}
		if len(out) > 0 {
			// xterm wants CRLF; the trailing newlines push all of it into scrollback before tmux redraws the screen.
			snapshot = bytes.ReplaceAll(out, []byte("\n"), []byte("\r\n"))
			snapshot = append(snapshot, "\x1b[0m"...)
			snapshot = append(snapshot, bytes.Repeat([]byte("\r\n"), rows-1)...)
		}
	}

	ss, err := client.NewSession()
	if err != nil {
		return nil, nil, nil, nil, unreachable(err)
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}
	stdin, err := ss.StdinPipe()
	var stdout io.Reader
	if err == nil {
		stdout, err = ss.StdoutPipe()
	}
	if err == nil {
		err = ss.RequestPty("xterm-256color", rows, cols, modes)
	}
	if err == nil {
		err = ss.Start(cmd)
	}
	if err != nil {
		ss.Close()
		return nil, nil, nil, nil, unreachable(err)
	}
	s.mu.Lock()
	if s.launch == cmd {
		s.launch = ""
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, chunkSize)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				select {
				case a.ch <- append([]byte(nil), buf[:n]...):
				case <-a.gone:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return ss, stdin, done, snapshot, nil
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
		c.Close(closeNotFound, "session not found")
		return
	}
	c.SetReadLimit(8 << 20)
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	if cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	a, replay, alt := s.attach()
	defer s.detach(a)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	ss, stdin, done := s.ss, s.stdin, s.done
	if s.Persistent {
		var ce *closeErr
		ss, stdin, done, replay, ce = m.attachTmux(ctx, s, a, cols, rows)
		if ce != nil {
			c.Close(ce.code, ce.reason)
			return
		}
		defer ss.Close() // the tmux client detaches; the session lives on
	} else {
		ss.WindowChange(rows, cols)
	}

	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := stdin.Write(data); err != nil {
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
					ss.WindowChange(msg.Rows, msg.Cols)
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
				pong, _ := json.Marshal(map[string]any{"type": "pong", "t": msg.T})
				c.Write(ctx, websocket.MessageText, pong)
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
	if c.Write(ctx, websocket.MessageText, []byte(`{"type":"replayed"}`)) != nil {
		return
	}
	if alt {
		// A full-screen app redraws on a size change; the replay alone may have lost its screen.
		go func() {
			ss.WindowChange(rows-1, cols)
			time.Sleep(50 * time.Millisecond)
			ss.WindowChange(rows, cols)
		}()
	}

	for {
		if a.paused.Load() {
			select {
			case <-a.wake:
			case <-done:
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
				c.Close(closeKicked, "attached elsewhere")
			}
			return
		case <-done:
			for len(a.ch) > 0 {
				c.Write(ctx, websocket.MessageBinary, <-a.ch)
			}
			code := s.exit
			if s.Persistent {
				if a.kicked.Load() {
					c.Close(closeKicked, "attached elsewhere")
					return
				}
				gone, err := m.tmuxGone(ctx, s)
				if !gone {
					if err == nil {
						err = errors.New("terminal detached")
					} else {
						err = fmt.Errorf("connection to host lost: %w", err)
					}
					ce := unreachable(err)
					c.Close(ce.code, ce.reason)
					return
				}
				m.forget(s)
				code = 0 // tmux does not report the shell's exit status
			}
			msg, _ := json.Marshal(map[string]any{"type": "exit", "code": code})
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
	buf     []byte
	pos     int  // next write position once full
	wrapped bool // old output was overwritten
}

func (r *ring) write(p []byte) {
	if len(p) >= scrollback {
		r.buf = append(r.buf[:0], p[len(p)-scrollback:]...)
		r.pos, r.wrapped = 0, true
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
		r.wrapped = true
	}
}

// bytes returns the contents; once wrapped, from the first full line so replay never starts mid-sequence.
func (r *ring) bytes() []byte {
	out := make([]byte, 0, len(r.buf))
	out = append(append(out, r.buf[r.pos:]...), r.buf[:r.pos]...)
	if r.wrapped {
		out = out[bytes.IndexByte(out, '\n')+1:] // no newline at all: replay nothing
	}
	return out
}

// decModes are the DEC private modes restored on replay, with their power-on values.
var decModes = [...]struct {
	n   int
	def bool
}{{1, false}, {25, true}, {1000, false}, {1002, false}, {1003, false}, {1004, false}, {1006, false}, {2004, false}}

// modeScanner follows DEC private mode changes (CSI ? Pm h/l) in shell output. Its state survives
// chunk boundaries. The alternate screen (47, 1047, 1049) is one state, as in xterm.
type modeScanner struct {
	state  byte // 0 ground, 1 ESC, 2 CSI start, 3 private CSI params, 4 other CSI
	params [8]int
	n      int // index of the current param
	flip   [len(decModes)]bool
	alt    bool
}

func (m *modeScanner) feed(p []byte) {
	for _, b := range p {
		switch m.state {
		case 0:
			if b == 0x1b {
				m.state = 1
			}
		case 1:
			switch b {
			case '[':
				m.state, m.n, m.params[0] = 2, 0, 0
			case 0x1b:
			default:
				m.state = 0
			}
		case 2:
			if b == '?' {
				m.state = 3
				continue
			}
			m.state = 4
			fallthrough
		case 4:
			if b == 0x1b {
				m.state = 1
			} else if b >= 0x40 && b <= 0x7e {
				m.state = 0
			}
		case 3:
			switch {
			case b >= '0' && b <= '9':
				if m.params[m.n] < 1e5 {
					m.params[m.n] = m.params[m.n]*10 + int(b-'0')
				}
			case b == ';':
				if m.n < len(m.params)-1 {
					m.n++
				}
				m.params[m.n] = 0
			case b == 'h' || b == 'l':
				m.apply(b == 'h')
				m.state = 0
			case b == 0x1b:
				m.state = 1
			case b >= 0x40 && b <= 0x7e:
				m.state = 0
			case b >= 0x20: // intermediate byte: some other private sequence
				m.state = 4
			}
		}
	}
}

func (m *modeScanner) apply(on bool) {
	for _, p := range m.params[:m.n+1] {
		if p == 47 || p == 1047 || p == 1049 {
			m.alt = on
			continue
		}
		for i, d := range decModes {
			if d.n == p {
				m.flip[i] = on != d.def
			}
		}
	}
}

// restore returns sequences putting a freshly reset xterm into the tracked modes. Resets go first:
// resetting any mouse mode turns mouse reporting off entirely.
func (m *modeScanner) restore() []byte {
	var resets, sets []byte
	for i, d := range decModes {
		if d.def != m.flip[i] {
			sets = fmt.Appendf(sets, "\x1b[?%dh", d.n)
		} else {
			resets = fmt.Appendf(resets, "\x1b[?%dl", d.n)
		}
	}
	if m.alt {
		sets = append(sets, "\x1b[?1049h"...)
	}
	return append(resets, sets...)
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
