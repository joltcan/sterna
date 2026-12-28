# Working on sterna

An open, permissively licensed soundcard modem for amateur radio data over FM —
a replacement for the proprietary VARA FM. Go, no external dependencies.

## Read these first

1. `README.md` — what it is and how to run it.
2. `docs/TNC.md` — the host interface, and an honest list of what is accepted
   but not yet acted on.
3. `AI_POLICY.md` — **binding on you.** Provenance and contribution rules.
4. `~/sterna-notes/sterna-session-status.md` — the live handoff
   document: on-air debugging state, deployment details, open hardware threads.
   Not in this repo. **Read it before starting; Session discipline below governs 
   keeping it updated.**
5. `~/sterna-notes/open-modem-research.md` — the cited research
   behind every design decision. Part IV is the v1 wire-format reasoning.

## Session discipline — the conversation is disposable

The status file (item 4 above) is this project's working memory; the chat is
not. Context gets compacted and sessions die mid-task, so:

- **Write as you go.** Every finding, decision, dead end, and open question
  goes into the status file the moment you have it — never held only in the
  conversation. If the session vanished right now, nothing should be lost.
- **The status file always has a `## Now` block at the top:** the current
  goal, what "done" looks like, and the next concrete step. If it is missing,
  write one before doing anything else.
- **On start, after compaction, or when told to continue: read the status
  file and pick up from its next step.** Do not wait for direction, do not
  re-summarize what is already written there, and do not re-derive anything
  under "Hardware facts".
- **Do not stop to check in.** A question you can answer with a reasonable
  assumption is not a reason to halt — make the assumption, record it in the
  status file, and keep working until the done-condition in `## Now` is met.
  Report when it is met, or when you are genuinely blocked.
- **Autonomy runs between the stop points, not through them.** Merging into
  `main`, commit identity, and adding a dependency remain the maintainer's
  call, as written in the Git section and Before you hand anything back below.
  Summarizing progress is not a stop point.
- **Current rig is cabled:** two soundcards joined by audio cables — no
  transmitter in the loop. `contrib/bench-link.sh` may run freely without
  asking. Clock drift, levels, and squelch behaviour are still real on this
  rig; fading and interference are not.
- **On-air is a stop point until stated otherwise.** When a transmitter
  enters the loop, say what you want to key and wait.

## Git: what you may and may not do

Work reaches `main` one way: work on a branch, push that branch, open a pull
request, and the maintainer reviews and merges it. `AI_POLICY.md` says what
that merge does and does not promise.

**You may not push `main`.** Nobody pushes it directly, the maintainer
included: it changes only when a pull request is merged, and merging is the
maintainer's call, always. So is a tag.

**You may not add `Signed-off-by`.** That trailer is the Developer Certificate
of Origin — a human certifying they have the right to submit the work and take
responsibility for it. Only a person can make that claim. This is stated in
`AI_POLICY.md`; violating it in this repository would make the policy a lie.
A session's commits carry no sign-off at all, and the pre-push hook and the
`dco` job in `.github/workflows/ci.yml` exempt exactly those commits: the ones
whose author and committer e-mail are both the bot's. Both refuse any commit
that carries a bot's sign-off.

**You may not author commits as the maintainer.** Attribution and certification
are different things, and a commit bearing someone's name reads as their work
and their certification. An `Assisted-by:` trailer does not license signing
somebody else's name.

**Commit as `Sterna Bot <f+sterna-bot@mekk.com>`, author and committer.** That
identity exists so a session's commits read as a session's: the author field
records the tool. Claude Code sessions here get it from `GIT_AUTHOR_*` and
`GIT_COMMITTER_*` in `.claude/settings.local.json`, which is untracked and
copied into each new worktree. Check before every commit:

```bash
git var GIT_AUTHOR_IDENT ; git var GIT_COMMITTER_IDENT
```

If either prints anyone but Sterna Bot, stop: the settings did not load. A
commit with a person as author would repeat the mistake below, and one with a
person as committer is checked as that person's and refused for its missing
sign-off.

