# Hardware: what you need, and what limits your speed

## The short version

A sound interface, a cable to your radio, and a way to key the transmitter.
How *fast* the link can run is decided almost entirely by one thing: **which
socket on the radio the audio goes through.**

## Narrow and wide

Two audio paths exist on most FM radios, and they are not equivalent.

**The microphone and speaker path** is what a handheld gives you, and what a
mobile gives you if you use its mic socket. It passes roughly **300–3000 Hz**,
and it is not flat: transmit audio is pre-emphasised (treble boosted) and
receive audio is de-emphasised to match, because that is how FM voice has worked
since long before anyone sent data over it. Everything fits in about 3 kHz.

**The data port** — the 9600 pin on the usual six-pin mini-DIN — is a tap taken
directly off the modulator and the discriminator. It bypasses the emphasis
curves and the voice filter entirely, and passes roughly **6 kHz, flat**.

Twice the bandwidth is worth roughly twice the speed. For comparison, the
proprietary modem this project replaces reaches about 12,750 bps through the
microphone path and about 25,200 bps through the data port.

So a radio without a usable data port is not slow because of software or
licensing. It is slow because there is physically less room to work in.

## Choosing one

```bash
sterna run -mycall N0CALL                          # ofdm on the anyradio profile, the default
sterna run -mycall N0CALL -profile dataport        # data port: 21-37% faster
sterna run -mycall N0CALL -profile dataport-wide   # data port only, roughly twice dataport again
```

The default is the microphone profile, because a profile is not negotiated and
a mismatch costs the whole link rather than some throughput — so the default
has to be the one that works on every kind of hardware. That is `anyradio`, not `dataport`.

`dataport` occupies 2.3 kHz of audio, from 375 Hz up. It is the right profile
for a flat path — a cable, or a data port — and **it does not work through a
radio's microphone path**: measured over the air through two handhelds, it
decoded 0 frames of 4 where `anyradio` decoded 4. Use `anyradio` on a
microphone path.

`anyradio` is `dataport` lifted to start at 1031 Hz instead of 375. A mic
path high-passes around 300 Hz, and near that corner the group delay runs past
the waveform's cyclic prefix, so the lowest carriers arrive smeared beyond what
any equaliser can undo — they come in *louder* than mid-band and measure −2 to
−4 dB MER against +15 at the top. Lifting the bottom carrier clear of the
corner costs 14 of the 50 carriers and buys a working link: over the air it
ran clean to QAM16-3/4.
### What the default costs, and why it is still the default

`anyradio` gives up speed for working on a microphone path, and in the
simulator nothing else:

| | `anyradio` | `dataport` | `dataport-wide` |
|---|---|---|---|
| carriers | 36 | 50 | 99 |
| speed for the same data, same mode | — | **21-37% faster** | faster again |
| simulated floor, 60-byte QPSK-1/2 frame, noise continuing between frames | 12.0 dB | 12.0 dB | 12.0 dB |
| the same, noise only around the frame | −2.5 dB | −2.5 dB | −1.0 to 0.0 dB |

The speed figure is a range because the four-symbol preamble is fixed: at
QAM16-3/4 it is 21% on a 60-byte frame and 37% on a full one, approaching the
40% ratio of their per-symbol payloads (42 data carriers against 30) as frames
get longer. In airtime that is 18% to 27% less for the same data. So the gain
is larger for file transfer than for chat.

In the simulator the floor depends on what the noise does between frames, and
in neither case does `anyradio` need more than the others. This table used to
say otherwise — `dataport` about 2 dB more sensitive than `anyradio`, and
`dataport-wide` a further 1 dB — and that changed the advice: an operator with
a data port was told they were choosing how far the link reaches as well as its
speed. Those figures came from a test harness that scaled its noise against a
stream holding half a second of silence either side of the burst, so a shorter
burst met less noise than the figure said, and the data-port profiles' bursts
are the shorter ones.

Both rows put the noise at the stated SNR against each burst's own power, which
is equal transmit power, and give the floor: the lowest SNR, in 0.5 dB steps,
from which every one of 25 seeds delivered.

With the noise continuing between frames at the level it has during them — as
through an open squelch, and a data port has none to close — the floor is
12.0 dB for all three at 60 bytes of QPSK-1/2, and the three agree to within
half a decibel with 128-byte frames and at QAM16-3/4 too. What sets it is the
receiver's burst gate, whose level threshold, applied to the whole received
band, does not depend on the carrier count: at 11.0 dB it admitted no frame at
all in eleven of those twelve profile-and-frame measurements, and 3 of 25 in
the twelfth.

