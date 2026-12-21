package term

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/termio"
)

// Builds of the agent (agent/, Rust) for the hosts, embedded into Jumpdeck. Without them (plain `go build`)
// sessions fall back to tmux or a plain shell.
//go:generate sh ../../agent/build.sh agents

//go:embed all:agents
var agents embed.FS

const agentCmd = `"$HOME/.jumpdeck/jumpdeck-agent"`

// agentArch maps `uname -sm` to an embedded build.
func agentArch(uname string) string {
	switch uname {
	case "Linux x86_64":
		return "amd64"
	case "Linux aarch64", "Linux arm64":
		return "arm64"
	case "Linux armv6l", "Linux armv7l", "Linux armv8l":
		return "arm"
	}
	return ""
}

var agentSums sync.Map // embedded file name -> hex sha256

func agentSum(name string) (string, error) {
	if v, ok := agentSums.Load(name); ok {
		return v.(string), nil
	}
	f, err := agents.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	agentSums.Store(name, sum)
	return sum, nil
}

// The checksum records a complete upload, not permission to run it. Probe execution separately so a noexec
// mount never causes repeated uploads and changing the mount options takes effect on the next launch.
func (m *Manager) installAgent(ctx context.Context, client *ssh.Client, hostID int64, dir, uname, have string, runs bool) error {
	arch := agentArch(uname)
	if arch == "" {
		return fmt.Errorf("no agent build for %q", uname)
	}
	name := "agents/jumpdeck-agent-" + arch
	sum, err := agentSum(name)
	if err != nil {
		return err
	}
	if have == sum {
		if !runs {
			return errors.New("installed agent cannot run (check ~/.jumpdeck permissions or noexec)")
		}
		return nil
	}
	f, err := agents.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	progress.Step(ctx, "Installing the Jumpdeck agent in ~/.jumpdeck (%.1f MB, first time and after Jumpdeck updates)", float64(st.Size())/1e6)
	if err := put(client, dir+"/jumpdeck-agent", f, 0o755); err != nil {
		return err
	}
	if err := put(client, dir+"/jumpdeck-agent.sum", strings.NewReader(sum), 0o600); err != nil {
		return err
	}
	progress.Step(ctx, "Checking that the agent runs")
	if _, err := output(client, agentCmd+" ls"); err != nil {
		return fmt.Errorf("agent does not run: %w", err)
	}
	return nil
}

// agentInput frames keyboard input and resizes for an agent client; both come from more than one goroutine.
type agentInput struct {
	mu sync.Mutex
	w  io.Writer
}

func (a *agentInput) frame(typ byte, p []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return termio.WriteFrame(a.w, typ, p)
}

func (a *agentInput) Write(p []byte) (int, error) {
	for n := 0; n < len(p); n += 64 << 10 {
		if err := a.frame(termio.Input, p[n:min(len(p), n+64<<10)]); err != nil {
			return n, err
		}
	}
	return len(p), nil
}

func (a *agentInput) resize(cols, rows int) { a.frame(termio.Resize, termio.Size(cols, rows)) }

