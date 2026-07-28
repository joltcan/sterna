package link

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"sterna/internal/radio"
)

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
)

// Event is emitted to the host interface.
type Event struct {
	Kind EventKind
	Peer string
	Data []byte
	Busy bool
	Text string
	// Inbound distinguishes a session the far end opened from one we opened.
	// The host interface reports the two callsigns in call order, so getting
	// this wrong makes clients misroute the session.
	Inbound bool
}

// Config configures the local station.
type Config struct {
	// MyCall identifies this station. Required.
	MyCall string
	// IDInterval is the maximum gap between identification transmissions.
	// Licences commonly require identification at least every ten minutes; the
	// default leaves margin. This cannot be disabled.
	IDInterval time.Duration
	// AckTimeout is how long to wait for an acknowledgement before retrying.
	// It must comfortably exceed one frame plus two radio turnarounds.
	AckTimeout time.Duration
	// Retries is how many times a frame is repeated before the link fails.
	Retries int
	// MaxPayload is the largest chunk of host data carried in one frame.
	MaxPayload int
}

// DefaultConfig returns sane settings for the M0 bring-up waveform.
func DefaultConfig() Config {
	return Config{
		IDInterval: 9 * time.Minute,
		AckTimeout: 4 * time.Second,
		Retries:    5,
		MaxPayload: 256,
	}
}

var ErrNotConnected = errors.New("link: not connected")

// Session drives one half-duplex link.
//
// Everything runs on a single goroutine. On a half-duplex radio the station can
// only do one thing at a time anyway, so a serial event loop matches the
// hardware and removes a whole class of races.
type Session struct {
	cfg   Config
	radio *radio.Radio

	events   chan Event
	requests chan request

	mu       sync.Mutex
	state    State
	peer     string
	listen   bool
	sessID   uint16
	txSeq    uint16
	rxSeq    uint16
	lastID   time.Time
	outbound int
}

// newSessionID draws an unpredictable session identifier.
//
// This must come from a cryptographic source even though the session id is not
// itself a secret: it is currently the only thing distinguishing our peer's
// frames from a stranger's, so an identifier an attacker can predict is an
// identifier an attacker can inject against. A wall-clock-seeded PRNG would
// also collide outright between two stations booting from the same image at
// the same moment.
func newSessionID() uint16 {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("link: no entropy available for session id: " + err.Error())
	}
	id := binary.BigEndian.Uint16(b[:])
	if id == 0 {
		id = 1 // zero is reserved for "no session"
	}
	return id
}

type request struct {
	kind  string // "connect", "disconnect", "send", "listen", "abort"
	arg   string
	data  []byte
	reply chan error
}

