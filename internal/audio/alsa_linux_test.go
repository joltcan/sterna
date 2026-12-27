//go:build linux

package audio

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The kernel decides these sizes, not us, and they are baked into the ioctl
// request numbers. A mismatch fails with ENOTTY at runtime, which is safe but
// says nothing; these say which structure moved.
//
// The expected values come from include/uapi/sound/asound.h with
// snd_pcm_uframes_t as unsigned long:
//
//	snd_mask                32
//	snd_interval            12   (two u32 plus a four-bit bitfield in a third)
//	snd_pcm_hw_params      608 on 64-bit, 604 on 32-bit
//	snd_pcm_sw_params      136 on 64-bit, 104 on 32-bit
func TestKernelStructSizes(t *testing.T) {
	sixtyFour := unsafe.Sizeof(uintptr(0)) == 8
	pick := func(wide, narrow uintptr) uintptr {
		if sixtyFour {
			return wide
		}
		return narrow
	}
	for _, c := range []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"snd_mask", unsafe.Sizeof(mask{}), 32},
		{"snd_interval", unsafe.Sizeof(interval{}), 12},
		{"snd_pcm_hw_params", unsafe.Sizeof(hwParams{}), pick(608, 604)},
		{"snd_pcm_sw_params", unsafe.Sizeof(swParams{}), pick(136, 104)},
	} {
		if c.got != c.want {
			t.Errorf("sizeof(%s) = %d, kernel says %d", c.name, c.got, c.want)
		}
	}
}

// The masks and intervals are addressed by an index derived from the parameter
// number, so an off-by-one here would configure the wrong thing — a rate
// written into the channel count, say — and the kernel would reject it with no
// clue as to why.
func TestParameterIndicesStayInRange(t *testing.T) {
	var p hwParams
	if hwParamSubformat-hwParamFirstMask != len(p.masks)-1 {
		t.Errorf("the mask array does not end at SUBFORMAT")
	}
	if hwParamBufferSize-hwParamFirstInterval >= len(p.intervals) {
		t.Errorf("BUFFER_SIZE is past the end of the interval array")
	}
}

// init has to leave every parameter unconstrained, because the kernel refines
// downwards from whatever it is given: a zeroed struct asks for an empty set
// and is rejected outright.
func TestInitOpensEveryParameter(t *testing.T) {
	var p hwParams
	p.init()
	if p.rmask != ^uint32(0) {
		t.Errorf("rmask = %#x, want all bits set so every parameter is refined", p.rmask)
	}
	for i := range p.masks {
		if p.masks[i].bits[0] != ^uint32(0) {
			t.Errorf("mask %d starts closed", i)
		}
	}
	for i := range p.intervals {
		if p.intervals[i].max != ^uint32(0) {
			t.Errorf("interval %d starts closed", i)
		}
	}

	p.setMask(hwParamFormat, formatS16LE)
	if got := p.masks[hwParamFormat-hwParamFirstMask].bits[0]; got != 1<<formatS16LE {
		t.Errorf("format mask = %#x, want only S16_LE (%#x)", got, 1<<formatS16LE)
	}
	p.setExact(hwParamRate, SampleRate)
	if lo, hi := p.rangeOf(hwParamRate); lo != SampleRate || hi != SampleRate {
		t.Errorf("rate = %d-%d, want it pinned to %d", lo, hi, SampleRate)
	}
	if p.intervals[hwParamRate-hwParamFirstInterval].flags&intervalInteger == 0 {
		t.Errorf("a pinned rate must be marked integer")
	}
}

// The ioctl number carries the direction, the size and the letter; getting any
// of them wrong means talking to a different driver's ioctl or none at all.
// These constants are from the kernel's own headers.
func TestIoctlEncoding(t *testing.T) {
	// SNDRV_PCM_IOCTL_PREPARE is _IO('A', 0x40).
	if got, want := pcmPrepareIoctl, uintptr(0x4140); got != want {
		t.Errorf("PREPARE = %#x, want %#x", got, want)
	}
	// SNDRV_PCM_IOCTL_PVERSION is _IOR('A', 0x00, int).
	if got, want := pcmVersionIoctl, uintptr(0x80044100); got != want {
		t.Errorf("PVERSION = %#x, want %#x", got, want)
	}
}

