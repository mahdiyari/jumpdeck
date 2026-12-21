//! What a reattaching client gets to see again: the scrollback ring and the DEC private modes in effect.
//! Mirrors Ring and Modes in internal/termio/termio.go.

use std::io::Write;

const SCROLLBACK: usize = 1 << 20;
/// What is kept of a running full-screen app's output.
const ALT_SCROLLBACK: usize = 256 << 10;
/// How much of the newest output is kept for a reconnecting client to resume from.
const RECENT: usize = 256 << 10;

/// What a reattaching client sees again. Output on the alternate screen (full-screen apps) is kept apart and
/// dropped once the app leaves it, so a long-running top or vim never pushes the shell history out.
#[derive(Default)]
pub struct Ring {
    main: Buffer,
    alt: Buffer,  // output since the alternate screen was entered
    live: Modes,  // state after the last byte written
    entry: Modes, // state when the alternate screen was entered
    recent: Recent,
}

impl Ring {
    pub fn write(&mut self, mut p: &[u8], cols: u16) {
        self.recent.write(p, cols);
        while !p.is_empty() {
            let alt = self.live.alt;
            let n = self.live.feed_screen(p);
            if alt {
                self.alt.write(&p[..n], ALT_SCROLLBACK, cols);
            } else {
                self.main.write(&p[..n], SCROLLBACK, cols);
            }
            if self.live.alt != alt {
                if !alt {
                    self.entry = self.live;
                    self.alt = Buffer { head: self.live, ..Buffer::default() };
                } else if p[n - 1] == b'c' {
                    // RIS: the reset also clears the normal screen and its scrollback
                    self.main.write(b"\x1bc", SCROLLBACK, cols);
                    self.alt = Buffer::default();
                } else {
                    let mut out = Vec::new();
                    self.entry.diff(&mut out, &self.live);
                    self.main.write(&out, SCROLLBACK, cols);
                    self.alt = Buffer::default();
                }
            }
            p = &p[n..];
        }
    }

    /// The position in the output just past the newest byte: what a client has once it got everything.
    pub fn offset(&self) -> u64 {
        self.recent.widths.end
    }

    pub fn alt(&self) -> bool {
        self.live.alt
    }

    /// The output after `offset`, which a client that has everything up to it can resume from. None when some
    /// of it is no longer kept.
    pub fn since(&self, offset: u64) -> Option<Vec<u8>> {
        let t = &self.recent;
        let n = usize::try_from(t.widths.end.checked_sub(offset)?).ok().filter(|&n| n <= t.buf.len())?;
        let (a, b) = (&t.buf[t.pos..], &t.buf[..t.pos]);
        if n <= b.len() {
            return Some(b[b.len() - n..].to_vec());
        }
        let mut out = Vec::with_capacity(n);
        out.extend_from_slice(&a[a.len() - (n - b.len())..]);
        out.extend_from_slice(b);
        Some(out)
    }

    /// Only a byte-identical suffix of a reconstructed replay can be addressed by raw output offsets.
    pub fn raw_tail(&self, replay: &[u8]) -> u32 {
        let t = &self.recent;
        let raw = t.buf[t.pos..].iter().chain(&t.buf[..t.pos]);
        raw.rev().zip(replay.iter().rev()).take_while(|(a, b)| a == b).count() as u32
    }

    /// Drops the shell history up to the line being written, as the browser's clear does, so replays no longer
    /// show it. Resuming is unaffected: it only sends output the client has not had.
    pub fn clear(&mut self) {
        self.main.clear();
    }

    pub fn recent_widths(&self, n: usize) -> Vec<u8> {
        let mut grid = Vec::new();
        self.recent.widths.span(&mut grid, 0, n);
        grid
    }

    /// History, width changes, alternate screen active, and whether shell history was lost.
    pub fn replay(&self) -> (Vec<u8>, Vec<u8>, bool, bool) {
        let mut out = Vec::with_capacity(self.main.buf.len() + self.alt.buf.len() + 256);
        let mut grid = Vec::new();
        let modes = self.main.replay(&mut out, &Modes::default(), &mut grid);
        if self.live.alt {
            self.alt.replay(&mut out, &modes, &mut grid);
        }
        (out, grid, self.live.alt, self.main.wrapped)
    }
}

