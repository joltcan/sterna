package arq

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/wire"
)

// probeStation is an endpoint that also takes measurements and walks a mode
// ladder, so the whole probe exchange runs between two complete stations with
// no radio, no sound card and no waveform.
type probeStation struct {
	*endpoint

	mu sync.Mutex
	// sent records every frame that reached the transmitter, and mode records
	// the ladder rung it went out on. "No transmission" is the assertion the
	// rate limiter is built around, so it has to be observable.
	sent  [][]byte
	modes []string
	// snd is what this station claims to have heard. measures reports whether
	// it takes measurements at all.
	snd      phy.Sounding
	measures bool
	// wait is what carrier sense will claim to have cost, for PONG octet 10.
	wait time.Duration
	rung int
	// maxFrame is the waveform's hard frame limit, as PayloadHint reports it.
	// Zero means unlimited, which is what a simulated channel is: there is no
	// waveform to overflow, and every test that does not set it must behave
	// exactly as it did before the limit existed.
	maxFrame int
}

// ladder is the real one's shape: bottom rung first, and the bottom rung is the
// reference mode every probe is pinned to.
var ladder = []string{"BPSK-1/2", "QPSK-1/2", "QAM16-1/2", "QAM64-3/4"}

func newProbeStation(e *endpoint) *probeStation {
	return &probeStation{
		endpoint: e,
		snd:      healthySounding(),
		measures: true,
		rung:     len(ladder) - 1, // stations run at their ceiling
	}
}

func (p *probeStation) Send(ctx context.Context, frame []byte) error {
	p.mu.Lock()
	p.sent = append(p.sent, append([]byte(nil), frame...))
	p.modes = append(p.modes, ladder[p.rung])
	p.mu.Unlock()
	return p.endpoint.Send(ctx, frame)
}

func (p *probeStation) SendBatchAfterWait(ctx context.Context, build func(time.Duration) ([][]byte, error)) error {
	p.mu.Lock()
	wait := p.wait
	p.mu.Unlock()
	frames, err := build(wait)
	if err != nil {
		return err
	}
	for _, f := range frames {
		if err := p.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

// PayloadHint reports the frame limit the way the radio does: the preference
// moves with the mode ladder and the maximum does not, so both are the same
// number here.
func (p *probeStation) PayloadHint() (preferred, maximum int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxFrame, p.maxFrame
}

func (p *probeStation) ProbeMeasurement() (probe.Measurement, bool) {
	p.mu.Lock()
	snd, ok := p.snd, p.measures
	p.mu.Unlock()
	if !ok {
		return probe.Measurement{}, false
	}
	return probe.Measure(snd)
}

func (p *probeStation) Profiles() []path.Profile {
	return []path.Profile{
		{Name: "dataport", CarLo: 8, CarHi: 57, Carriers: 50, DataCells: 42},
		{Name: "anyradio", CarLo: 22, CarHi: 57, Carriers: 36, DataCells: 30},
	}
}

func (p *probeStation) TxMode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return ladder[p.rung]
}

func (p *probeStation) StepDown() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rung == 0 {
		return false
	}
	p.rung--
	return true
}

func (p *probeStation) StepUp() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rung == len(ladder)-1 {
		return false
	}
	p.rung++
	return true
}

// frames decodes everything this station transmitted.
func (p *probeStation) frames(t *testing.T) []*wire.Frame {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*wire.Frame, 0, len(p.sent))
	for _, raw := range p.sent {
		f, err := wire.Decode(raw)
		if err != nil {
			t.Fatalf("a frame that went on the air did not decode: %v", err)
		}
		out = append(out, f)
	}
	return out
}

func (p *probeStation) transmissions() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sent)
}

// healthySounding is a flat narrow-profile frame at the pinned reference mode.
func healthySounding() phy.Sounding {
	return shapedSounding(func(int) (float64, float64) { return 22, 0 })
}

// shapedSounding builds a 50-carrier sounding whose MER and level come from f.
func shapedSounding(f func(i int) (mer, lvl float64)) phy.Sounding {
	return shapedSoundingAt(8, 57, f)
}

