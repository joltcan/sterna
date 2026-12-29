# Field test: data-port radios

A night with radios that have a real data port answers questions a handheld
cannot. This is the running order, what to record, and why each step is there.
It is kept up to date as findings change — check the date at the bottom before
relying on a number in it.

The single most useful thing you can bring back is **recordings**. A `.wav` of
what arrived can be re-analysed indefinitely; a remembered impression cannot.
Every step below says what to record.

## What to bring

- Two stations, each: a computer running `sterna`, a USB audio interface, a PTT
  cable. Two radios **with data ports** — the 9600-baud pin on a six-pin
  mini-DIN, or an accessory connector that bypasses the microphone amplifier.
- A handheld pair as well, if you have them. Several steps compare data port
  against microphone path, and that comparison is the point of the night.
- Something to attenuate with, if you have it: a dummy load, or simply distance.
  Half the questions below are about behaviour as a link degrades, and a
  too-perfect path answers none of them.

## Before anything goes on the air

Work through these in order. Every one of them has silently wasted an evening
at least once.

**0. Run `contrib/linkcheck.sh`, and run it again after anything changes.**

It sends five frames each way on the `fsk1200` bring-up waveform and reports
whether they arrived, at what signal quality, and whether that is better or
worse than the last run. The point is what it *excludes*: fsk1200 has no mode
ladder, no rate control and no ARQ, so a failure there is the audio path, the
PTT wiring or the radios, and cannot be the protocol. It restores any service
it stopped on the way out, and appends each run to `~/.sterna-linkcheck.tsv`,
so "worse than yesterday" is a fact rather than an impression.

It keys both radios, so tell it about both stations first: their ssh hosts,
their callsigns and their hardware go in `~/.config/sterna/bench.env` (or the
environment), which [`contrib/bench.env.example`](../contrib/bench.env.example)
documents, and it refuses to start without them: `A_SSH`, `B_SSH`, `A_CALL`
and `B_CALL`. The calls are what goes on the air, so each must be the licensed
call of the station that transmits; each station's test transmissions identify
it with its own. A station that normally runs sterna as a service also needs
`A_STOP` and `A_START` (or `B_STOP` and `B_START`), the commands that free the
sound card for the run and give it back afterwards; without them the run
refuses to start if any modem process (`sterna`, `sterna-ab`, or the file
name `BIN` has) holds the card.

Run it:

- whenever a link misbehaves, **before** forming any theory about the modem;
- before and after changing anything touching audio, PTT, levels or a radio's
  own settings;
- after any reboot — stored mixer state and a radio's settings do not reliably
  come back the way they went down;
- before and after trying a new feature on the air, so a change in the numbers
  can be attributed to the feature rather than to the day.

It exists because of 2026-08-17, when a bench spent most of a day chasing an
acquisition fault through eight refuted hypotheses while, at least part of the
time, the audio path itself had moved underneath the measurements. There was
no quick way to rule the path in or out, so everything measured above it was
suspect and nobody could tell. Five frames each way would have said so in two
minutes.

1. **Battery save OFF on every radio.** Handhelds duty-cycle their receiver
   to save power — "SAVE 4:1" means it is asleep four fifths of the time,
   waking briefly to sniff for carrier. A voice caller never notices the
   missed half-second; a modem loses the preamble of most transmissions and
   decodes perhaps one frame in ten, varying run to run. It is the single
   most data-hostile default a handheld ships with, and it looks exactly like
   a marginal RF path. Check the mic-gain setting while you are in the menu —
   a low one transmits near-silence from an interface's line level.
2. **Transmit power LOW, and radios apart.** Two handhelds on one desk at
   full power overload each other's receiving front ends, and an overloaded
   front end produces the most misleading failure in this document: the
   carrier arrives loud, every level meter reads healthy, and almost nothing
   decodes — one frame in twenty, varying run to run. It reads exactly like a
   modem bug, survives every software fix, and follows the radios between
   computers. Low power for bench work, always; metres of separation help
   further. (A transmission can also disrupt the computers' own WiFi at these
   distances, which eats SSH sessions and remote test output — detach long
   runs and collect their logs afterwards.)
3. **Both radios on the same channel, and prove it.** Key one by hand and hear
   the other open. Do not skip this because it is obvious — an evening ended
   with "no RF at all" that turned out to be exactly this.
