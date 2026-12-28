package link

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/internal/tnc"
	"github.com/joltcan/sterna/phy/ofdm"
)

// teeSession is the link layer as the host interface sees it, with every
// event also kept for the test. The session's event channel has one reader:
// two would each get some of the events, so the host interface reads this
// copy and the test reads the log.
type teeSession struct {
	*arq.Session
	host chan arq.Event
}

func (s *teeSession) Events() <-chan arq.Event { return s.host }

// hostStation is a station as `sterna run` builds one: radio, link layer and
// host interface, with a host program's two sockets connected to it.
type hostStation struct {
	*station
	t    *testing.T
	cmd  net.Conn
	data net.Conn
	// srv is the host interface itself, and kissAddr its KISS port, empty
	// for a station started without one (withKISSPort).
	srv      *tnc.Server
	kissAddr string

	mu    sync.Mutex
	lines []string
	got   []byte
}

// newHostStation wires a full stack onto dev with the host interface on top
// and connects a client to it. The radio and link layer are configured as
// newStationOn configures them for an unmeasured station. An option changes
// the host interface's configuration before its ports are bound.
func newHostStation(t *testing.T, ctx context.Context, call, mode string, dev audio.Device, opts ...func(*tnc.Config)) *hostStation {
	t.Helper()
	modem, err := ofdm.NewWaveformProfile(mode, nil)
	if err != nil {
		t.Fatalf("%s: %v", call, err)
	}
	rcfg := radio.DefaultConfig()
	rcfg.TXDelay = 20 * time.Millisecond
	rcfg.TXTail = 20 * time.Millisecond
	rcfg.SlotTime = 20 * time.Millisecond
	rcfg.BusyThreshold = 0.05
	lcfg := arq.DefaultConfig()
	lcfg.MyCall = call
	lcfg.Retries = 4
	lcfg.MaxPayload = modem.MaxPayload() - dataFrameOverhead(t)
	lcfg.AckTimeout = 2*modem.FrameDuration(lcfg.MaxPayload) + 4*(rcfg.TXDelay+rcfg.TXTail+rcfg.SlotTime)

	k := &seqKeyer{}
	rad := radio.New(rcfg, &keyedDevice{Device: dev, t: t, call: call, keyer: k}, k, modem, nil)
	sess, err := arq.New(lcfg, rad)
	if err != nil {
		t.Fatalf("%s: %v", call, err)
	}
	log := stationLogFor(t).logger(call)
	rad.SetLogger(log)
	sess.SetLogger(log)

	// The ports are bound before anything runs, and a pair lost to another
	// process between choosing it and binding it is chosen again.
	var ports *tnc.Listeners
	tcfg := tnc.DefaultConfig()
	tcfg.MyCall = call
	for _, opt := range opts {
		opt(&tcfg)
	}
	for attempt := 1; ; attempt++ {
		tcfg.CommandPort = freeLoopbackPort(t)
		tcfg.DataPort = tcfg.CommandPort + 1
		if ports, err = tnc.Listen(tcfg); err == nil {
			break
		}
		if attempt == 20 {
			t.Fatalf("%s: no pair of loopback ports for the host interface: %v", call, err)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	if err := rad.Start(runCtx); err != nil {
		cancel()
		ports.Close()
		t.Fatalf("%s: %v", call, err)
	}
	events := &eventLog{}
	tee := &teeSession{Session: sess, host: make(chan arq.Event, 64)}
	go func() {
		for {
			select {
			case <-runCtx.Done():
				return
			case ev := <-sess.Events():
				events.mu.Lock()
				events.events = append(events.events, ev)
				if ev.Kind == arq.EventData {
					events.data = append(events.data, ev.Data...)
				}
				events.mu.Unlock()
				select {
				case tee.host <- ev:
				case <-runCtx.Done():
					return
				}
			}
		}
	}()
	srv := tnc.New(tcfg, tee, log)
	srv.SetPathSource(rad)
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(runCtx, ports) }()
	done := make(chan struct{})
	go func() { defer close(done); _ = sess.Run(runCtx) }()

	h := &hostStation{
		station: &station{call: call, radio: rad, sess: sess, modem: modem, keyer: k, events: events},
		t:       t,
		srv:     srv,
	}
	if tcfg.KISS {
		h.kissAddr = "127.0.0.1:" + strconv.Itoa(tcfg.CommandPort+2)
	}
	if h.cmd, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(tcfg.CommandPort)); err != nil {
		cancel()
		t.Fatalf("%s: the host interface is not listening: %v", call, err)
	}
	if h.data, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(tcfg.DataPort)); err != nil {
		cancel()
		t.Fatalf("%s: the data port is not listening: %v", call, err)
	}
	// A host program reads both sockets all the time; one that does not is
	// a client that has stopped, and the server treats it as one.
	go func() {
		r := bufio.NewReader(h.cmd)
		for {
			line, err := r.ReadString('\r')
			if err != nil {
				return
			}
			h.mu.Lock()
			h.lines = append(h.lines, strings.TrimSuffix(line, "\r"))
			h.mu.Unlock()
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := h.data.Read(buf)
			h.mu.Lock()
			h.got = append(h.got, buf[:n]...)
			h.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		h.cmd.Close()
		h.data.Close()
		cancel()
		for name, ch := range map[string]chan struct{}{"session": done, "host interface": served} {
			select {
			case <-ch:
			case <-time.After(10 * time.Second):
				t.Errorf("%s: %s did not stop within 10s of cancellation", call, name)
			}
		}
		_ = rad.Close()
	})
	return h
}