// attachAgent opens a shared agent channel and reads the initial replay.
// Resume upstream only from our own complete ring. The browser's offset belongs to its screen, not ours.
func (m *Manager) attachAgent(ctx context.Context, client *ssh.Client, s *Session, a *attachment, cols, rows int, offset int64) (*live, *closeErr) {
	s.mu.Lock()
	launch, cached := s.launch, s.offset
	s.mu.Unlock()
	cmd := agentCmd + " attach " + s.ID
	if launch != "" {
		progress.Step(ctx, "Starting the shell with the Jumpdeck agent")
		cmd = agentCmd + " new " + s.ID + " " + strconv.Itoa(cols) + " " + strconv.Itoa(rows) + " " + launch
	} else {
		progress.Step(ctx, "Attaching to the Jumpdeck agent")
	}

	ss, err := client.NewSession()
	if err != nil {
		return nil, unreachable(err)
	}
	var stderr bytes.Buffer
	ss.Stderr = &stderr
	stdin, err := ss.StdinPipe()
	var stdout io.Reader
	if err == nil {
		stdout, err = ss.StdoutPipe()
	}
	if err == nil {
		err = ss.Start("sh -c " + ShellQuote(`printf "%s\n" `+agentMark+`; exec `+cmd))
	}
	in := &agentInput{w: stdin}
	if err == nil {
		hello := append([]byte{'a'}, termio.Size(cols, rows)...)
		if cached > 0 && launch == "" {
			hello[0] = 'r'
			hello = binary.BigEndian.AppendUint64(hello, uint64(cached))
		}
		err = in.frame(termio.Hello, hello)
	}
	if err != nil {
		ss.Close()
		return nil, unreachable(err)
	}

	br := bufio.NewReaderSize(stdout, 64<<10)
	stop := context.AfterFunc(ctx, func() { ss.Close() })
	progress.Step(ctx, "Restoring terminal output")
	var ack func()
	var tail int64
	// Frames start after the mark: the login shell's startup files may print before it.
	for line := ""; err == nil && !strings.HasSuffix(line, agentMark+"\n"); {
		line, err = br.ReadString('\n')
	}
	for err == nil {
		var typ byte
		var p []byte
		if typ, p, err = termio.ReadFrame(br); err != nil {
			break
		}
		if typ == termio.Output {
			if len(a.replay)+len(p) > termio.Scrollback+termio.AltScrollback+1024 {
				stop()
				ss.Close()
				return nil, unreachable(errors.New("agent replay exceeds the scrollback limit"))
			}
			a.replay = append(a.replay, p...)
		} else if typ == termio.Replay && len(p) == 1 {
			a.truncated = p[0]&termio.Truncated != 0
			a.detached = p[0]&termio.Detached != 0
			a.resumed = p[0]&termio.Resumed != 0
			ack = func() { in.frame(termio.Ack, nil) }
		} else if typ == termio.Offset && len(p) == 8 {
			a.offset = int64(binary.BigEndian.Uint64(p))
		} else if typ == termio.Tail && len(p) == 4 {
			tail = int64(binary.BigEndian.Uint32(p))
		} else if typ == termio.Widths {
			a.widths, err = termio.ParseWidths(p, len(a.replay))
		} else if typ == termio.Ready {
			a.alt = len(p) > 0 && p[0] == 1
			break
		}
	}
	stop()
	if err == nil && (tail > int64(len(a.replay)) || tail > a.offset && tail != 0 ||
		a.resumed && (cached <= 0 || a.offset != cached+int64(len(a.replay)))) {
		ss.Close()
		return nil, unreachable(errors.New("agent returned inconsistent replay offsets"))
	}
	if err != nil {
		if !errors.Is(err, io.EOF) {
			ss.Close() // malformed stream: the bridge may still be waiting for input
		}
		werr := ss.Wait()
		ss.Close()
		if ee, ok := errors.AsType[*ssh.ExitError](werr); ok && ee.ExitStatus() == 3 {
			m.forget(s)
			return nil, &closeErr{closeNotFound, "The agent session no longer exists"}
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = errors.New(msg)
		} else if werr != nil && errors.Is(err, io.EOF) {
			err = werr
		}
		return nil, unreachable(fmt.Errorf("agent stopped before replay: %w", err))
	}
	s.mu.Lock()
	if s.launch == launch {
		s.launch = ""
	}
	s.mu.Unlock()

	done := make(chan struct{})
	l := &live{ss: ss, in: in, resize: in.resize, clear: func() { in.frame(termio.Clear, nil) }, done: done, ack: ack}
	s.startStream(l, a, offset, tail)
	go func() {
		defer close(done)
		for {
			typ, p, err := termio.ReadFrame(br)
			if err != nil {
				return
			}
			switch typ {
			case termio.Output:
				if !s.publish(l, p) {
					return
				}
			case termio.Exit:
				if len(p) == 4 {
					l.exit, l.exited = int(int32(binary.BigEndian.Uint32(p))), true
					return
				}
			}
		}
	}()
	return l, nil
}