With the noise only around the frame — a closed squelch, which the far
station's carrier opens, measured with the noise on the burst alone and again
from half a second before it, the default `-txdelay` — the gate has learned
silence and hands every frame on, so the demodulator is the limit, and a
profile with fewer carriers never needs more. `dataport` ties `anyradio` at
QPSK-1/2 and needs 1.5 to 2.0 dB more at QAM16-3/4; `dataport-wide` needs 1.0
to 2.5 dB more than `anyradio` at QPSK-1/2 and 2.5 to 3.5 dB more at
QAM16-3/4. That is the order in which the same transmit power, spread over
more carriers, leaves each one weaker; see `dataport-wide` below.
`phy/ofdm/sensitivity_test.go` has both tables and the sweeps that measure
them.

These are the channel simulator's figures: white noise over the whole sample
band, at the simulator's own SNR. They are not `SN` readings taken on a radio,
and no profile's floor has been measured on the air. Nor is either case FM:
the simulator models neither the radio's squelch nor the quieting a carrier
brings to the hiss. The floor is also only where frames stop arriving at all,
not which rung a link reaches above it; for that, see `dataport-wide` below.

**None of that makes `anyradio` the wrong default.** On the hardware it exists
for, `dataport` is not faster, it is unusable — 0 frames of 4. But if you have a
data port, name it: you are leaving speed on the table.

`dataport-wide` occupies 4.6 kHz of audio, from 375 Hz to 4.97 kHz, and needs
the data port. At the same mode a symbol carries exactly twice the payload —
84 data carriers against 42 — and up to QAM64-1/2 the nominal payload rate
over a frame's airtime, the figure `BITRATE` reports, is about twice
`dataport`'s. Above that the 40-block cap on the default frame size, which
`-blocks` overrides, holds a wide frame under a second, so the fixed preamble
is a larger share of it: at the top of the ladder, QAM256-3/4, the nominal
rate at the default frame size is 17.2 kbps against 9.5.

**But that is not free, and on a marginal link it is not a gain at all.**
Spreading the same transmit power across twice the bandwidth leaves every
carrier 3 dB weaker, which costs about two rungs of the mode ladder. Measured
on the bench pair, same cable and same levels: narrow ran QAM16-1/2 cleanly at
205 B/s, and wide had to drop to QPSK-1/2 to run cleanly — at 200 B/s. Two
rungs down for twice the cells is a wash.

So wide pays only where the link has signal to spare: where narrow is already
at the top of its ladder and cannot climb further, the extra bandwidth is the
only place left to go. On a link that is working near its limit, wide will
make it slower. Try both and measure; do not assume. Check your band plan
first, too: see below.

**Both stations must be set the same.** The profile is not negotiated and
cannot be: a receiver looks for a synchronisation symbol built from its own
carriers, so it never finds a transmission of the other profile at all. A
mismatch is not a slow link, it is a dead one. A station that hears carrier it
cannot read tries receivers for the other profiles on it, and when one of them
reads it, logs a warning naming the profile the far station is on — but that
is diagnosis after the fact, not negotiation. Set the profile out of band, the
same way you agree a frequency.

Wide has been measured in the simulator and over the bench pair's cable,
standing in for a data port, and not yet over the air.

## Three things that catch people out

**Having the port is not the same as having the bandwidth.** Some radios' data
ports have a worse or less even response than their own microphone path, and
perform worse than the specification suggests. It varies by model and can only
be settled by measuring.

**Your band plan may decide before your radio does.** A wide signal occupies
about 20 kHz. IARU Region 1 — Europe — builds 2 m on 12.5 kHz channels, so wide
does not fit there at all; 70 cm has room. In the United States the constraint
is regulatory rather than planned: data emissions on 2 m are capped at 20 kHz,
which a wide signal only just meets. This is why **sterna never defaults to
`dataport-wide`**: the default is a narrow-bandwidth profile everywhere,
because that is the only choice that is both legal and plannable worldwide.

What sets the emitted width is not the profile's *span* but its **highest
audio frequency**, because an FM signal occupies roughly
`2 x (deviation + highest audio frequency)`. By that measure:

| profile | top carrier | at ±2.5 kHz (12.5 kHz channels) | at ±5 kHz (25 kHz channels) |
|---|---|---|---|
| `anyradio` (default) | 2672 Hz | ~10.3 kHz | ~15.3 kHz |
| `dataport` | 2672 Hz | ~10.3 kHz | ~15.3 kHz |
| `dataport-wide` | 4969 Hz | ~14.9 kHz | ~19.9 kHz |

