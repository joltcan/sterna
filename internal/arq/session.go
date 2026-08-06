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
	"strings"
	"sync"
	"time"

	"sterna/wire"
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
	// Busy reports whether the channel sounds occupied.
	Busy() bool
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
	EventBusy
	EventStatus
	EventPending
	EventCancelPending
)

// Event is emitted to the host interface.
type Event struct {
	Kind EventKind
	Peer string
	Data []byte
	Busy bool
	Text string
	// Reason explains a disconnection or a refusal.
	Reason wire.Reason
	// Inbound distinguishes a session the far end opened from one we opened.
	// The host interface reports the two callsigns in call order, so getting
	// this wrong makes clients misroute the session.
	Inbound bool
	// CalledAs names which of our callsigns the peer used, for hosts that route
	// an inbound session to an application by that name.
	CalledAs string
}

// Config configures the local station.
type Config struct {
	// MyCall identifies this station, and Aliases are additional callsigns it
	// answers to. Clients routinely register several — a node callsign plus one
	// per application — and route an inbound session by which one was called.
	MyCall  string
	Aliases []string
	// IDInterval is the maximum gap between identification transmissions.
	// Licences commonly require identification at least every ten minutes; the
	// default leaves margin. It cannot be disabled.
	IDInterval time.Duration
	// AckTimeout must comfortably exceed one frame plus two radio turnarounds.
	AckTimeout time.Duration
	// Retries is how many times a frame is repeated before the link fails.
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
	// Transceiver without a mode ladder. Off by default until it has been
	// proven on the bench: an adaptation that has only ever been simulated
	// is a hypothesis, not a feature.
	Adapt bool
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

	events   chan Event
	requests chan request
	log      *slog.Logger
	rate     *rater // nil unless Config.Adapt found a mode ladder to walk

	mu       sync.Mutex
	state    State
	peer     string
	calledAs string
	listen   bool
	sessID   uint32
	lastID   uint32 // retained so a late teardown for the previous session can be answered
	txSeq    uint16
	pending  map[uint16][]byte // received out of order, waiting for the gap before them
	rxSeq    uint16
	lastIDAt time.Time
	outbound int
}

type request struct {
	kind  string
	arg   string
	data  []byte
	reply chan error
}