// shapedSoundingAt is shapedSounding over a named geometry, for the tests that
// care which profile is answering — anyradio's 36 carriers are what the frame
// limit bites on.
func shapedSoundingAt(carLo, carHi int, f func(i int) (mer, lvl float64)) phy.Sounding {
	n := carHi - carLo + 1
	s := phy.Sounding{
		At: time.Now(), Stage: phy.StagePayload,
		ProfName: probe.ProfileName(carLo, carHi, (&probeStation{}).Profiles()),
		CarLo:    carLo, CarHi: carHi,
		ModeName: "BPSK-1/2", ModeBits: 1,
		Pilot:   make([]bool, n),
		LevelDB: make([]float64, n),
		MERdB:   make([]float64, n),
		SNRdB:   21.5, SNRValid: true,
		Blocks: phy.BlockStatus{Total: 3, OK: []bool{true, true, true}},
	}
	for i := 0; i < n; i++ {
		s.Pilot[i] = probe.IsPilot(i)
		s.MERdB[i], s.LevelDB[i] = f(i)
	}
	return s
}

// newProbePair wires two probe-capable stations together and returns them with
// their sessions. The answering station opts in, as an operator would.
func newProbePair(t *testing.T, answer bool) (caller, responder *station, ctx, rsp *probeStation) {
	t.Helper()
	ea, eb, _ := newPair()
	ctx, rsp = newProbeStation(ea), newProbeStation(eb)
	caller = newStation(t, "SM0ABC", ctx, false)
	responder = newProbeStation2(t, "W1AW", rsp, answer)
	return caller, responder, ctx, rsp
}

// newProbeStation2 is newStation with the probe responder switched on.
func newProbeStation2(t *testing.T, call string, tx Transceiver, answer bool) *station {
	t.Helper()
	return newProbeStationLogged(t, call, tx, answer, nil)
}

// logBuf collects log output for the one assertion that is about what the
// operator is told rather than about what went on the air. Guarded because the
// session goroutine writes it while the test reads it.
type logBuf struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *logBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newProbeStationLogged is newProbeStation2 with the logger set before Run
// starts. SetLogger takes no lock, so it cannot be called afterwards.
func newProbeStationLogged(t *testing.T, call string, tx Transceiver, answer bool, log *slog.Logger) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 300 * time.Millisecond
	cfg.Retries = 4
	cfg.AnswerProbes = answer
	// The shortest budget the limiter will enforce, so a test of the cooldown
	// is not also a test of the budget.
	cfg.ProbeBudget = probe.MinBudget
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetLogger(log) // nil leaves the session's own
	sess.SetListen(true)
	c, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = sess.Run(c) }()
	st := &station{sess: sess, events: make(chan Event, 64), cancel: cancel}
	go func() {
		for ev := range sess.Events() {
			select {
			case st.events <- ev:
			default:
			}
		}
	}()
	return st
}

// R1, and the reason the design leaves forMe completely untouched: the
// broadcast exemption covers identification, beacons and general calls, and a
// probe is none of them. Until now that invariant was protected by a comment
// and by nothing else.
//
// A broadcast probe would be the first frame in the protocol accepted from a
// stranger AND causing a transmission, and on a half-duplex channel every
// station in range would answer the same frame in the same instant. It is also
// the perfect amplification primitive: one cheap forged frame, many guaranteed
// emissions.
//
// Two locks, and the second half of this test is here because the responder's
// gate is not one of them: probe.Admit's only argument is the caller's Src, so
// it cannot see a destination and does not check one. The locks on the
// destination are forMe and handlePing's own, and both are pinned below.
func TestAProbeAddressedToEverybodyIsRefused(t *testing.T) {
	ea, eb, _ := newPair()
	listenerTX := newProbeStation(ea)
	listener := newStation(t, "W1AW", listenerTX, true)
	_ = eb

	for _, typ := range []wire.Type{wire.TypePing, wire.TypePong} {
		for _, dst := range []string{"CQ", "ALL", "cq", ""} {
			payload, err := probe.EncodePing(probe.Ping{FullArray: true})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := (&wire.Frame{
				Type: typ, Src: "SM0XYZ", Dst: dst,
				Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}},
			}).Encode()
			if err != nil {
				t.Fatal(err)
			}
			f, err := wire.Decode(raw)
			if err != nil {
				t.Fatal(err)
			}
			if listener.sess.forMe(f) {
				t.Fatalf("a %s addressed to %q was accepted; a probe must name one station",
					typ, dst)
			}
		}
	}

	// The second lock, reached directly because the first one makes it
	// unreachable through the channel. A station that answers probes, is idle,
	// has something measured, and is handed a broadcast-addressed PING anyway:
	// still nothing on the air.
	answererTX := newProbeStation(eb)
	answerer := newProbeStation2(t, "SM0ABC", answererTX, true)
	for _, dst := range []string{"CQ", "ALL", ""} {
		payload, err := probe.EncodePing(probe.Ping{FullArray: true})
		if err != nil {
			t.Fatal(err)
		}
		answerer.sess.handlePing(context.Background(), &wire.Frame{
			Type: wire.TypePing, Src: "SM0XYZ", Dst: dst,
			Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}},
		}, time.Now())
		if n := answererTX.transmissions(); n != 0 {
			t.Fatalf("a PING addressed to %q drew %d transmissions past forMe", dst, n)
		}
	}
}