`anyradio` spans 1031–2672 Hz, 1.64 kHz against `dataport`'s 2.30, because it
starts higher up — but it ends where `dataport` does, so the two emit the same
width. Both fit a 12.5 kHz channel with about 2.2 kHz of margin. (A top
carrier at 3000 Hz was tried for `anyradio` and measured; narrow FM's own
audio filtering cost it half the link, and it was taken back.)

**Deviation is a property of your radio and of how hard you drive it**, not of
sterna. Feed a mic input too much audio and the deviation rises with it, and
the emitted signal widens past these figures — which is a licence matter and
not only a quality one. The figures above assume the radio is set for the
channel spacing it is being used on.

**Licensed non-amateur services follow their own authorisation.** If you operate
outside the amateur allocations, channel width is a term of your licence rather
than a band plan, and the answer may differ from either case above.

## Working out what you have

Short of measuring, the questions in order:

1. Does the radio have a **six-pin mini-DIN data port**? No port, no wide.
2. Does its manual mention **9600 baud packet**? That is the same pin, and the
   manual saying so is a good sign the response is genuinely flat.
3. Is your cable wired to that port rather than the microphone socket? A
   Digirig or AIOC can be wired either way depending on the adapter cable.

Part of this can already be measured. The `PATH` query reports what your
receive path did to each carrier, names a fault such as group delay or
roll-off, and suggests the widest profile whose carriers all measured usable —
never wider than the one in use, since nothing was transmitted on the rest. A
`PROBE` asks a far station to make the same measurement of your transmit path.
Both are described in [TNC.md](TNC.md). What is planned and not built is the
rest: telling a data port from a microphone path by a swept tone, along with
the right drive level and the distortion floor.

## Interfaces

| Interface | PTT setting | Notes |
|---|---|---|
| AIOC | `-ptt serial:/dev/ttyACM0:dtr-rts` or `-ptt cm108:auto` | Keys on DTR **with RTS held low**; plain RTS will not key it. Both paths work on stock firmware, no configuration tool needed. |
| Digirig Mobile | `-ptt serial:/dev/ttyUSB0:rts` | RTS only. Its DTR pin and its HID GPIO pin are physically unconnected, so nothing else will work. Transmit audio must be on the **left** channel. |
| CM108-style USB sound fob | `-ptt cm108:auto` | The common cheap interface. |
| Anything hamlib supports | `-ptt rig` or `-ptt rig:host:port` | Goes through `rigctld`, so the modem and your client can share one radio instead of fighting over the serial port. |
| VOX, or receive only | `-ptt none` | |

### A rig whose two ends are different interfaces

Nothing requires both stations to run the same hardware, and once they do not,
**every difference between the two is silent**. A Digirig keys on RTS only, so
an AIOC's `dtr-rts` keys nothing at all and the link reads as dead rather than
as miswired. The audio cards enumerate under different names, so the wrong
`-in` fails to open a device that is plainly present.

| | audio device | PTT |
|---|---|---|
| AIOC | `plughw:CARD=AllInOneCable,DEV=0` | `serial:/dev/ttyACM0:dtr-rts` |
| Digirig Mobile | `plughw:CARD=Device,DEV=0` | `serial:/dev/ttyUSB0:rts` |

**The Digirig's card name is generic, and that is a trap.** A unit measured on
2026-09-05 enumerates as `0d8c:013c` — a stock C-Media CM108 descriptor shared
by many cheap USB fobs — so it takes the name `Device`. Digirig's own packaged
udev rule matches `0d8c:0012`, a different revision of the codec, and does not
fire. The name works but is not stable: plug in a second USB audio device and
the names can swap, and `-in plughw:CARD=Device,DEV=0` then addresses the
wrong one. Run `sterna devices` to confirm which card is which, and see
[`contrib/udev/`](../contrib/udev/) for an optional rule that pins the name to
`digirig`, making the device `plughw:CARD=digirig,DEV=0`.

Its serial side is a CP2102N (`10c4:ea60`), hence `ttyUSB` rather than
`ttyACM`.

**CM108 PTT does not work on it, and the HID node's presence says nothing.**
The `013c` descriptor means a `/dev/hidraw` node appears and opens cleanly, so
`-ptt cm108:auto` looks plausible and fails silently. Measured on that unit:
`cm108:auto` transmitted 3 frames and the far station decoded 0 of 3, while
`serial:/dev/ttyUSB0:rts` decoded 3 of 3. The GPIO pin is simply not wired to
the PTT circuit. Use RTS.

