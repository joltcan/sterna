package rig

import (
	"bufio"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeRigctld is a minimal stand-in for hamlib's rigctld, speaking enough of the
// protocol to exercise the client without a radio. Every contributor can run
// these tests; almost none of them will own the hardware.
type fakeRigctld struct {
	ln net.Listener

	mu       sync.Mutex
	freq     int64
	mode     Mode
	passband int
	keyed    bool
	strength string
	commands []string
	// failNext makes the next command report a hamlib error.
	failNext bool
	// muteNext makes the next command be obeyed and never answered: the
	// reply that is lost on the way back.
	muteNext bool
	// dropNext makes that many commands be read and then lost with their
	// connection: not obeyed, not answered, the connection closed. A rigctld
	// restarted under the modem, or a connection a firewall forgot.
	dropNext int
	// strayNext makes that many commands be answered with a line that is not
	// theirs and not be obeyed: a connection out of step, where what arrives
	// is the answer to something asked earlier.
	strayNext int
	// conns counts connections accepted, and from[i] is which of them
	// commands[i] arrived on, counted from 1.
	conns int
	from  []int
}

func newFakeRigctld(t *testing.T) *fakeRigctld {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRigctld{
		ln: ln, freq: 145012500, mode: ModeFM, passband: 15000, strength: "-12",
	}
	go f.serve()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeRigctld) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns++
		n := f.conns
		f.mu.Unlock()
		go func() {
			defer conn.Close()
			br := bufio.NewReader(conn)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				cmd := strings.TrimSpace(line)
				f.mu.Lock()
				f.commands = append(f.commands, cmd)
				f.from = append(f.from, n)
				fail := f.failNext
				f.failNext = false
				mute := f.muteNext
				f.muteNext = false
				drop := f.dropNext > 0
				if drop {
					f.dropNext--
				}
				stray := !drop && f.strayNext > 0
				if stray {
					f.strayNext--
				}
				f.mu.Unlock()
				if drop {
					return
				}
				if stray {
					_, _ = conn.Write([]byte("145012500\n"))
					continue
				}
				if mute {
					_ = f.reply(cmd)
					continue
				}
				if fail {
					_, _ = conn.Write([]byte("RPRT -1\n"))
					continue
				}
				_, _ = conn.Write([]byte(f.reply(cmd)))
			}
		}()
	}
}

func (f *fakeRigctld) reply(cmd string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	fields := strings.Fields(cmd)
	switch {
	case cmd == "f":
		return strconv.FormatInt(f.freq, 10) + "\n"
	case cmd == "m":
		return string(f.mode) + "\n" + strconv.Itoa(f.passband) + "\n"
	case strings.HasPrefix(cmd, "M "):
		f.mode = Mode(fields[1])
		if len(fields) > 2 {
			f.passband, _ = strconv.Atoi(fields[2])
		}
		return "RPRT 0\n"
	case cmd == "t":
		if f.keyed {
			return "1\n"
		}
		return "0\n"
	case strings.HasPrefix(cmd, "T "):
		f.keyed = fields[1] == "1"
		return "RPRT 0\n"
	case cmd == "l STRENGTH":
		return f.strength + "\n"
	default:
		return "RPRT -11\n" // hamlib's "not implemented"
	}
}

func (f *fakeRigctld) addr() string { return f.ln.Addr().String() }

func TestFrequencyAndMode(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	hz, err := c.Frequency()
	if err != nil || hz != 145012500 {
		t.Fatalf("Frequency() = %d, %v; want 145012500", hz, err)
	}

	mode, passband, err := c.Mode()
	if err != nil || mode != ModeFM || passband != 15000 {
		t.Fatalf("Mode() = %q, %d, %v; want FM, 15000", mode, passband, err)
	}
	if err := c.SetMode(ModeUSB, 2400); err != nil {
		t.Fatal(err)
	}
	if mode, pb, _ := c.Mode(); mode != ModeUSB || pb != 2400 {
		t.Fatalf("mode did not change, got %q %d", mode, pb)
	}
}

