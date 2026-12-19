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
    head: Modes,    // state immediately before the oldest byte
}

impl Ring {
    pub fn write(&mut self, mut p: &[u8]) {
        if p.len() >= SCROLLBACK {
            self.head.feed(&self.buf[self.pos..]);
            self.head.feed(&self.buf[..self.pos]);
            self.head.feed(&p[..p.len() - SCROLLBACK]);
            self.wrapped = !self.buf.is_empty() || p.len() > SCROLLBACK;
            self.buf.clear();
            self.buf.extend_from_slice(&p[p.len() - SCROLLBACK..]);
            self.pos = 0;
            return;
        }
        let n = (SCROLLBACK - self.buf.len()).min(p.len());
        self.buf.extend_from_slice(&p[..n]);
        p = &p[n..];
        while !p.is_empty() {
            let n = (SCROLLBACK - self.pos).min(p.len());
            self.head.feed(&self.buf[self.pos..self.pos + n]);
            self.buf[self.pos..self.pos + n].copy_from_slice(&p[..n]);
            p = &p[n..];
            self.pos = (self.pos + n) % SCROLLBACK;
            self.wrapped = true;
        }
    }

    /// History, alternate screen active, and whether history was lost. Restore modes before replay:
    /// appending escapes could interrupt a split UTF-8 or control sequence.
    pub fn replay(&self) -> (Vec<u8>, bool, bool) {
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
        let mut out = Vec::with_capacity(a.len() + b.len() + 128);
        if self.wrapped {
            modes.restore(&mut out);
        }
        out.extend_from_slice(a);
        out.extend_from_slice(b);
        modes.feed(a);
        modes.feed(b);
        (out, modes.alt, self.wrapped)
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
    fn feed(&mut self, p: &[u8]) {
        for &b in p {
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
        }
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

    fn restore(&self, out: &mut Vec<u8>) {
        for (i, &(m, def)) in DEC_MODES.iter().enumerate() {
            if self.flip[i] {
                let _ = write!(out, "\x1b[?{m}{}", if def { 'l' } else { 'h' });
            }
        }
        for m in [self.mouse, self.encoding] {
            if m != 0 {
                let _ = write!(out, "\x1b[?{m}h");
            }
        }
        if self.alt {
            out.extend_from_slice(b"\x1b[?1049h");
        }
    }
}