**Turn Auto Gain Control off.** A CM108 fob ships with AGC enabled, and on the
measured unit it pinned the capture at −0.6 dBFS with the mixer already at
minimum — hard clipping, 241 samples at full scale, which destroys the
preamble and decodes nothing. AGC is wrong for a modem in principle too: it
moves the gain underneath the demodulator mid-burst.

```bash
amixer -c Device sset "Auto Gain Control" off
amixer -c Device sset Mic 50%
sudo alsactl store
```

On Windows the same control is the AGC checkbox on the **Custom** tab of the
recording device's properties in the classic sound control panel, which is
where the Digirig setup guides send you; it is a different thing from the
"audio enhancements" switch.

That leaves the analog level to the radio's own volume, which is where it
belongs. The Digirig measured about 15 dB more sensitive than the AIOC it
replaced, so a setting that gave −15 dBFS through an AIOC hits the rail here.
Aim for a received peak near −20 to −26 dBFS.

The harnesses in [`contrib/`](../contrib/) carry no station defaults. Each
station's settings — host, callsign, audio device, PTT — come from
`~/.config/sterna/bench.env` (or the file `STERNA_BENCH_ENV` names) when it
exists, or from the environment, so a pair whose two ends are different
interfaces sets each end there. [`contrib/bench.env.example`](../contrib/bench.env.example)
documents the variables, and a harness missing one it needs stops and says
which.

On Linux, HID PTT needs the udev rule in [`contrib/udev/`](../contrib/udev/),
which gives the HID device to the `audio` group, and serial PTT needs the
`dialout` group (`uucp` on Arch): `sudo usermod -aG audio,dialout $USER`, then
log in again. Check your wiring into a dummy load before going on the air:

```bash
sterna ptt-test -ptt serial:/dev/ttyACM0:dtr-rts
```

### What the interfaces look like to the computer

Gathered from the AIOC's firmware, Digirig's schematics and documentation, and
the chips' datasheets; useful when `sterna devices` or `lsusb` shows something
unexpected.

- **AIOC**: one USB device, `1209:7388`, carrying the audio, a HID interface
  that emulates a CM108, and a CDC serial port — hence both `cm108:auto` and
  `serial:/dev/ttyACM0:dtr-rts`. Its serial number is unique to the unit.
  `1209` is not the AIOC's own vendor id but the pid.codes pool, so
  `cm108:auto` asks for the product id `7388` as well; for C-Media (`0d8c`)
  and SSS/JMTek (`0c76`) devices it goes by the vendor id alone.
- **Digirig Mobile**: separate USB devices behind an internal hub — the
  C-Media codec (`0d8c:013c` on the unit measured here, `0d8c:0012` on
  others) and the CP2102N serial bridge (`10c4:ea60`). The bridge's serial
  number is unique; the codec has none, so two Digirigs' sound cards cannot
  be told apart by their USB descriptors.
- **Digirig Lite**: the codec only, with no serial port at all, by Digirig's
  own setup manual. It has not been tried with sterna.

**ModemManager keys radios.** It probes a newly attached serial device by
writing to it, which keys the transmitter and, on the AIOC, drops PTT in the
middle of a transmission. The udev rule in [`contrib/udev/`](../contrib/udev/)
tells it to leave the AIOC and the Digirig's serial bridge alone.

**On macOS** the serial device is `/dev/cu.usbmodem…` for an AIOC, a name
built from its serial number and so the same on every port, and
`/dev/cu.usbserial-…` for a Digirig on Apple's own driver. An Apple silicon
laptop asks before a newly attached USB accessory may connect (Apple support
article 102282); until it is allowed, the interface is not there at all.

**On Windows** a device name in the list `sterna devices` prints is cut to 31
characters, so match on a short part of it, or use the index.

## The hardware matrix

What has been measured with which hardware, as far as this repository's own
documents record it. It was started on 2026-12-27 from those documents alone,
so it is short. **An empty cell means not measured, or measured and not
written down; it does not mean "works" or "does not work".** Every filled cell
ends with the key of the document it was taken from; the keys are listed
under the tables. Rows are in alphabetical order.

Reports are how this grows: see [CONTRIBUTING.md](../CONTRIBUTING.md) for what
a useful one contains.

### Matrix: interfaces