**Trailers.** Commit without `-s`. `AI_POLICY.md` asks for an `Assisted-by:`
trailer on a person's AI-assisted commit; of a session's commit it says that
the author field records the tool, and it names no trailer for it.

This was learned by getting it wrong: a commit was authored as the maintainer,
left unsigned, and pushed, breaking a DCO chain that had just been established.
Until 2026-12-27 the maintainer read and signed every session commit before
pushing it; that did not keep up, and the pull request replaced it.

## Maintainer's checklist — commits, pull requests, merging

**A session's pull request.** Its commits are authored and committed by
`Sterna Bot <f+sterna-bot@mekk.com>` and carry no sign-off; the hook and the
`dco` job pass them as they are. Do not rebase or amend them before merging:
that makes you the committer, and the commit is then checked as a person's and
needs your sign-off. Merging is you accepting responsibility for the change
(`AI_POLICY.md`).

All of that holds for a merge made with a merge commit, which leaves the
branch's commits as they are. A squash or a rebase merge makes new commits on
GitHub, and nothing checks those: the `dco` job does not run on a push to
`main`, and the hook has no part in a merge made there. Which merge methods
the repository allows is not yet set.

**A branch that is already pushed and needs a newer `main`.** For a branch
that exists on the remote the hook checks every commit between the remote's
tip and the new one, `main`'s new commits included, merge commits too. Once
`main` holds a commit that is neither the bot's own nor signed off by a
person, which the commit made by merging a pull request is likely to be, a
pushed branch rebased onto that `main`, or with it merged in, is refused until
the hook is changed. Until then cut a new branch from the new `main`: for a
new branch the hook checks only the commits no branch of the remote has.

**Your own change** goes the same way, on a branch, with your sign-off on every
commit:

```bash
BRANCH=fix/what-it-fixes
git switch -c "$BRANCH"
make check                      # gofmt, vet, tests — same as the hook
git status                      # confirm only what you expect is staged
git commit -s -m "message"      # -s adds your Signed-off-by. Never omit it.
git push -u origin "$BRANCH"    # the hook re-runs the checks and blocks unsigned commits
```

Then open the pull request and merge it there.

**If you made commits of your own without `-s`**, repair only those, on your
branch, from the last commit that is right. Not `--root`, which rewrites every
commit and re-stamps every author date; and not across a session's commits,
which the rebase would make yours to sign.

```bash
BASE=$(git rev-parse HEAD~3)    # the last commit that is right; here, three back
git rebase "$BASE" --exec 'git commit --amend --no-edit -s'
git diff --quiet ORIG_HEAD HEAD && echo "files identical — only metadata changed"
git push --force-with-lease
```

`--force-with-lease` refuses if the remote moved unexpectedly; plain `--force`
does not. If a rebase goes wrong, `git reset --hard ORIG_HEAD` returns you to
where you started, and `git reflog` shows every previous position.

**A Dependabot pull request** carries the bot's own sign-off, which fails the
`dco` job until you have re-signed it with that line taken off; the command is
in `docs/RELEASING.md`, under "Going public".

**Fresh clone on another machine** needs the hook activated once:

```bash
git config core.hooksPath .githooks
```

## Before you hand anything back

```bash
git ls-files -z -- '*.go' | xargs -0 gofmt -l          # must print nothing
go vet ./...
go test -race ./...
```

gofmt runs over the tracked files, as the hook and `make check` run it, and
not over `.`: gofmt walks into dot-directories, and `.claude/worktrees/`
holds other sessions' checkouts.

`make check` runs gofmt, vet and the tests **without** `-race` — deliberately
quick, like the pre-push hook, so it is never skipped; the race detector runs in
CI (`.github/workflows/ci.yml`). Run `go test -race ./...` by hand when a change
touches concurrency. There are **no external dependencies and there
must not be any**: `go build` has to keep working on a fresh Raspberry Pi with
no libraries installed. If a change seems to need a dependency, raise it rather
than adding it.

## Constraints that are not negotiable

