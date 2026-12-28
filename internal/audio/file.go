package audio

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"os"
	"sync"
)

// The wav and null backends exist so the modem can run with no sound hardware
// at all: unit tests, CI, and the offline channel simulator all drive the same
// code paths the radio does. Being able to reproduce a decode failure from a
// recorded file is worth a lot when the alternative is debugging on a hilltop.

type wavDevice struct {
	cfg Config
	mu  sync.Mutex
}

func openWAV(cfg Config) (Device, error) {
	if cfg.Capture == "" && cfg.Playback == "" {
		return nil, fmt.Errorf("audio: wav backend needs a capture and/or playback file path")
	}
	return &wavDevice{cfg: cfg}, nil
}

func (d *wavDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	samples, err := ReadWAV(d.cfg.Capture)
	if err != nil {
		return nil, err
	}
	out := make(chan []int16, 4)
	go func() {
		defer close(out)
		for off := 0; off < len(samples); off += d.cfg.ChunkSamples {
			end := off + d.cfg.ChunkSamples
			if end > len(samples) {
				end = len(samples)
			}
			select {
			case out <- samples[off:end]:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (d *wavDevice) Play(samples []int16) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cfg.Playback == "" {
		return nil
	}
	return WriteWAV(d.cfg.Playback, samples)
}

// Close has nothing to release: Play opens and closes its file itself. It
// takes the lock so that it still waits for a Play that is writing one.
func (d *wavDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return nil
}

func (d *wavDevice) String() string {
	return fmt.Sprintf("wav in=%s out=%s", d.cfg.Capture, d.cfg.Playback)
}

func (d *wavDevice) logger() *slog.Logger { return d.cfg.Logger }

// Unclocked implements Unclocked: a file is read as fast as its reader goes.
func (d *wavDevice) Unclocked() bool { return true }

type nullDevice struct{}

func openNull(Config) Device { return &nullDevice{} }

func (d *nullDevice) Capture(ctx context.Context) (<-chan []int16, error) {
	out := make(chan []int16)
	go func() {
		<-ctx.Done()
		close(out)
	}()
	return out, nil
}
func (d *nullDevice) Play([]int16) error { return nil }
func (d *nullDevice) Close() error       { return nil }
func (d *nullDevice) String() string     { return "null" }

// Unclocked implements Unclocked: a device that hears nothing by design has
// not stalled, and a station run on it is not to be stopped as deaf.
func (d *nullDevice) Unclocked() bool { return true }

// maxWAVSamples is the most audio a WAV file can describe in this format. The
// RIFF size field is 32 bits and counts the 36 header bytes after it as well
// as the data, so the data can be at most 2^32-1-36 bytes: 2147483629 samples,
// 12 h 25 min at SampleRate. Past that the size fields wrap, and the file
// claims to be a fraction of its real length.
const maxWAVSamples = (math.MaxUint32 - 36) / 2

// WriteWAV writes mono 16-bit PCM at SampleRate.
func WriteWAV(path string, samples []int16) error {
	if len(samples) > maxWAVSamples {
		return fmt.Errorf("audio: %s: %d samples is more than a WAV file can describe (%d)",
			path, len(samples), maxWAVSamples)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	// Multiplied as uint32, not int: the bound above fits a 32-bit int, its
	// byte count does not.
	dataLen := uint32(len(samples)) * 2 //nolint:gosec // bounded by maxWAVSamples above
	hdr := []any{
		[4]byte{'R', 'I', 'F', 'F'}, uint32(36 + dataLen), //nolint:gosec // WAV header field, bounded by the format
		[4]byte{'W', 'A', 'V', 'E'},
		[4]byte{'f', 'm', 't', ' '}, uint32(16), //nolint:gosec // WAV header field, bounded by the format
		uint16(1), uint16(1), uint32(SampleRate), uint32(SampleRate * 2), uint16(2), uint16(16), //nolint:gosec // WAV header field, bounded by the format
		[4]byte{'d', 'a', 't', 'a'}, dataLen,
	}
	for _, v := range hdr {
		if err := binary.Write(f, binary.LittleEndian, v); err != nil {
			return err
		}
	}
	return binary.Write(f, binary.LittleEndian, samples)
}

// ReadWAV reads a mono 16-bit PCM file at SampleRate. It is intentionally
// strict: anything other than the format we write is a configuration mistake
// worth reporting rather than silently misinterpreting as audio.
//
// The rate is checked as well as the layout because a file at another rate
// reads perfectly and means something else. A 44.1 kHz recording played as
// 48 kHz runs 9% fast: every carrier, every pilot and every mains line lands
// 9% too high, so the receiver decodes nothing and the hum meter fits nothing,
// and neither can say why. Found in review of the hum meter, which reported a
// 44.1 kHz recording of a 50 Hz comb as clean.
func ReadWAV(path string) ([]int16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) < 44 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, fmt.Errorf("audio: %s is not a RIFF/WAVE file", path)
	}
	// Walk the chunk list rather than assuming a 44-byte header.
	pos := 12
	var channels, bits uint16
	var rate uint32
	for pos+8 <= len(raw) {
		id := string(raw[pos : pos+4])
		body := pos + 8
		size := chunkExtent(binary.LittleEndian.Uint32(raw[pos+4:pos+8]), len(raw)-body)
		switch id {
		case "fmt ":
			if size >= 16 {
				channels = binary.LittleEndian.Uint16(raw[body+2 : body+4])
				rate = binary.LittleEndian.Uint32(raw[body+4 : body+8])
				bits = binary.LittleEndian.Uint16(raw[body+14 : body+16])
			}
		case "data":
			if channels != 1 || bits != 16 {
				return nil, fmt.Errorf("audio: %s must be mono 16-bit (got %d channels, %d bits)", path, channels, bits)
			}
			if rate != SampleRate {
				return nil, fmt.Errorf("audio: %s is %d Hz; sterna reads %d Hz recordings only "+
					"(resample it first, e.g. sox in.wav -r %d out.wav)", path, rate, SampleRate, SampleRate)
			}
			return bytesToSamples(raw[body : body+size]), nil
		}
		pos = body + size
		if size%2 == 1 {
			pos++ // chunks are word-aligned
		}
	}
	return nil, fmt.Errorf("audio: %s has no data chunk", path)
}

// chunkExtent is how many octets of a chunk are there to be read: what its
// header declares, or what is left of the file when that is less.
//
// The comparison is made in 64 bits. The declared size is 32 unsigned bits,
// and an int is 32 signed ones on the armv7 builds: converted first, a size
// of 2^31 or more is negative there and never "more than is left", and one
// just under it overflows when the chunk's offset is added.
func chunkExtent(declared uint32, left int) int {
	if uint64(declared) < uint64(left) { //nolint:gosec // left is never negative: the caller's loop keeps the chunk header inside the file
		return int(declared) //nolint:gosec // less than left, which is an int
	}
	return left
}