// Keep raw offsets and split escape sequences intact. Bound expensive reflows during a long pane drag.
#[derive(Default)]
struct Widths {
    end: u64,
    changes: Vec<(u64, u16)>,
}

impl Widths {
    fn advance(&mut self, n: usize, cols: u16) {
        if n != 0 && self.changes.last().is_none_or(|&(_, c)| c != cols) {
            if self.changes.len() == 32 {
                self.changes.remove(0);
            }
            self.changes.push((self.end, cols));
        }
        self.end += n as u64;
    }

    fn span(&self, out: &mut Vec<u8>, prefix: usize, n: usize) {
        if n == 0 {
            return;
        }
        let start = self.end - n as u64;
        for (i, &(at, cols)) in self.changes.iter().enumerate() {
            if self.changes.get(i + 1).is_some_and(|&(next, _)| next <= start) {
                continue;
            }
            out.extend_from_slice(&((prefix + at.saturating_sub(start) as usize) as u32).to_be_bytes());
            out.extend_from_slice(&cols.to_be_bytes());
        }
    }
}

/// The newest output, up to RECENT bytes, as a ring that grows lazily.
#[derive(Default)]
struct Recent {
    buf: Vec<u8>,
    pos: usize, // next write position once full
    widths: Widths,
}

impl Recent {
    fn write(&mut self, mut p: &[u8], cols: u16) {
        self.widths.advance(p.len(), cols);
        if p.len() >= RECENT {
            self.buf.clear();
            self.buf.extend_from_slice(&p[p.len() - RECENT..]);
            self.pos = 0;
            return;
        }
        let n = (RECENT - self.buf.len()).min(p.len());
        self.buf.extend_from_slice(&p[..n]);
        p = &p[n..];
        while !p.is_empty() {
            let n = (RECENT - self.pos).min(p.len());
            self.buf[self.pos..self.pos + n].copy_from_slice(&p[..n]);
            p = &p[n..];
            self.pos = (self.pos + n) % RECENT;
        }
    }
}

/// A fixed-size buffer that grows lazily up to its size.
#[derive(Default)]
struct Buffer {
    buf: Vec<u8>,
    pos: usize,    // next write position once full
    wrapped: bool, // old output was overwritten
    head: Modes,   // state immediately before the oldest byte
    widths: Widths,
}

impl Buffer {
    fn write(&mut self, mut p: &[u8], size: usize, cols: u16) {
        self.widths.advance(p.len(), cols);
        if p.len() >= size {
            self.head.feed(&self.buf[self.pos..]);
            self.head.feed(&self.buf[..self.pos]);
            self.head.feed(&p[..p.len() - size]);
            self.wrapped = !self.buf.is_empty() || p.len() > size;
            self.buf.clear();
            self.buf.extend_from_slice(&p[p.len() - size..]);
            self.pos = 0;
            return;
        }
        let n = (size - self.buf.len()).min(p.len());
        self.buf.extend_from_slice(&p[..n]);
        p = &p[n..];
        while !p.is_empty() {
            let n = (size - self.pos).min(p.len());
            self.head.feed(&self.buf[self.pos..self.pos + n]);
            self.buf[self.pos..self.pos + n].copy_from_slice(&p[..n]);
            p = &p[n..];
            self.pos = (self.pos + n) % size;
            self.wrapped = true;
        }
    }

    /// Drops everything up to the last newline.
    fn clear(&mut self) {
        let mut all = self.buf[self.pos..].to_vec();
        all.extend_from_slice(&self.buf[..self.pos]);
        let Some(i) = all.iter().rposition(|&c| c == b'\n') else { return };
        self.head.feed(&all[..=i]);
        self.buf = all.split_off(i + 1);
        self.pos = 0;
        self.wrapped = false;
    }

    /// Appends the buffer for a terminal in state `from` and returns the state after it. Modes are restored
    /// before the bytes: appending escapes could interrupt a split UTF-8 or control sequence.
    fn replay(&self, out: &mut Vec<u8>, from: &Modes, grid: &mut Vec<u8>) -> Modes {
        let mut modes = self.head;
        let (mut a, mut b) = (&self.buf[self.pos..], &self.buf[..self.pos]);
        if self.wrapped {
            while !a.is_empty() {
                if let Some(i) = a.iter().position(|&c| c == b'\n') {
                    modes.feed(&a[..=i]);
                    a = &a[i + 1..];
                    break;
                }
                modes.feed(a);
                (a, b) = (b, &[]);
            }
        }
        from.diff(out, &modes);
        self.widths.span(grid, out.len(), a.len() + b.len());
        out.extend_from_slice(a);
        out.extend_from_slice(b);
        modes.feed(a);
        modes.feed(b);
        modes
    }
}

