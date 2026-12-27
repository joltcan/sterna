package arq

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// What a frame may weigh is decided by the waveform, in encoded octets, and
// every test here measures the encoded frame against that and nothing else.
// The test these replace compared chunkLimit with routedPathOverhead — the
// helper against itself — and so agreed with it while a routed frame at full
// chunk size was 2 octets more than the modem carries: a path is the only
// extension a DATA frame has, so it brings the extension block's own 2-octet
// size field with it, and the helper counted the TLV alone.

// emptyDataLen is what a direct DATA frame costs before any host bytes, the
// figure cmd/sterna subtracts from the modem's capacity to get MaxPayload.
func emptyDataLen(t *testing.T) int {
	t.Helper()
	raw, err := (&wire.Frame{Type: wire.TypeData, Version: wire.Version}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

// capPort is a transceiver with a waveform's hard frame limit: a frame over it
// is refused, as internal/radio refuses it, and the longest DATA frame offered
// is remembered either way.
type capPort struct {
	Transceiver
	capacity int

	mu      sync.Mutex
	longest int
}

func (p *capPort) Send(ctx context.Context, frame []byte) error {
	if f, err := wire.Decode(frame); err == nil && f.Type == wire.TypeData {
		p.mu.Lock()
		p.longest = max(p.longest, len(frame))
		p.mu.Unlock()
	}
	if len(frame) > p.capacity {
		return fmt.Errorf("payload too large: %d octets, the waveform carries %d", len(frame), p.capacity)
	}
	return p.Transceiver.Send(ctx, frame)
}

func (p *capPort) longestData() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.longest
}

// hintedCapPort is capPort for a modem that has stepped down its ladder: it
// prefers frames shorter than the longest it still accepts.
type hintedCapPort struct {
	*capPort
	preferred int
}

func (p *hintedCapPort) PayloadHint() (preferred, maximum int) { return p.preferred, p.capacity }

// routes are the paths a session can be on: direct, one relay, two relays.
var chunkRoutes = []struct {
	name string
	hops []string
}{
	{"direct", nil},
	{"one relay", []string{"SM2DIGI"}},
	{"two relays", []string{"SM2DIGI", "SM3RLY"}},
}

// A chunk cut to chunkLimit, encoded as the session encodes it, is exactly the
// frame the modem asked for: not one octet over (the send fails mid-session)
// and not one under (airtime paid for and left empty). Both of a group's flag
// settings are encoded, the frames in front and the one carrying the poll.
func TestAFullChunkFillsTheFrameExactly(t *testing.T) {
	const capacity = 160
	for _, route := range chunkRoutes {
		for _, preferred := range []int{0, capacity, 96} { // 0: the modem states no preference
			t.Run(fmt.Sprintf("%s/preferred %d", route.name, preferred), func(t *testing.T) {
				ea, _, _ := newPair()
				var tx Transceiver = ea
				want := capacity
				if preferred > 0 {
					tx = &hintedCapPort{capPort: &capPort{Transceiver: ea, capacity: capacity}, preferred: preferred}
					want = preferred
				}
				cfg := DefaultConfig()
				cfg.MyCall = "SM0ABC"
				cfg.MaxPayload = capacity - emptyDataLen(t)
				s, err := New(cfg, tx)
				if err != nil {
					t.Fatal(err)
				}
				s.mu.Lock()
				s.path = wire.Path{Hops: route.hops}
				s.mu.Unlock()

				chunk := bytes.Repeat([]byte{'x'}, s.chunkLimit())
				for _, flags := range []uint8{wire.FlagHasData, wire.FlagPoll} {
					raw, err := s.encodeSession(&wire.Frame{Type: wire.TypeData, Seq: 1, Flags: flags, Payload: chunk})
					if err != nil {
						t.Fatal(err)
					}
					if len(raw) != want {
						t.Errorf("a %d-octet chunk (chunkLimit) encodes to a %d-octet frame, flags 0x%02x; "+
							"the modem takes %d (%+d)", len(chunk), len(raw), flags, want, len(raw)-want)
					}
				}
			})
		}
	}
}

// The same through a whole session: Send cuts the data, the relays repeat it,
// and every transceiver on the route refuses a frame over the waveform's
// limit. Several chunks' worth has to arrive intact, and the longest DATA frame
// any station put on the air has to be the limit itself.
func TestFullChunksCrossEveryRouteInsideTheFrameLimit(t *testing.T) {
	const capacity = 160
	for _, route := range chunkRoutes {
		for _, preferred := range []int{0, 96} {
			t.Run(fmt.Sprintf("%s/preferred %d", route.name, preferred), func(t *testing.T) {
				air := &airwaves{}
				calls := append(append([]string{"SM0ABC"}, route.hops...), "SM1XYZ")
				// Each station hears only its neighbours on the route, so the
				// data arrives through the relays or not at all.
				for i := 0; i+1 < len(calls); i++ {
					air.link(calls[i], calls[i+1])
				}
				want := capacity
				var ports []*capPort
				var stations []*station
				for i, call := range calls {
					port := &capPort{Transceiver: air.join(call), capacity: capacity}
					ports = append(ports, port)
					var tx Transceiver = port
					if preferred > 0 {
						tx = &hintedCapPort{capPort: port, preferred: preferred}
						want = preferred
					}
					cfg := DefaultConfig()
					cfg.MyCall = call
					cfg.AckTimeout = 400 * time.Millisecond
					cfg.Retries = 6
					cfg.Digipeat = i > 0 && i < len(calls)-1
					cfg.MaxPayload = capacity - emptyDataLen(t)
					sess, err := New(cfg, tx)
					if err != nil {
						t.Fatal(err)
					}
					sess.SetListen(i == len(calls)-1)
					stations = append(stations, runStation(t, sess))
				}
				caller, answerer := stations[0], stations[len(stations)-1]

				if err := caller.sess.Connect("SM1XYZ", route.hops...); err != nil {
					t.Fatalf("connect: %v", err)
				}
				sent := bytes.Repeat([]byte("0123456789abcdef"), 40) // several full chunks and a short one
				done := make(chan error, 1)
				go func() { done <- caller.sess.Send(sent) }()

				var got []byte
				deadline := time.After(30 * time.Second)
				for len(got) < len(sent) {
					select {
					case ev := <-answerer.events:
						if ev.Kind == EventData {
							got = append(got, ev.Data...)
						}
					case err := <-done:
						if err != nil {
							t.Fatalf("Send failed with %d of %d octets delivered, the longest DATA frame offered "+
								"being %d octets against a limit of %d: %v",
								len(got), len(sent), ports[0].longestData(), want, err)
						}
						done = nil
					case <-deadline:
						t.Fatalf("%d of %d octets arrived", len(got), len(sent))
					}
				}
				if !bytes.Equal(got, sent) {
					t.Fatal("the data arrived changed")
				}
				for i, port := range ports[:len(ports)-1] {
					if n := port.longestData(); n != want {
						t.Errorf("%s: the longest DATA frame on the air was %d octets, want the limit %d (%+d)",
							calls[i], n, want, n-want)
					}
				}
			})
		}
	}
}

// If the path's cost cannot be measured, what is reserved is still the cost.
// The branch is not expected to run: the path here is one the encoder refuses
// (a space in a hop), and Connect would have refused it first. But it used to
// answer 0, the one figure that lets a frame through over the modem's
// capacity, so the answer it gives instead is held to the measured one for
// the same path spelled validly.
func TestAnUnmeasurablePathStillReservesItsCost(t *testing.T) {
	ea, _, _ := newPair()
	cfg := DefaultConfig()
	cfg.MyCall = "SM0ABC"
	cfg.MaxPayload = 160 - emptyDataLen(t)
	s, err := New(cfg, ea)
	if err != nil {
		t.Fatal(err)
	}
	overhead := func(hops ...string) int {
		s.mu.Lock()
		s.path = wire.Path{Hops: hops}
		s.mu.Unlock()
		return s.routedPathOverhead()
	}
	// The two spellings are the same length, so the comparison below means
	// something only if the second really is refused and takes the other
	// branch.
	bad := wire.Path{Origin: cfg.MyCall, Hops: []string{"SM2 IGI", "SM3RLY"}}
	if err := wire.SetPath(&wire.Frame{Type: wire.TypeData}, bad); err == nil {
		t.Fatal("the encoder accepts a hop with a space in it; this test no longer reaches the fallback")
	}
	measured := overhead("SM2DIGI", "SM3RLY")
	summed := overhead("SM2 IGI", "SM3RLY")
	if measured == 0 || summed != measured {
		t.Errorf("an unencodable path reserves %d octets; the same path spelled validly costs %d", summed, measured)
	}
}
