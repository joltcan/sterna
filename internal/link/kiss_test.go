package link

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/tnc"
	"github.com/joltcan/sterna/wire"
)

// kissClient is an open KISS client as this test stands in for one: its own
// encoder and decoder, written from the framing rules and sharing no code
// with the modem's.
type kissClient struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

// withKISSPort starts a host station with its KISS port on, as -kiss does.
func withKISSPort(cfg *tnc.Config) { cfg.KISS = true }

func (h *hostStation) kiss() *kissClient {
	h.t.Helper()
	if h.kissAddr == "" {
		h.t.Fatalf("%s was started without a KISS port", h.call)
	}
	c, err := net.Dial("tcp", h.kissAddr)
	if err != nil {
		h.t.Fatalf("%s: the KISS port is not listening: %v", h.call, err)
	}
	h.t.Cleanup(func() { c.Close() })
	return &kissClient{t: h.t, conn: c, r: bufio.NewReader(c)}
}

func (k *kissClient) write(typ byte, data []byte) {
	k.t.Helper()
	out := []byte{0xC0}
	for _, b := range append([]byte{typ}, data...) {
		switch b {
		case 0xC0:
			out = append(out, 0xDB, 0xDC)
		case 0xDB:
			out = append(out, 0xDB, 0xDD)
		default:
			out = append(out, b)
		}
	}
	if _, err := k.conn.Write(append(out, 0xC0)); err != nil {
		k.t.Fatal(err)
	}
}

// read returns the next frame, waiting as long as within for it.
func (k *kissClient) read(within time.Duration) (typ byte, data []byte) {
	k.t.Helper()
	k.conn.SetReadDeadline(time.Now().Add(within))
	var f []byte
	for {
		b, err := k.r.ReadByte()
		if err != nil {
			k.t.Fatalf("no KISS frame within %v: %v (had %x)", within, err, f)
		}
		switch {
		case b == 0xC0 && len(f) == 0:
		case b == 0xC0:
			return f[0], f[1:]
		case b == 0xDB:
			n, _ := k.r.ReadByte()
			f = append(f, map[byte]byte{0xDC: 0xC0, 0xDD: 0xDB}[n])
		default:
			f = append(f, b)
		}
	}
}

// ax25UI builds what an APRS client hands a KISS TNC: an AX.25 UI frame
// without flags or frame check. The modem reads none of it; it is here so
// that the octets crossing are the kind the port is for.
func ax25UI(dst, src string, info []byte) []byte {
	addr := func(call string, last bool) []byte {
		a := []byte("      \x60")
		for i := 0; i < len(call) && i < 6; i++ {
			a[i] = call[i]
		}
		for i := 0; i < 6; i++ {
			a[i] <<= 1
		}
		if last {
			a[6] |= 1
		}
		return a
	}
	f := append(addr(dst, false), addr(src, true)...)
	return append(append(f, 0x03, 0xF0), info...)
}

