package arq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// batchPort is an airPort that keys once per transmission. A batch goes on
// the air as one keyup, which it records, and for as long as it is going out
// every station in range reads the channel busy. SendBatchAfterWait builds
// its frames only once the channel is clear — carrier sense, as far as a
// channel with no audio has one — so a relay's batch can be assembled after
// the transmission it is repeating has ended, as it is on a radio.
type batchPort struct {
	*airPort
	rec *keyupRecorder
	t   *testing.T
}

func newBatchPort(t *testing.T, air *airwaves, name string) *batchPort {
	return &batchPort{airPort: air.join(name), rec: &keyupRecorder{}, t: t}
}

func (b *batchPort) Send(ctx context.Context, frame []byte) error {
	return b.SendBatch(ctx, [][]byte{frame})
}

func (b *batchPort) SendBatch(ctx context.Context, frames [][]byte) error {
	if err := b.waitClear(ctx); err != nil {
		return err
	}
	return b.keyup(ctx, frames)
}

func (b *batchPort) SendBatchAfterWait(ctx context.Context, build func(time.Duration) ([][]byte, error)) error {
	if err := b.waitClear(ctx); err != nil {
		return err
	}
	frames, err := build(0)
	if err != nil || len(frames) == 0 {
		return err
	}
	return b.keyup(ctx, frames)
}