func TestKeyUnkeyAndReadback(t *testing.T) {
	f := newFakeRigctld(t)
	c, err := Dial(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := c.Key(); err != nil {
		t.Fatal(err)
	}
	if keyed, err := c.Keyed(); err != nil || !keyed {
		t.Fatalf("Keyed() = %v, %v; want true", keyed, err)
	}
	if err := c.Unkey(); err != nil {
		t.Fatal(err)
	}
	if keyed, _ := c.Keyed(); keyed {
		t.Fatal("transmitter still keyed after Unkey")
	}
}

func TestStrength(t *testing.T) {
	f := newFakeRigctld(t)
	c, _ := Dial(f.addr())
	defer c.Close()
	if db, err := c.StrengthDB(); err != nil || db != -12 {
		t.Fatalf("StrengthDB() = %d, %v; want -12", db, err)
	}
	// Some hamlib backends answer with a float.
	f.mu.Lock()
	f.strength = "-6.5"
	f.mu.Unlock()
	if db, err := c.StrengthDB(); err != nil || db != -6 {
		t.Fatalf("StrengthDB() = %d, %v; want -6 from a float reply", db, err)
	}
}

func TestHamlibErrorsSurface(t *testing.T) {
	f := newFakeRigctld(t)
	c, _ := Dial(f.addr())
	defer c.Close()
	f.mu.Lock()
	f.failNext = true
	f.mu.Unlock()
	if err := c.SetMode(ModeFM, 0); err == nil {
		t.Fatal("expected a hamlib error to surface")
	}
}

// The pre-flight check is the whole point of rig integration: a radio in the
// wrong mode is the most common cause of "it does not decode", and it is
// invisible from the modem's own output.
func TestCheckDetectsWrongMode(t *testing.T) {
	f := newFakeRigctld(t)
	c, _ := Dial(f.addr())
	defer c.Close()

	if r := c.Check(ModeFM); len(r.Problems) != 0 {
		t.Fatalf("a radio already in FM should report no problems, got %v", r.Problems)
	}

	f.mu.Lock()
	f.mode = ModeUSB
	f.mu.Unlock()
	r := c.Check(ModeFM)
	if len(r.Problems) == 0 {
		t.Fatal("a radio in USB should have been flagged for an FM waveform")
	}
	if !strings.Contains(r.Problems[0], "USB") || !strings.Contains(r.Problems[0], "FM") {
		t.Fatalf("the problem should name both modes plainly, got %q", r.Problems[0])
	}
	if r.Frequency != 145012500 {
		t.Fatalf("Check should still report the frequency, got %d", r.Frequency)
	}
}

// Radios report FM through the data port under several names; they must all be
// treated as usable rather than flagged as a misconfiguration.
func TestCheckAcceptsPacketFMVariants(t *testing.T) {
	f := newFakeRigctld(t)
	c, _ := Dial(f.addr())
	defer c.Close()
	for _, m := range []Mode{"FM", "PKTFM", "pktfm", "FM-D"} {
		f.mu.Lock()
		f.mode = m
		f.mu.Unlock()
		if r := c.Check(ModeFM); len(r.Problems) != 0 {
			t.Errorf("mode %q should be accepted as FM, got %v", m, r.Problems)
		}
	}
}

func TestDialAddressForms(t *testing.T) {
	f := newFakeRigctld(t)
	_, port, _ := net.SplitHostPort(f.addr())
	for _, addr := range []string{f.addr(), ":" + port} {
		c, err := Dial(addr)
		if err != nil {
			t.Fatalf("Dial(%q): %v", addr, err)
		}
		if _, err := c.Frequency(); err != nil {
			t.Errorf("Dial(%q) connected but could not talk: %v", addr, err)
		}
		c.Close()
	}
}

func TestDialRefusedGivesActionableError(t *testing.T) {
	// Port 1 is reliably closed and unprivileged code cannot bind it.
	_, err := Dial("127.0.0.1:1")
	if err == nil {
		t.Fatal("expected a connection error")
	}
	if !strings.Contains(err.Error(), "rigctld") {
		t.Errorf("the error should mention rigctld so the operator knows what to start, got %q", err)
	}
}
