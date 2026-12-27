package tnc

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// CQFRAME is the discovery half of the chat applications, and it used to be on
// the accepted-and-ignored list — so a chat client could talk to this modem all
// day and never find a single station.
func TestCQFrameReachesTheLinkLayer(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")
	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "OK")

	waitForCQs(t, sess, 1)
}

// The token on the air is the station's own profile, whatever the client asked
// for. An HF-minded client sends a number of hertz and an FM-minded one sends
// the word; both are accepted, and neither can widen a radio by asking.
func TestCQBandwidthIsAcceptedInEitherDialectAndSentAsTheStationsOwn(t *testing.T) {
	for _, tc := range []struct {
		configured string
		asked      string
		want       string
	}{
		{configured: "", asked: "2300", want: bwNarrow},
		{configured: bwNarrow, asked: "WIDE", want: bwNarrow},
		{configured: bwNarrow, asked: "500", want: bwNarrow},
		{configured: bwWide, asked: "2300", want: bwWide},
		{configured: bwWide, asked: "narrow", want: bwWide},
		{configured: bwWide, asked: "6000", want: bwWide},
	} {
		sess := newFakeSession()
		port := startWithBandwidth(t, sess, false, tc.configured)
		c, r := dialCmd(t, port)

		send(t, c, "MYCALL SM0ABC")
		expect(t, r, "OK")
		send(t, c, "CQFRAME SM0ABC "+tc.asked)
		expect(t, r, "OK")

		got := waitForCQs(t, sess, 1)
		if got[0] != tc.want {
			t.Errorf("station configured %q, client asked %q: transmitted %q, want %q",
				tc.configured, tc.asked, got[0], tc.want)
		}
		c.Close()
	}
}

// A malformed command answers WRONG and transmits nothing, rather than putting
// a call on the air the operator did not ask for.
func TestMalformedCQFrameIsRefused(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	for _, cmd := range []string{
		"CQFRAME",               // no arguments at all
		"CQFRAME SM0ABC 3k5",    // a bandwidth in no dialect
		"CQFRAME SM0ABC MEDIUM", // a word neither vocabulary has
		"CQFRAME SM0ABC 0",      // a number, but not a bandwidth
		"CQFRAME SM0ABC -2300",  // nor is a negative one
	} {
		send(t, c, cmd)
		expect(t, r, "WRONG")
	}
	if got := sess.cqSnapshot(); len(got) != 0 {
		t.Fatalf("a malformed CQFRAME still transmitted %v", got)
	}
}

// The monitor interlock holds here too: a CQ is a transmission by this station,
// and the client is told plainly rather than watching nothing happen.
func TestCQFrameRefusedInMonitorMode(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, true)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "WRONG")

	// Nothing may reach the link layer — a refusal that still queued the call
	// would be a refusal in name only.
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := sess.cqSnapshot(); len(got) != 0 {
			t.Fatalf("monitor mode transmitted a CQ anyway: %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Hearing somebody else's call is the half that makes discovery work: the
// client is told who called and what they are running.
func TestHeardCQIsReportedToTheClient(t *testing.T) {
	for _, tc := range []struct {
		heard string
		want  string
	}{
		{heard: "NARROW", want: bwNarrow},
		{heard: "WIDE", want: bwWide},
		// A station speaking the HF vocabulary is still a station worth
		// hearing, so its number is mapped rather than refused...
		{heard: "2300", want: bwNarrow},
		// ...and a token from no vocabulary at all means narrow, the same
		// rule the configured profile follows, because narrow is the only
		// answer that is safe to be wrong about.
		{heard: "", want: bwNarrow},
		{heard: "3 kHz", want: bwNarrow},
	} {
		sess := newFakeSession()
		port := start(t, sess, false)
		c, r := dialCmd(t, port)

		send(t, c, "MYCALL SM0ABC")
		expect(t, r, "OK")
		sess.events <- arq.Event{Kind: arq.EventCQ, Peer: "W1AW", Bandwidth: tc.heard}
		expect(t, r, "CQFRAME W1AW "+tc.want)
		c.Close()
	}
}

// waitForCQs waits until the link layer has been asked to transmit n calls,
// rather than sleeping for a guess: the command socket answers OK before the
// server's own goroutine reaches the session, so checking immediately races it.
func waitForCQs(t *testing.T, sess *fakeSession, n int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := sess.cqSnapshot()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("CQFRAME never reached the link layer; got %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The dialect specifies CANCELPENDING bare, and a client that matches the
// documented string exactly would never release its scan pause if we appended
// a callsign to it. Nothing in the rest of the dialect is forgiving about
// this either — clients match these lines literally.
func TestCancelPendingIsBare(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")
	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "OK")
	expect(t, r, "PENDING")
	expect(t, r, "CANCELPENDING")
}

// Three fields or nothing. The wire layer permits an empty callsign, so a CQ
// with no source is reachable from the air by anyone; reported verbatim it
// renders as "CQFRAME  NARROW" and a client splitting on whitespace reads the
// bandwidth token as the calling station.
func TestHeardCQWithNoCallsignIsNotReported(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	sess.emit(arq.Event{Kind: arq.EventCQ, Peer: "", Bandwidth: "NARROW"})
	// Then a good one, so the test proves the bad one was dropped rather than
	// that nothing was ever delivered.
	sess.emit(arq.Event{Kind: arq.EventCQ, Peer: "W1AW", Bandwidth: "NARROW"})
	expect(t, r, "CQFRAME W1AW NARROW")
}

// A host must not be able to queue transmissions the operator cannot stop.
// Measured before the guard: 500 CQFRAME lines produced 500 outstanding sends
// and 500 goroutines, every one of them a key-up.
func TestOnlyOneCQAtATime(t *testing.T) {
	sess := newFakeSession()
	sess.holdCQ(true)
	// No interval between calls here: this test is about the call in flight,
	// and the interval has tests of its own below.
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) { s.cqInterval = 0; srv = s })
	c, r := dialCmd(t, port)
	send(t, c, "MYCALL SM0ABC")
	expect(t, r, "OK")

	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "OK")
	expect(t, r, "PENDING")
	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "WRONG")

	sess.holdCQ(false)
	expect(t, r, "CANCELPENDING")
	// And the guard releases: a later call is accepted again. The line above
	// is written before the call's goroutine lets go, so wait for that and
	// then ask once: one answer, and it is OK.
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return !srv.cqInFlight
	}, "the first general call to let go of the guard")
	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "OK")
}

