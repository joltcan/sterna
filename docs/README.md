# Documentation

## What lives here

Documents that ship with the code and describe what it does:

- [TNC.md](TNC.md) — the host interface: every command, every notification, and
  an honest account of what is accepted but not yet acted on.
- [CHAT.md](CHAT.md) — `sterna-chat`, the keyboard-to-keyboard chat client:
  its commands, what its screen shows, what "delivered" means, how long
  things took on the simulated cable, and the text format it puts on the air.
- [SPEC.md](SPEC.md) — the on-air protocol: the frame layer, the OFDM
  waveform, the ARQ layer, worked examples, byte-exact test vectors and a
  conformance checklist. While it is a draft, the reference implementation is
  normative and SPEC.md describes it (its §1); it becomes the normative
  artifact when it is published for review. The [`wire`](../wire) and
  [`phy`](../phy) packages are that implementation's public part.
- [EXTENSIONS.md](EXTENSIONS.md) — extensions and editions: how a separately
  built binary adds what one country permits and another forbids, while the
  default build stays free of content encryption. The registration seam is
  implemented; everything past it is design.
- [HARDWARE.md](HARDWARE.md) — what you need, why the audio path decides your
  speed, and the PTT setting for each common interface.
- [TESTING.md](TESTING.md) — the six layers of test, which one a failure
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
- [RELEASE-NOTES.md](RELEASE-NOTES.md) — what each release is, what was
  measured on it, what changed, and its known issues, newest first.

## What deliberately does not live here

The research report and the public proposal (RFC) are kept **outside this
repository**, alongside the project's other working documents, as is the
research note on detecting Digirig and AIOC interfaces automatically; the
hardware facts from it that a user needs are in [HARDWARE.md](HARDWARE.md).
They are the project's knowledge base rather than artifacts of the code, they
are still being revised, and the research report contains material that needs
a review pass before anything is published.

Copies were briefly kept here and have been removed: two copies of a document
that is still changing is a guarantee that one of them becomes wrong, and the
one inside a repository is the copy people trust by default.
