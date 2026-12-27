package tnc

import (
	"context"
	"strings"
	"testing"
)

// PENDING and CANCELPENDING come from the link layer as it takes a general
// call up, so a call it never took up has no bracket: the host is answered
// OK, then CQ NOTSENT, and nothing else.
//
// docs/TNC.md said the two lines bracket a failed call exactly as they
// bracket one that went. That holds for a call the link layer started on and
// could not send (the channel never cleared), and not for this one. The
// document was changed, not the code: PENDING tells a host to pause its
// channel scan because a transmission is starting, and none is.
func TestAGeneralCallTheLinkLayerNeverTookUpHasNoBracket(t *testing.T) {
	h := newLinkBehindHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.sess.Run(ctx); err != nil { // the station has stopped
		t.Fatalf("Run returned %v on a stop", err)
	}

	send(t, h.c, "CQFRAME W1AW")
	expect(t, h.r, "OK")
	var got []string
	for {
		raw, err := h.r.ReadString('\r')
		if err != nil {
			t.Fatalf("waiting for %s: %v (read so far: %q)", cqNotSent, err, got)
		}
		line := strings.TrimSuffix(raw, "\r")
		if strings.HasPrefix(line, "BUFFER ") {
			continue
		}
		got = append(got, line)
		if line == cqNotSent {
			break
		}
	}
	// And nothing of a bracket after it either: the next line is the answer
	// to the next command.
	send(t, h.c, "VERSION")
	for {
		raw, err := h.r.ReadString('\r')
		if err != nil {
			t.Fatalf("waiting for VERSION: %v (read so far: %q)", err, got)
		}
		line := strings.TrimSuffix(raw, "\r")
		if strings.HasPrefix(line, "BUFFER ") {
			continue
		}
		got = append(got, line)
		if strings.HasPrefix(line, "VERSION ") {
			break
		}
	}
	if len(got) != 2 {
		t.Fatalf("a general call the link layer never took up was followed by %q, "+
			"want %s alone and then the next reply", got, cqNotSent)
	}
}
