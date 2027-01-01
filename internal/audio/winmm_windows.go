//go:build windows

package audio

// Windows gets a native backend rather than an exec one, because Windows
// ships no preinstalled equivalent of arecord or sox to shell out to, and
// asking operators to install a 2015 SoX build defeats the point of a
// single-file modem. winmm (waveIn/waveOut) is the oldest audio API Windows
// has, which is exactly why it is used here: it is present on everything
// since Windows 95, it is plain C functions in winmm.dll — callable through
// syscall with no cgo, keeping `GOOS=windows go build` working from any
// machine — and its buffering model fits a modem better than a low-latency
// API would. WASAPI is COM; driving COM vtables without cgo is the kind of
// cleverness this project avoids, and a 1200 baud waveform does not need
// 10 ms latency.
//
// The one real hazard here is buffer ownership: the driver fills WAVEHDR
// buffers asynchronously after the syscall returns. Every buffer and header
// handed to winmm stays referenced by the capture goroutine (or the Play
// stack frame) until the device has been reset and the headers unprepared,
// which is what makes that safe. The WHDR_DONE flag is read while the driver
// thread may write it; that word-sized flag poll is how winmm is designed to
// be used, but it is a data race by Go's letter of the law, so this file
// would not survive the race detector. Neither would any other winmm binding.

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	winmm                = syscall.NewLazyDLL("winmm.dll")
	procWaveInOpen       = winmm.NewProc("waveInOpen")
	procWaveInPrepare    = winmm.NewProc("waveInPrepareHeader")
	procWaveInUnprepare  = winmm.NewProc("waveInUnprepareHeader")
	procWaveInAddBuffer  = winmm.NewProc("waveInAddBuffer")
	procWaveInStart      = winmm.NewProc("waveInStart")
	procWaveInReset      = winmm.NewProc("waveInReset")
	procWaveInClose      = winmm.NewProc("waveInClose")
	procWaveInGetNumDevs = winmm.NewProc("waveInGetNumDevs")
	procWaveInGetDevCaps = winmm.NewProc("waveInGetDevCapsW")

	procWaveOutOpen       = winmm.NewProc("waveOutOpen")
	procWaveOutPrepare    = winmm.NewProc("waveOutPrepareHeader")
	procWaveOutUnprepare  = winmm.NewProc("waveOutUnprepareHeader")
	procWaveOutWrite      = winmm.NewProc("waveOutWrite")
	procWaveOutReset      = winmm.NewProc("waveOutReset")
	procWaveOutClose      = winmm.NewProc("waveOutClose")
	procWaveOutGetNumDevs = winmm.NewProc("waveOutGetNumDevs")
	procWaveOutGetDevCaps = winmm.NewProc("waveOutGetDevCapsW")

	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procCreateEvent = kernel32.NewProc("CreateEventW")
)

const (
	callbackEvent = 0x00050000 // CALLBACK_EVENT: signal an event handle, no callback thread
	whdrDone      = 0x00000001 // WHDR_DONE: the driver is finished with this buffer
)

// The C declarations of these structs are byte-packed, but every field sits
// at its natural alignment anyway, so the Go layouts match without tricks.
// If a field is ever added or reordered, re-check that property.

type waveFormatEx struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	cbSize         uint16
}

type waveHdr struct {
	data          uintptr
	bufferLength  uint32
	bytesRecorded uint32
	user          uintptr
	flags         uint32
	loops         uint32
	next          uintptr
	reserved      uintptr
}

type waveInCaps struct {
	mid           uint16
	pid           uint16
	driverVersion uint32
	name          [32]uint16
	formats       uint32
	channels      uint16
	reserved1     uint16
}

type waveOutCaps struct {
	mid           uint16
	pid           uint16
	driverVersion uint32
	name          [32]uint16
	formats       uint32
	channels      uint16
	reserved1     uint16
	support       uint32
}

func pcmFormat() waveFormatEx {
	return waveFormatEx{
		formatTag:      1, // WAVE_FORMAT_PCM
		channels:       1,
		samplesPerSec:  SampleRate,
		avgBytesPerSec: SampleRate * 2,
		blockAlign:     2,
		bitsPerSample:  16,
	}
}

// mmErr turns an MMRESULT into an error. The codes an operator can actually
// do something about get words; the rest keep their number for searching.
func mmErr(op string, r uintptr) error {
	if r == 0 {
		return nil
	}
	var msg string
	switch r {
	case 2:
		msg = "no such device (MMSYSERR_BADDEVICEID)"
	case 4:
		msg = "device already in use by another program (MMSYSERR_ALLOCATED)"
	case 32:
		msg = "48 kHz 16-bit mono not accepted by this device (WAVERR_BADFORMAT)"
	default:
		msg = fmt.Sprintf("MMRESULT %d", r)
	}
	return fmt.Errorf("audio: %s: %s", op, msg)
}

