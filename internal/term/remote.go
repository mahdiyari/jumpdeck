package term

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/sshpool"
)

//go:embed all:shell
var shellFiles embed.FS

// tmuxBin finds tmux, also where the PATH of a non-login shell does not reach (Homebrew on macOS, ~/.local/bin).
// It and everything built on it is POSIX sh: run it with sh -c, never through the login shell (csh, fish).
const tmuxBin = `"$(command -v tmux || for p in "$HOME/.local/bin" "$HOME/bin" /opt/homebrew/bin /usr/local/bin ` +
	`/home/linuxbrew/.linuxbrew/bin "$HOME/.nix-profile/bin"; do [ -x "$p/tmux" ] && echo "$p/tmux" && break; done)"`

// tmuxCmd runs Jumpdeck's own tmux server, so the user's tmux is untouched. -u: UTF-8 whatever the locale.
const tmuxCmd = tmuxBin + ` -u -L jumpdeck -f "$HOME/.jumpdeck/tmux.conf"`

// tmuxList prints the names of Jumpdeck's tmux sessions, and fails when it can't tell. "No server running" counts
// only when no Jumpdeck tmux server process runs: one whose socket was deleted gets it back with SIGUSR1, and one a
// newer tmux client can't talk to must not make its sessions count as gone.
const tmuxList = `{ ` + tmuxCmd + ` list-sessions -F "#{session_name}" 2>/dev/null || ` +
	`! pkill -USR1 -u "$(id -u)" -f "^[^ ]*tmux -u -L jumpdeck " || { sleep 1; ` + tmuxCmd + ` list-sessions -F "#{session_name}" 2>/dev/null; }; }`

// tmuxHas is a script that exits 0 while the tmux session runs, 1 once it is gone, and 2 when that can't be told.
func tmuxHas(name string) string {
	return `l=$(` + tmuxList + `) || exit 2; printf "%s\n" "$l" | grep -qx ` + name + ` || exit 1`
}

var errTmuxStuck = errors.New("Jumpdeck's tmux server on the host does not answer")

// Commands print a mark before their output: the login shell's startup files may print first (.bashrc, config.fish).
const (
	probeMark = "jumpdeck-probe"
	tmuxMark  = "jumpdeck-tmux"
	agentMark = "jumpdeck-agent"
)

// Hash the embedded files once. Check their presence in the same probe so deleting a file repairs the install.
type shellFile struct {
	name string
	data []byte
}

var integration, shellSum, checkFiles = func() ([]shellFile, string, string) {
	var files []shellFile
	var check strings.Builder
	hash := sha256.New()
	err := fs.WalkDir(shellFiles, "shell", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := shellFiles.ReadFile(p)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(p, "shell/")
		files = append(files, shellFile{name, data})
		fmt.Fprintf(hash, "%s:%d:", name, len(data))
		hash.Write(data)
		fmt.Fprintf(&check, `[ -r "$d/%s" ] && `, name)
		return nil
	})
	if err != nil {
		panic(err)
	}
	return files, fmt.Sprintf("%x", hash.Sum(nil)), check.String()
}()

// After probeMark, the first seven lines are tmux version, shell, home, terminfo, machine, agent checksum, integration
// stamp. Session lists and successful probes follow in the same SSH command.
// No backslash pairs or single quotes inside: it is single-quoted for whatever the login shell is (fish too).
var probeScript = `v=$(` + tmuxBin + ` -V 2>/dev/null); s=${SHELL:-$(getent passwd "$(id -un)" 2>/dev/null | cut -d: -f7)}; t=0; ` +
	`for f in "$HOME"/.terminfo/*/tmux-256color /etc/terminfo/*/tmux-256color /lib/terminfo/*/tmux-256color ` +
	`/usr/share/terminfo/*/tmux-256color /usr/lib/terminfo/*/tmux-256color; do [ -e "$f" ] && t=1; done; ` +
	`infocmp tmux-256color >/dev/null 2>&1 && t=1; ` +
	`d="$HOME/.jumpdeck"; printf "%s\n" ` + probeMark + ` "$v" "$s" "$HOME" "$t" "$(uname -sm)" ` +
	`"$([ -f "$d/jumpdeck-agent" ] && cat "$d/jumpdeck-agent.sum" 2>/dev/null)" ` +
	`"$(` + checkFiles + `cat "$d/shell.sum" 2>/dev/null)"`