// freeLoopbackPort returns a port that was free a moment ago.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func (h *hostStation) hostLines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lines...)
}

func (h *hostStation) received() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.got)
}

// command sends one host command and waits for the reply the server gives
// it at once: the next OK or WRONG after the lines already read.
func (h *hostStation) command(cmd string) {
	h.t.Helper()
	from := len(h.hostLines())
	if _, err := h.cmd.Write([]byte(cmd + "\r")); err != nil {
		h.t.Fatalf("%s: %s: %v", h.call, cmd, err)
	}
	at := h.awaitLine(from, 10*time.Second, cmd+" to be answered",
		func(l string) bool { return l == "OK" || l == "WRONG" })
	if got := h.hostLines()[at]; got != "OK" {
		h.t.Fatalf("%s: %s answered %s\n%s", h.call, cmd, got, h.diagnose())
	}
}

// awaitLine waits for a line at or after index from that satisfies match,
// and returns its index.
func (h *hostStation) awaitLine(from int, within time.Duration, what string, match func(string) bool) int {
	h.t.Helper()
	deadline := time.Now().Add(within)
	for {
		lines := h.hostLines()
		for i := from; i < len(lines); i++ {
			if match(lines[i]) {
				return i
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s: timed out after %v waiting for %s; the host was sent %q\n%s",
				h.call, within, what, lines[min(from, len(lines)):], h.diagnose())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// dataEventsOfSession counts the data blocks the link layer delivered during
// the n-th connection, counted from 1.
func (h *hostStation) dataEventsOfSession(n int) int {
	conn, count := 0, 0
	for _, ev := range h.events.snapshot() {
		switch ev.Kind {
		case arq.EventConnected:
			conn++
		case arq.EventData:
			if conn == n {
				count++
			}
		}
	}
	return count
}

// A general call sent through one station's host interface is reported on the
// other's, and CHAT ON gives the receiving host an SN line for each data
// block: two complete stations on the simulated cable, each driven only
// through its two TCP sockets, as a host program drives it.
//
// Each half is tested in internal/tnc against a link layer that is faked,
// and in internal/arq without a host interface. Nothing ran the two together
// over a waveform, which is where the general call has to be decoded off the
// air and where the SN figure has to come from the radio's own measurement
// of the frames the block arrived in.
//
// What "an SN line per block" can be held to here. The server has a second
// source of SN lines, the damped notification: one when the figure has moved
// by a decibel, at most every ten seconds, and never within ten seconds of a
// block's own line. The two read the same on the socket. So with CHAT ON the
// host must see at least one SN line for each block the link layer delivered
// and at most one more for each ten seconds the session lasted, plus one for
// a notification ahead of the first block; and without CHAT the same session
// must give fewer lines than blocks, which with four blocks the damping
// guarantees unless the session runs past thirty seconds, and the test says
// so if it does.
func TestGeneralCallAndBlockSNThroughTheHostInterface(t *testing.T) {
	requireRealtime(t, sessionMode, 0)
	c := benchCable(t, nil)
	evidenceOnFailure(t, c)
	ctx := testCtx(t)

	a := newHostStation(t, ctx, "TESTA", sessionMode, c.A())
	b := newHostStation(t, ctx, "TESTB", sessionMode, c.B())
	c.Start(ctx)
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)
	diag := func() string { return a.diagnose() + "\n" + b.diagnose() }

	// Each host says who it is first, as a host program does. A connection
	// is not the station's client until it has sent a command, and one that
	// has sent none is told nothing for a minute (tnc's firstCommandWait).
	a.command("MYCALL TESTA")
	b.command("MYCALL TESTB")

	// The general call. B has not asked to be called: a station reports the
	// general calls it hears whether or not it is listening for a call.
	a.command("CQFRAME TESTA")
	at := b.awaitLine(0, 30*time.Second, "the general call to be reported",
		func(l string) bool { return strings.HasPrefix(l, "CQFRAME ") })
	if got := b.hostLines()[at]; got != "CQFRAME TESTA NARROW" {
		t.Errorf("B's host was told %q, want CQFRAME TESTA NARROW: the caller and the "+
			"bandwidth token its host interface is configured with", got)
	}
	for _, l := range a.hostLines() {
		if strings.HasPrefix(l, "CQFRAME ") || l == "CQ NOTSENT" {
			t.Errorf("A's host was told %q about its own general call", l)
		}
	}
	a.waitClear(t, 10*time.Second)
	b.waitClear(t, 10*time.Second)

	// session runs one call from A to B with four blocks of data and returns
	// how many blocks B's link layer delivered, how many SN lines B's host
	// was sent while it was up, and how long that was.
	const blocks = 4
	session := func(n int) (delivered, sn int, up time.Duration) {
		t.Helper()
		fromA, fromB := len(a.hostLines()), len(b.hostLines())
		a.command("CONNECT TESTA TESTB")
		a.awaitLine(fromA, 30*time.Second, "A's host to be told CONNECTED",
			func(l string) bool { return strings.HasPrefix(l, "CONNECTED ") })
		first := b.awaitLine(fromB, 30*time.Second, "B's host to be told CONNECTED",
			func(l string) bool { return strings.HasPrefix(l, "CONNECTED ") })
		started := time.Now()
		for i := 0; i < blocks; i++ {
			before := b.received()
			block := payloadOf(40, byte('a'+i))
			if _, err := a.data.Write(block); err != nil {
				t.Fatalf("A's data socket: %v", err)
			}
			// One at a time, each delivered before the next is handed over,
			// so the link layer cannot carry two of them as one block.
			waitFor(t, 30*time.Second, fmt.Sprintf("B's host to receive block %d of session %d", i+1, n),
				func() bool { return b.received() >= before+len(block) }, diag)
		}
		a.command("DISCONNECT")
		// Events become lines in order, so every line a block produced is
		// ahead of this one.
		last := b.awaitLine(first, 30*time.Second, "B's host to be told DISCONNECTED",
			func(l string) bool { return l == "DISCONNECTED" })
		up = time.Since(started)
		a.awaitLine(fromA, 30*time.Second, "A's host to be told DISCONNECTED",
			func(l string) bool { return l == "DISCONNECTED" })
		for _, l := range b.hostLines()[first:last] {
			if !strings.HasPrefix(l, "SN ") {
				continue
			}
			if _, err := strconv.ParseFloat(strings.TrimPrefix(l, "SN "), 64); err != nil {
				t.Errorf("B's host was sent %q, which is not SN and a number", l)
			}
			sn++
		}
		a.waitClear(t, 10*time.Second)
		b.waitClear(t, 10*time.Second)
		return b.dataEventsOfSession(n), sn, up
	}

	b.command("LISTEN ON")
	delivered, sn, up := session(1)
	t.Logf("without CHAT: %d blocks delivered, %d SN lines, session up %v", delivered, sn, up.Round(time.Millisecond))
	if delivered < blocks {
		t.Fatalf("B's link layer delivered %d blocks of the %d sent one at a time\n%s", delivered, blocks, diag())
	}
	switch {
	case sn < delivered:
	case up > 30*time.Second:
		t.Logf("the session without CHAT ran %v, long enough for the damped notification alone "+
			"to send %d lines; nothing is concluded from this half", up.Round(time.Second), sn)
	default:
		t.Errorf("without CHAT, B's host was sent %d SN lines for %d blocks in %v; the damped "+
			"notification allows one per ten seconds", sn, delivered, up.Round(time.Second))
	}

	b.command("CHAT ON")
	delivered, sn, up = session(2)
	t.Logf("with CHAT ON: %d blocks delivered, %d SN lines, session up %v", delivered, sn, up.Round(time.Millisecond))
	if delivered < blocks {
		t.Fatalf("B's link layer delivered %d blocks of the %d sent one at a time\n%s", delivered, blocks, diag())
	}
	if sn < delivered {
		t.Errorf("with CHAT ON, B's host was sent %d SN lines for %d blocks received; "+
			"want one for each\n%s", sn, delivered, diag())
	}
	if most := delivered + 1 + int(up/(10*time.Second)); sn > most {
		t.Errorf("with CHAT ON, B's host was sent %d SN lines for %d blocks in %v; a line per block "+
			"and the damped notification account for at most %d", sn, delivered, up.Round(time.Second), most)
	}

	if keys, unkeys := b.keyer.counts(); keys != unkeys {
		t.Errorf("B keyed %d times and unkeyed %d: every transmission must end unkeyed", keys, unkeys)
	}
	if keys, unkeys := a.keyer.counts(); keys == 0 || keys != unkeys {
		t.Errorf("A keyed %d times and unkeyed %d: every transmission must end unkeyed", keys, unkeys)
	}
	requireQuiet(t, c)
}
