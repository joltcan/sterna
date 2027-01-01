// Package arq carries a reliable session over an unreliable frame service.
//
// It is windowed selective repeat: up to Config.Window frames go out in one
// transmission, the last of them asking for a reply, and the far end answers
// once — with a cumulative acknowledgement when the group arrived intact, or a
// selective reject naming exactly the holes when it did not.
//
// This started as stop-and-wait, one frame acknowledged before the next was
// sent, which was the simplest thing that reliably moved a message. It was
// also the wrong shape for the medium: on a half-duplex radio the turnaround
// costs more than the frame, and paying two of them per frame is most of the
// airtime. The wire format anticipated this from the beginning — Ack has
// always been documented as cumulative, TypeSREJ as a bitmap of what is
// missing, and FlagPoll as the marker for the frame a reply is expected after
// — so none of it needed changing to use them.
//
// Soft combining across retransmissions is still future work, and the block
// structure is kept friendly to it.
package arq

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/wire"
)

// Transceiver is the frame service this layer runs over.
//
// Taking an interface rather than the radio itself is what lets the session be
// driven by a simulated channel: the ARQ state machine is the most bug-prone
// code in the tree and the least pleasant to debug on the air, so it has to be
// exercisable with no hardware at all.
type Transceiver interface {
	// Send transmits one frame, returning once it has left the transmitter.
	Send(ctx context.Context, frame []byte) error
	// Frames yields received frames, already integrity-checked.
	Frames() <-chan []byte
}

// BatchTransceiver is an optional capability: putting several frames on the
// air in one transmission, with one key-up between them all rather than one
// each.
//
// Optional rather than part of Transceiver because the saving is a property of
// a half-duplex radio, not of the link layer. A simulated channel has no
// turnaround to amortise and implements only Send; the window logic above is
// identical either way, and only the airtime differs.
type BatchTransceiver interface {
	SendBatch(ctx context.Context, frames [][]byte) error
}

// PayloadHinter is an optional capability: a transceiver whose preferred frame
// size moves as it walks a mode ladder, while the size it will still accept
// does not.
//
// The session chunks new messages against the preference and keeps every chunk
// it has already numbered legal against the maximum. Without this a station
// that had stepped down to the bottom rung went on cutting frames sized for
// the top, and each one took nine times as long on the air as the length it
// was designed for.
type PayloadHinter interface {
	PayloadHint() (preferred, maximum int)
}

// KeyCounter is an optional capability: a radio that counts the
// transmissions that got as far as keying it.
//
// The session reads it around a general call, so that a call which failed can
// be told apart from one that failed having transmitted nothing (ErrNotKeyed).
// The count must never miss a keyup; one that counts a transmission the
// keyer then failed is correct, since the claim it backs is "nothing went
// out". Without it a failed transmission is never claimed to have been
// silent.
type KeyCounter interface {
	Keyups() uint64
}

// BatchBudget is an optional capability: a radio that enforces a
// transmit-time limit says how many of the next frames fit inside one
// transmission, so the session groups by airtime as well as by count.
//
// Without it the two limits meet the hard way: a window of frames each
// inside the limit adds up to a transmission the radio must refuse, and the
// refusal surfaces mid-session as a dead link when nothing about the channel
// is wrong. Measured on the bench: four QAM16-1/2 frames of 32 blocks came
// to 10.35 s against what was then a 10 s limit, so `-blocks 32` at the
// default window could never move a byte.
//
// Sizes are encoded frame lengths in bytes, oldest first. The answer is how
// many of them, in order, fit one transmission, and it is at least 1 — a
// single frame that cannot fit is a configuration error, refused loudly at
// send time rather than hidden here.
type BatchBudget interface {
	MaxBatch(sizes []int) int
}

// RungBatcher is an optional capability: one transmission whose frames do not
// all go at the current transmit rung. modes[i] names the rung frame i goes
// at, "" for the current one, and a named rung is never above the current
// one. BatchFitsAt reports whether such a group fits one transmission whole.
//
// It exists for two kinds of frame, and only while rate control is on (see
// groupRungs): a group's polled frame, which goes one rung down until the
// current rung has earned a clean run with this peer, and a repeat of a frame
// already lost — reported missing by a reply, or a poll that drew none — which
// goes one rung below where it was lost. Measured on the air 2026-09-29,
// sixteen 2000-byte transfers opening at QAM16-3/4 on a path with no margin
// for it: 41 of 78 frames failed there and none of 54 at QAM16-1/2, on the
// same raw errors. A dead poll draws no reply, and the sender waits out
// AckTimeout per frame of the group — 16 s after four frames. The twelve runs
// in which a poll died took 39-54 s; the four in which none did took 19-26 s.
// A frame repeated at the rung it had failed at failed again on the same
// block: in one direction 57-83% of a frame's error repeated between
// identical copies.
//
// Without the capability every frame goes at the current rung, as before.
type RungBatcher interface {
	SendBatchAt(ctx context.Context, frames [][]byte, modes []string) error
	BatchFitsAt(sizes []int, modes []string) bool
}

// State is the link's connection state.
type State int

const (
	StateIdle State = iota
	StateListening
	StateConnecting
	StateConnected
	StateDisconnecting
)

func (s State) String() string {
	return [...]string{"IDLE", "LISTENING", "CONNECTING", "CONNECTED", "DISCONNECTING"}[s]
}

// EventKind describes something the link wants the host to know about.
type EventKind int

const (
	EventConnected EventKind = iota
	EventDisconnected
	EventData
	EventPending
	EventCancelPending
	// EventCQ reports a general call heard from another station. It is the
	// discovery half of the chat applications: until it is surfaced a client
	// has no way of learning that anybody is out there at all.
	EventCQ
	// EventProbeResult reports a completed probe. It is a typed event: the
	// host interface writes to a line-delimited socket, a probe result is
	// built from octets a stranger transmitted, and the only air-sourced
	// strings an event carries are validated callsigns (Peer, CalledAs, Via:
	// wire.ValidCallsign on decode) and a validated bandwidth token
	// (Bandwidth: validCQBandwidth). Free text must not be added. See
	// Event.Probe.
	EventProbeResult
)

// Event is emitted to the host interface.
type Event struct {
	Kind EventKind
	Peer string
	Data []byte
	// Inbound distinguishes a session the far end opened from one we opened.
	// The host interface reports the two callsigns in call order, so getting
	// this wrong makes clients misroute the session.
	Inbound bool
	// Via names the digipeaters this session runs through, in the order a
	// frame from us traverses them, or nil for a direct session. The host
	// interface reports it in CONNECTED, because a client that cannot see the
	// route cannot tell an operator which path their contact actually took.
	Via []string
	// CalledAs names which of our callsigns the peer used, for hosts that route
	// an inbound session to an application by that name.
	CalledAs string
	// Session is this station's own number for the session, on EventConnected
	// and EventData: what SendIn takes, so that data a host wrote for one
	// station is never sent to another. It never goes on the air and is not
	// the identifier that does, which the calling station chooses and may
	// choose twice.
	Session uint64
	// Probe carries a completed probe's measurement and verdict, on
	// EventProbeResult only. Nil everywhere else. Every field of it is a
	// range-checked number or a token from a closed set — see ProbeResult.
	Probe *ProbeResult
	// Bandwidth is the carrier width a general call advertised, on EventCQ. It
	// is the *calling* station's, not ours: a client decides whether it can
	// work the caller from it, so reporting our own would be worse than
	// reporting nothing. Empty when the call carried a token we could not
	// vouch for.
	Bandwidth string
}

// Config configures the local station.
type Config struct {
	// MyCall identifies this station, and Aliases are additional callsigns it
	// answers to. Clients routinely register several — a node callsign plus one
	// per application — and route an inbound session by which one was called.
	MyCall  string
	Aliases []string
	// Digipeat makes this station forward frames that name it as the next
	// hop of a route. Off by default and deliberately so: repeating other
	// people's traffic keys this operator's transmitter on their behalf, and
	// a station does not start doing that because it was upgraded.
	Digipeat bool
	// IDInterval is the maximum gap between identification transmissions.
	// Licences commonly require identification at least every ten minutes; the
	// default leaves margin. It cannot be disabled.
	IDInterval time.Duration
	// AckTimeout must comfortably exceed one frame plus two radio turnarounds.
	AckTimeout time.Duration
	// Retries is how many times a CONNECT is repeated before the call fails,
	// Retries+1 attempts in all. A data group is bounded by time rather than
	// by count: its first attempt's cost times Retries, then one final attempt
	// (sendChunks). That attempt drops to the calling rung when Adapt has a
	// ladder above it to drop from, and otherwise goes out at the mode the
	// group already holds. So the repeats a group gets are only near this
	// number and depend on what each attempt costs.
	Retries int
	// MaxPayload is the largest chunk of host data carried in one frame.
	MaxPayload int
	// Window is how many frames may be outstanding before the sender stops and
	// waits to be acknowledged.
	//
	// One is stop-and-wait, which is what this was: every frame paid a full
	// radio turnaround and produced an acknowledgement that had to be acquired
	// on its own. The wire format was designed for more than that from the
	// start — Ack is documented as cumulative, TypeSREJ carries a bitmap of
	// what is missing, and FlagPoll marks the frame a reply is expected after.
	// None of it was used.
	Window int
	// Adapt lets the session walk the modem's mode ladder on its own retry
	// statistics — stepping down when first-try frame success falls under
	// the measured ~85-90% crossover or a transmission draws no reply at
	// all, and probing back up after a clean run. It does nothing on a
	// Transceiver without a mode ladder.
	//
	// It was off until it had been proven on the bench, because an
	// adaptation that has only ever been simulated is a hypothesis rather
	// than a feature. Proven 2026-08-07, five runs at blocks=32: with a
	// ceiling the channel could carry it cost nothing, and with a ceiling it
	// could not it roughly doubled goodput — 125 and 142 B/s against 61.
	// cmd/sterna turns it on by default; this field stays off in the zero
	// value so a Config built by hand keeps the mode it was given.
	Adapt bool
	// AnswerProbes lets this station answer a probe from a station it has
	// never heard of, which means transmitting unattended and indefinitely to
	// anyone who learns the callsign. Off in the zero value and off by default
	// in cmd/sterna: explicit opt-in costs one flag, and every other layer of
	// the rate limit is worth less than the operator having chosen this one.
	AnswerProbes bool
	// ProbeBudget is the global answer rate, one answer per interval across
	// all callers. Zero means probe.DefaultBudget.
	ProbeBudget time.Duration
}

// DefaultConfig returns sane settings for the bring-up waveform.
func DefaultConfig() Config {
	return Config{
		IDInterval: 9 * time.Minute,
		AckTimeout: 4 * time.Second,
		Retries:    5,
		MaxPayload: 128,
		// Four is Dire Wolf's AX.25 default for modulo-8 sequencing, and a
		// sensible place to start for the same reason: it is enough to hide
		// most of the turnaround cost without putting so much on the air that
		// one bad transmission loses a lot of work.
		Window: 4,
	}
}

var ErrNotConnected = errors.New("arq: not connected")

// Session drives one half-duplex link.
//
// Everything runs on a single goroutine. On a half-duplex radio the station can
// only do one thing at a time anyway, so a serial event loop matches the
// hardware and removes a whole class of races.
type Session struct {
	cfg Config
	tx  Transceiver

	// abandon is what AbandonCall cancels, replacing it with a fresh one in
	// the same step. A call or a probe takes the one current when it is
	// requested and ends when that is cancelled, so AbandonCall reaches every
	// call and probe requested before it, running or still waiting for the
	// run loop, and none requested after. It used to cancel only a call the
	// run loop had started: one queued behind anything else went on to run
	// in full for a client that had gone, and a probe could not be stopped
	// at all. Guarded by mu; see abandonment.
	abandon    context.Context
	abandonNow context.CancelFunc

	events chan Event
	// eventsOwed is a session's end or beginning, or both, that found no room
	// in events, oldest first: see emit. The run loop's alone.
	eventsOwed []Event
	requests   chan request
	// stopped is closed as Run returns: nothing takes a request after that,
	// so one still waiting to be handed over is answered instead of left to
	// its timeout (see notTakenUp).
	stopped chan struct{}
	// failed is what Run ended on when that was a failure and not a stop:
	// nil when its context was cancelled. Written once, before stopped is
	// closed, and read only after it, so the close is what guards it.
	failed error
	log    *slog.Logger
	rate   *rater // nil unless Config.Adapt found a mode ladder to walk
	// heardLog registers every station a decoded frame has named as its
	// source, ours excluded. It guards itself — see heard.go.
	heardLog heardLog
	// responder is the probe answering policy and caller the probe asking
	// policy. Both guard themselves, because the host interface reconfigures
	// them from its own goroutine while the run loop consults them.
	responder *probe.Responder
	caller    *probe.Caller
	// probeWait and probeDeadline are the caller's timings. They are fields
	// rather than the constants they are initialised from so that a test can
	// exercise the retry loop without spending a minute of wall clock per
	// assertion — and they are unexported so an operator cannot shorten the
	// deadline into a retry storm from the command socket.
	probeWait     time.Duration
	probeDeadline time.Duration
	// requestWait is how long a request waits for the run loop to take it up
	// before it is given back unrun, two minutes. A field for the same
	// reason: a test of what such a request is answered with cannot wait
	// two minutes, and no operator setting reaches it.
	requestWait time.Duration
	// timerCheck is how often the run loop looks at its timers:
	// idCheckInterval, and a field only so a test can see the run loop reach
	// them without waiting thirty seconds for each look. Nothing else reads
	// it: peerGoneAfter and the floor on beacons keep to the constant.
	timerCheck time.Duration

	mu       sync.Mutex
	state    State
	peer     string
	calledAs string
	// path is the digipeater route this session runs over, empty for a
	// direct one. Every addressed frame of a routed session carries it: a
	// relay has to see the route on the acknowledgements too, or the reply
	// half of the session has no way home.
	path   wire.Path
	listen bool
	sessID uint32
	// sessNo counts the sessions this station has been in. sessID is the
	// calling station's to choose, and two sessions can have the same one;
	// see sessionRef.
	sessNo uint64
	// answered says which end of the session this station is: true when it
	// took the session identifier from the far station's CONNECT, false when
	// it made the call. The two ends of a session always differ in it, which
	// is the one thing retryBackoff needs to keep them apart.
	answered bool
	// unheard counts the data transmissions this station has made since it
	// last received a frame of the session: the round of an exchange in
	// which neither end is hearing the other, which is what retryBackoff
	// has to keep the two ends apart in.
	unheard int
	// askedAt is when this station last finished transmitting a selective
	// reject that nothing has been heard since, and zero otherwise: the
	// frames it asked for are then on their way (answerDue).
	askedAt time.Time
	lastID  uint32 // retained so a late teardown for the previous session can be answered
	// lastPath is the route that session ran over, retained with lastID so
	// the answer to a late teardown can go home by it: the path itself is
	// cleared when the session ends.
	lastPath wire.Path
	txSeq    uint16
	// txSent is the highest DATA sequence number this session has handed to
	// the transmitter, 0 before the first. txSeq is not that: Send reserves a
	// whole message's numbers before its first frame goes out, so txSeq runs
	// ahead of the air by everything still waiting its turn. txSent is what
	// an acknowledgement's Ack is checked against (acksUnsent, applyAck). A
	// SREJ's bitmap has a tighter bound, the poll it answers. It restarts
	// with the sequence space.
	txSent  uint16
	pending map[uint16][]byte // received out of order, waiting for the gap before them
	rxSeq   uint16
	// peerAck is the highest cumulative acknowledgement the far end has
	// piggybacked on data of its own, and peerAckSet says whether it has sent
	// any at all this session. Every session frame carries the field —
	// encodeSession has always stamped it — but until now only the dedicated
	// ACK and SREJ frames were read, so on a link carrying traffic in both
	// directions the sender ignored a station telling it, on every frame,
	// exactly what it had received.
	//
	// It must be cleared with the sequence numbers it refers to. A value
	// carried into a new session would acknowledge frames that session has
	// not sent, and the transfer would finish believing itself complete.
	//
	// And it is kept for one group only (forgetPeerAck): the numbers move on
	// while a value nobody renews stands still, and past half the number
	// space the comparison reads it as ahead.
	peerAck    uint16
	peerAckSet bool
	stale      int // consecutive already-delivered frames; see staleBeforeStepDown
	// leadFor is the lead-in each peer's radio was learned to need, by
	// callKey; see LeadStretcher. It outlives sessions, so a station calling
	// again does not rediscover its turnaround on its budget, and it is
	// bounded (leadCap).
	leadFor  leadMemory
	lead     leadEvidence
	lastIDAt time.Time
	// txSinceID says something has gone on the air since this station last
	// identified; see identifyIfOwed. Set by every way out (send, sendGroup,
	// sendGroupAt, transmitBuilt) and cleared by markIdentified.
	txSinceID bool
	// idOwed says a call or a session ended with txSinceID set: what
	// identifies the end of it could not be sent then, and is due at the
	// first moment the channel allows. Cleared by markIdentified.
	idOwed bool
	// lastHeard is when a frame from the far end last arrived, or when the
	// session opened if none has since (sessionOpened). A connected
	// station identifies on a timer, so a peer that has gone silent for
	// several of its own identification intervals is not quiet, it is gone.
	lastHeard time.Time
	outbound  int
	// peerCall is a call in the peer's name that the peer is being asked
	// about; see peerIsBack.
	peerCall peerCall
	// held is what the relay took off the receive channel while assembling
	// a transmission and was not named to carry, oldest first. The run loop
	// handles it before anything still waiting on the channel, which arrived
	// later; see collectRepeats.
	held [][]byte
	// answerAir bounds the refusals a stranger can draw (airBudget,
	// mayAnswer), callerAir what is sent for the calls this station takes, and
	// denialAir its denials of calls in its name (denyCall); with a count
	// and a time for the log as below.
	answerAir       airBudget
	callerAir       airBudget
	denialAir       airBudget
	answersHeldBack int
	answersHeldAt   time.Time
	// relayAir bounds what this station repeats for others (airBudget).
	// relayHeldBack counts the frames it has held back since that was last
	// logged, at relayHeldAt. All three are the run loop's alone.
	relayAir      airBudget
	relayHeldBack int
	relayHeldAt   time.Time
	// versionWarnedAt is when a frame of another protocol version was last
	// reported at Warn; see reportedVersion. Touched only by the run loop.
	versionWarnedAt time.Time

	// Unconnected datagrams; see datagram.go. datagramGate guards itself.
	// datagramsOn is the host's opt-in, under mu. datagrams is the receive
	// lane. The drop count and its log time are the run loop's alone.
	// datagramTakeUp is a field for the reason requestWait is one.
	datagramGate         datagramGate
	datagramsOn          bool
	datagrams            chan Datagram
	datagramsDropped     int
	datagramDropLoggedAt time.Time
	datagramTakeUp       time.Duration
}

type request struct {
	kind string
	arg  string
	data []byte
	// via is the digipeater path a connect request asked for, empty for a
	// direct call. It rides on the request rather than on the Session so a
	// call that is refused leaves no route behind for the next one.
	via   []string
	reply chan error
	// out carries a probe's result back to the requesting goroutine. Written
	// by the handler before the reply is sent, which is what orders the two.
	out *ProbeOutcome
	// stop ends a call or a probe: the requester's context, or AbandonCall.
	// Done before the run loop takes the request up, the request is answered
	// without transmitting anything. Nil for every other request.
	stop context.Context
	// sess is the session a send was handed over in; see SendIn.
	sess uint64
}

// New creates a session.
func New(cfg Config, tx Transceiver) (*Session, error) {
	cfg.MyCall = strings.TrimSpace(cfg.MyCall)
	if err := wire.ValidCallsign(cfg.MyCall); err != nil {
		return nil, fmt.Errorf("arq: MYCALL must be set before the station may transmit: %w", err)
	}
	if err := notBroadcast(cfg.MyCall); err != nil {
		return nil, err
	}
	for i, a := range cfg.Aliases {
		cfg.Aliases[i] = strings.TrimSpace(a)
		if err := wire.ValidCallsign(cfg.Aliases[i]); err != nil {
			return nil, fmt.Errorf("arq: alias %q: %w", a, err)
		}
		if err := notBroadcast(cfg.Aliases[i]); err != nil {
			return nil, err
		}
	}
	if cfg.IDInterval <= 0 || cfg.IDInterval > maxIDInterval {
		// Refuse to run outside the regulatory envelope rather than silently
		// accepting a configuration that would put the operator in the wrong.
		cfg.IDInterval = 9 * time.Minute
	}
	if cfg.MaxPayload <= 0 {
		cfg.MaxPayload = 128
	}
	s := &Session{
		cfg:      cfg,
		tx:       tx,
		events:   make(chan Event, 64),
		requests: make(chan request),
		stopped:  make(chan struct{}),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		responder: probe.NewResponder(probe.ResponderConfig{
			Answering: cfg.AnswerProbes,
			Budget:    cfg.ProbeBudget,
		}),
		caller:        probe.NewCaller(nil),
		probeWait:     probe.NominalWait,
		probeDeadline: probe.HardDeadline,
		requestWait:   120 * time.Second,
		timerCheck:    idCheckInterval,

		answerAir: newAirBudget(answerAirCapacity, answerAirRefill),
		callerAir: newAirBudget(callerAirCapacity, callerAirRefill),
		denialAir: newAirBudget(callerAirCapacity, callerAirRefill),
		relayAir:  newAirBudget(relayAirCapacity, relayAirRefill),

		datagramGate:   datagramGate{now: time.Now},
		datagrams:      make(chan Datagram, datagramQueue),
		datagramTakeUp: datagramTakeUp,
	}
	if cfg.Adapt {
		if st, ok := tx.(ModeStepper); ok && st.TxMode() != "" {
			s.rate = newRater(st)
		}
	}
	return s, nil
}

// SetLogger routes the session's diagnostics to l. Frame-level activity is
// logged at debug level: when a link will not come up, the operator's first
// question is "did anything arrive at all, and if so, why was it ignored" —
// and without these lines a mistyped callsign is indistinguishable from a
// broken audio path.
func (s *Session) SetLogger(l *slog.Logger) {
	if l != nil {
		s.log = l
	}
}

// criticalExtensionsImplemented lists the critical extension types this
// build understands: ExtPath alone. Any other critical extension on a frame
// addressed to this station comes from a station speaking something this
// build does not, and the frame is not acted on (SPEC §10.10.2): a CONNECT is
// refused with ReasonUnsupportedCritical, and anything else is dropped (see
// unknownCritical). A future suite adds its type here in the same commit that
// implements it, and both stop being reachable for it.
var criticalExtensionsImplemented = map[uint8]bool{
	// Registered in the same commit that acts on it, as the note above
	// requires: a connect carrying a route is now answered along that route
	// reversed, and one still in transit is left alone rather than answered.
	// Before this, a path frame was refused with ReasonUnsupportedCritical —
	// which was the correct behaviour while nothing could honour a route.
	wire.ExtPath: true,
}

// route names this session's digipeaters, or nil when it is direct.
func (s *Session) route() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.path.Hops) == 0 {
		return nil
	}
	return append([]string(nil), s.path.Hops...)
}

// reversePath turns an inbound route into the one an answer travels. The hops
// are walked back in the opposite order, starting again at the beginning:
// A -> D1 -> D2 -> B becomes B -> D2 -> D1 -> A.
func reversePath(p wire.Path) wire.Path {
	out := wire.Path{Hops: make([]string, 0, len(p.Hops))}
	for i := len(p.Hops) - 1; i >= 0; i-- {
		out.Hops = append(out.Hops, p.Hops[i])
	}
	return out
}

// newSessionID draws an unpredictable session identifier.
//
// This must come from a cryptographic source even though the identifier is not
// a secret: until frames are authenticated it is the only thing distinguishing
// our peer's traffic from a stranger's, so one an attacker can predict is one
// an attacker can inject against.
func newSessionID() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("arq: no entropy available for a session id: " + err.Error())
	}
	id := binary.BigEndian.Uint32(b[:])
	if id == 0 {
		id = 1 // zero means "no session"
	}
	return id
}

// Events returns the host-facing event stream.
func (s *Session) Events() <-chan Event { return s.events }

// State reports the current link state.
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Peer reports the far station's callsign, if connected.
func (s *Session) Peer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peer
}

// CalledAs reports which of our callsigns the peer used to reach us.
func (s *Session) CalledAs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calledAs == "" {
		return s.cfg.MyCall
	}
	return s.calledAs
}

// SetCallsigns replaces the station's identifiers. Clients set these at runtime
// over the host interface, so they cannot be fixed at construction. A refused
// set changes nothing.
func (s *Session) SetCallsigns(mycall string, aliases ...string) error {
	mycall = strings.TrimSpace(mycall)
	if err := wire.ValidCallsign(mycall); err != nil {
		return err
	}
	if err := notBroadcast(mycall); err != nil {
		return err
	}
	clean := make([]string, 0, len(aliases))
	for _, a := range aliases {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if err := wire.ValidCallsign(a); err != nil {
			return err
		}
		if err := notBroadcast(a); err != nil {
			return err
		}
		clean = append(clean, a)
	}
	s.mu.Lock()
	s.cfg.MyCall, s.cfg.Aliases = mycall, clean
	s.mu.Unlock()
	return nil
}

