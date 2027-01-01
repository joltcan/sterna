// Package tnc speaks the de-facto TNC-over-TCP dialect that Winlink Express,
// Pat, BPQ32 and VarAC already use to drive a soundcard modem.
//
// Those clients contain no modem code at all: they open a command socket and a
// data socket, exchange short plain-text commands, and stream session data.
// Implementing the same dialect is what lets an entirely different waveform
// inherit the existing client ecosystem without asking anyone to patch
// anything. The dialect is a compatibility interface, not a disguise — see the
// VERSION handling below and docs/TNC.md.
//
// Security note: the command socket can key a transmitter and set the station
// callsign, so it binds to the loopback interface unless explicitly told
// otherwise. Exposing it to a network without authentication would let anyone
// transmit under the operator's licence.
package tnc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/hum"
	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/wire"
)

// PathSource is the receiver-side instrument behind SN, BITRATE and PATH: a
// direct read of the radio's accumulated measurements, deliberately not a
// round trip through the session. Optional — a server without one answers
// WRONG, exactly as it did before the commands existed.
type PathSource interface {
	// LatestPath reports the analysed sounding window; false means no
	// validated sounding has ever arrived.
	LatestPath() (path.Report, bool)
	// Bitrate names the transmit mode and its nominal payload rate.
	Bitrate() (mode string, bps int, ok bool)
	// Hum reports the hum comb the receiver hears under the far carrier and
	// when it last heard it, while one stands.
	Hum() (rep hum.Report, at time.Time, ok bool)
}

// Config configures the host interface.
type Config struct {
	// MyCall is the station's own identity, as the operator configured it. A
	// client may override it with MYCALL for as long as it is connected; this
	// is what the station returns to when it goes.
	MyCall string
	// AnswerProbes and ProbeBudget are the operator's probe-answering
	// settings, as -answer-probes and -probe-budget gave them. A client may
	// change both with PROBERESPOND and PROBEBUDGET for as long as it is
	// connected; this is what the station returns to when it goes. A zero
	// ProbeBudget means probe.DefaultBudget, as it does in arq.Config.
	AnswerProbes bool
	ProbeBudget  time.Duration
	// Bind is the address the listeners bind to. Defaults to 127.0.0.1.
	Bind string
	// CommandPort is the control socket; DataPort carries session data and is
	// conventionally CommandPort+1.
	CommandPort int
	DataPort    int
	// KISS turns the KISS port on, at CommandPort+2. See kiss.go.
	KISS bool
	// Version is reported to clients. It deliberately identifies this software
	// by name so that no operator or directory can mistake it for another mode.
	Version string
	// Monitor mirrors the radio's monitor-only interlock. Commands that would
	// require transmitting are refused outright, so a client is told plainly
	// rather than watching a session fail to establish.
	Monitor bool
	// Bandwidth is the token reported in CONNECTED: NARROW or WIDE. It must
	// describe the waveform that is actually on the air, so cmd/sterna reads
	// it from the modem rather than from the operator's flag — a token that
	// disagrees with the transmission files this station upstream as something
	// it is not. Empty means NARROW, which is the modem's own default and the
	// right answer for any waveform that has no wide profile at all.
	Bandwidth string
	// Profile names the carrier profile this station transmits and receives
	// on, for the hint a failed call logs. A station on another profile never
	// hears the call at all, so from here that looks exactly like nobody being
	// there, and the mismatch is otherwise explained only at a station that
	// hears a carrier it cannot decode. Empty for a waveform with no profiles.
	Profile string
}

// DefaultConfig returns the conventional ports, bound to loopback.
func DefaultConfig() Config {
	return Config{Bind: "127.0.0.1", CommandPort: 8300, DataPort: 8301, Version: "sterna 0.1.0"}
}

// Session is the part of the link layer this server drives. Taking an interface
// rather than the concrete type keeps the host protocol testable without a
// radio, which is most of what makes this layer reviewable.
type Session interface {
	SetCallsigns(mycall string, aliases ...string) error
	SetListen(on bool)
	// ConnectContext opens a session to dst, optionally through a digipeater
	// path. ctx withdraws the call: done before the link layer takes it up,
	// nothing is transmitted, and done during it, the call stops before its
	// next transmission. Each CONNECT gets a context of its own, so a client
	// that leaves or sends ABORT reaches its call wherever it is: see
	// abandonCall.
	ConnectContext(ctx context.Context, dst string, via ...string) error
	Disconnect() error
	Abort() error
	// SendIn carries host data in the session EventConnected numbered no, and
	// refuses it once that session is over; see hostdata.go.
	SendIn(no uint64, data []byte) error
	SendCQ(bandwidth string) error
	Outbound() int
	State() arq.State
	Events() <-chan arq.Event
	// Heard reports the stations the receiver has decoded frames from, most
	// recently heard first. Purely observational — see the HEARD command.
	Heard() []arq.HeardStation
	// ProbeContext measures the path to a named station by asking it to
	// measure one. It blocks for as long as the exchange takes, so the host
	// interface runs it on its own goroutine and reports the result from the
	// event stream. ctx withdraws it as it withdraws a call.
	ProbeContext(ctx context.Context, call string) (arq.ProbeOutcome, error)
	// SetAnswerProbes and SetProbeBudget are the answering station's two
	// knobs. Answering is off until something turns it on.
	SetAnswerProbes(on bool)
	SetProbeBudget(d time.Duration) error
	// SetDatagrams, Datagrams and AdmitDatagram are the unconnected
	// datagrams of SPEC §30.15: the receive opt-in, the lane received ones
	// arrive on, and the send, decided at once and then carried out by the
	// function it returns. Their bounds are the link layer's and nothing
	// here reaches them.
	SetDatagrams(on bool)
	Datagrams() <-chan arq.Datagram
	AdmitDatagram(kind uint8, content []byte) (send func() error, err error)
}

// Server exposes a Session over the TNC dialect.
type Server struct {
	// callOverridden records that a client replaced the operator's configured
	// callsign, so hostGone knows to restore it. Identity is not the client's
	// to keep: it is a licence obligation and it belongs to the station.
	callOverridden bool
	// restoreOwed says a departed client's callsign has been left in place
	// for the teardown of the session it left up, and is to be replaced by
	// the configured one once that teardown returns. A later client's MYCALL
	// clears it. Guarded by mu; see hostGone.
	restoreOwed bool
	// callMu orders every change of the station's callsign: a client's
	// MYCALL, and the restore of the configured one, which hostGone may
	// leave to the goroutine that ends a session. Without it, a restore
	// decided just before a new client's MYCALL could land just after it and
	// put the station back on the configured callsign under that client.
	callMu sync.Mutex
	// probeOverridden is the same for probe answering and its budget, which
	// a client switched on would otherwise leave on after it had gone: an
	// authorisation to transmit unattended, indefinitely, to anyone, outliving
	// whoever gave it.
	probeOverridden bool
	cfg             Config
	sess            Session
	log             *slog.Logger

	mu       sync.Mutex
	cmdConn  net.Conn
	dataConn *dataClient
	lastBuf  int
	// hostSess is the session the client has been told of, by the link
	// layer's number for it, and 0 when none is up; hostSessEnded is when it
	// was last told that one was over. See hostdata.go.
	hostSess      uint64
	hostSessEnded time.Time
	// bandwidth is the token reported in CONNECTED. VARA *HF* names bandwidths
	// numerically (500/2300/2750); VARA *FM* names them NARROW and WIDE. This
	// is an FM modem, so it must use the words: BPQ32 reads the token, and is
	// understood to map it onto Winlink CMS mode numbers, so reporting "2300"
	// from an FM station risks mis-classifying it upstream. What BPQ32 and the
	// CMS actually record a sterna session as has not been verified, and a
	// gateway recorded as VARA FM would be advertised as a mode it is not;
	// docs/TNC.md ("What a gateway reports upstream") says what has to be
	// checked before a gateway relies on this.
	//
	// It is fixed at construction from Config.Bandwidth and a client cannot
	// move it. It used to be whatever the last BWnnnn command asked for, which
	// was defensible only while the waveform offered no choice: now that it
	// does, a client sending BW2750 at a station transmitting 2.3 kHz would
	// have advertised WIDE to BPQ32 and the CMS. Asking does not widen a
	// radio.
	bandwidth string
	// cqInFlight is true while a general call is being transmitted. See the
	// CQFRAME handler: without it a host can queue transmissions faster than
	// the radio can make them, and none of them can be called back.
	cqInFlight bool
	// cqEndedAt is when the last general call that may have transmitted
	// anything came back from the link layer; zero before the first. One the
	// link layer gave back having keyed nothing (arq.ErrNotKeyed) does not
	// move it. cqInterval is how long after it the next is refused, and
	// cqRefusalLogged keeps that refusal to one log line per call. See
	// cqMinInterval.
	cqEndedAt       time.Time
	cqInterval      time.Duration
	cqRefusalLogged bool
	// cqNotKeyedLogged is the reason last logged for a general call that
	// keyed nothing. Such a call does not start the interval, so a client
	// may ask again at once and for as long as it likes; the same reason is
	// logged once at the default level, until a call gets further.
	cqNotKeyedLogged string
	// now is time.Now, except in a test that has to move the clock past
	// cqInterval without sleeping through it.
	now func() time.Time
	// callInFlight is true while a CONNECT or a PROBE is with the link
	// layer, which serves requests one at a time. A second one used to queue
	// behind the first, and a queue of calls is transmissions nobody can
	// stop: measured, three CONNECTs sent eighteen frames where one sent six,
	// and a CONNECT queued behind one that hostGone abandoned ran a whole
	// call after its client had gone. One latch for both, because a CONNECT
	// queued behind a probe has the same problem.
	callInFlight bool
	// call is the latest claim of that slot, in flight or not; nil before
	// the first. See claimCall.
	call *callClaim
	// txMu hands this server's own transmissions - a general call, a call,
	// a probe - to the link layer one after another. The link layer serves
	// requests in turn anyway; what this adds is that a CONNECT or PROBE
	// waiting behind a CQFRAME waits here, and one abandoned meanwhile is
	// dropped without ever reaching the link layer: measured, before
	// anything could withdraw a request the link layer was holding, a
	// CONNECT queued behind a CQ by a client that then left went on to send
	// four CONNECT keyups for nobody.
	txMu sync.Mutex
	// abortMu puts ABORT's OK ahead of the outcome of the call or probe it
	// withdraws, the order TNC.md gives a teardown. ABORT holds it from the
	// withdrawal until the OK has been written, and a claim's goroutine
	// holds it to write its outcome, so DISCONNECTED or PROBE FAILED cannot
	// overtake the OK: once the withdrawal took effect at once, the outcome
	// came first in about one run in thirty under the race detector on
	// Linux. The withdrawal still precedes the OK, so a client slow to read
	// its replies cannot keep the transmitter going.
	abortMu sync.Mutex
	// discQueued and abortQueued hold at most one DISCONNECT and one ABORT
	// waiting for the link layer. A second of either asks for nothing the
	// first does not already do, and each one queued is a goroutine.
	discQueued, abortQueued bool
	// refusedVerbs are the verbs this client has already been refused and
	// had logged at Info. See logRefusedVerb.
	refusedVerbs map[string]bool
	// logged bounds what clients make this server log. See logbound.go.
	logged logBound

	// edges carries the radio's BUSY and PTT transitions to pumpEdges, so
	// the radio's goroutines never write to a socket. edgeNow and edgeKnown
	// are the latest of each kind, and edgesLost says the queue was full
	// for at least one. See radioEdge.
	edges     chan radioEdge
	edgeNow   [edgeKinds]radioEdge
	edgeKnown [edgeKinds]bool
	edgesLost bool

	// inHand counts octets serveData has read from the data socket and not
	// yet stopped counting. See buffered.
	inHand atomic.Int64
	// dataWait bounds one write to the data client. See writeData.
	dataWait time.Duration

	pathSrc PathSource
	// Unsolicited SN state: the last wideband value observed and when one was
	// last sent, for the ~1 dB hysteresis plus minimum interval that keeps a
	// changing channel from flooding the socket. snSeen distinguishes "never
	// observed" from a genuine 0.0 dB.
	snLast   float64
	snSeen   bool
	snSentAt time.Time
	// chat is true from a client's CHAT ON until its CHAT OFF or until it
	// goes, closed or displaced by another client: while it is, each
	// received data block is followed by an SN line.
	// See reportBlockSN.
	chat bool
	// datagramConn is the command connection that sent DATAGRAM ON, from
	// then until its DATAGRAM OFF or until it goes, closed or displaced:
	// received datagrams are written to it and to no other, and only it
	// may send. The connection and not a yes or no, because a takeover can
	// fall while a command of the old client is running: a flag set by it
	// would be the next client's opt-in, which it never gave.
	// datagramFailLogged is the reason last logged for a
	// datagram that was not sent. See datagram.go.
	datagramConn       net.Conn
	datagramFailLogged string
	// dgMu makes one step of changing datagramConn and telling the link
	// layer, and of a send's check that its connection is still the client
	// and its admission. Without it a DATAGRAM ON that had set the field
	// could tell the link layer after a takeover had told it to stop, and
	// leave it queueing for a client that never asked. Taken before mu,
	// never inside it, and never across a write to the client.
	dgMu sync.Mutex
	// kissOn says the KISS port is being served, and kiss holds its clients
	// and counts. See kiss.go. kissOn is set once, before anything is
	// served, and read under mu.
	kissOn bool
	kiss   kissState
	// bufSample, when a test sets it, is what tells the event pump to
	// sample BUFFER for the unsolicited line, in place of its half-second
	// ticker: a test of what the pump does with a sample and an event that
	// are due together has to say when the sample is due.
	bufSample <-chan time.Time
	// cmdMu is held for each command line, from the check that its
	// connection is still the client to the end of its answer, and for the
	// release of what a departed client held. See runCommand. Taken before
	// every other lock here. It is held across writes to that connection,
	// so whoever displaces a client closes its connection first.
	cmdMu sync.Mutex
	// wmu is held for each line written to the command client. See
	// writeLine. Taken before mu, and never together with dgMu.
	wmu sync.Mutex
	// waiting is the command connections that have not taken the port over,
	// the one that has waited longest first. See maxWaiting. firstWait is
	// firstCommandWait, and a field so that a test need not wait it out.
	waiting   []net.Conn
	firstWait time.Duration
	// cmdWait bounds one write to the command client, five seconds. A field
	// so that a test of a client that has stopped reading need not wait it
	// out.
	cmdWait time.Duration
}