// The headline exchange, end to end: the caller learns what its own transmitter
// sounds like on arrival, which no receiver can tell it about itself.
func TestProbeExchange(t *testing.T) {
	caller, responder, callerTX, rspTX := newProbePair(t, true)
	rspTX.mu.Lock()
	rspTX.wait = 600 * time.Millisecond
	rspTX.mu.Unlock()

	out, err := caller.sess.Probe("W1AW")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if out.Attempts != 1 {
		t.Errorf("the exchange took %d attempts", out.Attempts)
	}
	if out.M.SNRdB != 21.5 {
		t.Errorf("SNR came back as %.1f dB, want the responder's 21.5", out.M.SNRdB)
	}
	if out.M.ModeName() != "BPSK-1/2" {
		t.Errorf("the measured frame's mode is %q, want the pinned rung", out.M.ModeName())
	}
	// Octet 10: the responder's own carrier sense, so a slow answer can be
	// attributed to the channel rather than to the station.
	if out.M.ChannelWait != 600*time.Millisecond {
		t.Errorf("channel wait came back as %s, want 600ms", out.M.ChannelWait)
	}
	if out.Rep.Verdict != path.VerdictNone {
		t.Errorf("a healthy path produced verdict %s", out.Rep.Verdict.Token())
	}

	// R3: both frames belong to no conversation, so a probe cannot postpone a
	// live session's peer-gone backstop or be mistaken for one.
	for _, f := range callerTX.frames(t) {
		if f.Type == wire.TypePing && f.Session != 0 {
			t.Errorf("the PING carried session %#x; a probe belongs to no conversation", f.Session)
		}
	}
	var pongs int
	for _, f := range rspTX.frames(t) {
		if f.Type != wire.TypePong {
			continue
		}
		pongs++
		if f.Session != 0 {
			t.Errorf("the PONG carried session %#x", f.Session)
		}
		// R2: the answer goes to the PING's Src and nowhere else.
		if !wire.SameCall(f.Dst, "SM0ABC") {
			t.Errorf("the PONG was addressed to %q, want the caller", f.Dst)
		}
	}
	if pongs != 1 {
		t.Fatalf("the responder sent %d answers to one probe; the cap is one", pongs)
	}
	_ = responder
}

// The measurement crosses the air and comes back as a verdict about the
// caller's own transmit path — the fault of 2026-08-08, which was invisible to
// the station that owned it.
func TestProbeReportsALoudUnusableLowEnd(t *testing.T) {
	caller, _, _, rspTX := newProbePair(t, true)
	rspTX.mu.Lock()
	rspTX.snd = shapedSounding(func(i int) (float64, float64) {
		if i < 14 {
			return -2, 9 - float64(i)*0.5 // hot and unusable at once
		}
		return 22, 0
	})
	rspTX.mu.Unlock()

	out, err := caller.sess.Probe("W1AW")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if out.Rep.Verdict != path.VerdictGroupDelay {
		t.Fatalf("verdict %s; carriers that arrive above mid-band level and do not "+
			"decode are group delay, not roll-off and not a level problem",
			out.Rep.Verdict.Token())
	}
	ev := caller.await(t, EventProbeResult, 2*time.Second)
	if ev.Probe == nil || ev.Probe.V != path.VerdictGroupDelay {
		t.Fatalf("the host event carried %+v", ev.Probe)
	}
	if ev.Probe.Suggest != "anyradio" {
		t.Errorf("suggested %q; the profile that avoids the bottom 14 carriers is anyradio",
			ev.Probe.Suggest)
	}
}

