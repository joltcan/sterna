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
nearly equals product code: **20,321 lines of tests against 22,100 of
product**.

What is missing is not code quality. It is a normative protocol document, a
module path that can be imported, and one open on-air fault.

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
| `phy/ofdm` | 3,759 | 3,754 | 94.5 % |
| `phy/fsk` | 296 | 519 | 88.4 % |
| `wire` | 661 | 424 | 74.0 % |
| `channel` | 1,009 | 1,258 | 83.9 % |
| `internal/arq` | 3,205 | 3,913 | 85.3 % |
| `internal/radio` | 1,319 | 1,210 | 80.7 % |
| `internal/link` | 1,093 | 3,537 | **92.1 %** |
| `internal/tnc` | 1,176 | 1,656 | 79.8 % |
| `internal/path` | 1,052 | 756 | 81.6 % |
| `internal/probe` | 1,254 | 1,025 | 90.9 % |
| `internal/ptt` | 774 | 305 | 62.7 % |
| `internal/rig` | 303 | 256 | 74.2 % |
| `internal/bench` | 447 | 76 | 59.0 % |
| `internal/audio` | 2,780 | 402 | **17.0 %** |
| `cmd/sterna` | 2,828 | 1,174 | 24.1 % |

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

### 1. The module path cannot be imported — mechanical, do it first

`go.mod` reads `module sterna`. Nothing outside this checkout can import the
packages that exist specifically to be imported. `go.mod` already documents
the one-step fix:

```bash
go mod edit -module github.com/<owner>/sterna && grep -rl '"sterna/' --include='*.go' . | xargs sed -i '' 's|"sterna/|"github.com/<owner>/sterna/|g'
```

### 2. `SPEC.md` is unwritten — the largest real gap

`docs/README.md` states the position honestly: the on-air protocol has no
normative document, and "the frame layer's normative reference implementation
is the `wire` package, whose tests are the conformance suite."

That is defensible for a private tree and not for a release whose stated
purpose is that **independent implementations can be written** — `wire` and
`phy` are called public API commitments precisely for that reason. A draft
exists outside the repo (`spec-draft-2026-08-11/SPEC.md`); promoting and
finishing it is the single highest-value pre-alpha task.

`TESTING.md` is likewise unwritten, though `contrib/bench-link.sh` and the
`internal/link` suite encode most of what it would say.

### 3. One open on-air fault

Acknowledgement loss on the current radio pair: every rung reports 1.00
first-try success while whole exchanges draw no reply at all, walking the rate
ladder down for reasons that are not about the rung. Diagnosed but not fixed;
see the session status file. An alpha can ship with a known issue, but not
with an unnamed one.

### 4. Smaller, known, and deliberate

- **Stage 2 of the streaming decode** (a frames-remaining TLV) is designed and
  deliberately unbuilt: measurement showed its premise — that Stage 1 saves
  time on the poll frame — does not hold.
- **`wire.CRC16`** duplicates `phy.CRC16` on purpose, "so that an independent
  implementation has one definition to check against". As of 2026-09-04 it is
  tested against the published CRC-16/CCITT-FALSE check value *and* against
  the copy that verifies real frames, so the two cannot drift apart unnoticed.
- **`wire.IsBroadcast`** is used by the session layer but has no direct unit
  test.

## How to retake this inventory

```bash
go test -cover ./...
grep -rn 'TODO\|FIXME\|XXX\|HACK' --include=*.go . | grep -v _test | wc -l
cat go.mod
```
