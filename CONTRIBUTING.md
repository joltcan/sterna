# Contributing

Thanks for looking. This project is early: the wire format is frozen from
the first tagged release on (see [docs/SPEC.md](docs/SPEC.md) §1), but the rest
of the protocol is not, the Go API is not stable, and the OFDM waveform that
`sterna run` uses by default has been on the air between test stations rather
than at scale. That means your input can still change the design, which is the
best time to offer it.

## What is most useful right now

1. **Design and specification review.** The protocol is the contract; a mistake
   there outlives every implementation.
2. **Hardware reports.** What interface and radio do you have, what worked, and
   what did not? Transmit/receive turnaround, audio levels and deviation vary
   enormously between radios and we are building a public matrix: it starts
   in [docs/HARDWARE.md](docs/HARDWARE.md#the-hardware-matrix).
3. **On-air and bench testing**, especially against other modes on identical
   hardware. Honest numbers, including unflattering ones.
4. **Code**, once the rest of the protocol and the Go API settle.

You do not need a radio to contribute. Both waveforms can be exercised entirely
in software — `sterna selftest` round-trips a frame on the `fsk1200` bring-up
waveform and on the OFDM waveform `sterna run` uses by default, and `sterna
eval` measures OFDM against the simulated channel — and the test suite runs
with no hardware at all.

## How a change reaches main

Work on a branch, push that branch, and open a pull request. The maintainer
reviews it and merges it. Nobody pushes `main` directly, the maintainer
included.

A pushed branch can be brought up to a newer `main`, by rebase or by merge,
and pushed again: the pre-push hook (below) checks only the commits that no
branch of a remote has, as of your last fetch, so `main`'s own commits are
not checked a second time. A merge commit you make on the way is yours, and
needs your sign-off like any other (`git merge --signoff`).

## Developer Certificate of Origin

Every commit a person makes requires a `Signed-off-by` line certifying the
[DCO 1.1](https://developercertificate.org/):

```
Signed-off-by: Your Name <you@example.com>
```

`git commit -s` adds it, and the pre-push hook will stop you if you forget;
the `dco` job in CI makes the same check. There is no CLA: we ask for no
rights beyond the project's licence, and we ask for no paperwork.

Your sign-off means you take responsibility for the entire contents of the
patch, including any part that was generated or assisted by an AI tool. **AI
agents must not add `Signed-off-by` lines** — only a human can make that
certification. If a tool assisted, add an `Assisted-by:` trailer as well. See
[AI_POLICY.md](AI_POLICY.md), which also describes several ways to contribute
that involve no AI-assisted code at all.

The one exception is the maintainer's own agent. Commits authored and
committed as `Sterna Bot <f+sterna-bot@mekk.com>` carry no sign-off, and the
hook and the `dco` job pass exactly those: author and committer e-mail both
the bot's. They reach `main` only through a pull request the maintainer
merges, and [AI_POLICY.md](AI_POLICY.md) says what that does and does not
promise. The exception is not open to contributors: anyone can set those two
addresses, so the `dco` job applies it only on a branch of this repository
(a pull request from one, or a run by hand), and in a pull request from a fork every commit it checks
(all but merge commits) needs a person's sign-off, whoever its author and
committer are said to be. The hook
runs on your own machine and cannot tell a fork from this repository; it
passes such a commit, and the job then fails it. The job is the workflow as
the pull request has it, so a pull request that changes anything under
`.github/` or `.githooks/` has its green checks on its own terms: that part
of the diff is read first, and on its own, before the checks are believed.
[`.github/CODEOWNERS`](.github/CODEOWNERS) asks the maintainer for a review
of any such change.

## Set up the hooks, once per clone

```bash
git config core.hooksPath .githooks
```

Git does not activate hooks from a checkout automatically — a repository that
could run scripts on clone would be a security problem — so this line is needed
once in every fresh clone.

It installs a pre-push hook that runs `gofmt`, `go vet` and the tests, and
refuses any commit lacking a person's `Signed-off-by` trailer, other than
Sterna Bot's own. Both checks
exist because the process failed without them: an unsigned commit reached the
remote and needed a history rewrite to repair. A rule the tooling enforces does
not depend on anyone remembering it. A bot's sign-off, Dependabot's or Sterna
Bot's, does not count, in the hook or in CI, and a commit that keeps one beside
a person's is refused as well.

Skip it for one push with `git push --no-verify` if you genuinely need to, but
know what that skips. The CI workflows run on a pull request and on a push to
`main`, not on a push to any other branch, so a branch pushed past the hook is
checked by nothing until its pull request is opened. Between them the
workflows repeat the hook's checks, sign-off included, and add the race
detector, golangci-lint and the cross-builds.

## Before you send a change

```bash
git ls-files -z -- '*.go' | xargs -0 gofmt -l    # must print nothing
go vet ./...
go test -race -timeout 60m ./...
```

gofmt is run over the tracked files, as the pre-push hook, `make check` and
the Lint workflow run it. `gofmt -l .` also walks into dot-directories, which
`go vet` and `go test` skip, and so reports files that are no part of the
repository.

`-timeout 60m` because `go test` gives up after ten minutes by default, and the
race build of `phy/ofdm` alone takes longer than that on a fast machine
([docs/TESTING.md](docs/TESTING.md) says more).

There are no external dependencies and it should stay that way: the project
must build with plain `go build` on a fresh Raspberry Pi 3 (or equivalent) 
with no additional system libraries installed. If a change needs a dependency, 
raise it first.

## Things worth knowing about this codebase

- **Transmitting is a licensed activity.** Code that keys a transmitter is held
  to a higher standard than the rest. Failure paths must end with the
  transmitter unkeyed, station identification is not optional or configurable
  away, and carrier sense before transmitting is not a feature to be disabled.
- **The host interface is a compatibility shim, not a disguise.** This modem
  speaks an existing TNC dialect so existing clients work unchanged, but it
  must never claim to be another mode. Anything a human or a directory can see
  identifies this software honestly.
- **A bad decode must be silent, never wrong.** Everything above the waveform
  trusts that a delivered frame is one that was actually sent.
- **Comments explain constraints, not mechanics.** Prefer recording why a value
  is what it is — a regulatory limit, a hardware quirk, a measured figure —
  over restating what the code does.

## Reporting security issues

Please report anything that could cause unintended transmission, allow a remote
station to influence the host, or expose the operator to liability, privately
first. See [SECURITY.md](SECURITY.md).
