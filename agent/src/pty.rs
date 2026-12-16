//! Opening a pseudo-terminal and sizing it.

use std::fs::File;
use std::io;
use std::os::fd::{AsRawFd, FromRawFd};

/// Opens a PTY pair sized cols×rows: the master side and the terminal (slave) side, both close-on-exec.
pub fn open(cols: u16, rows: u16) -> io::Result<(File, File)> {
    let flags = libc::O_RDWR | libc::O_NOCTTY | libc::O_CLOEXEC;
    // SAFETY: plain libc calls on descriptors owned here; each fd is wrapped in a File right away.
    unsafe {
        let m = check(libc::posix_openpt(flags))?;
        let master = File::from_raw_fd(m);
        check(libc::unlockpt(m))?;
        let mut n: libc::c_uint = 0;
        check(libc::ioctl(m, libc::TIOCGPTN, &mut n))?;
        let path = format!("/dev/pts/{n}\0");
        let tty = File::from_raw_fd(check(libc::open(path.as_ptr().cast(), flags))?);
        resize(&master, cols, rows);
        // IUTF8: the line editor erases whole UTF-8 characters, as over ssh.
        let mut t: libc::termios = std::mem::zeroed();
        if libc::tcgetattr(tty.as_raw_fd(), &mut t) == 0 {
            t.c_iflag |= libc::IUTF8;
            libc::tcsetattr(tty.as_raw_fd(), libc::TCSANOW, &t);
        }
        Ok((master, tty))
    }
}

pub fn resize(master: &File, cols: u16, rows: u16) {
    let ws = libc::winsize { ws_row: rows, ws_col: cols, ws_xpixel: 0, ws_ypixel: 0 };
    // SAFETY: TIOCSWINSZ reads a winsize from the pointer.
    unsafe { libc::ioctl(master.as_raw_fd(), libc::TIOCSWINSZ, &ws) };
}

pub fn check(r: libc::c_int) -> io::Result<libc::c_int> {
    if r < 0 { Err(io::Error::last_os_error()) } else { Ok(r) }
}