// The typed event, and the property it exists for: the host interface writes
// to a line-delimited socket, and a probe result is built out of octets a
// stranger transmitted. Nothing air-sourced may travel as text.
func TestProbeResultIsTypedAndCarriesNoAirSourcedText(t *testing.T) {
	caller, _, _, rspTX := newProbePair(t, true)
	// A geometry this station's catalogue does not contain, which is legal: the
	// array is self-describing, so a caller can read a PONG from a profile it
	// has never heard of.
	rspTX.mu.Lock()
	snd := healthySounding()
	snd.CarLo, snd.CarHi = 9, 58
	snd.ProfName = "a name from the far station"
	rspTX.snd = snd
	rspTX.mu.Unlock()

	if _, err := caller.sess.Probe("W1AW"); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	ev := caller.await(t, EventProbeResult, 2*time.Second)
	if ev.Data != nil {
		t.Fatalf("the event carried %d bytes of data", len(ev.Data))
	}
	if ev.Probe == nil {
		t.Fatal("no typed result")
	}
	if ev.Probe.Profile != "" {
		t.Fatalf("profile came back as %q; nothing in this station's catalogue matches "+
			"bins 9..58, and a name may never be taken from the air", ev.Probe.Profile)
	}
	if !wire.SameCall(ev.Peer, "W1AW") {
		t.Fatalf("peer is %q; it must be the callsign this station was asked to probe", ev.Peer)
	}
	// The one geometry the catalogue does know is named, from the catalogue.
	if got := probe.ProfileName(8, 57, (&probeStation{}).Profiles()); got != "dataport" {
		t.Fatalf("a known geometry named %q", got)
	}
}

// The whole rate limiter rests on this: an over-budget responder is SILENT. A
// refusal is a transmission, and a limiter that answers "I will not answer" has
// converted a cheap forged PING into a guaranteed emission — the exact
// amplification vector the budget exists to close.
func TestAnOverBudgetResponderTransmitsNothingAtAll(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	_ = newProbeStation2(t, "W1AW", rspTX, true)

	// The first probe is answered.
	injectPing(t, stranger, "SM0XYZ", "W1AW")
	waitFor(t, func() bool { return countType(t, rspTX, wire.TypePong) == 1 },
		"the first probe to be answered")
	before := rspTX.transmissions()

	// A second probe from a different station, inside the budget, and a third
	// from the same one, inside its cooldown. Neither may produce anything at
	// all: not a PONG, not a refusal, not an identification frame.
	injectPing(t, stranger, "N0CALL", "W1AW")
	injectPing(t, stranger, "SM0XYZ", "W1AW")
	time.Sleep(300 * time.Millisecond)
	if after := rspTX.transmissions(); after != before {
		for _, f := range rspTX.frames(t)[before:] {
			t.Errorf("an over-budget responder transmitted a %s to %q", f.Type, f.Dst)
		}
		t.Fatalf("%d frames went on the air after the budget was spent; the correct "+
			"number is zero", after-before)
	}
}

// The maintainer's departure, enforced where it matters: a station that was
// never told to answer probes transmits nothing when one arrives.
func TestAStationThatWasNotAskedToAnswerProbesIsSilent(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	_ = newProbeStation2(t, "W1AW", rspTX, false)

	injectPing(t, stranger, "SM0XYZ", "W1AW")
	time.Sleep(300 * time.Millisecond)
	if n := rspTX.transmissions(); n != 0 {
		t.Fatalf("a station with answering off transmitted %d frames; probe answering "+
			"is opt-in because it keys a transmitter for a stranger", n)
	}
}

