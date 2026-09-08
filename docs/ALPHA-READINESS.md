# Alpha readiness — inventory and vetting

*Taken 2026-09-04. A snapshot, not a plan: what exists, what is measured, and
what stands between here and a first alpha release. Numbers are from the tree
at the time of writing and will drift; the method for retaking them is stated
so they can be.*

## The short version

The engineering is in better shape than the release plumbing is used. There
are **no external dependencies**, **no `TODO`, `FIXME`, `XXX` or `HACK`
markers anywhere in non-test code**, an Apache-2.0 licence, five CI workflows,
a pre-push hook, and cross-platform builds already produced. Test code very
nearly equals product code: **21,106 lines of tests against 22,771 of
product**.

What is missing is not code quality. It is a normative protocol document, and a
re-measurement of the on-air behaviour: every such figure recorded here was
taken over an interface that was failing, and the size of the real residual
loss is currently unknown.

## What is here

### Dependencies

`go.mod` has **no `require` block at all**. The constraint in CLAUDE.md — that
`go build` must keep working on a fresh Raspberry Pi with no libraries
installed — holds absolutely, and the ALSA, CoreAudio and winmm backends are
written against the kernel and OS interfaces directly rather than through
bindings.

### Size and test balance

| package | product | test | coverage |
|---|---|---|---|
| `phy` | 144 | 56 | **100.0 %** |
| `phy/ofdm` | 3,772 | 3,754 | 94.5 % |
| `phy/fsk` | 296 | 519 | 88.4 % |
| `wire` | 860 | 653 | 80.5 % |
| `channel` | 1,009 | 1,258 | 83.9 % |
| `internal/arq` | 3,497 | 4,165 | 84.4 % |
| `internal/radio` | 1,319 | 1,210 | 80.7 % |
| `internal/link` | 1,093 | 3,537 | **92.1 %** |
| `internal/tnc` | 1,194 | 1,787 | 81.2 % |
| `internal/path` | 1,065 | 756 | 81.6 % |
| `internal/probe` | 1,254 | 1,025 | 90.9 % |
| `internal/ptt` | 774 | 305 | 62.7 % |
| `internal/rig` | 303 | 256 | 74.2 % |
| `internal/bench` | 447 | 76 | 59.0 % |
| `internal/audio` | 2,780 | 402 | **17.0 %** |
| `cmd/sterna` | 2,964 | 1,347 | 25.4 % |

Retake with `go test -cover ./...`.

The two low figures are both explainable and only one is worth acting on.
`internal/audio` is overwhelmingly platform-specific backend code — ALSA
ioctls, CoreAudio, winmm — that cannot execute without the hardware it drives;
what *is* testable there (the WAV backend, device-name matching, the recorder)
is tested. `cmd/sterna` is CLI wiring, and its acceptance-shaped tests cover
the parts that decide behaviour.

### Release plumbing

- **Licence:** Apache 2.0.
- **CI:** `ci.yml`, `lint.yml`, `vuln.yml`, `licenses.yml`, `release.yml`.
- **Lint:** `.golangci.yml` in v2 format, CI pinned to `v2.1` deliberately so
  a linter release cannot turn a green branch red without a commit.
- **Hook:** `.githooks/pre-push` re-runs the checks and refuses unsigned
  commits.
- **Builds:** `dist/` already carries darwin amd64/arm64, linux
  amd64/arm64/armv7 and windows amd64, with `SHA256SUMS`.

## What stands between here and an alpha

### 1. ~~The module path cannot be imported~~ — done

`go.mod` read `module sterna`, so nothing outside this checkout could import
the packages that exist specifically to be imported. It is now
`github.com/joltcan/sterna`, matching the repository, and `wire` and `phy` can
be referenced by the independent implementations they are a commitment to.

The rename touched 74 files and no behaviour; `make check` and `go test -race`
are green across it.

### 2. `SPEC.md` is unwritten — the largest real gap

`docs/README.md` states the position honestly: the on-air protocol has no
normative document, and "the frame layer's normative reference implementation
is the `wire` package, whose tests are the conformance suite."

That is defensible for a private tree and not for a release whose stated
purpose is that **independent implementations can be written** — `wire` and
`phy` are called public API commitments precisely for that reason. A draft
exists outside the repo (`spec-draft-2026-08-11/SPEC.md`) and it is
substantial: 3,400 lines covering the frame layer, the OFDM waveform,
numerology, profiles, worked examples and conformance. Promoting and finishing
it is the single highest-value pre-alpha task.

