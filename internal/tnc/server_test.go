package tnc

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/probe"
)

// fakeSession records what the host interface asks of the link layer. The point
// of taking an interface here is exactly this: the dialect can be exercised
// without a radio, an audio device or a waveform.
type fakeSession struct {
	mu          sync.Mutex
	listenCalls []bool
	connects    []string
	// paths records the digipeater route each connect asked for, so a test
	// can prove a VIA clause reached the link layer rather than being parsed
	// and dropped.
	paths       [][]string
	disconnects int
	aborts      int
	// outbound is what Outbound answers: octets the link layer holds
	// unacknowledged. 0 unless a test sets it.
	outbound int
	// withdrawn counts the calls and probes this link layer saw withdrawn
	// through their context while it held them.
	withdrawn int
	// holdCall, if set, simulates a CONNECT in flight: ConnectContext blocks
	// until its context is withdrawn, so a test can prove a call the client
	// walked away from, or ABORTed, is stopped.
	holdCall bool
	// discHold, if set, parks Disconnect until it is closed: a link layer
	// busy with something else.
	discHold chan struct{}
	// discErr is what Disconnect returns, as a link layer that is stopping
	// answers with its own cancellation.
	discErr   error
	callsigns []string
	sent      [][]byte
	// sentIn is the session each send was offered for, refused ones too.
	sentIn []uint64
	cqs    []string
	state  arq.State
	events chan arq.Event
	cqHold chan struct{}
	// cqErr is what SendCQ returns: a general call the link layer took and
	// could not transmit.
	cqErr error
	heard []arq.HeardStation

	probes       []string
	answerProbes []bool
	probeBudgets []time.Duration
	probeErr     error
	probeHold    chan struct{}

	// sendHold parks Send, sendDelay slows it, and sendErr fails it, as the
	// link layer does with no session up. sendCalls counts the calls begun
	// and sentBytes the octets accepted.
	sendHold  chan struct{}
	sendDelay time.Duration
	sendErr   error
	sendCalls int
	sentBytes int

	// datagrams is the lane received datagrams arrive on. datagramRefuse is
	// what AdmitDatagram refuses with, datagramErr what an admitted send
	// comes back with, and datagramHold parks it. datagramSent is each
	// admitted datagram, kind octet first.
	datagrams      chan arq.Datagram
	datagramSwitch []bool
	datagramAsked  int
	datagramRefuse error
	datagramErr    error
	datagramHold   chan struct{}
	datagramSent   [][]byte

	// datagramOnHold parks SetDatagrams(true), and only that, before it is
	// recorded: the moment between a DATAGRAM ON being decided and the
	// link layer hearing of it. datagramOnBegun counts those calls begun.
	datagramOnHold  chan struct{}
	datagramOnBegun int

	// listenHold parks SetListen, which a command's reader calls itself, so
	// a test can hold a client's reader between two of its lines.
	// listenWaits counts the calls begun.
	listenHold  chan struct{}
	listenWaits int
}

func newFakeSession() *fakeSession {
	return &fakeSession{events: make(chan arq.Event, 16), datagrams: make(chan arq.Datagram, 16)}
}

func (f *fakeSession) SetCallsigns(mycall string, aliases ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callsigns = append([]string{mycall}, aliases...)
	return nil
}
func (f *fakeSession) callsign() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.callsigns) == 0 {
		return ""
	}
	return f.callsigns[0]
}

func (f *fakeSession) Abort() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aborts++
	return nil
}
func (f *fakeSession) SetListen(on bool) {
	f.mu.Lock()
	f.listenWaits++
	hold := f.listenHold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listenCalls = append(f.listenCalls, on)
}

// listenWaiting is how many SetListen calls have begun, held or not.
func (f *fakeSession) listenWaiting() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listenWaits
}
func (f *fakeSession) ConnectContext(ctx context.Context, dst string, via ...string) error {
	f.mu.Lock()
	f.connects = append(f.connects, dst)
	f.paths = append(f.paths, append([]string(nil), via...))
	hold := f.holdCall
	f.mu.Unlock()
	if hold {
		<-ctx.Done()
		f.mu.Lock()
		f.withdrawn++
		f.mu.Unlock()
		return ctx.Err()
	}
	return nil
}

