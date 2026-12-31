# sterna

An open, permissively licensed soundcard modem for amateur radio data over FM.

> **Status: alpha, and honest about it.** The default waveform is OFDM
> ([docs/SPEC.md](docs/SPEC.md) chapter 20) on the `anyradio` profile, with an
> adaptive mode ladder from BPSK-1/2 to QAM256-3/4 that is capped at QAM16-3/4
> unless you raise it. `fsk1200` stays in the tree as a slow bring-up and
> diagnostic waveform. The wire format is frozen from the first tagged release
> on; the rest of the protocol is not, and the Go API is not stable. It has
> carried Winlink messages between two stations over the air, Pat to Pat, and
> nothing here has been on the air at scale yet.

## Why

Fast data over ordinary FM radios is a solved problem in amateur radio, but
only by one closed program. It is unpublished, Windows-only, pay-to-unlock, and
a great deal of emergency and everyday traffic now depends on it. The open
alternatives on FM run an order of magnitude slower.

This project aims at a modem that is at least as capable, free for everyone, and
whose protocol is fully published — so that it can be implemented again by
anyone, and so that no single program is a single point of failure for the
traffic that depends on it.

It talks to the clients people already use. The host interface is the same
TNC-over-TCP dialect existing soundcard modems speak. Pat has driven it
unmodified, end to end over the air; Winlink Express, BPQ32 and VarAC speak
the same dialect and have not been tried against it yet — reports are
welcome. That is a compatibility interface, not a disguise: this modem never
claims to be another mode.

