//go:build linux

package audio

// A native ALSA backend: ioctls straight to /dev/snd, no libasound, no cgo.
//
// It exists because of a bug that took an evening to find and would have taken
// none if this had been written first. Audio piped in from arecord degraded
// after about twenty seconds of continuous traffic: frames decoded perfectly,
// then arrived late, then stopped. Nothing was logged, because a pipe cannot
// carry the news. The kernel had told arecord the capture ring overflowed,
// arecord had written "overrun!!!" to a file descriptor, and the modem — which
// could not have acted on it anyway — was not reading it.
//
// Here that same event is read() returning EPIPE. It gets a warning with a
// running count, and the stream is re-prepared and restarted rather than
// quietly staying dead. Overruns become a number an operator can watch instead
// of a mystery.
//
// Two other things follow from owning the stream. The period and buffer sizes
// are ours to choose, which is the actual control for trading latency against
// how long a scheduling delay has to last before it costs audio; arecord picks
// them for you. And there is one process and one copy of every sample rather
// than two of each, which is not nothing on a Raspberry Pi 3.
//
// What is given up is alsa-lib's plugin layer: no .asoundrc, no dmix, no
// automatic rate, format or channel conversion, and no "default" device beyond
// the first card that has the stream. Only S16_LE at 48 kHz is negotiated.
// Every USB sound card offers that natively on capture; playback is commonly
// stereo-only, which is handled here by duplicating mono rather than by
// failing. A card that genuinely cannot do it says so at startup and names
// -audio alsa-exec, which goes back through plughw and will convert anything.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// alsaPeriods is how many periods the ring holds. A period is ChunkSamples —
// 100 ms by default — so eight of them means a stall has to last most of a
// second before any audio is actually lost. Larger would only defer the moment
// a receiver that cannot keep up finds out, and finding out is the point.
const alsaPeriods = 8

// ---------------------------------------------------------------------------
// ioctl plumbing
// ---------------------------------------------------------------------------

// Request encoding, from asm-generic/ioctl.h: 2 direction bits, 14 size bits,
// 8 type bits, 8 number bits. Every architecture this targets (arm, arm64,
// amd64, 386) uses that layout. The ones that do not — mips, sparc, powerpc —
// would need different shifts here, and would fail loudly rather than subtly:
// the size is part of the request number, so a mismatch is ENOTTY, never a
// misread struct.
const (
	iocNRShift   = 0
	iocTypeShift = 8
	iocSizeShift = 16
	iocDirShift  = 30

	iocNone  = 0
	iocWrite = 1
	iocRead  = 2

	pcmIoctlType = 'A'
)

func iocEncode(dir, nr uintptr, size uintptr) uintptr {
	return dir<<iocDirShift | size<<iocSizeShift | pcmIoctlType<<iocTypeShift | nr<<iocNRShift
}

var (
	pcmVersionIoctl  = iocEncode(iocRead, 0x00, 4)
	pcmHwRefineIoctl = iocEncode(iocRead|iocWrite, 0x10, unsafe.Sizeof(hwParams{}))
	pcmHwParamsIoctl = iocEncode(iocRead|iocWrite, 0x11, unsafe.Sizeof(hwParams{}))
	pcmSwParamsIoctl = iocEncode(iocRead|iocWrite, 0x13, unsafe.Sizeof(swParams{}))
	pcmPrepareIoctl  = iocEncode(iocNone, 0x40, 0)
	pcmStartIoctl    = iocEncode(iocNone, 0x42, 0)
	pcmDropIoctl     = iocEncode(iocNone, 0x43, 0)
	pcmDrainIoctl    = iocEncode(iocNone, 0x44, 0)
)

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

func ioctlNoArg(fd int, req uintptr) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, 0); errno != 0 {
		return errno
	}
	return nil
}

// ---------------------------------------------------------------------------
// The kernel's parameter structures
// ---------------------------------------------------------------------------

// These mirror struct snd_mask, snd_interval, snd_pcm_hw_params and
// snd_pcm_sw_params from include/uapi/sound/asound.h. Their sizes are baked
// into the ioctl request numbers above, so alsa_linux_test.go asserts them
// against the values computed from the C definitions. If a layout is ever
// wrong the ioctl fails with ENOTTY, but a test that says which field moved is
// a better morning than a modem that will not start.

type mask struct {
	bits [8]uint32 // SNDRV_MASK_MAX / 32
}

// interval is snd_interval. The four flags are a C bitfield in one unsigned
// int; on the little-endian targets this builds for, bit 0 is the first
// member declared.
type interval struct {
	min, max uint32
	flags    uint32
}

const (
	intervalOpenMin = 1 << 0
	intervalOpenMax = 1 << 1
	intervalInteger = 1 << 2
	intervalEmpty   = 1 << 3
)

// Parameter indices. The masks and the intervals are each stored as one array,
// indexed by these minus the first of their kind.
const (
	hwParamAccess    = 0
	hwParamFormat    = 1
	hwParamSubformat = 2
	hwParamFirstMask = hwParamAccess

	hwParamSampleBits    = 8
	hwParamFrameBits     = 9
	hwParamChannels      = 10
	hwParamRate          = 11
	hwParamPeriodSize    = 13
	hwParamPeriods       = 15
	hwParamBufferSize    = 17
	hwParamFirstInterval = hwParamSampleBits
)

const (
	accessRWInterleaved = 3 // SNDRV_PCM_ACCESS_RW_INTERLEAVED
	formatS16LE         = 2 // SNDRV_PCM_FORMAT_S16_LE
	subformatStd        = 0 // SNDRV_PCM_SUBFORMAT_STD
)

// hwParams is struct snd_pcm_hw_params. fifoSize is snd_pcm_uframes_t, which
// is a C unsigned long — Go's uint is the same width on every Linux port, so
// the struct size follows the kernel's on both 32- and 64-bit.
type hwParams struct {
	flags     uint32
	masks     [3]mask
	mres      [5]mask
	intervals [12]interval
	ires      [9]interval
	rmask     uint32
	cmask     uint32
	info      uint32
	msbits    uint32
	rateNum   uint32
	rateDen   uint32
	fifoSize  uint
	reserved  [64]byte
}

