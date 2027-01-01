// Package term runs server-side shell sessions that outlive the browser.
//
// A session is one of three kinds, chosen per host (store.Host.Persist):
//   - agent: jumpdeck-agent on the host owns the shell (agent/, Rust). Survives Jumpdeck restarts and SSH
//     drops; output passes through untouched and the exit status is reported.
//   - tmux: Jumpdeck's own tmux server on the host. Survives the same, but tmux filters the output.
//   - plain: one SSH channel kept here, with a scrollback ring replayed on reattach.
//
// All get shell integration (shell/, in ~/.jumpdeck on the host), except with Persist "off", which writes nothing there.
//
// Browsers share one upstream channel per session. Only the writer controls the terminal.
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
	detachedTTL     = 30 * time.Minute
	chunkSize       = 32 << 10
	pingEvery       = 20 * time.Second
	killTimeout     = 30 * time.Second // ending sessions, dialing the host included
	setupTimeout    = 20 * time.Second // one command on a host, which a dead network home can hang
	transferTimeout = time.Minute      // uploading the agent, reading a session's replay
	writerStall     = 3 * time.Second  // less than the agent's WRITE_TIMEOUT, which hangs up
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
	st      *store.Store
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

	connect sync.Mutex // serialize the first remote handshake with browsers joining it
	mu      sync.Mutex
	// Run by the first attach to create the session. tmux: the whole command; agent: `new`'s CWD and COMMAND.
	launch     string
	ring       termio.Ring
	offset     int64 // just past the ring in raw output; -1 for tmux and older agents
	rawFrom    int64 // earliest offset not affected by synthesized replay bytes
	truncated  bool
	att        *attachment // writer, if any
	viewers    map[*attachment]struct{}
	stream     *live // shared agent or tmux channel, until the last browser leaves
	cols, rows int
	saveSize   *time.Timer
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

type outputFrame struct {
	typ  websocket.MessageType
	data []byte
}

type attachment struct {
	ch     chan outputFrame
	gone   chan struct{}
	once   sync.Once
	kicked atomic.Bool
	paused atomic.Bool
	wake   chan struct{}
	missed int64  // overflow under Session.mu: bytes to catch up, -1 if a viewer missed a control
	owner  string // the browser terminal that made it
	view   bool
	cols   int
	rows   int

	restored
}

// restored is what an attachment starts from.
type restored struct {
	replay    []byte
	widths    [][2]int
	alt       bool
	truncated bool
	detached  bool  // shell exited before this attachment
	resumed   bool  // replay continues the client's output from its offset
	offset    int64 // just past the replay; -1 unknown (tmux, older agents)
}

func (a *attachment) end() { a.once.Do(func() { close(a.gone) }) }

// live is the upstream terminal. done closes once its output has ended.
type live struct {
	ss     *ssh.Session // the attach channel; nil for plain sessions, whose channel is the session itself
	in     io.Writer
	resize func(cols, rows int)
	clear  func() // drop the history replays would show ('Clear scrollback' in the browser)
	done   <-chan struct{}
	exit   int // agent: the shell's exit status, if exited; read after done
	exited bool
	ack    func() // tell a new agent it can discard the delivered exit

	release  func()
	finish   sync.Once
	detached bool
}

// NewManager loads the agent and tmux sessions saved by earlier runs.
func NewManager(pool *sshpool.Pool, st *store.Store) (*Manager, error) {
	rows, err := st.TermSessions()
	if err != nil {
		return nil, err
	}
	m := &Manager{pool: pool, st: st, sessions: map[string]*Session{}}
	for _, t := range rows {
		m.sessions[t.ID] = &Session{st: st, ID: t.ID, HostID: t.HostID, Title: t.Title, Created: time.Unix(t.Created, 0), Kind: t.Kind,
			cols: t.Cols, rows: t.Rows}
	}
	go m.janitor()
	return m, nil
}

