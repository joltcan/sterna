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
   Not in this repo. **Read it before starting and update it when you finish.**
5. `~/sterna-notes/open-modem-research.md` — the cited research
   behind every design decision. Part IV is the v1 wire-format reasoning.

## Git: what you may and may not do

**You may not `git push`.** Pushing is outward-facing and is the maintainer's
call, always.

**You may not add `Signed-off-by`.** That trailer is the Developer Certificate
of Origin — a human certifying they have the right to submit the work and take
responsibility for it. Only a person can make that claim. This is stated in
`AI_POLICY.md`; violating it in this repository would make the policy a lie.

**You may not author commits as the maintainer.** Attribution and certification
are different things, and a commit bearing someone's name reads as their work
and their certification. An `Assisted-by:` trailer does not license signing
somebody else's name.

**Do instead:** make the change, run the checks, stage it, and stop. Tell the
maintainer what to run. If explicitly asked to commit, ask which identity to
use rather than inferring one from the log, and add only:

```
Assisted-by: Claude:<model-id>
```

The maintainer signs off and pushes with:

```bash
git commit -s          # new commits
git rebase --root --exec 'git commit --amend --no-edit -s'   # retrofit
git push --force-with-lease
```

All of this was learned by getting it wrong: a commit was authored as the
maintainer, left unsigned, and pushed — breaking a DCO chain that had just been
established. Do not repeat it.

## Before you hand anything back

```bash
gofmt -l .          # must print nothing
go vet ./...
go test -race ./...
```

`make check` runs the same set. There are **no external dependencies and there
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

## Hardware facts already established (do not re-derive)

- **AIOC**: `serial:/dev/ttyACM0:dtr-rts` — keys on DTR asserted *with RTS low*;
  plain RTS will not key it. `cm108:auto` also works. Never write bytes to its
  CDC port while transmitting; PTT and serial TX share one pin.
- **Digirig Mobile**: RTS only. Its DTR and CM108 GPIO pins are unconnected.
  TX audio must be on the **left** channel.
- **CM108 HID PTT**: exactly 5 bytes in one write, `{0x00,0x00,value,mask,0x00}`,
  GPIO3 = mask `0x04`. Four bytes fails with EPIPE. The mask bit stays set when
  unkeying or the pin floats.
- **Benchmarks on a Pi are worthless unless `vcgencmd get_throttled` reads
  `0x0`.** An under-voltage board measured 3.7× where it truly does 7.3×.
- Two USB sound cards drift up to ~200 ppm apart.
