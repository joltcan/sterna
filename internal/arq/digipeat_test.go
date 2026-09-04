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
}

type airPort struct {
	air   *airwaves
	inbox chan []byte
}

func (a *airwaves) join(name string) *airPort {
	p := &airPort{air: a, inbox: make(chan []byte, 256)}
	a.mu.Lock()
	a.ports = append(a.ports, p)
	a.mu.Unlock()
	return p
}

func (p *airPort) Send(_ context.Context, frame []byte) error {
	p.air.mu.Lock()
	ports := append([]*airPort(nil), p.air.ports...)
	p.air.mu.Unlock()
	for _, q := range ports {
		if q == p {
			continue // a station does not hear itself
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
	var m relayMemo
	now := time.Now()
	k := relayKey{session: 7, typ: wire.TypeData, seq: 3, src: "A", dst: "B", next: 0}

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