const sessionProbe = `; if [ -n "$v" ]; then ` + tmuxList + ` && echo tmux-ok; fi; ` +
	`[ -x "$d/jumpdeck-agent" ] && "$d/jumpdeck-agent" ls 2>/dev/null && echo agent-ok; :`

type remote struct {
	tmux   bool   // tmux >= 2.6
	agent  bool   // jumpdeck-agent installed and runs
	launch string // shell command line starting the integrated login shell
	note   string // why sessions can't be kept alive the way the host asks
}

var tmuxVersion = regexp.MustCompile(`(\d+)\.(\d+)`)

// prepare needs only one SSH command on a warm host, no SFTP. An error means plain shell, no integration.
func (m *Manager) prepare(ctx context.Context, client *ssh.Client, hostID int64, persist string) (remote, error) {
	script := probeScript
	if persist != "off" {
		script += sessionProbe
	}
	started := time.Now()
	out, err := output(ctx, client, "sh -c "+ShellQuote(script))
	if err != nil {
		return remote{}, fmt.Errorf("probe: %w", err)
	}
	_, body, found := strings.Cut(string(out), probeMark+"\n")
	f := strings.Split(body[:min(len(body), 1<<20)], "\n") // split, 16 MiB of short lines would fill the memory
	if !found || len(f) < 8 || !strings.HasPrefix(f[2], "/") {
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
	if persist == "off" { // promises to leave nothing on the host
		return remote{launch: sh + " -l"}, nil
	}
	// Expanded by the remote shell; no single quotes or backslashes so it survives being quoted again for tmux.
	switch path.Base(sh) {
	case "bash":
		r.launch = sh + ` --rcfile "$HOME/.jumpdeck/bashrc" -i`
	case "zsh":
		r.launch = `env "ZDOTDIR=$HOME/.jumpdeck/zsh" ` + sh + " -l"
	case "fish":
		r.launch = sh + ` -l -C "source ~/.jumpdeck/integration.fish"`
	case "sh", "ash", "dash":
		r.launch = `env "ENV=$HOME/.jumpdeck/shrc" ` + sh + " -i"
	default:
		r.launch = sh + " -l"
	}

	dir := home + "/.jumpdeck"
	stamp := shellSum + ":" + term
	if f[6] != stamp {
		progress.Step(ctx, "Installing shell integration")
		if _, err := output(ctx, client, "sh -c "+ShellQuote("mkdir -p "+ShellQuote(dir+"/zsh")+" && chmod 700 "+ShellQuote(dir))); err != nil {
			return remote{}, err
		}
		for _, file := range integration {
			data := file.data
			if file.name == "tmux.conf" {
				data = fmt.Appendf(bytes.Clone(data), "set -gq default-terminal %s\n", term)
			}
			if err := put(ctx, client, dir+"/"+file.name, data, 0o644); err != nil {
				return remote{}, err
			}
		}
		if err := put(ctx, client, dir+"/shell.sum", []byte(stamp), 0o600); err != nil {
			return remote{}, err
		}
	}
	alive := make(map[string]bool, len(f)-7)
	for _, name := range f[7:] {
		alive[name] = true
	}
	m.prune(hostID, started, alive)
	if persist == kindAgent {
		if err := m.installAgent(ctx, client, hostID, dir, f[4], f[5], alive["agent-ok"]); err != nil {
			slog.Warn("jumpdeck-agent unavailable", "host", hostID, "err", err)
			r.note = "Jumpdeck agent: " + err.Error()
		} else {
			r.agent = true
		}
	}
	if !r.agent && !r.tmux {
		why := "tmux not found"
		if ver != "" {
			why = ver + " is too old (2.6 or later needed)"
		}
		r.note = strings.TrimPrefix(r.note+"; "+why, "; ")
	}
	return r, nil
}

// put replaces name atomically, so a shell starting concurrently never reads half a file and a running agent
// keeps its old binary. A plain command, not SFTP: Dropbear (OpenWrt) usually has no SFTP server.
func put(ctx context.Context, client *ssh.Client, name string, data []byte, mode os.FileMode) error {
	tmp := ShellQuote(name + ".tmp-" + newID()[:8])
	// To cat, a connection that breaks off looks like the end of the file: check the size.
	script := fmt.Sprintf("umask 077 && cat > %[1]s && [ $(wc -c < %[1]s) -eq %[4]d ] && chmod %[2]o %[1]s && mv -f %[1]s %[3]s || { rm -f %[1]s; exit 1; }",
		tmp, mode, ShellQuote(name), len(data))
	_, err := runCmd(ctx, transferTimeout, client, "sh -c "+ShellQuote(script), bytes.NewReader(data))
	return err
}

// output runs cmd on its own channel. *ssh.ExitError means it ran and failed.
func output(ctx context.Context, client *ssh.Client, cmd string) ([]byte, error) {
	return runCmd(ctx, setupTimeout, client, cmd, nil)
}

func runCmd(ctx context.Context, timeout time.Duration, client *ssh.Client, cmd string, stdin io.Reader) ([]byte, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, sshpool.ErrSlow)
	defer cancel()
	return sshpool.Await(ctx, func() ([]byte, error) {
		ss, err := client.NewSession()
		if err != nil {
			return nil, err
		}
		defer ss.Close()
		defer context.AfterFunc(ctx, func() { ss.Close() })()
		var out, stderr sshpool.Output
		ss.Stdin, ss.Stdout, ss.Stderr = stdin, &out, &stderr
		err = ss.Run(cmd)
		if err != nil && len(stderr) != 0 {
			err = fmt.Errorf("%s: %w", strings.TrimSpace(string(stderr[:min(len(stderr), 1000)])), err)
		}
		return out, err
	})
}