// swParams is struct snd_pcm_sw_params.
type swParams struct {
	tstampMode       int32
	periodStep       uint32
	sleepMin         uint32
	availMin         uint
	xferAlign        uint
	startThreshold   uint
	stopThreshold    uint
	silenceThreshold uint
	silenceSize      uint
	boundary         uint
	proto            uint32
	tstampType       uint32
	reserved         [56]byte
}

// init opens every parameter up to anything the card will accept, which is the
// state the kernel's refinement expects to narrow from.
func (p *hwParams) init() {
	*p = hwParams{}
	for i := range p.masks {
		// Two words covers every access type and format the kernel defines;
		// the rest of the 256-bit mask is unused space.
		p.masks[i].bits[0] = ^uint32(0)
		p.masks[i].bits[1] = ^uint32(0)
	}
	for i := range p.intervals {
		p.intervals[i].max = ^uint32(0)
	}
	p.rmask = ^uint32(0)
	p.info = ^uint32(0)
}

func (p *hwParams) setMask(param int, bit uint) {
	m := &p.masks[param-hwParamFirstMask]
	m.bits = [8]uint32{}
	m.bits[bit>>5] |= 1 << (bit & 31)
}

// setExact pins a parameter to one value.
func (p *hwParams) setExact(param int, v uint32) {
	i := &p.intervals[param-hwParamFirstInterval]
	i.min, i.max = v, v
	i.flags |= intervalInteger
}

// setMin sets a floor and lets the card choose above it, which is how the
// period size is asked for: drivers have their own granularity and refusing
// anything but an exact figure fails for no good reason.
func (p *hwParams) setMin(param int, v uint32) {
	p.intervals[param-hwParamFirstInterval].min = v
}

// get reads a parameter back after the kernel has resolved it.
func (p *hwParams) get(param int) uint32 {
	return p.intervals[param-hwParamFirstInterval].min
}

func (p *hwParams) rangeOf(param int) (lo, hi uint32) {
	i := p.intervals[param-hwParamFirstInterval]
	return i.min, i.max
}

// ---------------------------------------------------------------------------
// One open PCM stream
// ---------------------------------------------------------------------------

type pcmStream struct {
	fd       int
	path     string
	channels int
	period   int // frames
	buffer   int // frames
}

func (s *pcmStream) frameBytes() int { return 2 * s.channels }

// slack is how long this machine may stall before audio is actually lost.
func (s *pcmStream) slack() time.Duration { return framesAsDuration(s.buffer) }

// minUsableSlack is the least buffering a device may have and still be picked
// automatically. A quarter of a second is not generous — it is the point below
// which a Raspberry Pi sharing itself with a client and rig control will drop
// samples for ordinary reasons. A device named explicitly is opened anyway,
// with a warning; this bar only governs what gets chosen unasked.
const minUsableSlack = 250 * time.Millisecond

// openPCM negotiates one direction of one card.
//
// The channel count is the interesting part. Capture on a USB fob is mono and
// playback is almost always stereo-only, so a modem that insists on one
// channel cannot transmit at all. Rather than fail, take what the card offers:
// duplicate mono across both channels going out, and use the left channel
// coming in. That is what plughw was silently doing for us before.
func openPCM(card, dev int, playback bool, periodFrames int, log *slog.Logger) (*pcmStream, error) {
	suffix := "c"
	if playback {
		suffix = "p"
	}
	path := fmt.Sprintf("/dev/snd/pcmC%dD%d%s", card, dev, suffix)

	// Opened non-blocking so that a device another program already holds fails
	// here with EBUSY instead of waiting for it, then switched to blocking for
	// the transfers themselves.
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, describeOpenError(err, path))
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		syscall.Close(fd) //nolint:errcheck // already failing
		return nil, fmt.Errorf("%s: switching to blocking mode: %w", path, err)
	}

	// Ask for the ideal shape first and settle for less rather than refusing to
	// start. Drivers differ wildly in what buffer geometry they will accept —
	// a USB fob takes almost anything, a laptop's DSP-fronted codec has its own
	// ideas — and a modem that will not open a perfectly usable card because it
	// could not have exactly eight periods is a modem nobody can run. What was
	// actually negotiated is logged, so a card that grants little slack shows
	// up as a small number rather than as unexplained overruns later.
	// The last step matters as much as the first. Some drivers "prefer" a 1 ms
	// period and a 16 ms ring, which a modem cannot live in: any scheduling
	// delay longer than a blink costs audio. So the fallbacks give up the
	// period size before they give up the total slack, and ask for the
	// driver's own choice only as a last resort.
	wantPeriod := uint32(periodFrames)              //nolint:gosec // caller-bounded
	wantSlack := uint32(periodFrames * alsaPeriods) //nolint:gosec // caller-bounded
	sizings := []struct {
		what         string
		periodFloor  uint32
		bufferFloor  uint32
		exactPeriods bool
	}{
		{"the period and buffer this modem wants", wantPeriod, 0, true},
		{"our period, the driver's buffer", wantPeriod, wantSlack, false},
		{"a smaller period, but the slack we need", 0, wantSlack, false},
		{"whatever the driver prefers", 0, 0, false},
	}

	s := &pcmStream{fd: fd, path: path}
	var lastErr error
	for _, channels := range []int{1, 2} {
		for _, sizing := range sizings {
			var hp hwParams
			hp.init()
			hp.setMask(hwParamAccess, accessRWInterleaved)
			hp.setMask(hwParamFormat, formatS16LE)
			hp.setMask(hwParamSubformat, subformatStd)
			hp.setExact(hwParamSampleBits, 16)
			hp.setExact(hwParamFrameBits, uint32(16*channels)) //nolint:gosec // 16 or 32
			hp.setExact(hwParamChannels, uint32(channels))     //nolint:gosec // 1 or 2
			hp.setExact(hwParamRate, SampleRate)
			if sizing.periodFloor > 0 {
				hp.setMin(hwParamPeriodSize, sizing.periodFloor)
			}
			if sizing.bufferFloor > 0 {
				hp.setMin(hwParamBufferSize, sizing.bufferFloor)
			}
			if sizing.exactPeriods {
				hp.setExact(hwParamPeriods, alsaPeriods)
			}
			if err := ioctl(fd, pcmHwParamsIoctl, unsafe.Pointer(&hp)); err != nil {
				lastErr = err
				continue
			}
			s.channels = channels
			s.period = int(hp.get(hwParamPeriodSize))
			s.buffer = int(hp.get(hwParamBufferSize))
			log.Debug("audio: negotiated", "device", path, "took", sizing.what,
				"channels", channels, "period_frames", s.period, "buffer_frames", s.buffer)
			break
		}
		if s.channels != 0 {
			break
		}
	}
	if s.channels == 0 {
		err := noConfiguration(path, lastErr, describeSupported(fd))
		syscall.Close(fd) //nolint:errcheck // already failing
		return nil, err
	}
	if s.period <= 0 || s.buffer < s.period {
		err := fmt.Errorf("%s: the driver reported an unusable buffer geometry: period %d, buffer %d",
			path, s.period, s.buffer)
		syscall.Close(fd) //nolint:errcheck // already failing
		return nil, err
	}
	if s.slack() < minUsableSlack {
		// Said out loud rather than refused: the operator named this device, and
		// a modem that runs badly on the hardware you have beats one that will
		// not start. It does mean the overrun warnings to come are the card's
		// doing and not the machine's.
		log.Warn("audio: this card allows very little buffering, so expect overruns under any load",
			"device", path, "slack", s.slack().Round(time.Millisecond),
			"wanted", framesAsDuration(periodFrames*alsaPeriods).Round(time.Millisecond))
	}

	if err := s.configureSoftware(playback); err != nil {
		syscall.Close(fd) //nolint:errcheck // already failing
		return nil, err
	}
	if err := ioctlNoArg(fd, pcmPrepareIoctl); err != nil {
		syscall.Close(fd) //nolint:errcheck // already failing
		return nil, fmt.Errorf("%s: preparing: %w", path, err)
	}
	return s, nil
}

