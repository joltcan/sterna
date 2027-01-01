package arq

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/wire"
)

// dgRadio is a radio for the datagram tests: it writes down every keyup as
// the frames it carried and the rung they went at, counts keyups as the real
// one does, and fails or holds as told. It batches, and it has a ladder when
// rungs is set. The capabilities a test wants on top (a keyed-time figure, a
// transmit-time limit, no batching) are the wrappers below, because the link
// layer finds a capability by asking for the method.
type dgRadio struct {
	mu     sync.Mutex
	keyups [][]dgSent
	count  uint64
	// refuse fails every transmission before it is keyed, as carrier sense
	// does on a channel that never clears; failAfterKey fails it once
	// counted, as a keyer that fails with the transmitter up.
	refuse, failAfterKey bool
	// hold, when set, is closed by the first transmission on entry, which
	// then waits for release.
	hold, release chan struct{}
	holdOnce      sync.Once
	rungs         []string
	rung          int
	frameMax      int
	inbox         chan []byte
}

type dgSent struct {
	f    *wire.Frame
	raw  []byte
	rung string
}

func newDGRadio() *dgRadio { return &dgRadio{inbox: make(chan []byte, 64)} }

func (r *dgRadio) transmit(frames [][]byte) error {
	if r.hold != nil {
		r.holdOnce.Do(func() {
			close(r.hold)
			<-r.release
		})
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refuse {
		return errChannelBusy
	}
	r.count++
	var k []dgSent
	for _, raw := range frames {
		f, err := wire.Decode(raw)
		if err != nil {
			return fmt.Errorf("a frame offered to the transmitter did not decode: %w", err)
		}
		k = append(k, dgSent{f: f, raw: append([]byte(nil), raw...), rung: r.modeLocked()})
	}
	r.keyups = append(r.keyups, k)
	if r.failAfterKey {
		return errors.New("radio: keying transmitter: the device has gone")
	}
	return nil
}

func (r *dgRadio) Send(_ context.Context, frame []byte) error         { return r.transmit([][]byte{frame}) }
func (r *dgRadio) SendBatch(_ context.Context, frames [][]byte) error { return r.transmit(frames) }
func (r *dgRadio) Frames() <-chan []byte                              { return r.inbox }
func (r *dgRadio) Keyups() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}
func (r *dgRadio) modeLocked() string {
	if len(r.rungs) == 0 {
		return ""
	}
	return r.rungs[r.rung]
}
func (r *dgRadio) TxMode() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.modeLocked()
}
func (r *dgRadio) StepDown() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rung == 0 {
		return false
	}
	r.rung--
	return true
}
func (r *dgRadio) StepUp() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rung >= len(r.rungs)-1 {
		return false
	}
	r.rung++
	return true
}
func (r *dgRadio) PayloadHint() (int, int) { return r.frameMax, r.frameMax }

func (r *dgRadio) sent() [][]dgSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]dgSent(nil), r.keyups...)
}

// shape renders the keyups as "ID,BEACON | ID" for a failure message.
func shape(keyups [][]dgSent) string {
	var ks []string
	for _, k := range keyups {
		var fs []string
		for _, s := range k {
			fs = append(fs, s.f.Type.String())
		}
		ks = append(ks, strings.Join(fs, ","))
	}
	return strings.Join(ks, " | ")
}

// dgTimed adds a keyed-time figure: lead and tail per transmission and a
// cost per octet, so a test sets how long a datagram would key by its size.
type dgTimed struct {
	*dgRadio
	lead, perOctet time.Duration
}

func (r dgTimed) KeyedTime(sizes []int) time.Duration {
	d := r.lead
	for _, n := range sizes {
		d += time.Duration(n) * r.perOctet
	}
	return d
}

// dgPlain cannot batch: the identification and the datagram are two keyups.
type dgPlain struct{ r dgTimed }

func (p dgPlain) Send(ctx context.Context, f []byte) error { return p.r.Send(ctx, f) }
func (p dgPlain) Frames() <-chan []byte                    { return p.r.Frames() }
func (p dgPlain) Keyups() uint64                           { return p.r.Keyups() }
func (p dgPlain) KeyedTime(sizes []int) time.Duration      { return p.r.KeyedTime(sizes) }

// dgLimited has a transmit-time limit, in octets per transmission.
type dgLimited struct {
	*dgRadio
	limit int
}

