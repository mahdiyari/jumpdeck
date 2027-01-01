// Package sshpool multiplexes SSH connections per host, adding capacity for busy terminal workspaces.
package sshpool

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/vault"
)

const (
	keepaliveEvery = 15 * time.Second
	idleClose      = 5 * time.Minute
	dialTimeout    = 20 * time.Second
	maxJumpDepth   = 5
)

type backgroundKey struct{}

// Background marks polling and automatic reconnects. During the host's retry delay, new dials
// return the last error instead. Explicit user actions can still connect immediately.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// HostKeyError is returned when a host key is unknown or differs from the trusted one.
type HostKeyError struct {
	Kind             string `json:"kind"` // "unknown" | "changed"
	Host             string `json:"host"`
	Port             int    `json:"port"`
	KeyType          string `json:"keyType"`
	Key              string `json:"key"`
	Fingerprint      string `json:"fingerprint"`
	KnownFingerprint string `json:"knownFingerprint,omitempty"`
}

func (e *HostKeyError) Error() string {
	return fmt.Sprintf("host key %s for %s:%d (%s)", e.Kind, e.Host, e.Port, e.Fingerprint)
}

// ErrSlow is what the user reads instead of "context deadline exceeded".
var ErrSlow = errors.New("the host did not answer in time")

// Await returns fn's result, or the cause of ctx's end if that comes first. Closing an SSH channel only asks the host
// to end it, so a command stuck there would hold its caller. fn is then left behind until the host or connection ends.
func Await[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := fn()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var none T
		return none, context.Cause(ctx)
	}
}

// Output keeps the first 16 MiB a command prints, so a broken or hostile host can't fill the memory.
// Not a bytes.Buffer: its ReadFrom would get around the limit.
type Output []byte

func (o *Output) Write(p []byte) (int, error) {
	*o = append(*o, p[:min(len(p), 16<<20-len(*o))]...)
	return len(p), nil
}

type Pool struct {
	st *store.Store
	v  *vault.Vault

	mu    sync.Mutex
	conns map[connKey]*conn
	fails map[int64]retry
}

type connKey struct {
	hostID int64
	slot   int // zero is also used for SFTP, metrics, tunnels and jump hosts
}

type retry struct {
	at   time.Time
	wait time.Duration
	err  error
}

// NetworkFailure only recognizes definite network errors, not a refused login or a missing SSH agent.
func NetworkFailure(err error) bool {
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Net != "tcp" {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH)
}

func retryDelay(wait time.Duration, err error) time.Duration {
	if NetworkFailure(err) {
		return min(max(2*wait, time.Second), 10*time.Second)
	}
	// Assume other failures could count against fail2ban: four attempts in the first ten minutes.
	return min(max(2*wait, time.Minute), 10*time.Minute)
}

type conn struct {
	ready  chan struct{} // closed once dialing finished
	done   chan struct{} // closed when the SSH connection ends
	err    error
	client *ssh.Client
	refs   int
	terms  int
	last   time.Time

	sftpMu   sync.Mutex
	sftp     *sftp.Client
	sudo     *sftp.Client // sftp-server run as root through sudo
	sudoPass string       // what sudo took, kept with the connection (memory only) for sudo commands
}

func New(st *store.Store, v *vault.Vault) *Pool {
	p := &Pool{st: st, v: v, conns: map[connKey]*conn{}, fails: map[int64]retry{}}
	go p.janitor()
	return p
}

// Get returns a shared client for the host. Call release when done with it.
func (p *Pool) Get(ctx context.Context, hostID int64) (*ssh.Client, func(), error) {
	c, release, err := p.get(ctx, hostID, false)
	if err != nil {
		return nil, nil, err
	}
	return c.client, release, nil
}

// Tunnel also reports when the shared transport ends, so listeners don't need their own SSH waiters.
func (p *Pool) Tunnel(ctx context.Context, hostID int64) (*ssh.Client, <-chan struct{}, func(), error) {
	c, release, err := p.get(ctx, hostID, false)
	if err != nil {
		return nil, nil, nil, err
	}
	return c.client, c.done, release, nil
}

