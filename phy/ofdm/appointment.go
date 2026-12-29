package ofdm

import (
	"math"
	"math/bits"
	"slices"
)

// appointment is a frame whose header a streaming look has read and whose
// stated end has not arrived: the retry is due when it does, and until then
// there is nothing to gain from reading the frame again.
//
// An appointment holds the scan back only while its frame is heard arriving.
//
// Until 2026-12-28 it held it back for as long as the header said, heard or
// not. There was one appointment, the look after it was offered nothing
// until its stated end, and the scan's marker stood still meanwhile. Nothing
// looked at the body, so a header whose frame never came was waited for in
// full: the sender's carrier lost a second in, a header sent on purpose, or
// one that passed its CRC by chance in hiss, whose length is then chance
// too. A header can state 4095 octets, 37 s in BPSK-1/2 on dataport and 52 s
// on anyradio. In a region that settles the wait ended with the region, but
// under an open squelch nothing ends one, and for that long the station
// decoded nothing (TestAHeaderWhoseFrameNeverComesDoesNotDeafenTheScan: 0 of
// 5 frames behind a cut header, and 5 of 5 without it). When the end did
// come, one look took the whole backlog, and a look tries at most
// syncCandidateCount starts. The closed squelch was not spared either: the
// settled pass never cleared the appointment, so one made in a keyup that
// ended in the mute switched off the streaming decode of the next keyup for
// the stated length, and its frames came out together when it ended
// (TestAHeaderLeftBehindByAKeyupDoesNotDelayTheNext).
//
// So now:
//
//   - The scan's marker moves after every look, and the appointment
//     remembers where its own look began (from). The retry is offered from
//     there, so the frame's start is in the region whatever has been scanned
//     since.
//   - More than one may stand, since a look behind an appointment can read
//     another header.
//   - While any frame appointed is heard arriving, no look scans: bodyHeard.
//     When none is, the scan goes on behind them as if they were not there.
//   - The appointment itself stands until its stated end, heard or not, and
//     the retry is made then. Listening decides only whether the audio
//     behind the header is scanned meanwhile, so a wrong verdict costs a
//     scan and not a frame: a frame that fades for longer than the
//     listening tolerates and still decodes is still retried at its end.
//     There are two exceptions: a list that is full (maxAppointments), and a
//     frame decoded from inside the stated span while the scan goes on there
//     (passAppointments).
//   - The gate and the floor are held for the frame by the same listening,
//     but with patience: until its body has gone unheard for as long as no
//     frame survives, and no further than its stated end. See holdEnd.
//   - The retry does not speak for the scan. It reads everything since the
//     look that read the header and tries only the starts that stand out
//     most in all of it, so when it fails the marker stays where it was and
//     a scan of the newest audio follows (Process).
//
// An appointment ends when its retry is offered (nextBurst), when a frame is
// delivered past its start (passAppointments), when the scan has moved past
// its frame (dropPassed), when it is one too many (maxAppointments) and at
// Reset.
//
// What this does not mend. A sender who follows a header with audio that
// carries the body's pilots is heard, and holds the scan to the stated end as
// before; that is a transmission of the stated length in every way the
// receiver can tell without decoding it, and it occupies the channel for
// that long anyway. And when nothing decodes behind a dead header under an
// open squelch, the appointment still stands to its end, and the retry then
// reads the whole stated length in one call.
type appointment struct {
	at   int64   // absolute start of the frame
	from int64   // absolute start of the look that read its header
	need int64   // absolute end the header states
	cfo  float64 // carrier offset in Hz the look that read its header took out
	body *bodyWatch
	held bool // the newest audio is quiet the gate would have closed on without this frame; see holdGate
}

// bodyWatch listens for the body of a frame that has an appointment, with
// what the look that read the header measured: the channel estimate h, and
// nsym, the body's length.
//
// next is the body symbol to read next, recent the timing track pass 1 of
// demod keeps, buried the count for the block being read, judged the
// symbols in whole blocks read so far, absent the verdict of the last of
// those blocks and lately one bit for each of the last 32 symbols read, the
// newest lowest, set where the symbol was heard (heardShare). heard is the
// body symbol up to which the frame is known to have been there: the end of
// the last eight symbols, wherever they began, of which fewer than
// bodyBuried were buried (holdEnd).
type bodyWatch struct {
	h      []complex128
	nsym   int
	next   int
	recent []float64
	buried int
	judged int
	absent bool
	lately uint32
	heard  int
}