func (f *fakeSession) Disconnect() error {
	f.mu.Lock()
	f.disconnects++
	hold, err := f.discHold, f.discErr
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return err
}
func (f *fakeSession) SendIn(no uint64, b []byte) error {
	f.mu.Lock()
	f.sentIn = append(f.sentIn, no)
	f.sendCalls++
	hold, delay, err := f.sendHold, f.sendDelay, f.sendErr
	f.mu.Unlock()
	// A link layer busy carrying the chunk: a test can park it, or make
	// each one take a while, as airtime does.
	if hold != nil {
		<-hold
	}
	time.Sleep(delay)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil {
		return err
	}
	f.sent = append(f.sent, append([]byte(nil), b...))
	f.sentBytes += len(b)
	return nil
}

// SendCQ stands in for the real session's transmit path, including the
// PENDING/CANCELPENDING bracketing the dialect requires around it. holdCQ
// keeps a call "on the air" so a test can see what the server does with a
// second one while the first is still going.
func (f *fakeSession) SendCQ(bandwidth string) error {
	f.mu.Lock()
	f.cqs = append(f.cqs, bandwidth)
	hold := f.cqHold
	f.mu.Unlock()
	f.events <- arq.Event{Kind: arq.EventPending}
	if hold != nil {
		<-hold
	}
	f.events <- arq.Event{Kind: arq.EventCancelPending}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cqErr
}

// holdCQ parks every SendCQ between its PENDING and its CANCELPENDING until
// it is turned off again.
func (f *fakeSession) holdCQ(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if on {
		if f.cqHold == nil {
			f.cqHold = make(chan struct{})
		}
		return
	}
	if f.cqHold != nil {
		close(f.cqHold)
		f.cqHold = nil
	}
}

// ProbeContext stands in for the link layer's probe exchange. probeErr makes
// it fail the way an unanswered probe does, and probeHold parks it so a test
// can see what the server does while one is still running, until it is
// released or its context withdrawn.
func (f *fakeSession) ProbeContext(ctx context.Context, call string) (arq.ProbeOutcome, error) {
	f.mu.Lock()
	f.probes = append(f.probes, call)
	hold, err := f.probeHold, f.probeErr
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			f.mu.Lock()
			f.withdrawn++
			f.mu.Unlock()
			return arq.ProbeOutcome{Attempts: 1}, ctx.Err()
		}
	}
	return arq.ProbeOutcome{Attempts: 1}, err
}

func (f *fakeSession) SetAnswerProbes(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answerProbes = append(f.answerProbes, on)
}

// SetProbeBudget refuses what the real limiter refuses, so a test of the
// command's validation is a test of the same boundary.
func (f *fakeSession) SetProbeBudget(d time.Duration) error {
	if d < probe.MinBudget || d > probe.MaxBudget {
		return fmt.Errorf("probe: %s is outside the configurable range", d)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probeBudgets = append(f.probeBudgets, d)
	return nil
}

// probeSnapshot returns every station the host interface asked the link layer
// to probe, every answering-state change it made, and every budget it set.
func (f *fakeSession) probeSnapshot() ([]string, []bool, []time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.probes...),
		append([]bool(nil), f.answerProbes...),
		append([]time.Duration(nil), f.probeBudgets...)
}

// emit pushes an event as the link layer would.
func (f *fakeSession) emit(ev arq.Event) { f.events <- ev }

// The datagram half of the link layer, as the host interface drives it:
// what it switched, what it asked to send, and what each send comes to.
func (f *fakeSession) SetDatagrams(on bool) {
	f.mu.Lock()
	hold := f.datagramOnHold
	if on {
		f.datagramOnBegun++
	}
	f.mu.Unlock()
	if on && hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.datagramSwitch = append(f.datagramSwitch, on)
}
func (f *fakeSession) Datagrams() <-chan arq.Datagram { return f.datagrams }
func (f *fakeSession) AdmitDatagram(kind uint8, content []byte) (func() error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.datagramAsked++
	if f.datagramRefuse != nil {
		return nil, f.datagramRefuse
	}
	f.datagramSent = append(f.datagramSent, append([]byte{kind}, content...))
	hold, err := f.datagramHold, f.datagramErr
	return func() error {
		if hold != nil {
			<-hold
		}
		return err
	}, nil
}
func (f *fakeSession) Outbound() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outbound
}
func (f *fakeSession) Heard() []arq.HeardStation {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]arq.HeardStation(nil), f.heard...)
}

