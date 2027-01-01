package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/channel"
	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/link"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/internal/tnc"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

type keyer struct {
	mu sync.Mutex
	on bool
}

func (k *keyer) Key() error     { k.mu.Lock(); k.on = true; k.mu.Unlock(); return nil }
func (k *keyer) Unkey() error   { k.mu.Lock(); k.on = false; k.mu.Unlock(); return nil }
func (k *keyer) Close() error   { return nil }
func (k *keyer) String() string { return "test keyer" }

func freePair(t *testing.T) (net.Listener, net.Listener, int) {
	t.Helper()
	for i := 0; i < 50; i++ {
		a, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := a.Addr().(*net.TCPAddr).Port
		b, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p+1))
		if err == nil {
			return a, b, p
		}
		a.Close()
	}
	t.Fatal("no pair of loopback ports")
	return nil, nil, 0
}

// modem starts one whole station, radio, link layer and host interface, built
// as cmd/sterna's run builds one, and returns its command port. The transmit
// lead, tail and slot are shortened and the busy threshold fixed, as
// internal/link's tests have them, so the test takes seconds; nothing else
// differs from a station started with -profile anyradio and the defaults.
//
// The radio's PTT and busy edges are wired to the host interface as run
// wires them. Without that the modem writes no PTT ON, and PTT ON inside a
// general call is the only thing that tells the client the call went out.
func modem(t *testing.T, ctx context.Context, call string, dev audio.Device) (int, *radio.Radio) {
	t.Helper()
	w, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	rcfg := radio.DefaultConfig()
	rcfg.TXDelay, rcfg.TXTail, rcfg.SlotTime = 20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond
	rcfg.BusyThreshold = 0.05
	empty, _ := (&wire.Frame{Type: wire.TypeData, Version: wire.Version}).Encode()
	lcfg := arq.DefaultConfig()
	lcfg.MyCall = call
	lcfg.Adapt = true
	lcfg.MaxPayload = w.MaxPayload() - len(empty)
	lcfg.AckTimeout = 2*w.FrameDuration(lcfg.MaxPayload) + 240*time.Millisecond
	// The server is set before the radio starts the goroutines that call back.
	var srv *tnc.Server
	rad := radio.New(rcfg, dev, &keyer{}, w, func(on bool) { srv.SetPTT(on) })
	rad.SetBusyHandler(func(busy bool) { srv.SetBusy(busy) })
	sess, err := arq.New(lcfg, rad)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tcfg := tnc.DefaultConfig()
	tcfg.MyCall = call
	tcfg.Bandwidth = w.Bandwidth()
	var ports *tnc.Listeners
	for i := 0; ; i++ {
		a, b, p := freePair(t)
		a.Close()
		b.Close()
		tcfg.CommandPort, tcfg.DataPort = p, p+1
		if ports, err = tnc.Listen(tcfg); err == nil {
			break
		}
		if i == 20 {
			t.Fatal(err)
		}
	}
	srv = tnc.New(tcfg, sess, log)
	if err := rad.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv.SetPathSource(rad)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = srv.Serve(ctx, ports) }()
	go func() { defer wg.Done(); _ = sess.Run(ctx) }()
	t.Cleanup(func() { wg.Wait(); _ = rad.Close() })
	return tcfg.CommandPort, rad
}

// relay stands between a client and its modem on real loopback sockets and
// keeps every line the client writes to the command port: the record that
// the client sent nothing docs/TNC.md does not list.
type relay struct {
	port int
	mu   sync.Mutex
	sent []string
	// reads, when set, is called with each line the modem writes, before
	// the client is given it.
	reads func(string)
}