func (b *batchPort) keyup(ctx context.Context, frames [][]byte) error {
	b.rec.record(b.t, frames)
	b.air.setKeyed(b.name, true)
	defer b.air.setKeyed(b.name, false)
	for _, f := range frames {
		if err := b.airPort.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func (b *batchPort) Busy() bool { return b.air.hearsKeyed(b.name) }

func (b *batchPort) waitClear(ctx context.Context) error {
	for b.Busy() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	return nil
}

func (a *airwaves) setKeyed(name string, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.keyed == nil {
		a.keyed = map[string]bool{}
	}
	a.keyed[name] = on
}

// hearsKeyed reports whether any station name can hear is transmitting.
func (a *airwaves) hearsKeyed(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for other, on := range a.keyed {
		if on && other != name && (a.reach == nil || a.reach[other+">"+name]) {
			return true
		}
	}
	return false
}

// firstKeyupWith returns the first transmission that carried a frame of typ.
func firstKeyupWith(keyups [][]wire.Type, typ wire.Type) []wire.Type {
	for _, k := range keyups {
		for _, t := range k {
			if t == typ {
				return k
			}
		}
	}
	return nil
}

// A routed handshake crosses the relay without a carrier drop inside any
// transmission: each endpoint puts its ID and its CONNECT or CONNACK in one
// keyup, and the relay repeats each of those as one keyup of its own, its
// own identification at the front.
//
// Frame by frame, the relay keyed [ID] [ID] [CONNECT] and [ID] [CONNACK] for
// what the endpoints had sent whole, which put a carrier drop 0.5-0.6 s ahead
// of the relayed CONNACK — inside the 0.86-0.93 s a bench radio stays deaf
// after an incoming carrier drops (2026-09-25). So the endpoints kept a routed
// session's ID in a keyup of its own, and that cost a drop at every hop.
func TestARoutedHandshakeCrossesTheRelayAsWholeTransmissions(t *testing.T) {
	air := &airwaves{}
	a, d, b := newBatchPort(t, air, "SM0ABC"), newBatchPort(t, air, "SM2DIGI"), newBatchPort(t, air, "SM1XYZ")
	// Out of each other's range, so the only way across is the relay.
	air.link("SM0ABC", "SM2DIGI")
	air.link("SM2DIGI", "SM1XYZ")

	caller := newDigiStation(t, "SM0ABC", a, false, false)
	_ = newDigiStation(t, "SM2DIGI", d, false, true)
	_ = newDigiStation(t, "SM1XYZ", b, true, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err != nil {
		t.Fatalf("routed connect: %v", err)
	}
	id, connect, connack := wire.TypeID, wire.TypeConnect, wire.TypeConnAck
	want := func(who string, keyups [][]wire.Type, typ wire.Type, whole []wire.Type) {
		t.Helper()
		if got := firstKeyupWith(keyups, typ); fmt.Sprint(got) != fmt.Sprint(whole) {
			t.Errorf("%s sent its first %s as %v in %v; want the keyup %v", who, typ, got, keyups, whole)
		}
	}
	want("the caller", a.rec.transmissions(), connect, []wire.Type{id, connect})
	want("the relay", d.rec.transmissions(), connect, []wire.Type{id, id, connect})
	want("the answerer", b.rec.transmissions(), connack, []wire.Type{id, connack})
	// The relay has identified by now, so the answer's repeat carries only
	// what the answerer sent.
	want("the relay", d.rec.transmissions(), connack, []wire.Type{id, connack})
}

// waitKeyupEndpoint builds its batch the way the radio does, after carrier
// sense, which on this channel is never held.
type waitKeyupEndpoint struct{ *keyupEndpoint }

func (w *waitKeyupEndpoint) SendBatchAfterWait(ctx context.Context, build func(time.Duration) ([][]byte, error)) error {
	frames, err := build(0)
	if err != nil || len(frames) == 0 {
		return err
	}
	return w.SendBatch(ctx, frames)
}

// budgetWaitEndpoint is waitKeyupEndpoint under a transmit-time limit with
// room for two frames.
type budgetWaitEndpoint struct{ *waitKeyupEndpoint }

func (b *budgetWaitEndpoint) MaxBatch(sizes []int) int { return min(2, len(sizes)) }

// A relay repeats everything it has decoded by the time it can transmit in
// one transmission, its own identification first; what is not its to carry
// is left for the ordinary receive path, in order and not lost. Where one
// transmission cannot hold the ID and the repeats, the ID goes ahead alone
// and the repeats stay together, and a relay that cannot batch at all keys
// as it always did.
func TestARelayRepeatsWhatItHeardInOneTransmission(t *testing.T) {
	type keyups = [][]wire.Type
	id, connect := wire.TypeID, wire.TypeConnect
	for _, c := range []struct {
		name string
		wrap func(*testing.T, *endpoint) (Transceiver, *keyupRecorder)
		want keyups
	}{
		{"assembled after carrier sense", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			k := newKeyupEndpoint(t, e)
			return &waitKeyupEndpoint{k}, k.keyupRecorder
		}, keyups{{id, id, connect}}},
		// Built before carrier sense, so on the air this groups only what was
		// decoded before the relay began to wait; here all of it was.
		{"batching, built before carrier sense", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			k := newKeyupEndpoint(t, e)
			return k, k.keyupRecorder
		}, keyups{{id, id, connect}}},
		// The ID alone, then the caller's transmission whole: the carrier drop
		// falls ahead of the repeats rather than just before the CONNECT.
		{"a transmit limit with room for two", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			k := newKeyupEndpoint(t, e)
			return &budgetWaitEndpoint{&waitKeyupEndpoint{k}}, k.keyupRecorder
		}, keyups{{id}, {id, connect}}},
		{"cannot batch", func(t *testing.T, e *endpoint) (Transceiver, *keyupRecorder) {
			p := &plainEndpoint{keyupRecorder: &keyupRecorder{endpoint: e}, t: t}
			return p, p.keyupRecorder
		}, keyups{{id}, {id}, {connect}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, eb, _ := newPair()
			tx, rec := c.wrap(t, eb)
			// One transmission from the caller, already decoded when the
			// relay gets to it: its ID and CONNECT, each naming the relay as
			// the next hop, with a stranger's CQ that is not the relay's to
			// carry decoded between them.
			route := wire.Path{Hops: []string{"SM2DIGI"}, Origin: "SM0ABC"}
			for _, f := range []*wire.Frame{
				{Type: wire.TypeID, Src: "SM0ABC", Payload: []byte("SM0ABC")},
				{Type: wire.TypeCQ, Src: "SM5CQ", Dst: "CQ", Payload: []byte("WIDE")},
				{Type: wire.TypeConnect, Src: "SM0ABC", Dst: "SM1XYZ", Session: 0x7c},
			} {
				if f.Type != wire.TypeCQ {
					if err := wire.SetPath(f, route); err != nil {
						t.Fatal(err)
					}
				}
				raw, err := f.Encode()
				if err != nil {
					t.Fatal(err)
				}
				eb.inbox <- raw
			}
			relay := newDigiStation(t, "SM2DIGI", tx, false, true)

			if ev := relay.await(t, EventCQ, 3*time.Second); ev.Peer != "SM5CQ" {
				t.Errorf("the CQ decoded amid the repeats was reported from %q, want SM5CQ", ev.Peer)
			}
			deadline := time.Now().Add(3 * time.Second)
			for len(rec.transmissions()) < len(c.want) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := rec.transmissions(); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("the relay keyed %v, want %v", got, c.want)
			}
		})
	}
}

// batchProbeStation is a probeStation that can put several frames in one
// transmission, and records each transmission as one keyup.
type batchProbeStation struct {
	*probeStation
	rec *keyupRecorder
	t   *testing.T
}