// SetPathSource wires the diagnostic queries to the radio. Called once at
// startup, before Serve; without it SN, BITRATE and PATH answer WRONG.
func (s *Server) SetPathSource(p PathSource) { s.pathSrc = p }

// withDefaults fills in what a Config leaves unset.
func (cfg Config) withDefaults() Config {
	cfg.Bind = normaliseBind(cfg.Bind)
	if cfg.Bind == "" {
		cfg.Bind = "127.0.0.1"
	}
	if cfg.CommandPort == 0 {
		cfg.CommandPort = 8300
	}
	if cfg.DataPort == 0 {
		cfg.DataPort = cfg.CommandPort + 1
	}
	if cfg.ProbeBudget <= 0 {
		cfg.ProbeBudget = probe.DefaultBudget
	}
	return cfg
}

// normaliseBind strips one pair of brackets from an IPv6 address. "[::1]" is
// how an address with colons in it is usually written next to a port, and an
// operator who types it has asked for the same thing as "::1". Normalised
// once, here, so the loopback check and the listener read the same address:
// checked bracketed and then bracketed again by net.JoinHostPort, it fails
// to bind.
func normaliseBind(addr string) string {
	if len(addr) >= 2 && addr[0] == '[' && addr[len(addr)-1] == ']' {
		return addr[1 : len(addr)-1]
	}
	return addr
}

// IsLoopbackBind reports whether a bind address keeps the host interface to
// this machine. cmd/sterna refuses any other address unless the operator
// says -expose-tnc. The empty string and "0.0.0.0" are the dangerous ones and
// are easily mistaken for defaults: both mean every interface.
//
// It is the one definition of loopback for an address the operator typed.
// Once a listener is bound, serve decides from the address actually bound,
// which is the same test applied to the truth: it used to compare against a
// list of three spellings of its own, and so warned "reachable beyond this
// machine" about 127.0.0.2, an address the startup check had just accepted.
func IsLoopbackBind(addr string) bool {
	addr = normaliseBind(addr)
	switch addr {
	case "localhost":
		return true
	case "", "0.0.0.0", "::", "*":
		return false
	}
	ip := net.ParseIP(addr)
	return ip != nil && ip.IsLoopback()
}

// exposed reports whether a bound listener can be reached from beyond this
// machine. An address that is not TCP is treated as exposed: the warning it
// drives is the safe one to give wrongly.
func exposed(a net.Addr) bool {
	tcp, ok := a.(*net.TCPAddr)
	return !ok || !tcp.IP.IsLoopback()
}

// hostPort joins a bind address and a port. net.JoinHostPort brackets an IPv6
// address; formatting "%s:%d" did not, and "::1:8300" fails to listen with
// "too many colons in address".
func hostPort(bind string, port int) string {
	return net.JoinHostPort(bind, strconv.Itoa(port))
}

// New creates a server bound to a session.
func New(cfg Config, sess Session, logger *slog.Logger) *Server {
	cfg = cfg.withDefaults()
	bw := cfg.Bandwidth
	if bw != bwNarrow && bw != bwWide {
		// An unset or unrecognised token means narrow. DataPort is the modem's
		// default profile and the only one that fits every band plan, so it is
		// also the safe thing to advertise when in doubt: a station filed as
		// narrow that is in fact narrow is correct, and one filed as wide that
		// is not is a fault upstream.
		bw = bwNarrow
	}
	return &Server{cfg: cfg, sess: sess, log: logger, bandwidth: bw, lastBuf: -1,
		refusedVerbs: map[string]bool{}, edges: make(chan radioEdge, radioEdgeQueue),
		dataWait: 30 * time.Second, cqInterval: cqMinInterval, now: time.Now,
		cmdWait: 5 * time.Second, firstWait: firstCommandWait}
}

// cqNotSent tells the host that a general call it was answered OK for did
// not go on the air. See the CQFRAME handler.
const cqNotSent = "CQ NOTSENT"

// cqMinInterval is the shortest time between the end of one general call and
// the acceptance of the next, whoever asks: the bound belongs to the station,
// so a client that reconnects does not start it again.
//
// It runs from a call that keyed the transmitter, or may have. It exists to
// bound airtime, and a call the link layer gave back with nothing
// transmitted (arq.ErrNotKeyed: the channel never cleared, or the station was
// stopping) used none: counted, as it was at first, it left a client told
// CQ NOTSENT unable to try again for thirty seconds though the channel had
// heard nothing from this station. A call that failed any other way is
// counted, since its identification may have gone out, and so is one the
// link layer cannot vouch for either way.
//
// One call at a time (cqInFlight) bounds how many are queued and nothing
// else: a client that sends CQFRAME each time the last one finishes keeps the
// transmitter keyed for as long as the channel lets it, every call with an
// identification in front. A general call is addressed to everyone on the
// channel, so that is everyone's problem, and a program calling on a timer is
// the ordinary way to use it, not an attack.
//
// Where thirty seconds comes from: it is this project's own figure. The
// command document this interface follows (EA5HVK's, the 2021-11-01 and
// 2022-02-13 editions) gives the CQFRAME command and no interval between
// calls, so there was no published figure to take. Thirty seconds is about
// the least a caller can usefully listen for, since an answer needs a person
// at the far end to see the call and decide to connect, and it leaves the
// channel to everyone else for all but a few percent of the time.
//
// What it costs, counted from the waveform's own samples for an
// identification and a general call in one transmission, from key to unkey at
// the radio's defaults (the 500 ms PTT lead, the 50 ms gap between the two
// frames and the 30 ms tail); TestWhatTheGeneralCallIntervalCosts holds every
// figure here and prints the whole table. A general call goes out at the rung
// the ladder stands on, which is the configured ceiling on a station that has
// not held a session and may be any rung below it afterwards, so the bound is
// taken over all of them.
//
//   - A callsign of up to ten characters: 1.60 s keyed on anyradio at
//     BPSK-1/2, the slowest case in the catalogue (1.38 s on dataport, 1.07 s
//     on dataport-wide), so a client calling as often as it is allowed keys
//     5.1% of the time. At the shipped QAM16-3/4 ceiling it is 0.86 to
//     0.94 s, 3.1% at most. For comparison, 10 s would allow 13.8% in the
//     slowest case and 60 s would hold it to 2.6%.
//   - Up to 24 characters: 2.42 s in the slowest case, 7.5%.
//   - The longest callsign a station can identify under at all (218
//     characters on anyradio, whose frame holds no longer identification;
//     the wire's 255 on the other two): 9.67 s on anyradio at BPSK-1/2,
//     24.4%. At QAM16-3/4 the same callsign keys for 2.27 s, 7.0%.
//
// Those are at the default lead. The lead is the one part of the keyed time
// that differs between stations: -txdelay sets it and the link layer
// lengthens it during a session for a far station that needs it, both up to
// radio.MaxLeadTime, 2 s, and a general call is taken during a session. At
// that lead the slowest call for a callsign of up to ten characters keys for
// 3.10 s, 9.4% of the time. A station whose transmit-time limit is too short
// for the identification and the call together sends them as two
// transmissions, each with its own lead.
//
// So the interval bounds how often a call goes out, and its share of the
// channel grows with the callsign. That is accepted, not overlooked: a
// station with an identifier that long pays for it in every identification it
// sends, not only in its general calls, and an interval scaled to the keyed
// time was not built for a case nobody has.
//
// Fixed, not a setting, unlike the probe budget it is modelled on. That one
// is the operator's bound on what strangers can make the station transmit,
// and a host command adjusts it; this one bounds the host itself, and a limit
// the limited party can lower is not one.
const cqMinInterval = 30 * time.Second

// Listeners are the host interface's ports, bound and not yet served: the
// command and data ports, and the KISS port when Config.KISS asks for it.
type Listeners struct {
	cmd, data net.Listener
	kiss      net.Listener // nil unless Config.KISS
}

// Listen binds the command and data ports cfg names, and with Config.KISS
// the KISS port two above the command port.
//
// cmd/sterna calls it before it opens the radio, and that order is the point.
// The ports used to be bound by Run (since removed) on a goroutine after the
// sound card and the PTT device were open, so a second instance on the default
// port first opened the serial port of the one already running (which drops
// RTS and DTR on open), then logged an error and exited 0 with "modem running"
// as likely as not its last line. A port somebody else holds is now the first
// thing the operator hears about, and nothing has been touched.
func Listen(cfg Config) (*Listeners, error) {
	cfg = cfg.withDefaults()
	cmd, err := listen(cfg.Bind, cfg.CommandPort, "command")
	if err != nil {
		return nil, err
	}
	data, err := listen(cfg.Bind, cfg.DataPort, "data")
	if err != nil {
		cmd.Close()
		return nil, err
	}
	l := &Listeners{cmd: cmd, data: data}
	if cfg.KISS {
		// Bound here with the other two, and for their reason: a port
		// somebody else holds stops the start before the radio is touched.
		if l.kiss, err = listen(cfg.Bind, cfg.CommandPort+kissPortOffset, "KISS"); err != nil {
			cmd.Close()
			data.Close()
			return nil, err
		}
	}
	return l, nil
}

// Close releases the ports. Serve closes them itself when it returns; this
// is for a caller that bound them and then never got as far as serving.
func (l *Listeners) Close() {
	l.cmd.Close()
	l.data.Close()
	if l.kiss != nil {
		l.kiss.Close()
	}
}

func listen(bind string, port int, which string) (net.Listener, error) {
	ln, err := net.Listen("tcp", hostPort(bind, port))
	if err == nil {
		return ln, nil
	}
	if addrInUse(err) {
		// The commonest way to get here is a second copy of this program, or
		// another modem already on the conventional port. Say so: the bare
		// "address already in use" names the symptom and not the cause.
		return nil, fmt.Errorf("tnc: %s port %d is already in use; is another sterna or "+
			"another modem already serving it? -port picks another: %w", which, port, err)
	}
	return nil, fmt.Errorf("tnc: %s port: %w", which, err)
}

// addrInUse reports a bind refused because another socket holds the port.
// Windows reports that as WSAEADDRINUSE, 10048, which the syscall package does
// not map onto its EADDRINUSE.
func addrInUse(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == syscall.EADDRINUSE || (runtime.GOOS == "windows" && errno == 10048)
}

// Serve serves on ports Listen bound, until ctx is cancelled, and closes them.
func (s *Server) Serve(ctx context.Context, l *Listeners) error {
	return s.servePorts(ctx, l.cmd, l.data, l.kiss)
}

// serve is servePorts with the KISS port off, which is what every test but
// the KISS port's own wants.
func (s *Server) serve(ctx context.Context, cmdLn, dataLn net.Listener) error {
	return s.servePorts(ctx, cmdLn, dataLn, nil)
}

