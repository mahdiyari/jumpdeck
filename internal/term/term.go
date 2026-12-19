// Package term runs server-side shell sessions that outlive the browser.
//
// A session is one of three kinds, chosen per host (store.Host.Persist):
//   - agent: jumpdeck-agent on the host owns the shell (agent/, Rust). Survives Jumpdeck restarts and SSH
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
	"net/url"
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
	killTimeout = 30 * time.Second // ending sessions, dialing the host included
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
	Note    string // why it is not kept alive the way the host asks

	// Plain sessions only.
	ss      *ssh.Session
	stdin   io.Writer
	release func()
	done    chan struct{}
	exit    int

	connect sync.Mutex // serialize remote handshakes so a superseded attach cannot win the race
	mu      sync.Mutex
	// Run by the first attach to create the session. tmux: the whole command; agent: `new`'s CWD and COMMAND.
	launch     string
	ring       termio.Ring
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
	Note     string `json:"note,omitempty"`
}

type attachment struct {
	ch     chan []byte
	gone   chan struct{}
	once   sync.Once
	kicked atomic.Bool
	paused atomic.Bool
	wake   chan struct{}
	owner  string // the browser terminal that made it

	replay    []byte
	alt       bool
	truncated bool
	detached  bool  // shell exited before this attachment
	resumed   bool  // replay continues the client's output from its offset
	offset    int64 // just past the replay; -1 unknown (tmux, older agents)
}

func (a *attachment) end() { a.once.Do(func() { close(a.gone) }) }