// setHeard primes what the fake link layer claims to have heard.
func (f *fakeSession) setHeard(stations []arq.HeardStation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heard = stations
}
func (f *fakeSession) State() arq.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}
func (f *fakeSession) Events() <-chan arq.Event { return f.events }

func (f *fakeSession) setState(st arq.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = st
}
func (f *fakeSession) withdrawnCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.withdrawn
}

// callWithdrawn reports that the server has withdrawn its latest CONNECT or
// PROBE, whether or not that ever reached the link layer.
func callWithdrawn(srv *Server) bool {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return srv.call != nil && srv.call.ctx.Err() != nil
}

func (f *fakeSession) snapshot() ([]bool, []string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.listenCalls...), append([]string(nil), f.connects...), f.disconnects
}

// cqSnapshot returns the bandwidth token of every CQ the host interface asked
// the link layer to transmit.
func (f *fakeSession) cqSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cqs...)
}

// start brings up a server on ephemeral ports and returns its command port.
func start(t *testing.T, sess Session, monitor bool) int {
	return startWithBandwidth(t, sess, monitor, "")
}

// startWithMyCall starts a server whose operator configured an identity, so
// tests can prove a client's MYCALL does not outlive the client.
func startWithMyCall(t *testing.T, sess Session, mycall string) int {
	t.Helper()
	return startWithPathAndCall(t, sess, false, "", freshFakePath(), mycall)
}

func startWithBandwidth(t *testing.T, sess Session, monitor bool, bandwidth string) int {
	// Every stock test server carries a fresh, healthy path source, so the
	// acceptance sweep in docs_test.go can prove SN, BITRATE and PATH are
	// recognised. Tests about staleness and absence build their own source
	// with startWithPath.
	return startWithPath(t, sess, monitor, bandwidth, freshFakePath())
}

func startWithPath(t *testing.T, sess Session, monitor bool, bandwidth string, ps PathSource) int {
	return startWithPathAndCall(t, sess, monitor, bandwidth, ps, "")
}

func startWithPathAndCall(t *testing.T, sess Session, monitor bool, bandwidth string, ps PathSource, mycall string) int {
	t.Helper()
	return startServer(t, sess, func(cfg *Config) {
		cfg.Monitor = monitor
		cfg.Bandwidth = bandwidth
		cfg.MyCall = mycall
	}, func(srv *Server) {
		if ps != nil {
			srv.SetPathSource(ps)
		}
	})
}