// servePorts serves on listeners already bound, until ctx is cancelled, and
// closes them; kissLn is nil when the KISS port is off. Serve is the public
// face of it; the tests call it, or serve, directly because
// they have to hold their ports from the moment they choose them: a port
// chosen, released and bound again is one any other process can take in
// between. See holdPortPair.
//
// Everything it started stops with it, client connections included: each
// one closes itself when the context ends (see serveCommand and serveData).
// They used to outlive it, readers parked on their sockets, so a Server could
// not be stopped cleanly by anything that embedded it. Closing the command
// connection runs hostGone, which at shutdown may queue a Disconnect. A link
// layer stopping on the same context answers it with its own cancellation,
// or never takes it up, and ends the session itself with an identification
// and a DISC (arq's Run); one that is still running disconnects, which is
// right, since the client's going is what ended the session. What hostGone
// would put back of the operator's configuration is left alone while
// stopping (see serveCommand): put back, the station's own callsign could be
// what that last identification and DISC went out under, on a session the
// client's callsign had carried.
func (s *Server) servePorts(ctx context.Context, cmdLn, dataLn, kissLn net.Listener) error {
	defer cmdLn.Close()
	defer dataLn.Close()
	if kissLn != nil {
		defer kissLn.Close()
		// The drops no line has said yet, before the log goes quiet.
		defer s.kissSummary()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	s.log.Info("host interface ready",
		"command", cmdLn.Addr().String(), "data", dataLn.Addr().String())
	if exposed(cmdLn.Addr()) {
		s.log.Warn("command port is reachable beyond this machine; anyone who can "+
			"reach it can transmit under your callsign", "bind", cmdLn.Addr().String())
	}

	if kissLn != nil {
		s.log.Info("KISS port ready: it carries KISS data frames between sterna stations, "+
			"and on the air they are not AX.25", "kiss", kissLn.Addr().String())
		if exposed(kissLn.Addr()) {
			s.log.Warn("KISS port is reachable beyond this machine; anyone who can "+
				"reach it can transmit under your callsign", "bind", kissLn.Addr().String())
		}
		// Received datagrams are on for as long as the port is, whether or
		// not a client is attached: its clients ask by connecting, and tying
		// the switch to a count of them would race a command client's going.
		//
		// Before any port accepts, the command port included. A command
		// client taking the port over calls syncDatagrams too, and one that
		// read kissOn before it was set and reached the link layer after
		// this call would switch the lane off under a port that is on.
		s.dgMu.Lock()
		s.mu.Lock()
		s.kissOn = true
		s.mu.Unlock()
		s.syncDatagrams()
		s.dgMu.Unlock()
	}

	failed := make(chan error, 3)
	go func() { failed <- s.acceptLoop(ctx, cmdLn, "command", s.serveCommand) }()
	go func() { failed <- s.acceptLoop(ctx, dataLn, "data", s.serveData) }()
	if kissLn != nil {
		go func() { failed <- s.acceptLoop(ctx, kissLn, "KISS", s.serveKISS) }()
	}
	go s.pumpEvents(ctx)
	go s.pumpEdges(ctx)

	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

// The two bandwidth tokens an FM station may report. VARA FM uses these words
// where VARA HF uses a number of hertz.
const (
	bwNarrow = "NARROW"
	bwWide   = "WIDE"
)

// fmBandwidth maps an HF-style bandwidth in hertz onto the FM vocabulary.
// Anything at or below the widest narrow-profile channel is NARROW; the split
// is at 2750 because that is the largest bandwidth VARA HF names, and a client
// asking for more than a voice channel is asking for the data-port profile.
func fmBandwidth(hz int) string {
	if hz > 2750 {
		return bwWide
	}
	return bwNarrow
}

// parseBandwidth maps a bandwidth token onto the FM vocabulary, in whichever
// dialect it arrives.
//
// Both directions need it, for different reasons. On input a client may be
// HF-minded and send a number of hertz or FM-minded and send the word, and
// refusing either would refuse half the client population. On output — a
// general call heard from another station — the token came off the air, so it
// is mapped onto one of the two words rather than echoed, and the
// line-delimited command socket never carries a string a remote station chose.
func parseBandwidth(tok string) (string, bool) {
	tok = strings.TrimSpace(tok)
	switch strings.ToUpper(tok) {
	case bwNarrow:
		return bwNarrow, true
	case bwWide:
		return bwWide, true
	}
	if hz, ok := positiveDecimal(tok); ok {
		return fmBandwidth(hz), true
	}
	return "", false
}

// positiveDecimal reads a number of hertz. Digits only: strconv.Atoi accepts
// a leading sign, and "+2300" is a form neither dialect defines; a token we
// do not recognise should be refused rather than guessed at. Zero is not a
// bandwidth either.
func positiveDecimal(tok string) (int, bool) {
	if tok == "" || strings.IndexFunc(tok, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, false
	}
	n, err := strconv.Atoi(tok)
	return n, err == nil && n > 0
}

// formatAge renders how long ago something happened, for the HEARD reply.
// Whole seconds only — sub-second precision on a channel where one frame
// lasts longer than a second would be false precision — and Go's own duration
// spelling ("1m30s"), because it is compact and contains no whitespace, which
// matters on a socket whose clients split fields on it.
func formatAge(d time.Duration) string {
	if d < 0 {
		// A clock stepped backwards between recording and reporting. "Heard
		// in the future" helps nobody; "just now" is the honest rounding.
		d = 0
	}
	return d.Truncate(time.Second).String()
}

// tuneKeepAlive asks the kernel to notice a peer that vanished without closing
// the connection — a crashed client, a pulled cable, a dropped Wi-Fi link.
//
// This matters more than it looks. Without it, such a connection stays open
// forever from our side, and on the modem this dialect was modelled on that is
// exactly the failure that leaves the host interface occupied so no other
// client can connect. An application-level idle timeout would be the wrong fix:
// a gateway sitting in LISTEN sends nothing for hours and is perfectly healthy.
func tuneKeepAlive(conn net.Conn, log *slog.Logger) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	if err := tcp.SetKeepAliveConfig(net.KeepAliveConfig{
		Enable:   true,
		Idle:     30 * time.Second,
		Interval: 10 * time.Second,
		Count:    3,
	}); err != nil {
		log.Debug("could not configure TCP keepalive", "err", err)
	}
}

// acceptLoop accepts connections until ctx ends, and then returns nil.
//
// It used to return on any Accept error, silently, leaving a station that
// went on identifying on the air with no host interface and nothing in the
// log: serve kept waiting on its context, so nothing upstream ever heard. A
// transient error, such as running out of file descriptors, is now logged
// and retried with a backoff capped at a second, as net/http does. A
// listener closed underneath it is the one error retrying cannot mend, and
// is returned, so the station stops with it rather than running on deaf.
func (s *Server) acceptLoop(ctx context.Context, ln net.Listener, which string,
	handle func(context.Context, net.Conn)) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var backoff time.Duration
	failures := 0
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return fmt.Errorf("tnc: %s port stopped accepting: %w", which, err)
			}
			if failures == 0 {
				s.log.Warn("could not accept a connection; retrying", "port", which, "err", err)
			}
			failures++
			backoff = min(max(2*backoff, 5*time.Millisecond), time.Second)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			continue
		}
		if failures > 0 {
			s.log.Info("accepting connections again", "port", which, "failed_accepts", failures)
			failures, backoff = 0, 0
		}
		go handle(ctx, conn)
	}
}

// The command socket's two limits on what a connection may send.
const (
	// maxCommandLine bounds one command line. The longest legitimate command
	// is a MYCALL with aliases, and at wire.MaxCallsign octets each 64 KiB
	// holds about 250 of them, far more than any client registers. Without a
	// bound one connection could make the station allocate until it ran out
	// of memory, and an unattended gateway that does is off the air.
	maxCommandLine = 64 << 10
	// firstCommandWait is how long a new connection has, from its first
	// octet, to send a command this station knows. One that never does is
	// not a client, and used to be kept for ever: one octet with no line end
	// was enough. A person typing at a terminal has done it well within a
	// minute. A connection that has sent nothing is not timed, because a
	// client may open its sockets when it starts and speak when its operator
	// does; maxWaiting bounds those.
	firstCommandWait = time.Minute
	// maxWaiting is how many connections may wait without having taken the
	// port over. One more closes the one that has waited longest, and not
	// the newcomer: refused at the door, a working client would be locked
	// out by whoever holds the places, where a client that speaks as it
	// connects needs its place for a moment only.
	maxWaiting = 16
)

var (
	errLineTooLong = errors.New("tnc: command line too long")
	errHTTP        = errors.New("tnc: an HTTP request on the command port")
	errNotText     = errors.New("tnc: not text on the command port")
)

// serveCommand handles the control socket. One client at a time, matching how
// the clients themselves behave.
//
// The port is plain text that ends a command at CR or LF and answers WRONG to
// anything it does not know, and that tolerance makes it obey a web browser.
// A page can POST to http://127.0.0.1:8300 without ever reading the reply,
// and the body "x\rMYCALL N0EVIL\rPROBERESPOND ON\rCONNECT N0EVIL W1AW\r"
// arrives as a request line, some headers answered WRONG, and then three
// commands obeyed: a call under any callsign, under the operator's licence.
// Loopback keeps the port from the network but not from every browser on
// this machine; whether one delivers such a request depends on its own
// protections for local addresses, which nothing here controls. So a line
// shaped like HTTP ends the connection before anything after it is read, the
// defence Redis uses on its own plain-text port. HTTP is not the only thing
// that arrives: a TLS client's first message carries octets its server chose
// (a session ticket), which can be commands between two carriage returns. So
// does any octet no command line can hold (readCommandLine), and that is
// every protocol that is not text, whatever it is.
//
// And a new connection does not take the port over until it has sent a
// command this station knows. "Last connection wins" used to happen at
// accept, and then at the first line that was not HTTP, so a port scan or a
// TLS client closed the working client's connection, and listening was
// switched off when it left in its turn. A connection that said nothing took
// over after a minute, for the sake of a client that waits to be spoken to;
// none is known, and a page that preconnects to the port and is closed did
// the same. Until it has the port a connection is written nothing but WRONG
// to a line that is not a command, so a client whose first command is one
// this station lacks is told so and can go on to the next.
func (s *Server) serveCommand(ctx context.Context, conn net.Conn) {
	tuneKeepAlive(conn, s.log)
	// Closed when the server stops, so this reader returns and its cleanup
	// runs. See serve.
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	// Commands are carriage-return terminated. Tolerate LF too: some clients
	// and every human with a telnet session send it.
	r := bufio.NewReader(conn)
	s.startWaiting(conn)
	refused := map[string]bool{}
	first, ok := s.firstCommand(r, conn, refused)
	if !s.stopWaiting(conn) || !ok {
		conn.Close()
		return
	}

	s.dgMu.Lock()
	s.mu.Lock()
	prev := s.cmdConn
	s.cmdConn = conn
	// Reset the BUFFER de-duplication latch: a reconnecting client has never
	// seen a BUFFER value, and clients block waiting for one before they will
	// send or finish sending data.
	s.lastBuf = -1
	// A new client's refusals are worth logging even where an earlier
	// client's identical ones were: it may be a different program. Those it
	// had before it took the port have been.
	s.refusedVerbs = refused
	// Nor has it asked for a line per block. hostGone clears this for a
	// client that closes; one that is displaced never reaches hostGone, so
	// it is cleared here. The answering that CHAT ON turned on is left as it
	// is, as LISTEN ON's is and as everything else hostGone would put back
	// is: the newer connection has taken the state over (see the deferred
	// function below).
	s.chat = false
	// Nor for datagrams: the opt-in is the connection's, and content
	// another station chose is written only to one that asked for it. From
	// here the displaced connection's DATAGRAM lines do nothing (dgMu).
	s.datagramConn = nil
	s.mu.Unlock()
	s.syncDatagrams()
	s.dgMu.Unlock()

	if prev != nil {
		// Last connection wins. A client that died without closing its socket
		// must never be able to lock the modem out permanently, which is the
		// stale-connection failure this dialect is prone to.
		//
		// Closed at once, before anything here waits for cmdMu: a command of
		// its that is writing to a client which has stopped reading holds
		// that for as long as the write does, and the close ends the write.
		s.warn("displacing the previous command client", "previous", prev.RemoteAddr(), "new", conn.RemoteAddr())
		prev.Close()
	}
	s.info("client connected to command port", "peer", conn.RemoteAddr())

	defer func() {
		// Under cmdMu, so a client that takes the port in the meantime does
		// not have its first command undone by what is released here.
		s.cmdMu.Lock()
		defer s.cmdMu.Unlock()
		s.mu.Lock()
		ours := s.cmdConn == conn
		if ours {
			s.cmdConn = nil
		}
		s.mu.Unlock()
		conn.Close()
		if ours {
			// Only clean up if we were still the active client; otherwise a
			// newer connection has already taken over and owns the state.
			// Closed because the server is stopping, nothing is put back:
			// see serve.
			s.hostGone(ctx.Err() != nil)
		}
	}()

	if !s.runCommand(conn, first) {
		return
	}
	for {
		cmd, err := s.readCommand(r, conn)
		if err != nil {
			return
		}
		if !s.runCommand(conn, cmd) {
			return
		}
	}
}

// startWaiting counts conn among the connections that have not taken the
// port over, and closes the one that has waited longest if there are now too
// many.
func (s *Server) startWaiting(conn net.Conn) {
	s.mu.Lock()
	s.waiting = append(s.waiting, conn)
	var oldest net.Conn
	if len(s.waiting) > maxWaiting {
		oldest = s.waiting[0]
		s.waiting = slices.Delete(s.waiting, 0, 1)
	}
	s.mu.Unlock()
	if oldest != nil {
		s.warn("closing a command connection: too many are open that have sent no command, "+
			"and it has waited longest", "peer", oldest.RemoteAddr(), "limit", maxWaiting)
		oldest.Close()
	}
}

// stopWaiting ends that, and reports false when conn had been closed to make
// room.
func (s *Server) stopWaiting(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.waiting, conn)
	if i < 0 {
		return false
	}
	s.waiting = slices.Delete(s.waiting, i, i+1)
	return true
}

// firstCommand waits for the command a new connection takes the port over
// with. ok is false when the connection must be closed without ever having
// taken it: it went away, or what it sent ended it, or it sent something and
// no command within firstWait. refused collects the verbs refused meanwhile, as
// refusedVerbs does.
func (s *Server) firstCommand(r *bufio.Reader, conn net.Conn, refused map[string]bool) (cmd string, ok bool) {
	if _, err := r.Peek(1); err != nil {
		return "", false
	}
	_ = conn.SetReadDeadline(time.Now().Add(s.firstWait))
	for {
		cmd, err := s.readCommand(r, conn)
		if err != nil {
			if isTimeout(err) {
				s.info("closing a command connection: it sent something and then no command "+
					"this station knows", "peer", conn.RemoteAddr(), "within", s.firstWait)
			}
			return "", false
		}
		verb, known := knownVerb(cmd)
		if known {
			_ = conn.SetReadDeadline(time.Time{})
			return cmd, true
		}
		s.logRefusedIn(refused, verb, unsupportedCommand)
		// Written here, past writeLine: this is not the command client and
		// nothing else writes to it.
		_ = conn.SetWriteDeadline(time.Now().Add(s.cmdWait))
		if _, err := io.WriteString(conn, "WRONG\r"); err != nil {
			return "", false
		}
	}
}

// unsupportedCommand is logged for a verb this station does not have.
const unsupportedCommand = "unsupported command"

// commandVerbs is every verb handleCommand has a case for. The bandwidth
// commands, a verb with a number in it, are knownVerb's.
var commandVerbs = map[string]bool{
	"ABORT": true, "BITRATE": true, "BUFFER": true, "CALLINT": true, "CHAT": true,
	"CLEANTXBUFFER": true, "COMPRESSION": true, "CONNECT": true, "CQFRAME": true, "CWID": true,
	"DATAGRAM": true, "DISCONNECT": true, "HEARD": true, "IGNOREKISSDCD": true, "LISTEN": true,
	"MYCALL": true, "P2P": true, "PATH": true, "PROBE": true, "PROBEBUDGET": true,
	"PROBERESPOND": true, "PUBLIC": true, "RETRIES": true, "SN": true, "VERSION": true,
	"WINLINK": true,
}

// knownVerb returns a command line's verb and whether this station has it,
// whatever it then makes of the arguments.
func knownVerb(line string) (verb string, known bool) {
	if f := strings.Fields(line); len(f) > 0 {
		verb = strings.ToUpper(f[0])
	}
	if n, isBW := strings.CutPrefix(verb, "BW"); isBW {
		_, known = positiveDecimal(n)
		return verb, known
	}
	return verb, commandVerbs[verb]
}