// errNoConfiguration marks a card that opened but will not carry the one
// format this backend speaks, as distinct from one that would not open at
// all. The difference decides the advice: alsa-lib's plug layer converts
// formats, so the first has a way out through -audio alsa-exec, and a card
// another program holds is not helped by it.
var errNoConfiguration = errors.New("no 48 kHz 16-bit configuration")

// noConfiguration is openPCM's refusal of a card that offers no configuration
// it can use. offers is describeSupported's account of what the card would
// accept instead, which is the part of the message that says what to change.
func noConfiguration(path string, err error, offers string) error {
	return fmt.Errorf("%s: %w: %w%s", path, errNoConfiguration, err, offers)
}

func (s *pcmStream) configureSoftware(playback bool) error {
	var version int32
	if err := ioctl(s.fd, pcmVersionIoctl, unsafe.Pointer(&version)); err != nil {
		return fmt.Errorf("%s: reading the PCM protocol version: %w", s.path, err)
	}

	var sp swParams
	sp.periodStep = 1
	sp.proto = uint32(version) //nolint:gosec // a version word, echoed back
	// Wake once a period rather than once a frame; zero is rejected outright.
	sp.availMin = uint(s.period) //nolint:gosec // bounded by the negotiated buffer
	// Stop on overrun or underrun rather than free-wheeling over the top of
	// the ring. Free-wheeling is quieter and worse: samples still go missing,
	// but the stream keeps running and never says so. This is the setting that
	// turns a lost frame into a logged EPIPE.
	sp.stopThreshold = uint(s.buffer) //nolint:gosec // bounded by the negotiated buffer
	if playback {
		// Start once the ring is full, and let drain start it if a whole
		// transmission fits inside the ring — which for anything under 800 ms
		// it does. That way the card never begins playing a frame it might
		// have to wait in the middle of.
		sp.startThreshold = uint(s.buffer) //nolint:gosec // bounded by the negotiated buffer
	} else {
		sp.startThreshold = 1
	}
	if err := ioctl(s.fd, pcmSwParamsIoctl, unsafe.Pointer(&sp)); err != nil {
		return fmt.Errorf("%s: setting software parameters: %w", s.path, err)
	}
	return nil
}

func (s *pcmStream) start() error {
	if err := ioctlNoArg(s.fd, pcmStartIoctl); err != nil {
		return fmt.Errorf("%s: starting: %w", s.path, err)
	}
	return nil
}

// recover restarts a stream the kernel stopped. Used after an overrun, and
// after a resume from suspend, which presents identically from here.
func (s *pcmStream) recover() error {
	if err := ioctlNoArg(s.fd, pcmPrepareIoctl); err != nil {
		return fmt.Errorf("%s: re-preparing after a dropout: %w", s.path, err)
	}
	return s.start()
}

func (s *pcmStream) close() {
	_ = ioctlNoArg(s.fd, pcmDropIoctl)
	_ = syscall.Close(s.fd)
}

// readPeriod fills buf, which must be a whole number of frames. The kernel's
// read is frame-granular and blocking, so it returns after at most one period
// of audio; that is what bounds how long a cancelled capture takes to notice.
// It cannot block forever even if the card stops producing — the driver's own
// wait times out after ten seconds and reports an error.
func (s *pcmStream) readPeriod(buf []byte) error {
	for off := 0; off < len(buf); {
		n, err := syscall.Read(s.fd, buf[off:])
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return err
		case n <= 0:
			return syscall.EIO
		}
		off += n
	}
	return nil
}

func (s *pcmStream) writeAll(buf []byte) error {
	for off := 0; off < len(buf); {
		n, err := syscall.Write(s.fd, buf[off:])
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return err
		case n <= 0:
			return syscall.EIO
		}
		off += n
	}
	return nil
}

// drain blocks until everything written has actually left the card, and starts
// the stream if the whole transmission fitted in the ring. This is the signal
// PTT timing depends on: returning early would unkey mid-transmission.
func (s *pcmStream) drain() error {
	if err := ioctlNoArg(s.fd, pcmDrainIoctl); err != nil {
		return fmt.Errorf("%s: draining: %w", s.path, err)
	}
	return nil
}