// notBroadcast refuses a broadcast name (wire.IsBroadcast) as one of this
// station's own identifiers, in New and SetCallsigns, which every way of
// setting them passes, so no caller of the library can miss it. Only -mycall
// used to refuse one: a client's MYCALL CQ was taken, and so was an alias.
//
// Identification is the station's callsign in clear text, and CQ or ALL
// names every station and so identifies none. Answering to one does not work
// either: forMe takes a frame addressed to CQ or ALL as a broadcast, and lets
// only identification, beacons and general calls in that way, so a station
// called CQ could never be called, and the CONNACK answering its own call
// would be refused unheard.
func notBroadcast(call string) error {
	if wire.IsBroadcast(call) {
		return fmt.Errorf("arq: %s is a broadcast name, not a station: it cannot be this station's callsign or alias", call)
	}
	return nil
}

// Outbound reports how many bytes are still queued for transmission.
func (s *Session) Outbound() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outbound
}

func (s *Session) setState(st State, peer string) {
	s.mu.Lock()
	s.state, s.peer = st, peer
	s.mu.Unlock()
}

// sessionOpened makes the station connected to peer, and starts the count of
// the peer's silence there (dropIfPeerHasGone). Every way a session comes up
// ends here: a call answered, a call of our own answered, and the call
// answered by the station that lost a crossed one.
//
// The count used to start at the first frame heard while connected, and
// opening a session is not one. Until that frame there was nothing to compare
// against, and the backstop does nothing then: a station that answered one
// CONNECT and never heard another frame stayed connected for good, refusing
// every other caller busy and identifying on its timer, and one CONNECT under
// any callsign is all that takes. The time was not cleared when a session
// ended either, so a session opened later than the backstop's limit after the
// previous one's last frame was dropped at the next tick, before its peer
// was obliged to have sent anything.
//
// It returns this station's number for the session, for the event that
// announces it.
func (s *Session) sessionOpened(peer string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state, s.peer = StateConnected, peer
	s.lastHeard = time.Now()
	s.peerCall = peerCall{}
	s.sessNo++
	return s.sessNo
}

// Standing is what a station does unattended, as it stands at the moment it
// is asked: the callsign it identifies with, and whether it answers calls,
// answers probes and relays for others.
type Standing struct {
	MyCall       string
	Listening    bool
	AnswerProbes bool
	Digipeat     bool
}

// Standing reads those back from the session. It is there so that what a
// station says of itself at startup is what it was made, not what it was
// asked to be: a log line built from the flags agrees with the flags
// whatever the session was then given.
func (s *Session) Standing() Standing {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Standing{
		MyCall:       s.cfg.MyCall,
		Listening:    s.listen,
		AnswerProbes: s.responder.Answering(),
		Digipeat:     s.cfg.Digipeat,
	}
}

// idleState is the state with no session: listening, when the station answers
// calls. Called with s.mu held.
func (s *Session) idleState() State {
	if s.listen {
		return StateListening
	}
	return StateIdle
}

// failCall returns the station to where a failed call found it, with no
// session and no route.
//
// Listening, if it was: a call out does not withdraw the offer to answer, and
// reporting idle told the host otherwise. The route goes with the call, or the
// next identification sent outside a session carries it and the relay the
// call never got through repeats it.
func (s *Session) failCall() {
	s.mu.Lock()
	s.state, s.peer = s.idleState(), ""
	s.sessID, s.path = 0, wire.Path{}
	// The identification follows, and is owed until it has gone (endCall).
	s.idOwed = s.txSinceID
	s.mu.Unlock()
	s.restoreLead()
}

func (s *Session) myCall() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.MyCall
}

// callsigns returns every identifier this station answers to.
func (s *Session) callsigns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, 1+len(s.cfg.Aliases))
	out = append(out, s.cfg.MyCall)
	out = append(out, s.cfg.Aliases...)
	return out
}

// Run drives the link until ctx is cancelled.
//
// Once ctx is cancelled nothing else is acted on: the shutdown below is the
// last thing this station does. A select with several cases ready picks one
// at random, so a frame or a host request ready in the same moment as the
// cancellation was often handled first, and the radio refuses every
// transmission on a cancelled context. A peer's DISC was then answered with
// an identification and DISCACK that never went out, and the session closed
// in silence. A Disconnect the TNC queued as shutdown closed its client sent
// a DISC that never went out either, and closed the session behind an
// identification alone, so the far end was never told and the shutdown found
// no session left to end.
func (s *Session) Run(ctx context.Context) error {
	idTicker := time.NewTicker(s.timerCheck)
	defer idTicker.Stop()
	defer close(s.events)
	defer close(s.stopped)

	for {
		if ctx.Err() != nil {
			s.shutdown(ctx)
			return nil
		}
		if raw, ok := s.takeHeld(); ok {
			s.handleIncoming(ctx, raw)
			continue
		}
		owedTo, owed := s.nextOwed()
		select {
		case <-ctx.Done():
			// The top of the loop ends it.

		case owedTo <- owed:
			s.eventsOwed = s.eventsOwed[1:]

		case raw, ok := <-s.tx.Frames():
			if !ok {
				s.failed = ErrReceiverStopped
				return s.failed
			}
			if ctx.Err() == nil {
				s.handleIncoming(ctx, raw)
			}

		case req := <-s.requests:
			req.reply <- s.answer(ctx, req)

		case <-idTicker.C:
			if ctx.Err() == nil {
				s.dropIfPeerHasGone(ctx)
				s.maybeIdentify(ctx)
			}
		}
	}
}

// answer runs a request the run loop has taken up, unless the station was
// told to stop in the meantime: the select that took the request may have had
// the cancellation ready beside it. Such a request is not run, so nothing was
// transmitted for it, and it is answered as the cancellation it is.
func (s *Session) answer(ctx context.Context, req request) error {
	if err := ctx.Err(); err != nil {
		return notKeyed(err)
	}
	return s.handleRequest(ctx, req)
}

// shutdown ends a session still up as the station stops: one transmission,
// the identification and the DISC, under the callsign the station has now.
//
// It needs its own deadline: the cancelled context would refuse the
// transmission, leaving the far end waiting on a station that has actually
// gone. At the calling rung, as every frame of a teardown goes (see
// disconnect): nothing will repeat this one. With the identification ahead of
// the DISC in the same transmission, because this is the end of the
// communication and nothing else will be sent to identify it.
//
// A station with no session identifies on its way out if anything has gone on
// the air since it last did: its timer, which would have, stops with it.
func (s *Session) shutdown(ctx context.Context) {
	if s.State() != StateConnected {
		s.identifyIfOwed(ctx)
		return
	}
	bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), farewellWait)
	defer cancel()
	if err := s.atTheCallingRung(func() error {
		return s.sendIdentified(bye, wire.TypeDisc, s.Peer(), wire.ReasonNormal, nil, false)
	}); err != nil {
		s.log.Info("could not send the DISC as the station stopped", "peer", s.Peer(), "err", err)
	}
}

// SetListen enables or disables answering incoming connections.
func (s *Session) SetListen(on bool) {
	s.mu.Lock()
	s.listen = on
	if on && s.state == StateIdle {
		s.state = StateListening
	} else if !on && s.state == StateListening {
		s.state = StateIdle
	}
	s.mu.Unlock()
}

// Connect opens a session to dst, optionally through a digipeater path.
//
// Variadic so a direct call reads exactly as it always did: the overwhelming
// majority of calls have no path, and a route is the exception that has to
// say so.
func (s *Session) Connect(dst string, via ...string) error {
	return s.ConnectContext(context.Background(), dst, via...)
}

// ConnectContext is Connect for a call that ctx can withdraw, as AbandonCall
// can: cancelled before the run loop takes the call up, it returns without
// anything transmitted, and cancelled during it, the call stops before its
// next transmission.
//
// It exists for a requester that decides to call on one goroutine and makes
// the call on another, as the host interface does. AbandonCall reaches only a
// call already requested, so an AbandonCall made between that decision and
// the request would miss the call it was meant for; a context made with the
// decision has no such gap.
func (s *Session) ConnectContext(ctx context.Context, dst string, via ...string) error {
	// Refused here rather than in connect() below, because this is a mistake
	// in the request and not a decision the session has to be running to
	// make. It is reachable, not theoretical: a station that hears its own
	// transmission through capture latency answers its own CONNECT, reaches
	// StateConnected against itself, and Send then reports success having
	// handed the payload back to its own application.
	for _, mine := range s.callsigns() {
		if wire.SameCall(dst, mine) {
			return fmt.Errorf("arq: %s is this station; a station cannot call itself", dst)
		}
	}
	stop, release := s.abandonment(ctx)
	defer release()
	reply := make(chan error, 1)
	select {
	case s.requests <- request{kind: "connect", arg: dst, via: via, reply: reply, stop: stop}:
		return <-reply
	case <-stop.Done():
		return abandonedEarly("call to "+dst, stop)
	case <-s.stopped:
		return s.notTakenUp("call to " + dst)
	case <-time.After(s.requestWait):
		return fmt.Errorf("arq: connect request timed out")
	}
}

