package arq

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/joltcan/sterna/wire"
)

// Unconnected datagrams (SPEC §30.15): one BEACON frame to every station in
// range, outside any session. Nothing here acknowledges one, repeats it,
// routes it, removes a duplicate or filters it by group; what arrives is
// handed to the host and what does not is lost.
//
// A host can ask for a transmission to everyone as often as it likes, and
// that is the hazard this file is built around. Four things bound it, and no
// setter, Config field, flag or host command reaches any of them:
//
//   - one datagram at a time, and 30 s from the end of one to the next
//     (datagramGate);
//   - 128 content octets (DatagramMaxContent);
//   - 5 s keyed at most, identification included (DatagramMaxKeyed), which
//     is what makes the interval a bound on airtime whatever the callsign,
//     the lead and the rung;
//   - never during a session, and never later than asked (AdmitDatagram,
//     datagramTakeUp).
//
// Everything else is the transmit choke point's, as for every frame: the
// monitor interlock, carrier sense, the transmit-time cap and the PTT guard
// are in the radio, and nothing here restates or can forget them.

const (
	// DatagramKindOctets is the kind a host's own datagram is sent as:
	// octets the application defines and the link layer attaches no meaning
	// to. With DatagramKindKISS it is all this station sends. 0 and 1 are
	// held for AX.25 carriage and never sent; 0xF0-0xFF are private and
	// not sent either, because every value a host can put on the air is one
	// a later registry has to work around, and receivers deliver every kind
	// already, so opening more to senders later breaks nobody.
	DatagramKindOctets uint8 = 0x02

	// DatagramKindKISS is the data of one KISS data frame, as a KISS port's
	// client wrote it and as the far station's port hands it on. By that
	// protocol's convention it is an AX.25 frame without flags or frame
	// check; nothing here parses or checks it, which is why it is not kind
	// 0 or 1: those are held for forms that are AX.25 and known to be.
	DatagramKindKISS uint8 = 0x03

	// DatagramMaxContent is the most content a datagram is sent with. It
	// binds senders only. With the interval it sets the longest ordinary
	// keyup: 2.01 s at the calling rung on anyradio and 3.21 s at BPSK-1/2,
	// for a ten-character callsign at the default lead
	// (internal/tnc, TestWhatTheDatagramIntervalCosts).
	DatagramMaxContent = 128

	// DatagramMaxReceive is the most content a received datagram is handed
	// to the host with. A sender that is not this implementation is bound by
	// neither figure above, and every receiver decodes frames up to the
	// waveform's 4095 octets whatever its own frame size, so without a limit
	// one stranger's frame is a 5428-character line on the host's socket.
	// 423 is what the smallest frame this project ships (anyradio's 448
	// octets) carries from a ten-character callsign: more than three times
	// what a sender may send, so the sender's cap can rise that far with no
	// receiver changed.
	DatagramMaxReceive = 423

	// DatagramMinInterval is the shortest time from the end of one datagram
	// that keyed the transmitter, or may have, to the acceptance of the
	// next. About how often a person sends a line; five stations all at the
	// limit on dataport at the calling rung key 26% of the channel, where
	// 10 s would let them take 71%. Exported for the test that holds the
	// figures, and a constant: there is no way to change it.
	DatagramMinInterval = 30 * time.Second

	// DatagramMaxKeyed is the longest the transmitter may stay keyed for one
	// datagram and its identification, key to unkey, at the rung and lead in
	// use, counted as two transmissions where the two frames cannot share
	// one. The interval alone bounds how often and not how long: the keyed
	// time grows with the callsign, which the frames carry three times and
	// the host sets with MYCALL, with -txdelay and with a lower rung. With
	// this the share of the channel is at most 5 s in 35 s, 14.3%, whatever
	// those are. 5 s admits the slowest ordinary case at the longest lead
	// (ten characters, 128 octets, anyradio at BPSK-1/2, a 2 s lead:
	// 4.71 s) and refuses, for instance, a 24-character callsign there at
	// that lead (5.53 s), which can still send a shorter datagram.
	DatagramMaxKeyed = 5 * time.Second

	// datagramTakeUp is how long a datagram waits for the run loop before it
	// is given back unsent. The run loop serves one request at a time, and a
	// datagram held behind a general call's carrier sense, a probe or an
	// answer in progress would go out when that ended, at a moment nobody
	// chose. Long enough that an identification or an answer already being
	// keyed does not refuse the datagram behind it; short enough that what
	// goes out is still what the operator just sent.
	datagramTakeUp = 5 * time.Second

	// datagramDestination is the broadcast name a datagram is addressed to.
	// Any other destination is reserved: a later directed or group datagram
	// is then invisible to a station of this revision, not misdelivered.
	datagramDestination = "ALL"

	// datagramQueue is how many received datagrams wait for the host. They
	// have a lane of their own so that they can never fill the queue that
	// CONNECTED and DISCONNECTED travel in: a stranger's frames, one per
	// decode, would otherwise push a session's own state lines out.
	datagramQueue = 8

	// datagramDropLogEvery spaces the report of datagrams dropped because
	// the host was not reading. One line per drop would be a log anyone on
	// the channel could fill.
	datagramDropLogEvery = time.Minute
)

