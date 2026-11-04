package main

import (
	"os"
	"path/filepath"
	"testing"
)

func lost(l *lostOutput) bool {
	select {
	case <-l.Done():
		return true
	default:
		return false
	}
}

// A write that finds the reader gone is the operator's terminal going away,
// on every platform: EPIPE on Unix, a pipe error of Windows' own there.
func TestALostReaderIsNoticed(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	l := newLostOutput()
	out := l.writer(w)
	if _, err := out.Write([]byte("heard\n")); err != nil {
		t.Fatal(err)
	}
	if lost(l) {
		t.Fatal("marked lost while its reader was still there")
	}
	_ = r.Close()
	if _, err := out.Write([]byte("into nothing\n")); err == nil {
		t.Fatal("a write with no reader succeeded")
	} else if !brokenPipe(err) {
		t.Fatalf("a write with no reader failed with %v, which brokenPipe does not recognise", err)
	}
	if !lost(l) {
		t.Fatal("a write into a pipe with no reader did not mark the output lost")
	}
	// Every later line of the shutdown fails the same way, and must not
	// close the channel twice.
	_, _ = out.Write([]byte("and again\n"))
}

// Other write failures are not a hangup. A log file on a full disk, which is
// where nohup sends the output, must not stop a station that is otherwise
// working.
func TestOtherWriteFailuresAreNotAHangup(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	l := newLostOutput()
	if _, err := l.writer(f).Write([]byte("x\n")); err == nil {
		t.Fatal("a write to a closed file succeeded")
	}
	if lost(l) {
		t.Fatal("a write to a closed file was taken for a lost reader")
	}
}