// AbandonCall stops every call and probe requested before it: one in flight
// before its next transmission, and one still waiting for the run loop
// without transmitting at all. A call or probe requested after it is not
// touched. No-op when there is none.
//
// The host interface used it when the client that asked for a call had gone:
// a CONNECT retransmits for its whole budget, and keeping the transmitter
// keyed for a client that has vanished is the orphaned-session failure the
// host-loss teardown exists to prevent. It runs from another goroutine than
// the run loop, which may be busy inside the very call, so it cancels through
// a context rather than the request channel (see abandon). It used to reach
// only a call already started, so a call queued behind anything else the run
// loop was doing ran in full afterwards, and a probe could not be stopped at
// all.
//
// A call that has already given way to a session — the called station's
// crossed call, answered — is not undone: that is a session, and it ends
// through Disconnect with a DISC (see callGaveWay).
func (s *Session) AbandonCall() {
	s.mu.Lock()
	cancel := s.abandonNow
	s.abandon, s.abandonNow = context.WithCancel(context.Background())
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// abandonment returns the context a call or probe runs under: done when ctx
// is, or when AbandonCall is next called. release frees it, and must be
// called once the request has returned.
func (s *Session) abandonment(ctx context.Context) (context.Context, func()) {
	s.mu.Lock()
	if s.abandon == nil {
		s.abandon, s.abandonNow = context.WithCancel(context.Background())
	}
	abandon := s.abandon
	s.mu.Unlock()
	stop, cancel := context.WithCancel(ctx)
	unlink := context.AfterFunc(abandon, cancel)
	return stop, func() { unlink(); cancel() }
}

// abandonedEarly is the outcome of a call or probe withdrawn before it
// transmitted anything. It wraps the context's error, so a requester can
// tell it from a failure with errors.Is(err, context.Canceled).
func abandonedEarly(what string, stop context.Context) error { //nolint:revive // stop withdraws the request and is not the context the work runs under
	return fmt.Errorf("arq: %s abandoned before it started: %w", what, stop.Err())
}

// Disconnect closes the current session, letting queued data drain first.
func (s *Session) Disconnect() error { return s.do("disconnect", "", nil) }

// Abort drops the session without a teardown: queued data is discarded and
// no DISC is sent. The far end is left to time out, which is the point — it
// is the escape hatch for when the channel has become unusable.
//
// It identifies first, once and best effort, when anything has gone on the
// air since this station last identified, exactly as a session that ends
// because the link was lost does (see identifyIfOwed): identification at the
// end of a communication is not the host's to switch off, and an abort is
// the host's way of losing the link. So the session ends, and
// EventDisconnected is emitted, only after that identification has gone or
// been given up on: up to farewellWait of carrier sense, and its airtime,
// during which the run loop serves nothing else. An abort with nothing owed
// transmits nothing and ends the session at once.
func (s *Session) Abort() error { return s.do("abort", "", nil) }

// Send queues host data for transmission in the session that is up now. See
// SendIn.
func (s *Session) Send(data []byte) error {
	s.mu.Lock()
	no := s.sessNo
	s.mu.Unlock()
	return s.request(request{kind: "send", data: data, sess: no})
}

// SendIn queues host data for transmission in one session, the one
// EventConnected numbered no, and in no other: with any other session up, or
// none, it returns ErrNotConnected and nothing is transmitted.
//
// A send waits its turn behind whatever the run loop is doing, and what the
// run loop does can end the session and open the next. A send that named no
// session was then carried in the new one, to a station it was not written
// for (H-3 of the 2026-12-28 security review: a DISC and another station's
// CONNECT while the first part of a host's write waited for its
// acknowledgement, and the rest of the write went to the second station).
func (s *Session) SendIn(no uint64, data []byte) error {
	if !s.inSessionNo(no) {
		// Answered here rather than by the run loop, which may be busy for
		// a long time, and nothing it does can bring that session back. A
		// station that has stopped says that instead, as every request does.
		select {
		case <-s.stopped:
			return notKeyed(s.notTakenUp("send request"))
		default:
			return ErrNotConnected
		}
	}
	return s.request(request{kind: "send", data: data, sess: no})
}

// inSessionNo reports whether the station is connected in the session this
// station numbered no. Sessions are numbered from 1, so 0 matches none.
func (s *Session) inSessionNo(no uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == StateConnected && s.sessNo == no
}

// SendCQ transmits a general call announcing that this station is here and
// what carrier it is running.
//
// bandwidth is the token the call advertises and it must describe the waveform
// actually going out — the host interface takes it from the modem's profile
// rather than from whatever the client asked for, because a CQ advertising a
// width the transmitter cannot produce attracts callers that then cannot be
// worked.
//
// An error that is ErrNotKeyed says more than that the call failed: this
// station transmitted nothing for it, neither the call nor the identification
// in front of it.
func (s *Session) SendCQ(bandwidth string) error { return s.do("cq", bandwidth, nil) }

// ErrNotKeyed marks a request that failed without this station transmitting
// anything for it: test with errors.Is. It is claimed only where that is
// known. The request was never taken up, or was refused before any frame was
// handed to the transceiver, or the transceiver counts its keyups (KeyCounter)
// and the count did not move. A failure without it may have transmitted or
// may not.
//
// The host interface reads it for the general call, whose minimum interval
// exists to bound airtime and so must not be started by a call that used
// none, and the datagram's gate reads it for the same reason (datagram.go).
// The general call, the datagram and the requests the run loop never ran
// carry it today.
var ErrNotKeyed = errors.New("arq: nothing was transmitted")

// notKeyedError is err, marked ErrNotKeyed. It reads as err reads and unwraps
// to it, so a requester that already tells a cancellation from a failure with
// errors.Is still does, and no log line changes.
type notKeyedError struct{ err error }

func (e *notKeyedError) Error() string        { return e.err.Error() }
func (e *notKeyedError) Unwrap() error        { return e.err }
func (e *notKeyedError) Is(target error) bool { return target == ErrNotKeyed }

func notKeyed(err error) error {
	if err == nil {
		return nil
	}
	return &notKeyedError{err}
}

func (s *Session) do(kind, arg string, data []byte) error {
	return s.request(request{kind: kind, arg: arg, data: data})
}

func (s *Session) request(req request) error {
	reply := make(chan error, 1)
	req.reply = reply
	select {
	case s.requests <- req:
		return <-reply
	case <-s.stopped:
		return notKeyed(s.notTakenUp(req.kind + " request"))
	case <-time.After(s.requestWait):
		// Never handed over, so nothing was transmitted for it and nothing
		// will be: the queue has no buffer, and this arm is taken instead
		// of the send, not after it.
		return notKeyed(fmt.Errorf("arq: %s request timed out", req.kind))
	}
}

// errStopped is what a request gets when the station was stopped before the
// run loop took it up. It is context.Canceled underneath, which is what the
// same request is answered with when the loop takes it up after its
// cancellation (Run), so a requester tells both from a failure the same way;
// the host interface does, for the Disconnect it queues as its client goes.
var errStopped = fmt.Errorf("the station has stopped: %w", context.Canceled)

// ErrReceiverStopped is what Run returns when the transceiver's frame channel
// closes under it. It says only that: why the receiver stopped is the
// transceiver's to say, and a program that runs a station asks it (the modem
// asks its radio whether the audio capture ended) so that what it reports
// names the cause and not this layer.
var ErrReceiverStopped = errors.New("arq: receiver stopped")

// notTakenUp is the outcome of a request the run loop ended without taking.
// Only called once stopped is closed.
//
// Without it the request waited out the 120 s below with nothing left to take
// it, and a program embedding the server saw a disconnect fail two minutes
// after a shutdown that had ended the session properly (Run's shutdown sends
// the identification and the DISC itself).
//
// It is a cancellation only where the run loop was cancelled. A loop that
// ended because its receiver did ran no shutdown: a session still up got no
// identification and no DISC. Reported as a cancellation, that reached the
// host interface as a session the link layer was closing itself, and it
// logged nothing an operator would see. So that exit is reported as the
// failure it ended on, with no context.Canceled in the chain.
func (s *Session) notTakenUp(what string) error {
	if s.failed != nil {
		return fmt.Errorf("arq: %s not taken up: the station is no longer running: %w", what, s.failed)
	}
	return fmt.Errorf("arq: %s not taken up: %w", what, errStopped)
}

// doProbe is do for the one request that returns more than an error, and that
// can be withdrawn as a call can.
func (s *Session) doProbe(ctx context.Context, dst string, out *ProbeOutcome) error {
	stop, release := s.abandonment(ctx)
	defer release()
	reply := make(chan error, 1)
	select {
	case s.requests <- request{kind: "probe", arg: dst, reply: reply, out: out, stop: stop}:
		return <-reply
	case <-stop.Done():
		return abandonedEarly("probe of "+dst, stop)
	case <-s.stopped:
		return s.notTakenUp("probe of " + dst)
	case <-time.After(s.requestWait):
		return fmt.Errorf("arq: probe request timed out")
	}
}

func (s *Session) handleRequest(ctx context.Context, req request) error {
	stop := req.stop
	if stop == nil {
		stop = context.Background()
	}
	switch req.kind {
	case "connect":
		return s.connect(ctx, req.arg, req.via, stop)
	case "disconnect":
		return s.disconnect(ctx)
	case "abort":
		return s.abort(ctx)
	case "send":
		// Asked again now that its turn has come: see SendIn.
		if !s.inSessionNo(req.sess) {
			return ErrNotConnected
		}
		return s.sendData(ctx, req.data)
	case "cq":
		return s.sendCQ(ctx, req.arg)
	case "datagram":
		return s.sendDatagram(ctx, req.data)
	case "probe":
		return s.probe(ctx, req.arg, req.out, stop)
	default:
		return fmt.Errorf("arq: unknown request %q", req.kind)
	}
}

// connect makes a call. stop withdraws it: done before it starts, nothing is
// transmitted; done during it, it ends before its next transmission.
func (s *Session) connect(ctx context.Context, dst string, via []string, stop context.Context) error { //nolint:revive // stop withdraws the request and is not the context the work runs under
	// Withdrawn while it waited for its turn: a call queued behind a
	// general call, an identification or a frame being answered, whose
	// client has gone or sent ABORT.
	if stop.Err() != nil {
		return abandonedEarly("call to "+dst, stop)
	}
	dst = strings.TrimSpace(dst)
	if err := wire.ValidCallsign(dst); err != nil {
		return err
	}
	// The route is checked before the session id is minted, so a path this
	// build cannot carry fails as a refused request rather than as a call
	// that goes out and is never answered.
	var path wire.Path
	if len(via) > 0 {
		path = wire.Path{Hops: append([]string(nil), via...)}
		if err := path.Validate(); err != nil {
			return err
		}
		for _, h := range path.Hops {
			if wire.SameCall(h, dst) {
				return fmt.Errorf("arq: %s is both the destination and a hop in the path", h)
			}
			// Against every callsign this station answers to, not just the
			// primary: a path that routes through one of our own aliases is
			// still a loop through us, and checking only myCall() let an
			// alias-named hop through both this guard and Connect's self-check.
			for _, mine := range s.callsigns() {
				if wire.SameCall(h, mine) {
					return fmt.Errorf("arq: this station is a hop in its own path")
				}
			}
		}
	}
	if s.State() == StateConnected {
		if wire.SameCall(s.Peer(), dst) {
			// Already talking to the very station we were asked to call, so
			// the caller has what it wanted and this is not a failure. The
			// race is real rather than theoretical: two stations calling each
			// other at once, the peer's CONNECT landing in the moment between
			// a host asking for a call and this check running. The retry loop
			// below already treats arriving-at-connected as success once a
			// call is in flight; refusing it here and accepting it there
			// would make the answer depend on which microsecond the frame
			// arrived in.
			return nil
		}
		return fmt.Errorf("arq: already connected to %s", s.Peer())
	}
	s.mu.Lock()
	s.sessID, s.answered = newSessionID(), false
	s.txSeq, s.txSent, s.rxSeq = 0, 0, 0
	s.unheard, s.askedAt, s.stale = 0, time.Time{}, 0
	s.peerAck, s.peerAckSet = 0, false
	s.pending = nil
	s.calledAs = ""
	s.path = path
	s.mu.Unlock()
	s.setState(StateConnecting, dst)
	s.beginLead(dst)
	// Before the first CONNECT, so an unanswered one counts against the rung
	// data will open at, as it counted against the held rung before.
	// held is the ladder as the call found it, given back if the call opens
	// no session (rater.giveBack).
	var held heldRung
	if s.rate != nil {
		s.rate.begin(s.log, s.rungIndex())
		held = s.rate.hold()
	}

	// From here the call transmits, and it must stop the moment the host that
	// asked for it goes away (stop) — not after the whole retry budget has
	// kept the transmitter keyed for a client that is no longer there.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(stop, cancel)()

	s.mu.Lock()
	ours := s.sessID
	s.mu.Unlock()
	// Waited for as a one-frame group's reply is (sendChunks), route and all.
	// A routed CONNACK crosses each relay as the CONNECT did, two more keyups
	// with their carrier sense and TX delay for every relay, and an unscaled
	// wait spent the call's attempts on answers already on their way back.
	// Not measured on the air: a routed path needs a third station.
	replyWait := s.cfg.AckTimeout * time.Duration(1+len(path.Hops))
	// bare says a CONNECT of this call has gone out since the station last
	// identified. A call that ends that way identifies once more (endCall):
	// the communication is over and is identified at its end, not up to an
	// interval later, and a CONNECT names its sender in a header and
	// identifies nobody (SPEC §30.7). One rule for
	// every way a call ends and every transceiver: a CONNECT that shared its
	// transmission with an identification leaves nothing owed, and one that
	// went alone does, the first attempt's as much as a later one's.
	bare := false
	// endCall is failCall for a call that has transmitted. The route is given
	// up first, so the closing identification goes out as every one outside a
	// session does, unrouted: no relay repeats it for a call that is over.
	endCall := func() {
		s.failCall()
		if bare {
			s.identifyIfOwed(ctx)
		}
		if s.rate != nil {
			s.rate.giveBack(s.log, held)
		}
	}
	for attempt := 0; attempt <= s.cfg.Retries; attempt++ {
		// Abandoned — the host that asked for the call has gone. Stop before
		// keying again rather than transmitting into an empty room. No more
		// CONNECTs, that is: an identification owed for the ones already
		// sent still goes, once, as it does when a host aborts a session
		// (Abort). The same holds when it is the station that is stopping:
		// the call runs on Run's context, a calling station has no session
		// for shutdown to end with an identified DISC, and so Run returns
		// only after this identification, up to farewellWait and its
		// airtime later than it would have.
		if err := ctx.Err(); err != nil {
			endCall()
			return err
		}
		// The first attempt identifies before its CONNECT, in the same
		// transmission (see sendIdentified), not only on a timer: the call
		// may be the first thing an otherwise silent station puts on the air.
		// Both go at the calling rung, because identification sent in a mode
		// the far end cannot demodulate identifies nobody. A failure here
		// abandons the call — on a monitor-only station, or a channel that
		// never clears, this is where the refusal happens.
		//
		// The last attempt identifies too, so a call nobody answers ends on
		// an identified transmission, and where the identification and the
		// CONNECT fit one transmission none is added for it. Where they do
		// not (a transceiver that cannot batch, a transmit-time limit with
		// no room), the last CONNECT goes alone like the ones before it and
		// the identification closes the call after the wait for an answer
		// (endCall). Sent ahead as the first attempt's is, it would leave the
		// call ending on the bare CONNECT it was there to follow, and put a
		// carrier drop in front of the last CONNECT the far station can
		// answer. The first attempt keeps that order because nothing may go
		// out before the station has identified. Asked at the calling rung,
		// where the frames go: what fits a transmit-time limit depends on it.
		// The attempts between go alone: the identification is owed at the
		// start of the exchange and at its end, not with every CONNECT.
		sentBare := false
		if err := s.atTheCallingRung(func() error {
			if attempt == 0 {
				return s.sendIdentified(ctx, wire.TypeConnect, dst, wire.ReasonNormal, nil, false)
			}
			if attempt == s.cfg.Retries {
				id, err := s.idFrame()
				if err != nil {
					return err
				}
				raw, err := s.frameBytes(wire.TypeConnect, dst, wire.ReasonNormal, nil)
				if err != nil {
					return err
				}
				// The other form, every retry alone and the identification
				// as a closing transmission of its own, was measured beside
				// this one (2026-12-27; internal/link, TestCallRungAB's
				// unanswered scenario and TestCallRungCalibration's share
				// table). A call nobody answers is 6 transmissions, 2.60 s
				// of modulated audio and back to its host in a median 30.4 s
				// this way; 7, 2.55 s and 30.9 s the other (20 calls each,
				// shipped defaults). And this way the identification is on
				// the air whenever the last CONNECT is, where a transmission
				// of its own is one more wait for a clear channel that may
				// not come. It was first read as costing that one CONNECT's
				// chance: offline over fifteen marginal paths a CONNECT behind
				// an identification was decoded 3466 times in 6000 against
				// 3599 alone, the difference all on the eight fading paths
				// (1744 against 1865 of 3200). With the CONNECT held in the
				// same place both ways (phy/ofdm TestBurstPair, 2026-12-28 and
				// again 2026-12-29) seven of those paths show none (1750 against
				// 1751 of 2800), and the eighth was the receiver's gate cutting a
				// frame at a fade's null, since corrected (ofdm holdGate). With
				// that, and a frame whose start came in a fade tried where its
				// header was read (ofdm tryKnown), it is 2274 of 3200 behind an
				// identification against 2202 behind silence of its length, and
				// the first table, which does not hold the place, reads 2274
				// against 2235 there.
				//
				// Those were taken with every CONNECT at QPSK-1/2. As the
				// call goes, its fifth and sixth at BPSK-1/2 and this
				// identification with them (atTheCallingRung), the same
				// comparison on 2026-12-28, 20 calls each: 6 transmissions,
				// 3.19 s and a median 31.0 s (30.4 to 31.4) this way; 7,
				// 3.14 s and 31.5 s (31.0 to 32.1) the other. At BPSK-1/2
				// the points table of TestCallRungCalibration shows the
				// CONNECT paying nothing for the company: 2029 of 2700
				// behind an identification and 2029 alone over its 27
				// marginal points.
				if s.oneKeyupFits(id, raw) {
					return s.sendWithID(ctx, id, raw, false)
				}
			}
			sentBare = true
			return s.sendFrame(ctx, wire.TypeConnect, dst, wire.ReasonNormal, nil)
		}); err != nil {
			endCall()
			return err
		}
		// The first attempt's CONNECT may have gone alone too: where it
		// could not share a transmission it followed its identification in
		// one of its own (sendIdentified). A call that ended after that
		// attempt, refused, withdrawn, or one attempt being its whole
		// budget, used to send nothing more and so ended on the CONNECT.
		bare = sentBare || s.identificationOwed()
		// The answer to this call cites the identifier this call proposed,
		// whether it accepts or refuses (answerCall), and a CONNACK that
		// cites anything else is not an answer to it: it is heard and the
		// wait goes on to its deadline, as if it had not come. Cutting the
		// wait short on one would have the next CONNECT go out at once and
		// a rung lower, an attempt spent on a frame from anybody.
		//
		// A refusal used to be exempt, because a busy station cited its own
		// session and could not cite ours (L-4 of the 2026-12-28 security
		// review): any CONNACK with a reason, from any station and citing
		// anything, ended the call as refused by the station called. That
		// took no forger. A station called a moment ago, whose "busy" was
		// held back by its carrier sense, ended the next call under the
		// next station's name. To end a call now a station has to have
		// heard its CONNECT. The CONNACK's source is still not compared: a
		// station answers under its own callsign whatever alias it was
		// called by.
		//
		// `Retry later` is an answer and not a refusal: the called station
		// has a session with this callsign, from before this station
		// restarted, and is asking whether anybody is still in it
		// (peerIsBack). Nobody is, so there is nothing to say, and the wait
		// starts again from here: that is how long the called station gives
		// the answer before it takes the next CONNECT. Once in an attempt,
		// so that a station that keeps saying it cannot hold the call.
		var reply *wire.Frame
		var err error
		heardUs := false
		for until := time.Now().Add(replyWait); ; {
			reply, err = s.await(ctx, wire.TypeConnAck, time.Until(until))
			if err != nil || reply == nil {
				break
			}
			if reply.Session == ours && reply.Reason == wire.ReasonRetryLater {
				if !heardUs {
					heardUs = true
					until = time.Now().Add(replyWait)
					s.log.Info("the station called is looking into a session it still has with us; calling again",
						"peer", dst, "after", replyWait)
				}
				continue
			}
			if reply.Session == ours {
				break
			}
			s.log.Info("ignoring a CONNACK that does not cite this call",
				"from", reply.Src, "reason", reply.Reason, "want", ours, "got", reply.Session)
		}
		if over, why := s.callGaveWay(dst); over {
			return why
		}
		if err != nil || reply == nil {
			// Abandonment is not silence: if the call was cancelled the reply
			// never came because we stopped waiting, not because the far end
			// was quiet, so do not spend a rung stepping down over it.
			if ctx.Err() != nil {
				endCall()
				return ctx.Err()
			}
			// A call that draws no reply is exactly the failure silence()
			// exists for, and establishment is its most expensive instance:
			// every rung the controller might later have found is unreachable
			// if the session never opens at all. Until this was here the rate
			// controller was consulted only while sending data, so every
			// attempt went out at the ceiling, and a ceiling the far end
			// could not demodulate failed the call outright — measured on the
			// simulated channel at -3 dB, where a QAM64-3/4 ceiling could not
			// connect while fixed QPSK-3/4 moved 1223 bit/s over the same
			// cable in the same second.
			//
			// One answered `retry later` was heard, so its rung is not what
			// is in the way.
			if s.rate != nil && !heardUs {
				s.rate.silence(s.log)
			}
			continue
		}
		if reply.Reason != wire.ReasonNormal {
			// A refusal is final. Retrying a station that said "busy" wastes
			// airtime and tells the operator nothing new.
			endCall()
			return fmt.Errorf("arq: %s refused the connection: %s", dst, reply.Reason)
		}
		no := s.sessionOpened(dst)
		s.emit(Event{Kind: EventConnected, Peer: dst, CalledAs: s.myCall(), Via: s.route(), Session: no})
		return nil
	}
	endCall()
	return fmt.Errorf("arq: %s did not answer after %d attempts", dst, s.cfg.Retries+1)
}

// callGaveWay reports whether a call stopped being one while it waited for its
// answer, and what the call then returns.
//
// One thing moves a calling station out of StateConnecting: answering the
// crossed call of the very station it is calling, which the tiebreak tells the
// loser to do (dispatch). Our CONNECT drew no CONNACK because the far end won,
// so from the wait this looks exactly like an unanswered call — but the session
// is up, and it is what the host asked for, so the call succeeds.
//
// It still succeeds if that session has already ended by the time the wait
// does: the host had the session and was told when it closed. Calling on would
// cite the identifier the teardown cleared, as the old check did on every
// retry, at session 0. Failing instead reaches a client as a second
// DISCONNECTED, seconds after the real one, which it can take for the outcome
// of its next call.
//
// Asked first after every wait, whatever the wait returned, because a session
// outranks all of it. It is not silence to step the ladder down over. It is not
// an abandoned call for failCall to clear, which would drop a live session with
// no DISC and no word to the host; hostGone, the caller that abandons,
// disconnects any session it finds. And a late CONNACK is not an answer to act
// on any more.
//
// A session with any other station is not the call's, and it is left alone:
// the call fails. Nothing in this package brings one up while calling, since
// dispatch refuses third stations busy; the check is here so that nothing that
// ever does can report it as the call's success, which is the bug that refusal
// fixed.
func (s *Session) callGaveWay(dst string) (bool, error) {
	s.mu.Lock()
	state, peer := s.state, s.peer
	s.mu.Unlock()
	switch {
	case state == StateConnecting:
		return false, nil
	case state == StateConnected && !wire.SameCall(peer, dst):
		return true, fmt.Errorf("arq: call to %s abandoned: connected to %s instead", dst, peer)
	case state == StateConnected:
		s.log.Info("our call crossed with theirs and theirs won; the session is up inbound",
			"peer", peer)
	default:
		s.log.Info("our call crossed with theirs and theirs won; that session has already ended",
			"peer", dst)
	}
	return true, nil
}

// atTheCallingRung runs fn with the modem on the rung a call should use,
// restoring the rung it started on afterwards.
//
// Establishment is the one exchange where a mode the far end cannot
// demodulate is fatal rather than merely slow: there is no session yet, so
// there is nothing for rate control to converge on and no later rung to find.
// Walking down one rung per retry cannot cross a large gap inside the retry
// budget. Measured in the link tests, which run at Retries 4 and so give a
// call five attempts where the default gives six: from a QAM64-3/4 ceiling at
// index 6, five attempts reach only index 2, and the answering station is
// descending from its own ceiling at the same time, so both ends must arrive
// somewhere workable inside that one shared budget. From the top of the
// ladder they did not.
//
// Starting the handshake near the bottom removes the search rather than
// tuning it. The call goes out one rung above the floor, at QPSK-1/2 on the
// shipping ladder, for the reason given in the body below: the bottom rung is
// the most robust modulation and not the most robust frame. A call is a few
// dozen bytes, so the extra airtime is a fraction of a second, and in exchange
// the session opens wherever the waveform works at all. Data then resumes at
// the rung the ladder held before the handshake, restored when it is done
// (SPEC §30.9.5), and rate control carries on from there, which is where the
// two-sided step-down does its work. Above a QAM16-3/4 ceiling rater.begin
// puts the ladder on the opening rung: the calling station before its first
// CONNECT, so that is the rung restored here, and the answering station just
// after its accepting CONNACK has gone, so its data opens there and not at
// the rung this restored.
//
// Teardown comes here too, for a reason of its own: nothing in it is
// retried, so rate control cannot repair it. A DISC goes once and each DISC
// heard is answered once, and a DISC the far end cannot decode leaves that end
// connected. The rung a station holds when its host hangs up says nothing
// about the way back: a station that has only received moves its own rung
// only when frames it already holds are repeated (§30.9.4), so it may still be
// at the ceiling it was configured with, and the cap acknowledgements get
// (AckRungCapper) would read the DISC being answered, which came at its
// sender's rung. Between two adapting stations this rung is the one the
// session has already carried both ways, because the handshake went here.
// disconnect has the measurement.
//
// A ladder already below this rung stays where it is, for a teardown as for a
// call: the session went there on rate control's own evidence.
//
// For a call that evidence is its own unanswered CONNECTs: four of them walk
// the shipped QAM16-3/4 ceiling to the bottom (rater.silence), so the fifth
// and sixth attempts go at BPSK-1/2, and those two are worth keeping. Sending
// all six at QPSK-1/2 was built (2e5270c) and reverted on measurement,
// 2026-12-28. Where noise is what ends a CONNECT, BPSK-1/2 holds 2 to 3 dB
// longer: offline, of 200 through the simulated narrow-FM path, 72 against 49
// at -9 dB, 40 against 4 at -10 dB, 9 against 0 at -11 dB (internal/link,
// TestCallRungCalibration's cliff table). As whole fresh calls between two
// stations at the shipped defaults (TestCallRungAB, 20 an arm, both arms with
// the ladder given back after a failed call), this against all six at
// QPSK-1/2: noise at -10 dB there and -5 dB back, 10 and 4 calls connected;
// -9 dB both ways, 10 and 6; a 1 Hz fade 20 and 19; mains hum 7 and 6. It
// costs a call nobody answers 0.59 s of modulated audio, 3.19 s against 2.60.
// The simulator only; not tried on the air.
//
// Only when rate control is on: -adapt=false means the operator pinned a mode
// and meant it.
func (s *Session) atTheCallingRung(fn func() error) error {
	st, ok := s.tx.(ModeStepper)
	if s.rate == nil || !ok || st.TxMode() == "" {
		return fn()
	}
	steps := 0
	for st.StepDown() {
		steps++
	}
	// One rung back up, where the ladder allows it. The bottom rung is the
	// most robust *modulation* and not the most robust *frame*: its symbols
	// carry the fewest bits, so the same bytes take the longest airtime, and
	// a longer frame accumulates more sample-clock drift and more exposure to
	// everything else. Measured both offline and on the air — the eval grid
	// delivers 0.50 at BPSK-1/2 where QPSK-1/2 delivers 1.00 at the same
	// 12 dB, and a bring-up test decoded 6 of 6 at QPSK-1/2 over a real path
	// where session calls at BPSK-1/2 decoded 1 of 18.
	if steps > 0 && st.StepUp() {
		steps--
	}
	defer func() {
		for i := 0; i < steps; i++ {
			st.StepUp()
		}
	}()
	return fn()
}

// dropToCallingRung takes the ladder down to where a call is made and leaves
// it there, reporting whether it moved.
//
// The difference from atTheCallingRung is the leaving: that one borrows the
// rung for a single frame and restores what it found, because a handshake
// should not decide where the data goes. This one is used when the retry
// budget for a group is spent, and at that point the high rung has been
// demonstrated not to work — restoring it would spend the next group walking
// back down through the same rungs that just failed.
//
// Where "the calling rung" is, and why it is not the floor, is argued at
// atTheCallingRung: the bottom rung is the most robust modulation but not the
// most robust frame, and this project measured 6 of 6 at QPSK-1/2 over a path
// where BPSK-1/2 managed 1 of 18.
func (s *Session) dropToCallingRung() bool {
	st, ok := s.tx.(ModeStepper)
	if s.rate == nil || !ok || st.TxMode() == "" {
		return false
	}
	steps := 0
	for st.StepDown() {
		steps++
	}
	if steps > 0 && st.StepUp() {
		steps--
	}
	if steps == 0 {
		return false // already there, so there is nothing more robust to try
	}
	s.rate.dropped()
	return true
}

// rungIndex is the transceiver's absolute transmit-rung index (RungReporter),
// or nil without one — in which case a session never opens below its ceiling
// (rater.begin), because a miscounted rung is the failure that rule exists to
// avoid.
func (s *Session) rungIndex() func() (int, bool) {
	if rr, ok := s.tx.(RungReporter); ok {
		return rr.TxRungIndex
	}
	return nil
}

// txMode is the rung being transmitted at, for logging. Empty when there is no
// ladder to speak of.
func (s *Session) txMode() string {
	if st, ok := s.tx.(ModeStepper); ok {
		return st.TxMode()
	}
	return ""
}

// Why a session's data does NOT open at the bottom rung, though climbing is
// cheaper than descending and it was tried.
//
// In August the mode ladder changed bits per cell and not the block count, so
// a step down kept a frame's bytes and multiplied its airtime: opening at the
// bottom moved 2048 bytes in 21 s, the same at -3 dB and at 3 dB, as two
// enormous slow frames with no room to climb. Frames follow the ladder now
// (PayloadHint), but a Send is still cut once, at the rung current when it
// arrives (chunkLimit), so a bottom start would cut the first 4096 bytes of a
// transfer into the smallest chunks the ladder has and carry them up the
// climb. Above a QAM16-3/4 ceiling data opens at QAM16-3/4 and climbs by the
// group (rater.begin); at or below it, at the rung the ladder held. See the
// note above rater in rate.go and docs/DEAD-ENDS.md.

// cqDestination is the pseudo-callsign a general call is addressed to.
//
// It is not a station and nothing answers to it. It is the marker that makes
// the frame legible to every receiver rather than to one, and wire.IsBroadcast
// already knows it by that name.
const cqDestination = "CQ"

// maxCQBandwidth bounds the bandwidth token a general call advertises.
//
// The token arrives from the air at the far end and is echoed into a
// line-oriented host protocol, so it is length-bounded and free of whitespace
// and control characters for exactly the reason wire.ValidCallsign bounds a
// callsign: otherwise a remote station could inject text into a client's
// command stream. Sixteen octets is several times the longest word either
// dialect uses.
const maxCQBandwidth = 16

func validCQBandwidth(tok string) error {
	if tok == "" {
		return errors.New("arq: a CQ must advertise a bandwidth")
	}
	if len(tok) > maxCQBandwidth {
		return fmt.Errorf("arq: bandwidth token %q is %d octets, over the %d limit",
			tok, len(tok), maxCQBandwidth)
	}
	for _, r := range tok {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("arq: bandwidth token %q contains whitespace or control characters", tok)
		}
	}
	return nil
}

// sendCQ puts one general call on the air.
//
// PENDING brackets the whole operation and CANCELPENDING releases it, which is
// what lets a chat client show a CQ as an operation in progress and hold off
// scanning while it runs. The release is deferred rather than written at each
// exit: a host that saw the PENDING and never sees its release stays parked
// forever, which is the failure the connect path was already bitten by.
func (s *Session) sendCQ(ctx context.Context, bandwidth string) error {
	if err := validCQBandwidth(bandwidth); err != nil {
		return notKeyed(err)
	}
	me := s.myCall()

	s.emit(Event{Kind: EventPending, Peer: me})
	defer s.emit(Event{Kind: EventCancelPending, Peer: me})

	// Identification is not conditional on what kind of transmission this is,
	// and a CQ is a transmission by this station like any other. It is in fact
	// the case that needs it most: a CQ is typically the first thing an
	// otherwise silent station puts on the air, so the identification timer has
	// long since lapsed and nothing else is going to carry the callsign.
	//
	// Sent first, in the same transmission (see sendIdentified), and a failure
	// abandons the call rather than being swallowed — on a monitor-only
	// station, or a channel that never clears, this is where the refusal
	// happens and no CQ goes out either.
	//
	// Outside a session the ID belongs to none, like the CQ, and is built
	// here so that nothing a session left behind can be stamped on it.
	//
	// A station in a session calls too, and there the identification is the
	// session's own, citing it and routed as it is. It takes the place of
	// the one the interval would have brought, and that one is what tells
	// the peer this station is still there (heard): citing no session, a
	// general call every few minutes would have the peer give up a session
	// with both stations in it.
	var id []byte
	var err error
	if s.State() == StateConnected {
		id, err = s.idFrame()
	} else {
		id, err = (&wire.Frame{Type: wire.TypeID, Src: me, Payload: []byte(me)}).Encode()
	}
	if err != nil {
		return notKeyed(err)
	}

	f := &wire.Frame{
		Type: wire.TypeCQ,
		// Session stays zero deliberately: a general call belongs to no
		// session. Stamping it with a live session identifier would label a
		// frame meant for everyone with the name of a conversation between two
		// particular stations.
		Src:     me,
		Dst:     cqDestination,
		Payload: []byte(bandwidth),
	}
	raw, err := f.Encode()
	if err != nil {
		return notKeyed(err)
	}
	// The same choke point as every other transmission, so the CQ inherits
	// carrier sense, the transmit-time limit and the monitor interlock without
	// any of them being restated — or forgotten — here.
	//
	// A failure is marked ErrNotKeyed only on the radio's own count: the
	// error alone cannot say. A channel that never cleared and a keyer that
	// failed with the transmitter up are both an error from the same call,
	// and where the two frames do not share a keyup the identification may
	// have gone out before the call was refused. Nothing else transmits
	// between the two readings: every transmission of this station is made
	// from the run loop, and the run loop is here.
	kc, counted := s.tx.(KeyCounter)
	var before uint64
	if counted {
		before = kc.Keyups()
	}
	err = s.sendWithID(ctx, id, raw, false)
	if err != nil && counted && kc.Keyups() == before {
		return notKeyed(err)
	}
	return err
}

func (s *Session) disconnect(ctx context.Context) error {
	if s.State() != StateConnected {
		return nil
	}
	peer := s.Peer()
	s.mu.Lock()
	closing, hops := s.sessID, len(s.path.Hops)
	s.mu.Unlock()
	s.setState(StateDisconnecting, peer)
	// Best effort: ask, wait, then drop the session regardless. A link that
	// cannot be torn down cleanly must still be torn down, or the station is
	// stuck forever.
	//
	// Every frame of a teardown goes at the calling rung, or lower where the
	// session already is — this DISC, either end's DISCACK and the closing
	// identification (see atTheCallingRung). Measured on the air, twelve
	// 2000-byte transfers between two stations configured at QAM64-3/4
	// (2026-10-07 to 2026-11-02): in the ten whose DISC was decoded, the
	// answering station's DISCACK went at its untouched QAM64-3/4 ceiling and
	// none was decoded, the header heard and the payload lost, though in two
	// of them the DISC had come three and four rungs lower. Its CONNACK, at
	// the calling rung, was decoded in all twelve. In one of the other two our
	// DISC, at QAM64-3/4, arrived as a header alone, and the far end stayed
	// connected for 64 s until its own host gave up.
	_ = s.atTheCallingRung(func() error { return s.sendFrame(ctx, wire.TypeDisc, peer, wire.ReasonNormal, nil) })
	identified := false
	// As long as a one-frame group's reply is waited for (sendChunks), route
	// and all: AckTimeout is defined to cover one frame and two turnarounds,
	// and a DISCACK is exactly that. It was a fixed 2 s, whatever the route,
	// and barely more than the reply takes. Measured over those transfers, the
	// DISCACK's header had been decoded 1.25-1.77 s after our DISC's audio
	// ended, the answering station's carrier sense having held it 401-803 ms
	// ahead of a 500 ms TX delay. At the calling rung a 24-byte frame lasts
	// 152 ms longer than at QAM64-3/4, which still fits, but one 200 ms
	// lengthening of the far station's TX delay does not. The wait ends on the
	// DISCACK, so the longer bound is paid only when it is lost.
	deadline := time.Now().Add(s.cfg.AckTimeout * time.Duration(1+hops))
	for {
		f, err := s.awaitAny(ctx, time.Until(deadline), wire.TypeDiscAck, wire.TypeDisc)
		if err != nil || f.Type == wire.TypeDiscAck {
			break
		}
		if f.Session != closing {
			// Not about this session — a repeat for the one closed before
			// it, say. Handled as it would be at any other time, and the
			// wait goes on.
			s.dispatch(ctx, f)
			continue
		}
		// The peer is closing this same session: its host hung up as ours
		// did, and its DISC crossed ours. That is the answer this wait is
		// for — the peer has closed its side and nothing else is coming —
		// and it is owed a DISCACK like any DISC citing the session. Both
		// used to be ignored, because only a connected station answered a
		// DISC, and each end sat out its whole wait. Answered here and not
		// in dispatch, which would close the session a second time on top
		// of the close below: a second event for the host, and the
		// closed session's identifier overwritten with 0.
		//
		// Identified, as every DISCACK answering this session's DISC is (see
		// dispatch), and that identification ends the exchange: a second,
		// keyed after it, would only meet the peer's own.
		identified = s.atTheCallingRung(func() error {
			return s.sendIdentified(ctx, wire.TypeDiscAck, f.Src, wire.ReasonNormal, nil, false)
		}) == nil
		break
	}
	// Identify at the end of the exchange, where the far end can decode it
	// (§30.7): an identification it cannot demodulate identifies nobody.
	//
	// A shutdown that lands inside the wait above has cancelled ctx, and the
	// identification then needs a deadline of its own, as the shutdown DISC
	// and identifyIfOwed have: the radio refuses a send on a cancelled
	// context, so the end of the communication would go unidentified. (It
	// used to send anyway whenever its first carrier-sense slot was clear,
	// which made it chance.) A live context is kept, so a busy channel can
	// hold the identification as long as it holds any other transmission.
	if !identified {
		idCtx, cancel := ctx, context.CancelFunc(func() {})
		if ctx.Err() != nil {
			idCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), farewellWait)
		}
		_ = s.atTheCallingRung(func() error { return s.identify(idCtx) })
		cancel()
	}
	s.finishSession(peer)
	return nil
}

// abort drops the session without a DISC, identifying first if that is owed
// (see Abort).
func (s *Session) abort(ctx context.Context) error {
	peer := s.Peer()
	if peer == "" {
		return nil
	}
	s.identifyIfOwed(ctx)
	s.finishSession(peer)
	return nil
}

