# Dead ends

Things that were tried, measured, and did not work. Recorded so the next person
— or the next session — does not spend the same day on them.

Each entry says what was tried, what the measurement was, and why it failed, in
that order. An entry here is not a warning against the idea in general; it is a
record of one attempt and the evidence it produced.

## A longer cyclic prefix does not buy back the low carriers

**Tried** because the microphone-path profile abandons 375–1031 Hz, where a
coupling network's group delay near its corner runs past the 20-sample cyclic
prefix. Another FM modem's narrow mode uses 300–3000 Hz over the same physical
path and reaches 12,750 bps, so it evidently tolerates what we do not. The
prefix is 1.9% of a symbol; doubling or quadrupling it looked cheap for 14 more
carriers, +39%.

**Measured** by sweeping `cpLen` from 20 to 192 samples — 1.9% to 15.8%
overhead — with the `dataport` profile through a microphone path calibrated to
reproduce the on-air failure. QAM16-3/4 decoded **0 of 12 at every prefix
length**. Ten times the guard interval changed nothing.

**Why** it fails: if the low carriers were being lost to delay spread exceeding
the prefix, a longer prefix would recover them. They are not. They are
attenuated to nothing by the high-pass, and no guard interval brings back
energy that is not there. QPSK-1/2 gets 12/12 at every prefix length, which is
consistent with lost margin rather than destroyed structure.

**Still open:** how that modem uses the bottom of the band is unexplained, and
it is worth 40% more payload per symbol: 42 data carriers against 30.

## Software pre-emphasis does not fix a microphone path

**Tried** because a mic path's low carriers arrive with the wrong amplitude, so
tilting the transmitted spectrum the other way should cancel it.

**Measured** by transmitting a spectrum tilted 15.8 dB and looking at what
arrived: the received tilt changed by **0.2 dB**. The radio imposes its own
response on whatever it is fed.

## Slow start in the rate controller is unreachable

**Tried** because finding a rung too high costs a failed group and its retries,
while finding one too low costs only the rate difference over a few frames — so
a session should climb quickly before it has seen any failure.

**Measured** as exactly nothing, because a session opens at its ceiling. There
`StepUp` refuses immediately, so the climb path never runs, and the first
step-down ends slow start permanently. The flag was true only in the one state
where it could not be used.

**Would work** if sessions opened low and climbed — which was also tried, and
made every frame nine times longer, because block count is fixed when the
waveform is built and does not follow the mode. See `PayloadHint`.

**Revisited 2026-12-10.** Frames follow the ladder since `PayloadHint`
(48d7420), and a group's poll goes one rung down until the rung has earned it
since 402474e, so a probe that fails comes back as an SREJ rather than a
silence. Above a QAM16-3/4 ceiling a session's data now opens at QAM16-3/4 and
climbs by the group while the session is young (`rater.begin` in
`internal/arq/rate.go`), after a QAM64-3/4 ceiling cost one direction one to
three unanswered transmissions per transfer on the air on 2026-11-14. It opens
at QAM16-3/4 and not at the bottom: a Send is still cut once, at the rung
current when it arrives, so a bottom start would cut the first 4096 bytes into
the smallest chunks the ladder has. At or below a QAM16-3/4 ceiling nothing
changed.

## Neither interlock experiment survived the channel it was designed for

**Tried** as two answers to the same fault, in August 2026, when transfers
stalled behind carrier-sense holds of several seconds against a channel
nobody was transmitting on. `STERNA_REPLY_CS=go` let an acknowledgement
skip carrier sense entirely, on the reply-slot reasoning half-duplex
protocols have always used: the frame being answered is itself proof the
channel just went quiet. `STERNA_FLOOR_FREEZE=on` kept FM capture
quieting out of the squelch's floor reservoir, so a received transmission
could not teach the receiver a floor far below the real one.

**Measured** twice, and the first measurement was worthless: a
four-arm A/B run sequentially on 2026-08-10 gave CONTROL 2/3, reply-slot
2/3 but six times slower, and zero completions for both freeze arms — a
verdict destroyed when the far station's transmit audio turned out to
have been failing from mid-matrix onward. The rerun on 2026-08-12 was
interleaved round robin, three rounds, both stations reconfigured per
arm: **ten of twelve transfers finished at an identical 167 B/s, with
one no-answer and one slow run falling in different arms.** No arm
effect at all.

