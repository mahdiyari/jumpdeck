//go:build linux

// Command jumpdeck-agent keeps Jumpdeck's shells alive on a host, in place of tmux. Each session is a background
// master owning the PTY and a scrollback ring, listening on ~/.jumpdeck/s/ID.sock. Jumpdeck attaches over SSH by
// running `attach`, a plain byte pipe to that socket, so terminal output reaches the browser untouched (images,
// OSC sequences, mouse) and the shell's exit status comes back. The frames are in internal/termio.
//
// Run by Jumpdeck:
//
//	jumpdeck-agent new ID COLS ROWS CWD COMMAND   attach, starting the session first if it is not running
//	jumpdeck-agent attach ID                      attach; exit status 3 if there is no such session
//	jumpdeck-agent ls                             print the running sessions
//	jumpdeck-agent kill ID...                     hang up sessions
package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mahdiyari/jumpdeck/internal/termio"
)

const (
	missing   = 3 // exit status of attach without a session
	killGrace = 5 * time.Second
)

var validID = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
	}
	cmd, args := args[0], args[1:]
	for i, a := range args {
		if (cmd != "new" && cmd != "master" || i == 0) && !validID.MatchString(a) {
			fatal(fmt.Errorf("bad session id %q", a))
		}
	}
	switch {
	case cmd == "new" && len(args) == 5:
		attach(args[0], args)
	case cmd == "attach" && len(args) == 1:
		attach(args[0], nil)
	case cmd == "master" && len(args) == 5:
		master(args)
	case cmd == "ls" && len(args) == 0:
		ls()
	case cmd == "kill":
		for _, id := range args {
			if c, err := net.Dial("unix", sockPath(id)); err == nil {
				termio.WriteFrame(c, termio.Hello, append([]byte{'k'}, termio.Size(0, 0)...))
				c.Close()
			}
		}
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: jumpdeck-agent new ID COLS ROWS CWD COMMAND | attach ID | ls | kill ID...")
	os.Exit(2)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "jumpdeck-agent:", err)
	os.Exit(1)
}

func sockDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		fatal(err)
	}
	return filepath.Join(home, ".jumpdeck", "s")
}

func sockPath(id string) string { return filepath.Join(sockDir(), id+".sock") }

// attach pipes stdin and stdout to the session's socket. With spec (new's arguments) it starts the session if needed.
func attach(id string, spec []string) {
	c, err := net.Dial("unix", sockPath(id))
	if err != nil && spec != nil {
		if err = spawn(spec); err == nil {
			c, err = net.Dial("unix", sockPath(id))
		}
	}
	if err != nil {
		if spec == nil && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)) {
			fmt.Fprintln(os.Stderr, "jumpdeck-agent: no such session")
			os.Exit(missing)
		}
		fatal(err)
	}
	go func() {
		io.Copy(c, os.Stdin)
		c.(*net.UnixConn).CloseWrite() // Jumpdeck hung up: the master drops this client
	}()
	io.Copy(os.Stdout, c)
}

// spawn starts the master in its own session and waits until it listens. The master closes fd 3 when ready,
// after writing an error to it if it failed.
func spawn(spec []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		w.Close()
		return err
	}
	// stdio on /dev/null: the SSH channel must end when this attach does, not when the master does.
	cmd := exec.Command(exe, append([]string{"master"}, spec...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, null, null
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	w.Close()
	null.Close()
	if err != nil {
		return err
	}
	cmd.Process.Release()
	msg, _ := io.ReadAll(r)
	if len(msg) > 0 {
		return errors.New(string(msg))
	}
	return nil
}

type session struct {
	pty   *os.File
	pid   int
	mu    sync.Mutex
	ring  termio.Ring
	modes termio.Modes
	cur   *client
}

type frame struct {
	typ byte
	p   []byte
}

type client struct {
	conn net.Conn
	out  chan frame
	gone chan struct{}
	once sync.Once
}

func (c *client) end() {
	c.once.Do(func() {
		close(c.gone)
		c.conn.Close()
	})
}

func (c *client) send(f frame) {
	select {
	case c.out <- f:
	case <-c.gone:
	}
}

func master(spec []string) {
	ready := os.NewFile(3, "ready")
	syscall.CloseOnExec(3) // else the shell inherits it and spawn waits for the shell to exit
	fail := func(err error) {
		ready.WriteString(err.Error())
		os.Exit(1)
	}
	id, cwd, command := spec[0], spec[3], spec[4]
	cols, _ := strconv.Atoi(spec[1])
	rows, _ := strconv.Atoi(spec[2])
	if cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	if err := os.MkdirAll(sockDir(), 0o700); err != nil {
		fail(err)
	}
	ln, err := listen(sockPath(id))
	if errors.Is(err, errRunning) {
		ready.Close() // a concurrent new won: attach to that one
		return
	}
	if err != nil {
		fail(err)
	}

	ptm, tty, err := openPTY(cols, rows)
	if err != nil {
		fail(err)
	}
	shell := exec.Command("/bin/sh", "-c", "exec "+command)
	shell.Stdin, shell.Stdout, shell.Stderr = tty, tty, tty
	shell.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	shell.Dir, _ = os.UserHomeDir()
	if st, err := os.Stat(cwd); cwd != "" && err == nil && st.IsDir() {
		shell.Dir = cwd
	}
	shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	err = shell.Start()
	tty.Close()
	if err != nil {
		fail(err)
	}
	ready.Close()

	s := &session{pty: ptm, pid: shell.Process.Pid}
	outDone := make(chan struct{})
	go s.pump(outDone)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()

	shell.Wait()
	ln.Close() // removes the socket: from now on the session is gone for new attaches
	// Background jobs may still hold the terminal open; don't wait on them for long.
	select {
	case <-outDone:
	case <-time.After(time.Second):
		ptm.Close()
		<-outDone
	}
	s.mu.Lock()
	c := s.cur
	s.mu.Unlock()
	if c != nil {
		c.send(frame{termio.Exit, binary.BigEndian.AppendUint32(nil, uint32(int32(exitStatus(shell.ProcessState))))})
		select {
		case <-c.gone:
		case <-time.After(killGrace):
		}
	}
}

var errRunning = errors.New("session already running")

// listen binds the session socket, replacing a stale one left by a master that died.
func listen(path string) (net.Listener, error) {
	ln, err := net.Listen("unix", path)
	if errors.Is(err, syscall.EADDRINUSE) {
		if c, derr := net.Dial("unix", path); derr == nil {
			c.Close()
			return nil, errRunning
		}
		os.Remove(path)
		ln, err = net.Listen("unix", path)
	}
	return ln, err
}

func exitStatus(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// pump copies terminal output into the ring and to the client. Blocking on a slow client stops reading the
// PTY, which throttles the shell instead of buffering here.
func (s *session) pump(done chan struct{}) {
	defer close(done)
	buf := make([]byte, 32<<10)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			s.mu.Lock()
			s.ring.Write(chunk)
			s.modes.Feed(chunk)
			c := s.cur
			s.mu.Unlock()
			if c != nil {
				c.send(frame{termio.Output, chunk})
			}
		}
		if err != nil {
			return
		}
	}
}

