// Command sterna is an open soundcard modem for amateur radio data.
//
// It presents the TNC-over-TCP interface that existing clients already speak,
// the dialect of Winlink Express, Pat, BPQ32 and VarAC. Pat has driven it
// unmodified over the air; the others speak the same dialect and have not
// been tried against it (docs/TNC.md).
//
// The subcommands are ordered by how you will actually bring a station up:
// check the audio path, check PTT, prove the link between two sound cards on a
// cable, then run the daemon for real.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"encoding/json"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/bench"
	"github.com/joltcan/sterna/internal/path"
	"github.com/joltcan/sterna/internal/probe"
	"github.com/joltcan/sterna/internal/ptt"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/internal/rig"
	"github.com/joltcan/sterna/internal/tnc"
	"github.com/joltcan/sterna/phy"
	"github.com/joltcan/sterna/phy/fsk"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// command is one subcommand. The table is the single source of truth: the
// usage text is generated from it and dispatch reads it, so a command cannot
// be documented without being reachable or reachable without being documented.
type command struct {
	name    string
	summary string
	run     func(args []string) error
}

var commands = []command{
	{"run", "run the modem and serve the TNC interface to a client", cmdRun},
	{"devices", "list the sound devices -in and -out accept", cmdDevices},
	{"levels", "live receive level meter, for setting a radio's audio by ear and eye", cmdLevels},
	{"tx", "transmit test frames (bring-up: pair with 'rx' at the other end)", cmdTX},
	{"rx", "receive and print frames (bring-up: pair with 'tx')", cmdRX},
	{"connect", "chat or send a file through a running modem, over the TNC interface", cmdConnect},
	{"ptt-test", "key the transmitter briefly into a dummy load to verify PTT wiring", cmdPTTTest},
	{"rig", "read frequency, mode and signal level from rigctld", cmdRig},
	{"eval", "measure the modem against the simulated channel and ratchet against a baseline", cmdEval},
	{"bench", "measure decode performance on this machine, no hardware needed", cmdBench},
	{"selftest", "modulate and demodulate in software, no hardware needed", cmdSelftest},
	{"version", "print the version", cmdVersion},
}

// lookup finds a subcommand by name.
func lookup(name string) (command, bool) {
	for _, c := range commands {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

// usage renders the help text from the command table.
func usage() string {
	var b strings.Builder
	b.WriteString("sterna — an open soundcard modem for amateur radio data\n\n")
	b.WriteString("usage: sterna <command> [flags]\n\ncommands:\n")
	width := 0
	for _, c := range commands {
		if len(c.name) > width {
			width = len(c.name)
		}
	}
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, c.name, c.summary)
	}
	b.WriteString("\nRun 'sterna <command> -h' for the flags of each command.\n")
	return b.String()
}

// cmdVersion names the build as well as the version. The architecture is here
// because a 64-bit ARM machine runs a 32-bit binary without complaint — it is
// simply a third slower — so "which build is this?" has to be answerable
// without deducing it from a benchmark.
func cmdVersion(args []string) error {
	fs := newFlagSet("version")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	fmt.Printf("sterna %s %s/%s%s\n", buildVersion(), runtime.GOOS, runtime.GOARCH, buildStamp())
	for _, note := range bench.BuildNotes() {
		fmt.Printf("note: %s\n", note)
	}
	// After everything else, and never on the first line: the contrib
	// harnesses print `version | head -1` as the build they ran (they
	// compare the two ends by checksum, not by this), so that line stays the
	// one that names the build.
	for _, line := range extensions.Report() {
		fmt.Println(line)
	}
	return nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage())
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		fmt.Print(usage())
		return
	}
	c, ok := lookup(cmd)
	if !ok {
		fmt.Fprintf(os.Stderr, "sterna: unknown command %q\n\n%s", cmd, usage())
		os.Exit(2)
	}
	err := c.run(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sterna: %v\n", err)
		if errors.Is(err, ptt.ErrTransmitterLost) {
			os.Exit(exitTransmitterLost)
		}
		os.Exit(1)
	}
}

// defaultMaxTransmit is -max-transmit's default, named because ptt-test holds
// its carrier to the same bound.
const defaultMaxTransmit = 60 * time.Second

// pttForms is the -ptt help of every command that transmits; ptt-test, which
// only keys, offers pttLineForms.
// Each serial example is paired with the interface it keys, because the line
// is not interchangeable: an AIOC keys on DTR with RTS held low and plain RTS
// leaves it unkeyed, while a Digirig's DTR pin is not connected at all. The
// help used to pair the AIOC's device with the Digirig's line, which an AIOC
// owner copying it got as a radio that never transmitted.
const pttForms = pttLineForms + " | none (VOX)"

// pttLineForms is the forms that key a line, which is all ptt-test can
// exercise: it sends no audio, so a VOX station has nothing there to key it.
const pttLineForms = "serial:/dev/ttyACM0:dtr-rts (AIOC) | serial:/dev/ttyUSB0:rts (Digirig) | " +
	"cm108:auto | rig[:host:port]"

// radioFlags collects the hardware options every on-air subcommand needs.
type radioFlags struct {
	backend     string
	capture     string
	playback    string
	pttSpec     string
	monitor     bool
	rigAddr     string
	rigStrict   bool
	txDelay     time.Duration
	ifGap       time.Duration
	txGainDB    float64
	maxTransmit time.Duration
	record      string
	waveform    string
	ofdmMode    string
	ofdmProfile string
	ofdmBlocks  int
	verbose     bool
	// receiveOnly is rx: it never transmits, so it never opens the PTT
	// device and its transmit settings bound nothing.
	receiveOnly bool
}

// deviceDefault says which device an unnamed -in (capture) or -out stands
// for. It differs by backend, and on the transmit side the difference goes out
// over the air: alsa and coreaudio look for the radio interface, while winmm,
// sox and alsa-exec take whatever the machine calls its default, which with a
// radio attached is usually the speakers. The README says this; the help said
// "playback device" and nothing else. The backend is named in the sentence so
// it stays true for an operator who reads it beside another -audio.
//
// Each sentence restates what the backend's own open does (resolveALSA,
// caPick, winmm's WAVE_MAPPER, the exec backends' missing -D and AUDIODEV,
// openWAV, openNull) and has to be changed with it.
func deviceDefault(backend string, capture bool) string {
	pick := func(in, out string) string {
		if capture {
			return in
		}
		return out
	}
	switch backend {
	case "alsa":
		return "alsa takes the card " + pick("-out", "-in") + " names, or with neither named " +
			"the only card that looks like a radio interface; it refuses to guess between " +
			"two, and with none takes the first card that can do 48 kHz 16-bit and warns"
	case "alsa-exec":
		return "alsa-exec takes ALSA's default device, as " + pick("arecord", "aplay") +
			" does with no -D, which is usually not the radio; name it"
	case "coreaudio":
		return "coreaudio takes the only device that looks like a radio interface, refuses " +
			"to guess between two, and with none takes this Mac's default " + pick("input", "output")
	case "null":
		return pick("null hears nothing", "null discards what is sent")
	case "sox":
		return "sox takes this machine's default " + pick("input", "output") +
			", which is usually not the radio; name it"
	case "wav":
		return pick("wav has nothing to read and cannot receive",
			"wav discards what is sent (and with -in off too, refuses to start)")
	case "winmm":
		return "winmm takes Windows' default " + pick("recording", "playback") +
			" device, which with a radio attached is usually not the radio; name it"
	default:
		return backend + " takes its own default"
	}
}

