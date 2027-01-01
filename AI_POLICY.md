# AI assistance policy

This project uses AI assistance and says so plainly. This document states what
was assisted, what that means for provenance and licensing, how AI-assisted
contributions from others are handled, and how to contribute without touching
AI-assisted code at all.

Short version: **while the protocol specification ([docs/SPEC.md](docs/SPEC.md))
is a draft, this reference implementation is normative and the specification
describes it; when the specification is published for review, it becomes the
normative artifact and this code a reference implementation of it.** Anyone may
implement the protocol independently, under any licence, without reading a line
of this repository's code.

## What was AI-assisted

The initial scaffold of this codebase — package layout, the bring-up FSK
waveform, the PTT and audio backends, the link layer and the host-protocol
server — was written with substantial assistance from a large language model
(Claude), directed, reviewed, corrected and tested by a human maintainer. The
same is true of most later work, including the OFDM waveform, the ARQ layer and
the specification; see [History of commit attribution](#history-of-commit-attribution)
for what the commit history does and does not record.

The research behind the design was likewise AI-assisted: surveying the
proprietary modem this project replaces, reviewing comparable open
implementations, and checking regulatory requirements across jurisdictions.
Sources are cited in the research report so that every factual claim in it
can be checked against its primary source rather than taken on trust. The
report is kept outside this repository, with the project's other working
documents; [docs/README.md](docs/README.md) says why.

We do not publish a percentage. Any number we gave would be unfalsifiable and
would invite an argument about the number rather than about the code.

## What the maintainer warrants

- The maintainer takes responsibility for everything in this repository,
  whoever or whatever wrote it.
- Sign-off under the Developer Certificate of Origin is made by humans only. An
  AI agent never signs off, because only a person can make the DCO's
  certification.
- Commits an AI agent makes are authored as `Sterna Bot
  <f+sterna-bot@mekk.com>`, never under a person's name: the author field
  records the tool.
- **Sterna Bot's commits carry no sign-off, and the maintainer has not
  necessarily read each one.** They are made under the maintainer's direction,
  on a branch, and reach `main` only through a pull request that the checks
  have passed and the maintainer has merged. The `dco` job passes an unsigned
  commit under that identity only on a branch of this repository, in a pull
  request from one or when run by hand on one; in a pull request from a fork
  every commit it checks (all but merge commits) needs a person's sign-off,
  because anyone can put the bot's name on a commit. The merge is the maintainer
  accepting responsibility for the change; it is not a claim to have read
  every line of it. Until 2026-12-27 the rule was that the maintainer read and
  signed every such commit; reading every commit of an agent that works for
  days at a time did not keep up, and a rule that is not kept is worse than
  one that says what happens.
- A person's commit still needs that person's sign-off. Where it was
  AI-assisted, it also carries an `Assisted-by:` trailer. The responsibility
  stays with that author; the trailer records the tool.

So this project does **not** claim that a human has read every line. If that
matters to you, the commit author tells you which commits were an agent's, and
[the last section](#contributing-without-touching-ai-assisted-code) describes
how to contribute without relying on any of them.

The bot identity holds from commit `a47c7f7` on; the history before it is
described [below](#history-of-commit-attribution).

There is one limitation we state rather than paper over: a model's output is
derived from training data the maintainer cannot inspect, so no one can
certify by inspection alone that generated code is free of material under an
incompatible licence. We mitigate this rather than ignore it — see below — but
we do not claim certainty we do not have.

## History of commit attribution

The rules above were not always the practice, and the history shows it.

Before the `Sterna Bot` identity existed, commits an agent made were authored
under the maintainer's name. Many of them carry an `Assisted-by:` trailer, but
on a commit from that period its absence does not mean no agent was involved.
From commit `a47c7f7` (author-dated 2026-09-28) onwards, every commit an agent
makes is authored as `Sterna Bot`; none before it is. Every commit published
up to 2026-10-06 carries the maintainer's `Signed-off-by`. Sterna Bot's commits
published after 2026-12-27 carry none and arrive by pull request, as
described above. No published commit
carries a tool's sign-off.

## Licence hygiene

This project is Apache-2.0 and has no third-party dependencies: besides its
own code, it links only Go's standard library, which is under Go's BSD-style
licence, and the operating system's own interfaces. The specific hazard in
this domain is that the public corpus of amateur-radio DSP is small and
dominated by GPL implementations, so accidental absorption of GPL-licensed
code would be a serious problem, not a cosmetic one.

Accordingly:

- Similarity scanning against the major open amateur-radio DSP projects is
  required before the first public release, and its results are recorded
  here. It was run on 2027-01-01; see
  [the result](#the-similarity-scan) below.
- The waveform was designed before it was implemented, in a written RFC that
  drew on published literature and on study of open implementations, chiefly
  aicodix's permissively licensed modem for receiver techniques. The RFC is
  kept with the project's working documents outside this repository; a copy
  as it stood on 2026-07-28 is in this repository's history
  (`git show 43cf82a:docs/rfc.md`). The research behind the design also
  included a source-level review of Mercury v2, which is GPL-3.0 (the RFC's
  closing note records the review), and the host interface follows Mercury's
  wording for two replies, `SN` and `BITRATE` (see the comments in
  internal/tnc/server.go). The specification was written afterwards, from the
  implementation, and reconciled with it.
- Any report of resemblance to existing licensed code will be investigated and,
  if substantiated, the affected code will be removed and rewritten.

We do not describe this project or its specification as "clean-room". It is not
one, and the term has a specific legal meaning this process does not meet.

### The similarity scan

Run on 2027-01-01 over the 480 source files of this repository, against ten
projects:

| Project | Commit | Source files read |
|---|---|---|
| aicodix code | `e6cfc5b` | 88 |
| aicodix dsp | `8246c5b` | 51 |
| aicodix modem | `a4a8b57` | 8 |
| ardopcf | `e27af04` | 90 |
| codec2 | `19e36ba` | 201 |
| Dire Wolf | `eda1383` | 215 |
| fldigi | `61b97f4` | 735 |
| Mercury, with the FreeDV and codec2 parts it carries | `ac33f64` | 741 |
| VardeFM | `93d69a4` | 79 |
| VaraHuffmanNet | `1e04dd2` | 13 |

The scan compares across programming languages. It looks for runs of ten
identifiers and numbers in the same order, ignoring case, underscores and the
languages' own keywords and types; runs of six numbers; and runs of eight
words in comments and strings.

**It found no copied code.** What it did find:

- Identifiers and numbers: three places, all runs of consecutive numbers in
  tests.
- Words: three lists of Go standard library imports, the pangram about the
  quick brown fox, and one line of comment that states the sign convention of
  a soft bit in nearly the same words as VardeFM's. The functions under the
  two comments work differently.
- Numbers: nearly all are runs of small, ordinary values. Three are published
  and written the usual way: the constants of the splitmix64 random generator,
  also in Mercury's tests; the bit-by-bit loop of CRC-16/CCITT-FALSE, also in
  VardeFM; and the four framing octets of KISS, also in fldigi.

As a check of the scan itself, a sample of functions of twelve lines or more
from the ten projects was rewritten mechanically into another syntax and
scanned: it found 186 of 188.

**What it cannot see:** a function rewritten with new names, or a method read
in another project and written afresh. A clean result says that the scan found
no copied or transliterated text in the files it read; it says nothing about
projects that are not in the table.

## Contributions from others

AI-assisted contributions are welcome, under four rules:

1. **Disclose substantial assistance.** Add an `Assisted-by:` trailer to the
   commit. Do not use `Co-authored-by:` for a tool — configure your editor or
   agent accordingly, since several emit it by default.
2. **Understand your own code.** You must be able to answer review questions
   about your change without going back to the agent. Using a model to reach
   that understanding is fine; submitting code you do not understand is not.
3. **No unattended agents.** No automated pull requests, and no AI-generated
   issue reports or review comments presented as your own words. Review time is
   the scarcest resource this project has.
4. **Worth more than the review it costs.** This applies to every contribution,
   AI-assisted or not.

Banning AI assistance from contributors while using it ourselves would be both
dishonest and unenforceable, so we do not.

## Contributing without touching AI-assisted code

Several people object to AI-generated code on grounds that careful review does
not address. That position is respected here, and it is not a reason to be shut
out. These contributions are first-class and need no contact with the codebase:

- **Specification review.** The protocol is the contract; errors there matter
  more than errors in any implementation. Be aware that SPEC.md's text was
  itself drafted with AI assistance and reviewed by a human, so reviewing it
  means reading AI-assisted prose, though not code.
- **Test vectors and conformance tests.** Byte-exact vectors define correct
  behaviour independently of any implementation.
- **An independent implementation.** Build one from the specification, in any
  language, under any licence. Interoperability between independent
  implementations is the strongest possible evidence that the specification is
  correct and complete — and it is the project's best insurance against its own
  code. Until the specification is published for review, a disagreement
  between it and this code is settled by the code (SPEC.md §1), and reported
  as a bug in the specification.
- **On-air testing and measurement.** Reports of what actually happens on real
  radios, over real paths.
- **Documentation, hardware notes, and packaging.**

If you would like the specification to be sufficient for a truly independent
implementation and find it is not, that is a bug in the specification. Report
it and it will be fixed.

## Changes to this policy

This policy will change as norms and law develop. Material changes will be
recorded in the repository history rather than silently edited.
