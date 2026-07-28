package audio

import (
	"strings"
	"testing"
)

func TestPickDevice(t *testing.T) {
	names := []string{
		"Microphone (Realtek High Definition Audio)",
		"Microphone (3- USB Audio Device)",
	}
	cases := []struct {
		want    string
		id      uint32
		wantErr string
	}{
		{want: "", id: waveMapper},
		{want: "0", id: 0},
		{want: "1", id: 1},
		{want: "usb", id: 1},
		{want: "REALTEK", id: 0},
		// A bare number is an index, never a name match.
		{want: "2", wantErr: "out of range"},
		{want: "digirig", wantErr: "no device matches"},
	}
	for _, c := range cases {
		id, err := pickDevice(names, c.want)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("pickDevice(%q) error = %v, want containing %q", c.want, err, c.wantErr)
			}
			// The error must name the devices, or the operator is left
			// guessing at spellings.
			if err != nil && !strings.Contains(err.Error(), "USB Audio") {
				t.Errorf("pickDevice(%q) error does not list devices: %v", c.want, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("pickDevice(%q) unexpected error: %v", c.want, err)
			continue
		}
		if id != c.id {
			t.Errorf("pickDevice(%q) = %d, want %d", c.want, id, c.id)
		}
	}
}

func TestPickDeviceNoDevices(t *testing.T) {
	if _, err := pickDevice(nil, "anything"); err == nil || !strings.Contains(err.Error(), "no devices found") {
		t.Errorf("pickDevice with no devices = %v, want 'no devices found'", err)
	}
	// No devices and no preference is still fine: WAVE_MAPPER lets Windows
	// decide, and a machine with no sound card fails at open with a real
	// error instead.
	if id, err := pickDevice(nil, ""); err != nil || id != waveMapper {
		t.Errorf("pickDevice(nil, \"\") = %d, %v, want waveMapper", id, err)
	}
}
