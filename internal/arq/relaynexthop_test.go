package arq

import (
	"context"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// A relay keys its operator's transmitter for other people's traffic, and the
// one thing that entitles it to is being the station the route names next
// (SPEC §10.10.4: "Only the station named at Next acts on such a frame, by
// relaying it"). Every relay test named the relay as the only hop, so nothing
// failed with that check gone, and a station with digipeating on would then
// repeat every routed frame it could hear: another relay's hop, a frame still
// on its way to it, a frame that has already arrived.
//
// Each frame is handed to a station that is not running, through the receive
// path a decoded frame takes. A repeat is transmitted before handleIncoming
// returns, so what the station keyed for a frame is read, not waited for.
func TestARelayRepeatsOnlyWhatNamesItAsTheNextHop(t *testing.T) {
	const origin, dest, me, alias, other = "SM0ABC", "SM1XYZ", "SM2DIGI", "SM2DIGI-7", "SM9OTHER"
	call := func() *wire.Frame {
		return &wire.Frame{Type: wire.TypeConnect, Version: wire.Version, Src: origin, Dst: dest, Session: 7}
	}
	data := func() *wire.Frame {
		return &wire.Frame{Type: wire.TypeData, Version: wire.Version, Session: 7, Seq: 1, Flags: wire.FlagPoll}
	}
	for _, c := range []struct {
		name  string
		digi  bool
		frame *wire.Frame
		hops  []string
		next  int
		// want is the Next the one repeat must carry; -1 for no transmission.
		want int
	}{
		{"the only hop", true, call(), []string{me}, 0, 1},
		{"named by an alias", true, call(), []string{alias}, 0, 1},
		{"a session frame, the only hop", true, data(), []string{me}, 0, 1},
		{"the second hop, once the first has repeated it", true, call(), []string{other, me}, 1, 2},
		{"the first hop of two", true, call(), []string{me, other}, 0, 1},

		{"another relay's route", true, call(), []string{other}, 0, -1},
		{"a session frame on another relay's route", true, data(), []string{other}, 0, -1},
		{"the second hop, before the first has repeated it", true, call(), []string{other, me}, 0, -1},
		{"the first hop, heard again off the second", true, call(), []string{me, other}, 1, -1},
		{"already delivered", true, call(), []string{me}, 1, -1},
		{"already delivered over two hops", true, call(), []string{other, me}, 2, -1},
		// The other half of TestAStationDoesNotRelayUnlessAsked, which shows
		// only that the call fails: here the station is seen to key nothing.
		{"named next, with digipeating off", false, call(), []string{me}, 0, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MyCall, cfg.Aliases, cfg.Digipeat = me, []string{alias}, c.digi
			tx := &recordingTx{}
			s, err := New(cfg, tx)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.SetPath(c.frame, wire.Path{Hops: c.hops, Next: c.next, Origin: origin}); err != nil {
				t.Fatal(err)
			}
			s.handleIncoming(context.Background(), encoded(t, c.frame))

			tx.mu.Lock()
			sent := append([][]byte(nil), tx.sent...)
			tx.mu.Unlock()
			if c.want < 0 {
				if len(sent) != 0 {
					t.Fatalf("keyed %d frame(s) %v for a frame routed %v with Next=%d: "+
						"this station is not the hop it names", len(sent), decodeAll(t, sent), c.hops, c.next)
				}
				return
			}
			var repeats []*wire.Frame
			for _, raw := range sent {
				f, err := wire.Decode(raw)
				if err != nil {
					t.Fatal(err)
				}
				if f.Type != wire.TypeID { // the relay's own identification rides along
					repeats = append(repeats, f)
				}
			}
			if len(repeats) != 1 || repeats[0].Type != c.frame.Type {
				t.Fatalf("transmitted %v for a %s naming this station next; want it repeated once",
					decodeAll(t, sent), c.frame.Type)
			}
			p, ok, err := wire.PathOf(repeats[0])
			if err != nil || !ok {
				t.Fatalf("the repeat carries no readable route (ok=%v, err=%v)", ok, err)
			}
			if p.Next != c.want || p.Origin != origin || len(p.Hops) != len(c.hops) {
				t.Fatalf("the repeat's route is %+v; want the same hops and origin with Next=%d", p, c.want)
			}
		})
	}
}

// Nor its own frame, whatever the route says. A path naming its sender is
// refused when this station builds one, so the frame that reaches this check
// was put together elsewhere, and the check is what keeps a relay from
// re-keying on its own transmission each time it comes back: the repeat
// would carry the same Src and be heard again by whoever repeats it next.
// The frame is this station's to decide all the same, and it goes no further
// down the receive path.
func TestARelayDoesNotRepeatItsOwnFrame(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MyCall, cfg.Digipeat = "SM2DIGI", true
	tx := &recordingTx{}
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	f := &wire.Frame{Type: wire.TypeConnect, Version: wire.Version, Src: "sm2digi", Dst: "SM1XYZ", Session: 7}
	if err := wire.SetPath(f, wire.Path{Hops: []string{"SM2DIGI"}, Origin: "SM0ABC"}); err != nil {
		t.Fatal(err)
	}
	if !s.relay(context.Background(), f) {
		t.Error("relay passed a frame naming this station next on to the ordinary receive path")
	}
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if len(tx.sent) != 0 {
		t.Fatalf("a relay repeated a frame carrying its own callsign as the sender: %v", decodeAll(t, tx.sent))
	}
}
