//! The master: one background process per session. It owns the PTY and the shell, keeps the replay state and
//! serves one attached client at a time on the session socket; a new client replaces the old one.

use std::fmt::Display;
use std::fs::{self, File};
use std::io::{self, BufReader, Read, Write};
use std::net::Shutdown;
use std::os::fd::FromRawFd;
use std::os::unix::fs::DirBuilderExt;
use std::os::unix::net::{UnixListener, UnixStream};
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{self, SyncSender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use crate::frame::{self, EXIT, HELLO, INPUT, OUTPUT, READY, RESIZE};
use crate::pty;
use crate::replay::{Modes, Ring};

const KILL_GRACE: Duration = Duration::from_secs(5);

struct Session {
    pty: File,
    pid: i32,
    state: Mutex<State>,
}

#[derive(Default)]
struct State {
    ring: Ring,
    modes: Modes,
    cur: Option<Client>,
}

struct Client {
    id: u64,
    tx: SyncSender<(u8, Vec<u8>)>, // to the client's writer; bounded, so a slow client throttles the shell
    conn: UnixStream,
}

/// `master ID COLS ROWS CWD COMMAND`, started by `new` with fd 3 as the ready pipe: closed once listening, after
/// an error message if starting failed.
pub fn run(spec: &[String]) -> ! {
    // SAFETY: fd 3 is the ready pipe handed over by spawn(); nothing else here owns it.
    let mut ready = unsafe { File::from_raw_fd(3) };
    // Close-on-exec, else the shell inherits it and spawn() waits for the shell to exit.
    unsafe { libc::fcntl(3, libc::F_SETFD, libc::FD_CLOEXEC) };
    let mut fail = |e: &dyn Display| -> ! {
        let _ = write!(ready, "{e}");
        std::process::exit(1)
    };
    let [id, cols, rows, cwd, command] = spec else { fail(&"bad arguments") };
    let (cols, rows) = match (cols.parse(), rows.parse()) {
        (Ok(c), Ok(r)) if c > 0 && r > 0 => (c, r),
        _ => (80, 24),
    };
    let dir = crate::sock_dir();
    if let Err(e) = fs::DirBuilder::new().recursive(true).mode(0o700).create(&dir) {
        fail(&e)
    }
    let path = dir.join(format!("{id}.sock"));
    let listener = match listen(&path) {
        Ok(Some(l)) => l,
        Ok(None) => std::process::exit(0), // a concurrent `new` won: the attach joins that one
        Err(e) => fail(&e),
    };

    let (master, tty) = pty::open(cols, rows).unwrap_or_else(|e| fail(&e));
    let home = std::env::var_os("HOME").unwrap_or_default();
    let mut shell = Command::new("/bin/sh");
    shell.arg("-c").arg(format!("exec {command}")).env("TERM", "xterm-256color").env("COLORTERM", "truecolor");
    shell.current_dir(if !cwd.is_empty() && Path::new(cwd).is_dir() { cwd.as_ref() } else { Path::new(&home) });
    // Stdio::from takes ownership of an fd: stdin, stdout and stderr each get their own copy.
    let stdio = |tty: &File| tty.try_clone().map(Stdio::from);
    match (stdio(&tty), stdio(&tty), stdio(&tty)) {
        (Ok(i), Ok(o), Ok(e)) => shell.stdin(i).stdout(o).stderr(e),
        _ => fail(&"pty: cannot duplicate the terminal"),
    };
    // SAFETY: only async-signal-safe calls between fork and exec.
    unsafe {
        shell.pre_exec(|| {
            pty::check(libc::setsid())?;
            pty::check(libc::ioctl(0, libc::TIOCSCTTY, 0))?;
            Ok(())
        });
    }
    let mut child = shell.spawn().unwrap_or_else(|e| fail(&e));
    drop((shell, tty)); // our copies of the terminal: the PTY hangs up once the shell's are gone
    drop(ready);

    let s = Arc::new(Session { pty: master, pid: child.id() as i32, state: Mutex::default() });
    let (done_tx, done_rx) = mpsc::channel();
    {
        let s = s.clone();
        thread::spawn(move || pump(&s, done_tx));
    }
    {
        let s = s.clone();
        thread::spawn(move || {
            let ids = AtomicU64::new(0);
            for conn in listener.incoming().flatten() {
                let (s, id) = (s.clone(), ids.fetch_add(1, Ordering::Relaxed));
                thread::spawn(move || serve(&s, conn, id));
            }
        });
    }

    let status = child.wait();
    let _ = fs::remove_file(&path); // from now on the session is gone for new attaches
    // Background jobs may still hold the terminal open; don't wait on them for long.
    let _ = done_rx.recv_timeout(Duration::from_secs(1));
    let code = match status {
        Ok(st) => st.code().unwrap_or_else(|| 128 + st.signal().unwrap_or(0)),
        Err(_) => -1,
    };
    let tx = s.state.lock().unwrap().cur.as_ref().map(|c| c.tx.clone());
    if let Some(tx) = tx {
        let _ = tx.send((EXIT, code.to_be_bytes().to_vec()));
        // The writer hangs up once the exit frame is out.
        for _ in 0..50 {
            if s.state.lock().unwrap().cur.is_none() {
                break;
            }
            thread::sleep(Duration::from_millis(100));
        }
    }
    std::process::exit(0)
}

/// Binds the session socket, replacing a stale one left by a master that died. None: another master runs it.
fn listen(path: &Path) -> io::Result<Option<UnixListener>> {
    match UnixListener::bind(path) {
        Err(e) if e.kind() == io::ErrorKind::AddrInUse => {
            if UnixStream::connect(path).is_ok() {
                return Ok(None);
            }
            fs::remove_file(path)?;
            UnixListener::bind(path).map(Some)
        }
        r => r.map(Some),
    }
}

/// Copies terminal output into the replay state and to the client. Blocking on a slow client stops reading the
/// PTY, which throttles the shell instead of buffering here.
fn pump(s: &Session, done: mpsc::Sender<()>) {
    let mut buf = vec![0; 32 << 10];
    loop {
        let n = match (&s.pty).read(&mut buf) {
            Ok(0) => break,
            Ok(n) => n,
            Err(e) if e.kind() == io::ErrorKind::Interrupted => continue,
            Err(_) => break, // EIO once the shell and everything it started have closed the terminal
        };
        let chunk = buf[..n].to_vec();
        let tx = {
            let mut st = s.state.lock().unwrap();
            st.ring.write(&chunk);
            st.modes.feed(&chunk);
            st.cur.as_ref().map(|c| c.tx.clone())
        };
        if let Some(tx) = tx {
            let _ = tx.send((OUTPUT, chunk));
        }
    }
    let _ = done.send(());
}

/// One connection: a kill request, or a client that replaces the attached one. Writes the replay, then live output.
fn serve(s: &Session, conn: UnixStream, id: u64) {
    let _ = conn.set_read_timeout(Some(Duration::from_secs(10)));
    let Ok(reader) = conn.try_clone() else { return };
    let mut reader = BufReader::new(reader);
    let hello = match frame::read(&mut reader) {
        Ok((HELLO, p)) if p.len() == 5 => p,
        _ => return, // e.g. `ls` checking that the socket is alive
    };
    let _ = conn.set_read_timeout(None);
    if hello[0] == b'k' {
        // SAFETY: signals the shell's process group.
        unsafe { libc::kill(-s.pid, libc::SIGHUP) };
        let pid = s.pid;
        thread::spawn(move || {
            thread::sleep(KILL_GRACE);
            unsafe { libc::kill(-pid, libc::SIGKILL) };
        });
        return;
    }
    if let Some((cols, rows)) = frame::parse_size(&hello[1..]) {
        pty::resize(&s.pty, cols, rows);
    }

    let Ok(handle) = conn.try_clone() else { return };
    let (tx, rx) = mpsc::sync_channel(16);
    let (replay, alt) = {
        let mut st = s.state.lock().unwrap();
        if let Some(old) = st.cur.replace(Client { id, tx, conn: handle }) {
            let _ = old.conn.shutdown(Shutdown::Both);
        }
        let mut replay = st.ring.bytes();
        replay.extend(st.modes.restore());
        (replay, st.modes.alt)
    };
    thread::scope(|sc| {
        sc.spawn(|| read_input(s, reader, id));
        let w = &conn;
        let ok = replay.chunks(32 << 10).all(|c| frame::write(w, OUTPUT, c).is_ok())
            && frame::write(w, READY, &[u8::from(alt)]).is_ok();
        if ok {
            // Ends when the client is dropped (its sender goes with it) or after the exit frame.
            for (typ, p) in rx {
                if frame::write(w, typ, &p).is_err() || typ == EXIT {
                    break;
                }
            }
        }
        drop_client(s, id);
    });
}

fn read_input(s: &Session, mut r: BufReader<UnixStream>, id: u64) {
    while let Ok((typ, p)) = frame::read(&mut r) {
        match typ {
            INPUT => {
                let _ = (&s.pty).write_all(&p); // fails only once the shell is gone; the exit frame follows
            }
            RESIZE => {
                if let Some((cols, rows)) = frame::parse_size(&p) {
                    pty::resize(&s.pty, cols, rows);
                }
            }
            _ => {}
        }
    }
    drop_client(s, id);
}

/// Detaches client `id` if it is still the attached one, hanging up its connection.
fn drop_client(s: &Session, id: u64) {
    let mut st = s.state.lock().unwrap();
    if st.cur.as_ref().is_some_and(|c| c.id == id) {
        let c = st.cur.take().unwrap();
        let _ = c.conn.shutdown(Shutdown::Both);
    }
}