func (l dgLimited) SendBatchAt(ctx context.Context, f [][]byte, _ []string) error {
	return l.SendBatch(ctx, f)
}
func (l dgLimited) BatchFitsAt(sizes []int, _ []string) bool {
	n := 0
	for _, s := range sizes {
		n += s
	}
	return n <= l.limit
}

// dgStation runs a session over tx, with a fake clock behind its gate.
type dgStation struct {
	s     *Session
	clock *fakeClock
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newDGStation(t *testing.T, call string, tx Transceiver, adapt bool) *dgStation {
	t.Helper()
	return newDGStationWith(t, call, tx, adapt, nil)
}

// newDGStationWith is newDGStation with the configuration changed by tweak
// before the station is built.
func newDGStationWith(t *testing.T, call string, tx Transceiver, adapt bool, tweak func(*Config)) *dgStation {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MyCall = call
	cfg.Adapt = adapt
	cfg.AckTimeout = 300 * time.Millisecond
	cfg.Retries = 2
	if tweak != nil {
		tweak(&cfg)
	}
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	s.datagramGate.now = clock.now
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return &dgStation{s: s, clock: clock}
}

var hi = []byte("hi")

// A datagram goes out as the specification draws it: the identification
// first and the BEACON behind it in one transmission, both with Session 0
// and no extension, the BEACON to ALL with the kind octet and the content.
// The octets are compared with the vector of SPEC 40.1.6.
func TestADatagramGoesOutIdentifiedInOneTransmission(t *testing.T) {
	tx := newDGRadio()
	st := newDGStation(t, "N0CALL", tx, false)
	// What frameBytes and idFrame would stamp: the route and identifier of
	// a session. A datagram belongs to none, and an identification carrying
	// the route would be repeated by its relay.
	st.s.mu.Lock()
	st.s.lastID, st.s.sessID = 0x01020304, 0x0A0B0C0D
	st.s.path = wire.Path{Hops: []string{"RELAY"}}
	st.s.lastPath = st.s.path
	st.s.mu.Unlock()

	if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
		t.Fatalf("SendDatagram: %v", err)
	}
	keyups := tx.sent()
	if len(keyups) != 1 || len(keyups[0]) != 2 {
		t.Fatalf("transmitted %q; want the identification and the datagram in one transmission", shape(keyups))
	}
	id, dg := keyups[0][0].f, keyups[0][1].f
	if id.Type != wire.TypeID || id.Src != "N0CALL" || string(id.Payload) != "N0CALL" || id.Dst != "" {
		t.Errorf("the first frame is %+v; want this station's identification", id)
	}
	for _, f := range []*wire.Frame{id, dg} {
		if f.Session != 0 || len(f.Extensions) != 0 || f.Flags != 0 {
			t.Errorf("%s went out with session %#x, flags %#x and %d extensions; a datagram belongs to no session and carries no route",
				f.Type, f.Session, f.Flags, len(f.Extensions))
		}
	}
	want := []byte{0x09, 0x01, 0x00, 0x17, 0x00, 0x00, 0x00, 0x00, 0x00, 0x06, 0x03,
		'N', '0', 'C', 'A', 'L', 'L', 'A', 'L', 'L', 0x02, 'h', 'i'}
	if !bytes.Equal(keyups[0][1].raw, want) {
		t.Errorf("the datagram went out as\n %x\nSPEC 40.1.6 says\n %x", keyups[0][1].raw, want)
	}
}

// Where the two frames cannot share a transmission the identification
// still goes first, and if it cannot go the datagram does not.
func TestADatagramThatCannotShareAKeyupIdentifiesFirst(t *testing.T) {
	base := newDGRadio()
	st := newDGStation(t, "N0CALL", dgPlain{dgTimed{dgRadio: base}}, false)
	if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
		t.Fatal(err)
	}
	if got := shape(base.sent()); got != "ID | BEACON" {
		t.Fatalf("transmitted %q; want the identification, then the datagram", got)
	}
}