// The reasons a datagram is refused before anything is transmitted. Each is
// also ErrNotKeyed where it comes back from the run loop; test with
// errors.Is.
var (
	// ErrDatagramBusy: a session is up, being set up or torn down, or
	// another datagram is in flight.
	ErrDatagramBusy = errors.New("arq: a datagram is not sent during a session or while another is in flight")
	// ErrDatagramRate: less than DatagramMinInterval since the last one.
	ErrDatagramRate = errors.New("arq: too soon after the last datagram")
	// ErrDatagramTooLong: over DatagramMaxContent, or the frame does not fit
	// this station's waveform, its transmit-time limit or DatagramMaxKeyed.
	ErrDatagramTooLong = errors.New("arq: the datagram is too long")
	// ErrDatagramKind: not a kind this station sends, or no content.
	ErrDatagramKind = errors.New("arq: not a datagram this station sends")
)

// Datagram is a received datagram, as the host is handed it.
//
// Source is a callsign wire.Decode has validated: one field, no whitespace
// or control character. Content is octets another station chose, and is the
// one thing in this package's output that is: whoever writes it to a
// line-oriented socket encodes it first.
type Datagram struct {
	Source  string
	Kind    uint8
	Content []byte
}

// KeyedTimer is an optional Transceiver capability: how long one
// transmission of frames of these encoded sizes keeps the transmitter keyed,
// from key to unkey, at the transmit rung and the lead in use now.
//
// The datagram's keyed-time bound reads it. A transceiver without it (a
// simulated channel with no waveform) has no airtime to bound, and a
// datagram through it is held to the content cap and the interval alone.
type KeyedTimer interface {
	KeyedTime(sizes []int) time.Duration
}

// datagramGate is the rate bound: one datagram in flight, and
// DatagramMinInterval from the end of one that keyed to the next.
//
// It is in this package and not in the host interface, where the general
// call's interval is, so that a second way in (a KISS port is planned) meets
// the same gate and cannot be a way round it. It belongs to the station:
// there is one Session per process, so it carries across clients and
// callsign changes. Modelled on probe.Responder's in-flight latch and
// budget, without the setter: that one is the operator's bound on what
// strangers can make the station transmit, and this one bounds the host
// itself, and a limit the limited party can lower is not one.
type datagramGate struct {
	mu       sync.Mutex
	inFlight bool
	endedAt  time.Time // zero until one has keyed
	now      func() time.Time
}

// admit takes the gate for one datagram or says why not. Refused, never
// queued: a datagram sent late goes out when nobody expects it.
func (g *datagramGate) admit() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inFlight {
		return fmt.Errorf("%w: one is already in flight", ErrDatagramBusy)
	}
	if !g.endedAt.IsZero() {
		if wait := DatagramMinInterval - g.now().Sub(g.endedAt); wait > 0 {
			return fmt.Errorf("%w: %s to go", ErrDatagramRate, wait.Round(time.Second))
		}
	}
	g.inFlight = true
	return nil
}