// bodyBlock is how many body symbols one verdict is taken over, and
// bodyBuried how many of them must read buried for the body to count as
// absent.
//
// Blocks are counted from the body's first symbol, not from where a look
// happens to fall, so the verdict depends on the audio and not on how it was
// sliced (SPEC 20.9.1 item 5). Eight symbols is streamRetryGrowth, the
// spacing of the looks themselves. A symbol is buried when its pilots fit
// with noise at or over the signal, the line refBuried draws for the
// reference symbols.
//
// The two comes from measurement (2026-12-28, pilots read as pass 1 reads
// them). Bodies of frames that decoded had 0 of 1560 symbols buried on
// anyradio from 10 dB over the hiss down to 2 under it, and in the worst
// cell 5 of 558, never two in a row. Bodies cut to hiss read buried in 1164
// to 1181 of 1500 symbols on anyradio, which has six pilots and is the
// weakest case, 986 of 1056 on dataport and 498 of 498 on dataport-wide. One
// buried symbol is therefore not evidence and two in eight is.
const (
	bodyBlock  = 8
	bodyBuried = 2
)

// appoint makes the appointment for the frame whose header the look just
// taken from buf index lo has read.
func (r *Rx) appoint(lo int) {
	r.addAppointment(appointment{
		at:   r.needAt,
		from: r.base + int64(lo),
		need: r.base + int64(lo+r.needRel),
		cfo:  r.needCFO,
		body: r.needBody,
	})
}

// addAppointment records a, or brings up to date the one already standing
// for the same frame: a look that starts ahead of a frame's header reads it
// again and says the same thing. What has been heard of the body is kept.
func (r *Rx) addAppointment(a appointment) {
	for i := range r.appts {
		if b := &r.appts[i]; b.at > a.at-symLen && b.at < a.at+symLen {
			b.need = a.need
			if a.from < b.from {
				b.from = a.from
			}
			if b.body == nil || a.body == nil {
				b.body = a.body
			}
			r.syncNeed()
			return
		}
	}
	if len(r.appts) >= maxAppointments {
		// One has to go: the one whose body has been heard least of late,
		// the earliest of equals. Its header was read and its payload will
		// not be, so it is remembered as a pending failure is.
		drop := 0
		for k := range r.appts {
			if h, d := r.appts[k].heardShare(), r.appts[drop].heardShare(); h < d || h == d && r.appts[k].at < r.appts[drop].at {
				drop = k
			}
		}
		r.rememberFailed(r.appts[drop].at)
		r.spent = append(r.spent, r.appts[drop].at)
		r.appts = slices.Delete(r.appts, drop, drop+1)
	}
	r.appts = append(r.appts, a)
	r.syncNeed()
}

// waitedFor reports whether the frame that starts at at has an appointment
// for a stated end that the first n samples of the buffer do not reach.
func (r *Rx) waitedFor(at int64, n int) bool {
	return slices.ContainsFunc(r.appts, func(a appointment) bool {
		return a.at > at-symLen && a.at < at+symLen && a.need > r.base+int64(n)
	})
}

// heardShare is the share of a's body heard of late: of the last 32 symbols
// read, 0.7 s, or of as many as have been read, those not buried. A body none
// of which has been read counts as heard, as it does for bodyHeard.
func (a *appointment) heardShare() float64 {
	if a.body == nil || a.body.next == 0 {
		return 1
	}
	return float64(bits.OnesCount32(a.body.lately)) / float64(min(a.body.next, 32))
}