// describeSupported asks the card what it would accept, so a failure to
// negotiate says something more useful than "invalid argument".
//
// The format has to be in here. A laptop's on-board DSP will happily report
// 48 kHz and two channels and still refuse everything, because what it will
// not do is 16-bit — and an error that lists only the rate and the channels
// sends you looking in the wrong two places.
func describeSupported(fd int) string {
	var hp hwParams
	hp.init()
	hp.setMask(hwParamAccess, accessRWInterleaved)
	if err := ioctl(fd, pcmHwRefineIoctl, unsafe.Pointer(&hp)); err != nil {
		return ""
	}
	rmin, rmax := hp.rangeOf(hwParamRate)
	cmin, cmax := hp.rangeOf(hwParamChannels)
	return fmt.Sprintf(" (the card offers %s Hz, %s channels, and %s)",
		describeRange(rmin, rmax), describeRange(cmin, cmax),
		describeFormats(hp.masks[hwParamFormat-hwParamFirstMask]))
}

func describeRange(lo, hi uint32) string {
	if lo == hi {
		return strconv.FormatUint(uint64(lo), 10)
	}
	return fmt.Sprintf("%d-%d", lo, hi)
}

// formatNames covers the formats a sound card in this line of work actually
// offers. Anything else is printed by number, which is still enough to look up.
var formatNames = map[int]string{
	0: "S8", 1: "U8", 2: "S16_LE", 3: "S16_BE", 4: "U16_LE", 5: "U16_BE",
	6: "S24_LE", 7: "S24_BE", 10: "S32_LE", 11: "S32_BE",
	14: "FLOAT_LE", 15: "FLOAT_BE", 20: "MU_LAW", 21: "A_LAW",
	32: "S24_3LE", 33: "S24_3BE", 36: "S20_3LE", 40: "S18_3LE",
	53: "S20_LE", 54: "S20_BE",
}

func describeFormats(m mask) string {
	var names []string
	for bit := 0; bit < 64; bit++ {
		if m.bits[bit>>5]&(1<<(bit&31)) == 0 {
			continue
		}
		if name, ok := formatNames[bit]; ok {
			names = append(names, name)
		} else {
			names = append(names, "format "+strconv.Itoa(bit))
		}
	}
	if len(names) == 0 {
		return "no format this build understands"
	}
	return strings.Join(names, "/")
}

func describeOpenError(err error, path string) error {
	switch {
	case errors.Is(err, syscall.EBUSY):
		return fmt.Errorf("%w — another program is using this card (check for a stray arecord, aplay, pulseaudio or another sterna)", err)
	case errors.Is(err, syscall.EACCES):
		return fmt.Errorf("%w — %s is not readable by this user; the audio group usually grants it", err, path)
	case errors.Is(err, syscall.ENOENT):
		return fmt.Errorf("%w — no such sound device; run 'sterna devices'", err)
	default:
		return err
	}
}

// ---------------------------------------------------------------------------
// The Device
// ---------------------------------------------------------------------------

type alsaDevice struct {
	cfg Config
	log *slog.Logger

	inCard, inDev   int
	outCard, outDev int
	inName, outName string

	closed      atomic.Bool
	mu          sync.Mutex
	captureDone chan struct{}

	// backlogFrames is the most the capture path can hold, set when Capture
	// has opened the stream and knows the ring the driver granted. Zero
	// until then. See CaptureBacklog.
	backlogFrames atomic.Int64
}

// alsaBacklogFrames is the most captured audio the ALSA path can hold, in
// frames: the kernel's ring, and the tail every backend shares, whose chunks
// here are one period each.
//
// The ring is counted at the size the driver granted, not the eight periods
// asked for: openPCM falls back to the driver's own buffer on a card that
// refuses ours, and that can be deeper. It is a true ceiling because the
// stream stops when the ring fills (stopThreshold is the buffer size) and
// recovering from that re-prepares the stream, which empties it. Audio older
// than the ring is destroyed, never delivered late.
func alsaBacklogFrames(buffer, period int) int {
	return buffer + queuedChunks*period
}

// CaptureBacklog implements CaptureBacklogger. Unknown until Capture has
// opened the stream: the ring's size is the driver's answer, not ours.
func (d *alsaDevice) CaptureBacklog() (time.Duration, bool) {
	frames := int(d.backlogFrames.Load())
	if frames == 0 {
		return 0, false
	}
	return framesAsDuration(frames), true
}

// openALSA resolves both devices up front so a wrong name fails at startup
// with the available devices in the message, not at the first transmission —
// and opens each one once, so a device that is busy or cannot carry the
// waveform fails there too, with the reason.
func openALSA(cfg Config) (Device, error) {
	// Every device is opened here the way Capture and Play will open it,
	// named or not. When none is named, a card is chosen on what this open
	// reports rather than by taking the first node, which on any laptop is the
	// on-board codec. A named device is held to it as well. It used to be
	// opened first by the first Play, which runs after the transmitter has
	// been keyed: a card held by another program — often another sterna — or
	// one that cannot do 16-bit keyed the radio, sent nothing, and unkeyed on
	// an error, on every transmission, with a startup log that looked healthy.
	probe := func(card, dev int, playback bool) (time.Duration, error) {
		s, err := openPCM(card, dev, playback, cfg.ChunkSamples, cfg.Logger)
		if err != nil {
			return 0, err
		}
		slack := s.slack()
		s.close()
		return slack, nil
	}
	// A radio interface is one card carrying both directions, so naming one
	// direction names the card, and an unnamed other direction follows it.
	// The named side is resolved first so the other knows which card it is.
	// Without this, naming only -in on a bench host with two USB fobs would
	// leave the playback side to choose between two radio interfaces.
	var inCard, inDev, outCard, outDev int
	var inName, outName string
	resolveIn := func(partner int) (err error) {
		inCard, inDev, inName, err = resolveALSA(cfg.Capture, false, partner, probe, cfg.Logger)
		if err != nil {
			return fmt.Errorf("audio: capture device: %w", err)
		}
		return nil
	}
	resolveOut := func(partner int) (err error) {
		outCard, outDev, outName, err = resolveALSA(cfg.Playback, true, partner, probe, cfg.Logger)
		if err != nil {
			return fmt.Errorf("audio: playback device: %w", err)
		}
		return nil
	}
	if alsaUnnamed(cfg.Capture) && !alsaUnnamed(cfg.Playback) {
		if err := resolveOut(noPartner); err != nil {
			return nil, err
		}
		if err := resolveIn(outCard); err != nil {
			return nil, err
		}
	} else {
		if err := resolveIn(noPartner); err != nil {
			return nil, err
		}
		partner := noPartner
		if !alsaUnnamed(cfg.Capture) {
			partner = inCard
		}
		if err := resolveOut(partner); err != nil {
			return nil, err
		}
	}
	return &alsaDevice{
		cfg: cfg, log: cfg.Logger,
		inCard: inCard, inDev: inDev, inName: inName,
		outCard: outCard, outDev: outDev, outName: outName,
	}, nil
}