func (r *radioFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&r.backend, "audio", audio.DefaultBackend(),
		"audio backend: alsa (Linux), alsa-exec (Linux, via arecord/aplay), coreaudio (macOS), "+
			"winmm (Windows), sox, wav, null")
	fs.StringVar(&r.capture, "in", "", "capture device (ALSA: hw:0,0, a card name, or "+
		"plughw:CARD=Device,DEV=0; -audio wav: the recording to read); 'sterna devices' lists "+
		"the names; left off, "+deviceDefault(audio.DefaultBackend(), true))
	fs.StringVar(&r.playback, "out", "", "playback device (-audio wav: the file to write); "+
		"'sterna devices' lists the names; left off, "+deviceDefault(audio.DefaultBackend(), false))
	fs.StringVar(&r.pttSpec, "ptt", "none", "PTT: "+pttForms)
	// Read, not controlled: run looks at the radio once at startup and never
	// tunes it. Keying through rigctld is -ptt's business and takes its own
	// address, so this flag does not imply it.
	fs.StringVar(&r.rigAddr, "rig", "",
		"rigctld address, e.g. 127.0.0.1:4532. The radio's frequency and mode are read from it "+
			"at startup, to catch a radio that is not in FM; to key through rigctld as well, "+
			"use -ptt rig[:host:port]")
	fs.BoolVar(&r.monitor, "monitor", false,
		"receive only: transmission is disabled outright and the PTT device is never opened. "+
			"Use when another program owns this radio's PTT line")
	fs.BoolVar(&r.rigStrict, "rig-strict", false, "refuse to start if the radio is not ready (wrong mode, unreadable)")
	// Long enough for a cheap handheld to actually be transmitting before the
	// preamble starts.
	//
	// 150 ms was measured against an Anytone and works there. A Baofeng is
	// slower to key, and at 150 ms it took the front off every burst: the
	// receiving station heard carrier, decoded nothing at all — not even a
	// header, which is the robust part — and rate control walked the ladder to
	// the bottom looking for a fault that was not in the modulation. At 600 ms
	// the same link decoded. Baofengs are the commonest radio there is, so the
	// default has to clear them.
	//
	// It is not free: it is dead airtime on every key-up, about 9% on a
	// four-frame group. A station that knows its radio should trim it. Paying
	// that by default is the same trade as the anyradio profile — a default
	// that works everywhere beats a faster one that silently does not.
	fs.Float64Var(&r.txGainDB, "txgain", 0,
		"transmit audio gain in dB. 0 is a conservative -8 dBFS peak; a radio's "+
			"microphone input has its own limiter and often wants +6 or more, "+
			"especially on narrow FM where deviation is halved. Too much engages "+
			"the radio's limiter and distorts — if raising this stops helping, "+
			"come back down")
	fs.DurationVar(&r.ifGap, "ifgap", 0,
		"silence between frames inside one key-up; zero uses the built-in "+
			"default of 50 ms. It is pure airtime — the receiver decodes several "+
			"frames from one burst and needs no silence to tell them apart — so "+
			"raise it only for a radio whose AGC disagrees with that")
	// One number, shared with the radio package. See radio.DefaultTXDelay for
	// the measurements behind it and why none of them settles it; the help
	// text must not present as settled what that comment calls contaminated.
	fs.DurationVar(&r.txDelay, "txdelay", radio.DefaultTXDelay,
		"delay between keying the transmitter and sending audio, from 0 to "+
			radio.MaxLeadTime.String()+". It has to cover "+
			"two things, and the second is easy to forget: this radio's own ramp, "+
			"and the time the far end needs before it can hear — a closed squelch "+
			"has to open, and a receiver in battery-save is asleep until its next "+
			"wake, which is a quarter of a second on some handhelds. Too little "+
			"takes the front off every burst, and since the synchronisation symbol "+
			"is at the front, such a burst arrives loud and decodes as nothing. "+
			"It is also the most expensive setting here: every transmission pays "+
			"it and so does every acknowledgement, so a round trip is charged "+
			"twice. The default is the safe choice, not a measured optimum: the "+
			"end-to-end comparison that chose it ran over a link later found to "+
			"be badly asymmetric, and a clean one is still owed. If you measure "+
			"your own pair, prove both directions with contrib/link-asymmetry.sh "+
			"first, then use a real transfer (contrib/xfer-link.sh) — never a "+
			"count of one-way frames, which cannot see a turnaround — and turn "+
			"battery save OFF on both radios, which docs/FIELD-TEST.md requires "+
			"anyway. Nothing past "+radio.MaxLeadTime.String()+" is accepted: it "+
			"is unmodulated carrier on every keyup, which no radio's turnaround "+
			"needs. Set it for the common case: "+
			"when a far station keeps missing our answers to its calls, or our "+
			"acknowledgements of its data, sent at a rate it can demonstrably "+
			"hear — a radio slow to come back to receive after it transmits — "+
			"the session lengthens the delay for that station on its own, in "+
			"200 ms steps up to 2 s. It remembers the delay for the next call "+
			"until sterna restarts, and tries shorter again once replies have "+
			"been heard for a while. The extra delay counts against -max-transmit")
	fs.DurationVar(&r.maxTransmit, "max-transmit", defaultMaxTransmit,
		"longest single transmission; frame groups are trimmed to fit it. It must "+
			"be positive, and no value turns it off: on a VOX station (-ptt none) it is "+
			"the only thing in software that ends a keyup, and the PTT guard is sized "+
			"from it. Set the radio's own time-out timer as well, as the backstop if "+
			"this process dies keyed. "+
			"Lower it on a handheld: an HT's PA is rated for conversation duty, "+
			"not minutes of continuous data at full power")
	// The cost is in the help because the natural place to leave this on is a
	// gateway with an intermittent fault, where it grows until the machine
	// runs out of memory; see audio.NewRecorder for the figures.
	fs.StringVar(&r.record, "record", "",
		"save all captured audio to this WAV file on exit, for offline analysis. For test "+
			"runs only: the recording is held in memory until exit, about 5.5 MiB a minute "+
			"and 330 MiB an hour, and stops at 12 h 25 min, the most a WAV file can describe")
	// OFDM, on the profile a handheld can actually carry. Both defaults are
	// chosen for the same reason: the commonest station is somebody's HT with
	// a USB interface on its speaker and microphone jacks, and a modem that
	// needs two flags before it works on that is a modem most people will
	// conclude does not work.
	//
	// fsk1200 was the default while it was the only waveform that had been on
	// the air. It is a bring-up tool at roughly a tenth the throughput and
	// keeping it as the default meant every operator who did not read the
	// flags got the slow one.
	fs.StringVar(&r.waveform, "waveform", "ofdm",
		"waveform: ofdm (the real one) or fsk1200 (bring-up, ~1200 baud)")
	// A ceiling, not a promise: -adapt walks down from here and back up, and
	// this is the highest rung a station will ever transmit at. Above
	// QAM16-3/4 a session's data opens at QAM16-3/4 and climbs toward it
	// while its groups arrive clean (internal/arq's rater.begin).
	//
	// It was QPSK-1/2, which capped a link at 1592 bit/s on dataport and 1111
	// on anyradio however good the channel (SPEC.md's capacity tables) — six
	// of the ladder's eight rungs unreachable out of the box. Raising it used
	// to lose, because a step down kept the frame's size in bytes and
	// multiplied its airtime, so the walk-down cost more than the higher rung
	// earned. Now that frames follow the ladder it wins.
	//
	// QAM16-3/4 was chosen on 2026-08-09 by internal/link's
	// TestWhichCeilingShouldBeTheDefault (STERNA_CEILING_SWEEP=1), from a mean
	// goodput of 592 bit/s at QPSK-1/2 against 1350 at QAM16-3/4 over -3, 0,
	// 3, 9 and 15 dB, where 0 dB added no noise at all. Re-measured four times
	// on 2026-11-05 with the 0 dB point moved to 1 dB: one 2048-byte transfer
	// per ceiling at each point on the simulated channel, -adapt on, on the
	// dataport profile its stations are built with rather than the anyradio
	// default. In every run QAM16-3/4 had the highest mean over the five
	// points and no transfer failed. Across the four the means ran from 835
	// to 882 bit/s at a QPSK-1/2 ceiling, 1094 to 1136 at QPSK-3/4, 1224 to
	// 1375 at QAM16-3/4 and 927 to 1017 at QAM64-3/4.
	//
	// It is the means that decide, because one transfer a point is noisy, and
	// not only at the bottom of the range: QAM16-3/4 took 2, 3, 1 and 2 of the
	// five points in the four runs, -3 dB went three different ways, and
	// QAM16-3/4 at 3 dB gave 1683, 1615, 935 and 1680 bit/s.
	//
	// QAM16-3/4 rather than QAM64-3/4: it had the higher mean, it is the rung
	// the radios here actually reached over the air, and it leaves a shorter
	// way down when a path turns bad. A station that wants the top of the
	// ladder can still ask for it.
	fs.StringVar(&r.ofdmMode, "mode", "QAM16-3/4",
		"OFDM mode when -waveform ofdm, as a ceiling: -adapt walks down from it and back up, "+
			"and above QAM16-3/4 opens each session at QAM16-3/4 and climbs: "+
			strings.Join(ofdmModeNames(), ", "))
	// The microphone profile, because a profile is not negotiated and a
	// mismatch costs the whole link rather than some throughput: a receiver
	// matched-filters a sync symbol built from its own carriers and cannot
	// reach a foreign profile's header at all. So the default has to be the
	// one profile that works on every kind of hardware, and dataport is not it.
	//
	// DataPort held this position on the argument that it fits a microphone
	// path. Measured, it does not. Over the air on two handhelds it decoded 0
	// frames of 4 where this profile decoded 4, and in the simulator through a
	// modelled microphone path at both ends it decodes 0 of 8 at QAM16-1/2
	// while this one decodes 8. The cause is dispersion rather than
	// attenuation — a coupling network's high-pass corner spreads group delay
	// past the cyclic prefix — so it is not something a stronger signal fixes.
	//
	// It costs speed on hardware that could have carried dataport: for the
	// same data at the same mode dataport is 21-37% faster, the more the
	// longer the frame, because the four-symbol preamble is fixed.
	//
	// In the simulator it costs no sensitivity, although from 2026-09-05 this
	// said it cost about 2 dB and that dataport-wide gained a further 1. Those
	// figures came from a harness that scaled its noise against a stream
	// padded with half a second of silence either side of the burst, so the
	// shorter the burst the less noise it met — and the data-port profiles'
	// bursts are the shorter.
	//
	// Measured with the noise at the stated SNR against each burst's own
	// power, over 25 seeds in 0.5 dB steps, what the noise does between frames
	// decides the order. With it continuing between them, as through an open
	// squelch or a data port, the three tie: all deliver every 60-byte
	// QPSK-1/2 frame from 12.0 dB and agree to within half a decibel at 128
	// bytes and at QAM16-3/4, because the receiver's burst gate, which must see
	// a frame 13 dB over the noise it has learned, sets the floor for all of
	// them. With it only around the frame, as through a closed squelch, the
	// gate is not the limit, and anyradio needs no more than either: the same
	// as dataport at QPSK-1/2 and 1.5 to 2.0 dB less at QAM16-3/4, and 1.0 to
	// 3.5 dB less than dataport-wide. phy/ofdm/sensitivity_test.go has both
	// tables and the sweeps that measure them; no profile's floor has been
	// measured on a radio.
	//
	// None of that makes anyradio the wrong default. On the hardware it exists
	// for, dataport is not faster, it is unusable. A station with a data port
	// can still ask for dataport or dataport-wide, for the speed.
	fs.StringVar(&r.ofdmProfile, "profile", defaultOFDMProfile.Name(),
		"OFDM carrier profile when -waveform ofdm: "+strings.Join(ofdm.ProfileNames(), ", ")+". "+
			"anyradio spans 1.0-2.7 kHz and is the default because it is the one that works "+
			"through a handheld's speaker and microphone jacks, port or no port. dataport "+
			"spans 0.4-2.7 kHz "+
			"and is 21-37% faster (the more, the longer the frame), but only on a data "+
			"port: on a microphone path its lowest carriers sit where the coupling network "+
			"disperses them past the cyclic prefix, and it decoded 0 frames of 4 over the "+
			"air where anyradio decoded 4. "+
			"dataport-wide spans 0.4-5.0 kHz and needs the data port (the 9600 pin on the six-pin "+
			"mini-DIN) — roughly twice dataport's speed at the same mode, "+
			"but the transmitted signal is about "+
			"20 kHz wide, which does not fit IARU Region 1's 12.5 kHz 2 m channels at all. "+
			"In the simulator, with the noise continuing between frames as through an open "+
			"squelch or a data port, all three need the same SNR to within half a decibel, "+
			"because the receiver's burst gate sets the floor; with the noise only around "+
			"a frame, as through a closed squelch, anyradio needs no more than dataport and "+
			"dataport-wide the most, up to 3.5 dB over anyradio. "+
			"Both ends must be set the same: the profile is not negotiated, and a station "+
			"cannot hear a foreign profile at all, so a mismatch is a dead link rather than "+
			"a slow one")
	// The measured gain from long frames has moved twice, downwards both
	// times, and the help text should not promise the old figure. It read
	// ~2x on 2026-08-05, but most of that was long frames amortising the
	// retransmissions a broken receiver header path was causing; with that
	// fixed, twelve runs across both directions measure +18%, against ~8%
	// of pure airtime arithmetic plus fewer acknowledgement exchanges.
	fs.IntVar(&r.ofdmBlocks, "blocks", 0,
		"OFDM payload blocks of 32 bytes per frame (0 = the mode's default, ~1 s of airtime). "+
			"Long frames measured ~18% more goodput on a clean cable, and cost more on a "+
			"bad channel: a lost 2.4 s frame is 2.4 s to resend, and the PTT stays down "+
			"for the whole group. Leave it at the default unless the link is known good")
	fs.BoolVar(&r.verbose, "v", false, "verbose logging")
}

// ofdmModeNames lists the modes for the flag's help text, so a new mode in the
// table is offered without anyone remembering to update prose.
func ofdmModeNames() []string {
	out := make([]string, 0, len(ofdm.Modes))
	for _, m := range ofdm.Modes {
		out = append(out, m.Name)
	}
	return out
}

// buildModem turns the flags into a waveform: OFDM by default, on the profile
// and mode ceiling the flags name, or the fsk1200 bring-up waveform, which is
// kept for diagnosing the audio path (see the -waveform flag for why the
// default moved).
func (r *radioFlags) buildModem() (phy.Modem, error) {
	switch strings.ToLower(r.waveform) {
	case "fsk1200", "fsk":
		return fsk.New(), nil
	case "ofdm":
		prof, ok := ofdm.ProfileByName(r.ofdmProfile)
		if !ok {
			return nil, fmt.Errorf("unknown OFDM profile %q (profiles: %s)",
				r.ofdmProfile, strings.Join(ofdm.ProfileNames(), ", "))
		}
		w, err := ofdm.NewWaveformProfile(r.ofdmMode, prof)
		if err != nil {
			return nil, fmt.Errorf("%w (modes: %s)", err, strings.Join(ofdmModeNames(), ", "))
		}
		// The waveform has always been able to carry a longer frame; nothing
		// ever asked it to. Mode.Blocks() aims at one second of airtime, and
		// measurement puts the goodput optimum well past that — 339 B/s at 32
		// blocks against 247 at the default for QAM16-1/2 — because a longer
		// frame spreads the ~580 ms radio turnaround over more bytes.
		if r.ofdmBlocks > 0 {
			if r.ofdmBlocks > 128 {
				return nil, fmt.Errorf("-blocks %d is above the 128 blocks a 4095-octet frame occupies", r.ofdmBlocks)
			}
			w.SetPayloadBlocks(r.ofdmBlocks)
		}
		return w, nil
	default:
		return nil, fmt.Errorf("unknown waveform %q (want fsk1200 or ofdm)", r.waveform)
	}
}

// dataFrameOverhead is what a data frame costs on top of its payload, measured
// rather than assumed. It is more than wire.HeaderLen — Encode adds a trailer —
// and getting it from the encoder means a change to the frame format cannot
// silently push every transmission one byte over what the waveform can carry.
func dataFrameOverhead() int {
	empty, err := (&wire.Frame{Type: wire.TypeData, Version: wire.Version}).Encode()
	if err != nil {
		return wire.HeaderLen + 8 // unreachable; be conservative rather than wrong
	}
	return len(empty)
}

// validate refuses, before anything is opened, the values that would disarm a
// bound on transmission. Refused rather than clamped, as PROBEBUDGET is: a
// station running something other than what its operator typed has told them
// something untrue.
func (r *radioFlags) validate() error {
	// The PTT guard's deadline is -max-transmit plus this plus 5 s, and a
	// guard with no positive deadline is never armed, so a negative delay can
	// remove the backstop for a wedged Play; and every value is unmodulated
	// carrier the transmit cap does not count, so a long one is dead air on
	// every keyup with the guard growing to allow it.
	if r.txDelay < 0 || r.txDelay > radio.MaxLeadTime {
		return fmt.Errorf("-txdelay %s is outside 0..%s: a negative delay can leave the PTT guard "+
			"unarmed, and anything longer is unmodulated carrier on every keyup that no "+
			"radio's turnaround needs", r.txDelay, radio.MaxLeadTime)
	}
	// Zero used to mean "no software cap", which under VOX is no bound at all:
	// the guard can only release a keyer, and a VOX station has none to
	// release, so the cap on the modulated length is the only thing that ends
	// its keyup.
	if r.maxTransmit <= 0 {
		return fmt.Errorf("-max-transmit %s: the longest transmission must be a positive duration. "+
			"No value turns it off: on a VOX station it is the only thing in software that ends "+
			"a keyup. Lower it rather than remove it, and set the radio's own time-out timer "+
			"as the backstop", r.maxTransmit)
	}
	return nil
}

// closeRadio closes a command's radio and logs what closing it returns. The
// error that matters is a -record file that could not be written: the
// recorder writes it on Close, so a deferred Close that dropped the error
// lost the recording without a word, and a recording is made to be evidence.
// captureEnded is what a command whose audio capture has ended exits with,
// for rx and run alike.
//
// A WAV replay reaching the end of its file is the run finishing: nil. On any
// other backend nobody asked the capture to end: the interface was unplugged
// or its helper died, and a station that has stopped receiving must not exit
// with the status of one that was stopped. nil too where the capture has not
// ended, or ended because it was told to.
func captureEnded(r *radio.Radio, backend string) error {
	if err := r.CaptureErr(); err != nil && !strings.EqualFold(backend, "wav") {
		return fmt.Errorf("%w with nobody stopping it: the audio device is no longer "+
			"delivering samples (%s)", err, backend)
	}
	return nil
}

func closeRadio(r *radio.Radio, logger *slog.Logger) {
	if err := r.Close(); err != nil {
		logger.Error("closing the radio failed", "err", err)
	}
}