It is kept current as the code changes rather than left to rot: `ExtPath`
(0x8E) was registered and fully specified there in the same pass that
implemented digipeating, because the spec's own rule is that an extension's
value format must be specified before any sender emits it. Promoting it into
this repository makes it normative, which is a maintainer's decision rather
than a mechanical one.

[`TESTING.md`](TESTING.md) is written: the five layers of test, which one a
given failure belongs to, the rule that governs all of them, and what none of
them covers.

### 3. On-air figures on the repaired rig — the residual loss was the hardware and the channel, not the modem

**Read this before citing any on-air number in this document.**

Every on-air measurement taken up to 2026-09-05 was made between two stations
whose link was badly asymmetric: one interface had failed on its receive side
(a staircase capture, median sample-to-sample change of zero, 89 % of energy
below 100 Hz). Those figures were retained only for the shape of the question.
The interface was replaced, the other station's receive level — clipping
analog, ahead of the converter — was brought down at the radio, and the link
was re-measured on 2026-09-08.

```
simulator, QAM16-3/4:   0.00 at 6 dB SNR,  1.00 at 9 dB
on air,    QAM16-3/4 (repaired rig, 30 frames x 3 rounds):
  birch -> alder   90/90  (100 %)   peak -25.9 dBFS   SNR ~25.5 dB   steady across rounds
  alder -> birch   66/90   (73 %)   per round 14, 23, 29  -- spread = channel activity
ARQ, 4000 bytes, QAM16-3/4:
  alder -> birch   4000/4000 in 29 s, 0 retries, 0 undecodable at both ends
  birch -> alder   3480/4000, 6 undecodable at the receiver during a transient
```

**What that establishes.** On a quiet channel the link is clean in both
directions: one-way delivery is 100 % at −26 dBFS and 25 dB SNR, and a
4000-byte ARQ transfer completes with zero retries. The old "~25 % residual
loss" was never a modem property — it was the failed interface, and, once that
was replaced, ordinary time-varying activity on the channel. The 73 % figure
above is that activity, not an asymmetry: its within-direction spread is as
wide as the gap between directions, which is the harness's own stated test for
"you measured the noise". The same transient cost one 4000-byte transfer in
the other direction minutes earlier; the next transfer completed cleanly.

**What is still open.** The earlier speculation that some fixed loss remained
after the hardware was fixed is withdrawn. What a marginal channel costs is now
a rate-control question — how quickly each end steps down and back up as
conditions move — not a search for a hidden waveform defect. A relayed
(digipeated) session cannot be measured on this two-station rig; it needs a
third radio and is covered by in-process reachability tests until then.

What is NOT in doubt, because it was all measured offline in the simulator:
the mode-independence of a timing step, the group-delay reproduction, the
carrier-count sensitivity ordering, and the profile header-width floor. Those
stand.

**The eval ratchet is green and still says nothing about whatever limits a real
link.** That remains worth stating before a release whose headline is a working
modem — it is simply no longer clear that the limit is in the modem.

#### The model gap is closed; the receiver survives what closed it

`channel` could not express **group delay without attenuation**. Every filter
in it is minimum-phase, and in a minimum-phase filter delay and roll-off are
two views of one thing — so the simulator delivered quiet-and-broken carriers
while the radios deliver loud-and-broken ones. The modem's own diagnosis
separates those cases and prescribes different remedies, so a receiver screened
against the model was never tested on the channel it meets.

`channel.DispersionSamples` (an all-pass cascade) fixes that. At 30 samples
aimed at 1031 Hz the bottom two carriers come out at **−9.1 and −7.3 dB MER
with their level flat**, against the radios' −9.1 and −6.4 at +2.5 dB. The
fault is reproduced.

**And the receiver loses nothing to it** — 10/10 in every mode at every
severity up to three cyclic prefixes, combined with clock offset, an EVM floor,
a carrier offset and a realistic noise floor. Three independent attempts to
find a demodulator fix (per-carrier LLR weighting, a robust CFO unwrap, and an
exhaustive 25-position header-window oracle) each recovered **zero** frames.
Everything downstream of acquisition is now excluded by measurement rather than
by argument. See `docs/DEAD-ENDS.md`.