func (d *alsaDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	s, err := openPCM(d.inCard, d.inDev, false, d.cfg.ChunkSamples, d.log)
	if err != nil {
		return nil, fmt.Errorf("audio: capture: %w", err)
	}
	if err := s.start(); err != nil {
		s.close()
		return nil, fmt.Errorf("audio: capture: %w", err)
	}
	d.log.Info("audio: capture running",
		"device", fmt.Sprintf("hw:%d,%d", d.inCard, d.inDev), "card", d.inName,
		"channels", s.channels,
		"period", framesAsDuration(s.period).Round(time.Millisecond),
		"slack_before_overrun", framesAsDuration(s.buffer).Round(time.Millisecond))

	d.backlogFrames.Store(int64(alsaBacklogFrames(s.buffer, s.period)))

	out := make(chan []int16, captureQueue)
	done := make(chan struct{})
	d.mu.Lock()
	d.captureDone = done
	d.mu.Unlock()

	go func() {
		defer close(done)
		defer close(out)
		defer s.close()
		d.captureLoop(ctx, s, s, out)
	}()
	return out, nil
}

// periodReader is the part of a running capture stream the loop below drives:
// reading a period, and restarting after the kernel stopped the stream. A
// *pcmStream is the only one outside the tests, which have no sound card and
// supply the overruns and errors a card would.
type periodReader interface {
	readPeriod(buf []byte) error
	recover() error
}

// captureLoop reads periods from rd and hands them on as mono chunks until
// the capture is cancelled, the device is closed, or the stream fails for
// good. s says what the stream is (its period, channels, slack and name); rd
// is s itself except in a test.
func (d *alsaDevice) captureLoop(ctx context.Context, s *pcmStream, rd periodReader, out chan<- []int16) {
	raw := make([]byte, s.period*s.frameBytes())
	overruns := 0
	for {
		if ctx.Err() != nil || d.closed.Load() {
			return
		}
		err := rd.readPeriod(raw)
		switch {
		case err == nil:
		case errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ESTRPIPE):
			// EPIPE is an overrun: the ring filled because this process did
			// not read fast enough, and the kernel stopped the stream
			// rather than overwrite audio behind our back. ESTRPIPE is the
			// same shape of problem after a suspend. Either way samples are
			// gone, a frame in flight is lost, and saying so is the whole
			// reason this backend exists.
			overruns++
			d.log.Warn("audio: capture overrun — the sound card dropped samples and any frame in progress is lost",
				"device", fmt.Sprintf("hw:%d,%d", d.inCard, d.inDev),
				"overruns_this_run", overruns,
				"slack", framesAsDuration(s.buffer).Round(time.Millisecond),
				"meaning", "this machine did not keep up with the audio; check load, or run 'sterna bench'")
			if rerr := rd.recover(); rerr != nil {
				d.log.Error("audio: capture could not be restarted", "err", rerr)
				return
			}
			continue
		default:
			if ctx.Err() == nil && !d.closed.Load() {
				d.log.Error("audio: capture stopped", "device", s.path, "err", err)
			}
			return
		}

		chunk := monoFromInterleaved(raw, s.channels)
		select {
		case out <- chunk:
		case <-ctx.Done():
			return
		}
	}
}

func (d *alsaDevice) Play(samples []int16) error {
	if d.closed.Load() {
		return fmt.Errorf("audio: device closed")
	}
	if len(samples) == 0 {
		return nil
	}
	// Opened per transmission, like the other backends: an idle or
	// monitor-only station never holds the output device, and the few
	// milliseconds it costs are spent inside the txdelay the caller is
	// already waiting out.
	s, err := openPCM(d.outCard, d.outDev, true, d.cfg.ChunkSamples, d.log)
	if err != nil {
		return fmt.Errorf("audio: playback: %w", err)
	}
	defer s.close()
	return playOn(s, s.channels, samples)
}

// periodWriter is the part of a playback stream a transmission needs. As
// with periodReader, a *pcmStream is the only one outside the tests.
type periodWriter interface {
	writeAll(buf []byte) error
	drain() error
}

// playOn writes one transmission to an open playback stream and returns when
// it has left the card.
func playOn(s periodWriter, channels int, samples []int16) error {
	if err := s.writeAll(interleavedFromMono(samples, channels)); err != nil {
		if errors.Is(err, syscall.EPIPE) {
			// The card ran out of audio mid-transmission. What went out was a
			// frame with a hole in it, which the other end will fail on CRC —
			// report it rather than return success for a wasted transmission.
			return fmt.Errorf("audio: playback underran: the transmission was corrupted and will not decode")
		}
		return fmt.Errorf("audio: writing playback samples: %w", err)
	}
	return s.drain()
}

func (d *alsaDevice) Close() error {
	d.closed.Store(true)
	d.mu.Lock()
	done := d.captureDone
	d.mu.Unlock()
	if done == nil {
		return nil
	}
	// The capture goroutine owns its file descriptor and closes it itself,
	// which is what makes closing safe while it is blocked in a read. It
	// checks between reads, so it notices within one period.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		d.log.Warn("audio: capture did not stop promptly; the device may stay busy briefly")
	}
	return nil
}

func (d *alsaDevice) logger() *slog.Logger { return d.log }

func (d *alsaDevice) String() string {
	return fmt.Sprintf("alsa in=hw:%d,%d (%s) out=hw:%d,%d (%s) @%d Hz",
		d.inCard, d.inDev, d.inName, d.outCard, d.outDev, d.outName, SampleRate)
}