// maxAppointments is how many appointments may stand at once.
//
// One is the frame arriving. Any other is for a header whose frame is not
// heard, and each of those costs its listening on every look and, at its
// stated end, a retry that reads the whole stated length in one call, the
// longest call this receiver makes. Unbounded, a sender of headers alone
// would have one standing for every header a look reads, for up to 52 s
// each. A frame delivered clears every appointment before it (passAppointments), so
// in ordinary traffic more than two stand only when headers pass by chance,
// which the recordings under debug/ show a handful of times in a whole
// recording. Four leaves room for those beside a frame in a fade.
//
// A fifth puts one out, and that one is not retried, so it has to be one whose
// frame is not there. A header is read, and its appointment made, just when
// the frame arriving has been hit: by another station's header landing on it,
// for one. So the last verdict says nothing, and until 2026-12-29 it was what
// decided: the earliest that read absent went, and eight headers 4 dB over a
// 1024-octet BPSK-1/2 frame put the frame itself out in 18 of 18, where the
// receiver before appointments could stand in numbers delivered it in 18 of
// 18. The one heard longest ago, in whole blocks, was tried next, and still
// lost the frame when a header fell in every block of it. What tells them
// apart is how much has been heard of late (heardShare): a body that is hit
// in every block is still clear between the hits, and one that is not there
// reads clear in a fifth of its symbols at the most, on average (see
// bodyBlock). By that rule each of 309 cells of six frames under 0 to 12 such
// headers delivers what it did before there was a list, in 100 ms chunks, and
// so do the 192 of them at 2 and 4 dB in 256-sample periods and in periods of
// a second (TestHeadersLandingOnALongFrameDoNotPutItOut has part of them).
//
// The bodies are compared up to date: a scan listens to every one before it
// reads the header that makes the fifth, and a retry gives up its own place
// before it takes another. It is a comparison and no more, so a frame heard
// less of late than each of the other three is put out though it is there.
// No scene here has shown that.
//
// A header put out is counted (rememberFailed) even when a frame is then
// delivered around it, where one still standing would not be: Undecoded can
// read one for each header past the fourth.
const maxAppointments = 4

// rememberFailed notes the frame that starts at at as one whose header was
// read and whose payload never came, to be counted once when the scan passes
// it (countPassed), unless it is noted already.
func (r *Rx) rememberFailed(at int64) {
	if !slices.ContainsFunc(r.failedAt, func(f int64) bool { return f > at-symLen && f < at+symLen }) {
		r.failedAt = append(r.failedAt, at)
	}
}

// syncNeed keeps pendingNeed at the earliest stated end of the appointments
// standing, zero when there is none.
func (r *Rx) syncNeed() {
	r.pendingNeed = 0
	for _, a := range r.appts {
		if r.pendingNeed == 0 || a.need < r.pendingNeed {
			r.pendingNeed = a.need
		}
	}
}

// awaiting reports whether some appointed frame is still arriving in
// buf[:n]: its stated end is ahead, and its body has been heard as lately as
// a frame that can still decode is.
func (r *Rx) awaiting(n int) bool {
	arrived := r.base + int64(n)
	for i := range r.appts {
		if a := &r.appts[i]; a.need > arrived && r.holdEnd(a, n) > arrived {
			return true
		}
	}
	return false
}

// holdEnd is the absolute sample up to which a's frame, listened to in
// buf[:n], holds the gate and the floor: its stated end while its body is
// heard, and bodyHole symbols past where it was last heard otherwise. An
// appointment with no body to listen for waits for a last window and holds
// to its end.
//
// The scan does not wait like this (bodyHeard): a scan taken too early costs
// time and finds nothing, where a gate closed too early loses the frame and
// a floor let go too early can.
func (r *Rx) holdEnd(a *appointment, n int) int64 {
	if a.body == nil {
		return a.need
	}
	r.listen(a, n)
	return min(a.need, a.at+int64((preambleSyms+a.body.heard+bodyHole)*symLen))
}

// bodyHole is how many symbols a body may go unheard before its frame no
// longer holds the gate or the floor: 20, 0.43 s.
//
// It is the longest hole a frame survives, and the time it takes to be heard
// again behind one. Frames were measured with N symbols of the body taken
// out (2026-12-28, 48 rows of mode, length and profile; 2026-12-29 at every
// offset to the blocks over three floors): rate 1/2 survives 12, rate 3/4
// 8, and none 16. A body that comes back is known by eight symbols of which
// one may be buried, so behind a hole of 12 it has gone 18 unheard when it
// is, and up to one more while that symbol arrives.
//
// Longer buys nothing: a frame that was away for longer does not decode.
// And it bounds what a header alone can take. One stating 52 s with nothing
// behind it holds the gate for 24 symbols from its frame's start.
const bodyHole = 12 + bodyBlock