func TestMonoConversionRoundTrips(t *testing.T) {
	samples := []int16{0, 1, -1, 32767, -32768, 1234}
	for _, channels := range []int{1, 2} {
		got := monoFromInterleaved(interleavedFromMono(samples, channels), channels)
		if len(got) != len(samples) {
			t.Fatalf("%d channels: got %d samples, want %d", channels, len(got), len(samples))
		}
		for i := range samples {
			if got[i] != samples[i] {
				t.Fatalf("%d channels: sample %d = %d, want %d", channels, i, got[i], samples[i])
			}
		}
	}
	// A stereo capture must take the left channel, not mix the two: only one
	// is wired to the radio.
	stereo := []byte{0x10, 0x00, 0x20, 0x00, 0x30, 0x00, 0x40, 0x00}
	if got := monoFromInterleaved(stereo, 2); len(got) != 2 || got[0] != 0x10 || got[1] != 0x30 {
		t.Errorf("stereo capture = %v, want the left channel [16 48]", got)
	}
}

// Everything in an operator's existing notes and scripts has to keep working,
// which is why the plug prefixes are accepted rather than rejected as
// unsupported: they name a real device, and the conversion they imply is
// either unnecessary or done explicitly.
func TestDeviceSpecParsing(t *testing.T) {
	cards := []soundCard{{index: 0, id: "Device", desc: "USB-Audio - USB PnP Sound Device"}}
	nodes := []pcmNode{{card: 0, dev: 0}, {card: 1, dev: 0}}
	for _, want := range []string{"0", "Device", "device", "pnp", "usb pnp"} {
		if got, err := matchCard(cards, nodes, want); err != nil || got != 0 {
			t.Errorf("matchCard(%q) = %d, %v; want card 0", want, got, err)
		}
	}
	if _, err := matchCard(cards, nodes, "nosuchcard"); err == nil {
		t.Errorf("matchCard accepted a name no card has")
	}
	// A card with no device in this direction is not a match, even by index.
	if _, err := matchCard(cards, []pcmNode{{card: 1, dev: 0}}, "0"); err == nil {
		t.Errorf("matchCard accepted a card with no device of this kind")
	}
}

// A malformed spec is refused before any device is opened, with the mistake
// named.
func TestUnknownDeviceOptionIsRejected(t *testing.T) {
	cards := []soundCard{fobCard}
	nodes := []pcmNode{{3, 0}}
	probe := func(card, dev int, _ bool) (time.Duration, error) {
		t.Errorf("hw:%d,%d was opened for a spec that names no device", card, dev)
		return time.Second, nil
	}
	_, _, _, err := chooseALSA("hw:CARD=Device,DEVICE=0", nodes, cards, false, noPartner, probe, nil)
	if err == nil || !strings.Contains(err.Error(), "DEVICE") {
		t.Errorf("error does not name the bad option: %v", err)
	}
}

// The cards a station's machine actually shows, as /proc/asound/cards names
// them: a desktop's HDMI and on-board codecs ahead of the radio interface, and
// the radio interfaces this project runs on.
var (
	hdmiCard    = soundCard{index: 0, id: "NVidia", desc: "HDA-Intel - HDA NVidia"}
	codecCard   = soundCard{index: 1, id: "Generic", desc: "HD-Audio Generic - HD-Audio Generic"}
	aiocCard    = soundCard{index: 2, id: "AllInOneCable", desc: "USB-Audio - All-In-One-Cable"}
	fobCard     = soundCard{index: 3, id: "Device", desc: "USB-Audio - USB PnP Sound Device"}
	digirigCard = soundCard{index: 3, id: "digirig_m_dev", desc: "USB-Audio - USB PnP Sound Device"}
)

