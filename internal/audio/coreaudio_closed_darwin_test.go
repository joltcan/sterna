//go:build darwin && cgo

package audio

import (
	"strings"
	"testing"
)

// A CoreAudio device that has been closed plays nothing. The player behind
// it has been freed by then, so the refusal is the only thing between a late
// transmission and a call into memory that is no longer the player's. None
// of the runtime half of this backend had a test that runs without a device
// (audit 2026-12-27, radio-audio-15); this part needs none, since a device
// that was never opened is in the same state as one that was closed.
func TestPlayOnAClosedCoreAudioDeviceIsRefused(t *testing.T) {
	d := &coreAudioDevice{}
	// Nothing to play is not a transmission, open or closed.
	if err := d.Play(nil); err != nil {
		t.Errorf("playing nothing: %v", err)
	}
	if err := d.Play([]int16{1, 2, 3}); err == nil || !strings.Contains(err.Error(), "device closed") {
		t.Errorf("Play with no player returned %v; want it refused as closed", err)
	}
	// Close with no capture running and no player is safe, twice over, and
	// the device stays refused.
	for i := 0; i < 2; i++ {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Play([]int16{1, 2, 3}); err == nil || !strings.Contains(err.Error(), "device closed") {
		t.Errorf("Play after Close returned %v; want it refused as closed", err)
	}
}

// CoreAudio reports most failures as four printable characters packed into
// an integer, and the error an operator reads shows them as text. A status
// that is not four printable characters is left as its number, not printed
// as whatever bytes it holds.
func TestAnOSStatusIsShownAsItsFourCharacters(t *testing.T) {
	for _, tc := range []struct {
		status uint32
		want   string
	}{
		{0x21646576, "'!dev'"}, // kAudioHardwareBadDeviceError
		{0x666d743f, "'fmt?'"}, // kAudioFormatUnsupportedDataFormatError
		{0x7e7e7e20, "'~~~ '"}, // the ends of the printable range
		{0xffffd58f, ""},       // -10865, a plain negative number
		{0x21646500, ""},       // three characters and a NUL
		{0x2164657f, ""},       // DEL is not printable
		{1, ""},
	} {
		if got := fourCC(tc.status); got != tc.want {
			t.Errorf("status %#x is shown as %q, want %q", tc.status, got, tc.want)
		}
	}
}