// readCommand returns the next command, skipping empty lines. A line that is
// too long, is not text, or is shaped like HTTP, ends the connection, and is
// logged here with the peer it came from.
func (s *Server) readCommand(r *bufio.Reader, conn net.Conn) (string, error) {
	for {
		line, err := readCommandLine(r)
		if errors.Is(err, errLineTooLong) {
			s.warn("closing a command connection: a line ran past the limit",
				"peer", conn.RemoteAddr(), "limit_bytes", maxCommandLine)
		}
		if errors.Is(err, errNotText) {
			s.warn("closing a command connection that sent something no command line can "+
				"hold: a TLS client, or another program that speaks another protocol, reached "+
				"the command port, and nothing from that line on is acted on",
				"peer", conn.RemoteAddr())
		}
		if err != nil {
			return "", err
		}
		cmd := strings.TrimSpace(line)
		if cmd == "" {
			continue
		}
		if httpShaped(cmd) {
			s.warn("closing a command connection that spoke HTTP: a web page or "+
				"another web client reached the command port, and nothing from that "+
				"line on is acted on", "peer", conn.RemoteAddr())
			return "", errHTTP
		}
		s.log.Debug("command", "line", cmd)
		return cmd, nil
	}
}

// httpShaped reports a line that belongs to an HTTP request: a request line,
// whose last field is the protocol version, or the Host header every HTTP/1.1
// request carries. No command in the dialect has either shape.
func httpShaped(line string) bool {
	if f := strings.Fields(line); len(f) >= 2 && strings.HasPrefix(strings.ToUpper(f[len(f)-1]), "HTTP/") {
		return true
	}
	return len(line) >= 5 && strings.EqualFold(line[:5], "host:")
}

// readCommandLine reads one command, ended by <CR> or <LF>. The dialect
// terminates with <CR>, so reading to '\r' alone would be faithful — and
// would hang forever on the LF-only lines nc and raw telnet produce,
// silently swallowing every command, which to the operator looks like a
// dead modem rather than a framing mismatch. Accepting either terminator is
// unambiguous: commands never contain either byte. The empty-line skip in
// the caller absorbs the second half of a CRLF pair.
//
// A command line is text: UTF-8, since a callsign need not be ASCII
// (wire.ValidCallsign), with no control character but the tab, which
// separates fields as a space does. The first octet that is a control
// character ends the line and the connection there, without waiting for a
// line end that a binary protocol may never send, or may send with a command
// behind it; what is not UTF-8 is found at the line's end. One NUL ahead of a
// line is let pass, because telnet may send a carriage return as CR NUL
// (RFC 854), and so does a program that sends its C strings with their
// terminator.
func readCommandLine(r *bufio.Reader) (string, error) {
	var sb strings.Builder
	for n := 0; ; n++ {
		b, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		if b == '\r' || b == '\n' {
			if !utf8.ValidString(sb.String()) {
				return "", errNotText
			}
			return sb.String(), nil
		}
		if b == 0 && n == 0 {
			continue
		}
		if (b < ' ' && b != '\t') || b == 0x7f {
			return "", errNotText
		}
		if sb.Len() >= maxCommandLine {
			return "", errLineTooLong
		}
		sb.WriteByte(b)
	}
}

// runCommand runs one command line read from conn if conn is still the
// command client, and reports false when it is not.
//
// A displaced client's reader still has whatever that client wrote before it
// was displaced, up to 4096 octets of lines, and those lines used to run: a
// LISTEN OFF, a MYCALL or a CONNECT nobody was attached to ask for, landing
// between the new client's own and answered to it as if they were its. The
// look at who the client is and the command itself are one step, under
// cmdMu, so a line runs wholly before the takeover's first command or not at
// all.
func (s *Server) runCommand(conn net.Conn, line string) bool {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.mu.Lock()
	current := s.cmdConn == conn
	s.mu.Unlock()
	if !current {
		s.log.Debug("dropped the lines a displaced command client had still to have run")
		return false
	}
	s.handleCommand(conn, line)
	return true
}

