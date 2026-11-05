//go:build darwin && !cgo

package bench

import (
	"strings"
	"testing"
)

// A Mac build without cgo has no CoreAudio and cannot hear an AIOC, and
// nothing else it prints says so: `sterna version` has to.
func TestAMacBuildWithoutCgoSaysItHasNoCoreAudio(t *testing.T) {
	notes := BuildNotes()
	if len(notes) != 1 || !strings.Contains(notes[0], "without CoreAudio") ||
		!strings.Contains(notes[0], "AIOC") {
		t.Fatalf("BuildNotes() = %q, want one note saying CoreAudio is missing and what it costs", notes)
	}
}
