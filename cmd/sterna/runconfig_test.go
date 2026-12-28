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

// What run hands the link layer is what its flags said, and nothing they did
// not say. Every test that starts run uses N0CALL and the defaults, so each
// of these was invisible: a callsign that was not the operator's, and a
// station that relays for strangers or answers their probes by default, both
// of which key its operator's transmitter unattended. The flags' own
// defaults are read from the help in TestAnswerProbesDefaultsOff and TestDigipeatDefaultsOff.
func TestRunsLinkConfigIsWhatTheFlagsSaid(t *testing.T) {
	modem := mustOFDM(t, "QAM16-3/4")
	// A run with no flag but the callsign: the flags' defaults.
	plain := runOptions{call: "W1AW", adapt: true, probeBudget: probe.DefaultBudget}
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
		name string
		opts func(o *runOptions)
		want arq.Config
	}{
		{"no flags", func(*runOptions) {}, want(nil)},
		{"-mycall", func(o *runOptions) { o.call = "SM0ABC-7" }, want(func(c *arq.Config) { c.MyCall = "SM0ABC-7" })},
		{"-digipeat", func(o *runOptions) { o.digipeat = true }, want(func(c *arq.Config) { c.Digipeat = true })},
		{"-answer-probes", func(o *runOptions) { o.answerProbes = true },
			want(func(c *arq.Config) { c.AnswerProbes = true })},
		{"-probe-budget", func(o *runOptions) { o.probeBudget = 10 * time.Minute },
			want(func(c *arq.Config) { c.ProbeBudget = 10 * time.Minute })},
		{"-adapt=false", func(o *runOptions) { o.adapt = false }, want(func(c *arq.Config) { c.Adapt = false })},
		{"-window", func(o *runOptions) { o.window = 3 }, want(func(c *arq.Config) { c.Window = 3 })},
		// The interlock is the radio's and the host interface's; the link
		// layer's configuration has no field for it and must not grow a
		// difference from it.
		{"-monitor", func(o *runOptions) { o.monitor = true }, want(nil)},
	} {
		o := plain
		c.opts(&o)
		got, err := linkConfig(o, modem)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the link layer is configured\n%+v\nwant\n%+v", c.name, got, c.want)
		}
	}
	if d := arq.DefaultConfig(); d.MyCall != "" || d.Digipeat || d.AnswerProbes {
		t.Errorf("the link layer's own defaults already identify, relay or answer: %+v", d)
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
		lcfg, err := linkConfig(runOptions{call: "W1AW"}, modem)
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

	o := runOptions{call: "W1AW", adapt: true, probeBudget: 10 * time.Minute, answerProbes: true}
	got := hostConfig(bound, o, modem)
	if got.MyCall != "W1AW" || !got.AnswerProbes || got.ProbeBudget != 10*time.Minute || got.Monitor {
		t.Errorf("a station answering probes every 10 min as W1AW gave the host interface "+
			"mycall=%q answer_probes=%v budget=%s monitor=%v", got.MyCall, got.AnswerProbes, got.ProbeBudget, got.Monitor)
	}
	if got.Bind != bound.Bind || got.CommandPort != bound.CommandPort || got.DataPort != bound.DataPort {
		t.Errorf("the ports that were bound are not the ones served: %+v", got)
	}

	o = runOptions{call: "SM0ABC", adapt: true, probeBudget: probe.DefaultBudget, monitor: true}
	got = hostConfig(bound, o, modem)
	if got.MyCall != "SM0ABC" || got.AnswerProbes || got.ProbeBudget != probe.DefaultBudget || !got.Monitor {
		t.Errorf("a monitor station at the defaults as SM0ABC gave the host interface "+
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
}