// When rate control is on, a datagram and its identification go at the
// calling rung, one above the bottom, and the ladder is put back; a station
// already at the bottom stays there; and with rate control off it goes where
// the operator pinned the mode.
func TestADatagramGoesAtTheCallingRung(t *testing.T) {
	rungs := []string{"BPSK-1/2", "QPSK-1/2", "QPSK-3/4", "QAM16-1/2", "QAM16-3/4"}
	for _, tc := range []struct {
		name         string
		adapt        bool
		stands, want string
	}{
		{"from the ceiling", true, "QAM16-3/4", "QPSK-1/2"},
		{"already at the calling rung", true, "QPSK-1/2", "QPSK-1/2"},
		{"already at the bottom", true, "BPSK-1/2", "BPSK-1/2"},
		{"a pinned mode", false, "QAM16-3/4", "QAM16-3/4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := newDGRadio()
			tx.rungs = rungs
			for i, r := range rungs {
				if r == tc.stands {
					tx.rung = i
				}
			}
			st := newDGStation(t, "N0CALL", tx, tc.adapt)
			if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
				t.Fatal(err)
			}
			for _, k := range tx.sent() {
				for _, s := range k {
					if s.rung != tc.want {
						t.Errorf("%s went at %s; want %s", s.f.Type, s.rung, tc.want)
					}
				}
			}
			if got := tx.TxMode(); got != tc.stands {
				t.Errorf("the ladder was left at %s; it stood at %s", got, tc.stands)
			}
		})
	}
}

// The two kinds share the one gate: a KISS frame's datagram and a host's own
// are the same station's transmissions, so one inside thirty seconds of the
// other is refused whichever came first. A gate per kind would double what
// a station may put on the channel.
func TestTheTwoDatagramKindsShareTheInterval(t *testing.T) {
	for _, order := range [][2]uint8{{DatagramKindKISS, DatagramKindOctets}, {DatagramKindOctets, DatagramKindKISS}} {
		tx := newDGRadio()
		st := newDGStation(t, "N0CALL", tx, false)
		if err := st.s.SendDatagram(order[0], hi); err != nil {
			t.Fatalf("kind %d: %v", order[0], err)
		}
		if err := st.s.SendDatagram(order[1], hi); !errors.Is(err, ErrDatagramRate) {
			t.Errorf("kind %d at once after kind %d: %v; want ErrDatagramRate", order[1], order[0], err)
		}
		keyups := tx.sent()
		if len(keyups) != 1 {
			t.Fatalf("%d transmissions for two datagrams inside the interval", len(keyups))
		}
	}
	if DatagramKindKISS != 3 {
		t.Errorf("the KISS kind is %d; SPEC 30.15.1 says 0x03", DatagramKindKISS)
	}
}

// Only kinds 2 and 3 are sent, with at least one octet and at most 128:
// refused at once, with nothing transmitted and the gate not taken.
func TestWhatADatagramIsRefusedForBeforeItIsAdmitted(t *testing.T) {
	tx := newDGRadio()
	st := newDGStation(t, "N0CALL", tx, false)
	for _, kind := range []uint8{0x00, 0x01, 0x04, 0x7F, 0xEF, 0xF0, 0xFF} {
		if err := st.s.SendDatagram(kind, hi); !errors.Is(err, ErrDatagramKind) {
			t.Errorf("kind %#x: %v; want ErrDatagramKind", kind, err)
		}
	}
	if err := st.s.SendDatagram(DatagramKindOctets, nil); !errors.Is(err, ErrDatagramKind) {
		t.Errorf("no content: %v; want ErrDatagramKind", err)
	}
	if err := st.s.SendDatagram(DatagramKindOctets, make([]byte, DatagramMaxContent+1)); !errors.Is(err, ErrDatagramTooLong) {
		t.Errorf("%d content octets: %v; want ErrDatagramTooLong", DatagramMaxContent+1, err)
	}
	if n := len(tx.sent()); n != 0 {
		t.Fatalf("%d transmissions for datagrams that were all refused", n)
	}
	// None of them took the gate or started the interval.
	if err := st.s.SendDatagram(DatagramKindOctets, make([]byte, DatagramMaxContent)); err != nil {
		t.Fatalf("a datagram of exactly %d octets after the refusals: %v", DatagramMaxContent, err)
	}
	if DatagramMaxContent != 128 || DatagramMaxReceive != 423 {
		t.Errorf("the caps are %d sent and %d received; SPEC 30.15 says 128 and 423", DatagramMaxContent, DatagramMaxReceive)
	}
}