func newRelay(t *testing.T, ctx context.Context, modemPort int, reads func(string)) *relay {
	cl, dl, p := freePair(t)
	r := &relay{port: p, reads: reads}
	context.AfterFunc(ctx, func() { cl.Close(); dl.Close() })
	serve := func(l net.Listener, to int, record bool) {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			m, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(to))
			if err != nil {
				c.Close()
				continue
			}
			go func() {
				defer c.Close()
				if !record || r.reads == nil {
					_, _ = io.Copy(c, m)
					return
				}
				lines := bufio.NewReader(m)
				for {
					l, err := lines.ReadString('\r')
					if err != nil {
						return
					}
					r.reads(strings.TrimSuffix(l, "\r"))
					if _, err := io.WriteString(c, l); err != nil {
						return
					}
				}
			}()
			go func() {
				defer m.Close()
				buf := make([]byte, 4096)
				var line []byte
				for {
					n, err := c.Read(buf)
					if record {
						for _, b := range buf[:n] {
							if b == '\r' {
								r.mu.Lock()
								r.sent = append(r.sent, string(line))
								r.mu.Unlock()
								line = nil
							} else {
								line = append(line, b)
							}
						}
					}
					if n > 0 {
						_, _ = m.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}
	go serve(cl, modemPort, true)
	go serve(dl, modemPort+1, false)
	return r
}

// operator is one person at one sterna-chat: what they type and what they read.
type operator struct {
	t     *testing.T
	name  string
	cable func() string // how the simulated cable kept up, for a failure
	in    *io.PipeWriter
	mu    sync.Mutex
	out   bytes.Buffer
	done  chan error
}

func (o *operator) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.out.Write(p)
}

func (o *operator) screen() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.out.String()
}

func (o *operator) types(line string) { fmt.Fprintln(o.in, line) }

