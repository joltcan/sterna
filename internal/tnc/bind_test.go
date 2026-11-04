package tnc

import (
	"net"
	"testing"
)

// The host interface authenticates nothing, so reaching it is the same as
// holding the microphone. Binding it to a network must therefore be a
// deliberate act, not a plausible-looking flag value: an unattended node is
// exactly where "just bind it to the LAN" gets typed once and forgotten for
// six months. cmd/sterna refuses what this calls unsafe unless the operator
// passes -expose-tnc.
func TestNonLoopbackBindNeedsSayingOutLoud(t *testing.T) {
	for _, tc := range []struct {
		addr string
		safe bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.2", true},
		{"localhost", true},
		{"::1", true},
		// The bracketed spelling is the same address. It used to be refused,
		// which left an IPv6 operator only -expose-tnc to type: teaching the
		// dangerous flag to the people least in need of it.
		{"[::1]", true},
		{"0.0.0.0", false},
		{"", false},
		{"192.168.1.10", false},
		{"::", false},
		{"[::]", false},
		{"*", false},
	} {
		if got := IsLoopbackBind(tc.addr); got != tc.safe {
			t.Errorf("IsLoopbackBind(%q) = %v, want %v", tc.addr, got, tc.safe)
		}
	}
}

// IPv6 loopback has to bind in both spellings an operator might type. The
// address used to be formatted "%s:%d", which turns ::1 into "::1:8300" and
// fails with "too many colons in address": a station with no host interface
// at all, from an address the startup check had just called safe.
func TestIPv6LoopbackBindsInEitherSpelling(t *testing.T) {
	if ln, err := net.Listen("tcp", "[::1]:0"); err != nil {
		t.Skipf("this machine has no IPv6 loopback: %v", err)
	} else {
		ln.Close()
	}
	for _, bind := range []string{"::1", "[::1]"} {
		cfg := Config{Bind: bind}.withDefaults()
		ln, err := net.Listen("tcp", hostPort(cfg.Bind, 0))
		if err != nil {
			t.Errorf("-bind %s: %v", bind, err)
			continue
		}
		if exposed(ln.Addr()) {
			t.Errorf("-bind %s bound %s, which the server would warn about as reachable", bind, ln.Addr())
		}
		ln.Close()
	}
}

// The warning is decided from the address actually bound, by the same test
// the startup check applies. It used to compare the configured string against
// three spellings of its own, and so called 127.0.0.2 reachable beyond this
// machine right after the startup check had accepted it: a false alarm wears
// down the one warning that matters.
func TestTheExposureWarningReadsTheBoundAddress(t *testing.T) {
	for _, tc := range []struct {
		ip      string
		exposed bool
	}{
		{"127.0.0.1", false},
		{"127.0.0.2", false},
		{"::1", false},
		{"0.0.0.0", true},
		{"::", true},
		{"192.168.1.10", true},
	} {
		a := &net.TCPAddr{IP: net.ParseIP(tc.ip), Port: 8300}
		if got := exposed(a); got != tc.exposed {
			t.Errorf("exposed(%s) = %v, want %v", a, got, tc.exposed)
		}
	}
}