// retryBackoff is the random delay before a retransmission, and it is what
// stops two stations retrying in lockstep forever.
//
// Measured before it existed: two stations that transmit at the same instant
// collide, both time out, and both retransmit — 40 to 70 ms apart, every
// single attempt, until both sessions are torn down with nothing delivered.
// Carrier sense cannot separate them because neither is transmitting when the
// other checks; the p-persistent draw operates in 100 ms slots and would need
// about eleven consecutive losing draws to move one station a frame's airtime
// clear of the other. So two stations that called each other at the same
// moment, both on the default configuration, simply could not talk.
//
// Half an acknowledgement timeout is the span, and the two ends of a session
// draw from opposite ends of it: one from the first quarter, the other from
// the last, so their delays are at least a quarter of the timeout apart (a
// second at the shipped four) however the draws fall. The delays, not the
// transmissions: the radio's carrier sense adds its slots after this, and in
// one exchange of thirty measured on the final code that was 707 ms at the
// station that had drawn early, enough to put it back under the other
// (docs/RELEASE-NOTES.md).
//
// It was one uniform draw over the whole span for both, on the reasoning that
// a collision here is two stations and the second attempt should already
// succeed. That holds only while a station hears the other key up almost at
// once. It does not: a station is deaf to the other's transmission until the
// carrier it holds before modulating (TXDelay, 500 ms as shipped, and FM
// quieting to a receiver, which carrier sense cannot see) and the capture
// latency have both passed, about 0.7 s, and two uniform draws over 2 s land
// inside 0.7 s of each other more often than not. Measured on the simulated
// cable at the shipped defaults (internal/link TestCollisionAtShippedDefaults,
// 2026-12-27; docs/RELEASE-NOTES.md has the figures).
//
// Which end draws late is the bit of the session identifier that the round
// selects, turned over for the station that answered the call. The round is
// how many data transmissions a station has made since it last heard the
// other (backoffRound, which also says why it is not the attempt number of
// the group in hand). The two ends share the identifier and, for as long as
// they go on transmitting over each other, the round, and differ in who
// answered, so they always disagree; and neither role is the slow one,
// because the bit changes from round to round and from session to session.
//
// The round is in it for the stations this cannot tell apart: two of
// different sessions, which share no identifier. With one bit for the whole
// session they would sit in the same quarter, or in opposite ones, for as long
// as both sessions lasted, and two stations in the same quarter are never more
// than half a second apart, inside the 0.7 s. Measured by proxy, both ends of
// one session pinned to the early quarter: the first retransmissions collided
// again in 10 of 12 runs and the session was lost in 8. With the bit moving,
// such a pair is in the same quarter or not by chance at each round, which
// is what an independent coin at each end gives: 1 of 12 lost, against 2 of 12
// with the one uniform draw this replaced (internal/link
// TestCollisionAtShippedDefaults, 2026-12-28; docs/RELEASE-NOTES.md).
//
// A bit that stayed put for the session was what this had first, because
// turning the order over was measured to put two retransmissions back on top
// of each other in the round after the two stations had transmitted one after
// the other. That round no longer happens: the station that draws late
// listens while it waits (hearOut), and the exchange ends in the round the
// retransmissions first get clear of each other.
//
// The late quarter also starts no sooner than half the span plus this
// station's own lead, which at the shipped 500 ms is where it starts anyway.
// The second between the quarters is there to exceed the time a station is
// deaf to the other's key-up, and most of that time is the other station's
// lead, which a session lengthens by itself for a peer that misses replies,
// to as much as 2 s (LeadStretcher). This station's lead stands in for the
// other's, which it cannot know. Measured at a 1500 ms lead with the quarters
// left where the shipped lead puts them: the first retransmissions collided
// again in 10 of 12 runs and one session was lost. Following the lead: in
// none of 12, and none lost (same source).
//
// The cost: before any one retransmission a station waits up to 0.5 s or 1.5
// to 2 s at the shipped timeout and lead, where it was anywhere up to 2 s.
// The mean over attempts and sessions is what it was, 1 s. A station whose
// lead has been lengthened waits that much longer when it draws late.
//
// The draw is crypto/rand, which is not for secrecy. A generator seeded from
// the clock is the one source that would fail in this exact case: two stations
// started together seed alike and draw alike, which is lockstep with extra
// steps.
func (s *Session) retryBackoff(attempt int) time.Duration {
	span := s.cfg.AckTimeout / 2
	quarter := span / 4
	if quarter <= 0 {
		return 0
	}
	var late time.Duration
	if s.backsOffLate(attempt) {
		late = span - quarter
		// Not before the other station's lead has had time to pass: see
		// above.
		if ls, ok := s.tx.(LeadStretcher); ok {
			late = max(late, span/2+ls.LeadTime())
		}
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Unreachable in practice, and a fixed nudge still beats none.
		return late + quarter/2
	}
	n := binary.BigEndian.Uint64(b[:]) % uint64(quarter) //nolint:gosec // bounded by quarter
	return late + time.Duration(n)                       //nolint:gosec // bounded by quarter
}

// ChannelSenser is an optional Transceiver capability: whether the channel is
// carrying something right now, as the station's carrier sense judges it.
type ChannelSenser interface {
	Busy() bool
}

// hearOutLimit bounds how long hearOut stays with a busy channel after the
// backoff has run: the longest this station would itself wait for the reply to
// a full window. Past it the transmission goes to the radio, whose own carrier
// sense holds it or gives up as it always has.
func (s *Session) hearOutLimit() time.Duration {
	return s.cfg.AckTimeout * time.Duration(max(1, s.cfg.Window))
}

// hearOut spends the backoff before a retransmission listening, and stays
// listening while a transmission is still arriving. It returns the
// acknowledgement or selective reject that came in, if one did; everything
// else it heard has been acted on as the wait for a reply acts on it.
//
// The backoff used to be slept through, and the retransmission was then built
// from what the station knew before it. Both halves of that cost something.
// A reply that was merely late, held by the far end's carrier sense, sat in
// the queue while the group it answered went out again. And a station whose
// retransmission was held by the far end's own transmission sent, the moment
// that transmission ended, a frame that acknowledged nothing of it, although
// every frame of it had been received: the far end's data was acknowledged by
// a reply only, at the same moment the far end acknowledged ours, and after a
// collision that is the exchange that fails (see sendChunks' encode).
//
// Only a reply that answers takes for the group's ends it: see awaitAnswer.
func (s *Session) hearOut(ctx context.Context, wait time.Duration, answers func(*wire.Frame) bool) *wire.Frame {
	began := time.Now()
	f, err := s.awaitAnswer(ctx, wait, answers)
	if f != nil {
		return f
	}
	if errors.Is(err, errSessionOver) {
		return nil
	}
	if errors.Is(err, ErrReceiverStopped) {
		// Nothing can be heard, and the wait above returned at once for
		// it: the capture stream has ended (a sound card unplugged) with
		// the session still up. The backoff is still owed, so the rest of
		// it is slept as it always was, and the channel is not asked
		// about: with no receiver the answer means nothing, and a busy
		// that never clears would spin here until the limit.
		select {
		case <-ctx.Done():
		case <-time.After(wait - time.Since(began)):
		}
		return nil
	}
	cs, ok := s.tx.(ChannelSenser)
	if !ok {
		return nil
	}
	limit := time.Now().Add(s.hearOutLimit())
	for ctx.Err() == nil && s.State() == StateConnected && cs.Busy() && time.Now().Before(limit) {
		f, err := s.awaitAnswer(ctx, hearOutStep, answers)
		if f != nil {
			return f
		}
		if errors.Is(err, errSessionOver) {
			return nil
		}
	}
	// The radio publishes a transmission's frames before it reports the
	// channel clear, so what ended the loop above is already queued: one more
	// look takes it.
	if f, _ := s.awaitAnswer(ctx, hearOutStep/10, answers); f != nil {
		return f
	}
	return nil
}

// hearOutStep is how often hearOut looks at the channel while it is busy.
const hearOutStep = 50 * time.Millisecond

// backsOffLate reports which end of the backoff span this station draws from
// in the given round (backoffRound): see retryBackoff.
func (s *Session) backsOffLate(round int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	bit := s.sessID>>(uint(round)%32)&1 == 1 //nolint:gosec // a round is never negative
	return bit != s.answered
}

// backoffRound is the number retryBackoff picks its bit of the session
// identifier by: how many data transmissions this station has made since it
// last received a frame of the session.
//
// It was the attempt number of the group being retransmitted, and the two
// ends of a session are in opposite quarters only while they count alike.
// After sending over each other with one frame each they do: each is before
// its first retransmission. They stop the moment one of them gets a reply
// and the other does not, and that is what unequal groups do. A station that
// sent three frames over the other's one is answered with a selective reject
// for the first and starts again at attempt 0 with that frame; the other,
// unanswered, is at attempt 1. If those two transmissions collide, and they
// did in 12 runs of 20, the two ends are one attempt apart for the rest of
// the exchange and read adjacent bits of the identifier, so whether they
// draw apart is the identifier's business: with 0 and 1 alternating there,
// never. Measured at the shipped defaults, internal/link
// TestCollisionAtShippedDefaults with LINK_COLLISION_CHUNKS_A=3 on
// 2026-12-28: 2 sessions of 20 lost, one of them after five collisions with
// its two ends drawing 1.52 and 1.84 s, then 0.24 and 0.39 s, then 1.56 and
// 1.76 s; counting by round, none of 20 (docs/RELEASE-NOTES.md).
//
// What two stations that cannot hear each other do have in common is how
// long that has been so. Each transmission that collides is one more for
// both, and a frame that gets through sets the count back at the station
// that received it, which then answers, and that sets it back at the other.
// So the count is the same at both ends of a run of collisions however the
// run began, and it is the attempt number whenever the attempt number was
// right: one frame each way gives 1 before the first retransmission, 2
// before the second.
func (s *Session) backoffRound() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unheard
}

func (s *Session) finishSession(peer string) {
	// A rung the opening climb reached and never judged is not where the
	// ladder should rest between sessions (rater.settle). Outside the lock:
	// it steps the transceiver, which takes the radio's own.
	if s.rate != nil {
		s.rate.settle()
	}
	s.mu.Lock()
	s.lastID = s.sessID
	s.sessID = 0
	// The route ends with the session too. Kept, a probe's identification
	// or a relay's own ID, sent later outside any session, went out stamped
	// with it, and the old route's relay repeated it. The answer to a late
	// teardown still needs it, hence lastPath.
	s.lastPath, s.path = s.path, wire.Path{}
	s.outbound = 0
	// The piggybacked acknowledgement dies with the sequence space it
	// describes. Both places that start a session clear it too; this is the
	// one that closes the gap between the two, when a session ends and the
	// next has not begun.
	s.peerAck, s.peerAckSet = 0, false
	// And so does the reassembly buffer, for exactly the same reason and with
	// a sharper consequence. pending is keyed by that sequence space, and
	// sendAckOrSREJ sizes its selective-reject bitmap from the highest key it
	// holds against the current rxSeq. Carried into a fresh session, whose
	// rxSeq starts at zero, one stale key is enough to ask for a bitmap tens
	// of kilobytes wide: the frame then fails to encode, or exceeds what the
	// modem will carry, and NO acknowledgement is transmitted at all. Nothing
	// removes the entry, so it silences every reply from then on — which
	// presents as a receiver that decodes perfectly and answers nothing.
	s.pending = nil
	var rungs map[string]modeStat
	if s.rate != nil {
		// And what the ladder learnt dies with the path it learnt it on —
		// but it is worth one line on the way out. Which rungs actually
		// carried traffic to this peer is the measurement any future rung
		// selection has to be designed against, and it is otherwise thrown
		// away at the end of every session. The rung itself stays where the
		// session left it; above a QAM16-3/4 ceiling the next session's
		// begin moves it.
		rungs = s.rate.record()
		s.rate.forget()
	}
	s.calledAs = ""
	s.peer = ""
	s.state = s.idleState()
	// Whoever ended the session identified first, or tried to. What is still
	// unidentified here could not be, on a channel that stayed busy, say.
	s.idOwed = s.txSinceID
	// Queued before the lock is let go, so that nobody can read Outbound as
	// 0 because the session ended and find no event saying that it did. The
	// host interface reports that 0 to its client as BUFFER 0, a client
	// reads BUFFER 0 as "everything I wrote was acknowledged", and the
	// line that tells it otherwise is the DISCONNECTED made from this
	// event. Emitted after the unlock, as it was, a report sampled in
	// between said delivered for data the far station never acknowledged.
	// emit never waits, so it is safe under the lock.
	s.emit(Event{Kind: EventDisconnected, Peer: peer})
	s.mu.Unlock()
	if len(rungs) > 0 {
		s.log.Info("rate control: what the rungs did on this path",
			append([]any{"peer", peer}, rungFields(rungs)...)...)
	}
	// The session's lead belonged to this peer's radio; the next transmission
	// may be a general call or another station.
	s.restoreLead()
}

// rungFields renders the per-rung record for one log line, sorted by mode name
// so two sessions can be compared by eye. Map order would make every line a
// different shape, which is the sort of thing that makes a log unreadable
// precisely when somebody is grepping it under pressure.
func rungFields(rungs map[string]modeStat) []any {
	names := make([]string, 0, len(rungs))
	for name := range rungs {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]any, 0, 2*len(names))
	for _, name := range names {
		s := rungs[name]
		out = append(out, name, fmt.Sprintf("%.2f/%d", s.prob, s.groups))
	}
	return out
}

func (s *Session) sendData(ctx context.Context, data []byte) error {
	if s.State() != StateConnected {
		return ErrNotConnected
	}
	peer := s.Peer()
	s.mu.Lock()
	s.outbound += len(data)
	s.mu.Unlock()

	// Number every chunk up front. The sequence space is the session's, so the
	// numbers have to be reserved before the first transmission rather than
	// handed out as frames go, or a retransmission would be renumbered.
	var chunks [][]byte
	limit := s.chunkLimit()
	for off := 0; off < len(data); {
		end := min(off+limit, len(data))
		chunks = append(chunks, data[off:end])
		off = end
	}
	s.mu.Lock()
	first := s.txSeq + 1
	s.txSeq += uint16(len(chunks)) //nolint:gosec // bounded by the caller's buffer
	sess := sessionRef{s.sessID, s.sessNo}
	s.mu.Unlock()

	if err := s.sendNumbered(ctx, chunks, first); err != nil {
		// The sequence numbers above are burned: they were reserved before
		// the first transmission (a retransmission must never be renumbered),
		// and some of them may already be on the air. A session that carries
		// on "connected" past this point can never heal — the far end holds
		// everything it hears and waits for the gap, which nobody will ever
		// send. Caught live on the bench: one 30-second carrier-sense
		// give-up returned an error, the session stayed up, the peer
		// buffered sixteen frames it could never deliver, and both stations
		// beaconed identification into a dead link for two hours. The only
		// honest state after a failed send is down.
		//
		// Except at shutdown, which ends the session itself and better: it
		// sends the DISC as well as the identification (see Run). Closed
		// here, a send cut short by a stop ended with an identification and
		// no DISC, and the far end waited out its own timers.
		if ctx.Err() != nil {
			return err
		}
		// Only the session this data was handed over in. The station can be
		// connected again by now, in another one: the far end called again
		// under a new identifier while a group waited to be retransmitted
		// (sendChunks, inSession), and that session has lost nothing. Closing
		// it for the old one's failure hung up on a station that had just
		// reconnected.
		if s.inSession(sess) {
			s.identifyIfOwed(ctx)
			s.finishSession(peer)
		}
		return err
	}
	return nil
}

// maxSpan is the most frames sendChunks is handed at a time: a quarter of the
// number space. The numbers of its frames are compared with the highest one
// transmitted, and have to be less than half the space from it to be ordered at
// all (seqLE). It bounds the message's own numbers and not the age of an
// acknowledgement, which confirmThrough does.
const maxSpan = 1 << 14

// sendNumbered moves pre-numbered chunks across the link, maxSpan of them at a
// time, each part confirmed in full before the next begins.
//
// The numbers of a message longer than half the number space cannot be told
// apart by comparing them. Handed over whole, the first acknowledgement of such
// a message, of its frame 4 say, read as covering frames 32773 to 65540 as well,
// none of which had been sent; they were then never sent, and Send reported the
// message delivered. The host interface hands over 4096 octets at most and
// cannot get there; a caller of Send can.
func (s *Session) sendNumbered(ctx context.Context, chunks [][]byte, first uint16) error {
	for len(chunks) > 0 {
		n := min(maxSpan, len(chunks))
		if err := s.sendChunks(ctx, chunks[:n], first); err != nil {
			return err
		}
		chunks = chunks[n:]
		first += uint16(n) //nolint:gosec // maxSpan fits
	}
	return nil
}