// handleCommand runs one command line read from conn, and answers it to conn
// and to no other. What it starts and reports later, the outcome of a call,
// a probe or a general call, goes to whoever is the client then, who has
// taken it over; a datagram's outcome does not (datagram.go).
//
// Called with cmdMu held.
func (s *Server) handleCommand(conn net.Conn, line string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	verb := strings.ToUpper(fields[0])
	args := fields[1:]

	switch verb {
	case "MYCALL":
		// Clients register several callsigns — a node callsign plus one per
		// application — and route an inbound session by which one was called.
		// Accepting only the first would make a node answer on its own call and
		// silently drop every application.
		if len(args) == 0 {
			s.replyTo(conn, "WRONG")
			return
		}
		// A broadcast name is refused as the callsign or any alias, as
		// -mycall refuses it, and said why here as well as by the link
		// layer, which refuses it too: CQ or ALL names every station, so an
		// identification under it identifies nobody.
		for _, a := range args {
			if wire.IsBroadcast(a) {
				s.warn("refused MYCALL: a broadcast name is not a station and cannot be this "+
					"station's callsign or alias", "call", upperCall(a))
				s.replyTo(conn, "WRONG")
				return
			}
		}
		// The first client to override the identity is also the moment to
		// remember what the operator configured, so hostGone can put it back.
		s.callMu.Lock()
		s.mu.Lock()
		s.callOverridden = true
		s.mu.Unlock()
		// Upper-cased as -mycall is, so the identity on the air, in the log
		// and in what this station answers to are one spelling.
		calls := make([]string, len(args))
		for i, a := range args {
			calls[i] = upperCall(a)
		}
		err := s.sess.SetCallsigns(calls[0], calls[1:]...)
		if err == nil {
			// This client's callsign is not to be replaced by the restore
			// a departed client's session teardown still owes.
			s.mu.Lock()
			s.restoreOwed = false
			s.mu.Unlock()
		}
		s.callMu.Unlock()
		if err != nil {
			s.warn("refused MYCALL", "err", err)
			s.replyTo(conn, "WRONG")
			return
		}
		s.info("station callsigns set", "mycall", calls[0], "aliases", calls[1:])
		if doubt := callDoubt(calls[0]); doubt != "" {
			s.warn(doubt, "mycall", calls[0])
		}
		s.replyTo(conn, "OK")

	case "LISTEN":
		if len(args) == 0 {
			s.replyTo(conn, "WRONG")
			return
		}
		if s.cfg.Monitor && !strings.EqualFold(args[0], "OFF") {
			// Answering a call means transmitting an acknowledgement.
			s.warn("refused LISTEN ON: this station is monitor-only")
			s.replyTo(conn, "WRONG")
			return
		}
		on := !strings.EqualFold(args[0], "OFF")
		s.sess.SetListen(on)
		s.replyTo(conn, "OK")

	case "CONNECT":
		// "CONNECT <mycall> <target>" for a direct call, and
		// "CONNECT <mycall> <target> VIA <d1> [d2]" through a digipeater
		// path. VARA FM's own form, and answered the same way.
		//
		// The argument count is checked after the VIA clause is parsed
		// rather than before it. It used to be checked first, which made the
		// VIA branch below unreachable: a `CONNECT a b VIA c` has four
		// arguments, was refused as a bad count, and the log line explaining
		// why never fired. The refusal was right and the reason was invisible.
		if s.cfg.Monitor {
			s.warn("refused CONNECT: this station is monitor-only")
			s.replyTo(conn, "WRONG")
			return
		}
		// The count check comes before args[1] and args[2:] are touched:
		// slicing args[2:] on a one- or zero-argument CONNECT panics ("slice
		// bounds out of range"), and the command socket goroutine has no
		// recover — a host, or a person on telnet, sending "CONNECT" or
		// "CONNECT <call>" would otherwise take the whole station down. The
		// VIA clause is still parsed after this, so a "CONNECT a b VIA c" (four
		// arguments) reaches the VIA branch rather than being refused as a bad
		// count, which is the reachability the comment above records.
		if len(args) < 2 {
			s.replyTo(conn, "WRONG")
			return
		}
		var via []string
		rest := args[2:]
		if len(rest) > 0 {
			if !strings.EqualFold(rest[0], "VIA") {
				s.replyTo(conn, "WRONG")
				return
			}
			via = rest[1:]
			if len(via) == 0 || len(via) > wire.MaxPathHops {
				s.warn("refused CONNECT VIA: unusable path",
					"target", args[1], "path", via, "max_hops", wire.MaxPathHops)
				s.replyTo(conn, "WRONG")
				return
			}
			for i := range via {
				via[i] = upperCall(via[i])
			}
		}
		target := upperCall(args[1])
		call, ok := s.claimCall(false)
		if !ok {
			s.info("refused CONNECT: a call or a probe is already in flight", "target", target)
			s.replyTo(conn, "WRONG")
			return
		}
		s.replyTo(conn, "OK")
		go func() {
			defer call.cancel()
			s.txMu.Lock()
			err := errAbandoned
			if call.ctx.Err() == nil {
				err = s.sess.ConnectContext(call.ctx, target, via...)
			}
			s.txMu.Unlock()
			s.releaseCall(call)
			s.orphaned(call)
			if err != nil {
				attrs := []any{"target", target, "via", via, "err", err}
				// The link layer's error does not say whether the call went
				// unanswered or was refused, so the hint allows for both, as
				// connect's own does. Not for a call this station withdrew.
				if s.cfg.Profile != "" && !errors.Is(err, errAbandoned) && !errors.Is(err, context.Canceled) {
					attrs = append(attrs, "profile", s.cfg.Profile,
						"hint", "if the call went unanswered while "+target+" is on the air, "+
							"check that both stations run the same -profile: a station on "+
							"another profile cannot hear the call at all")
				}
				s.info("connect failed", attrs...)
				s.outcome("DISCONNECTED")
			}
		}()

	case "DISCONNECT":
		s.replyTo(conn, "OK")
		s.queueDisconnect()

	case "ABORT":
		// A dirty disconnect: drop the queue, send no DISC, let the far end
		// time out. That is the documented difference from DISCONNECT. The
		// link layer still identifies first if the session's last
		// transmission named nobody (arq's Abort).
		//
		// A call or a probe in flight is abandoned first. The link layer
		// serves requests one at a time, so a queued Abort waited behind the
		// whole retry budget of the call it was meant to stop: measured, the
		// call went on from two frames to six and returned 1.5 s later on its
		// own terms. The operator's stop has to stop the transmitter now.
		// Under abortMu, so what the withdrawn request reports follows this
		// OK rather than racing it.
		s.abortMu.Lock()
		s.abandonCall(false)
		s.replyTo(conn, "OK")
		s.abortMu.Unlock()
		s.mu.Lock()
		queued := s.abortQueued
		s.abortQueued = true
		s.mu.Unlock()
		if !queued {
			go func() {
				defer func() {
					s.mu.Lock()
					s.abortQueued = false
					s.mu.Unlock()
				}()
				_ = s.sess.Abort()
			}()
		}

	case "VERSION":
		// The reply must begin with the word VERSION, because clients strip
		// that prefix to read the rest. Everything after it names this software
		// honestly: an operator reading the string, or a directory listing a
		// node, must be able to tell what is really on the air.
		s.replyTo(conn, "VERSION "+s.cfg.Version)

	case "CLEANTXBUFFER":
		// Sent by BPQ32 immediately before DISCONNECT to drop queued traffic.
		s.replyTo(conn, "OK")

	case "CHAT":
		// CHAT ON implies LISTEN ON: the published command document says of
		// CHAT ON that it "Includes the LISTEN ON command", so a client
		// written to it need send no LISTEN, and treating CHAT as a no-op
		// would leave such a client unable to receive a call, which looks to
		// the operator like the modem is deaf.
		//
		// The document gives CHAT ON further properties. One is acted on
		// here: an SN line for each data block received (see reportBlockSN).
		// The others, among them an idle session that is never timed out, a
		// handover suited to typing and support for high latency, are link
		// timing, and this server changes none of it: docs/TNC.md says so.
		if len(args) == 0 {
			s.replyTo(conn, "WRONG")
			return
		}
		on := !strings.EqualFold(args[0], "OFF")
		if on && s.cfg.Monitor {
			s.warn("refused CHAT ON: this station is monitor-only")
			s.replyTo(conn, "WRONG")
			return
		}
		s.sess.SetListen(on)
		s.mu.Lock()
		// The line per block is this connection's. A takeover while
		// SetListen above was busy has ended it already, and it is not to
		// begin again for a client that has not asked.
		if s.cmdConn == conn {
			s.chat = on
		}
		s.mu.Unlock()
		s.replyTo(conn, "OK")

	case "CQFRAME":
		// The general call: how a station announces itself to anyone
		// listening. It used to be accepted and ignored, so a client could
		// send it all day and nothing went on the air.
		//
		// Two forms are taken. "CQFRAME <sourcecall>" is the published FM form
		// (EA5HVK's command document prints it as "CQFRAME Source Digi1
		// Digi2") with no digipeater; that the digipeaters may be left out is
		// this project's reading of the document, not its text. "CQFRAME
		// <sourcecall> <bandwidth>" is the document's HF form, kept because
		// this server has always taken it. Which of the two any client sends
		// to an FM modem has not been established from a source.
		//
		// The callsign argument does not choose who transmits, exactly as it
		// does not in CONNECT: this station calls under MYCALL, and a client
		// cannot pick a different callsign to transmit under by naming one in
		// an argument.
		//
		// Told apart by the second argument: one that reads as a bandwidth is
		// taken as a bandwidth; anything else there, and any third argument,
		// is a digipeater. The wire allows a station to be named all digits
		// or NARROW or WIDE (wire.ValidCallsign); a digipeater so named is
		// read as a bandwidth and the call is sent direct. No amateur
		// callsign has that form.
		// A general call carries no route on the air (SPEC, the CQ frame), so
		// the digipeater form cannot be honoured, and it is refused rather
		// than sent direct: CONNECT in this same switch goes to the trouble
		// of refusing a VIA clause it cannot honour rather than dropping it
		// silently, and a command that quietly does something other than
		// what was asked is the worse failure either way.
		if len(args) < 1 || len(args) > 3 {
			s.replyTo(conn, "WRONG")
			return
		}
		if s.cfg.Monitor {
			// A CQ is a transmission by this station like any other, so the
			// interlock applies to it on the same terms.
			s.warn("refused CQFRAME: this station is monitor-only")
			s.replyTo(conn, "WRONG")
			return
		}
		s.mu.Lock()
		asked := s.bandwidth // the bare form asks for nothing
		s.mu.Unlock()
		if len(args) >= 2 {
			bw, ok := parseBandwidth(args[1])
			if !ok || len(args) == 3 {
				// Once per client at the default level, as any refused verb
				// is: this line is the evidence that a client wants a routed
				// general call, and a client retrying in a loop must not
				// fill the log with it.
				s.logRefusedVerb(verb, "refused CQFRAME: an argument after the callsign that is "+
					"not a bandwidth names a digipeater, and a general call cannot be routed",
					"arguments", len(args))
				s.replyTo(conn, "WRONG")
				return
			}
			asked = bw
		}
		// Accepted on input, then discarded in favour of the station's own
		// profile. What goes on the air has to be the carrier this modem is
		// actually running: a CQ advertising a width the transmitter cannot
		// produce collects callers who then cannot work it, and — as with the
		// token in CONNECTED — a number would file an FM station upstream as
		// something it is not.
		// A disagreeing token is accepted and replaced, not refused — and
		// this is deliberately *not* what BW does with the same
		// disagreement.
		//
		// BW is a request to configure, so refusing it tells the client
		// something true about the station. CQFRAME is a request to act now,
		// and its arguments are advisory throughout: the callsign is ignored
		// too, because a client cannot choose what this station transmits
		// under. Refusing a general call over an advisory field would break
		// discovery for exactly the clients this command exists to serve,
		// which is a worse outcome than a client believing it advertised a
		// width it did not. Logged where they differ, and documented.
		s.mu.Lock()
		bw := s.bandwidth
		busy := s.cqInFlight
		// How long the last call has still to stand alone; see
		// cqMinInterval. Refused rather than held back and sent later: a
		// call delayed by the modem goes out when nobody is expecting it,
		// perhaps after the client that asked has gone.
		var wait time.Duration
		if !busy && !s.cqEndedAt.IsZero() {
			wait = s.cqInterval - s.now().Sub(s.cqEndedAt)
		}
		sayWait := wait > 0 && !s.cqRefusalLogged
		if wait > 0 {
			s.cqRefusalLogged = true
		}
		if !busy && wait <= 0 {
			s.cqInFlight = true
			s.cqRefusalLogged = false
		}
		s.mu.Unlock()
		// One at a time. The send runs on its own goroutine so the command
		// socket stays responsive, and without a guard a host could queue an
		// unbounded burst of them: measured, 500 CQFRAME lines produced 500
		// outstanding sends and 500 goroutines, every one of which is a
		// transmission the operator has no way to stop. A general call is not
		// something to have a queue of.
		if busy {
			s.info("refused CQFRAME: one is already being transmitted")
			s.replyTo(conn, "WRONG")
			return
		}
		if wait > 0 {
			// Once per call, not once per refusal: a client that asks again
			// every second would otherwise write thirty lines per call.
			if sayWait {
				s.info("refused CQFRAME: too soon after the last general call",
					"interval", s.cqInterval, "wait", wait.Round(time.Second))
			}
			s.replyTo(conn, "WRONG")
			return
		}
		if asked != bw {
			s.info("CQFRAME asked for a bandwidth this station does not run; "+
				"transmitting its own", "asked", asked, "transmitting", bw)
		}
		s.replyTo(conn, "OK")
		go func() {
			// Set where the call is known to have keyed nothing; anything
			// else, a panic included, leaves the interval running.
			silent := false
			defer func() {
				s.mu.Lock()
				s.cqInFlight = false
				if !silent {
					s.cqEndedAt = s.now()
				}
				s.mu.Unlock()
			}()
			s.txMu.Lock()
			defer s.txMu.Unlock()
			err := s.sess.SendCQ(bw)
			silent = err != nil && errors.Is(err, arq.ErrNotKeyed)
			s.mu.Lock()
			repeat := silent && s.cqNotKeyedLogged == err.Error()
			if silent {
				s.cqNotKeyedLogged = err.Error()
			} else {
				s.cqNotKeyedLogged = ""
			}
			s.mu.Unlock()
			if err != nil {
				// A call that keyed nothing does not start the interval, so
				// a client asking in a loop gets here as fast as the link
				// layer refuses it: the same reason twice running is said
				// once at the default level.
				say := s.info
				if repeat {
					say = s.log.Debug
				}
				say("CQ was not transmitted", "err", err, "nothing_keyed", silent)
				// The client has had its OK, and PENDING and CANCELPENDING
				// bracket every call the link layer takes up, whatever
				// becomes of it, and none it never took up: without this
				// line a client cannot tell a call that failed from one that
				// went. They are the link layer's events and this line is
				// the request's answer, so it may reach the client before,
				// between or after them.
				// A sterna extension. It is not among the modem-to-host lines
				// the published command document lists, so it starts with a
				// word none of them starts with: a client that does not know
				// it drops the whole line, where a "CQFRAME ..." line would be read as a call
				// heard from a station of that name. A fixed string for the
				// same reason the probe result is typed: nothing of the
				// error's text goes to the socket.
				s.reply(cqNotSent)
			}
		}()

	case "DATAGRAM":
		// A sterna extension: unconnected datagrams. See datagram.go.
		s.handleDatagram(conn, args)

	case "PUBLIC", "CWID", "COMPRESSION", "P2P", "WINLINK", "RETRIES", "CALLINT", "IGNOREKISSDCD":
		// Accepted for client compatibility. Compression and bandwidth are
		// properties of a waveform this modem does not have yet; accepting the
		// command without acting on it keeps clients happy and is recorded
		// honestly in docs/TNC.md rather than pretended otherwise.
		s.replyTo(conn, "OK")

	case "BUFFER":
		s.replyTo(conn, fmt.Sprintf("BUFFER %d", s.buffered()))

	case "SN":
		// Mercury's wording: SN\r answers SN <value>\r. The value is the
		// WIDEBAND figure — in-band minus 10*log10(fftN/(2*nCar)) — because
		// that is what every other modem's SN means and what a client
		// displays next to them; the in-band number would read ~10 dB
		// optimistic.
		//
		// Staleness is correctness, not polish: the receiver's scalar SNR is
		// written only on success and survives its Reset, so without the age
		// gate a five-minute-old reading would be reported as current.
		// WRONG-before-first-measurement is dialect-correct; whether Pat,
		// VarAC and BPQ32 tolerate it is to be tested against real clients on
		// real hardware, not reasoned about (maintainer decision item 9).
		if v, ok := s.freshSN(); ok {
			s.replyTo(conn, fmt.Sprintf("SN %.1f", v))
		} else {
			s.replyTo(conn, "WRONG")
		}

	case "BITRATE":
		// Mercury's wording: BITRATE (<speed_level>) <bps> BPS. The mode
		// ladder sources it — the nominal payload rate of the mode this
		// station would transmit at, not a promise about the channel.
		if s.pathSrc != nil {
			if mode, bps, ok := s.pathSrc.Bitrate(); ok {
				s.replyTo(conn, fmt.Sprintf("BITRATE (%s) %d BPS", mode, bps))
				return
			}
		}
		s.replyTo(conn, "WRONG")

	case "PATH":
		// A sterna extension, and a pure query: it never transmits, which is
		// what makes it safe on a socket that can otherwise key a
		// transmitter. Every line is token-prefixed because the dialect has
		// no versioning — a VARA-era client splits on \r, switches on the
		// first word and drops what it does not know, so an unprefixed
		// multi-line reply could desynchronise it.
		//
		// Every field is a number this station computed or a token from a
		// closed set; nothing that arrived off the air reaches this socket.
		if s.pathSrc == nil {
			s.replyTo(conn, "WRONG")
			return
		}
		rep, ok := s.pathSrc.LatestPath()
		if !ok {
			// Zero frames is reported as zero frames: no VERDICT, no
			// SUGGEST, no number derived from noise to fill a field.
			s.replyTo(conn, "PATH FRAMES 0 AGE -1")
			s.replyHum(conn)
			s.replyTo(conn, "PATH END")
			return
		}
		s.replyPath(conn, rep)

	case "PROBE":
		// A sterna extension, and the only one that transmits. It answers OK
		// immediately and delivers later — the CONNECT and CQFRAME shape, since
		// the dialect has no request/response with a deferred structured
		// answer. Every line of the answer begins with the verb, so a client
		// that does not know the word drops them rather than desynchronising.
		if len(args) != 1 {
			s.replyTo(conn, "WRONG")
			return
		}
		if s.cfg.Monitor {
			// A probe is a transmission by this station like any other.
			s.warn("refused PROBE: this station is monitor-only")
			s.replyTo(conn, "WRONG")
			return
		}
		call := upperCall(args[0])
		// Checked here as well as in the link layer: the callsign came off a
		// socket, and answering OK to a probe that cannot be sent would leave
		// the client waiting for a result that was never going to come.
		if err := wire.ValidCallsign(call); err != nil || wire.IsBroadcast(call) {
			s.log.Debug("refused PROBE: not a station callsign", "call", args[0])
			s.replyTo(conn, "WRONG")
			return
		}
		claim, ok := s.claimCall(true)
		if !ok {
			s.info("refused PROBE: a call or a probe is already in flight", "call", call)
			s.replyTo(conn, "WRONG")
			return
		}
		s.replyTo(conn, "OK")
		go func() {
			defer claim.cancel()
			s.txMu.Lock()
			err := errAbandoned
			// Checked and announced under abortMu, so a PROBE PENDING is
			// never written after the OK of an ABORT that withdrew it.
			s.abortMu.Lock()
			live := claim.ctx.Err() == nil
			if live {
				s.reply("PROBE PENDING " + call)
			}
			s.abortMu.Unlock()
			if live {
				// The result is delivered from the event stream, not from
				// here: EventProbeResult is typed, and rendering it in one
				// place is what keeps a measurement that came off the air
				// from ever reaching this socket as anything but numbers and
				// closed-set tokens.
				_, err = s.sess.ProbeContext(claim.ctx, call)
			}
			s.txMu.Unlock()
			s.releaseCall(claim)
			if err != nil {
				s.info("probe did not complete", "call", call, "err", err)
				s.outcome("PROBE FAILED " + call + " NOANSWER")
			}
		}()

	case "PROBERESPOND":
		// ON authorises this station to transmit unattended, indefinitely, to
		// anyone who learns the callsign. LISTEN reads anything that is not OFF
		// as on; this one requires the exact word, because a typo must not be
		// what keys a transmitter.
		if len(args) != 1 {
			s.replyTo(conn, "WRONG")
			return
		}
		on := strings.EqualFold(args[0], "ON")
		if !on && !strings.EqualFold(args[0], "OFF") {
			s.replyTo(conn, "WRONG")
			return
		}
		if on && s.cfg.Monitor {
			s.warn("refused PROBERESPOND ON: this station is monitor-only")
			s.replyTo(conn, "WRONG")
			return
		}
		s.overrideProbes()
		s.sess.SetAnswerProbes(on)
		s.info("probe answering", "on", on)
		s.replyTo(conn, "OK")

	case "PROBEBUDGET":
		// Seconds between answers, across all callers. Refused rather than
		// clamped when it is outside what the limiter will enforce: a client
		// that believes it set one answer per second, and got one per minute,
		// has been told something untrue about the station.
		if len(args) != 1 {
			s.replyTo(conn, "WRONG")
			return
		}
		n, err := strconv.Atoi(args[0])
		if err != nil {
			s.replyTo(conn, "WRONG")
			return
		}
		// Range-checked in seconds, before the conversion. Multiplied first,
		// a crafted figure wraps: 18446744084 seconds is 10.29 s as a
		// Duration, and 10 + 2^55 is exactly the 10 s floor, so a client
		// asking for "practically never" was told OK and got the most
		// permissive interval there is.
		if n < int(probe.MinBudget/time.Second) || n > int(probe.MaxBudget/time.Second) {
			s.info("refused PROBEBUDGET: outside the configurable range", "seconds", args[0],
				"min", probe.MinBudget, "max", probe.MaxBudget)
			s.replyTo(conn, "WRONG")
			return
		}
		if err := s.sess.SetProbeBudget(time.Duration(n) * time.Second); err != nil {
			s.info("refused PROBEBUDGET", "seconds", n, "err", err)
			s.replyTo(conn, "WRONG")
			return
		}
		s.overrideProbes()
		s.replyTo(conn, "OK")

	case "HEARD":
		// A sterna extension: no VARA modem answers it, so no existing client
		// sends it and nothing breaks by it existing. It is a query in the
		// BUFFER mould — a count line first, then one line per station — so a
		// reader always knows how many entry lines follow even with
		// notifications interleaved between them. Times are rendered as ages,
		// not timestamps: the dialect has no date vocabulary, and an age is
		// true regardless of whose clock or timezone reads it.
		stations := s.sess.Heard()
		now := time.Now()
		s.replyTo(conn, fmt.Sprintf("HEARD %d", len(stations)))
		for _, st := range stations {
			// The callsign came off the air, but wire.Decode has already
			// refused whitespace and control characters in it — the same
			// guarantee the CQFRAME notification relies on.
			line := fmt.Sprintf("HEARD %s %s %s %d",
				st.Call, formatAge(now.Sub(st.Last)), formatAge(now.Sub(st.First)), st.Frames)
			// The signal-to-noise figure of the station's last frame, in
			// SN's form, when the link layer has one. Left off rather than
			// filled with a placeholder when it has not: the line had four
			// fields before this one existed, and a reader of those four is
			// not handed a token it has to learn to skip.
			if st.SNRValid {
				line += fmt.Sprintf(" %.1f", st.SNRdB)
			}
			s.replyTo(conn, line)
		}

	default:
		// Bandwidth commands are spelled BW2300, BW500 and so on, with no
		// space. They are HF vocabulary and an HF client may still send them,
		// so they are still accepted — but they no longer change what this
		// station advertises. The profile is chosen when the modem is built,
		// from the operator's knowledge of which socket on the radio the audio
		// goes through, and a client cannot widen a radio by asking for more
		// hertz. A request that agrees with the configured profile is accepted;
		// one that does not is refused, because answering OK and then
		// transmitting something else is the dishonest option.
		//
		// The number is read the way CQFRAME reads one, digits only and more
		// than zero: strconv.Atoi alone took BW0, BW-5 and BW+2300, forms
		// neither dialect defines, and two parsers for one token disagreed.
		if strings.HasPrefix(verb, "BW") {
			if n, ok := positiveDecimal(strings.TrimPrefix(verb, "BW")); ok {
				s.mu.Lock()
				have := s.bandwidth
				s.mu.Unlock()
				if fmBandwidth(n) == have {
					s.replyTo(conn, "OK")
					return
				}
				s.logRefusedVerb(verb, "bandwidth request refused: the profile is set on this station",
					"asked", n, "profile", have)
				s.replyTo(conn, "WRONG")
				return
			}
		}
		s.logRefusedVerb(verb, unsupportedCommand)
		s.replyTo(conn, "WRONG")
	}
}