// R4 and §7.3: MER is not comparable across constellations, so the probe
// removes the variable rather than correcting for it. One constellation, one
// clip threshold, one clean floor, and every probe array comparable with every
// other.
func TestThePingGoesOutAtTheBottomRungAndTheRungComesBack(t *testing.T) {
	caller, _, callerTX, _ := newProbePair(t, true)
	if callerTX.TxMode() != ladder[len(ladder)-1] {
		t.Fatalf("this test needs a station at its ceiling, not %s", callerTX.TxMode())
	}
	if _, err := caller.sess.Probe("W1AW"); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	frames := callerTX.frames(t)
	callerTX.mu.Lock()
	modes := append([]string(nil), callerTX.modes...)
	callerTX.mu.Unlock()
	found := false
	for i, f := range frames {
		if f.Type != wire.TypePing {
			continue
		}
		found = true
		if modes[i] != "BPSK-1/2" {
			t.Fatalf("the PING went out at %s; every probe is pinned to BPSK-1/2 or "+
				"no two measurements can be compared", modes[i])
		}
	}
	if !found {
		t.Fatal("no PING was transmitted")
	}
	if got := callerTX.TxMode(); got != ladder[len(ladder)-1] {
		t.Fatalf("the ladder was left at %s; the rung must be restored after the probe", got)
	}
}

// Two attempts per operator request, and no more. The answer to "no reply" is
// usually that the station is not there or is not running this profile, and
// neither is fixed by asking again — meanwhile every attempt is airtime.
func TestTheCallerStopsAfterTwoAttempts(t *testing.T) {
	ea, _, _ := newPair()
	callerTX := newProbeStation(ea) // nothing at the far end
	caller := newStation(t, "SM0ABC", callerTX, false)
	// The real waits are 15 s and 45 s, which is a minute of test time for one
	// assertion. They are fields for exactly this reason.
	caller.sess.probeWait = 60 * time.Millisecond
	caller.sess.probeDeadline = time.Second

	out, err := caller.sess.Probe("W1AW")
	if err == nil {
		t.Fatal("a probe nobody answered reported success")
	}
	if out.Attempts != probe.MaxAttempts {
		t.Errorf("the caller made %d attempts, want %d", out.Attempts, probe.MaxAttempts)
	}
	if n := countType(t, callerTX, wire.TypePing); n != probe.MaxAttempts {
		t.Fatalf("%d PINGs went on the air for one operator request; the cap is %d",
			n, probe.MaxAttempts)
	}
}

// A second probe to the same station, straight away, is refused before
// anything is transmitted: the station is inside the cooldown it just reported.
func TestASecondProbeToTheSameStationIsRefusedWithoutTransmitting(t *testing.T) {
	caller, _, callerTX, _ := newProbePair(t, true)
	if _, err := caller.sess.Probe("W1AW"); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	before := callerTX.transmissions()
	if _, err := caller.sess.Probe("W1AW"); err == nil {
		t.Fatal("a repeat probe inside the per-station gap was accepted")
	}
	if after := callerTX.transmissions(); after != before {
		t.Fatalf("%d frames went on the air for a refused probe", after-before)
	}
}

// An answer nobody asked for must not reach the host: a client may not be made
// to render a result off an unrequested frame from a stranger.
func TestAnUnsolicitedPongIsDroppedWithoutAnEvent(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	listener := newProbeStation2(t, "W1AW", rspTX, true)

	m, ok := probe.Measure(healthySounding())
	if !ok {
		t.Fatal("the fixture sounding could not be measured")
	}
	val, err := probe.EncodePong(m)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := (&wire.Frame{
		Type: wire.TypePong, Src: "SM0XYZ", Dst: "W1AW",
		Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: val}},
	}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	stranger.peer <- raw

	select {
	case ev := <-listener.events:
		if ev.Kind == EventProbeResult {
			t.Fatal("an unsolicited PONG produced a probe result")
		}
	case <-time.After(300 * time.Millisecond):
	}
	if n := rspTX.transmissions(); n != 0 {
		t.Fatalf("an unsolicited PONG drew %d transmissions", n)
	}
}

// A PING whose payload does not decode is not answered. The frame arrived from
// a stranger; there is nothing to say about it and nothing worth transmitting.
func TestAPingWithAnUnreadablePayloadIsNotAnswered(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	_ = newProbeStation2(t, "W1AW", rspTX, true)

	for _, val := range [][]byte{nil, {0}, {9, 0}, {probe.Version, 0xFF}} {
		f := &wire.Frame{Type: wire.TypePing, Src: "SM0XYZ", Dst: "W1AW"}
		if val != nil {
			f.Extensions = []wire.TLV{{Type: wire.ExtCapability, Value: val}}
		}
		raw, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		stranger.peer <- raw
	}
	time.Sleep(300 * time.Millisecond)
	if n := rspTX.transmissions(); n != 0 {
		t.Fatalf("a PING with an unreadable payload drew %d transmissions", n)
	}
}