**A correction to what stood here.** The earlier claim that "zero undecodable
excludes the payload, so the loss is acquisition" over-reached. `Undecoded()`
is `hdr − frames` and `hdr` rises only *after* a header decodes, so a header CRC
failure moved no counter at all — zero undecodable is precisely what a header
failure produces. `Rx.HeaderFails` now counts it and it appears on the path
line as `header_fails`.

#### One impairment found, and it is not enough either

`channel` had no way to express a **seamless sample excision** — the capture
chain losing a run of samples outright, with no gap, no click and no level
change, so that everything after it is early by that much. Every timing knob
in the package is smooth by construction (a constant ratio, a ramp, a filtered
wander), so no combination of them could produce a step.

It is measured, not hypothesised. A 238 s bench capture carries 24 data-frame
transmissions of which **5 contain an excision of 240 to 340 samples**. And its
signature is exactly the missing one — spliced into a burst at 25 dB SNR, it
destroys the frame from almost any position, and it costs **every mode the
same**: BPSK-1/2 and QAM16-3/4 both survive 1 position in 6. No
signal-to-noise phenomenon does that, which is why stepping down the rate
ladder never helped.

`channel.ExcisionsPerMinute` and `ExcisionSamples` now model it, and
`phy/ofdm/excision_test.go` pins the signature.

**It does not yet account for the magnitude, and saying so matters.** At the
rate that one capture measured — about 5 per minute of audio — the predicted
loss is:

| | burst | predicted loss |
|---|---|---|
| QAM16-3/4, 60-byte payload (what the asymmetry runs used) | 0.20 s | **1.7 %** |
| QAM16-3/4, full payload | 1.07 s | 8.6 % |
| BPSK-1/2, 60-byte payload | 0.68 s | 5.5 % |

Against roughly 25 % observed. So excisions are either far more frequent on
the current rig than on the machine that capture came from, or they are one
contributor among several.

Two distinct things can remove samples, and they must not be conflated:

- **Reported overruns.** The ALSA backend already logs these
  (`capture overrun … overruns_this_run=N`, an `EPIPE` from the kernel).
- **Unreported excisions.** What the capture actually showed. No log line, no
  gap, no level change — which is precisely why they went unmodelled.

**The reported half has now been measured on the current rig and it is not the
answer.** Seven minutes of continuous reception on the live station
(2026-09-03, 21:58:31–22:05:32) delivered 61 frames against **4 logged
overruns** — 0.57 per minute, an order of magnitude *below* the ~5 per minute
read off the older capture. Even assuming every one destroyed a frame, that
caps their contribution at 4 in 65, about 6 %, and the model's expectation for
bursts of that length is nearer 1 %.

So reported overruns are excluded, and the residual is either the unreported
kind or a different mechanism entirely.

**The remaining step is a measurement rather than a search, and the
instrument now exists.** The receiver reports the unreported kind itself: every
frame's quality line carries `timing_step`, the largest jump in symbol timing
the frame's own clock offset does not explain. A healthy capture reads 0.3
samples; a chain that lost a run reads tens. So the rate no longer needs a
capture picked through by hand — it is a grep over ordinary operation, and
`ExcisionsPerMinute` turns it straight into a predicted loss to set against the
observed one. The procedure is in [TESTING.md](TESTING.md).

Its one blind spot is that an excision landing in the preamble produces no
frame to report against.

#### The instrument was used, and it refuted the hypothesis

An interleaved on-air run (2026-09-04, both stations on one build) measured
61 % and 48 % delivery at 24–27 dB SNR. Every frame that arrived reported a
healthy `timing_step` — the largest across both receivers was 1.6 samples,
against the tens an excision produces. Zero overruns, zero undecodable frames.

The refutation is quantitative rather than an absence of evidence. Excisions
land uniformly in time and the preamble is roughly 40 % of these bursts, so
killing ~40 % of frames by preamble hits implies ~60 % of excisions landing in
payloads instead — where they would be plainly visible. **In 23 decoded
frames, not one was.** Excisions are real, modelled, and rare; they are not
this.

#### What the loss actually is

`Rx.Bursts` and `Rx.Undecoded` exist to separate the three ways a receiver can
hear audio and produce nothing, and the run reads unambiguously:

| instrument | reading | excludes |
|---|---|---|
| `above_gate` | 48.1 dB | level — the gate floor is −87 dBFS against a −26 dBFS signal |
| `undecodable`, `blocks` | 0, `0 of 2 failed` | the payload — every frame that acquired decoded perfectly |
| remainder | | **acquisition**: regions are gated and no header is found in them |