**Because the fault had been fixed elsewhere.** Closing the radios'
squelches — the configuration the field-test checklist recommends first,
though no longer the only one carrier sense handles (see **Returned**
below) — gives carrier sense about 50 dB between idle and
occupied instead of about 3, and the quieting-collapse mechanism these
experiments fought simply cannot arise on that receive path. Both
toggles and the code they gated are removed rather than left as
permanently-off configuration surface. The reply-slot exemption took
`SendReply` and `ReplyTransceiver` with it: with the exemption gone they
were exactly `Send` and `sendFrame`, and a distinct method that does
nothing distinct is a trap for the next reader.

**Would return** on a receive path whose floor is hiss rather than
silence — a data-port radio tapping the discriminator has no squelch to
close, so it idles on constant noise and the quieting collapse is live
again. The mechanism is documented here rather than kept in the tree
because reviving it should start from a measurement on that path, not
from resurrecting a switch nobody has tested since the channel changed.

**Returned** in September 2026, from that measurement. The bench pair
had moved to open squelch for other reasons, and carrier sense then read
a far station's carrier as a clear channel and learned its quieting as
the floor. Keeping quieting out of the floor is now half of the rule
that reads that quieting as busy (`internal/radio/squelch.go`), and not a
switch: replayed on 42 open-squelch recordings, the rule without it
still collapsed onto the quieting.

## Blaming the machine for a test failure the harness was hiding

**Tried** three times across two sessions, in August 2026, whenever
`internal/link`'s answerer test failed: assume CPU starvation and build
a guard that voids the run. First by counting capture chunks the cable
dropped when a consumer stalled. Then, when that missed the failure, by
also counting mixer ticks processed behind the wall clock. Then, when
that missed it too, by re-measuring the machine's decode cost at the
moment of failure. Between the second and third, the payload was halved
from 2048 bytes to 1024 to make the failure rarer — which is the tell,
and it was recorded in the test's own comment at the time.

**Measured**, finally, by making the harness honest instead of adding a
fourth check. The transfer loop sent its messages in a goroutine and
returned silently on error, so a session the ARQ had already declared
lost was reported as `delivered 256 of 1024 bytes before the deadline`,
and the poll then waited out the whole four-minute deadline with nothing
transmitting. **The 241 seconds everybody kept quoting was the deadline,
not work.** The moment the send error was captured and the wait cut
short, the same failure took **19 seconds on an idle machine with no
other package running** — while three runs under 3× CPU load passed in
21 to 24.

**Because the evidence had been fabricated by the instrument.** Every
symptom that pointed at a slow machine — the long runtime, the fraction
of the payload, the correlation with a loaded tree — was the harness
turning a dead session into a slow-looking one. `overruns=0`,
`lateTicks=0` and a 3 % scheduling stall were the truth all along and
were read as "the guard is not sensitive enough" rather than "the
diagnosis is wrong".

**What to take from it.** When a test reports a partial result, check
that the thing producing the result has not already stopped: a harness
that discards an error and then waits for a deadline will describe every
death as a slowdown. And when a guard has to be widened twice to catch a
failure, that is evidence against the diagnosis, not a reason for a
third check. The guard is still in the tree, because dropped chunks and
late ticks are real; but nothing has yet been shown to fail because of
them.

**One thing recorded here may not belong here.** The harness fault above
— a receiver handed a burst as its first sample learns its noise floor
from inside the signal and then decodes nothing at all — was filed as a
property of the test rig, because that is where it was found. On
2026-08-16 a station on the bench was seen doing exactly that on real
hardware: audio arriving at −16 dBFS, no frame decoded for thirty to
fifty seconds at a time, not even a header. The recordings are in the
maintainer's out-of-tree evidence archive, not in this repository. Until the
burst gate is instrumented well enough to say otherwise, treat "that was only
the harness" as an assumption rather than a finding.

## Rate control should not refuse to descend onto the bottom rung

