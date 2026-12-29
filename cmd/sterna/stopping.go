package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/joltcan/sterna/internal/ptt"
)

// exitTransmitterLost is the status sterna exits with when it stopped because
// a transmitter could not be released. Other failures are 1, and an unknown
// command 2.
//
// It has a status of its own so that a service manager can be told what to
// do about it, because this stop is not like the others. A station that
// lost its sound card is best started again. One that could not unkey may
// still be transmitting, and what the latch in package ptt says is that
// someone should look at the radio before it runs again. systemd's
// RestartPreventExitStatus=3 keeps it stopped and shows the unit as failed;
// without it, a restart opens the PTT device afresh, which fails while the
// device is gone and is a new attempt at releasing the line when it is back.
const exitTransmitterLost = 3

// errTransmitterLost is what run and tx return when they stopped for that
// reason.
var errTransmitterLost = fmt.Errorf("stopped: %w", ptt.ErrTransmitterLost)

// errCaptureStalled is what they return when they stopped because the sound
// card delivered no audio for minutes with its stream still open. An ordinary
// failure, status 1, like a capture that ended: starting the station again
// opens the device afresh, which is the one thing that may bring it back.
var errCaptureStalled = errors.New("stopped: the audio device stopped delivering samples and did not " +
	"start again; the station could neither hear nor transmit")

// stoppable is what stationContext needs of a radio.
type stoppable interface {
	CutTransmission()
	TransmitterLost() <-chan struct{}
	CaptureStalled() <-chan struct{}
}

// stationContext is the context a transmitting command runs its work on. It
// ends for two reasons, and in both something is done first.
//
// When stop ends — a signal, a lost terminal — the transmission in progress
// is cut before anything that watches the returned context can react. Until
// this the transmitter stayed keyed to the end of its transmission, up to
// -max-transmit, after the operator had asked the station to stop. The order
// matters: the shutdown that follows sends a DISC and an identification, and
// cut after it had begun, those would be what was cut.
//
// A stop cuts whenever it comes, also when the station is already stopping
// for another reason. A farewell on the air at that moment is then what is
// cut, and the station may leave without that identification: whoever tells
// a station to stop is not made to wait for its transmitter. Only the first
// stop does; a second Ctrl-C finds the context already ended.
//
// When the PTT guard latches, the returned context ends with
// errTransmitterLost as its cause. A latched station refuses every key and
// did nothing else about it: the process stayed up, answered nothing it
// heard, sent nothing it was given, and told neither its host nor whatever
// supervises it. Unattended, that is a station that looks alive and is dead.
// Stopped, it is a process that has exited with a status that says why.
//
// And when the capture has been stalled for so long that the radio has given
// it up (radio.Radio.CaptureStalled), with errCaptureStalled: such a station
// does not transmit, which is safe, and is as dead as the latched one, which
// is not something to leave running unattended either.
//
// The returned func ends the context for any other reason, and the watch on
// the transmitter and the capture with it; nil is context.Canceled.
func stationContext(stop context.Context, r stoppable, logger *slog.Logger) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(stop))
	// Not a case of the select below, which returns on the first thing that
	// ends the station: a stop that comes after that has to cut as well.
	context.AfterFunc(stop, func() {
		r.CutTransmission()
		cancel(nil)
	})
	go func() {
		select {
		case <-r.TransmitterLost():
			logger.Error("stopping: the transmitter could not be released, so this station will " +
				"not key again and there is nothing left for it to do. CHECK THE RADIO: it may " +
				"still be transmitting. Unplug the interface and confirm it has stopped before " +
				"starting the station again")
			cancel(errTransmitterLost)
		case <-r.CaptureStalled():
			logger.Error("stopping: the audio device has delivered nothing for minutes. Check the " +
				"interface and its cable; started again, the station opens the device afresh")
			cancel(errCaptureStalled)
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// stopReason is what the station reports as it exits: a lost transmitter if it
// has one, a capture given up if that is what stopped it, and err otherwise.
// Those outrank whatever its last operation happened to return on the way
// down.
//
// The radio is asked about the transmitter, and not only the context for its
// cause, because the latch can come after the stop or beside it. The cut a
// Ctrl-C makes can be the release that fails, and so can the one after the
// farewell. And an interface that carries both the audio and the PTT line
// takes the capture with it when it drops: the station then stops because its
// capture ended, with the release failing at the same moment. Each of those
// used to exit as an ordinary stop, 0 or 1, on which a service manager told
// to leave status 3 alone starts the station again.
func stopReason(ctx context.Context, r stoppable, err error) error {
	select {
	case <-r.TransmitterLost():
		return errTransmitterLost
	default:
	}
	if cause := context.Cause(ctx); errors.Is(cause, ptt.ErrTransmitterLost) || errors.Is(cause, errCaptureStalled) {
		return cause
	}
	return err
}

// pttTestGuardMargin is how far past -hold ptt-test's guard is set: the same
// five seconds run's guard stands over its longest transmission.
const pttTestGuardMargin = 5 * time.Second