func (r *radioFlags) open(logger *slog.Logger, onPTT func(bool)) (*radio.Radio, error) {
	// Not judged for a receiver: a refusal there would be over a setting its
	// help says it does not use.
	if !r.receiveOnly {
		if err := r.validate(); err != nil {
			return nil, err
		}
	}
	// The waveform is built before any device is opened, so that a mistyped
	// -profile, -mode or -blocks is refused without the PTT port ever being
	// touched — it used to be refused after the keyer was already open.
	modem, err := r.buildModem()
	if err != nil {
		return nil, err
	}
	// A group of frames is trimmed to the transmit-time limit at send time,
	// but a single frame that cannot fit on its own has no smaller group to
	// fall back to — it would surface mid-session as a refused transmission
	// that reads like a dead link. Refuse it here, where the operator can
	// still change the configuration.
	if d := modem.FrameDuration(modem.MaxPayload()); d > r.maxTransmit && !r.receiveOnly {
		return nil, fmt.Errorf("one full frame is %s of airtime, over the %s single-transmission limit; lower -blocks",
			d.Round(time.Millisecond), r.maxTransmit)
	}
	dev, err := audio.Open(audio.Config{
		Backend:  r.backend,
		Capture:  r.capture,
		Playback: r.playback,
		// Without this the audio layer has nowhere to report an overrun, and
		// a sound card that drops samples looks exactly like a band that has
		// gone quiet.
		Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	if r.record != "" {
		dev = audio.NewRecorder(dev, r.record)
	}
	pttSpec := r.pttSpec
	if r.monitor || r.receiveOnly {
		// Opening the device would take the very port we are trying to leave
		// alone, so a monitor-only station never touches it. Nor does rx:
		// opening a serial port raises its control lines until they are
		// cleared, which on an RTS-keyed interface is a key-up, for a command
		// that never transmits.
		pttSpec = "none"
	}
	key, err := ptt.Open(pttSpec)
	if err != nil {
		dev.Close()
		return nil, err
	}
	// Never let a wedged modem hold the transmitter down. The guard sits a
	// margin above the longest legal transmission — it exists to catch a
	// modem that has stopped making progress, not to cut a long frame that is
	// still sending, which is what a fixed 30 s did the day -max-transmit
	// grew past it. validate has made both terms non-negative and the cap
	// positive, so this is always a deadline the guard arms; rx skips
	// validate, and has no keyer for a guard to release.
	guardAt := r.maxTransmit + r.txDelay + 5*time.Second
	guarded := ptt.NewGuarded(key, guardAt, func() {
		logger.Error("PTT guard tripped: transmitter was keyed too long and has been released")
	})

	// Ask the radio what it is actually set to before we rely on it. A rig left
	// in SSB will not decode an FM waveform at all, and from the modem's own
	// output that is indistinguishable from a dead band — so it is worth one
	// round trip at startup to turn a mystery into a sentence.
	if r.rigAddr != "" {
		ctl, rerr := rig.Dial(r.rigAddr)
		if rerr != nil {
			dev.Close()
			_ = key.Close()
			return nil, rerr
		}
		// Hung up, not closed: Close is the keyer's and releases PTT, and
		// this connection only reads. -rig may name a rigctld that another
		// program keys through, which is the case -monitor exists for.
		defer ctl.Hangup()
		st := ctl.Check(rig.ModeFM)
		if st.Frequency > 0 {
			logger.Info("radio", "control", ctl.String(),
				"frequency", fmt.Sprintf("%.4f MHz", float64(st.Frequency)/1e6),
				"mode", string(st.Mode))
		}
		for _, p := range st.Problems {
			if r.rigStrict {
				dev.Close()
				_ = key.Close()
				return nil, fmt.Errorf("radio not ready: %s (pass -rig-strict=false to continue anyway)", p)
			}
			logger.Warn("radio may not be ready", "problem", p)
		}
	}

	cfg := radio.DefaultConfig()
	cfg.TXDelay = r.txDelay
	if r.ifGap > 0 {
		cfg.InterFrameGap = r.ifGap
	}
	cfg.TXGainDB = r.txGainDB
	cfg.MaxTransmit = r.maxTransmit
	cfg.Monitor = r.monitor || r.receiveOnly
	if r.monitor && !r.receiveOnly {
		logger.Warn("MONITOR ONLY: this station will not transmit under any circumstances, " +
			"and has not opened a PTT device")
	}
	logger.Info("radio ready", "audio", dev.String(), "ptt", guarded.String(),
		"waveform", modem.Name(), "max_payload", modem.MaxPayload(),
		"frame_airtime", modem.FrameDuration(modem.MaxPayload()).Round(time.Millisecond))
	rad := radio.New(cfg, dev, guarded, modem, onPTT)
	rad.SetLogger(logger)
	return rad, nil
}

func (r *radioFlags) logger() *slog.Logger {
	level := slog.LevelInfo
	if r.verbose {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(operatorStderr, &slog.HandlerOptions{Level: level}))
}

// signalContext is cancelled by anything that asks the process to stop, so
// that stopping always runs the orderly shutdown that unkeys. Go's default for
// these signals is to exit on the spot, deferred calls and all skipped, and a
// CM108 GPIO or a rigctld PTT stays exactly where it was last set once nothing
// is left to release it.
//
// A lost ssh session is the case that matters, because a station run in the
// foreground over ssh is what a newcomer does, and it is a hangup either way:
// SIGHUP on a pty, or, without one, a stderr whose reader has gone. SIGHUP is
// caught only when it is not already ignored, so `nohup sterna run` still
// survives a logout as it always has — Notify would otherwise un-ignore it,
// and nohup puts output bound for a terminal in a file, which never loses its
// reader. A lost reader is noticed by the first write that finds it gone
// (operatorGone), and stops the process as SIGHUP does. SIGPIPE itself is
// ignored, so that write, and the shutdown's own log lines after it, fail
// with EPIPE instead of killing the process before it has unkeyed. It is
// ignored rather than caught because once SIGPIPE is notified it arrives for
// every descriptor, not only stderr, so a TNC client vanishing mid-write
// would stop the modem.
//
// The returned func also unregisters the signals, which returns them to
// Go's default of exiting on the spot. It belongs in a defer and nowhere
// else: a caller that wants to cancel early derives a context of its own.
func signalContext() (context.Context, context.CancelFunc) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	signal.Ignore(syscall.SIGPIPE)
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), sigs...)
	ctx, cancel := context.WithCancel(sigCtx)
	go func() {
		select {
		case <-operatorGone.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(); stopSignals() }
}

// checkProbeBudget enforces for the operator's -probe-budget the range the
// TNC's PROBEBUDGET enforces for a client, with the same error. NewResponder
// takes a configured budget as given, replacing only zero or less, silently,
// with the default, so -probe-budget 1ms used to start and answer forged
// probes from fresh callsigns as fast as they came, -probe-budget 0s logged
// budget=0s while 60 s was in force, and 48h passed the 24 h ceiling. The
// worst-case duty cycle quoted for an unattended responder is computed
// against the floor.
func checkProbeBudget(d time.Duration) error {
	if d < probe.MinBudget || d > probe.MaxBudget {
		return fmt.Errorf("-probe-budget: %w", &probe.BudgetError{Asked: d})
	}
	return nil
}

// runOptions is what run's own flags decide, gathered by runFlags so that the
// link layer's configuration and the host interface's are built in one place
// each, from the same values, where a test can read what a command line
// comes to.
type runOptions struct {
	call         string // from stationCall: checked and upper-cased
	bind         string
	port         int  // the command port; the data port is the next
	kiss         bool // the KISS port, two after the command port
	listen       bool
	probeCall    string
	window       int
	adapt        bool
	monitor      bool
	answerProbes bool
	digipeat     bool
	probeBudget  time.Duration
}

// linkConfig is the link layer's configuration for a run: the defaults, the
// station's callsign, what the flags chose, and the payload the waveform in
// use can carry.
func linkConfig(o runOptions, modem phy.Modem) (arq.Config, error) {
	lcfg := arq.DefaultConfig()
	lcfg.MyCall = o.call
	// Ask the waveform how much it can carry rather than assuming.
	//
	// This used to be hardcoded to 128 bytes, which is a property of the
	// bring-up FSK modem and not of the link layer: two USB sound cards differ
	// by a couple of hundred ppm, and that waveform holds its symbol phase for
	// a whole frame instead of tracking drift, so its budget runs out after
	// about a second. OFDM tracks drift with pilots and carries far more, so a
	// constant here would have thrown most of it away.
	// Leave room for the frame the payload travels inside.
	//
	// Setting this to the modem's own maximum is off by exactly the header:
	// the link layer wraps each payload in a wire frame, so a payload of
	// MaxPayload() becomes a PDU the waveform cannot carry and every single
	// send fails with "payload too large" — silently, from the operator's
	// side, as a transfer that never progresses. Found on hardware; the FSK
	// path hid it because its cap was a hardcoded 128 with headroom to spare.
	lcfg.MaxPayload = modem.MaxPayload() - dataFrameOverhead()
	if o.window > 0 {
		lcfg.Window = o.window
	}
	lcfg.Adapt = o.adapt
	lcfg.AnswerProbes = o.answerProbes
	lcfg.Digipeat = o.digipeat
	lcfg.ProbeBudget = o.probeBudget
	if lcfg.MaxPayload < 1 {
		return lcfg, fmt.Errorf("waveform %s carries %d bytes, too little for a frame header",
			modem.Name(), modem.MaxPayload())
	}
	return lcfg, nil
}

// hostConfig completes the host interface's configuration for a run, given
// the one its ports were bound from: what the station is, what a client may
// change and has to get back when it goes, and what the waveform says of
// itself.
func hostConfig(tcfg tnc.Config, o runOptions, modem phy.Modem) tnc.Config {
	// Clients parse this reply positionally: a mode token is expected before
	// the version number. It still names this software honestly — nothing here
	// claims to be another mode.
	tcfg.MyCall = o.call
	tcfg.AnswerProbes, tcfg.ProbeBudget = o.answerProbes, o.probeBudget
	tcfg.Version = "sterna FM " + buildVersion()
	tcfg.Monitor = o.monitor
	// The NARROW/WIDE token has to describe what is going on the air, so it is
	// read off the modem rather than off the flag that built it: a waveform
	// with no wide profile does not implement this and correctly falls through
	// to narrow. Asserting a capability interface on the modem follows the
	// same pattern as arq.ModeStepper, and keeps phy.Modem free of a method
	// that only an FM waveform can answer.
	if bw, ok := modem.(interface{ Bandwidth() string }); ok {
		tcfg.Bandwidth = bw.Bandwidth()
	}
	// Read off the modem for the same reason, for the hint a failed call
	// logs: -profile names a profile even when -waveform fsk1200 has none.
	if w, ok := modem.(*ofdm.Waveform); ok {
		tcfg.Profile = w.Profile().Name()
	}
	return tcfg
}

// warnOfHeadroom says so at startup when this machine's own measurement shows
// it short of what the waveform in use needs. A waveform never measured is
// passed over: the record may predate it, or hold one waveform only.
func warnOfHeadroom(logger *slog.Logger, c bench.Capability, waveform string) {
	rtf, measured := c.Waveforms[waveform]
	switch {
	case !measured || c.Sustains(waveform):
	case rtf < bench.MinRealTimeFactor:
		logger.Warn("this machine measured below the decode headroom this waveform needs; "+
			"expect missed frames under load",
			"real_time_factor", fmt.Sprintf("%.1fx", rtf),
			"minimum", fmt.Sprintf("%.0fx", bench.MinRealTimeFactor))
	default:
		// Fast and not sustainable: a frame failed to decode when it was
		// measured. Judged on the factor alone, as this was, the station
		// that could not receive its own waveform started without a word.
		logger.Warn("a frame of this waveform failed to decode when this machine was measured; "+
			"run 'sterna bench' again, and expect missed frames until it passes",
			"waveform", waveform)
	}
}