// Terminal reserves one SSH session channel until release, including during setup and teardown.
func (p *Pool) Terminal(ctx context.Context, hostID int64) (*ssh.Client, func(), error) {
	c, release, err := p.get(ctx, hostID, true)
	if err != nil {
		return nil, nil, err
	}
	return c.client, release, nil
}

// errNoSFTP: the host's SSH server has no SFTP server to start.
var errNoSFTP = errors.New("the host has no SFTP server, which Files needs. On OpenWrt: opkg update && opkg install openssh-sftp-server (25.12 and later: apk add openssh-sftp-server)")

// SFTP returns the host's shared SFTP client.
func (p *Pool) SFTP(ctx context.Context, hostID int64) (*sftp.Client, func(), error) {
	c, release, err := p.get(ctx, hostID, false)
	if err != nil {
		return nil, nil, err
	}
	c.sftpMu.Lock()
	defer c.sftpMu.Unlock()
	if c.sftp == nil {
		c.sftp, err = startSFTP(ctx, func() (*sftp.Client, error) {
			return sftp.NewClient(c.client, sftp.UseConcurrentWrites(true))
		})
		if err != nil {
			slog.Info("sftp did not start", "host", hostID, "err", err)
			switch {
			case strings.Contains(err.Error(), "packet too long"):
				// sshd starts sftp-server through the login shell, whose output then comes first
				err = errors.New("SFTP failed: the shell's startup files (.bashrc, config.fish, …) print text, which breaks it. Print only in interactive shells")
			case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(err.Error(), "subsystem request failed"):
				// The connection still opens sessions, so it was SFTP that would not start (Dropbear without
				// sftp-server refuses the subsystem or closes it at once).
				if ss, serr := c.client.NewSession(); serr == nil {
					ss.Close()
					err = errNoSFTP
					break
				}
				fallthrough
			default:
				err = fmt.Errorf("sftp: %w", err)
			}
			release()
			return nil, nil, err
		}
		go c.forget(&c.sftp, c.sftp)
	}
	return c.sftp, release, nil
}

// startSFTP bounds the SFTP handshake: every file request for the host waits behind it.
func startSFTP(ctx context.Context, start func() (*sftp.Client, error)) (*sftp.Client, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, dialTimeout, ErrSlow)
	defer cancel()
	return Await(ctx, func() (*sftp.Client, error) {
		sc, err := start()
		if err == nil && ctx.Err() != nil { // too late, nobody will use it
			sc.Close()
			return nil, context.Cause(ctx)
		}
		return sc, err
	})
}

// forget drops an SFTP client once its server exits, so the next request starts a new one.
func (c *conn) forget(slot **sftp.Client, sc *sftp.Client) {
	sc.Wait()
	c.sftpMu.Lock()
	if *slot == sc {
		*slot = nil
	}
	c.sftpMu.Unlock()
}

// ErrSudoPassword: sudo on the host wants a password, and none or a wrong one was given.
var ErrSudoPassword = errors.New("sudo password required")

// SudoSFTP returns the host's SFTP client that works as root, through sudo. With password "" it uses the client or
// password from before on this connection; a new password replaces them.
func (p *Pool) SudoSFTP(ctx context.Context, hostID int64, password string) (*sftp.Client, func(), error) {
	c, release, err := p.get(ctx, hostID, false)
	if err != nil {
		return nil, nil, err
	}
	c.sftpMu.Lock()
	defer c.sftpMu.Unlock()
	if c.sudo != nil && password == "" {
		return c.sudo, release, nil
	}
	if password == "" {
		password = c.sudoPass
	}
	sc, err := startSudo(ctx, c.client, password)
	if err != nil {
		release()
		return nil, nil, err
	}
	if c.sudo != nil {
		c.sudo.Close()
	}
	c.sudo, c.sudoPass = sc, password
	go c.forget(&c.sudo, sc)
	return sc, release, nil
}

// Sudo is how to run a command as root on the host: the sudo prefix, and what goes to its stdin (the password).
func (p *Pool) Sudo(hostID int64) (prefix, stdin string) {
	p.mu.Lock()
	c := p.conns[connKey{hostID: hostID}]
	p.mu.Unlock()
	if c == nil {
		return sudoCmd, ""
	}
	c.sftpMu.Lock()
	defer c.sftpMu.Unlock()
	if c.sudoPass == "" {
		return sudoCmd, ""
	}
	return sudoPassCmd, c.sudoPass + "\n"
}

