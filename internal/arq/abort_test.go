package arq

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// sendLog is a transceiver that cannot batch and keeps every frame it sends,
// decoded, in order. A send on a context already done fails with nothing
// sent, as the radio's carrier sense refuses one.
type sendLog struct {
	*endpoint
	mu   sync.Mutex
	sent []*wire.Frame
}

func (l *sendLog) Send(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f, err := wire.Decode(raw); err == nil {
		l.mu.Lock()
		l.sent = append(l.sent, f)
		l.mu.Unlock()
	}
	return l.endpoint.Send(ctx, raw)
}

func (l *sendLog) frames() []*wire.Frame {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*wire.Frame(nil), l.sent...)
}

func frameTypes(fs []*wire.Frame) []wire.Type {
	out := make([]wire.Type, len(fs))
	for i, f := range fs {
		out[i] = f.Type
	}
	return out
}

// runFor starts s's run loop and returns a stop that ends it and waits.
func runFor(t *testing.T, s *Session) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Run had not returned 10 s after being stopped")
		}
	}
	t.Cleanup(stop)
	return stop
}

// drainEvents collects what the session has reported so far.
func drainEvents(s *Session) []Event {
	var out []Event
	for {
		select {
		case e, ok := <-s.events:
			if !ok {
				return out
			}
			out = append(out, e)
		default:
			return out
		}
	}
}

// An abort sends no DISC, but a session whose last transmission named nobody
// is identified first, once, as a session that ends because the link was lost
// is (D30). It used to transmit nothing at all, so a session aborted after a
// data frame ended on the data frame: the host's escape hatch was a way to end
// a communication unidentified.
func TestAnAbortAfterATransmissionIdentifiesOnceAndSendsNoDISC(t *testing.T) {
	ea, eb, _ := newPair()
	k := newKeyupEndpoint(t, ea)
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, k)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	s.markIdentified()
	// Something unidentified on the air since: a DATA frame, through the
	// choke point every transmission passes.
	data, err := s.encodeSession(&wire.Frame{Type: wire.TypeData, Seq: 1, Payload: []byte("last words")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.send(context.Background(), data); err != nil {
		t.Fatal(err)
	}
	sentSince(eb.inbox) // what the peer heard before the abort
	runFor(t, s)

	if err := s.Abort(); err != nil {
		t.Fatal(err)
	}
	got := k.transmissions()
	want := [][]wire.Type{{wire.TypeData}, {wire.TypeID}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("transmitted %v, want %v: the DATA, then one identification and no DISC", got, want)
	}
	if heard := sentSince(eb.inbox); len(heard) != 1 || string(heard[0].Payload) != "W1AW" {
		t.Errorf("the abort's identification carried %v; want W1AW's callsign", heard)
	}
	if st := s.State(); st == StateConnected {
		t.Errorf("after the abort the station is %s", st)
	}
	disconnected := 0
	for _, e := range drainEvents(s) {
		if e.Kind == EventDisconnected {
			disconnected++
		}
	}
	if disconnected != 1 {
		t.Errorf("the abort reported %d disconnections, want 1", disconnected)
	}
}

// An abort with nothing owed transmits nothing: a station that has said
// nothing since it last identified is already identified.
func TestAnAbortWithNothingOwedTransmitsNothing(t *testing.T) {
	ea, _, _ := newPair()
	k := newKeyupEndpoint(t, ea)
	cfg := DefaultConfig()
	cfg.MyCall = "W1AW"
	s, err := New(cfg, k)
	if err != nil {
		t.Fatal(err)
	}
	putIn(s, StateConnected, "N0CALL", 0x11)
	s.markIdentified()
	runFor(t, s)

	if err := s.Abort(); err != nil {
		t.Fatal(err)
	}
	if got := k.transmissions(); len(got) != 0 {
		t.Fatalf("an abort with nothing owed transmitted %v", got)
	}
	if st := s.State(); st == StateConnected {
		t.Errorf("after the abort the station is %s", st)
	}
}
