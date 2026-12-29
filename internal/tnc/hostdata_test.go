package tnc

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/wire"
)

// scriptAir is a transceiver the test drives by hand: it keeps what the
// station transmits and hands it the frames the test puts on the air.
type scriptAir struct {
	in  chan []byte
	mu  sync.Mutex
	out []*wire.Frame
}

func (a *scriptAir) Send(_ context.Context, raw []byte) error {
	if f, err := wire.Decode(raw); err == nil {
		a.mu.Lock()
		a.out = append(a.out, f)
		a.mu.Unlock()
	}
	return nil
}
func (a *scriptAir) Frames() <-chan []byte { return a.in }
func (a *scriptAir) put(t *testing.T, f *wire.Frame) {
	t.Helper()
	f.Version = wire.Version
	raw, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	a.in <- raw
}

// sentOf returns the frames of one type transmitted so far.
func (a *scriptAir) sentOf(typ wire.Type) []*wire.Frame {
	a.mu.Lock()
	defer a.mu.Unlock()
	var fs []*wire.Frame
	for _, f := range a.out {
		if f.Type == typ {
			fs = append(fs, f)
		}
	}
	return fs
}

// dataIn returns the payload transmitted in one session, each sequence
// number once.
func (a *scriptAir) dataIn(session uint32) []byte {
	var b []byte
	next := uint16(1)
	for _, f := range a.sentOf(wire.TypeData) {
		if f.Session == session && f.Seq == next {
			b = append(b, f.Payload...)
			next++
		}
	}
	return b
}

// scriptedStation is the link layer and the host interface over a scriptAir,
// at the timers they ship with, with a client listening.
func scriptedStation(t *testing.T) (*linkBehindHost, *scriptAir, int) {
	t.Helper()
	air := &scriptAir{in: make(chan []byte, 8)}
	h := newLinkBehindHostOn(t, air)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.sess.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	send(t, h.c, "LISTEN ON")
	awaitLine(t, h.c, h.r, "OK")
	return h, air, h.c.RemoteAddr().(*net.TCPAddr).Port
}

// awaitWithin is awaitLine for a line that may take longer than its three
// seconds.
func awaitWithin(t *testing.T, c net.Conn, r *bufio.Reader, want string, d time.Duration) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(d))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("no %q within %s: %v", want, d, err)
		}
		if strings.TrimSuffix(line, "\r") == want {
			return
		}
	}
}

func waitLong(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(d); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// What a host writes for one station is never transmitted to the next.
//
// The host writes three reads' worth for K1AAA in one go. While the first of
// it waits for its acknowledgement the station hears K1AAA's DISC, which
// anyone who heard the session can forge, and K1BBB's call right behind it.
// The rest of the write used to be read on and carried in K1BBB's session.
//
// Both kinds of client are here: one that keeps its data socket open from one
// session to the next, and one that opens a new one for each session. Each
// writes to K1BBB once it has read K1BBB's CONNECTED, and that, whole and
// alone, has to be what K1BBB is sent.
func TestTheRestOfAHostWriteIsNotSentToTheNextStation(t *testing.T) {
	const s1, s2 = 0x11110001, 0x22220002
	for _, reopens := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopens=%v", reopens), func(t *testing.T) {
			h, air, port := scriptedStation(t)
			data := dialData(t, port)
			defer func() { data.Close() }()

			air.put(t, &wire.Frame{Type: wire.TypeConnect, Session: s1, Src: "K1AAA", Dst: "W1AW"})
			awaitLine(t, h.c, h.r, "CONNECTED K1AAA W1AW NARROW")
			stream := append(append(bytes.Repeat([]byte{'A'}, 4096), bytes.Repeat([]byte{'B'}, 4096)...),
				bytes.Repeat([]byte{'C'}, 4096)...)
			if _, err := data.Write(stream); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(air.dataIn(s1)) > 0 }, "the first data to K1AAA")

			air.put(t, &wire.Frame{Type: wire.TypeDisc, Session: s1, Src: "K1AAA", Dst: "W1AW"})
			air.put(t, &wire.Frame{Type: wire.TypeConnect, Session: s2, Src: "K1BBB", Dst: "W1AW"})
			awaitLine(t, h.c, h.r, "DISCONNECTED")
			if reopens {
				data.Close()
			}
			awaitWithin(t, h.c, h.r, "CONNECTED K1BBB W1AW NARROW", 25*time.Second)
			if reopens {
				data = dialData(t, port)
			}
			const greeting = "good evening K1BBB"
			if _, err := io.WriteString(data, greeting); err != nil {
				t.Fatal(err)
			}
			waitLong(t, 25*time.Second, func() bool { return len(air.dataIn(s2)) > 0 },
				"the data written for K1BBB to go out")
			if got := air.dataIn(s2); string(got) != greeting {
				t.Errorf("K1BBB was sent %d octets beginning %q; the host wrote it %q",
					len(got), got[:min(len(got), 16)], greeting)
			}
		})
	}
}