// refusedVerbsLogged bounds how many distinct refused verbs one client gets
// logged: they are chosen by whoever is on the socket.
const refusedVerbsLogged = 32

// logRefusedVerb logs a verb this station refused, at Info, once per verb per
// client. A client that fails to initialise on this modem fails on one of
// these, and at Debug the one line that said which was invisible at the
// default level - the interop evidence for extending the dialect, lost. Once
// per verb, because a client that retries in a loop, or a writer with nothing
// to say, would otherwise fill the log.
func (s *Server) logRefusedVerb(verb, msg string, attrs ...any) {
	s.mu.Lock()
	logged := s.refusedVerbs
	s.mu.Unlock()
	s.logRefusedIn(logged, verb, msg, attrs...)
}

func (s *Server) logRefusedIn(logged map[string]bool, verb, msg string, attrs ...any) {
	s.mu.Lock()
	seen := logged[verb] || len(logged) >= refusedVerbsLogged
	if !seen {
		logged[verb] = true
	}
	s.mu.Unlock()
	if seen {
		s.log.Debug(msg, append([]any{"verb", verb}, attrs...)...)
		return
	}
	if len(verb) > 32 {
		verb = verb[:32] + "..."
	}
	s.say(slog.LevelInfo, refusedVerbsLogged, msg, append([]any{"verb", verb}, attrs...))
}

// callClaim is one CONNECT's or PROBE's hold on the slot (see callInFlight),
// and the context that withdraws it.
//
// The context is made with the claim, on the command goroutine, before the
// request is handed on to anything, so nothing can come between the decision
// to call and the means of taking it back. The link layer's AbandonCall used
// to be the means, and it reached only a call the link layer had started: a
// CONNECT waiting behind anything else it was doing - a general call, an
// identification, a frame being answered - ran in full for a client that had
// gone, measured behind a CQ at four CONNECT keyups, and a probe could not be
// stopped at all. A goroutine repeating AbandonCall every 10 ms until the
// call ended narrowed that, and on a clear channel could still let a first
// keyup out.
type callClaim struct {
	probe  bool
	ctx    context.Context
	cancel context.CancelFunc
	// hostLeft says abandonCall withdrew the claim because the client had
	// gone. Guarded by the server's mu.
	hostLeft bool
	// returned says the request has come back from the link layer, and what
	// it came to is known: until then a withdrawn call can still become a
	// session (see orphaned). Guarded by the server's mu.
	returned bool
}

