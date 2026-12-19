//! jumpdeck-agent keeps Jumpdeck's shells alive on a host, in place of tmux. Each session is a background master
//! owning the PTY and a scrollback ring, listening on ~/.jumpdeck/s/ID.sock. Jumpdeck attaches over SSH by
//! running `attach`, a plain byte pipe to that socket, so terminal output reaches the browser untouched (images,
//! OSC sequences, mouse) and the shell's exit status comes back. The frames are in frame.rs.
//!
//! Run by Jumpdeck:
//!
//!     jumpdeck-agent new ID COLS ROWS CWD COMMAND   attach, starting the session first if it is not running
//!     jumpdeck-agent attach ID                      attach; exit status 3 if there is no such session
//!     jumpdeck-agent ls                             print the running sessions
//!     jumpdeck-agent kill ID...                     hang up sessions

mod frame;
mod master;
mod pty;
mod replay;

use std::fmt::Display;
use std::fs::{self, File};
use std::io::{self, Read, Write};
use std::mem::ManuallyDrop;
use std::net::Shutdown;
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::net::UnixStream;
use std::os::unix::process::CommandExt;
use std::path::PathBuf;
use std::process::{Command, Stdio, exit};
use std::thread;

const MISSING: i32 = 3; // exit status of `attach` without a session

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let Some((cmd, rest)) = args.split_first() else { usage() };
    let ids = if matches!(cmd.as_str(), "new" | "master") { &rest[..rest.len().min(1)] } else { rest };
    if let Some(id) = ids.iter().find(|id| !(1..=64).contains(&id.len()) || !id.bytes().all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())) {
        fatal(format!("bad session id {id:?}"));
    }
    match (cmd.as_str(), rest.len()) {
        ("new", 5) => attach(&rest[0], Some(rest)),
        ("attach", 1) => attach(&rest[0], None),
        ("master", 5) => master::run(rest),
        ("ls", 0) => ls(),
        ("kill", _) => {
            for id in rest {
                if let Ok(c) = connect(id) {
                    let mut hello = vec![b'k'];
                    hello.extend(frame::size(0, 0));
                    let _ = frame::write(&c, frame::HELLO, &hello);
                }
            }
        }
        _ => usage(),
    }
}

fn usage() -> ! {
    eprintln!("usage: jumpdeck-agent new ID COLS ROWS CWD COMMAND | attach ID | ls | kill ID...");
    exit(2)
}

fn fatal(e: impl Display) -> ! {
    eprintln!("jumpdeck-agent: {e}");
    exit(1)
}

pub fn sock_dir() -> PathBuf {
    let Some(home) = std::env::var_os("HOME") else { fatal("HOME is not set") };
    PathBuf::from(home).join(".jumpdeck/s")
}

/// The socket's name in sock_dir(), which sockets are reached from: a full path under a long $HOME would not fit
/// sun_path (108 bytes).
pub fn sock_name(id: &str) -> String {
    format!("{id}.sock")
}

/// Connects to a session's socket. Changes the working directory: call it before starting threads.
fn connect(id: &str) -> io::Result<UnixStream> {
    std::env::set_current_dir(sock_dir())?;
    UnixStream::connect(sock_name(id))
}

/// Pipes stdin and stdout to the session's socket. With `spec` (new's arguments) it starts the session if needed.
fn attach(id: &str, spec: Option<&[String]>) {
    let mut conn = connect(id);
    if let (Err(_), Some(spec)) = (&conn, spec) {
        if let Err(e) = spawn(spec) {
            fatal(e);
        }
        conn = connect(id);
    }
    let conn = match conn {
        Ok(c) => c,
        Err(e) if spec.is_none() && matches!(e.kind(), io::ErrorKind::NotFound | io::ErrorKind::ConnectionRefused) => {
            eprintln!("jumpdeck-agent: no such session");
            exit(MISSING)
        }
        Err(e) => fatal(e),
    };
    // Raw fds 0 and 1: Rust's stdout is line-buffered, which would hold frames back.
    // SAFETY: stdin and stdout stay open for the life of the process; ManuallyDrop keeps them so.
    let (stdin, stdout) = unsafe { (ManuallyDrop::new(File::from_raw_fd(0)), ManuallyDrop::new(File::from_raw_fd(1))) };
    let up = conn.try_clone().unwrap_or_else(|e| fatal(e));
    thread::spawn(move || {
        relay(&*stdin, &up);
        let _ = up.shutdown(Shutdown::Write); // Jumpdeck hung up: the master drops this client
    });
    relay(&conn, &*stdout);
}

/// Copies until EOF or an error. Not io::copy: on Linux it splices socket→pipe, and a splice waiting for more
/// socket data keeps the pipe locked, so sshd could not read output already in it until more arrived.
fn relay(mut from: impl Read, mut to: impl Write) {
    let mut buf = [0; 32 << 10];
    loop {
        match from.read(&mut buf) {
            Ok(0) => return,
            Ok(n) if to.write_all(&buf[..n]).is_ok() => {}
            Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
            _ => return,
        }
    }
}

/// Starts the master in its own session and waits until it listens: it closes the ready pipe (our fd 3 there)
/// when ready, after writing an error to it if it failed.
fn spawn(spec: &[String]) -> io::Result<()> {
    let mut fds = [0; 2];
    // SAFETY: pipe2 fills fds; both are wrapped in Files right away.
    pty::check(unsafe { libc::pipe2(fds.as_mut_ptr(), libc::O_CLOEXEC) })?;
    let (r, w) = unsafe { (File::from_raw_fd(fds[0]), File::from_raw_fd(fds[1])) };
    let wfd = w.as_raw_fd();
    let mut cmd = Command::new(std::env::current_exe()?);
    // stdio on /dev/null: the SSH channel must end when this attach does, not when the master does.
    cmd.arg("master").args(spec).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
    // SAFETY: only async-signal-safe calls between fork and exec.
    unsafe {
        cmd.pre_exec(move || {
            pty::check(libc::setsid())?;
            pty::check(libc::dup2(wfd, 3))?;
            pty::check(libc::fcntl(3, libc::F_SETFD, 0))?; // dup2 onto itself would keep close-on-exec
            Ok(())
        });
    }
    cmd.spawn()?; // not waited for: it outlives this process and is reparented to init
    drop(w);
    let mut msg = String::new();
    (&r).read_to_string(&mut msg)?;
    if msg.is_empty() { Ok(()) } else { Err(io::Error::other(msg)) }
}

/// Prints the sessions whose master answers. A socket that refuses is left alone: in a home shared between hosts
/// (NFS) that is also how another host's live session looks.
/// shortcut: sockets of masters that died (crash, reboot) stay as empty files; sweep them if they pile up.
fn ls() {
    let dir = sock_dir();
    let Ok(entries) = fs::read_dir(&dir) else { return };
    if std::env::set_current_dir(&dir).is_err() {
        return;
    }
    for e in entries.flatten() {
        let name = e.file_name();
        let Some(id) = name.to_str().and_then(|n| n.strip_suffix(".sock")) else { continue };
        if UnixStream::connect(&name).is_ok() {
            println!("{id}");
        }
    }
}