// startServer starts a server on a held port pair, with its configuration and
// then the server itself adjusted by the two callbacks (either may be nil),
// and returns the command port.
func startServer(t *testing.T, sess Session, configure func(*Config), adjust func(*Server)) int {
	t.Helper()
	cmdLn, dataLn := holdPortPair(t)
	port := cmdLn.Addr().(*net.TCPAddr).Port

	cfg := DefaultConfig()
	cfg.CommandPort, cfg.DataPort = port, port+1
	if configure != nil {
		configure(&cfg)
	}
	srv := New(cfg, sess, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if adjust != nil {
		adjust(srv)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// serve's error is reported, not discarded: swallowing it turned a
	// one-word diagnosis into a timeout that named the wrong thing.
	go func() {
		if err := srv.serve(ctx, cmdLn, dataLn); err != nil && ctx.Err() == nil {
			t.Errorf("tnc server stopped: %v", err)
		}
	}()

	return port
}

// holdPortPair binds a free command port and the data port after it on
// loopback, and returns both still bound.
func holdPortPair(t *testing.T) (cmdLn, dataLn net.Listener) {
	t.Helper()
	// Find a free port PAIR and keep both bound: the server is handed the
	// listeners themselves, so there is never a moment when the ports are
	// free for anyone else.
	//
	// This used to bind only the command port and assume the data port at
	// port+1 was free too, which under `go test ./...` it often is not: the
	// kernel hands out ephemeral ports consecutively, so two packages'
	// servers starting together get N and N+1, and one server's data port is
	// the other's command port. Diagnosed 2026-09-04 after raising the dial
	// budget failed to help: a listener that is going to bind binds, and
	// fifteen seconds of "connection refused" is not slowness.
	//
	// The next version bound both ports and RELEASED them, then let the
	// server's Run (since removed) bind them again, and the window between
	// was still there: on 2026-10-07 a loaded full gate failed with
	// "data port: bind: address already in use".
	// Six copies of this package's tests run at once failed all six, 25 binds
	// lost, and in 14 of them the lost port was the COMMAND port — taken by
	// another copy's server, which this test then dialled and talked to,
	// failing on its "EOF" or "connection reset" in milliseconds rather than
	// on a timeout.
	for attempt := 0; ; attempt++ {
		c, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		d, derr := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", c.Addr().(*net.TCPAddr).Port+1))
		if derr == nil {
			return c, d
		}
		c.Close()
		if attempt == 20 {
			t.Fatalf("no free port pair after %d attempts: %v", attempt, derr)
		}
	}
}

// A test server's ports are held from the moment they are chosen: when start
// returns, neither can be bound by anyone else. Before, they were chosen,
// released and bound again by the server's own goroutine, and six copies of
// this package run at once lost 25 binds to each other in that window. This
// test sees the window only when it wins the race against that goroutine —
// 3 runs in 20 against the old helper — so it is a guard against bringing
// the release back, not the measurement; the six copies are.
func TestATestServersPortsAreHeldWhenStartReturns(t *testing.T) {
	port := start(t, newFakeSession(), false)
	for _, p := range []int{port, port + 1} {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			ln.Close()
			t.Errorf("port %d was free to bind when start returned; another process could have taken it", p)
		}
	}
}

// dialCmd connects to a server startWithPathAndCall started. Its listeners
// are bound before that returns, so there is nothing to wait for and a
// refused connection is a fault, reported at once. This used to retry for up
// to fifteen seconds, which only ever stretched the port collision above into
// a timeout that blamed a slow machine.
func dialCmd(t *testing.T, port int) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("server is not listening: %v", err)
	}
	return c, bufio.NewReader(c)
}

func send(t *testing.T, c net.Conn, cmd string) {
	t.Helper()
	if _, err := io.WriteString(c, cmd+"\r"); err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, r *bufio.Reader, want string) {
	t.Helper()
	line, err := r.ReadString('\r')
	if err != nil {
		t.Fatalf("reading reply (wanted %q): %v", want, err)
	}
	if got := line[:len(line)-1]; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
}

// Commands are carriage-return terminated, never CRLF: clients split on \r and
// a stray newline becomes the first byte of the next token.
func TestBasicCommandsUseCarriageReturns(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "MYCALL N0CALL")
	expect(t, r, "OK")
	send(t, c, "LISTEN ON")
	expect(t, r, "OK")
	send(t, c, "VERSION")
	line, _ := r.ReadString('\r')
	if len(line) < 8 || line[:8] != "VERSION " {
		t.Fatalf("VERSION reply must start with %q, got %q", "VERSION ", line)
	}
	send(t, c, "NONSENSE")
	expect(t, r, "WRONG")
}

// The bug this fixes: a client that dies mid-session used to leave the radio
// link established, so the far end waited on a station with nobody behind it.
func TestHostLossTearsDownTheSession(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)

	send(t, c, "LISTEN ON")
	expect(t, r, "OK")
	sess.setState(arq.StateConnected)

	c.Close() // the client vanishes

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		listens, _, disconnects := sess.snapshot()
		if disconnects > 0 && len(listens) > 0 && !listens[len(listens)-1] {
			return // torn down, and listening switched off
		}
		time.Sleep(10 * time.Millisecond)
	}
	listens, _, disconnects := sess.snapshot()
	t.Fatalf("after host loss: disconnects=%d listenCalls=%v; want a disconnect and listen off",
		disconnects, listens)
}

