package tnc

import (
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// Ages, not timestamps: the dialect has no date vocabulary, and an age is
// true regardless of whose clock reads it. Whole seconds, one token, no
// whitespace — clients split fields on it.
func TestHeardAgeRendersAsDuration(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{90 * time.Second, "1m30s"},
		{47 * time.Second, "47s"},
		{0, "0s"},
		{1500 * time.Millisecond, "1s"},
		{61 * time.Minute, "1h1m0s"},
		// A clock stepped backwards between recording and reporting; "just
		// now" is the honest rounding, "heard in the future" helps nobody.
		{-3 * time.Second, "0s"},
	} {
		if got := formatAge(tc.in); got != tc.want {
			t.Errorf("formatAge(%v) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.ContainsAny(formatAge(tc.in), " \t") {
			t.Errorf("formatAge(%v) contains whitespace; ages must be one token", tc.in)
		}
	}
}

// The wire shape of the reply: a count line first, then one self-identifying
// line per station in the order the link layer reports them. The count is
// what lets a reader know how many entry lines follow even with
// notifications interleaved.
func TestHeardReportsStationsOverTheSocket(t *testing.T) {
	sess := newFakeSession()
	now := time.Now()
	sess.setHeard([]arq.HeardStation{
		{Call: "SM0XYZ", First: now.Add(-12 * time.Minute), Last: now.Add(-90 * time.Second), Frames: 47},
		{Call: "W1AW", First: now.Add(-time.Hour), Last: now.Add(-30 * time.Minute), Frames: 3},
	})
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "HEARD")
	expect(t, r, "HEARD 2")

	for _, want := range []struct {
		call           string
		lastLo, lastHi time.Duration
		firstLo        time.Duration
		frames         string
	}{
		{"SM0XYZ", 90 * time.Second, 100 * time.Second, 12 * time.Minute, "47"},
		{"W1AW", 30 * time.Minute, 31 * time.Minute, time.Hour, "3"},
	} {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("reading entry for %s: %v", want.call, err)
		}
		fields := strings.Fields(strings.TrimSuffix(line, "\r"))
		if len(fields) != 5 || fields[0] != "HEARD" || fields[1] != want.call {
			t.Fatalf("entry = %q; want HEARD %s <last> <first> <frames>", line, want.call)
		}
		// The ages are computed against the server's own clock, so bound them
		// rather than matching exactly; the exact rendering is pinned by
		// TestHeardAgeRendersAsDuration.
		last, err := time.ParseDuration(fields[2])
		if err != nil || last < want.lastLo || last > want.lastHi {
			t.Fatalf("%s last-heard age = %q (%v); want between %v and %v",
				want.call, fields[2], err, want.lastLo, want.lastHi)
		}
		first, err := time.ParseDuration(fields[3])
		if err != nil || first < want.firstLo {
			t.Fatalf("%s first-heard age = %q (%v); want at least %v",
				want.call, fields[3], err, want.firstLo)
		}
		if fields[4] != want.frames {
			t.Fatalf("%s frame count = %q, want %q", want.call, fields[4], want.frames)
		}
	}
}

// HEARD works in monitor mode — docs/TNC.md promises it, and the promise is
// load-bearing: a receive-only station sharing an antenna with another modem
// is exactly the station whose operator wants to know who is out there. The
// promise held only by the absence of a Monitor gate in the dispatch, which
// nothing pinned; now this does.
func TestHeardAnswersInMonitorMode(t *testing.T) {
	sess := newFakeSession()
	now := time.Now()
	sess.setHeard([]arq.HeardStation{
		{Call: "SM0XYZ", First: now.Add(-time.Minute), Last: now.Add(-time.Minute), Frames: 1},
	})
	port := start(t, sess, true)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "HEARD")
	expect(t, r, "HEARD 1")
	line, err := r.ReadString('\r')
	if err != nil || !strings.HasPrefix(line, "HEARD SM0XYZ ") {
		t.Fatalf("monitor-mode entry = %q (%v); want the SM0XYZ line", line, err)
	}
}

// An empty list answers HEARD 0, not silence — a query that sometimes says
// nothing is indistinguishable from a dead modem. The BUFFER probe afterwards
// proves no stray entry lines followed.
func TestHeardEmptyListAnswersZero(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "HEARD")
	expect(t, r, "HEARD 0")
	send(t, c, "BUFFER")
	expect(t, r, "BUFFER 0")
}

// The heard list said who and when and never how well. A station whose last
// frame was measured gets the figure as a sixth field, in SN's own form; one
// whose last frame was not keeps the five-field line, so the field is there
// only when there is something true to put in it.
func TestHeardReportsTheSNRWhereThereIsOne(t *testing.T) {
	sess := newFakeSession()
	now := time.Now()
	sess.setHeard([]arq.HeardStation{
		{Call: "SM0XYZ", First: now, Last: now, Frames: 2, SNRdB: 11.34, SNRValid: true},
		{Call: "SM5NEG", First: now, Last: now, Frames: 1, SNRdB: -3.06, SNRValid: true},
		// A measured 0.0 dB is a figure, and is not the same as none.
		{Call: "SM7ZERO", First: now, Last: now, Frames: 1, SNRValid: true},
		{Call: "W1AW", First: now, Last: now, Frames: 3, SNRdB: 99},
	})
	port := start(t, sess, false)
	c, r := dialCmd(t, port)
	defer c.Close()

	send(t, c, "HEARD")
	expect(t, r, "HEARD 4")
	for _, want := range []string{"SM0XYZ 0s 0s 2 11.3", "SM5NEG 0s 0s 1 -3.1", "SM7ZERO 0s 0s 1 0.0", "W1AW 0s 0s 3"} {
		expect(t, r, "HEARD "+want)
	}
}