// Create starts a login shell on the host. persist (store.Host.Persist) picks the kind: "agent" falls back to
// tmux, and both fall back to a plain shell when the host can't run them; "off" is always a plain login shell.
func (m *Manager) Create(ctx context.Context, hostID int64, title, persist string, cols, rows int, cwd string) (Info, error) {
	client, release, err := m.pool.Terminal(ctx, hostID)
	if err != nil {
		return Info{}, err
	}
	progress.Step(ctx, "Checking the host")
	r, perr := m.prepare(context.WithoutCancel(ctx), client, hostID, persist) // finish installing even if the browser leaves
	if perr != nil {
		slog.Warn("shell integration unavailable", "host", hostID, "err", perr)
	}
	s := &Session{st: m.st, ID: newID(), HostID: hostID, Title: title, Created: time.Now(), detachedAt: time.Now(), Kind: kindPlain}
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
	s.Note = s.Note[:min(len(s.Note), 1000)] // may hold the host's output, and every open page gets it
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
				launch += " -c " + ShellQuote(strings.ReplaceAll(cwd, "#", "##")) // tmux runs #(…) in it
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
	s.cols, s.rows = cols, rows
	m.mu.Lock()
	m.sessions[s.ID] = s
	m.mu.Unlock()
	go s.pump(stdout)
	return s.info(), nil
}

// Only the writer can throttle SSH. Reserve the last viewer slot for a catch-up marker;
// while it is pending, the shared ring holds the backlog instead of a growing per-viewer queue.
func (s *Session) notifyViewers(f outputFrame) {
	for v := range s.viewers {
		if v.missed == 0 {
			if !v.paused.Load() && len(v.ch) < cap(v.ch)-1 {
				v.ch <- f
				continue
			}
			v.ch <- outputFrame{}
		}
		if f.typ != websocket.MessageBinary {
			v.missed = -1
		} else if v.missed >= 0 {
			v.missed += int64(len(f.data))
		}
	}
}

// Snapshot and subscribe under the same lock as publication. All sockets share immutable bytes.
func (s *Session) publish(l *live, data []byte) bool {
	s.mu.Lock()
	if l != s.stream {
		s.mu.Unlock()
		return false
	}
	if len(data) == 0 {
		s.mu.Unlock()
		return true
	}
	s.ring.Write(data, s.cols)
	if s.offset >= 0 {
		s.offset += int64(len(data))
	}
	a := s.att
	if a == nil && len(s.viewers) == 0 {
		s.mu.Unlock()
		return l == nil
	}
	if l == nil || s.Kind == kindTmux {
		data = bytes.Clone(data) // these readers reuse their buffers
	}
	f := outputFrame{websocket.MessageBinary, data}
	s.notifyViewers(f)
	if a != nil && a.missed > 0 {
		a.missed += int64(len(data))
		a = nil
	}
	s.mu.Unlock()
	if a == nil {
		return true
	}
	// A slow writer throttles the shell. The agent hangs up when that takes too long, so its writer then
	// catches up from the ring, as viewers do.
	var stalled <-chan time.Time
	if s.Kind == kindAgent {
		stalled = time.After(writerStall)
	}
	select {
	case a.ch <- f:
	case <-a.gone:
	case <-stalled:
		s.mu.Lock()
		a.missed = int64(len(data))
		s.mu.Unlock()
		go func() {
			select {
			case a.ch <- outputFrame{}: // after the frames already queued
			case <-a.gone:
			}
		}()
	}
	return true
}

func (s *Session) pump(stdout io.Reader) {
	buf := make([]byte, chunkSize)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			s.publish(nil, buf[:n])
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

// HasHost includes detached sessions and plain shells (which have no database row).
func (m *Manager) HasHost(hostID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.HostID == hostID {
			return true
		}
	}
	return false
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
			if s.att == nil && len(s.viewers) == 0 {
				if s.Kind == kindPlain && time.Since(s.detachedAt) > detachedTTL {
					delete(m.sessions, s.ID)
					s.ss.Close()
				}
				if s.Kind == kindAgent && time.Since(s.detachedAt) > time.Minute {
					s.ring, s.offset = termio.Ring{}, 0
				}
			}
			s.mu.Unlock()
		}
		m.mu.Unlock()
	}
}