func waveInNames() []string {
	n, _, _ := procWaveInGetNumDevs.Call()
	names := make([]string, 0, n)
	for i := uintptr(0); i < n; i++ {
		var caps waveInCaps
		if r, _, _ := procWaveInGetDevCaps.Call(i, uintptr(unsafe.Pointer(&caps)), unsafe.Sizeof(caps)); r == 0 {
			names = append(names, syscall.UTF16ToString(caps.name[:]))
		}
	}
	return names
}

func waveOutNames() []string {
	n, _, _ := procWaveOutGetNumDevs.Call()
	names := make([]string, 0, n)
	for i := uintptr(0); i < n; i++ {
		var caps waveOutCaps
		if r, _, _ := procWaveOutGetDevCaps.Call(i, uintptr(unsafe.Pointer(&caps)), unsafe.Sizeof(caps)); r == 0 {
			names = append(names, syscall.UTF16ToString(caps.name[:]))
		}
	}
	return names
}

type winmmDevice struct {
	cfg   Config
	inID  uint32
	outID uint32

	mu     sync.Mutex
	closed bool
}

// openWinMM resolves device names up front so a typo fails at startup with
// the device list in the error, not at the first transmission.
func openWinMM(cfg Config) (Device, error) {
	inID, err := pickDevice(waveInNames(), cfg.Capture)
	if err != nil {
		return nil, fmt.Errorf("audio: capture: %w", err)
	}
	outID, err := pickDevice(waveOutNames(), cfg.Playback)
	if err != nil {
		return nil, fmt.Errorf("audio: playback: %w", err)
	}
	return &winmmDevice{cfg: cfg, inID: inID, outID: outID}, nil
}

func newEvent() (syscall.Handle, error) {
	// Auto-reset, initially unsignalled. The driver signals it whenever a
	// buffer completes; auto-reset means no manual clearing between waits.
	// (Loaded from kernel32 because std syscall does not export CreateEvent.)
	ev, _, err := procCreateEvent.Call(0, 0, 0, 0)
	if ev == 0 {
		return 0, fmt.Errorf("audio: creating event: %v", err)
	}
	return syscall.Handle(ev), nil
}