// A crashed client must never be able to lock the modem out permanently, which
// is the stale-connection failure this dialect is prone to.
func TestNewClientDisplacesTheOldOne(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)

	first, r1 := dialCmd(t, port)
	defer first.Close()
	// Wait until the first client is actually registered before dialling the
	// second: connections are accepted concurrently, so dial order alone does
	// not determine registration order.
	send(t, first, "VERSION")
	if _, err := r1.ReadString('\r'); err != nil {
		t.Fatal(err)
	}

	second, r2 := dialCmd(t, port)
	defer second.Close()

	// The new client must be served.
	send(t, second, "MYCALL N0CALL")
	expect(t, r2, "OK")

	// And the old connection must have been closed from our side. Closed,
	// not merely quiet: this used to pass on any read error, its own two
	// second deadline included, so it passed with the old connection left
	// open, and an open one is still read. Its commands, CONNECT and CQFRAME
	// among them, are run with no check that it is the current client, and
	// their replies go to the client that replaced it.
	closedByTheServer(t, first, "the displaced command connection")
}

// A displaced client's departure must not clean up state that now belongs to the
// client which replaced it.
func TestDisplacedClientDoesNotDisturbTheNewSession(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)

	first, r1 := dialCmd(t, port)
	send(t, first, "VERSION")
	if _, err := r1.ReadString('\r'); err != nil {
		t.Fatal(err)
	}

	second, r2 := dialCmd(t, port)
	defer second.Close()
	send(t, second, "LISTEN ON")
	expect(t, r2, "OK")
	sess.setState(arq.StateConnected)

	first.Close() // the displaced connection finally notices
	time.Sleep(300 * time.Millisecond)

	if _, _, disconnects := sess.snapshot(); disconnects != 0 {
		t.Fatalf("a displaced client's cleanup tore down the active session (%d disconnects)", disconnects)
	}
}

// Monitor mode is an interlock at every layer, including this one: a client must
// be told plainly rather than watching a session fail to establish.
func TestMonitorModeRefusesTransmittingCommands(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, true)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "LISTEN ON")
	expect(t, r, "WRONG")
	send(t, c, "CONNECT N0CALL W1AW")
	expect(t, r, "WRONG")

	// Switching listening off is always allowed.
	send(t, c, "LISTEN OFF")
	expect(t, r, "OK")

	if _, connects, _ := sess.snapshot(); len(connects) != 0 {
		t.Fatalf("monitor mode attempted %d connections", len(connects))
	}
}

func TestDataPortForwardsToTheSession(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, _ := dialCmd(t, port)
	defer c.Close()

	data, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port+1))
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	if _, err := data.Write([]byte("hello over the air")); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sess.mu.Lock()
		n := len(sess.sent)
		sess.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("data written to the data port never reached the session")
}

var _ Session = (*arq.Session)(nil)

// Clients register a node callsign plus one per application and route an
// inbound session by which one was called; accepting only the first would make
// a node answer on its own call and silently drop every application.
func TestMycallRegistersEveryCallsign(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "MYCALL W1AW W1AW-RMS W1AW-CHAT")
	expect(t, r, "OK")

	sess.mu.Lock()
	got := append([]string(nil), sess.callsigns...)
	sess.mu.Unlock()
	if len(got) != 3 || got[0] != "W1AW" || got[2] != "W1AW-CHAT" {
		t.Fatalf("callsigns = %v; want all three registered", got)
	}
}

// ABORT is a dirty disconnect and must not be a graceful one.
func TestAbortIsDistinctFromDisconnect(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "ABORT")
	expect(t, r, "OK")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sess.mu.Lock()
		aborts, disconnects := sess.aborts, sess.disconnects
		sess.mu.Unlock()
		if aborts == 1 && disconnects == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("ABORT should have aborted, not disconnected")
}

// Chat clients issue CHAT ON and no separate LISTEN, so treating CHAT as a
// no-op leaves them permanently unable to receive a call — which the operator
// experiences as a deaf modem rather than as a missing feature.
func TestChatOnImpliesListenOn(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "CHAT ON")
	expect(t, r, "OK")
	listens, _, _ := sess.snapshot()
	if len(listens) == 0 || !listens[len(listens)-1] {
		t.Fatalf("CHAT ON did not enable listening; SetListen calls = %v", listens)
	}

	send(t, c, "CHAT OFF")
	expect(t, r, "OK")
	listens, _, _ = sess.snapshot()
	if listens[len(listens)-1] {
		t.Fatal("CHAT OFF should have disabled listening")
	}
}