// runFlags reads run's command line: the radio's flags and run's own, the
// refusals that need nothing opened to judge, and the callsign checked. It
// opens and binds nothing, so what a command line comes to can be read
// without starting a station.
func runFlags(args []string) (radioFlags, runOptions, error) {
	fs := newFlagSet("run")
	var rf radioFlags
	rf.register(fs)
	mycall := fs.String("mycall", "", "your callsign (required)")
	bind := fs.String("bind", "127.0.0.1", "address for the TNC ports; leave on loopback unless you understand the risk")
	exposeTNC := fs.Bool("expose-tnc", false,
		"permit -bind to a non-loopback address. The host interface has no "+
			"authentication: anything that reaches it can key the transmitter")
	port := fs.Int("port", 8300, "command port (the data port is this plus one)")
	kissPort := fs.Bool("kiss", false,
		"also serve a KISS port, at the command port plus two (8302). It carries KISS data "+
			"frames between sterna stations only: on the air they are not AX.25")
	// Answering by default, because a modem that cannot be called is not doing
	// anything. Not listening was a silent state with no feedback: the caller
	// hears a refusal it cannot distinguish from a dead radio, and the station
	// itself looks perfectly healthy. A client that wants the other behaviour
	// says LISTEN OFF, which is the dialect's own way of saying it, and the
	// station still identifies and still obeys carrier sense either way.
	//
	// Not listening is not silence, and the help must not say it is: every
	// CONNECT addressed to this station is answered with a refusal, which is a
	// keyup, so that the caller stops retrying. An operator choosing this to
	// keep an unattended station off the air would otherwise find it keying.
	listen := fs.Bool("listen", true, "answer incoming connections at startup. "+
		"-listen=false refuses them until a client sends LISTEN ON, and the refusal "+
		"is a short transmission, so that the caller stops retrying: at most ten "+
		"seconds of them at once and one second in twenty after that. Only -monitor "+
		"keeps the transmitter silent")
	// A window is only free if the far end can demodulate the whole group as
	// fast as it arrives. A station with little decode headroom overruns its
	// capture buffer partway through a long group and loses all of it, so this
	// has to be reducible without rebuilding.
	window := fs.Int("window", 0, "frames per transmission before waiting for an acknowledgement (0 = default)")
	// On by default since the bench trial of 2026-08-07. Five runs: with a
	// ceiling the channel could carry, adapt cost nothing (242 and 119 B/s,
	// inside the no-adapt variance); with a ceiling it could not, it roughly
	// doubled goodput (125 and 142 against 61). The failure it prevents is
	// the expensive one — a mode the far end cannot demodulate loses every
	// retry having moved no bytes at all.
	adapt := fs.Bool("adapt", true,
		"walk the OFDM mode ladder on retry statistics: down when first-try frame success "+
			"drops under ~85% or a transmission draws no reply, back up after a clean run. "+
			"-mode is the ceiling, not the promise; -adapt=false pins it")
	digipeat := fs.Bool("digipeat", false,
		"relay frames that name this station as the next hop of a route. Off by "+
			"default, and it is not a small switch: a digipeater keys YOUR "+
			"transmitter to carry somebody else's contact, so your licence, your "+
			"identification and your responsibility cover every frame it repeats. "+
			"Carrier sense and the transmit guard apply unchanged, and whatever it "+
			"repeats is followed by its own identification within ten minutes, "+
			"in a session of its own or not. It repeats calls and sessions and "+
			"nothing else, and gives them ten minutes of transmitting at once and "+
			"one second in ten after that")
	// Off by default, and this is the one default in the probe exchange worth
	// arguing about. A probe responder transmits unattended, indefinitely, to
	// anyone who learns the callsign; every other layer of the rate limit is
	// worth less than the operator having chosen this one, and explicit opt-in
	// costs one flag.
	answerProbes := fs.Bool("answer-probes", false,
		"answer path probes from other stations. This station will then transmit a "+
			"measurement, unattended, to any station that names it — rate limited, but "+
			"to anyone. Off unless you say so")
	probeBudget := fs.Duration("probe-budget", probe.DefaultBudget,
		"shortest interval between probe answers, across all callers, from "+
			probe.MinBudget.String()+" to "+probe.MaxBudget.String()+
			" (refused outside that, as the PROBEBUDGET command is). At the default "+
			"one answer per minute the responder's duty cycle is about 1.6%")
	probeCall := fs.String("probe", "",
		"probe one station at startup and print what it heard: a measurement of this "+
			"station's own transmit path, which no receiver here can make of itself")
	if err := parseFlags(fs, args); err != nil {
		return rf, runOptions{}, err
	}
	// The host interface authenticates nothing — by design, because the
	// clients this dialect exists for cannot speak a handshake we invent —
	// so reaching it is the same as holding the microphone. Loopback keeps
	// it to this machine, though not to the operator alone: every local
	// program can reach it, and so can a web page if the browser allows it,
	// which is why the command port closes a connection that speaks HTTP.
	// An unattended node is exactly where a hurried "just bind it to the LAN"
	// gets typed and forgotten for six months. Refuse it unless the operator
	// says the words, and point at the answer that actually works: every
	// machine this has ever run on already has ssh.
	//
	// The tunnel forwards every port the station will serve: both, and the
	// KISS port with -kiss. It used to forward the command port
	// alone, which every client needs the data port beside, so the safe
	// answer followed as printed broke every client and pushed the operator
	// back towards -expose-tnc.
	if !tnc.IsLoopbackBind(*bind) && !*exposeTNC {
		tunnel := fmt.Sprintf("ssh -L %d:127.0.0.1:%d -L %d:127.0.0.1:%d", *port, *port, *port+1, *port+1)
		if *kissPort {
			tunnel += fmt.Sprintf(" -L %d:127.0.0.1:%d", *port+2, *port+2)
		}
		return rf, runOptions{}, fmt.Errorf("-bind %s puts the TNC ports on a network, and they have no "+
			"authentication: anything that can reach them can key your transmitter. "+
			"Prefer an ssh tunnel (%s user@station), or pass "+
			"-expose-tnc if the network is genuinely trusted", *bind, tunnel)
	}
	call, err := stationCall(*mycall)
	if err != nil {
		return rf, runOptions{}, err
	}
	// Checked whether or not -answer-probes is set, because a client can turn
	// answering on later.
	if err := checkProbeBudget(*probeBudget); err != nil {
		return rf, runOptions{}, err
	}
	return rf, runOptions{
		call: call, bind: *bind, port: *port, kiss: *kissPort, listen: *listen, probeCall: *probeCall,
		window: *window, adapt: *adapt, monitor: rf.monitor,
		answerProbes: *answerProbes, digipeat: *digipeat, probeBudget: *probeBudget,
	}, nil
}

// listenConfig is where the host interface listens, as the command line said:
// the part of its configuration that is known before the radio is opened,
// which is all Listen needs. A function of its own so that a test can hold
// each flag to reaching it: -kiss parsed and then not passed on would be a
// station that says nothing and serves no KISS port.
func listenConfig(opts runOptions) tnc.Config {
	tcfg := tnc.DefaultConfig()
	tcfg.Bind, tcfg.CommandPort, tcfg.DataPort = opts.bind, opts.port, opts.port+1
	tcfg.KISS = opts.kiss
	return tcfg
}

func cmdRun(args []string) error {
	rf, opts, err := runFlags(args)
	if err != nil {
		return err
	}
	call := opts.call
	// The TNC ports are bound before the radio is opened, so a port another
	// program holds stops the start here, with nothing touched: see tnc.Listen.
	tcfg := listenConfig(opts)
	ports, err := tnc.Listen(tcfg)
	if err != nil {
		return err
	}
	defer ports.Close()

	logger := rf.logger()
	if doubt := callsignDoubt(call); doubt != "" {
		logger.Warn(doubt, "mycall", call)
	}
	sigCtx, stopSignals := signalContext()
	defer stopSignals()

	// Written once, below, before the radio starts the goroutines whose
	// callbacks read it; see the r.Start call for why that order matters.
	var server *tnc.Server
	r, err := rf.open(logger, func(on bool) {
		if server != nil {
			server.SetPTT(on)
		}
	})
	if err != nil {
		return err
	}
	defer closeRadio(r, logger)
	// The station runs on a context of its own: a stop signal reaches it
	// only after the transmission in progress has been cut, and a
	// transmitter that cannot be released ends it too. See stationContext.
	//
	// The host interface failing stops the station as well. It cancels this
	// context and not the signal one, whose stop would also hand the signals
	// back to Go's default: the shutdown that follows, DISC and all, could
	// then be cut short by a Ctrl-C with nothing unkeyed.
	ctx, cancelCause := stationContext(sigCtx, r, logger)
	cancel := func() { cancelCause(nil) }
	defer cancel()
	// Channel-occupancy transitions are forwarded to the client, which uses
	// them to decide when it may ask us to transmit.
	r.SetBusyHandler(func(busy bool) {
		if server != nil {
			server.SetBusy(busy)
		}
	})

	lcfg, err := linkConfig(opts, r.Modem())
	if err != nil {
		return err
	}
	sess, err := arq.New(lcfg, r)
	if err != nil {
		return err
	}
	sess.SetLogger(logger)
	// A monitor-only station answers nothing, so it does not listen either.
	// Listening, it announced every call addressed to it to the client as
	// PENDING and withdrew it with CANCELPENDING once the interlock refused the
	// answer, for calls the TNC tells that client it cannot take, and its
	// startup line said listen=true.
	answering := opts.listen && !rf.monitor
	sess.SetListen(answering)

	tcfg = hostConfig(tcfg, opts, r.Modem())
	server = tnc.New(tcfg, sess, logger)
	// SN, BITRATE and PATH read the radio's own measurements directly rather
	// than taking a round trip through the session.
	server.SetPathSource(r)

	// Started only now that server is set. The busy and PTT callbacks read
	// it from the capture goroutine Start launches, and the first busy edge
	// comes with the first chunk of audio, while the squelch is still
	// learning: started earlier, as it was, that read raced this function's
	// write of server, unsynchronised. Nothing above needs a started radio.
	//
	// The radio listens on a context the stop signal does not cancel. The
	// session still transmits after that signal, a DISC to a connected peer
	// on its way out, and carrier sense reads the squelch the capture loop
	// keeps: stopped with the signal, it would judge that frame on whatever
	// the channel was doing at the moment of the interrupt. It stops when
	// run returns.
	listening, stopListening := context.WithCancel(context.WithoutCancel(ctx))
	defer stopListening()
	if err := r.Start(listening); err != nil {
		return err
	}

	// A host interface that stops ends the run with its error, so a
	// supervisor sees a failure and restarts the station rather than a clean
	// exit from a modem nobody can reach.
	hostErr := make(chan error, 1)
	go func() {
		if err := server.Serve(ctx, ports); err != nil {
			logger.Error("host interface stopped", "err", err)
			hostErr <- err
			cancel()
		}
	}()

	if capability, ok := bench.Load(); ok {
		warnOfHeadroom(logger, capability, r.Modem().Name())
	} else {
		logger.Debug("no capability measurement cached; run 'sterna bench' to measure this machine")
	}

	// Every start says what the build holds, so a log sent with a problem
	// report answers it without anyone running `version` on that machine.
	logger.Info(strings.Join(extensions.Report(), "; "))
	// Read back from the session, not from the flags: this is the line an
	// operator checks an unattended station against, and built from the
	// flags it agreed with them whatever the session had then been given,
	// a relay switched on by a slip above included.
	standing := sess.Standing()
	logger.Info("modem running", "mycall", standing.MyCall, "listen", standing.Listening,
		"answer_probes", standing.AnswerProbes, "digipeat", standing.Digipeat)
	// The warning is about what this station will transmit, and under the
	// monitor interlock it transmits nothing; saying otherwise is a startup
	// log claiming a capability the interlock has removed.
	switch {
	case rf.monitor && (opts.answerProbes || opts.digipeat):
		logger.Info("monitor only: -answer-probes and -digipeat have no effect here, " +
			"because the monitor interlock refuses every answer and every relay")
	case opts.answerProbes:
		logger.Warn("answering probes: this station will transmit a measurement to any "+
			"station that names it, at most one answer per interval",
			"budget", opts.probeBudget)
	}
	if call := strings.TrimSpace(opts.probeCall); call != "" {
		go runProbe(logger, sess, call, rf.ofdmProfile)
	}
	// The same path report `rx` prints. A station left running is where a
	// receive-path problem actually bites, and the one command an operator
	// leaves up all day must say something truthful about its own path.
	go reportPath(ctx, logger, r, nil)
	err = sess.Run(ctx)
	printPathChart(r, nil) // once more on the way out, per the design
	// The link layer stops when its receiver does, and says so in its own
	// terms: "arq: receiver stopped". That named the wrong layer for the one
	// thing that ends a running station this way, the audio capture ending
	// under it, and said the same for a sound card that was unplugged as for
	// a recording played to its end.
	if errors.Is(err, arq.ErrReceiverStopped) && r.CaptureErr() != nil {
		if err = captureEnded(r, rf.backend); err == nil {
			// The end of a file is the run finishing, as it is for rx: exit
			// status 0, and a line saying why the station stopped.
			logger.Info("stopped: the audio file ended", "in", rf.capture)
		}
	}
	select {
	case herr := <-hostErr:
		if err == nil {
			err = herr
		}
	default:
	}
	return stopReason(ctx, r, err)
}

// runProbe asks one station to measure this station's transmit path, and
// prints what it heard.
//
// This is the only instrument in the tree that can see the operator's own
// transmitter: a passive receiver is structurally blind to it, which is how the
// 2026-08-08 fault stayed invisible to the station that owned it, in its own
// receiver, its own level meter and its own peak reading.
func runProbe(logger *slog.Logger, sess *arq.Session, call, profile string) {
	fmt.Fprintf(operatorStderr, "\nprobing %s at BPSK-1/2, waiting up to %s\n",
		asciiUpper(call), probe.HardDeadline)
	out, err := sess.Probe(call)
	if err != nil {
		// The ambiguity is real and is not papered over: a probe can only be
		// heard by a station running the same carrier profile, so a station on
		// another one, and a station that is not there, look exactly alike.
		fmt.Fprintf(operatorStderr,
			"\nno answer from %s after %s (%d attempts, %d octets each)\n"+
				"  %v\n\n"+
				"  A probe can only be heard by a station running the same profile as you\n"+
				"  (%s). If that station runs another one, or if %s is the thing that is\n"+
				"  broken here, this looks exactly like nobody being there.\n"+
				"  Try: sterna run -profile <other> -probe %s\n\n",
			asciiUpper(call), out.Elapsed.Truncate(100*time.Millisecond),
			out.Attempts, out.PingBytes, err, profile, profile, asciiUpper(call))
		logger.Info("probe failed", "call", call, "attempts", out.Attempts, "err", err)
		return
	}
	printProbeAnswer(operatorStderr, call, out)
}