// run is output on the host's pooled connection.
func (m *Manager) run(ctx context.Context, hostID int64, cmd string) ([]byte, error) {
	client, release, err := m.pool.Terminal(ctx, hostID)
	if err != nil {
		return nil, err
	}
	defer release()
	return output(ctx, client, cmd)
}

func tmuxName(id string) string { return "jd-" + id }

// tmuxGone reports whether the session's tmux session has ended; err means that could not be told.
func (m *Manager) tmuxGone(ctx context.Context, s *Session) (bool, error) {
	_, err := m.run(ctx, s.HostID, "sh -c "+ShellQuote(tmuxHas(tmuxName(s.ID))))
	if ee, ok := errors.AsType[*ssh.ExitError](err); ok {
		if ee.ExitStatus() == 1 {
			return true, nil
		}
		return false, errTmuxStuck
	}
	return false, err
}

// prune forgets the host's saved sessions that are gone (tmux server or agent crashed, host rebooted),
// so they stop showing as detached. Unstarted and attached sessions are left alone.
func (m *Manager) prune(hostID int64, started time.Time, alive map[string]bool) {
	var gone []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.HostID != hostID || !alive[s.Kind+"-ok"] {
			continue
		}
		s.mu.Lock()
		name := s.ID
		if s.Kind == kindTmux {
			name = tmuxName(s.ID)
		}
		if s.launch == "" && s.att == nil && len(s.viewers) == 0 && s.detachedAt.Before(started) && !alive[name] {
			gone = append(gone, s)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	for _, s := range gone {
		m.forget(s)
	}
}

// kill ends agent and tmux sessions on a host. An error means the host, or its tmux server, could not be asked.
func (m *Manager) kill(ctx context.Context, hostID int64, ss ...*Session) error {
	var tmux strings.Builder
	var ids []string
	for _, s := range ss {
		if s.Kind == kindAgent {
			ids = append(ids, s.ID)
			continue
		}
		tmux.WriteString(tmuxCmd + " kill-session -t " + tmuxName(s.ID) + " 2>/dev/null; ")
	}
	script := ""
	if len(ids) > 0 {
		script = agentCmd + " kill " + strings.Join(ids, " ") + " 2>/dev/null; "
	}
	if tmux.Len() > 0 {
		// kill-session fails the same way for a session that is gone and a server that doesn't answer; the list tells.
		script += tmuxList + " >/dev/null || exit 2; " + tmux.String()
	}
	_, err := m.run(ctx, hostID, "sh -c "+ShellQuote(script))
	if ee, ran := errors.AsType[*ssh.ExitError](err); ran {
		if tmux.Len() > 0 && ee.ExitStatus() == 2 {
			return errTmuxStuck
		}
		return nil // a session that was gone already
	}
	return err
}