// The monitor interlock has to hold here too: answering a chat call means
// transmitting.
func TestChatOnRefusedInMonitorMode(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, true)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "CHAT ON")
	expect(t, r, "WRONG")
	if listens, _, _ := sess.snapshot(); len(listens) != 0 {
		t.Fatalf("monitor mode enabled listening anyway: %v", listens)
	}
	send(t, c, "CHAT OFF")
	expect(t, r, "OK")
}

// A digipeated path is a real request, not a decoration. VARA FM answers
// A VIA clause must never be flattened into a direct call.
//
// This test began life asserting that VIA was *refused*, which was the right
// behaviour while nothing could honour a route. Routes are now carried, so the
// refusal is gone — but the property underneath it is unchanged and is what
// this still guards: if the VIA clause were dropped and the call placed
// directly, then whenever the target happened to be audible the call would
// succeed and the operator would get a contact they did not ask for, by a path
// they did not choose. Accepted-and-carried and refused are both honest
// answers; flattened is not.
func TestConnectViaIsCarriedRatherThanFlattened(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")
	send(t, c, "CONNECT SM0ABC SM0XYZ VIA SM0DIGI")
	expect(t, r, "OK")

	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, connects, _ := sess.snapshot(); len(connects) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the routed CONNECT never reached the link layer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	sess.mu.Lock()
	paths := append([][]string(nil), sess.paths...)
	sess.mu.Unlock()
	if len(paths) != 1 || len(paths[0]) != 1 || paths[0][0] != "SM0DIGI" {
		t.Fatalf("the route reached the link layer as %v; a dropped VIA is a call "+
			"by a path the operator did not choose", paths)
	}

	// The plain form still works, or the guard has eaten a legitimate call.
	// The OK on the socket does not mean the link layer has been called yet —
	// that happens on the server's own goroutine — so wait for it rather than
	// racing it. This lost on a slow CI runner while passing locally for
	// weeks, which is exactly the failure mode of checking immediately.
	send(t, c, "CONNECT SM0ABC SM0XYZ")
	expect(t, r, "OK")
	// Same reasoning as dialCmd's budget above: this one already lost once on
	// a slow CI runner, which is the comment directly overhead.
	deadline = time.Now().Add(15 * time.Second)
	for {
		_, connects, _ := sess.snapshot()
		if len(connects) == 2 && connects[1] == "SM0XYZ" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a direct CONNECT did not reach the link layer: %v", connects)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// VARA FM names bandwidths NARROW and WIDE where VARA HF uses a number of
// hertz. BPQ32 reads that token, and an FM station reporting "2300" risks
// being filed upstream as something it is not (what it is filed as is
// unverified: docs/TNC.md, "What a gateway reports upstream").
func TestBandwidthIsReportedInFMVocabulary(t *testing.T) {
	if got := fmBandwidth(2300); got != bwNarrow {
		t.Errorf("2300 Hz mapped to %q, want %q", got, bwNarrow)
	}
	if got := fmBandwidth(500); got != bwNarrow {
		t.Errorf("500 Hz mapped to %q, want %q", got, bwNarrow)
	}
	// Anything past the widest bandwidth VARA HF names is asking for the
	// data-port profile.
	if got := fmBandwidth(6000); got != bwWide {
		t.Errorf("6000 Hz mapped to %q, want %q", got, bwWide)
	}

	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")
	sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ", Inbound: false, CalledAs: "SM0ABC"}
	expect(t, r, "CONNECTED SM0ABC SM0XYZ "+bwNarrow)
}

// The token in CONNECTED has to describe the transmission, not the request.
//
// It used to be whatever the last BWnnnn command asked for, and the code said
// so honestly: "the current waveform offers no choice of bandwidth, so this
// only affects how we are classified". Now that a wide carrier profile exists,
// a client sending BW2750 at a station transmitting 2.3 kHz would have
// advertised WIDE to BPQ32 and the Winlink CMS, filing the node upstream as
// something it is not. A client cannot widen a radio by asking.
func TestAdvertisedBandwidthFollowsTheStationNotTheClient(t *testing.T) {
	for _, tc := range []struct {
		configured string
		want       string
		// agree is a BWnnnn the configured profile can honour; refuse is one
		// it cannot.
		agree, refuse string
	}{
		{configured: "", want: bwNarrow, agree: "BW2300", refuse: "BW6000"},
		{configured: bwNarrow, want: bwNarrow, agree: "BW2750", refuse: "BW6000"},
		{configured: bwWide, want: bwWide, agree: "BW6000", refuse: "BW2300"},
		// An unrecognised token is not a third profile; it means narrow,
		// because narrow is the only answer that is safe to be wrong about.
		{configured: "3 kHz please", want: bwNarrow, agree: "BW500", refuse: "BW9000"},
	} {
		sess := newFakeSession()
		port := startWithBandwidth(t, sess, false, tc.configured)
		c, r := dialCmd(t, port)

		send(t, c, "MYCALL SM0ABC")
		expect(t, r, "OK")

		// A request the station can honour is accepted...
		send(t, c, tc.agree)
		expect(t, r, "OK")
		// ...and one it cannot is refused rather than answered OK and ignored.
		send(t, c, tc.refuse)
		expect(t, r, "WRONG")

		// Either way the advertised token is the station's own.
		sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ", Inbound: false, CalledAs: "SM0ABC"}
		expect(t, r, "CONNECTED SM0ABC SM0XYZ "+tc.want)
		c.Close()
	}
}

// A VIA clause has to reach the link layer, not be parsed and dropped.
//
// The refusal it replaces was correct but invisible: the argument-count check
// ran before the VIA branch, so `CONNECT a b VIA c` was rejected as a bad
// count and the log line explaining that digipeating was unimplemented could
// never fire. The branch was unreachable code guarding a real constraint.
func TestConnectCarriesADigipeaterPath(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	send(t, c, "CONNECT SM0ABC SM1XYZ VIA SM2DIGI")
	expect(t, r, "OK")

	deadline := time.Now().Add(15 * time.Second)
	for {
		_, connects, _ := sess.snapshot()
		if len(connects) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a VIA connect never reached the link layer: %v", connects)
		}
		time.Sleep(10 * time.Millisecond)
	}
	sess.mu.Lock()
	paths := append([][]string(nil), sess.paths...)
	sess.mu.Unlock()
	if len(paths) != 1 || len(paths[0]) != 1 || paths[0][0] != "SM2DIGI" {
		t.Fatalf("the path reached the link layer as %v, want [[SM2DIGI]]", paths)
	}
}

// What must still be refused. Each of these would otherwise become a call the
// operator did not ask for, which is the whole reason the VIA form is parsed
// rather than ignored.
func TestConnectRefusesUnusablePaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"VIA with no path", "CONNECT SM0ABC SM1XYZ VIA"},
		{"more hops than the format carries", "CONNECT SM0ABC SM1XYZ VIA A B C"},
		{"a third argument that is not VIA", "CONNECT SM0ABC SM1XYZ SM2DIGI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newFakeSession()
			port := start(t, sess, false)
			c, r := dialCmd(t, port)
			defer c.Close()
			send(t, c, "MYCALL SM0ABC")
			expect(t, r, "OK")
			send(t, c, tc.cmd)
			expect(t, r, "WRONG")
			// And nothing reached the link layer: a refused command must not
			// half-run.
			time.Sleep(50 * time.Millisecond)
			if _, connects, _ := sess.snapshot(); len(connects) != 0 {
				t.Errorf("a refused command still called out: %v", connects)
			}
		})
	}
}