**Tried** in August 2026, on what looked like unusually good evidence.
The handshake has always avoided the bottom rung deliberately —
`atTheCallingRung` descends and then comes back up one, because the
bottom is the most robust *modulation* and not the most robust *frame*:
the same bytes take the longest airtime and accumulate the most clock
drift. The eval grid agrees offline, where BPSK-1/2 is dominated at
every SNR in the table and delivers 0.50 against QPSK-1/2's 1.00 at
12 dB. On the air, a bring-up test decoded 6 of 6 at QPSK-1/2 over a
path where BPSK-1/2 managed 1 of 18. Rate control, meanwhile, walked
happily onto the bottom rung — so the two halves of the same system
disagreed about which mode was the safe one to retreat to, and making
them agree looked like a free correctness win.

**Measured** as a large regression. The session test at 3 dB went from
**18 passes in 20 to 10** with the descent blocked one rung above the
bottom. Nothing else changed.

**Because a frame's decode probability in isolation is not what a
struggling exchange is bidding for.** Whatever the grid says about
BPSK-1/2 on its own, having the rung available is worth something when
both ends are descending and hunting for anywhere they can hear each
other. The handshake's reasoning is still right for the handshake — one
short frame, no negotiation, and the airtime argument dominates — and
that is the difference: a call is one frame, a transfer is a
conversation.

**Worth knowing before trying again:** the eval grid measures one frame
size on one profile, and the link tests run at a *wideband* SNR that
differs from the receiver's in-band figure by about 10 dB. Neither
number transfers to the other setting without care, and this is the
second time a conclusion has been drawn across that gap.

## Every CONNECT of a call at the calling rung (2026-12-28)

**Built, measured twice, reverted.** A call's unanswered CONNECTs step the
ladder down, so from the default `QAM16-3/4` ceiling the fifth and sixth of
its six attempts go at `BPSK-1/2`, and before a failed call gave the ladder
back so did the whole of the next call. The handshake avoids the bottom rung
on purpose (the entry above has why), so sending all six at `QPSK-1/2`
looked like tidying up.

**The first measurement agreed, and was looking in the wrong place.** Offline,
a CONNECT through 82 simulated path points decoded as often at either rung
(4058 and 4098 times in 5400 over the 27 marginal points), and whole calls
wholly at `BPSK-1/2` connected no more often than calls wholly at `QPSK-1/2`
over hum and a slow fade. But the noise points stopped at -6 dB, where both
rungs still decode nearly everything, and the whole calls never had the call
as shipped as an arm: four attempts at `QPSK-1/2` and then two at `BPSK-1/2`.

**Measured** again where noise ends a CONNECT. Offline, 200 a rung a point
through the narrow-FM path: 72 against 49 at -9 dB, 40 against 4 at -10 dB,
9 against 0 at -11 dB, and the same shape on `dataport` and in white noise.
The header is the same at every rung and failed as often at both; of the
frames whose header was read, `QPSK-1/2` lost the payload and `BPSK-1/2` did
not. As whole fresh calls between two stations at the shipped defaults, 20 an
arm, the shipped mix against all six at `QPSK-1/2`: 10 and 4 connected with
noise at -10 dB one way and -5 dB back, 10 and 6 at -9 dB both ways, 20 and
19 over a 1 Hz fade, 7 and 6 over mains hum. On the noise paths 11 of 60
CONNECTs at `BPSK-1/2` opened a session and 9 of 148 at `QPSK-1/2` beside
them.

**Why** the first look missed it: the two rungs differ only in a window 2 to
3 dB wide just above where nothing decodes, and a sweep that stops where the
losses begin cannot see it. Elsewhere the rungs are equal or, on a deep
fade, the shorter frame wins (34 against 7 of 200 at 3 Hz to a depth of
0.99), which is why a call still starts at `QPSK-1/2`.

**Still open:** all of it is the simulator, whose noise is white across the
whole sample band; on the air the only comparison is the bring-up test the
entry above cites, which went the other way. On the path that was worse one
way, half the sessions that opened then failed to move 64 bytes (5 of 10,
and 2 of 4). And a call that alternated the
two rungs from its second attempt connected as many calls sooner on the
noise path (a median 8.6 s against 17.7 s) and later on the fade (10.6 s
against 7.7 s); it was one batch of 20 and was not adopted.