// serve handles one connection: a kill request, or a client that replaces the attached one.
func (s *session) serve(conn net.Conn) {
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	typ, p, err := termio.ReadFrame(br)
	if err != nil || typ != termio.Hello || len(p) != 5 {
		conn.Close() // e.g. ls checking that the socket is alive
		return
	}
	conn.SetReadDeadline(time.Time{})
	if p[0] == 'k' {
		conn.Close()
		syscall.Kill(-s.pid, syscall.SIGHUP)
		time.AfterFunc(killGrace, func() { syscall.Kill(-s.pid, syscall.SIGKILL) })
		return
	}
	if cols, rows, ok := termio.ParseSize(p[1:]); ok {
		s.resize(cols, rows)
	}

	c := &client{conn: conn, out: make(chan frame, 16), gone: make(chan struct{})}
	s.mu.Lock()
	if old := s.cur; old != nil {
		old.end()
	}
	s.cur = c
	replay := append(s.ring.Bytes(), s.modes.Restore()...)
	alt := byte(0)
	if s.modes.Alt {
		alt = 1
	}
	s.mu.Unlock()
	defer s.drop(c)
	go s.read(c, br)

	for len(replay) > 0 {
		n := min(len(replay), 32<<10)
		if termio.WriteFrame(conn, termio.Output, replay[:n]) != nil {
			return
		}
		replay = replay[n:]
	}
	if termio.WriteFrame(conn, termio.Ready, []byte{alt}) != nil {
		return
	}
	for {
		select {
		case f := <-c.out:
			if termio.WriteFrame(conn, f.typ, f.p) != nil || f.typ == termio.Exit {
				return
			}
		case <-c.gone:
			return
		}
	}
}

func (s *session) read(c *client, br *bufio.Reader) {
	defer s.drop(c)
	for {
		typ, p, err := termio.ReadFrame(br)
		if err != nil {
			return
		}
		switch typ {
		case termio.Input:
			s.pty.Write(p) // fails only once the shell is gone; the exit frame follows
		case termio.Resize:
			if cols, rows, ok := termio.ParseSize(p); ok {
				s.resize(cols, rows)
			}
		}
	}
}

func (s *session) drop(c *client) {
	s.mu.Lock()
	if s.cur == c {
		s.cur = nil
	}
	s.mu.Unlock()
	c.end()
}

func (s *session) resize(cols, rows int) {
	control(s.pty, func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
	})
}

// control runs fn on f's descriptor without taking it out of the poller (f.Fd would), so Close still
// interrupts a blocked Read.
func control(f *os.File, fn func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(int(fd)) }); err != nil {
		return err
	}
	return ferr
}

func openPTY(cols, rows int) (ptm, tty *os.File, err error) {
	ptm, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var n int
	err = control(ptm, func(fd int) error {
		if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
			return err
		}
		var err error
		if n, err = unix.IoctlGetInt(fd, unix.TIOCGPTN); err != nil {
			return err
		}
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
	})
	if err == nil {
		tty, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	}
	if err == nil {
		// IUTF8: the line editor erases whole UTF-8 characters, as over ssh.
		var t *unix.Termios
		if t, err = unix.IoctlGetTermios(int(tty.Fd()), unix.TCGETS); err == nil {
			t.Iflag |= unix.IUTF8
			err = unix.IoctlSetTermios(int(tty.Fd()), unix.TCSETS, t)
		}
	}
	if err != nil {
		ptm.Close()
		if tty != nil {
			tty.Close()
		}
		return nil, nil, fmt.Errorf("pty: %w", err)
	}
	return ptm, tty, nil
}

// ls prints the sessions whose master answers, and removes sockets left by masters that died.
func ls() {
	names, _ := filepath.Glob(filepath.Join(sockDir(), "*.sock"))
	for _, n := range names {
		c, err := net.Dial("unix", n)
		if err != nil {
			if errors.Is(err, syscall.ECONNREFUSED) {
				os.Remove(n)
			}
			continue
		}
		c.Close()
		fmt.Println(strings.TrimSuffix(filepath.Base(n), ".sock"))
	}
}
