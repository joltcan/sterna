# Testing

Six layers, each able to see something the one below it cannot, and each blind
to something the one above it catches. The value of the arrangement is knowing
which layer a failure belongs to before spending an evening in the wrong one.

| layer | what it proves | what it cannot see |
|---|---|---|
| **the interface** | **that audio and PTT physically work, in both directions** | **nothing above it — but it is the layer everything else assumes** |
| package tests | logic, encodings, refusals | anything about time or hardware |
| `internal/link` | two full stations over a simulated cable, in real time | a real converter, a real radio |
| `sterna eval` | the waveform against a deterministic channel, seed by seed | whatever the channel model does not model |
| `contrib/*.sh` | two machines, two sound cards, real audio | a real transmitter and a real path |
| on air | everything | nothing — but it is the slowest and least repeatable |

**The first row was not here, and its absence cost a day.** Every other row is
a layer of the software, so a reader working down this table could never land
on "the interface has failed" — and on 2026-09-05 one had. A reader in trouble
starts at the top of this table, which is why the hardware belongs there.

Two rules govern all six, both at the bottom and both paid for:
[suspect the hardware first](#when-the-numbers-stop-making-sense-suspect-the-hardware-first),
and [never sleep for a guess](#the-one-rule).

## Running the suite

```bash
make check
```

gofmt, `go vet`, `go test ./...` — the same three checks `.githooks/pre-push`
runs. The hook additionally refuses a commit with no person's `Signed-off-by`
(a bot's does not count, and a commit that carries one is refused), so a clean
`make check` is necessary for a push to succeed but not sufficient. The one
commit it passes unsigned is one that Sterna Bot both authored and committed,
which reaches `main` through a pull request the maintainer merges; see the DCO
rules in `AI_POLICY.md`. The hook checks only the commits that no branch of
any remote has, as of the last fetch, whether the push is of
a new branch, of one already there, or of a tag. So a branch that was pushed
before and then takes in a newer `main`, by rebase or by merge, is not
refused over `main`'s own commits, the unsigned commit that merging a pull
request makes among them (`contrib/hook_test.go` plays that through against
a remote in a temporary directory). A merge commit the push itself brings is
checked, which the `dco` job skips. Install the hook once per clone:

```bash
git config core.hooksPath .githooks
```

The hook deliberately runs only the fast checks. The race detector and the
cross-build matrix belong in CI, where waiting a minute costs nothing and does
not train you to reach for `--no-verify`.

**Before handing work back, also run the race detector.** `internal/link` is
where it earns its keep: that harness runs two complete stations concurrently,
at real time, through the shipping code paths with no test fences around them.

```bash
go test -race -timeout 60m ./...
```

`-timeout 60m` is not decoration. `go test` defaults to ten minutes, which is
a hang detector, and under the race detector `phy/ofdm` alone is past it: it
took 1042 s on a 12-core M4 Pro laptop on 2026-12-29 with the recordings
present and other jobs running (on 2026-11-05 it took 511 s with none and
522 s at that day's release candidate), and a hosted CI runner is slower per
core. The default would end the run with a panic about a timeout that says nothing
about the code. CI and the release gate pass the same flag.

**In a hurry**, `-short` skips the tests that build the binary or push minutes
of audio through a demodulator:

```bash
go test -short ./...
```

Use it while iterating, never as the last word. Several of the things it skips
— clock drift, turnaround, floor tracking — are precisely the ones that have
gone wrong on real hardware.

### Sweeps, off by default

Some tests are parameter searches rather than assertions: they take minutes,
print a table, and are read by a person. They are gated on an environment
variable so a normal run never pays for them.

| variable | what it sweeps |
|---|---|
| `LINK_COLLISION_MEASURE` | not a sweep but a measurement, in `internal/link`: two stations at the shipped defaults sending at the same instant, one line a run (`TestCollisionAtShippedDefaults` has the fields; `LINK_COLLISION_TXDELAY` changes the TX delay, `LINK_COLLISION_STAGGER` releases one station's send that much after the other's, `LINK_COLLISION_TXDELAY_B` changes one station's TX delay alone, `LINK_COLLISION_CHUNKS_A` makes one station's send that many frames to the other's one and `LINK_COLLISION_LOGDIR` keeps each run's station log) |
| `STERNA_ADAPT_SWEEP` | rate adaptation across SNR, in `internal/link` |
| `STERNA_BURSTPAIR` | how often a frame is decoded behind another frame of the same transmission against the same frame behind silence, on fading paths, in `phy/ofdm`. The value names the fades, `hz:depth,hz:depth` (`3:0.99,1:0.9`); `STERNA_BURSTPAIR_CHUNK`, `_SEEDS` and `_SNR` change the samples a chunk, the number of seeds and the noise (`TestBurstPair` has the details; minutes) |
| `STERNA_CALIBRATE` | microphone-path levels, in `phy/ofdm` |
| `STERNA_CALLRUNG_AB`, `_CAL` | a call, in `internal/link`. `_AB=1` makes one call between two stations at the shipped defaults and moves a short transfer, in real time, and prints one JSON line: the rung of every frame of the call, whether and when it connected, what the answering station decoded and sent, and the transfer (`callrung_ab_test.go` has the paths and scenarios; run it one process at a time, from the two trees being compared). `_CAL=points`, `humseeds` or `share` prints an offline table of how often a CONNECT is decoded at the two bottom rungs, alone and behind an identification, and `_CAL=cliff` the same under noise from -6 dB down to where nothing decodes, on both profiles (`callrung_cal_test.go` has the tables of 2026-12-27 and 2026-12-28). `STERNA_CALLRUNG_SNR_BACK` gives the `_AB` noise path a different noise on the way back |
| `STERNA_CEILING_SWEEP` | the highest mode a given channel will carry |
| `STERNA_ERRORFLOOR` | error floors the waveform ratchet's sample is too small to see, in `phy/ofdm`: the ratchet's own frames, 200 a point instead of 20, at QAM16-3/4 and both QAM64 modes (see below) |
| `STERNA_FIRSTRUNG_CAL`, `_AB` | the first data rung, in `internal/link` (`firstrung_ab_test.go`). `_CAL=1` calibrates the two one-way paths the comparison runs on, offline: frames decoded per rung at each clip level (`_CLIPS=0.2,0.17`, a comma-separated list; `_PAIRS`, frame pairs per seed, default 10). `_AB=1` moves one transfer in real time and prints one `FIRSTRUNG-AB` line of JSON, to be run alternately from two trees: `_PATH` is required (`gm`, `mg` or `clean`), and `_CEIL` (default `QAM16-3/4`), `_BYTES` (2000), `_SEED` (1), `_WARM=1` (score the second of two transfers between the same stations) and `_ARM` (a label copied into the result) are optional |
| `STERNA_LONGESTCALL` | how long the receiver's longest single call takes, in `phy/ofdm`: two recordings from `debug/` in 100 ms chunks on each profile, the best of five (`TestLongestCallOverTheRecordings`). It times the machine as much as the code, so compare two trees by running them alternately |
| `STERNA_LONGPERIOD` | the rest of a test every run takes part of, in `phy/ofdm`: keyups heard over open-squelch hiss, delivered in periods from 256 samples to one second and in one call, at three alignments (`TestKeyupsOverOpenSquelchDecodeTheSameInLongPeriods` has the counts). A plain run takes the frames 22 dB under the hiss at 100 ms, 400 ms, one second and one call; this adds the shorter periods and the frames level with the hiss, 35 s. Either way it ends in a skip that names the one cell that still loses frames, a receiver handed its first hiss and three keyups in one call |
| `STERNA_MICWIDE` | the wide microphone profile |
| `STERNA_POLLRUNG_AB`, `_SWEEP`, `_RESULTS` | the poll-one-rung-down comparison and its impairment search, in `internal/link` (the header of `pollrung_ab_test.go` has the rest) |
| `STERNA_SENSITIVITY_SWEEP` | each profile's sensitivity floor, in `phy/ofdm` (`=squelched` with the squelch closed between frames, `=padded` for the old harness) |
| `STERNA_SHORTGAP` | not a sweep but a known failure kept runnable, in `phy/ofdm`: full-size BPSK-1/2 frames 1 to 3 ms apart through a flat path, twenty seeds a cell (`TestShortGapsOnAFlatPathLoseTheLastFrames` has the counts) |
| `STERNA_WHERE` | where the turnaround time is actually spent |

```bash
STERNA_WHERE=1 go test ./internal/link/ -run Where -v
```

**What twenty frames a point cannot see.** `sterna eval -check` (The waveform
ratchet, below) sends four frames in each of five seeds at every point and
compares the *median* seed. That is the right design for noticing a point that
moved, and it is blind to an error floor, a mode that loses a few frames in a
hundred however strong the signal:

- Twenty clean frames are what a mode with a 10 % frame error rate produces
  one time in eight (0.9^20 = 0.12). Twenty of twenty only says the rate is
  under about 14 % (0.86^20 = 0.05); forty of forty, under about 7 %.
- The median hides more than the count does. A point reads 1.00 whenever three
  of the five seeds deliver four of four, which a mode losing 11 % of its
  frames does 73 times in 100.
- More seeds do not fix it. `-seeds 50` is two hundred frames and still
  reports the median seed, which is 1.00 for any error rate under about 16 %.

This has happened: in the mode screen of 2026-08-07, QAM64-1/2 on one arm read
40 of 40 and was 11 % at 200 trials, flat against signal-to-noise ratio. So a
1.00 from the ratchet, or a ten-of-ten bench bar, is evidence that a mode
works and not that it is clean, and a mode whose way of failing is a floor
needs a count. `STERNA_ERRORFLOOR=1` takes one: the ratchet's own frames,
fifty seeds of four, the mean with a 95 % interval, at 18, 25 and 40 dB.

```bash
STERNA_ERRORFLOOR=1 go test ./phy/ofdm/ -run ErrorFloor -v
```

Measured 2026-12-27: on the ratchet's flat channel, and on the same channel
with a microphone path's 300 and 3000 Hz edges, the anyradio profile lost no
frame of 200 at any of the three modes, which puts each floor under 1.5 %. The
dataport profile through that microphone path lost 10 of 200 at QAM64-3/4 at
all three signal-to-noise ratios, 5 % (2 to 8), with 40 or 41 of the 50 seeds
perfect: a floor the ratchet would read as 1.00 if it measured that path,
which it does not (its channel has no band edges, and there nothing was lost).
The 11 % of 2026-08-07 was not reproduced on any of the three paths; the
note on that screen does not say which arm it was. Zero lost of 200 is
still only "under 1.5 %"; a floor of one in a thousand needs three thousand
frames.

### Contracts that wait out real timers

Three tests in `internal/link` are assertions, not sweeps, and are off by
default only because of how long they take. They are the three that call
`soakOnly`, and `LINK_SOAK=1` runs them:

| test | what it holds |
|---|---|
| `TestCarrierSenseGiveUpTearsTheSessionDown` | a send that fails because carrier sense gave up tears the session down, the station then goes quiet, and the pair can reconnect once the interference clears: the "zombie session" |
| `TestTornDownSessionStopsBeaconing` | a healthy connected pair beacons identification, and after teardown neither station keeps keying it into a dead link |
| `TestLongFramesSurviveClockWander` | a transfer long enough to sweep the whole 45 s period of the bench pair's measured clock wander (±700 ppm each, in antiphase) completes with long frames |

They wait out timers built for a real channel (30 s of carrier sense, a 30 s
identification tick) and a measured physical period, so they take about three
and a half minutes without `-race`. They are in no default run, so **run them
before tagging a release**, with `-v`, and read the result as a failure if any
of the three reports SKIP. A slow machine skips a real-time test rather than
failing it (see below), and a skip is not a pass.

```bash
LINK_SOAK=1 go test -count=1 -v -timeout 30m -run '^(TestCarrierSenseGiveUpTearsTheSessionDown|TestTornDownSessionStopsBeaconing|TestLongFramesSurviveClockWander)$' ./internal/link
```

`grep -n 'soakOnly(t' internal/link/*_test.go` lists them. Step 5 of
[RELEASING.md](RELEASING.md) runs the whole package with the variable set,
and the same `-timeout 30m`.

### CI

`.github/workflows/ci.yml` runs on every pull request, on every push to
`main`, and when dispatched by hand (`workflow_dispatch`). A push to any other
branch runs nothing: until its pull request is opened, `make check` and the
pre-push hook are the only checks a change meets, and they are the
contributor's own. The workflow was manual-only until the project was made
ready to go public, because on a private repository the matrix bills macOS at
ten times and Windows at twice the Linux rate and the free minutes are few.
`lint.yml`, `licenses.yml` and
`vuln.yml` have the same triggers, and `vuln.yml` also runs weekly.

It builds, vets and runs `go test -race -timeout 60m` on Linux, macOS and
Windows against both Go 1.23 (the floor in `go.mod`) and current, runs
`phy/ofdm` once more on Linux without the race detector (the counts over many
alignments that skip under it, the frames under open-squelch hiss among them,
would otherwise be asserted by no run of the workflow), then cross-builds with `CGO_ENABLED=0` — which is a project constraint rather than
a convenience, since a static binary is what makes deploying to a Raspberry Pi
a single file copy. Four of those builds (linux amd64, arm64 and armv7, and
windows amd64) are kept as downloadable artifacts; a fifth, darwin arm64, only
proves that the cgo-less macOS fallback still compiles, and keeps nothing,
because the macOS release binaries are native CoreAudio (cgo) builds that the
release workflow makes on a Mac. A separate `dco` job checks that every commit
carries a person's `Signed-off-by` (a bot's, Dependabot's or Sterna Bot's, does
not count, nor may one stay on a commit beside a person's), other than a commit
whose author and committer are both Sterna Bot, which needs none when the pull
request comes from a branch of this repository and is checked like anyone's
when it comes from a fork. That is the
same DCO check the pre-push hook makes locally, except that the job skips merge
commits and the hook does not, and that the hook cannot tell a fork and passes
the bot's identity wherever the push is headed. On a pull request it checks the commits its
head has that its base branch does not; dispatched by hand on a branch, what that
branch has that `main` does not. The job runs on every pull request and when
CI is dispatched, but never on a push. The race run goes through
`.github/scripts/go-test.sh`, so the log ends with a list of the skipped tests
and why (next section). The release workflow gates a tag on a race run of its
own, through the same script with the same timeout, but narrower: Linux only,
on the newest Go only, not on the 1.23 floor and not on macOS or Windows. See
[RELEASING.md](RELEASING.md) for the procedure.

**A green CI run proves less than a local run does.** It has none of the
recordings, so the tests that pin on-air regressions skip, and it runs under
the race detector, which skips a few measurements and thins the repeated cases.
The next section lists exactly what.

### What a fresh clone and CI do not run

A clone has no `debug/` and a runner has none either, and without `-v`
`go test` prints only `ok` for a package, so none of the following reaches a
log unless somebody asks. CI and the release gate ask: they run `go test`
through `.github/scripts/go-test.sh`, which adds `-v`, leaves everything
`go test` prints in the log, and ends it (and the run's summary page) with
every skipped test and its reason. The exit status is `go test`'s whatever
the list finds. To see the same list locally:

```bash
bash .github/scripts/go-test.sh ./...
```

or, for the bare lines without their reasons,
`go test -v ./... 2>&1 | grep -- '--- SKIP'`.

On a clone with no recordings, no `-short` and no environment variables,
63 of the 2172 tests skip, subtests counted (measured 2026-12-29 on
darwin/arm64; it was 39 of 1070 on 2026-11-14):

- **The capture tests: 27** (7 in `cmd/sterna`, 1 in `internal/hum`, 7 in
  `internal/radio`, 12 in `phy/ofdm`). Every test that reads a recording skips
  when it is absent, with the reason `recording not in this checkout`. They
  are the on-air regressions: the 2026-09-25 scan losses, carrier sense at
  hiss level, a foreign profile's header being named, the held-peak level,
  the clock wander measured on the bench, the hum comb, and what `sterna
  levels` reads at a far station's keyup and at the start of a recording
  that sits on a DC offset. See [Recordings](#recordings).
  `TestHumMeterOnRecordings` skips when it finds none of its six; it used to
  pass having read nothing.
- **The opt-in ones: 29** (1 in `cmd/sterna`, 1 in `internal/audio`, 1 in
  `internal/hum`, 16 in `internal/link`, 3 in `internal/radio`, 7 in
  `phy/ofdm`): 26 sweeps and measurements, those in the table above and a few
  that read a recording or a device named in a variable their skip gives, and
  the 3 `LINK_SOAK` contracts, which are assertions and not measurements.
- **Two that wait on a maintainer decision**: `TestDStepCalibration` in
  `internal/path`, about the provisional `D_step` (see the comment on it and
  in `path.go`), and `TestACallIsNotAnsweredByAnotherStationsConnack` in
  `internal/arq`, about whether a call should take an answer from a station
  other than the one called.
- **Five known faults of the receiver**, in `phy/ofdm`: four tests that run and
  end in a skip giving their counts when the fault shows, and the one behind
  `STERNA_SHORTGAP`.

Beyond those:

- **Under `-race`**, measurements whose bar is a count over a whole
  sample skip, 18 in `phy/ofdm` on 2026-12-29 (among them the excision tests,
  the inter-frame gap, two clock-wander recordings, and the frames under hiss
  or beside a click in `underhiss_test.go`, `settledhiss_test.go` and
  `cfolevel_test.go`), and `sweep(n)` in `phy/ofdm` runs only the first two of
  a sweep's cases. The detector has nothing to find in code that starts no
  goroutines, so the repeats bought it nothing; the plain run still does every
  case. The tests that do run concurrently run whole.
- **On a machine too slow for real time.** `internal/link` runs two stations
  against the wall clock. `requireRealtime` skips a test whose frames this
  machine cannot decode inside the cable's buffer, and `voidIfStarved` skips a
  failed transfer that lost audio to CPU contention. A skip there says the run
  was inadmissible, never that the link works.

## The waveform ratchet

`sterna eval` measures the OFDM waveform against `channel`'s deterministic
model and compares the result to a recorded baseline.

```bash
sterna eval                 # measure and print
sterna eval -check          # fail if anything regressed against the baseline
sterna eval -accept -note "what I was trying"   # record a new baseline
sterna eval -profile dataport -check            # the same, for another profile
```

It is **a ratchet, not a target**. There is no fixed performance figure to hit
— the waveform is expected to change — so the rule that can be enforced is the
weaker and more useful one: nothing gets worse without somebody saying out
loud that it should.

Each point runs across several seeds (`-seeds`, default 5) and the **median**
is compared, so seed noise cannot trip it. That design is a direct response to
a day spent making changes on one measurement each, against a path whose
run-to-run spread covered the entire range of results, and retracting several
conclusions the same evening. A 1.00 here is the median seed of five and
cannot show an error floor; see [What twenty frames a point cannot
see](#sweeps-off-by-default) under the sweep table.

Each profile has its own baseline, because a grid measured over one set of
carriers says nothing about another: `eval/baselines.json` for the default
profile, `eval/baselines-PROFILE.json` for any other, the one `-profile`
names. `-check` against a profile with no baseline fails and says which
`-accept` would record one. The two in the tree, `eval/baselines.json` and
`eval/baselines-dataport.json`, are committed — they *are* the ratchet.
`eval/results/` is gitignored: each run's output is an artefact, not a
record. Nothing runs `-check` for you: the hook, `make check` and CI do not.

Deliberately offline. No sound card, no radio, no transmitter — this is the
measurement an autonomous session may take on its own. The on-air ones are the
maintainer's.

## The simulated cable

`internal/link` joins two complete stations — modem, radio, ARQ — with a
simulated audio cable, in one process, at real time. It is the in-process
descendant of `contrib/xfer-link.sh` and exists because the bench produced
four classes of failure that were miserable to reproduce at a desk:

1. **Acknowledgements lost at rapid turnaround** — audio recorded during our
   own transmission delivered after unkey, into a freshly reset demodulator.
2. **A silently dead transmit path** — the far station keys and "replies" and
   nothing arrives. The datum is a capture level that never leaves the floor.
3. **Zombie sessions** — carrier sense exhausted by local interference tears
   the session down on one side only.
4. **Long frames against real converter clocks** — the static offset and slow
   wander measured on the bench pair.

The cable paces itself against the wall clock, because every timer in `radio`
and `arq` measures true airtime only if cable time is real time. Determinism
is bought where it is cheap (seeded noise, per-chunk clock models) and fidelity
where it is dear (real time, real concurrency).

The cable is fully self-tested before any station touches it. Three multi-hour
hunts in this project were harness faults rather than modem faults, and a
harness that can lie is worse than no harness.

`Cable.SaveEvidence(dir)` writes four WAVs — each end's transmit timeline and
each end's capture — which is what splits a loss in two. A frame that decodes
from the capture but was not delivered live indicts the capture path; one that
does not decode indicts the waveform or the levels. It never replaces a
recording already in `dir`: the call fails and leaves the directory as it
was. A link test that fails saves them into a directory of its own,
`debug/link/TEST/UTCSTAMP-PID` in the checkout, or under `LINK_EVIDENCE_DIR`
when that is set, with `stations.log` beside the WAVs: what both stations
said at debug level. `LINK_KEEP_WAV=1` keeps the same from a run that passes.

**`SNRdB: 0` is not a channel at 0 dB.** `channel.Config`'s zero value is a
perfect wire, so a test that asks for 0 dB gets no added noise and every mode
carries outright. The rate-control tests that claim to walk down from a ceiling
the channel cannot carry sat on exactly that, passing or skipping having walked
nowhere. They now run where the rung data opens at cannot be carried (-3 dB
for a QAM16-3/4 ceiling, 1 dB for QAM64-3/4, whose data opens at QAM16-3/4
since 2026-12-10) and **fail** if the caller never went below it. For a channel that really is at about 0 dB, ask for a small non-zero
value.

**`PassbandTiltDB` and `PassbandLowHz` overlap, so say which one is doing the
work.** Both act at the bottom carriers, the ones that decide how far up
the rate ladder a path goes. In the mode screen of
2026-08-07 (not re-measured since) a microphone path cost the 375 Hz carrier
9.85 dB of MER with no tilt set and 4.95 dB with `PassbandTiltDB: 6`: with
the tilt on, the same path read as half the effect. To measure what a band
edge costs, leave the tilt at zero. To model a path that has both, set both,
and run each alone as well so the result can name each one's share. The
comment on `PassbandLowHz` in `channel/channel.go` has the rest.

## The bench: two machines, two sound cards

Five scripts, in the order you should reach for them. They carry no hosts or
callsigns of their own: each reads `~/.config/sterna/bench.env` (or the file
`STERNA_BENCH_ENV` names) if it exists, and stops at the start, saying what it
wants, when a variable it needs is unset.
[`contrib/bench.env.example`](../contrib/bench.env.example) documents every
variable and which script reads it. The callsigns are required because every
`sterna tx` and `sterna run` a harness starts identifies with one on the air:
`A_CALL` and `B_CALL` for `linkcheck.sh` (with `A_SSH` and `B_SSH`) and
`link-asymmetry.sh`, and, given on the command line for each run because they
name a role rather than a station, `TXCALL` for `bench-link.sh` and
`txdelay-sweep.sh` and `RXCALL` and `TXCALL` for `xfer-link.sh`.

**`contrib/linkcheck.sh` — first, always.** Five frames each way on the
`fsk1200` bring-up waveform. That waveform has no mode ladder, no rate control
and no ARQ, so a failure here is the audio path, the PTT wiring or the radios,
and *cannot* be the protocol. It appends to `~/.sterna-linkcheck.tsv`, so
"worse than yesterday" is a fact rather than an impression.

Run it whenever a link misbehaves **before forming any theory about the
modem**, before and after touching audio, PTT, levels or a radio's settings,
and after any reboot — stored mixer state does not reliably come back the way
it went down.

**`contrib/bench-link.sh` — frame counting.** One station transmits N times,
the other counts. Waits for conditions rather than sleeping for guesses, and
refuses to print a number when a precondition fails.

**`contrib/xfer-link.sh` — an actual session.** A frame count is not a
session. A transfer adds rapid turnaround, where each station transmits, stops,
and must decode the other's reply within an acknowledgement timeout. An
800-byte file that moved 537 bytes and then dropped the link was invisible to a
frame count, because every frame it *did* send arrived.

Direction matters and is why the hosts are named separately: OFDM demodulation
costs several times what `fsk1200` does, so the receiving station is the one
that has to keep up. Run it both ways before concluding anything.

**`contrib/link-asymmetry.sh` — both directions, interleaved.** A link drifts:
radios warm, batteries sag, somebody walks between the antennas. Measuring A
then B attributes that drift to the direction; measuring A B A B A B does not.
It defaults to 20 frames per cell over three rounds and prints the per-round
spread, so the reader can see the noise instead of taking a mean on trust.

It exists because a sweep of transmit drive once read "−4 dB is best" from
8/10 against 5/10, the setting was applied, the link collapsed to 0/10 — and
the same setting scored 7/20 twenty minutes later. The variance between
identical runs was as large as the effect being measured.

**`contrib/txdelay-sweep.sh` — the cliff, not the setting.** It sweeps
`-txdelay` and counts one-way frames at each value, which finds the delay below
which the preamble is clipped and frames vanish silently. A one-way count has
no turnaround in it, so it cannot choose a working value: that is
`xfer-link.sh`'s job. Every frame of a cell is scored. `tx` sends the station's
identification in the first and last keyups, always behind the test frame in
the same keyup and never ahead of it, so frame 1 meets the clipped front like
every other frame; an identification ahead of it would have sheltered it and
made every delay look safer than it is.

## Recordings

`sterna rx -record` writes what arrived, and a recording can be re-analysed
indefinitely where a remembered impression cannot. The archive lives in
`debug/`, which is **gitignored** — the larger files run to tens of megabytes
and the archive is carried by hand.

```bash
sterna rx -waveform ofdm -mode QAM16-1/2 -profile dataport -audio wav -in debug/<file>.wav
```

**`-profile dataport` is not optional on these files, and omitting it fails
silently.** They were captured on the dataport carrier profile; `sterna rx`
defaults to `anyradio`, and the two do not interoperate at all — a receiver on
the wrong profile cannot acquire the burst, let alone reach the header that
would tell it so. Without the flag every one of these files reports **zero
frames**, which looks exactly like a broken decoder. That cost a session on
2026-08-27.

The archive is not published: the files are on-air recordings, from about
130 KB to 23 MB, and they are carried by hand. Tests that read a capture skip
when it is absent (`recording not in this checkout`), so a fresh clone is green
without the archive. That green proves nothing about them: [what a fresh clone
and CI do not run](#what-a-fresh-clone-and-ci-do-not-run) lists them, and if
you change code they guard, say so in the pull request. The archive has its own
`debug/README.md` indexing the files; it travels with the archive and is not in
this repository either.

The recordings, by what they pin:

| tests in | what the recordings are of |
|---|---|
| `phy/ofdm` | the 2026-08-04 acknowledgement pair (one decodes, one never does); the August 2026 bench sessions (a long frame through clock wander, a 1000 ppm pacing, an acknowledgement session that would not decode); the 2026-09-25 and 09-26 scan, receive-step and post-keyup losses; the first keyup over hiss, 2026-09-28; `2048.wav`, 31 s of a waveform this receiver does not decode, for what a scan of it costs |
| `internal/radio` | carrier sense at hiss level (2026-09-28); the held peak and the keyup transients a dataport station hears; a foreign profile's short keyups, named from their header (2026-10-07) |
| `internal/hum` | six cuts: four from the stations that had the 50 Hz comb in their keyups, two from August with none |
| `cmd/sterna` | `sterna levels` on the air: the Digirig bench station hearing eight keyups of the far station (2026-11-05), the AIOC one hearing a five-second carrier with nothing on it (2026-10-06), and, from the rows above, carrier sense at hiss level and the two first keyups over hiss (2026-09-28); a 2000-byte transfer into the Digirig bench station with mains hum on the path into it (2026-11-02, `levels-frames-under-hum-20261102.wav`), whose frames the meter has to judge; and, off the air, the August acknowledgement session from the first row (2026-08-07), which sits on a DC offset that the meter has to read as rumble from its second reading |

### Diagnosing a hardware fault from a capture

**Point `sterna levels` at the recording.** It reads a file as readily as a
sound card, and it already knows how to name every fault below:

```bash
sterna levels -audio wav -in capture.wav -plain -detail -interval 1s
```

This is the single most useful thing in this document and it was learned the
long way. On 2026-09-05 two separate hardware faults were diagnosed by hand,
with ad-hoc scripts computing band energy and sample statistics, because the
meter could only be pointed at live hardware — it printed on a wall clock, so a
file streamed past and closed the device before the first reading. Every
verdict it needed was already written and simply unreachable from the one
artefact a fault leaves behind.

What it says, on the recordings that produced each. The rumble, CLIPPING and
`good — -26 dBFS` rows describe recordings of 2026-09-05 that are not in the
archive, so the meter as it now is has not read them:

| reading | fault |
|---|---|
| `rumble below band N dB` | a failing interface input: the radio's audio arriving as sub-audible wander, 89 % of it below 100 Hz where no carrier of ours sits. Said from the second reading running that shows it |
| `CLIPPING — turn down` | an interface overdriven by the radio's volume, samples pinned at full scale, preamble destroyed. It takes a millisecond of samples over −1 dBFS in one reading: one sample at the rail is what a radio's receive mute can end on |
| `good — -26 dBFS` | the station that decoded everything |
| `hiss down N dB — carrier?` | not a fault by itself: the far station keyed and nothing the meter made out on its carrier — or, for five seconds, a volume turned down |
| `hum: a 49.92 Hz mains comb (50 Hz grid) stands 27 dB over the noise …` | a 50 Hz comb under every far carrier, 2026-09-25 to 10-07: field pickup on one station's interface lead, plus a ground loop through its radio charger while it charged; the frames' in-band SNR 6.7-9.5 dB lower while it charged |

The hum line comes once at the end of the audio — a recording's end, or
Ctrl-C when live — judged on all of it. With `-detail` it also comes every
10 s of audio while a comb is heard, judged on the last minute, reading a file
as well as live, and once as `hum: none in the last 1m0s` when it goes, so
unplugging chargers one at a time shows the line change and then stop. Hum
shows only under a carrier — an open squelch's idle hiss buries it — so record
while the far station keys; a keyup with no audio is the surest reading,
because in a transfer only the quiet before and after each burst shows it. A
comb on neither mains grid is named as such (`hum: a 61.84 Hz comb, on neither
mains grid …`): a conventional generator's governor droops with load, one
maker's from 62.5 Hz at no load to 58.5 ± 1 at full, and a comb from 57.5 to
63.6 Hz is looked for (that maker's span, with a margin above it), or from 48
to 53 Hz (the same scaled to 50 Hz: an assumption, since no source here
covers a 50 Hz set). One carried on its even harmonics alone, as a
rectifier's ripple is, is not named off the grid: a vowel held steady near 98
to 126 Hz looks the same. No generator has been recorded here; that part is
measured on synthetic combs. Nothing else here names hum: the level is
healthy, and the reference-pair SNR falls without saying why.

A running station (`sterna run`) watches for the same comb on what its
receiver hears. It warns when a comb shows over the last minute, at most once
every 30 minutes of audio while it lasts, and logs at INFO, once after each
warning, when a minute with at least 5 s of far carrier showed none. A quiet
minute is no evidence either way, since hum shows only under a carrier. Audio
captured while it transmits is skipped, though the capture backlog still hands
over the last fraction of a second of each keyup after unkey. A host asks for
the same verdict with `PATH`, whose `PATH HUM` line stands from the minute that
showed the comb until a minute holding at least 5 s of far carrier shows none (see
[TNC.md](TNC.md#the-path-report-sterna-extension)). The station's
sound card is busy while it runs, so to follow the hum live, stop it and use
`sterna levels -detail`, or read a `-record` WAV with `sterna levels -audio
wav`.

The receiver also works around it. A frame whose header decoded and whose
payload did not is rebuilt from what did decode, the comb is fitted to what
the rebuild leaves of the audio, and the frame is demodulated again with the
comb taken out, up to three times while each pass saves another block. On 25
of the stations' recordings read at the anyradio profile that recovered 19 of
the 26 frames that had failed that way. The lead is still the fix: the retry
runs only where a frame has already failed, and the path report and probe
answers describe the path as it arrived, hum included.

**Record both ends.** In a session every station is a receiver — the sender has
to decode acknowledgements — so recording only the nominal receiver leaves the
more likely failure with no audio to examine. `contrib/xfer-link.sh` does this
automatically.

**Compare the two directions before blaming the modem.** Decoding each end's
capture of the *same* exchange is what exposed the fault: 12 frames one way
against 3 the other, on a link that had been read as a modem problem for hours.
A one-sided measurement cannot see an asymmetry, and an asymmetric link
produces symptoms that look like everything except what they are.

Three numbers separate a broken audio path from a quiet one, and the third is
the one that settles it:

- **Band share.** A healthy path's energy is in the audio band. A broken one's
  is under 100 Hz, where nothing is transmitted.
- **Peak against full scale.** Samples at 32767 are clipping, and no gain
  setting downstream can undo it.
- **Sample-to-sample change.** Real audio moves smoothly. A median change of
  *zero* with occasional huge jumps is a staircase — an open or intermittent
  connection, not a signal. That measurement is what condemned an interface
  whose level meter looked perfectly healthy.

## Measuring what the capture chain loses

The sound card can take samples away, and the two ways it does so need
different instruments.

**Reported overruns** the modem already counts. On a station running as a
service:

```bash
sudo journalctl -u sterna --since "-7 days" --no-pager | grep -c "capture overrun"
```

That is only meaningful against the time the receiver was actually listening,
so count the frames over the same window and take the span between the first
and the last:

```bash
sudo journalctl -u sterna --since "-7 days" --no-pager | grep -c "frame received"
```

Measured this way on the bench station, seven minutes of continuous reception
delivered 61 frames against 4 overruns — 0.57 per minute.

**Unreported excisions** the kernel never mentions: the capture chain
seamlessly loses a run of samples, and what follows arrives early with nothing
to mark the join. No gap, no click, no level change. A 238 s bench recording
was measured to hold 5 of them, of 240 to 340 samples, across 24
transmissions.

They used to require picking through a capture. The receiver now reports them
itself, on every frame, as `timing_step`:

```bash
sudo journalctl -u sterna --since "-7 days" --no-pager | grep -o 'timing_step="[0-9.]*' | cut -d'"' -f2 | sort -n | tail -5
```

A healthy capture reads **0.3 samples**. Anything in the tens means the chain
lost a run of samples under that frame.

Read the figure knowing what it is. Below about 50 samples it is a ruler —
5, 20 and 50 spliced out come back as 4.9, 19.8 and 49.0 — and the frame still
decodes every block. Above roughly 100 the per-symbol phase measurement wraps,
so the figure saturates in the tens whatever the true size, and that is also
where the frame stops decoding at all. **A large value means "samples were
lost and this frame is gone", not "this many were lost".**

The one thing it cannot see is an excision that lands in the preamble, because
then there is no frame to report against — acquisition simply fails, silently.
That is the direction to be suspicious in when frames go missing with nothing
in the log at all.

Both kinds are modelled by `channel.ExcisionsPerMinute` and
`ExcisionSamples`, which turn a measured rate directly into an expected frame
loss. The impairment is worth knowing about because its signature is unique:
it costs **every mode the same**, so unlike anything noise does, rate control
cannot answer it.

## On the air

[FIELD-TEST.md](FIELD-TEST.md) is the running order for a night with real
radios: what to bring, what to record, and the preconditions that have each
silently wasted an evening at least once — battery save, squelch, levels.

Transmitting is a licensed activity. Every step there assumes an operator is
present and responsible for what goes out.

## When the numbers stop making sense, suspect the hardware first

**Connectivity, then the audio path, then levels, then the modem. In that
order, and do not skip ahead.**

1. **Connectivity.** Both hosts reachable, the *same build* at each end, no
   stale process holding the sound card. The harnesses check all of it and fail
   loudly; an ad-hoc `ssh` command does not, and one reported silence as a
   level reading during the session that produced this rule. The service binary
   is named `sterna-ab`, so `pgrep -x sterna` misses it.
2. **The audio path.** `sterna levels -audio wav -in capture.wav -plain
   -detail` reads a recording and says `rumble below band`, `CLIPPING — turn
   down` or `hum: … comb` outright. See [Diagnosing a hardware fault
   from a capture](#diagnosing-a-hardware-fault-from-a-capture).
3. **Levels.** Clipping, headroom, gain structure.
4. **Only then the modem.**

**A failing interface stays high on the list, not last.** It is not an exotic
explanation; it has happened twice.

The tell is a number that does not make sense — a healthy level with nothing
decoding, delivery swinging between 0 % and 90 % within minutes, one direction
far worse than the other. **Decode both ends' captures of the same exchange**:
a one-sided measurement cannot see an asymmetry, and that is exactly why one of
these days went to modem hypotheses for hours.

Paid for twice. On 2026-08-17, eight refuted hypotheses in a day while the
audio path moved underneath the measurements — which is what
[FIELD-TEST.md](FIELD-TEST.md)'s step 0 was written for. And on 2026-09-05,
when one station's interface had failed on its receive side: hypotheses about
sample excisions, damaged pilots, per-carrier confidence weighting, timing
estimation, capture latency and header redundancy were built and discarded,
several reached code and were reverted, and a shipped default was changed and
changed back on contaminated measurements.

## The one rule

**Never sleep for a guess. Wait for the condition.**

Every false result this project has chased came from breaking it, and not one
of them was a bug in the modem:

- A fixed `timeout` on the receiver truncated long runs. The missing tail read
  as lost frames and became a multi-day hunt for a "receiver degradation" bug
  that did not exist.
- Eight seconds of settle was not enough for the squelch to learn a noise
  floor. It reports *still learning* until it has measured one and treats
  unmeasured as busy — the safe direction — so the first transmission was
  *delayed* by carrier sense, and a waveform that does 10/10 scored 4/5.
- A receiver was stopped three seconds after the sender began, and a file
  transfer still in progress was scored as a total failure.

Four corollaries, each of which has bitten:

1. **A frame costs its airtime as well as the gap.** Sixty frames at "1 s"
   takes about 97 s, not 60.
2. **Stop remote processes with `pkill -INT` and wait for them to exit**
   before closing the ssh connection. Kill the ssh client first and the remote
   dies on `SIGHUP` without running its shutdown — which is how a `-record`
   WAV silently never gets written.
3. **Beware `pkill -f <pattern>` matching the ssh command line that runs it.**
   It kills itself, and the symptom is an empty result.
4. **Check preconditions and fail loudly.** Both hosts reachable, the *same*
   build at both ends — compared by checksum, because the version string
   embeds a local-time mtime and two hosts in different timezones report
   different versions for byte-identical files — and no stale `sterna` holding
   the sound card. A plausible number from a broken setup costs more than an
   error message.

## What none of this covers

Stated plainly, because a green suite that is silent about a real failure is
worse than a red one.

- **What a real link loses is now measured on one pair of stations.** The
  loss of roughly one frame in four at QAM16-3/4 and 25 dB SNR, read on the
  air up to 2026-09-05, was taken over an interface that had failed on its
  receive side, carrying 3 frames for every 12 the other direction carried.
  Re-measured once it was replaced (2026-09-08), a 4000-byte ARQ transfer at
  QAM16-3/4 completed with no retries one way, and the other way moved 3480
  of 4000 bytes during a transient; the one-way loss that remained spread as
  widely between rounds as between the directions: channel activity, not the
  modem. On 2026-11-05, between a station with an AIOC and one with a Digirig
  Mobile, 21 of 26 ARQ transfers of 2000 bytes passed, every adaptive one
  among them. The five failures were QAM16-3/4 and QAM64-3/4 pinned above
  what one direction carried that day. In every run, passing or failing, the
  receiving modem warned of mains hum under the far carrier, in both
  directions. [ALPHA-READINESS.md](ALPHA-READINESS.md) has the figures and
  their conditions.
- **What `sterna eval` cannot show.** `channel` has no hum, and the low-SNR
  columns measure the receiver's energy gate rather than each mode: its white
  noise spans the whole 0–24 kHz sample band while the signal sits in
  1.0–2.7 kHz. So eval cannot show the ladder's low rungs paying off, though
  frames have decoded on the air at a modem SNR of 7–8 dB. A seamless sample
  excision, `channel.ExcisionsPerMinute`, is modelled and has the right
  signature, but never accounted for the old loss.
- **`internal/audio` is 64.5 % covered** (`go test -cover` on darwin/arm64,
  2026-12-29; 36.6 % on 2026-11-05). It is in large part ALSA ioctls,
  CoreAudio and winmm — code that cannot execute without the hardware it
  drives, and of which only the running system's part is compiled in. What
  is testable there (the   WAV backend, device-name matching, the recorder) is tested.
- **No test keys a transmitter.** Everything above the bench scripts is
  simulated, and the bench rig is two sound cards joined by audio cable.
