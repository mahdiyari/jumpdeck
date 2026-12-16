// Package termio is terminal plumbing for terminal sessions: the scrollback ring and DEC mode tracker replayed
// on reattach, and the frames jumpdeck-agent speaks over SSH. The agent (agent/, Rust) has its own copy of all
// three in agent/src/frame.rs and agent/src/replay.rs: keep them in step.
package termio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
)

// Scrollback is the size of the replay ring.
const Scrollback = 1 << 20

// Ring is a fixed-size scrollback buffer that grows lazily up to Scrollback bytes.
type Ring struct {
	buf     []byte
	pos     int  // next write position once full
	wrapped bool // old output was overwritten
}

func (r *Ring) Write(p []byte) {
	if len(p) >= Scrollback {
		r.buf = append(r.buf[:0], p[len(p)-Scrollback:]...)
		r.pos, r.wrapped = 0, true
		return
	}
	if room := Scrollback - len(r.buf); room > 0 {
		n := min(room, len(p))
		r.buf = append(r.buf, p[:n]...)
		p = p[n:]
	}
	for len(p) > 0 {
		n := copy(r.buf[r.pos:], p)
		p = p[n:]
		r.pos = (r.pos + n) % Scrollback
		r.wrapped = true
	}
}

// Bytes returns the contents; once wrapped, from the first full line so replay never starts mid-sequence.
func (r *Ring) Bytes() []byte {
	out := make([]byte, 0, len(r.buf))
	out = append(append(out, r.buf[r.pos:]...), r.buf[:r.pos]...)
	if r.wrapped {
		i := bytes.IndexByte(out, '\n')
		if i < 0 {
			return nil // no newline at all: replay nothing
		}
		out = out[i+1:]
	}
	return out
}

// decModes are the DEC private modes restored on replay, with their power-on values.
var decModes = [...]struct {
	n   int
	def bool
}{{1, false}, {25, true}, {1000, false}, {1002, false}, {1003, false}, {1004, false}, {1006, false}, {2004, false}}

// Modes follows DEC private mode changes (CSI ? Pm h/l) in shell output. Its state survives chunk boundaries.
// The alternate screen (47, 1047, 1049) is one state, Alt, as in xterm.
type Modes struct {
	state  byte // 0 ground, 1 ESC, 2 CSI start, 3 private CSI params, 4 other CSI
	params [8]int
	n      int // index of the current param
	flip   [len(decModes)]bool
	Alt    bool
}

func (m *Modes) Feed(p []byte) {
	for _, b := range p {
		switch m.state {
		case 0:
			if b == 0x1b {
				m.state = 1
			}
		case 1:
			switch b {
			case '[':
				m.state, m.n, m.params[0] = 2, 0, 0
			case 0x1b:
			default:
				m.state = 0
			}
		case 2:
			if b == '?' {
				m.state = 3
				continue
			}
			m.state = 4
			fallthrough
		case 4:
			if b == 0x1b {
				m.state = 1
			} else if b >= 0x40 && b <= 0x7e {
				m.state = 0
			}
		case 3:
			switch {
			case b >= '0' && b <= '9':
				if m.params[m.n] < 1e5 {
					m.params[m.n] = m.params[m.n]*10 + int(b-'0')
				}
			case b == ';':
				if m.n < len(m.params)-1 {
					m.n++
				}
				m.params[m.n] = 0
			case b == 'h' || b == 'l':
				m.apply(b == 'h')
				m.state = 0
			case b == 0x1b:
				m.state = 1
			case b >= 0x40 && b <= 0x7e:
				m.state = 0
			case b >= 0x20: // intermediate byte: some other private sequence
				m.state = 4
			}
		}
	}
}

func (m *Modes) apply(on bool) {
	for _, p := range m.params[:m.n+1] {
		if p == 47 || p == 1047 || p == 1049 {
			m.Alt = on
			continue
		}
		for i, d := range decModes {
			if d.n == p {
				m.flip[i] = on != d.def
			}
		}
	}
}

// Restore returns sequences putting a freshly reset xterm into the tracked modes. Resets go first:
// resetting any mouse mode turns mouse reporting off entirely.
func (m *Modes) Restore() []byte {
	var resets, sets []byte
	for i, d := range decModes {
		if d.def != m.flip[i] {
			sets = fmt.Appendf(sets, "\x1b[?%dh", d.n)
		} else {
			resets = fmt.Appendf(resets, "\x1b[?%dl", d.n)
		}
	}
	if m.Alt {
		sets = append(sets, "\x1b[?1049h"...)
	}
	return append(resets, sets...)
}

// Agent frames: type byte, big-endian uint32 payload length, payload. A stable contract: agents started by an
// older Jumpdeck keep running after an upgrade and must stay attachable, so only ever add frame types.
const (
	Hello  byte = 1 // client, first frame: 'a' attach or 'k' kill, then Size
	Input  byte = 2 // client: keyboard input
	Resize byte = 3 // client: Size
	Output byte = 4 // agent: terminal output
	Ready  byte = 5 // agent: replay sent; one byte, 1 if the alternate screen is on
	Exit   byte = 6 // agent: the shell's exit status, int32
)

// MaxFrame bounds a payload, so a corrupt stream cannot make the reader allocate without limit.
const MaxFrame = 1 << 20

func WriteFrame(w io.Writer, typ byte, p []byte) error {
	h := [5]byte{typ}
	binary.BigEndian.PutUint32(h[1:], uint32(len(p)))
	bufs := net.Buffers{h[:], p}
	_, err := bufs.WriteTo(w)
	return err
}

// ReadFrame returns a fresh payload each time; callers may keep it. Wrap r in a bufio.Reader.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > MaxFrame {
		return 0, nil, errors.New("termio: frame too large")
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return h[0], p, err
}

// Size encodes a terminal size as two uint16: columns, rows.
func Size(cols, rows int) []byte {
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, uint16(cols)), uint16(rows))
}

func ParseSize(p []byte) (cols, rows int, ok bool) {
	if len(p) != 4 {
		return 0, 0, false
	}
	cols, rows = int(binary.BigEndian.Uint16(p)), int(binary.BigEndian.Uint16(p[2:]))
	return cols, rows, cols > 0 && rows > 0
}
