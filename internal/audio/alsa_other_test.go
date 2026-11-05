//go:build !linux

package audio

import (
	"strings"
	"testing"
)

// Naming alsa off Linux has to point at a backend this binary can run: on a
// Mac with CoreAudio built in, sox cannot capture from an AIOC at all, so a
// refusal recommending it to every Mac sent operators to the one path that
// does not work.
func TestALSAElsewhereNamesThisBinarysDefault(t *testing.T) {
	_, err := openALSA(Config{})
	if err == nil {
		t.Fatal("the alsa backend opened off Linux")
	}
	if want := "-audio " + DefaultBackend(); !strings.Contains(err.Error(), want) {
		t.Errorf("refusal %q does not name %q", err, want)
	}
}