4. **Same bandwidth setting on both**, W or N. A mismatch is a large silent
   penalty: wide into narrow over-deviates and distorts, narrow into wide
   arrives 6 dB down. Note which you used; it belongs in every result.
5. **Tail tone elimination off on both**, until we know whether it matters. It
   puts energy on the channel exactly where the last symbols and the turnaround
   live. Untested either way, and worth an A/B of its own if there is time.
6. **Time-out timer longer than the longest transmission.** Two minutes is
   plenty on the defaults; sterna's own guard cuts at `-max-transmit` plus
   `-txdelay` plus 5 s, 65.5 s as shipped. The guard lives inside the
   process, so if sterna crashes or is killed outright while keyed, the
   radio's timer is the only thing left to end the transmission.
7. **Levels, using `sterna levels` at both ends.** Judge by the **in-band**
   column, not the peak — they differ by however much sub-audible rumble the
   radio adds, and on one handheld that was 33 dB. Aim for a *received signal*
   near −15 dBFS. The meter will tell you when it has heard one; until then it
   is showing you hiss, and a signal can land above or below the hiss (on the
   two stations here, in recordings of 2026-09-28, it landed below), so centre
   the signal, not the hiss. A far carrier with nothing on it reads `hiss
   down N dB — carrier?`.
8. **Same profile and mode ceiling at both ends.** A profile is not negotiated:
   a receiver cannot decode a foreign profile at all, so a mismatch is a dead
   link rather than a slow one.
9. **`-txdelay` long enough for both radios.** 500 ms is the default and clears
   a Baofeng. It has to cover this radio's turn-on, the far end's squelch
   attack, and the far radio's recovery from its own transmission — a
   property of the *far* radio, and radios differ. A session lengthens the
   delay on its own for a far station that keeps missing our replies, in
   200 ms steps up to 2 s, and tries shorter again once they are heard. A
   data-port radio keyed by CAT or a proper PTT line may be quicker, and since
   the delay is dead airtime on every transmission a shorter one is worth
   finding — but only with a real transfer, as measurement 5 describes. Leave
   the default until then. `-txdelay` is accepted from 0 to 2 s.
10. **Prove each direction carries *modulation*, not just carrier — and
    re-prove it whenever results change character.** Transmit from each end
    while watching the far end's level line: a healthy transmission reads as a
    signal with its level (`good — -28 dBFS` on the Digirig bench station's
    recording of 2026-11-05, under hiss at −15); with the squelch open, a
    keyed transmitter with a dead audio path reads `hiss down N dB —
    carrier?` and no signal follows — the far radio's hiss goes *quiet* (FM
    capture effect) and nothing takes its place. Key for less than five
    seconds: a carrier held longer is taken for a volume turned down, and
    reads as an idle channel for the rest of it. `hiss down N dB — carrier?`
    with no signal after it does not by itself prove a dead audio path,
    though. The meter reads a weak link the same way, and hum on the audio,
    and frames that peak under −45 dBFS in the band, and the data-port
    profiles (`docs/RELEASE-NOTES.md`, Known issues and limitations), so
    confirm with a decode at the far end before blaming the cable. On a
    Kenwood-style K-connector this failure keeps PTT working, because PTT is
    DC on the very same mic line the audio rides on, so "it keys, therefore
    the cable is fine" proves nothing about audio. This cost four measurement
    arms in one night: the fault arrived spontaneously mid-session, every call
    was "answered" by a silent carrier, and it looked exactly like a protocol
    regression until the far meter showed quieting instead of signal.

    **And prove the RECEIVE side too, which this step does not.** The
    transmit-side twin of that fault happened on 2026-09-05 and is invisible
    to everything above: the far meter reads a perfectly healthy level while
    the interface's own capture delivers nothing usable. That one's capture was
    a staircase — a median sample-to-sample change of *zero* with 89 % of its
    energy below 100 Hz, where no carrier of ours sits — and the link carried
    3 frames one way for every 12 the other. Record a few frames at each end
    and read them back:

    ```bash
    sterna levels -audio wav -in capture.wav -plain -detail -interval 1s
    ```

    It says `rumble below band` or `CLIPPING — turn down` outright, which
    is how it read that day's two faults once it could read a file. Those
    recordings are not in the archive, so the meter as it now is has not
    read them. It also names a hum comb (`hum: … comb`) heard under the far
    carrier: a ground loop or pickup at either station, which on 2026-10-07
    was one radio's charger while it charged, on top of field pickup on that
    station's interface lead; or, on neither mains grid, a generator's. A
    one-sided measurement cannot see an asymmetry, so decode **both** ends'
    captures of the same exchange — that comparison is what finally caught
    it, after hours spent on modem explanations.
