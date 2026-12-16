// Package term runs server-side shell sessions that outlive the browser.
//
// A session is one of three kinds, chosen per host (store.Host.Persist):
//   - agent: jumpdeck-agent on the host owns the shell (cmd/jumpdeck-agent). Survives Jumpdeck restarts and SSH
//     drops; output passes through untouched and the exit status is reported.
//   - tmux: Jumpdeck's own tmux server on the host. Survives the same, but tmux filters the output.
//   - plain: one SSH channel kept here, with a scrollback ring replayed on reattach.
//
// Agent and tmux sessions attach through a fresh SSH channel each time.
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

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/termio"
)

// Session kinds.
const (
	kindPlain = "plain"
	kindTmux  = "tmux"
	kindAgent = "agent"
)

const (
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
	ID      string
	HostID  int64
	Title   string
	Created time.Time
	Kind    string

	// Plain sessions only.
	ss      *ssh.Session
	stdin   io.Writer
	release func()
	done    chan struct{}
	exit    int

	mu sync.Mutex
	// Run by the first attach to create the session. tmux: the whole command; agent: `new`'s CWD and COMMAND.
	launch     string
	ring       termio.Ring
	modes      termio.Modes
	att        *attachment
	detachedAt time.Time
}

type Info struct {
	ID       string `json:"id"`
	HostID   int64  `json:"hostId"`
	Title    string `json:"title"`
	Created  int64  `json:"created"`
	Attached bool   `json:"attached"`
	Kind     string `json:"kind"`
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

// live is an attachment's terminal: input, resizing, and done, closed once its output has ended.
type live struct {
	ss     *ssh.Session // the attach channel; nil for plain sessions, whose channel is the session itself
	in     io.Writer
	resize func(cols, rows int)
	done   <-chan struct{}
	exit   int // agent: the shell's exit status, if exited; read after done
	exited bool
}

// NewManager loads the agent and tmux sessions saved by earlier runs.
func NewManager(pool *sshpool.Pool, st *store.Store) (*Manager, error) {
	rows, err := st.TermSessions()
	if err != nil {
		return nil, err
	}
	m := &Manager{pool: pool, st: st, sessions: map[string]*Session{}}
	for _, t := range rows {
		m.sessions[t.ID] = &Session{ID: t.ID, HostID: t.HostID, Title: t.Title, Created: time.Unix(t.Created, 0), Kind: t.Kind}
	}
	go m.janitor()
	return m, nil
}

// Create starts a login shell on the host. persist (store.Host.Persist) picks the kind: "agent" falls back to
// tmux, and both fall back to a plain shell when the host can't run them; "off" is always plain.
func (m *Manager) Create(ctx context.Context, hostID int64, title, persist string, cols, rows int, cwd string) (Info, error) {
	client, release, err := m.pool.Get(ctx, hostID)
	if err != nil {
		return Info{}, err
	}
	progress.Step(ctx, "Checking the host")
	r, perr := m.prepare(ctx, client, hostID, persist == kindAgent)
	if perr != nil {
		slog.Warn("shell integration unavailable", "host", hostID, "err", perr)
	}
	s := &Session{ID: newID(), HostID: hostID, Title: title, Created: time.Now(), detachedAt: time.Now(), Kind: kindPlain}
	switch {
	case perr != nil || persist == "off":
	case r.agent:
		s.Kind = kindAgent
	case r.tmux:
		s.Kind = kindTmux
	}
	progress.Step(ctx, "Starting the shell (%s)", map[string]string{kindPlain: "plain", kindTmux: "kept alive by tmux", kindAgent: "kept alive by the Jumpdeck agent"}[s.Kind])

	if s.Kind != kindPlain {
		m.prune(client, hostID)
		release()
		if s.Kind == kindAgent {
			s.launch = shellQuote(cwd) + " " + shellQuote(r.launch)
		} else {
			// Re-source first: the config may have changed while the server kept running.
			s.launch = tmuxCmd + ` source-file "$HOME/.jumpdeck/tmux.conf" 2>/dev/null; ` +
				tmuxCmd + " new-session -A -s " + tmuxName(s.ID)
			if cwd != "" {
				s.launch += " -c " + shellQuote(cwd)
			}
			// No TMUX in the shell: Jumpdeck's tmux is invisible, so `tmux` and tmux-aware tools act as over plain SSH.
			// JUMPDECK_TMUX tells the shell integration to use tmux passthrough instead.
			s.launch += " " + shellQuote("env -u TMUX -u TMUX_PANE JUMPDECK_TMUX=1 "+r.launch)
		}
		if err := m.st.AddTermSession(store.TermSession{ID: s.ID, HostID: hostID, Title: title, Created: s.Created.Unix(), Kind: s.Kind}); err != nil {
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
			s.ring.Write(chunk)
			s.modes.Feed(chunk)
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
	return Info{ID: s.ID, HostID: s.HostID, Title: s.Title, Created: s.Created.Unix(), Attached: s.att != nil, Kind: s.Kind}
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

// forget drops an agent or tmux session that is gone or being killed.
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
	if s.Kind == kindPlain {
		s.ss.Close()
		return true
	}
	m.forget(s)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
		defer cancel()
		m.kill(ctx, s.HostID, s)
	}()
	return true
}

// CloseHost kills the host's sessions. Call it before deleting the host: killing needs the connection.
func (m *Manager) CloseHost(hostID int64) {
	var remote []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.HostID != hostID {
			continue
		}
		if s.Kind == kindPlain {
			s.ss.Close()
		} else {
			remote = append(remote, s)
			delete(m.sessions, s.ID)
		}
	}
	m.mu.Unlock()
	if len(remote) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
		defer cancel()
		m.kill(ctx, hostID, remote...) // rows go with the host (ON DELETE CASCADE)
	}
}