- **Transmitting is a licensed activity.** Every failure path ends with the
  transmitter unkeyed. Station identification is not configurable away. Carrier
  sense before transmitting is not a feature to be disabled.
- **The host interface is a compatibility shim, not a disguise.** Sterna speaks
  the VARA TCP dialect so existing clients work unchanged, and must never claim
  to *be* VARA anywhere a human or a directory can see.
- **A bad decode must be silent, never wrong.** Everything above the waveform
  trusts that a delivered frame is one that was actually sent.
- **No organisation-specific behaviour in the product.** It is a generic
  worldwide modem; the launch user is not the customer.
- **No content encryption in the core binary.** Authentication (MACs,
  signatures) is in scope and legal everywhere; encryption belongs in a
  separately built edition.
- **`wire` and `phy` are public API.** They exist so independent
  implementations can be written; treat their surfaces as commitments.

## Style

Comments explain *why* — a regulatory limit, a hardware quirk, a measured
figure — not what the code plainly does. Match the surrounding density; this
codebase is deliberately well-commented because much of it encodes constraints
that are invisible from the code alone.

## When the numbers stop making sense, suspect the hardware first

**Check in this order. Do not skip ahead, and do not reach for an explanation
that requires the modem to be subtly wrong until the interface has been
cleared.**

1. **Connectivity.** Both hosts reachable, the *same build* at each end, no
   stale process holding the sound card. Use the `contrib/` harnesses — they
   check all of it and fail loudly. An ad-hoc `ssh` command does not, and one
   reported silence as a level reading during the session that produced this
   rule. The service binary is named `sterna-ab`, so `pgrep -x sterna` misses
   it.
2. **The audio path.** Is the arriving signal in the band the modem uses?
   `sterna levels -audio wav -in capture.wav -plain -detail` reads a recording
   and says `rumble below band` or `CLIPPING — turn down` outright.
3. **Levels.** Clipping, headroom, gain structure.
4. **Only then the modem.**

**A failing interface stays high on the list of hypotheses, not last.** It is
not an exotic explanation; it has now happened twice.

The tell is a number that does not make sense: a healthy level with nothing
decoding, delivery swinging between 0% and 90% within minutes, an asymmetry
between directions. **Decode both ends' captures of the same exchange** — a
one-sided measurement cannot see an asymmetry, and that is why one of these
days went to modem hypotheses for hours.

This was paid for on 2026-09-05/06. One station's AIOC had failed on its
receive side — its capture was a staircase, a median sample-to-sample change of
*zero* with 89% of its energy below 100 Hz where nothing is transmitted — and
the link carried 3 frames one way for every 12 the other. Before anyone
suspected the hardware, hypotheses about sample excisions, damaged pilots,
per-carrier LLR weighting, timing estimation, capture latency and header
redundancy were built and discarded; several reached code and were reverted,
and a shipped default was changed and changed back on contaminated
measurements. It had already happened on 2026-08-17: eight refuted hypotheses
in a day while the audio path moved underneath the measurements, which is what
`docs/FIELD-TEST.md` step 0 was written for.

## Testing the link — rules paid for three times

Every false result this project has chased came from the same mistake: **a test
harness that slept for a guess instead of waiting for a condition.** Not one
was a bug in the modem.

- A fixed `timeout` on the receiver truncated long runs; the missing tail read
  as lost frames and became a multi-day hunt for a "receiver degradation" bug
  that did not exist.
- Eight seconds of settle was not enough for the squelch to learn a noise
  floor, so the first transmission was delayed by carrier sense and a waveform
  that does 10/10 scored 4/5.
- A receiver was stopped three seconds after the sender began, and a file
  transfer still in progress was scored as a total failure.

**Use `contrib/bench-link.sh`**, which encodes the rules below, rather than
writing another ad-hoc loop. If you must write one:

1. **Never put a fixed timeout on the receiver.** Run it until the transmitter
   has finished, then stop it. A truncated run is indistinguishable from loss.