// ampleSlack is buffering enough for any device to be chosen on.
const ampleSlack = time.Second

// probeRefusing fails the given cards the way a real open would, and opens
// everything else with ample buffering.
func probeRefusing(fail map[int]error) probeFunc {
	return func(card, _ int, _ bool) (time.Duration, error) {
		if err := fail[card]; err != nil {
			return 0, err
		}
		return ampleSlack, nil
	}
}

// probeGranting opens every device, the given cards with that little
// buffering and the rest with ample.
func probeGranting(slack map[int]time.Duration) probeFunc {
	return func(card, _ int, _ bool) (time.Duration, error) {
		if s, ok := slack[card]; ok {
			return s, nil
		}
		return ampleSlack, nil
	}
}

// An unnamed run used to take the lowest-numbered card that opened, which on a
// desktop with a graphics card is HDMI: the radio keys and sends silence. The
// radio interface must win when there is exactly one, however it is named.
func TestUnnamedALSAPrefersTheOnlyRadioInterface(t *testing.T) {
	for _, radio := range []soundCard{aiocCard, fobCard, digirigCard} {
		cards := []soundCard{hdmiCard, codecCard, radio}
		nodes := []pcmNode{{0, 3}, {0, 7}, {1, 0}, {radio.index, 0}}
		n, how, err := pickUnnamedALSA(nodes, cards, true, noPartner, nil)
		if err != nil {
			t.Fatalf("%s: %v", radio.id, err)
		}
		if n.card != radio.index || how != choseRadio {
			t.Errorf("%s: chose hw:%d,%d (how %d), want the radio interface hw:%d,0",
				radio.id, n.card, n.dev, how, radio.index)
		}
	}
}

// A radio card with more than one device in a direction is tried in order,
// like any other: the first that can carry the waveform.
func TestUnnamedALSATriesEachDeviceOfTheRadioCard(t *testing.T) {
	cards := []soundCard{hdmiCard, aiocCard}
	nodes := []pcmNode{{0, 3}, {2, 0}, {2, 1}}
	probe := func(card, dev int, _ bool) (time.Duration, error) {
		if card == 2 && dev == 0 {
			return 5 * time.Millisecond, nil
		}
		return ampleSlack, nil
	}
	n, how, err := pickUnnamedALSA(nodes, cards, false, noPartner, probe)
	if err != nil || n != (pcmNode{2, 1}) || how != choseRadio {
		t.Errorf("chose hw:%d,%d (how %d, err %v), want hw:2,1", n.card, n.dev, how, err)
	}
}

// The radio interface held by another program — often a second sterna — or
// failing to open must stop the run, not move it to the next card that opens.
// The refusal names the card and what may be holding it.
func TestUnnamedALSARefusesARadioInterfaceItCannotOpen(t *testing.T) {
	cards := []soundCard{hdmiCard, codecCard, aiocCard}
	nodes := []pcmNode{{0, 3}, {1, 0}, {2, 0}}
	busy := fmt.Errorf("opening /dev/snd/pcmC2D0p: %w",
		describeOpenError(syscall.EBUSY, "/dev/snd/pcmC2D0p"))
	_, _, err := pickUnnamedALSA(nodes, cards, true, noPartner, probeRefusing(map[int]error{2: busy}))
	if err == nil {
		t.Fatal("a busy radio interface was passed over for another card")
	}
	for _, want := range []string{"AllInOneCable", "another sterna", "-out"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not mention %q: %v", want, err)
		}
	}
}

