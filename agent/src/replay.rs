//! What a reattaching client gets to see again: the scrollback ring and the DEC private modes in effect.
//! Mirrors Ring and Modes in internal/termio/termio.go.

use std::io::Write;

const SCROLLBACK: usize = 1 << 20;

/// A fixed-size scrollback buffer that grows lazily up to SCROLLBACK bytes.
#[derive(Default)]
pub struct Ring {
    buf: Vec<u8>,
    pos: usize,     // next write position once full
    wrapped: bool,  // old output was overwritten
}

impl Ring {
    pub fn write(&mut self, mut p: &[u8]) {
        if p.len() >= SCROLLBACK {
            self.buf.clear();
            self.buf.extend_from_slice(&p[p.len() - SCROLLBACK..]);
            (self.pos, self.wrapped) = (0, true);
            return;
        }
        let n = (SCROLLBACK - self.buf.len()).min(p.len());
        self.buf.extend_from_slice(&p[..n]);
        p = &p[n..];
        while !p.is_empty() {
            let n = (SCROLLBACK - self.pos).min(p.len());
            self.buf[self.pos..self.pos + n].copy_from_slice(&p[..n]);
            p = &p[n..];
            self.pos = (self.pos + n) % SCROLLBACK;
            self.wrapped = true;
        }
    }

    /// The contents; once wrapped, from the first full line so replay never starts mid-sequence.
    pub fn bytes(&self) -> Vec<u8> {
        let mut out = [&self.buf[self.pos..], &self.buf[..self.pos]].concat();
        if self.wrapped {
            let start = out.iter().position(|&b| b == b'\n').map_or(out.len(), |i| i + 1);
            out.drain(..start);
        }
        out
    }
}

/// The DEC private modes restored on replay, with their power-on values.
const DEC_MODES: [(u32, bool); 8] =
    [(1, false), (25, true), (1000, false), (1002, false), (1003, false), (1004, false), (1006, false), (2004, false)];

/// Follows DEC private mode changes (CSI ? Pm h/l) in shell output, across chunk boundaries. The alternate
/// screen (47, 1047, 1049) is one state, `alt`, as in xterm.
#[derive(Default)]
pub struct Modes {
    state: u8, // 0 ground, 1 ESC, 2 CSI start, 3 private CSI params, 4 other CSI
    params: [u32; 8],
    n: usize, // index of the current param
    flip: [bool; DEC_MODES.len()],
    pub alt: bool,
}

impl Modes {
    pub fn feed(&mut self, p: &[u8]) {
        for &b in p {
            match self.state {
                0 if b == 0x1b => self.state = 1,
                0 => {}
                1 => match b {
                    b'[' => (self.state, self.n, self.params[0]) = (2, 0, 0),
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
        }
    }

    fn apply(&mut self, on: bool) {
        for &p in &self.params[..=self.n] {
            if matches!(p, 47 | 1047 | 1049) {
                self.alt = on;
            } else if let Some(i) = DEC_MODES.iter().position(|&(m, _)| m == p) {
                self.flip[i] = on != DEC_MODES[i].1;
            }
        }
    }

    /// Sequences putting a freshly reset xterm into the tracked modes. Resets go first: resetting any mouse
    /// mode turns mouse reporting off entirely.
    pub fn restore(&self) -> Vec<u8> {
        let (mut resets, mut sets) = (Vec::new(), Vec::new());
        for (i, &(m, def)) in DEC_MODES.iter().enumerate() {
            let _ = if def != self.flip[i] { write!(sets, "\x1b[?{m}h") } else { write!(resets, "\x1b[?{m}l") };
        }
        if self.alt {
            sets.extend_from_slice(b"\x1b[?1049h");
        }
        resets.extend(sets);
        resets
    }
}
