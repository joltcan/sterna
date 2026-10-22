package radio

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/joltcan/sterna/internal/audio"
	"github.com/joltcan/sterna/internal/hum"
)

// Mains hum on the received audio, reported while the station runs.
//
// `sterna levels` names a mains comb, but only to an operator who thinks to
// run it, and the hum that cost two stations here weeks was found by keying
// bare carriers and reading spectra by hand. A station hears every far carrier
// anyway, so it says so itself: at WARN when a comb shows over the last
// minute, at most once every humWarnAgain of audio while it lasts, because a
// station with a ground loop has it all day; and at INFO, once after each
// warning, when a minute that held a far carrier showed none. See internal/hum
// for what counts as a comb and why.
//
// "Gone" needs evidence. Hum shows only under a far carrier, so a quiet minute
// says nothing either way. Judged on comb windows alone, a station whose
// ground loop never changed logged a warning and a "gone" for every session
// separated by an idle minute. A minute counts as evidence when the squelch
// called the channel busy for at least humGoneCarrier of it.
//
// Audio captured while we are keyed is skipped. The capture runs behind the
// wall clock, so the last fraction of a second of each keyup still arrives
// after unkey and is counted: skipping it too would cut the far station's
// reply lead, the meter's best evidence. No station's own keyed capture
// recorded here scored over 5.9 dB, against the 10 a window needs, so that
// tail does not make a report by itself.
const (
	// humCheckEvery is how often the last minute is judged, in audio time.
	humCheckEvery = 10 * time.Second
	humSpan       = time.Minute
	// humWarnAgain is the least audio between two warnings.
	humWarnAgain = 30 * time.Minute
	// humGoneCarrier is how much far carrier a minute must hold before the
	// absence of a comb in it says the hum has gone.
	humGoneCarrier = 5 * time.Second
	// humQueue is how many chunks may wait for the meter before the capture
	// loop starts dropping them. The meter is a diagnostic: missing a chunk
	// costs nothing, and blocking the capture loop costs the audio.
	humQueue = 16
)

// humSeen is a comb the watcher heard, and when it last judged a minute
// that showed it.
type humSeen struct {
	rep hum.Report
	at  time.Time
}

// Hum reports the comb this station's receiver heard under the far carrier
// and when a minute last showed it, for as long as it stands: from that
// minute until a minute with at least humGoneCarrier of far carrier shows
// none. A quiet channel keeps it standing, because hum shows only under a
// carrier and a minute without one is no evidence either way. False when no
// comb stands, and before the watcher has judged a minute.
//
// It is the same evidence the log's warning and its INFO answer rest on,
// without the warning's throttle: a host that asks is told every time.
func (r *Radio) Hum() (hum.Report, time.Time, bool) {
	if h := r.humNow.Load(); h != nil {
		return h.rep, h.at, true
	}
	return hum.Report{}, time.Time{}, false
}

// humChunk is one received chunk, copied, and whether the squelch called the
// channel busy during it.
type humChunk struct {
	samples []int16
	busy    bool
}

// offerHum hands a received chunk to the hum watcher without ever blocking the
// capture loop. The chunk is copied, because the capture device may reuse it.
func offerHum(ch chan humChunk, chunk []int16, busy bool) {
	select {
	case ch <- humChunk{samples: slices.Clone(chunk), busy: busy}:
	default:
	}
}

// watchHum runs the meter on its own goroutine and logs what it finds. The
// meter is cheap, eight 16384-point transforms a second of audio: a minute of
// audio took 0.55% of one core on alder's i5-6360U before it looked for a
// generator's comb, not measured there since. Looking for one took a 300 s
// recording from 0.26-0.27% to 0.32-0.33% of a core on birch's Ryzen 5950X
// and from 0.17% to 0.20% on an M4 Pro. But nothing that costs time belongs
// in the capture loop (see runProbes).
func (r *Radio) watchHum(ctx context.Context, chunks <-chan humChunk, m *hum.Meter) {
	check := int(humCheckEvery.Seconds() * audio.SampleRate)
	again := hum.WindowsIn(humWarnAgain)
	busy := make([]int, int(humSpan/humCheckEvery)) // busy samples per check, the last minute
	since, slot := 0, 0
	warnedAt := -again // the meter's window index at the last warning
	warned := false    // a warning stands that no INFO has answered
	for {
		var c humChunk
		select {
		case <-ctx.Done():
			return
		case c = <-chunks:
		}
		for _, s := range c.samples {
			m.Add(s)
		}
		if c.busy {
			busy[slot] += len(c.samples)
		}
		if since += len(c.samples); since < check {
			continue
		}
		since = 0
		m.Forget(m.Since(humSpan))
		rep, ok := m.Report(m.Since(humSpan))
		carrier := 0
		for _, n := range busy {
			carrier += n
		}
		slot = (slot + 1) % len(busy)
		busy[slot] = 0
		gone := !ok && carrier >= int(humGoneCarrier.Seconds()*audio.SampleRate)
		switch {
		case ok:
			r.humNow.Store(&humSeen{rep: rep, at: time.Now()})
		case gone:
			r.humNow.Store(nil)
		}
		switch {
		case ok && m.Windows()-warnedAt >= again:
			what, grid := "mains hum", []any{"grid_hz", rep.Grid}
			if rep.OffGrid {
				// A generator's governor can run that far off nominal.
				what, grid = "a hum comb on neither mains grid, as a generator can make,", []any{"off_grid", true}
			}
			r.log.Warn("the received audio carries "+what+" under the far carrier: its lines "+
				"cost the carriers they fall next to, and the usual cause is a ground loop at "+
				"either station, a charger, a USB lead or a supply shared with the radio. "+
				"Stop the station and `sterna levels -detail` follows it live while they are "+
				"unplugged one at a time; or record with -record and read the WAV with "+
				"`sterna levels -audio wav`",
				append(grid, "fundamental_hz", math.Round(rep.F0*100)/100,
					"over_noise_db", math.Round(rep.Score*10)/10, "windows", rep.Hits, "of", rep.Scored)...)
			warned, warnedAt = true, m.Windows()
		case gone && warned:
			r.log.Info("no hum comb under the far carrier in the last minute",
				"carrier_seconds", math.Round(float64(carrier)/audio.SampleRate*10)/10)
			warned = false
		}
	}
}