// setSize runs under s.mu. The size is saved once it settles: after a restart, a viewer that attaches first must
// not bring its own.
func (s *Session) setSize(cols, rows int) {
	s.cols, s.rows = cols, rows
	if s.Kind == kindPlain {
		return
	}
	if s.saveSize != nil {
		s.saveSize.Reset(time.Second)
		return
	}
	s.saveSize = time.AfterFunc(time.Second, func() {
		s.mu.Lock()
		cols, rows := s.cols, s.rows
		s.mu.Unlock()
		if err := s.st.SetTermSize(s.ID, cols, rows); err != nil {
			slog.Error("save terminal size", "id", s.ID, "err", err)
		}
	})
}

// A reconnect may replace its own writer. Other browsers watch unless they explicitly take over.
func (s *Session) attach(takeover, view bool, owner string, offset int64, cols, rows int) (*attachment, *live) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.att; old != nil && !view {
		if takeover || (owner != "" && owner == old.owner) {
			old.kicked.Store(true)
			old.end()
		} else {
			view = true
		}
	}
	a := &attachment{ch: make(chan outputFrame, 16), gone: make(chan struct{}), wake: make(chan struct{}, 1), owner: owner, restored: restored{offset: -1}, view: view}
	if s.cols == 0 || (!view && s.Kind != kindPlain && s.stream == nil) {
		s.setSize(cols, rows)
	}
	a.cols, a.rows = s.cols, s.rows
	if view {
		if s.viewers == nil {
			s.viewers = make(map[*attachment]struct{})
		}
		s.viewers[a] = struct{}{}
	} else {
		s.att = a
	}

	l := s.stream
	if s.Kind == kindPlain {
		l = &live{in: s.stdin, resize: func(cols, rows int) { s.ss.WindowChange(rows, cols) }, done: s.done}
		select {
		case <-s.done:
			a.detached = true
		default:
		}
	} else if l == nil {
		return a, nil
	}
	a.detached = a.detached || l.detached
	s.snapshot(a, offset)
	return a, l
}

// Browser offsets count raw PTY bytes, not the mode changes in a reconstructed replay.
func (s *Session) snapshot(a *attachment, offset int64) {
	a.offset, a.cols, a.rows = s.offset, s.cols, s.rows
	if offset >= 0 && offset >= s.rawFrom && offset <= s.offset {
		if out, ok := s.ring.Since(s.ring.Offset() - (s.offset - offset)); ok {
			a.replay, a.resumed, a.truncated = out, true, false
			a.widths = s.ring.RecentWidths(len(out))
			return
		}
	}
	a.replay, a.widths, a.alt, a.truncated = s.ring.Replay()
	a.truncated = a.truncated || s.truncated
	a.resumed = false
}

// Seed the shared replay before the SSH reader can publish its first live byte.
func (s *Session) startStream(l *live, a *attachment, offset, tail int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !a.resumed {
		s.ring = termio.Ring{}
		s.rawFrom, s.truncated = a.offset-tail, a.truncated
	}
	start, cols := 0, a.cols
	for _, change := range a.widths {
		s.ring.Write(a.replay[start:change[0]], cols)
		start, cols = change[0], change[1]
	}
	s.ring.Write(a.replay[start:], cols)
	s.offset, l.detached = a.offset, a.detached
	s.stream = l
	if a.resumed || offset >= 0 && offset >= s.rawFrom && offset <= s.offset {
		s.snapshot(a, offset)
	}
}

func (s *Session) detach(a *attachment) {
	a.end()
	s.mu.Lock()
	delete(s.viewers, a)
	if s.att == a {
		s.att = nil
	}
	var last *live
	if s.att == nil && len(s.viewers) == 0 {
		s.detachedAt = time.Now()
		if s.stream != nil {
			last, s.stream = s.stream, nil
			// Keep a complete ring briefly for incremental agent reattaches.
			if s.offset <= 0 {
				s.ring = termio.Ring{}
			}
		}
	}
	s.mu.Unlock()
	if last != nil {
		last.ss.Close()
		last.release()
	}
}

