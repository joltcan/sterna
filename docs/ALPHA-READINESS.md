# Alpha readiness — inventory and vetting

*Retaken 2026-12-29 on commit 98cadca, for the first alpha (`v0.1.0-alpha.1`).
**The code has changed since**, on 2026-12-30 and 31: which acknowledgements
the link layer believes (`internal/arq`), and how often the receiver reads the
same audio (`phy/ofdm`). A snapshot, not a plan: what exists, what is measured,
and what stands between here and a public release. The counts, the coverage,
the test run and the simulator tables are of that commit, on one Mac. **No
on-air run, no `sterna bench` figure and no check on a station's hardware is of
it.** Those were taken on 2026-11-05, on the commit "tnc: keep a departed
client's callsign until its withdrawn call returns" (4c06c8b), and 523 commits
other than merges lie between the two, among them changes to the receiver, the
link layer and what goes on the air ([RELEASE-NOTES.md](RELEASE-NOTES.md));
they are kept with their date because nothing newer replaces them. The figures
will drift, so each comes with the conditions it was taken under and, where the
repository can retake it, the command that does. It replaces the snapshot of
2026-11-05, which is in this file's history with the one of 2026-09-04.*

## The short version

There are **no external dependencies** and **no `TODO`, `FIXME`, `XXX` or
`HACK` markers in non-test code**. Test code outweighs product code: **84,053
lines of tests against 43,592 of product**. The suite passes on darwin/arm64
with the on-air recordings present and without them, and under the race
detector with them; it was not run in the Linux container for this snapshot.
On Windows this code has been vetted and built, but its tests have not run.

The released code has not been on the air. On
2026-11-05, on an earlier commit, between two stations, one with an AIOC and
one with a Digirig Mobile, **21 of 26 ARQ transfers of a 2000-byte file
passed**, including all ten with the adaptive mode ladder on. All five
failures were a mode pinned above what one direction carried that day. Each
ended cleanly, and nothing was delivered wrong. Everything added or changed
from 2026-12-27 to 2026-12-31 (datagrams, the KISS port, `sterna-chat`, the
security review's changes, the receiver's handling of fades and of headers
whose frame never comes) has been shown in simulation, in tests with stand-ins
and on kept recordings only.

This is an alpha, measured on one pair of stations. Only Pat has been driven
end to end over the air; Winlink Express, BPQ32 and VarAC speak the same
host dialect and are untested. What stands between here and a public release
is the maintainer's to do, and is listed at the end.

## What is here

### The programs and what they offer

- **`sterna`**, the modem: `run`, and beside it `bench`, `connect`, `devices`,
  `eval`, `levels`, `ptt-test`, `rig`, `rx`, `selftest`, `tx` and `version`.
- **`sterna-chat`**, a keyboard-to-keyboard chat client, a separate program on
  the modem's host interface ([CHAT.md](CHAT.md)). No release archive carries
  it.

New since the snapshot of 2026-11-05:

- **Bounds on what strangers can make a station transmit**, and the other
  changes of the security review of 2026-12-28 ([SECURITY.md](../SECURITY.md)).
- **Datagrams**, short messages to every station in range outside a session,
  with their own lines on the command port ([TNC.md](TNC.md), "Datagrams").
- **The extension seam**, a list of what a binary was built with. The default
  build has none, and no hook is called from it yet
  ([EXTENSIONS.md](EXTENSIONS.md)).
