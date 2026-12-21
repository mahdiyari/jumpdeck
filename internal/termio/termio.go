// Package termio is terminal plumbing for terminal sessions: the replay rings and DEC mode tracker replayed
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

// AltScrollback bounds what is kept of a running full-screen app's output.
const AltScrollback = 256 << 10

// Recent is how much of the newest output is kept for a reconnecting client to resume from.
const Recent = 256 << 10

// Ring is what a reattaching client sees again. Output on the alternate screen (full-screen apps) is kept apart
// and dropped once the app leaves it, so a long-running top or vim never pushes the shell history out.
type Ring struct {
	main   ring
	alt    ring  // output since the alternate screen was entered
	live   Modes // state after the last byte written
	entry  Modes // state when the alternate screen was entered
	recent recent
}

func (r *Ring) Write(p []byte) {
	r.recent.write(p)
	for len(p) > 0 {
		alt := r.live.Alt
		n := r.live.feedScreen(p)
		if alt {
			r.alt.write(p[:n], AltScrollback)
		} else {
			r.main.write(p[:n], Scrollback)
		}
		switch {
		case r.live.Alt == alt:
		case !alt:
			r.entry = r.live
			r.alt = ring{head: r.live}
		case p[n-1] == 'c': // RIS: the reset also clears the normal screen and its scrollback
			r.main.write([]byte("\x1bc"), Scrollback)
			r.alt = ring{}
		default:
			r.main.write(r.entry.diff(nil, r.live), Scrollback)
			r.alt = ring{}
		}
		p = p[n:]
	}
}

// Offset is the position in the output just past the newest byte: what a client has once it got everything.
func (r *Ring) Offset() int64 { return r.recent.end }

// Since returns the output after offset, which a client that has everything up to it can resume from. False when
// some of it is no longer kept.
func (r *Ring) Since(offset int64) ([]byte, bool) {
	t := &r.recent
	n := t.end - offset
	if offset < 0 || n < 0 || n > int64(len(t.buf)) {
		return nil, false
	}
	a, b := t.buf[t.pos:], t.buf[:t.pos]
	if int(n) <= len(b) {
		return append([]byte(nil), b[len(b)-int(n):]...), true
	}
	return append(append(make([]byte, 0, n), a[len(a)-(int(n)-len(b)):]...), b...), true
}

// Clear drops the shell history up to the line being written, as the browser's clear does, so replays no longer
// show it. Resuming is unaffected: it only sends output the client has not had.
func (r *Ring) Clear() { r.main.clear() }

// Replay returns the history, whether the alternate screen is active, and whether shell history was lost.
func (r *Ring) Replay() ([]byte, bool, bool) {
	out, m := r.main.replay(make([]byte, 0, len(r.main.buf)+len(r.alt.buf)+256), Modes{})
	if r.live.Alt {
		out, _ = r.alt.replay(out, m)
	}
	return out, r.live.Alt, r.main.wrapped
}

// recent holds the newest output, up to Recent bytes, as a ring that grows lazily.
type recent struct {
	buf []byte
	pos int   // next write position once full
	end int64 // offset just past the newest byte
}

func (t *recent) write(p []byte) {
	t.end += int64(len(p))
	if len(p) >= Recent {
		t.buf = append(t.buf[:0], p[len(p)-Recent:]...)
		t.pos = 0
		return
	}
	if room := Recent - len(t.buf); room > 0 {
		n := min(room, len(p))
		t.buf = append(t.buf, p[:n]...)
		p = p[n:]
	}
	for len(p) > 0 {
		n := copy(t.buf[t.pos:], p)
		p = p[n:]
		t.pos = (t.pos + n) % Recent
	}
}

// ring is a fixed-size buffer that grows lazily up to its size.
type ring struct {
	buf     []byte
	pos     int   // next write position once full
	wrapped bool  // old output was overwritten
	head    Modes // state immediately before the oldest byte
}

func (r *ring) write(p []byte, size int) {
	if len(p) >= size {
		r.head.Feed(r.buf[r.pos:])
		r.head.Feed(r.buf[:r.pos])
		r.head.Feed(p[:len(p)-size])
		r.wrapped = len(r.buf) > 0 || len(p) > size
		r.buf = append(r.buf[:0], p[len(p)-size:]...)
		r.pos = 0
		return
	}
	if room := size - len(r.buf); room > 0 {
		n := min(room, len(p))
		r.buf = append(r.buf, p[:n]...)
		p = p[n:]
	}
	for len(p) > 0 {
		n := min(len(p), size-r.pos)
		r.head.Feed(r.buf[r.pos : r.pos+n])
		copy(r.buf[r.pos:], p[:n])
		p = p[n:]
		r.pos = (r.pos + n) % size
		r.wrapped = true
	}
}

// clear drops everything up to the last newline.
func (r *ring) clear() {
	all := append(append([]byte(nil), r.buf[r.pos:]...), r.buf[:r.pos]...)
	keep := bytes.LastIndexByte(all, '\n') + 1
	if keep == 0 {
		return
	}
	r.head.Feed(all[:keep])
	r.buf = append(r.buf[:0], all[keep:]...)
	r.pos, r.wrapped = 0, false
}

