package arq

import (
	"context"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

func newRelay(t *testing.T, tx Transceiver) *Session {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = "SM2DIGI"
	cfg.Aliases = []string{"SM2DIGI-1"}
	cfg.Digipeat = true
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// through puts f on a one-hop route by the relay, first sent by origin.
func through(t *testing.T, f *wire.Frame, origin string) *wire.Frame {
	t.Helper()
	if err := wire.SetPath(f, wire.Path{Hops: []string{"SM2DIGI"}, Origin: origin}); err != nil {
		t.Fatal(err)
	}
	return f
}

// A relay never repeats a frame it originated (SPEC §10.10.4). DATA, ACK and
// SREJ carry no source callsign, so for them the route's origin is the only
// thing that says so, and only the source was looked at.
func TestARelayDoesNotRepeatAFrameItOriginated(t *testing.T) {
	for _, origin := range []string{"SM2DIGI", "sm2digi", "SM2DIGI-1"} {
		for _, typ := range []wire.Type{wire.TypeData, wire.TypeAck, wire.TypeSREJ, wire.TypeID} {
			tx := &recordingTx{}
			s := newRelay(t, tx)
			f := &wire.Frame{Type: typ, Session: 9, Seq: 1, Payload: []byte("x")}
			if typ == wire.TypeID {
				f.Src = "SM0ABC" // so that only the origin says whose it is
			}
			if !s.relay(context.Background(), through(t, f, origin)) {
				t.Errorf("a %s from %s was handed on to the ordinary receive path", typ, origin)
			}
			if got := len(tx.sent); got != 0 {
				t.Errorf("a %s the relay itself originated as %s drew %d transmissions; want none", typ, origin, got)
			}
		}
	}
}

// A relay repeats what calls and sessions are made of and nothing else.
//
// The identification is among them, and has to be: a routed session that is
// idle lives on the identification each end sends citing it, and a peer that
// hears none for three intervals drops the session.
func TestARelayRepeatsOnlyWhatACallOrASessionIsMadeOf(t *testing.T) {
	for typ, want := range map[wire.Type]bool{
		wire.TypeID: true, wire.TypeConnect: true, wire.TypeConnAck: true,
		wire.TypeData: true, wire.TypeAck: true, wire.TypeNak: true, wire.TypeSREJ: true, wire.TypeMode: true,
		wire.TypeDisc: true, wire.TypeDiscAck: true,
		wire.TypeBeacon: false, wire.TypeCQ: false, wire.TypePing: false, wire.TypePong: false,
	} {
		tx := &recordingTx{}
		s := newRelay(t, tx)
		s.markIdentified() // so that whatever goes out is a repeat
		f := &wire.Frame{Type: typ, Session: 9, Payload: []byte("x")}
		if typ.CarriesCallsigns() {
			f.Src, f.Dst = "SM0ABC", "SM1XYZ"
		}
		if !s.relay(context.Background(), through(t, f, "SM0ABC")) {
			t.Errorf("a %s naming the relay was handed on to the ordinary receive path", typ)
		}
		if got := tx.countType(typ) == 1; got != want || len(tx.sent) > 1 {
			t.Errorf("%s: repeated %v in %d transmissions; want repeated %v", typ, got, len(tx.sent), want)
		}
	}
}

// How long other stations can keep a relay keyed is bounded, whatever they
// send it and however long they go on.
func TestARelaysAirtimeForOthersIsBounded(t *testing.T) {
	radio := newDGRadio()
	// anyradio at QAM16-3/4 as KeyedTime has it: 0.71 s for a short frame
	// and about 1.2 s for a full one alone.
	tx := dgTimed{radio, 640 * time.Millisecond, 1250 * time.Microsecond}
	s := newRelay(t, tx)
	clock := &fakeClock{t: time.Now()}
	s.relayAir.now = clock.now

	f := through(t, &wire.Frame{Type: wire.TypeData, Session: 9, Seq: 1, Payload: make([]byte, 400)}, "SM0ABC")
	raw, err := f.Encode() // the repeat is as long: only the route's position moves
	if err != nil {
		t.Fatal(err)
	}
	each := tx.KeyedTime([]int{len(raw)})
	frames := uint64(0)
	var keyed, firstHour time.Duration
	for elapsed := time.Duration(0); elapsed < 24*time.Hour; {
		s.markIdentified()
		if !s.relay(context.Background(), f) {
			t.Fatal("not taken as a frame to relay")
		}
		step := 2 * time.Second // the frame arriving
		if n := radio.Keyups(); n > frames {
			frames = n
			keyed += each
			step += each
		}
		clock.advance(step)
		if elapsed += step; elapsed <= time.Hour {
			firstHour = keyed
		}
	}
	t.Logf("a frame to repeat every time the relay was free, for a day: %d repeated, keyed %s, %s of it in the first hour",
		frames, keyed.Round(time.Second), firstHour.Round(time.Second))
	most := func(d time.Duration) time.Duration { return relayAirCapacity + d/relayAirRefill + 2*time.Second }
	if keyed > most(24*time.Hour) || firstHour > most(time.Hour) {
		t.Errorf("keyed %s in a day and %s in the first hour; the bound is %s and %s",
			keyed, firstHour, most(24*time.Hour), most(time.Hour))
	}
	if keyed < 24*time.Hour/relayAirRefill {
		t.Errorf("keyed only %s in a day: a relay that has been held back must go on carrying its share", keyed)
	}

	// And a quiet spell gives back what an honest transfer needs.
	clock.advance(relayAirRefill * (relayAirCapacity + time.Minute))
	if s.relayAir.open(); s.relayAir.left != relayAirCapacity {
		t.Errorf("after a quiet spell %s is available, want all of %s", s.relayAir.left, relayAirCapacity)
	}
}

// A relay that is itself in a session identifies ahead of what it repeats
// citing no session, and still owes its peer the identification that does.
// Anybody can draw the one by naming the relay in a frame.
func TestARelaysIdentificationDoesNotTellItsSession(t *testing.T) {
	const sess = 0x5EC2E7
	tx := newDGRadio()
	s := newRelay(t, tx)
	putIn(s, StateConnected, "N0CALL", sess, "SM5RLY")
	ctx := context.Background()
	s.relay(ctx, through(t, &wire.Frame{Type: wire.TypeID, Src: "K9EVIL", Payload: []byte("K9EVIL")}, "K9EVIL"))
	if got := shape(tx.sent()); got != "ID,ID" {
		t.Fatalf("transmitted %q, want the relay's identification and the repeat", got)
	}
	own := tx.sent()[0][0].f
	if _, routed, _ := wire.PathOf(own); own.Src != "SM2DIGI" || own.Session != 0 || routed {
		t.Errorf("the relay identified as %s citing %#x, routed %v; want no session and no route", own.Src, own.Session, routed)
	}
	s.maybeIdentify(ctx)
	if got := shape(tx.sent()); got != "ID,ID | ID" {
		t.Fatalf("transmitted %q, want the session's own identification at the next look", got)
	}
	if f := tx.sent()[1][0].f; f.Session != sess {
		t.Errorf("the identification the peer waits for cites %#x, want the session", f.Session)
	}
}
