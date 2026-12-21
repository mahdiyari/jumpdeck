//! The frames Jumpdeck and the agent exchange: type byte, big-endian u32 payload length, payload.
//! Mirrors internal/termio/termio.go; a stable contract (agents outlive Jumpdeck upgrades), so only add types.

use std::io::{self, Read, Write};

/// Client, first frame: b'a' attach or b'k' kill, then a size; or b'r' attach, a size and the u64 offset the
/// client has output up to, to get only what follows (see RESUMED).
pub const HELLO: u8 = 1;
pub const INPUT: u8 = 2; // client: keyboard input
pub const RESIZE: u8 = 3; // client: a size
pub const OUTPUT: u8 = 4; // agent: terminal output
pub const READY: u8 = 5; // agent: replay sent; one byte, 1 if the alternate screen is on
pub const EXIT: u8 = 6; // agent: the shell's exit status, i32
pub const REPLAY: u8 = 7; // agent, before READY: replay flags and support for ACK
pub const ACK: u8 = 8; // client: exit delivered, discard the retained session
pub const OFFSET: u8 = 9; // agent, before READY: u64 offset just past the replay, for a later b'r' HELLO
pub const CLEAR: u8 = 10; // client: drop the shell history up to the line being written ('Clear scrollback')
pub const TAIL: u8 = 11; // agent, before READY: u32 length of the full replay's unchanged raw suffix
pub const WIDTHS: u8 = 12; // agent, before READY: pairs of u32 replay byte position and u16 columns

pub const TRUNCATED: u8 = 1;
pub const DETACHED: u8 = 2;
pub const RESUMED: u8 = 4; // the replay continues from the b'r' HELLO's offset; else it is the whole history

/// Bounds a payload, so a corrupt stream cannot make the reader allocate without limit.
const MAX: usize = 1 << 20;

pub fn write(mut w: impl Write, typ: u8, p: &[u8]) -> io::Result<()> {
    let mut b = Vec::with_capacity(5 + p.len());
    b.push(typ);
    b.extend_from_slice(&(p.len() as u32).to_be_bytes());
    b.extend_from_slice(p);
    w.write_all(&b)
}

pub fn read(mut r: impl Read) -> io::Result<(u8, Vec<u8>)> {
    let mut h = [0; 5];
    r.read_exact(&mut h)?;
    let n = u32::from_be_bytes([h[1], h[2], h[3], h[4]]) as usize;
    if n > MAX {
        return Err(io::Error::new(io::ErrorKind::InvalidData, "frame too large"));
    }
    let mut p = vec![0; n];
    r.read_exact(&mut p)?;
    Ok((h[0], p))
}

/// A terminal size: two big-endian u16, columns then rows.
pub fn size(cols: u16, rows: u16) -> [u8; 4] {
    let [c0, c1] = cols.to_be_bytes();
    let [r0, r1] = rows.to_be_bytes();
    [c0, c1, r0, r1]
}

pub fn parse_size(p: &[u8]) -> Option<(u16, u16)> {
    let [c0, c1, r0, r1] = *p else { return None };
    let (cols, rows) = (u16::from_be_bytes([c0, c1]), u16::from_be_bytes([r0, r1]));
    (cols > 0 && rows > 0).then_some((cols, rows))
}
