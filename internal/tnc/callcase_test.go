package tnc

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// A callsign a client sends is upper-cased in ASCII alone, as -mycall is and
// as callsigns are compared (SPEC §10.12). strings.ToUpper, which these sites
// used, also changed the non-ASCII letters, so the identifier on the air
// differed from the one sent by more than case: "sm0åbc" went out as SM0ÅBC,
// which the far end's ASCII folding does not match against SM0åBC. MYCALL kept
// the client's case outright, so the log and the air disagreed with -mycall.
func TestCallsignsFromAClientFoldInASCIIAlone(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	c, r := dialCmd(t, port)

	send(t, c, "MYCALL sm0åbc n0call-7")
	expect(t, r, "OK")
	sess.mu.Lock()
	calls := append([]string(nil), sess.callsigns...)
	sess.mu.Unlock()
	if want := []string{"SM0åBC", "N0CALL-7"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("MYCALL registered %q, want %q", calls, want)
	}

	send(t, c, "CONNECT SM0åBC n0dst VIA n0digi")
	expect(t, r, "OK")
	deadline := time.Now().Add(3 * time.Second)
	for {
		sess.mu.Lock()
		connects := append([]string(nil), sess.connects...)
		var path []string
		if len(sess.paths) > 0 {
			path = append(path, sess.paths[0]...)
		}
		sess.mu.Unlock()
		if len(connects) == 1 {
			if connects[0] != "N0DST" || !reflect.DeepEqual(path, []string{"N0DIGI"}) {
				t.Errorf("CONNECT asked for %q via %q, want N0DST via N0DIGI", connects[0], path)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the CONNECT never reached the link layer")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if got, want := upperCall("ö-ä\xffz"), "ö-ä\xffZ"; got != want {
		t.Errorf("upperCall changed an octet outside a-z: %q, want %q", got, want)
	}
}

// A client's MYCALL is what the station identifies with while that client is
// connected, so it is doubted as -mycall is: N0CALL, the documentation's
// placeholder, and a call with no digit draw a warning, and are still
// accepted, since no rule here can know every country's calls.
func TestADoubtfulClientCallsignIsWarnedOfNotRefused(t *testing.T) {
	for _, tc := range []struct {
		call string
		warn bool
	}{
		{"N0CALL", true},
		{"N0CALL-7", true},
		{"SM/N0CALL", true},
		{"NOCALL", true},
		{"W1AW", false},
		{"W1AW-12", false},
	} {
		sess := newFakeSession()
		port, logs := startLogged(t, sess)
		c, r := dialCmd(t, port)
		send(t, c, "MYCALL "+tc.call)
		expect(t, r, "OK") // the warning, if any, is logged before the OK
		if got := sess.callsign(); got != tc.call {
			t.Errorf("MYCALL %s registered %q", tc.call, got)
		}
		if warned := strings.Contains(logs.String(), "level=WARN"); warned != tc.warn {
			t.Errorf("MYCALL %s: warned %v, want %v:\n%s", tc.call, warned, tc.warn, logs.String())
		}
		c.Close()
	}
}

// A broadcast name is refused outright, as the callsign or as any alias, as
// -mycall refuses it (D34), and the log says why. It used to be taken: a
// client's MYCALL CQ put the station on the air identifying as everybody.
func TestABroadcastNameIsRefusedAsMYCALL(t *testing.T) {
	for _, line := range []string{"MYCALL CQ", "MYCALL cq", "MYCALL ALL", "MYCALL W1AW W1AW-1 all"} {
		sess := newFakeSession()
		port, logs := startLogged(t, sess)
		c, r := dialCmd(t, port)
		send(t, c, line)
		expect(t, r, "WRONG")
		if got := sess.callsign(); got != "" {
			t.Errorf("%s registered %q", line, got)
		}
		if !strings.Contains(logs.String(), "refused MYCALL: a broadcast name") {
			t.Errorf("%s was refused without a reason in the log:\n%s", line, logs.String())
		}
		c.Close()
	}
}