// done releases the gate. keyed says the datagram keyed the transmitter or
// may have, and only then does the interval start: it exists to bound
// airtime, and a datagram refused by carrier sense used none.
func (g *datagramGate) done(keyed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inFlight = false
	if keyed {
		g.endedAt = g.now()
	}
}

// SetDatagrams says whether received datagrams are handed to the host. Off
// until a host asks: with it off a BEACON is handled exactly as it was
// before datagrams existed, and nothing is queued for a reader that is not
// there.
func (s *Session) SetDatagrams(on bool) {
	s.mu.Lock()
	s.datagramsOn = on
	s.mu.Unlock()
}

// Datagrams yields received datagrams while SetDatagrams is on. One that
// arrives while datagramQueue are waiting is dropped: nothing was
// acknowledged to its sender, so nothing is owed, and a delivery that waited
// would let any station on the channel stall the run loop mid-session.
func (s *Session) Datagrams() <-chan Datagram { return s.datagrams }

// SendDatagram sends one datagram and waits for the outcome. See
// AdmitDatagram, which it is the two halves of.
func (s *Session) SendDatagram(kind uint8, content []byte) error {
	send, err := s.AdmitDatagram(kind, content)
	if err != nil {
		return err
	}
	return send()
}

// AdmitDatagram decides, at once and in the caller's goroutine, whether a
// datagram may be sent, and if so returns the function that sends it and
// waits for the outcome. That function must be called, once: it is what
// gives the gate back.
//
// The split is the point. A refusal costs no goroutine and no held request,
// so a host sending five hundred lines gets five hundred answers and one
// transmission; and what is admitted is admitted now, against the state the
// station is in as the host asks. Through the request queue alone the
// decision would be made when the run loop got to it: a datagram asked for
// while a call was being set up waited behind the call, found the station
// idle when the call failed and went on the air then.
//
// Refusals, all before anything is keyed and none starting the interval:
// ErrDatagramKind, ErrDatagramTooLong, ErrDatagramBusy, ErrDatagramRate.
// What send returns is nil when the frame left this transmitter, which says
// nothing about who decoded it; an error that is ErrNotKeyed when nothing
// was transmitted, which may also be one of the refusals above, found once
// the frame was built; and any other error when the transmitter keyed or
// may have, in which case the identification may have gone out and the
// interval runs.
func (s *Session) AdmitDatagram(kind uint8, content []byte) (send func() error, err error) {
	if kind != DatagramKindOctets && kind != DatagramKindKISS {
		return nil, fmt.Errorf("%w: kind %d", ErrDatagramKind, kind)
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("%w: no content", ErrDatagramKind)
	}
	if len(content) > DatagramMaxContent {
		return nil, fmt.Errorf("%w: %d content octets, over the %d a datagram is sent with",
			ErrDatagramTooLong, len(content), DatagramMaxContent)
	}
	if st := s.State(); st != StateIdle && st != StateListening {
		return nil, fmt.Errorf("%w: the station is %s", ErrDatagramBusy, st)
	}
	if err := s.datagramGate.admit(); err != nil {
		return nil, err
	}
	payload := make([]byte, 0, 1+len(content))
	payload = append(append(payload, kind), content...)
	var once sync.Once
	return func() error {
		err := errors.New("arq: this datagram was already sent")
		once.Do(func() {
			err = s.doDatagram(payload)
			// A panic below leaves the gate held, which is the safe way to
			// be wrong about a transmitter.
			s.datagramGate.done(err == nil || !errors.Is(err, ErrNotKeyed))
		})
		return err
	}, nil
}