## Per-carrier confidence weighting in the header decode (2026-09-05)

**Built, measured, removed. It changed nothing.**

The reasoning was sound and the defect it targeted is real. `decodeHeader`
equalises each carrier and computes its LLR against a **single scalar noise
variance for the whole band**, so a carrier smeared by group delay is judged by
the same yardstick as a clean one. That is worse than it sounds: dispersion
past the cyclic prefix does not attenuate a carrier, it *moves* it, so `|z|`
grows and the max-log metric reads the growth as **certainty**. On the real
path's numbers the worst carrier produced about 2.4x the confidence of a
healthy one with its sign correct 64 % of the time — a confident lie, which
costs a convolutional decoder far more than an erasure would.

It is worse again on `anyradio`, which is the profile most links run: 36
carriers give 72 cells for a 76-bit codeword, so the wrap-around repetition
never wraps. Every coded bit is carried exactly once, four are never sent, and
a poisoned carrier has nothing to be outvoted by.

The fix was a one-sided per-carrier weight — believe a carrier less when its
own reference residual is worse than the band median, never more — plus a
median rather than a mean for the band figure, since the mean is dragged up by
the very carriers it is meant to judge.

**Measured A/B, 40 runs per cell, QAM16-3/4 on `anyradio`, across SNR 7–26 dB
and dispersion 0–120 samples: byte-for-byte identical results.** Not a small
gain — no gain.

The reason is visible in the same table. Where a few carriers are damaged and
the rest are healthy (dispersion 30–60, which reproduces the on-air MER shape),
the header decodes anyway: a rate-1/2 K=7 Viterbi absorbs the two or three bad
bit-pairs without help. Where the header does fail (dispersion 120), *most*
carriers are damaged, so down-weighting the worst leaves nothing good to lean
on. There is no severity in between at which the weighting is what makes the
difference.

Kept from the attempt: `Rx.HeaderFails`, which counts the failure that was
previously invisible, and a correction to `headerSymbol`'s comment, which
claimed the header "gets stronger, never weaker, as the profile widens" — false
for `anyradio` at 0.947x, and it is the default for a handheld's microphone
path.

If a path ever appears where a *minority* of carriers are destroyed while the
header still fails, this becomes worth building. Nothing measured so far is
that path.

## The "stalls at exactly one window" ARQ bug (2026-09-06) — it was not a bug

**Three explanations, two of them wrong, and the real cause was a second
process.**

On-air ARQ transfers stalled repeatedly at exactly **1740 bytes** — `448
MaxPayload − 13 overhead = 435`, times the default window of 4. Such a clean
number looks like a protocol signature, and it was treated as one.

It was attributed, in order, to:

1. **Acknowledgements lost at rapid turnaround**, the failure class
   `internal/link` was built for. Withdrawn when decoding both stations'
   recordings showed one interface had failed and the return path was carrying
   3 frames for every 12.
2. **Path asymmetry from that failed interface.** Withdrawn when the stall
   survived replacing the cable and the interface, on a link then measuring
   100 % and 96 % one-way.
3. **Nothing.** With the systemd unit actually stopped on one station,
   transfers complete: two of three at 4000 bytes, and the one failure stopped
   at 3480 — *two* windows, not one.

**The harness was checking for a process named `sterna` while the unit runs the
binary as `sterna-ab`.** Two instances were competing for one sound card
through every failing run. The exact-one-window signature was two processes
taking turns on a converter, and it was mistaken for a protocol invariant
because it was so precise.

Fixed in `contrib/xfer-link.sh`, which now checks both names — as
`link-asymmetry.sh` already did.

**What to take from it.** A suspiciously exact number is not evidence of a
protocol cause; it is equally consistent with a mechanical one. And a
precondition check that names a process is only as good as the name: the same
`sterna` / `sterna-ab` trap caught an ad-hoc command earlier the same day, was
diagnosed, and was not then looked for in the harnesses.

---

*Add to this file rather than deleting a failed experiment's comment. The
measurement is the value; the conclusion may not survive.*
