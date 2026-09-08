package arq

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// A shared channel: every station hears every transmission, which is what a
// radio channel is and what newPair's point-to-point model cannot express.
// A digipeater only makes sense here — it exists to be overheard.
type airwaves struct {
	mu    sync.Mutex
	ports []*airPort
	// reach, when non-nil, is the set of ordered "FROM>TO" call pairs that can
	// hear each other. nil means every station hears every other, which is the
	// simple shared channel most tests want. A routed test needs the opposite:
	// a topology where the endpoints are out of each other's range and only
	// the relay bridges them, or the relay is never actually exercised.
	reach map[string]bool
}

type airPort struct {
	air   *airwaves
	name  string
	inbox chan []byte
}

func (a *airwaves) join(name string) *airPort {
	p := &airPort{air: a, name: name, inbox: make(chan []byte, 256)}
	a.mu.Lock()
	a.ports = append(a.ports, p)
	a.mu.Unlock()
	return p
}

// link makes a and b able to hear each other. With any link declared, hearing
// is confined to declared pairs; with none, every station hears every other.
func (a *airwaves) link(x, y string) {
	a.mu.Lock()
	if a.reach == nil {
		a.reach = map[string]bool{}
	}
	a.reach[x+">"+y] = true
	a.reach[y+">"+x] = true
	a.mu.Unlock()
}

func (p *airPort) Send(_ context.Context, frame []byte) error {
	p.air.mu.Lock()
	ports := append([]*airPort(nil), p.air.ports...)
	reach := p.air.reach
	p.air.mu.Unlock()
	for _, q := range ports {
		if q == p {
			continue // a station does not hear itself
		}
		if reach != nil && !reach[p.name+">"+q.name] {
			continue // out of range
		}
		cp := append([]byte(nil), frame...)
		select {
		case q.inbox <- cp:
		default:
		}
	}
	return nil
}

func (p *airPort) Frames() <-chan []byte { return p.inbox }
func (p *airPort) Busy() bool            { return false }

func newDigiStation(t *testing.T, call string, tx Transceiver, listen, digi bool) *station {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.AckTimeout = 400 * time.Millisecond
	cfg.Retries = 6
	cfg.Digipeat = digi
	sess, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetListen(listen)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = sess.Run(ctx) }()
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

// The whole feature, end to end: a call that only completes because a third
// station carried it.
//
// A and B are both on the channel and both hear each other here — the point
// is not that the relay is necessary for them to be audible, it is that a
// call addressed VIA D must travel through D and be answered through D. If
// the route were flattened, or if B answered a frame that had not been
// relayed, this would pass for the wrong reason; the in-transit test in
// path_test.go is what rules that out.
func TestACallCompletesThroughADigipeater(t *testing.T) {
	air := &airwaves{}
	aPort, dPort, bPort := air.join("A"), air.join("D"), air.join("B")

	caller := newDigiStation(t, "SM0ABC", aPort, false, false)
	_ = newDigiStation(t, "SM2DIGI", dPort, false, true) // relays, answers nothing
	_ = newDigiStation(t, "SM1XYZ", bPort, true, false)  // listening

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err != nil {
		t.Fatalf("a routed call failed: %v", err)
	}
	if got := caller.sess.State(); got != StateConnected {
		t.Fatalf("state after a routed connect is %v", got)
	}
	if got := caller.sess.Peer(); !wire.SameCall(got, "SM1XYZ") {
		t.Fatalf("connected to %q, want SM1XYZ", got)
	}
}