// A datagram that does not fit is refused before the identification is
// keyed: nothing is offered to the transmitter, the refusal says nothing was
// keyed, and the interval is not started by it.
func TestADatagramTooLongForTheStationKeysNothing(t *testing.T) {
	// A ten-character callsign, so the frames are the sizes the documents
	// give: 153 octets around 128 of content.
	const call = "SM0ABC-123"
	full := make([]byte, DatagramMaxContent)
	cases := []struct {
		name    string
		tx      func(*dgRadio) Transceiver
		content []byte
		ok      bool
	}{
		{"a waveform whose frame holds it exactly", func(r *dgRadio) Transceiver { r.frameMax = 153; return r }, full, true},
		{"a waveform whose frame is one octet short", func(r *dgRadio) Transceiver { r.frameMax = 152; return r }, full, false},
		{"anyradio built at QPSK-1/2, 103 content octets", func(r *dgRadio) Transceiver { r.frameMax = 128; return r }, full[:103], true},
		{"anyradio built at QPSK-1/2, 104 content octets", func(r *dgRadio) Transceiver { r.frameMax = 128; return r }, full[:104], false},
		{"a transmit-time limit the datagram alone fits", func(r *dgRadio) Transceiver { return dgLimited{r, 153} }, full, true},
		{"a transmit-time limit the datagram alone does not fit", func(r *dgRadio) Transceiver { return dgLimited{r, 152} }, full, false},
		// 31 + 153 octets in one keyup: 0.5 s of lead and 24 ms an octet is
		// 4.916 s; 25 ms an octet is 5.1 s.
		{"keyed just under five seconds", func(r *dgRadio) Transceiver {
			return dgTimed{r, 500 * time.Millisecond, 24 * time.Millisecond}
		}, full, true},
		{"keyed just over five seconds", func(r *dgRadio) Transceiver {
			return dgTimed{r, 500 * time.Millisecond, 25 * time.Millisecond}
		}, full, false},
		// As two keyups the lead is paid twice: 2 x 0.5 s and 22 ms an octet
		// is 5.048 s, where one keyup would be 4.548 s.
		{"two keyups, each lead counted", func(r *dgRadio) Transceiver {
			return dgPlain{dgTimed{r, 500 * time.Millisecond, 22 * time.Millisecond}}
		}, full, false},
		{"two keyups that fit", func(r *dgRadio) Transceiver {
			return dgPlain{dgTimed{r, 500 * time.Millisecond, 21 * time.Millisecond}}
		}, full, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := newDGRadio()
			st := newDGStation(t, call, tc.tx(base), false)
			err := st.s.SendDatagram(DatagramKindOctets, tc.content)
			if tc.ok {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrDatagramTooLong) || !errors.Is(err, ErrNotKeyed) {
				t.Fatalf("got %v; want ErrDatagramTooLong, marked ErrNotKeyed", err)
			}
			if n := len(base.sent()); n != 0 {
				t.Fatalf("%q was transmitted for a datagram that could not follow", shape(base.sent()))
			}
			if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
				t.Fatalf("a short datagram straight after the refusal: %v; a refusal that keyed nothing starts no interval", err)
			}
		})
	}
	if DatagramMaxKeyed != 5*time.Second {
		t.Errorf("the keyed-time limit is %s; the cases above and SPEC 30.15.2 say 5 s", DatagramMaxKeyed)
	}
}

// The rate bound. One datagram, then none for thirty seconds from its end,
// on a clock the test moves; and the refusals transmit nothing.
func TestTheDatagramIntervalIsThirtySecondsFromTheEndOfTheLast(t *testing.T) {
	tx := newDGRadio()
	st := newDGStation(t, "N0CALL", tx, false)
	send := func() error { return st.s.SendDatagram(DatagramKindOctets, hi) }
	if err := send(); err != nil {
		t.Fatal(err)
	}
	for _, step := range []time.Duration{0, time.Second, 28 * time.Second, 999 * time.Millisecond} {
		st.clock.advance(step)
		if err := send(); !errors.Is(err, ErrDatagramRate) {
			t.Fatalf("a datagram inside the interval: %v; want ErrDatagramRate", err)
		}
	}
	if n := len(tx.sent()); n != 1 {
		t.Fatalf("%d transmissions; the refused datagrams must not have keyed", n)
	}
	st.clock.advance(time.Millisecond) // thirty seconds exactly
	if err := send(); err != nil {
		t.Fatalf("a datagram thirty seconds after the last: %v", err)
	}
	if err := send(); !errors.Is(err, ErrDatagramRate) {
		t.Fatalf("the interval did not start again: %v", err)
	}
	if DatagramMinInterval != 30*time.Second {
		t.Errorf("the interval is %s; SPEC 30.15.2 and docs/TNC.md say 30 s", DatagramMinInterval)
	}
}