func (d *winmmDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	event, err := newEvent()
	if err != nil {
		return nil, err
	}

	var h uintptr
	format := pcmFormat()
	if err := mmErr("waveInOpen", callr(procWaveInOpen,
		uintptr(unsafe.Pointer(&h)), uintptr(d.inID), uintptr(unsafe.Pointer(&format)),
		uintptr(event), 0, callbackEvent)); err != nil {
		closeEvent(event)
		return nil, err
	}

	// From waveInAddBuffer onward the driver owns these and fills them
	// asynchronously; the capture goroutine's references keep them alive
	// until it has reset the device and unprepared every header.
	chunkBytes := d.cfg.ChunkSamples * 2
	bufs := make([][]byte, waveInBuffers)
	hdrs := make([]waveHdr, waveInBuffers)
	fail := func(prepared int, err error) error {
		closeWaveIn(h, hdrs[:prepared], event)
		return err
	}
	for i := range hdrs {
		bufs[i] = make([]byte, chunkBytes)
		hdrs[i] = waveHdr{data: uintptr(unsafe.Pointer(&bufs[i][0])), bufferLength: uint32(chunkBytes)}
		if err := mmErr("waveInPrepareHeader", callr(procWaveInPrepare,
			h, uintptr(unsafe.Pointer(&hdrs[i])), unsafe.Sizeof(hdrs[i]))); err != nil {
			return nil, fail(i, err)
		}
		if err := mmErr("waveInAddBuffer", callr(procWaveInAddBuffer,
			h, uintptr(unsafe.Pointer(&hdrs[i])), unsafe.Sizeof(hdrs[i]))); err != nil {
			return nil, fail(i+1, err)
		}
	}
	if err := mmErr("waveInStart", callr(procWaveInStart, h)); err != nil {
		return nil, fail(len(hdrs), err)
	}

	out := make(chan []int16, captureQueue)
	go func() {
		defer close(out)
		defer func() {
			closeWaveIn(h, hdrs, event)
			runtime.KeepAlive(bufs)
		}()
		// Buffers complete in the order they were queued and are requeued in
		// that same order, so consuming strictly at next preserves the sample
		// stream. Scanning the ring by index would deliver audio out of order
		// whenever completions batch across the ring's wrap point — a splice
		// in the middle of a frame, and a corrupted frame is a lost frame.
		next := 0
		overruns := 0
		isDone := func(i int) bool { return hdrs[i].flags&whdrDone != 0 }
		slack := time.Duration(waveInBuffers*d.cfg.ChunkSamples) * time.Second / SampleRate
		for {
			if ctx.Err() != nil {
				return
			}
			// The timeout bounds how stale a cancellation can go unnoticed;
			// completions themselves arrive via the event.
			waitEvent(event, 200)
			for hdrs[next].flags&whdrDone != 0 {
				// Checked before this buffer goes back: once it has, the ring
				// no longer shows that the driver was left with nothing to
				// record into. The other backends report their overruns, and
				// an unreported one is a frame that silently never arrived.
				if ringRanDry(waveInBuffers, isDone) {
					overruns++
					d.cfg.Logger.Warn("audio: the sound card dropped samples — expect a corrupted or missing frame",
						"stream", "capture",
						"overruns_this_run", overruns,
						"slack", slack.Round(time.Millisecond),
						"meaning", "this machine did not keep up with the audio; check load, or run 'sterna bench'")
				}
				n := int(hdrs[next].bytesRecorded)
				// bytesToSamples copies, so the buffer can go straight back
				// to the driver before the chunk is consumed.
				chunk := bytesToSamples(bufs[next][:n&^1])
				hdrs[next].flags &^= whdrDone
				hdrs[next].bytesRecorded = 0
				requeue := mmErr("waveInAddBuffer", callr(procWaveInAddBuffer,
					h, uintptr(unsafe.Pointer(&hdrs[next])), unsafe.Sizeof(hdrs[next])))
				next = (next + 1) % waveInBuffers
				if len(chunk) > 0 {
					select {
					case out <- chunk:
					case <-ctx.Done():
						return
					}
				}
				if requeue != nil {
					// A buffer the driver refused never comes back marked
					// done. This loop consumes strictly in order, so a lap
					// later it would wait on that buffer for good while the
					// rest of the ring filled behind it, and ringRanDry could
					// never fire because one buffer is never done: a station
					// gone deaf with nothing in the log. End the stream and
					// say so instead, as the ALSA backend does for a read it
					// cannot recover; the chunk already read is delivered
					// first, because that audio is good.
					if ctx.Err() == nil {
						d.cfg.Logger.Error("audio: capture stopped", "err", requeue)
					}
					return
				}
			}
		}
	}()
	return out, nil
}

func (d *winmmDevice) Play(samples []int16) error {
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return fmt.Errorf("audio: device closed")
	}
	if len(samples) == 0 {
		return nil
	}

	event, err := newEvent()
	if err != nil {
		return err
	}
	defer closeEvent(event)

	// The header and the audio are handed to the driver by address, as plain
	// numbers the runtime does not follow, and the driver keeps both until
	// the audio has left the card: it reads the samples and writes WHDR_DONE
	// into the header from its own thread. So neither may move or be freed
	// while it has them.
	//
	// The header used to be a local variable, which the compiler kept on
	// this goroutine's stack, and a goroutine's stack is moved when it grows
	// or is shrunk at a collection. After a move the driver would set the
	// flag in memory that was no longer the header, Play would watch a copy
	// that never changed and report "playback stalled" two seconds after the
	// audio ended with the transmitter keyed, and the driver's write would
	// land in whatever had been given the old stack. Found by reading in the
	// security review of 2026-12-28; never seen in a log, and not reproduced
	// on Windows.
	//
	// Pinned rather than merely allocated: the pin is the runtime's own
	// promise that an object stays where it is and stays alive, and handing
	// the pointers to Pin is also what makes the compiler put the header on
	// the heap. Registered before the device is opened so that it is undone
	// last, after waveOutClose has run and the driver holds nothing.
	buf := samplesToBytes(samples)
	hdr := &waveHdr{data: uintptr(unsafe.Pointer(&buf[0])), bufferLength: uint32(len(buf))}
	var pin runtime.Pinner
	pin.Pin(hdr)
	pin.Pin(&buf[0])
	defer pin.Unpin()

	// The device is opened per call, mirroring the exec backends' process per
	// playback: nothing is held between transmissions, so a monitor-only or
	// idle station never owns the output device. Opening costs a few
	// milliseconds inside the txdelay the caller is already waiting out.
	var h uintptr
	format := pcmFormat()
	if err := mmErr("waveOutOpen", callr(procWaveOutOpen,
		uintptr(unsafe.Pointer(&h)), uintptr(d.outID), uintptr(unsafe.Pointer(&format)),
		uintptr(event), 0, callbackEvent)); err != nil {
		return err
	}
	// Deferred and its result dropped: by the time it runs Play already has
	// its answer, the audio either left the card or the error says it did
	// not, and a device that will not close has nothing further to be told.
	defer func() { _ = callr(procWaveOutClose, h) }()

	if err := mmErr("waveOutPrepareHeader", callr(procWaveOutPrepare,
		h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr))); err != nil {
		return err
	}
	if err := mmErr("waveOutWrite", callr(procWaveOutWrite,
		h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr))); err != nil {
		// The write's error is the one worth returning; a failed unprepare
		// after it would only replace the cause with a consequence.
		_ = callr(procWaveOutUnprepare, h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr))
		return err
	}

	// WHDR_DONE is the "audio has actually left the card" signal that PTT
	// timing depends on. The deadline turns a wedged driver into an error
	// rather than a transmitter keyed until the PTT guard trips.
	deadline := time.Now().Add(time.Duration(len(samples))*time.Second/SampleRate + 2*time.Second)
	for hdr.flags&whdrDone == 0 {
		if time.Now().After(deadline) {
			// Reset takes the buffer back from a driver that is not going to
			// finish it, which is what makes the unprepare legal. Both are
			// best effort: the stall is the error being returned, and the
			// caller unkeys on it whatever these two answer.
			_ = callr(procWaveOutReset, h)
			_ = callr(procWaveOutUnprepare, h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr))
			return fmt.Errorf("audio: playback stalled: driver did not finish %d samples in time", len(samples))
		}
		waitEvent(event, 100)
	}
	return mmErr("waveOutUnprepareHeader", callr(procWaveOutUnprepare,
		h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr)))
}