// English messages whatever the host's language: startSudo reads them.
const (
	sudoCmd     = "env LC_ALL=C sudo -n -- "
	sudoPassCmd = "env LC_ALL=C sudo -S -p '' -- "
)

// sftpServer finds and runs the host's sftp-server, saying sftpReady first so the caller knows sudo let it through.
const sftpServer = `for p in /usr/lib/openssh/sftp-server /usr/libexec/openssh/sftp-server /usr/lib/ssh/sftp-server ` +
	`/usr/libexec/sftp-server /usr/lib/sftp-server /usr/sbin/sftp-server; do ` +
	`[ -x "$p" ] && echo ` + sftpReady + ` && exec "$p"; done; echo "no sftp-server found on the host" >&2; exit 127`

const sftpReady = "jumpdeck-sftp"

func startSudo(ctx context.Context, client *ssh.Client, password string) (*sftp.Client, error) {
	ss, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	stdin, err := ss.StdinPipe()
	if err != nil {
		ss.Close()
		return nil, err
	}
	stdout, err := ss.StdoutPipe()
	if err != nil {
		ss.Close()
		return nil, err
	}
	stderr, err := ss.StderrPipe()
	if err != nil {
		ss.Close()
		return nil, err
	}
	sudo := sudoCmd
	if password != "" {
		sudo = sudoPassCmd
	}
	if err := ss.Start(sudo + "sh -c '" + sftpServer + "'"); err != nil {
		ss.Close()
		return nil, err
	}
	if password != "" {
		io.WriteString(stdin, password+"\n")
	}
	// The verdict: sftpReady on stdout, or sudo complaining on stderr (a wrong password makes sudo wait for another try).
	verdict := make(chan error, 2)
	out := bufio.NewReaderSize(stdout, 64<<10) // the longest line before the verdict
	go func() {
		// Lines before it come from the login shell's startup files.
		for {
			line, err := out.ReadSlice('\n')
			if bytes.HasSuffix(line, []byte(sftpReady+"\n")) {
				verdict <- nil
				return
			}
			if err != nil {
				verdict <- err
				return
			}
		}
	}()
	var mu sync.Mutex
	var msg strings.Builder
	errDone := make(chan struct{})
	wantsPassword := func(l string) bool {
		return strings.Contains(l, "password is required") || strings.Contains(l, "try again") || strings.Contains(l, "incorrect password") ||
			strings.Contains(l, "authentication is required") // sudo-rs, Ubuntu's sudo since 25.10
	}
	go func() {
		defer close(errDone)
		sn := bufio.NewScanner(stderr)
		for sn.Scan() {
			l := sn.Text()
			mu.Lock()
			msg.WriteString(l + "\n")
			mu.Unlock()
			if wantsPassword(l) {
				select {
				case verdict <- ErrSudoPassword:
				default: // sudo says it again; the first one decided
				}
			}
		}
	}()
	select {
	case err = <-verdict:
	case <-time.After(15 * time.Second):
		err = errors.New("sudo did not answer")
	}
	if err != nil {
		ss.Close()
		// sudo may have exited (stdout ended) before its reason was read
		select {
		case <-errDone:
		case <-time.After(time.Second):
		}
		mu.Lock()
		m := strings.TrimSpace(msg.String())
		mu.Unlock()
		if errors.Is(err, ErrSudoPassword) || wantsPassword(m) {
			return nil, ErrSudoPassword
		}
		if m != "" {
			return nil, errors.New(m)
		}
		return nil, fmt.Errorf("sudo: %w", err)
	}
	sc, err := startSFTP(ctx, func() (*sftp.Client, error) { return sftp.NewClientPipe(out, stdin) })
	if err != nil {
		ss.Close()
		return nil, fmt.Errorf("sudo sftp: %w", err)
	}
	go func() {
		sc.Wait()
		ss.Close()
	}()
	return sc, nil
}

