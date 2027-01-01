// Package kiss is the framing of the KISS host-to-TNC protocol as its 1987
// description gives it: frames between FEND octets, two escapes, and one
// type octet with a port in the high nibble and a command in the low one.
// It frames and unframes and nothing else: what a frame's data means, and
// what is done with it, is the caller's. Only that published framing is
// here; no modem's own additions to it are.
package kiss

// The four special octets.
const (
	FEND  = 0xC0 // frame end, and frame start
	FESC  = 0xDB // escape
	TFEND = 0xDC // after FESC: a data octet 0xC0
	TFESC = 0xDD // after FESC: a data octet 0xDB
)

// The commands, the low nibble of the type octet. Return is the whole
// octet, whatever its nibbles would otherwise say.
const (
	CmdData        = 0
	CmdTXDelay     = 1
	CmdPersistence = 2
	CmdSlotTime    = 3
	CmdTXTail      = 4
	CmdFullDuplex  = 5
	CmdSetHardware = 6
	Return         = 0xFF
)

// Frame is one frame, unescaped: its type octet and what followed it.
type Frame struct {
	Type byte
	Data []byte
}

// IsReturn reports the Return frame. It is asked first: 0xFF read as
// nibbles is command 15 on port 15.
func (f Frame) IsReturn() bool { return f.Type == Return }

// Port is the high nibble of the type octet.
func (f Frame) Port() uint8 { return f.Type >> 4 }

// Command is the low nibble of the type octet.
func (f Frame) Command() uint8 { return f.Type & 0x0F }

// Encode appends one frame to dst: FEND, the type octet and the data, both
// escaped, FEND. The type octet is escaped like any other because port 12's
// data frame is 0xC0.
func Encode(dst []byte, typ byte, data []byte) []byte {
	dst = append(dst, FEND)
	dst = escape(dst, typ)
	for _, b := range data {
		dst = escape(dst, b)
	}
	return append(dst, FEND)
}

func escape(dst []byte, b byte) []byte {
	switch b {
	case FEND:
		return append(dst, FESC, TFEND)
	case FESC:
		return append(dst, FESC, TFESC)
	}
	return append(dst, b)
}

// Why a frame was not handed over.
type Drop int

const (
	// DropNoise: octets before the stream's first FEND. Not a frame.
	DropNoise Drop = iota
	// DropMalformed: FESC followed by anything but TFEND or TFESC, the end
	// of the frame included. The frame is dropped whole: handing over the
	// rest would hand over octets nobody sent.
	DropMalformed
	// DropOversized: more octets than the decoder was built to hold.
	DropOversized
)

// Decoder unframes a byte stream, in pieces of any size.
type Decoder struct {
	// Frame is called for each whole frame. Its Data is the decoder's own
	// buffer, valid until Frame returns.
	Frame func(Frame)
	// Dropped is called for what was not handed over, with the octets it
	// came to (escapes counted as the octet they stand for). typ is the
	// frame's type octet for DropOversized, so that a caller can still say
	// what kind of frame was too long; for the other two there is no type
	// octet to trust and it is 0.
	Dropped func(why Drop, typ byte, octets int)

	max    int
	buf    []byte
	n      int // octets of this frame, held or not
	synced bool
	esc    bool
	bad    bool
	noise  int
}

// NewDecoder returns a decoder that holds at most limit octets of one frame,
// the type octet included. A longer frame is counted to its end and
// dropped, so no stream makes it hold more.
func NewDecoder(limit int) *Decoder {
	return &Decoder{max: limit, buf: make([]byte, 0, limit)}
}

// Write takes the next piece of the stream. It never fails.
func (d *Decoder) Write(p []byte) (int, error) {
	for _, b := range p {
		d.octet(b)
	}
	return len(p), nil
}

func (d *Decoder) octet(b byte) {
	if !d.synced {
		if b != FEND {
			d.noise++
			return
		}
		d.synced = true
		if d.noise > 0 && d.Dropped != nil {
			d.Dropped(DropNoise, 0, d.noise)
		}
		return
	}
	if b == FEND {
		d.end()
		return
	}
	if d.esc {
		d.esc = false
		switch b {
		case TFEND:
			b = FEND
		case TFESC:
			b = FESC
		default:
			d.bad = true
		}
	} else if b == FESC {
		d.esc = true
		return
	}
	d.n++
	if len(d.buf) < d.max {
		d.buf = append(d.buf, b)
	}
}

// end closes the frame in hand at a FEND. Two FENDs in a row hold nothing
// between them and are not a frame.
func (d *Decoder) end() {
	n, bad := d.n, d.bad || d.esc
	buf := d.buf
	d.buf, d.n, d.esc, d.bad = d.buf[:0], 0, false, false
	switch {
	case n == 0 && !bad:
	case bad:
		if d.Dropped != nil {
			d.Dropped(DropMalformed, 0, n)
		}
	case n > d.max:
		if d.Dropped != nil {
			var typ byte
			if len(buf) > 0 {
				typ = buf[0]
			}
			d.Dropped(DropOversized, typ, n)
		}
	default:
		if d.Frame != nil {
			d.Frame(Frame{Type: buf[0], Data: buf[1:]})
		}
	}
}
