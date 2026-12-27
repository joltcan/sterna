package tnc

import (
	"strings"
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
	port := start(t, sess, false)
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
	// And the guard releases: a later call is accepted again.
	send(t, c, "CQFRAME SM0ABC NARROW")
	expect(t, r, "OK")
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