// claimCall takes the one slot for a CONNECT or a PROBE, and reports false
// when one is already in flight. See callInFlight. The claim's own goroutine
// passes it to releaseCall when the request returns, and cancels its context.
func (s *Server) claimCall(probe bool) (*callClaim, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.callInFlight {
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.call = &callClaim{probe: probe, ctx: ctx, cancel: cancel}
	s.callInFlight = true
	return s.call, true
}

// errAbandoned is the outcome of a CONNECT or PROBE given up on before it
// reached the link layer.
var errAbandoned = errors.New("tnc: abandoned before it was handed to the link layer")

// abandonCall withdraws the CONNECT or PROBE in flight, for a client that has
// gone (hostLeft) or has sent ABORT, wherever it is: still waiting on txMu, it
// is dropped there; waiting in the link layer's queue, it is dropped without
// transmitting; running, it stops before its next transmission.
func (s *Server) abandonCall(hostLeft bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.callInFlight {
		return
	}
	c := s.call
	c.hostLeft = c.hostLeft || hostLeft
	c.cancel()
}

// outcome writes the line that ends a CONNECT or PROBE, after the OK of any
// ABORT that withdrew it (see abortMu).
func (s *Server) outcome(line string) {
	s.abortMu.Lock()
	defer s.abortMu.Unlock()
	s.reply(line)
}

// orphaned tears down the session an abandoned call became regardless, for a
// client that has gone: answered in the moment before the withdrawal landed,
// or given way to the called station's own crossed call, after hostGone had
// looked for a session to end. Unless a new client has taken the port, and
// with it the session. Called by the claim's goroutine once the call returns.
//
// It also settles the callsign restore hostGone left for the call (see
// hostGone): after the teardown, through queueDisconnect, for a call that
// became a session; at once for one that came to nothing.
func (s *Server) orphaned(c *callClaim) {
	s.mu.Lock()
	c.returned = true
	orphan := c.hostLeft && s.cmdConn == nil
	s.mu.Unlock()
	connected := s.sess.State() == arq.StateConnected
	if orphan && connected {
		s.warn("an abandoned call became a session after its client had gone; tearing it down")
		s.queueDisconnect()
		return
	}
	if connected {
		// A session a new client holds, or one this call did not make:
		// its teardown, whenever it comes, does any restore still owed.
		return
	}
	s.callMu.Lock()
	s.mu.Lock()
	restore := s.restoreOwed && !s.discQueued && !s.calling()
	if restore {
		s.restoreOwed = false
	}
	s.mu.Unlock()
	if restore {
		s.restoreCallsign()
	}
	s.callMu.Unlock()
}

// calling reports a CONNECT with the link layer that has not yet returned,
// which may still become a session. A probe cannot. Called with mu held.
func (s *Server) calling() bool {
	return s.call != nil && !s.call.probe && !s.call.returned
}

// releaseCall frees the slot when the request that claimed it returns,
// unless endCall freed it first and another claim has it now.
//
// It is called before the outcome is written, never after: a client that
// retries the moment it reads DISCONNECTED or PROBE FAILED must find the
// slot free. Released after the reply, as it once was, a CONNECT sent on
// reading DISCONNECTED was answered WRONG about once in 7000 tries.
func (s *Server) releaseCall(c *callClaim) {
	s.mu.Lock()
	if s.call == c {
		s.callInFlight = false
	}
	s.mu.Unlock()
}

// endCall frees the slot for an outcome that arrives through the event
// stream, CONNECTED for a call and PROBE DONE for a probe, which is written
// before the request that claimed the slot has returned. For the reason
// releaseCall is called before its reply: a client that probes a list of
// stations sends the next PROBE on reading PROBE DONE.
func (s *Server) endCall(probe bool) {
	s.mu.Lock()
	if s.callInFlight && s.call.probe == probe {
		s.callInFlight = false
	}
	s.mu.Unlock()
}

// queueDisconnect asks the link layer to end the session, unless a request to
// do so is already waiting. It runs on its own goroutine, because the link
// layer may be busy for a long time (a data block, a call attempt) and nothing
// that calls this may wait for it: the command socket must stay responsive,
// and pumpEvents must keep draining events while the run loop that would
// serve the request is itself waiting to hand it one.
//
// Once the link layer has answered, the configured callsign goes back if
// hostGone left a departed client's in place for this teardown (see
// restoreOwed): the DISC and the closing identification have gone out by
// then, under the callsign the session ran under.
func (s *Server) queueDisconnect() {
	s.mu.Lock()
	queued := s.discQueued
	s.discQueued = true
	s.mu.Unlock()
	if queued {
		return
	}
	go func() {
		err := s.sess.Disconnect()
		stopped := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		switch {
		case stopped:
			// The link layer is stopping. It ends a session still up
			// itself, with an identification and a DISC (arq's Run), so
			// this is the expected answer at every shutdown with a session
			// up and not a failure worth an operator's attention.
			s.log.Debug("disconnect left to the link layer's own shutdown", "err", err)
		case err != nil:
			s.info("disconnect failed", "err", err)
		}
		// Cleared, and the restore claimed, in the one step that also
		// frees the slot, so a hostGone that finds the slot taken can
		// leave its restore to this goroutine and know it will be seen.
		// Not for a link layer that is stopping: its shutdown may be
		// sending the session's last identification at this moment.
		s.callMu.Lock()
		s.mu.Lock()
		s.discQueued = false
		restore := s.restoreOwed && !stopped
		s.restoreOwed = false
		s.mu.Unlock()
		if restore {
			s.restoreCallsign()
		}
		s.callMu.Unlock()
	}()
}

// restoreCallsign puts the configured callsign back, for a client that has
// gone. Called with callMu held.
func (s *Server) restoreCallsign() {
	if err := s.sess.SetCallsigns(s.cfg.MyCall); err != nil {
		s.warn("could not restore the configured callsign", "err", err)
		return
	}
	s.info("restored the station's configured callsign", "mycall", s.cfg.MyCall)
}

// overrideProbes records that a client has changed probe answering, so
// hostGone puts the operator's settings back.
func (s *Server) overrideProbes() {
	s.mu.Lock()
	s.probeOverridden = true
	s.mu.Unlock()
}

// freshSN returns the wideband SNR figure, or false when there is no
// measurement younger than path.MaxAge. The conversion constant is a property
// of the profile (10.10 dB at 50 carriers, 11.53 at 36, 7.14 at 99) and rides
// in the report rather than being recomputed here.
func (s *Server) freshSN() (float64, bool) {
	if s.pathSrc == nil {
		return 0, false
	}
	rep, ok := s.pathSrc.LatestPath()
	if !ok || !rep.SNRValid || time.Since(rep.SNRAt) > path.MaxAge {
		return 0, false
	}
	return rep.SNRdB - rep.WidebandGapDB, true
}

// replyPath renders one report as token-prefixed lines. Closed-set tokens
// only: the verdict token comes from a compiled-in switch, the profile name
// from this station's own catalogue, and every other field is a number.
func (s *Server) replyPath(conn net.Conn, rep path.Report) {
	s.replyTo(conn, fmt.Sprintf("PATH PROFILE %s %.0f %.0f %d",
		strings.ToUpper(rep.ProfName), path.Hz(rep.CarLo), path.Hz(rep.CarHi),
		rep.CarHi-rep.CarLo+1))
	s.replyTo(conn, fmt.Sprintf("PATH FRAMES %d AGE %d", rep.Frames,
		int(time.Since(rep.LastAt).Seconds())))
	if rep.SNRValid && time.Since(rep.SNRAt) <= path.MaxAge {
		s.replyTo(conn, fmt.Sprintf("PATH SNR %.1f %.1f", rep.SNRdB, rep.SNRdB-rep.WidebandGapDB))
	}
	s.replyHum(conn)
	if rep.Verdict != path.VerdictNone {
		conf := "HIGH"
		if !rep.ConfHigh {
			conf = "LOW"
		}
		s.replyTo(conn, fmt.Sprintf("PATH VERDICT %s %.0f %.0f CONF %s",
			rep.Verdict.Token(), rep.BandLoHz, rep.BandHiHz, conf))
	}
	if rep.Suggest != nil {
		s.replyTo(conn, fmt.Sprintf("PATH SUGGEST %s %.0f %.0f CELLS %d %d",
			strings.ToUpper(rep.Suggest.Prof.Name),
			path.Hz(rep.Suggest.Prof.CarLo), path.Hz(rep.Suggest.Prof.CarHi),
			rep.Suggest.CellsKept, rep.Suggest.CellsNow))
	}
	for _, c := range rep.Carriers {
		// P marks the pilot carriers, whose quality figure is decision-free,
		// so a host that cares can see which entries to trust hardest. Both
		// columns are relative dB, exactly as in the operator chart: no level
		// ever travels without the quality figure beside it.
		pd := "D"
		if c.Pilot {
			pd = "P"
		}
		s.replyTo(conn, fmt.Sprintf("PATH CARRIER %.0f %+.1f %+.1f %s", c.Hz, c.LevelDB, c.MERdB, pd))
	}
	s.replyTo(conn, "PATH END")
}

// replyHum renders the standing hum comb, if there is one. It comes with
// zero frames too: the comb is measured on the far carrier's audio, not on
// frames, and a station whose frames the hum is killing is the one that most
// needs to hear about it. The grid is 50 or 60, or - for a comb on neither.
func (s *Server) replyHum(conn net.Conn) {
	h, at, ok := s.pathSrc.Hum()
	if !ok {
		return
	}
	grid := strconv.Itoa(h.Grid)
	if h.OffGrid {
		grid = "-"
	}
	s.replyTo(conn, fmt.Sprintf("PATH HUM %s %.2f %.1f AGE %d", grid, h.F0, h.Score,
		int(time.Since(at).Seconds())))
}

// replyProbe renders a completed probe as two token-prefixed lines.
//
// This is the one place in the tree where a measurement made by an
// unauthenticated stranger reaches a client, and every field of it is either a
// number that was range-checked on decode or a token from a closed set
// compiled into this build. Nothing here is a string that arrived off the air:
// the callsign is the one this station was asked to probe, the profile names
// come from its own catalogue by comparing carrier indices, the mode name is
// rendered from two integers, and the verdict is a compiled-in switch. No
// event carries unvalidated text for this socket to write raw — see
// EventProbeResult.
func (s *Server) replyProbe(ev arq.Event) {
	if ev.Probe == nil || ev.Peer == "" {
		return
	}
	// The probe is over once its result is written, so the slot is free
	// before a client can read the DONE it would send its next PROBE on.
	s.endCall(true)
	m := ev.Probe.M
	// The wideband figure, because that is what SN means in this dialect and
	// what a client displays next to other modems'. The in-band number would
	// read about 10 dB optimistic beside them.
	snr := m.SNRdB - path.WidebandGapDB(m.CarHi-m.CarLo+1)
	s.reply(fmt.Sprintf("PROBE RESULT %s %s %s %.1f %s %s",
		ev.Peer,
		token(ev.Probe.Profile), token(m.ModeName()),
		snr, ev.Probe.V.Token(), token(ev.Probe.Suggest)))
	// Sent from here rather than from the command's goroutine so that RESULT
	// and DONE cannot cross: a client reading DONE as the terminator would
	// otherwise be able to see it first.
	s.reply("PROBE DONE " + ev.Peer)
}

// upperCall upper-cases the ASCII letters of a callsign a client sent and
// leaves every other octet alone. Callsigns compare by ASCII folding alone
// (SPEC §10.12, wire.SameCall), and strings.ToUpper applies Unicode's case
// rules and turns an invalid UTF-8 octet into U+FFFD, so it could put an
// identifier on the air that differs from the one sent by more than case.
func upperCall(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// callDoubt names what looks wrong with a callsign a client set that is still
// allowed on the air, or returns "" when nothing does, as cmd/sterna's
// callsignDoubt does for -mycall: a warning, never a refusal, since no rule
// here can know every country's calls. N0CALL is the documentation's
// placeholder, and amateur callsigns carry a digit. The client's MYCALL is
// what the station identifies with while that client is connected, so it is
// judged as -mycall is.
func callDoubt(call string) string {
	base := call
	if i := strings.LastIndexByte(base, '-'); i > 0 {
		base = base[:i] // an SSID carries a digit of its own
	}
	for _, part := range strings.Split(base, "/") {
		if part == "N0CALL" {
			return "N0CALL is the documentation's placeholder, not a callsign, and this " +
				"station will identify with it on the air: the client's MYCALL should be your own"
		}
	}
	if !strings.ContainsAny(base, "0123456789") {
		return "the callsign the client set has no digit, which amateur callsigns carry: " +
			"check the client's MYCALL, because this is what the station identifies with on the air"
	}
	return ""
}

// token renders an optional closed-set name, or the dialect's placeholder. A
// missing field is reported as missing rather than as an empty one: a line
// with a hole in it re-splits into different fields at the client.
func token(s string) string {
	if s == "" {
		return "-"
	}
	return strings.ToUpper(s)
}

// maybeNotifySN sends the unsolicited SN notification on a change of at least
// snHysteresisDB, at most once per snMinInterval. The first observation is
// recorded silently rather than announced: a value is only "a change" against
// one previously seen, and announcing on connect would make a static channel
// chatty.
func (s *Server) maybeNotifySN() {
	v, ok := s.freshSN()
	if !ok {
		return
	}
	if !s.snSeen {
		s.snLast, s.snSeen = v, true
		return
	}
	if v == s.snLast {
		return
	}
	if diff := v - s.snLast; diff < snHysteresisDB && diff > -snHysteresisDB {
		return
	}
	if time.Since(s.snSentAt) < snMinInterval {
		return
	}
	s.snLast = v
	s.snSentAt = time.Now()
	s.reply(fmt.Sprintf("SN %.1f", v))
}

// reportBlockSN follows a received data block with an SN line while CHAT ON
// is in force. The published command document gives CHAT ON this property,
// an S/N report for each data block received, and says the SN line is sent
// only while CHAT ON is active; a client written to it expects a figure per
// block, where the damped notification above gives one per change.
//
// The figure is the SN query's own, with its own staleness gate: a block
// with no measurement younger than path.MaxAge behind it gets no line, since
// a line here cannot say WRONG and an old or invented number would be read
// as this block's. It is the receiver's newest measurement, not one tied to
// this block; nothing in the tree pairs a measurement with its frame yet.
//
// It also counts as the damped notification's last word, so the two do not
// both report one figure.
//
// Called from pumpEvents only, as maybeNotifySN is: the SN state has no lock.
func (s *Server) reportBlockSN() {
	s.mu.Lock()
	chat := s.chat
	s.mu.Unlock()
	if !chat {
		return
	}
	v, ok := s.freshSN()
	if !ok {
		return
	}
	s.snLast, s.snSeen, s.snSentAt = v, true, time.Now()
	s.reply(fmt.Sprintf("SN %.1f", v))
}

// The unsolicited-SN damping, on the BUSY/BUFFER precedent of suppressing
// repeated identical values: ~1 dB of hysteresis, and never more than one
// notification per interval however fast the channel moves.
const (
	snHysteresisDB = 1.0
	snMinInterval  = 10 * time.Second
)

// hostGone releases everything the departed client was holding.
//
// The bug this fixes: a client that crashes mid-session leaves the radio link
// established, so the far end waits on a station that is no longer listening to
// anyone and the channel stays occupied. Tearing the link down is the honest
// response — the conversation genuinely has no other end any more.
//
// stopping says the server is shutting down, and then the client's callsign
// and probe settings are not put back. Nothing is left to use them, and the
// callsign would change under the link layer's own shutdown, which is sending
// the session's last identification and DISC at that moment: they went out
// under whichever callsign won the race.
func (s *Server) hostGone(stopping bool) {
	s.info("command client disconnected; releasing what it held")

	// Stop answering calls: the client that asked us to is gone.
	s.dgMu.Lock()
	s.mu.Lock()
	dataConn := s.dataConn
	s.dataConn = nil
	restore := s.callOverridden && !stopping && s.cfg.MyCall != ""
	s.callOverridden = false
	restoreProbes := s.probeOverridden && !stopping
	s.probeOverridden = false
	// CHAT ON's line per block ends here with the listening it implied: the
	// next client has not asked for a line per block. For a client that is
	// displaced the line ends in serveCommand's takeover and the listening
	// carries over.
	s.chat = false
	// And the datagram opt-in, with the link layer told to stop queueing
	// them for a reader that has gone.
	s.datagramConn = nil
	s.mu.Unlock()
	s.syncDatagrams()
	s.dgMu.Unlock()
	s.sess.SetListen(false)

	// Probe answering goes back to what the operator chose, for the reason
	// listening is switched off: it was the client's to change and is not its
	// to keep. Left behind, a client's PROBERESPOND ON and PROBEBUDGET 10
	// kept the station answering anyone at the 10 s floor, about 9.65% duty,
	// until the next restart.
	if restoreProbes {
		s.sess.SetAnswerProbes(s.cfg.AnswerProbes)
		if err := s.sess.SetProbeBudget(s.cfg.ProbeBudget); err != nil {
			s.warn("could not restore the configured probe budget", "err", err)
		}
		s.info("restored the station's probe answering",
			"answer_probes", s.cfg.AnswerProbes, "budget", s.cfg.ProbeBudget)
	}

	if dataConn != nil {
		dataConn.Close()
	}

	// A call still in flight when the client leaves must be stopped, or it
	// keeps keying the radio for its whole retry budget on behalf of a client
	// that has gone — the orphaned session this teardown exists to prevent,
	// in its connecting phase. abandonCall returns the attempt to idle, or
	// drops one still waiting to start, and stops a probe the same way; the
	// state check below then finds nothing to disconnect. A call that had
	// just reached StateConnected instead is torn down by that check, and one
	// that reaches it after the check by the call's own goroutine (orphaned).
	s.abandonCall(true)

	connected := s.sess.State() == arq.StateConnected
	switch {
	case connected && stopping:
		// Queued all the same, for a link layer that goes on running; one
		// stopping with this server ends the session itself (see serve).
		s.info("stopping mid-session; the radio link ends with the station's shutdown")
	case connected:
		s.warn("host disconnected mid-session; tearing down the radio link")
	}

	// And give the station its own name back. A client's MYCALL lasts as
	// long as the client: listening was already released here, and leaving
	// the identity behind was the asymmetry — the next client to say LISTEN
	// ON without setting a callsign would have answered under a previous
	// client's identity, which the operator never configured and which is a
	// licence-obligated field. Cost a debugging hour on the bench, where a
	// station kept answering to a Winlink client's callsign long after that
	// client was gone and calls to its configured one went unheard.
	//
	// Not until the session the client leaves behind has been torn down,
	// though: that teardown is the session's DISC and closing
	// identification, and put back here, ahead of it, the callsign changed
	// under them and the session ended in the name of a station other than
	// the one it ran under. Then it is the teardown's goroutine that puts it
	// back (queueDisconnect), whether it is queued below or already under
	// way, for a client that sent DISCONNECT and left. A new client's MYCALL
	// in the meantime cancels it, and so does one that came in before this
	// point: callOverridden set again is a client that has taken the port.
	//
	// Nor while a call it made is still coming back from the link layer.
	// Withdrawn above, it can still have been answered in the moment before
	// the withdrawal landed, and the session it became was called under the
	// client's callsign; put back here, that session's DISC and closing
	// identification went out under the configured one. The call's goroutine
	// settles it once it knows what the call came to (orphaned).
	if restore {
		s.callMu.Lock()
		s.mu.Lock()
		taken := s.callOverridden
		later := !taken && (connected || s.discQueued || s.calling())
		s.restoreOwed = s.restoreOwed || later
		s.mu.Unlock()
		if !taken && !later {
			s.restoreCallsign()
		}
		s.callMu.Unlock()
	}

	if connected {
		s.queueDisconnect()
	}
}

// serveData carries session payload in both directions as a raw byte stream.
func (s *Server) serveData(ctx context.Context, tcp net.Conn) {
	tuneKeepAlive(tcp, s.log)
	conn := &dataClient{Conn: tcp}
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	s.mu.Lock()
	prev := s.dataConn
	s.dataConn = conn
	cmdConn := s.cmdConn
	s.mu.Unlock()
	if prev != nil {
		prev.Close()
	}
	// The data stream carries a session's traffic, so it ought to come from
	// whichever host is issuing the commands. A mismatch is not refused —
	// clients open the two sockets in their own order and some sit behind
	// address translation — but it is worth saying out loud, because on a
	// station bound to anything other than loopback it means someone else is
	// feeding traffic into this session.
	if cmdConn != nil {
		cmdHost, _, _ := net.SplitHostPort(cmdConn.RemoteAddr().String())
		dataHost, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
		if cmdHost != dataHost {
			s.warn("data and command connections come from different hosts",
				"command", cmdHost, "data", dataHost)
		}
	}

	defer func() {
		s.mu.Lock()
		if s.dataConn == conn {
			s.dataConn = nil
		}
		s.mu.Unlock()
		conn.Close()
	}()

	// held is the size of the chunk last handed to Send, which stays counted
	// in inHand until the next chunk is, or the socket has been found empty.
	// See buffered.
	buf := make([]byte, 4096)
	held := 0
	defer func() { s.inHand.Add(-int64(held)) }()
	// Data the link layer refuses, because no session is up or the one it was
	// written in is over, is discarded. The first refusal of a run is logged and the rest counted,
	// then reported when the run ends: one line per 4096-octet read used to
	// be about 2% of whatever a confused or hostile writer pushed, onto an SD
	// card when stderr goes to a file.
	var refused refusedRun
	defer refused.end(s)
	for {
		// With a chunk still counted, only as long as it takes to see that
		// the socket is empty.
		var wait time.Duration
		if held > 0 {
			wait = drainLook
		}
		n, sess, err := conn.next(buf, wait, s.currentSession)
		if held > 0 && n == 0 && isTimeout(err) {
			s.inHand.Add(-int64(held))
			held = 0
			continue
		}
		if n > 0 {
			s.inHand.Add(int64(n) - int64(held))
			// Counted until the socket is found empty even when it was
			// refused: what is behind it in the socket cannot be counted,
			// and BUFFER 0 says there is nothing.
			held = n
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if err := s.sess.SendIn(sess, chunk); err != nil {
				refused.add(s, n, err)
			} else {
				refused.end(s)
			}
		}
		if err != nil {
			if err != io.EOF {
				s.log.Debug("data connection closed", "err", err)
			}
			return
		}
	}
}

// refusedRun counts consecutive writes from the data socket that the link
// layer refused.
type refusedRun struct {
	writes, octets int
}

func (r *refusedRun) add(s *Server, n int, err error) {
	if r.writes == 0 {
		s.info("data from the client was refused and discarded; "+
			"further refusals are counted until one is accepted", "err", err, "bytes", n)
	}
	r.writes++
	r.octets += n
}

func (r *refusedRun) end(s *Server) {
	if r.writes > 1 {
		s.info("data from the client refused and discarded", "writes", r.writes, "bytes", r.octets)
	}
	*r = refusedRun{}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// buffered is the BUFFER figure: octets accepted from the client and not yet
// acknowledged by the far end, which is what the dialect promises and what
// clients block on before they hang up.
//
// The link layer's Outbound alone is not that. It counts only the chunk
// inside the request being served, and serveData hands the link layer one
// 4096-octet read at a time, so between two of them it read 0 while the rest
// of a host write was still waiting. The run loop is free to serve other work
// in that gap; its identification timer did, and an identification keyup
// outlasts the 500 ms BUFFER tick: sterna connect -send saw BUFFER 0,
// reported the file sent and hung up, and the rest of it was discarded by the
// DISCONNECT.
//
// So the chunk serveData holds counts too. While the link layer is carrying
// it, Outbound is the exact figure, falling as frames are acknowledged; at
// any other moment it is 0 and the chunk in hand stands in, overstating by
// at most one chunk for the instant between its last acknowledgement and
// SendIn returning, which is the safe direction. inHand reaches 0 only once
// the data socket has been found empty. Octets still in the client's own
// socket buffer cannot be counted by anything on this side.
func (s *Server) buffered() int {
	if n := s.sess.Outbound(); n > 0 {
		return n
	}
	return int(max(0, s.inHand.Load()))
}

// pumpEvents turns link events into the dialect's asynchronous notifications.
func (s *Server) pumpEvents(ctx context.Context) {
	sample := s.bufSample
	if sample == nil {
		bufTicker := time.NewTicker(500 * time.Millisecond)
		defer bufTicker.Stop()
		sample = bufTicker.C
	}
	// Clients expect a periodic sign of life on an otherwise idle socket.
	aliveTicker := time.NewTicker(60 * time.Second)
	defer aliveTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return

		case <-aliveTicker.C:
			s.reply("IAMALIVE")

		case <-sample:
			s.maybeNotifySN()
			// Clients poll progress through BUFFER; report it when it changes.
			n := s.buffered()
			// A 0 is left to the next tick while an event is waiting to be
			// written. A session that ends takes the count to 0 with it,
			// and the link layer queues its EventDisconnected before the 0
			// can be read (arq finishSession); this select picks at random
			// between a tick and an event that are both ready, so without
			// this a client could read BUFFER 0, take what it wrote as
			// acknowledged, and only then be told DISCONNECTED. Looked at
			// after the count is read, not before: the other order leaves
			// room for the session to end between the two. Only a 0 is
			// held back, so a station receiving data, with an event
			// waiting at most ticks, still reports a count that is moving.
			if n == 0 && len(s.sess.Events()) > 0 {
				continue
			}
			s.mu.Lock()
			changed := n != s.lastBuf
			s.lastBuf = n
			s.mu.Unlock()
			if changed {
				s.reply(fmt.Sprintf("BUFFER %d", n))
			}

		case d := <-s.sess.Datagrams():
			// The KISS clients first: that hand-over never waits, and the
			// line to the command client may, for cmdWait.
			s.kissDeliver(d)
			s.replyDatagram(d)

		case ev, ok := <-s.sess.Events():
			if !ok {
				return
			}
			switch ev.Kind {
			case arq.EventConnected:
				// Before the client is told, so that what it writes on
				// reading the line is the new session's and nothing written
				// earlier is.
				//
				// The end of the session before this one comes first, always
				// (arq's emit). Told all the same if it did not, because a
				// client that is told of the second station and not of the
				// first one's end has no reason to stop writing.
				if s.currentSession() != 0 {
					s.reply("DISCONNECTED")
					s.closeHostSession()
				}
				s.openHostSession(ev.Session)
				// A call that has become a session is no longer in flight,
				// so a CONNECT sent on reading this line is answered as the
				// CONNECT row of TNC.md says, not WRONG. See endCall.
				s.endCall(false)
				s.mu.Lock()
				bw := s.bandwidth
				s.mu.Unlock()
				// This station's own callsign in the pair comes from the event:
				// arq fills CalledAs with the callsign the session actually
				// used, inbound and outbound alike. Fall back to the configured
				// identity, never to an empty field — it is a licence-obligated
				// field the client shows the operator, and reading it from a
				// server-side copy of MYCALL once left it blank for a client
				// that had not sent MYCALL and stale for the next client after
				// a host loss.
				mine := ev.CalledAs
				if mine == "" {
					mine = s.cfg.MyCall
				}
				// Callsigns are reported in call order: the calling station
				// first, the called station second. Clients decide whether a
				// session is theirs by matching their own callsign against a
				// specific position, so this order is load-bearing.
				// A routed session says so: CONNECTED src dst VIA d1 [d2] BW,
				// which is VARA FM's own form. A client that cannot see the
				// route cannot tell its operator which path the contact
				// actually took, and "we got through" is a different fact
				// from "we got through via the hilltop".
				via := ""
				if len(ev.Via) > 0 {
					via = " VIA " + strings.Join(ev.Via, " ")
				}
				if ev.Inbound {
					s.reply(fmt.Sprintf("CONNECTED %s %s%s %s", ev.Peer, mine, via, bw))
				} else {
					s.reply(fmt.Sprintf("CONNECTED %s %s%s %s", mine, ev.Peer, via, bw))
				}
			case arq.EventDisconnected:
				s.reply("DISCONNECTED")
				s.closeHostSession()
			case arq.EventData:
				if ev.Session != s.currentSession() {
					// Of a session the client was not told of, which arq's
					// emit does not let happen. Whatever the client writes,
					// it is not for that station.
					s.closeHostSession()
				}
				s.writeData(ev.Data)
				s.reportBlockSN()
			case arq.EventPending:
				// Tells the host to pause scanning while a call is answered.
				s.reply("PENDING")
			case arq.EventCancelPending:
				// The release half of that lock: without it a scanning node
				// stays parked for several intervals after every failed call.
				//
				// Bare, with no callsign. The dialect specifies it that way
				// in both places it appears, and a client that matches the
				// documented string exactly would never release its scan
				// pause if we appended anything.
				s.reply("CANCELPENDING")
			case arq.EventCQ:
				// Someone else's general call. The bandwidth reported is
				// theirs, not ours: it says what the caller is transmitting,
				// which is what a client needs before it decides to answer.
				// A token we cannot place means narrow — the same rule the
				// configured profile follows, because narrow is the only
				// answer that is safe to be wrong about.
				if ev.Peer == "" {
					// Three fields or nothing. A CQ whose source is empty
					// renders as "CQFRAME  NARROW", and a client splitting on
					// whitespace reads the bandwidth as the calling station.
					// The wire layer permits an empty callsign, so this is
					// reachable from the air by anyone.
					s.info("heard a CQ with no callsign; not reporting it")
					continue
				}
				bw, ok := parseBandwidth(ev.Bandwidth)
				if !ok {
					// The link layer sets this empty when it could not vouch
					// for the token. DataPort is the safe answer to be wrong
					// about, but it is still a guess standing in for a
					// known-unknown, so it is logged rather than silent.
					s.info("heard a CQ with an unusable bandwidth token; reporting narrow",
						"from", ev.Peer, "token", ev.Bandwidth)
					bw = bwNarrow
				}
				s.reply(fmt.Sprintf("CQFRAME %s %s", ev.Peer, bw))
			case arq.EventProbeResult:
				s.replyProbe(ev)
			}
		}
	}
}

// SetBusy reports a channel-occupancy transition to the host. Clients block
// before transmitting while the channel is busy and resume on the clear edge,
// so both edges must be reported.
func (s *Server) SetBusy(busy bool) { s.radioEdge(edgeBusy, busy) }

// SetPTT reports transmitter state to the host, which some clients forward to
// their own rig control.
func (s *Server) SetPTT(on bool) { s.radioEdge(edgePTT, on) }

// The two kinds of radio edge, as indices into the latest-state arrays.
const (
	edgeBusy = iota
	edgePTT
	edgeKinds
)

// radioEdgeQueue is how many BUSY and PTT transitions may wait for a client
// that is not reading before later ones are dropped in favour of the state.
const radioEdgeQueue = 64

// radioEdge is a BUSY or PTT transition on its way to pumpEdges.
type radioEdge struct {
	kind int
	on   bool
}

func (e radioEdge) line() string {
	word := "BUSY"
	if e.kind == edgePTT {
		word = "PTT"
	}
	if e.on {
		return word + " ON"
	}
	return word + " OFF"
}

// radioEdge hands a transition to pumpEdges and returns at once.
//
// SetBusy and SetPTT are called on the radio's own goroutines: busy edges
// from the capture loop, PTT ON after carrier sense and before the key goes
// down. They used to write the notification themselves, with a 5 s deadline,
// so a client that stopped reading - a hung GUI on an unattended gateway -
// froze audio capture for up to 5 s per busy edge, past the capture buffer,
// and put up to 5 s between carrier sense saying clear and the transmitter
// keying. Measured: one SetBusy blocked 5.2 s once the unread socket filled.
// The radio's goroutines now never wait on a socket.
//
// Edges queue in order, so a client that reads sees every one. If it falls
// radioEdgeQueue behind, later edges are dropped and pumpEdges sends the
// current state of each once it catches up: a BUSY ON/OFF pair collapsed
// loses only an advisory notice, since the modem does its own carrier sense,
// and the latest PTT state is always the true one.
func (s *Server) radioEdge(kind int, on bool) {
	e := radioEdge{kind: kind, on: on}
	// The send is attempted under the lock that guards edgesLost, so a
	// failed one is recorded before pumpEdges can find the queue empty and
	// decide there is nothing to catch up on.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.edgeNow[kind], s.edgeKnown[kind] = e, true
	select {
	case s.edges <- e:
	default:
		s.edgesLost = true
	}
}

// catchUpEdges, called by pumpEdges once the edge queue is empty, sends the
// current state of each kind whose edges were dropped and whose last line
// written says otherwise.
func (s *Server) catchUpEdges(written *[edgeKinds]string) {
	s.mu.Lock()
	lost := s.edgesLost
	s.edgesLost = false
	now, known := s.edgeNow, s.edgeKnown
	s.mu.Unlock()
	if !lost {
		return
	}
	for k := range now {
		if line := now[k].line(); known[k] && line != written[k] {
			s.reply(line)
			written[k] = line
		}
	}
}

// pumpEdges writes the radio's BUSY and PTT edges to the command client.
//
// On a goroutine of its own, so that nothing else this server writes can
// hold an edge up: a write to a data client that has stopped reading waits
// up to dataWait, and while the edges shared pumpEvents with the data a
// PTT OFF waited behind it. A host that keys its own rig on PTT ON then
// holds the transmitter keyed, on dead carrier, until it reads the OFF:
// measured, 2.7 s late to a healthy command client with dataWait at 3 s, and
// dataWait is 30. Only the command socket itself can delay an edge now.
func (s *Server) pumpEdges(ctx context.Context) {
	// The last BUSY and PTT lines actually written, for catchUpEdges.
	var written [edgeKinds]string
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-s.edges:
			line := e.line()
			s.reply(line)
			written[e.kind] = line
			if len(s.edges) == 0 {
				s.catchUpEdges(&written)
			}
		}
	}
}

