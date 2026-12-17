package term

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

//go:embed all:shell
var shellFiles embed.FS

// tmuxCmd runs Jumpdeck's own tmux server, so the user's tmux is untouched. -u: UTF-8 whatever the locale.
const tmuxCmd = `tmux -u -L jumpdeck -f "$HOME/.jumpdeck/tmux.conf"`

// probeScript runs under sh and prints: tmux -V, login shell, $HOME, 1 if terminfo has tmux-256color, uname -sm,
// and the installed agent's checksum.
// No backslash pairs or single quotes inside: it is single-quoted for whatever the login shell is (fish too).
const probeScript = `v=$(tmux -V 2>/dev/null); s=${SHELL:-$(getent passwd "$(id -un)" 2>/dev/null | cut -d: -f7)}; t=0; ` +
	`for f in "$HOME"/.terminfo/*/tmux-256color /etc/terminfo/*/tmux-256color /lib/terminfo/*/tmux-256color ` +
	`/usr/share/terminfo/*/tmux-256color /usr/lib/terminfo/*/tmux-256color; do [ -e "$f" ] && t=1; done; ` +
	`infocmp tmux-256color >/dev/null 2>&1 && t=1; ` +
	`printf "%s\n" "$v" "$s" "$HOME" "$t" "$(uname -sm)" "$(cat "$HOME/.jumpdeck/jumpdeck-agent.sum" 2>/dev/null)"`

type remote struct {
	tmux   bool   // tmux >= 2.6
	agent  bool   // jumpdeck-agent installed and runs
	launch string // shell command line starting the integrated login shell
}

var tmuxVersion = regexp.MustCompile(`(\d+)\.(\d+)`)

// prepare probes the host and uploads the shell integration, and with wantAgent the agent.
// An error means: plain shell, no integration.
func (m *Manager) prepare(ctx context.Context, client *ssh.Client, hostID int64, wantAgent bool) (remote, error) {
	out, err := output(client, "sh -c "+ShellQuote(probeScript))
	if err != nil {
		return remote{}, fmt.Errorf("probe: %w", err)
	}
	f := strings.Split(string(out), "\n")
	if len(f) < 6 || !strings.HasPrefix(f[2], "/") {
		return remote{}, errors.New("probe: unexpected output")
	}
	ver, sh, home := f[0], f[1], f[2]
	var r remote
	if ver != "" {
		r.tmux = true // a build without a version number ("tmux master") is new
		if v := tmuxVersion.FindStringSubmatch(ver); v != nil {
			major, _ := strconv.Atoi(v[1])
			minor, _ := strconv.Atoi(v[2])
			r.tmux = major > 2 || major == 2 && minor >= 6
		}
	}
	term := "screen-256color"
	if f[3] == "1" {
		term = "tmux-256color"
	}
	if sh == "" {
		sh = "/bin/sh"
	}
	// Expanded by the remote shell; no single quotes or backslashes so it survives being quoted again for tmux.
	switch path.Base(sh) {
	case "bash":
		r.launch = sh + ` --rcfile "$HOME/.jumpdeck/bashrc" -i`
	case "zsh":
		r.launch = `env "ZDOTDIR=$HOME/.jumpdeck/zsh" ` + sh + " -l"
	case "fish":
		r.launch = sh + ` -l -C "source ~/.jumpdeck/integration.fish"`
	default:
		r.launch = sh + " -l"
	}

	sc, release, err := m.pool.SFTP(ctx, hostID)
	if err != nil {
		return remote{}, err
	}
	defer release()
	dir := home + "/.jumpdeck"
	if err := sc.MkdirAll(dir + "/zsh"); err != nil {
		return remote{}, err
	}
	if err := sc.Chmod(dir, 0o700); err != nil {
		return remote{}, err
	}
	err = fs.WalkDir(shellFiles, "shell", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := shellFiles.ReadFile(p)
		if err != nil {
			return err
		}
		if p == "shell/tmux.conf" {
			data = append(data, "set -gq default-terminal "+term+"\n"...)
		}
		return upload(sc, dir+strings.TrimPrefix(p, "shell"), bytes.NewReader(data), 0o644)
	})
	if err != nil {
		return remote{}, err
	}
	if wantAgent {
		if err := installAgent(ctx, client, sc, dir, f[4], f[5]); err != nil {
			slog.Warn("jumpdeck-agent unavailable", "host", hostID, "err", err)
		} else {
			r.agent = true
		}
	}
	return r, nil
}

// upload replaces name atomically, so a shell starting concurrently never reads half a file
// and a running agent keeps its old binary.
func upload(sc *sftp.Client, name string, r io.Reader, mode os.FileMode) error {
	tmp := name + ".tmp-" + newID()[:8]
	f, err := sc.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = sc.PosixRename(tmp, name)
	}
	if err != nil {
		sc.Remove(tmp)
	}
	return err
}

// output runs cmd on its own channel. *ssh.ExitError means it ran and failed.
func output(client *ssh.Client, cmd string) ([]byte, error) {
	ss, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer ss.Close()
	return ss.Output(cmd)
}

// run is output on the host's pooled connection.
func (m *Manager) run(ctx context.Context, hostID int64, cmd string) ([]byte, error) {
	client, release, err := m.pool.Get(ctx, hostID)
	if err != nil {
		return nil, err
	}
	defer release()
	return output(client, cmd)
}

func tmuxName(id string) string { return "jd-" + id }

// tmuxGone reports whether the session's tmux session has ended; err means the host could not be asked.
func (m *Manager) tmuxGone(ctx context.Context, s *Session) (bool, error) {
	_, err := m.run(ctx, s.HostID, tmuxCmd+" has-session -t "+tmuxName(s.ID))
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return true, nil
	}
	return false, err
}

// prune forgets the host's saved sessions that are gone (tmux server or agent crashed, host rebooted),
// so they stop showing as detached. Unstarted and attached sessions are left alone.
func (m *Manager) prune(client *ssh.Client, hostID int64) {
	// tmux names are jd-ID, the agent's are bare IDs.
	out, err := output(client, tmuxCmd+" list-sessions -F '#{session_name}' 2>/dev/null; "+agentCmd+" ls 2>/dev/null")
	var ee *ssh.ExitError
	if err != nil && !errors.As(err, &ee) { // a failing exit status = no tmux server or no agent, i.e. no sessions
		return
	}
	alive := map[string]bool{}
	for _, n := range strings.Fields(string(out)) {
		alive[n] = true
	}
	var gone []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		s.mu.Lock()
		name := s.ID
		if s.Kind == kindTmux {
			name = tmuxName(s.ID)
		}
		if s.HostID == hostID && s.Kind != kindPlain && s.launch == "" && s.att == nil && !alive[name] {
			gone = append(gone, s)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	for _, s := range gone {
		m.forget(s)
	}
}

// kill ends agent and tmux sessions on a host, best effort.
func (m *Manager) kill(ctx context.Context, hostID int64, ss ...*Session) {
	var b strings.Builder
	var ids []string
	for _, s := range ss {
		if s.Kind == kindAgent {
			ids = append(ids, s.ID)
			continue
		}
		b.WriteString(tmuxCmd + " kill-session -t " + tmuxName(s.ID) + " 2>/dev/null; ")
	}
	if len(ids) > 0 {
		b.WriteString(agentCmd + " kill " + strings.Join(ids, " ") + " 2>/dev/null; ")
	}
	m.run(ctx, hostID, b.String())
}
