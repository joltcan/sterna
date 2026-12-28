package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/internal/tnc"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// runOptionsFor reads a run command line as run does. Nothing is opened or
// bound by it.
func runOptionsFor(t *testing.T, args ...string) runOptions {
	t.Helper()
	_, o, err := runFlags(args)
	if err != nil {
		t.Fatalf("run %s: %v", strings.Join(args, " "), err)
	}
	return o
}

// What run hands the link layer is what its command line said, and nothing
// it did not say. Every test that starts run uses N0CALL and the defaults,
// and run cannot be made to transmit over -audio null or a recording, so
// each of these was invisible: a callsign that was not the operator's, and a
// station that relays for strangers or answers their probes without having
// been told to, both of which key its operator's transmitter unattended.
// Read from the command line through to the configuration arq.New is given.
func TestRunsLinkConfigIsWhatTheCommandLineSaid(t *testing.T) {
	modem := mustOFDM(t, "QAM16-3/4")
	want := func(change func(*arq.Config)) arq.Config {
		c := arq.DefaultConfig()
		c.MyCall = "W1AW"
		c.MaxPayload = modem.MaxPayload() - dataFrameOverhead()
		c.Adapt = true
		c.AnswerProbes, c.Digipeat = false, false
		c.ProbeBudget = probe.DefaultBudget
		if change != nil {
			change(&c)
		}
		return c
	}
	for _, c := range []struct {
		args []string
		want arq.Config
	}{
		{[]string{"-mycall", "W1AW"}, want(nil)},
		// As typed, in either case: the station identifies in capitals.
		{[]string{"-mycall", "w1aw"}, want(nil)},
		{[]string{"-mycall", "sm0abc-7"}, want(func(c *arq.Config) { c.MyCall = "SM0ABC-7" })},
		{[]string{"-mycall", "W1AW", "-digipeat"}, want(func(c *arq.Config) { c.Digipeat = true })},
		{[]string{"-mycall", "W1AW", "-answer-probes"}, want(func(c *arq.Config) { c.AnswerProbes = true })},
		{[]string{"-mycall", "W1AW", "-probe-budget", "10m"},
			want(func(c *arq.Config) { c.ProbeBudget = 10 * time.Minute })},
		{[]string{"-mycall", "W1AW", "-adapt=false"}, want(func(c *arq.Config) { c.Adapt = false })},
		{[]string{"-mycall", "W1AW", "-window", "3"}, want(func(c *arq.Config) { c.Window = 3 })},
		// The interlock is the radio's and the host interface's; the link
		// layer's configuration has no field for it and is the same with it.
		{[]string{"-mycall", "W1AW", "-monitor"}, want(nil)},
		// Flags that are about something else change nothing here.
		{[]string{"-mycall", "W1AW", "-listen=false", "-port", "9100", "-probe", "SM0XYZ"}, want(nil)},
	} {
		got, err := linkConfig(runOptionsFor(t, c.args...), modem)
		if err != nil {
			t.Errorf("run %s: %v", strings.Join(c.args, " "), err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("run %s: the link layer is configured\n%+v\nwant\n%+v", strings.Join(c.args, " "), got, c.want)
		}
	}
	if d := arq.DefaultConfig(); d.MyCall != "" || d.Digipeat || d.AnswerProbes {
		t.Errorf("the link layer's own defaults already identify, relay or answer: %+v", d)
	}
}

// The rest of what the command line decides, which run reads straight from
// the options: where the host interface is bound, whether the station
// answers calls from the start, and who it probes.
func TestRunsOptionsAreWhatTheCommandLineSaid(t *testing.T) {
	o := runOptionsFor(t, "-mycall", "W1AW")
	if o.bind != "127.0.0.1" || o.port != 8300 || !o.listen || o.probeCall != "" || o.monitor {
		t.Errorf("run with no flags: %+v; want loopback, port 8300, answering, no probe, not monitor", o)
	}
	o = runOptionsFor(t, "-mycall", "W1AW", "-bind", "127.0.0.2", "-port", "9100", "-listen=false",
		"-probe", "SM0XYZ", "-monitor")
	if o.bind != "127.0.0.2" || o.port != 9100 || o.listen || o.probeCall != "SM0XYZ" || !o.monitor {
		t.Errorf("run -bind 127.0.0.2 -port 9100 -listen=false -probe SM0XYZ -monitor: %+v", o)
	}
	// The KISS port is off unless -kiss is given, and the flag is all there
	// is to it.
	if o.kiss {
		t.Error("run with no flags serves a KISS port")
	}
	if o := runOptionsFor(t, "-mycall", "W1AW", "-kiss"); !o.kiss || o.port != 8300 {
		t.Errorf("run -kiss: %+v; want the KISS port on and the command port where it was", o)
	}
	// And the options reach the host interface's configuration: where it
	// binds, its two ports, and the KISS port only when asked for.
	if c := listenConfig(runOptionsFor(t, "-mycall", "W1AW")); c.Bind != "127.0.0.1" || c.CommandPort != 8300 || c.DataPort != 8301 || c.KISS {
		t.Errorf("run with no flags binds the host interface as %+v; want loopback, 8300, 8301 and no KISS port", c)
	}
	if c := listenConfig(runOptionsFor(t, "-mycall", "W1AW", "-bind", "127.0.0.2", "-port", "9100", "-kiss")); c.Bind != "127.0.0.2" || c.CommandPort != 9100 || c.DataPort != 9101 || !c.KISS {
		t.Errorf("run -bind 127.0.0.2 -port 9100 -kiss binds the host interface as %+v; want 127.0.0.2, 9100, 9101 and the KISS port", c)
	}
	// The refusals that need nothing opened are made here, before anything is.
	for _, args := range [][]string{
		{"-bind", "127.0.0.1"},                         // no callsign
		{"-mycall", "W1AW", "-probe-budget", "1ms"},    // under the floor
		{"-mycall", "W1AW", "-bind", "192.0.2.1"},      // a network, unsaid
		{"-mycall", "W1AW", "-bind", "localhost.test"}, // a name that is not loopback's
	} {
		if _, _, err := runFlags(args); err == nil {
			t.Errorf("run %s was accepted", strings.Join(args, " "))
		}
	}
}

// The payload cap run sets is one the waveform can carry once the link layer
// has wrapped it, and the largest such. TestPayloadCapLeavesRoomForTheHeader
// works the figure out for itself; this reads the one run uses. Set to the
// modem's own maximum, which it was, every full frame is refused by the
// modulator and a transfer never progresses.
func TestRunsPayloadCapIsWhatTheWaveformCarriesWrapped(t *testing.T) {
	for _, modem := range []phy.Modem{
		fsk.New(), mustOFDM(t, "QPSK-1/2"), mustOFDM(t, "QAM16-3/4"), mustOFDM(t, "QAM256-3/4"),
	} {
		lcfg, err := linkConfig(runOptionsFor(t, "-mycall", "W1AW"), modem)
		if err != nil {
			t.Errorf("%s: %v", modem.Name(), err)
			continue
		}
		frame := func(n int) []byte {
			b, err := (&wire.Frame{Type: wire.TypeData, Version: wire.Version, Session: 1,
				Src: "W1AW", Dst: "SM0ABC-7", Payload: make([]byte, n)}).Encode()
			if err != nil {
				t.Fatalf("%s: %v", modem.Name(), err)
			}
			return b
		}
		if _, err := modem.Modulate(frame(lcfg.MaxPayload)); err != nil {
			t.Errorf("%s: a frame carrying run's payload cap of %d bytes cannot be modulated: %v",
				modem.Name(), lcfg.MaxPayload, err)
		}
		if _, err := modem.Modulate(frame(lcfg.MaxPayload + 1)); err == nil {
			t.Errorf("%s: run's payload cap of %d bytes leaves room unused: one byte more still modulates",
				modem.Name(), lcfg.MaxPayload)
		}
	}
}

// The host interface is told the same things, because it is what puts them
// back: when a client goes, the callsign and the probe settings it changed
// return to these. A value that differed from the link layer's would come
// into force the first time a client left, with nobody having typed it.
func TestRunsHostConfigCarriesWhatAClientMustGiveBack(t *testing.T) {
	modem := mustOFDM(t, "QAM16-3/4")
	bound := tnc.DefaultConfig()
	bound.Bind, bound.CommandPort, bound.DataPort = "127.0.0.1", 9100, 9101

	o := runOptionsFor(t, "-mycall", "w1aw", "-answer-probes", "-probe-budget", "10m")
	got := hostConfig(bound, o, modem)
	if got.MyCall != "W1AW" || !got.AnswerProbes || got.ProbeBudget != 10*time.Minute || got.Monitor {
		t.Errorf("run -mycall w1aw -answer-probes -probe-budget 10m gave the host interface "+
			"mycall=%q answer_probes=%v budget=%s monitor=%v", got.MyCall, got.AnswerProbes, got.ProbeBudget, got.Monitor)
	}
	if got.Bind != bound.Bind || got.CommandPort != bound.CommandPort || got.DataPort != bound.DataPort {
		t.Errorf("the ports that were bound are not the ones served: %+v", got)
	}

	o = runOptionsFor(t, "-mycall", "SM0ABC", "-monitor")
	got = hostConfig(bound, o, modem)
	if got.MyCall != "SM0ABC" || got.AnswerProbes || got.ProbeBudget != probe.DefaultBudget || !got.Monitor {
		t.Errorf("run -mycall SM0ABC -monitor gave the host interface "+
			"mycall=%q answer_probes=%v budget=%s monitor=%v", got.MyCall, got.AnswerProbes, got.ProbeBudget, got.Monitor)
	}
	// The version reply names this software and never the modem whose
	// dialect it speaks: a compatibility shim, not a disguise.
	if !strings.HasPrefix(got.Version, "sterna FM ") || strings.Contains(strings.ToUpper(got.Version), "VARA") {
		t.Errorf("the VERSION reply is %q; want it to begin \"sterna FM \" and not to name VARA", got.Version)
	}
	// Read off the waveform, not off the flag that built it.
	if own := modem.(*ofdm.Waveform).Profile().Name(); got.Profile != own || own == "" {
		t.Errorf("the profile a failed call's hint names is %q, want the waveform's own, %q", got.Profile, own)
	}
	if got := hostConfig(bound, o, fsk.New()); got.Profile != "" {
		t.Errorf("a waveform with no profiles was given the profile %q", got.Profile)
	}

	// The NARROW/WIDE token CONNECTED and CQFRAME report is the waveform's
	// too. The configuration that comes in says the opposite each time, so a
	// token that was merely left alone is seen, which against the default
	// (narrow, like the default profile) it would not be.
	for _, c := range []struct{ profile, had, want string }{
		{ofdm.DataPort.Name(), "WIDE", "NARROW"},
		{ofdm.AnyRadio.Name(), "WIDE", "NARROW"},
		{ofdm.DataPortWide.Name(), "NARROW", "WIDE"},
	} {
		wave, err := (&radioFlags{waveform: "ofdm", ofdmMode: "QAM16-3/4", ofdmProfile: c.profile}).buildModem()
		if err != nil {
			t.Fatalf("-profile %s: %v", c.profile, err)
		}
		had := bound
		had.Bandwidth = c.had
		if got := hostConfig(had, o, wave); got.Bandwidth != c.want {
			t.Errorf("-profile %s: the host interface reports %q, want %q, what is on the air",
				c.profile, got.Bandwidth, c.want)
		}
	}
	// A waveform that has no say in it leaves the token as it was given.
	had := bound
	had.Bandwidth = "as it was"
	if got := hostConfig(had, o, fsk.New()); got.Bandwidth != "as it was" {
		t.Errorf("a waveform that reports no bandwidth changed the token to %q", got.Bandwidth)
	}
}