// reads waits until the screen shows want.
func (o *operator) reads(want string, within time.Duration) {
	o.t.Helper()
	deadline := time.Now().Add(within)
	for {
		s := o.screen()
		if strings.Contains(s, want) {
			return
		}
		if time.Now().After(deadline) {
			o.t.Fatalf("%s never read %q within %v; the screen shows:\n%s\n%s", o.name, want, within, s, o.cable())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func sitDown(t *testing.T, name string, port int, cable func() string) *operator {
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	o := &operator{t: t, name: name, in: pw, done: make(chan error, 1), cable: cable}
	go func() { o.done <- run("127.0.0.1", port, pr, o) }()
	return o
}

// onAir waits until a station's tap has decoded a frame of type last
// somewhere behind one of type after, which is how the station's final
// transmission in this test is named, and returns everything it has sent.
// The taps decode behind the stations, so what a station has just sent is
// waited for, not assumed to be there.
func onAir(t *testing.T, c *link.Cable, d link.Dir, call string, last wire.Type, after wire.Type) []link.TapFrame {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		frames := c.Tap(d).Frames()
		seenAfter := false
		for _, f := range frames {
			if f.Frame.Type == after {
				seenAfter = true
			} else if seenAfter && f.Frame.Type == last {
				return frames
			}
		}
		if time.Now().After(deadline) {
			var story []string
			for _, f := range frames {
				story = append(story, f.Frame.Type.String())
			}
			t.Fatalf("%s's last frames never showed on the cable (a %s after a %s); it sent: %s",
				call, last, after, strings.Join(story, " "))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// identified checks one station's whole time on the air against what
// docs/TNC.md and SPEC 30.7 promise of its identification, and returns what
// it sent, in order, and everything that is wrong with it. The client can
// do nothing about any of this, which is the point: it never sends MYCALL
// and never writes a callsign of its own into anything.
func identified(call string, frames []link.TapFrame) (story string, wrong []string) {
	bad := func(format string, a ...any) { wrong = append(wrong, fmt.Sprintf(format, a...)) }
	isID := func(i int) bool {
		return i >= 0 && i < len(frames) && frames[i].Frame.Type == wire.TypeID
	}
	var types []string
	firstConnect, firstConnAck, lastDisc := -1, -1, -1
	for i, f := range frames {
		types = append(types, f.Frame.Type.String())
		if f.Frame.Src != "" && f.Frame.Src != call {
			bad("%s transmitted a %s frame from %q", call, f.Frame.Type, f.Frame.Src)
		}
		switch f.Frame.Type {
		case wire.TypeID:
			if string(f.Frame.Payload) != call {
				bad("%s identified as %q", call, f.Frame.Payload)
			}
		case wire.TypeCQ, wire.TypeBeacon, wire.TypeDiscAck:
			if !isID(i - 1) {
				bad("%s sent %s with no identification directly in front of it", call, f.Frame.Type)
			}
		case wire.TypeConnect:
			if firstConnect < 0 {
				firstConnect = i
			}
		case wire.TypeConnAck:
			if firstConnAck < 0 {
				firstConnAck = i
			}
		case wire.TypeDisc:
			lastDisc = i
		}
	}
	if !isID(0) {
		bad("the first thing %s ever sent was not its identification", call)
	}
	// Only the first of each: a call that is repeated and an answer that is
	// given again go without an identification of their own (SPEC 30.7),
	// and this session may have needed either.
	if firstConnect >= 0 && !isID(firstConnect-1) {
		bad("%s called with no identification directly in front of its first CONNECT", call)
	}
	if firstConnAck >= 0 && !isID(firstConnAck-1) {
		bad("%s answered with no identification directly in front of its first CONNACK", call)
	}
	if lastDisc >= 0 && !isID(lastDisc+1) {
		bad("%s hung up and no identification followed its last DISC", call)
	}
	return strings.Join(types, " "), wrong
}

// The check above passes on every run of the cable test, so here it is
// shown to see each thing it is there for: a station's air time with one
// fault in it.
func TestTheIdentificationCheckSeesWhatItIsThereFor(t *testing.T) {
	fr := func(typ wire.Type, src, payload string) link.TapFrame {
		return link.TapFrame{Frame: &wire.Frame{Type: typ, Src: src, Payload: []byte(payload)}}
	}
	id := fr(wire.TypeID, "ALDER", "ALDER")
	for name, tc := range map[string]struct {
		frames []link.TapFrame
		want   string
	}{
		"as it should be":               {[]link.TapFrame{id, fr(wire.TypeCQ, "ALDER", ""), id, fr(wire.TypeConnAck, "ALDER", ""), fr(wire.TypeConnAck, "ALDER", ""), fr(wire.TypeData, "", "x"), fr(wire.TypeDisc, "", ""), fr(wire.TypeDisc, "", ""), id, id, fr(wire.TypeBeacon, "ALDER", "")}, ""},
		"a general call with no ID":     {[]link.TapFrame{id, fr(wire.TypeData, "", ""), fr(wire.TypeCQ, "ALDER", "")}, "sent CQ with no identification"},
		"a datagram with no ID":         {[]link.TapFrame{id, fr(wire.TypeData, "", ""), fr(wire.TypeBeacon, "ALDER", "")}, "sent BEACON with no identification"},
		"a call with no ID":             {[]link.TapFrame{id, fr(wire.TypeData, "", ""), fr(wire.TypeConnect, "ALDER", "")}, "in front of its first CONNECT"},
		"an answer with no ID":          {[]link.TapFrame{id, fr(wire.TypeData, "", ""), fr(wire.TypeConnAck, "ALDER", "")}, "in front of its first CONNACK"},
		"a hang-up with no ID":          {[]link.TapFrame{id, fr(wire.TypeDisc, "", ""), fr(wire.TypeData, "", "")}, "no identification followed its last DISC"},
		"a hang-up answered, no ID":     {[]link.TapFrame{id, fr(wire.TypeData, "", ""), fr(wire.TypeDiscAck, "", "")}, "sent DISCACK with no identification"},
		"somebody else's callsign":      {[]link.TapFrame{fr(wire.TypeID, "ALDER", "BIRCH")}, `identified as "BIRCH"`},
		"a frame from somebody else":    {[]link.TapFrame{id, id, fr(wire.TypeCQ, "BIRCH", "")}, `a CQ frame from "BIRCH"`},
		"something before the first ID": {[]link.TapFrame{fr(wire.TypeData, "", ""), id}, "was not its identification"},
		"nothing sent at all":           {nil, "was not its identification"},
	} {
		_, wrong := identified("ALDER", tc.frames)
		got := strings.Join(wrong, "; ")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: the check said %q, want %q", name, got, tc.want)
		}
	}
}

// onTheCable starts two whole stations, ALDER and BIRCH, on the simulated
// cable and returns once both read the channel clear: the cable, how it kept
// up, and each station's command port.
func onTheCable(t *testing.T) (ctx context.Context, c *link.Cable, kept func() string, alder, birch int) {
	t.Helper()
	wires := channel.Cable
	wires.ClockPPM = 0
	c, err := link.New(link.Config{AtoB: wires, BtoA: wires, Seed: 20261228, Profile: ofdm.AnyRadio})
	if err != nil {
		t.Fatal(err)
	}
	// A machine that fell behind shows here, and a failure is reported with
	// it so that one is told from a fault.
	kept = func() string {
		st := c.Stats()
		return fmt.Sprintf("the cable: %d late ticks, %d and %d capture chunks dropped, after %s",
			st.LateTicks, st.Overruns[0], st.Overruns[1], c.Elapsed().Round(time.Second))
	}
	ctx, cancel := context.WithCancel(context.Background())
	pa, ra := modem(t, ctx, "ALDER", c.A())
	pb, rb := modem(t, ctx, "BIRCH", c.B())
	t.Cleanup(cancel) // registered last, so it runs first and the stations can stop
	c.Start(ctx)
	for _, r := range []*radio.Radio{ra, rb} {
		// A station that has not yet measured its noise floor reads the
		// channel as busy and holds its first transmission back.
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, _, ready := r.Squelch(); ready && !r.Busy() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the channel never read clear; " + kept())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return ctx, c, kept, pa, pb
}

// Two people, each at a sterna-chat, each sterna-chat on real loopback
// sockets to a whole sterna station, the two stations joined by the
// simulated cable: a general call, a call, lines both ways and both at once,
// a hang-up and a message to everyone. Every step is waited on by the words
// the person would read. Then three things are checked that no screen shows:
// that each program sent the modem nothing docs/TNC.md does not list, that
// nothing either person typed went unconfirmed, and that each station
// identified itself on the air throughout, under its own callsign.
func TestTwoOperatorsChatOverTheCable(t *testing.T) {
	ctx, c, kept, pa, pb := onTheCable(t)
	relA, relB := newRelay(t, ctx, pa, nil), newRelay(t, ctx, pb, nil)
	alder, birch := sitDown(t, "alder", relA.port, kept), sitDown(t, "birch", relB.port, kept)
	const w = 60 * time.Second

	alder.types("/cq")
	alder.reads("General call sent", w)
	birch.reads("ALDER is calling anyone. /call ALDER to answer.", w)

	birch.types("/call alder")
	birch.reads("Calling ALDER...", w)
	birch.reads("Connected to ALDER", w)
	alder.reads("Connected to BIRCH", w)

	alder.types("hello birch, är du där?")
	birch.reads("ALDER: hello birch, är du där?", w)
	alder.reads("> hello birch, är du där?  (delivered to BIRCH's modem", w)
	birch.types("yes, loud and clear")
	alder.reads("BIRCH: yes, loud and clear", w)
	birch.reads("> yes, loud and clear  (delivered to ALDER's modem", w)

	// Both at once: the two stations transmit over each other and the link
	// layer has to draw them apart (SPEC 30.5.7).
	alder.types("alder at the same moment")
	birch.types("birch at the same moment")
	birch.reads("ALDER: alder at the same moment", 2*w)
	alder.reads("BIRCH: birch at the same moment", 2*w)
	alder.reads("> alder at the same moment  (delivered", 2*w)
	birch.reads("> birch at the same moment  (delivered", 2*w)

	// In a session a message to everyone is refused by the program itself.
	alder.types("/all not now")
	alder.reads("cannot go out while you are connected", w)

	birch.types("/bye")
	birch.reads("Disconnected from ALDER.", w)
	alder.reads("The connection to BIRCH has ended", w)

	alder.types("/all hello everyone")
	alder.reads("> to everyone: hello everyone  (sent;", w)
	birch.reads("ALDER to everyone: hello everyone", w)

	birch.types("/heard")
	birch.reads("Heard ALDER ", w)

	alder.types("/quit")
	birch.types("/quit")
	for _, o := range []*operator{alder, birch} {
		select {
		case err := <-o.done:
			if err != nil {
				t.Errorf("%s: %v", o.name, err)
			}
		case <-time.After(w):
			t.Errorf("%s did not leave", o.name)
		}
	}
	for _, o := range []*operator{alder, birch} {
		// Every mark for a line that was not confirmed or did not go
		// has NOT in capitals; nothing else the program prints does.
		s := o.screen()
		if strings.Contains(s, "NOT ") {
			t.Errorf("%s was told something was not sent or not confirmed:\n%s\n%s", o.name, s, kept())
		}
		t.Logf("%s's screen:\n%s", o.name, s)
	}

	// Every line either program sent is a command of the document's table.
	verbs := documented(t)
	for name, r := range map[string]*relay{"alder": relA, "birch": relB} {
		r.mu.Lock()
		sent := append([]string(nil), r.sent...)
		r.mu.Unlock()
		if len(sent) < 4 {
			t.Errorf("%s's relay recorded only %q", name, sent)
		}
		for _, line := range sent {
			if verb, ok := documentedCommand(verbs, line); !ok {
				t.Errorf("%s sent %q: %s is not in the command table of docs/TNC.md", name, line, verb)
			}
		}
		t.Logf("%s sent: %q", name, sent)
	}

	// Identification on the air. ALDER's last transmission is the message
	// to everyone; BIRCH's is the identification that closes its hang-up.
	for _, st := range []struct {
		call        string
		dir         link.Dir
		last, after wire.Type
	}{
		{"ALDER", link.AtoB, wire.TypeBeacon, wire.TypeDiscAck},
		{"BIRCH", link.BtoA, wire.TypeID, wire.TypeDisc},
	} {
		story, wrong := identified(st.call, onAir(t, c, st.dir, st.call, st.last, st.after))
		for _, w := range wrong {
			t.Error(w)
		}
		t.Logf("%s on the air: %s", st.call, story)
	}
	t.Log(kept())
}

// ALDER's operator calls CEDAR at the moment ALDER's modem has begun to
// answer a call from BIRCH, which the program cannot have told them of. The
// modem refuses the call to CEDAR with a DISCONNECTED that may be written on
// either side of the CONNECTED; either way the two operators then talk, and
// ALDER's can hang up.
func TestCallingAsAnotherStationsCallIsAnswered(t *testing.T) {
	ctx, _, kept, pa, pb := onTheCable(t)
	var alder *operator
	seated := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var order []string
	relA := newRelay(t, ctx, pa, func(l string) {
		<-seated
		if l == "PENDING" {
			once.Do(func() { alder.types("/call cedar") })
		}
		if l == "DISCONNECTED" || strings.HasPrefix(l, "CONNECTED") {
			mu.Lock()
			order = append(order, l)
			mu.Unlock()
		}
	})
	relB := newRelay(t, ctx, pb, nil)
	alder = sitDown(t, "alder", relA.port, kept)
	birch := sitDown(t, "birch", relB.port, kept)
	close(seated)
	const w = 60 * time.Second

	birch.types("/call alder")
	birch.reads("Connected to ALDER", w)
	alder.reads("The call to CEDAR was not made: ", w)
	alder.reads("Connected to BIRCH", w)
	birch.types("are you there?")
	alder.reads("BIRCH: are you there?", w)
	alder.types("here")
	birch.reads("ALDER: here", w)
	alder.reads("> here  (delivered to BIRCH's modem", w)
	alder.types("/bye")
	alder.reads("Disconnected from BIRCH.", w)
	birch.reads("The connection to ALDER has ended", w)
	if s := alder.screen(); strings.Contains(s, "has ended") || strings.Contains(s, "did not answer") {
		t.Errorf("alder was told something that did not happen:\n%s\n%s", s, kept())
	}
	mu.Lock()
	t.Logf("ALDER's modem wrote, in order: %q; %s", order, kept())
	mu.Unlock()
}