// live is an attachment's terminal: input, resizing, and done, closed once its output has ended.
type live struct {
	ss     *ssh.Session // the attach channel; nil for plain sessions, whose channel is the session itself
	in     io.Writer
	resize func(cols, rows int)
	clear  func() // drop the history replays would show ('Clear scrollback' in the browser)
	done   <-chan struct{}
	exit   int // agent: the shell's exit status, if exited; read after done
	exited bool
	ack    func() // tell a new agent it can discard the delivered exit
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
	client, release, err := m.pool.Terminal(ctx, hostID)
	if err != nil {
		return Info{}, err
	}
	progress.Step(ctx, "Checking the host")
	r, perr := m.prepare(ctx, client, hostID, persist)
	if perr != nil {
		slog.Warn("shell integration unavailable", "host", hostID, "err", perr)
	}
	s := &Session{ID: newID(), HostID: hostID, Title: title, Created: time.Now(), detachedAt: time.Now(), Kind: kindPlain}
	switch {
	case perr != nil:
		s.Note = "shell setup failed: " + perr.Error()
	case persist == "off":
	case r.agent:
		s.Kind = kindAgent
	case r.tmux:
		s.Kind, s.Note = kindTmux, r.note
	default:
		s.Note = r.note
	}
	if s.Note != "" {
		progress.Step(ctx, "%s", s.Note)
	}
	progress.Step(ctx, "Starting the shell (%s)", map[string]string{kindPlain: "plain", kindTmux: "kept alive by tmux", kindAgent: "kept alive by the Jumpdeck agent"}[s.Kind])

	if s.Kind != kindPlain {
		release()
		if s.Kind == kindAgent {
			s.launch = ShellQuote(cwd) + " " + ShellQuote(r.launch)
		} else {
			// Re-source first: the config may have changed while the server kept running.
			launch := tmuxCmd + ` source-file "$HOME/.jumpdeck/tmux.conf" 2>/dev/null; ` +
				tmuxCmd + " new-session -A -s " + tmuxName(s.ID)
			if cwd != "" {
				launch += " -c " + ShellQuote(cwd)
			}
			// No TMUX in the shell: Jumpdeck's tmux is invisible, so `tmux` and tmux-aware tools act as over plain SSH.
			// JUMPDECK_TMUX tells the shell integration to use tmux passthrough instead.
			launch += " " + ShellQuote("env -u TMUX -u TMUX_PANE JUMPDECK_TMUX=1 COLORTERM=truecolor "+r.launch)
			s.launch = "sh -c " + ShellQuote(launch)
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
		cmd := "exec env COLORTERM=truecolor " + r.launch
		if cwd != "" {
			cmd = "cd -- " + ShellQuote(cwd) + " 2>/dev/null; " + cmd
		}
		err = ss.Start("sh -c " + ShellQuote(cmd)) // csh would read 2>/dev/null differently
	}
	if err != nil {
		return fail(err)
	}
	s.ss, s.stdin, s.release, s.done = ss, stdin, release, make(chan struct{})
	m.mu.Lock()
	m.sessions[s.ID] = s
	m.mu.Unlock()
	go s.pump(stdout)
	return s.info(), nil
}

// pump copies shell output into the scrollback ring and the attached socket.
// Blocking on a slow socket stops reading the SSH channel, so the remote side
// is throttled by SSH flow control instead of buffering here.
func (s *Session) pump(stdout io.Reader) {
	buf := make([]byte, chunkSize)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.ring.Write(buf[:n])
			a := s.att
			s.mu.Unlock()
			if a != nil {
				select {
				case a.ch <- append([]byte(nil), buf[:n]...):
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
	close(s.done) // retained until the exit is delivered or the detached session expires
}

func (s *Session) info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Info{ID: s.ID, HostID: s.HostID, Title: s.Title, Created: s.Created.Unix(), Attached: s.att != nil, Kind: s.Kind, Note: s.Note}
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

// forget drops a session that is gone or being killed.
func (m *Manager) forget(s *Session) {
	m.mu.Lock()
	if m.sessions[s.ID] == s {
		delete(m.sessions, s.ID)
	}
	m.mu.Unlock()
	if s.Kind == kindPlain {
		return
	}
	if err := m.st.DeleteTermSession(s.ID); err != nil {
		slog.Error("delete term session", "id", s.ID, "err", err)
	}
}

// Close kills a session; found is false if it does not exist. An agent or tmux session is kept when the host can't
// be reached (err): forgotten, it would keep running there unseen.
func (m *Manager) Close(ctx context.Context, id string) (found bool, err error) {
	s := m.get(id)
	if s == nil {
		return false, nil
	}
	if s.Kind == kindPlain {
		s.ss.Close()
	} else {
		ctx, cancel := context.WithTimeout(ctx, killTimeout)
		defer cancel()
		if err := m.kill(ctx, s.HostID, s); err != nil {
			return true, err
		}
	}
	m.forget(s)
	return true, nil
}

// CloseHost kills the host's sessions. Call it before deleting the host: killing needs the connection. When the host
// can't be reached, nothing is closed. force: forget them without trying (the user accepted that they keep running).
func (m *Manager) CloseHost(ctx context.Context, hostID int64, force bool) error {
	var remote []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.HostID == hostID && s.Kind != kindPlain {
			remote = append(remote, s)
		}
	}
	m.mu.Unlock()
	if len(remote) > 0 && !force {
		ctx, cancel := context.WithTimeout(ctx, killTimeout)
		defer cancel()
		if err := m.kill(ctx, hostID, remote...); err != nil {
			return err
		}
	}
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.HostID == hostID {
			delete(m.sessions, s.ID) // rows go with the host (ON DELETE CASCADE)
			if s.Kind == kindPlain {
				s.ss.Close()
			}
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) janitor() {
	for range time.Tick(time.Minute) {
		m.mu.Lock()
		for _, s := range m.sessions {
			s.mu.Lock()
			if s.Kind == kindPlain && s.att == nil && time.Since(s.detachedAt) > detachedTTL {
				delete(m.sessions, s.ID)
				s.ss.Close()
			}
			s.mu.Unlock()
		}
		m.mu.Unlock()
	}
}

// Claim the session and snapshot plain output under the pump's lock: no gaps or duplicates. A browser terminal
// may replace its own attachment (it reconnects after its socket died unnoticed); others need takeover.
// offset: how far the client has the output, -1 for nothing.
func (s *Session) attach(takeover bool, owner string, offset int64) *attachment {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.att; old != nil {
		if !takeover && (owner == "" || owner != old.owner) {
			return nil
		}
		old.kicked.Store(true)
		old.end()
	}
	a := &attachment{ch: make(chan []byte, 16), gone: make(chan struct{}), wake: make(chan struct{}, 1), owner: owner, offset: -1}
	s.att = a
	if s.Kind == kindPlain {
		a.offset = s.ring.Offset()
		if out, ok := s.ring.Since(offset); ok {
			a.replay, a.resumed = out, true
		} else {
			a.replay, a.alt, a.truncated = s.ring.Replay()
		}
		select {
		case <-s.done:
			a.detached = true
		default:
		}
	}
	return a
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
	reason := strings.ToValidUTF8(err.Error(), "")
	if len(reason) > 120 { // close reasons are limited to 123 bytes
		reason = strings.ToValidUTF8(reason[:120], "")
	}
	return &closeErr{closeUnreachable, reason}
}

// attachTmux opens a tmux client channel for the attachment and pipes its output into a.ch.
func (m *Manager) attachTmux(ctx context.Context, client *ssh.Client, s *Session, a *attachment, cols, rows int) (*live, *closeErr) {
	s.mu.Lock()
	cmd := s.launch
	s.mu.Unlock()
	if cmd == "" {
		progress.Step(ctx, "Restoring tmux history and working directory")
		target := tmuxName(s.ID)
		cmd = "sh -c " + ShellQuote(tmuxCmd+" attach-session -d -t "+target)
		// Directory names may include newlines. NUL separates metadata from the captured scrollback.
		capture := tmuxHas(target) + `; printf "%s\n" ` + tmuxMark + `; ` + tmuxCmd + ` display-message -p -t ` + target +
			` "#{history_size}:#{pane_current_path}" && printf "\0" && ` + tmuxCmd + " capture-pane -p -e -J -S -3000 -E -1 -t " + target
		out, err := output(client, "sh -c "+ShellQuote(capture))
		if ee, ok := errors.AsType[*ssh.ExitError](err); ok && ee.ExitStatus() == 1 {
			m.forget(s)
			return nil, &closeErr{closeNotFound, "The tmux session no longer exists"}
		} else if ok && ee.ExitStatus() == 2 {
			return nil, unreachable(errTmuxStuck)
		}
		if err != nil {
			return nil, unreachable(fmt.Errorf("tmux history: %w", err))
		}
		_, out, _ = bytes.Cut(out, []byte(tmuxMark+"\n"))
		meta, history, ok := bytes.Cut(out, []byte{0})
		if !ok {
			return nil, unreachable(errors.New("tmux returned an invalid history snapshot"))
		}
		count, cwd, _ := strings.Cut(strings.TrimSuffix(string(meta), "\n"), ":")
		n, _ := strconv.Atoi(count)
		a.truncated = n > 3000
		// With no history tmux clamps -E -1 to the first visible row. Let tmux redraw it exactly once.
		if n > 0 && len(history) > 0 {
			a.replay = bytes.ReplaceAll(history, []byte("\n"), []byte("\r\n"))
			a.replay = append(a.replay, "\x1b[0m"...)
			for i := 1; i < rows; i++ {
				a.replay = append(a.replay, '\r', '\n')
			}
		}
		if strings.HasPrefix(cwd, "/") {
			u := url.URL{Scheme: "file", Path: cwd}
			a.replay = fmt.Appendf(a.replay, "\x1b]7;%s\x07", u.String())
		}
	}

	progress.Step(ctx, "Connecting to tmux")
	ss, err := client.NewSession()
	if err != nil {
		return nil, unreachable(err)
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
		return nil, unreachable(err)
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
	// The browser has wiped its screen: tmux drops the history and redraws its clients, which keeps them in step.
	clear := func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
			defer cancel()
			target := tmuxName(s.ID)
			script := tmuxCmd + " clear-history -t " + target + "; " + tmuxCmd + " list-clients -t " + target +
				` -F "#{client_name}" | while read -r c; do ` + tmuxCmd + ` refresh-client -t "$c"; done`
			m.run(ctx, s.HostID, "sh -c "+ShellQuote(script))
		}()
	}
	return &live{ss: ss, in: stdin, resize: resize, clear: clear, done: done}, nil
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
	query := r.URL.Query()
	cols, _ := strconv.Atoi(query.Get("cols"))
	rows, _ := strconv.Atoi(query.Get("rows"))
	if cols <= 0 || rows <= 0 || cols > 65535 || rows > 65535 {
		cols, rows = 80, 24
	}
	offset, err := strconv.ParseInt(query.Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		offset = -1
	}
	a := s.attach(query.Get("takeover") == "1", query.Get("owner"), offset)
	if a == nil {
		c.Close(closeKicked, "already attached")
		return
	}
	defer s.detach(a)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var l *live
	if s.Kind == kindPlain {
		clear := func() {
			s.mu.Lock()
			s.ring.Clear()
			s.mu.Unlock()
		}
		l = &live{in: s.stdin, resize: func(cols, rows int) { s.ss.WindowChange(rows, cols) }, clear: clear, done: s.done}
		l.resize(cols, rows)
	} else {
		ctx = progress.With(ctx, func(step string) {
			msg, _ := json.Marshal(map[string]string{"type": "step", "message": step})
			if c.Write(ctx, websocket.MessageText, msg) != nil {
				cancel()
			}
		})
		progress.Step(ctx, "Connecting to the host")
		client, release, err := m.pool.Terminal(ctx, s.HostID)
		var ce *closeErr
		if err != nil {
			ce = unreachable(err)
		} else {
			defer release() // keep the pooled connection alive for the entire attachment
			s.connect.Lock()
			if !a.kicked.Load() && ctx.Err() == nil {
				if s.Kind == kindTmux {
					l, ce = m.attachTmux(ctx, client, s, a, cols, rows)
				} else {
					l, ce = m.attachAgent(ctx, client, s, a, cols, rows, offset)
				}
			}
			s.connect.Unlock()
		}
		if l != nil {
			defer l.ss.Close()
		}
		if a.kicked.Load() {
			c.Close(closeKicked, "attached elsewhere")
			return
		}
		if ce != nil {
			progress.Step(ctx, "%s", ce.reason)
			c.Close(ce.code, ce.reason)
			return
		}
		if ctx.Err() != nil {
			return
		}
	}

	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if a.kicked.Load() || a.detached {
				continue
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
				if msg.Cols > 0 && msg.Rows > 0 && msg.Cols <= 65535 && msg.Rows <= 65535 {
					l.resize(msg.Cols, msg.Rows)
				}
			case "clear":
				l.clear()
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

	for len(a.replay) > 0 {
		n := min(len(a.replay), 64<<10)
		if c.Write(ctx, websocket.MessageBinary, a.replay[:n]) != nil {
			return
		}
		a.replay = a.replay[n:]
	}
	a.replay = nil
	msg := map[string]any{"type": "replayed", "kind": s.Kind, "truncated": a.truncated, "resumed": a.resumed}
	if a.offset >= 0 {
		msg["offset"] = a.offset
	}
	replayed, _ := json.Marshal(msg)
	if c.Write(ctx, websocket.MessageText, replayed) != nil {
		return
	}
	if a.alt && !a.detached && !a.resumed {
		// A full-screen app redraws on a size change; the replay alone may have lost its screen.
		go func() {
			l.resize(cols, max(1, rows-1))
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
			if a.kicked.Load() {
				c.Close(closeKicked, "attached elsewhere")
				return
			}
			for len(a.ch) > 0 {
				if c.Write(ctx, websocket.MessageBinary, <-a.ch) != nil {
					return
				}
			}
			code := s.exit
			if s.Kind != kindPlain {
				gone, err := l.exited, error(nil)
				if s.Kind == kindTmux {
					gone, err = m.tmuxGone(ctx, s)
				}
				if !gone {
					if err == nil {
						err = errors.New("terminal detached")
					} else if !errors.Is(err, errTmuxStuck) {
						err = fmt.Errorf("connection to host lost: %w", err)
					}
					ce := unreachable(err)
					c.Close(ce.code, ce.reason)
					return
				}
				code = l.exit // tmux does not report the shell's exit status: 0
			}
			msg, _ := json.Marshal(map[string]any{"type": "exit", "code": code, "detached": a.detached})
			if c.Write(ctx, websocket.MessageText, msg) != nil {
				return
			}
			if l.ack != nil {
				l.ack()
			}
			m.forget(s)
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

func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