// A station with nothing measured cannot say what it heard, so it says
// nothing rather than transmitting a plausible number.
func TestAStationWithNoMeasurementAnswersNothing(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	rspTX.measures = false
	_ = newProbeStation2(t, "W1AW", rspTX, true)

	injectPing(t, stranger, "SM0XYZ", "W1AW")
	time.Sleep(300 * time.Millisecond)
	if n := rspTX.transmissions(); n != 0 {
		t.Fatalf("a station with no measurement transmitted %d frames", n)
	}
}

// injectPing puts a probe from src on the air towards the station at the far
// end of from.
func injectPing(t *testing.T, from *probeStation, src, dst string) {
	t.Helper()
	payload, err := probe.EncodePing(probe.Ping{FullArray: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := (&wire.Frame{
		Type: wire.TypePing, Src: src, Dst: dst,
		Extensions: []wire.TLV{{Type: wire.ExtCapability, Value: payload}},
	}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	from.peer <- raw
}

func countType(t *testing.T, p *probeStation, typ wire.Type) int {
	t.Helper()
	n := 0
	for _, f := range p.frames(t) {
		if f.Type == typ {
			n++
		}
	}
	return n
}

// waitFor polls for a condition rather than sleeping for a guess. Every false
// result this project has chased came from a harness that slept instead of
// waiting.
func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A stranger does not get to spend a live session.
//
// The operator asking to probe mid-session is refused with "a probe is a
// diagnostic and this one can occupy the station for 45 s. Running it inside a
// live session would starve the peer past its own timeouts." Every word of that
// is just as true when the frame arrives from someone who is not the operator,
// and there is nobody to ask: an answer is up to 30 s of carrier sense plus
// key-up plus airtime, and for all of it the run loop serves neither the peer
// nor the host. dispatch reaches handlePing from the acknowledgement wait too,
// so this fires mid-transfer as well as between transfers.
func TestAStrangersProbeIsRefusedDuringASession(t *testing.T) {
	ea, eb, _ := newPair()
	callerTX, rspTX := newProbeStation(ea), newProbeStation(eb)
	caller := newStation(t, "SM0ABC", callerTX, false)
	answerer := newProbeStation2(t, "W1AW", rspTX, true)

	if err := caller.sess.Connect("W1AW"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	answerer.await(t, EventConnected, 2*time.Second)

	// The operator of the answering station is refused, as they already were.
	if _, err := answerer.sess.Probe("SM0XYZ"); err == nil {
		t.Fatal("the operator was allowed to probe from inside a session")
	}
	// And so is a station that is not in the conversation at all.
	injectPing(t, callerTX, "W1XYZ", "W1AW")
	time.Sleep(300 * time.Millisecond)
	for _, f := range rspTX.frames(t) {
		if f.Type == wire.TypePong {
			t.Fatalf("a PONG to %q went out mid-session: a stranger, not the operator, "+
				"decided to key this transmitter and block the run loop", f.Dst)
		}
	}
	if st := answerer.sess.State(); st != StateConnected {
		t.Fatalf("the session is %s after the probe arrived", st)
	}
}

// The answer has to fit the waveform that will carry it, and on the default
// profile at its lowest ceiling (-mode BPSK-1/2) it does not: anyradio's frame
// limit is 64 octets there (2 blocks of 32; 448 at the shipped QAM16-3/4) and
// a full 36-carrier PONG between two six-character callsigns is 65.
//
// Off by one here, where the measurement states no peak, and by two with the
// headroom octet a station that reports its peak adds; on the default profile
// at that ceiling, for ordinary callsigns. What it produced
// before was the failure class main.go still carries a comment about — the
// budget spent, carrier sense run, and the send refused with "payload too
// large" from inside the modem, silently from the caller's side.
//
// The cross-check goes and the measurement stays: the block map is 2 octets
// here and is never a substitute for the array (§4.4), while the pilot levels
// are the only discriminator between the two edge verdicts and survive.
func TestAnAnswerIsTrimmedToFitTheWaveform(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	rspTX.mu.Lock()
	rspTX.maxFrame = 64 // anyradio at a BPSK-1/2 ceiling: blocks*blockBytes, 2*32
	rspTX.snd = shapedSoundingAt(22, 57, func(int) (float64, float64) { return 22, 0 })
	rspTX.mu.Unlock()
	_ = newProbeStation2(t, "SM0ABC", rspTX, true)

	injectPing(t, stranger, "SM0XYZ", "SM0ABC")
	waitFor(t, func() bool { return countType(t, rspTX, wire.TypePong) == 1 },
		"the answer that is one octet too long to send whole")

	frames := rspTX.frames(t)
	rspTX.mu.Lock()
	sizes := make([]int, len(rspTX.sent))
	for i, raw := range rspTX.sent {
		sizes[i] = len(raw)
	}
	rspTX.mu.Unlock()

	for i, f := range frames {
		if f.Type != wire.TypePong {
			continue
		}
		if sizes[i] > 64 {
			t.Fatalf("the answer went out at %d octets against a limit of 64; the modem "+
				"would have refused it as payload too large", sizes[i])
		}
		val, ok := f.Extension(wire.ExtCapability)
		if !ok {
			t.Fatal("the answer carried no measurement")
		}
		m, err := probe.DecodePong(val)
		if err != nil {
			t.Fatalf("the trimmed answer does not decode: %v", err)
		}
		if m.SNRdB != 21.5 || len(m.MERdB) != 36 {
			t.Fatalf("trimming lost the measurement: SNR %.1f, %d carriers", m.SNRdB, len(m.MERdB))
		}
		if m.PilotLevelDB == nil {
			t.Fatal("the pilot levels were shed before the block map, which costs the " +
				"discriminator between roll-off and group delay to save a cross-check")
		}
		if m.Blocks.Total != 0 {
			t.Fatalf("the block map is still there at %d octets; nothing was trimmed", sizes[i])
		}
		// And what came back is still analysable, which is the whole point of
		// shedding in that order rather than answering with the scalars.
		if _, ok := probe.Analyse(m, time.Now(), (&probeStation{}).Profiles()); !ok {
			t.Fatal("the trimmed answer cannot be analysed")
		}
	}
}

// When even the measurement will not fit, the station is silent — and it is
// silent before it identifies and before carrier sense, so an answer that can
// never go out costs no key-up and does not block the run loop for up to 30 s
// waiting for a channel it will not use.
func TestAnAnswerThatCannotBeMadeToFitIsNotTransmittedAtAll(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	rspTX.mu.Lock()
	rspTX.maxFrame = 40 // narrower than the scalars and the array together
	rspTX.mu.Unlock()
	_ = newProbeStation2(t, "W1AW", rspTX, true)

	injectPing(t, stranger, "SM0XYZ", "W1AW")
	time.Sleep(300 * time.Millisecond)
	if n := rspTX.transmissions(); n != 0 {
		for _, f := range rspTX.frames(t) {
			t.Errorf("a %s to %q went on the air", f.Type, f.Dst)
		}
		t.Fatalf("%d frames went out for an answer that cannot be transmitted", n)
	}
}

// R2, and the part of it that is a cost rather than a prohibition: the answer
// is addressed to the PING's Src, so a caller picks the destination and moves
// the airtime by choosing what it calls itself. wire.ValidCallsign accepts
// 1..255 octets and this path is not the place to invent a second, stricter
// definition of a callsign — the rest of the stack talks to those stations
// happily.
//
// What bounds it is the waveform. The answer must fit one frame, so the longest
// callsign a caller can buy airtime with is whatever is left after the
// measurement, and past that the station says nothing at all.
func TestALongCallsignBuysNoAirtime(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	rspTX.mu.Lock()
	rspTX.maxFrame = 96 // dataport: 3 blocks of 32
	rspTX.mu.Unlock()
	_ = newProbeStation2(t, "W1AW", rspTX, true)

	injectPing(t, stranger, strings.Repeat("X", 200), "W1AW")
	time.Sleep(300 * time.Millisecond)
	if n := rspTX.transmissions(); n != 0 {
		t.Fatalf("%d frames went out towards a 200-octet callsign; the frame limit is "+
			"what bounds the airtime a caller can name itself into", n)
	}
}

// R3, the half that Session = 0 does not buy. heard() once had a second branch
// that matched on Src, so a PING forged with the peer's callsign would postpone
// the backstop that writes a vanished peer off — a liveness timer anybody on the
// frequency can reset is not a liveness timer, which is the same finding that
// took CQ out of it. That branch is gone, and the probe types stay excluded by
// name: one citing a live session, against their own rule, counts for nothing
// either.
func TestAForgedProbeDoesNotPostponeThePeerGoneBackstop(t *testing.T) {
	ea, _, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	sess, err := New(cfg, newProbeStation(ea))
	if err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	sess.state, sess.peer, sess.sessID = StateConnected, "W1AW", 0x1234
	sess.lastHeard = time.Time{}
	sess.mu.Unlock()

	for _, typ := range []wire.Type{wire.TypePing, wire.TypePong} {
		sess.heard(&wire.Frame{Type: typ, Src: "W1AW"})
		sess.heard(&wire.Frame{Type: typ, Src: "W1AW", Session: 0x1234})
		sess.mu.Lock()
		moved := !sess.lastHeard.IsZero()
		sess.mu.Unlock()
		if moved {
			t.Fatalf("a %s forged as the peer held the peer-gone backstop open", typ)
		}
	}
	// The frames that do mean the peer is still there still say so, or this
	// test would pass with heard() gutted.
	sess.heard(&wire.Frame{Type: wire.TypeID, Src: "W1AW", Session: 0x1234})
	sess.mu.Lock()
	moved := !sess.lastHeard.IsZero()
	sess.mu.Unlock()
	if !moved {
		t.Fatal("an identification from the peer did not record it as heard")
	}
}

// §5.3: the one line an answering station prints carries the verdict *it*
// computed, so the operator of a helpful station can see what they are helping
// with. Trimming the answer to fit the waveform must not take that away — what
// fits in a frame is a property of the waveform, and what this station heard is
// not.
//
// The tight limit here forces both optional fields out, so the answer on the
// air carries no level curve and the caller correctly gets no verdict. The
// station that made the measurement still has the curve, and still says what it
// found.
func TestTheAnsweringStationLogsTheVerdictItHeardNotTheOneThatFitted(t *testing.T) {
	ea, eb, _ := newPair()
	stranger, rspTX := newProbeStation(ea), newProbeStation(eb)
	sink := &logBuf{}
	rspTX.mu.Lock()
	rspTX.maxFrame = 60 // 36 carriers: 65 whole, 63 without the map, 57 without either
	rspTX.snd = shapedSoundingAt(22, 57, func(i int) (float64, float64) {
		if i < 10 {
			return -2, 9 - float64(i)*0.5 // hot and unusable at once
		}
		return 22, 0
	})
	rspTX.mu.Unlock()
	_ = newProbeStationLogged(t, "SM0ABC", rspTX, true,
		slog.New(slog.NewTextHandler(sink, nil)))

	injectPing(t, stranger, "SM0XYZ", "SM0ABC")
	waitFor(t, func() bool { return countType(t, rspTX, wire.TypePong) == 1 },
		"the answer, trimmed to the scalars and the array")

	for _, f := range rspTX.frames(t) {
		if f.Type != wire.TypePong {
			continue
		}
		val, ok := f.Extension(wire.ExtCapability)
		if !ok {
			t.Fatal("the answer carried no measurement")
		}
		m, err := probe.DecodePong(val)
		if err != nil {
			t.Fatalf("the trimmed answer does not decode: %v", err)
		}
		if m.PilotLevelDB != nil {
			t.Fatalf("this test needs a limit tight enough to shed the levels; %d octets fitted",
				len(val))
		}
		// And the caller is not given a verdict off a curve it does not have.
		if _, ok := probe.Analyse(m, time.Now(), (&probeStation{}).Profiles()); ok {
			t.Fatal("an answer with no level curve was analysed anyway")
		}
	}
	waitFor(t, func() bool { return strings.Contains(sink.String(), "verdict=GROUPDELAY") },
		"the answering station to log the verdict it computed")
}
