package tnc

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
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
		// A name is not an address, and only the one name is loopback by
		// definition. Anything else resolves to whatever a hosts file or a
		// resolver says, so a name that merely looks local is refused: read
		// as safe, -bind would put the port on a network without -expose-tnc.
		{"example.org", false},
		{"localhost.example.org", false},
		{"127.0.0.1.example.org", false},
		{"localhost ", false},
		{"127.0.0.1 ", false},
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

// A port somebody else holds is an error that names the likely cause. The
// commonest way to meet one is a second copy of sterna, or another modem, on
// the conventional port, and the bare "address already in use" said what had
// happened without saying why. cmd/sterna binds through Listen before it opens
// the radio, so this error is also the whole of what a second instance does.
func TestAPortInUseIsNamedAsOne(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	port := held.Addr().(*net.TCPAddr).Port

	l, err := Listen(Config{Bind: "127.0.0.1", CommandPort: port, DataPort: port + 1})
	if err == nil {
		l.Close()
		t.Fatalf("Listen bound command port %d, which another socket holds", port)
	}
	for _, want := range []string{"command port", "already in use", "another sterna", "-port"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}

	// The data port says which port it was, too.
	if ln, err := listen("127.0.0.1", port, "data"); err == nil {
		ln.Close()
		t.Fatal("bound a held port")
	} else if !strings.Contains(err.Error(), "data port") || !strings.Contains(err.Error(), "already in use") {
		t.Errorf("data port error %q does not name the port and the cause", err)
	}
}

// Ports Listen bound are served by Serve: the split exists so cmd/sterna can
// bind first and serve once the radio is up, and the halves must still meet.
func TestListenThenServe(t *testing.T) {
	cmdLn, dataLn := holdPortPair(t)
	port := cmdLn.Addr().(*net.TCPAddr).Port
	cmdLn.Close()
	dataLn.Close()
	// Released and bound again: a window another process could use, so a
	// failure to bind here is a skip, not a fault in Listen.
	l, err := Listen(Config{Bind: "127.0.0.1", CommandPort: port})
	if err != nil {
		t.Skipf("lost the port pair to another process: %v", err)
	}
	srv := New(Config{CommandPort: port}, newFakeSession(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, l) }()

	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "VERSION")
	if line := readLine(t, r); !strings.HasPrefix(line, "VERSION ") {
		t.Fatalf("VERSION answered %q", line)
	}
	d, err := net.Dial("tcp", hostPort("127.0.0.1", port+1))
	if err != nil {
		t.Fatalf("the data port Listen bound is not served: %v", err)
	}
	d.Close()
}

// TNC.md: "Bind address defaults to loopback". Both places a default comes
// from are read here, and neither is bound: a Config that names no address,
// which is what any caller other than cmd/sterna hands over, and the
// conventional one.
func TestBindDefaultsToLoopback(t *testing.T) {
	if got := (Config{}).withDefaults().Bind; !IsLoopbackBind(got) {
		t.Errorf("a Config with no bind address is bound to %q, which is not loopback", got)
	}
	if got := DefaultConfig().Bind; !IsLoopbackBind(got) {
		t.Errorf("DefaultConfig binds %q, which is not loopback", got)
	}
}