func (s *Session) resize(a *attachment, l *live, cols, rows int) {
	s.mu.Lock()
	if s.att != a {
		s.mu.Unlock()
		return
	}
	if s.cols != cols || s.rows != rows {
		s.setSize(cols, rows)
		if len(s.viewers) > 0 {
			data, _ := json.Marshal(map[string]any{"type": "resize", "cols": cols, "rows": rows})
			s.notifyViewers(outputFrame{websocket.MessageText, data})
		}
	}
	s.mu.Unlock()
	l.resize(cols, rows)
}

// A full-screen app redraws on a size change; a replay alone may have lost its screen.
func (s *Session) redraw(a *attachment, l *live) {
	s.mu.Lock()
	cols, rows := s.cols, s.rows
	s.mu.Unlock()
	s.resize(a, l, cols, max(1, rows-1))
	time.Sleep(50 * time.Millisecond)
	s.resize(a, l, cols, rows)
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

// attachTmux opens the session's shared tmux client.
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
		out, err := output(ctx, client, "sh -c "+ShellQuote(capture))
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
	l := &live{ss: ss, in: stdin, done: done}
	s.startStream(l, a, -1, 0)
	go func() {
		defer close(done)
		buf := make([]byte, chunkSize)
		for {
			n, err := stdout.Read(buf)
			if n > 0 && !s.publish(l, buf[:n]) {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	l.resize = func(cols, rows int) { ss.WindowChange(rows, cols) }
	// The browser has wiped its screen: tmux drops the history and redraws its clients, which keeps them in step.
	l.clear = func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
			defer cancel()
			target := tmuxName(s.ID)
			script := tmuxCmd + " clear-history -t " + target + "; " + tmuxCmd + " list-clients -t " + target +
				` -F "#{client_name}" | while read -r c; do ` + tmuxCmd + ` refresh-client -t "$c"; done`
			m.run(ctx, s.HostID, "sh -c "+ShellQuote(script))
		}()
	}
	return l, nil
}

// ServeWS bridges a browser WebSocket to the session. Origin must match Host (websocket default).
func (m *Manager) ServeWS(w http.ResponseWriter, r *http.Request, id string) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	// The login can end while this socket is still waiting for a shared SSH handshake.
	defer context.AfterFunc(r.Context(), func() { c.CloseNow() })()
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
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.connect.Lock()
	if ctx.Err() != nil {
		s.connect.Unlock()
		return
	}
	takeover := query.Get("takeover") == "1"
	a, l := s.attach(takeover, query.Get("view") == "1", query.Get("owner"), offset, cols, rows)
	fresh := l == nil
	if fresh {
		ctx = progress.With(ctx, func(step string) {
			msg, _ := json.Marshal(map[string]string{"type": "step", "message": step})
			if c.Write(ctx, websocket.MessageText, msg) != nil {
				cancel()
			}
		})
		progress.Step(ctx, "Connecting to the host")
		dial := ctx
		if !takeover && query.Get("manual") != "1" {
			dial = sshpool.Background(ctx)
		}
		client, release, err := m.pool.Terminal(dial, s.HostID)
		var ce *closeErr
		if err != nil {
			ce = unreachable(err)
		} else {
			if s.Kind == kindTmux {
				l, ce = m.attachTmux(ctx, client, s, a, a.cols, a.rows)
			} else {
				l, ce = m.attachAgent(ctx, client, s, a, a.cols, a.rows, offset)
			}
			if ce != nil {
				release()
			} else {
				l.release = release
			}
		}
		if ce != nil {
			s.detach(a)
			s.connect.Unlock()
			progress.Step(ctx, "%s", ce.reason)
			c.Close(ce.code, ce.reason)
			return
		}
	}
	s.connect.Unlock()
	defer s.detach(a)
	if !a.view && !a.detached && !fresh {
		s.resize(a, l, cols, rows)
	}

	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil || ctx.Err() != nil {
				return
			}
			if a.kicked.Load() || a.detached {
				continue
			}
			if typ == websocket.MessageBinary {
				if a.view {
					continue
				}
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
				if !a.view && msg.Cols > 0 && msg.Rows > 0 && msg.Cols <= 65535 && msg.Rows <= 65535 {
					s.resize(a, l, msg.Cols, msg.Rows)
				}
			case "clear":
				s.mu.Lock()
				if s.att != a {
					s.mu.Unlock()
					continue
				}
				s.ring.Clear()
				s.truncated = false
				s.notifyViewers(outputFrame{websocket.MessageText, []byte(`{"type":"clear"}`)})
				s.mu.Unlock()
				if l.clear != nil {
					l.clear()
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

	if !s.writeReplay(ctx, c, a) {
		return
	}
	if a.alt && !a.detached && !a.resumed && !a.view {
		go s.redraw(a, l)
	}

	write := func(b outputFrame) bool {
		if b.typ == 0 {
			return s.catchUp(ctx, c, a, l)
		}
		return c.Write(ctx, b.typ, b.data) == nil
	}
	for {
		select {
		case b := <-a.ch:
			// A pause can arrive while waiting for the next output frame.
			for a.paused.Load() {
				select {
				case <-a.wake:
				case <-l.done:
					a.paused.Store(false)
				case <-a.gone:
					if a.kicked.Load() {
						c.Close(closeKicked, "attached elsewhere")
					}
					return
				case <-ctx.Done():
					return
				}
			}
			if !write(b) {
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
				if !write(<-a.ch) {
					return
				}
			}
			code := s.exit
			if s.Kind != kindPlain {
				gone, err := l.exited, error(nil)
				if s.Kind == kindTmux {
					gone, err = m.tmuxGone(sshpool.Background(ctx), s)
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
			l.finish.Do(func() {
				if l.ack != nil {
					l.ack()
				}
				m.forget(s)
			})
			c.Close(websocket.StatusNormalClosure, "exited")
			return
		case <-ctx.Done():
			return
		}
	}
}

func (s *Session) writeReplay(ctx context.Context, c *websocket.Conn, a *attachment) bool {
	for len(a.replay) > 0 {
		n := min(len(a.replay), 64<<10)
		if c.Write(ctx, websocket.MessageBinary, a.replay[:n]) != nil {
			return false
		}
		a.replay = a.replay[n:]
	}
	a.replay = nil
	msg := map[string]any{"type": "replayed", "kind": s.Kind, "truncated": a.truncated, "resumed": a.resumed}
	if len(a.widths) > 0 {
		msg["widths"] = a.widths
		a.widths = nil
	}
	if a.offset >= 0 {
		msg["offset"] = a.offset
	}
	if a.view {
		msg["view"], msg["cols"], msg["rows"] = true, a.cols, a.rows
	}
	replayed, _ := json.Marshal(msg)
	return c.Write(ctx, websocket.MessageText, replayed) == nil
}

func (s *Session) catchUp(ctx context.Context, c *websocket.Conn, a *attachment, l *live) bool {
	s.mu.Lock()
	at := s.ring.Offset()
	if a.missed > 0 {
		if out, ok := s.ring.Since(at - a.missed); ok {
			a.missed = 0
			s.mu.Unlock()
			return c.Write(ctx, websocket.MessageBinary, out) == nil
		}
	}
	s.mu.Unlock()

	// A gap or a missed resize/clear needs a fresh screen. Coalesce the burst before
	// replaying so the viewer doesn't spend the whole command parsing obsolete snapshots.
	// The writer doesn't wait: once caught up, it throttles the command again.
	if c.Write(ctx, websocket.MessageText, []byte(`{"type":"catchup"}`)) != nil {
		return false
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-l.done:
		case <-time.After(250 * time.Millisecond):
			s.mu.Lock()
			now := s.ring.Offset()
			s.mu.Unlock()
			if a.paused.Load() || a.view && now-at > chunkSize {
				at = now
				continue
			}
		}
		s.mu.Lock()
		s.snapshot(a, -1)
		a.missed = 0
		s.mu.Unlock()
		if !s.writeReplay(ctx, c, a) {
			return false
		}
		if a.alt && !a.view {
			go s.redraw(a, l)
		}
		return true
	}
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

var shellQuoter = strings.NewReplacer("'", `'\''`, `\`, `'\\'`)

// ShellQuote quotes s as one word for any login shell. Backslashes go outside the quotes too: in fish they escape
// inside single quotes.
func ShellQuote(s string) string { return "'" + shellQuoter.Replace(s) + "'" }