func framesAsDuration(frames int) time.Duration {
	return time.Duration(frames) * time.Second / SampleRate
}

// monoFromInterleaved converts a captured period to the mono stream the modem
// works in. On a two-channel card it takes the left channel rather than
// averaging: only one channel is wired to the radio, and mixing it with a
// silent one would throw away 6 dB for nothing.
func monoFromInterleaved(b []byte, channels int) []int16 {
	if channels == 1 {
		return bytesToSamples(b)
	}
	stride := 2 * channels
	out := make([]int16, len(b)/stride)
	for i := range out {
		out[i] = int16(uint16(b[i*stride]) | uint16(b[i*stride+1])<<8) //nolint:gosec // PCM sample reinterpretation
	}
	return out
}

// interleavedFromMono is the reverse, duplicating across channels so that a
// stereo-only card puts the transmission on both — including whichever one the
// interface cable happens to use.
func interleavedFromMono(s []int16, channels int) []byte {
	if channels == 1 {
		return samplesToBytes(s)
	}
	out := make([]byte, len(s)*2*channels)
	for i, v := range s {
		u := uint16(v) //nolint:gosec // PCM sample reinterpretation
		for c := 0; c < channels; c++ {
			out[(i*channels+c)*2] = byte(u)
			out[(i*channels+c)*2+1] = byte(u >> 8)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Finding devices
// ---------------------------------------------------------------------------

type soundCard struct {
	index int
	id    string // the short name, what CARD= matches
	desc  string
}

type pcmNode struct {
	card, dev int
}

// readSoundCards parses /proc/asound/cards, whose lines look like
//
//	0 [Device         ]: USB-Audio - USB PnP Sound Device
//	                     C-Media Electronics Inc. USB PnP Sound Device at ...
func readSoundCards() []soundCard {
	raw, err := os.ReadFile("/proc/asound/cards")
	if err != nil {
		return nil
	}
	var cards []soundCard
	for _, line := range strings.Split(string(raw), "\n") {
		lo := strings.IndexByte(line, '[')
		hi := strings.IndexByte(line, ']')
		if lo < 0 || hi < lo {
			continue
		}
		index, err := strconv.Atoi(strings.TrimSpace(line[:lo]))
		if err != nil {
			continue
		}
		cards = append(cards, soundCard{
			index: index,
			id:    strings.TrimSpace(line[lo+1 : hi]),
			desc:  strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[hi+1:]), ":")),
		})
	}
	return cards
}

// pcmNodes lists the PCM devices that exist in one direction, in card order.
func pcmNodes(playback bool) []pcmNode {
	entries, err := os.ReadDir("/dev/snd")
	if err != nil {
		return nil
	}
	want := byte('c')
	if playback {
		want = 'p'
	}
	var nodes []pcmNode
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "pcmC") || name[len(name)-1] != want {
			continue
		}
		body := name[len("pcmC") : len(name)-1]
		sep := strings.IndexByte(body, 'D')
		if sep < 0 {
			continue
		}
		card, err1 := strconv.Atoi(body[:sep])
		dev, err2 := strconv.Atoi(body[sep+1:])
		if err1 != nil || err2 != nil {
			continue
		}
		nodes = append(nodes, pcmNode{card: card, dev: dev})
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].card != nodes[j].card {
			return nodes[i].card < nodes[j].card
		}
		return nodes[i].dev < nodes[j].dev
	})
	return nodes
}

// probeFunc opens a device as Capture or Play will and reports how much
// buffering it granted, or why it would not open. It reports rather than
// judges, because what is enough depends on who chose the device: one picked
// on the operator's behalf needs enough slack to run a modem on, and one the
// operator named is used however little it grants, with openPCM's warning.
// Nil skips the open, which is what the unit tests do when the open is not
// what they are testing.
type probeFunc func(card, dev int, playback bool) (slack time.Duration, err error)

// resolveALSA turns whatever the operator typed into a card and device number.
//
// It accepts the alsa-lib spellings — including "plughw:CARD=Device,DEV=0" —
// because those are what is already written in everybody's notes and scripts,
// and this backend is meant to be a drop-in for the one that used them. The
// plug prefix is accepted and then ignored: there is no plugin layer here to
// do any converting. That is a real difference and not a hidden one, because
// the only conversion it was doing for us is done explicitly instead, and
// anything else fails at startup with the card's actual capabilities named.
//
// partner is the card the other direction was named on, or noPartner; an
// unnamed spec follows it. See pickUnnamedALSA.
func resolveALSA(spec string, playback bool, partner int, probe probeFunc, log *slog.Logger) (card, dev int, label string, err error) {
	return chooseALSA(spec, pcmNodes(playback), readSoundCards(), playback, partner, probe, log)
}