// sendChunks moves pre-numbered chunks, maxSpan at most, across the link. Any
// error out of it leaves the sequence space damaged; sendData above owns that
// consequence.
func (s *Session) sendChunks(ctx context.Context, chunks [][]byte, first uint16) error {
	window := max(1, s.cfg.Window)
	confirmed := make([]bool, len(chunks))
	// sentAt is the rung each chunk last went out at, and missed says a reply
	// has reported it missing since; groupRungs reads both.
	sentAt := make([]string, len(chunks))
	missed := make([]bool, len(chunks))
	base := 0 // the first chunk the far end has not confirmed
	// Route length is fixed for the life of the session, so read it once. It
	// scales the acknowledgement wait: each relay a reply crosses adds two
	// turnarounds to the round trip.
	//
	// And the session itself, which is NOT fixed for the life of this call,
	// is read once for the opposite reason: see inSession.
	s.mu.Lock()
	hops := len(s.path.Hops)
	sess := sessionRef{s.sessID, s.sessNo}
	s.mu.Unlock()

	for base < len(chunks) {
		// What the far end's data acknowledged before this group says
		// nothing about it: see forgetPeerAck.
		s.forgetPeerAck()
		// Everything still outstanding inside the window, oldest first. A
		// chunk already confirmed out of order is not sent again — that is
		// what makes this selective repeat rather than go-back-N, and on a
		// link that loses a third of its bursts the difference is most of the
		// airtime.
		var idx []int
		var batch [][]byte
		for i := base; i < len(chunks) && len(idx) < window; i++ {
			if confirmed[i] {
				continue
			}
			idx = append(idx, i)
		}
		// The window bounds the group by count; the radio's transmit-time
		// limit bounds it by airtime, and both have to hold. Trim before the
		// flags are assigned, because the poll has to ride the last frame
		// actually transmitted. The sizing frames are encoded and thrown away
		// rather than the overhead being assumed constant — measuring the
		// encoder is the same lesson the payload cap was taught.
		bb, budgeted := s.tx.(BatchBudget)
		rb, rungs := s.tx.(RungBatcher)
		var sizes []int
		if (budgeted && len(idx) > 1) || rungs {
			sizes = make([]int, len(idx))
			for n, i := range idx {
				raw, err := s.encodeIn(sess, &wire.Frame{Type: wire.TypeData,
					Seq: first + uint16(i), Payload: chunks[i]}) //nolint:gosec // bounded by the caller's buffer
				if err != nil {
					return err
				}
				sizes[n] = len(raw)
			}
		}
		if budgeted && len(idx) > 1 {
			if k := bb.MaxBatch(sizes); k > 0 && k < len(idx) {
				s.log.Debug("transmit-time limit trims the group",
					"window", len(idx), "fit", k)
				idx, sizes = idx[:k], sizes[:k]
			}
		}
		// A frame one rung down is longer — 448 bytes on anyradio take
		// 1.51 s at QAM16-1/2 against 1.05 s at QAM16-3/4 — so a group that
		// fits at the current rung may not fit with its poll lowered. Trim
		// rather than raise the poll: a group one frame shorter costs one more
		// turnaround (replies came 0.9-1.5 s after a group on the air), where
		// a dead poll costs AckTimeout for every frame of the group. Down to
		// two frames only; a lone frame's rungs are settled at send time.
		if rungs {
			for len(idx) > 1 {
				modes := s.groupRungs(idx, missed, sentAt)
				if modes == nil || rb.BatchFitsAt(sizes, modes) {
					break
				}
				idx, sizes = idx[:len(idx)-1], sizes[:len(idx)-1]
				s.log.Debug("a lowered rung trims the group", "fit", len(idx))
			}
		}
		// encode builds the group's frames as they stand now, and every
		// attempt calls it. The sequence numbers, flags and payloads never
		// change (a retransmission is never renumbered, §30.5.7); the
		// cumulative acknowledgement does, and a retransmission that repeats
		// the one its first attempt carried tells the far end less than this
		// station knows. The acknowledgement is the only thing that moves:
		// the session is the one the data was handed over in, or nothing is
		// encoded (encodeIn).
		//
		// That is not thrift. When both ends send at once, each needs the
		// other's acknowledgement, and the two acknowledgements go out
		// together: one is lost under the other's carrier and the one that
		// arrives is, byte for byte, the acknowledgement its receiver has
		// just sent, which the radio discards as its own echo
		// (radio.echoWindowSeconds). The data frames are then the only way
		// either end can say what it holds, and both were repeating "nothing"
		// from before the collision until the retry budget ran out with both
		// payloads delivered. Measured in the link simulator at the shipped
		// defaults (internal/link TestCollisionAtShippedDefaults, 2026-12-27);
		// docs/RELEASE-NOTES.md has the figures.
		encode := func() error {
			batch = batch[:0]
			for n, i := range idx {
				flags := uint8(0)
				if n == len(idx)-1 {
					// Ask for a reply after the last frame of the group, and only
					// after it. An acknowledgement per frame is the cost this
					// exists to remove.
					flags |= wire.FlagPoll
				} else {
					flags |= wire.FlagHasData
				}
				f := &wire.Frame{Type: wire.TypeData, Seq: first + uint16(i), //nolint:gosec // bounded above
					Flags: flags, Payload: chunks[i]}
				raw, err := s.encodeIn(sess, f)
				if err != nil {
					return err
				}
				batch = append(batch, raw)
			}
			return nil
		}
		if err := encode(); err != nil {
			return err
		}

		// A group is given a span of time, not a number of tries, and then one
		// last attempt: no higher than the rung a call is made on where rate
		// control has a ladder to move, and at the pinned mode where it does
		// not.
		//
		// Counting attempts is the obvious thing and it is what this used to
		// do. It is also the wrong currency, because an attempt is not a fixed
		// amount of anything: airtime per frame varies about eightfold across
		// the ladder, and a group that is descending spends its later attempts
		// at the slow end — so a fixed count costs the most airtime in exactly
		// the case where the link is worst. Worse, the count silently doubled
		// as the ladder's depth: six attempts against seven rungs meant a
		// session died before the most robust mode was ever transmitted at.
		//
		// Every comparable system bounds this in time. Minstrel sizes each
		// stage of its retry chain so the stage's airtime stays under 26 ms;
		// TCP's R2 is "at least 100 seconds" and RFC 1122 says the threshold
		// may be time or count; ARDOP — the closest amateur analogue — has no
		// data-phase retry count whatsoever and ends a session only on its
		// timeout. AX.25's N2 is the one bare count in the field, and it is a
		// design from the 1990s.
		//
		// The budget is measured rather than modelled: the first attempt's
		// real cost, times the configured retry count. That reproduces what
		// the old bound allowed on a link that is not descending, needs no new
		// constant to justify, and follows the mode automatically, since an
		// attempt at a slower rung genuinely costs more of it.
		//
		// And then, whatever the budget did, one final attempt. From above the
		// calling rung it drops there (dropToCallingRung). Otherwise it goes
		// out at the rung already held: the calling rung or the bottom, if the
		// walk has gone that far, or the mode the operator pinned, since with
		// Adapt off there is no ladder to drop along and the session has not
		// moved from that mode at any point. Dropping is Minstrel's fourth
		// stage, whose rationale is the one that applies here too: that rate
		// carries the frames the link is set up with, so if it is not working
		// the link is going away regardless.
		// Before the group is keyed, not after: the reply can be in hand
		// before the call that transmitted the group returns, and it must
		// find these frames counted as sent. The poll is the group's highest
		// sequence number.
		s.noteSent(first + uint16(idx[len(idx)-1])) //nolint:gosec // bounded above

		// answers takes a reply for what it confirms, and reports whether it
		// is this group's: see awaitAnswer.
		answers := func(f *wire.Frame) bool {
			before := outstanding(idx, confirmed)
			s.applyAck(f, first, first+uint16(idx[len(idx)-1]), confirmed) //nolint:gosec // bounded above
			return outstanding(idx, confirmed) < before
		}

		var replied, lastDitch bool
		var deadline time.Time
		for attempt := 0; !replied; attempt++ {
			if attempt > 0 {
				if !deadline.IsZero() && time.Now().After(deadline) {
					if lastDitch {
						break
					}
					// Exactly one attempt beyond the budget, and it happens
					// whether or not there is a more robust rung to make it
					// at. That is Minstrel's fourth stage, which always runs.
					// Granting it only when the ladder could still move was
					// tried, and it withheld the final attempt from precisely
					// the runs that had already walked to the bottom — the
					// ones needing it most.
					lastDitch = true
					// Said as it went. The drop is made only when rate
					// control has a ladder above the calling rung to drop
					// from; with the mode pinned, or the walk already at
					// that rung or under it, the attempt goes out where the
					// group is. The line said "at the most robust rung"
					// either way, which the calling rung is not: that name
					// is the bottom rung's everywhere else here.
					where := "retry budget spent; one last attempt, at the rung already held"
					if s.dropToCallingRung() {
						where = "retry budget spent; one last attempt, at the calling rung"
					}
					s.log.Info(where, "from", first+uint16(idx[0]), "mode", s.txMode()) //nolint:gosec // bounded above
				}
				round := s.backoffRound()
				// Not sooner than the frames this station has just asked
				// for can be heard arriving: see answerDue.
				wait := max(s.retryBackoff(round), s.answerDue())
				s.log.Info("no acknowledgement; retransmitting",
					"seqs", len(batch), "from", first+uint16(idx[0]), //nolint:gosec // bounded above
					"attempt", attempt+1, "round", round,
					"ack_timeout", s.cfg.AckTimeout*time.Duration(len(batch))*time.Duration(1+hops),
					"backoff", wait.Round(time.Millisecond))
				// The backoff is spent listening: see hearOut.
				late := s.hearOut(ctx, wait, answers)
				if !s.inSession(sess) {
					return ErrNotConnected
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if late != nil {
					replied = true
					for _, i := range idx {
						if !confirmed[i] {
							missed[i] = true
						}
					}
					continue
				}
				if s.foldPeerAck(first, idx, confirmed) {
					s.log.Debug("the group was acknowledged on the far end's own data, heard before retransmitting",
						"from", first+uint16(idx[0]), "frames", len(idx)) //nolint:gosec // bounded above
					replied = true
					continue
				}
			}
			if attempt > 0 {
				// Encoded again and not sent again, for the acknowledgement
				// it carries: see encode.
				if err := encode(); err != nil {
					return err
				}
			}
			began := time.Now()
			// Which rung each frame goes at is decided per attempt, not once
			// per group: a silence can move the ladder between attempts.
			cur := s.txMode()
			modes := s.groupRungs(idx, missed, sentAt)
			if modes != nil && !rb.BatchFitsAt(sizes, modes) {
				// Never let a lowered rung cost a transmission the current rung
				// can make. The group was trimmed for its first attempt; a
				// retry after a silence goes out a rung lower and may no longer
				// have room for a frame below that.
				s.log.Debug("no room to lower a frame; the group goes at the current rung",
					"mode", cur)
				modes = nil
			}
			// Every attempt, not only the first, may carry the identification:
			// a group retried until its deadline is minutes of callsign-less
			// frames on a poor channel (see sendGroupIdentifying).
			if err := s.sendGroupIdentifying(ctx, batch, modes); err != nil {
				return err
			}
			s.mu.Lock()
			s.unheard++
			s.mu.Unlock()
			for n, i := range idx {
				sentAt[i], missed[i] = cur, false
				if n < len(modes) && modes[n] != "" {
					sentAt[i] = modes[n]
				}
			}
			// Scale the wait with the group. AckTimeout is documented as
			// covering one frame plus two turnarounds, and the far end cannot
			// answer a group of four until it has demodulated all four — which
			// on a receiver with little headroom takes most of the group's own
			// airtime again. Measured: a four-frame QAM64-1/2 group is 5.0 s on
			// the air and a fixed 4 s wait expired before every single reply.
			// One hop is two turnarounds; each relay adds two more, so a
			// routed reply takes proportionally longer to come back. Without
			// this a healthy routed link times out every group and walks its
			// rung ladder down for nothing. hops is snapshotted under the lock
			// with everything else this loop reads.
			timeout := s.cfg.AckTimeout * time.Duration(len(batch)) * time.Duration(1+hops)
			f, err := s.awaitAnswer(ctx, timeout, answers)
			// The wait dispatches whatever else it hears, so the session can
			// end inside it: a DISC from the peer is answered and the session
			// closed there. Retrying after that kept retransmitting the group
			// into a closed session for the whole retry budget, and the
			// link-lost path below then finished the session a second time,
			// identifying once more and reporting a second disconnection with no
			// peer. sendData leaves a session that is no longer connected alone.
			//
			// And it can begin again inside it: see inSession.
			if !s.inSession(sess) {
				return ErrNotConnected
			}
			// A stop is not silence to step the ladder down over, and the
			// shutdown ends the session (see sendData).
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || f == nil {
				// No acknowledgement of its own arrived — but on a link
				// carrying traffic both ways the far end may already have
				// said so on the back of its own data. Believe that before
				// concluding anything: retransmitting a group the peer has
				// demonstrably reassembled wastes the airtime twice, once
				// sending it and once stepping the mode down for a failure
				// that did not happen.
				if s.foldPeerAck(first, idx, confirmed) {
					s.log.Debug("the group was acknowledged on the far end's own data",
						"from", first+uint16(idx[0]), "frames", len(idx)) //nolint:gosec // bounded above
					replied = true
					continue
				}
				s.log.Debug("waiting for an acknowledgement failed", "err", err)
				if s.rate != nil {
					// The polled frame drew no reply, so its rung has not
					// earned its polls, and the frame itself is taken as lost
					// at the rung it went at: its repeat goes one lower, as a
					// frame a reply named missing does. The silence cannot say
					// whether the poll or the answer died, and the two guesses
					// do not cost the same — a needlessly lowered poll is one
					// longer frame, a poll repeated where it died is another
					// AckTimeout for every frame of the group. It matters most
					// for a lone frame, which the poll rule leaves at the
					// current rung and only this can move before the ladder
					// does. Only the poll: the silence says nothing of the
					// frames before it.
					poll := idx[len(idx)-1]
					s.rate.spoil(sentAt[poll])
					missed[poll] = true
					// No reply at all is the failure that kills sessions: a
					// mode the far end cannot demodulate loses every retry
					// having never moved a byte. Step down before the next
					// attempt — the wire bytes are mode-independent, so the
					// retransmission simply goes out a rung lower.
					//
					s.rate.silence(s.log)
				}
				if attempt == 0 {
					deadline = began.Add(time.Duration(s.cfg.Retries) * time.Since(began))
				}
				continue
			}
			replied = true
			for _, i := range idx {
				// Whatever this group sent that the reply did not confirm, the
				// reply named missing: the bitmap is read as far as this
				// group's poll, so every frame of the group above the Ack has
				// its bit read, and an Ack above the poll confirms the whole
				// group. See groupRungs.
				if !confirmed[i] {
					missed[i] = true
				}
			}
			if attempt == 0 && s.rate != nil {
				// The first reply to the first transmission is a clean
				// measurement of first-try frame success — the statistic the
				// measured rate crossover is expressed in. Later attempts
				// are not: by then the group is a mix of ages. Each frame is
				// credited to the rung it went at; see observeGroup.
				byRung := map[string]tally{}
				for _, i := range idx {
					t := byRung[sentAt[i]]
					t.sent++
					if confirmed[i] {
						t.ok++
					}
					byRung[sentAt[i]] = t
				}
				s.rate.observeGroup(s.log, cur, byRung)
			}
		}
		if !replied {
			s.log.Warn("link lost: no acknowledgement inside the retry budget, "+
				"nor at the calling rung",
				"from", first+uint16(idx[0]), "mode", s.txMode(), //nolint:gosec // bounded above
				"unacknowledged_bytes", s.Outbound())
			s.identifyIfOwed(ctx)
			s.finishSession(s.Peer())
			return fmt.Errorf("arq: no acknowledgement for frame %d, link lost", first+uint16(idx[0])) //nolint:gosec // bounded above
		}

		for base < len(chunks) && confirmed[base] {
			s.mu.Lock()
			s.outbound = max(0, s.outbound-len(chunks[base]))
			s.mu.Unlock()
			base++
		}
	}
	return nil
}

// awaitAnswer waits for the reply to a group: the first ACK or SREJ that
// answers takes, which is one confirming a frame of the group that was not
// confirmed before. Any other is heard, and the wait goes on to its deadline.
//
// A receiver replies to a poll it has taken in, so its reply confirms the
// polled frame if it confirms nothing else. One that confirms nothing of the
// group is therefore not its answer: it is a copy of an earlier reply, or it
// comes from a station that does not conform or is not the peer. Taken for
// the answer, it had the whole group sent again at once, as a new group with
// a new retry budget and no backoff, and a far end that said the same at
// every poll kept this station transmitting without end: Send never returned
// and the session never closed. In a test on a channel with no airtime one
// frame went out thirteen million times in 20 s. Waited past, it leaves the
// budget, the backoff and the last attempt to do what they do for silence. A
// wait it does not end costs nothing when the real reply is right behind it,
// and the timeout when that was lost, which is what a lost reply costs.
//
// A receiver that conforms does leave the polled frame unconfirmed in one
// case, when it is too far above a hole to be held (accept). The hole is then
// what every attempt at the group begins with, inside the same budget.
func (s *Session) awaitAnswer(ctx context.Context, wait time.Duration, answers func(*wire.Frame) bool) (*wire.Frame, error) {
	for until := time.Now().Add(wait); ; {
		f, err := s.awaitAny(ctx, time.Until(until), wire.TypeAck, wire.TypeSREJ)
		if err != nil || answers(f) {
			return f, err
		}
		s.log.Debug("a reply that confirms nothing of the group sent; still waiting for its answer",
			"type", f.Type, "ack", f.Ack)
	}
}

// outstanding is how many of a group's frames are not confirmed.
func outstanding(idx []int, confirmed []bool) int {
	n := 0
	for _, i := range idx {
		if !confirmed[i] {
			n++
		}
	}
	return n
}

// inSession reports whether the station is still connected in the session
// with this identifier, which is what a send asks after every wait.
//
// Connected is not enough. A wait dispatches what it hears, and what it hears
// can end the session and begin another before it returns: the far end
// restarted, or tore its side down unheard, and calls again under a new
// identifier (dispatch, "peer reconnected under a new session"); or it
// disconnects and a third station's call is accepted. Either way the station
// is connected when the wait returns, to a session whose sequence space
// starts at 1 and that knows nothing of the data still waiting here. Sent on,
// the old group arrives numbered as the new session's first frames, and
// since a retransmission is encoded again at each attempt, under the new
// session's identifier: the far host is handed, as the first data of this
// session, data that was sent in another and possibly to another station.
// A delivered frame has to be one that was sent, in the session it was sent
// in. So the send ends there, with the data refused as any data is that has
// no session, and the new session is left alone (sendData).
//
// Before the retransmission was encoded per attempt it went out under the old
// identifier, which the far end ignores, until the retry budget ran out; the
// send then closed the new session for the old one's failure.
//
// The two are told apart by this station's own count of its sessions as well
// as by the identifier, because the identifier is the caller's to choose: one
// that closes a session and calls again under the same number, as a replayed
// recording of it does, opened a session this could not tell from the first.
func (s *Session) inSession(sess sessionRef) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == StateConnected && sess == sessionRef{s.sessID, s.sessNo}
}

// sessionRef names one session of this station's and no other.
type sessionRef struct {
	id uint32
	no uint64
}

// encodeIn is encodeSession for a frame that belongs to one session and must
// not be sent in another: it encodes nothing once the station has left the
// session the frame was built for. See inSession.
func (s *Session) encodeIn(sess sessionRef, f *wire.Frame) ([]byte, error) {
	s.mu.Lock()
	same := sess == sessionRef{s.sessID, s.sessNo}
	s.mu.Unlock()
	if !same {
		return nil, ErrNotConnected
	}
	return s.encodeSession(f)
}

// chunkLimit is how much host data goes in one frame, now.
//
// Config.MaxPayload is the modem's capacity at startup less this layer's own
// header, and it stays the ceiling. What moves is the modem's preference as it
// walks its ladder, so the limit is reduced by however far the preference has
// fallen below the capacity — which keeps the header allowance intact without
// this layer needing to know its size.
func (s *Session) chunkLimit() int {
	limit := s.cfg.MaxPayload
	if h, ok := s.tx.(PayloadHinter); ok {
		if preferred, maximum := h.PayloadHint(); preferred < maximum && maximum > 0 {
			limit = s.cfg.MaxPayload - (maximum - preferred)
		}
	}
	// A routed session spends part of every frame on its path extension, which
	// is not in the fixed overhead MaxPayload is measured against. Reserve it,
	// or a chunk sized to the ceiling plus the path overflows the frame and
	// Send fails mid-session — the dead link with nothing wrong with the
	// channel that BatchBudget's comment warns about, in the payload dimension.
	if over := s.routedPathOverhead(); over > 0 {
		limit -= over
	}
	if limit < 1 {
		limit = 1
	}
	return limit
}

// routedPathOverhead is what this session's path adds to every DATA frame, or
// 0 for a direct session.
//
// It is measured, not summed: the same empty frame is encoded with the path
// and without, and the difference is the cost. A sum of the parts was 2 octets
// short. A direct DATA frame carries no extensions, so it has no extension
// block at all; the path is the first extension, and it brings the block's
// 2-octet size field with it as well as its own type and length octets. The
// sum counted the TLV alone, a routed frame at full chunk size came out 2
// octets over what the modem carries, and a Send with a full chunk in it
// failed.
//
// A path the encoder refuses cannot be on a session Connect accepted, so the
// error branches are not expected to run. If one ever does, the answer must
// not be 0: reserving nothing is the one direction that puts a frame over the
// modem's capacity. The sum of the parts, this time with the block's size
// field, is reserved instead, and the log says so.
func (s *Session) routedPathOverhead() int {
	s.mu.Lock()
	path := s.path
	path.Origin = s.cfg.MyCall
	s.mu.Unlock()
	if len(path.Hops) == 0 {
		return 0
	}
	measured, err := func() (int, error) {
		direct, err := (&wire.Frame{Type: wire.TypeData}).Encode()
		if err != nil {
			return 0, err
		}
		f := &wire.Frame{Type: wire.TypeData}
		if err := wire.SetPath(f, path); err != nil {
			return 0, err
		}
		routed, err := f.Encode()
		if err != nil {
			return 0, err
		}
		return len(routed) - len(direct), nil
	}()
	if err != nil {
		// Block size (2), TLV type and length (2), then the value as
		// wire.EncodePath lays it out: the origin with its length octet, the
		// position and the hop count, and each hop with its length octet.
		sum := 2 + 2 + 1 + len(path.Origin) + 2
		for _, h := range path.Hops {
			sum += 1 + len(h)
		}
		s.log.Warn("could not measure the routed path's cost in a frame; reserving the sum of its parts",
			"octets", sum, "err", err)
		return sum
	}
	return measured
}

// notePeerAck remembers the cumulative acknowledgement riding on a frame the
// far end sent for its own reasons.
//
// A conforming station's cumulative acknowledgement cannot lie, only go
// stale: the field is stamped from rxSeq, which advances strictly in order, so
// it never claims a frame the far end has not actually reassembled. That is
// what makes it safe to believe one arriving on a data frame — and why only a
// higher value is kept, since a frame encoded before an earlier one but
// decoded after it would otherwise walk the knowledge backwards.
//
// Keeping only the highest is also why a value from a station that is not
// conforming must never get this far. One that acknowledges frames not yet
// sent would stand above every genuine one, and could confirm frames nobody has
// acknowledged, so both receive paths drop such a frame before it is dispatched
// (acksUnsent).
func (s *Session) notePeerAck(ack uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.peerAckSet || seqLE(s.peerAck, ack) {
		s.peerAck, s.peerAckSet = ack, true
	}
}

// forgetPeerAck drops the remembered acknowledgement. Every group begins with
// it, so what foldPeerAck reads arrived while the group in hand was waited for.
// (How old an Ack that arrives then can still be, when it is an old frame
// played back, is confirmThrough's to deal with.)
//
// Kept for the session, as it was, the value did not age. A far end that sent
// data early and then only received left its Ack standing while this station's
// numbers went by, and more than half the number space later seqLE read it as
// ahead: a group lost whole, with no reply, was confirmed by it and reported
// delivered. At exactly half, the fault was the mirror of that, and a genuine
// newer Ack was refused as the older of the two.
//
// Nothing is lost by it. When a group begins, every reply taken before it has
// been acted on, and a piggybacked Ack heard before the last of them is no
// higher than that reply's; the frames both cover are confirmed and are not in
// the group. Between messages there is nothing outstanding for one to confirm.
// (A far end's frames overtaking each other on the way is the exception, and
// costs one repeat.) It is dropped rather than compared with the group's first
// number and kept if above it, because that comparison would need the same care
// as the one this is for.
func (s *Session) forgetPeerAck() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peerAck, s.peerAckSet = 0, false
}

// foldPeerAck marks everything the far end's piggybacked acknowledgement
// covers, and reports whether that is the whole group.
//
// The gain is a turnaround, and it is only available on a link with traffic in
// both directions: when a station is sending as well as receiving, its data
// frames already say what it has. A lost ACK then costs nothing, because the
// next frame the far end sends repeats the same fact.
func (s *Session) foldPeerAck(first uint16, idx []int, confirmed []bool) bool {
	s.mu.Lock()
	ack, ok := s.peerAck, s.peerAckSet
	s.mu.Unlock()
	if !ok || !s.confirmThrough(ack, first, confirmed) {
		return false
	}
	// Answered only when *this group* is complete, which is why the group's
	// indices are passed rather than the whole message being inspected.
	// confirmed spans every chunk the caller holds, and the chunks after this
	// group have not been transmitted yet, so judging on all of them returns
	// false for every group but the last — the feature would look present and
	// do nothing on any transfer large enough to need it.
	if len(idx) == 0 {
		return false
	}
	for _, i := range idx {
		if !confirmed[i] {
			return false
		}
	}
	return true
}

// confirmThrough marks the chunks a cumulative Ack covers, and reports whether
// it can be read at all: an Ack above txSent confirms nothing.
//
// Only chunks that have been transmitted are compared with it. An Ack is
// accepted up to 32767 behind txSent, and a chunk still waiting its turn is
// above txSent, so the two can be more than half the number space apart, and
// seqLE then reads the chunk as covered. That took no long message: with twelve
// frames to send from 40001, an Ack of 7237 heard during the first group
// confirmed the frames from 40006 on, and Send reported delivered what had
// never gone out. A chunk at or below txSent is no further above the Ack than
// txSent is, and no further below it than its part is long (maxSpan), so what is
// compared here is always in range.
//
// The Ack is checked here although both receive paths have done so
// (acksUnsent). Nothing reaches this check today: a remembered Ack is dropped
// when a group begins (forgetPeerAck), and none is heard between that and the
// group being counted as sent. It is here so that the range above does not rest
// on that order: one judged before the numbers moved could be a group's length
// too old.
func (s *Session) confirmThrough(ack, first uint16, confirmed []bool) bool {
	s.mu.Lock()
	sent := s.txSent
	s.mu.Unlock()
	if !seqLE(ack, sent) {
		return false
	}
	for i := range confirmed {
		seq := first + uint16(i) //nolint:gosec // bounded by the slice
		if !seqLE(seq, sent) {
			break // this chunk and all after it are not sent yet
		}
		if seqLE(seq, ack) {
			confirmed[i] = true
		}
	}
	return true
}

// applyAck folds one acknowledgement into what the sender knows.
//
// Ack is cumulative: everything up to and including it arrived. A SREJ says
// the same and then adds a bitmap of what is still missing above it, so
// anything in the range of it that is read (below) and is *not* flagged has
// arrived too and must not be sent again.
//
// A clear bit can be believed whenever it is read. The far end pads its
// bitmap with set bits (sendAckOrSREJ), so a clear one is always a frame it
// held when it made the reply, and it holds or has delivered that frame for
// the rest of the session: a reply that arrives late, or a second time, can
// only confirm less than is true. That is what makes a reply safe to act on
// without knowing which poll it answers, and it rests on the far end
// conforming, which nothing in the frame shows.
//
// The bitmap is still read no further than the poll of the group being
// answered, as it was when padding was zeros and that bound was the only
// thing between a pad bit and a frame never sent. It costs a frame above the
// poll that the far end holds and no earlier reply confirmed, sent once more
// than it had to be, and it is kept because it is the one check here that
// does not depend on what the far end sent. It was never enough alone: a
// second copy of the SREJ that answered 1-4, Ack=0 naming frame 1, arriving
// as the reply to the group 1, 5, 6, 7 has its poll at 7, and its zero pad
// bits for 5-7 were read as arrived with frame 6 lost.
//
// The reply's Ack can be above that poll, and then no bit is read at all. A
// group cut short by the transmit-time limit can end below frames sent before
// it: frames 1-7 sent, 1 and 6 outstanding, frame 1 sent alone, and the answer
// is SREJ Ack=5 naming 6. Poll minus Ack is then 1 - 5 in sixteen bits, 65532,
// which bounded nothing. The Ack still confirms 1-5; the bits are above
// everything this reply was asked about.
//
// The Ack itself is checked against txSent: one above it acknowledges a frame
// never sent, and the frame is not acted on at all (acksUnsent). Nor is one in
// range compared with frames not sent yet: see confirmThrough.
func (s *Session) applyAck(f *wire.Frame, first, poll uint16, confirmed []bool) {
	if !s.confirmThrough(f.Ack, first, confirmed) {
		// Not reachable through awaitAny, which has dropped such a frame.
		// Checked again because everything below takes it as given.
		return
	}
	if f.Type != wire.TypeSREJ || !seqLE(f.Ack, poll) {
		return
	}
	// Ack is at or below the poll, so this difference cannot wrap.
	bits := min(len(f.Payload)*8, int(poll-f.Ack))
	for bit := 0; bit < bits; bit++ {
		seq := f.Ack + 1 + uint16(bit) //nolint:gosec // bounded by bits
		i := int(seq - first)
		if i < 0 || i >= len(confirmed) {
			continue
		}
		if f.Payload[bit/8]&(1<<(bit%8)) == 0 {
			confirmed[i] = true
		}
	}
}

// groupRungs names the rung each frame of a group goes at — "" for the
// current transmit rung — or returns nil when every frame goes at the current
// rung, which is always the case without rate control or a transceiver that
// can mix rungs in one transmission. Two kinds of frame go lower.
//
// The polled frame of a group of two or more goes one rung below the current
// rung until that rung has earned pollAtRungAfter clean first-try frames with
// this peer. The two frames are not worth the same: a dead unpolled frame
// costs one entry in the SREJ that the poll draws, and a dead poll draws no
// reply at all, so it costs AckTimeout for every frame of the group — 16 s
// after four frames at the shipped default — and a whole-group resend. On
// the air that silence, not the frames lost, was what separated the slow
// transfers from the fast (see RungBatcher). The rest of the group stays at
// the current rung, and that is how the rung earns its run: the poll below it
// draws the reply that measures it.
//
// A frame a reply has reported missing, or a poll whose transmission drew no
// reply, goes one rung below the rung it was lost at, and a repeat never goes
// back above the rung its last copy went at. A lost frame's failure was
// measured to repeat on an identical copy, so a repeat at the same rung mostly
// buys the same failure.
//
// A lone frame's poll is not lowered: it is the whole group, so a rung
// carrying only lone frames — stop-and-wait, a short reply, the tail of a
// message — could then never be measured. Nothing goes below the calling
// rung, where this session's own handshake was demonstrably heard (see
// atTheCallingRung), and nothing goes above the current rung.
//
// After a step up in a session's opening climb (rater.begin), until the new
// rung has earned its polls, the poll goes at the rung climbed from if that
// rung has earned its own, and one below it if not; and while that climb is
// unjudged a lone frame goes at the rung climbed from. The opening climbs on
// one group, so the rung below has seldom earned its eight frames by then,
// and a poll one under the new rung would ride a rung this session has not
// yet seen answered: on 2026-11-14 that was QAM64-1/2, dead in one direction,
// and every such group drew silence. Here a probe the path cannot carry comes
// back as an SREJ. The cost is a lone frame that cannot judge the climb, so a
// session sending only lone frames after it ends with it unjudged
// (rater.settle).
func (s *Session) groupRungs(idx []int, missed []bool, sentAt []string) []string {
	if s.rate == nil {
		return nil
	}
	if _, ok := s.tx.(RungBatcher); !ok {
		return nil
	}
	names := s.rate.ladderNames()
	cur := s.txMode()
	at := func(mode string) int {
		for i, n := range names {
			if n == mode {
				return i
			}
		}
		return -1
	}
	ci := at(cur)
	if ci < 0 {
		return nil
	}
	floor := min(callingRungIndex, len(names)-1)
	// base is the rung the opening climb stepped up from while the rung it
	// reached has not earned its polls; otherwise the current rung, and then
	// every line below is the rule that was here before.
	base := ci
	if !s.rate.proven(cur) {
		if b := at(s.rate.climbedFrom()); b >= 0 && b < ci {
			base = b
		}
	}
	trial := base < ci && s.rate.onOpeningTrial()
	var modes []string
	for n, i := range idx {
		r := ci
		if li := at(sentAt[i]); li >= 0 {
			r = min(r, max(floor, li))
			if missed[i] {
				r = min(r, max(floor, li-1))
			}
		}
		if n == len(idx)-1 && !s.rate.proven(cur) {
			if len(idx) > 1 {
				pr := ci - 1
				if base < ci {
					pr = base
					if !s.rate.proven(names[base]) {
						pr = base - 1
					}
				}
				r = min(r, max(floor, pr))
			} else if trial {
				r = min(r, max(floor, base))
			}
		}
		if r < ci {
			if modes == nil {
				modes = make([]string, len(idx))
			}
			modes[n] = names[r]
		}
	}
	return modes
}

