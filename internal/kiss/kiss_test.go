package kiss

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

type got struct {
	frames []string // "type:hexdata"
	drops  []string // "why:n", and "why:n:type" for a frame that was too long
}

func run(limit int, pieces ...[]byte) got {
	var g got
	d := NewDecoder(limit)
	d.Frame = func(f Frame) { g.frames = append(g.frames, fmt.Sprintf("%02x:%x", f.Type, f.Data)) }
	d.Dropped = func(why Drop, typ byte, n int) {
		if why == DropOversized {
			g.drops = append(g.drops, fmt.Sprintf("%d:%d:%02x", why, n, typ))
			return
		}
		if typ != 0 {
			g.drops = append(g.drops, "a type octet was given for a drop that has none")
		}
		g.drops = append(g.drops, fmt.Sprintf("%d:%d", why, n))
	}
	for _, p := range pieces {
		d.Write(p)
	}
	return g
}

func (g got) String() string { return fmt.Sprintf("frames %q drops %q", g.frames, g.drops) }

// Each stream, whole and then cut at every octet boundary into two reads
// and then into single octets, gives the same frames and the same drops.
func TestDecode(t *testing.T) {
	for _, c := range []struct {
		name   string
		in     []byte
		frames []string
		drops  []string
	}{
		{"a data frame", []byte{0xC0, 0x00, 'h', 'i', 0xC0}, []string{"00:6869"}, nil},
		{"both escapes", []byte{0xC0, 0x00, 0xDB, 0xDC, 0xDB, 0xDD, 0xC0}, []string{"00:c0db"}, nil},
		{"TFEND and TFESC bare are data", []byte{0xC0, 0x00, 0xDC, 0xDD, 0xC0}, []string{"00:dcdd"}, nil},
		{"no frame between two FENDs", []byte{0xC0, 0xC0, 0xC0, 0xC0}, nil, nil},
		{"back to back frames share a FEND", []byte{0xC0, 0x00, 'a', 0xC0, 0x00, 'b', 0xC0}, []string{"00:61", "00:62"}, nil},
		{"frames with FENDs to spare", []byte{0xC0, 0xC0, 0x00, 'a', 0xC0, 0xC0, 0xC0, 0x00, 'b', 0xC0, 0xC0}, []string{"00:61", "00:62"}, nil},
		{"a type octet and no data", []byte{0xC0, 0x00, 0xC0}, []string{"00:"}, nil},
		{"a parameter", []byte{0xC0, 0x01, 0x32, 0xC0}, []string{"01:32"}, nil},
		{"return", []byte{0xC0, 0xFF, 0xC0}, []string{"ff:"}, nil},
		{"port 12's data frame, escaped", []byte{0xC0, 0xDB, 0xDC, 'x', 0xC0}, []string{"c0:78"}, nil},
		{"noise before the first FEND", []byte{'G', 'E', 'T', ' ', 0xC0, 0x00, 'a', 0xC0}, []string{"00:61"}, []string{"0:4"}},
		{"noise and never a FEND", []byte("GET / HTTP/1.1\r\n\r\n"), nil, nil},
		{"a bad escape drops the frame, not the stream", []byte{0xC0, 0x00, 'a', 0xDB, 'b', 'c', 0xC0, 0x00, 'd', 0xC0}, []string{"00:64"}, []string{"1:4"}},
		{"an escape cut off by FEND", []byte{0xC0, 0x00, 'a', 0xDB, 0xC0, 0x00, 'd', 0xC0}, []string{"00:64"}, []string{"1:2"}},
		{"a lone FESC as a frame", []byte{0xC0, 0xDB, 0xC0}, nil, []string{"1:0"}},
		{"at the limit", append(append([]byte{0xC0, 0x00}, bytes.Repeat([]byte{'x'}, 7)...), 0xC0), []string{"00:" + fmt.Sprintf("%x", bytes.Repeat([]byte{'x'}, 7))}, nil},
		{"one over the limit", append(append([]byte{0xC0, 0x00}, bytes.Repeat([]byte{'x'}, 8)...), 0xC0, 0x00, 'a', 0xC0), []string{"00:61"}, []string{"2:9:00"}},
		{"a parameter frame over the limit keeps its type", append(append([]byte{0xC0, 0x56}, bytes.Repeat([]byte{'x'}, 8)...), 0xC0), nil, []string{"2:9:56"}},
		{"an escaped type octet over the limit", append(append([]byte{0xC0, 0xDB, 0xDC}, bytes.Repeat([]byte{'x'}, 8)...), 0xC0), nil, []string{"2:9:c0"}},
		{"far over the limit", append(append([]byte{0xC0, 0x00}, bytes.Repeat([]byte{0xDB, 0xDC}, 5000)...), 0xC0), nil, []string{"2:5001:00"}},
		{"an unfinished frame is not a frame", []byte{0xC0, 0x00, 'a', 'b'}, nil, nil},
	} {
		want := got{c.frames, c.drops}.String()
		if g := run(8, c.in).String(); g != want {
			t.Errorf("%s: whole: %s, want %s", c.name, g, want)
		}
		for cut := 0; cut <= len(c.in); cut++ {
			if g := run(8, c.in[:cut], c.in[cut:]).String(); g != want {
				t.Errorf("%s: cut at %d: %s, want %s", c.name, cut, g, want)
			}
		}
		var single [][]byte
		for i := range c.in {
			single = append(single, c.in[i:i+1])
		}
		if g := run(8, single...).String(); g != want {
			t.Errorf("%s: octet by octet: %s, want %s", c.name, g, want)
		}
	}
}