// holdGate keeps the energy gate from ending a burst at a dip inside a frame
// whose header has been read: on is the gate's mask over the buffer in
// blocks of step samples, and quiet inside the span an appointed frame holds
// (holdEnd) is set as part of the burst.
//
// The gate itself bridges a dip no longer than a symbol (closeGap in
// nextBurst). Under a closed squelch a longer one ended the region there,
// the part before it was demodulated as a truncated frame, failed and was
// consumed, and the rest of the frame arrived as a burst with no sync
// symbol: a frame whose code would have carried it across the dip was lost
// to the gate. Measured offline on a path fading at 3 Hz to a hundredth of
// its level, 400 CONNECTs at QPSK-1/2 (2026-12-28 and again 2026-12-29):
// alone 71 decoded and 50 ms behind an identification 46, and with the gate
// held 183 and 199. A 440-octet frame with two or more symbols of its body
// cut down to the floor was lost at every one of 16 placements and is
// delivered at all 16 with up to 12 (TestADipNoLongerThanAFrameSurvivesIsBridged).
//
// Held to the stated end whatever was heard, which is how this was first
// written (3104f80), a header with nothing behind it kept the region open for
// up to 52 s, and with it everything a region that never settles costs.
// Listening is what tells the two apart, and it is not the level that is
// listened to: a frame 10 dB down can be under the gate and still read.
//
// Until the hold runs out the quiet is bridged, whatever follows it, because
// a body that has come back takes eight symbols to be known. When it runs
// out with the body not heard again, the quiet was where the frame stopped,
// and the gate closes there after all, from where the quiet began: a frame of
// another transmission that began inside the hold is then the start of a
// region of its own and not the tail of the lost one. Quiet with the body
// heard behind it stays bridged. Behind it means for six symbols: one buried
// symbol is allowed for and another can read clear by chance, so the point a
// body was last heard at can lie past a quiet of 50 ms it never came back
// from, and the next station's frame was then bridged to the lost one for good
// (2026-12-29: 3 of 16 placements of a frame that stopped after two body
// symbols, and 251 of 9216 frames in a sweep of such scenes that a gate with
// no hold delivered). A body that is back is known by eight symbols, of which
// at most those two were in the quiet. That goes by what is heard and not by where
// the audio was cut into calls. While the quiet reaches the end of what has
// arrived the frame is marked held, for rememberHeld.
//
// A frame has an appointment, and so a hold, from the first look that reads
// its header. When that look is at a region the dip has closed already, it
// is reopen that makes it.
//
// It returns the block behind each quiet it bridged in a body: where the
// gate would have opened again. A dip in the frame's own preamble is not one of
// them. What is behind that is the frame, and a region taken up there again
// had it read and counted twice (2026-12-29: a 1024-octet frame at -25 dBFS,
// over the threshold of a -40 dBFS floor by 2 dB).
func (r *Rx) holdGate(on []bool, step int) (behind []int) {
	n := len(r.buf)
	for x := range r.appts {
		a := &r.appts[x]
		a.held = false
		end := r.holdEnd(a, n)
		over := end < a.need && end <= r.base+int64(n)
		if over {
			end = a.at + int64((preambleSyms+a.body.heard)*symLen)
		}
		from, to := max(0, int(a.at-r.base)/step), min(len(on), int(end-r.base+int64(step)-1)/step)
		for i := from; i < to; i++ {
			if on[i] {
				continue
			}
			j := i
			for j < len(on) && !on[j] {
				j++
			}
			if over && j > to-(bodyBlock-2)*symLen/step {
				break // the body has not been heard behind this quiet
			}
			for k := i; k < min(j, to); k++ {
				on[k] = true
			}
			a.held = j >= len(on)
			if j <= to && j*step >= int(a.at-r.base)+preambleSyms*symLen {
				behind = append(behind, j)
			}
			i = j
		}
	}
	return behind
}