func (p *Pool) get(ctx context.Context, hostID int64, terminal bool) (*conn, func(), error) {
	automatic := ctx.Value(backgroundKey{}) != nil
	p.mu.Lock()
	key := connKey{hostID: hostID}
	c := p.conns[key]
	// OpenSSH defaults to ten sessions. Leave room for both SFTP clients, metrics and an exec.
	for terminal && c != nil && c.terms >= 6 {
		// A workspace restore must not race ahead of a pending login and fail once per slot.
		if automatic && c.client == nil {
			p.mu.Unlock()
			select {
			case <-c.ready:
				if c.err != nil {
					return nil, nil, c.err
				}
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			p.mu.Lock()
			c = p.conns[key]
			continue
		}
		key.slot++
		c = p.conns[key]
	}
	if f, ok := p.fails[hostID]; ok && c == nil && automatic && time.Now().Before(f.at) {
		p.mu.Unlock()
		return nil, nil, f.err
	}
	dialer := c == nil
	if dialer {
		c = &conn{ready: make(chan struct{})}
		p.conns[key] = c
	}
	if terminal {
		c.terms++
	}
	c.refs++
	p.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			p.mu.Lock()
			c.refs--
			if terminal {
				c.terms--
			}
			c.last = time.Now()
			p.mu.Unlock()
		})
	}

	if dialer {
		// Detached from the caller's cancellation (other waiters share this dial), but it reports its progress.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dialTimeout)
		client, err := p.dial(dctx, hostID)
		cancel()
		p.mu.Lock()
		// Settings may have changed while dialing. Never publish that client or evict its replacement.
		if p.conns[key] != c {
			p.mu.Unlock()
			if client != nil {
				client.Close()
			}
			c.err = errors.New("SSH settings changed while connecting")
			close(c.ready)
			release()
			return nil, nil, c.err
		}
		c.client, c.err, c.last = client, err, time.Now()
		if err != nil {
			delete(p.conns, key)
			f := p.fails[hostID]
			f.wait = retryDelay(f.wait, err)
			f.at, f.err = c.last.Add(f.wait), err
			p.fails[hostID] = f
		} else {
			c.done = make(chan struct{})
			delete(p.fails, hostID)
		}
		p.mu.Unlock()
		close(c.ready)
		if err == nil {
			go p.watch(key, c)
		}
	}

	select {
	case <-c.ready:
	case <-ctx.Done():
		release()
		return nil, nil, ctx.Err()
	}
	if c.err != nil {
		release()
		return nil, nil, c.err
	}
	return c, release, nil
}

func (p *Pool) watch(key connKey, c *conn) {
	done := c.done
	go func() {
		t := time.NewTicker(keepaliveEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				ok := make(chan error, 1)
				go func() { _, _, err := c.client.SendRequest("keepalive@openssh.com", true, nil); ok <- err }()
				select {
				case err := <-ok:
					if err == nil {
						continue
					}
				case <-time.After(10 * time.Second):
				case <-done:
					return
				}
				c.client.Close()
				return
			}
		}
	}()
	c.client.Wait()
	close(done)
	p.mu.Lock()
	if p.conns[key] == c {
		delete(p.conns, key)
	}
	p.mu.Unlock()
	c.sftpMu.Lock()
	if c.sftp != nil {
		c.sftp.Close()
	}
	if c.sudo != nil {
		c.sudo.Close()
	}
	c.sudoPass = ""
	c.sftpMu.Unlock()
}

func (p *Pool) janitor() {
	for range time.Tick(30 * time.Second) {
		p.mu.Lock()
		for _, c := range p.conns {
			if c.client != nil && c.refs == 0 && time.Since(c.last) > idleClose {
				c.client.Close() // watch() removes it
			}
		}
		p.mu.Unlock()
	}
}

// State is the sidebar dot: disconnected | connecting | connected.
func (p *Pool) State(hostID int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.conns[connKey{hostID: hostID}]; c != nil && c.client != nil {
		return "connected"
	}
	state := "disconnected"
	for key, c := range p.conns {
		if key.hostID == hostID {
			if c.client != nil {
				return "connected"
			}
			state = "connecting"
		}
	}
	return state
}