// The handshake completing is not the feature; moving data is. A routed
// session used to connect and then carry nothing, because DATA and ACK went
// out with no path and the relay — which decides what to repeat from the path
// alone — never saw them. This drives a real payload A->D->B and its
// acknowledgements B->D->A.
func TestRoutedDataFlowsBothWaysThroughADigipeater(t *testing.T) {
	air := &airwaves{}
	aPort, dPort, bPort := air.join("SM0ABC"), air.join("SM2DIGI"), air.join("SM1XYZ")
	// The endpoints are out of each other's range; only the relay bridges
	// them. Without this the shared channel would let B hear A directly and
	// the transfer would pass whether or not the relay carried it.
	air.link("SM0ABC", "SM2DIGI")
	air.link("SM2DIGI", "SM1XYZ")

	caller := newDigiStation(t, "SM0ABC", aPort, false, false)
	_ = newDigiStation(t, "SM2DIGI", dPort, false, true)
	answerer := newDigiStation(t, "SM1XYZ", bPort, true, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err != nil {
		t.Fatalf("routed connect: %v", err)
	}
	payload := []byte("data that has to cross a relay to arrive")
	done := make(chan error, 1)
	go func() { done <- caller.sess.Send(payload) }()

	ev := answerer.await(t, EventData, 15*time.Second)
	if string(ev.Data) != string(payload) {
		t.Fatalf("the far end received %q, want %q", ev.Data, payload)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Send over a routed session failed even though the data arrived: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Send did not return although the payload was delivered: the acknowledgement " +
			"did not travel back through the relay")
	}
}

// The origin must never accept its own frame come back off the relay. A and D
// are in range by construction (A reaches B only through D), so A hears D
// repeat A's own DATA onward. That frame carries A's session id and, for a
// one-hop route, is otherwise wire-indistinguishable from B's data to A: the
// only thing that tells them apart is the path's origin. If A delivered it, A
// would hand its own outbound payload to its own host as though received.
func TestAnOriginDoesNotAcceptItsOwnRelayedData(t *testing.T) {
	air := &airwaves{}
	aPort, dPort, bPort := air.join("SM0ABC"), air.join("SM2DIGI"), air.join("SM1XYZ")
	// A is in range of the relay (it must be, to reach B through it), so A
	// hears the relay repeat A's own DATA onward. That is the frame it must
	// not accept as the peer's.
	air.link("SM0ABC", "SM2DIGI")
	air.link("SM2DIGI", "SM1XYZ")

	caller := newDigiStation(t, "SM0ABC", aPort, false, false)
	_ = newDigiStation(t, "SM2DIGI", dPort, false, true)
	answerer := newDigiStation(t, "SM1XYZ", bPort, true, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err != nil {
		t.Fatalf("routed connect: %v", err)
	}
	// Watch the caller's own event stream: it must never see EventData while
	// sending, because the only DATA on the channel with its session id is its
	// own, relayed.
	got := make(chan []byte, 4)
	go func() {
		for ev := range caller.sess.Events() {
			if ev.Kind == EventData {
				got <- ev.Data
			}
		}
	}()
	payload := []byte("this belongs to the far end, not back to me")
	if err := caller.sess.Send(payload); err != nil {
		t.Fatalf("routed send: %v", err)
	}
	_ = answerer.await(t, EventData, 15*time.Second) // it really did arrive at B
	select {
	case self := <-got:
		t.Fatalf("the origin delivered its own relayed payload to its own host: %q", self)
	case <-time.After(500 * time.Millisecond):
		// Correct: nothing of ours came back to us as received data.
	}
}

// A station that is not asked to relay must not, however plainly it can hear
// the traffic. Repeating uninvited puts this operator's transmitter on the
// air for somebody else's contact.
func TestAStationDoesNotRelayUnlessAsked(t *testing.T) {
	air := &airwaves{}
	aPort, dPort, bPort := air.join("A"), air.join("D"), air.join("B")

	caller := newDigiStation(t, "SM0ABC", aPort, false, false)
	_ = newDigiStation(t, "SM2DIGI", dPort, false, false) // digipeating OFF
	_ = newDigiStation(t, "SM1XYZ", bPort, true, false)

	if err := caller.sess.Connect("SM1XYZ", "SM2DIGI"); err == nil {
		t.Fatal("the call completed with digipeating disabled everywhere; " +
			"something answered a frame that was never relayed")
	}
}

// The frame a relay hears twice goes on the air once. A sender retrying a
// frame it believes lost is the common duplicate, and repeating it doubles
// what a struggling exchange costs the channel.
func TestARelayRepeatsAFrameOnlyOnce(t *testing.T) {
	// A CONNECT, deliberately: the memo now suppresses only callsign-carrying
	// frames (see relay). A routed session's DATA/ACK are NOT deduped — a
	// retransmit of them is byte-identical and must be carried again, which
	// TestRoutedDataSurvivesADroppedSecondHop owns.
	var m relayMemo
	now := time.Now()
	k := relayKey{session: 7, typ: wire.TypeConnect, seq: 0, src: "A", dst: "B", next: 0}

	if m.seenRecently(k, now) {
		t.Fatal("a frame never heard before was reported as a duplicate")
	}
	if !m.seenRecently(k, now.Add(time.Second)) {
		t.Error("the same frame a second later was not recognised as a duplicate")
	}
	// The same frame further along its route is a different transmission and
	// must be repeated.
	onward := k
	onward.next = 1
	if m.seenRecently(onward, now.Add(time.Second)) {
		t.Error("the same frame at the next hop was suppressed; that is a different " +
			"transmission and dropping it breaks a two-hop route")
	}
	// And after the window it is new again, so a session reusing an identity
	// is not swallowed forever.
	if m.seenRecently(k, now.Add(dupWindow+time.Second)) {
		t.Error("a frame outside the duplicate window was still suppressed")
	}
}

// recordingTx counts what a station transmits, for driving relay() directly.
type recordingTx struct {
	mu   sync.Mutex
	sent [][]byte
}

func (r *recordingTx) Send(_ context.Context, frame []byte) error {
	r.mu.Lock()
	r.sent = append(r.sent, append([]byte(nil), frame...))
	r.mu.Unlock()
	return nil
}
func (r *recordingTx) Frames() <-chan []byte { return make(chan []byte) }
func (r *recordingTx) Busy() bool            { return false }
func (r *recordingTx) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

// countType ignores the relay's own identification frames, which ride along on
// the first repeat when ID is due, and counts only repeats of the given type.
func (r *recordingTx) countType(typ wire.Type) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, raw := range r.sent {
		if f, err := wire.Decode(raw); err == nil && f.Type == typ {
			n++
		}
	}
	return n
}