// The duty the two bounds allow, as a host that asks every second for an
// hour would find it: each datagram that is admitted keys for the longest
// the keyed-time limit lets one key. No more than one transmission every
// 35 s, and no more than 14.3% of the hour keyed.
func TestTheDatagramBoundsHoldAHostToASeventhOfTheChannel(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	g := &datagramGate{now: clock.now}
	const hour = time.Hour
	var keyed time.Duration
	sent, refused := 0, 0
	for elapsed := time.Duration(0); elapsed < hour; {
		if err := g.admit(); err != nil {
			if !errors.Is(err, ErrDatagramRate) {
				t.Fatalf("refused with %v", err)
			}
			refused++
			clock.advance(time.Second)
			elapsed += time.Second
			continue
		}
		// In flight: a second one is refused busy, not queued.
		if err := g.admit(); !errors.Is(err, ErrDatagramBusy) {
			t.Fatalf("a second datagram while one was in flight: %v", err)
		}
		clock.advance(DatagramMaxKeyed)
		elapsed += DatagramMaxKeyed
		keyed += DatagramMaxKeyed
		sent++
		g.done(true)
	}
	share := 100 * keyed.Seconds() / hour.Seconds()
	t.Logf("%d datagrams in an hour, %d refused, keyed %.1f%% of it", sent, refused, share)
	if most := int(hour/(DatagramMaxKeyed+DatagramMinInterval)) + 1; sent > most {
		t.Errorf("%d datagrams in an hour; the bounds allow %d", sent, most)
	}
	if limit := 100 * DatagramMaxKeyed.Seconds() / (DatagramMaxKeyed + DatagramMinInterval).Seconds(); share > limit+0.2 {
		t.Errorf("keyed %.1f%% of the hour; the bounds allow %.1f%%", share, limit)
	}
	if sent < 100 {
		t.Errorf("only %d datagrams were admitted in an hour; one every 35 s is 102", sent)
	}
}

// A burst from the host is one transmission, however many lines it was:
// five hundred sends at once, with the first held inside the transmitter.
func TestFiveHundredDatagramsAtOnceAreOneTransmission(t *testing.T) {
	tx := newDGRadio()
	tx.hold, tx.release = make(chan struct{}), make(chan struct{})
	st := newDGStation(t, "N0CALL", tx, false)
	first := make(chan error, 1)
	go func() { first <- st.s.SendDatagram(DatagramKindOctets, hi) }()
	<-tx.hold
	var wg sync.WaitGroup
	errs := make(chan error, 500)
	for i := 0; i < 500; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- st.s.SendDatagram(DatagramKindOctets, hi)
		}()
	}
	wg.Wait()
	close(errs)
	// Released before anything is judged, so a failure below is reported
	// and not a run loop left inside the transmitter.
	close(tx.release)
	for err := range errs {
		if !errors.Is(err, ErrDatagramBusy) {
			t.Fatalf("a datagram sent while one was in flight: %v; want ErrDatagramBusy at once", err)
		}
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if got := shape(tx.sent()); got != "ID,BEACON" {
		t.Fatalf("transmitted %q for 501 requests; want one datagram", got)
	}
}

// A datagram that keyed nothing does not start the interval, and one that
// keyed, or may have, does: the bound is on airtime.
func TestOnlyADatagramThatMayHaveKeyedStartsTheInterval(t *testing.T) {
	t.Run("the channel never cleared", func(t *testing.T) {
		tx := newDGRadio()
		tx.refuse = true
		st := newDGStation(t, "N0CALL", tx, false)
		for i := 0; i < 3; i++ {
			err := st.s.SendDatagram(DatagramKindOctets, hi)
			if !errors.Is(err, ErrNotKeyed) || !errors.Is(err, errChannelBusy) {
				t.Fatalf("attempt %d: %v; want the radio's refusal, marked ErrNotKeyed", i, err)
			}
		}
		tx.mu.Lock()
		tx.refuse = false
		tx.mu.Unlock()
		if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
			t.Fatalf("after three attempts that keyed nothing: %v", err)
		}
	})
	t.Run("it failed with the transmitter keyed", func(t *testing.T) {
		tx := newDGRadio()
		tx.failAfterKey = true
		st := newDGStation(t, "N0CALL", tx, false)
		err := st.s.SendDatagram(DatagramKindOctets, hi)
		if err == nil || errors.Is(err, ErrNotKeyed) {
			t.Fatalf("got %v; want a failure that does not claim nothing was keyed", err)
		}
		if err := st.s.SendDatagram(DatagramKindOctets, hi); !errors.Is(err, ErrDatagramRate) {
			t.Fatalf("the next datagram: %v; a failure after keying starts the interval", err)
		}
	})
	t.Run("a radio that cannot say whether it keyed", func(t *testing.T) {
		tx := newDGRadio()
		tx.refuse = true
		st := newDGStation(t, "N0CALL", uncounted{tx}, false)
		err := st.s.SendDatagram(DatagramKindOctets, hi)
		if err == nil || errors.Is(err, ErrNotKeyed) {
			t.Fatalf("got %v; nothing-keyed is claimed only on the radio's own count", err)
		}
		if err := st.s.SendDatagram(DatagramKindOctets, hi); !errors.Is(err, ErrDatagramRate) {
			t.Fatalf("the next datagram: %v; one that may have keyed starts the interval", err)
		}
	})
}