// doDatagram is do for a datagram: the same hand-over, with datagramTakeUp
// in place of the two minutes other requests wait.
func (s *Session) doDatagram(payload []byte) error {
	reply := make(chan error, 1)
	select {
	case s.requests <- request{kind: "datagram", data: payload, reply: reply}:
		return <-reply
	case <-s.stopped:
		return notKeyed(s.notTakenUp("datagram"))
	case <-time.After(s.datagramTakeUp):
		// Never handed over: the queue has no buffer, and this arm is taken
		// instead of the send, not after it. So nothing was transmitted and
		// nothing will be.
		return notKeyed(fmt.Errorf("arq: datagram not sent: the link layer did not take it up within %s",
			s.datagramTakeUp))
	}
}

// sendDatagram puts one datagram on the air, from the run loop.
//
// Everything that can refuse it does so before the identification is keyed,
// as handlePing does for an answer: an identification that went out ahead of
// a datagram that then could not follow is airtime spent on nothing.
func (s *Session) sendDatagram(ctx context.Context, payload []byte) error {
	// Again, here: the state the caller saw may have changed while the
	// request waited, a call answered in between.
	if st := s.State(); st != StateIdle && st != StateListening {
		return notKeyed(fmt.Errorf("%w: the station is %s", ErrDatagramBusy, st))
	}
	me := s.myCall()
	// Built by hand, as sendCQ builds its two, and not with idFrame or
	// frameBytes: those stamp the last session's identifier and route, and a
	// datagram belongs to no session. An identification carrying that route
	// would be repeated by its relay, and the datagram beside it would not.
	id, err := (&wire.Frame{Type: wire.TypeID, Src: me, Payload: []byte(me)}).Encode()
	if err != nil {
		return notKeyed(err)
	}
	raw, err := (&wire.Frame{Type: wire.TypeBeacon, Src: me, Dst: datagramDestination, Payload: payload}).Encode()
	if err != nil {
		return notKeyed(err)
	}
	// The frame is fixed when the waveform is built, so a station built at a
	// low mode carries less than DatagramMaxContent: anyradio built at
	// QPSK-1/2 has a 128-octet frame, 103 content octets from a
	// ten-character callsign. A transceiver that states no limit is taken at
	// its word, as fitAnswer takes it.
	if h, ok := s.tx.(PayloadHinter); ok {
		if _, maximum := h.PayloadHint(); maximum > 0 && (len(id) > maximum || len(raw) > maximum) {
			return notKeyed(fmt.Errorf("%w: a %d-octet frame, and this station's waveform carries %d",
				ErrDatagramTooLong, max(len(id), len(raw)), maximum))
		}
	}
	// At the calling rung, with its identification, and the rung restored
	// after: there is no session for rate control to converge on and nothing
	// is repeated, the reasons a call and a teardown go there. With
	// -adapt=false, or a station already at the bottom, it goes where the
	// station stands, which is why the airtime figures are taken down to
	// BPSK-1/2.
	return s.atTheCallingRung(func() error {
		// Inside, because both figures are the rung's.
		if err := s.datagramFits(id, raw); err != nil {
			return notKeyed(err)
		}
		// Not keyed is claimed on the radio's own count and on nothing else,
		// as for a general call: the error cannot tell a channel that never
		// cleared from a keyer that failed with the transmitter up.
		kc, counted := s.tx.(KeyCounter)
		var before uint64
		if counted {
			before = kc.Keyups()
		}
		// The choke point every frame passes: the monitor interlock, carrier
		// sense and the transmit-time cap are behind this call.
		err := s.sendWithID(ctx, id, raw, false)
		if err != nil && counted && kc.Keyups() == before {
			return notKeyed(err)
		}
		return err
	})
}