// replay appends the buffer for a terminal in state from and returns the state after it. Modes are restored
// BEFORE the bytes: appending escapes could interrupt a split UTF-8 or control sequence.
func (r *ring) replay(out []byte, from Modes) ([]byte, Modes) {
	m := r.head
	a, b := r.buf[r.pos:], r.buf[:r.pos]
	if r.wrapped {
		for len(a) > 0 {
			if i := bytes.IndexByte(a, '\n'); i >= 0 {
				m.Feed(a[:i+1])
				a = a[i+1:]
				break
			}
			m.Feed(a)
			a, b = b, nil
		}
	}
	out = from.diff(out, m)
	out = append(append(out, a...), b...)
	m.Feed(a)
	m.Feed(b)
	return out, m
}

// decModes are the DEC private modes restored on replay, with their power-on values.
var decModes = [...]struct {
	n   int
	def bool
}{{1, false}, {6, false}, {7, true}, {25, true}, {45, false}, {66, false}, {1004, false}, {2004, false}}

// Modes follows DEC private mode changes (CSI ? Pm h/l) in shell output. Its state survives chunk boundaries.
// The alternate screen (47, 1047, 1049) is one state, Alt, as in xterm.
type Modes struct {
	state    byte // 0 ground, 1 ESC, 2 CSI start, 3 private CSI params, 4 other CSI
	params   [8]int
	n        int // index of the current param
	flip     [len(decModes)]bool
	Alt      bool
	mouse    int
	encoding int
}

func (m *Modes) Feed(p []byte) {
	for len(p) > 0 {
		p = p[m.feedScreen(p):]
	}
}

// feedScreen follows p up to and including a byte that switches screens, and returns how many bytes it took.
func (m *Modes) feedScreen(p []byte) int {
	alt := m.Alt
	for i, b := range p {
		switch m.state {
		case 0:
			if b == 0x1b {
				m.state = 1
			}
		case 1:
			switch b {
			case '[':
				m.state, m.n, m.params[0] = 2, 0, 0
			case 'c': // RIS
				*m = Modes{}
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
		if m.Alt != alt {
			return i + 1
		}
	}
	return len(p)
}

func (m *Modes) apply(on bool) {
	for _, p := range m.params[:m.n+1] {
		switch p {
		case 47, 1047, 1049:
			m.Alt = on
			continue
		case 9, 1000, 1002, 1003:
			m.mouse = 0
			if on {
				m.mouse = p
			}
			continue
		case 1006, 1016:
			m.encoding = 0
			if on {
				m.encoding = p
			}
			continue
		}
		for i, d := range decModes {
			if d.n == p {
				m.flip[i] = on != d.def
			}
		}
	}
}

// diff appends what switches a terminal from modes m to modes to. The screen switch goes last.
func (m *Modes) diff(out []byte, to Modes) []byte {
	set := func(n int, on bool) {
		if on {
			out = fmt.Appendf(out, "\x1b[?%dh", n)
		} else {
			out = fmt.Appendf(out, "\x1b[?%dl", n)
		}
	}
	for i, d := range decModes {
		if m.flip[i] != to.flip[i] {
			set(d.n, to.flip[i] != d.def)
		}
	}
	for _, p := range [...][2]int{{m.mouse, to.mouse}, {m.encoding, to.encoding}} {
		switch {
		case p[0] == p[1]:
		case p[1] != 0:
			set(p[1], true) // replaces the old one
		default:
			set(p[0], false)
		}
	}
	if m.Alt != to.Alt {
		set(1049, to.Alt)
	}
	return out
}

// Agent frames: type byte, big-endian uint32 payload length, payload. A stable contract: agents started by an
// older Jumpdeck keep running after an upgrade and must stay attachable, so only ever add frame types.
const (
	// Hello: client, first frame: 'a' attach or 'k' kill, then Size; or 'r' attach, Size and the uint64 offset the
	// client has output up to, to get only what follows (see Resumed).
	Hello  byte = 1
	Input  byte = 2  // client: keyboard input
	Resize byte = 3  // client: Size
	Output byte = 4  // agent: terminal output
	Ready  byte = 5  // agent: replay sent; one byte, 1 if the alternate screen is on
	Exit   byte = 6  // agent: the shell's exit status, int32
	Replay byte = 7  // agent, before Ready: replay flags and support for Ack
	Ack    byte = 8  // client: exit delivered, discard the retained session
	Offset byte = 9  // agent, before Ready: uint64 offset just past the replay, for a later 'r' Hello
	Clear  byte = 10 // client: drop the shell history up to the line being written ('Clear scrollback')
	Tail   byte = 11 // agent, before Ready: uint32 length of the full replay's unchanged raw suffix
)

const (
	Truncated byte = 1
	Detached  byte = 2
	Resumed   byte = 4 // the replay continues from the 'r' Hello's offset; else it is the whole history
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