// What Encode writes, Decode reads back, for every type octet and for data
// full of the special octets; and the encoding has no FEND inside it.
func TestEncodeRoundTrips(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	special := []byte{FEND, FESC, TFEND, TFESC, 0x00, 0xFF}
	frames := 0
	for typ := 0; typ < 256; typ++ {
		for _, n := range []int{0, 1, 2, 17, 128} {
			data := make([]byte, n)
			for i := range data {
				if rng.Intn(2) == 0 {
					data[i] = special[rng.Intn(len(special))]
				} else {
					data[i] = byte(rng.Intn(256))
				}
			}
			enc := Encode(nil, byte(typ), data)
			if enc[0] != FEND || enc[len(enc)-1] != FEND || bytes.IndexByte(enc[1:len(enc)-1], FEND) >= 0 {
				t.Fatalf("type %#x: the encoding %x is not one frame between two FENDs", typ, enc)
			}
			cut := rng.Intn(len(enc) + 1)
			want := got{frames: []string{fmt.Sprintf("%02x:%x", typ, data)}}.String()
			if g := run(129, enc[:cut], enc[cut:]).String(); g != want {
				t.Fatalf("type %#x, %d octets: read back as %s, want %s", typ, n, g, want)
			}
			frames++
		}
	}
	t.Logf("%d frames round-tripped", frames)
}

func TestTypeOctet(t *testing.T) {
	if f := (Frame{Type: 0xFF}); !f.IsReturn() {
		t.Error("0xFF is Return")
	}
	if f := (Frame{Type: 0x35}); f.Port() != 3 || f.Command() != CmdFullDuplex || f.IsReturn() {
		t.Errorf("0x35 is port %d command %d", f.Port(), f.Command())
	}
	// Return is the whole octet. Every other octet whose low nibble is 15
	// is command 15 on some port, which is no command of the 1987 set.
	for typ := 0; typ < 0xFF; typ++ {
		if f := (Frame{Type: byte(typ)}); f.IsReturn() {
			t.Errorf("0x%02X is read as Return; only 0xFF is", typ)
		}
	}
	if f := (Frame{Type: 0x1F}); f.Port() != 1 || f.Command() != 15 {
		t.Errorf("0x1F is port %d command %d", f.Port(), f.Command())
	}
}

// Any stream at all: no panic, never more held than the limit, and every
// frame handed over is within it.
func FuzzDecode(f *testing.F) {
	f.Add([]byte{0xC0, 0x00, 0xDB, 0xDC, 0xC0})
	f.Add([]byte("GET / HTTP/1.1\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		d := NewDecoder(16)
		d.Frame = func(fr Frame) {
			if 1+len(fr.Data) > 16 {
				t.Fatalf("a frame of %d octets from a decoder that holds 16", 1+len(fr.Data))
			}
		}
		d.Write(in)
		if cap(d.buf) > 16 {
			t.Fatalf("the decoder grew to %d", cap(d.buf))
		}
	})
}
