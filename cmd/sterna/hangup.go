package main

import (
	"errors"
	"io"
	"os"
	"runtime"
	"sync"
	"syscall"
)

// operatorGone notices the operator's terminal going away. A station run in
// the foreground over ssh without a pty gets no SIGHUP when the session
// drops: its stderr simply loses its reader, and with SIGPIPE ignored the
// process would carry on unseen, still holding the sound card, the PTT
// device and the TNC ports, and still answering calls. signalContext treats
// the first write that finds the reader gone exactly as it treats a hangup.
var operatorGone = newLostOutput()

// lostOutput is closed, once, when a write through one of its writers finds
// the far end of the pipe gone.
type lostOutput struct {
	once sync.Once
	gone chan struct{}
}

func newLostOutput() *lostOutput { return &lostOutput{gone: make(chan struct{})} }

// writer wraps w, which is the operator's stderr or stdout: a write that
// finds no reader there marks the output lost, and still returns its error.
func (l *lostOutput) writer(w io.Writer) io.Writer { return lostWriter{w: w, lost: l} }

// Done is closed once a write has found the output gone.
func (l *lostOutput) Done() <-chan struct{} { return l.gone }

type lostWriter struct {
	w    io.Writer
	lost *lostOutput
}

func (w lostWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil && brokenPipe(err) {
		w.lost.once.Do(func() { close(w.lost.gone) })
	}
	return n, err
}

// brokenPipe reports whether a write failed because nothing reads the other
// end any more. Windows has no SIGPIPE and does not report EPIPE for a pipe:
// the same loss arrives there as ERROR_NO_DATA, "the pipe is being closed",
// or ERROR_BROKEN_PIPE. Its syscall package names only the second, so both
// are spelt as numbers.
func brokenPipe(err error) bool {
	if errors.Is(err, syscall.EPIPE) {
		return true
	}
	if runtime.GOOS == "windows" {
		const errorBrokenPipe, errorNoData = syscall.Errno(109), syscall.Errno(232)
		return errors.Is(err, errorBrokenPipe) || errors.Is(err, errorNoData)
	}
	return false
}

// The operator's terminal, as every long-running radio command writes to it.
var (
	operatorStderr = operatorGone.writer(os.Stderr)
	operatorStdout = operatorGone.writer(os.Stdout)
)