// A datagram is refused at once while the station is setting a session up,
// and is not held to go out when the call ends: nothing but the call's own
// frames is ever transmitted. Through the request queue alone it waited
// behind the call, found the station idle when the call failed, and keyed.
func TestADatagramDuringACallIsRefusedAtOnceAndNeverSentLater(t *testing.T) {
	tx := newDGRadio()
	st := newDGStation(t, "N0CALL", tx, false)
	called := make(chan error, 1)
	go func() { called <- st.s.Connect("W1AW") }()
	deadline := time.Now().Add(5 * time.Second)
	for st.s.State() != StateConnecting {
		if time.Now().After(deadline) {
			t.Fatal("the call never started")
		}
		time.Sleep(time.Millisecond)
	}
	if err := st.s.SendDatagram(DatagramKindOctets, hi); !errors.Is(err, ErrDatagramBusy) {
		t.Fatalf("a datagram while CONNECTING: %v; want ErrDatagramBusy", err)
	}
	// At once: the call it was refused for is still being made when the
	// refusal is in hand.
	select {
	case err := <-called:
		t.Fatalf("the refusal waited for the call, which ended with %v", err)
	default:
	}
	if st.s.State() != StateConnecting {
		t.Fatalf("the station is %s as the refusal returns; it must not have waited for the call", st.s.State())
	}
	if err := <-called; err == nil {
		t.Fatal("a call to a station that is not there succeeded")
	}
	for _, k := range tx.sent() {
		for _, s := range k {
			if s.f.Type == wire.TypeBeacon {
				t.Fatalf("a datagram went on the air after the call: %q", shape(tx.sent()))
			}
		}
	}
	// And the station is idle again, with no interval running.
	if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
		t.Fatalf("a datagram once the call had failed: %v", err)
	}
}

// Nor during a session, nor while one is being torn down.
func TestADatagramIsRefusedDuringASession(t *testing.T) {
	ea, eb, ch := newPair()
	a := newStation(t, "SM0ABC", ea, false)
	b := newStation(t, "W1AW", eb, true)
	if err := a.sess.Connect("W1AW"); err != nil {
		t.Fatal(err)
	}
	b.await(t, EventConnected, 5*time.Second)
	ch.mu.Lock()
	before := ch.sent
	ch.mu.Unlock()
	for _, s := range []*Session{a.sess, b.sess} {
		if err := s.SendDatagram(DatagramKindOctets, hi); !errors.Is(err, ErrDatagramBusy) {
			t.Fatalf("a datagram while CONNECTED: %v; want ErrDatagramBusy", err)
		}
	}
	ch.mu.Lock()
	after := ch.sent
	ch.mu.Unlock()
	if after != before {
		t.Fatalf("%d frames were transmitted for datagrams refused during a session", after-before)
	}
	// White box for the state a teardown passes through too quickly to
	// catch: the test of the state is the same one.
	a.sess.setState(StateDisconnecting, "W1AW")
	if err := a.sess.SendDatagram(DatagramKindOctets, hi); !errors.Is(err, ErrDatagramBusy) {
		t.Fatalf("a datagram while DISCONNECTING: %v; want ErrDatagramBusy", err)
	}
	// The run loop tests the state again when it takes the request up: a
	// call answered between the admission and the take-up.
	a.sess.setState(StateConnected, "W1AW")
	if err := a.sess.doDatagram([]byte{DatagramKindOctets, 'h', 'i'}); !errors.Is(err, ErrDatagramBusy) || !errors.Is(err, ErrNotKeyed) {
		t.Fatalf("a datagram taken up during a session: %v; want ErrDatagramBusy, marked ErrNotKeyed", err)
	}
}