// tryKnown tries the appointed frames that lie whole in the look on offer,
// buf[lo:hi], start no later than upTo and have had no verdict in it, each
// where its header was read and at the carrier offset it was read at. Like
// decodeSpan it reports the index behind the frame that decodes.
//
// A look finds its frames by searching, and at a frame's stated end the
// search can go against it, though a look has read its header. Its
// appointment is spent then and the scan behind it, so nothing tried it
// again. There were two ways (2026-12-29, both older than the hold):
//
//   - The level test refuses a sync symbol more than 6 dB under the level the
//     look holds (syncCandidates). One that came in a fade was read while the
//     look was short, and refused when the rest of its own frame had come
//     out of the fade: 445 of the 449 frames found here on a path fading at
//     0.5 Hz to a tenth (TestBurstPair; 336 of 400 CONNECTs decoded, now 395).
//   - It takes one carrier offset for all the audio it holds, from the sync
//     symbol that stands out most (precorrectCFO), and that can be another
//     station's. A whole frame at -20 Hz, 12 ms ahead of one on frequency, had
//     4.8 Hz taken out of it and was not found. It hung on whether the period
//     that brought the frame's end brought the next sync symbol too
//     (TestTheNextStationsOffsetDoesNotCostTheFrameBeforeIt).
//
// The appointment has the start and the offset, so there is nothing to search
// for. A frame the search does come to is tried as it always was. One whose
// body was not heard to within bodyHole of its end is not there, and is not
// tried: the retry of a header alone costs what it did.
func (r *Rx) tryKnown(lo, hi, upTo int) ([]byte, int) {
	for {
		var a *appointment
		look := func(b *appointment) {
			at := int(b.at - r.base)
			same := func(f int64) bool { return f > b.at-symLen && f < b.at+symLen }
			if at < lo || at > upTo || b.need > r.base+int64(hi) || a != nil && a.at <= b.at ||
				slices.ContainsFunc(r.lookTried, same) || slices.ContainsFunc(r.lookKnown, same) ||
				r.holdEnd(b, hi) < b.need {
				return
			}
			a = b
		}
		if r.retried != nil {
			look(r.retried)
		}
		for i := range r.appts {
			look(&r.appts[i])
		}
		if a == nil {
			return nil, 0
		}
		r.lookKnown = append(r.lookKnown, a.at)
		if p, end := r.demodKnown(*a, hi); p != nil {
			return p, end
		}
	}
}

// demodKnown is tryKnown's try at one frame.
func (r *Rx) demodKnown(a appointment, hi int) ([]byte, int) {
	// From a symbol ahead of it, for the filter's edge, to as far behind its
	// stated end as a slow sender's clock can put its last window: 1800 ppm
	// over 52 s is 4.4 symbols.
	from := max(0, int(a.at-r.base)-symLen)
	x := r.buf[from:min(hi, int(a.need-r.base)+8*symLen)]
	if math.Abs(a.cfo) > cfoDeadband {
		x = derotate(x, hilbertAligned(x), -a.cfo)
	}
	needRel, needBody := r.needRel, r.needBody
	r.needRel = 0
	r.hdrRead, r.notYet, r.refBuried = false, false, false
	r.attemptAt = a.at
	r.cutsRead = false
	p := r.demod(x, int(a.at-r.base)-from, a.cfo)
	if p == nil && r.hum.last != nil {
		p = r.humRetry(x, a.cfo)
	}
	if r.needRel > 0 {
		// Its last window is still to come. It is appointed here, because
		// Process takes one frame from a look and this one may bring another.
		again := a
		again.need, again.body = r.base+int64(from+r.needRel), nil
		r.addAppointment(again)
		r.reached = true
	}
	r.needRel, r.needBody = needRel, needBody
	if r.hdrRead && !r.notYet {
		r.lookTried = append(r.lookTried, a.at)
	}
	r.noteAttempt(a.at, p != nil)
	if p == nil {
		return nil, 0
	}
	r.cfoHz = a.cfo
	return p, from + r.frameEndRel
}

// heardTo is where the scan goes on behind the frame just decoded, whose
// header puts its end at end: there, or, if its body was listened to and was
// not heard to the last, where it stopped being heard.
//
// A frame that stopped a few symbols short decodes when its code covers
// them, and the station behind it may have begun by then. Held together by
// the gate the two are in one region, and a scan sent to the stated end is
// past the start of the second: two whole frames in 750 random mixes of
// whole, cut and faded ones (2026-12-29). A tail that only faded is scanned
// once more and holds nothing.
func (r *Rx) heardTo(end int) int {
	same := func(a appointment) bool { return a.at > r.attemptAt-symLen && a.at < r.attemptAt+symLen }
	a := r.retried
	if a == nil || !same(*a) {
		i := slices.IndexFunc(r.appts, same)
		if i < 0 {
			return end
		}
		a = &r.appts[i]
	}
	if a.body == nil || a.body.next < a.body.nsym || a.body.heard >= a.body.nsym {
		return end
	}
	// One symbol less than counts as heard: one buried symbol is allowed for.
	return min(end, int(a.at-r.base)+(preambleSyms+max(a.body.heard, 1)-1)*symLen)
}