/// The DEC private modes restored on replay, with their power-on values.
const DEC_MODES: [(u32, bool); 8] =
    [(1, false), (6, false), (7, true), (25, true), (45, false), (66, false), (1004, false), (2004, false)];

/// Follows DEC private mode changes (CSI ? Pm h/l) in shell output, across chunk boundaries. The alternate
/// screen (47, 1047, 1049) is one state, `alt`, as in xterm.
#[derive(Clone, Copy, Default)]
struct Modes {
    state: u8, // 0 ground, 1 ESC, 2 CSI start, 3 private CSI params, 4 other CSI
    params: [u32; 8],
    n: usize, // index of the current param
    flip: [bool; DEC_MODES.len()],
    alt: bool,
    mouse: u32,
    encoding: u32,
}

impl Modes {
    fn feed(&mut self, mut p: &[u8]) {
        while !p.is_empty() {
            p = &p[self.feed_screen(p)..];
        }
    }

    /// Follows `p` up to and including a byte that switches screens; returns how many bytes it took.
    fn feed_screen(&mut self, p: &[u8]) -> usize {
        let alt = self.alt;
        for (i, &b) in p.iter().enumerate() {
            match self.state {
                0 if b == 0x1b => self.state = 1,
                0 => {}
                1 => match b {
                    b'[' => (self.state, self.n, self.params[0]) = (2, 0, 0),
                    b'c' => *self = Self::default(), // RIS
                    0x1b => {}
                    _ => self.state = 0,
                },
                2 if b == b'?' => self.state = 3,
                2 | 4 => {
                    self.state = match b {
                        0x1b => 1,
                        0x40..=0x7e => 0,
                        _ => 4,
                    }
                }
                _ => match b {
                    b'0'..=b'9' => {
                        let v = &mut self.params[self.n];
                        if *v < 100_000 {
                            *v = *v * 10 + u32::from(b - b'0');
                        }
                    }
                    b';' => {
                        self.n = (self.n + 1).min(self.params.len() - 1);
                        self.params[self.n] = 0;
                    }
                    b'h' | b'l' => {
                        self.apply(b == b'h');
                        self.state = 0;
                    }
                    0x1b => self.state = 1,
                    0x40..=0x7e => self.state = 0,
                    0x20.. => self.state = 4, // intermediate byte: some other private sequence
                    _ => {}
                },
            }
            if self.alt != alt {
                return i + 1;
            }
        }
        p.len()
    }

    fn apply(&mut self, on: bool) {
        for &p in &self.params[..=self.n] {
            match p {
                47 | 1047 | 1049 => self.alt = on,
                9 | 1000 | 1002 | 1003 => self.mouse = if on { p } else { 0 },
                1006 | 1016 => self.encoding = if on { p } else { 0 },
                _ => {
                    if let Some(i) = DEC_MODES.iter().position(|&(m, _)| m == p) {
                        self.flip[i] = on != DEC_MODES[i].1;
                    }
                }
            }
        }
    }

    /// Appends what switches a terminal from these modes to `to`. The screen switch goes last.
    fn diff(&self, out: &mut Vec<u8>, to: &Modes) {
        let mut set = |m: u32, on: bool| {
            let _ = write!(out, "\x1b[?{m}{}", if on { 'h' } else { 'l' });
        };
        for (i, &(m, def)) in DEC_MODES.iter().enumerate() {
            if self.flip[i] != to.flip[i] {
                set(m, to.flip[i] != def);
            }
        }
        for (old, new) in [(self.mouse, to.mouse), (self.encoding, to.encoding)] {
            if old != new {
                if new != 0 {
                    set(new, true); // replaces the old one
                } else {
                    set(old, false);
                }
            }
        }
        if self.alt != to.alt {
            set(1049, to.alt);
        }
    }
}
