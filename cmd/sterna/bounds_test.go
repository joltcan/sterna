package main

import (
	"bytes"
	"flag"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/radio"
)

// defaultRadioFlags is radioFlags as an operator who passed nothing gets it.
func defaultRadioFlags(t *testing.T) radioFlags {
	t.Helper()
	var rf radioFlags
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rf.register(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	return rf
}

// A flag that bounds a keyup is refused outside what keeps the bound armed.
// Each refused value here was accepted before, and each one did something an
// operator would not have chosen: -txdelay -70s left the PTT guard at -5 s,
// which never arms; -txdelay 30m keyed half an hour of dead carrier ahead of
// every transmission with the guard grown to 31 minutes to allow it; and
// -max-transmit 0 left a VOX station with nothing in software to end a keyup.
func TestTransmitBoundsAreRefusedNotClamped(t *testing.T) {
	if err := func() error { rf := defaultRadioFlags(t); return rf.validate() }(); err != nil {
		t.Fatalf("the defaults are refused: %v", err)
	}
	for _, c := range []struct {
		name        string
		txDelay     time.Duration
		maxTransmit time.Duration
		refused     string // the flag the refusal must name, "" for accepted
	}{
		{"no delay", 0, time.Minute, ""},
		{"the longest lead the session itself may use", radio.MaxLeadTime, time.Minute, ""},
		{"a negative delay", -time.Nanosecond, time.Minute, "-txdelay"},
		{"a delay that disarms the guard", -70 * time.Second, time.Minute, "-txdelay"},
		{"a delay past any turnaround", radio.MaxLeadTime + time.Nanosecond, time.Minute, "-txdelay"},
		{"a misread unit", 500 * time.Second, time.Minute, "-txdelay"},
		{"a short cap", radio.DefaultTXDelay, time.Second, ""},
		{"the cap turned off", radio.DefaultTXDelay, 0, "-max-transmit"},
		{"a negative cap", radio.DefaultTXDelay, -time.Second, "-max-transmit"},
	} {
		rf := defaultRadioFlags(t)
		rf.txDelay, rf.maxTransmit = c.txDelay, c.maxTransmit
		err := rf.validate()
		switch {
		case c.refused == "" && err != nil:
			t.Errorf("%s (-txdelay %v -max-transmit %v) was refused: %v", c.name, c.txDelay, c.maxTransmit, err)
		case c.refused != "" && err == nil:
			t.Errorf("%s (-txdelay %v -max-transmit %v) was accepted", c.name, c.txDelay, c.maxTransmit)
		case c.refused != "" && !strings.Contains(err.Error(), c.refused):
			t.Errorf("%s: the refusal does not name %s: %v", c.name, c.refused, err)
		}
	}
}

// open refuses a bad configuration before it opens anything. The backend
// here does not exist, so an error that mentions it means a device was
// reached first; the waveform used to be built only after the PTT port was
// already open.
func TestOpenRefusesBeforeTouchingHardware(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		name string
		set  func(*radioFlags)
		want string
	}{
		{"an unknown profile", func(r *radioFlags) { r.ofdmProfile = "narrow" }, "unknown OFDM profile"},
		{"an unknown mode", func(r *radioFlags) { r.ofdmMode = "QAM1024-9/10" }, "modes:"},
		{"too many blocks", func(r *radioFlags) { r.ofdmBlocks = 129 }, "-blocks"},
		{"a frame past the cap", func(r *radioFlags) { r.ofdmBlocks, r.maxTransmit = 128, time.Second }, "lower -blocks"},
		{"a bad -txdelay", func(r *radioFlags) { r.txDelay = -time.Second }, "-txdelay"},
		{"no cap", func(r *radioFlags) { r.maxTransmit = 0 }, "-max-transmit"},
	} {
		rf := defaultRadioFlags(t)
		rf.backend = "no-such-backend"
		c.set(&rf)
		r, err := rf.open(logger, nil)
		if err == nil {
			r.Close()
			t.Fatalf("%s: opened", c.name)
		}
		if strings.Contains(err.Error(), "no-such-backend") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %q, want a refusal containing %q before the audio backend was tried",
				c.name, err, c.want)
		}
	}
}