// chooseALSA is resolveALSA with the machine taken out of it: the devices and
// cards are given rather than read, so that both a named and an unnamed spec
// can be tested without a sound card.
func chooseALSA(spec string, nodes []pcmNode, cards []soundCard, playback bool, partner int, probe probeFunc, log *slog.Logger) (card, dev int, label string, err error) {
	direction := "capture"
	if playback {
		direction = "playback"
	}
	if len(nodes) == 0 {
		return 0, 0, "", fmt.Errorf("no %s device found under /dev/snd", direction)
	}

	s := alsaSpecBody(spec)
	if alsaUnnamed(spec) {
		n, how, err := pickUnnamedALSA(nodes, cards, playback, partner, probe)
		if err != nil {
			return 0, 0, "", err
		}
		if log != nil {
			device, card := fmt.Sprintf("hw:%d,%d", n.card, n.dev), cardLabel(cards, n.card)
			switch how {
			case choseNamedCard:
				log.Info("audio: no "+direction+" device named; using the card named with "+alsaFlag(!playback),
					"device", device, "card", card)
			case choseRadio:
				log.Info("audio: no "+direction+" device named; chose the only card that looks like a radio interface",
					"device", device, "card", card)
			default:
				log.Warn("audio: no "+direction+" device named and no card looks like a radio interface; "+
					"using the first one that fits — name the radio's card with "+alsaFlag(playback)+" if this is not it",
					"device", device, "card", card)
			}
		}
		return n.card, n.dev, cardLabel(cards, n.card), nil
	}

	// CARD=/DEV= in any order, or the positional "1,0" form, or just a card.
	var positional []string
	wantCard, wantDev := "", -1
	for _, field := range strings.Split(s, ",") {
		field = strings.TrimSpace(field)
		key, value, isPair := strings.Cut(field, "=")
		if !isPair {
			positional = append(positional, field)
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToUpper(strings.TrimSpace(key)) {
		case "CARD":
			wantCard = value
		case "DEV":
			n, convErr := strconv.Atoi(value)
			if convErr != nil {
				return 0, 0, "", fmt.Errorf("DEV=%q is not a number", value)
			}
			wantDev = n
		case "SUBDEV":
			// Subdevices are an alsa-lib concept for sharing one PCM; there is
			// nothing to share here.
		default:
			return 0, 0, "", fmt.Errorf("unknown device option %q in %q", key, spec)
		}
	}
	if len(positional) > 0 && wantCard == "" {
		wantCard = positional[0]
	}
	if len(positional) > 1 && wantDev < 0 {
		n, convErr := strconv.Atoi(positional[1])
		if convErr != nil {
			return 0, 0, "", fmt.Errorf("device number %q is not a number", positional[1])
		}
		wantDev = n
	}

	index, err := matchCard(cards, nodes, wantCard)
	if err != nil {
		return 0, 0, "", fmt.Errorf("%w\navailable %s devices:\n%s", err, direction, describeNodes(nodes, cards))
	}
	if wantDev < 0 {
		for _, n := range nodes {
			if n.card == index {
				wantDev = n.dev
				break
			}
		}
	}
	for _, n := range nodes {
		if n.card == index && n.dev == wantDev {
			if err := checkNamedALSA(n, cards, playback, probe); err != nil {
				return 0, 0, "", err
			}
			return index, wantDev, cardLabel(cards, index), nil
		}
	}
	return 0, 0, "", fmt.Errorf("card %d has no %s device %d\navailable %s devices:\n%s",
		index, direction, wantDev, direction, describeNodes(nodes, cards))
}

// checkNamedALSA opens a named device once, so that one another program
// holds, or one that cannot carry the waveform, is refused at startup with
// the device and the reason rather than found out by the first transmission.
//
// How little buffering it grants is not held against it. The operator chose
// it, and openPCM has already said so at Warn; refusing it would leave a
// station that runs badly on the hardware it has unable to run at all.
func checkNamedALSA(n pcmNode, cards []soundCard, playback bool, probe probeFunc) error {
	if probe == nil {
		return nil
	}
	_, err := probe(n.card, n.dev, playback)
	if err == nil {
		return nil
	}
	device := fmt.Sprintf("hw:%d,%d", n.card, n.dev)
	if desc := cardDescription(cards, n.card); desc != "" {
		device += " (" + desc + ")"
	}
	var way string
	if errors.Is(err, errNoConfiguration) {
		// The card is there and answers; it is the format it will not do,
		// and converting formats is what alsa-lib's plug layer is for. Only
		// this case gets the advice: a busy card is no less busy through it.
		way = fmt.Sprintf("\nif this is the radio's card, -audio alsa-exec %s %s reaches it through alsa-lib, which converts the format",
			alsaFlag(playback), plugSpec(cards, n))
	}
	return fmt.Errorf("%s names %s, which cannot be used: %w%s", alsaFlag(playback), device, err, way)
}

// plugSpec spells a device the way alsa-exec hands it to alsa-lib, through
// the plug layer that converts. By card id where there is one, because a
// card's index can change between boots and its id does not.
func plugSpec(cards []soundCard, n pcmNode) string {
	for _, c := range cards {
		if c.index == n.card && c.id != "" {
			return fmt.Sprintf("plughw:CARD=%s,DEV=%d", c.id, n.dev)
		}
	}
	return fmt.Sprintf("plughw:%d,%d", n.card, n.dev)
}

// pickUnnamedALSA chooses a device when none is named, with the machine taken
// out of it so the choice can be tested without hardware.
//
// There is no "default" device here — that is an alsa-lib concept, and the
// plugin layer that implements it is exactly what this backend does without.
// Nor is the first node a default worth having: it is the on-board codec on
// every laptop, which with a DSP in front of it cannot even do 16-bit, and on
// a desktop it can be a graphics card's HDMI output. That is not
// hypothetical: on a station with an AIOC as card 2, an unnamed -out took the
// HDMI device at hw:0,3, which puts the waveform into a monitor while the
// radio keys and sends silence.
//
// So when the other direction was named, this one uses the same card: a radio
// interface carries both. Otherwise a card that looks like a radio interface
// wins when it is the only one, as on CoreAudio. If the card chosen either way
// cannot be used — held by another program, often another sterna, or unable
// to carry the waveform — the run is refused rather than moved to some other
// card: a station transmitting out of the wrong card keys the radio, carries
// no waveform and no identification, and looks as though it works. Two
// radio-looking cards are refused as well, because which of them is the radio
// is a guess. Only when nothing looks like a radio interface does it fall back
// to the first device that can carry the waveform, and the caller says so at
// Warn.
//
// how reports which of the three it was.
func pickUnnamedALSA(nodes []pcmNode, cards []soundCard, playback bool, partner int, probe probeFunc) (n pcmNode, how alsaChoice, err error) {
	direction := "capture"
	if playback {
		direction = "playback"
	}
	try := func(n pcmNode) error {
		if probe == nil {
			return nil
		}
		slack, err := probe(n.card, n.dev, playback)
		if err != nil {
			return err
		}
		if slack < minUsableSlack {
			// Opening is not the same as being suitable. A codec that will only
			// grant a few milliseconds of buffering can be made to work if
			// someone insists, but it must never be what gets picked for them.
			return fmt.Errorf("only %s of buffering, too little to run a modem on", slack.Round(time.Millisecond))
		}
		return nil
	}

	if partner != noPartner {
		var reasons []string
		for _, n := range nodes {
			if n.card != partner {
				continue
			}
			perr := try(n)
			if perr == nil {
				return n, choseNamedCard, nil
			}
			reasons = append(reasons, fmt.Sprintf("  hw:%d,%d  %v", n.card, n.dev, perr))
		}
		if len(reasons) > 0 {
			return pcmNode{}, choseNamedCard, fmt.Errorf(
				"no %s device named, and the card named with %s (card %d, %s) cannot be used for %s:\n%s\n"+
					"free it, or name the %s device with %s",
				direction, alsaFlag(!playback), partner, cardDescription(cards, partner), direction,
				strings.Join(reasons, "\n"), direction, alsaFlag(playback))
		}
		// The named card has no device this way round — a capture-only
		// microphone, say — so choose as though nothing had been named.
	}

	var radios []int // card indices, in node order
	seen := map[int]bool{}
	for _, n := range nodes {
		if !seen[n.card] && cardLooksLikeRadio(cards, n.card) {
			radios = append(radios, n.card)
		}
		seen[n.card] = true
	}
	switch len(radios) {
	case 0:
		// Nothing recognisable: take the first device that can carry the
		// waveform, below.
	case 1:
		var reasons []string
		for _, n := range nodes {
			if n.card != radios[0] {
				continue
			}
			perr := try(n)
			if perr == nil {
				return n, choseRadio, nil
			}
			reasons = append(reasons, fmt.Sprintf("  hw:%d,%d  %v", n.card, n.dev, perr))
		}
		return pcmNode{}, choseRadio, fmt.Errorf(
			"no %s device named, and the only card that looks like a radio interface (card %d, %s) cannot be used:\n%s\n"+
				"free it, or name the device to use with %s; no other card is chosen in its place",
			direction, radios[0], cardDescription(cards, radios[0]), strings.Join(reasons, "\n"), alsaFlag(playback))
	default:
		var names []string
		for _, c := range radios {
			names = append(names, fmt.Sprintf("  %s plughw:CARD=%s  (%s)", alsaFlag(playback), cardLabel(cards, c), cardDescription(cards, c)))
		}
		return pcmNode{}, choseRadio, fmt.Errorf(
			"no %s device named, and %d cards look like radio interfaces; "+
				"name the one to use rather than leaving it to chance:\n%s",
			direction, len(radios), strings.Join(names, "\n"))
	}

	var reasons []string
	for _, n := range nodes {
		perr := try(n)
		if perr == nil {
			return n, choseFirstFit, nil
		}
		reasons = append(reasons, fmt.Sprintf("  hw:%d,%d  %v", n.card, n.dev, perr))
	}
	return pcmNode{}, choseFirstFit, fmt.Errorf("no %s device can do 48 kHz 16-bit audio:\n%s",
		direction, strings.Join(reasons, "\n"))
}

// cardLooksLikeRadio matches the radio-interface hints against both of a
// card's names: its short id, which is what a udev rule renames
// ("digirig_m_dev"), and its description, which keeps the USB product string
// ("USB PnP Sound Device") when the id is generic.
func cardLooksLikeRadio(cards []soundCard, index int) bool {
	for _, c := range cards {
		if c.index == index {
			return looksLikeRadioInterface(c.id) || looksLikeRadioInterface(c.desc)
		}
	}
	return false
}

func alsaFlag(playback bool) string {
	if playback {
		return "-out"
	}
	return "-in"
}

// alsaChoice says how pickUnnamedALSA chose, for the log line that has to
// say so.
type alsaChoice int

const (
	choseFirstFit  alsaChoice = iota // nothing recognisable; the first that fits
	choseRadio                       // the only card that looks like a radio interface
	choseNamedCard                   // the card the other direction was named on
)

// noPartner is the partner card when the other direction was not named.
const noPartner = -1

// alsaSpecBody strips the alsa-lib plugin prefix from a device spec. The
// prefix names a conversion layer this backend does not have, so it is
// accepted and then ignored; see resolveALSA.
func alsaSpecBody(spec string) string {
	s := strings.TrimSpace(spec)
	for _, prefix := range []string{"plughw:", "hw:", "plug:", "default:", "sysdefault:", "dmix:", "dsnoop:"} {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			return strings.TrimSpace(s[len(prefix):])
		}
	}
	return s
}