// datagramFits refuses a datagram that the transmit-time limit could never
// carry, or that would keep the transmitter keyed past DatagramMaxKeyed, at
// the rung the transceiver stands on now.
func (s *Session) datagramFits(id, raw []byte) error {
	if rb, ok := s.tx.(RungBatcher); ok {
		// Each alone: the two go as two transmissions where they cannot
		// share one, but a frame that does not fit a transmission by itself
		// can never go. BatchFitsAt and not MaxBatch, which answers 1 for a
		// lone frame over the limit.
		for _, f := range [][]byte{id, raw} {
			if !rb.BatchFitsAt([]int{len(f)}, nil) {
				return fmt.Errorf("%w: a %d-octet frame does not fit this station's transmit-time limit at %s",
					ErrDatagramTooLong, len(f), s.txMode())
			}
		}
	}
	kt, ok := s.tx.(KeyedTimer)
	if !ok {
		return nil
	}
	var keyed time.Duration
	if s.oneKeyupFits(id, raw) {
		keyed = kt.KeyedTime([]int{len(id), len(raw)})
	} else {
		// As sendWithID will send them: two keyups, each with its own lead
		// and tail.
		keyed = kt.KeyedTime([]int{len(id)}) + kt.KeyedTime([]int{len(raw)})
	}
	if keyed > DatagramMaxKeyed {
		return fmt.Errorf("%w: it would keep the transmitter keyed for %s at %s, over the %s a datagram may",
			ErrDatagramTooLong, keyed.Round(10*time.Millisecond), s.txMode(), DatagramMaxKeyed)
	}
	return nil
}

// datagramRefusal says why a decoded BEACON is not a datagram of this
// revision, or "" when it is one (SPEC §30.15.3). The frame has passed forMe,
// which refuses this station's own source, and unknownCritical.
//
// Each refusal reserves something. A later use of a destination, a session,
// a route or an authentication trailer on this type is then invisible to a
// station of this revision, where delivering it would hand a host content
// under a meaning it does not have.
func datagramRefusal(f *wire.Frame) string {
	switch {
	case !wire.SameCall(f.Dst, datagramDestination):
		return "its destination is not ALL"
	case f.Src == "" || wire.IsBroadcast(f.Src):
		return "its source is not a station"
	case f.Session != 0:
		return "it cites a session"
	case f.Flags&wire.FlagAuth != 0:
		// Without the suite the trailer cannot be split from the content
		// (SPEC §10.5.2), and delivering both would hand the host octets
		// nobody sent as content.
		return "it bears FlagAuth, and this build has no suite to read the trailer with"
	case len(f.Payload) < 2:
		return "it has no kind octet and content"
	case len(f.Payload)-1 > DatagramMaxReceive:
		return "its content is over the receive limit"
	}
	for _, t := range f.Extensions {
		if t.Type == wire.ExtPath {
			// No host line shows a route, and a relay carries any frame type
			// (SPEC §10.10.4): a routed BEACON is delivered nowhere.
			return "it carries a route"
		}
	}
	return ""
}

// handleBeacon hands a received datagram to the host, if a host asked for
// datagrams and the frame is one. It changes no state and transmits nothing
// whatever the frame says, which is what forMe's acceptance of a broadcast
// from anybody rests on.
func (s *Session) handleBeacon(f *wire.Frame) {
	s.mu.Lock()
	on := s.datagramsOn
	s.mu.Unlock()
	if !on {
		// As before datagrams existed: informational, and nothing more.
		return
	}
	if why := datagramRefusal(f); why != "" {
		s.log.Debug("heard a BEACON that is not a datagram: "+why,
			"src", f.Src, "dst", f.Dst, "session", f.Session, "bytes", len(f.Payload))
		return
	}
	d := Datagram{Source: f.Src, Kind: f.Payload[0], Content: append([]byte(nil), f.Payload[1:]...)}
	select {
	case s.datagrams <- d:
		return
	default:
	}
	s.datagramsDropped++
	if s.datagramDropLoggedAt.IsZero() || time.Since(s.datagramDropLoggedAt) >= datagramDropLogEvery {
		s.log.Info("dropped received datagrams: the host is not reading them",
			"dropped", s.datagramsDropped, "from", f.Src, "next_report_after", datagramDropLogEvery)
		s.datagramDropLoggedAt = time.Now()
		s.datagramsDropped = 0
	}
}