func (s *Server) reply(msg string) { s.writeLine(nil, msg, false) }

// replyTo answers conn, if conn is still the command client.
func (s *Server) replyTo(conn net.Conn, msg string) {
	if conn != nil {
		s.writeLine(conn, msg, false)
	}
}

// writeLine writes one line to the command client: to whoever that is when
// only is nil, and otherwise to only, or to nobody if only is no longer the
// client. whole closes the connection when the line went out in part; see
// replyWhole, whose lines are the ones that need it.
//
// One line at a time, under wmu, from the look at who the client is to the
// end of the write and the close. The lines come from several goroutines:
// a command's reader, the event pump with its keepalive, and those that
// report a call, a probe, a general call or a datagram. The socket takes
// their writes one at a time by itself, but not a write and what is done
// about how it ended: a keepalive written between a DATAGRAM line cut
// short and the close that follows it is the continuation the close is
// there to prevent. A writer may now wait out another's deadline before
// its own begins, which a stalled client already cost every line written
// from one goroutine.
//
// Nothing is logged under wmu: a log that wrote to the client would wait
// for itself.
func (s *Server) writeLine(only net.Conn, msg string, whole bool) {
	s.wmu.Lock()
	s.mu.Lock()
	conn := s.cmdConn
	s.mu.Unlock()
	if conn == nil || (only != nil && conn != only) {
		s.wmu.Unlock()
		if only != nil {
			s.log.Debug("a line was not written: the client it was for has gone")
		}
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(s.cmdWait))
	n, err := io.WriteString(conn, msg+"\r")
	torn := whole && err != nil && n > 0
	if torn {
		conn.Close()
	}
	s.wmu.Unlock()
	switch {
	case torn:
		s.log.Warn("a datagram line reached the command client in part; its connection was "+
			"closed so that the next line is not read as the rest of this one",
			"written", n, "of", len(msg)+1, "err", err)
	case err != nil:
		s.log.Debug("command write failed", "err", err)
	}
}

// writeData delivers received session data to the data client.
//
// The link layer has already decoded, checked and acknowledged it, so the
// sender believes it delivered; what cannot be delivered here is lost, and
// the one honest thing left is to stop the session going on as if it were
// not. A write that fails used to be logged at Info and the next event
// written after it, so a client that froze long enough was handed a stream
// with a hole in it and no error, and a station with no data client at all
// acknowledged every frame of a call into nothing. Now the data connection
// is closed, so the client sees the stream end rather than a splice, and the
// session is disconnected, so the far end stops being told its data arrived.
// What was acknowledged before that, up to the link layer's event queue, is
// lost either way; this bounds the loss, it cannot undo it.
func (s *Server) writeData(b []byte) {
	s.mu.Lock()
	conn := s.dataConn
	s.mu.Unlock()
	if conn == nil {
		s.cutStream(len(b), "no client is attached to the data port")
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(s.dataWait))
	n, err := conn.Write(b)
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.dataConn == conn {
		s.dataConn = nil
	}
	s.mu.Unlock()
	conn.Close()
	s.cutStream(len(b)-n, "the write to the data client failed: "+err.Error())
}

// cutStream ends a session whose received data could not be delivered. The
// disconnect is queued, never waited for: this runs on pumpEvents, and the
// run loop that would serve the request may itself be waiting for pumpEvents
// to take the next event.
func (s *Server) cutStream(lost int, why string) {
	s.log.Warn("received data could not be delivered to the client and is lost; "+
		"ending the session", "bytes", lost, "reason", why)
	if s.sess.State() == arq.StateConnected {
		s.queueDisconnect()
	}
}