func (m *Manager) janitor() {
	for range time.Tick(time.Minute) {
		m.mu.Lock()
		for _, s := range m.sessions {
			s.mu.Lock()
			if s.Kind == kindPlain && s.att == nil && time.Since(s.detachedAt) > detachedTTL {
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
	if s.Kind != kindPlain {
		return a, nil, false
	}
	return a, append(s.ring.Bytes(), s.modes.Restore()...), s.modes.Alt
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
// It also returns the history snapshot.
func (m *Manager) attachTmux(ctx context.Context, s *Session, a *attachment, cols, rows int) (*live, []byte, *closeErr) {
	client, release, err := m.pool.Get(ctx, s.HostID)
	if err != nil {
		return nil, nil, unreachable(err)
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
			return nil, nil, &closeErr{closeNotFound, "session ended"}
		}
		if err != nil {
			return nil, nil, unreachable(err)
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
		return nil, nil, unreachable(err)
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
		return nil, nil, unreachable(err)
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
	resize := func(cols, rows int) { ss.WindowChange(rows, cols) }
	return &live{ss: ss, in: stdin, resize: resize, done: done}, snapshot, nil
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

	var l *live
	var ce *closeErr
	switch s.Kind {
	case kindPlain:
		l = &live{in: s.stdin, resize: func(cols, rows int) { s.ss.WindowChange(rows, cols) }, done: s.done}
		l.resize(cols, rows)
	case kindTmux:
		l, replay, ce = m.attachTmux(ctx, s, a, cols, rows)
	case kindAgent:
		l, replay, alt, ce = m.attachAgent(ctx, s, a, cols, rows)
	}
	if ce != nil {
		c.Close(ce.code, ce.reason)
		return
	}
	if l.ss != nil {
		defer l.ss.Close() // the client detaches; the session lives on
	}

	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := l.in.Write(data); err != nil {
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
					l.resize(msg.Cols, msg.Rows)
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
			l.resize(cols, rows-1)
			time.Sleep(50 * time.Millisecond)
			l.resize(cols, rows)
		}()
	}

	for {
		if a.paused.Load() {
			select {
			case <-a.wake:
			case <-l.done:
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
		case <-l.done:
			for len(a.ch) > 0 {
				c.Write(ctx, websocket.MessageBinary, <-a.ch)
			}
			code := s.exit
			if s.Kind != kindPlain {
				if a.kicked.Load() {
					c.Close(closeKicked, "attached elsewhere")
					return
				}
				gone, err := l.exited, error(nil)
				if s.Kind == kindTmux {
					gone, err = m.tmuxGone(ctx, s)
				}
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
				code = l.exit // tmux does not report the shell's exit status: 0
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

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