// The case the review did not run: the same attack by a station that has
// heard nothing of the session. It draws a busy refusal, and what the refusal
// tells it does not end the session, so the write goes on to the station it
// was written for and a second call by the stranger is refused as the first.
func TestAStrangerCannotTurnAHostWriteToItself(t *testing.T) {
	const s1, stranger = 0x11110001, 0x33330003
	h, air, port := scriptedStation(t)
	data := dialData(t, port)
	defer data.Close()
	air.put(t, &wire.Frame{Type: wire.TypeConnect, Session: s1, Src: "K1AAA", Dst: "W1AW"})
	awaitLine(t, h.c, h.r, "CONNECTED K1AAA W1AW NARROW")
	stream := bytes.Repeat([]byte("0123456789abcdef"), 768) // three reads
	if _, err := data.Write(stream); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(air.dataIn(s1)) > 0 }, "the first data to K1AAA")

	refusals := func() (fs []*wire.Frame) {
		for _, f := range air.sentOf(wire.TypeConnAck) {
			if f.Reason != wire.ReasonNormal {
				fs = append(fs, f)
			}
		}
		return fs
	}
	call := func() { air.put(t, &wire.Frame{Type: wire.TypeConnect, Session: stranger, Src: "K9EVIL", Dst: "W1AW"}) }
	call()
	waitFor(t, func() bool { return len(refusals()) == 1 }, "the stranger's call to be refused")
	learned := refusals()[0].Session
	if learned == s1 {
		t.Errorf("the refusal gave the stranger the live session's identifier")
	}
	air.put(t, &wire.Frame{Type: wire.TypeDisc, Session: learned, Src: "K1AAA", Dst: "W1AW"})
	call()
	waitFor(t, func() bool { return len(refusals()) == 2 }, "the stranger's second call to be refused")

	// K1AAA is still there and acknowledges everything it is sent.
	acked := 0
	waitLong(t, 25*time.Second, func() bool {
		if fs := air.sentOf(wire.TypeData); len(fs) > acked {
			last := fs[len(fs)-1]
			if last.Flags&wire.FlagPoll != 0 {
				acked = len(fs)
				air.put(t, &wire.Frame{Type: wire.TypeAck, Session: s1, Src: "K1AAA", Dst: "W1AW", Ack: last.Seq})
			}
		}
		return len(air.dataIn(s1)) >= len(stream)
	}, "the whole write to reach K1AAA")
	if got := air.dataIn(s1); !bytes.Equal(got, stream) {
		t.Errorf("K1AAA was sent %d octets that are not the %d written for it", len(got), len(stream))
	}
	for _, f := range air.sentOf(wire.TypeData) {
		if f.Session != s1 {
			t.Fatalf("data went out in session %#x", f.Session)
		}
	}
	if p := h.sess.Peer(); p != "K1AAA" {
		t.Errorf("connected to %q, want K1AAA", p)
	}
}

