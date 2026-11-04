# Documentation

## What lives here

Documents that ship with the code and describe what it does:

- [TNC.md](TNC.md) — the host interface: every command, every notification, and
  an honest account of what is accepted but not yet acted on.
- [SPEC.md](SPEC.md) — the on-air protocol, normative: the frame layer, the
  OFDM waveform, the ARQ layer, worked examples, byte-exact test vectors and a
  conformance checklist. The [`wire`](../wire) and [`phy`](../phy) packages are
  its reference implementation.
- [HARDWARE.md](HARDWARE.md) — what you need, why the audio path decides your
  speed, and the PTT setting for each common interface.
- [TESTING.md](TESTING.md) — the five layers of test, which one a failure
  belongs to, and the rule that governs all of them.
- [FIELD-TEST.md](FIELD-TEST.md) — the running order for a night on the air
  with real radios.
- [DEAD-ENDS.md](DEAD-ENDS.md) — things tried and rejected, with the numbers,
  so they are not tried again.
- [ALPHA-READINESS.md](ALPHA-READINESS.md) — what exists, what is measured,
  and what stands between here and a first release. A snapshot with the
  commands to retake it.
- [RELEASING.md](RELEASING.md) — how a release is made and checked, what is in
  one, and what has to be done once before the repository goes public.

## What deliberately does not live here

The research report and the public proposal (RFC) are kept **outside this
repository**, alongside the project's other working documents. They are the
project's knowledge base rather than artifacts of the code, they are still being
revised, and the research report contains material that needs a review pass
before anything is published.

Copies were briefly kept here and have been removed: two copies of a document
that is still changing is a guarantee that one of them becomes wrong, and the
one inside a repository is the copy people trust by default.

When the project is published, the RFC — or the specification that supersedes
it — moves in here and this note goes away.