// Which of two radio interfaces is the radio is a guess, and a guess is not
// made on the operator's behalf.
func TestUnnamedALSARefusesTwoRadioInterfaces(t *testing.T) {
	cards := []soundCard{codecCard, aiocCard, fobCard}
	nodes := []pcmNode{{1, 0}, {2, 0}, {3, 0}}
	_, _, err := pickUnnamedALSA(nodes, cards, false, noPartner, nil)
	if err == nil {
		t.Fatal("two radio interfaces, and one was picked")
	}
	for _, want := range []string{"AllInOneCable", "Device", "-in"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not mention %q: %v", want, err)
		}
	}
}

// With nothing recognisable the old rule stands — the first device that can
// carry the waveform — and the caller is told it was not recognised, so it can
// say so at Warn.
func TestUnnamedALSAFallsBackWhenNothingLooksLikeARadio(t *testing.T) {
	cards := []soundCard{hdmiCard, codecCard}
	nodes := []pcmNode{{0, 3}, {1, 0}}
	shallow := 5 * time.Millisecond
	n, how, err := pickUnnamedALSA(nodes, cards, true, noPartner, probeGranting(map[int]time.Duration{0: shallow}))
	if err != nil || n != (pcmNode{1, 0}) || how != choseFirstFit {
		t.Errorf("chose hw:%d,%d (how %d, err %v), want hw:1,0 unrecognised", n.card, n.dev, how, err)
	}

	_, _, err = pickUnnamedALSA(nodes, cards, true, noPartner, probeGranting(map[int]time.Duration{0: shallow, 1: shallow}))
	if err == nil || !strings.Contains(err.Error(), "hw:0,3") || !strings.Contains(err.Error(), "hw:1,0") ||
		!strings.Contains(err.Error(), "too little to run a modem on") {
		t.Errorf("with nothing usable the error must list every device and why: %v", err)
	}
}

// Naming one direction names the radio interface, and the other direction
// follows it. The README's bench — two USB fobs cabled together on one host,
// rx naming only -in — would otherwise refuse to start, because its playback
// side sees two radio interfaces to choose between.
func TestUnnamedALSAFollowsTheCardTheOtherDirectionNamed(t *testing.T) {
	first := soundCard{index: 1, id: "Device", desc: "USB-Audio - USB PnP Sound Device"}
	second := soundCard{index: 2, id: "Device_1", desc: "USB-Audio - USB PnP Sound Device"}
	cards := []soundCard{hdmiCard, first, second}
	nodes := []pcmNode{{0, 3}, {1, 0}, {2, 0}}
	for _, partner := range []int{1, 2} {
		n, how, err := pickUnnamedALSA(nodes, cards, true, partner, nil)
		if err != nil || n != (pcmNode{partner, 0}) || how != choseNamedCard {
			t.Errorf("-in on card %d: chose hw:%d,%d (how %d, err %v), want the same card", partner, n.card, n.dev, how, err)
		}
	}
	if _, _, err := pickUnnamedALSA(nodes, cards, true, noPartner, nil); err == nil {
		t.Error("with neither direction named, two radio interfaces must still be refused")
	}
}

// The named card's other direction being unusable is a refusal too, naming
// both flags: the operator chose that card, and another one would be a guess.
func TestUnnamedALSARefusesWhenTheNamedCardCannotServe(t *testing.T) {
	cards := []soundCard{hdmiCard, aiocCard}
	nodes := []pcmNode{{0, 3}, {2, 0}}
	busy := fmt.Errorf("opening /dev/snd/pcmC2D0c: %w",
		describeOpenError(syscall.EBUSY, "/dev/snd/pcmC2D0c"))
	_, _, err := pickUnnamedALSA(nodes, cards, false, 2, probeRefusing(map[int]error{2: busy}))
	if err == nil {
		t.Fatal("the named card's capture side was busy, and another card was chosen")
	}
	for _, want := range []string{"-out", "-in", "AllInOneCable", "another sterna"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not mention %q: %v", want, err)
		}
	}
}