// offered is every octet the link layer was offered for one session.
func (f *fakeSession) offered(no uint64) (octets []byte, sessions map[uint64]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sessions = map[uint64]bool{}
	for i, b := range f.sent {
		sessions[f.sentIn[i]] = true
		if f.sentIn[i] == no {
			octets = append(octets, b...)
		}
	}
	return octets, sessions
}

// A client in the middle of a stream when its session is replaced goes on
// writing until it reads DISCONNECTED. All of that is discarded, however the
// writes fall against the reads, and the next session begins with the first
// octet written after its CONNECTED was read.
func TestAClientThatWritesUntilItIsToldIsNotCarriedOver(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	quiet(t, c, r) // the client has the port before anything is emitted
	data := dialData(t, port)
	defer data.Close()

	connected := func(no uint64, peer string) {
		sess.emit(arq.Event{Kind: arq.EventConnected, Peer: peer, CalledAs: "W1AW", Inbound: true, Session: no})
	}
	connected(1, "K1AAA")
	awaitLine(t, c, r, "CONNECTED K1AAA W1AW NARROW")
	const last = 6
	for no := uint64(2); no <= last; no++ {
		stop, stopped := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := io.WriteString(data, "old"); err != nil {
					return
				}
				// Longer than drainLook, so that the socket is found empty
				// between two writes of a stream that has not ended.
				time.Sleep(50 * time.Millisecond)
			}
		}()
		waitFor(t, func() bool { old, _ := sess.offered(no - 1); return bytes.HasSuffix(old, []byte("oldold")) },
			"the stream to be under way")
		sess.emit(arq.Event{Kind: arq.EventDisconnected})
		connected(no, "K1BBB")
		awaitLine(t, c, r, "DISCONNECTED")
		// A client is not required to be quick: this one takes a fifth of a
		// second to act on the line, and handoverSettle allows for it.
		time.Sleep(200 * time.Millisecond)
		close(stop)
		<-stopped
		awaitLine(t, c, r, "CONNECTED K1BBB W1AW NARROW")
		if _, err := io.WriteString(data, "NEW"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { b, _ := sess.offered(no); return len(b) >= 3 }, "the new session's data")
		if got, _ := sess.offered(no); !bytes.HasPrefix(got, []byte("NEW")) {
			t.Fatalf("session %d was offered %q first; the client wrote %q on reading its CONNECTED", no, got, "NEW")
		}
	}
}

// A client that never stops writing cannot be told apart from one with
// something to say to the new station, so its data connection is closed, and
// the new session is announced all the same. With a short pause between any
// two writes and with a longer one: 20 ms used to be taken for the end. Not
// with none at all: ten such writers at once on a loaded Mac had their
// streams stand still for more than half a second in about a third of the runs
// (why was not established), and that is the pause this cannot see through.
func TestAClientThatNeverStopsWritingLosesItsDataConnection(t *testing.T) {
	for _, pause := range []time.Duration{time.Millisecond, 60 * time.Millisecond} {
		t.Run(pause.String(), func(t *testing.T) {
			sess := newFakeSession()
			port, logs := startLogged(t, sess)
			c, r := dialCmd(t, port)
			defer c.Close()
			quiet(t, c, r) // the client has the port before anything is emitted
			data := dialData(t, port)
			defer data.Close()
			sess.emit(arq.Event{Kind: arq.EventConnected, Peer: "K1AAA", CalledAs: "W1AW", Inbound: true, Session: 1})
			awaitLine(t, c, r, "CONNECTED K1AAA W1AW NARROW")
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				for {
					if _, err := io.WriteString(data, "old"); err != nil {
						return
					}
					time.Sleep(pause)
				}
			}()
			waitFor(t, func() bool { b, _ := sess.offered(1); return len(b) > 0 }, "the stream to be under way")
			sess.emit(arq.Event{Kind: arq.EventDisconnected})
			sess.emit(arq.Event{Kind: arq.EventConnected, Peer: "K1BBB", CalledAs: "W1AW", Inbound: true, Session: 2})
			awaitWithin(t, c, r, "CONNECTED K1BBB W1AW NARROW", 3*handoverLimit)
			select {
			case <-ended:
			case <-time.After(3 * time.Second):
				t.Fatal("the data connection of a client that never stopped writing is still open")
			}
			if _, sessions := sess.offered(2); sessions[2] {
				t.Error("data of the old session was offered in the new one")
			}
			if !strings.Contains(logs.String(), "went on writing after its session ended") {
				t.Errorf("nothing logged:\n%s", logs)
			}
		})
	}
}