func (d *winmmDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return nil
}

func (d *winmmDevice) logger() *slog.Logger { return d.cfg.Logger }

// CaptureBacklog implements CaptureBacklogger. Known from the start: the ring
// is this file's own, not something the driver sizes.
func (d *winmmDevice) CaptureBacklog() (time.Duration, bool) {
	return winmmCaptureBacklog(d.cfg.ChunkSamples), true
}

func (d *winmmDevice) String() string {
	in, out := d.cfg.Capture, d.cfg.Playback
	if in == "" {
		in = "default"
	}
	if out == "" {
		out = "default"
	}
	return fmt.Sprintf("winmm in=%s out=%s @%d Hz", in, out, SampleRate)
}

// closeWaveIn takes a capture device down: reset, unprepare the headers that
// were prepared, close, and release the event.
//
// Reset returns every queued buffer marked done, which is what makes the
// unprepares legal.
//
// Every result is dropped, and on purpose. This runs when the stream is
// already ending — cancelled, or failed with an error that has been reported
// — and there is no second way to close a device that refuses: the cost is a
// handle held until the process exits. Reporting it would put a consequence
// in the log beside the cause, or an error after a clean shutdown.
func closeWaveIn(h uintptr, prepared []waveHdr, event syscall.Handle) {
	_ = callr(procWaveInReset, h)
	for i := range prepared {
		_ = callr(procWaveInUnprepare, h, uintptr(unsafe.Pointer(&prepared[i])), unsafe.Sizeof(prepared[i]))
	}
	_ = callr(procWaveInClose, h)
	closeEvent(event)
}

// closeEvent releases an event handle on the way out. The result is dropped
// for the same reason as in closeWaveIn: nothing can be done about a handle
// that will not close, and it is never the error the caller needs.
func closeEvent(event syscall.Handle) {
	_ = syscall.CloseHandle(event)
}

// waitEvent waits for the driver to signal event, or for ms milliseconds.
//
// Both loops that call it poll a flag afterwards, so which of the two ended
// the wait does not matter. A wait that fails outright does: it returns at
// once, and a loop that expected to sleep here would spin a core for as long
// as the stream ran. Sleeping the same time instead keeps the loop a poll,
// and the buffers still complete whether or not the event can be waited on.
func waitEvent(event syscall.Handle, ms uint32) {
	if _, err := syscall.WaitForSingleObject(event, ms); err != nil {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
}

// callr wraps LazyProc.Call for functions returning an MMRESULT, discarding
// the errno that Call fabricates even on success.
func callr(p *syscall.LazyProc, args ...uintptr) uintptr {
	r, _, _ := p.Call(args...)
	return r
}