And the modem diagnosed the path itself:

```
verdict: GROUP DELAY between 1031 and 1078 Hz.
  Those carriers arrive at or above mid-band level and still do not
  carry data. That is group delay past the cyclic prefix, not a level
  problem. Turning gain down will not help; neither will turning it up.

suggest: nothing — no catalogue profile avoids the failed carriers.
  The usable run is 1125 to 2672 Hz; no profile the modem can build
  fits inside it, and this report will not invent one.
```

The two lowest `anyradio` carriers arrive **+2.5 and +2.4 dB above mid-band**
with MER of **−9.1 and −6.4 dB**: loud and unusable at once. This is
`AnyRadio`'s own founding problem recurring one profile up — that profile
exists because `DataPort`'s bottom carriers did exactly this. Bin 22 (1031 Hz)
is a **pilot**, so the lowest pilot is the worst carrier on the path, which is
a natural mechanism for a timing fit that fails at acquisition while decoded
frames still look clean.

Two leads follow.

**20 transmissions produced 36 gated regions** on both receivers, and 2 of them
before any frame arrived. Read this carefully before chasing it: `Rx.Process`
documents that the counter is deliberately *not* one-per-transmission — its
anchor is a region's energy start as seen from `r.done`, so a fused batch
counts once per frame, and re-anchoring it to read one per transmission is
"deliberately left to the maintainer". So 36 is not automatically evidence of
spurious gating. What would settle it is a run that logs region boundaries:
either something ahead of each real burst is being gated (a squelch opening, a
PTT transient — which would be sterna's bug rather than the radio's), or the
receiver simply gated noise while it ran on past the transmissions.

**No profile in the catalogue fits the usable band, and none can.** Bins
24..57 (1125–2672 Hz) is 34 carriers, and a profile needs **at least 36** to
carry its own header — a minimum discovered by building one that did not and
watching it score 0 of 60 on the air with a healthy signal, then 0 of 5 on a
clean simulated channel. `newProfile` now refuses such a geometry rather than
letting it reach a transmitter. Every option therefore spends carriers above
2672 Hz, which already reads marginal at −3.5/−4.2 dB; bins 24..59 is the
least bad. **A new profile is the last resort, not the neutral option.** Nothing about a
profile is negotiated, so both ends must be configured identically out of band
— and sterna's users are people arriving from software that mostly just works.
Every setting they must understand is a reason not to switch. Configuration is
for hardware the modem cannot detect (which sound card, which PTT wiring), not
for a channel it could measure itself — and it demonstrably can, because it
printed the GROUPDELAY verdict unaided.

**So the work is receiver-side robustness.** Three of the six pilots on this
path are damaged and the worst carrier of all is the lowest pilot — the
receiver's own reference. A receiver that noticed an untrustworthy pilot and
stopped leaning on it would need no configuration, no agreement with the far
station, and would help every station on every dispersive path. That is the
route being taken; **the group-delay theory itself remains untested until it
lands.**

One consistency check already points the right way. That same window logged
**one** undecodable frame against 61 delivered. A frame that fails acquisition
is never seen at all and never counted, whereas one damaged after acquisition
is logged — so a near-zero undecodable count alongside heavy loss says the
frames are being lost *before* acquisition, which is exactly what a timing step
in the preamble does.

### 4. Smaller, known, and deliberate

- **Stage 2 of the streaming decode** (a frames-remaining TLV) is designed and
  deliberately unbuilt: measurement showed its premise — that Stage 1 saves
  time on the poll frame — does not hold.
- **Per-hop ARQ for digipeated routes.** Relaying is implemented and a relay
  forwards opaquely, so a frame lost on the second hop costs a retransmission
  over both hops. A speed question, not a correctness one.
- **`wire.CRC16`** duplicates `phy.CRC16` on purpose, "so that an independent
  implementation has one definition to check against". As of 2026-09-04 it is
  tested against the published CRC-16/CCITT-FALSE check value *and* against
  the copy that verifies real frames, so the two cannot drift apart unnoticed.

## How to retake this inventory

```bash
go test -cover ./...
grep -rn 'TODO\|FIXME\|XXX\|HACK' --include=*.go . | grep -v _test | wc -l
cat go.mod
```