// sendGroupIdentifying is sendGroupAt for a transmission a connected station
// makes on its own account — a data group, or the reply to one — with the
// station's identification at its front once the interval has lapsed.
//
// The timer alone cannot keep the interval. The run loop consults it between
// requests, and a host write is one request: every group of it, and every
// retry of every group, goes out before the loop looks at the timer again. The
// host interface passes up to 4096 bytes at a time, which takes more than the
// 30 s tick below about 137 B/s, and 61-142 B/s was measured on the bench
// (see Config.Adapt) — so with a 9-minute interval one slow write could carry a
// station past the 10-minute ceiling on frames that name nobody (SPEC §30.7).
// Every transmission therefore looks at the interval itself.
//
// The identification goes first and in the same transmission, as a call's
// does (see sendIdentified), at the calling rung where the session is above it
// (see idRung), so the transmission still ends on the frame the far station is
// waiting for. Where the two cannot share one transmission — no room under the
// transmit-time limit, or a transceiver that cannot batch or cannot mix rungs —
// it goes alone, first, at the calling rung. After the frames instead, it would
// be keyed into whatever the far station sends next: on the air an
// identification keyed after the CONNACK overlapped the caller's first data
// group in four transfers of four, where the carrier drop ahead of the CONNECT
// cost the CONNECT in two (2026-09-25).
func (s *Session) sendGroupIdentifying(ctx context.Context, frames [][]byte, modes []string) error {
	if !s.idLapsed() {
		return s.sendGroupAt(ctx, frames, modes)
	}
	id, err := s.idFrame()
	if err != nil {
		return err
	}
	all := append([][]byte{id}, frames...)
	var allModes []string
	if at := s.idRung(); at != "" || modes != nil {
		allModes = make([]string, len(all))
		allModes[0] = at
		copy(allModes[1:], modes)
	}
	if s.oneKeyupFitsAt(all, allModes) {
		if err := s.sendGroupAt(ctx, all, allModes); err != nil {
			return err
		}
		s.markIdentified()
		return nil
	}
	if err := s.atTheCallingRung(func() error { return s.identify(ctx) }); err != nil {
		return err
	}
	return s.sendGroupAt(ctx, frames, modes)
}

// idRung names the rung an identification goes at inside a transmission of
// other frames, as SendBatchAt reads it: the calling rung where rate control
// is on and the session is above it, and "" — the current rung — otherwise.
// It is where atTheCallingRung would put the identification on its own.
func (s *Session) idRung() string {
	if s.rate == nil {
		return ""
	}
	names := s.rate.ladderNames()
	cur := s.txMode()
	floor := min(callingRungIndex, len(names)-1)
	for i, n := range names {
		if n == cur && i > floor {
			return names[floor]
		}
	}
	return ""
}

// oneKeyupFitsAt is oneKeyupFits for frames at the rungs modes names, as
// SendBatchAt reads them; nil puts every frame at the current rung. Naming a
// rung needs a transceiver that can mix them in one transmission.
func (s *Session) oneKeyupFitsAt(frames [][]byte, modes []string) bool {
	if modes == nil {
		return s.oneKeyupFits(frames...)
	}
	rb, ok := s.tx.(RungBatcher)
	if !ok {
		return false
	}
	sizes := make([]int, len(frames))
	for i, f := range frames {
		sizes[i] = len(f)
	}
	return rb.BatchFitsAt(sizes, modes)
}

// sendGroupAt is sendGroup with the rungs groupRungs chose, where there are
// any to honour.
func (s *Session) sendGroupAt(ctx context.Context, frames [][]byte, modes []string) error {
	if rb, ok := s.tx.(RungBatcher); ok && modes != nil {
		if err := rb.SendBatchAt(ctx, frames, modes); err != nil {
			return err
		}
		s.noteTransmitted()
		return nil
	}
	return s.sendGroup(ctx, frames)
}

// sendGroup puts a whole window on the air in one transmission where the
// transceiver can do that, and one at a time where it cannot.
func (s *Session) sendGroup(ctx context.Context, frames [][]byte) error {
	if b, ok := s.tx.(BatchTransceiver); ok {
		if err := b.SendBatch(ctx, frames); err != nil {
			return err
		}
		s.noteTransmitted()
		return nil
	}
	for _, raw := range frames {
		if err := s.send(ctx, raw); err != nil {
			return err
		}
	}
	return nil
}

// noteSent records that DATA up to seq is on the air, or about to be.
func (s *Session) noteSent(seq uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seqLE(s.txSent, seq) {
		s.txSent = seq
	}
}

// acksUnsent reports, and logs, a frame whose acknowledgement cites a DATA
// sequence number this session has not transmitted. Such a frame is not to be
// acted on at all (SPEC §30.5.4): not taken as the answer to a poll, not
// remembered as a piggybacked acknowledgement, its payload not delivered, and
// nothing transmitted for it.
//
// A conforming receiver cannot send one. Its Ack is its contiguous delivery
// point, which only a frame that was transmitted can advance. So the frame
// comes from a faulty implementation or from a third party citing the session
// identifier, and in either case it has shown that what it says about this
// station's frames is not knowledge of them. Reading it as an acknowledgement
// of everything that was sent would give the one frame known to be wrong the
// most credit a frame can have: Send would report delivered what nobody has
// said arrived.
//
// Ignored, it costs the sender nothing it had. The wait it arrived in goes on
// to its deadline, so an honest reply behind it is still heard, and a far end
// that sends nothing else is a far end that never answers: the retry budget
// ends the session with the error that always has. There is deliberately no
// count of violations that ends it sooner. That would be a new way for a
// third party to take a session down, where today it has to forge a DISC.
//
// Only the frames whose Ack is read are judged: ACK, SREJ and DATA. NAK and
// MODE carry the field and are not acted on at all, and the frames of a
// teardown are addressed frames, which have no Ack: nothing here stands in the
// way of a DISC.
func (s *Session) acksUnsent(f *wire.Frame) bool {
	switch f.Type {
	case wire.TypeAck, wire.TypeSREJ, wire.TypeData:
	default:
		return false
	}
	s.mu.Lock()
	sent := s.txSent
	s.mu.Unlock()
	if seqLE(f.Ack, sent) {
		return false
	}
	s.log.Warn("ignored a frame acknowledging data that was never sent",
		"type", f.Type, "session", f.Session, "ack", f.Ack, "highest_sent", sent)
	return true
}

// seqLE compares sequence numbers that wrap, so a session may run past 65535
// frames without the comparison inverting. It is right only for two numbers less
// than half the number space, 32768, apart, which it cannot check: a number
// kept to be compared later has to be renewed or dropped before the others have
// moved that far.
func seqLE(a, b uint16) bool { return int16(b-a) >= 0 } //nolint:gosec // wraparound is the point

// await waits for a specific frame type, processing anything else that arrives.
func (s *Session) await(ctx context.Context, want wire.Type, timeout time.Duration) (*wire.Frame, error) {
	return s.awaitAny(ctx, timeout, want)
}

// awaitAny waits for the first frame of any of the given types.
//
// A windowed sender cannot know which it will get: a clean window comes back
// as an ACK, a window with a hole in it as a SREJ, and both are answers.
func (s *Session) awaitAny(ctx context.Context, timeout time.Duration, want ...wire.Type) (*wire.Frame, error) {
	wanted := func(t wire.Type) bool {
		for _, w := range want {
			if t == w {
				return true
			}
		}
		return false
	}
	s.mu.Lock()
	connected, sess := s.state == StateConnected, sessionRef{s.sessID, s.sessNo}
	s.mu.Unlock()
	deadline := time.After(timeout)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, fmt.Errorf("arq: timed out waiting for %s", want)
		case raw, ok := <-s.tx.Frames():
			if !ok {
				return nil, ErrReceiverStopped
			}
			// Ready in the same moment as the cancellation, and picked: not
			// acted on, for the reason Run gives. A DISC dispatched from here
			// closed the session behind a DISCACK the radio refused to send.
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			f, err := wire.Decode(raw)
			if err != nil {
				// handleIncoming logs this, but await does not go through it,
				// so without this line every frame heard while waiting for an
				// acknowledgement was invisible. That made the live count
				// uncomparable with an offline decode of the same audio, which
				// is the one diagnostic that separates a capture-path fault
				// from a waveform fault.
				if !s.reportedVersion(raw, err) {
					s.log.Debug("heard an undecodable frame while waiting",
						"want", want, "bytes", len(raw), "err", err)
				}
				continue
			}
			s.noteHeard(f)
			if !s.forMe(f) {
				// A frame this station is named to relay is not repeated here,
				// nor later (SPEC §10.10.4). Repeating means a keyup of our own
				// while the reply we are waiting for may be arriving, on top of
				// it; and assembling the repeat drains the receive channel into
				// the hold that only the run loop reads (collectRepeats), so the
				// awaited ACK, SREJ or CONNACK would be put aside and the wait
				// would time out with its answer in hand. The endpoints' own
				// retransmissions recover the frame once the wait is over. Said
				// at Info, because a relay that drops what it was named to carry
				// is otherwise invisible to its operator.
				if _, relay := s.repeatOf(f); relay {
					s.log.Info("not repeating a frame while waiting for a reply of our own",
						"want", want, "src", f.Src, "dst", f.Dst, "type", f.Type)
				} else {
					s.log.Debug("heard a frame for another station while waiting",
						"want", want, "src", f.Src, "dst", f.Dst, "type", f.Type)
				}
				continue
			}
			// Before the frame can be taken for the reply being waited for:
			// an ACK carrying a critical extension this build does not
			// implement may mean something other than what an ACK means here,
			// and one bearing a trailer nothing here can read is not an ACK
			// this station can take.
			if s.authUnread(f) || s.unknownCritical(f) {
				continue
			}
			// Nor one acknowledging frames that were never sent. Dropped
			// here, with the wait left running, rather than returned and
			// refused by the caller: the reply this is waiting for may be
			// right behind it, and a wait cut short would be a silence the
			// rate control steps down over.
			if s.acksUnsent(f) {
				continue
			}
			s.log.Debug("frame received", "type", f.Type, "src", f.Src, "dst", f.Dst,
				"seq", f.Seq, "ack", f.Ack, "bytes", len(f.Payload))
			// Here too, not only in handleIncoming: an acknowledgement is
			// returned straight to the caller from this loop and never reaches
			// the dispatcher, so a long transfer whose only inbound traffic is
			// acknowledgements would have aged out as a silent peer while it
			// was working perfectly.
			s.heard(f)
			if wanted(f.Type) {
				return f, nil
			}
			s.dispatch(ctx, f)
			// The reply waited for in a session cannot come once it is
			// over. Waited out, the rest of the time (16 s for a group of
			// four at the defaults) was the next session's: the host's data
			// for it, and every other request, stood behind the wait.
			if connected && !s.inSession(sess) {
				return nil, errSessionOver
			}
		}
	}
}

// errSessionOver ends a wait for a reply in a session that has ended.
var errSessionOver = errors.New("arq: the session ended during the wait")