// An open KISS client at each of two stations on the simulated cable: a
// frame written to one port is read from the other, octet for octet, in
// both directions. Before it, every parameter frame is sent with the
// values that would do most harm if they were obeyed, and the transmission
// that follows is still one keyup of the length the radio gave before,
// with the identification in front, held off a busy channel, and followed
// by thirty seconds in which a second frame is dropped.
func TestKISSFramesCrossTheCableBetweenTwoStations(t *testing.T) {
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newHostStation(t, ctx, "TESTA", sessionMode, c.A(), withKISSPort)
	b := newHostStation(t, ctx, "TESTB", sessionMode, c.B(), withKISSPort)
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)
	a.command("MYCALL TESTA")
	b.command("MYCALL TESTB")
	b.command("DATAGRAM ON")
	ka, kb := a.kiss(), b.kiss()

	// The full 128 octets, with the framing's own special octets in the
	// information field.
	info := append([]byte("!5912.34N/01801.23E-"), bytes.Repeat([]byte{0xC0, 0xDB, 0xDC, 0xDD}, 23)...)
	frame := ax25UI("APZSTN", "TESTA", info)
	if len(frame) != 128 {
		t.Fatalf("the test frame is %d octets, want 128", len(frame))
	}
	idLen := len(mustEncode(t, &wire.Frame{Type: wire.TypeID, Src: "TESTA", Payload: []byte("TESTA")}))
	dgLen := len(mustEncode(t, &wire.Frame{Type: wire.TypeBeacon, Src: "TESTA", Dst: "ALL", Payload: append([]byte{3}, frame...)}))
	keyedBefore := a.radio.KeyedTime([]int{idLen, dgLen})

	// TXDELAY and TXtail of 2.55 s, persistence 1, a zero slot, full
	// duplex (transmit whatever the channel is doing), and hardware octets.
	for _, p := range [][]byte{{0x01, 255}, {0x02, 255}, {0x03, 0}, {0x04, 255}, {0x05, 1}, {0x06, 1, 2, 3}, {0xFF}} {
		ka.write(p[0], p[1:])
	}
	// Read only once the port has had all seven, or the figure is the one
	// from before them whatever they did.
	waitFor(t, 10*time.Second, "A's port to have taken the seven parameter frames", func() bool {
		return a.srv.KISSCounts().Ignored == 7
	}, a.diagnose)
	if after := a.radio.KeyedTime([]int{idLen, dgLen}); after != keyedBefore {
		t.Errorf("after the parameter frames the radio would key %v for the frame; before, %v", after, keyedBefore)
	}

	// Carrier sense: with A's channel held busy the frame is not keyed, and
	// it goes when the channel clears.
	c.SetInterference(EndA, 0.3)
	waitFor(t, 10*time.Second, "A to hear a busy channel", a.radio.Busy, a.diagnose)
	keysA, _ := a.keyer.counts()
	keysB, _ := b.keyer.counts()
	tapBefore := len(c.Tap(AtoB).Frames())
	ka.write(0x00, frame)
	for held := time.Now(); time.Since(held) < 1500*time.Millisecond; time.Sleep(10 * time.Millisecond) {
		if now, _ := a.keyer.counts(); now != keysA {
			t.Fatalf("A keyed %v into a busy channel after a FullDuplex frame", time.Since(held))
		}
	}
	c.SetInterference(EndA, 0)
	wrote := time.Now()
	typ, got := kb.read(40 * time.Second)
	t.Logf("the frame reached B's KISS client %v after A's channel cleared", time.Since(wrote).Round(10*time.Millisecond))
	if typ != 0x00 || !bytes.Equal(got, frame) {
		t.Fatalf("B's KISS client read type %#x and %x; A's wrote %x", typ, got, frame)
	}
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	// One keyup at A, of the length the radio gave before the parameter
	// frames, and none at B.
	if now, _ := a.keyer.counts(); now-keysA != 1 {
		t.Errorf("A keyed %d times for one KISS frame", now-keysA)
	}
	if now, _ := b.keyer.counts(); now != keysB {
		t.Errorf("B keyed %d times on receiving a KISS frame", now-keysB)
	}
	spans := a.keyer.spans()
	last := spans[len(spans)-1]
	if d := last.end.Sub(last.start); d > keyedBefore+500*time.Millisecond {
		t.Errorf("A was keyed for %v; the radio's figure before the parameter frames was %v", d, keyedBefore)
	} else {
		t.Logf("A was keyed for %v; the radio's own figure is %v", d.Round(time.Millisecond), keyedBefore.Round(time.Millisecond))
	}
	// Identification first, then the datagram, of kind 3, under A's
	// station callsign.
	onAir := c.Tap(AtoB).Frames()[tapBefore:]
	if len(onAir) != 2 || onAir[0].Frame.Type != wire.TypeID || string(onAir[0].Frame.Payload) != "TESTA" ||
		onAir[1].Frame.Type != wire.TypeBeacon || onAir[1].Frame.Src != "TESTA" || onAir[1].Frame.Payload[0] != 0x03 {
		t.Errorf("on the air from A: %d frames %+v; want A's identification and then a BEACON of kind 3", len(onAir), onAir)
	}
	// B's command client, which asked for datagrams, is told as well.
	lines := b.datagramLines()
	if want := "DATAGRAM RX TESTA 3 "; len(lines) != 1 || !strings.HasPrefix(lines[0], want) ||
		!strings.HasSuffix(lines[0], " "+base64.StdEncoding.EncodeToString(frame)) {
		t.Errorf("B's command client was told %q; want one line beginning %q with the same octets", lines, want)
	}

	// The interval: a second frame at once is dropped, counted and keys
	// nothing.
	keysA, _ = a.keyer.counts()
	ka.write(0x00, []byte("again"))
	waitFor(t, 10*time.Second, "A's second frame to be counted as not sent", func() bool {
		return a.srv.KISSCounts().NotSent["RATE"] == 1
	}, a.diagnose)
	if now, _ := a.keyer.counts(); now != keysA {
		t.Errorf("A keyed for a second KISS frame inside the interval")
	}

	// And the other way: B has sent nothing, so its interval is not running.
	reply := ax25UI("APZSTN", "TESTB", []byte(">heard you"))
	kb.write(0x00, reply)
	if typ, got := ka.read(40 * time.Second); typ != 0 || !bytes.Equal(got, reply) {
		t.Fatalf("A's KISS client read type %#x and %x; B's wrote %x", typ, got, reply)
	}
	if counts := a.srv.KISSCounts(); counts.Sent != 1 || counts.Ignored != 7 {
		t.Errorf("A's port counted %+v; want 1 sent and 7 ignored", counts)
	}
}

func mustEncode(t *testing.T, f *wire.Frame) []byte {
	t.Helper()
	b, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}