// A routed session says so, in VARA FM's own form:
// CONNECTED src dst VIA d1 [d2] BW.
//
// A client that cannot see the route cannot tell its operator which path the
// contact actually took, and "we got through" is a different fact from "we got
// through via the hilltop". It also matters for the log: a contact worked
// through a relay is not evidence that the two stations can hear each other.
func TestConnectedNamesTheRoute(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ",
		Inbound: false, CalledAs: "SM0ABC", Via: []string{"SM2DIGI"}}
	expect(t, r, "CONNECTED SM0ABC SM0XYZ VIA SM2DIGI "+bwNarrow)

	// Two hops, and the bandwidth token stays last where the dialect puts it:
	// a client splitting on whitespace reads it by position.
	sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ",
		Inbound: false, CalledAs: "SM0ABC", Via: []string{"SM2DIGI", "SM3RLY"}}
	expect(t, r, "CONNECTED SM0ABC SM0XYZ VIA SM2DIGI SM3RLY "+bwNarrow)

	// Inbound, where the callsigns are in call order: caller first.
	sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ",
		Inbound: true, CalledAs: "SM0ABC", Via: []string{"SM2DIGI"}}
	expect(t, r, "CONNECTED SM0XYZ SM0ABC VIA SM2DIGI "+bwNarrow)

	// And a direct session is unchanged: no VIA, nothing extra to parse.
	sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ", Inbound: false, CalledAs: "SM0ABC"}
	expect(t, r, "CONNECTED SM0ABC SM0XYZ "+bwNarrow)
}