11. **Close the squelch on every radio that has one.** This is the single
    cheapest robustness setting on the bench, and it was learned the
    expensive way. With the squelch open, the receiver idles on hiss and
    carrier sense has to separate a signal from noise across about 3 dB;
    closed, it idles on silence and the same decision has about 50 dB.
    Everything downstream gets easier: levels become one number to set
    rather than a balance between two, and the phantom-busy holds that
    once cost an evening cannot arise at all — the two interlock
    experiments built to fight them measured no effect on a closed-squelch
    path and were removed as switches. Keeping the quieting out of the
    floor came back in September 2026 as part of the open-squelch rule
    below; see [DEAD-ENDS.md](DEAD-ENDS.md).

    The cost is bounded and already paid for: squelch attack time hides
    inside the transmit delay, which is why the preamble-clipping cliff
    a one-way sweep finds (100 ms one way, 150 ms the other on the bench
    pair) is radio turn-on **plus** far-end squelch attack.

    A data port has no squelch to close — it taps the discriminator and
    idles on constant hiss — so the modem must work either way, and it
    does. If frames start chopping at real range, opening the squelch is a
    legitimate field knob: re-run `sterna levels` afterwards and expect
    carrier sense to get less certain.

    With the squelch open, carrier sense reads a far station by the quiet
    its carrier brings: the level falling 6 dB or more under the hiss the
    station idled on, or, on `anyradio`, the hiss falling in the band under
    the lowest carrier. It keeps that quiet out of its floor, so the
    phantom holds do not come back with the hiss. One consequence for the
    operator: after the receive volume is turned up, carrier sense follows
    the new hiss in a median of about five seconds, and after a small turn
    down (7 dB, replayed) in about four; but turned down far enough that
    the hiss sits wholly 6 dB or more under its old floor (9 dB, replayed)
    it reads busy until it has gone 30 s without hearing that floor or
    transmitting — a median of about 50 s in replay while traffic went on,
    less on a radio with no receive mute. The limit: on the
    data-port profiles, which leave no such band, a far station whose
    frames arrive as loud as the hiss reads clear while they play, and a
    station can key over them. Measured on the recordings of 2026-09-25 to
    28; see `internal/radio/squelch.go`.

    The rule that follows a receive volume turned up does not know a volume
    knob from a signal. Anything that holds over the threshold for about
    three seconds with no sterna frame found in it is taken for the new
    floor, and about two seconds later the channel reads clear with it
    still there: a steady signal 20 dB over the floor read clear at the 49th
    reading of 100 ms. So voice, another data mode or a bare carrier that
    arrives louder than the idle level (which is how everything arrives
    through a closed squelch) stops holding sterna off after about five
    seconds, and sterna can then transmit over it. The link simulator's
    steady noise, 50 dB over a cable's floor, is adopted this way. It has
    not been seen on a recording from a radio, because none of those
    replayed for this holds such a signal: on the bench the far station arrives under the hiss
    or in bursts shorter than three seconds, and replayed through this rule
    the 22 station recordings in `debug/` and two of VARA FM calls never set
    it off. Do not read that as
    the rule being safe on a shared channel. Listen first, and when testing
    beside other traffic, note in the result whether anything else was on
    the frequency.

## What to measure

Run each with `-record`, keep the `.wav`, and note bandwidth setting, profile,
mode ceiling, and both in-band levels alongside every number.

**Every measurement needs at least three runs.** On-air throughput on a
marginal path has been seen to span 18 to 67 bytes/s with nothing changed
between runs, and total failure in the same session. A single sample cannot
distinguish a change from noise, and a night of single samples produces a night
of wrong conclusions. This is the discipline that matters most.

### 1. Does the data port beat the microphone path, and by how much

The core question. Same radios, same everything, only the cable moves.

    sterna run -mycall N0CALL -profile dataport      # data port
    sterna run -mycall N0CALL -profile anyradio      # microphone path

Expected from the bench: `dataport` 21–37% faster than `anyradio` at the same
mode (the more, the longer the frame), because it uses 50 carriers against 36. **Expected is not measured** — the reason
`anyradio` exists is that `dataport` decoded 0 frames of 4 over a microphone
path where `anyradio` decoded 4, and nobody has confirmed the reverse case on
real hardware.