// alsaUnnamed reports whether spec leaves the choice of device to us: empty,
// or one of alsa-lib's names for "whatever the system default is", which
// without the plugin layer that implements them name nothing at all.
func alsaUnnamed(spec string) bool {
	switch strings.ToLower(alsaSpecBody(spec)) {
	case "", "default", "sysdefault", "pulse", "pipewire":
		return true
	}
	return false
}

// matchCard resolves a card by index, by exact id, or by any part of its name,
// so that neither "1" nor "Device" nor "pnp" has to be looked up first.
func matchCard(cards []soundCard, nodes []pcmNode, want string) (int, error) {
	if want == "" {
		return nodes[0].card, nil
	}
	if n, err := strconv.Atoi(want); err == nil {
		for _, node := range nodes {
			if node.card == n {
				return n, nil
			}
		}
		return 0, fmt.Errorf("no card %d with this kind of device", n)
	}
	for _, c := range cards {
		if strings.EqualFold(c.id, want) {
			return c.index, nil
		}
	}
	lower := strings.ToLower(want)
	for _, c := range cards {
		if strings.Contains(strings.ToLower(c.id), lower) || strings.Contains(strings.ToLower(c.desc), lower) {
			return c.index, nil
		}
	}
	return 0, fmt.Errorf("no sound card matches %q", want)
}

func cardLabel(cards []soundCard, index int) string {
	for _, c := range cards {
		if c.index == index {
			return c.id
		}
	}
	return fmt.Sprintf("card %d", index)
}

func describeNodes(nodes []pcmNode, cards []soundCard) string {
	var b strings.Builder
	for _, n := range nodes {
		fmt.Fprintf(&b, "  hw:%d,%d  %s\n", n.card, n.dev, cardDescription(cards, n.card))
	}
	return strings.TrimRight(b.String(), "\n")
}

func cardDescription(cards []soundCard, index int) string {
	for _, c := range cards {
		if c.index == index {
			if c.desc == "" {
				return c.id
			}
			return c.id + " — " + c.desc
		}
	}
	return ""
}