// A CONNECT missing its target must be refused, not fatal. The argument-count
// check runs before args[2:] is sliced; without it, "CONNECT" or
// "CONNECT <call>" panicked ("slice bounds out of range") in the command
// goroutine, which has no recover — a malformed line from a host, or a person
// on telnet, would take the whole station down.
func TestConnectWithTooFewArgumentsIsRefusedNotFatal(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	send(t, c, "CONNECT")
	expect(t, r, "WRONG")
	send(t, c, "CONNECT SM1XYZ")
	expect(t, r, "WRONG")

	// Still alive and serving: a well-formed CONNECT after the malformed ones
	// is answered, which it could not be if the process had crashed.
	send(t, c, "CONNECT SM0ABC SM1XYZ")
	expect(t, r, "OK")
	// OK is written before the call is handed to the link layer on its own
	// goroutine, so wait for it to arrive rather than sleeping for a guess.
	// The malformed CONNECTs were answered before this one was sent, so
	// anything they had started would already be counted.
	var connects []string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, connects, _ = sess.snapshot(); len(connects) > 0 {
			break
		}
	}
	if len(connects) != 1 {
		t.Errorf("expected exactly the one valid connect to reach the link layer, got %v", connects)
	}
}

// A client that dies while a CONNECT is still in flight — StateConnecting, no
// session established yet — must have the call abandoned, or it keeps keying
// the radio for its whole retry budget on behalf of a client that has gone.
func TestHostLossAbandonsACallInFlight(t *testing.T) {
	sess := newFakeSession()
	sess.holdCalls()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)

	send(t, c, "CONNECT N0CALL W1AW")
	expect(t, r, "OK")
	waitFor(t, func() bool { return sess.connectCount() == 1 }, "the call to reach the link layer")
	sess.setState(arq.StateConnecting) // a call is in flight, not yet connected

	c.Close() // the client vanishes mid-call

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess.withdrawnCount() > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("after host loss during StateConnecting, the call in flight was never withdrawn")
}

// Outbound CONNECTED must name this station, never leave the field blank. A
// client may CONNECT without sending MYCALL first (the form does not require
// it), and the caller field used to come from a server-side copy of MYCALL
// that was then empty — producing "CONNECTED  <target>", the whitespace-split
// hazard the dialect otherwise guards against, on a licence-obligated field.
// The configured callsign fills it.
func TestOutboundConnectedNamesTheStationWithoutMycall(t *testing.T) {
	sess := newFakeSession()
	port := startWithPathAndCall(t, sess, false, "", freshFakePath(), "SM0ABC")
	c, r := dialCmd(t, port)
	defer c.Close()

	// A synchronous round-trip first, so the command connection is registered
	// before the event is emitted — otherwise the notification races
	// registration and is dropped. VERSION is used rather than MYCALL so the
	// "no MYCALL sent" condition under test is preserved.
	send(t, c, "VERSION")
	if _, err := r.ReadString('\r'); err != nil {
		t.Fatal(err)
	}

	// No MYCALL sent. A worst-case event with an empty CalledAs, as a call
	// that never learned a session callsign would produce.
	sess.events <- arq.Event{Kind: arq.EventConnected, Peer: "SM0XYZ", Inbound: false}
	// A BUFFER poll may land first; the CONNECTED line is what this asserts on.
	var got string
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "CONNECTED") {
			got = line
			break
		}
	}
	want := "CONNECTED SM0ABC SM0XYZ " + bwNarrow + "\r"
	if got != want {
		t.Errorf("outbound CONNECTED = %q, want %q (the caller field must not be blank)", got, want)
	}
}