Record: transfer time for a fixed file, three runs each, and the `.wav`.

### 2. How high does the mode ladder actually climb

With `-adapt` on and a `QAM64-3/4` ceiling, watch where rate control settles on
a good path. The bench says a data port should carry QAM64-3/4 at 6.6 kbit/s
and QAM256-3/4 at 9.3. On air over FM the distortion floor usually stops it
lower, and where it stops is the number that decides how much of the ladder is
real.

Record: the final mode from the log, and the goodput.

### 3. Does `dataport-wide` work at all

This cannot be tested on a handheld and is the main reason for the night. It
needs about 6 kHz of flat audio response and emits roughly 20 kHz of RF, so it
does not fit a 12.5 kHz channel plan — **check your band plan and your licence
before transmitting it**, and prefer 70 cm where there is room.

    sterna run -mycall N0CALL -profile dataport-wide -mode QAM64-3/4

Record: whether it decodes at all, the mode reached, and the goodput. The bench
says 13.3 kbit/s at QAM64-3/4.

### 4. Where the link breaks as it degrades

Add attenuation or distance until the ladder starts stepping down, and keep
going until the session fails. This is the measurement the simulator most needs
calibrating against, and the one nobody has.

Record: goodput and settled mode at three or four levels of degradation, plus a
`.wav` at each. The recordings matter more than the numbers here.

### 5. The shortest `-txdelay` that works

Dead airtime on every key-up, so on a fast-keying radio a shorter delay is free
throughput — but only a real transfer can measure it. A one-way frame count
cannot see a turnaround: its receiver never transmits, so it never has to
recover from its own transmission, and that recovery is one of the things
the delay buys. A one-way sweep once favoured 150–200 ms; the comment on
`radio.DefaultTXDelay` records why that measurement cannot decide this
setting, and what is still unsettled.

1. **Prove both directions first**, with `contrib/link-asymmetry.sh`. A
   comparison across a link that is weak one way measures the weak direction,
   not the setting.
2. **Find the preamble-clipping cliff** with `contrib/txdelay-sweep.sh`. It
   counts one-way frames, so what it finds is the value below which nothing
   decodes — not the value to run.
3. **Choose the value** with `contrib/xfer-link.sh`, interleaved — 500 ms,
   then the shorter value, then 500 ms again — and throw away and re-run any
   arm whose receiver logged undecodable frames: that arm was decided by
   activity on the channel, not by the setting.

Record: the cliff per radio, and the transfer time and retries at each value
tried.

### 6. Longer transmissions

Two flags make a transmission longer. `-blocks` sets the size of each frame:
long frames measured about +18% goodput on a clean cable, at the cost of a
longer resend when one is lost on a bad channel — a lost 2.4 s frame is 2.4 s
to send again. `-window` sets frames per key-up, which spreads the PTT delay
and the turnaround over more data in the same way, but has no measured figure
of its own yet. Either holds PTT down longer.

Record: goodput at the default and at a larger `-blocks`, then at a larger
`-window`, three runs each.

## Open questions this night could settle

- **Is the cyclic prefix too short?** We abandon 375–1031 Hz because a
  microphone path's group delay near its corner exceeds the 20-sample prefix.
  Another FM modem's narrow mode uses 300–3000 Hz over the same physical path
  and reaches 12,750 bps, so it evidently tolerates what we do not. A data port
  has no such corner, so comparing `dataport` (which uses those low carriers) against
  `anyradio` on a data port isolates the question: if the low carriers work
  fine there, the prefix is the reason we cannot use them on a microphone path.
- **Does narrow FM cost throughput, and how much?** One handheld run suggested
  it did and the variance made it unprovable. With three runs per setting this
  is answerable.
- **What does the transmit side actually put on the air?** Every failure so far
  has traced back to not being able to see it. One station recording while the
  other sends a known signal is the measurement; the analysis is offline.

## After the night

Bring back the `.wav` files above all. They can be replayed through the
receiver with no radio at all:

```bash
sterna rx -audio wav -in recording.wav -waveform ofdm -profile dataport -mode QAM16-3/4
```

That is how the microphone-path fault was eventually understood, months after
the recording was made.

---

*Last updated 2026-11-05. Figures quoted as "the bench says" are simulated or
measured over a cable, not on the air; treat them as expectations to be
falsified rather than results.*