// testClock is a clock a test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// startOnClock starts a server on a clock the test owns, with the shipped
// interval between general calls.
func startOnClock(t *testing.T, sess Session) (int, *Server, *testClock, *logBuffer) {
	t.Helper()
	clock := &testClock{t: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	logs := &logBuffer{}
	var srv *Server
	port := startServer(t, sess, nil, func(s *Server) {
		s.now = clock.now
		s.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		srv = s
	})
	return port, srv, clock, logs
}

// cqEnded waits until n general calls have come back from the link layer.
func cqEnded(t *testing.T, sess *fakeSession, srv *Server, n int) {
	t.Helper()
	waitForCQs(t, sess, n)
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return !srv.cqInFlight && !srv.cqEndedAt.IsZero()
	}, "the general call to come back from the link layer")
}

// One call at a time bounds the queue, not the airtime: a client sending
// CQFRAME each time the last one finished kept the transmitter going for as
// long as the channel let it, an identification in front of every call.
// Measured before the interval, on this fake link layer: 200 CQFRAME lines
// sent one after another were all accepted and all reached the link layer,
// in 9 ms.
func TestGeneralCallsAreHeldToAMinimumInterval(t *testing.T) {
	sess := newFakeSession()
	port, srv, clock, logs := startOnClock(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()
	cmds := &lines{t: t, r: r}

	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
	cqEnded(t, sess, srv, 1)

	// Inside the interval: refused, every time, and nothing transmitted.
	for _, after := range []time.Duration{0, time.Second, cqMinInterval - time.Second - time.Millisecond} {
		clock.advance(after)
		send(t, c, "CQFRAME SM0ABC")
		cmds.expectReply("WRONG")
	}
	if got := sess.cqSnapshot(); len(got) != 1 {
		t.Fatalf("%d general calls reached the link layer inside one interval, want 1", len(got))
	}
	// Said once, with the reason, not once per refusal.
	if n := strings.Count(logs.String(), "general call"); n != 1 {
		t.Errorf("the refusals were logged %d times, want once:\n%s", n, logs)
	}

	// At the interval: accepted.
	clock.advance(time.Millisecond)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
	cqEnded(t, sess, srv, 2)
}

// The interval is the station's, not the client's: a client that reconnects
// has not earned another call. Nor has one whose call failed in a way that
// does not say nothing was transmitted, since the identification in front of
// it may have been: only a call known to have keyed nothing is let off, and
// TestAGeneralCallThatKeyedNothingDoesNotStartTheInterval has that one.
func TestTheGeneralCallIntervalOutlivesTheClientAndAFailedCall(t *testing.T) {
	sess := newFakeSession()
	sess.mu.Lock()
	sess.cqErr = errors.New("radio: channel busy")
	sess.mu.Unlock()
	port, srv, clock, _ := startOnClock(t, sess)

	c, r := dialCmd(t, port)
	send(t, c, "CQFRAME SM0ABC")
	(&lines{t: t, r: r}).expectReply("OK")
	cqEnded(t, sess, srv, 1)
	c.Close()

	clock.advance(cqMinInterval / 2)
	c2, r2 := dialCmd(t, port)
	defer c2.Close()
	cmds := &lines{t: t, r: r2}
	send(t, c2, "CQFRAME SM0ABC")
	cmds.expectReply("WRONG")

	clock.advance(cqMinInterval / 2)
	send(t, c2, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
}

// cqCameBack waits until n general calls have been handed to the link layer
// and the last of them has come back, whether or not it started the interval.
func cqCameBack(t *testing.T, sess *fakeSession, srv *Server, n int) {
	t.Helper()
	waitForCQs(t, sess, n)
	waitFor(t, func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return !srv.cqInFlight
	}, "the general call to come back from the link layer")
}

func (f *fakeSession) failCQ(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cqErr = err
}

// The interval bounds airtime, so a call that used none does not start it.
//
// It was counted from every call the link layer gave back. A client whose
// call was refused by carrier sense was told CQ NOTSENT and then answered
// WRONG for thirty seconds, though the station had transmitted nothing: the
// channel it was waiting for could clear a second later and it still could
// not call.
func TestAGeneralCallThatKeyedNothingDoesNotStartTheInterval(t *testing.T) {
	sess := newFakeSession()
	silent := fmt.Errorf("radio: channel busy for 30s, giving up on this transmission%w", notKeyedMark{})
	sess.failCQ(silent)
	port, srv, clock, logs := startOnClock(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()
	cmds := &lines{t: t, r: r}

	// Refused before anything was keyed, three times running: each may be
	// followed by another at once.
	for n := 1; n <= 3; n++ {
		send(t, c, "CQFRAME SM0ABC")
		cmds.expectReply("OK")
		cqCameBack(t, sess, srv, n)
	}
	// The same reason is in the log once, not once per attempt.
	if n := strings.Count(logs.String(), "CQ was not transmitted"); n != 1 {
		t.Errorf("three calls refused for one reason were logged %d times, want once:\n%s", n, logs)
	}

	// One that goes out starts the interval, as before.
	sess.failCQ(nil)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
	cqEnded(t, sess, srv, 4)
	clock.advance(cqMinInterval / 2)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("WRONG")

	// And a call that keys nothing does not end an interval already running
	// or start a new one: the next is taken thirty seconds after the call
	// that went out, not after this one.
	clock.advance(cqMinInterval / 2)
	sess.failCQ(silent)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
	cqCameBack(t, sess, srv, 5)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
	cqCameBack(t, sess, srv, 6)
}

// notKeyedMark makes an error the link layer's "nothing was transmitted".
type notKeyedMark struct{}

func (notKeyedMark) Error() string        { return "" }
func (notKeyedMark) Is(target error) bool { return target == arq.ErrNotKeyed }

// A call that failed after the transmitter was keyed starts the interval: the
// identification in front of it went out.
func TestAGeneralCallThatFailedAfterKeyingStartsTheInterval(t *testing.T) {
	sess := newFakeSession()
	sess.failCQ(errors.New("radio: keying transmitter: the device has gone"))
	port, srv, clock, _ := startOnClock(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()
	cmds := &lines{t: t, r: r}

	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
	cqEnded(t, sess, srv, 1)
	clock.advance(cqMinInterval - time.Millisecond)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("WRONG")
	clock.advance(time.Millisecond)
	send(t, c, "CQFRAME SM0ABC")
	cmds.expectReply("OK")
}

// lines reads the command socket for a test that only cares about the
// replies to its own commands: everything a general call sends on its own
// account, and the periodic BUFFER line, is passed over.
type lines struct {
	t *testing.T
	r *bufio.Reader
}

func (l *lines) expectReply(want string) {
	l.t.Helper()
	for {
		line, err := l.r.ReadString('\r')
		if err != nil {
			l.t.Fatalf("reading reply (wanted %q): %v", want, err)
		}
		switch got := strings.TrimSuffix(line, "\r"); {
		case got == "PENDING", got == "CANCELPENDING", strings.HasPrefix(got, "BUFFER "),
			strings.HasPrefix(got, "CQ "):
		case got != want:
			l.t.Fatalf("reply = %q, want %q", got, want)
		default:
			return
		}
	}
}

// The published command document prints the FM form with no bandwidth:
// "CQFRAME Source Digi1 Digi2". A client written to it sends the callsign
// alone, and that used to answer WRONG, so such a client could never call.
// What goes out is this station's own profile, as with the two-argument form.
func TestCQFrameWithTheCallsignAloneIsAGeneralCall(t *testing.T) {
	for _, configured := range []string{bwNarrow, bwWide} {
		sess := newFakeSession()
		port := startWithBandwidth(t, sess, false, configured)
		c, r := dialCmd(t, port)

		send(t, c, "MYCALL SM0ABC")
		expect(t, r, "OK")
		send(t, c, "CQFRAME SM0ABC")
		expect(t, r, "OK")

		if got := waitForCQs(t, sess, 1); got[0] != configured {
			t.Errorf("station configured %q: transmitted %q", configured, got[0])
		}
		c.Close()
	}
}

// The published FM form names up to two digipeaters after the callsign. A
// general call carries no route on the air, so the form cannot be honoured,
// and sending the call direct instead would be a transmission other than the
// one asked for: WRONG, nothing transmitted, and a line at the default log
// level saying why. A second argument that reads as a bandwidth is a
// bandwidth; anything else in that position is read as a digipeater.
func TestCQFrameNamingDigipeatersIsRefusedAndSaidWhy(t *testing.T) {
	sess := newFakeSession()
	port, logs := startLogged(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()

	for _, cmd := range []string{
		"CQFRAME SM0ABC SK0RPT",        // one digipeater
		"CQFRAME SM0ABC SK0RPT SK0XYZ", // two
		"CQFRAME SM0ABC NARROW SK0RPT", // a bandwidth and a digipeater: neither form
	} {
		send(t, c, cmd)
		expect(t, r, "WRONG")
	}
	// More than the form has is not a form at all.
	send(t, c, "CQFRAME SM0ABC SK0RPT SK0XYZ SK0QRS")
	expect(t, r, "WRONG")

	if got := sess.cqSnapshot(); len(got) != 0 {
		t.Fatalf("a CQFRAME naming digipeaters still transmitted %v", got)
	}
	if !strings.Contains(logs.String(), "digipeater") {
		t.Errorf("the refusal was not logged with its reason at Info:\n%s", logs)
	}
}

// readUntil reads command-socket lines up to and including the one equal to
// last, and returns them all.
func readUntil(t *testing.T, c net.Conn, r *bufio.Reader, last string) []string {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	var got []string
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("waiting for %q: %v (read so far: %q)", last, err, got)
		}
		got = append(got, strings.TrimSuffix(line, "\r"))
		if got[len(got)-1] == last {
			return got
		}
	}
}

// CQFRAME answers OK before anything is transmitted, so a call the channel
// never let out used to look, to the client, exactly like one that went: OK,
// PENDING, CANCELPENDING, and a line in the station's log nobody at the
// client reads.
func TestAGeneralCallThatWasNotTransmittedIsReportedToTheHost(t *testing.T) {
	sess := newFakeSession()
	sess.mu.Lock()
	sess.cqErr = errors.New("radio: the channel did not clear")
	sess.mu.Unlock()
	port, srv, _, _ := startOnClock(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "CQFRAME SM0ABC")
	expect(t, r, "OK")
	got := readUntil(t, c, r, "CQ NOTSENT")
	cqEnded(t, sess, srv, 1)

	// Once, and nothing of the link layer's error text on the socket: the
	// line is a fixed string, so a client that does not know it drops it
	// whole, and one that does has nothing to parse.
	send(t, c, "VERSION")
	for _, line := range append(got[:len(got)-1], readUntil(t, c, r, "VERSION "+DefaultConfig().Version)...) {
		if strings.HasPrefix(line, "CQ ") || strings.Contains(line, "channel") {
			t.Errorf("unexpected line %q around the report", line)
		}
	}
}

// A call that went out is not followed by the line.
func TestAGeneralCallThatWasTransmittedIsNotReportedAsFailed(t *testing.T) {
	sess := newFakeSession()
	port, srv, _, _ := startOnClock(t, sess)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "CQFRAME SM0ABC")
	expect(t, r, "OK")
	cqEnded(t, sess, srv, 1)
	send(t, c, "VERSION")
	for _, line := range readUntil(t, c, r, "VERSION "+DefaultConfig().Version) {
		if strings.HasPrefix(line, "CQ ") {
			t.Errorf("a general call that was transmitted was followed by %q", line)
		}
	}
}