// New creates a session.
func New(cfg Config, r *radio.Radio) (*Session, error) {
	cfg.MyCall = strings.TrimSpace(cfg.MyCall)
	if err := ValidCallsign(cfg.MyCall); err != nil {
		return nil, fmt.Errorf("link: MYCALL must be set before the station may transmit: %w", err)
	}
	if cfg.IDInterval <= 0 || cfg.IDInterval > 10*time.Minute {
		// Refuse to run outside the regulatory envelope rather than silently
		// accepting a configuration that would put the operator in the wrong.
		cfg.IDInterval = 9 * time.Minute
	}
	return &Session{
		cfg:      cfg,
		radio:    r,
		events:   make(chan Event, 64),
		requests: make(chan request),
	}, nil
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

// Outbound reports how many bytes are still queued for transmission; the TNC
// dialect reports this to the host as BUFFER.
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

// Run drives the link until ctx is cancelled.
func (s *Session) Run(ctx context.Context) error {
	idTicker := time.NewTicker(30 * time.Second)
	defer idTicker.Stop()
	defer close(s.events)

	for {
		select {
		case <-ctx.Done():
			if s.State() == StateConnected {
				_ = s.sendFrame(ctx, TypeDisc, s.Peer(), 0, nil)
			}
			return nil

		case f, ok := <-s.radio.Frames():
			if !ok {
				return fmt.Errorf("link: receiver stopped")
			}
			s.handleIncoming(ctx, f)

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

// Disconnect closes the current session.
func (s *Session) Disconnect() error { return s.do("disconnect", "", nil) }

// Send queues host data for transmission.
func (s *Session) Send(data []byte) error { return s.do("send", "", data) }

func (s *Session) do(kind, arg string, data []byte) error {
	reply := make(chan error, 1)
	select {
	case s.requests <- request{kind: kind, arg: arg, data: data, reply: reply}:
		return <-reply
	case <-time.After(60 * time.Second):
		return fmt.Errorf("link: %s request timed out", kind)
	}
}

func (s *Session) handleRequest(ctx context.Context, req request) error {
	switch req.kind {
	case "connect":
		return s.connect(ctx, req.arg)
	case "disconnect":
		return s.disconnect(ctx)
	case "send":
		return s.sendData(ctx, req.data)
	default:
		return fmt.Errorf("link: unknown request %q", req.kind)
	}
}

func (s *Session) connect(ctx context.Context, dst string) error {
	if s.State() == StateConnected {
		return fmt.Errorf("link: already connected to %s", s.Peer())
	}
	dst = strings.TrimSpace(dst)
	if err := ValidCallsign(dst); err != nil {
		return err
	}
	s.mu.Lock()
	s.sessID = newSessionID()
	s.txSeq, s.rxSeq = 0, 0
	s.mu.Unlock()
	s.setState(StateConnecting, dst)

	// Identify before the first transmission of a session, not just on a timer.
	if err := s.identify(ctx); err != nil {
		return err
	}

	for attempt := 0; attempt <= s.cfg.Retries; attempt++ {
		if err := s.sendFrame(ctx, TypeConnect, dst, 0, nil); err != nil {
			return err
		}
		reply, err := s.await(ctx, TypeConnAck, s.cfg.AckTimeout)
		if err == nil && reply != nil {
			s.setState(StateConnected, dst)
			s.emit(Event{Kind: EventConnected, Peer: dst})
			return nil
		}
	}
	s.setState(StateIdle, "")
	return fmt.Errorf("link: %s did not answer after %d attempts", dst, s.cfg.Retries+1)
}

func (s *Session) disconnect(ctx context.Context) error {
	if s.State() != StateConnected {
		return nil
	}
	peer := s.Peer()
	s.setState(StateDisconnecting, peer)
	// Best effort: send DISC, wait briefly for DISCACK, then drop the session
	// regardless. A link that cannot be torn down cleanly must still be torn
	// down, or the station is stuck forever.
	_ = s.sendFrame(ctx, TypeDisc, peer, 0, nil)
	_, _ = s.await(ctx, TypeDiscAck, 2*time.Second)
	_ = s.identify(ctx) // identify at the end of the exchange
	s.setState(StateIdle, "")
	s.emit(Event{Kind: EventDisconnected, Peer: peer})
	s.mu.Lock()
	s.outbound = 0
	if s.listen {
		s.state = StateListening
	}
	s.mu.Unlock()
	return nil
}

func (s *Session) sendData(ctx context.Context, data []byte) error {
	if s.State() != StateConnected {
		return ErrNotConnected
	}
	peer := s.Peer()
	s.mu.Lock()
	s.outbound += len(data)
	s.mu.Unlock()

	for off := 0; off < len(data); {
		end := off + s.cfg.MaxPayload
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]

		s.mu.Lock()
		s.txSeq++
		seq := s.txSeq
		s.mu.Unlock()

		var acked bool
		for attempt := 0; attempt <= s.cfg.Retries && !acked; attempt++ {
			if err := s.sendFrame(ctx, TypeData, peer, seq, chunk); err != nil {
				return err
			}
			if f, err := s.await(ctx, TypeAck, s.cfg.AckTimeout); err == nil && f != nil && f.Seq == seq {
				acked = true
			}
		}
		if !acked {
			s.setState(StateIdle, "")
			s.emit(Event{Kind: EventDisconnected, Peer: peer})
			return fmt.Errorf("link: no acknowledgement for frame %d, link lost", seq)
		}

		s.mu.Lock()
		s.outbound -= len(chunk)
		if s.outbound < 0 {
			s.outbound = 0
		}
		s.mu.Unlock()
		off = end
	}
	return nil
}

// await waits for a specific frame type, processing anything else that arrives.
func (s *Session) await(ctx context.Context, want Type, timeout time.Duration) (*Frame, error) {
	deadline := time.After(timeout)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, fmt.Errorf("link: timed out waiting for %s", want)
		case raw, ok := <-s.radio.Frames():
			if !ok {
				return nil, fmt.Errorf("link: receiver stopped")
			}
			f, err := Decode(raw)
			if err != nil || !s.forMe(f) {
				continue
			}
			if f.Type == want {
				return f, nil
			}
			s.dispatch(ctx, f)
		}
	}
}

func (s *Session) handleIncoming(ctx context.Context, raw []byte) {
	f, err := Decode(raw)
	if err != nil {
		return
	}
	if !s.forMe(f) {
		// Someone else's traffic: useful only as a sign the channel is in use.
		s.emit(Event{Kind: EventBusy, Busy: true})
		return
	}
	s.dispatch(ctx, f)
}

func (s *Session) dispatch(ctx context.Context, f *Frame) {
	switch f.Type {
	case TypeID:
		// Nothing to do; identification is informational.

	case TypeConnect:
		s.mu.Lock()
		listening := s.listen
		state := s.state
		s.mu.Unlock()
		if state == StateConnected {
			// The far end retried because our acknowledgement was lost. Answer
			// again rather than staying silent: otherwise the caller gives up
			// while we sit connected to a station that has gone away.
			s.mu.Lock()
			same := f.Session == s.sessID
			s.mu.Unlock()
			if same {
				_ = s.sendFrame(ctx, TypeConnAck, f.Src, 0, nil)
			}
			return
		}
		if !listening {
			return
		}
		s.mu.Lock()
		s.sessID, s.txSeq, s.rxSeq = f.Session, 0, 0
		s.mu.Unlock()
		if err := s.sendFrame(ctx, TypeConnAck, f.Src, 0, nil); err != nil {
			return
		}
		s.setState(StateConnected, f.Src)
		_ = s.identify(ctx)
		s.emit(Event{Kind: EventConnected, Peer: f.Src, Inbound: true})

	case TypeData:
		if s.State() != StateConnected {
			return
		}
		s.mu.Lock()
		duplicate := f.Seq == s.rxSeq
		if !duplicate {
			s.rxSeq = f.Seq
		}
		s.mu.Unlock()
		// Acknowledge even a duplicate: the far end resent because our previous
		// acknowledgement went missing, and it needs one to move on.
		_ = s.sendFrame(ctx, TypeAck, "", f.Seq, nil)
		if !duplicate && len(f.Payload) > 0 {
			s.emit(Event{Kind: EventData, Peer: s.Peer(), Data: f.Payload})
		}

	case TypeDisc:
		// Require the session id to match. Without this check any station on
		// the channel can drop an established link with a single frame, since
		// callsign-bearing frames are otherwise accepted on destination alone.
		s.mu.Lock()
		ours := s.sessID
		connected := s.state == StateConnected
		s.mu.Unlock()
		if connected && f.Session != ours {
			return
		}
		peer := s.Peer()
		_ = s.sendFrame(ctx, TypeDiscAck, f.Src, 0, nil)
		if s.State() == StateConnected {
			s.setState(StateIdle, "")
			s.mu.Lock()
			s.outbound = 0
			if s.listen {
				s.state = StateListening
			}
			s.mu.Unlock()
			s.emit(Event{Kind: EventDisconnected, Peer: peer})
		}
	}
}

// forMe applies the addressing rules with the session's current context.
func (s *Session) forMe(f *Frame) bool {
	s.mu.Lock()
	sess, connected := s.sessID, s.state == StateConnected
	s.mu.Unlock()
	return forMe(f, s.cfg.MyCall, sess, connected)
}

func (s *Session) sendFrame(ctx context.Context, t Type, dst string, seq uint16, payload []byte) error {
	s.mu.Lock()
	sess := s.sessID
	s.mu.Unlock()
	f := &Frame{Type: t, Session: sess, Seq: seq, Src: s.cfg.MyCall, Dst: dst, Payload: payload}
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	if err := s.radio.Send(ctx, raw); err != nil {
		return err
	}
	if t == TypeID {
		s.mu.Lock()
		s.lastID = time.Now()
		s.mu.Unlock()
	}
	return nil
}

// identify transmits the station's callsign in clear text.
func (s *Session) identify(ctx context.Context) error {
	return s.sendFrame(ctx, TypeID, "", 0, []byte(s.cfg.MyCall))
}

// maybeIdentify enforces the identification interval during a long exchange.
func (s *Session) maybeIdentify(ctx context.Context) {
	s.mu.Lock()
	state, last := s.state, s.lastID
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
	// a stale one is worse than none. Received payload may never be dropped:
	// it has been decoded, integrity-checked and acknowledged to the far end,
	// so discarding it here would lose data the sender believes was delivered.
	if e.Kind == EventData {
		s.events <- e
		return
	}
	select {
	case s.events <- e:
	default:
	}
}
