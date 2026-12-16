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

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/termio"
)

// Builds of cmd/jumpdeck-agent for the hosts, embedded into Jumpdeck. Without them (plain `go build`) sessions
// fall back to tmux or a plain shell.
//go:generate env CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath "-ldflags=-s -w" -o agents/jumpdeck-agent-amd64 github.com/mahdiyari/jumpdeck/cmd/jumpdeck-agent
//go:generate env CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath "-ldflags=-s -w" -o agents/jumpdeck-agent-arm64 github.com/mahdiyari/jumpdeck/cmd/jumpdeck-agent
//go:generate env CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath "-ldflags=-s -w" -o agents/jumpdeck-agent-arm github.com/mahdiyari/jumpdeck/cmd/jumpdeck-agent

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

// installAgent puts the host's build in ~/.jumpdeck unless it is there already (have: the host's .sum file), and
// checks that it runs: home may be mounted noexec. The .sum goes last, so an interrupted install is redone.
func installAgent(ctx context.Context, client *ssh.Client, sc *sftp.Client, dir, uname, have string) error {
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
	if err := upload(sc, dir+"/jumpdeck-agent", f, 0o755); err != nil {
		return err
	}
	progress.Step(ctx, "Checking that the agent runs")
	if _, err := output(client, agentCmd+" ls"); err != nil {
		return fmt.Errorf("agent does not run: %w", err)
	}
	return upload(sc, dir+"/jumpdeck-agent.sum", strings.NewReader(sum), 0o644)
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

// attachAgent runs an agent client channel for the attachment. It reads the agent's replay, then pipes the live
// output into a.ch. The first attach starts the session (s.launch).
func (m *Manager) attachAgent(ctx context.Context, s *Session, a *attachment, cols, rows int) (*live, []byte, bool, *closeErr) {
	client, release, err := m.pool.Get(ctx, s.HostID)
	if err != nil {
		return nil, nil, false, unreachable(err)
	}
	defer release()
	s.mu.Lock()
	launch := s.launch
	s.mu.Unlock()
	cmd := agentCmd + " attach " + s.ID
	if launch != "" {
		cmd = agentCmd + " new " + s.ID + " " + strconv.Itoa(cols) + " " + strconv.Itoa(rows) + " " + launch
	}

	ss, err := client.NewSession()
	if err != nil {
		return nil, nil, false, unreachable(err)
	}
	var stderr bytes.Buffer
	ss.Stderr = &stderr
	stdin, err := ss.StdinPipe()
	var stdout io.Reader
	if err == nil {
		stdout, err = ss.StdoutPipe()
	}
	if err == nil {
		err = ss.Start(cmd)
	}
	in := &agentInput{w: stdin}
	if err == nil {
		err = in.frame(termio.Hello, append([]byte{'a'}, termio.Size(cols, rows)...))
	}
	if err != nil {
		ss.Close()
		return nil, nil, false, unreachable(err)
	}

	br := bufio.NewReaderSize(stdout, 64<<10)
	stop := context.AfterFunc(ctx, func() { ss.Close() })
	var replay []byte
	alt := false
	for {
		typ, p, err := termio.ReadFrame(br)
		if err != nil {
			stop()
			werr := ss.Wait()
			ss.Close()
			var ee *ssh.ExitError
			if errors.As(werr, &ee) && ee.ExitStatus() == 3 {
				m.forget(s)
				return nil, nil, false, &closeErr{closeNotFound, "session ended"}
			}
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				err = errors.New(msg)
			}
			return nil, nil, false, unreachable(err)
		}
		if typ == termio.Output {
			replay = append(replay, p...)
		} else if typ == termio.Ready {
			alt = len(p) > 0 && p[0] == 1
			break
		}
	}
	stop()
	s.mu.Lock()
	if s.launch == launch {
		s.launch = ""
	}
	s.mu.Unlock()

	done := make(chan struct{})
	l := &live{ss: ss, in: in, resize: in.resize, done: done}
	go func() {
		defer close(done)
		for {
			typ, p, err := termio.ReadFrame(br)
			if err != nil {
				return
			}
			switch typ {
			case termio.Output:
				select {
				case a.ch <- p:
				case <-a.gone:
					return
				}
			case termio.Exit:
				if len(p) == 4 {
					l.exit, l.exited = int(int32(binary.BigEndian.Uint32(p))), true
				}
			}
		}
	}()
	return l, replay, alt, nil
}