| Interface | USB identity | PTT setting | Audio channels | Receive level | Sample clock |
|---|---|---|---|---|---|
| AIOC | `1209:7388`, one device carrying audio, a CM108-emulating HID interface and a CDC serial port (H3) | `serial:/dev/ttyACM0:dtr-rts` or `cm108:auto`; plain RTS does not key it (H1) | | At the AIOC test station, `sterna levels` live on 2026-11-14: 94 of 178 readings "good", at −22 to −24 dBFS (R3) | |
| CM108-style USB sound fob | | `cm108:auto` (H1) | | Ships with Auto Gain Control enabled; turn it off (H2) | |
| Digirig Lite | The codec only, no serial port, by Digirig's own setup manual; not tried with sterna (H3) | | | | |
| Digirig Mobile | Codec `0d8c:013c` on the unit measured, `0d8c:0012` on others; serial bridge CP2102N `10c4:ea60` (H3) | `serial:/dev/ttyUSB0:rts`. `cm108:auto` does not key it: 0 of 3 frames decoded at the far station, against 3 of 3 with RTS (H2) | Transmit audio must be on the left channel (H1) | About 15 dB more sensitive than the AIOC it replaced. With Auto Gain Control on, the capture was pinned at −0.6 dBFS with the mixer at minimum, 241 samples at full scale, and nothing decoded (H2). At the Digirig Mobile test station, `sterna levels` live on 2026-11-14: 94 of 175 readings "good — -28 dBFS" (R3) | |

One sample-clock figure belongs to no row, because the document that has it
says "one fob" and not which kind: it read about 200 ppm on one host and
about 1000 on another (S1).

### Matrix: radios

No document here names the make or model of a radio that was measured, apart
from one mention of a Baofeng, so the rows say what each document says and no
more.

| Radio | Audio path | Interface | `-txdelay` | Levels | Other |
|---|---|---|---|---|---|
| Baofeng, model not recorded | | | The 500 ms default clears it (F1) | | |
| Handheld, make and model not recorded | | | | The peak and the in-band level differed by 33 dB of sub-audible rumble (F2) | |
| Handhelds, a pair, makes and models not recorded | Microphone path (H4) | | | | Over the air, `dataport` decoded 0 frames of 4 where `anyradio` decoded 4 of 4 (H4, S2) |
| Radio at the Digirig Mobile test station, make and model not recorded | | Digirig Mobile (R1) | | | Mutes its receiver for under a second after a far carrier drops, and thumps as the carrier drops (R4) |

### Matrix: pairs on the air

Times are the test harness's, from the start of the call, for a file whose
SHA-256 matched at the far end (R1, R2).

| Pair | Setup | `-txdelay` | 2000 bytes through ARQ, default ceiling (QAM16-3/4), 2026-11-14 | 8000 bytes, default ceiling, 2026-11-14 |
|---|---|---|---|---|
| AIOC station and Digirig Mobile station, radios not recorded | Both on Linux, both interfaces behind USB isolators, OFDM on the `anyradio` profile (R1) | 500 ms on 2026-11-05 (R1) | AIOC → Digirig 19 and 20 s; Digirig → AIOC 20 and 21 s (R2) | AIOC → Digirig 46 and 47 s; Digirig → AIOC 52 and 55 s (R2) |

### Where each figure comes from

- F1: [FIELD-TEST.md](FIELD-TEST.md), "Before anything goes on the air", step 9.
- F2: [FIELD-TEST.md](FIELD-TEST.md), "Before anything goes on the air", step 7.
- H1: this page, [Interfaces](#interfaces).
- H2: this page, [A rig whose two ends are different interfaces](#a-rig-whose-two-ends-are-different-interfaces), a unit measured on 2026-09-05.
- H3: this page, [What the interfaces look like to the computer](#what-the-interfaces-look-like-to-the-computer).
- H4: this page, [Choosing one](#choosing-one).
- R1: [RELEASE-NOTES.md](RELEASE-NOTES.md), "How it was checked", "On the air" (2026-11-05).
- R2: [RELEASE-NOTES.md](RELEASE-NOTES.md), "How it was checked", "On the air again, 2026-11-14".
- R3: [RELEASE-NOTES.md](RELEASE-NOTES.md), "What changed", "The level meter and the probe report".
- R4: [RELEASE-NOTES.md](RELEASE-NOTES.md), "Known issues and limitations".
- S1: [SPEC.md](SPEC.md) §20.1, "Why real-valued audio-rate OFDM".
- S2: [SPEC.md](SPEC.md) §20.4, "Why `anyradio` starts at 1031 Hz".

## Two sound cards on one bench

Testing with two USB sound cards and a cable between them works, with one
caveat worth knowing: their sample clocks are independent and have been
measured up to about 1800 parts per million apart. That is set as much by a
host's USB stack as by the cards' own converters: one fob read about 200 ppm
on one host and about 1000 on another
([SPEC.md §20.1](SPEC.md#201-overview)). The OFDM waveform tracks that drift
with its pilots. The `fsk1200` bring-up waveform does not: it holds its symbol
timing for a whole frame, which is why its frames are kept short.