// printProbeAnswer is what runProbe tells the operator about an answer.
func printProbeAnswer(w io.Writer, call string, out arq.ProbeOutcome) {
	m := out.M
	fmt.Fprintf(w, "\n%s answered after %s (%s of that waiting for the channel)\n",
		asciiUpper(call), out.Elapsed.Truncate(100*time.Millisecond),
		m.ChannelWait.Truncate(100*time.Millisecond))
	// Everything on this line is a number that was range-checked on decode or a
	// token compiled into this build. The callsign is the one the operator
	// typed, not one echoed back off the air.
	fmt.Fprintf(w, "%s heard you: %s, SNR %.1f dB in-band (%.1f wideband)\n",
		asciiUpper(call), m.ModeName(),
		m.SNRdB, m.SNRdB-path.WidebandGapDB(m.CarHi-m.CarLo+1))
	if out.Rep.Frames == 0 {
		// The measurement decoded but carried no level curve, so there is no
		// discriminator between the two edge verdicts and no chart to draw. A
		// flat curve invented to fill the gap would answer GROUP DELAY to every
		// question.
		//
		// The two converter levels are not part of the curve and were measured
		// all the same: the far station's rides in the answer's scalars and
		// this station's was read as the answer arrived. They are the lines
		// the shaped report would have printed, and the comparison between
		// them (path.LevelGapDB) is the one thing a probe sees that neither
		// station sees alone, so an answer that lost its curve to a small
		// frame must not lose that too.
		fmt.Fprint(w, path.LevelsText(path.Report{InputPeak: m.InputPeak, ReturnPeak: out.ReturnPeak},
			asciiUpper(call)))
		fmt.Fprint(w, "\n  no per-carrier shape in that answer: it carried the "+
			"scalars only, so there is nothing to classify\n\n")
		return
	}
	fmt.Fprint(w, "\n"+path.Render(out.Rep, asciiUpper(call), 0)+"\n")
}

// reportPath is the sounding-aware replacement for the old periodic level
// report, in both `rx` and `run`. Replaced, not supplemented: a level report
// left standing beside a quality report is a level report the operator reads
// first, and on the 2026-08-08 fault — bottom carriers 10 dB hot and unusable
// — it is the display that points the wrong way. Level questions that remain
// (clipping, dead audio) belong to `sterna levels`, which is scoped to
// exactly those claims.
//
// Two lines survive from the old report, both load-bearing for the test
// harness (see contrib/bench-link.sh): while the squelch is learning, the
// "receive level ... still learning" line, and one final "receive level" line
// when it becomes ready — the squelch treats an unmeasured floor as busy, so
// a script that transmits before that line appears is blocked by its own
// carrier sense. After that the periodic line is the path heartbeat, and no
// per-carrier or per-band level is ever printed without the quality figure
// beside it.
func reportPath(ctx context.Context, logger *slog.Logger, r *radio.Radio, from func() string) {
	const chartEvery = 10 // frames between unprompted full charts
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	ready := false
	frames, chartedAt := 0, 0
	lastVerdict := path.VerdictNone
	var deaf deafWatch
	// Which stations contributed to the shape currently in the window. The
	// accumulator does not segregate by sender — a sounding is a physical-
	// layer measurement taken before any callsign is parsed — so a chart
	// labelled with one callsign while the window holds frames from several
	// would attribute one station's path to another. On a two-station bench
	// that never shows; on a net it is a confident wrong answer, which is the
	// analytic form of the failure this project refuses everywhere else.
	// Until Stage C pairs each frame with its own sounding, the honest label
	// is what the window actually contains.
	var contributors []string
	seen := func(call string) string {
		if call != "" && (len(contributors) == 0 || contributors[len(contributors)-1] != call) {
			contributors = append(contributors, call)
		}
		if n := len(contributors); n > 1 {
			// Keep only as many as the window can still hold.
			return fmt.Sprintf("%d stations, blended", n)
		} else if n == 1 {
			return contributors[0]
		}
		return ""
	}
	for {
		select {
		case <-ctx.Done():
			return
		case snd := <-r.Soundings():
			if snd.Stage == phy.StageAcquired {
				// Level only, nothing validated by any CRC: not worth a line,
				// and never worth a number that could be read as a measurement.
				continue
			}
			frames++
			logger.Info("frame quality", soundingFields(frames, snd)...)
			rep, ok := r.LatestPath()
			if !ok {
				continue
			}
			// The full chart appears on a verdict change, every chartEvery
			// frames, and once on the way out — not per frame, because fifty
			// carrier rows per frame would bury the log they diagnose.
			if rep.Verdict != lastVerdict || frames-chartedAt >= chartEvery {
				lastVerdict, chartedAt = rep.Verdict, frames
				label := ""
				if from != nil {
					label = seen(from())
				}
				printPathChart(r, func() string { return label })
			}
			if frames-chartedAt == 0 {
				// A fresh chart starts a fresh attribution window.
				contributors = contributors[:0]
			}
		case <-ticker.C:
			if !ready {
				peak := r.PeakLevel()
				floor, threshold, ok := r.Squelch()
				if !ok {
					logger.Info("receive level",
						"peak", fmt.Sprintf("%.1f dBFS", dbfs(peak)),
						"now", fmt.Sprintf("%.1f dBFS", dbfs(r.Level())),
						"note", "still learning the noise floor; treating the channel as busy")
					continue
				}
				ready = true
				logger.Info("receive level",
					"peak", fmt.Sprintf("%.1f dBFS", dbfs(peak)),
					"now", fmt.Sprintf("%.1f dBFS", dbfs(r.Level())),
					"noise_floor", fmt.Sprintf("%.1f dBFS", dbfs(floor)),
					"busy_above", fmt.Sprintf("%.1f dBFS", dbfs(threshold)),
					"busy", r.Busy())
				continue
			}
			// The heartbeat. Zero frames is reported as zero frames — no
			// number here is ever derived from noise to fill a field.
			//
			// The peak level rides along with it, and that is not decoration.
			// Once the floor was learned this line replaced the level meter
			// entirely, so a station that stopped hearing anything reported
			// only a frame counter that had stopped moving — which is equally
			// consistent with a quiet channel, a deaf receiver and a dead
			// capture thread. Measured on the bench 2026-08-16: an answering
			// station went deaf for 30 to 50 seconds at a time after
			// transmitting, and nothing in the log could say whether audio was
			// still arriving. A level beside the counter separates those on
			// sight: digital silence is a capture that has stopped, and hiss
			// with no frames is a radio or a demodulator problem.
			//
			// It is also the project's own oldest lesson, relearnt: measure
			// the receive level before believing anything about decode
			// failures.
			// The gate's own view rides along too, for the same reason and
			// with the same job: a level says audio is arriving, and "bursts"
			// says whether the gate agreed it was signal. Between them a
			// receiver that hears nothing, one whose floor is wrong, and one
			// that cannot acquire what it gated are three different lines
			// rather than one.
			peak := r.PeakLevel()
			fields := []any{"peak", fmt.Sprintf("%.1f dBFS", dbfs(peak))}
			gateMargin := math.NaN()
			if bursts, floor, learned, ok := r.GateState(); ok {
				fields = append(fields, "bursts", bursts)
				// How many of those the departure gate alone took: an open
				// squelch's hiss fallen away under a carrier, with nothing in
				// them standing out above the hiss. above_gate says nothing
				// about them — the peak it is read from is the hiss — and
				// without this beside it a thin or negative margin reads as a
				// weak signal. The name
				// must not end in "bursts": contrib/xfer-link.sh greps
				// 'bursts=[0-9]*' and takes the last match.
				if q, qok := r.QuietedBursts(); qok {
					fields = append(fields, "quieted", q)
				}
				// Headers that were read and failed their CRC. Reported
				// because its absence produced a wrong diagnosis: a header
				// failure moved no counter anywhere, so a link losing every
				// frame there looked identical to one that never found a
				// frame at all, and was argued to be one.
				if hf, hok := r.HeaderFails(); hok {
					fields = append(fields, "header_fails", hf)
				}
				if learned {
					fields = append(fields, "gate_floor", fmt.Sprintf("%.1f dBFS", dbfs(floor)))
					// How far the loudest thing heard sits above the level at
					// which the gate calls a block signal. This is the number
					// that decides whether a transmission is gated as ONE
					// region or shredded, and it was invisible until
					// 2026-09-04, when a two-decibel margin fragmented every
					// frame on a link whose levels and SNR both looked fine.
					gateMargin = dbfs(peak) - (dbfs(floor) + ofdm.BurstThresholdDB)
					fields = append(fields, "above_gate", fmt.Sprintf("%.1f dB", gateMargin))
				} else {
					fields = append(fields, "gate_floor", "unlearned")
				}
			}
			// The peak variable above came from PeakLevel, which RESETS the
			// hold, so it must be passed along rather than read again: a
			// second call in the same tick returns silence, which would read
			// as infinite headroom at the exact moment a station is being
			// accused of having none.
			if bursts, _, _, ok := r.GateState(); ok {
				tick := deafTick{bursts: bursts, frames: frames, peakDBFS: dbfs(peak),
					gateMarginDB: gateMargin, busyDBFS: math.NaN()}
				tick.quieted, _ = r.QuietedBursts()
				tick.headerFails, _ = r.HeaderFails()
				tick.silentSpells = r.SilentSpells()
				_, tick.foreignNamed = r.ForeignProfile()
				if _, threshold, sok := r.Squelch(); sok {
					tick.busyDBFS = dbfs(threshold)
				}
				if msg := deaf.observe(tick); msg != "" {
					logger.Warn(msg, "bursts", bursts,
						"peak", fmt.Sprintf("%.1f dBFS", dbfs(peak)))
				}
			}
			rep, ok := r.LatestPath()
			if !ok {
				logger.Info("path", append([]any{"frames", 0, "age", -1}, fields...)...)
				continue
			}
			logger.Info("path", append([]any{
				"frames", rep.Frames,
				"age", fmt.Sprintf("%ds", int(time.Since(rep.LastAt).Seconds())),
				"verdict", rep.Verdict.Token(),
			}, fields...)...)
		}
	}
}

// gateMarginFloorDB is the margin over the burst gate under which a
// transmission is at risk of being gated in fragments rather than whole.
//
// Not a tuned number: the gate's threshold sits BurstThresholdDB over the
// measured floor, and an OFDM burst's own envelope varies by several dB
// within a frame, so a margin smaller than that variation lets ordinary
// modulation take blocks below the line. Ten decibels is comfortably clear of
// it and still reachable on a quiet channel. The failure it names was
// measured at 2 dB.
const gateMarginFloorDB = 10.0

// deafTick is one status tick as deafWatch reads it. The counts are the
// radio's running totals; observe works on how far each moved since the last
// tick.
type deafTick struct {
	bursts      int // regions the burst gate has taken
	quieted     int // of those, how many the departure gate alone admitted (radio.QuietedBursts)
	headerFails int // headers found and failed their check (radio.HeaderFails)
	frames      int // soundings that decoded a header or more
	// peakDBFS is the level already read for the status line; it is passed
	// in rather than fetched because reading the peak hold resets it.
	peakDBFS float64
	// gateMarginDB is how far the loudest thing heard sits above the burst
	// gate's own threshold, NaN until the gate's floor is learned.
	gateMarginDB float64
	// busyDBFS is the level carrier sense calls busy above: the idle channel
	// it measured plus its margin. NaN until it has measured one.
	busyDBFS float64
	// silentSpells counts busy spells that explained nothing
	// (radio.SilentSpells): carrier sense heard a carrier long enough to be a
	// keyup, and nothing in it decoded, not even a header.
	silentSpells int
	// foreignNamed says the foreign-profile probe has named the profile the
	// far station is on (radio.ForeignProfile).
	foreignNamed bool
}

// deafWatch notices a receiver that is gating energy and decoding none of it.
//
// That state produces NO path report at all -- there are no soundings to
// analyse -- so every verdict the analyser can reach, the headroom guard
// included, is silent in exactly the worst case. Measured on air 2026-09-04:
// a station sat at 126 bursts, zero frames and zero Undecoded with RF
// arriving at -13.8 dBFS, and said nothing but "frames=0". Its own input was
// overloaded, which was visible in two numbers it was already printing and
// which nothing joined up.
type deafWatch struct {
	lastBursts      int
	lastQuieted     int
	lastHeaderFails int
	lastFrames      int
	lastSilent      int
	runs            int
	said            bool
	// explained holds the warning back while a named profile mismatch
	// accounts for the deafness: set when the probe names one, cleared by
	// anything decoded.
	explained, sawForeign bool
}