// A datagram the run loop does not take up within five seconds is given
// back unsent, and is not sent when the run loop comes free: here the run
// loop is inside a general call's transmission for longer than the wait.
func TestADatagramTheRunLoopDoesNotTakeUpIsNeverSent(t *testing.T) {
	tx := newDGRadio()
	tx.hold, tx.release = make(chan struct{}), make(chan struct{})
	st := newDGStation(t, "N0CALL", tx, false)
	st.s.datagramTakeUp = 50 * time.Millisecond
	cq := make(chan error, 1)
	go func() { cq <- st.s.SendCQ("NARROW") }()
	<-tx.hold
	given := make(chan error, 1)
	go func() { given <- st.s.SendDatagram(DatagramKindOctets, hi) }()
	select {
	case err := <-given:
		if !errors.Is(err, ErrNotKeyed) {
			t.Fatalf("a datagram behind a general call: %v; want it given back marked ErrNotKeyed", err)
		}
	case <-time.After(10 * time.Second):
		// Still waiting long after the take-up wait: let the run loop go
		// and see what the datagram does.
		close(tx.release)
		t.Fatalf("the datagram was held behind the general call, and came back %v once it ended", <-given)
	}
	close(tx.release)
	if err := <-cq; err != nil {
		t.Fatal(err)
	}
	// A request that does go through, so the run loop has certainly been
	// round again since the datagram was given back.
	if err := st.s.SendDatagram(DatagramKindOctets, hi); err != nil {
		t.Fatalf("a datagram after the one given back: %v; it keyed nothing and starts no interval", err)
	}
	if got := shape(tx.sent()); got != "ID,CQ | ID,BEACON" {
		t.Fatalf("transmitted %q; want the general call and the one datagram sent after it", got)
	}
	if datagramTakeUp != 5*time.Second {
		t.Errorf("the take-up wait is %s; SPEC 30.15.2 says 5 s", datagramTakeUp)
	}
}

// A station that has stopped sends nothing and says so, and does not hold
// the gate afterwards.
func TestADatagramOfAStoppedStationTransmittedNothing(t *testing.T) {
	tx := newDGRadio()
	cfg := DefaultConfig()
	cfg.MyCall = "N0CALL"
	s, err := New(cfg, tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		err := s.SendDatagram(DatagramKindOctets, hi)
		if !errors.Is(err, ErrNotKeyed) || errors.Is(err, ErrDatagramBusy) {
			t.Fatalf("attempt %d on a stopped station: %v; want ErrNotKeyed and the gate given back", i, err)
		}
	}
	if n := len(tx.sent()); n != 0 {
		t.Fatalf("a stopped station transmitted %d times", n)
	}
}

// No host command can lift the bound because nothing in this package can:
// the only exported things with Datagram in their names are the four
// methods, and Config has no field for one.
func TestNothingExportedChangesTheDatagramBounds(t *testing.T) {
	want := map[string]bool{"AdmitDatagram": true, "Datagrams": true, "SendDatagram": true, "SetDatagrams": true}
	typ := reflect.TypeOf(&Session{})
	for i := 0; i < typ.NumMethod(); i++ {
		name := typ.Method(i).Name
		if strings.Contains(name, "Datagram") && !want[name] {
			t.Errorf("Session.%s is exported; a way to reach the datagram bounds must not be", name)
		}
		delete(want, name)
	}
	for name := range want {
		t.Errorf("Session.%s is gone", name)
	}
	cfg := reflect.TypeOf(Config{})
	for i := 0; i < cfg.NumField(); i++ {
		if n := strings.ToLower(cfg.Field(i).Name); strings.Contains(n, "datagram") || strings.Contains(n, "beacon") {
			t.Errorf("Config.%s: the datagram bounds are not configuration", cfg.Field(i).Name)
		}
	}
	// SetDatagrams takes a switch and nothing else.
	m, _ := typ.MethodByName("SetDatagrams")
	if m.Type.NumIn() != 2 || m.Type.In(1).Kind() != reflect.Bool {
		t.Errorf("SetDatagrams is %s; it is the receive opt-in, a bool", m.Type)
	}
}