// Close evicts every slot before disconnecting so a reconnect must use the new settings.
func (p *Pool) Close(hostIDs ...int64) {
	if len(hostIDs) == 0 {
		return
	}
	p.mu.Lock()
	var clients []*ssh.Client
	for key, c := range p.conns {
		if slices.Contains(hostIDs, key.hostID) {
			delete(p.conns, key)
			if c.client != nil {
				clients = append(clients, c.client)
			}
		}
	}
	for _, id := range hostIDs {
		delete(p.fails, id)
	}
	p.mu.Unlock()
	for _, client := range clients {
		client.Close()
	}
}

// Route resolves the destination and its jump hosts, nearest to the destination first.
func (p *Pool) Route(h store.Host) ([]store.Host, error) {
	route := []store.Host{h}
	for id := h.JumpHostID; id != nil; {
		for i := range route {
			if route[i].ID == *id {
				return nil, errors.New("jump host chain contains a loop")
			}
		}
		if len(route) > maxJumpDepth {
			return nil, fmt.Errorf("at most %d jump hosts allowed", maxJumpDepth)
		}
		jh, err := p.st.Host(*id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, errors.New("unknown jump host")
		}
		if err != nil {
			return nil, fmt.Errorf("jump host: %w", err)
		}
		route = append(route, jh)
		id = jh.JumpHostID
	}
	return route, nil
}

// Test authenticates over a private route without opening a session or touching pooled clients.
func (p *Pool) Test(ctx context.Context, route []store.Host) error {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var jump *ssh.Client
	for i, h := range slices.Backward(route) {
		client, err := p.connect(ctx, h, jump)
		if err != nil {
			if i > 0 {
				return fmt.Errorf("jump host %s: %w", h.Name, err)
			}
			return err
		}
		if jump == nil && i > 0 {
			// Closing the outer transport interrupts even a blocked forwarded channel.
			stop := context.AfterFunc(ctx, func() { client.Close() })
			defer stop()
		}
		defer client.Close()
		jump = client
	}
	return ctx.Err()
}

func (p *Pool) dial(ctx context.Context, hostID int64) (*ssh.Client, error) {
	h, err := p.st.Host(hostID)
	if err != nil {
		return nil, err
	}
	if h.JumpHostID == nil {
		return p.connect(ctx, h, nil)
	}
	// A loop would make Get wait on its own in-flight dial.
	route, err := p.Route(h)
	if err != nil {
		return nil, err
	}
	progress.Step(ctx, "Connecting through %s", route[1].Name)
	jump, release, err := p.Get(ctx, *h.JumpHostID)
	if err != nil {
		return nil, fmt.Errorf("jump host: %w", err)
	}
	client, err := p.connect(ctx, h, jump)
	if err != nil {
		release()
		return nil, err
	}
	go func() { client.Wait(); release() }()
	return client, nil
}

func (p *Pool) connect(ctx context.Context, h store.Host, jump *ssh.Client) (*ssh.Client, error) {
	cfg, cleanup, err := p.config(ctx, h)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	addr := net.JoinHostPort(h.Hostname, strconv.Itoa(h.Port))
	progress.Step(ctx, "Connecting to %s@%s", h.Username, addr)
	var nc net.Conn
	if jump != nil {
		if nc, err = jump.DialContext(ctx, "tcp", addr); err != nil {
			return nil, fmt.Errorf("via jump host: %w", err)
		}
	} else {
		var d net.Dialer
		if nc, err = d.DialContext(ctx, "tcp", addr); err != nil {
			return nil, err
		}
	}
	progress.Step(ctx, "Logging in")
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	cc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if !stop() {
		return nil, ctx.Err()
	}
	if err != nil {
		nc.Close()
		var hk *HostKeyError
		if errors.As(err, &hk) {
			return nil, hk
		}
		// x/crypto words a refused password as "unexpected message type 51" when the server then refuses
		// keyboard-interactive too.
		if s := err.Error(); strings.Contains(s, "unable to authenticate") || strings.Contains(s, "unexpected message type 51") {
			return nil, fmt.Errorf("%s@%s refused the login: wrong username or credential, or the server doesn't allow this way of logging in",
				h.Username, h.Hostname)
		}
		return nil, err
	}
	slog.Info("ssh connected", "host", h.Name, "addr", addr)
	return ssh.NewClient(cc, chans, reqs), nil
}