// The duplicate memo must NOT suppress a routed session frame. A sender's ARQ
// retransmit of DATA is byte-identical to its first send, and the relay is the
// only path to the far end, so swallowing the retransmit for 30 s strands the
// session — the first second-hop loss would end it. A CONNECT, by contrast, is
// still deduped: the relay may assume it carried the first copy.
func TestARelayForwardsSessionRetransmitsButDedupesHandshakes(t *testing.T) {
	newRelay := func() (*Session, *recordingTx) {
		tx := &recordingTx{}
		cfg := DefaultConfig()
		cfg.MyCall = "SM2DIGI"
		cfg.Digipeat = true
		s, err := New(cfg, tx)
		if err != nil {
			t.Fatal(err)
		}
		return s, tx
	}
	routed := func(f *wire.Frame, next int) *wire.Frame {
		if err := wire.SetPath(f, wire.Path{Hops: []string{"SM2DIGI"}, Next: next, Origin: "SM0ABC"}); err != nil {
			t.Fatal(err)
		}
		return f
	}

	t.Run("a DATA retransmit is forwarded again", func(t *testing.T) {
		s, tx := newRelay()
		f := routed(&wire.Frame{Type: wire.TypeData, Session: 7, Seq: 3}, 0)
		if !s.relay(context.Background(), f) {
			t.Fatal("the relay declined a frame that names it as the next hop")
		}
		if !s.relay(context.Background(), routed(&wire.Frame{Type: wire.TypeData, Session: 7, Seq: 3}, 0)) {
			t.Fatal("the relay declined the retransmit")
		}
		if tx.countType(wire.TypeData) != 2 {
			t.Errorf("a byte-identical DATA retransmit was forwarded %d times, want 2: the "+
				"duplicate memo must not strand a routed session's retransmissions", tx.countType(wire.TypeData))
		}
	})

	t.Run("a CONNECT is forwarded only once", func(t *testing.T) {
		s, tx := newRelay()
		mk := func() *wire.Frame {
			return routed(&wire.Frame{Type: wire.TypeConnect, Src: "SM0ABC", Dst: "SM1XYZ", Session: 7}, 0)
		}
		if !s.relay(context.Background(), mk()) || !s.relay(context.Background(), mk()) {
			t.Fatal("the relay declined a CONNECT it should carry")
		}
		if tx.countType(wire.TypeConnect) != 1 {
			t.Errorf("a duplicate CONNECT was forwarded %d times, want 1", tx.countType(wire.TypeConnect))
		}
	})
}