// rx never opens the PTT device. Opening a serial port raises its control
// lines until they are cleared, which on an RTS-keyed interface is a key-up,
// and rx never transmits. A port that does not exist proves it: tx's open
// reaches the device and fails on it, rx's never looks.
func TestRxNeverOpensThePTTDevice(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	const spec = "serial:/dev/sterna-no-such-port:rts"

	tx := defaultRadioFlags(t)
	tx.backend, tx.pttSpec = "null", spec
	if r, err := tx.open(logger, nil); err == nil {
		r.Close()
		t.Fatal("a transmitting command opened a PTT port that does not exist")
	}

	rx := defaultRadioFlags(t)
	rx.backend, rx.pttSpec, rx.receiveOnly = "null", spec, true
	// A transmit setting rx's help calls unused is not judged either.
	rx.maxTransmit = 0
	r, err := rx.open(logger, nil)
	if err != nil {
		t.Fatalf("rx reached for the PTT device or judged a setting it does not use: %v", err)
	}
	defer r.Close()
	if !r.MonitorOnly() {
		t.Error("rx's radio would transmit if asked")
	}
}

// -monitor reaches the two places TNC.md's "structural guarantee" is made
// of: the PTT device is never opened, and the radio refuses every
// transmission at the one point all of them pass. The only test of a monitor
// station read its startup log, which says the same with either undone. The
// port that does not exist is the first half, as it is for rx above: a
// station started beside the modem that owns the PTT line must not reach
// for that line at all.
func TestMonitorNeverOpensThePTTDeviceAndCannotTransmit(t *testing.T) {
	rf := defaultRadioFlags(t)
	rf.backend, rf.pttSpec, rf.monitor = "null", "serial:/dev/sterna-no-such-port:rts", true
	r, err := rf.open(slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err != nil {
		t.Fatalf("a monitor station reached for the PTT device: %v", err)
	}
	defer r.Close()
	if !r.MonitorOnly() {
		t.Error("-monitor did not reach the radio's interlock: this station would transmit if asked")
	}
}

// open arms the PTT guard, and at the deadline its comment gives: the longest
// legal transmission, the lead ahead of it, and five seconds. validate is
// tested for refusing the values that would disarm it; nothing looked at
// what open then hands the guard, and a guard given zero never arms at all
// (ptt.Guarded.Key), which leaves a wedged Play holding the transmitter with
// nothing to release it. Read from the "radio ready" line, where the guard
// that was really built describes itself.
func TestOpenArmsThePTTGuardAboveTheLongestTransmission(t *testing.T) {
	for _, c := range []struct {
		maxTransmit, txDelay time.Duration
		want                 string
	}{
		{0, 0, "[guard 1m5.5s]\""}, // the defaults: 60 s and 500 ms
		{20 * time.Second, time.Second, "[guard 26s]\""},
		{20 * time.Second, 0, "[guard 25s]\""},
	} {
		rf := defaultRadioFlags(t)
		rf.backend = "null"
		if c.maxTransmit != 0 {
			rf.maxTransmit, rf.txDelay = c.maxTransmit, c.txDelay
		}
		var log bytes.Buffer
		r, err := rf.open(slog.New(slog.NewTextHandler(&log, nil)), nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
		if !strings.Contains(log.String(), c.want) {
			t.Errorf("-max-transmit %s -txdelay %s: want %s in the radio's startup line:\n%s",
				rf.maxTransmit, rf.txDelay, c.want, log.String())
		}
	}
}

// -txdelay reaches the radio. The default is held equal to the radio
// package's own, so a flag that was parsed and dropped changed nothing any
// test saw: the operator of a slow-keying handheld set a longer delay, the
// radio kept the default, and the front of every burst was still clipped.
func TestTXDelayFlagReachesTheRadio(t *testing.T) {
	for _, d := range []time.Duration{0, 1200 * time.Millisecond} {
		rf := defaultRadioFlags(t)
		rf.backend, rf.txDelay = "null", d
		r, err := rf.open(slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.LeadTime(); got != d {
			t.Errorf("-txdelay %s: the radio holds %s of carrier ahead of its audio", d, got)
		}
		r.Close()
	}
}