func (p *Pool) config(ctx context.Context, h store.Host) (*ssh.ClientConfig, func(), error) {
	cfg := &ssh.ClientConfig{
		User:            h.Username,
		HostKeyCallback: p.hostKeyCallback(h.Hostname, h.Port),
		Timeout:         dialTimeout,
	}
	if k, err := p.st.KnownHost(h.Hostname, h.Port); err == nil {
		// Ask for the key type we trust, so a server with several keys stays consistent.
		cfg.HostKeyAlgorithms = algosFor(k.KeyType)
	}
	cleanup := func() {}
	switch h.Auth {
	case "agent":
		sock := os.Getenv("SSH_AUTH_SOCK")
		if sock == "" {
			return nil, nil, errors.New("no SSH agent available (SSH_AUTH_SOCK not set); use a credential")
		}
		var d net.Dialer
		ac, err := d.DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, nil, fmt.Errorf("SSH agent unreachable; use a credential (%w)", err)
		}
		stop := context.AfterFunc(ctx, func() { ac.Close() })
		cleanup = func() {
			if stop() {
				ac.Close()
			}
		}
		cfg.Auth = []ssh.AuthMethod{ssh.PublicKeysCallback(agent.NewClient(ac).Signers)}
	case "credential":
		if h.CredentialID == nil {
			return nil, nil, errors.New("host has no credential")
		}
		cred, err := p.st.Credential(*h.CredentialID)
		if err != nil {
			return nil, nil, fmt.Errorf("credential: %w", err)
		}
		secret, err := p.v.Open(cred.SecretEnc)
		if err != nil {
			return nil, nil, err
		}
		if cred.Kind == "key" {
			signer, err := ssh.ParsePrivateKey(secret)
			if err != nil {
				return nil, nil, fmt.Errorf("credential key: %w", err)
			}
			cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
		} else {
			pw := string(secret)
			cfg.Auth = []ssh.AuthMethod{
				ssh.Password(pw),
				ssh.KeyboardInteractive(func(_, _ string, qs []string, echos []bool) ([]string, error) {
					ans := make([]string, len(qs))
					for i := range qs {
						if !echos[i] {
							ans[i] = pw
						}
					}
					return ans, nil
				}),
			}
		}
	default:
		return nil, nil, fmt.Errorf("unknown auth %q", h.Auth)
	}
	return cfg, cleanup, nil
}

func algosFor(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}

func (p *Pool) hostKeyCallback(host string, port int) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		e := &HostKeyError{
			Host:        host,
			Port:        port,
			KeyType:     key.Type(),
			Key:         base64.StdEncoding.EncodeToString(key.Marshal()),
			Fingerprint: ssh.FingerprintSHA256(key),
		}
		k, err := p.st.KnownHost(host, port)
		if errors.Is(err, store.ErrNotFound) {
			e.Kind = "unknown"
			return e
		}
		if err != nil {
			return err
		}
		if k.KeyType != e.KeyType || subtle.ConstantTimeCompare([]byte(k.KeyB64), []byte(e.Key)) != 1 {
			e.Kind = "changed"
			e.KnownFingerprint = k.Fingerprint
			return e
		}
		return nil
	}
}

// Trust records a host key the user confirmed. It refuses to overwrite a different key.
func (p *Pool) Trust(host string, port int, keyType, keyB64 string) error {
	raw, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		return err
	}
	key, err := ssh.ParsePublicKey(raw)
	if err != nil {
		return err
	}
	if key.Type() != keyType {
		return errors.New("key type mismatch")
	}
	if k, err := p.st.KnownHost(host, port); err == nil && k.KeyB64 != keyB64 {
		return &HostKeyError{Kind: "changed", Host: host, Port: port, KeyType: keyType, Key: keyB64,
			Fingerprint: ssh.FingerprintSHA256(key), KnownFingerprint: k.Fingerprint}
	}
	return p.st.AddKnownHost(store.KnownHost{Host: host, Port: port, KeyType: keyType, KeyB64: keyB64,
		Fingerprint: ssh.FingerprintSHA256(key)})
}