// rememberHeld remembers, as frames whose header was read and whose payload
// never came, the frames that alone keep the gate open now. Reset calls it:
// without the hold the gate would have closed behind such a frame and a
// settled look have counted it. A frame still arriving when the station keys
// is not a failure and is not counted.
func (r *Rx) rememberHeld() {
	for _, a := range r.appts {
		if a.held {
			r.rememberFailed(a.at)
		}
	}
}

// reopen notes the frame a settled look is trying, length samples long by its
// header, as one that runs past the end of its region, for Process to make
// an appointment for: the gate may have closed the region on a dip inside
// it, before any look had read its header. It reports false when that has
// been ruled out, and the frame is then a truncated one.
//
// Process then asks for the region again. If the frame's hold makes it
// longer, the frame is judged on what the longer one holds; if not, the
// frame is cut and is counted, without a second look at the same audio. A
// frame whose retry has been offered or refused (spent) is not noted: the gate
// held for it to its end already, and a region reopened for it again would be
// offered for ever. That is enough to end it, because an appointment ends in a
// retry, which spends it, or in a settled look, which consumes the region.
func (r *Rx) reopen(length int, h []complex128, cfo float64, nsym int) bool {
	at := r.attemptAt
	same := func(f int64) bool { return f > at-symLen && f < at+symLen }
	if slices.ContainsFunc(r.spent, same) {
		return false
	}
	if !slices.ContainsFunc(r.cuts, func(a appointment) bool { return same(a.at) }) {
		r.cuts = append(r.cuts, appointment{at: at, from: at, need: at + int64(length), cfo: cfo,
			body: &bodyWatch{h: append([]complex128(nil), h...), nsym: nsym}})
	}
	return true
}

// dueAppointment returns the index of the appointment whose stated end has
// arrived, or -1. Of several it is the one whose look began earliest: that
// retry reads the most audio, and the frames of the others lie inside it.
func (r *Rx) dueAppointment(arrived int64) int {
	due := -1
	for k, a := range r.appts {
		if arrived >= a.need && (due < 0 || a.from < r.appts[due].from) {
			due = k
		}
	}
	return due
}

// passAppointments forgets the appointments a frame delivered from at to end
// has overtaken, which are those for frames that start before its end: the
// scan resumes at that end and cannot offer them again.
//
// One for a frame that began before the delivered one is a frame whose
// header was read and whose payload never came, which is what Undecoded
// exists to show, so it is remembered as any pending failure is and counted
// once when the scan passes it (countPassed); while the scan stopped at an
// appointment it was dropped without a trace. The delivered frame's own, and
// any read inside its span, go without a count, and so does one the look on
// hand has given its verdict on (lookTried), which counted it.
//
// A settled look that decodes nothing passes the frames of its region the same
// way (consumeRegion). It need not have come to them: with another station
// behind a frame that stopped, the look took that station's carrier offset, did
// not find the first one's header again, and the frame was dropped uncounted
// (2026-12-29).
//
// That is also the price of scanning behind an appointment: a frame
// delivered from inside the stated span of an appointed frame ends that
// frame's appointment, and it is then not retried. It needs a decodable
// frame inside another frame's body while that body's pilots read buried.
func (r *Rx) passAppointments(at, end int64) {
	r.appts = slices.DeleteFunc(r.appts, func(a appointment) bool {
		if a.at >= end {
			return false
		}
		judged := slices.ContainsFunc(r.lookTried, func(f int64) bool { return f > a.at-symLen && f < a.at+symLen })
		if a.at <= at-symLen && !judged {
			r.rememberFailed(a.at)
		}
		return true
	})
	r.syncNeed()
}

// bodyHeard reports whether the frame of some appointment is being heard
// arriving in buf[:n], and how far: through is the absolute end of the last
// whole block of body symbols that was heard, the earliest such end when
// several frames are heard.
//
// A frame is heard until a whole block of its body has read absent, and
// again as soon as a later block reads present, so a frame through a fade
// stops holding the scan only while it is faded. A body none of which has
// been judged counts as heard: there is nothing against it yet, and frames
// of eight body symbols or fewer are never judged at all. An appointment
// that waits only for a frame's last window has no body left to listen for
// and counts as heard through everything that has arrived.
func (r *Rx) bodyHeard(n int) (through int64, heard bool) {
	arrived := r.base + int64(n)
	for i := range r.appts {
		a := &r.appts[i]
		if a.need <= arrived {
			continue
		}
		t := arrived
		if w := a.body; w != nil {
			r.listen(a, n)
			if w.absent {
				continue
			}
			t = a.at + int64((4+w.judged)*symLen)
		}
		if !heard || t < through {
			through = t
		}
		heard = true
	}
	return through, heard
}