Started with `-kiss`, it also serves a KISS port (8302), off by default, for
APRS-style programs. It carries their frames between sterna stations only:
**on the air they are sterna datagrams, not AX.25**, so no ordinary packet
station, digipeater or APRS gateway hears them, and sterna hears none of
theirs. A station sends one frame of up to 128 octets every 30 seconds, and
KISS parameter frames change nothing. No such program has been run against it
yet; [docs/TNC.md](docs/TNC.md#the-kiss-port-sterna-extension) says what one
will experience.

**On the air, sterna talks only to other sterna stations.** It cannot connect
to a VARA FM station, or to a Winlink gateway running VARA FM. Both ends must
run sterna, on the same profile.

## Quick start

From a download to a first contact. Each step has more detail further down.

1. **Get a binary.** A release carries one archive per platform: `linux-amd64`
   for a PC, `linux-arm64` for a Raspberry Pi 3, 4 or 5 on a 64-bit image,
   `linux-armv7` for a 32-bit Pi image, `windows-amd64`, and `darwin-arm64`
   (Apple silicon) or `darwin-amd64` (Intel). Unpack it and check what you
   have:

   ```bash
   ./sterna version
   ```

   Release binaries stamp their version, so this is also how to confirm that a
   build which arrived on a USB stick is the one you meant. It names the
   architecture too, because a 64-bit Pi runs the 32-bit build without
   complaint, only a third slower. To build from source instead you need Go
   1.23 or later: `go build ./cmd/sterna`. (On macOS the native CoreAudio
   backend needs cgo, and so a C compiler; a build without cgo falls back to
   `sox`.) A plain `go build` names the commit it was built from in its
   version, as Go guesses it, and inside a worktree nested in another checkout
   that guess is the outer checkout's commit; build anything you will deploy
   or compare with `make`, which stamps the version from the checkout itself.

2. **Find the interface.** `sterna devices` lists the names `-in` and `-out`
   accept.

3. **Set the receive level** with `sterna levels`; see
   [Setting the receive audio level](#setting-the-receive-audio-level).

4. **Check PTT into a dummy load**, with your interface's setting from the
   table under [Hardware](#hardware):

   ```bash
   ./sterna ptt-test -ptt serial:/dev/ttyACM0:dtr-rts
   ```

   On Linux, join the `audio` and `dialout` groups first, and set the radio's
   time-out timer to about two minutes;
   [Before going on the air](#before-going-on-the-air) says why.

5. **Run the modem**, with your own callsign in place of `N0CALL`. An AIOC on
   Linux:

   ```bash
   ./sterna run -mycall N0CALL -in plughw:CARD=AllInOneCable,DEV=0 -out plughw:CARD=AllInOneCable,DEV=0 -ptt serial:/dev/ttyACM0:dtr-rts
   ```

   A Digirig Mobile on Linux, whose transmit audio must reach the left
   channel — sterna's Linux backend sends it on both:

   ```bash
   ./sterna run -mycall N0CALL -in plughw:CARD=Device,DEV=0 -out plughw:CARD=Device,DEV=0 -ptt serial:/dev/ttyUSB0:rts
   ```

   On Windows the serial device is the COM port Device Manager shows, and
   `-in`/`-out` take any part of a name `sterna devices` lists. A Digirig,
   whose sound card lists as `USB PnP Sound Device`:

   ```
   sterna.exe run -mycall N0CALL -in pnp -out pnp -ptt serial:COM3:rts
   ```

   An AIOC needs `dtr-rts` here too: `-ptt serial:COM4:dtr-rts` with its own
   COM number, and the `-in`/`-out` name `sterna devices` shows for it.

   On macOS leave off `-in` and `-out` when exactly one radio interface is
   attached, and take the serial device from `ls /dev/cu.*`: `cu.usbmodem…`
   with `:dtr-rts` for an AIOC, `cu.usbserial-…` with `:rts` for a Digirig.
   An AIOC, as the only interface attached:

   ```bash
   AIOC_TTY=$(ls /dev/cu.usbmodem*)
   ./sterna run -mycall N0CALL -ptt serial:$AIOC_TTY:dtr-rts
   ```

   `cm108:auto` is Linux-only.

6. **Point Pat at it.** Pat's `varafm` transport speaks this dialect; the
   name is Pat's, not a claim sterna makes. In Pat's config, give it the
   modem's command port — 8300 unless you changed `-port`:

   ```json
   "varafm": { "addr": "localhost:8300" }
   ```

   `pat connect varafm:///N0AAA` then calls the station N0AAA, and with
   `"varafm"` in Pat's `"listen"` list a running Pat (`pat http`, say)
   answers calls. Pat needs no rig or PTT setting for this: sterna keys the
   radio itself.

The far end has to be a sterna station on the same profile. To prove the link
before setting up Pat, see [Actually sending something](#actually-sending-something).

## Try it without a radio

```bash
go build ./cmd/sterna
./sterna selftest
```

That modulates a frame and demodulates it again, on the `fsk1200` bring-up
waveform and on the OFDM waveform `sterna run` uses by default, and reports
each result; `sterna eval` (under [Contributing](#contributing)) puts the OFDM
waveform through a simulated channel. No sound card, no radio, no
dependencies — the whole project builds with plain `go build` on a fresh
Raspberry Pi.

## Try it with two sound cards and a cable

Connect the output of one USB sound card to the input of another, then:

```bash
./sterna rx -audio alsa -in plughw:CARD=Device,DEV=0
```

```bash
./sterna tx -mycall N0CALL -audio alsa -out plughw:CARD=Device_1,DEV=0 -text "hello"
```

`tx` and `rx` are bring-up diagnostics for checking cabling and levels one
direction at a time. `tx` identifies the station: an identification frame
carrying the `-mycall` callsign goes out in the same transmission as its first
test frame and its last, and every nine minutes on a long run. On a radio it
is a transmission like any other, so start into a dummy load. Normal
operation is `sterna run`, which listens continuously and transmits when there
is something to send.

On macOS and Linux `-in` and `-out` can be left off when exactly one
recognisable radio interface (an AIOC, a Digirig, a USB PnP sound fob) is
attached: sterna picks it over the system default, which is whatever the
machine is set to and almost never the radio. It logs which device it chose
and why, and refuses to guess when two are plugged in. On Linux it also
refuses, saying why, when that interface is busy or cannot carry the
waveform; naming one direction makes the other use the same card, and with
nothing recognisable attached it falls back to the first card that fits and
warns. On macOS `-audio` can be left off too, since the backend is
CoreAudio. Windows uses the system default devices. `sterna devices` lists the
names.

## Actually sending something

`sterna run` is a modem: it serves the host interface and waits for a client.
Winlink Express, Pat, BPQ32 and VarAC are the clients it exists for. To move
something without setting one of those up — or to prove the link works before
you do — `sterna connect` is a small client for that same interface.

Start the modem at both ends, then on the receiving station, before the
sending station calls:

```bash
./sterna connect -mycall N0CALL -recv incoming.bin
```

The order matters: a station with nothing on its data port answers a call and
then ends the session at the first data it cannot hand to a client. The
receiving client stays up after a session ends, ready for the next caller, and
writes each later session beside the first, to `incoming.bin.2`,
`incoming.bin.3` and on, so a later call never overwrites what was received.

and on the sending station:

```bash
./sterna connect -mycall N0AAA -target N0CALL -send report.txt
```

It reports progress from the far end's acknowledgements rather than from its
own writes, because the socket accepts a file long before the radio has carried
it. Leave off `-send` and `-recv` and it is a line-oriented chat instead: type,
press enter, and what the other station types appears.

It talks to the modem over TCP on 8300/8301 like any other client, so it also
serves as a worked example of the dialect — and as a check that the dialect
works, since anything `sterna connect` can do, Pat can do.

On Windows nothing needs installing: the default backend talks to the sound
card directly (winmm). `sterna devices` lists what is available, and `-in` and
`-out` accept an index or any part of a name:

```
sterna.exe devices
sterna.exe rx -in pnp
sterna.exe tx -mycall N0CALL -in pnp -out pnp -text "hello"
```

(`pnp` matches the "USB PnP Sound Device" that Digirig-style interfaces
present.) A typo in a device name fails at startup with the same list in the
error. Leaving `-in`/`-out` unset uses the Windows default devices — fine on a
bare test machine, wrong with a radio interface attached: point the modem at
the interface explicitly, and leave the Windows defaults on the built-in
speakers so notification sounds never go out over the air.

Three Windows caveats, all in the classic sound control panel: disable "audio
enhancements" on the modem's devices (those DSP stages are tuned for speech
and will quietly mangle data tones), untick AGC on the recording device's
**Custom** tab where the interface has one ([docs/HARDWARE.md](docs/HARDWARE.md)),
and set levels around 20–50% rather than maximum.

## Chatting

`sterna-chat` is a keyboard-to-keyboard chat: call a station or be called,
type lines to each other, and say a short line to every station in range. It
is a separate program that talks to a running `sterna run` over the host
interface, as any other client does, and uses nothing but what
[docs/TNC.md](docs/TNC.md) documents. It is built from source for now:

```bash
go build ./cmd/sterna-chat
```

Start the modem, then the chat beside it:

```bash
./sterna-chat
```

It has no callsign setting: the station's callsign is the modem's `-mycall`,
and the modem identifies every transmission by itself. A line starting with
`/` is a command, and anything else goes to the station you are connected to:

| Command | What it does |
|---|---|
| `/all TEXT` | Says TEXT to every station in range. Nobody acknowledges it. |
| `/bye` | Hangs up, or gives up a call. |
| `/call CALLSIGN` | Calls a station. |
| `/cq` | Makes a general call. |
| `/heard` | Lists the stations the modem has heard. |
| `/quit` | Hangs up if needed, then leaves. |

A line you typed is marked `delivered` when the far station's modem has
acknowledged all of it, which is not the same as somebody having read it. It
writes nothing to disk; `./sterna-chat | tee chat.txt` keeps a copy if you
want one. It has been run between two stations on the simulated cable and
not yet over radios. [docs/CHAT.md](docs/CHAT.md) has the rest: what the
screen shows, how long things take, the text format on the air, and its
known limits.

## What a default station runs

`sterna run` needs a callsign and a PTT setting. Everything else defaults to
what works on the commonest hardware there is — somebody's handheld with a USB
interface on its speaker and microphone jacks.

| Flag | Default | Why |
|---|---|---|
| `-waveform` | `ofdm` | The real waveform. `fsk1200` is a bring-up tool at roughly a tenth the throughput, and defaulting to it meant everyone who did not read the flags got the slow one. |
| `-profile` | `anyradio` | 1.0–2.7 kHz, the carriers a microphone path can actually carry. `dataport` is 21–37% faster than `anyradio` (the more, the longer the frame) and only on a data port; `dataport-wide` is roughly twice as fast as `dataport` at the same mode and needs a 25 kHz channel. A known limit of both data-port profiles: with the squelch open — and a data port has none to close — a far station arriving no louder than the hiss reads as a clear channel, and this station can key over it ([FIELD-TEST](docs/FIELD-TEST.md) step 11). |
| `-mode` | `QAM16-3/4` | A ceiling, not a promise — `-adapt` walks down from it and back up. Above `QAM16-3/4`, with `-adapt` on, each session's data opens at `QAM16-3/4` (or the most robust rung `-max-transmit` allows) and climbs toward the ceiling while its groups arrive clean. Chosen by measurement on the simulated channel, and re-measured four times on 2026-11-05 on the `dataport` profile: one 2048-byte transfer per ceiling at each of −3, 1, 3, 9 and 15 dB gave mean goodputs of 835–882 bit/s at the old `QPSK-1/2` ceiling against 1224–1375 bit/s here, the highest mean of the four ceilings tried in every run. |
| `-adapt` | on | Walks the mode ladder on retry statistics. |
| `-listen` | on | A modem that cannot be called is not doing anything. A client says `LISTEN OFF` if it wants otherwise. Not listening is not silence: each call is then answered with a short transmitted refusal, which identifies the station, so the caller stops retrying, up to ten seconds of transmitter time at once and one second in twenty after that; only `-monitor` keeps the transmitter silent. |
| `-txdelay` | `500ms` | Cheap handhelds are slow to key, and the far radio needs time to come back to receive after its own transmission. Too little takes the front off every burst and *nothing* decodes — not even the header. A session lengthens it on its own for a station that keeps missing our replies. Shorten it only on the strength of a real transfer, never a count of one-way frames ([FIELD-TEST](docs/FIELD-TEST.md) measurement 5). Accepted from 0 to 2 s. |

**Both ends must run the same profile.** It is not negotiated and cannot be: a
receiver matched-filters a sync symbol built from its own carriers, so it
cannot reach a foreign profile's header at all. A mismatch is a dead link
rather than a slow one — though a station that hears one will now say so, and
name the profile it heard.

**Identification is not a setting.** The station identifies in clear text,
with the `-mycall` callsign, or with one a client has set with `MYCALL`, which
lasts as long as the command port has a client, through the teardown of a
session the last client left up, and through a shutdown
([TNC.md](docs/TNC.md#accepted-but-not-acted-on) has the details). It
identifies before every call, when it answers one, refusals included, before
every general call and every datagram, at the start and at the end of every session, and during a
session whenever nine minutes have passed since it last did, never more than
ten minutes apart while the channel lets it transmit. A session that ends
without a teardown — the link lost, the far station gone, an abort — is
identified once if anything has gone out since the last identification, and a
station stopped mid-session sends its identification with a DISC; both are
best effort, and a busy channel or the five seconds each is given can stop
them. Nothing turns it off: a client's `CWID` and `CALLINT` are accepted and
ignored.

## Hardware

PTT is configured with one flag. The right value depends on the interface:

| Interface | PTT setting |
|---|---|
| AIOC | `-ptt serial:/dev/ttyACM0:dtr-rts` or `-ptt cm108:auto` |
| Digirig Mobile | `-ptt serial:/dev/ttyUSB0:rts` |
| CM108-style USB sound fob | `-ptt cm108:auto` |
| Anything hamlib supports | `-ptt rig` (or `-ptt rig:host:port`) |
| VOX, or receive only | `-ptt none` |

The AIOC needs `dtr-rts` rather than plain RTS: its stock firmware keys on DTR
asserted *with RTS held low*. Digirig Mobile is RTS-only — its DTR pin and its
HID GPIO pin are physically unconnected, so nothing else will work there.

On Windows the serial device is the COM port name — `-ptt serial:COM3:rts` —
with the number from Device Manager. On macOS it is a `/dev/cu.*` device:
`cu.usbmodem…` for an AIOC, `cu.usbserial-…` for a Digirig. The `cm108`
backend is Linux-only; elsewhere use the serial path (both the AIOC and
Digirig present one).

### Sharing a radio with another modem

If another program owns this radio's PTT line — running alongside an existing
VARA FM installation, say — start sterna receive-only:

```bash
./sterna run -mycall N0CALL -monitor
```

`-monitor` is an interlock, not a setting: transmission is refused at the single
point every frame passes through, and the PTT device is never opened at all.
Commands that would require transmitting are refused to the client too, so it is
told plainly rather than watching a session fail. This is the safe way to
evaluate sterna on a station that is carrying live traffic.

Note that only one program can hold a serial PTT port, and two modems on one
channel have no way to agree on who answers — so sharing one radio works for
listening, not for transmitting.

### Performance on your hardware

```bash
./sterna bench
```

measures how much faster than real time this machine demodulates, per payload
size, and caches the result as the station's receive capability. A receiver that
cannot keep up must not advertise a mode it will drop frames on — that looks like
a bad channel to the far end rather than a slow computer. `run` reads the cached
figure and warns if the machine is marginal.

### Rig control

If you run hamlib's `rigctld`, sterna can read the radio's frequency and mode,
switch its mode with `rig -set-mode`, and key it. It never changes the
frequency:

```bash
./sterna rig
```

That prints the frequency, mode, passband and signal level, and tells you if the
radio is not ready — a rig left in SSB will not decode an FM waveform at all,
and from the modem's own output that looks exactly like a dead band. `run` does
the same check at startup and warns; `-rig-strict` makes it refuse to start
instead.

```bash
./sterna run -mycall N0CALL -rig 127.0.0.1:4532 -ptt rig
```

sterna talks to `rigctld` over the network rather than linking hamlib, for a
practical reason: a radio's CAT port can only be held by one process, and Pat
and Winlink Express do their own rig control. Going through `rigctld` lets the
modem and the client share one radio instead of fighting over the port.

### Before going on the air

On Linux, HID PTT needs a udev rule, [contrib/udev/99-sterna.rules](contrib/udev/99-sterna.rules),
which gives the HID device to the `audio` group; serial PTT needs the
`dialout` group (`uucp` on Arch). Join both and log in again:

```bash
sudo usermod -aG audio,dialout $USER     # audio,uucp on Arch
```

Check your wiring into a dummy load:

```bash
./sterna ptt-test -ptt serial:/dev/ttyACM0:dtr-rts
```

**Set the radio's time-out timer** too: two minutes is plenty, and longer than
sterna's longest transmission (`-max-transmit`, 60 s by default). sterna has a
guard of its own that releases PTT a few seconds past that limit if the modem
stops making progress, but the guard lives inside the process. If sterna
crashes or is killed outright (`kill -9`, the out-of-memory killer) while it is
transmitting, nothing of it is left to unkey the radio, and depending on the
interface the transmitter can stay keyed. The radio's own timer is the
backstop for that, and the only one.

If sterna cannot release the transmitter (the interface dropped off USB while
keyed and did not come back, or rigctld stopped answering), it does not key
again: `run` and `tx` say so in the log, shut down and exit with status 3,
where other failures exit with 1. Go and look at the radio. A service
manager set to restart the station will do so without anyone having looked;
systemd's `RestartPreventExitStatus=3` keeps it stopped instead.

### Setting the receive audio level

Get this wrong and nothing else matters: no amount of transmit power recovers
signal-to-noise that the receive gain has already thrown away. `sterna levels`
is a meter that updates four times a second, so you can turn a knob and watch
it.

```bash
./sterna levels -in plughw:CARD=AllInOneCable,DEV=0
```

Give it the same `-in` that `run` will use. Left off, `-in` means the
interface that looks like a radio on macOS and Linux, as for `run`; on Windows
it is the system default, which with a radio attached is usually not the
radio.

Set it by **peak**, with the squelch open, and aim for a *received signal* at
about **−15 dBFS**. Until the meter has heard one it is showing hiss, and it
centres its scale on −25 dBFS for hiss rather than on −15, so centring the
marker is the instruction either way. Hiss is only a starting point, though:
where a signal lands against it depends on how hard the far station drives
its transmitter: on the two stations here, in recordings of 2026-09-28,
signals read below their hiss. Once the hiss is centred, have the far
station key up and centre its signal. While its carrier holds the receiver
quiet and nothing has been sent on it, the meter says `hiss down N dB —
carrier?`; a frame of the default profile then reads as the signal, under the
hiss or over it, where it peaks over −45 dBFS in the band and stands clear of
what the carrier leaves of the hiss. On a weak path, or one with hum on the
audio, or from a far station driven so lightly that its frames peak under
−45 dBFS, it may not, and the meter goes on naming the carrier
(`docs/RELEASE-NOTES.md`, Known issues and limitations). Do not work at it,
though: the usable range is enormous. Replaying a real on-air QAM16-3/4
recording at gains from +12 to −50 dB decoded every frame at every level from
**−1 down to −63 dBFS peak**: 62 dB with no degradation at all. It first lost
a frame at 0 dBFS, where the samples clip, lost three at −72, and decoded
nothing by −78. The clean range's two ends, −1 and −63 dBFS, are the guard
rails, and the replay measured them; the −15 dBFS to aim for was chosen, to
sit well inside them.

That window is wide on purpose, because **the audio gain cannot change your
signal-to-noise ratio.** Hiss and signal leave the receiver through the same
amplifier, so the volume control scales both together — only the RF link sets
SNR. Nothing in the demodulator depends on absolute level either: the Schmidl
& Cox timing metric is power-normalised, the reference pair divides out the
channel's gain, and a constant scale factor cancels in the LLR weighting. The
knob has exactly two ways to hurt you, and they are both at the ends.

On the air, links here have decoded cleanly at received peaks anywhere from
about −13 to −26 dBFS. Anywhere inside the 62 dB window, stop adjusting and go
on air.

**Check the crest column before you trust the level** — it is one of the
columns `sterna levels -detail` adds. It is the peak-to-RMS ratio, and it says
whether you are measuring the right thing at all: hiss is random, so its peak
lands **10–13 dB** above its RMS, while a pure tone sits at **3.0 dB** and a
DC offset at 0. A reading of −50 dBFS at 3 dB crest is
not a well-set noise floor, it is a tone — usually a closed squelch, which
mutes the very hiss you were trying to measure. It earns a column because the
level alone looks exactly right, so there is nothing to notice; `sterna
levels` refuses to call such a reading idle.

**Then close the squelch** to operate, on a radio that has one. Carrier sense
is far more certain on silence than on hiss: with the squelch open it has
about 3 dB to tell a signal from noise, and closed about 50
([FIELD-TEST](docs/FIELD-TEST.md) step 11).

Carrier sense cannot be switched off, and it is still yours to back up by
listening. It judges level, not content, so it has limits: a signal sterna
cannot decode (voice, another data mode, a carrier) that stays over the
threshold for about five seconds is taken for a change in the channel's
noise, and the channel then reads clear with the signal still on it; with
the squelch open, a signal about as loud as the hiss it replaces is not seen
at all; and a station started while someone is transmitting learns that
signal as its quiet. Listen before you start a station, and do not leave one
unattended on a channel shared with other modes. The measurements are in
[SECURITY.md](SECURITY.md), "Known limitations".

### Signing the macOS build

Skip this unless you run sterna from a LaunchAgent or a cron job. Launched
from a terminal you need none of it: macOS attributes microphone access to the
*responsible process*, which for a command-line tool is the terminal that
spawned it, so the grant you gave Terminal covers every binary you run from it
and survives every rebuild.

A LaunchAgent has no such parent — launchd disclaims responsibility, so the
job is its own responsible process and TCC judges the binary itself. It judges
it by the signature's **designated requirement**, and for the ad-hoc signature
Go's linker applies to every Mach-O on Apple silicon, that requirement *is* the
code hash. Every rebuild is a different binary, so every rebuild revokes the
grant. Verified: two builds differing by one string produced

```
t1  designated => cdhash H"dc999b069a632608ce958a53daed7c0c220bfe5b"
t2  designated => cdhash H"b36198680890948bc659c75a3baebe90f175b872"
```

Signing with a *stable* certificate replaces that with a requirement naming the
bundle identifier and the certificate, with no code hash in it, and the grant
then survives rebuilds. Any self-signed code-signing certificate will do — TCC
cares that the certificate is stable, not that Apple issued it. Create one in
Keychain Access (*Certificate Assistant → Create a Certificate*, type **Code
Signing**, self-signed root), name it `sterna-dev`, then:

```bash
make sign
```

That embeds `packaging/darwin/Info.plist` — which is what gives the binary the
identifier `com.mekk.sterna` and the microphone usage string, instead of it
signing as `a.out` — and then checks the result. The check matters: `codesign`
exits 0 whether or not it found your certificate, so `make sign` fails loudly
if the requirement still contains a `cdhash`. Use `make sign SIGN_ID="Developer
ID Application: ..."` for a real Apple identity.

## Licence and provenance

Copyright 2026 The Sterna authors.

Code is Apache-2.0 ([LICENSE](LICENSE)). The protocol specification, [docs/SPEC.md](docs/SPEC.md),
is CC BY 4.0. While it is a draft, this reference implementation is normative
and the specification describes it; when the specification is published for
review it becomes the normative artifact, and this program a reference
implementation of it. Anyone may implement the protocol independently, in any
language, under any licence.

**Provenance:** this codebase was written with substantial AI assistance
(Claude), directed and maintained by a human who takes responsibility for
everything in it. Since 2026-12-27, commits an agent makes are authored and
committed as `Sterna Bot`, carry no sign-off, and reach `main` only through a
pull request that the maintainer merges; the project does not claim that a
human has read every line. A person's commit carries that person's sign-off
under the DCO. The full policy, the history of commit attribution before that
date, and how to contribute without touching AI-assisted code are in
[AI_POLICY.md](AI_POLICY.md).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Design and specification review, hardware
reports, and on-air measurements are worth more right now than code. A change
arrives as a pull request from a branch; nobody pushes `main` directly.

### Measuring a change

The waveform is expected to change and there is no fixed performance target, so
the rule is a ratchet rather than a threshold: **nothing may get worse without
somebody saying so.** From a checkout:

```bash
sterna eval -check
```

runs the modem against the simulated channel — no sound card, no radio,
deterministic given a seed — sweeps signal-to-noise across the mode ladder, and
compares the result against `eval/baselines.json`, exiting non-zero on a
regression. `-accept` records a new baseline once a change has been shown to
improve things; `-note` says what was being tried, and lands in the saved
results next to the numbers. That file holds the default profile. Another
profile has its own, `eval/baselines-PROFILE.json`:

```bash
sterna eval -profile dataport -check
```

Every point is run across several seeds and the **median** is compared, because
a single sample cannot tell a change from noise. That lesson was learned the
expensive way on the air, where the same configuration measured anywhere from
18 to 67 bytes per second with nothing altered between runs.

`docs/DEAD-ENDS.md` records what has already been tried and did not work.
