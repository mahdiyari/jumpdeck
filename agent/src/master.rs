//! The master: one background process per session. It owns the PTY and the shell, keeps the replay state and
//! serves one attached client at a time on the session socket; a new client replaces the old one.

use std::fmt::Display;
use std::fs::{self, File};
use std::io::{self, BufReader, Read, Write};
use std::net::Shutdown;
use std::os::fd::FromRawFd;
use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
use std::os::unix::net::{UnixListener, UnixStream};
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{self, SyncSender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use crate::frame::{self, ACK, CLEAR, DETACHED, EXIT, HELLO, INPUT, OFFSET, OUTPUT, READY, REPLAY, RESIZE, RESUMED, TAIL, TRUNCATED};
use crate::pty;
use crate::replay::Ring;

const KILL_GRACE: Duration = Duration::from_secs(5);
const WRITE_TIMEOUT: Duration = Duration::from_secs(5);
const EXIT_TTL: Duration = Duration::from_secs(24 * 60 * 60);

struct Session {
    pid: i32,
    state: Mutex<State>,
    finished: mpsc::Sender<()>, // explicit kill or delivery of the final output and exit status
}

#[derive(Default)]
struct State {
    pty: Option<Arc<File>>, // dropped when the child exits, before draining its final output
    ring: Ring,
    cols: u16,
    cur: Option<Client>,
    exit: Option<i32>,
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
    if let Err(e) = fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)) {
        fail(&e)
    }
    // Bound by its name from here, see sock_name(). The shell gets its own working directory.
    if let Err(e) = std::env::set_current_dir(&dir) {
        fail(&e)
    }
    let name = crate::sock_name(id);
    let path = Path::new(&name);
    let listener = match listen(path) {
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

    let master = Arc::new(master);
    let state = State { pty: Some(master.clone()), cols, ..State::default() };
    let (finished, finish_rx) = mpsc::channel();
    let s = Arc::new(Session { pid: child.id() as i32, state: Mutex::new(state), finished });
    let (done_tx, done_rx) = mpsc::channel();
    {
        let s = s.clone();
        thread::spawn(move || pump(&s, &master, done_tx));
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
    s.state.lock().unwrap().pty = None;
    // Let the pump outlast a stalled write and drain final output, but not wait forever on background jobs.
    let _ = done_rx.recv_timeout(WRITE_TIMEOUT + Duration::from_secs(1));
    let code = match status {
        Ok(st) => st.code().unwrap_or_else(|| 128 + st.signal().unwrap_or(0)),
        Err(_) => -1,
    };
    let tx = {
        let mut st = s.state.lock().unwrap();
        st.exit = Some(code);
        st.cur.as_ref().map(|c| c.tx.clone())
    };
    if let Some(tx) = tx {
        // A stalled client must not prevent expiry.
        thread::spawn(move || {
            let _ = tx.send((EXIT, code.to_be_bytes().to_vec()));
        });
    }
    // Keep only the in-memory ring and exit status behind the private socket. A failed transfer can retry.
    let _ = finish_rx.recv_timeout(EXIT_TTL);
    let _ = fs::remove_file(path);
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
fn pump(s: &Session, mut pty: &File, done: mpsc::Sender<()>) {
    let mut buf = vec![0; 32 << 10];
    loop {
        let n = match pty.read(&mut buf) {
            Ok(0) => break,
            Ok(n) => n,
            Err(e) if e.kind() == io::ErrorKind::Interrupted => continue,
            Err(_) => break, // EIO once the shell and everything it started have closed the terminal
        };
        let tx = {
            let mut st = s.state.lock().unwrap();
            if st.exit.is_some() {
                break;
            }
            let cols = st.cols;
            st.ring.write(&buf[..n], cols);
            st.cur.as_ref().map(|c| c.tx.clone())
        };
        if let Some(tx) = tx {
            let _ = tx.send((OUTPUT, buf[..n].to_vec()));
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
        Ok((HELLO, p)) if p.len() == 5 || (p.len() == 13 && p[0] == b'r') => p,
        _ => return, // e.g. `ls` checking that the socket is alive
    };
    let since = hello.get(5..13).and_then(|b| b.try_into().ok()).map(u64::from_be_bytes);
    let _ = conn.set_read_timeout(None);
    if hello[0] == b'k' {
        let _ = s.finished.send(());
        // A retained exit has no process group to signal; its PID may have been reused.
        for signal in [libc::SIGHUP, libc::SIGKILL] {
            if signal == libc::SIGKILL {
                thread::sleep(KILL_GRACE);
            }
            let st = s.state.lock().unwrap();
            if st.pty.is_none() {
                break;
            }
            // SAFETY: signals the shell's process group.
            unsafe { libc::kill(-s.pid, signal) };
        }
        return;
    }

    // A wedged bridge must not fill the queue and stop the PTY pump indefinitely.
    if conn.set_write_timeout(Some(WRITE_TIMEOUT)).is_err() {
        return;
    }
    let Ok(handle) = conn.try_clone() else { return };
    let (tx, rx) = mpsc::sync_channel(16);
    let (replay, widths, alt, flags, offset, tail, pty) = {
        let mut st = s.state.lock().unwrap();
        if let (Some(pty), Some((cols, rows))) = (&st.pty, frame::parse_size(&hello[1..5])) {
            pty::resize(pty, cols, rows);
            st.cols = cols;
        }
        let (widths, replay, alt, mut flags) = match since.and_then(|o| st.ring.since(o)) {
            Some(delta) => (st.ring.recent_widths(delta.len()), delta, st.ring.alt(), RESUMED),
            None => {
                let (replay, widths, alt, truncated) = st.ring.replay();
                (widths, replay, alt, if truncated { TRUNCATED } else { 0 })
            }
        };
        if let Some(code) = st.exit {
            flags |= DETACHED;
            let _ = tx.send((EXIT, code.to_be_bytes().to_vec()));
        }
        if let Some(old) = st.cur.replace(Client { id, tx, conn: handle }) {
            let _ = old.conn.shutdown(Shutdown::Both);
        }
        let tail = if flags & RESUMED == 0 { st.ring.raw_tail(&replay) } else { 0 };
        (replay, widths, alt, flags, st.ring.offset(), tail, st.pty.clone())
    };
    thread::scope(|sc| {
        sc.spawn(|| read_input(s, reader, id, pty.as_deref()));
        let w = &conn;
        let ok = frame::write(w, REPLAY, &[flags]).is_ok()
            && replay.chunks(32 << 10).all(|c| frame::write(w, OUTPUT, c).is_ok())
            && (widths.is_empty() || frame::write(w, frame::WIDTHS, &widths).is_ok())
            && frame::write(w, OFFSET, &offset.to_be_bytes()).is_ok()
            && (tail == 0 || frame::write(w, TAIL, &tail.to_be_bytes()).is_ok())
            && frame::write(w, READY, &[u8::from(alt)]).is_ok();
        if ok {
            while let Ok((typ, p)) = rx.recv() {
                if frame::write(w, typ, &p).is_err() {
                    break;
                }
                if typ == EXIT {
                    // read_input drops the sender on ACK or disconnect. Older clients wait for EOF.
                    let _ = rx.recv_timeout(Duration::from_secs(5));
                    break;
                }
            }
        }
        drop(rx); // release the pump even if read_input is still writing to the PTY
        drop_client(s, id);
    });
}

fn read_input(s: &Session, mut r: BufReader<UnixStream>, id: u64, pty: Option<&File>) {
    while let Ok((typ, p)) = frame::read(&mut r) {
        match (typ, pty) {
            (ACK, _) => {
                let st = s.state.lock().unwrap();
                if st.exit.is_some() && st.cur.as_ref().is_some_and(|c| c.id == id) {
                    let _ = s.finished.send(());
                }
                break;
            }
            (INPUT, Some(mut pty)) => {
                let _ = pty.write_all(&p);
            }
            (CLEAR, _) => s.state.lock().unwrap().ring.clear(),
            (RESIZE, Some(pty)) => {
                if let Some((cols, rows)) = frame::parse_size(&p) {
                    let mut st = s.state.lock().unwrap();
                    if st.cur.as_ref().is_some_and(|c| c.id == id) {
                        pty::resize(pty, cols, rows);
                        st.cols = cols;
                    }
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