// What the client writes is for the station it was last told of, or for none.
// The link layer holds a session's end and beginning until they are taken
// (arq's emit); were one missing all the same, the client is told of the end
// before the next station, and data from a station it was not told of leaves
// what it writes going nowhere.
func TestAClientNeverWritesToAStationItWasNotToldOf(t *testing.T) {
	for _, c := range []struct {
		name string
		next arq.Event
		told string // the line the event brings, "" for none
	}{
		{"the next session's CONNECTED", arq.Event{Kind: arq.EventConnected, Peer: "K1BBB", CalledAs: "W1AW", Inbound: true, Session: 2}, "DISCONNECTED"},
		{"the next session's data", arq.Event{Kind: arq.EventData, Peer: "K1BBB", Data: []byte("hello from B"), Session: 2}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			sess := newFakeSession()
			port := start(t, sess, false)
			cc, r := dialCmd(t, port)
			defer cc.Close()
			quiet(t, cc, r)
			data := dialData(t, port)
			defer data.Close()
			sess.emit(arq.Event{Kind: arq.EventConnected, Peer: "K1AAA", CalledAs: "W1AW", Inbound: true, Session: 1})
			awaitLine(t, cc, r, "CONNECTED K1AAA W1AW NARROW")
			if _, err := io.WriteString(data, "for A "); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { o, _ := sess.offered(1); return len(o) > 0 }, "the first write")
			sess.emit(c.next)
			if c.told != "" {
				awaitLine(t, cc, r, c.told)
				awaitLine(t, cc, r, "CONNECTED K1BBB W1AW NARROW")
				return
			}
			got := make([]byte, len(c.next.Data))
			_ = data.SetReadDeadline(time.Now().Add(3 * time.Second))
			if _, err := io.ReadFull(data, got); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(data, "still for A"); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { b, _ := sess.offered(0); return string(b) == "still for A" }, "the second write to be offered for no session")
		})
	}
}

// Data is for the session the client had been told of as it was read, not for
// the one that is up when its turn comes: here the reader is held with a chunk
// in hand while the session it was written in is replaced.
func TestAChunkInHandBelongsToTheSessionItWasReadIn(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	conn := &dataClient{Conn: server}
	defer conn.Close()
	srv := &Server{hostSess: 1}
	go func() { _, _ = io.WriteString(client, "for A") }()
	buf := make([]byte, 16)
	n, sess, err := conn.next(buf, 0, srv.currentSession)
	srv.closeHostSession()
	srv.mu.Lock()
	srv.hostSess = 2
	srv.mu.Unlock()
	if err != nil || string(buf[:n]) != "for A" || sess != 1 {
		t.Errorf("read %q for session %d (%v), want session 1", buf[:n], sess, err)
	}
}

// Data written with a session up but before the client was told of it was not
// written for that session: it is offered for none, and the link layer
// refuses it.
func TestDataWrittenBeforeCONNECTEDIsForNoSession(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	quiet(t, c, r) // the client has the port before anything is emitted
	data := dialData(t, port)
	defer data.Close()
	if _, err := io.WriteString(data, "too soon"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { b, _ := sess.offered(0); return string(b) == "too soon" }, "the early data")
	sess.emit(arq.Event{Kind: arq.EventConnected, Peer: "K1AAA", CalledAs: "W1AW", Inbound: true, Session: 7})
	awaitLine(t, c, r, "CONNECTED K1AAA W1AW NARROW")
	if _, err := io.WriteString(data, "in time"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { b, _ := sess.offered(7); return string(b) == "in time" }, "the session's data")
}