// observe folds in one status tick and returns what to say, or "" for
// nothing.
//
// A run of two ticks is required, with nothing decoded between them — not
// necessarily adjacent ones, since an ARQ peer's answers land in separate
// ticks with quiet ones between. One tick of energy that does not decode is a
// burst of noise, a door closing, another mode on the channel -- all
// ordinary. A run of them is the middle deafness mode the gate documents:
// regions gated, acquisition finding nothing.
//
// Decoded means decoded THIS tick. The count handed in is the station's
// running total, and reading it as "anything decoded" disarmed the warning
// for good at the first frame a station ever heard, from 542f1ad on.
//
// A tick counts only if something is shown to have ARRIVED: a header found
// and failed, a region the departure gate alone took (a carrier quieting the
// hiss), or a level that stood above the idle channel by carrier sense's own
// margin. Burst counts alone are not evidence of that on an open squelch. The
// gate takes the hiss as bursts at every turnover from transmit to receive
// and while its floor climbs back after a mute. Replayed over the 21 kept
// two-station runs of 2026-09-25 to 28, the frame-count fix alone warned 23
// times, and in 11 of them the far station had transmitted in neither tick —
// one of those a caller whose first CONNECT was never answered, which the
// live code warned about too. With this rule it warns once: two answers in a
// row whose headers died, the far station transmitting in both ticks. Those
// logs predate the quieted count, so arrivals the departure gate took are
// not in that figure; they count here.
//
// A keyup carrier sense heard and nothing in it decoded counts too
// (radio.SilentSpells). Without it a station hearing keyups no receiver can
// read said nothing: on air (2026-10-07) birch heard six of alder's dataport
// keyups through two mic paths, where nobody decodes dataport, and only the
// first was quieted; after it the gate's floor sat on the receive mute and
// the rest were ordinary bursts, under the hiss, with no header to fail.
// Replayed through the receiver as live, 17 station captures (both ends of
// seven ARQ transfers, three runs of short keyups) warn twice with it, both
// on those keyups, and nowhere in the transfers.
//
// And a profile mismatch the probe has named holds the warning back until
// something decodes: the cause is known, and what the level branches would
// add is noise. On air the same day, birch on dataport heard alder's anyradio
// keyups, the probe named anyradio, and five seconds later this said "reduce
// receive gain before looking anywhere else" — read from switching
// transients, which ring longer through dataport's receive filter.
func (d *deafWatch) observe(t deafTick) string {
	gated, gatedQuiet := t.bursts-d.lastBursts, t.quieted-d.lastQuieted
	failed := t.headerFails > d.lastHeaderFails
	// False while carrier sense has not measured the channel (NaN): with no
	// idle level to stand above, nothing can be said to have.
	stoodOut := t.peakDBFS > t.busyDBFS
	decoded := t.frames > d.lastFrames
	silent := t.silentSpells > d.lastSilent
	d.lastBursts, d.lastQuieted = t.bursts, t.quieted
	d.lastHeaderFails, d.lastFrames, d.lastSilent = t.headerFails, t.frames, t.silentSpells
	if t.foreignNamed && !d.sawForeign {
		d.sawForeign, d.explained = true, true
	}
	switch {
	case decoded:
		// Anything decoded means the receiver is not deaf. Reset, and allow
		// the warning to be said again if it goes deaf later.
		d.runs, d.said, d.explained = 0, false, false
	case gated > 0 && (failed || gatedQuiet > 0 || stoodOut || silent):
		d.runs++
	}
	if d.runs < 2 || d.said {
		return ""
	}
	if d.explained {
		d.said = true
		return ""
	}
	d.said = true
	// Every region this tick was one the departure gate alone admitted: an
	// open squelch's hiss quieted by a carrier, with nothing in it over the
	// threshold the idle channel set. Both level branches below judge the tick by its peak, and
	// here the peak is the hiss those regions sit under — a margin read from
	// it is thin or negative whatever the signal's level, and "raise receive
	// gain" would lift the hiss with the signal and change nothing. Nothing
	// here measures those regions' own level, so nothing is said about gain
	// at all. Checked per tick because the margin and the peak are this
	// tick's: a tick whose own bursts include one over the threshold has a
	// peak that describes it, and the level branches stand.
	if gated > 0 && gatedQuiet >= gated {
		return "gating energy and decoding none of it, and none of it stood out " +
			"above the hiss: the gate took it because the open squelch's hiss fell " +
			"away under a carrier, which is how an FM " +
			"transmission arrives at a station idling in hiss. The gate margin and " +
			"the peak level measure that hiss, not the signal, so they say nothing " +
			"about receive gain either way. Voice or another mode on the channel " +
			"looks exactly like this; if it should have decoded, check that both " +
			"ends run the same profile, and that the far station is not overdriving"
	}
	// The same reasoning, for a tick whose loudest held level never rose above
	// the idle channel: then it IS the idle channel, and not the signal. With
	// the squelch open that is every tick, because an FM signal quiets the
	// hiss and arrives under it: on 2026-09-28 birch heard alder near -50 dBFS
	// under -28 dBFS of hiss, and the loudest things in its ticks were the
	// hiss and the squelch tails, within 2 dB of carrier sense's line. A
	// margin or headroom read from those says nothing about the signal.
	if !stoodOut {
		what := "a carrier is quieting the hiss"
		if failed {
			what = "headers are being found and failing their check"
		}
		return "gating energy and decoding none of it: " + what + ", so something " +
			"is arriving, but nothing heard was shown to stand out above the idle channel. The " +
			"gate margin and the peak level measure that channel, not the signal, " +
			"so they say nothing about receive gain either way. If it should have " +
			"decoded, check that both ends run the same profile, and that the far " +
			"station is not overdriving"
	}
	// A thin gate margin is checked before overload, because it explains the
	// same symptom and is the one an operator can act on with more certainty:
	// a signal that only just clears the threshold has its mask flicker on
	// ordinary envelope variation, so a frame is gated as fragments and
	// acquisition never sees a whole one. Measured 2026-09-04 at 2 dB of
	// margin: a 1.576 s frame came apart into 0.374 s pieces.
	if t.gateMarginDB == t.gateMarginDB && t.gateMarginDB < gateMarginFloorDB {
		return fmt.Sprintf("gating energy and decoding none of it, and the signal clears "+
			"the burst gate by only %.1f dB. That close to the threshold the gate "+
			"fragments a transmission instead of passing it whole, and acquisition "+
			"never sees a complete frame. Raise receive gain, or the far station's "+
			"transmit level, until this reads %.0f dB or more", t.gateMarginDB, gateMarginFloorDB)
	}
	if headroom := -t.peakDBFS; headroom < path.CrestGuardDB {
		// Loud AND deaf. An overloaded input intermodulates and acquisition
		// fails outright rather than degrading, so this is worth saying
		// before anything else is considered.
		return fmt.Sprintf("gating energy and decoding none of it, and the input peaks "+
			"%.1f dB below full scale — less headroom than the waveform's own %.0f dB "+
			"crest factor. An overloaded input fails acquisition outright rather than "+
			"degrading. Reduce receive gain before looking anywhere else", headroom, path.CrestGuardDB)
	}
	return "gating energy and decoding none of it: something is arriving that this " +
		"receiver cannot acquire. The level is not the problem — check that both " +
		"ends run the same profile, and that the far station is not overdriving"
}

// soundingFields renders the one-line-per-frame report: mode, quality and the
// block count together, never a level without them.
func soundingFields(n int, snd phy.Sounding) []any {
	snr := "-"
	if snd.SNRValid {
		snr = fmt.Sprintf("%.1f dB in-band / %.1f dB wideband",
			snd.SNRdB, snd.SNRdB-path.WidebandGapDB(snd.CarHi-snd.CarLo+1))
	}
	blocks := "-"
	if snd.Blocks.Total > 0 {
		ok := 0
		for _, b := range snd.Blocks.OK {
			if b {
				ok++
			}
		}
		blocks = fmt.Sprintf("%d/%d", ok, snd.Blocks.Total)
	}
	return []any{
		"n", n, "profile", snd.ProfName, "mode", snd.ModeName,
		"snr", snr, "blocks", blocks,
		"cfo", fmt.Sprintf("%+.1f Hz", snd.CFOHz),
		// Always present rather than only when large, so that counting how
		// often the capture chain lost samples is a grep over ordinary
		// operation rather than a special measurement run.
		"timing_step", fmt.Sprintf("%.1f samples", snd.TimingStepMax),
	}
}

// printPathChart writes the full operator chart to stderr. from, when set,
// supplies a station label this process decoded locally from wire headers —
// never a string echoed raw off the air.
func printPathChart(r *radio.Radio, from func() string) {
	rep, ok := r.LatestPath()
	if !ok {
		return
	}
	label := ""
	if from != nil {
		label = from()
	}
	fmt.Fprint(operatorStderr, "\n"+path.Render(rep, label, time.Since(rep.LastAt))+"\n")
}

// deviceVolume annotates a device line with its own volume, addressed by name
// and never by making it the default. Input is the receive gain, output the
// transmit gain. Silent when the platform cannot report it.
func deviceVolume(name, kind string) string {
	in, out, ok := audio.DeviceVolumes(name)
	if !ok {
		return ""
	}
	if kind == "capture" {
		return volumeNote(in)
	}
	return volumeNote(out)
}

// volumeNote renders one direction's volume, 0..1, or negative for none.
func volumeNote(v float64) string {
	// NaN as well as negative: a device whose volume control reads back as
	// no number at all has none worth quoting, and printed "volume NaN%".
	if v < 0 || math.IsNaN(v) {
		return "   (no software volume control)"
	}
	return fmt.Sprintf("   volume %.0f%%", v*100)
}

// cmdDevices answers "what do I type after -in and -out" without making the
// operator provoke a startup error to find out.
func cmdDevices(args []string) error {
	fs := newFlagSet("devices")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if capture, playback, ok := audio.ListDevices(); ok {
		printDevices := func(kind, flag string, names []string) {
			fmt.Printf("%s devices (%s):\n", kind, flag)
			if len(names) == 0 {
				fmt.Println("  none found")
				return
			}
			for i, n := range names {
				// No index on macOS, where nothing accepts one: printing it
				// there invited -in 2, which selects nothing.
				if runtime.GOOS == "darwin" {
					fmt.Printf("  %s%s\n", n, deviceVolume(n, kind))
					continue
				}
				fmt.Printf("  %d  %s%s\n", i, n, deviceVolume(n, kind))
			}
		}
		printDevices("capture", "-in", capture)
		fmt.Println()
		printDevices("playback", "-out", playback)
		// How a name is interpreted is the backend's business, so the advice
		// has to match the backend rather than describe ALSA everywhere. On
		// macOS the coreaudio backend matches a device's whole name, ignoring
		// case, or its UID, and the sox fallback hands the string to CoreAudio
		// through AUDIODEV unchanged; neither resolves an index or a partial
		// name, and telling an operator otherwise sends them debugging a
		// device that was never selected. winmm takes an index or any part of
		// a name, and has no ALSA device strings.
		switch runtime.GOOS {
		case "darwin":
			fmt.Println("\nPass the whole name as shown. Names contain spaces, so quote them:")
			fmt.Println(`  -in "USB PnP Sound Device" -out "USB PnP Sound Device"`)
			return nil
		case "windows":
			fmt.Println("\nSelect by index or by any part of the name:")
			fmt.Println("  -in 0    -in pnp")
			fmt.Println("A number is exact; a name picks the first device containing it.")
			return nil
		}
		fmt.Println("\nSelect by the device string shown, by index, or by any part of the name:")
		fmt.Println("  -in hw:0,0    -in 0    -in pnp")
		fmt.Println("A number is exact; a name picks the first device containing it.")
		return nil
	}
	// The ALSA tools already list devices better than we could second-hand,
	// so make this command work here too by running them.
	ran := false
	for _, c := range [][]string{{"arecord", "-l"}, {"aplay", "-l"}} {
		out, err := exec.Command(c[0], c[1]).CombinedOutput() //nolint:gosec // arguments come from the operator's own configuration
		if err == nil {
			ran = true
			fmt.Printf("%s -l:\n%s\n", c[0], out)
		}
	}
	if !ran {
		return fmt.Errorf("no device listing on this platform; try arecord -l and aplay -l (alsa) or your audio tool's own listing")
	}
	fmt.Println(`Use with the alsa backend as -in/-out plughw:CARD=<name>,DEV=<n>.`)
	return nil
}