- **The KISS port**, off by default, which carries KISS frames between sterna
  stations as datagrams. It is not AX.25 on the air
  ([TNC.md](TNC.md#the-kiss-port-sterna-extension)).
- **The receiver**: a header whose frame never comes no longer deafens it, a
  dip inside a frame no longer ends the frame, a frame whose header was read
  is tried where it was read, and one look reads a bounded amount
  ([SPEC.md](SPEC.md) §20.9.2).

### Dependencies

`go.mod` names the module and `go 1.23`, and has **no `require` block at
all**, so the project builds with plain `go build` on a fresh Raspberry Pi,
and must go on doing so with no additional system libraries
([CONTRIBUTING.md](../CONTRIBUTING.md)). The ALSA backend calls the kernel's
ioctls directly and the winmm backend Windows' own DLLs. The CoreAudio backend
is cgo against Apple's frameworks, so a macOS build without cgo falls back to
`sox`, and the release builds its macOS binaries on a macOS runner.

### Size and coverage

| package | product lines | test lines | coverage |
|---|---|---|---|
| `channel` | 1,313 | 1,778 | 95.5 % |
| `cmd/sterna` | 5,377 | 7,422 | 67.4 % |
| `cmd/sterna-chat` | 1,232 | 1,823 | 93.1 % |
| `contrib` | 0 | 1,110 | — |
| `internal/arq` | 8,295 | 19,840 | 94.9 % |
| `internal/audio` | 3,738 | 2,702 | 64.5 % |
| `internal/bench` | 523 | 384 | 89.1 % |
| `internal/ext` | 316 | 561 | 100.0 % |
| `internal/ext/exttest` | 16 | 0 | 0.0 % |
| `internal/gatediag` | 20 | 0 | 0.0 % |
| `internal/hum` | 718 | 685 | 97.8 % |
| `internal/kiss` | 179 | 154 | 100.0 % |
| `internal/link` | 1,214 | 8,372 | 92.7 % |
| `internal/path` | 1,206 | 1,275 | 94.4 % |
| `internal/probe` | 1,254 | 1,500 | 94.1 % |
| `internal/ptt` | 1,420 | 1,811 | 88.8 % |
| `internal/radio` | 3,745 | 8,118 | 95.9 % |
| `internal/rig` | 372 | 924 | 89.7 % |
| `internal/tnc` | 4,013 | 8,719 | 96.6 % |
| `phy` | 196 | 56 | 100.0 % |
| `phy/fsk` | 299 | 737 | 95.9 % |
| `phy/ofdm` | 6,623 | 14,058 | 97.5 % |
| `vectors` | 579 | 271 | 0.0 % |
| `wire` | 944 | 1,753 | 94.3 % |
| all 468 `.go` files | 43,592 | 84,053 | |

A line count is every line of a directory's tracked `.go` files, the
`_test.go` files counted apart:

```bash
git ls-files '*.go' | xargs wc -l | awk '$2 != "total" { d = $2; sub("/[^/]*$", "", d); s[d]; if ($2 ~ /_test\.go$/) t[d] += $1; else p[d] += $1 } END { for (d in s) print d, p[d]+0, t[d]+0 }' | sort
git ls-files '*.go' | grep -v '_test\.go$' | xargs cat | wc -l ; git ls-files '*_test.go' | xargs cat | wc -l
```

Coverage is `go test -cover` on darwin/arm64 with Go 1.26.1, with the on-air
recordings in `debug/` present, each package by its own tests. Paths that
depend on timing move it a little between runs: a second run the same day read
95.0 % for `internal/arq` and 95.8 % for `internal/radio`, and the same as the
table for every other package.

The low figures are explained by what the code is:

- **`internal/audio`** is in large part backend code — ALSA ioctls, CoreAudio,
  winmm — that cannot run without the hardware it drives, and only the
  backend of the system the tests run on is compiled in. What can run without
  it is tested: the WAV backend, device-name matching, the recorder.
- **`cmd/sterna`** is the command line wired to the packages above.
- **`contrib`** holds tests of the shell harnesses and of the pre-push hook,
  and no product code.
- **`internal/ext/exttest`** is an extension that does nothing, for other
  packages' tests, and **`internal/gatediag`** is one variable, which
  `phy/ofdm` sets. Neither has tests of its own.
- **`vectors`** reads 0.0 % because its tests run the generator as a separate
  process (`go run .`) and check `SPEC.md`'s worked examples against `wire`,
  so none of the package's own code runs inside the test binary.

In the snapshot of 2026-11-05 `internal/audio` read 36.6 %, `cmd/sterna`
50.3 % and `internal/bench` 59.0 %.

### Markers

```bash
grep -rn 'TODO\|FIXME\|XXX\|HACK' --include=*.go . | grep -v _test | wc -l
```

prints 0. The one marker in test code is the skip on `TestDStepCalibration`
in `internal/path`, which waits on a maintainer decision about the
provisional `D_step` of 6 dB. (`contrib/xferlink_test.go` also matches, on the
`XXXXXX` of a `mktemp` template.)

### Release plumbing

- **Licence:** Apache-2.0 for the code, CC BY 4.0 for `SPEC.md`.
- **Workflows:** five. `ci.yml`, `lint.yml`, `vuln.yml` and `licenses.yml`
  run on a pull request, on a push to `main` and when dispatched by hand, and
  `vuln.yml` weekly as well. `release.yml` runs when a `v` tag is pushed, or
  when it is dispatched by hand on a tag. At the snapshot of 2026-11-05 the
  first four ran only when dispatched by hand. None of the five has run on GitHub
  yet ([RELEASING.md](RELEASING.md#going-public)).
- **CI:** builds, vets and runs `go test -race -timeout 60m` on Linux, macOS
  and Windows against Go 1.23, the floor in `go.mod`, and the current Go, and
  runs `phy/ofdm` once more on Linux without the race detector, because the
  tests whose bar is a count over many alignments skip under it. The run ends
  its log with the tests it skipped and why. It cross-builds five targets and
  keeps four of them as artifacts, and a `dco` job checks that every commit
  carries a person's `Signed-off-by`, other than one Sterna Bot both authored
  and committed on a branch of this repository, not in a pull request from a
  fork.
- **Release:** a verify job runs `go vet` and the race suite on Linux with the
  newest Go, then six targets are built: four on Linux with `CGO_ENABLED=0`,
  and the two macOS ones on a macOS runner with cgo, in a job that fails if a
  macOS binary does not link CoreAudio. The archives are assembled
  deterministically, and `SHA256SUMS` lists the archives and the bare
  binaries. It is not signed. The release is published as a draft, and as a
  pre-release when the tag has a suffix such as `-alpha.1`.
- **Lint:** `.golangci.yml` in v2 format, with the linter pinned to `v2.1` so
  that a linter release cannot turn a green branch red without a commit.
- **Hook:** `.githooks/pre-push` runs gofmt over the tracked files, `go vet`
  and `go test`, and refuses a commit that no branch of a remote has yet with
  no person's `Signed-off-by`; a bot's does not count. It passes unsigned only
  a commit Sterna Bot both authored and committed.

### The release-readiness audit

An audit of the tree for release readiness, run with AI assistance on
2026-11-04, recorded **168 findings**: 10 blocker, 44 major, 85 minor and 29
nit, by the severity its verifier gave each. The verifier confirmed 116 and
partly confirmed 52, and refuted none. Two rounds of fixes followed. The final
review of the second round found no blocker or major issue left open. What is
still open is under [Known, and left open](#known-and-left-open), and the
decisions still open are at the end.

The ten blockers, and where each stands:

| finding | now |
|---|---|
| README and CONTRIBUTING described the FSK bring-up waveform; the default is OFDM | both describe OFDM |
| The macOS release binaries had no CoreAudio and fell back to `sox` (two findings) | built on a macOS runner with cgo; the job fails if CoreAudio is not linked |
| `sterna tx` and `ptt-test` transmitted with no identification, and the harnesses keyed radios with `tx` (three findings) | `tx` requires `-mycall` and identifies in its first and last keyups and at least every nine minutes; every harness gives it a callsign. `ptt-test` still keys a bare carrier with no identification, and tells the operator to put the radio on a dummy load |
| `ptt-test` had no signal handling, so Ctrl-C while keyed never unkeyed | it catches signals before it opens PTT, and every wait ends in an unkey, through the same guard as `run` and `tx`; `-hold` is bounded at 60 s |
| The periodic identification could not fire during one long host write | once the interval has lapsed, a data group or a reply to one goes out with the identification ahead of it |
| `AI_POLICY.md` promised similarity-scan results that did not exist (two findings) | the scan was run on 2027-01-01 and its result is in `AI_POLICY.md` |

Unused code was removed in the same rounds, public API included:
`ofdm.PAPR`, `ofdm.Rx.ClockPPMCoarse` and `wire.ErrCriticalExtension` are
gone.

### The reviews since

- **A test-gap audit** (2026-12-27) looked for behaviour no test held. The
  tests it led to, and the faults they turned up, came in five merges
  (`tests/arq-link`, `tests/ofdm-rx`, `tests/radio-audio`, `tests/tnc-cmd`,
  `tests/wire-phy`).
- **A security review** (2026-12-28) of the link layer, the host interface and
  the station came in two merges (`sec/link`, `sec/station`). What it left as
  properties of this release is in [SECURITY.md](../SECURITY.md), "Known
  limitations".

## What is measured

### The test suite

Counts include subtests. No run below had a failure.

| run | commit | Go | tests | pass | fail | skip |
|---|---|---|---|---|---|---|
| darwin/arm64, `-cover`, recordings present, 2026-12-29 | 98cadca | 1.26.1 | 2172 | 2136 | 0 | 36 |
| darwin/arm64, no recordings, as a fresh clone has, 2026-12-29 | 98cadca | 1.26.1 | 2172 | 2109 | 0 | 63 |
| darwin/arm64, `-race`, recordings present, 2026-12-29 | 98cadca | 1.26.1 | 2170 | 2113 | 0 | 57 |
| darwin/arm64, `-race`, recordings present, 2026-11-05 | 4c06c8b | 1.26.1 | 1021 | 1001 | 0 | 20 |
| linux/arm64 in a Go 1.23 container, recordings present, 2026-11-05 | 4c06c8b | 1.23 | 1031 | 1016 | 0 | 15 |
| linux/arm64 in a Go 1.23 container, `-race`, every package but `phy/ofdm`, `internal/link`, `internal/hum`, `internal/bench` and `vectors`, 2026-11-05 | 4c06c8b | 1.23 | 805 | 804 | 0 | 1 |

The last three rows are of the earlier commit. The Linux container was **not
run again** for this snapshot. The rest of this section is of 98cadca.

- `go build` and `go vet` are clean on darwin, and `go vet` for `GOOS=linux`
  and `GOOS=windows`; `./cmd/sterna` builds with `CGO_ENABLED=0` for
  linux/amd64, linux/arm64, linux/armv7 and windows/amd64; and gofmt over the
  tracked files prints nothing.
- With the recordings present, `phy/ofdm` took 372.5 s and `internal/link`
  469.9 s, on a 12-core Apple M4 Pro with other jobs running. Under `-race`
  they took 1042.2 and 465.4 s, where they had taken 521.5 and 444.1 s on
  2026-11-05. `phy/ofdm` is now past `go test`'s default timeout of ten
  minutes, and was past half of the 30 minutes that CI and the release gate
  then allowed; both have passed `-timeout 60m` since. An earlier race run of
  three packages, on a commit whose files are the same (4493cb8), took 913 s
  for `phy/ofdm`, 226 s for `internal/radio` and 492 s for `internal/link`.
- Of the 36 skips, 26 are sweeps and measurements that run when asked for, and
  3 are the `LINK_SOAK` contracts below. One waits on the maintainer's decision
  about `D_step`, and one, `TestACallIsNotAnsweredByAnotherStationsConnack`, on
  whether a call should take an answer from a station other than the one
  called. The other 5, in `phy/ofdm`, are known faults of the receiver that
  end in a skip with their counts, so that a run shows them.
- Under `-race` 21 more tests skip. 18 are in `phy/ofdm`, most of them counts
  over many alignments on one goroutine, which the plain run makes. The other
  3, in `internal/link`, skip because the machine under the detector could not
  decode a frame fast enough to keep up with the simulated cable
  (`TestBusyLatchClearsAfterOwnTransmission`,
  `TestLongFrameSurvivesTheBenchClockOffset` and
  `TestSustainedTransferSurvivesTheClockOffset`): they passed in the plain run,
  and this race run did not exercise them. One of them has two
  subtests that then do not run, which is why that row counts 2170 tests.
- Without the recordings 27 more tests skip, all of which read one.
  [TESTING.md](TESTING.md#what-a-fresh-clone-and-ci-do-not-run) says what the
  groups are.
- The three `LINK_SOAK` contracts in `internal/link` passed, run by
  themselves with `LINK_SOAK=1`, without `-race`:
  `TestLongFramesSurviveClockWander` took 60.29 s,
  `TestCarrierSenseGiveUpTearsTheSessionDown` 54.39 s and
  `TestTornDownSessionStopsBeaconing` 102.98 s.
- **The tests have not run on Windows since August.** There is no Windows
  machine on the bench. The suite as it was then passed on GitHub's Windows
  runners under `-race`, last on 2026-08-07; since that day Windows has had
  `go vet` and a build, nothing more.

Retake with the local gate in [RELEASING.md](RELEASING.md), from a checkout
that has `debug/`, and once more from one that does not:

```bash
git ls-files -z -- '*.go' | xargs -0 gofmt -l
go vet ./... && go test -race -count=1 -timeout 60m ./...
bash .github/scripts/go-test.sh ./...
GOOS=linux go vet ./... ; GOOS=windows go vet ./...
LINK_SOAK=1 go test -count=1 -timeout 30m -v ./internal/link/
```

### CPU, 2026-11-05

**Not retaken for this snapshot**, and the receiver has changed since, so
these are not the released code's figures. How many times faster than real
time the receiver decodes, worst case over payload sizes, with five repeats
per size and the fastest kept. The modem treats a mode as unusable on a
machine below 3x (`bench.MinRealTimeFactor`); every figure here is above it.

| machine | `anyradio`, slowest mode | lowest of all profiles | `fsk1200` |
|---|---|---|---|
| Apple M4 Pro, 12 CPUs, darwin/arm64, on AC power | 32.2x (QAM256-3/4) | 31.5x (`dataport-wide` QAM256-3/4) | 169.7x |
| AMD Ryzen 9 5950X, 32 threads, linux/amd64, CPU governor powersave | 27.2x (QAM256-3/4) | 26.2x (`dataport-wide` QAM256-3/4) | 94.1x |
| Intel Core i5-6360U, 4 threads, linux/amd64, on mains, CPU governor powersave | 15.3x (QAM256-3/4) | 11.9x (`dataport-wide` QAM256-3/4) | 40.8x |

The Ryzen is the Digirig station's machine and the i5 the AIOC station's. No
Raspberry Pi has been measured for this release. Retake on each machine with:

```bash
sterna bench -save=false
sterna bench -save=false -waveform ofdm -profile dataport
sterna bench -save=false -waveform ofdm -profile dataport-wide
```

### The simulator

`sterna eval -check` on 2026-12-29, on 98cadca, 5 seeds and 4 frames per
point: the median seed's fraction of frames delivered. Nothing regressed
against either stored baseline. 5 points improved on `anyradio` and 1 on
`dataport`; the baselines were left as they are.

`anyradio`, held by `eval/baselines.json`:

| mode | −6 | −3 | 3 | 6 | 9 | 12 | 15 | 18 dB SNR |
|---|---|---|---|---|---|---|---|---|
| BPSK-1/2 | 0.00 | 0.00 | 0.00 | 0.00 | 0.00 | 1.00 | 1.00 | 1.00 |
| QPSK-1/2 | 0.00 | 0.00 | 0.00 | 0.00 | 0.50 | 1.00 | 1.00 | 1.00 |
| QPSK-3/4 | 0.00 | 0.00 | 0.00 | 0.00 | 0.75 | 1.00 | 1.00 | 1.00 |
| QAM16-1/2 | 0.00 | 0.00 | 0.00 | 0.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| QAM16-3/4 | 0.00 | 0.00 | 0.00 | 0.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| QAM64-3/4 | 0.00 | 0.00 | 0.00 | 0.00 | 1.00 | 1.00 | 1.00 | 1.00 |

`dataport`, held by `eval/baselines-dataport.json`, reads the same but for two
points at 9 dB: QPSK-1/2 0.75 and QPSK-3/4 1.00.

**Read the low-SNR columns with care.** They measure the receiver's energy
gate, not how robust each mode is. `channel` adds white noise across the whole
0–24 kHz of the sample band, scaled to the signal's power, while the signal
sits in 1.0–2.7 kHz, and below the cliff no burst is ever gated: that is why
BPSK-1/2 reads 0.00 at 9 dB where QAM64-3/4 reads 1.00. In the snapshot of
2026-11-05 BPSK-1/2 opened at about 10 dB and QAM64-3/4 at about 7–8. On the
air, frames have decoded at a modem SNR of 7–8 dB (2026-11-02). So the
simulator cannot yet show the ladder's low rungs paying off.

Retake with `sterna eval -check` and `sterna eval -profile dataport -check`
from a checkout; see [TESTING.md](TESTING.md#the-waveform-ratchet).

### On the air, 2026-11-05

Taken on the earlier commit and not repeated since. Two stations, from about
06:49 to 07:29 CET:

- one with an **AIOC**, PTT `serial:/dev/ttyACM0:dtr-rts`;
- one with a **Digirig Mobile**, PTT `serial:/dev/ttyUSB0:rts`.

Both interfaces have sat behind USB isolators since 2026-10-22, and nothing
was changed for this run. Both stations ran the same linux/amd64 binary,
compared by checksum. Every transfer moved a 2000-byte file through ARQ with
`contrib/xfer-link.sh`: the OFDM waveform, the `anyradio` profile, a TXDELAY
of 500 ms, recordings at both ends. A run is a PASS only when the received
file's sha256 matches the sent one's.

| mode | adapt | AIOC → Digirig | Digirig → AIOC |
|---|---|---|---|
| ceiling QAM64-3/4 | yes | 5/5 PASS: 17, 18, 35, 35, 20 s | 5/5 PASS: 38, 41, 41, 53, 44 s |
| QPSK-1/2 | no | 2/2 PASS: 42, 41 s | 2/2 PASS: 41, 42 s |
| QAM16-1/2 | no | 2/2 PASS: 23, 22 s | 2/2 PASS: 22, 22 s |
| QAM16-3/4 | no | 2/2 PASS: 20, 19 s | 1/2: FAIL (0 B in 59 s), PASS 19 s |
| QAM64-3/4 | no | 0/2: the call never connected (30 s, 30 s) | 0/2: FAIL (0 B in 124 s); the call never connected (29 s) |

21 of 26 transfers passed. All five failures are a mode pinned above what the
Digirig → AIOC direction carried that day:

- In the pinned QAM64-3/4 runs in that direction, most frames arrived strong
  but undecodable: 2 of 25 decoded (best SNR 25.4 dB, median 24.5), and 0
  of 7 (best 25.4 dB, median 25.2).
- A pinned QAM64-3/4 call from the AIOC station failed because the answers
  come back over that same direction at that mode. The Digirig station
  decoded all 7 frames of the call in each run; the AIOC station decoded 0 of
  the 7 frames sent back in one run and 1 of 7 in the other.
- The pinned QAM16-3/4 failure decoded 7 of 15 data frames at a median SNR of
  24.5 dB, and the session dropped with its data unacknowledged.
- The adaptive runs lose the same QAM64-3/4 frames, 5 or 6 per Digirig → AIOC
  run, step down, and finish.

Every failed run ended cleanly, with "did not answer after 6 attempts" or a
session dropped with its data unacknowledged. Nothing was delivered wrong.

**The channel.** In every run the receiving modem warned of mains hum under
the far carrier, in both directions, at a fundamental of 49.96–50.04 Hz and
15.4–22.3 dB over the noise. The median data SNR of a run was 24.3–28.0 dB,
and the median reply SNR 24.2–26.9 dB. The evening before, at 22:30 CET, with
unmodulated keyups, the band power over 950–2800 Hz read −59.4 dB under the
Digirig station's carrier at the AIOC station, and −65.4 dB under the AIOC
station's carrier at the Digirig station; on 2026-11-02, with the Digirig
station's radio charging, the same readings were −45 and −44. They were taken
with a script that is not in this repository: they compare with each other,
and cannot be retaken from here.

Retake one run of the table with `contrib/xfer-link.sh`, with the stations'
`DEV_` and `PTT_` settings as its header describes, and with `A_SSH`, `B_SSH`,
`A_CALL` and `B_CALL` set in the shell as
[`contrib/bench.env.example`](../contrib/bench.env.example) describes. An
adaptive run, station A sending:

```bash
RXCALL=$B_CALL TXCALL=$A_CALL ADAPT=1 TXDELAY=500ms contrib/xfer-link.sh "$B_SSH" "$A_SSH" 2000 ofdm QAM64-3/4
```

Leave out `ADAPT=1` for a pinned mode, and swap the hosts and the callsigns
for the other direction. Run both directions before concluding anything
([TESTING.md](TESTING.md#the-bench-two-machines-two-sound-cards)).

### On the air, 2026-11-14 and 2026-12-10

Also on earlier commits, between the same two stations, and told with their
tables in [RELEASE-NOTES.md](RELEASE-NOTES.md):

- **2026-11-14:** 16 adaptive transfers of 2000 and 8000 bytes at the
  QAM16-3/4 and QAM64-3/4 ceilings, 16 passed. At the default QAM16-3/4
  ceiling no run had a group timeout.
- **2026-12-10:** a session's data opening at QAM16-3/4 under a higher
  ceiling, interleaved with the build before it. Digirig → AIOC had no
  unanswered group in 12 transfers at a QAM64-3/4 ceiling, where the build
  before had 7 in 4.

### Hardware checks, 2026-11-05

Taken on the earlier commit and not repeated since.

- On the AIOC station, with a running sterna holding the AIOC, `sterna rx`
  naming that card refused at startup: "device or resource busy — another
  program is using this card". `sterna levels` with no `-in` named the AIOC as
  the only radio card there and refused, rather than picking another card.
- On the Digirig station, with its card free, `sterna levels` with no `-in`
  picked the Digirig by itself.
- `sterna tx` on the AIOC station, four modes of 10 frames each: every first
  and every last keyup carried the station's identification, and carrier sense
  held each first keyup for 2 to 2.5 s while the squelch learned the noise
  floor.

Each check needs one station. Retake them there, with `CARD` and `PTT` set to
the station's radio card and PTT form (the AIOC station's below), and
`MYCALL` and `MODE` to its callsign and the mode to send:

```bash
CARD=plughw:CARD=AllInOneCable
PTT=serial:/dev/ttyACM0:dtr-rts
sterna levels
sterna rx -in "$CARD" -out "$CARD"
sterna tx -mycall "$MYCALL" -ptt "$PTT" -mode "$MODE" -count 10
```

On Linux, `sterna levels` with no `-in` picks a station's one radio card, or,
when that card cannot be used, names it and refuses rather than picking
another. `sterna rx` is the check to make while another sterna holds the
card. Each `sent` line `tx` logs for a keyup that carried the identification
ends with `identified=` and the callsign.

## Earlier on-air findings

Kept as history. The figures of 2026-11-05 above supersede them.

**The failed interface, 2026-09.** Every on-air figure taken up to 2026-09-05
was made over a link one of whose interfaces had failed on its receive side:
its capture was a staircase, with a median sample-to-sample change of zero and
89 % of its energy below 100 Hz, and the link carried 3 frames one way for
every 12 the other. The loss of roughly one frame in four read off that link
was the interface, not the modem. Once it was replaced and the other station's
receive level brought down at the radio, the link was re-measured on
2026-09-08 at QAM16-3/4. One way delivered 90 of 90 frames, the other 66 of 90,
14, 23 and 29 per round, a spread as wide as the gap between the directions,
which is channel activity. A 4000-byte ARQ transfer completed in 29 s with no
retries one way; the other way moved 3480 of 4000 bytes during a transient.
The investigation of that month — a channel model of group delay without
attenuation, seamless sample excisions, and the `timing_step` measurement that
ruled excisions out as the cause — is told in the 2026-09-04 snapshot of this
file, and what was tried and rejected in [DEAD-ENDS.md](DEAD-ENDS.md).

**Hum and a charging radio.** From 2026-09-25 to 2026-10-07 a 50 Hz comb stood
under every far carrier: field pickup on one station's interface lead, plus a
ground loop through its radio's charger while it charged. Both interfaces have
been behind USB isolators since 2026-10-22. On 2026-11-02, with the Digirig
station's radio on its charger and charging, three 2000-byte transfers all
passed, but took 79, 83 and 101 s against 17, 19 and 16 s with the charger
out, and the median SNR of the data the Digirig station received was 8.5, 8.4
and 7.3 dB against 29.2–29.5. The noise did not fall in 3.5 hours of charging,
staying within about ±2 dB, so an always-on station needs a different supply.
That is why the runs above quote the channel check of the evening before.

## Known, and left open

[SECURITY.md](../SECURITY.md), "Known limitations", has what bears on
transmitting safely and on what a stranger can do. The rest, and the entries
there that a tester will meet, by subject.

### The link and the host interface

- **A relay repeats frames and never learns whether its repeat arrived.**
  Retransmission is end to end, so a frame lost on the second hop costs a
  retransmission over both. A speed question, not a correctness one.
- **A station with no client on its data port answers calls**, and the
  session ends at the first data it cannot deliver. Whether it should refuse
  them instead is an open decision ([TNC.md](TNC.md#the-data-socket)).
- **Callsign validation** refuses invalid UTF-8, whitespace, control and
  format characters, and accepts the rest. That lets through the Hangul
  fillers U+115F, U+3164 and U+FFA0; other invisible default-ignorable
  characters that are not format characters, such as the combining grapheme
  joiner U+034F and the variation selectors; and unassigned code points,
  default-ignorable ones included.
- **`D_step` is provisional** at 6 dB, and `TestDStepCalibration` skips until
  the maintainer decides it.
- **Two quiet stations whose identification timers run in step** may never
  hear each other's identification, if their radios are deaf while they
  transmit, and then drop a healthy session after three intervals. Seen in one
  run on the simulated cable at a 30-second interval, before the count of a
  peer's silence was changed on 2026-12-28 and not repeated after it.
- **`wire.CRC16` duplicates `phy.CRC16` on purpose**, so that an independent
  implementation has one definition to check against. It is tested against the
  published CRC-16/CCITT-FALSE check value and against `phy.CRC16`, so the two
  cannot drift apart unnoticed.

### The receiver

All of this is from simulation or from kept recordings. None of it has been
looked for on the air, and none of the costs measured on a Raspberry Pi.

- **A forged header on a real body can deliver a truncated payload.** A
  header stating 33 octets on a real body of 64 octets did, once on each of
  the three profiles, in a scene of the security review. The receiver work of
  2026-12-28 and 29 did not change it. The frame layer above it refuses a
  frame whose own length field disagrees with what it was handed, and did so
  when the two were run together on 2026-12-29 (headers stating 33, 40 and 63
  octets on a data frame of 64, on each profile); no test in the repository
  holds that. A program that uses `phy/ofdm` without `wire` has no such check
  ([SECURITY.md](../SECURITY.md)).
- **Frames 1 to 3 ms apart can cost a batch its last frame or two.** Through
  a flat path, 6 of 100 batches of four full-size BPSK-1/2 frames came out
  short when fed in 100 ms chunks: twenty seeds in each of five cells,
  `dataport-wide` at 1, 2 and 3 ms and `anyradio` at 2 and 3 ms, of which
  three cells lost any. None was short at 0 or at 10 ms. A sterna sender
  leaves 50 ms by default, so two sterna stations do not meet it, but
  `SPEC.md` §20.8.8 has a receiver take anything from 0 to 250 ms, so
  another implementation's frames could. Left failing and off by default:
  `STERNA_SHORTGAP=1` runs `TestShortGapsOnAFlatPathLoseTheLastFrames` in
  `phy/ofdm`, whose comment has the counts and the trace.
- **Headers can still hold the receiver or cost it time.** A sender who
  follows a header with the reference carriers of the body it announces keeps
  the receiver from other stations for as long as he sends them. Under an open
  squelch a header with nothing behind it still costs one look over the whole
  length it stated: 3.0 s of an Apple M4 Pro on `anyradio` and 2.4 s on
  `dataport`, for a stated 4095 octets of BPSK-1/2. At most four frames are
  waited for at once, and a fifth puts out the one whose body has been heard
  least of late, which is then not tried again. 40 to 200 headers 0.1 s apart
  made 6 to 10 looks of over a second, the longest 3.8 s, and up to 1.8 times
  the work of the receiver before ([SPEC.md](SPEC.md) §20.9.2). Received audio
  waits meanwhile and carrier sense reads the channel busy
  ([SECURITY.md](../SECURITY.md)).
- **One look can cost up to three times the audio it is given**, more when it
  goes back over audio already read, as below, and one more
  filter run and demodulation for each frame, five at the most, whose header
  it has read and whose body it has heard. 72 s of audio made to be read that
  often took 2.1 s on an Apple M4 Pro. One call to the receiver can make
  several looks, and carrier sense is brought up to date when the call
  returns: looks at one burst that delivers nothing, or at one part of it that
  settles by itself, read about three times that audio and 30 s more at the
  most between them, and a look at a burst still arriving comes on top, with
  30 s of its own. The longest 100 ms call made that way took 2.3 s.
- **The noise floor moves at a slightly different pace in small calls and
  much slower in long ones.** On a quiet channel it is looked at 14.7 % more
  often in calls of 256 samples and 8.7 % more in 1024 than in 4800, and it is
  half-way up an 8 dB rise after 2.75, 3.11 and 3.40 s. In calls of one second
  the same rise takes 17.0 s. Two tests in `phy/ofdm/chunkfloor_test.go` end
  in a skip that gives the figures on every run.
- **Two frames that collide do not always leave the same survivor.** A
  13-octet QPSK-1/2 frame 3 dB over the body of a 440-octet BPSK-1/2 frame
  now sometimes comes out in its place, in 8 of 18 placements, where the long
  one always did.
- **Two stations' frames that arrive whole in one piece of audio can be lost
  to each other**, because one look takes one frequency offset for all of it.
  Of 900 random mixes with offsets of up to 20 Hz and clocks up to 1800 ppm
  out, handed over in one call, 1639 of 2281 whole frames were delivered, and
  2209 of them in 100 ms chunks.
- **What a call holds decides two losses that a station does not meet.** The
  capture backends deliver 100 ms at a time. A program that hands a whole
  recording to the receiver in one call can lose every frame under
  open-squelch hiss (0 of 18, and 18 of 18 in periods of up to a second), and
  a quiet frame more than 6 dB under a louder one that follows it (20 of 40).
  Both are short of [SPEC.md](SPEC.md) §20.9.1 item 5, and §20.9.2 says so.
- **When the noise floor follows a louder channel depends on how the audio is
  sliced into calls**, and on where the ends of frames fall against the looks.
  This is the floor the receiver's level gate stands on. It follows after five
  seconds of looks with nothing quiet in them, and a frame that is still
  arriving sets that count back to zero: one whose header has been read and
  whose body is heard, or was so within the last half second. Whether a look
  finds one depends on the slicing. Of 144 frames, one a second, 10 dB over
  synthesised hiss that began after 4 s of silence, 98cadca delivered:

  | samples a call | `anyradio` | `dataport` | `dataport-wide` |
  |---|---|---|---|
  | 256 | 144 | 144 | 104 |
  | 1024 | 144 | 144 | 144 |
  | 4800 (100 ms) | 144 | 107 | 106 |
  | 9600 | 111 | 112 | 112 |

  Where all 144 came out the floor had not followed the hiss in the 150 s of
  the scene, and where fewer did, it had. That is timing and not the profile:
  with a frame every 10 s all three delivered 11 of 24, in calls of 256, 1024
  and 4800 samples alike. The counts move by a few frames with the alignment
  (on the commit before the receiver join, 8403a87, `dataport` gave 104 to 107
  in calls of 4800 over three alignments), and that the arriving frame is the
  cause was shown there, by taking its part out: every cell then lost frames.
  It changes delivery only for frames under the gate's limit, about 12 to 13 dB
  over noise that goes on between and under the frames
  ([HARDWARE.md](HARDWARE.md), `phy/ofdm/sensitivity_test.go`). A receiver that
  had learned its floor from the hiss, in calls of 4800, delivered 0 of 238 at
  10 dB on every profile. An FM carrier quiets the hiss instead of adding to
  it, and with that in the scene, by 3 to 26 dB, every frame at 10 dB was
  delivered on every profile, whether silence or hiss was heard first. It too
  is short of §20.9.1 item 5, and no test records the part an arriving frame
  has in it.
- **With quieting as shallow as 9 to 11 dB the floor can settle on the
  quieted carrier** instead of the hiss. With silence heard first and frames
  level with the hiss, `dataport` and `dataport-wide` delivered 50 or 51 of
  117; at 12 dB of quieting 3 and 5 of 117 were lost, and at 13 dB none.
  `anyradio` lost none. A receiver that had learned its floor from the hiss
  delivered 119 of 119 on every profile at each step from 9 to 14 dB. The
  shallowest quieting recorded from the air in the code's comments is 13 dB.
  The counts are of 98cadca; the cause was traced in one case only,
  `dataport` at 9 dB, on the commit before the receiver join (8403a87). This
  scene and the one in the entry before it are not in the repository.

### The transmitter and the release

- **No code recovers from a panic.** If a panic in any goroutine but the
  transmitting one ends the process while it is keyed, nothing is left to
  unkey the radio, and depending on the interface the transmitter can stay
  keyed. The radio's own time-out timer is the backstop
  ([SECURITY.md](../SECURITY.md)).
- **`SHA256SUMS` is not signed**, and the macOS binaries are neither signed by
  Apple nor notarised ([RELEASING.md](RELEASING.md)).

## Not yet measured

- **The released code on the air, or on the cabled bench.** Every on-air
  figure is of an earlier commit.
- **The released code's processor cost**, on any machine, with `sterna bench`.
- **Any client but Pat.** Pat has carried a Winlink message with an attachment,
  Pat to Pat over two radios, delivered byte-exact; Winlink Express, BPQ32 and
  VarAC have not been tried ([TNC.md](TNC.md)).
- **`dataport-wide` on the air.** It has been measured in the simulator and
  over the bench pair's cable, standing in for a data port, and not yet over
  the air ([HARDWARE.md](HARDWARE.md)).
- **Datagrams, the KISS port and `sterna-chat`** outside the simulated cable,
  and the KISS port with any real KISS program.
- **Linux's choice of interface with several plugged in.** With none named,
  it has been tried on the two stations, each with one interface, and with
  several only on synthetic card lists. A card that cannot do S16_LE could
  not be tried on this bench.
- **More than one pair of stations.** Nothing here has been on the air at
  scale.
- **A Raspberry Pi.**
- **A relayed session.** It needs a third station; in-process tests cover the
  relay until then.
- **Releasing a transmitter that has dropped off USB**, on a real interface.
  It was shown with stand-ins ([SECURITY.md](../SECURITY.md)).
- **Windows**, beyond vet and a build.

## How to retake this inventory

From a checkout at the commit to be measured, with `debug/` in it:

```bash
git ls-files '*.go' | xargs wc -l | awk '$2 != "total" { d = $2; sub("/[^/]*$", "", d); s[d]; if ($2 ~ /_test\.go$/) t[d] += $1; else p[d] += $1 } END { for (d in s) print d, p[d]+0, t[d]+0 }' | sort
git ls-files '*.go' | grep -v '_test\.go$' | xargs cat | wc -l ; git ls-files '*_test.go' | xargs cat | wc -l
grep -rn 'TODO\|FIXME\|XXX\|HACK' --include=*.go . | grep -v _test | wc -l
cat go.mod
git ls-files -z -- '*.go' | xargs -0 gofmt -l
go vet ./... ; GOOS=linux go vet ./... ; GOOS=windows go vet ./...
go test -count=1 -timeout 60m -cover ./...
go test -race -count=1 -timeout 60m ./...
LINK_SOAK=1 go test -count=1 -timeout 30m -v ./internal/link/
sterna bench -save=false
sterna eval -check
sterna eval -profile dataport -check
```

gofmt runs over the tracked files, as the pre-push hook runs it, and must
print nothing. The on-air runs need two stations; see
[On the air](#on-the-air-2026-11-05) and [TESTING.md](TESTING.md). Each
hardware check needs one; see
[Hardware checks](#hardware-checks-2026-11-05).

## What stands between here and a public release

Every open item is the maintainer's, and none of those is done by an
automated session. Two that stood here are settled: the name is sterna, and it
is kept (the repository, the module path, the binary and the macOS bundle
identifier already carry it); and the copyright holder is The Sterna authors,
named in the README's licence section and in `SPEC.md` §2. `LICENSE` is the
Apache-2.0 text as published and names nobody, and there is no `NOTICE` file.

1. **Get the alpha's commits onto `main`.** They are authored and committed
   by Sterna Bot, carry no `Signed-off-by` and need none: they reach `main`
   through a pull request the maintainer merges
   ([RELEASING.md](RELEASING.md#before-tagging), step 2). The alpha is not
   tagged.
2. **The first hosted CI run since 2026-08-07, Windows included.** That pull
   request runs `CI`, `Lint`, `Vulnerabilities` and `Licenses` (step 4), which
   have all changed since then. It is the first time this code's tests run on
   Windows, and the first check of the Windows legs' shell
   (Git Bash's gawk, the summary file's path, scripts checked out with LF
   endings through the root `.gitattributes`) and of the skipped-tests list on
   the summary page. Note how long `phy/ofdm` and `internal/link` take under
   `-race`, and raise the 60-minute timeout if either is near it: `phy/ofdm`
   took 1042 s, more than 17 minutes, on a 12-core Apple M4 Pro with other
   jobs running, and a hosted runner is slower per core. The `dco` job still
   has to meet a real Dependabot pull request.
3. **The local gate under `-race` and the `LINK_SOAK` contracts, on the
   commit to be tagged** (steps 3 and 5). Both passed on 98cadca, above, the
   contracts run by themselves and not with the whole package. The link layer
   and the receiver have changed since.
4. **The dry run of `release.yml`** on a throwaway tag, while the repository
   is still private. The workflow has never run, so its publish path — the
   artifact download, the archives, the checksums and the release action — is
   untested ([RELEASING.md](RELEASING.md#the-dry-run)).
5. **A run on the two stations.** The first contact of the released code over
   real radios, with the same build at both ends
   ([FIELD-TEST.md](FIELD-TEST.md)). Whether the alpha waits for it is the
   maintainer's to say.
6. **The similarity scan** that [`AI_POLICY.md`](../AI_POLICY.md) requires
   before the first public release. Done on 2027-01-01; no copied code was
   found, and the result is recorded there with what such a scan cannot see.
7. **What BPQ32 and the Winlink CMS record a sterna session as.** Unverified;
   until it has been checked, no gateway should rely on sterna for Winlink
   traffic, and none may be listed under a VARA mode
   ([TNC.md](TNC.md#what-a-gateway-reports-upstream)).
8. **The rest of the going-public list** in
   [RELEASING.md](RELEASING.md#going-public): switch on private vulnerability
   reporting, require a pull request for `main`, and make `CI`, `Lint` and the
   DCO check required for it.
9. **Decisions still open:**
   - What `D_step` should be, and the open questions of `SPEC.md` Appendix B.
   - Whether a call should be answered only by the station called
     ([SPEC.md](SPEC.md) §30.4.2 takes a CONNACK that cites the call from any
     source).
   - Whether a general call should be refused during a session, as a datagram
     is, and which form of the `CQFRAME` line to send a host
     ([TNC.md](TNC.md#the-general-call)).
   - Whether a refusal goes on identifying as it does: in one transmission
     with the CONNACK last, or with the CONNACK first and the identification
     after it where the two cannot share one.
   - Whether a release carries `sterna-chat`, and whether the program stays in
     this repository under that name ([CHAT.md](CHAT.md#not-settled)).
   - Whether a station with no client should refuse calls
     ([TNC.md](TNC.md#the-data-socket)).
   - Whether to accept the improved points of `sterna eval` into the two
     baselines.
   - Whether to keep a departed client's callsign until its session's teardown
     has returned, so that the DISC and the closing identification go out
     under the callsign the session ran under, or to revert that
     ([TNC.md](TNC.md#robustness)). It was made in the commit "tnc: keep a
     departed client's callsign through its session's teardown", and extended
     to a call still in flight in "tnc: keep a departed client's callsign
     until its withdrawn call returns".
   - Whether to sign `SHA256SUMS`, before the first stable release.
