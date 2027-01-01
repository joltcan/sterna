//go:build darwin && !cgo

package audio

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"
)

// Device enumeration on macOS for a build without cgo.
//
// CoreAudio itself is a C API, so a darwin binary built with CGO_ENABLED=0
// has no CoreAudio backend and falls back to sox; the cgo build lists devices
// through CoreAudio in coreaudio_darwin.go instead. `system_profiler` ships
// with every macOS install, speaks JSON, and reports exactly the names
// CoreAudio uses, which are the names that matter: the sox backend selects a
// device by putting one in AUDIODEV, verbatim.
//
// So the strings returned here are directly usable as -in and -out. Names
// contain spaces ("USB PnP Sound Device"), so they need quoting in a shell.

type spAudio struct {
	Audio []struct {
		Items []struct {
			Name string `json:"_name"`
			// Present and non-zero only on devices that can do that
			// direction, which is what separates capture from playback —
			// there is no other flag saying so.
			In  int `json:"coreaudio_device_input"`
			Out int `json:"coreaudio_device_output"`
		} `json:"_items"`
	} `json:"SPAudioDataType"`
}

// profileAudio asks system_profiler for the machine's audio devices.
func profileAudio() (sp spAudio, ok bool) {
	// system_profiler talks to a system service and can take a second or two
	// on a busy machine. Bound it: a listing that hangs is worse than one that
	// falls back to the caller's advice.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "system_profiler", "SPAudioDataType", "-json").Output()
	if err != nil {
		return sp, false
	}
	if err := json.Unmarshal(out, &sp); err != nil {
		return sp, false
	}
	return sp, true
}

// soxDeviceLists is what the sox name check needs, from one run of
// system_profiler: each direction's devices, and in all each device's name
// once per device whatever its direction, so that two devices sharing a name
// show as two. The two directions alone cannot show that: an AIOC's two
// devices are filed under one direction each.
//
// One run and not one per list, because each is bounded at ten seconds and
// the check is made at startup.
func soxDeviceLists() (capture, playback, all []string, ok bool) {
	sp, ok := profileAudio()
	if !ok {
		return nil, nil, nil, false
	}
	capture, playback, all = sortDevices(sp)
	return capture, playback, all, true
}

// ListDevices reports the CoreAudio capture and playback devices by name.
func ListDevices() (capture, playback []string, ok bool) {
	sp, ok := profileAudio()
	if !ok {
		return nil, nil, false
	}
	capture, playback, _ = sortDevices(sp)
	// Report success even when a list is empty: that is a real answer about
	// this machine, and it is more useful than sending the operator to
	// arecord, which does not exist here.
	return capture, playback, true
}

// sortDevices files a listing's devices by direction, and in all once each.
func sortDevices(sp spAudio) (capture, playback, all []string) {
	for _, group := range sp.Audio {
		for _, d := range group.Items {
			if d.Name == "" {
				continue
			}
			if d.In > 0 {
				capture = append(capture, d.Name)
			}
			if d.Out > 0 {
				playback = append(playback, d.Name)
			}
			if d.In > 0 || d.Out > 0 {
				all = append(all, d.Name)
			}
		}
	}
	return capture, playback, all
}