func cmdTX(args []string) error {
	fs := newFlagSet("tx")
	var rf radioFlags
	rf.register(fs)
	// Required, exactly as run's is, and whatever -ptt says: -ptt none is also
	// how a VOX station is configured, and the audio backends that cannot
	// reach a transmitter are not exempted either, because run exempts none.
	mycall := fs.String("mycall", "",
		"your callsign (required). tx identifies with it in the same transmission as "+
			"its first test frame and its last, and at least every "+txIDEvery.String()+" between")
	text := fs.String("text", "sterna test frame", "text to send in each frame")
	count := fs.Int("count", 5, "number of frames to send")
	interval := fs.Duration("interval", 2*time.Second, "gap between frames")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	call, err := stationCall(*mycall)
	if err != nil {
		return err
	}
	id, err := encodeID(call)
	if err != nil {
		return err
	}
	logger := rf.logger()
	if doubt := callsignDoubt(call); doubt != "" {
		logger.Warn(doubt, "mycall", call)
	}
	sigCtx, stopSignals := signalContext()
	defer stopSignals()

	// Counted so a send can say whether it keyed the transmitter at all,
	// which decides whether the run owes an identification on its way out.
	var keyups atomic.Int64
	r, err := rf.open(logger, func(on bool) {
		if on {
			keyups.Add(1)
		}
	})
	if err != nil {
		return err
	}
	defer closeRadio(r, logger)
	// As run does: a stop cuts the frame on the air before the loop hears
	// of it, and a transmitter that cannot be released ends the run.
	ctx, cancel := stationContext(sigCtx, r, logger)
	defer cancel(nil)
	// The identification shares a keyup with a test frame, so the pair has to
	// fit the transmit cap; refused here rather than as every send failing.
	longest := len(fmt.Sprintf("%s #%d", *text, max(*count, 1)))
	if !r.BatchFitsAt([]int{longest, len(id)}, nil) {
		return fmt.Errorf("a %d-byte test frame and the station's identification do not fit one "+
			"transmission under -max-transmit %s: shorten -text", longest, rf.maxTransmit)
	}
	// The radio listens on a context an interrupt does not cancel, so carrier
	// sense is still live for the identification sent on the way out; it
	// stops when tx returns.
	listening, stopListening := context.WithCancel(context.WithoutCancel(ctx))
	defer stopListening()
	if err := r.Start(listening); err != nil {
		return err
	}

	loop := txLoop{
		send: func(ctx context.Context, frames [][]byte) (bool, error) {
			before := keyups.Load()
			err := r.SendBatch(ctx, frames)
			return keyups.Load() != before, err
		},
		id: id, call: call, idEvery: txIDEvery, now: time.Now, log: logger,
	}
	loop.run(ctx, *text, *count, *interval)
	return stopReason(ctx, r, nil)
}