2. **Wait for the squelch to settle before transmitting.** It reports "still
   learning the noise floor" until it has measured one, and treats unmeasured
   as busy — the safe direction, which means the first transmission is *delayed*
   rather than sent. Wait for a level line that is not "still learning".
3. **A frame costs its airtime as well as the gap.** 60 frames at "1 s" takes
   about 97 s, not 60.
4. **Stop remote processes with `pkill -INT` and wait for them to exit** before
   closing the ssh connection. Kill the ssh client first and the remote dies on
   SIGHUP without running its shutdown — which is how a `-record` WAV silently
   never gets written.
5. **Check preconditions and fail loudly.** Both hosts reachable, the *same*
   build at both ends, and no stale `sterna` holding the sound card. A plausible
   number from a broken setup costs more than an error message.
6. **Record with `-record` and decode offline.** Comparing live against offline
   splits any loss in two: more offline than live means the capture path lost
   it; the same means the waveform or the levels did.
7. **Beware `pkill -f <pattern>` matching the ssh command line that runs it.**
   It kills itself, and the symptom is an empty result.

## Hardware facts already established (do not re-derive)

- **AIOC**: `serial:/dev/ttyACM0:dtr-rts` — keys on DTR asserted *with RTS low*;
  plain RTS will not key it. `cm108:auto` also works. Never write bytes to its
  CDC port while transmitting; PTT and serial TX share one pin.
- **Digirig Mobile**: RTS only. Its DTR and CM108 GPIO pins are unconnected.
  TX audio must be on the **left** channel.
- **CM108 HID PTT**: exactly 5 bytes in one write, `{0x00,0x00,value,mask,0x00}`,
  GPIO3 = mask `0x04`. Four bytes fails with EPIPE. The mask bit stays set when
  unkeying or the pin floats.
- **Channel counts differ per interface, so negotiate — never assume.** The
  **AIOC is mono in and mono out** (firmware `CFG_TUD_AUDIO_FUNC_1_N_CHANNELS_
  TX/RX = 1`). The **generic USB PnP fobs are asymmetric**: capture fixed MONO,
  playback stereo-only (`FL FR`). A modem that insists on one channel cannot
  transmit through the fobs at all, which is why the native backend asks for
  mono and falls back to stereo, taking the left channel in and duplicating
  mono out. Read `/proc/asound/card<N>/stream0` before believing anything.
- **Neither the AIOC nor the Digirig keys PTT from an audio channel.** Digirig
  is an open-collector switch on serial RTS. The AIOC drives PTT from an IOMUX
  fed by CM108 GPIO1-4, serial DTR/RTS combinations, or `VPTT`. So duplicating
  mono across both output channels is safe on this hardware — but it is safe by
  circumstance, not by design, so keep it a fallback rather than a guarantee.
- **The AIOC has three features worth building for** (`stm32/aioc-fw/Src/
  settings.h`, registers `AIOC_IOMUX0/1`, `CM108_IOMUX0/1`, `VPTT_*`):
  **VPTT**, which keys the radio when host audio crosses a level threshold with
  a configurable hang time — a station with no PTT wiring at all; **VCOS**, a
  virtual carrier-operated squelch that maps onto a CM108 HID button, meaning
  **the radio's own carrier detect can be read over HID** instead of inferred
  from the audio noise floor; and **two independent PTT outputs**, for dual-band
  HTs. It also carries a fox-hunt beacon and Morse ID in firmware.
- **Benchmarks on a Pi are worthless unless `vcgencmd get_throttled` reads
  `0x0`.** An under-voltage board measured 3.7× where it truly does 7.3×, and a
  brownout can arrive mid-run — `bench` keeps the fastest of five repeats partly
  for that reason.
- **A 32-bit ARM binary runs happily on a 64-bit ARM kernel**, about a third
  slower, saying nothing. Check `sterna version`, which prints the architecture.
- Two USB sound cards' sample clocks have been measured up to about 1800 ppm
  apart, set as much by a host's USB stack as by the cards: one fob read
  about 200 ppm on one host and about 1000 on another (`docs/SPEC.md` §20.1).