// A named card with nothing in this direction — a microphone named as -in —
// says nothing about playback, which is then chosen as though unnamed.
func TestUnnamedALSAChoosesAfreshWhenTheNamedCardHasNoSuchDevice(t *testing.T) {
	mic := soundCard{index: 1, id: "Mic", desc: "USB-Audio - USB Microphone"}
	cards := []soundCard{hdmiCard, mic, aiocCard}
	nodes := []pcmNode{{0, 3}, {2, 0}} // playback: the mic has none
	n, how, err := pickUnnamedALSA(nodes, cards, true, 1, nil)
	if err != nil || n != (pcmNode{2, 0}) || how != choseRadio {
		t.Errorf("chose hw:%d,%d (how %d, err %v), want the radio interface hw:2,0", n.card, n.dev, how, err)
	}
}

// What leaves the choice to the backend: nothing, or alsa-lib's names for the
// system default, under any plugin prefix. A named card is anything else.
func TestALSAUnnamedSpecs(t *testing.T) {
	for _, spec := range []string{"", " ", "default", "plughw:default", "sysdefault", "pulse", "PipeWire"} {
		if !alsaUnnamed(spec) {
			t.Errorf("%q should leave the device unnamed", spec)
		}
	}
	for _, spec := range []string{"hw:0,0", "plughw:CARD=AllInOneCable,DEV=0", "Device", "1"} {
		if alsaUnnamed(spec) {
			t.Errorf("%q names a device", spec)
		}
	}
}

// A named device another program holds — often another sterna — used to pass
// at startup and be opened first by the first transmission, after the
// transmitter had been keyed for it. It is opened at startup now and refused
// there, in either direction, naming the device, the flag that named it and
// what may be holding it. A converting backend would not free it, so that is
// not offered.
func TestNamedALSAThatIsBusyIsRefusedAtStartup(t *testing.T) {
	cards := []soundCard{hdmiCard, aiocCard}
	for _, playback := range []bool{false, true} {
		path := "/dev/snd/pcmC2D0c"
		if playback {
			path = "/dev/snd/pcmC2D0p"
		}
		busy := fmt.Errorf("opening %s: %w", path, describeOpenError(syscall.EBUSY, path))
		nodes := []pcmNode{{0, 3}, {2, 0}}
		for _, spec := range []string{"plughw:CARD=AllInOneCable,DEV=0", "hw:2,0", "AllInOneCable", "2"} {
			_, _, _, err := chooseALSA(spec, nodes, cards, playback, noPartner, probeRefusing(map[int]error{2: busy}), nil)
			if err == nil {
				t.Errorf("%s %q: a busy named device was accepted at startup", alsaFlag(playback), spec)
				continue
			}
			for _, want := range []string{alsaFlag(playback) + " names hw:2,0", "AllInOneCable", path, "another sterna"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s %q: refusal does not mention %q: %v", alsaFlag(playback), spec, want, err)
				}
			}
			if !errors.Is(err, syscall.EBUSY) {
				t.Errorf("%s %q: refusal does not carry EBUSY: %v", alsaFlag(playback), spec, err)
			}
			if strings.Contains(err.Error(), "alsa-exec") {
				t.Errorf("%s %q: a busy card was sent to alsa-exec, which cannot free it: %v", alsaFlag(playback), spec, err)
			}
		}
	}
}

// A named card that opens but will not do 48 kHz 16-bit is refused at
// startup with what it offers instead, and with the way round it: alsa-exec,
// spelled for this card through the plug layer that converts.
func TestNamedALSAThatCannotCarryTheFormatSaysWhatItOffers(t *testing.T) {
	cards := []soundCard{hdmiCard, codecCard}
	nodes := []pcmNode{{0, 3}, {1, 0}}
	refused := noConfiguration("/dev/snd/pcmC1D0p", syscall.EINVAL,
		" (the card offers 48000 Hz, 2 channels, and S32_LE)")
	_, _, _, err := chooseALSA("hw:1,0", nodes, cards, true, noPartner, probeRefusing(map[int]error{1: refused}), nil)
	if err == nil {
		t.Fatal("a named card that cannot do 16-bit was accepted at startup")
	}
	for _, want := range []string{"-out names hw:1,0", "Generic", "no 48 kHz 16-bit configuration",
		"the card offers 48000 Hz, 2 channels, and S32_LE", "-audio alsa-exec -out plughw:CARD=Generic,DEV=0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not mention %q: %v", want, err)
		}
	}
}