func cmdRX(args []string) error {
	fs := newFlagSet("rx")
	rf := radioFlags{receiveOnly: true}
	rf.register(fs)
	// Still accepted, because the bench harnesses pass rx -ptt none and the
	// flags are shared with tx; but rx never transmits, and its help listed
	// the transmit settings as though they did something here.
	for _, name := range []string{"ptt", "txdelay", "txgain", "max-transmit", "ifgap", "monitor"} {
		if f := fs.Lookup(name); f != nil {
			f.Usage = "not used by rx, which never transmits and never opens the PTT device"
		}
	}
	// -rig is used, but its help goes on to say how to key through rigctld.
	if f := fs.Lookup("rig"); f != nil {
		f.Usage = "rigctld address, e.g. 127.0.0.1:4532. The radio's frequency and mode are read " +
			"from it at startup, to catch a radio that is not in FM"
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	logger := rf.logger()
	ctx, cancel := signalContext()
	defer cancel()

	r, err := rf.open(logger, nil)
	if err != nil {
		return err
	}
	defer closeRadio(r, logger)
	if err := r.Start(ctx); err != nil {
		return err
	}

	logger.Info("listening; press Ctrl-C to stop")
	// The path report replaces the old periodic level meter here too: bring-up
	// is exactly when "loud" and "usable" must appear on the same line, and
	// `sterna levels` remains the instrument for clipping and dead audio.
	//
	// The station label on the chart comes from wire headers this process
	// decoded itself. `tx` test frames are not wire frames, but the
	// identification tx sends beside them is, so the label names the sending
	// station once one has been heard; until then it is empty, which the
	// renderer treats as "unknown".
	var fromMu sync.Mutex
	lastFrom := ""
	from := func() string { fromMu.Lock(); defer fromMu.Unlock(); return lastFrom }
	go reportPath(ctx, logger, r, from)
	n := 0
	for {
		select {
		case <-ctx.Done():
			printPathChart(r, from) // once more on the way out
			logger.Info("stopped", "frames", n)
			return nil
		case f, ok := <-r.Frames():
			if !ok {
				// The audio ran out. It used to return here in silence,
				// which made offline replay a frame counter rather than a
				// diagnosis: the chart, the verdict and the level are exactly
				// what somebody replaying a capture is looking for, and the
				// 5-second status ticker never fires because the file is
				// consumed far faster than real time. Report the same way a
				// Ctrl-C does.
				printPathChart(r, from)
				logger.Info("stopped", "frames", n)
				return captureEnded(r, rf.backend)
			}
			if wf, err := wire.Decode(f); err == nil && wf.Src != "" {
				fromMu.Lock()
				lastFrom = wf.Src
				fromMu.Unlock()
			}
			// An identification is reported on a line of its own and not
			// counted. The bench harnesses count msg=frame lines as test
			// frames delivered, and tx puts an identification in its first
			// keyup and its last: counted, it would double those keyups, and
			// a lost test frame whose identification survived would read as
			// delivered.
			if call, ok := decodedID(f); ok {
				logger.Info("station identified", "call", printable([]byte(call)))
				continue
			}
			n++
			logger.Info("frame", "n", n, "bytes", len(f), "text", printable(f))
		}
	}
}

func cmdPTTTest(args []string) error {
	fs := newFlagSet("ptt-test")
	spec := fs.String("ptt", "", "PTT spec: "+pttLineForms)
	hold := fs.Duration("hold", 2*time.Second,
		"how long to keep the transmitter keyed, into a dummy load; at most "+defaultMaxTransmit.String()+
			", the -max-transmit default")
	cycles := fs.Int("cycles", 1, "repeat this many times; the way to reproduce an interface that wedges after a while")
	gap := fs.Duration("gap", 2*time.Second, "idle time between cycles when -cycles is more than one")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *spec == "" {
		return fmt.Errorf("-ptt is required")
	}
	// none opens a keyer that does nothing, and the test used to go on to
	// print "Keyed" over a radio nothing had touched, which reads as wiring
	// that works.
	if kind, _, _ := strings.Cut(strings.TrimSpace(*spec), ":"); strings.EqualFold(kind, "none") {
		return fmt.Errorf("-ptt none has no line to key: a VOX station keys from audio, which ptt-test " +
			"does not send, so test it with tx into a dummy load")
	}
	if *cycles < 1 {
		return fmt.Errorf("-cycles must be at least 1")
	}
	// This tests wiring; it is not a way to hold a carrier. The bound is the
	// one a transmission gets from `run` by default, so ptt-test cannot key
	// for longer than the modem itself would.
	if *hold <= 0 || *hold > defaultMaxTransmit {
		return fmt.Errorf("-hold %s must be more than zero and at most %s: ptt-test checks the wiring, "+
			"it is not for holding a carrier", *hold, defaultMaxTransmit)
	}
	// Signals are caught before the keyer is opened, so there is no moment at
	// which the radio is keyed and an interrupt still kills the process
	// outright. Every wait below ends on one, falls through to Unkey and
	// returns, so the deferred Close runs too: a CM108 GPIO stays wherever it
	// was last written, and once the process is gone nothing releases it.
	ctx, stop := signalContext()
	defer stop()
	bare, err := ptt.Open(*spec)
	if err != nil {
		return err
	}
	key := pttTestKeyer(bare, *hold, operatorStdout)
	defer key.Close()
	// Through the watched stdout, so that losing whoever reads it stops the
	// test as a hangup does, rather than leaving a long -cycles run keying a
	// carrier with nobody watching.
	return pttCycles(ctx, operatorStdout, key, *hold, *gap, *cycles)
}

// pttTestKeyer is the keyer ptt-test keys through: the one it opened, inside
// the same guard run and tx put around theirs.
//
// It used to key the bare keyer. The interface dropping off USB while keyed
// is the fault -cycles is there to reproduce, and on exactly that fault a
// bare keyer makes the one reopen it has in it, at the instant the device is
// least likely to be back, where the guard tries four times half a second
// apart. There was no timer either: the only thing bounding a keyup was this
// command's own wait. SECURITY.md described the four attempts in the same
// breath as ptt-test, which was not true of it (security review 2026-12-28,
// L-12).
//
// The guard's timer stands pttTestGuardMargin over the hold. It should never
// fire, since the hold is a timer too; if it does, the line says so.
func pttTestKeyer(key ptt.Keyer, hold time.Duration, out io.Writer) ptt.Keyer {
	return ptt.NewGuarded(key, hold+pttTestGuardMargin, func() {
		fmt.Fprintf(out, "PTT guard tripped: the transmitter was still keyed %s after a %s hold "+
			"should have ended, and has been released.\n", pttTestGuardMargin, hold)
	})
}

// pttCycles is ptt-test once the keyer is open: it keys and releases cycles
// times and says what happened to each. Every wait ends on ctx, falls through
// to Unkey and returns, so the caller's deferred Close runs too.
func pttCycles(ctx context.Context, out io.Writer, key ptt.Keyer, hold, gap time.Duration, cycles int) error {
	wait := func(d time.Duration) bool {
		// A stop that has already arrived is never outwaited: with both
		// ready, select would pick between them at random.
		if ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}

	fmt.Fprintf(out, "Using %s\n", key)
	// Into a dummy load and nothing else. This keys a bare carrier: there is
	// no audio device here to send an identification with, and no receiver
	// to listen before keying, so on an antenna it is an unidentified
	// emission keyed blind.
	fmt.Fprintln(out, "Make sure the radio is on a dummy load: this keys a bare carrier, "+
		"which carries no identification and does not listen before keying.")
	if cycles > 1 {
		// Repeated cycling is the discriminator for an interface that hangs
		// after working for a while. Run it with the radio off or on a dummy
		// load and no audio: if it still wedges with nothing being
		// transmitted, the cause is the USB device or its driver, not RF
		// getting back into the cable. Each cycle is timed and numbered so
		// "it froze" becomes "it froze on cycle 47, after four minutes".
		fmt.Fprintf(out, "%d cycles, %s keyed and %s idle. Ctrl-C to stop early.\n", cycles, hold, gap)
	}

	started := time.Now()
	// What the keyer had already counted is not this run's.
	recovered, droppedCycles := ptt.Recovered(key), 0
	// A run that is stopped early does not reach the closing lines, and the
	// likeliest reason to stop one is having just watched the interface drop.
	// So every early stop says what the run had counted by then: ran is the
	// number of cycles that were keyed.
	stoppedEarly := func(ran int) {
		if droppedCycles == 0 {
			return
		}
		if cycles > 1 {
			fmt.Fprintf(out, "On %d of the %d cycles run the interface dropped while keyed and came back.\n",
				droppedCycles, ran)
		}
		fmt.Fprint(out, pttDroppedAdvice)
	}
	for i := 1; i <= cycles; i++ {
		if ctx.Err() != nil {
			fmt.Fprintf(out, "Stopped before cycle %d of %d; the transmitter is unkeyed.\n", i, cycles)
			stoppedEarly(i - 1)
			return nil
		}
		keyedAt := time.Now()
		if err := key.Key(); err != nil {
			// A key that failed may have keyed (rigctld obeying "T 1" with
			// its reply lost). ptt-test's keyer is guarded, and the guard
			// has released it by now with its four attempts; this release
			// is then one more if those all failed, and nothing if they did
			// not. A bare keyer, as the tests hand over, is released here
			// for the first time. Either way the answer is what tells the
			// operator which way it went, where the caller's deferred Close
			// would release without saying.
			if uerr := key.Unkey(); uerr != nil {
				return fmt.Errorf("keying on cycle %d of %d, %s into the run: %w; and the release "+
					"that followed failed (CHECK YOUR RADIO — it may be transmitting): %w",
					i, cycles, time.Since(started).Round(time.Second), err, uerr)
			}
			return fmt.Errorf("keying on cycle %d of %d, %s into the run: %w",
				i, cycles, time.Since(started).Round(time.Second), err)
		}
		if cycles == 1 {
			// Said once the keyer has accepted the key, which is the moment
			// worth watching the radio's TX lamp for.
			fmt.Fprintf(out, "Keyed; holding for %s.\n", hold)
		}
		held := wait(hold)
		if err := key.Unkey(); err != nil {
			return fmt.Errorf("unkeying on cycle %d of %d, %s into the run "+
				"(CHECK YOUR RADIO — it may still be transmitting): %w",
				i, cycles, time.Since(started).Round(time.Second), err)
		}
		// A release that went through only after the keyer reopened its
		// device returns nil like any other, so the count is the one thing
		// that says the interface dropped off USB while keyed and came back.
		// That is the fault -cycles exists to find, and the cycle it happened
		// on must not read as one that was fine.
		dropped := false
		if n := ptt.Recovered(key); n > recovered {
			recovered, dropped = n, true
			droppedCycles++
		}
		if !held {
			// The interrupted cycle gets no line of its own below, so a drop
			// on it is said here or nowhere.
			verdict := "unkeyed."
			if dropped {
				verdict = "unkeyed, but the interface dropped while keyed and came back: " +
					"the release went through only after its device was reopened."
			}
			fmt.Fprintf(out, "Stopped during cycle %d of %d, after %s keyed; %s\n",
				i, cycles, time.Since(keyedAt).Round(time.Millisecond), verdict)
			stoppedEarly(i)
			return nil
		}
		if cycles > 1 {
			// Printed every cycle rather than at the end, because the failure
			// being hunted is a freeze: the last line to appear is the
			// evidence, and it has to have already been flushed.
			verdict := "ok"
			if dropped {
				verdict = "INTERFACE DROPPED AND CAME BACK: unkeyed only after its device was reopened"
			}
			fmt.Fprintf(out, "  cycle %d/%d %s  (keyed %s, %s into the run)\n",
				i, cycles, verdict, time.Since(keyedAt).Round(time.Millisecond),
				time.Since(started).Round(time.Second))
			if i < cycles && !wait(gap) {
				fmt.Fprintf(out, "Stopped after cycle %d of %d; the transmitter is unkeyed.\n", i, cycles)
				stoppedEarly(i)
				return nil
			}
		}
	}
	if cycles > 1 {
		if droppedCycles > 0 {
			fmt.Fprintf(out, "All %d cycles completed in %s, but on %d of them the interface dropped "+
				"while keyed and came back.\n%s", cycles, time.Since(started).Round(time.Second),
				droppedCycles, pttDroppedAdvice)
			return nil
		}
		fmt.Fprintf(out, "All %d cycles completed in %s with no hang.\n",
			cycles, time.Since(started).Round(time.Second))
		return nil
	}
	if droppedCycles > 0 {
		fmt.Fprint(out, "Unkeyed, but the interface dropped while keyed and came back: the release "+
			"went through only after its device was reopened.\n"+pttDroppedAdvice)
		return nil
	}
	fmt.Fprintln(out, "Unkeyed. If the radio did not transmit, check the cable and the -ptt spec.")
	return nil
}

// pttDroppedAdvice follows a ptt-test in which a release succeeded only after
// the keyer reopened its device (ptt.Recovered). The cause it names first is
// the one that package's own account gives as usual; ptt-test cannot tell.
const pttDroppedAdvice = "The transmitter was released each time, so this is a warning and not a failure. " +
	"RF from the\nstation's own transmission getting into the interface cable is the usual cause " +
	"of an interface\nthat drops off USB while the radio is keyed, and the next drop may be the one " +
	"the device does\nnot return from.\n"

func cmdRig(args []string) error {
	fs := newFlagSet("rig")
	addr := fs.String("rig", rig.DefaultAddr, "rigctld address")
	setMode := fs.String("set-mode", "", "switch the radio to this mode first, e.g. FM")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	ctl, err := rig.Dial(*addr)
	if err != nil {
		return err
	}
	// Hung up, not closed: Close releases PTT, and this command is run to
	// look at a radio that a working station may be transmitting through.
	defer ctl.Hangup()

	if *setMode != "" {
		if err := ctl.SetMode(rig.Mode(*setMode), 0); err != nil {
			return err
		}
		fmt.Printf("set mode:   %s\n", *setMode)
	}

	st := ctl.Check(rig.ModeFM)
	fmt.Printf("control:    %s\n", ctl)
	fmt.Printf("frequency:  %.4f MHz\n", float64(st.Frequency)/1e6)
	fmt.Printf("mode:       %s", st.Mode)
	if st.Passband > 0 {
		fmt.Printf(" (%d Hz passband)", st.Passband)
	}
	fmt.Println()
	if db, err := ctl.StrengthDB(); err == nil {
		fmt.Printf("signal:     %+d dB relative to S9\n", db)
	}
	if keyed, err := ctl.Keyed(); err == nil {
		fmt.Printf("keyed:      %v\n", keyed)
	}
	for _, p := range st.Problems {
		fmt.Printf("\nPROBLEM: %s\n", p)
	}
	if len(st.Problems) == 0 {
		fmt.Println("\nRadio looks ready for FM data.")
	}
	return nil
}

// defaultOFDMProfile is the profile every command defaults to, named once so
// that `run`, `bench` and `eval` cannot drift apart. They had: `run` moved to
// anyradio on measured evidence and `bench` stayed on dataport, so the
// capability record described a waveform the station never transmitted.
//
// The reasoning for the value itself is at the -profile flag.
var defaultOFDMProfile = ofdm.AnyRadio

// benchModems picks what to measure.
//
// The default is everything, because the capability record is per-waveform and
// gates which modes this station advertises: measuring only one leaves the
// others unmeasured *and* unrepresented, which reads as "not supported" rather
// than "not tried". This used to measure fsk1200 alone, so a station that had
// run bench still had no figure for the waveform it would actually use.
//
// "Everything" stops at ONE profile — the one `run` defaults to, so that the
// figures describe the waveform this station will actually key a transmitter
// with. Profiles are recorded under different waveform names precisely so one
// measurement cannot stand in for another, so measuring them all by default
// would multiply every run to file figures most stations never use. An
// operator who has a data port names it here, the same way they name it on
// `run`.
//
// It used to default to dataport while `run` defaulted to anyradio, and the
// mismatch was not harmless. The capability record gates which modes a station
// advertises, so it was filed against a profile the station never transmits —
// and dataport is the wider of the two at 50 carriers against 36, so it costs
// MORE to demodulate. A Pi that benched dataport and ran anyradio was
// therefore talked out of modes it could in fact carry, which is a default
// quietly costing throughput rather than merely describing the wrong thing.
func benchModems(waveform, mode, profile string) ([]phy.Modem, error) {
	profiles := []*ofdm.Profile{defaultOFDMProfile}
	if profile != "" {
		p, ok := ofdm.ProfileByName(profile)
		if !ok {
			return nil, fmt.Errorf("unknown OFDM profile %q (profiles: %s)",
				profile, strings.Join(ofdm.ProfileNames(), ", "))
		}
		profiles = []*ofdm.Profile{p}
	}
	ofdmModes := func() ([]phy.Modem, error) {
		names := make([]string, 0, len(ofdm.Modes))
		if mode != "" {
			names = append(names, mode)
		} else {
			for _, m := range ofdm.Modes {
				names = append(names, m.Name)
			}
		}
		out := make([]phy.Modem, 0, len(names)*len(profiles))
		for _, p := range profiles {
			for _, name := range names {
				w, err := ofdm.NewWaveformProfile(name, p)
				if err != nil {
					return nil, fmt.Errorf("%w (modes: %s)", err, strings.Join(ofdmModeNames(), ", "))
				}
				out = append(out, w)
			}
		}
		return out, nil
	}

	switch strings.ToLower(waveform) {
	case "all":
		if mode != "" {
			return nil, fmt.Errorf("-mode applies to -waveform ofdm; pass -waveform ofdm to use it")
		}
		if profile != "" {
			return nil, fmt.Errorf("-profile applies to -waveform ofdm; pass -waveform ofdm to use it")
		}
		ms, err := ofdmModes()
		if err != nil {
			return nil, err
		}
		return append([]phy.Modem{fsk.New()}, ms...), nil
	case "fsk1200", "fsk":
		if mode != "" {
			return nil, fmt.Errorf("-mode applies to -waveform ofdm; fsk1200 has one mode")
		}
		if profile != "" {
			return nil, fmt.Errorf("-profile applies to -waveform ofdm; fsk1200 has one profile")
		}
		return []phy.Modem{fsk.New()}, nil
	case "ofdm":
		return ofdmModes()
	default:
		return nil, fmt.Errorf("unknown waveform %q (want all, fsk1200 or ofdm)", waveform)
	}
}

// cmdBench measures what the waveform costs here, so the receive-capability
// figure the protocol advertises is measured rather than guessed.
func cmdBench(args []string) error {
	fs := newFlagSet("bench")
	repeats := fs.Int("repeats", 5, "runs per payload size; the fastest is kept")
	save := fs.Bool("save", true, "cache the result as this machine's receive capability")
	asJSON := fs.Bool("json", false, "print the capability record as JSON")
	waveform := fs.String("waveform", "all", "what to measure: all, fsk1200, or ofdm")
	mode := fs.String("mode", "", "with -waveform ofdm, measure only this mode (default: every mode)")
	profile := fs.String("profile", "",
		"with -waveform ofdm, the carrier profile to measure: "+
			strings.Join(ofdm.ProfileNames(), ", ")+
			" (default: "+defaultOFDMProfile.Name()+", the profile run uses unless told otherwise)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	modems, err := benchModems(*waveform, *mode, *profile)
	if err != nil {
		return err
	}

	// A measurement taken on a capped machine is cached as this station's
	// receive capability and quietly limits it thereafter, so refuse to save
	// one rather than record a number that is wrong in the pessimistic
	// direction.
	// Advice about the binary, kept separate from the health warnings below:
	// this measurement is accurate, it is the build that is leaving speed on
	// the table, so it must not stop the figure being cached.
	for _, n := range bench.BuildNotes() {
		fmt.Fprintf(os.Stderr, "NOTE: %s\n", n)
	}

	health := bench.Health()
	for _, h := range health {
		fmt.Fprintf(os.Stderr, "WARNING: %s\n", h)
	}
	if len(health) > 0 {
		fmt.Fprintln(os.Stderr, "The result below understates this machine and will NOT be cached.")
		fmt.Fprintln(os.Stderr, "Fix the cause and re-run; on a Pi, check `vcgencmd get_throttled` reads 0x0.")
		fmt.Fprintln(os.Stderr)
		*save = false
	}

	// A spread of sizes: the largest frames govern whether a mode is
	// sustainable, and small ones show the fixed per-frame cost. Measure skips
	// any size a waveform cannot carry, so the same list serves every mode.
	sizes := []int{32, 128, 256, 512, 1024}
	var results []bench.Result
	for _, m := range modems {
		results = append(results, bench.Measure(m, sizes, *repeats)...)
	}
	capability := bench.Summarise(results)

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(capability); err != nil {
			return err
		}
	} else {
		fmt.Printf("sterna bench — %s/%s, %d CPUs\n\n", capability.GOOS, capability.GOARCH, capability.CPUs)
		fmt.Println(bench.Header)
		for _, r := range results {
			fmt.Println(bench.Describe(r))
		}
		fmt.Println()
		for _, line := range capability.Report() {
			fmt.Println(line)
		}
		fmt.Println("\nThe real-time factor is how much faster than the audio's own duration")
		fmt.Println("the receiver decoded it. The receiver runs continuously, and shares this")
		fmt.Printf("machine with a client and rig control, so %.0fx is the minimum worth trusting.\n",
			bench.MinRealTimeFactor)
	}

	if *save {
		path, err := bench.Save(capability)
		if err != nil {
			return err
		}
		if !*asJSON {
			fmt.Printf("\nCached to %s\n", path)
		}
	}
	return nil
}

// cmdSelftest exercises the waveforms with no hardware at all, which is how
// contributors without a radio can still work on the modem.
//
// Two of them: fsk1200, the bring-up waveform, and the one run transmits when
// told nothing, built from run's own flag defaults so the two cannot drift. It
// used to try fsk1200 alone, so a passing selftest said nothing about the
// waveform a station would actually key its transmitter with.
func cmdSelftest(args []string) error {
	fs := newFlagSet("selftest")
	out := fs.String("wav", "", "also write the modulated audio to this WAV file, each waveform's frame in turn")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	var defaults radioFlags
	defaults.register(flag.NewFlagSet("defaults", flag.ContinueOnError))
	runs, err := defaults.buildModem()
	if err != nil {
		return err
	}
	modems := []phy.Modem{fsk.New()}
	labels := []string{"the bring-up waveform"}
	if runs.Name() != modems[0].Name() {
		modems = append(modems, runs)
		labels = append(labels, "what run uses by default")
	}
	payload := []byte("sterna selftest: if you can read this, the waveform round-trips")

	var all []int16
	for i, m := range modems {
		samples, err := m.Modulate(payload)
		if err != nil {
			return err
		}
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("waveform:  %s at %d Hz (%s)\n", m.Name(), m.SampleRate(), labels[i])
		fmt.Printf("payload:   %d bytes\n", len(payload))
		fmt.Printf("airtime:   %s (%d samples)\n", m.FrameDuration(len(payload)).Round(time.Millisecond), len(samples))

		// Quiet before and after the burst, as a channel always has: a
		// streaming receiver cannot end a burst that runs to the end of the
		// audio it was given, and takes its first noise floor from what
		// leads it. bench.Measure pads the same way, for the same reasons.
		lead := max(len(samples)/10, m.SampleRate()/2)
		padded := make([]int16, lead+len(samples)+m.SampleRate()/4)
		copy(padded[lead:], samples)
		frames := m.NewReceiver().Process(padded)
		if len(frames) != 1 || string(frames[0]) != string(payload) {
			return fmt.Errorf("selftest FAILED on %s: decoded %d frames", m.Name(), len(frames))
		}
		fmt.Printf("decode:    ok, %d frame recovered\n", len(frames))
		all = append(all, padded...)
	}

	if *out != "" {
		if err := audio.WriteWAV(*out, all); err != nil {
			return err
		}
		fmt.Printf("\nwrote:     %s\n", *out)
	}
	return nil
}

// buildStamp reports when this binary was written, taken from the
// executable's own modification time. For a locally built binary that is the
// compile time, and file sync tools preserve it — which answers the question
// actually being asked during bring-up across machines: "is this the newest
// build?" It is best-effort and labelled as what it is; a copy tool that
// rewrites mtimes will make it lie.
func buildStamp() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(" (binary written %s)", fi.ModTime().Local().Format("2006-01-02 15:04:05"))
}

// dbfs renders a linear level in decibels relative to full scale, which is how
// operators and every other piece of audio software talk about levels. A raw
// 0.0074 means nothing to anyone; -42.6 dBFS is immediately comparable to what
// a mixer shows.
func dbfs(level float64) float64 {
	if level <= 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(level)
}

// printable renders a frame for logging without letting control characters
// scramble the operator's terminal.
func printable(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		if c >= 0x20 && c < 0x7f {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('.')
		}
	}
	return sb.String()
}