// heard records that the far end is still there. Called from both receive
// paths — the dispatcher and the acknowledgement wait — because they are
// separate loops and a frame passes through exactly one of them.
// heard records that our *peer* is still there, and only our peer.
//
// It used to record any frame that passed forMe, which was harmless while
// the only unaddressed frames we accepted were identification and beacons.
// Accepting general calls changed that: a CQ from a station we are not
// talking to is heard on a busy channel every few seconds, and it was
// postponing the peer-gone backstop every time. Measured with a 30 s
// identification interval — a vanished peer was written off after 90 s on a
// silent channel, and never at all with one unrelated station calling CQ
// every two seconds. A liveness timer that anybody on the frequency can
// reset is not a liveness timer.
//
// Only a frame that cites the session counts (L-5 of the 2026-12-28 security
// review). A frame bearing the peer's callsign used to count as well,
// whatever session it cited, and a callsign is public: a station that had
// never heard the session held a dead one open with one identification in
// the peer's name every few intervals, and this station sat connected to
// nobody, refusing every other caller busy. The identifier is what such a
// station does not have. So the peer's general call and an identification
// of its that cites no session say nothing here, and what keeps an idle
// session up is the identification each end sends on its interval, which
// cites the session (maybeIdentify; a general call made in a session
// identifies the same way, see sendCQ, and the identification sent with a
// refusal, which cites none, is kept from standing in for it, see
// answerCall).
//
// The probe types are excluded outright, whatever they cite: both carry
// Session 0 by their own rule, and a probe arriving mid-session is answered
// by nobody.
//
// BEACON is excluded as well, since it began to carry datagrams (SPEC
// §30.15). A station in a session sends none, and the type's own rule is
// that it changes no state, which it did not keep while one citing the live
// session reset the count of unanswered transmissions below.
func (s *Session) heard(f *wire.Frame) {
	if f.Type == wire.TypePing || f.Type == wire.TypePong || f.Type == wire.TypeBeacon {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateConnected {
		return
	}
	// Our own transmission, heard back through the capture path, is not
	// evidence that anybody is still there. It cites our session — every frame
	// we send in one does — so without this it satisfies the test below and
	// holds the backstop open forever: a station whose peer has gone off the
	// air identifies every IDInterval, hears itself, and never times out.
	// noteHeard already refuses our own Src for the same reason, and puts it
	// well: a list that reports the operator's own station as traffic is
	// reporting an audio-routing fault as a contact. A session frame of our
	// own has no Src to tell it by; forMe has dropped it by the mark of the
	// end that sent it before it gets here.
	//
	// Read from cfg rather than through callsigns(), which takes s.mu — held
	// here, and Go mutexes do not nest.
	if f.Src != "" {
		for _, mine := range append([]string{s.cfg.MyCall}, s.cfg.Aliases...) {
			if wire.SameCall(f.Src, mine) {
				return
			}
		}
	}
	if f.Session == 0 || f.Session != s.sessID {
		return
	}
	s.lastHeard = time.Now()
	// A session frame starts the count of transmissions nothing came back
	// from again (backoffRound), and whatever this station asked for with a
	// selective reject, it is not waiting blind for any more. Only a session
	// frame: the count has to move alike at both ends, and DATA, ACK and SREJ
	// are what an exchange is made of. The peer's identification says it is
	// there, which is what lastHeard is for, and nothing about the exchange;
	// counted here, one heard between two collisions would set this end back
	// and not the other. It cites the session, so the type is what tells it
	// apart.
	if !f.Type.CarriesCallsigns() {
		s.unheard, s.askedAt = 0, time.Time{}
	}
}

// forMe decides whether a frame is ours to act on.
//
// Addressed frames are matched against every callsign we answer to. Session
// frames carry no callsigns, so they belong to whichever session they cite —
// and are accepted only while that session is ours. Without the session check,
// an unaddressed frame from any station on the channel would be treated as part
// of our conversation.
//
// A general call has to escape both rules, and the way it escapes them is what
// makes it work. It cites no session — a stranger's CQ belongs to no
// conversation of ours, and matching it by session identifier would silently
// drop every CQ ever heard, which is the entire discovery loop. And it names no
// station, because it is addressed to everyone. So it is accepted on the
// strength of its type, from anybody, which is safe for one specific reason:
// the dispatcher below treats a CQ as information and nothing else. It opens no
// session, changes no state and causes no transmission. That is the property
// that has to hold if this rule is to stay defensible.
//
// The broadcast exemption is confined to the types that mean it. It used to
// apply to every addressed type, which meant a CONNECT sent to the pseudo-call
// "CQ" was accepted as though it had named us — a station could open a session
// here without knowing the callsign it was calling.
func (s *Session) forMe(f *wire.Frame) bool {
	s.mu.Lock()
	sess, answered := s.sessID, s.answered
	live := s.state == StateConnected || s.state == StateConnecting
	s.mu.Unlock()

	// A route is read before anything else, because it says whether the
	// frame has arrived at all. One that has not completed its route has been
	// overheard before the relay carried it the rest of the way, and it is
	// not this station's to act on yet, whatever its type (SPEC §10.10.4).
	// Our own relay() ran before this and declined it, so this is its
	// destination, or a bystander, hearing a frame mid-route.
	//
	// Only the session frames and a CONNECT were held to that (L-9 of the
	// 2026-12-28 security review). Where the two ends of a routed session
	// hear each other as well as the relay, a DISC was answered from the
	// direct copy, the answer keyed into the relay's repeat of it, and then
	// answered again from the relay's copy; a CONNACK ended or opened a call
	// before the relay had carried it; and an identification citing the
	// session counted as hearing the peer.
	//
	// A route that cannot be read gives nothing to judge by, and a frame
	// that cannot be placed on its route is not acted on either.
	//
	// A CONNECT is left to dispatch in both cases, which says in the log that
	// a call was heard in transit and answers one whose route it cannot read
	// with the refusal the caller is owed.
	p, routed, err := wire.PathOf(f)
	if f.Type != wire.TypeConnect && (err != nil || (routed && !p.Delivered())) {
		return false
	}

	if !f.Type.CarriesCallsigns() {
		// A routed session frame carries no Src, but its path names the
		// station that first sent it. If that is us, this is our own frame
		// come back off a relay — never the peer's — and acting on it would
		// file our own payload into our receive stream and mis-advance our
		// window. The radio echo filter cannot catch this one: a relay
		// re-encodes with the path advanced, so the bytes differ from what we
		// sent. Refusing here also keeps it out of heard(), so our own traffic
		// cannot hold the liveness backstop open.
		if routed && s.answersTo(p.Origin) {
			return false
		}
		if !live || sess == 0 || f.Session != sess {
			return false
		}
		// It cites our session; whose is it? A session frame carries the
		// mark of the end that sent it (markedFrom), and the two ends of a
		// session always differ in it, so one bearing ours is our own,
		// heard again: off a repeater that plays back what it hears, or
		// from anybody who recorded it (M-3 of the 2026-12-28 security
		// review). The radio drops an exact copy of what it has just sent
		// only for a few seconds, and the path check above knows a frame
		// by its origin only on a route. Acted on, our own DATA went to
		// our own host as the peer's, and our own ACK confirmed to us what
		// the peer never received. Dropped here, it stays out of heard()
		// too, where it would say a peer that has gone is still there.
		if (f.Flags&wire.FlagAnswerer != 0) == answered {
			return false
		}
		return true
	}
	if f.Dst == "" || wire.IsBroadcast(f.Dst) {
		switch f.Type {
		case wire.TypeID, wire.TypeBeacon, wire.TypeCQ:
			// One-to-many by design: identification, beacons and general calls
			// name no station because they are meant for every station.
			//
			// Every station but the one that sent it. These carry a Src, so
			// unlike a session frame they CAN be attributed, and a station
			// hearing its own transmission back would otherwise report its own
			// CQ to the host as a general call from itself.
			//
			// Scoped to this branch deliberately. The same test at the top of
			// forMe would also refuse an addressed CONNECT, and a station MUST
			// answer or refuse every CONNECT addressed to it rather than go
			// silent — so where two stations disagree about who owns a
			// callsign, an ordinary alias misconfiguration, the blanket form
			// kills a legitimate call without a word.
			for _, mine := range s.callsigns() {
				if f.Src != "" && wire.SameCall(f.Src, mine) {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	for _, mine := range s.callsigns() {
		if wire.SameCall(f.Dst, mine) {
			return true
		}
	}
	return false
}

// callKey is a callsign in the form two stations compare it: ASCII letters
// upper-cased and every other octet as it is, the folding wire.SameCall uses
// (SPEC §10.12). The crossed-call tiebreak orders these octet by octet, and
// per-peer state is keyed by them, so a peer matches its own entry exactly
// when SameCall says it is the same station.
func callKey(call string) string {
	b := []byte(strings.TrimSpace(call))
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// matchedCallsign reports which of our callsigns a frame was addressed to.
func (s *Session) matchedCallsign(dst string) string {
	for _, mine := range s.callsigns() {
		if wire.SameCall(dst, mine) {
			return mine
		}
	}
	return s.myCall()
}

func (s *Session) handleIncoming(ctx context.Context, raw []byte) {
	f, err := wire.Decode(raw)
	if err != nil {
		// Someone else's traffic, a corrupted frame, or a version we do not
		// speak. Either way it is evidence the channel is in use.
		// The energy that carried it already tripped the squelch, which
		// reports channel occupancy to the host on both edges (internal/radio);
		// a per-frame busy signal here would be a second, edge-less source that
		// could only ever latch ON.
		if !s.reportedVersion(raw, err) {
			s.log.Debug("heard an undecodable frame", "bytes", len(raw), "err", err)
		}
		return
	}
	s.noteHeard(f)
	// Before the addressed-to-me test, and that ordering is the point: a
	// frame being relayed is addressed to somebody else, which is exactly
	// what makes it this station's business to carry.
	if s.relay(ctx, f) {
		return
	}
	if !s.forMe(f) {
		// The most common way to see this is a callsign mismatch between the
		// two stations' configurations, so name names.
		s.log.Debug("heard a frame addressed to another station",
			"src", f.Src, "dst", f.Dst, "type", f.Type, "we_answer_to", strings.Join(s.callsigns(), ","))
		return
	}
	// After the relay, not before: a relay acts on the route alone, which it
	// implements, and must carry every frame it is named to (SPEC §10.10.4)
	// whatever else the frame says. Checked ahead of the relay, it would have
	// a digipeater drop exactly the frames a newer pair of endpoints relies on
	// it to carry.
	if s.authUnread(f) || s.unknownCritical(f) {
		return
	}
	// Before it counts as heard from the peer, as in awaitAny.
	if s.acksUnsent(f) {
		return
	}
	s.log.Debug("frame received", "type", f.Type, "src", f.Src, "dst", f.Dst, "seq", f.Seq, "bytes", len(f.Payload))
	s.heard(f)
	s.dispatch(ctx, f)
}

// unknownCritical reports, and logs, a frame addressed to this station that
// carries a critical extension this build does not implement. It is not to be
// acted on (SPEC §10.10.2): a sender marks an extension critical when
// proceeding without it would be wrong, so delivering the payload of such a
// DATA, taking such an ACK as an answer, or tearing a session down on such a
// DISC would each act on a frame whose meaning this station does not know.
// Only a CONNECT has a reply that can say why, so it goes on to dispatch and is
// refused there with ReasonUnsupportedCritical; anything else is dropped, and
// nothing is transmitted for it.
func (s *Session) unknownCritical(f *wire.Frame) bool {
	if f.Type == wire.TypeConnect {
		return false
	}
	unknown := f.UnknownCriticalExtensions(criticalExtensionsImplemented)
	if len(unknown) == 0 {
		return false
	}
	s.log.Info("ignored a frame carrying a critical extension this build does not implement",
		"type", f.Type, "src", f.Src, "session", f.Session, "extensions", unknown)
	return true
}

// authUnread reports, and logs, a frame addressed to this station that bears
// FlagAuth. The flag says an authentication trailer follows the payload, and
// the frame does not say how long it is: only the suite selected for the
// session knows where the payload ends (SPEC §10.5.2). This version selects
// no suite, in any session, so the answer is always the same: the frame is
// not acted on at all, whatever its type, and nothing is transmitted for it.
// A version that does select one accepts the flag in that session and in no
// other, which is the only change to make here.
//
// It used to be acted on with the flag ignored, trailer and all. A DATA
// frame's trailer reached the host as data nobody sent, and that would have
// been every released station's answer to an authenticated frame: to act on
// it unchecked, and hand over its tag as payload.
//
// A CONNECT is dropped like the rest and draws no refusal, unlike one with a
// critical extension (unknownCritical). The flag is a critical flag this
// station cannot honour, and a frame with any other such bit is dropped at
// decoding, a CONNECT included; and no design for the flag puts it on a
// CONNECT, since a suite is selected by the answer to one
// (docs/EXTENSIONS.md). A relay is not affected: it has repeated the frame
// before this is asked, on the route alone.
func (s *Session) authUnread(f *wire.Frame) bool {
	if f.Flags&wire.FlagAuth == 0 {
		return false
	}
	s.log.Info("ignored a frame bearing an authentication trailer: no suite is selected to read it with",
		"type", f.Type, "src", f.Src, "session", f.Session)
	return true
}

// versionWarnEvery is how often a frame of another protocol version is
// reported at Warn. Often enough that an operator who looks at the log while a
// station is calling sees why nothing answers; seldom enough that a busy
// channel of newer stations cannot fill the log.
const versionWarnEvery = 5 * time.Minute

// reportedVersion reports a frame Decode refused for its protocol version, at
// Warn and at most once per versionWarnEvery, and says whether it did.
// Everything else undecodable stays at Debug, where it always was.
//
// Such a frame decoded at the physical layer, so the operator sees a good frame
// arrive (the PHY reports its quality at Info) and then nothing at all: no
// answer, no contact in the heard list. That is a number that does not make
// sense, and the one thing this layer knows that explains it went only to
// Debug. Nothing is transmitted in reply: no v1 exchange carries a reason for
// it (SPEC §10.4, §30.13). Which version the other end speaks is all that can
// be said; the frame may come from another implementation as well as from
// another build of this one.
func (s *Session) reportedVersion(raw []byte, err error) bool {
	if !errors.Is(err, wire.ErrVersion) {
		return false
	}
	if !s.versionWarnedAt.IsZero() && time.Since(s.versionWarnedAt) < versionWarnEvery {
		return false
	}
	s.versionWarnedAt = time.Now()
	v, _ := wire.PeekVersion(raw)
	s.log.Warn("heard a frame of a protocol version this station does not speak, and ignored it; "+
		"the sending station cannot be worked until one end changes version",
		"version", v, "speaks", wire.Version, "bytes", len(raw), "next_report_after", versionWarnEvery)
	return true
}

func (s *Session) dispatch(ctx context.Context, f *wire.Frame) {
	switch f.Type {
	case wire.TypeID:
		// Informational.

	case wire.TypeBeacon:
		// An unconnected datagram, or nothing: see handleBeacon. Like a CQ
		// it is accepted from anybody on its type, so like a CQ it may
		// only ever be reported.
		s.handleBeacon(f)

	case wire.TypeCQ:
		// A general call, and the only thing done with it is to tell the host.
		// Nothing here answers it, keys the transmitter or touches session
		// state — see forMe above, whose acceptance rule depends on that being
		// true.
		bw := string(f.Payload)
		if err := validCQBandwidth(bw); err != nil {
			// The token came off the air and the host protocol above is line
			// delimited, so one we cannot vouch for is dropped rather than
			// passed on. The call itself still goes up: a station heard is the
			// point of the frame, and a missing width is a smaller loss than a
			// missing contact.
			s.log.Debug("CQ carries an unusable bandwidth token", "src", f.Src, "err", err)
			bw = ""
		}
		s.emit(Event{Kind: EventCQ, Peer: f.Src, Bandwidth: bw})

	case wire.TypePing:
		// A probe addressed to this station. It reaches here only because it
		// named us: forMe's broadcast exemption covers identification, beacons
		// and general calls and nothing else, so a PING to CQ or ALL is refused
		// before dispatch — which is what lets this be the one accepted frame
		// from a stranger that causes a transmission without the pile-up a
		// broadcast probe would produce. handlePing answers or stays silent;
		// it never refuses out loud.
		s.handlePing(ctx, f, time.Now())

	case wire.TypePong:
		// An answer nobody is waiting for: the probe path takes its own PONG
		// out of the wait loop before dispatch sees it, so anything arriving
		// here is unsolicited. Dropped without an event — a host may not be
		// made to render a result off an unrequested frame from a stranger.
		s.log.Debug("heard an unsolicited PONG", "from", f.Src)

	case wire.TypeConnAck:
		// Not the answer to a call of ours: a call takes those out of its own
		// wait. Outside one, a CONNACK means something only to a station in
		// a session, and only as its peer's question.
		s.denyCall(ctx, f)

	case wire.TypeConnect:
		s.mu.Lock()
		listening, state, ours := s.listen, s.state, s.sessID
		s.mu.Unlock()

		if f.Src == "" {
			// A CONNECT with no source callsign names no station to answer:
			// its CONNACK would be addressed to "" and no conforming caller
			// accepts one (§30.3), and adopting the session would attribute
			// the conversation to nobody. Drop it silently -- "answer or
			// refuse, never stay silent" (§30.4.3) is owed to a real caller,
			// and this frame identifies none. No conforming v1 station emits
			// it.
			s.log.Debug("ignoring a CONNECT with no source callsign", "dst", f.Dst)
			return
		}

		// Where the answer goes, settled before anything is answered: a call
		// that arrived by a route is answered along the same route, reversed,
		// whatever the answer is. The caller's path names the hops out; the
		// answer has to name them back, or the CONNACK goes out addressed to a
		// station that no relay will carry it to and the caller times out
		// having been heard perfectly.
		var back wire.Path
		if p, ok, err := wire.PathOf(f); err != nil {
			// No route to turn around, so the refusal goes direct: the best
			// this station can do for a caller whose frame it cannot read.
			s.log.Info("refused connect: malformed path", "from", f.Src, "err", err)
			_ = s.answerCall(ctx, f, wire.Path{}, wire.ReasonProtocolError)
			return
		} else if ok {
			if !p.Delivered() {
				// Heard straight from the caller, before the relay has
				// repeated it: the frame still has hops to make, so it has not
				// yet arrived here as a call. Neither answered nor refused —
				// the relay's copy is, once, by the route. Refusals used to go
				// out for both copies, the first keyed into the relay's repeat.
				s.log.Info("ignoring a call still in transit",
					"from", f.Src, "to", f.Dst, "next_hop", p.NextHop())
				return
			}
			back = reversePath(p)
		}

		if state == StateDisconnecting {
			// Tearing a session down is still being in it, and nobody is let in
			// before it ends — a third station, and the peer too, whichever
			// session it cites. A third station used to be accepted here, and
			// the teardown then finished by closing the session that was now
			// the caller's: no DISC, and the host told CONNECTED to the caller
			// and then DISCONNECTED about the old peer.
			//
			// The peer re-sending the closing session's CONNECT never saw it
			// open, and a re-answer would reopen what this station is closing.
			// Under a new session it is the restarted-peer case, but that rule
			// ends a lockout that would otherwise last forever, and a teardown
			// ends by itself within its wait for the DISCACK. Accepting would
			// need disconnect() to notice its session had been replaced, which
			// is the bug above over again; the caller's next attempt is
			// answered instead.
			s.log.Info("refused connect: busy closing a session",
				"from", f.Src, "closing", s.Peer())
			_ = s.answerCall(ctx, f, back, wire.ReasonBusy)
			return
		}

		if state == StateConnected {
			// The far end retried because our acknowledgement was lost. Answer
			// again rather than staying silent, or the caller gives up while we
			// sit connected to a station that has gone away.
			if f.Session == ours {
				// Our answer was lost; answer again, robustly and at once.
				// If it went out at a rung the caller can hear, with time to
				// spare and not by a relay, the rung is not what the caller
				// missed: the preamble arrived while its radio was still
				// coming back to receive. Hold carrier longer first.
				//
				// Asked about the airtime first: a repeat that is not
				// answered must not count as an answer that went unheard.
				if !s.mayAnswer(&s.callerAir, "a repeated call answered again", f) {
					return
				}
				heard := time.Now()
				s.repeatedCall(len(back.Hops) > 0)
				if s.answerCall(ctx, f, back, wire.ReasonNormal) == nil {
					s.replied(heard)
				}
				return
			}
			if peer := s.Peer(); wire.SameCall(f.Src, peer) {
				// A new session identifier from the station we believe we are
				// already talking to. It is not a retry: it restarted, or it
				// tore its side down and we never heard, which is exactly what
				// happens when its own carrier sense was jammed and its
				// teardown frame never went out. Or it is somebody else using
				// its callsign, which peerIsBack finds out.
				//
				// Dropping this was a lockout with no way back: we would sit
				// connected to a station that had gone, forever, refusing the
				// only frame it could use to reach us, while it burned its
				// retry budget on every attempt. Measured, and it did not heal
				// on its own.
				if !s.peerIsBack(ctx, f, back) {
					return
				}
				s.log.Info("peer reconnected under a new session; releasing the old one",
					"peer", f.Src, "was", ours, "now", f.Session)
				s.finishSession(peer)
				s.mu.Lock()
				listening = s.listen
				s.mu.Unlock()
				// and fall through to the ordinary accept below
			} else {
				// Someone else, while we are busy. Say so: an unwilling
				// station and an absent one are indistinguishable from
				// silence, and the caller would otherwise spend its whole
				// retry budget finding out.
				_ = s.answerCall(ctx, f, back, wire.ReasonBusy)
				return
			}
		}
		// A call of our own is in flight and somebody else is calling: we are
		// as busy as a station in a session, and say so the same way, listening
		// or not. When listening this used to answer, and the call — never
		// answered itself — then took the new session for its own crossed call
		// and told the host it had reached the station it called.
		if state == StateConnecting && !wire.SameCall(f.Src, s.Peer()) {
			s.log.Info("refused connect: busy with a call of our own",
				"from", f.Src, "calling", s.Peer())
			_ = s.answerCall(ctx, f, back, wire.ReasonBusy)
			return
		}
		// Two stations calling each other in the same moment. Both are in
		// StateConnecting, each holds a session identifier the other has
		// never seen, and until now which one survived was decided by which
		// frame happened to land first — a coin flip that could leave the
		// pair numbering two different conversations, or bouncing refusals
		// off each other while both retry budgets drain.
		//
		// The rule is the smallest one that both ends can apply alone and
		// reach opposite answers: the alphabetically lower callsign's call
		// wins. No negotiation, no extra frame, no dependence on timing. The
		// station that loses abandons its own call and answers, and the one
		// that wins ignores the crossing call and waits for the answer it is
		// owed — which arrives, because the loser is about to send it.
		if state == StateConnecting {
			// Folded as every callsign comparison is, in ASCII alone (see
			// callKey): a tiebreak the two ends compute differently is no
			// tiebreak, and Unicode upper-casing put "SM0åA" before "SM0ÅB"
			// where the octets of the folded forms put it after.
			mine, theirs := callKey(s.myCall()), callKey(f.Src)
			if mine < theirs {
				s.log.Info("our calls crossed; ours wins the tiebreak",
					"peer", f.Src, "ignoring", "their call")
				return
			}
			s.log.Info("our calls crossed; theirs wins the tiebreak",
				"peer", f.Src, "abandoning", "our call")
			// Fall through and answer. Connect's own loop sees the session
			// come up inbound and returns success rather than tearing it
			// down when its unanswered call finally times out.
			listening = true
		}
		if !listening {
			// Say so rather than staying silent: an unwilling station and an
			// absent one are otherwise indistinguishable, and the caller burns
			// its whole retry budget finding out.
			s.log.Info("refused connect: not listening (start with -listen or send LISTEN ON)", "from", f.Src)
			_ = s.answerCall(ctx, f, back, wire.ReasonNotAccepting)
			return
		}

		// A session identifier of zero is the sentinel for "no session" —
		// newSessionID refuses to mint one, connectionless frames carry it,
		// and probes rely on it. Adopting it from a call would open a session
		// whose own identifier says it is not a session: every later frame
		// would be indistinguishable from connectionless traffic, and the
		// peer-gone backstop keys on exactly that distinction.
		if f.Session == 0 {
			s.log.Info("refused connect: session identifier zero is reserved", "from", f.Src)
			_ = s.answerCall(ctx, f, back, wire.ReasonProtocolError)
			return
		}
		// The critical/optional split is only worth having if somebody
		// enforces it, and until now nobody did: UnknownCriticalExtensions
		// had no caller outside its own test, so a call carrying a critical
		// parameter this build does not implement was accepted and the
		// parameter silently ignored — which is precisely the "subtly broken
		// session" the wire package's own comment warns against. A sender
		// marks an extension critical when proceeding without it would be
		// wrong; the only honest answer is to refuse and say why.
		if unknown := f.UnknownCriticalExtensions(criticalExtensionsImplemented); len(unknown) > 0 {
			s.log.Info("refused connect: critical extension this build does not implement",
				"from", f.Src, "types", unknown)
			_ = s.answerCall(ctx, f, back, wire.ReasonUnsupportedCritical)
			return
		}

		// Taking a call is on a bound too, a wide one (callerAir). Silent when
		// it is spent, and the station stays free. Not where the call crossed
		// one of ours: that session is one this station's host asked for.
		if state != StateConnecting && !s.mayAnswer(&s.callerAir, "accepting a call", f) {
			return
		}

		s.emit(Event{Kind: EventPending, Peer: f.Src})
		called := s.matchedCallsign(f.Dst)
		s.mu.Lock()
		wasID, wasCalledAs, wasPath, wasAnswered := s.sessID, s.calledAs, s.path, s.answered
		s.sessID, s.txSeq, s.txSent, s.rxSeq = f.Session, 0, 0, 0
		s.answered = true
		s.unheard, s.askedAt, s.stale = 0, time.Time{}, 0
		s.peerAck, s.peerAckSet = 0, false
		s.pending = nil
		s.calledAs = called
		s.path = back
		s.mu.Unlock()
		s.beginLead(f.Src)
		heard := time.Now()
		// The answer goes out at the calling rung, not at this station's
		// ceiling. A caller who has never heard us has no session to adapt
		// with, and an acknowledgement at QAM64-3/4 to a station that called
		// at QPSK-1/2 was measured arriving as exactly one undecodable frame.
		// Data adapts once the session is up; the handshake must simply work.
		//
		// Accepting identifies, in the same transmission and ahead of the
		// CONNACK, so the CONNACK is the last thing on our carrier and the
		// caller's first data follows its end (see sendIdentified). A
		// re-answer to a repeated call sends no second ID: this one did.
		if err := s.atTheCallingRung(func() error {
			s.spendIdentified(wire.TypeConnAck, f.Src)
			return s.sendIdentified(ctx, wire.TypeConnAck, f.Src, wire.ReasonNormal, nil, true)
		}); err != nil {
			// No session after all, so put back what the CONNECT displaced.
			// A station that lost a crossed call is still making its own:
			// left adopted, its remaining CONNECTs cited the peer's session
			// and route, and they went at the configured lead rather than the
			// one its call began with.
			s.mu.Lock()
			s.sessID, s.calledAs, s.path, s.answered = wasID, wasCalledAs, wasPath, wasAnswered
			s.mu.Unlock()
			if state == StateConnecting {
				s.beginLead(s.Peer())
			} else {
				s.restoreLead()
			}
			s.emit(Event{Kind: EventCancelPending, Peer: f.Src})
			return
		}
		s.replied(heard)
		// After the CONNACK and not before: a send that fails leaves no
		// session, and the ladder untouched. Before the state changes, so the
		// first acknowledgement already goes from the opening rung (capped,
		// as every acknowledgement is, at the rung the caller's data decoded
		// at). Not on a repeated call's re-answer above, which is the same
		// session continuing.
		if s.rate != nil {
			s.rate.begin(s.log, s.rungIndex())
		}
		no := s.sessionOpened(f.Src)
		s.emit(Event{Kind: EventConnected, Peer: f.Src, Inbound: true,
			CalledAs: called, Via: s.route(), Session: no})

	case wire.TypeData:
		if s.State() != StateConnected {
			return
		}
		s.notePeerAck(f.Ack)
		heard := time.Now()
		repeat := s.alreadyHeld(f.Seq)
		for _, p := range s.accept(f) {
			if !s.deliver(ctx, p) {
				return // stopping: nothing to acknowledge to, and no host to give it to
			}
		}
		// Before replying, not after: the point is that this acknowledgement
		// goes out at the lower rung, since the previous one at the higher
		// rung is what was missed.
		if s.rate != nil && s.replyUnheard() {
			s.rate.silence(s.log)
		}
		// Reply once per group, after the frame that asked for one. A sender
		// that never sets Poll — the old stop-and-wait behaviour — still gets
		// an acknowledgement per frame, because it polls on every frame.
		if f.Flags&wire.FlagPoll != 0 {
			// A poll repeating a frame we already hold says our last reply
			// went unheard; a new one says it was heard. Once per group, on
			// the frame that asked, so a lost reply is one piece of evidence
			// however many frames the sender repeats with it.
			s.polled(repeat)
			// Cap the acknowledgement's rung at the one this frame decoded
			// at, where the transceiver can: a pure receiver's rater never
			// moves, so without this the ack goes out at the ceiling and, on
			// a link poor enough to need a step-down, is the least likely
			// rung to arrive. See AckRungCapper.
			send := func() error { return s.sendAckOrSREJ(ctx) }
			if capper, ok := s.tx.(AckRungCapper); ok {
				send = func() error { return capper.AtRxCappedRung(func() error { return s.sendAckOrSREJ(ctx) }) }
			}
			if err := send(); err != nil {
				// This used to be discarded. Every way it can fail —
				// the monitor interlock, a payload over the modem's
				// limit, the transmit-time cap, carrier sense giving
				// up, a dead device — produces a receiver that decodes
				// everything and answers nothing, and only carrier
				// sense left a line behind. A silent link that says
				// why is a bug report; one that does not is a week.
				s.log.Warn("could not transmit the acknowledgement for a polled frame; "+
					"the sender will get no reply and will retransmit the whole group",
					"seq", f.Seq, "err", err)
			} else {
				s.replied(heard)
			}
		}

	case wire.TypeDisc:
		if s.callDenied(f) {
			s.log.Info("our peer is still in the session: the call in its name was not its own",
				"peer", s.Peer(), "call", f.Session)
			return
		}
		s.mu.Lock()
		ours, last, connected, answered := s.sessID, s.lastID, s.state == StateConnected, s.answered
		lastPath := s.lastPath
		s.mu.Unlock()
		switch {
		case connected && f.Session == ours:
			// At the calling rung, as every frame of a teardown goes (see
			// disconnect): a station that has only received may still be at
			// its ceiling, and the DISC it answers says nothing about the way
			// back.
			//
			// With the identification ahead of it, in the same transmission:
			// this is the answering station's last transmission of the
			// communication, and it used to end on a DISCACK and no ID. First,
			// not after, and in one keyup: the disconnecting station keys its
			// own closing identification as soon as the DISCACK decodes, and
			// an ID keyed after the DISCACK would land on it.
			//
			// Always sent, and charged to the store its session was opened
			// on: the bound is on opening the next.
			_ = s.atTheCallingRung(func() error {
				if answered {
					s.spendIdentified(wire.TypeDiscAck, f.Src)
				}
				return s.sendIdentified(ctx, wire.TypeDiscAck, f.Src, wire.ReasonNormal, nil, false)
			})
			s.finishSession(s.Peer())
		case last != 0 && f.Session == last:
			// A teardown for the session we just closed: our acknowledgement
			// was lost, so answer again rather than letting the peer retry all
			// the way to its own timeout. Along that session's route, or a
			// peer that hears us only through its relay never gets it, and
			// citing session 0 (§30.10.1): whatever session is current now
			// is not the one being answered. At the calling rung, as the
			// first answer went, borrowed as answerCall borrows it for a
			// repeated call so that a session now under way keeps its rung.
			// The rung held now is whatever the closed session left behind or
			// the next one has reached since, and neither says anything about
			// the way back to this peer.
			//
			// Identified, ahead of it and in the same transmission, as the
			// first answer was. That one carried the identification that
			// ended the communication, and this is one more transmission
			// after it: sent bare, it was the last word of a station that is
			// idle by now, for up to an interval. The identification
			// takes the closed session's route as the DISCACK does, as the
			// first answer's took it.
			//
			// Bounded, because whoever heard that DISC can send it again for
			// as long as no other session has closed since.
			if !s.mayAnswer(&s.answerAir, "a disconnect repeated for a session already closed", f) {
				break
			}
			raw, err := s.frameBytesOn(0, lastPath, wire.TypeDiscAck, f.Src, wire.ReasonNormal, nil)
			if err != nil {
				break
			}
			id, err := s.frameBytesOn(0, lastPath, wire.TypeID, "", wire.ReasonNormal, []byte(s.myCall()))
			if err != nil {
				break
			}
			//
			// And not counted as the identification of a session this
			// station may be in by now: it cites none (answerCall).
			_ = s.identifyingOutsideTheSession(func() error {
				return s.atTheCallingRung(func() error {
					s.spendAnswer(&s.answerAir, len(lastPath.Hops), id, raw)
					return s.sendWithID(ctx, id, raw, false)
				})
			})
		}
	}
}

// answerCall transmits the CONNACK answering the CONNECT f when the answer is
// not the acceptance: a refusal, or a repeated call answered again. Every such
// CONNACK goes out here, and the acceptance itself follows the same two rules.
//
// Back along the route the call came by, which dispatch has already turned
// around — not the route of this station's own session or call, which is what
// sendFrame would stamp. Every refusal used to go that way: direct when this
// station had no route of its own, so a caller that came through a relay never
// heard it and spent its whole retry budget on a station that had answered;
// along this station's route when it had one, so that route's relay repeated a
// CONNACK meant for somebody else.
//
// Citing the identifier of the CONNECT it answers, the one the caller chose,
// and never the one this station holds (H-1 of the 2026-12-28 security
// review). For a repeated call answered again the two are the same. For a
// refusal they are not, and the refusal used to carry this station's own:
// the session it was in, the call it was making, the session it was closing.
// Session frames are taken on the identifier alone, and a DISC too, so one
// CONNECT under any callsign told a station that had heard nothing all it
// needed to put its data into that session as the peer's, end it, or answer
// the call in flight as the station called. Citing the caller's own tells
// the caller nothing it did not send, and lets it know the refusal is for
// its call and not somebody else's (connect).
//
// At the calling rung, exactly as the acceptance is: a caller who has never
// heard us has no session to adapt with, and a refusal it cannot demodulate is
// indistinguishable from the silence the protocol forbids -- it burns its whole
// retry budget on a station that did answer.
//
// A refusal identifies, as the acceptance does and in the same shape: in one
// transmission, the CONNACK last, or the CONNACK first and the identification
// after it where the two cannot share (see sendIdentified). It is a
// transmission by this station like any other, often the only one an idle
// station makes, and it went out naming nobody. The identification goes the
// way the CONNACK goes, by the same route, so a relay that carries the one
// carries the other, and it cites no session: the caller's identifier is not
// this station's to identify under, and its own is not the caller's to know.
// A re-answer to a repeated call does not identify again: the acceptance it
// repeats did.
//
// In a session, that identification does not count as the one the interval
// brings (lastIDAt is put back). The interval's cites the session, and it is
// all the peer hears of an idle station (heard): were a refusal's to stand in
// for it, a station that called this one every few minutes would keep it from
// ever sending the frame its peer is listening for, and the peer would give
// the session up with both stations still in it. The cost is an
// identification sooner than the interval asked, after a refusal.
//
// Every answer made here is drawn on a bounded store of airtime, a refusal on
// answerAir and a repeated acceptance on callerAir with the acceptance itself,
// and none is sent when that is spent: ErrNotKeyed says so. One CONNECT under
// any callsign draws a transmission of about its own length from a station
// that is not even listening, and by a route the CONNECT names, from up to
// two relays as well. The route is still followed: a caller that came through
// a relay hears nothing that does not come back by it. It is charged for
// instead (spendAnswer).
func (s *Session) answerCall(ctx context.Context, f *wire.Frame, back wire.Path, reason wire.Reason) error {
	air := &s.answerAir
	if reason == wire.ReasonNormal {
		air = &s.callerAir
	}
	if !s.mayAnswer(air, "a call", f) {
		return notKeyed(errors.New("arq: no airtime left to answer a call"))
	}
	raw, err := s.frameBytesOn(f.Session, back, wire.TypeConnAck, f.Src, reason, nil)
	if err != nil {
		return err
	}
	if reason == wire.ReasonNormal {
		return s.atTheCallingRung(func() error {
			s.spendAnswer(air, len(back.Hops), raw)
			return s.send(ctx, raw)
		})
	}
	id, err := s.frameBytesOn(0, back, wire.TypeID, "", wire.ReasonNormal, []byte(s.myCall()))
	if err != nil {
		return err
	}
	return s.identifyingOutsideTheSession(func() error {
		return s.atTheCallingRung(func() error {
			s.spendAnswer(air, len(back.Hops), id, raw)
			return s.sendWithID(ctx, id, raw, true)
		})
	})
}

// identifyingOutsideTheSession runs a transmission whose identification
// cites no session, and in a session keeps that identification from counting
// as the one the interval brings: lastIDAt is put back. answerCall says why.
// There are three such transmissions, and a station that has never heard the
// session can draw each of them: the refusal of a call, the answer to a DISC
// repeated for the session before this one, and a frame repeated for others
// when the interval has run out (transmitRepeats).
func (s *Session) identifyingOutsideTheSession(send func() error) error {
	s.mu.Lock()
	inSession, identifiedAt := s.state == StateConnected, s.lastIDAt
	s.mu.Unlock()
	err := send()
	if inSession {
		s.mu.Lock()
		s.lastIDAt = identifiedAt
		s.mu.Unlock()
	}
	return err
}

func (s *Session) sendFrame(ctx context.Context, t wire.Type, dst string, reason wire.Reason, payload []byte) error {
	raw, err := s.frameBytes(t, dst, reason, payload)
	if err != nil {
		return err
	}
	if err := s.send(ctx, raw); err != nil {
		return err
	}
	if t == wire.TypeID {
		s.markIdentified()
	}
	return nil
}

// sendIdentified puts this station's identification on the air with one more
// frame: in a single transmission, the identification first, wherever that
// can be done.
//
// Two keyups where one would do cost more than the second lead-in. On the
// air (2026-09-25, four transfers between a fast and a slow radio) an
// identification sent as a transmission of its own, at either end of the
// handshake, cost a frame beside it. A carrier drop between the caller's ID
// and its CONNECT made the answering radio mute its receiver for
// 0.86-0.93 s, and the first CONNECT landed in that mute in two of the four
// transfers. The answerer's ID, keyed after its CONNACK, overlapped the
// caller's first data group in all four: in three the caller keyed as soon
// as the CONNACK decoded, and carrier sense cannot see an FM carrier through
// an open squelch; in the fourth, carrier sense held the ID until it keyed
// over the group's last frame. With the ID first and the other frame last,
// the transmission ends on the frame the far station is waiting for, and
// whatever it sends next follows the end of our carrier as every reply does.
//
// Where the two cannot share a transmission they go as two, and idAfter
// says in which order. A call and a CQ owe their identification before the
// frame; an answer puts the CONNACK first, because an ID keyed ahead of it
// would leave a carrier drop in front of exactly the frame the caller is
// waiting for — the drop that cost the CONNECT above. An identification
// that fails after its frame went out is logged, not returned: the frame is
// on the air and the exchange goes on.
func (s *Session) sendIdentified(ctx context.Context, t wire.Type, dst string, reason wire.Reason, payload []byte, idAfter bool) error {
	id, err := s.idFrame()
	if err != nil {
		return err
	}
	raw, err := s.frameBytes(t, dst, reason, payload)
	if err != nil {
		return err
	}
	return s.sendWithID(ctx, id, raw, idAfter)
}

// sendWithID transmits an encoded identification and frame; see
// sendIdentified.
func (s *Session) sendWithID(ctx context.Context, id, raw []byte, idAfter bool) error {
	if s.oneKeyupFits(id, raw) {
		if err := s.sendGroup(ctx, [][]byte{id, raw}); err != nil {
			return err
		}
		s.markIdentified()
		return nil
	}
	if idAfter {
		if err := s.send(ctx, raw); err != nil {
			return err
		}
		if err := s.send(ctx, id); err != nil {
			s.log.Warn("could not transmit the identification owed after this frame", "err", err)
			return nil
		}
		s.markIdentified()
		return nil
	}
	if err := s.send(ctx, id); err != nil {
		return err
	}
	s.markIdentified()
	return s.send(ctx, raw)
}

// oneKeyupFits reports whether these frames can go out as one transmission:
// the transceiver can batch and the transmit-time limit has room for all of
// them.
//
// A routed session shares too. Its relays repeat what they decode from one
// transmission in one of their own (see transmitRepeats), so the ID and the
// frame it travels with stay a single keyup at every hop. When relays
// repeated frame by frame this refused a routed session, because sharing at
// the endpoint only moved the carrier drop to the relay, just ahead of the
// CONNACK.
func (s *Session) oneKeyupFits(frames ...[]byte) bool {
	if _, ok := s.tx.(BatchTransceiver); !ok {
		return false
	}
	return s.budgetRoom(frames) >= len(frames)
}

// budgetRoom reports how many of these frames, in order, a transmit-time
// limit lets one transmission carry: all of them where there is no limit.
// At least 1 for any frames at all, as BatchBudget promises.
func (s *Session) budgetRoom(frames [][]byte) int {
	bb, ok := s.tx.(BatchBudget)
	if !ok || len(frames) == 0 {
		return len(frames)
	}
	sizes := make([]int, len(frames))
	for i, f := range frames {
		sizes[i] = len(f)
	}
	return max(1, min(bb.MaxBatch(sizes), len(frames)))
}

// identificationOwed reports whether anything has gone on the air since this
// station last identified.
func (s *Session) identificationOwed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.txSinceID
}

func (s *Session) markIdentified() {
	s.mu.Lock()
	s.lastIDAt = time.Now()
	s.txSinceID, s.idOwed = false, false
	s.mu.Unlock()
}

// noteTransmitted records that something has gone on the air. A transmission
// that carried an identification is marked identified after it, which clears
// this again.
func (s *Session) noteTransmitted() {
	s.mu.Lock()
	s.txSinceID = true
	s.mu.Unlock()
}

// send is tx.Send for every frame this station transmits. With sendGroup,
// sendGroupAt and transmitBuilt it is the only way to the air, which is what
// lets identifyIfOwed know whether anything has gone out since the last
// identification.
func (s *Session) send(ctx context.Context, raw []byte) error {
	if err := s.tx.Send(ctx, raw); err != nil {
		return err
	}
	s.noteTransmitted()
	return nil
}

// frameBytes encodes a frame from this station, stamped with the current
// session and, on a routed session, its route.
func (s *Session) frameBytes(t wire.Type, dst string, reason wire.Reason, payload []byte) ([]byte, error) {
	s.mu.Lock()
	sess, path := s.sessID, s.path
	s.mu.Unlock()
	return s.frameBytesOn(sess, path, t, dst, reason, payload)
}

// frameBytesOn is frameBytes for a session and route other than the current
// ones.
func (s *Session) frameBytesOn(sess uint32, path wire.Path, t wire.Type, dst string, reason wire.Reason, payload []byte) ([]byte, error) {
	mycall := s.myCall()
	f := &wire.Frame{
		Type: t, Session: sess, Reason: reason,
		Src: mycall, Dst: dst, Payload: payload,
	}
	// A routed session puts its route on every frame, not only on the CONNECT.
	// The relay decides what to repeat from the path alone, so the reply half
	// needs it too or it has no route home. Origin is this station: a relayed
	// frame carries who first sent it, so the far end (and we ourselves,
	// hearing it come back off the relay) can tell whose it is.
	if len(path.Hops) > 0 {
		path.Origin = mycall
		if err := wire.SetPath(f, path); err != nil {
			return nil, err
		}
	}
	return f.Encode()
}

// markedFrom is a session frame's flags with the mark of the end that sends
// it: wire.FlagAnswerer from the station that answered the session's CONNECT,
// and not from the one that sent it. forMe drops a frame that bears this
// station's own.
func markedFrom(flags uint8, answered bool) uint8 {
	if answered {
		return flags | wire.FlagAnswerer
	}
	return flags &^ wire.FlagAnswerer
}

// encodeSession fills in the fields every session frame carries — the session
// id, the piggybacked cumulative acknowledgement and the mark of the end
// sending it — and encodes it.
func (s *Session) encodeSession(f *wire.Frame) ([]byte, error) {
	s.mu.Lock()
	f.Session, f.Ack = s.sessID, s.rxSeq
	f.Flags = markedFrom(f.Flags, s.answered)
	path := s.path
	mycall := s.cfg.MyCall
	s.mu.Unlock()
	// A routed session's DATA has to carry the route, or the relay — which
	// decides what to repeat from the path alone, independent of frame type —
	// never sees it, and the data half of the session moves nothing. No
	// CarriesCallsigns gate: this function encodes exactly the types for which
	// that returns false, which is precisely why they were invisible to the
	// relay. Origin is stamped so the frame is attributable despite carrying
	// no Src on the wire.
	if len(path.Hops) > 0 {
		path.Origin = mycall
		if err := wire.SetPath(f, path); err != nil {
			return nil, err
		}
	}
	return f.Encode()
}

// recvMarginWindows sizes the receive window's reassembly bound, in units of
// Config.Window. A conforming sender never has more than one window
// outstanding past the last cumulative acknowledgement, but the peer's window
// is its own configuration and nothing obliges it to equal ours, so the bound
// is several windows rather than one. The asymmetry decides how many: a
// legitimate frame dropped at the margin costs one retransmission, which the
// sender already owes the moment its window reopens, while a frame held past
// it costs memory for as long as the session lives. Eight of the default
// window is 32 frames — far beyond any reordering selective repeat can
// produce, and at most a few hundred kilobytes of pending payload even at the
// wide profile's frame size.
const recvMarginWindows = 8

// accept files one received data frame and returns whatever has become
// deliverable as a result.
//
// Data must reach the host in the order it was sent, so a frame that arrives
// with a gap before it is held until the gap is filled. Holding rather than
// dropping is the whole value of a window: one lost frame costs one
// retransmission instead of everything sent after it.
func (s *Session) accept(f *wire.Frame) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	if seqLE(f.Seq, s.rxSeq) {
		// Already delivered, so the far end did not hear our reply. That is
		// the one failure signal an answering station ever gets about its own
		// transmit mode, and replyUnheard turns a run of them into a step.
		s.stale++
		return nil
	}
	// The pending map is the one buffer in this layer whose size the far end
	// controls: every out-of-order frame adds an entry, and until this check
	// a peer that numbered frames far past anything deliverable — broken, or
	// hostile — grew it without limit. A frame beyond the margin is ignored
	// silently, like any frame the protocol cannot yet use: the sender
	// retransmits it when the window opens. See recvMarginWindows for how
	// the bound is sized. After the seqLE check above the distance ahead is
	// 1..32768, so the uint16 difference compares without a wrap hazard.
	if int(f.Seq-s.rxSeq) > recvMarginWindows*max(1, s.cfg.Window) {
		return nil
	}
	s.stale = 0
	if s.pending == nil {
		s.pending = map[uint16][]byte{}
	}
	if _, dup := s.pending[f.Seq]; dup {
		return nil
	}
	// Copy: the frame's payload aliases the receive buffer, and this one is
	// held across calls rather than used and dropped.
	s.pending[f.Seq] = append([]byte(nil), f.Payload...)

	var out [][]byte
	for {
		next := s.rxSeq + 1
		p, ok := s.pending[next]
		if !ok {
			break
		}
		delete(s.pending, next)
		s.rxSeq = next
		if len(p) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// alreadyHeld reports whether seq is a frame we already have, delivered or
// waiting on a gap. The sender repeats one only when it did not hear our reply
// to it: after an acknowledgement it moves on, and after a selective reject it
// sends only the holes.
func (s *Session) alreadyHeld(seq uint16) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seqLE(seq, s.rxSeq) {
		return true
	}
	_, ok := s.pending[seq]
	return ok
}

// replyUnheard reports whether enough already-delivered frames have arrived in
// a row to conclude that our acknowledgements are not reaching the far end,
// clearing the run when it says yes so one burst produces one step.
func (s *Session) replyUnheard() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stale < staleBeforeStepDown {
		return false
	}
	s.stale = 0
	return true
}

// sendAckOrSREJ answers a group: a plain acknowledgement when everything up to
// this point arrived, and a selective reject naming the holes when it did not.
//
// The bitmap starts at the first frame we are missing and sets one bit per
// sequence number missing, up to the highest frame held, so the sender
// resends exactly those and nothing else; past that frame it is padded with
// set bits.
func (s *Session) sendAckOrSREJ(ctx context.Context) error {
	s.mu.Lock()
	sess, rx := s.sessID, s.rxSeq
	path := s.path
	mycall := s.cfg.MyCall
	flags := markedFrom(0, s.answered)
	var highest uint16
	var holes bool
	for seq := range s.pending {
		if !holes || !seqLE(seq, highest) {
			highest, holes = seq, true
		}
	}
	var bitmap []byte
	if holes {
		n := int(highest - rx) // frames above the contiguous run
		bitmap = make([]byte, (n+7)/8)
		for i := 0; i < n; i++ {
			if _, have := s.pending[rx+1+uint16(i)]; !have { //nolint:gosec // bounded by n
				bitmap[i/8] |= 1 << (i % 8)
			}
		}
		// The bits left over in the last octet are set, like a frame that is
		// missing (H-2 of the 2026-12-28 security review). A clear bit says
		// "this frame arrived", and the sender may read this reply late, or
		// twice: after it has sent frames this station had not seen when the
		// reply was made. Padding sent as zeros said those had arrived. With
		// every clear bit a frame held here, nothing in the bitmap stops
		// being true, and a set bit read late costs one retransmission.
		for i := n; i < len(bitmap)*8; i++ {
			bitmap[i/8] |= 1 << (i % 8)
		}
	}
	s.mu.Unlock()

	t := wire.TypeAck
	if len(bitmap) > 0 {
		t = wire.TypeSREJ
	}
	f := &wire.Frame{Type: t, Session: sess, Flags: flags, Ack: rx, Payload: bitmap}
	// The reply half of a routed session travels the route too. Attached here
	// rather than through encodeSession on purpose: encodeSession re-reads
	// rxSeq under a fresh lock and would stamp an Ack newer than the rx this
	// bitmap was sized against, desyncing the two. Origin is this station.
	if len(path.Hops) > 0 {
		path.Origin = mycall
		if err := wire.SetPath(f, path); err != nil {
			return err
		}
	}
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	// The reply carries the identification when it is due, as a data group
	// does (see sendGroupIdentifying). A station that only receives otherwise
	// identifies on its timer alone, as a keyup of its own at whatever moment
	// the timer fires, which in a transfer is most likely while the sender is
	// keying its next group.
	if s.idLapsed() {
		err = s.sendGroupIdentifying(ctx, [][]byte{raw}, nil)
	} else {
		err = s.send(ctx, raw)
	}
	if err == nil && t == wire.TypeSREJ {
		s.mu.Lock()
		s.askedAt = time.Now()
		s.mu.Unlock()
	}
	return err
}

// answerDue is how much longer a retransmission of this station's own has to
// wait for the frames it has just asked the far end for, with a selective
// reject, to become audible.
//
// A selective reject is answered at once: the far end retransmits what was
// named missing with no backoff, because it has been told and has nothing to
// wait for. This station cannot hear that coming. The far end has to receive
// the reject, find the channel clear by its carrier sense's own slots, and
// hold its carrier for its lead before anything is modulated, and a carrier
// alone is FM quieting, which carrier sense does not see. If this station's
// own timeout runs out in that time and it draws from the early quarter, it
// keys onto the answer to its own request.
//
// That is what two stations do after sending over each other with groups of
// different lengths: the one with the short group hears the end of the long
// one, asks for the frames it lost, and its own frame, unacknowledged, times
// out within the same second. Measured at the shipped defaults (internal/link
// TestCollisionAtShippedDefaults with LINK_COLLISION_CHUNKS_A=3, 2026-12-28):
// the answer was transmitted over in 7 runs of 20 without this wait and in
// none of 20 with it (docs/RELEASE-NOTES.md).
//
// The wait is the one the late quarter keeps clear for the same reason
// (retryBackoff): a quarter of the acknowledgement timeout plus this
// station's lead, standing in for the far end's. At the shipped defaults
// that is 1.5 s from the end of the reject. From there to the answer's first
// modulated sample is the far end's capture latency, its carrier sense's
// slots and its lead: 0.8 to 1.0 s in four runs read for it, where the
// slots took 100 to 300 ms, and a slot more at half the odds each time
// (radio's Persistence). A first try at half a second plus the lead was
// transmitted over in one run of five, with the slots at 300 ms. Once the
// answer is audible the station is listening to it (hearOut), and any frame
// heard ends the wait (heard).
func (s *Session) answerDue() time.Duration {
	s.mu.Lock()
	at := s.askedAt
	s.mu.Unlock()
	if at.IsZero() {
		return 0
	}
	clearBy := s.cfg.AckTimeout / 4
	if ls, ok := s.tx.(LeadStretcher); ok {
		clearBy += ls.LeadTime()
	}
	return max(0, clearBy-time.Since(at))
}

// identify transmits the station's callsign in clear text.
func (s *Session) identify(ctx context.Context) error {
	return s.sendFrame(ctx, wire.TypeID, "", wire.ReasonNormal, []byte(s.myCall()))
}

// idFrame encodes the identification identify would send, for a caller that
// puts it in a transmission with other frames and marks it sent itself.
func (s *Session) idFrame() ([]byte, error) {
	return s.frameBytes(wire.TypeID, "", wire.ReasonNormal, []byte(s.myCall()))
}

// maxIDInterval is the longest a station may go without identifying (SPEC
// §30.7). New replaces a configured interval above it.
const maxIDInterval = 10 * time.Minute

// idLapsed reports whether the identification interval has run out since this
// station last identified: the configured one, or, configured within a look at
// the timers of the ceiling, the ceiling less that look. An interval that runs
// out just after one look is found at the next, and at the ceiling itself that
// is half a minute late.
func (s *Session) idLapsed() bool {
	s.mu.Lock()
	last, every := s.lastIDAt, s.cfg.IDInterval
	s.mu.Unlock()
	return time.Since(last) >= min(every, maxIDInterval-idCheckInterval)
}

// idCheckInterval is how often the session loop looks at its timers. It is
// also the floor on how often an idle connected station identifies: a shorter
// IDInterval does not make beacons more frequent, it only guarantees one at
// every tick. A station that is transmitting does not wait for the tick; see
// sendGroupIdentifying.
const idCheckInterval = 30 * time.Second

// peerGoneAfter is how long a connected station will wait to hear anything at
// all from its peer before concluding it has gone. Three of the intervals at
// which the peer is obliged to transmit, so it is derived rather than chosen:
// a peer that has missed three of its own identifications is not quiet.
//
// The floor matters. Beacons cannot come faster than the tick above however
// short IDInterval is set, so taking three of a two-second IDInterval would
// declare a perfectly healthy peer dead before it had a chance to speak —
// measured, it tore down a session the beacon test was waiting on.
//
// This is a backstop, not the mechanism. The peer's own retries fail long
// before it, and a peer that comes back gets in through the CONNECT path
// above. It exists for the case with no other exit: this station connected,
// the far end vanished without a teardown either of us heard, and nothing
// here ever transmits again to discover it. Before, that state was permanent
// — and a permanently connected station is one that keeps refusing the peer
// that is trying to reach it.
func (s *Session) peerGoneAfter() time.Duration {
	every := s.cfg.IDInterval
	if every < idCheckInterval {
		every = idCheckInterval
	}
	return 3 * every
}

// dropIfPeerHasGone tears down a session whose far end has stopped existing,
// identifying first if anything has gone out since the last identification
// (see identifyIfOwed).
func (s *Session) dropIfPeerHasGone(ctx context.Context) {
	s.mu.Lock()
	state, peer, last := s.state, s.peer, s.lastHeard
	s.mu.Unlock()
	if state != StateConnected || last.IsZero() {
		return
	}
	if silence := time.Since(last); silence >= s.peerGoneAfter() {
		s.log.Warn("no frame from the peer for three identification intervals; "+
			"treating the session as gone", "peer", peer,
			"silent_for", silence.Round(time.Second), "limit", s.peerGoneAfter())
		s.identifyIfOwed(ctx)
		s.finishSession(peer)
	}
}

// farewellWait bounds a transmission made as a session ends with nobody to
// cooperate: the shutdown DISC, and the identification of a session dropped
// without a teardown. The context it would otherwise use may already be
// cancelled, which refuses the transmission, and nothing waits for either.
const farewellWait = 5 * time.Second

// identifyIfOwed identifies once, at the calling rung, as a session ends
// without a teardown — a link failure, a send that failed, a peer that has
// gone, an abort — when anything has gone on the air since this station last
// identified.
//
// An orderly teardown ends with an identification from each end (disconnect,
// and the DISCACK in dispatch). These ended on whatever the station had sent
// last, and after a link failure that is a DATA frame, which names nobody: the
// last transmission of the communication identified nothing. Best effort, as
// the shutdown DISC is: the link is gone and nothing will answer, so a failure
// is logged and the session closes regardless. Nothing is sent when nothing
// has gone out since the last identification, so a station that has said
// nothing since identifying on its timer stays silent.
//
// An attempt that fails is not the end of it. The channel may be busy for
// longer than this waits, and the identification is then made from the run
// loop's timer, at the first look that finds the channel clear
// (maybeIdentify, idOwed).
func (s *Session) identifyIfOwed(ctx context.Context) {
	s.mu.Lock()
	owed := s.txSinceID
	s.mu.Unlock()
	if !owed {
		return
	}
	bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), farewellWait)
	defer cancel()
	if err := s.atTheCallingRung(func() error { return s.identify(bye) }); err != nil {
		s.log.Info("could not identify at the end of this; it is still owed", "err", err)
	}
}

// maybeIdentify is what the run loop's look at its timers does about
// identification, in a session and out of one.
//
// In a session it is due when the interval has run out, whether or not
// anything has been sent: it is also what tells the peer that this station is
// still there (heard). Outside one it is due when something has gone on the
// air since the last one, and then at the same interval, or at once where a
// call or a session ended owing it (idOwed). A station with no session used
// not to be looked at here at all, so a frame it repeated for others, a probe
// it sent or an answer it gave, inside nine minutes of its last
// identification, could be the last thing it ever transmitted with nothing to
// identify it (L-32 of the 2026-12-28 security review). One that has sent
// nothing since it identified stays silent, however long it runs.
//
// At the calling rung, as the identifications at either end of a session go
// (see atTheCallingRung). A station that has only received may still be at
// the ceiling it was configured with, and its timer's identification went
// there: on a path that carries that rung one way only, the far end heard the
// header and lost the callsign, and an identification the far end cannot
// demodulate identifies nobody.
func (s *Session) maybeIdentify(ctx context.Context) {
	s.mu.Lock()
	state, unidentified, owed := s.state, s.txSinceID, s.idOwed
	s.mu.Unlock()
	if state == StateConnected {
		if s.idLapsed() {
			_ = s.atTheCallingRung(func() error { return s.identify(ctx) })
		}
		return
	}
	if !unidentified || (!owed && !s.idLapsed()) {
		return
	}
	// Not the radio's whole wait for a clear channel: a station listening or
	// relaying on a busy one would spend its time in it instead of at its
	// work. What does not go out now is still owed at the next look.
	try, cancel := context.WithTimeout(ctx, farewellWait)
	defer cancel()
	if err := s.atTheCallingRung(func() error { return s.identify(try) }); err != nil {
		s.log.Debug("could not identify yet; trying again at the next look",
			"every", s.timerCheck, "err", err)
	}
}

// emit reports an event to the host without waiting for it. An advisory one is
// dropped if the host is slow: a stale status is worse than none. Received
// payload does not come here; see deliver.
//
// A session's beginning and its end are not advisory. The host interface goes
// by them to know which session the client's data is for, so with an end lost
// it took what the client went on writing to the first station for the second,
// and with both lost the client was never told there was a second. Those wait
// for room (eventsOwed), and until they have gone everything else advisory is
// dropped behind them, so the order holds. No more than two ever wait: a
// session that begins and ends while its beginning still does was one the
// host never heard of, and needs to hear nothing of.
func (s *Session) emit(e Event) {
	for len(s.eventsOwed) > 0 {
		select {
		case s.events <- s.eventsOwed[0]:
			s.eventsOwed = s.eventsOwed[1:]
			continue
		default:
		}
		break
	}
	if len(s.eventsOwed) == 0 {
		select {
		case s.events <- e:
			return
		default:
		}
	}
	switch n := len(s.eventsOwed); {
	case e.Kind == EventDisconnected && n > 0 && s.eventsOwed[n-1].Kind == EventConnected:
		s.eventsOwed = s.eventsOwed[:n-1]
	case e.Kind == EventConnected || e.Kind == EventDisconnected:
		s.eventsOwed = append(s.eventsOwed, e)
	}
}

// nextOwed is the oldest event emit has waiting and the channel it goes to,
// for a select; the channel is nil, which no select takes, with none waiting.
func (s *Session) nextOwed() (chan<- Event, Event) {
	if len(s.eventsOwed) == 0 {
		return nil, Event{}
	}
	return s.events, s.eventsOwed[0]
}

// deliver hands received payload to the host, waiting for room however long
// the host takes, and reports false only when ctx ends first.
//
// Payload may never be dropped while the station runs: it has been decoded and
// integrity-checked, and the far end is about to be told it arrived, so
// discarding it would lose data the sender believes was delivered. Shutdown is
// the exception. A host that has stopped reading — a data client that went
// quiet, or one whose reader has already returned on the same cancellation —
// would otherwise hold the run loop on a full buffer forever: no
// acknowledgements, no identification, no teardown, and a process that a stop
// can only end with SIGKILL. At shutdown the payload is lost either way, and a
// hung process loses it too.
func (s *Session) deliver(ctx context.Context, p []byte) bool {
	s.mu.Lock()
	no := s.sessNo
	s.mu.Unlock()
	// The host hears of a session before it is given anything from it.
	for len(s.eventsOwed) > 0 {
		to, owed := s.nextOwed()
		select {
		case to <- owed:
			s.eventsOwed = s.eventsOwed[1:]
		case <-ctx.Done():
			s.log.Info("stopping with received data the host never took", "bytes", len(p))
			return false
		}
	}
	select {
	case s.events <- Event{Kind: EventData, Peer: s.Peer(), Data: p, Session: no}:
		return true
	case <-ctx.Done():
		s.log.Info("stopping with received data the host never took", "bytes", len(p))
		return false
	}
}

// SessionID reports the identifier of the session in progress, or zero when
// there is none. Exposed for tests and diagnostics: two ends of one
// conversation must agree on it, and after a crossed call that agreement is
// the only evidence the tiebreak worked.
func (s *Session) SessionID() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessID
}