func (b *batchProbeStation) SendBatch(ctx context.Context, frames [][]byte) error {
	b.rec.record(b.t, frames)
	for _, f := range frames {
		if err := b.probeStation.Send(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

func (b *batchProbeStation) Send(ctx context.Context, frame []byte) error {
	return b.SendBatch(ctx, [][]byte{frame})
}

func (b *batchProbeStation) SendBatchAfterWait(ctx context.Context, build func(time.Duration) ([][]byte, error)) error {
	b.probeStation.mu.Lock()
	wait := b.probeStation.wait
	b.probeStation.mu.Unlock()
	frames, err := build(wait)
	if err != nil || len(frames) == 0 {
		return err
	}
	return b.SendBatch(ctx, frames)
}

// A probe whose identification has lapsed carries it in the PING's keyup,
// ahead of it and at the probe rung, and the answer carries the responder's
// in the PONG's. Sent as keyups of their own, each ID put a carrier drop
// just ahead of the frame the far station was waiting for — the drop a slow
// radio mutes on — and the responder's ID also landed in the turnaround its
// PONG reports.
func TestAProbeAndItsAnswerIdentifyInTheirOwnKeyup(t *testing.T) {
	ea, eb, _ := newPair()
	callerTX := &batchProbeStation{probeStation: newProbeStation(ea), rec: &keyupRecorder{}, t: t}
	rsp := &batchProbeStation{probeStation: newProbeStation(eb), rec: &keyupRecorder{}, t: t}
	caller := newStation(t, "SM0ABC", callerTX, false)
	_ = newProbeStation2(t, "W1AW", rsp, true)

	if _, err := caller.sess.Probe("W1AW"); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	id := wire.TypeID
	if got := callerTX.rec.transmissions(); len(got) == 0 ||
		fmt.Sprint(got[0]) != fmt.Sprint([]wire.Type{id, wire.TypePing}) {
		t.Errorf("the probe went out as %v; want its first keyup to be the ID then the PING", got)
	}
	if got := rsp.rec.transmissions(); len(got) == 0 ||
		fmt.Sprint(got[0]) != fmt.Sprint([]wire.Type{id, wire.TypePong}) {
		t.Errorf("the answer went out as %v; want one keyup of the ID then the PONG", got)
	}
	callerTX.probeStation.mu.Lock()
	modes := append([]string(nil), callerTX.probeStation.modes...)
	callerTX.probeStation.mu.Unlock()
	if len(modes) < 2 || modes[0] != ladder[0] || modes[1] != ladder[0] {
		t.Errorf("the probe's ID and PING went out at %v; both belong at the probe rung %s", modes, ladder[0])
	}
}

// slowBudgetEndpoint builds after carrier sense under a transmit-time limit
// with room for one frame, and carrier sense takes per every time — as on a
// radio, where the identification is marked sent when a keyup ends and the
// next one is built only after the channel has been sensed again.
type slowBudgetEndpoint struct {
	*keyupEndpoint
	per time.Duration
}

func (s *slowBudgetEndpoint) MaxBatch(sizes []int) int { return 1 }

func (s *slowBudgetEndpoint) SendBatchAfterWait(ctx context.Context, build func(time.Duration) ([][]byte, error)) error {
	time.Sleep(s.per)
	frames, err := build(s.per)
	if err != nil || len(frames) == 0 {
		return err
	}
	return s.SendBatch(ctx, frames)
}

// A relay split across keyups that outlasts the identification interval
// identifies before it is done, and an interval shorter than one keyup cannot
// keep it identifying forever. Deciding the ID once per relay, the first
// version carried four repeats past a lapsed interval with no ID at all.
func TestASplitRelayStillIdentifiesAndStillEnds(t *testing.T) {
	for _, c := range []struct {
		name  string
		every time.Duration
	}{
		{"the interval runs out mid-split", 100 * time.Millisecond},
		{"an interval shorter than a keyup", time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, eb, _ := newPair()
			tx := &slowBudgetEndpoint{newKeyupEndpoint(t, eb), 60 * time.Millisecond}
			cfg := DefaultConfig()
			cfg.MyCall = "SM2DIGI"
			cfg.Digipeat = true
			cfg.IDInterval = c.every
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			s.lastIDAt = time.Now() // just identified: the first keyups owe nothing
			s.mu.Unlock()

			data := func(seq uint16) *wire.Frame {
				f := &wire.Frame{Type: wire.TypeData, Session: 7, Seq: seq}
				if err := wire.SetPath(f, wire.Path{Hops: []string{"SM2DIGI"}, Origin: "SM0ABC"}); err != nil {
					t.Fatal(err)
				}
				return f
			}
			for seq := uint16(2); seq <= 4; seq++ {
				raw, err := data(seq).Encode()
				if err != nil {
					t.Fatal(err)
				}
				eb.inbox <- raw
			}
			done := make(chan bool, 1)
			go func() { done <- s.relay(context.Background(), data(1)) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("the relay was still transmitting after 5 s: %v", tx.transmissions())
			}

			got := tx.transmissions()
			var repeats int
			identifiedBeforeLast := false
			for i, k := range got {
				switch {
				case keyupString(k) == keyupString([]wire.Type{wire.TypeID}):
					if i > 0 && keyupString(got[i-1]) == keyupString(k) {
						t.Errorf("two identification keyups running in %v", got)
					}
					if repeats < 4 {
						identifiedBeforeLast = true
					}
				case keyupString(k) == keyupString([]wire.Type{wire.TypeData}):
					repeats++
				default:
					t.Errorf("keyup %v does not fit a limit of one frame", k)
				}
			}
			if repeats != 4 {
				t.Errorf("repeated %d of 4 frames: %v", repeats, got)
			}
			if !identifiedBeforeLast {
				t.Errorf("the split ran past its identification interval and never identified: %v", got)
			}
		})
	}
}