// New creates a session.
func New(cfg Config, tx Transceiver) (*Session, error) {
	cfg.MyCall = strings.TrimSpace(cfg.MyCall)
	if err := wire.ValidCallsign(cfg.MyCall); err != nil {
		return nil, fmt.Errorf("arq: MYCALL must be set before the station may transmit: %w", err)
	}
	for i, a := range cfg.Aliases {
		cfg.Aliases[i] = strings.TrimSpace(a)
		if err := wire.ValidCallsign(cfg.Aliases[i]); err != nil {
			return nil, fmt.Errorf("arq: alias %q: %w", a, err)
		}
	}
	if cfg.IDInterval <= 0 || cfg.IDInterval > 10*time.Minute {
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
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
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
// over the host interface, so they cannot be fixed at construction.
func (s *Session) SetCallsigns(mycall string, aliases ...string) error {
	mycall = strings.TrimSpace(mycall)
	if err := wire.ValidCallsign(mycall); err != nil {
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
		clean = append(clean, a)
	}
	s.mu.Lock()
	s.cfg.MyCall, s.cfg.Aliases = mycall, clean
	s.mu.Unlock()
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
func (s *Session) Run(ctx context.Context) error {
	idTicker := time.NewTicker(30 * time.Second)
	defer idTicker.Stop()
	defer close(s.events)

	for {
		select {
		case <-ctx.Done():
			if s.State() == StateConnected {
				// Shutdown needs its own deadline: the cancelled context would
				// refuse the transmission, leaving the far end waiting on a
				// station that has actually gone.
				bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = s.sendFrame(bye, wire.TypeDisc, s.Peer(), wire.ReasonNormal, nil)
				cancel()
			}
			return nil

		case raw, ok := <-s.tx.Frames():
			if !ok {
				return fmt.Errorf("arq: receiver stopped")
			}
			s.handleIncoming(ctx, raw)

		case req := <-s.requests:
			req.reply <- s.handleRequest(ctx, req)

		case <-idTicker.C:
			s.maybeIdentify(ctx)
		}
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

// Connect opens a session to dst.
func (s *Session) Connect(dst string) error { return s.do("connect", dst, nil) }

// Disconnect closes the current session, letting queued data drain first.
func (s *Session) Disconnect() error { return s.do("disconnect", "", nil) }

// Abort drops the session immediately: queued data is discarded and nothing is
// transmitted. The far end is left to time out, which is the point — it is the
// escape hatch for when the channel has become unusable.
func (s *Session) Abort() error { return s.do("abort", "", nil) }

// Send queues host data for transmission.
func (s *Session) Send(data []byte) error { return s.do("send", "", data) }

func (s *Session) do(kind, arg string, data []byte) error {
	reply := make(chan error, 1)
	select {
	case s.requests <- request{kind: kind, arg: arg, data: data, reply: reply}:
		return <-reply
	case <-time.After(120 * time.Second):
		return fmt.Errorf("arq: %s request timed out", kind)
	}
}

func (s *Session) handleRequest(ctx context.Context, req request) error {
	switch req.kind {
	case "connect":
		return s.connect(ctx, req.arg)
	case "disconnect":
		return s.disconnect(ctx)
	case "abort":
		return s.abort()
	case "send":
		return s.sendData(ctx, req.data)
	default:
		return fmt.Errorf("arq: unknown request %q", req.kind)
	}
}

func (s *Session) connect(ctx context.Context, dst string) error {
	if s.State() == StateConnected {
		return fmt.Errorf("arq: already connected to %s", s.Peer())
	}
	dst = strings.TrimSpace(dst)
	if err := wire.ValidCallsign(dst); err != nil {
		return err
	}
	s.mu.Lock()
	s.sessID = newSessionID()
	s.txSeq, s.rxSeq = 0, 0
	s.calledAs = ""
	s.mu.Unlock()
	s.setState(StateConnecting, dst)

	// Identify before the first transmission of a session, not only on a timer.
	if err := s.identify(ctx); err != nil {
		s.setState(StateIdle, "")
		return err
	}

	for attempt := 0; attempt <= s.cfg.Retries; attempt++ {
		if err := s.sendFrame(ctx, wire.TypeConnect, dst, wire.ReasonNormal, nil); err != nil {
			s.setState(StateIdle, "")
			return err
		}
		reply, err := s.await(ctx, wire.TypeConnAck, s.cfg.AckTimeout)
		if err != nil || reply == nil {
			continue
		}
		if reply.Reason != wire.ReasonNormal {
			// A refusal is final. Retrying a station that said "busy" wastes
			// airtime and tells the operator nothing new.
			s.setState(StateIdle, "")
			return fmt.Errorf("arq: %s refused the connection: %s", dst, reply.Reason)
		}
		s.setState(StateConnected, dst)
		s.emit(Event{Kind: EventConnected, Peer: dst, CalledAs: s.myCall()})
		return nil
	}
	s.setState(StateIdle, "")
	return fmt.Errorf("arq: %s did not answer after %d attempts", dst, s.cfg.Retries+1)
}

func (s *Session) disconnect(ctx context.Context) error {
	if s.State() != StateConnected {
		return nil
	}
	peer := s.Peer()
	s.setState(StateDisconnecting, peer)
	// Best effort: ask, wait briefly, then drop the session regardless. A link
	// that cannot be torn down cleanly must still be torn down, or the station
	// is stuck forever.
	_ = s.sendFrame(ctx, wire.TypeDisc, peer, wire.ReasonNormal, nil)
	_, _ = s.await(ctx, wire.TypeDiscAck, 2*time.Second)
	_ = s.identify(ctx) // identify at the end of the exchange
	s.finishSession(peer, wire.ReasonNormal)
	return nil
}

// abort drops everything without transmitting.
func (s *Session) abort() error {
	peer := s.Peer()
	if peer == "" {
		return nil
	}
	s.finishSession(peer, wire.ReasonNormal)
	return nil
}

func (s *Session) finishSession(peer string, reason wire.Reason) {
	s.mu.Lock()
	s.lastID = s.sessID
	s.sessID = 0
	s.outbound = 0
	s.calledAs = ""
	s.peer = ""
	s.state = StateIdle
	if s.listen {
		s.state = StateListening
	}
	s.mu.Unlock()
	s.emit(Event{Kind: EventDisconnected, Peer: peer, Reason: reason})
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
	for off := 0; off < len(data); {
		end := min(off+s.cfg.MaxPayload, len(data))
		chunks = append(chunks, data[off:end])
		off = end
	}
	s.mu.Lock()
	first := s.txSeq + 1
	s.txSeq += uint16(len(chunks)) //nolint:gosec // bounded by the caller's buffer
	s.mu.Unlock()

	if err := s.sendChunks(ctx, chunks, first); err != nil {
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
		if s.State() == StateConnected {
			s.finishSession(peer, wire.ReasonProtocolError)
		}
		return err
	}
	return nil
}

// sendChunks moves pre-numbered chunks across the link. Any error out of it
// leaves the sequence space damaged; sendData above owns that consequence.
func (s *Session) sendChunks(ctx context.Context, chunks [][]byte, first uint16) error {
	window := max(1, s.cfg.Window)
	confirmed := make([]bool, len(chunks))
	base := 0 // the first chunk the far end has not confirmed

	for base < len(chunks) {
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
		if bb, ok := s.tx.(BatchBudget); ok && len(idx) > 1 {
			sizes := make([]int, len(idx))
			for n, i := range idx {
				raw, err := s.encodeSession(&wire.Frame{Type: wire.TypeData,
					Seq: first + uint16(i), Payload: chunks[i]}) //nolint:gosec // bounded by the caller's buffer
				if err != nil {
					return err
				}
				sizes[n] = len(raw)
			}
			if k := bb.MaxBatch(sizes); k > 0 && k < len(idx) {
				s.log.Debug("transmit-time limit trims the group",
					"window", len(idx), "fit", k)
				idx = idx[:k]
			}
		}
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
			raw, err := s.encodeSession(f)
			if err != nil {
				return err
			}
			batch = append(batch, raw)
		}

		var replied bool
		for attempt := 0; attempt <= s.cfg.Retries && !replied; attempt++ {
			if attempt > 0 {
				s.log.Info("no acknowledgement; retransmitting",
					"seqs", len(batch), "from", first+uint16(idx[0]), //nolint:gosec // bounded above
					"attempt", attempt+1, "of", s.cfg.Retries+1,
					"ack_timeout", s.cfg.AckTimeout*time.Duration(len(batch)))
			}
			if err := s.sendGroup(ctx, batch); err != nil {
				return err
			}
			// Scale the wait with the group. AckTimeout is documented as
			// covering one frame plus two turnarounds, and the far end cannot
			// answer a group of four until it has demodulated all four — which
			// on a receiver with little headroom takes most of the group's own
			// airtime again. Measured: a four-frame QAM64-1/2 group is 5.0 s on
			// the air and a fixed 4 s wait expired before every single reply.
			timeout := s.cfg.AckTimeout * time.Duration(len(batch))
			f, err := s.awaitAny(ctx, timeout, wire.TypeAck, wire.TypeSREJ)
			if err != nil || f == nil {
				s.log.Debug("waiting for an acknowledgement failed", "err", err)
				if s.rate != nil {
					// No reply at all is the failure that kills sessions: a
					// mode the far end cannot demodulate loses every retry
					// having never moved a byte. Step down before the next
					// attempt — the wire bytes are mode-independent, so the
					// retransmission simply goes out a rung lower.
					s.rate.silence(s.log)
				}
				continue
			}
			replied = true
			s.applyAck(f, first, first+uint16(idx[len(idx)-1]), confirmed) //nolint:gosec // bounded above
			if attempt == 0 && s.rate != nil {
				// The first reply to the first transmission is a clean
				// measurement of first-try frame success — the statistic the
				// measured rate crossover is expressed in. Later attempts
				// are not: by then the group is a mix of ages.
				ok := 0
				for _, i := range idx {
					if confirmed[i] {
						ok++
					}
				}
				s.rate.observe(s.log, len(idx), ok)
			}
		}
		if !replied {
			s.log.Warn("link lost: no acknowledgement after every retry",
				"from", first+uint16(idx[0]), "attempts", s.cfg.Retries+1, //nolint:gosec // bounded above
				"unacknowledged_bytes", s.Outbound())
			s.finishSession(s.Peer(), wire.ReasonProtocolError)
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

// applyAck folds one acknowledgement into what the sender knows.
//
// Ack is cumulative: everything up to and including it arrived. A SREJ says
// the same and then adds a bitmap of what is still missing above it, so
// anything in the covered range that is *not* flagged has arrived too and must
// not be sent again.
//
// highest is the last sequence number this group actually put on the air, and
// it is what bounds the bitmap. A bitmap is a whole number of bytes, so its
// final byte is padded with zeros — and a zero means "arrived". Trusting those
// pad bits marks frames that were never sent as delivered, and the transfer
// then stops early believing itself finished. Found by the test below, which
// hung rather than failing loudly.
func (s *Session) applyAck(f *wire.Frame, first, highest uint16, confirmed []bool) {
	for i := range confirmed {
		if seqLE(first+uint16(i), f.Ack) { //nolint:gosec // bounded by the slice
			confirmed[i] = true
		}
	}
	if f.Type != wire.TypeSREJ {
		return
	}
	bits := min(len(f.Payload)*8, int(highest-f.Ack))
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

// sendGroup puts a whole window on the air in one transmission where the
// transceiver can do that, and one at a time where it cannot.
func (s *Session) sendGroup(ctx context.Context, frames [][]byte) error {
	if b, ok := s.tx.(BatchTransceiver); ok {
		return b.SendBatch(ctx, frames)
	}
	for _, raw := range frames {
		if err := s.tx.Send(ctx, raw); err != nil {
			return err
		}
	}
	return nil
}

// seqLE compares sequence numbers that wrap, so a session may run past 65535
// frames without the comparison inverting.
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
	deadline := time.After(timeout)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, fmt.Errorf("arq: timed out waiting for %s", want)
		case raw, ok := <-s.tx.Frames():
			if !ok {
				return nil, fmt.Errorf("arq: receiver stopped")
			}
			f, err := wire.Decode(raw)
			if err != nil {
				// handleIncoming logs this, but await does not go through it,
				// so without this line every frame heard while waiting for an
				// acknowledgement was invisible. That made the live count
				// uncomparable with an offline decode of the same audio, which
				// is the one diagnostic that separates a capture-path fault
				// from a waveform fault.
				s.log.Debug("heard an undecodable frame while waiting",
					"want", want, "bytes", len(raw), "err", err)
				continue
			}
			if !s.forMe(f) {
				s.log.Debug("heard a frame for another station while waiting",
					"want", want, "src", f.Src, "dst", f.Dst, "type", f.Type)
				continue
			}
			s.log.Debug("frame received", "type", f.Type, "src", f.Src, "dst", f.Dst,
				"seq", f.Seq, "ack", f.Ack, "bytes", len(f.Payload))
			if wanted(f.Type) {
				return f, nil
			}
			s.dispatch(ctx, f)
		}
	}
}

// forMe decides whether a frame is ours to act on.
//
// Addressed frames are matched against every callsign we answer to. Session
// frames carry no callsigns, so they belong to whichever session they cite —
// and are accepted only while that session is ours. Without the session check,
// an unaddressed frame from any station on the channel would be treated as part
// of our conversation.
func (s *Session) forMe(f *wire.Frame) bool {
	s.mu.Lock()
	sess := s.sessID
	live := s.state == StateConnected || s.state == StateConnecting
	s.mu.Unlock()

	if !f.Type.CarriesCallsigns() {
		return live && sess != 0 && f.Session == sess
	}
	if f.Dst == "" || wire.IsBroadcast(f.Dst) {
		return true
	}
	for _, mine := range s.callsigns() {
		if wire.SameCall(f.Dst, mine) {
			return true
		}
	}
	return false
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
		s.log.Debug("heard an undecodable frame", "bytes", len(raw), "err", err)
		s.emit(Event{Kind: EventBusy, Busy: true})
		return
	}
	if !s.forMe(f) {
		// The most common way to see this is a callsign mismatch between the
		// two stations' configurations, so name names.
		s.log.Debug("heard a frame addressed to another station",
			"src", f.Src, "dst", f.Dst, "type", f.Type, "we_answer_to", strings.Join(s.callsigns(), ","))
		s.emit(Event{Kind: EventBusy, Busy: true})
		return
	}
	s.log.Debug("frame received", "type", f.Type, "src", f.Src, "dst", f.Dst, "seq", f.Seq, "bytes", len(f.Payload))
	s.dispatch(ctx, f)
}

func (s *Session) dispatch(ctx context.Context, f *wire.Frame) {
	switch f.Type {
	case wire.TypeID, wire.TypeBeacon, wire.TypeCQ:
		// Informational for now.

	case wire.TypeConnect:
		s.mu.Lock()
		listening, state, ours := s.listen, s.state, s.sessID
		s.mu.Unlock()

		if state == StateConnected {
			// The far end retried because our acknowledgement was lost. Answer
			// again rather than staying silent, or the caller gives up while we
			// sit connected to a station that has gone away.
			if f.Session == ours {
				_ = s.sendFrame(ctx, wire.TypeConnAck, f.Src, wire.ReasonNormal, nil)
			}
			return
		}
		if !listening {
			// Say so rather than staying silent: an unwilling station and an
			// absent one are otherwise indistinguishable, and the caller burns
			// its whole retry budget finding out.
			s.log.Info("refused connect: not listening (start with -listen or send LISTEN ON)", "from", f.Src)
			_ = s.sendFrame(ctx, wire.TypeConnAck, f.Src, wire.ReasonNotAccepting, nil)
			return
		}

		s.emit(Event{Kind: EventPending, Peer: f.Src})
		called := s.matchedCallsign(f.Dst)
		s.mu.Lock()
		s.sessID, s.txSeq, s.rxSeq = f.Session, 0, 0
		s.calledAs = called
		s.mu.Unlock()
		if err := s.sendFrame(ctx, wire.TypeConnAck, f.Src, wire.ReasonNormal, nil); err != nil {
			s.emit(Event{Kind: EventCancelPending, Peer: f.Src})
			return
		}
		s.setState(StateConnected, f.Src)
		_ = s.identify(ctx)
		s.emit(Event{Kind: EventConnected, Peer: f.Src, Inbound: true, CalledAs: called})

	case wire.TypeData:
		if s.State() != StateConnected {
			return
		}
		deliver := s.accept(f)
		for _, p := range deliver {
			s.emit(Event{Kind: EventData, Peer: s.Peer(), Data: p})
		}
		// Reply once per group, after the frame that asked for one. A sender
		// that never sets Poll — the old stop-and-wait behaviour — still gets
		// an acknowledgement per frame, because it polls on every frame.
		if f.Flags&wire.FlagPoll != 0 {
			_ = s.sendAckOrSREJ(ctx)
		}

	case wire.TypeDisc:
		s.mu.Lock()
		ours, last, connected := s.sessID, s.lastID, s.state == StateConnected
		s.mu.Unlock()
		switch {
		case connected && f.Session == ours:
			_ = s.sendFrame(ctx, wire.TypeDiscAck, f.Src, wire.ReasonNormal, nil)
			s.finishSession(s.Peer(), f.Reason)
		case last != 0 && f.Session == last:
			// A teardown for the session we just closed: our acknowledgement
			// was lost, so answer again rather than letting the peer retry all
			// the way to its own timeout.
			_ = s.sendFrame(ctx, wire.TypeDiscAck, f.Src, wire.ReasonNormal, nil)
		}
	}
}

func (s *Session) sendFrame(ctx context.Context, t wire.Type, dst string, reason wire.Reason, payload []byte) error {
	s.mu.Lock()
	sess := s.sessID
	s.mu.Unlock()
	f := &wire.Frame{
		Type: t, Session: sess, Reason: reason,
		Src: s.myCall(), Dst: dst, Payload: payload,
	}
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	if err := s.tx.Send(ctx, raw); err != nil {
		return err
	}
	if t == wire.TypeID {
		s.mu.Lock()
		s.lastIDAt = time.Now()
		s.mu.Unlock()
	}
	return nil
}

func (s *Session) sendSessionFrame(ctx context.Context, t wire.Type, seq uint16, payload []byte) error {
	raw, err := s.encodeSession(&wire.Frame{Type: t, Seq: seq, Payload: payload})
	if err != nil {
		return err
	}
	return s.tx.Send(ctx, raw)
}

// encodeSession fills in the fields every session frame carries — the session
// id, and the piggybacked cumulative acknowledgement — and encodes it.
func (s *Session) encodeSession(f *wire.Frame) ([]byte, error) {
	s.mu.Lock()
	f.Session, f.Ack = s.sessID, s.rxSeq
	s.mu.Unlock()
	return f.Encode()
}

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
		return nil // already delivered; the far end did not hear our reply
	}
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

// sendAckOrSREJ answers a group: a plain acknowledgement when everything up to
// this point arrived, and a selective reject naming the holes when it did not.
//
// The bitmap starts at the first frame we are missing and sets one bit per
// sequence number, so the sender resends exactly those and nothing else.
func (s *Session) sendAckOrSREJ(ctx context.Context) error {
	s.mu.Lock()
	sess, rx := s.sessID, s.rxSeq
	var highest uint16
	var any bool
	for seq := range s.pending {
		if !any || !seqLE(seq, highest) {
			highest, any = seq, true
		}
	}
	var bitmap []byte
	if any {
		n := int(highest - rx) // frames above the contiguous run
		bitmap = make([]byte, (n+7)/8)
		for i := 0; i < n; i++ {
			if _, have := s.pending[rx+1+uint16(i)]; !have { //nolint:gosec // bounded by n
				bitmap[i/8] |= 1 << (i % 8)
			}
		}
	}
	s.mu.Unlock()

	t := wire.TypeAck
	if len(bitmap) > 0 {
		t = wire.TypeSREJ
	}
	f := &wire.Frame{Type: t, Session: sess, Ack: rx, Payload: bitmap}
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	return s.tx.Send(ctx, raw)
}

func (s *Session) sendSessionAck(ctx context.Context, seq uint16) error {
	s.mu.Lock()
	sess := s.sessID
	s.mu.Unlock()
	f := &wire.Frame{Type: wire.TypeAck, Session: sess, Ack: seq}
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	return s.tx.Send(ctx, raw)
}

// identify transmits the station's callsign in clear text.
func (s *Session) identify(ctx context.Context) error {
	return s.sendFrame(ctx, wire.TypeID, "", wire.ReasonNormal, []byte(s.myCall()))
}

// maybeIdentify enforces the identification interval during a long exchange.
func (s *Session) maybeIdentify(ctx context.Context) {
	s.mu.Lock()
	state, last := s.state, s.lastIDAt
	s.mu.Unlock()
	if state != StateConnected {
		return
	}
	if time.Since(last) >= s.cfg.IDInterval {
		_ = s.identify(ctx)
	}
}

func (s *Session) emit(e Event) {
	// Status events may be dropped if the host is slow — they are advisory and
	// a stale one is worse than none. Received payload may never be dropped: it
	// has been decoded, integrity-checked and acknowledged to the far end, so
	// discarding it here would lose data the sender believes was delivered.
	if e.Kind == EventData {
		s.events <- e
		return
	}
	select {
	case s.events <- e:
	default:
	}
}