// How little buffering a named device grants is not held against it: the
// operator chose it, and the open says so at Warn. The same device left to be
// chosen is passed over, because it must never be picked for someone.
func TestNamedALSAWithLittleBufferingIsStillUsed(t *testing.T) {
	cards := []soundCard{hdmiCard, aiocCard}
	nodes := []pcmNode{{0, 3}, {2, 0}}
	shallow := probeGranting(map[int]time.Duration{2: 5 * time.Millisecond})
	card, dev, label, err := chooseALSA("hw:2,0", nodes, cards, true, noPartner, shallow, nil)
	if err != nil || card != 2 || dev != 0 || label != "AllInOneCable" {
		t.Errorf("named hw:2,0 with 5 ms of buffering: got hw:%d,%d (%s), %v; want it used", card, dev, label, err)
	}
	if _, _, _, err := chooseALSA("", nodes, cards, true, noPartner, shallow, nil); err == nil {
		t.Error("unnamed, a radio interface with 5 ms of buffering was chosen")
	}
}

// The device opened is the one named, in the direction asked for, and only
// it: opening anything else would hold a card this run was not given.
func TestNamedALSAOpensExactlyTheNamedDevice(t *testing.T) {
	cards := []soundCard{hdmiCard, aiocCard}
	nodes := []pcmNode{{0, 3}, {2, 0}, {2, 1}}
	for _, playback := range []bool{false, true} {
		var opened []string
		probe := func(card, dev int, pb bool) (time.Duration, error) {
			opened = append(opened, fmt.Sprintf("hw:%d,%d playback=%v", card, dev, pb))
			return ampleSlack, nil
		}
		card, dev, _, err := chooseALSA("CARD=AllInOneCable,DEV=1", nodes, cards, playback, noPartner, probe, nil)
		want := fmt.Sprintf("hw:2,1 playback=%v", playback)
		if err != nil || card != 2 || dev != 1 || len(opened) != 1 || opened[0] != want {
			t.Errorf("playback=%v: chose hw:%d,%d (%v) after opening %v; want only %s", playback, card, dev, err, opened, want)
		}
	}
}

// The depth ALSA reports is the ring the driver granted plus the channel and
// the chunk in hand, in the driver's own period. At what this modem asks for
// (8 periods of 100 ms) that is 1.7 s; on a card that kept its own, deeper
// buffer it follows the card.
func TestALSABacklogFollowsTheRingTheDriverGranted(t *testing.T) {
	if got, want := framesAsDuration(alsaBacklogFrames(8*4800, 4800)), 1700*time.Millisecond; got != want {
		t.Errorf("for the ring this modem asks for the depth is %v, want %v", got, want)
	}
	if got, want := framesAsDuration(alsaBacklogFrames(96000, 4800)), 2900*time.Millisecond; got != want {
		t.Errorf("for a 2 s ring the driver insisted on the depth is %v, want %v", got, want)
	}
	// Before Capture has opened the stream nobody knows the ring, and a
	// guess here would be the figure a station's transmit check trusts.
	d := &alsaDevice{cfg: Config{ChunkSamples: 4800}}
	if got, known := CaptureBacklog(d); known {
		t.Errorf("an ALSA device that has not opened its stream reports %v", got)
	}
	d.backlogFrames.Store(int64(alsaBacklogFrames(8*4800, 4800)))
	if got, known := CaptureBacklog(d); !known || got != 1700*time.Millisecond {
		t.Errorf("after the stream opened the device reports %v (known %v), want 1.7s", got, known)
	}
}
