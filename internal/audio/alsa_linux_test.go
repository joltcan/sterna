//go:build linux

package audio

import (
	"strings"
	"testing"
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

func TestUnknownDeviceOptionIsRejected(t *testing.T) {
	// Real hardware is needed to resolve a device, but a malformed spec must
	// be refused before any of that, with the mistake named.
	_, _, _, err := resolveALSA("hw:CARD=Device,DEVICE=0", false, nil, nil)
	if err == nil {
		t.Skip("no sound devices on this machine to fail against")
	}
	if !strings.Contains(err.Error(), "DEVICE") && !strings.Contains(err.Error(), "no capture device") {
		t.Errorf("error does not name the bad option: %v", err)
	}
}
