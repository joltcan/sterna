# Dead ends

Things that were tried, measured, and did not work. Recorded so the next person
— or the next session — does not spend the same day on them.

Each entry says what was tried, what the measurement was, and why it failed, in
that order. An entry here is not a warning against the idea in general; it is a
record of one attempt and the evidence it produced.

## A longer cyclic prefix does not buy back the low carriers

**Tried** because the microphone-path profile abandons 375–1031 Hz, where a
coupling network's group delay near its corner runs past the 20-sample cyclic
prefix. VARA FM narrow uses 300–3000 Hz over the same physical path and reaches
12,750 bps, so it evidently tolerates what we do not. The prefix is 1.9% of a
symbol; doubling or quadrupling it looked cheap for 14 more carriers, +39%.

**Measured** by sweeping `cpLen` from 20 to 192 samples — 1.9% to 15.8%
overhead — with the `dataport` profile through a microphone path calibrated to
reproduce the on-air failure. QAM16-3/4 decoded **0 of 12 at every prefix
length**. Ten times the guard interval changed nothing.

**Why** it fails: if the low carriers were being lost to delay spread exceeding
the prefix, a longer prefix would recover them. They are not. They are
attenuated to nothing by the high-pass, and no guard interval brings back
energy that is not there. QPSK-1/2 gets 12/12 at every prefix length, which is
consistent with lost margin rather than destroyed structure.

**Still open:** how VARA uses the bottom of the band is unexplained, and it is
worth 39% of our throughput.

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
squelches — the correct configuration, and the one the field-test
checklist now teaches — gives carrier sense about 50 dB between idle and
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

## Counting what the harness lost does not detect a starved harness

**Tried** twice, in August 2026, against `internal/link` tests that fail
under a parallel tree run for reasons that have nothing to do with the
protocol. First by counting capture chunks the cable dropped when a
consumer stalled; then, when that missed, by also counting mixer ticks
processed behind the wall clock. Both are records of something being
lost, and both are cheap, which is what made them attractive.

**Measured** as insufficient, in the most direct way available: the
answerer test was reproduced under 3× CPU load, failing at 241 s where
it takes 24 alone and delivering a quarter of its payload — with
`overruns=0`, `lateTicks=0`, and the test's own polling loop waking only
3 % late across four minutes. A third counter, added at that point,
would have caught nothing either.

**Because starvation need not lose anything.** The cable kept perfect
time and every chunk arrived; the DSP simply took longer than the audio
it was decoding, and an acknowledgement computed late is late against a
deadline sized for a machine that keeps up. Nothing is dropped, so
nothing is counted, and the link is blamed for the scheduler. What
detects it is a measurement rather than a counter — `requireRealtime`
already times three bursts against the delivery buffer's slack, and the
only thing wrong with it was that it ran once, before the load arrived.
A failed run now asks again at the moment of failure.

**Worth knowing before trying to improve on this:** starvation cannot be
reproduced on demand. The same 3× load that broke that test at 241 s let
it pass at 21 s on the next attempt, which is why the decision is a pure
function tested at chosen values rather than a test that loads the
machine and hopes.

---

*Add to this file rather than deleting a failed experiment's comment. The
measurement is the value; the conclusion may not survive.*
