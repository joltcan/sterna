//go:build darwin && !cgo

package audio

import (
	"encoding/json"
	"reflect"
	"testing"
)

// An AIOC is two devices with one name. Each direction's list holds the name
// once, and only the list of every device shows that two share it, which is
// what the sox name check counts. All three come from one listing, so the
// check costs one run of system_profiler and not one per list.
func TestOneListingGivesBothDirectionsAndEveryDevice(t *testing.T) {
	const listing = `{"SPAudioDataType":[{"_items":[
		{"_name":"AIOC Audio","coreaudio_device_output":1},
		{"_name":"AIOC Audio","coreaudio_device_input":1},
		{"_name":"Arctis Nova Pro Wireless","coreaudio_device_input":1,"coreaudio_device_output":2},
		{"_name":"Mac mini Speakers","coreaudio_device_output":2},
		{"_name":"","coreaudio_device_input":1},
		{"_name":"Neither"}
	]}]}`
	var sp spAudio
	if err := json.Unmarshal([]byte(listing), &sp); err != nil {
		t.Fatal(err)
	}
	capture, playback, all := sortDevices(sp)
	if want := []string{"AIOC Audio", "Arctis Nova Pro Wireless"}; !reflect.DeepEqual(capture, want) {
		t.Errorf("capture devices %q, want %q", capture, want)
	}
	if want := []string{"AIOC Audio", "Arctis Nova Pro Wireless", "Mac mini Speakers"}; !reflect.DeepEqual(playback, want) {
		t.Errorf("playback devices %q, want %q", playback, want)
	}
	if want := []string{"AIOC Audio", "AIOC Audio", "Arctis Nova Pro Wireless", "Mac mini Speakers"}; !reflect.DeepEqual(all, want) {
		t.Errorf("every device %q, want %q", all, want)
	}
}