// listen reads the body symbols of a's frame that have arrived in buf[:n]
// since the last look, as pass 1 of demod reads them: the carrier offset of
// the header look taken out, the window flown on a median of the last few
// timing measurements, the pilots fitted against the header look's channel
// estimate. Each whole block read gives a verdict.
//
// A symbol is read once the whole of it has arrived where the track puts
// it, and the track is built from the symbols before it only, so what is
// read does not depend on where the buffer ended when a look came. The track
// is not bounded: at the 1800 ppm the bench hosts reach, a 52 s frame walks
// two symbols off the grid its header was found on, and a track held to a
// fixed reach would read the rest of such a frame as absent.
//
// Buried symbols do not steer the window. Their timing measurement is of
// noise, and a window led off the grid through a fade can read the frame as
// absent when it comes back: after a fade of 16 symbols at 1800 ppm, a block
// that was there read absent in 11 of 120 scenes with buried symbols steering
// and in none without (2026-12-29). It is the other way round after 40
// symbols, where the clock has walked on and a window standing still finds the
// body later, but no frame survives that fade.
func (r *Rx) listen(a *appointment, n int) {
	w := a.body
	body := int(a.at-r.base) + 4*symLen
	for w.next < w.nsym {
		nudge := 0
		if len(w.recent) > 0 {
			nudge = int(math.Round(medianOf(w.recent)))
		}
		p := body + w.next*symLen + nudge
		if p+symLen > n {
			return // not all here yet
		}
		y := r.fftShifted(r.buf[:n], p, a.cfo)
		if y == nil {
			return // the frame's start has left the buffer; the verdict stands
		}
		sl, _, _, nv, ok := r.pilotFit(y, w.h, w.next)
		w.lately <<= 1
		if !ok || nv >= 1 {
			w.buried++
		} else {
			w.lately |= 1
			w.recent = append(w.recent, float64(nudge)-sl*fftN/(2*math.Pi))
			if len(w.recent) > 5 {
				w.recent = w.recent[1:]
			}
		}
		w.next++
		// Before eight symbols have been read the header stands in for the
		// ones missing: it was read, so it was there.
		//
		// Unheard for longer than a frame survives is lost, and stays so:
		// this may be reading a minute of audio at once, and among the
		// symbols of whatever came after there are eight that read clear.
		// Until 2026-12-29 any eight brought the body back, and in one call a
		// frame cut after 8 symbols was "heard" at its 1885th.
		if last := w.lately | ^uint32(0)<<w.next; bits.OnesCount32(^last&(1<<bodyBlock-1)) < bodyBuried && w.next-w.heard <= bodyHole {
			w.heard = w.next
		}
		if w.next%bodyBlock == 0 {
			w.absent = w.buried >= bodyBuried
			w.buried = 0
			w.judged = w.next
		}
	}
}

// fftShifted is fftAt with a carrier offset of hz taken out of the window
// first.
//
// demod has the offset taken out of the whole region by derotate, which
// needs the analytic signal and so a 511-tap filter over every sample.
// Listening to a body would pay that for every sample of every long frame.
// Mixing the real samples of one window down as they are loaded into the
// transform costs one sine and cosine a sample and moves the wanted half of the
// spectrum by the same amount; the mirror half moves further from the
// carriers and is not read. The phase the mixing starts at differs from
// derotate's by a constant over the window, which the pilot fit takes out
// with the common phase.
func (r *Rx) fftShifted(x []float64, p int, hz float64) []complex128 {
	if hz == 0 {
		return r.fftAt(x, p)
	}
	s := p + cpLen/2
	if s < 0 || s+fftN > len(x) {
		return nil
	}
	w := -2 * math.Pi * hz / sampleRate
	for i := 0; i < fftN; i++ {
		sn, cs := math.Sincos(w * float64(i))
		r.win[i] = complex(x[s+i]*cs, x[s+i]*sn)
	}
	r.plan.run(r.win, false)
	out := make([]complex128, r.prof.nCar)
	copy(out, r.win[r.prof.carLo:r.prof.carHi+1])
	return out
}
