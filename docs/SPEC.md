# The sterna radio protocol, version 1

**Status:** draft. Protocol version 1 (`wire.Version`). This revision
describes the sterna reference implementation at the release — or the
commit — whose source tree carries it.

## 1 Status of this document

This document is a **draft**. It ships in the reference implementation's
source tree but has not yet been published for general review as a
specification in its own right, and its text may be reorganised freely.
The protocol it describes, however, is not equally fluid: the **wire
format is frozen from the first tagged release on** — from then the frame
layer of chapter 10 and the frozen invariants of §20.2 change only by
decision of the maintainer, never by editorial revision of this document.
Chapter 10 did change before there was a release, and nothing is promised
to a build older than that.

**While this document is a draft, the reference implementation is
normative.** This document describes the sterna reference implementation
(the Go source tree `sterna`) at the release or commit whose tree carries
this copy, as the status line under the title says: the text names no
revision of its own. Where the two disagree, the implementation is correct
and this document has a bug. Report such disagreements as specification
bugs. Where the reference implementation itself is ambiguous, this
document does not guess: every such point is flagged where it occurs and
collected in Appendix B, "Open questions for the maintainer".

When the specification is published for review it becomes the normative
artifact, and the reference implementation one implementation of it. From
then on, where the code and the published text disagree, the code has the
bug, and this section will say so.

The document is written so that an independent implementer, with no access
to the reference source, can build a station that interoperates with a
sterna station on the air. Appendix A states the minimum such an
implementation must do.

## 2 License

Copyright 2026 The Sterna authors.

This specification is licensed under the **Creative Commons Attribution 4.0
International License (CC BY 4.0)**. You may share and adapt it for any
purpose, including commercially, provided you give appropriate credit,
link to the license, and indicate if changes were made.
License text: <https://creativecommons.org/licenses/by/4.0/>

## 3 Conventions

The key words MUST, MUST NOT, REQUIRED, SHALL, SHALL NOT, SHOULD, SHOULD
NOT, RECOMMENDED, NOT RECOMMENDED, MAY, and OPTIONAL in this document are
to be interpreted as described in BCP 14 (RFC 2119, RFC 8174) when, and
only when, they appear in all capitals.

Further conventions, document-wide:

* **Frozen** sections, set off loudly where they occur, state rules that
  hold in every present and future version of the protocol. Everything
  else is version-1 behaviour.
* Values marked **[guidance]** are internal tunables of the reference
  implementation, published so that an independent implementer knows what
  has been found to work. They are not protocol: two stations with
  different timers, retry budgets or window depths interoperate.
* All multi-octet integers are unsigned and big-endian (network order)
  unless explicitly stated otherwise. Numeric constants prefixed `0x` are
  hexadecimal; `0o` octal.
* Short **"why" notes**, set as block quotes, give the rationale for
  choices that would otherwise look arbitrary. They are informative.
* Front-matter sections are numbered 1–5. Protocol chapters are numbered
  by tens (10, 20, 30, 40, 50) so that chapters can be added and
  cross-references survive; the gaps are deliberate, not omissions.
  Cross-references of the form §N.M point into the chapters.

## 4 Terminology

**station** — one radio, modem and operator identity participating in the
protocol.

**frame**, **PDU** — one protocol data unit of the frame layer (chapter
10): the octet string from the Type octet to the end of the payload. Each
frame travels in exactly one burst.

**burst** — one contiguous OFDM emission (chapter 20), carrying exactly
one frame.

**batch** — several bursts sent in one keyed transmission, separated by
silence (§20.8.8).

**profile** — the set of FFT bins the waveform occupies (§20.4).
Configured identically at both ends; never negotiated in band.

**mode**, **rung**, **ladder** — a mode is a constellation and code rate
pair (§20.7.2); the ladder is the frozen ordered table of modes; a rung is
one entry of it.

**calling rung** — one rung above the ladder's most robust mode; used for
establishment and teardown, and the identifications that accompany them
(§30.4.1, §30.10.1).

**block** — the 32-octet independently coded FEC unit of the physical
layer (§20.6.3).

**chunk** — the ARQ layer's unit: one numbered piece of host data,
carried in one DATA frame (§30.5.2). Chunks and blocks are unrelated
units at different layers.

**session** — the reliable, ordered, bidirectional byte conduit of
chapter 30, named by a 32-bit identifier (§30.3).

**addressed frame** / **session frame** — a frame carrying callsigns,
respectively carrying Seq/Ack fields in their place (§10.8).

**identifier**, **callsign** — the length-prefixed station identifier of
§10.12; deliberately not limited to AX.25 callsign shapes.

**group** — the run of DATA frames a sender transmits between polls
(§30.5.3).

**poll** — FlagPoll: the marker on the frame after which exactly one
reply is expected (§30.5.3).

**contiguous delivery point** — the highest sequence number received in
order; the value carried in Ack fields (§30.5.4).

**serial-number arithmetic** — the wraparound 16-bit comparison rule of
§10.9 under which all sequence-number ordering is decided.

**host** — the program driving the modem over its TCP interface
(chapter 50). Winlink Express, Pat, BPQ32 and VarAC speak the dialect the
reference exposes; Pat has driven it end to end over the air, and the
others have not yet been tested against it (`docs/TNC.md`).

**reference implementation** — the Go source tree `sterna`. Normative
over this document while it is a draft (§1).

## 5 Architecture

```
   host application (Winlink Express, Pat, BPQ32, VarAC, ...)
        │   TCP, plain-text TNC dialect          chapter 50 (local matter)
   ARQ / session layer — sessions, selective
   repeat, identification, rate adaptation       chapter 30
        │   frames
   frame layer — types, flags, addressing,
   extensions, reason codes                      chapter 10
        │   octets
   physical layer — sterna-OFDM bursts,
   FEC, 48 kHz PCM                               chapter 20
        │   audio
   FM radio
```

What must match between two stations for them to work each other on the
air is chapters 10, 20 and 30 — plus a shared carrier profile and CRC.
Chapter 40 gives machine-generated test vectors for chapter 10 and the
reachable parts of chapter 20. Chapter 50, the host interface, is a local
matter: it is how existing client software drives a sterna modem, and a
second implementation may expose any host interface or none.

## Table of contents

- 1 Status of this document
- 2 License
- 3 Conventions
- 4 Terminology
- 5 Architecture
- 10 The frame layer
  - 10.1 Frozen invariants
  - 10.2 Header
  - 10.3 Type space
    - 10.3.1 Assigned types (version 1)
  - 10.4 Version rules
  - 10.5 Flags
    - 10.5.1 The mask-on-decode rule
    - 10.5.2 FlagAuth
  - 10.6 Length
  - 10.7 Session identifier
  - 10.8 Body
    - 10.8.1 Addressed frames
    - 10.8.2 Session frames
    - 10.8.3 Reason octet
  - 10.9 Sequence numbers and cumulative acknowledgement
    - 10.9.1 ACK
    - 10.9.2 SREJ
  - 10.10 Extensions (TLV)
    - 10.10.1 Encoding
    - 10.10.2 Critical and optional semantics
    - 10.10.3 Assigned extension types (version 1)
    - 10.10.4 ExtPath — digipeater route (0x8E, critical)
  - 10.11 Reason codes
  - 10.12 Callsign encoding and validity
  - 10.13 Decoder requirements
  - 10.14 Frame check sequence (CRC-16)
    - 10.14.1 Worked example
  - 10.15 Worked examples
    - 10.15.1 CONNECT with an extension
    - 10.15.2 DATA with piggybacked acknowledgement
    - 10.15.3 DISCACK with a reason
  - 10.16 Conformance
- 20 The physical layer: the sterna OFDM waveform
  - 20.1 Overview
  - 20.2 Frozen invariants
  - 20.3 Numerology
  - 20.4 Profiles
    - 20.4.1 The three profiles
    - 20.4.2 Pilot arrangement
    - 20.4.3 No negotiation, by construction
  - 20.5 Conventions and primitive sequences
  - 20.6 Forward error correction and block structure
    - 20.6.1 Convolutional code
    - 20.6.2 Puncturing to rate 3/4
    - 20.6.3 Blocks
  - 20.7 Constellations and the mode ladder
    - 20.7.1 Constellations
    - 20.7.2 The mode ladder
    - 20.7.3 Frame sizing and default capacity
  - 20.8 Frame assembly (transmit)
    - 20.8.1 Payload to coded bits
    - 20.8.2 Interleaving and scrambling
    - 20.8.3 Preamble: sync symbol and reference pair
    - 20.8.4 Header symbol (symbol 3)
    - 20.8.5 Data symbols
    - 20.8.6 Symbol synthesis and peak control
    - 20.8.7 Burst edges and amplitude
    - 20.8.8 Durations, and spacing between frames
    - 20.8.9 The payload is the frame PDU
  - 20.9 Receiver obligations
    - 20.9.1 Normative (interoperation and integrity)
    - 20.9.2 Quality of implementation (informative): the reference receiver
    - 20.9.3 Residual error: what "never wrong" costs
  - 20.10 Known-answer vectors
- 30 The ARQ layer: sessions and reliable delivery
  - 30.1 Model
  - 30.2 Invariants
  - 30.3 Session identifiers
  - 30.4 Session establishment
    - 30.4.1 Before the call: identification and the calling rung
    - 30.4.2 CONNECT / CONNACK
    - 30.4.3 Answering rules
    - 30.4.4 The restarted-peer rule
    - 30.4.5 Reason codes on CONNACK
  - 30.5 Data transfer: windowed selective repeat
    - 30.5.1 Sequence numbers
    - 30.5.2 Chunking and payload limits
    - 30.5.3 Groups, FlagPoll and FlagHasData
    - 30.5.4 ACK — cumulative acknowledgement
    - 30.5.5 SREJ — selective reject
    - 30.5.6 Receiver obligations
    - 30.5.7 Retransmission, timeout and backoff
    - 30.5.8 Link failure
    - 30.5.9 Routed sessions
  - 30.6 Replies, carrier sense and channel behaviour
  - 30.7 Identification
  - 30.8 Peer liveness
  - 30.9 Rate adaptation
    - 30.9.1 The contract
    - 30.9.2 What the sender measures
    - 30.9.3 The reference controller **[guidance]**
    - 30.9.4 The answering station's signal **[guidance]**
    - 30.9.5 Establishment and teardown (normative)
  - 30.10 Disconnect and abort
    - 30.10.1 Orderly disconnect
    - 30.10.2 Abort
  - 30.11 General calls (CQ)
  - 30.12 Timers and tunables (summary, all [guidance])
  - 30.13 Wire machinery defined but unused in version 1
  - 30.14 Unresolved points, flagged deliberately
  - 30.15 Unconnected datagrams (BEACON)
    - 30.15.1 Layout
    - 30.15.2 Sending
    - 30.15.3 Receiving
    - 30.15.4 A station that does not implement this section
    - 30.15.5 Reserved for later revisions
- 40 Test vectors
  - 40.1 Frame vectors
    - 40.1.1 ID frame
    - 40.1.2 CONNECT with extensions (TLVs)
    - 40.1.3 DATA with acknowledgement fields
    - 40.1.4 ACK with advisory flags set
    - 40.1.5 CONNACK carrying a reason code
    - 40.1.6 BEACON carrying an unconnected datagram
    - 40.1.7 SREJ with its bitmap padded
  - 40.2 CRC-16 worked examples
  - 40.3 FEC vectors
    - 40.3.1 Mode ladder and per-frame capacity (dataport profile)
    - 40.3.2 Carrier profiles
- 50 The host interface
- Appendix A. Interoperability checklist
  - A.1 Physical layer (chapter 20)
  - A.2 Frame layer (chapter 10)
  - A.3 Link layer (chapter 30)
  - A.4 Explicitly not required
- Appendix B. Open questions for the maintainer
  - Frame layer
  - Physical layer
  - Link layer
  - Test vectors
  - Editorial

---

# 10 The frame layer

This chapter defines the sterna version 1 frame format: the protocol data
unit (PDU) that every sterna station exchanges, regardless of waveform. It is
written so that an implementer with no access to the reference code can build
a station that interoperates on the air.

The reference implementation is the Go package `wire/` in the sterna source
tree; its test suite is the conformance suite for this chapter. While this
document is a draft (§1), where it and that implementation disagree, the
implementation is correct and this document has a bug.

All multi-octet integers in this chapter are unsigned and big-endian
(network order). The frame layer is octet-oriented; the order in which bits
of an octet appear on the air is the property of the waveform carrying the
frame, not of this layer.

---

## 10.1 Frozen invariants

> **FROZEN. These rules hold in every version of this protocol, forever.**
>
> The first four octets of every frame, in every present and future version,
> are:
>
> ```
> octet 0       Type
> octet 1       Version
> octets 2..3   Length (uint16, big-endian) — the whole PDU, header included
> ```
>
> Everything after octet 3 is version-specific. A receiver that does not
> recognise the Version MUST NOT act on the frame, but MUST still be able to
> determine its length and skip it cleanly. That is the entire reason Length
> sits in the invariant prefix: it is what lets a channel carry mixed
> versions without becoming opaque, and lets a station log the sender of a
> frame it cannot otherwise interpret and tell the peer so.

Reading the invariant prefix requires no other knowledge: the Version is
readable from any buffer of at least 2 octets, and the Length from any buffer
of at least 4 octets.

*Why a length field exists at all.* The physical layer already delivers frame
boundaries, so a length field looks redundant. It is not, for three reasons
that only appear later in a protocol's life and cannot be retrofitted:
several PDUs can share one transmission (which matters enormously on a
half-duplex channel where keying costs hundreds of milliseconds); a trailer
can be appended after the payload (§10.6, FlagAuth); and a fixed-size
forward-error-correction codeword pads the payload, so the true length must
be carried explicitly. (sterna-OFDM in fact carries its own length in the
PHY header and removes its padding before delivery, §20.8.9; Length sits in
the invariant prefix so that no future waveform is forced to do the same.)
Adding a length after deployment has no incremental path — an old station
cannot find the end of a new frame — so it is present from the start.

---

## 10.2 Header

Every frame begins with a 9-octet fixed header:

| Offset | Size | Field   | Description                                        |
|-------:|-----:|---------|----------------------------------------------------|
| 0      | 1    | Type    | Frame type (§10.3). Position frozen.               |
| 1      | 1    | Version | Wire format version. Position frozen. This chapter defines version **1**. |
| 2–3    | 2    | Length  | Total PDU length in octets, **header included**. Position frozen. |
| 4      | 1    | Flags   | §10.5. Version-specific.                           |
| 5–8    | 4    | Session | 32-bit session identifier (§10.7). Version-specific. |

The minimum legal frame is therefore 9 octets. The maximum is:

* **MaxPDU = 8192 octets.** A sender MUST NOT emit a PDU longer than 8192
  octets. A receiver MUST NOT trust a Length field as an allocation size
  beyond this bound: a claimed length above 8192 identifies a corrupt or
  hostile frame and MUST be treated as invalid rather than allocated for.
  The bound is generous for the waveforms in view; it exists to make a
  corrupt length field a rejection rather than an allocation. (With the
  only waveform this document specifies, a PDU is in practice capped at
  4095 octets by the PHY header's 12-bit length field, §20.7.3 and
  §20.8.9; the 8192 bound binds only for future waveforms that can carry
  more.)

The Length field MUST equal the exact number of octets of the PDU as
delivered by the physical layer. A receiver MUST reject a frame whose Length
disagrees with the delivered size in either direction. There is no padding at
the frame layer, and none ever reaches it: a physical layer that pads for its
own purposes (sterna-OFDM zero-fills the final FEC block, §20.8.1) removes
the padding before delivery, using its own length field, and delivers exactly
the PDU (§20.8.9). The frame layer never trims a delivered buffer down to
Length: a disagreement in either direction is a rejection, not a recovery.

A sender always emits the Version value of the wire format it implements
(for this chapter, 1); the Version field is not negotiable per-frame.

---

## 10.3 Type space

The Type octet is partitioned by range, and the partition is itself a
contract: **the range a type falls in tells a receiver what to do when it
does not recognise the value.** New frame types can therefore be introduced
without first teaching every deployed station about them.

*Why.* This is the mechanism AX.25 lacked and spent decades regretting: with
no rule for unknown frame types, no new type could ever be deployed safely.

| Range       | Class                | Receiver behaviour for an unknown value in this range |
|-------------|----------------------|--------------------------------------------------------|
| 0x00–0x3F   | Core, frozen in v1   | MUST reject and report: the sender is using a later revision of the core protocol. |
| 0x40–0x7F   | Reserved (see note)  | MUST reject and report.                                |
| 0x80–0xBF   | Critical extensions  | MUST reject and report — the sender needs to know it was not understood, so where a reply exists to carry a reason, the refusal carries `ReasonUnsupportedCritical` (§10.11); in v1 no such reply exists and the report is local (see the note on rejecting and reporting below). |
| 0xC0–0xEF   | Optional extensions  | MUST ignore silently, leaving the session undisturbed. |
| 0xF0–0xFF   | Experimental         | MUST ignore silently. Never assigned by this specification, so private work never collides with a future standard type. |

> **Note (0x40–0x7F).** The reference implementation's range commentary
> enumerates only the other four ranges, but its behaviour for 0x40–0x7F is
> unambiguous: values below 0xC0 are classified reject-and-report, and the
> encoder refuses to emit them. This specification therefore reserves
> 0x40–0x7F; implementations MUST treat unknown values there exactly like
> unknown core types.

The boundary rule, stated once: a receiver's obligation for an unrecognised
type is **ignore** if the type is ≥ 0xC0, and **reject** otherwise.

> **Note (rejecting and reporting).** *Reject* means drop the frame without
> acting on it. *Report* means, in version 1, report **locally** — the
> station log and the operator, not the air. Version 1 has no frame for
> volunteering a refusal: reason codes ride only on CONNACK, DISC, DISCACK
> and NAK (§10.8.3), a v1 station never generates NAK (§30.13), and the
> only exchange in which a refusal can answer is CONNECT → CONNACK. The
> reference station behaves exactly so: a frame that fails to decode is
> logged and counted as channel-occupancy evidence, and nothing is
> transmitted (`internal/arq/session.go`, `handleIncoming`). The
> reason-code vocabulary, and the decoder's deliberately distinguishable
> rejection errors, exist so that a future revision — an authentication
> suite, a NAK-generating profile — can put the refusal on the air without
> changing this chapter (Appendix B, Q22).

### 10.3.1 Assigned types (version 1)

| Value | Name    | Addressing (§10.8) | Reason octet (§10.8.3) | Purpose |
|------:|---------|--------------------|------------------------|---------|
| 0x00  | —       | —        | —   | Invalid. Never sent.                              |
| 0x01  | ID      | callsigns | no  | Station identification, cleartext, unconditional. |
| 0x02  | CONNECT | callsigns | no  | Session initiation.                               |
| 0x03  | CONNACK | callsigns | yes | Answer to CONNECT, success or refusal.            |
| 0x04  | DATA    | session   | no  | Session payload.                                  |
| 0x05  | ACK     | session   | no  | Cumulative acknowledgement (§10.9).               |
| 0x06  | NAK     | session   | yes | Negative acknowledgement.                         |
| 0x07  | DISC    | callsigns | yes | Session teardown request.                         |
| 0x08  | DISCACK | callsigns | yes | Teardown confirmation.                            |
| 0x09  | BEACON  | callsigns | no  | Unconnected datagram, one-to-many (§30.15).       |
| 0x0A  | CQ      | callsigns | no  | Calling; the discovery half of chat applications. |
| 0x0B  | SREJ    | session   | no  | Selective reject: a bitmap of what is missing (§10.9.2). |
| 0x0C  | MODE    | session   | no  | Rate and mode negotiation.                        |
| 0x0D  | PING    | callsigns | no  | Channel-sounding probe request (§30.13).          |
| 0x0E  | PONG    | callsigns | no  | Channel-sounding probe answer (§30.13).           |

Values 0x0F–0x3F are unassigned core types: a v1 receiver MUST reject them.
An encoder MUST refuse to emit any type it does not implement.

---

## 10.4 Version rules

A version-1 receiver, on seeing Version ≠ 1:

1. MUST NOT act on any field beyond the invariant prefix (octets 0–3);
2. MUST use the Length field to skip the frame cleanly;
3. SHOULD report the mismatch locally, and — where a future exchange
   provides a reply that can carry a reason (§10.3 note; in v1 none does,
   and a v1 station transmits nothing, §30.13) — SHOULD tell the peer using
   `ReasonUnsupportedVersion` (§10.11). The errors are distinguishable
   precisely because the correct responses differ, and a version mismatch
   deserves a reply naming the versions the receiver speaks (see the
   `ExtVersions` extension, §10.10.3) the day such a reply exists.

A receiver MUST validate the Length field (against the delivered frame size)
independently of, and before acting on, the Version field: length agreement
is a property of the invariant prefix, not of any particular version.

---

## 10.5 Flags

The Flags octet (offset 4) is split into two nibbles so that a receiver
always knows whether it is safe to proceed when it meets a bit it does not
recognise:

* **High nibble (0x80, 0x40, 0x20, 0x10) — critical.** An unrecognised set
  critical bit means the frame cannot be interpreted correctly: the receiver
  MUST reject the frame.
* **Low nibble (0x08, 0x04, 0x02, 0x01) — advisory.** Unrecognised set
  advisory bits MUST be ignored.

Reserved bits MUST be sent as zero.

*Why this is written down.* Without the sent-as-zero and split-handling
rules, none of these bits could ever be used, because a sender could never
know how an older station would react — which is exactly how the flags octet
in the first draft of this protocol became unusable.

| Bit  | Name        | Nibble   | Meaning in v1 |
|-----:|-------------|----------|----------------|
| 0x80 | FlagAuth    | critical | An authentication trailer follows the payload (§10.5.2). |
| 0x40 | FlagExt     | critical | An extension (TLV) block is present in the body (§10.10). |
| 0x20 | —           | critical | Retired (was FlagMore). Unassigned in v1: a receiver MUST reject it as an unknown critical bit, and an encoder MUST NOT set it. |
| 0x10 | FlagReserved| critical | Reserved. MUST be zero in v1; a v1 receiver MUST reject a frame with this bit set. |
| 0x08 | FlagHasData | advisory | The sender has more to send and wants the channel. |
| 0x04 | FlagPoll    | advisory | A reply is expected promptly. |
| 0x02 | FlagAnswerer| advisory | On a session frame (§10.8.2): set when the frame is sent by the station that answered the session's CONNECT, clear when sent by the station that sent it. On every other type: sent as zero; ignored on receipt. |
| 0x01 | —           | advisory | Unassigned. Sent as zero; ignored on receipt. |

An encoder MUST refuse to emit a frame whose flags include any bit it does
not know (in v1, the unassigned advisory bit 0x01). FlagReserved
is known-but-forbidden: a sender MUST NOT set it, and a receiver enforces
the prohibition by rejecting (the reference encoder refuses it and the
reference decoder rejects it).

An encoder MUST set FlagExt if and only if the frame carries at least one
extension; the reference encoder derives the bit from the presence of
extensions, overriding whatever the caller supplied. A receiver MUST
tolerate FlagExt set with an empty (zero-size) extension block, although a
conforming sender never produces one.

**0x20** was the FlagMore fragment bit in an earlier draft and is now retired:
version 1 assigns it no meaning and defines no reassembly mechanism. It is not
a known bit. A v1 encoder MUST NOT set it, and a v1 receiver MUST reject a
frame that carries it exactly as it rejects any unimplemented critical bit
(§10.13, decoder rule 5) — it MUST NOT deliver the payload. A future
fragmentation mechanism must claim a bit afresh (Appendix B, Q23).

### 10.5.1 The mask-on-decode rule

A receiver MUST **clear** — not merely disregard — any advisory bit it does
not implement, before the decoded frame is handed to anything above the
frame layer or re-encoded. "Ignored" has to mean *gone*.

*Why.* Kept, unknown advisory bits would let a caller act on a flag whose
meaning it cannot know, and (found by fuzzing the reference implementation)
they make a decoded frame impossible to re-encode, because a correct encoder
refuses to emit bits it does not understand. That breaks every
decode-then-send path — store-and-forward, relay, test round-trips — which is
exactly the forward compatibility the advisory nibble exists to provide: a
station meeting a newer peer could relay nothing.

Dropping advisory bits MUST NOT loosen the critical rule: a critical bit the
receiver does not implement is still a rejection.

### 10.5.2 FlagAuth

FlagAuth declares that an authentication trailer follows the payload. The
frame layer does not delimit the trailer: its length and construction are
determined by the authentication suite selected for the session (see the
`ExtAuthSuites` / `ExtAuthSuiteSelect` extensions, §10.10.3). A decoder
therefore leaves the trailer octets at the end of the payload and keeps the
flag (a relay re-encodes the frame as it came, §10.10.4); the split is the
authentication layer's to make.

**A station MUST NOT act on a frame bearing FlagAuth unless an
authentication suite has been selected for the session the frame cites.**
Without the suite it cannot tell payload from trailer, and it cannot check
the tag the sender thought worth sending. Such a frame is dropped whole, of
whatever type, and nothing is transmitted for it: no payload delivered or
held, no poll answered, no CONNECT answered or refused, no session opened,
closed or kept alive (§30.8), no host event. A relay repeats it all the
same, on the route alone (§10.10.4). Version 1 defines no suite and no way
to select one (§30.13), so a version-1 station drops every such frame it is
addressed by; a later revision that selects a suite accepts the flag in that
session and in no other.

> **Why drop, when the flag is defined:** the reference once acted on such a
> frame with the flag ignored. A DATA frame's trailer reached the host as
> data nobody had sent, and the frame was believed without the check its
> sender had asked for. Left so, that would be what every version-1 station
> in the field did to an authenticated frame for as long as it ran.
>
> **Why a CONNECT is not refused instead:** the flag is a critical bit the
> station cannot honour, and a frame bearing any other such bit is rejected
> without an answer, a CONNECT included (§10.13, rule 5). No design for the
> flag sets it on a CONNECT: a suite is selected by the answer to one.

---

## 10.6 Length

Restating §10.2 as the normative rules:

* Length counts every octet of the PDU, from the Type octet through the last
  octet of the payload (and trailer, if any). Minimum 9; maximum 8192.
* A sender MUST set Length to the exact encoded size.
* A receiver MUST reject a frame whose Length does not equal the number of
  octets delivered. Anything that does not parse exactly is refused rather
  than guessed at: the receiver cannot distinguish a corrupted frame from a
  hostile one.
* The physical layer delivers exact-length PDUs: any padding a waveform
  adds for coding is removed below this layer, by the waveform, before
  delivery (§10.2, §20.8.9). The frame layer never trims a long buffer down
  to Length; it rejects it.
* Any station, at any version, MUST be able to read Length from octets 2–3
  of any frame (§10.1).

---

## 10.7 Session identifier

Octets 5–8 carry a 32-bit session identifier. At the frame layer the value
is opaque: it is present on every frame, and its assignment, lifetime and
matching rules are defined by the session layer (chapter 30, §30.3). Its
purpose at this layer is structural — session frames (§10.8.2) carry no
callsigns, so the session identifier is what names the link, which is why it
lives in the fixed header rather than the body.

---

## 10.8 Body

The body immediately follows the 9-octet header. Its layout depends on the
frame type, in this fixed order:

1. addressing fields (§10.8.1 or §10.8.2, by type);
2. a Reason octet, on the four types that carry one (§10.8.3);
3. an extension block, if and only if FlagExt is set (§10.10);
4. the payload: all remaining octets to the end of the PDU. A frame with no
   remaining octets has an empty payload. The frame layer permits a payload
   on every type; whether one is meaningful on a given type is the session
   layer's business, and a v1 receiver tolerates a payload anywhere the
   format allows one, ignoring it on types that assign it no meaning
   (§30.13).

Truncation anywhere — a body that ends inside any of these fields — MUST be
rejected.

### 10.8.1 Addressed frames

Types whose "Addressing" column in §10.3.1 reads *callsigns* (ID, CONNECT,
CONNACK, DISC, DISCACK, BEACON, CQ, PING, PONG — and every type not
explicitly listed as a session type, including all extension and
experimental types) carry:

```
octet  9        SrcLen (0..255)
octet  10       DstLen (0..255)
octets 11..     Src    (SrcLen octets)
        ..      Dst    (DstLen octets)
```

A length of 0 encodes an absent identifier ("not stated"); which types
permit an absent source or destination is the session layer's business. A
non-empty identifier MUST satisfy §10.12.

### 10.8.2 Session frames

Types DATA, ACK, NAK, SREJ and MODE carry no callsigns. In their place:

```
octets  9..10   Seq  (uint16)
octets 11..12   Ack  (uint16)
```

Semantics are given in §10.9. An encoder MUST NOT emit callsigns on a
session frame; the reference encoder silently drops any that are supplied.

**A session frame says which end of the session sent it**, in FlagAnswerer
(0x02, §10.5): clear from the station whose CONNECT gave the session its
identifier, set from the station that answered that CONNECT. With no
callsigns, the session identifier is all a session frame is addressed by,
and it is the same in both directions; the flag is what tells the two
apart. It costs no octet. The frame layer carries the bit and does nothing
else with it: which value a station sends, and that it drops a session frame
bearing its own, are the session layer's rules (§30.3). A relay re-encodes
the frame with the bit as it arrived (§10.10.4).

The bit is in the advisory nibble because a frame can be parsed without
knowing it, not because acting on it is optional: every version-1 station
sets it and checks it. There is no "unmarked" session frame. One with the
bit clear *is* marked, as the calling station's.

*Why.* The session identifier names the link, so a long station identifier
costs airtime only when a session is set up and when the station identifies,
rather than on every frame. With 40-octet identifiers, a v1 DATA frame body
is 4 octets of overhead instead of 82.

### 10.8.3 Reason octet

Exactly four types carry a Reason octet (values in §10.11), placed
immediately after the addressing fields: **CONNACK, DISC, DISCACK, NAK.**
The octet is always present on these types, including on success
(`ReasonNormal`, 0x00). No other type carries one.

---

## 10.9 Sequence numbers and cumulative acknowledgement

Seq and Ack are 16-bit sequence numbers that wrap. All comparisons use
serial-number arithmetic: sequence number *a* is less than or equal to *b*
iff `int16(b - a) >= 0` (two's-complement, 16-bit). A session may therefore
run past 65535 frames without comparisons inverting; the usable window is
correspondingly bounded well below 32768 outstanding frames.

* **Seq** numbers the frame itself (assignment rules are the session
  layer's).
* **Ack is cumulative and inclusive:** it acknowledges the frame numbered
  Ack *and every frame before it* in serial-number order. One
  acknowledgement confirms a run of frames, and an acknowledgement rides
  along on any session frame flowing the other way — every session frame
  carries the sender's current cumulative Ack, whatever its type.
* **Ack never cites a frame that was not transmitted.** A conforming station
  stamps the field from its contiguous delivery point, which only a frame
  that was sent to it can advance, so Ack is never serially above the highest
  DATA sequence number the other station has transmitted in the session (0
  before the first). A station that reads the field MUST check it against
  that number, and MUST ignore a frame that fails the check; the session
  layer's rule is §30.5.4.

> **Note.** Ack is cumulative and inclusive: *everything up to and including*
> Ack has arrived, and the SREJ bitmap (below) begins at Ack + 1. The reference
> wire package's own documentation states the same.

### 10.9.1 ACK

An ACK frame carries the cumulative acknowledgement in its Ack field and an
empty payload. It asserts: every frame with sequence number ≤ Ack (serially)
has been received.

### 10.9.2 SREJ

A SREJ (selective reject) frame carries the same cumulative Ack, plus a
payload bitmap describing the frames *above* Ack:

* Bit *i* of the bitmap (octet `i / 8`, bit position `i % 8`,
  **least-significant bit first within each octet**) refers to sequence
  number `Ack + 1 + i`.
* A **set** bit means that frame is missing and must be retransmitted.
* A **clear** bit, where the sender reads it (below: not above the poll the
  SREJ answers), means that frame has arrived and MUST NOT be sent again —
  a SREJ acknowledges the holes' neighbours as firmly as the cumulative Ack
  acknowledges the run below it.
* The bitmap covers sequence numbers `Ack + 1` through the highest sequence
  number the receiver holds; it is a whole number of octets, and the bits
  of the final octet beyond that sequence number are padding and MUST be
  sent as **ones**.

**A clear bit is only ever a frame the receiver holds.** That is what the
padding rule is for: a clear bit means "arrived", and a SREJ can reach its
sender late, or twice, after frames have been sent that the receiver had
not seen when it made the reply. Padding sent as zeros would say of those
that they had arrived. A receiver that pads with zeros is not conforming,
and nothing in the frame lets the sender detect it (§30.5.5; §40.1.7 is a
vector).

A sender interpreting a SREJ MUST all the same bound the bitmap by the
sequence number of the poll the SREJ answers — the last frame of the
transmission it has just made — and disregard bits beyond that. The bound
is older than the padding rule and is kept beside it: it is the one check
that does not rest on what the receiver sent.

A retransmission can be a single old frame, and the SREJ answering it can
have its Ack above that frame. The sender then reads **no** bit of the bitmap:
the Ack still acknowledges everything up to it, and "poll − Ack", which
wraps there, MUST NOT be taken for the bitmap's length (§30.5.5). The Ack of
a SREJ is checked as any Ack is (§10.9), against the highest sequence number
transmitted in the session, before the bitmap is read.

---

## 10.10 Extensions (TLV)

Extensions carry negotiated and optional parameters. They are present on the
wire if and only if FlagExt is set.

### 10.10.1 Encoding

When FlagExt is set, the extension block appears after the addressing fields
and the Reason octet (if any):

```
2 octets   BlockSize (uint16): total size of the TLVs that follow,
           in octets, not counting these two
           ...TLVs, concatenated, exactly BlockSize octets...
```

Each TLV is:

```
1 octet    Type   — high bit (0x80) set = critical, clear = optional
1 octet    Length (0..255)
N octets   Value
```

TLVs are parsed until the block is exhausted. A block that ends inside a TLV
header or value MUST be rejected; so must a block whose BlockSize overruns
the frame. A zero-length value is legal. Duplicate types are not rejected;
a receiver looking up an extension by type uses the first occurrence.

### 10.10.2 Critical and optional semantics

> **Ratified by the maintainer, 2026-08-13** (path-sounding decision):
> the requirement that conforming stations parse the extension block and
> skip unknown optional TLVs is settled protocol, fixed before first
> publication precisely because it is free now and never will be again.
> It is what allows measurement TLVs (and any future optional extension)
> to deploy without a version bump. This also resolves decision D2 of
> the ACK/ladder design document.

The high bit of the TLV type octet marks it critical:

* **Critical (0x80 set):** a receiver that does not implement this extension
  MUST NOT act on the frame as though it understood it. Where the frame is
  one that a reason-carrying reply answers — in v1, only a CONNECT, whose
  CONNACK can carry `ReasonUnsupportedCritical` — the refusal SHOULD say so;
  everywhere else a v1 station rejects locally and transmits nothing (§10.3
  note). A sender marks a parameter critical when proceeding without it
  would be wrong; the refusal rule is what makes negotiation safe — the
  alternative is a peer that carries on and produces a subtly broken
  session.

  The v1 reference session layer performs this check: on a CONNECT it
  would otherwise accept (§30.4.3) it calls `UnknownCriticalExtensions`,
  and refuses one carrying an unimplemented critical extension with a
  CONNACK bearing `ReasonUnsupportedCritical`. The only critical extension
  a v1 reference station emits is ExtPath (§10.10.4), which every
  reference station implements, so between reference stations the refusal
  never arises: only another implementation's CONNECT, carrying a critical
  extension the reference lacks, reaches it. Every other frame for the
  station (§30.3) that carries one is dropped, and nothing is transmitted
  for it: before it is acted on, and before a wait can take it for the
  reply it is waiting for. Relaying (§10.10.4) comes first and is not
  affected, since a relay acts on the route alone, which it implements.
  The enforcement is otherwise in place for the exchanges —
  authentication, a NAK-bearing revision — that will use it.
* **Optional (0x80 clear):** a receiver that does not implement this
  extension MUST ignore it **but preserve it** through decode: unknown
  optional extensions survive parsing intact.

*Why preserved.* A future authentication trailer will cover the extension
block, so an unknown optional extension that was silently stripped would go
undetected — preservation is what makes stripping detectable.

Note that extensions and frame types use different conventions for the same
idea, because they are separate namespaces with different pressures: a frame
type is partitioned by range, which buys room for an experimental block that
can never collide with a future assignment; an extension type has only one
octet and needs no such block, so the high bit alone marks it critical — the
convention IPv6 options and TLS extensions both use.

### 10.10.3 Assigned extension types (version 1)

| Value | Name              | Meaning |
|------:|-------------------|---------|
| 0x01  | ExtVersions       | Versions the sender speaks. |
| 0x02  | ExtAuthSuites     | Authentication suites offered. |
| 0x03  | —                 | Reserved: the optional-form base of 0x83. Not assigned a name by the reference (Appendix B, Q6). |
| 0x04  | ExtNonce          | Session nonce, ≥ 8 octets. |
| 0x05  | ExtKeyID          | Key identifier. |
| 0x08  | ExtMaxRecvPayload | Largest payload the sender can receive. |
| 0x09  | ExtARQWindow      | Receive window depth. |
| 0x0A  | ExtCompression    | Algorithm and dictionary identifier. |
| 0x0B  | ExtCapability     | Measured receive capability. |
| 0x0C  | ExtDuration       | Expected channel occupancy, units of 100 ms. |
| 0x0D  | ExtHopLimit       | Forwarding limit; senders emit 0. |
| 0x0E  | —                 | Reserved: the optional-form base of 0x8E. A route is never advisory, so no optional form is assigned. |
| 0x83  | ExtAuthSuiteSelect| Authentication suite selected (critical form of 0x03). |
| 0x8E  | ExtPath           | Digipeater route and position along it. Critical. §10.10.4. |

The critical form of an assigned number is the same number with 0x80 set;
which form a sender uses expresses whether the receiver may proceed without
understanding it. That is an **assignment convention, not a matching
rule**: on the wire, extension type identity is the full octet. The
reference lookup (`Frame.Extension`) and the unknown-critical enumeration
(`UnknownCriticalExtensions`) compare all eight bits and never mask the
high bit, so 0x04 and 0x84 are distinct types — a receiver that implements
ExtNonce (0x04) but has not been taught its critical form treats 0x84 as an
unknown critical extension and refuses per §10.10.2.

### 10.10.4 ExtPath — digipeater route (0x8E, critical)

A frame relayed through intermediate stations carries the route it is to take
and how far along that route it has already come.

```
1 octet    OriginLength (1..255)
N octets   Origin — the callsign of the station that FIRST transmitted this
                   frame, encoded as §10.12. Stamped by the originator and
                   never rewritten by a relay.
1 octet    Next  — index into the hop list of the station that must relay
                   this frame next. 0 = not yet relayed. Next == HopCount
                   means the route is complete and the next station to
                   receive the frame is its destination.
1 octet    HopCount (1..2)
then, HopCount times:
  1 octet  Length (1..255)
  N octets Callsign, encoded as §10.12
```

The value MUST be consumed exactly: an octet remaining after the last hop
means sender and receiver disagree about the layout, and a receiver that
guesses which of them is right delivers a frame by a route nobody chose.

**Why the origin leads the value.** Session frames (DATA, ACK, SREJ — §10.8.2)
carry no Src on the wire, so a routed one cannot otherwise be attributed to a
sender. The attribution that matters most is a station recognising its OWN
frame: the originator is by construction within range of the first relay, so
it hears that relay repeat its own DATA onward, and on a one-hop route the
repeated frame is otherwise indistinguishable from the peer's data to it.
Without Origin the originator would accept its own payload as received — a
delivered frame that was never sent by the peer, which §20.9.1 and §20.9.3
forbid absolutely.
Origin was added to the layout after that failure was demonstrated; an
implementation of the earlier layout reads OriginLength where it expects Next
and refuses the frame, which is the intended outcome — a station that cannot
attribute a routed frame MUST NOT act on it. Routing stations therefore
upgrade together. Direct sessions carry no ExtPath and are unaffected.

**Constraints.** `Origin` MUST be a valid callsign (§10.12) and MUST be the
transmitting station's own on the frames it originates. `Next` MUST be in
`0..HopCount`. `HopCount` MUST be 1 or 2. No callsign may appear twice in one
route — that is a loop the hop limit (0x0D) cannot see, because each pass
through the repeated station looks like a fresh one. A route naming the
frame's own destination, or the station constructing it, MUST be refused by
the sender.

**Receiving a routed frame.** A station MUST NOT act on a routed session frame
whose `Origin` names itself: that is its own transmission returned off a relay.
A station MUST NOT act on a routed frame that has not completed its route
(`Next < HopCount`) even when it can hear the frame and is its destination —
exactly as §30.4.3 requires for a CONNECT still in transit, which is neither
answered nor refused. This holds for every type: an ID, a CONNACK, a DISC, a
DISCACK or a PING heard mid-route is no more its destination's to act on than a
DATA frame is, and it does not count as hearing the peer (§30.8). Only the
station named at `Next` acts on such a frame, by relaying it. Nor MUST a
station act on a frame whose route it cannot decode, since it cannot tell
whether the frame has arrived; the one answer such a frame draws is the refusal
of a CONNECT (§30.4.3).

> **Why every type:** the reference held only the session frames and CONNECT to
> this. Where the two ends of a routed session heard each other as well as the
> relay, a DISC was answered from the direct copy, that answer keyed into the
> relay's repeat, and the DISC then answered again from the relay's copy; and a
> refusing CONNACK ended a call before the relay had carried it.

**Why critical.** An advisory route would let a station that does not
implement relaying receive a relayed frame and deliver it as though it had
arrived directly. The operator is then credited with a contact by a path they
did not choose and cannot see. A refused frame is a link that does not come
up; a silently mis-attributed one is a log that lies. Accordingly a station
that does not implement ExtPath refuses the frame per §10.10.2, answering a
CONNECT with `ReasonUnsupportedCritical`.

**Relaying.** A station relays a frame only when the callsign at `Next` names
it. It increments `Next`, re-encodes, and transmits; it MUST NOT otherwise
alter the frame, and in particular MUST NOT rewrite `Origin` or change a
flag it implements: FlagAnswerer on a session frame is the sending end's
mark (§30.3) and is repeated as it arrived, as FlagAuth is (§10.5.2). A station MUST
NOT relay a frame it originated, and MUST NOT relay a frame whose route it
cannot parse.

"A frame it originated" is judged by `Origin` as well as by Src, against every
callsign the relay answers to: DATA, ACK and SREJ carry no Src, and `Origin` is
all that says whose they are.

**What is relayed.** A relay repeats the frames calls, sessions and their
teardown are made of: ID, CONNECT, CONNACK, DATA, ACK, NAK, SREJ, MODE, DISC
and DISCACK. It MUST NOT repeat a frame of any other type, whatever route it
carries: not CQ, BEACON, PING or PONG, and not a type it does not know.

> **Why a list:** a relay that repeats whatever names it puts anything on the
> air for anybody. The types left out have no use behind a relay. A CQ and a
> datagram are for every station in range and are sent without a route, and a
> BEACON that has one is delivered to nobody (§30.15.3). A probe asks how its
> sender is heard, and through a relay it would measure the relay. ID stays in
> although it names no destination: a routed session that is idle lives on the
> identification each end sends citing it (§30.8), and an endpoint out of the
> other's range is heard only through the relay.

**How often.** A relay MUST repeat every frame it is named to carry, every time it hears
one, except while it waits for a reply of its own, or once its airtime for
others is spent (both below) — there is no
duplicate suppression, for any frame type. The relay is the
endpoints' only path and never learns whether an earlier repeat arrived, so a
frame heard again is a retransmission it must carry, not a copy it already
delivered. This was measured: with a 30-second suppression window, a single
lost onward copy of a CONNECT left every one of the caller's retransmissions
swallowed and the routed call dead within its retry budget. An ARQ
retransmission of DATA differs from the original in its Ack field at most
(§30.5.7) and could not be told from a duplicate in any case. The destination
already tolerates a genuine repeat: a CONNECT citing its current session is answered again without
touching session state (§30.4), and a repeated DATA is dropped by ordinary
sequence-number reassembly. The only cost of repeating a true duplicate is
airtime; the cost of suppressing a retransmission is the session. Loop safety
rests on `Next`, `HopCount`, `Origin` and the rule that a station never relays
a frame it originated — not on suppression.

The one exception is a relay that is itself waiting for a reply — to a call
of its own, a data group of its own, its own teardown, or a probe of its own
(§30.4, §30.5, §30.10.1, §30.13). It MAY leave unrepeated what it hears
during that wait, and the reference does, then and afterwards: a keyup for a
third party while its own reply may be arriving would land on that reply, and
a repeat held back until the wait ends would go out stale. The endpoints' own retransmissions recover
the frame, and the relay carries those once its wait is over. A station that
relays for others while working sessions of its own therefore costs the
others retransmissions; one that must carry every frame makes no calls.

**How much.** A relay MUST bound the time for which other stations can keep its
transmitter keyed, and MUST NOT leave that bound to a setting that removes it.
The reference keeps a store of 10 minutes of transmitter time, full when it
starts: each transmission that repeats draws from it for as long as it keys,
identification included, and it fills again at one second for every ten that
pass **[guidance as to the figures; having a bound is REQUIRED]**. While
nothing is left the relay repeats nothing, and it transmits nothing to say so:
to the endpoints it is a relay that has been switched off, and their own
retries end the call or the session.

> **Why, and why these figures:** nothing in a frame says who sent it that a
> stranger could not write there too, so a relay cannot tell traffic from
> abuse, only add up its own airtime. Inside the bound it repeats whatever
> frame of those types names it, an identification forged in another
> station's name included. Unbounded, a station that feeds a relay
> frames keeps it keyed for as long as it likes. What an ordinary transfer
> takes, computed from the reference waveform and not timed on the air: at
> anyradio and QAM16-3/4 a full group is 4.89 s keyed and its acknowledgement
> 0.78 s, and the relay repeats both, 37% of the clock if each of the four
> turnarounds takes a second. The same figures make ten minutes about 105 groups, 190 kB, and at
> BPSK-1/2, with frames of the same size, 40 kB, for all who use the relay
> together. The
> bound is then 16 minutes keyed in the first hour and 6 in each hour after. A
> single transfer larger than the store fails part-way through a relay.

A relay SHOULD repeat the frames it decodes from one incoming transmission in
one transmission of its own, in the order it received them, and SHOULD
assemble that transmission only once its carrier sense has found the channel
clear, so it holds every frame the incoming transmission carried. Its own
identification, when due (§30.7), SHOULD share that transmission and precede
the repeats. Where a transmit-time limit will not let the identification and
the repeats share one transmission, the identification SHOULD go alone, ahead
of them, and the repeats together; only repeats that do not fit one
transmission by themselves are split, in order. A carrier drop then falls
before the first repeat rather than inside the group, ahead of its last frame —
the one carrying the poll (§30.5.7), or the CONNACK a caller is waiting for.

> **Why one transmission in, one out:** a relay that keyed each repeat on
> its own split what the sender had kept together. A review of the reference
> found its relay keying [ID] [ID] [CONNECT] and then [ID] [CONNACK] for
> endpoints that had sent [ID, CONNECT] and [ID, CONNACK] each as one
> transmission, which put the relayed CONNACK 0.5–0.6 s after a carrier drop:
> inside the 0.86–0.93 s for which a measured radio stays deaf after any
> incoming carrier drops (§30.7). The grouping is only as good as the relay's
> carrier sense. Through an open squelch an FM carrier arrives as quieting,
> not as added energy, and a relay whose carrier sense measures only added
> energy finds the channel clear after the first frame it decodes and keys
> over the rest. The reference's did, until its carrier sense took quieting
> as occupancy too, as its receiver's gate does (§20.9.2): replayed over
> two-station open-squelch recordings, a relay holding one decoded frame
> with more of the same transmission to come would have waited it out in
> 76 of 76 cases, against 2 before. Two limits remain. It still reads clear
> where frames arrive as loud as the hiss on a profile that leaves no band
> under its lowest carrier to hear the quieting in. And where the far
> carrier quiets the hiss only a little it can still read clear: in the one
> run flagged as a degraded path, 4 of 6 requests made over the far carrier
> still keyed.

**Obligations of a relaying station.** Repeating another station's traffic is
a transmission by the relay, made under its operator's licence. Carrier sense,
any transmit time limit, and station identification apply to it exactly as
they do to the relay's own traffic. Nothing about them is relaxed because the
payload belongs to a third party.

**Direction.** A route is directional. A station answering a call that arrived
by a route replies along the reverse of it: `A -> D1 -> D2 -> B` is answered
`B -> D2 -> D1 -> A`. That holds for a refusal as much as an acceptance, and
whatever route the answering station's own session or call is using
(§30.4.3).

---

**Value formats.** Version 1 assigns meanings, not layouts: apart from
ExtNonce (≥ 8 octets), ExtVersions (one octet per version offered, as the
vector of §40.1.2 shows), and **ExtPath (§10.10.4)**, the value encodings
above are deliberately unspecified. An extension's value format MUST be
specified before any sender emits it (Appendix B, Q24) — which is why ExtPath
is specified here: the reference implementation emits it. The reference also
emits **ExtCapability** (0x0B), on the PING and PONG of its channel-sounding
probe, with a layout this document does not yet specify. That departs from
the rule just stated, and is flagged rather than hidden (§30.13; Appendix B,
Q26).

An encoder MUST refuse a value longer than 255 octets, and an extension
block longer than 65535 octets.

---

## 10.11 Reason codes

A Reason is one octet, carried on CONNACK, DISC, DISCACK and NAK (§10.8.3).

*Why one octet is worth its airtime.* It turns "the far end did not answer"
into "the far end is busy" — the difference between an operator retrying
blindly for half a minute and knowing to come back later.

| Value | Name                      | Meaning |
|------:|---------------------------|---------|
| 0x00  | ReasonNormal              | Normal; no error. |
| 0x01  | ReasonBusy                | Busy. |
| 0x02  | ReasonUnsupportedVersion  | Unsupported protocol version. |
| 0x03  | ReasonUnsupportedCritical | Unsupported required capability (unknown critical type, flag or extension). |
| 0x04  | ReasonNotAccepting        | Not accepting connections. |
| 0x05  | ReasonAuthRequired        | Authentication required. |
| 0x06  | ReasonAuthFailed          | Authentication failed. |
| 0x07  | ReasonRetryLater          | Retry later. On a CONNACK, not a refusal (§30.4.4). |
| 0x08  | ReasonProtocolError       | Protocol error. |
| 0x09  | ReasonIdleTimeout         | Idle timeout. |

Values 0x0A–0xFF are unassigned. A receiver MUST accept and report an
unassigned reason value verbatim (there is nothing to reject: the frame is
well-formed; the code is information for the operator).

---

## 10.12 Callsign encoding and validity

A station identifier on the wire is a length-prefixed octet string, 0–255
octets (§10.8.1); zero length means absent.

A non-empty identifier is valid iff:

* it is 1–255 octets long;
* it is well-formed UTF-8; and
* no character in it is a control character (Unicode general category Cc:
  U+0000–U+001F and U+007F–U+009F), a format character (general category
  Cf, which includes the bidirectional embeddings, overrides and isolates
  and the zero-width characters), or a character with the Unicode
  White_Space property (which includes U+0020 SPACE, U+00A0 NO-BREAK
  SPACE, U+0085 NEXT LINE and U+2028 LINE SEPARATOR).

That is the complete rule. Every other character is permitted: an
identifier is not required to be ASCII. The categories and the property are
those of the Unicode version an implementation uses; the reference uses
Unicode 15.0.0. A character assigned in a later version may be refused by
one implementation and accepted by another, so such an identifier is not
interoperable. A code point an implementation's tables leave unassigned is
in none of these classes and is accepted: the reference accepts every code
point Unicode 15.0.0 leaves unassigned, U+2065 among them. An implementation
whose tables make the same code point a format or space character rejects
the frame at decode (§10.13, rule 7).

*Why these exclusions, and only these.* Callsigns arrive from the air and
are echoed into host protocols that are line- and space-delimited, so an
identifier carrying whitespace or control characters would let a remote
station inject text into a client's command stream — and not only ASCII
whitespace: a client that splits on any Unicode whitespace, as the
reference's own command parser does, reads a no-break space or a line
separator as a field boundary. Control characters reach operators'
terminals, where the C1 controls CSI (U+009B) and OSC (U+009D) begin
escape sequences. Format characters are invisible: a bidirectional
override makes one callsign display as another. And the classes are
defined over characters, so an octet string that is not UTF-8 cannot be
checked at all. The receiver MUST reject such an identifier at decode time
rather than trusting every consumer downstream to escape it. Beyond that,
the rule is a structural bound, not a policy: fixed six-character
callsigns are an AX.25 restriction that nothing here inherits. Portable
prefixes with slashes (`DL/N0CALL/P`), SSIDs (`SM0ABC-10`), tactical
addresses and organisational identifiers are all ordinary identifiers;
which of them are acceptable is the application's business, so that users
outside one particular network are not boxed in by its conventions.

Further rules:

* **Case is preserved** exactly as transmitted. Comparison is
  case-insensitive **in ASCII alone**: the letters a–z match A–Z, and
  every other octet, each octet of a non-ASCII character included, must
  match exactly. This is what *case-insensitively* means wherever this
  specification uses it of an identifier — destination matching (§30.3),
  the broadcast names below, and the crossed-call tiebreak (§30.4.3),
  which orders the two identifiers so folded octet by octet. Unicode case
  folding is not used: it differs between libraries and Unicode versions
  (under one, U+212A KELVIN SIGN matches `K`), and two stations that
  disagreed about whether two identifiers are equal, or which sorts first,
  would disagree about where a frame was addressed or which crossed call
  survives.
* Comparison is otherwise **exact**, after trimming surrounding whitespace.
  The trim exists for host-supplied strings (an operator's configuration, a
  client command) and is by construction a no-op on anything that arrived
  from the air, since a valid on-air identifier cannot begin or end with
  whitespace — there is no contradiction with the validity rule above. No
  prefix matching, no stripping of SSIDs or portable indicators, because
  those carry meaning only the application understands. `N0CALL` and
  `n0call` are the same station; `N0CALL` and `N0CALL-1` are not.
* A destination of `CQ` or `ALL` (compared case-insensitively) addresses
  more than one station (broadcast).
* An encoder MUST validate non-empty identifiers before emission; a decoder
  MUST validate non-empty identifiers on receipt. Both refuse rather than
  repair.

---

## 10.13 Decoder requirements

A conforming decoder, given a delivered frame:

1. MUST reject a buffer shorter than 9 octets.
2. MUST reject a frame whose Length field does not equal the delivered
   size (checked before anything version-specific).
3. MUST reject, without acting on any version-specific field, a frame whose
   Version it does not implement — while still being able to skip it by
   Length (§10.1, §10.4).
4. MUST classify an unknown Type by range (§10.3): reject-and-report below
   0xC0, ignore silently at 0xC0 and above.
5. MUST reject a frame carrying an unimplemented critical flag bit (in v1:
   0x10 and the retired 0x20), and MUST clear unimplemented advisory bits
   (§10.5.1).
6. MUST reject truncation anywhere in the body: inside the callsign length
   octets, the callsigns, the Seq/Ack fields, the Reason octet, the
   extension block header, or any TLV.
7. MUST validate non-empty callsigns (§10.12).
8. MUST preserve unknown optional extensions and be able to enumerate
   unknown critical ones for refusal (§10.10.2).
9. MUST treat everything after the parsed fields as opaque payload.
10. Anything accepted MUST re-encode: a decoded frame that cannot be
    serialised again means the decoder invented state the format cannot
    carry. (This is the fuzzing invariant of the conformance suite:
    decode → encode → decode is the identity on Type, Version, Session and
    Payload.)

The rules are applied **in the order listed**, and the first that fires
decides the disposition. In particular rule 4 classifies an unknown type
before the flags or the body are examined at all (the reference decoder
returns from the type check without parsing further), so a truncated or
reserved-flag frame of an unknown *optional* (≥ 0xC0) type is ignored
silently, not rejected — same drop, different reporting.

The distinct rejection outcomes are deliberately distinguishable, because
the correct responses differ: a version mismatch deserves a reply naming the
versions the receiver speaks; an unknown critical type or extension deserves
a refusal with `ReasonUnsupportedCritical`; an unknown optional type
deserves silence. *Deserves*, not *draws*: in version 1 the distinctions
surface in the station log, because only a CONNACK can carry a reason onto
the air (§10.3 note, §30.13). The decoder keeps the outcomes separable so
that the day a refusal has a vehicle, no decoder needs to change.

---

## 10.14 Frame check sequence (CRC-16)

The frame layer carries no checksum of its own. Integrity is the physical
layer's responsibility, and a frame that reaches the frame layer has
already been verified (§30.1); CRC octets, where a waveform uses any, are
never part of the PDU or counted by Length. Whether a whole-PDU CRC exists
on the air at all is a property of the waveform, and each waveform chapter
states it:

* **sterna-OFDM (chapter 20) transmits no whole-PDU CRC.** The PDU rides
  unmodified as the burst payload, and integrity is provided by the PHY
  header CRC-16 and the per-block CRC-16s — see §20.8.9, which is the
  normative statement of that seam.
* The M0 bring-up FSK waveform (a cable-test waveform of the reference
  source tree, not otherwise specified by this document) appends a CRC-16
  trailer, big-endian, covering the waveform's own 16-bit length field
  followed by the entire PDU.

The algorithm is defined here, once, because every CRC in sterna — at
either layer — is this exact variant, so an independent implementation has
a single definition to check against.

Parameters (CRC-16/CCITT-FALSE):

* width 16; polynomial 0x1021 (x¹⁶ + x¹² + x⁵ + 1);
* initial value 0xFFFF;
* no input reflection, no output reflection; final XOR 0x0000;
* data processed most-significant bit first.

Reference algorithm:

```
crc = 0xFFFF
for each octet b:
    crc = crc XOR (b << 8)
    repeat 8 times:
        if crc & 0x8000: crc = (crc << 1) XOR 0x1021
        else:            crc = crc << 1
    (crc is truncated to 16 bits throughout)
```

Check value: the CRC of the ASCII string `123456789` is **0x29B1**. The CRC
of the empty input is 0xFFFF.

### 10.14.1 Worked example

Single octet 0x01:

```
initial                      crc = 0xFFFF
xor-in (0x01 << 8)           crc = 0xFEFF
shift 1  (msb set)           crc = 0xEDDF
shift 2  (msb set)           crc = 0xCB9F
shift 3  (msb set)           crc = 0x871F
shift 4  (msb set)           crc = 0x1E1F
shift 5  (msb clear)         crc = 0x3C3E
shift 6  (msb clear)         crc = 0x787C
shift 7  (msb clear)         crc = 0xF0F8
shift 8  (msb set)           crc = 0xF1D1
```

CRC16(0x01) = **0xF1D1**. CRC values over complete frames appear with the
worked examples in §10.15.

---

## 10.15 Worked examples

Every octet below was produced by the reference implementation; these
examples double as test vectors, and `vectors/main_test.go` holds each dump,
its length and its quoted CRC-16 to what the encoder emits. The quoted
CRC-16 values are computed over the whole PDU exactly as shown, as a
checking aid for fresh implementations; they are not octets of the PDU, and
the sterna-OFDM waveform does not transmit them at all (§10.14, §20.8.9).

### 10.15.1 CONNECT with an extension

CONNECT from `SM0ABC-7` to `N0CALL`, session 0x5EBA0001, one extension
(ExtNonce, 8 octets 0x0A..0x11). 37 octets; CRC-16 = 0x2276.

```
offset  octets                    field
 0      02                        Type      = 0x02 CONNECT
 1      01                        Version   = 1
 2..3   00 25                     Length    = 37 (whole PDU)
 4      40                        Flags     = FlagExt
 5..8   5e ba 00 01               Session   = 0x5EBA0001
 9      08                        SrcLen    = 8
10      06                        DstLen    = 6
11..18  53 4d 30 41 42 43 2d 37   Src       = "SM0ABC-7"
19..24  4e 30 43 41 4c 4c         Dst       = "N0CALL"
25..26  00 0a                     BlockSize = 10
27      04                        TLV type  = 0x04 ExtNonce (optional: high bit clear)
28      08                        TLV len   = 8
29..36  0a 0b 0c 0d 0e 0f 10 11   TLV value
```

### 10.15.2 DATA with piggybacked acknowledgement

DATA on session 0x5EBA0001, Seq 7, cumulative Ack 3, FlagHasData, payload
`HELLO`, from the station that sent the session's CONNECT (FlagAnswerer
clear; from the answering station the flags octet would be 0x0A).
18 octets; CRC-16 = 0x55F7. Note: no callsigns — 4 octets of body
overhead before the payload.

```
offset  octets            field
 0      04                Type    = 0x04 DATA
 1      01                Version = 1
 2..3   00 12             Length  = 18
 4      08                Flags   = FlagHasData
 5..8   5e ba 00 01       Session = 0x5EBA0001
 9..10  00 07             Seq     = 7
11..12  00 03             Ack     = 3 (frames ..1,2,3 all confirmed)
13..17  48 45 4c 4c 4f    Payload = "HELLO"
```

### 10.15.3 DISCACK with a reason

DISCACK from `SM0ABC-7` to `N0CALL`, session 0, reason `ReasonIdleTimeout`.
26 octets; CRC-16 = 0x0E7E.

```
offset  octets                    field
 0      08                        Type    = 0x08 DISCACK
 1      01                        Version = 1
 2..3   00 1a                     Length  = 26
 4      00                        Flags   = none
 5..8   00 00 00 00               Session = 0
 9      08                        SrcLen  = 8
10      06                        DstLen  = 6
11..18  53 4d 30 41 42 43 2d 37   Src     = "SM0ABC-7"
19..24  4e 30 43 41 4c 4c         Dst     = "N0CALL"
25      09                        Reason  = 0x09 ReasonIdleTimeout
```

---

## 10.16 Conformance

The test files of the reference `wire/` package are the conformance suite
for this chapter. An independent implementation is conforming when it
exhibits, at minimum, every behaviour those tests assert, including:

* round-tripping addressed and session frames without alteration;
* Length authoritative and peekable, disagreement rejected;
* a future Version skippable (Length still readable) but never acted on;
* unknown Types classified by range;
* a set reserved critical flag refused; unknown advisory flags tolerated,
  cleared on decode, and the frame still re-encodable;
* Reason codes round-tripped on all four carrying types;
* unknown critical extensions identifiable for refusal, unknown optional
  extensions preserved;
* callsigns beyond AX.25 shapes accepted, case preserved, host-protocol
  injection (whitespace/control octets) rejected;
* every truncation of a valid frame rejected;
* undefined flag bits and unassigned types refused at encode time;
* frames above MaxPDU refused at encode time;
* session frames free of callsigns regardless of what the caller supplied;
* decode → encode → decode as the identity on anything accepted, under
  fuzzing.

---

# 20 The physical layer: the sterna OFDM waveform

This chapter specifies the sterna OFDM waveform completely enough that an
independent implementation, built from this text alone, interoperates on the
air with the reference implementation. Where behaviour is bit-exact it is
stated bit-exactly, and known-answer vectors are given in §20.10. The
reference implementation is the Go package `phy/ofdm/` in the sterna source
tree.

---

## 20.1 Overview

sterna-OFDM is a burst waveform for the audio channel of an FM voice radio:
real-valued OFDM at 48 kHz, one burst per frame, no continuous carrier. A
burst is a fixed four-symbol preamble (synchronisation symbol, two identical
reference symbols, one header symbol) followed by data symbols. The header
names the frame's own modulation and its payload length, so the data rate
needs no coordination between stations; the carrier layout (the *profile*,
§20.4) is configured out of band at both ends and is not negotiated.

Payloads are carried in independently coded 32-byte blocks, each with its own
CRC-16 and its own convolutional codeword, so a receiver can report exactly
which blocks of a damaged frame survived. (The v1 ARQ repeats whole frames,
§30.5; the block structure is kept friendly to future per-block repair and
soft combining, and per-block status is link-quality information today.)

The whole modem runs real-valued at 48 kHz: the IFFT is filled with Hermitian
symmetry so the time-domain signal is real by construction. There is no
complex baseband, no interpolation, and no mixer.

> **Why real-valued audio-rate OFDM.** The channel is a radio's audio
> path: a few kilohertz wide, no multipath to speak of, but with unknown
> gain, unknown frequency response, several hertz of carrier error from
> the radios' reference oscillators, and sample clocks at each end that
> disagree by up to about 1800 ppm, the worst measured (one fob read about
> 200 on one host and about 1000 on another), set as much by a host's USB
> stack as by its converters. OFDM with dense pilots turns all of that
> into per-carrier complex gains that a receiver can estimate and divide
> out.

## 20.2 Frozen invariants

The following can NEVER change. Every deployed station assumes them; a change
to any one of them is a new, incompatible waveform and MUST be presented as
such (a different name, not a new version of this one):

* **Sample rate 48 000 Hz**, FFT size **1024**, cyclic prefix **20 samples**,
  symbol period **1044 samples**. (§20.3)
* **Preamble structure**: exactly four symbols, in the order sync symbol,
  reference symbol, identical reference symbol, header symbol, followed by
  the data symbols. (§20.8)
* **Sync and reference sequences** and their generator seeds. (§20.8.3)
* **Header symbol format**: QPSK on every carrier of the profile, rate-1/2
  coded, scrambler seed 0x1B3D; a 16-bit header word whose top 4 bits are the
  mode index and whose **low 12 bits are the payload length in bytes**,
  followed by a CRC-16 over the header word. (§20.8.4)
* **Block structure**: 32-byte blocks, per-block CRC-16, the convolutional
  code of §20.6 and the interleaver of §20.8.2.
* **Pilot arrangement**: every 7th carrier plus the last one. (§20.4.2)
* **Mode indices 0–7** as assigned in §20.7. Indices **8–15 are reserved**.
  A receiver that sees a reserved mode index in a valid header MUST discard
  the frame silently: the frame is skippable precisely because the burst is
  energy-delimited on the channel, so an unknown mode costs the receiver
  nothing but that one burst. A future revision may assign the reserved
  indices; it may not reinterpret the assigned ones.

There is no version field at the physical layer. The extension points are the
reserved mode indices and the definition of new profiles; both are safe
because an unknown mode is discarded by header inspection and a foreign
profile is inaudible by construction (§20.4.3).

## 20.3 Numerology

| Quantity | Value |
|---|---|
| Sample rate | 48 000 Hz, mono; interchange format signed 16-bit PCM |
| FFT size (fftN) | 1024 |
| Subcarrier spacing | 48000/1024 = 46.875 Hz exactly |
| Useful symbol | 1024 samples = 21.33 ms |
| Cyclic prefix (cpLen) | 20 samples = 0.4167 ms (1.95 % of the useful symbol) |
| Symbol period (symLen) | 1044 samples = 21.75 ms; 45.977 symbols/s |
| Preamble | 4 symbols = 87 ms |
| Burst edge ramps | 192 samples (4 ms) raised cosine, each end |

An OFDM symbol is synthesised as

    x[n] = (1/1024) * sum_k X[k] * e^(+j*2*pi*k*n/1024),   n = 0..1023

with `X[1024-k] = conj(X[k])` for every occupied carrier `k` and all other
bins zero, so `x[n]` is real. The transmitted symbol is the last 20 samples of
`x` (the cyclic prefix) followed by all 1024 samples of `x`.

> **Why a 20-sample prefix.** The channel has essentially no delay spread;
> the prefix exists to absorb residual timing error and the group delay of
> the radios' audio filtering, and 1.95 % is nearly free. It is also the
> budget every receiver timing loop must live within.

## 20.4 Profiles

A profile is the set of FFT bins the waveform occupies. It is a property of
the audio path — a microphone/speaker path passes roughly 300–3000 Hz, a
6-pin mini-DIN data port roughly 6 kHz flat — and is chosen when the modem is
configured. **Both ends of a link MUST be configured with the same profile.**

### 20.4.1 The three profiles

| Name | Bins (k) | Carrier centres | Carriers | Pilots | Data cells | Host token |
|---|---|---|---|---|---|---|
| `anyradio` | 22..57 | 1031.25 – 2671.875 Hz | 36 | 6 | 30 | NARROW |
| `dataport` | 8..57 | 375.0 – 2671.875 Hz | 50 | 8 | 42 | NARROW |
| `dataport-wide` | 8..106 | 375.0 – 4968.75 Hz | 99 | 15 | 84 | WIDE |

Carrier centre frequency of bin k is `k * 46.875 Hz`. The occupied audio band
extends half a carrier spacing (23.4 Hz) beyond the outer carrier centres.
The "host token" is how the FM host protocols (the VARA FM TNC dialect) name
the profile: a station MUST advertise the token of the profile it actually
transmits.

`anyradio` is the reference default of the sterna command: it is the layout
chosen to work through a handheld's microphone path as well as through a
data port, because the microphone path's group delay destroys `dataport`'s
lowest carriers — over the air on two handhelds `dataport` decoded 0 of 4
frames where `anyradio` decoded 4 of 4 (see the note below). `dataport` is
the default only of the library `NewWaveform` constructor; it remains the
right answer for a wired data port on a 12.5 kHz channel plan, but it is
not a mandate for every implementation.

> **Why `anyradio` starts at 1031 Hz.** A microphone path's ~300 Hz high-pass
> has group delay near its corner that exceeds the 20-sample cyclic prefix:
> the lowest carriers of `dataport` arrive *louder* than mid-band on such a
> path (receive de-emphasis) and are still undecodable — smeared into
> inter-symbol interference no equaliser can undo. Measured on air, `dataport`
> decoded 0 of 4 frames across two handhelds where `anyradio` decoded 4 of 4
> minutes later. The top stays at 2671.875 Hz because narrow-FM audio
> filtering, applied at both ends, kills carriers above ~2.7 kHz: a trial
> profile topping at exactly 3000 Hz halved the measured throughput.

> **Why the wide profile tops at bin 106 (4968.75 Hz).** Chosen by
> measurement over ~432 000 simulated frames: 106 is the largest
> pilot-legal top bin whose whole mode ladder stays under 1 % frame error on
> data ports whose real upper corner is anywhere from 6 kHz down to 4.5 kHz,
> it makes the wide data-cell count exactly twice narrow's (84 = 2×42), and
> when misconfigured onto a microphone path it degrades instead of dying.
> On a genuinely flat 6 kHz port it gives up ~11 % against a more aggressive
> choice; that price buys every port that is worse than its specification.

### 20.4.2 Pilot arrangement

Number the carriers of a profile `i = 0 .. nCar-1` from the lowest bin.
Carrier `i` is a **pilot** if and only if

    i mod 7 == 0    or    i == nCar - 1

All other carriers are data cells. Every profile MUST satisfy

    (nCar - 1) mod 7 == 0

so that the pilots are uniformly spaced 7 carriers apart and the top carrier
is a pilot without duplicating one. Additionally `carLo >= 1` (bin 0 is DC),
`carHi < 512` (the Nyquist bin), and

    2 * nCar >= 64

so that the header word and its CRC — the first 64 of the 76 coded header
bits — are carried at least once (§20.8.4 step 4); only tail positions may go
untransmitted. Together with the congruence, 36 carriers is the narrowest
legal profile. An implementation MUST refuse, at configuration time, any
profile that violates these constraints.

Pilot bins of the defined profiles:

* `anyradio`: 22, 29, 36, 43, 50, 57
* `dataport`: 8, 15, 22, 29, 36, 43, 50, 57
* `dataport-wide`: 8, 15, 22, 29, 36, 43, 50, 57, 64, 71, 78, 85, 92, 99, 106

Pilot cell values are BPSK, ±1, and change per data symbol; see §20.8.5.

> **Why the congruence is load-bearing.** The tempting round number — a top
> bin of 128, exactly 6 kHz — puts two pilots side by side at the band edge,
> which wastes a data cell exactly where the channel estimate is worst.
> Refusing the range at configuration beats shipping it.
>
> **Why the header must fit.** The header symbol wraps its 76 coded bits
> onto the `2 * nCar` bits its QPSK cells carry, and on a profile with
> fewer than 64 of them what falls off the end, after the tail, is the last
> of the CRC. Such a profile modulates and transmits correctly and is
> undecodable by every receiver, including one running the same profile
> and its own loopback, with nothing reporting an error. Measured on a
> clean simulated channel at 30 dB: 36 carriers decode 5 of 5, 29 carriers
> 0 of 5. The tail bits may be lost because they are known zeros; nothing
> before them may.

### 20.4.3 No negotiation, by construction

Nothing about a profile is signalled in band, and nothing can be: a receiver
finds bursts by correlating against a sync symbol built from its own
profile's carriers, so a foreign profile's burst never acquires, and the
header — including anything a sender might have put there to announce
itself — is behind a door that never opens. Two stations configured
differently exchange nothing at all, silently.

A receiver MUST NOT deliver payload bytes from a burst of a foreign profile
(the CRC gates of §20.6 make accidental delivery essentially impossible; an
implementation must not weaken them). A station MAY run additional receivers,
one per foreign profile, against the same audio to *diagnose* a profile
mismatch; this is purely local tooling.

## 20.5 Conventions and primitive sequences

**Bit order.** Bytes are serialised most-significant-bit first, everywhere.
Multi-byte integers are big-endian, everywhere. When `b` consecutive bits form
a constellation index, the first bit is the most significant.

**CRC-16.** Every CRC at this layer is CRC-16/CCITT-FALSE, exactly as
defined in §10.14 (check value `CRC16("123456789") = 0x29B1`). The CRC is
appended high byte first. This exact variant is REQUIRED; it was chosen
because every ham toolchain already has it.

**MLS generator.** Reference sequences are generated by a 16-bit linear
feedback shift register. With register `reg` (initialised to a seed given
where used), each step:

    out  = +1 if (reg & 1) == 0, else -1        (output before shifting)
    fb   = (bit0 XOR bit1 XOR bit3 XOR bit12) of reg
    reg' = (reg >> 1) | (fb << 15)

**Scrambler.** A 15-bit LFSR, XORed onto a bit stream. With register `lfsr`
(initialised to a seed given where used), for each successive bit:

    b     = lfsr & 1
    fb    = (bit0 XOR bit1) of lfsr
    lfsr' = (lfsr >> 1) | (fb << 14)
    bit  ^= b

Seeds: `0x7A5F` for the payload bit grid (§20.8.2), `0x1B3D` for the header
bits (§20.8.4). Both seeds are below 0x8000; the register is 15 bits wide.

> **Why scramble at all.** Repetitive payloads would otherwise make
> repetitive, tonal, high-peak waveforms. The scrambler is part of the
> waveform, not security of any kind.

**Pilot values.** The pilot on carrier index `i` (profile-relative, §20.4.2)
of data symbol `s` (0-based) is `pilotVal(i, s)`, computed in 32-bit unsigned
arithmetic (all multiplications wrap modulo 2^32):

    x  = (i * 2654435761) XOR ((s + 1) * 40503)
    x ^= x >> 13
    x  = x * 0x5BD1E995
    x ^= x >> 15
    pilotVal = +1 if x is even, else -1

> **Why hashed pilots.** Pilots fixed across symbols would sum into standing
> audio tones; a per-symbol pseudo-random sign keeps the transmitted spectrum
> noise-like without costing the receiver anything — both ends compute the
> same function.

## 20.6 Forward error correction and block structure

### 20.6.1 Convolutional code

The mother code is rate 1/2, constraint length K = 7 (the NASA/CCSDS 171,133
pair), zero-terminated. The encoder register `reg` holds the 7 most recent
input bits with the **newest bit in the least significant position**; it
starts at zero. For each information bit `u`:

    reg' = ((reg << 1) | u) & 0x7F
    A    = parity(reg' & 0o171)      -- 0o171 = binary 1111001
    B    = parity(reg' & 0o133)      -- 0o133 = binary 1011011

`A` is emitted before `B`. Equivalently, with `s0` the newest input bit and
`sd` the bit d steps earlier: `A = s0^s3^s4^s5^s6`, `B = s0^s1^s3^s4^s6`.

Note the tap convention: this is the *reciprocal* ordering of the common
"G1=171, G2=133, newest bit at the MSB" statement of the same pair. The
recurrence above is normative; the known-answer vectors in §20.10 settle any
doubt. Every information sequence fed to this encoder ends with 6 zero tail
bits, so the codeword starts and ends in state 0.

### 20.6.2 Puncturing to rate 3/4

Number the mother-stream bits `p = 0, 1, 2, ...` (order A0 B0 A1 B1 A2 B2 …).
Rate 3/4 transmits only positions with

    p mod 6 in {0, 1, 3, 4}      (i.e. A0 B0 B1 A2; A1 and B2 are dropped)

A soft-decision receiver reinserts the dropped positions as erasures (zero
confidence). For rate-3/4 codewords the information sequence is padded with
zero bits after the tail until the mother stream length `2*info` is divisible
by 6.

### 20.6.3 Blocks

The payload unit is the **32-byte block** (`blockBytes = 32`). A payload of
`L` bytes occupies `nb = ceil(L/32)` blocks (minimum 1); the final block is
zero-padded. Each block is coded independently:

    info bits = 32 payload bytes                      (256 bits, MSB first)
              + CRC-16 over those 32 bytes            ( 16 bits, high byte first)
              + 6 zero tail bits
              = 278 bits
    rate 1/2:  mother stream 556 bits, all transmitted     -> 556 bits/block
    rate 3/4:  info padded to 279, mother 558, punctured   -> 372 bits/block

A receiver MUST verify every block's CRC and MUST NOT deliver a frame unless
every block verified. A receiver SHOULD record per-block pass/fail for the
frame it most recently attempted: it is the natural link-quality input for
rate control (§30.9), and the reference keeps the block structure friendly
to future per-block repair and soft combining across retransmissions (the
v1 ARQ itself repeats whole frames, §30.5.5; see Appendix B, Q14).

> **Why short blocks instead of one long codeword.** A polar or LDPC code
> over the whole frame would buy roughly half a decibel at these lengths and
> would cost the per-block CRC structure above, plus an order of magnitude
> in decoder work. Documented as a known trade, not an oversight.

## 20.7 Constellations and the mode ladder

### 20.7.1 Constellations

All constellations are normalised to unit mean power.

* **BPSK** (1 bit): index 0 → +1, index 1 → −1 (real axis, imaginary part 0).
* **Square QAM** (b bits, b even): split the b-bit index `v` into an I index
  (high b/2 bits) and a Q index (low b/2 bits). Each axis is Gray-coded PAM:
  for natural `i` in `0..M-1` (`M = 2^(b/2)`), the axis code `g = i XOR (i>>1)`
  denotes amplitude `2i − M + 1`. The full constellation is scaled by a
  constant making its average power 1: divide by √2 (QPSK), √10 (QAM16),
  √42 (QAM64), √170 (QAM256).

Axis code → amplitude, before scaling (in increasing amplitude order):

| Axis bits | Codes, lowest amplitude first |
|---|---|
| 1 (QPSK) | 0 → −1, 1 → +1 |
| 2 (QAM16) | 00→−3, 01→−1, 11→+1, 10→+3 |
| 3 (QAM64) | 000→−7, 001→−5, 011→−3, 010→−1, 110→+1, 111→+3, 101→+5, 100→+7 |
| 4 (QAM256) | 0000→−15, 0001→−13, 0011→−11, 0010→−9, 0110→−7, 0111→−5, 0101→−3, 0100→−1, 1100→+1, 1101→+3, 1111→+5, 1110→+7, 1010→+9, 1011→+11, 1001→+13, 1000→+15 |

So for QPSK: index bit 0 (the MSB) sets the I sign, bit 1 the Q sign, with
0 → −1/√2 and 1 → +1/√2 on each axis.

### 20.7.2 The mode ladder

The header's 4-bit mode field carries the index into this table. The order
is frozen (lowest rung first); indices 8–15 are reserved (§20.2).

| Index | Name | Constellation | Bits/cell | Code rate | Coded bits/block |
|---|---|---|---|---|---|
| 0 | BPSK-1/2 | BPSK | 1 | 1/2 | 556 |
| 1 | QPSK-1/2 | QPSK | 2 | 1/2 | 556 |
| 2 | QPSK-3/4 | QPSK | 2 | 3/4 | 372 |
| 3 | QAM16-1/2 | 16-QAM | 4 | 1/2 | 556 |
| 4 | QAM16-3/4 | 16-QAM | 4 | 3/4 | 372 |
| 5 | QAM64-1/2 | 64-QAM | 6 | 1/2 | 556 |
| 6 | QAM64-3/4 | 64-QAM | 6 | 3/4 | 372 |
| 7 | QAM256-3/4 | 256-QAM | 8 | 3/4 | 372 |

Every frame's header names its own mode, so the transmit mode may change from
frame to frame — including a retransmission going out one rung lower than the
original — with no coordination. A receiver MUST demodulate the mode the
header names, regardless of any locally configured or expected mode.

> **Why QAM256 is on the ladder.** So the table shows where the FM distortion
> floor actually stops the waveform, rather than asserting it.

### 20.7.3 Frame sizing and default capacity

The number of blocks per frame is chosen by the *sender* when the modem is
configured and is bounded by the header's 12-bit length field. A sender:

* MUST NOT transmit a payload longer than 4095 bytes (the length field);
* SHOULD size frames near one second of airtime. The reference default is

      blocks = clamp( floor(46 * nData * bits_per_cell / coded_bits_per_block), 1, 40 )

  (46 ≈ symbols per second), and its operator override accepts 1..128 blocks;
* MAY use any block count from 1 to 128 (up to 4095 bytes, the last block part-used).

A receiver MUST accept any payload length from 1 to 4095 bytes (128 blocks):
the length field, not the sender's local sizing policy, is normative on
receive.

Default capacities that follow from the reference sizing rule (data symbols
`nsym` and durations from §20.8.8):

**`dataport` (42 data cells/symbol):**

| Mode | Blocks | Payload | Data symbols | Burst | Net throughput |
|---|---|---|---|---|---|
| BPSK-1/2 | 3 | 96 B | 40 | 0.965 s | 796 bit/s |
| QPSK-1/2 | 6 | 192 B | 40 | 0.965 s | 1592 bit/s |
| QPSK-3/4 | 10 | 320 B | 45 | 1.074 s | 2384 bit/s |
| QAM16-1/2 | 13 | 416 B | 44 | 1.052 s | 3163 bit/s |
| QAM16-3/4 | 20 | 640 B | 45 | 1.074 s | 4768 bit/s |
| QAM64-1/2 | 20 | 640 B | 45 | 1.074 s | 4768 bit/s |
| QAM64-3/4 | 31 | 992 B | 46 | 1.095 s | 7244 bit/s |
| QAM256-3/4 | 40 | 1280 B | 45 | 1.074 s | 9537 bit/s |

**`dataport-wide` (84 data cells/symbol):**

| Mode | Blocks | Payload | Data symbols | Burst | Net throughput |
|---|---|---|---|---|---|
| BPSK-1/2 | 6 | 192 B | 40 | 0.965 s | 1592 bit/s |
| QPSK-1/2 | 13 | 416 B | 44 | 1.052 s | 3163 bit/s |
| QPSK-3/4 | 20 | 640 B | 45 | 1.074 s | 4768 bit/s |
| QAM16-1/2 | 27 | 864 B | 45 | 1.074 s | 6437 bit/s |
| QAM16-3/4 | 40 | 1280 B | 45 | 1.074 s | 9537 bit/s |
| QAM64-1/2 | 40 | 1280 B | 45 | 1.074 s | 9537 bit/s |
| QAM64-3/4 | 40 | 1280 B | 30 | 0.748 s | 13699 bit/s |
| QAM256-3/4 | 40 | 1280 B | 23 | 0.595 s | 17203 bit/s |

**`anyradio` (30 data cells/symbol):**

| Mode | Blocks | Payload | Data symbols | Burst | Net throughput |
|---|---|---|---|---|---|
| BPSK-1/2 | 2 | 64 B | 38 | 0.921 s | 556 bit/s |
| QPSK-1/2 | 4 | 128 B | 38 | 0.921 s | 1111 bit/s |
| QPSK-3/4 | 7 | 224 B | 44 | 1.052 s | 1703 bit/s |
| QAM16-1/2 | 9 | 288 B | 42 | 1.008 s | 2285 bit/s |
| QAM16-3/4 | 14 | 448 B | 44 | 1.052 s | 3407 bit/s |
| QAM64-1/2 | 14 | 448 B | 44 | 1.052 s | 3407 bit/s |
| QAM64-3/4 | 22 | 704 B | 46 | 1.095 s | 5141 bit/s |
| QAM256-3/4 | 29 | 928 B | 45 | 1.074 s | 6914 bit/s |

> **Why frames aim at one second.** The 87 ms preamble is a fixed cost, so
> every mode carrying it for about the same airtime keeps the overhead
> fraction comparable across the ladder; and a frame much longer than a
> second gives the sample clocks too long to drift and lengthens the ARQ
> turnaround. On the wide profile the 40-block cap binds for the densest
> modes and their frames come in under a second; that is the cap's price,
> accepted deliberately.

## 20.8 Frame assembly (transmit)

A burst carrying an L-byte payload (1 ≤ L ≤ 4095) is built exactly as
follows. Every step in this section is REQUIRED unless marked otherwise.

### 20.8.1 Payload to coded bits

1. `nb = ceil(L/32)`; zero-pad the payload to `nb * 32` bytes.
2. Encode each 32-byte block per §20.6.3 with the mode's code rate, giving
   `cpb` coded bits per block (556 or 372).
3. Concatenate the blocks' codewords in order: `total = nb * cpb` bits.

### 20.8.2 Interleaving and scrambling

Let `per = nData * bits_per_cell` (coded bits per data symbol) and
`nsym = ceil(total / per)`. Build a grid of `slots = nsym * per` bits:

* Coded bit `p` (for `p < total`) is placed at grid position
  `(p mod nsym) * per + floor(p / nsym)` — i.e. written column-wise so that a
  block's consecutive bits land in consecutive *symbols*, spreading each
  codeword across the whole frame in time while confining it to a few
  adjacent carriers.
* Fill positions (`p >= total`, taken in increasing `p`) get one bit each
  from the MLS generator (§20.5) seeded with `0x2ACE`: bit = 1 when the
  generator outputs −1, else 0. The fill content is never examined by a
  receiver; producing exactly this sequence is RECOMMENDED so that
  transmitters are bit-exact against captures, and some pseudo-random fill is
  REQUIRED (constant fill would raise the frame's peak factor).

Then scramble the entire grid, in grid order (symbol 0's bits first), with
the LFSR of §20.5 seeded `0x7A5F`.

> **Why interleave this way.** Each block rides on two or three adjacent
> carriers across every symbol of the frame. A narrowband notch therefore
> kills at most a block or two — which the ARQ can re-ask for — instead of a
> bit from every block. The known cost: the last block sits at the top of
> the band, the first at the bottom, so band-edge rolloff concentrates on
> specific blocks.

### 20.8.3 Preamble: sync symbol and reference pair

**Sync symbol (symbol 0).** Draw one MLS value `v_i` (seed `0x1234`) for
*every* carrier index `i = 0..nCar-1` in order — including carriers that end
up unused. For each `i`, let `k = carLo + i`; if `k` is even, set
`X[k] = sqrt(2) * v_i`; if `k` is odd, transmit nothing on `k` (but the draw
has still been consumed). Odd bins make the 1024-sample useful part two
identical 512-sample halves (the Schmidl & Cox property); the √2 keeps the
symbol's power equal to the other symbols'.

**Reference symbols (symbols 1 and 2).** `X[carLo+i] = v_i` with `v_i` drawn
from the MLS seeded `0x4321`, one draw per carrier, all carriers occupied.
Symbols 1 and 2 are **identical**: the same 1044 transmitted samples twice.

> **Why two identical reference symbols.** Their difference cancels the
> signal exactly, giving the receiver a mode-independent noise measurement;
> their per-carrier phase difference separates sample-clock error (a slope
> across carriers) from carrier frequency offset (a constant), and their
> average is the channel estimate. Three jobs from one repetition.

### 20.8.4 Header symbol (symbol 3)

The header word is 16 bits:

    hdr = (mode_index & 0xF) << 12  |  (L & 0xFFF)

`L` is the payload length in bytes, 1..4095. **Transmitting `L = 0` is
forbidden**; receivers MUST discard a header with length 0.

1. `crc = CRC16(two bytes: hdr >> 8, hdr & 0xFF)`.
2. Information bits: 16 bits of `hdr` MSB-first, then 16 bits of `crc`
   MSB-first, then 6 zero tail bits — 38 bits.
3. Encode at rate 1/2 (§20.6.1, no puncturing): 76 coded bits.
4. Produce `2 * nCar` bits by cyclic repetition: `bit[i] = coded[i mod 76]`
   for `i = 0 .. 2*nCar - 1`. On `dataport` (100 bits) and `dataport-wide`
   (198 bits) the codeword repeats, adding margin; on `anyradio` (72 bits)
   the last 4 coded bits are *not transmitted* and a receiver treats them as
   erasures.
5. Scramble the `2*nCar` bits with seed `0x1B3D`.
6. Map to QPSK on **every** carrier of the profile (the header symbol has no
   pilots): carrier `i` carries index `v = bit[2i]*2 + bit[2i+1]`
   (first bit I, second bit Q, per §20.7.1).

A receiver combines repeated positions by summing their soft values modulo
76 before decoding, verifies the CRC, and rejects the frame on mismatch.
The header CRC is the gate that keeps channel noise from ever being reported
as a frame.

> **Why the header is rate-1/2 QPSK on all carriers.** It must decode at the
> bottom of the ladder's operating range whatever mode rides behind it, and
> it must not cost a whole extra symbol of preamble. Repetition across the
> profile's width means the header only gets stronger as the profile widens.

### 20.8.5 Data symbols

For data symbol `s = 0 .. nsym-1`, iterate carriers `i = 0 .. nCar-1`:

* If carrier `i` is a pilot (§20.4.2): `X[carLo+i] = pilotVal(i, s)` (§20.5).
* Otherwise it is the next data cell: consume the next `bits_per_cell` bits
  from the scrambled grid row `s` (positions `s*per + d*bits .. +bits-1`,
  where `d` counts data cells within the symbol), MSB first, and map through
  the mode's constellation (§20.7.1).

### 20.8.6 Symbol synthesis and peak control

Each frequency-domain symbol is synthesised per §20.3. Before prepending the
cyclic prefix, the transmitter SHOULD apply peak-to-average power reduction
to the 1024-sample useful part; the reference implementation clips and
refilters, which any implementation MAY reproduce exactly:

* Threshold `T = clip * RMS` of the useful part, with `clip` = 2.6 for modes
  of 1–2 bits/cell, 3.0 for 4 bits, 3.2 for 6 or more.
* Three iterations of: hard-clip to ±T; FFT; zero every bin outside
  `carLo..carHi` (and its conjugate image); IFFT.
* One final hard clip to ±T.

The cyclic prefix is copied *after* clipping, so the prefix remains a true
cyclic extension. Whatever method is used, out-of-band energy is the
transmitter's responsibility: the splatter from any nonlinearity MUST stay
inside the occupied band's skirts well enough that the emission is clean FM
audio (the host radio's limiter and splatter filter are not a budget).

> **Why per-mode clip thresholds.** Clipping trades in-band error vector for
> peak reduction. BPSK and QPSK have EVM to spare; QAM64 and QAM256 do not,
> so they keep a higher peak factor instead. These thresholds shape the
> transmitter's own distortion floor and with it the top of the ladder.

### 20.8.7 Burst edges and amplitude

The burst is the symbols in order — sync, ref, ref, header, data — plus a
192-sample ramp at each end:

* **Leading ramp**: the 192 samples immediately before the burst are samples
  `812..1003` of the sync symbol's useful part, so that the 212 samples
  preceding the useful sync symbol (192 ramp + 20 prefix) are one unbroken
  cyclic extension of it: `useful[812..1023]`.
* **Trailing ramp**: the 192 samples after the burst are the first 192
  samples of the last symbol's useful part (a cyclic extension forward).
* Both ramps are shaped by the raised-cosine gain
  `g(n) = 0.5 * (1 - cos(pi * n / 192))`, `n = 0..191`, rising at the head
  and mirrored at the tail.

The cyclic-extension construction is REQUIRED, not cosmetic: ramping
non-cyclic material (for instance the last 192 samples of the whole 1044-
sample sync symbol, prefix included) breaks the sync correlation plateau and
drives reference receivers to lock hundreds of samples early.

**Amplitude.** The reference implementation scales each burst so its peak is
13000/32768 ≈ −8.0 dBFS; this figure exists to leave headroom in the test
harness and is NOT normative. A transmitter MUST NOT saturate its PCM
output (clip at digital full scale) — the deliberate in-band
clip-and-refilter of §20.8.6 is not saturation — and SHOULD set its level
to the radio's deviation limit by an audio calibration procedure (an
operations matter this document does not yet specify; Appendix B, Q21).
Receivers MUST NOT assume any particular absolute level (§20.9.1).

> **Why ramps at all, and why spent on cyclic material.** Keying an FM
> transmitter with a step is a broadband click; but fading in the sync
> symbol itself would blunt the very correlation acquisition depends on. So
> the ramp is spent on material the receiver can afford to lose.

### 20.8.8 Durations, and spacing between frames

    data symbols  nsym = ceil( ceil(L/32) * cpb / (nData * bits_per_cell) )
    burst samples      = (4 + nsym) * 1044 + 2 * 192
    burst duration     = samples / 48000

Both ends MUST compute `nsym` by exactly this formula — the receiver derives
it from the header's length and mode.

When several frames are sent in one keyed transmission (a batch), consecutive
bursts are separated by a short silence; the reference sender leaves 50 ms.
Receivers MUST decode, in order, every burst of a batch spaced anywhere from
0 to 250 ms. (The reference receiver resumes its search at the end of the
frame it decoded rather than past a padded region, and decodes all four
frames of a keyed transmission, in order, at every gap from 250 ms down to
none, at QPSK-1/2, QAM16-3/4 and QAM64-1/2 through narrow FM at 20 dB —
phy/ofdm TestFramesInOneKeyUpNeedAlmostNoGap, whose frames last 0.6–0.9 s.
A step down the ladder keeps a frame's octets and stretches its airtime, so
a batch can run far longer: four full `anyradio` frames built at QAM16-3/4,
2.9 s each at QPSK-1/2 and 5.8 s at BPSK-1/2, decode the same way at 0, 3,
50 and 250 ms — phy/ofdm TestFullSizeFramesStepDownBackToBack — and a
burst whose header is lost costs only itself, phy/ofdm
TestALostHeaderCostsOnlyItsOwnFrame. Before 2026-10-06 both could fail
below about 10 ms; §20.9.2 item 1 says why. Silence inside a transmission
is pure airtime; 50 ms rather than 0 is what was measured on real radios,
whose AGC the simulated channel does not model. This matters beyond data
groups: a call, an answer and a CQ each share a transmission with the
identification ahead of them, §30.7.)

The bursts of one batch need not share a mode: mode is a per-frame choice
(§30.9.1), and the reference sender may put a group's polled frame, and
repeats of frames already lost, below the rest of the group (§30.9.3). This
adds no obligation — each burst is sized from its own header by the formula
above, and a receiver already demodulates the mode each header names
(§20.9.1) — but it rules out a receiver that assumes one mode per keyed
transmission. (The reference receiver decodes mixed batches — QAM16-3/4 with
QAM16-1/2, and with QPSK-3/4 between two QAM16-3/4 bursts — four of four, in
order, at gaps of 250, 50 and 0 ms through narrow FM at 20 dB, and fused on a
squelch-closed receiver: phy/ofdm TestABatchMayMixModes,
TestAFusedBatchMayMixModes.)

A transmission MUST end with the channel returning to quiet — automatic on
unkey — because receivers delimit bursts by energy. The reference transmit
chain caps one keyed transmission, batching included, at 60 seconds.

### 20.8.9 The payload is the frame PDU

<!-- Maintainer note: this subsection is derived from the code, not
     inferred. The seam, traced: internal/arq/session.go (sendFrame,
     frameBytes, encodeSession) calls wire.Frame.Encode() and hands the
     returned byte slice unmodified to the radio's Send and SendBatch
     family; internal/radio/radio.go sendBatch() passes each slice straight
     to the modem's Modulate with nothing added between wire and PHY.
     ofdm.(*Waveform).Modulate (phy/ofdm/ofdm.go) appends no CRC and no
     trailer: it zero-pads the payload to whole 32-byte blocks, and
     headerSymbol(len(payload)) writes len(payload) — the PDU length — into
     the 12-bit PHY header length field. On receive, demod in
     phy/ofdm/rx.go (called by decodeBurst) ends with
     `return payload[:length]`: the block padding
     is trimmed by the PHY header's length field before delivery. Function
     names, not line numbers, so the note survives the code moving. -->

The octet string this waveform carries — the "payload" of §20.8.1 and of
every formula in this chapter — is **exactly one frame PDU of chapter 10,
unmodified**: the first octet of the burst's payload is the frame's Type
octet, and the last is the final octet of the frame's payload (or trailer,
§10.5.2). PDU octets are carried in order, each serialised MSB-first
(§20.5). Normatively:

* **No whole-PDU CRC travels on the air.** The wire-layer CRC-16 of §10.14
  is NOT appended to the PDU by this waveform, at either end. Integrity is
  provided entirely by the PHY header CRC-16 (§20.8.4) and the per-block
  CRC-16s (§20.6.3); together with the delivery rule of §20.9.1 they are
  what "the physical layer's integrity check" means in chapters 10 and 30.
  A transmitter MUST NOT append CRC octets to the PDU, and a receiver MUST
  NOT expect any: two extra octets would make Length disagree with the
  delivered size and the frame layer would reject the frame (§10.6).
* **The PHY header's 12-bit length field L is the PDU length in octets** —
  the same number the frame's own Length field (octets 2..3) carries,
  since both count the whole PDU, header included. A transmitter MUST set
  L to the exact PDU length; on every conforming burst the two fields are
  equal.
* **The receiver delivers exactly L octets.** The zero padding of the
  final FEC block (§20.8.1) is removed by the receiver, using L, before
  delivery, so the frame layer never sees padding and its strict Length
  check (§10.2, §10.6) holds by construction.

One burst carries exactly one PDU (§4); this waveform never splits a PDU
across bursts or coalesces several into one.

## 20.9 Receiver obligations

The transmit side of this chapter is bit-exact; the receive side is not — any
demodulation strategy is conformant if it meets the obligations of §20.9.1.
§20.9.2 records what the reference receiver does, because each of those
choices was bought with a real failure, on the air or on the bench, and an
independent implementer will meet the same physics.

### 20.9.1 Normative (interoperation and integrity)

An implementation MUST:

1. **Deliver only verified frames.** A payload is delivered only when the
   header CRC verified and every block CRC verified. Noise must never become
   a frame: everything above this layer trusts a delivered payload
   absolutely. A bad decode is silence, never bytes.
2. **Obey the header.** Demodulate the mode the header names (not a
   configured expectation), compute the frame's length from the header per
   §20.8.8, accept any length 1..4095, and discard headers naming length 0
   or a reserved mode index (8–15) without emitting anything.
3. **Take the profile from configuration**, never from the air, and stay
   silent on foreign-profile bursts (§20.4.3).
4. **Be level-blind.** Acquisition and demodulation must work across the
   full range of sane receive levels with no absolute-level assumptions;
   normalise by measured signal, not by full scale.
5. **Be chunking-blind.** A stream receiver must produce identical decodes
   however the incoming audio is sliced (one-shot, 256-sample ALSA periods,
   100 ms chunks), with frames spanning chunk boundaries. Equivalently: the
   decode decision may depend only on the audio, not on buffer boundaries.
6. **Tolerate lead-in and tail.** Bursts arrive embedded in silence, noise,
   squelch tails and other stations' voice traffic; a receiver must find
   them without external framing.

An implementation SHOULD, to be usable on real FM hardware (these are the
measured properties of the channel, and the reference receiver meets them):

7. **Correct carrier frequency offset of at least ±20 Hz** — handheld
   radios are routinely 10–20 Hz off, which is up to 43 % of the carrier
   spacing; at that magnitude inter-carrier interference, not just phase
   rotation, must be addressed (the reference derotates the time-domain
   signal, §20.9.2).
8. **Track sample-clock offset of at least ±1000 ppm**, and survive clock
   *wander* (USB audio chains slew by hundreds of ppm within one frame).
   The reference receiver acquires to about ±2000 ppm.
9. **Reject its own transmit audio gracefully** and re-arm promptly after
   transmitting (the ARQ turnaround budget of chapter 30 assumes it).
10. **Not wait on a header alone.** A header states how long its frame
    lasts: up to 52 s, for 4095 octets of BPSK-1/2 on `anyradio` (§20.8.8).
    A receiver that decodes a frame once its stated end has arrived must go
    on looking for other frames when the frame's body does not follow. A
    carrier lost part-way, a header sent with nothing behind it, and noise
    that passes the header's CRC each leave a header whose frame never
    comes, and a receiver that waits it out is deaf for the stated length
    (§20.9.2).

Per-block CRC status SHOULD be exposed to the layer above (§20.6.3), along
with whatever link-quality measurements the rate controller of §30.9
consumes (the reference exposes per-carrier MER, in-band SNR from the
reference pair, and the tracked clock estimate).

### 20.9.2 Quality of implementation (informative): the reference receiver

The reference chain, in order, with the reason each stage exists:

1. **Burst gating with a tracked noise floor.** Audio is scanned in
   256-sample blocks; a block is "signal" when its mean-square power exceeds
   the tracked floor by 13 dB (×20), or when it sits 6 dB (×4) or more
   *below* the floor the channel idled at while staying above the capture
   chain's own silence (−76 dBFS) — the quieting gate, below. The floor is
   a property of the *channel*, learned only from below-threshold blocks,
   falling fast (capped at ×4 per scan) and rising slowly (2 % per scan),
   where a scan with less than 100 ms of new audio behind it moves the
   floor in proportion — so a burst still arriving in 256-sample periods,
   scanned on every period, moves it per 100 ms of audio rather than per
   scan, as §20.9.1 requires — never learning from blocks below (half an
   LSB)² —
   which are dropouts, not channel — and surviving the receiver's own
   Reset, except that the first look after a Reset may fall straight to
   what it observes, however far. Reset is where the record breaks: the
   capture loop drops what arrived while the station was keyed, which on a
   radio is its receive mute, and on the air (2026-09-26) a floor still
   walking down from open-squelch hiss held its threshold 13 dB over a reply
   that arrived FM-quieted 0.68 s after the receiver resumed. Only the fall
   is freed, and only once. Gaps up to one symbol inside a burst are bridged,
   and so is a quiet run that short still open at the end of the audio
   received so far: until more arrives it cannot be told from a dip, and a
   burst ended on one is ended by where the buffer happens to end, which
   §20.9.1 item 5 forbids. A longer dip does not end a burst either while it
   is inside a frame whose header has been read and whose body is still
   arriving; "Holding the gate for a frame", below, says how long. Frames are
   decoded out of a burst as each completes, at the end its header states
   (§20.8.8), without waiting for the burst to end. Regions longer than any
   legal transmission (75 s
   completed, 90 s still arriving) are released unread. A buffer with no
   below-threshold block for about 5 s of audio (50 scans of 100 ms) is
   taken as a channel whose floor stepped up — a squelch opening onto hiss —
   and the floor follows it. Not while a frame whose header has been read is
   still heard arriving, though, nor after a decoded frame until quiet
   follows it, for at most 90 s from the first such frame. A batch with no silence
   between its bursts is continuous energy, and until 2026-10-06 the
   reference receiver counted it: at 100 ms chunks, five seconds past a
   batch's first decoded frame it read the rest as a louder channel, lifted
   its threshold into the signal and lost the bursts after, and a burst
   whose header was lost could cost every burst after it — sooner in smaller
   chunks, while the count was of scans rather than of audio. The price of
   the hold is that a channel which really does get louder straight after a
   frame, with no quiet between, is followed up to about 97 s later, rather
   than after about 8. Every one of these clauses replaced a measured
   failure: percentile-of-buffer floors went deaf inside long bursts,
   unbounded quiet buffers leaked gigabytes on an idle channel, a squelch
   opening onto hiss became an eternal pending burst, and a burst ended on
   its newest block lost frames in 256-sample periods that 100 ms chunks
   delivered.

   **The quieting gate.** With the radio's squelch open an idle receiver
   learns its floor from hiss, and an FM carrier arriving does not add to
   the hiss: it quiets it. On the air (2026-09-28) hiss at −30 dBFS was
   quieted to −61 dBFS by the caller's carrier, with its ID and CONNECT at
   −52, some twenty decibels under the floor; a gate that knew only
   "louder" missed both, live and in the decode of the whole recording, and
   the floor's capped fall reached the carrier only after the keyup had
   ended. So the gate is symmetric. Once a departure below the idle floor
   has lasted a shortest frame's worth of blocks, everything above the
   chain's silence is signal until no departure is left in the window,
   because the modulation over a quieted carrier can sit anywhere from the
   carrier up to the hiss. The idle floor a departure is measured from is
   held while a departure, or the chain's own silence, is in the window;
   the floor itself learns as before. A floor learned from a closed squelch
   sits below the silence line, so there the gate is the plain threshold.

   **Waiting for a frame's stated end.** A header read while its frame is
   still arriving makes an appointment: the frame is tried again once, when
   the end its header states has arrived, and is not read again on every
   chunk until then. Until 2026-12-28 nothing else was read until then
   either. In a burst that ends, the wait ended with it; under an open
   squelch, or a carrier that stays up, nothing ends it, and a header whose
   frame did not follow cost the frames behind it for the length it
   stated. Measured over 45 scenes for each (three profiles, BPSK-1/2,
   QAM16-3/4 and QAM64-3/4, headers for 100 to 4095 octets cut off 0.18 s
   in, a 13-octet frame every 0.75 s behind them, 100 ms chunks): under an
   open squelch 665 of 801 frames were delivered and 546 within a second of
   their end, and with the carrier left up 638 and 546; the station was
   deaf for 50.8 s behind a header for 4095 octets of BPSK-1/2 on
   `anyradio`, 35.8 s on `dataport` and 17.8 s on `dataport-wide`, and the
   one look at the stated end took up to 7.3 s. Where each keyup ended in a
   receive mute all 801 came out, but an appointment left behind by one
   keyup switched off the decoding of the next as it arrived: four frames
   in a keyup 2 s after a cut header came out together when the keyup
   ended, the first 3.7 s after its own end on `anyradio`.

   The reference receiver now listens for the body while it waits. Each
   body symbol is read as it arrives, on the header's channel estimate and
   with the carrier offset the header was read at, as stage 8's first pass
   reads it, and the body is judged in blocks of eight symbols counted from
   its first: a block in which two or more symbols have pilots that fit
   with noise at or over the signal is absent. While a frame with an
   appointment is heard, nothing is scanned, as before. While none is, the
   scan goes on behind the header as though it were not there. The
   appointment stands either way and the frame is tried at its stated end,
   so, but for the two cases named below, the verdict decides only whether
   the audio behind a header is scanned meanwhile, and a frame that fades
   and comes back is delivered as before: holes of 0 to 16 symbols in frames of four modes and four
   lengths on each profile were survived in the same number of placements
   of six, before and after, in all 48 rows (never 16). A keyup's
   appointments end with the keyup, and Reset drops them. The same 135
   scenes now deliver 801 of 801 in each state, the latest 0.09 s after its
   end, and the four frames behind a cut header each within 0.09 s. Eighteen
   of the scenes, the BPSK-1/2 headers for 440 and 4095 octets, were run in
   256- and 1024-sample periods as well, with the same result. The retry at
   the stated end does not stand in for the scan: it reads everything since
   the header and tries the few starts that stand out most, so when it fails
   the newest audio is scanned after it, and a frame that begins about where
   a dead header's end falls is heard. The recordings kept for the tests
   decode as they did: 195 decodes (63 recordings on three profiles and six
   synthetic scenes) gave the same frames and payloads at the same times. One
   counter moved in one of them: four frames of a session under mains hum
   whose headers had been read, and which the retry's search never reached,
   were counted undecodable (`Undecoded` 1, then 5) where nothing had shown
   them. Two of the four have since been decoded ("Trying a known frame",
   below).

   **Holding the gate for a frame.** Under a closed squelch a fade can take a
   frame's level under the gate. Until 2026-12-28 a dip longer than a symbol
   ended the burst there: the part of the frame before it was demodulated as
   a truncated frame and consumed, and a frame whose code would have carried
   it across the dip was lost. The header states where the frame ends, but a
   gate held to that end is held by a header with nothing behind it too, for
   up to 52 s. So the gate is held for as long as the frame can still decode:
   while its body is heard, and for 20 symbols (0.43 s) past where it was
   last heard, and never beyond its stated end. The 20 are the longest hole a
   frame survives, 12 symbols at rate 1/2 (8 at rate 3/4, and never 16), and
   the eight symbols it takes to know that the body is back. Heard means that
   of the last eight symbols at most one was buried. A body unheard for longer
   than the 20 is lost, and nothing that comes after brings it back: read a
   minute at a time, eight symbols that read clear turn up by chance. A frame
   whose header is
   first read when the dip has already closed the region is given its hold
   then, and the region is judged again if that makes it longer.
   When the 20 symbols have gone and the body has not been heard again, the
   gate closes where the quiet began, not where the hold ended, so that a
   frame of another transmission inside the hold starts a region of its own;
   a look that meets the header of a frame it is waiting for passes over it
   and goes on; and behind a frame that decoded though its body stopped short
   of the stated end, the scan goes on from where the body was last heard.
   The same holds when the frame has failed before the hold ran out: what is
   behind the quiet is then looked at by itself, from its start, and not
   consumed with it. Without those, a frame a moment behind one that stopped
   could be lost with it. In 900 random mixes of whole, cut and faded
   frames of one offset in 100 ms chunks (2026-12-29), 2707 of the 2708 whole frames and
   1314 of the 2692 damaged ones are delivered; a receiver with no hold
   delivers 2700 and 1203, one that holds to the stated end 2612 and 1253.

   Offline, 400 CONNECTs at QPSK-1/2 on each of eight fading paths, alone and
   50 ms behind an identification (2026-12-29): on a path fading at 3 Hz to a
   hundredth of its level 71 and 46 were decoded with no hold and 183 and 199
   with it; at 1 Hz to the same depth 190 and 190, and 237 and 237; the other
   six are unchanged. The branch that found this counted the cuts
   (2026-12-28): with no hold, the frame behind another was cut more often on
   the first of those paths (138 of the 220 tried at their start, against 87
   of 194), with the tracked floor a little higher behind a frame (median rms
   31 against 30); with the floor pinned the two were cut alike (108 of 220,
   94 of 190).

   **Trying a known frame where its header was read.** A look finds its
   frames by searching. It refuses a sync symbol more than 6 dB under the
   level of the audio it holds (stage 3), and takes one carrier offset for all
   of it, from the sync symbol that stands out most (stage 2). At a frame's
   stated end both can go against that frame, though an earlier look has
   read its header: its sync symbol may have come in a fade that the rest of
   it has come out of, or the look may also hold the next station's sync
   symbol. Then the frame was not found, and nothing tried it again. So a
   look that holds the whole of a frame with an appointment, heard to within
   the 20 symbols of its end, and has not judged its header, tries that frame at the start and the
   offset its header was read at, before any start behind it.

   What it brings, in 100 ms chunks (2026-12-29). A CONNECT at QPSK-1/2 on
   the eight fading paths above, alone and behind an identification, 3200
   each: 1981 and 1996 decoded with the hold alone and 2202 and 2274 with
   this. The gain is on the slow fades (at 0.5 Hz to a tenth of the level 336
   and 339 of 400, now 395 and 398); there the sync symbol was more than 6 dB
   under in every one of the 449 frames this found. Two whole frames of two
   stations on `anyradio`, the first 20 Hz low, 2 to 50 ms apart: 34 of 80
   first frames before, 80 now. And 900 random mixes with offsets of up to
   20 Hz and clocks up to 1800 ppm out: 2209 of 2281 whole frames and 1055 of
   2219 damaged ones, where with neither this nor the hold it was 2061 and
   909.

   A frame has to have been met by an earlier look for that. When one look
   brings two stations' frames at once, header and all, the one offset is
   still taken for both, and a frame some 20 Hz from it can be lost. It takes
   a frame shorter than the period, or a program that hands over a whole
   recording in one call: those mixes delivered 1639 of the 2281 whole frames
   that way, and 1638 before.

   Each frame that is lost is counted once, whatever looks come to it: what a
   look has counted of frames the scan has not passed is taken back when they
   will be looked at again. In 1800 random mixes, each sliced three ways,
   `Undecoded` read more than the frames lost in 126 of 5400 runs before and
   in none after. Of 1200 other mixes sliced the same way it read one more
   than the frames lost in two of 3600 runs, both of one scene (2026-12-31).

   A damaged frame can also be lost that a receiver without some of this
   delivered. Those 1200 mixes (2026-12-31) were compared frame by frame with
   the receivers this one was made from. In 100 ms chunks, in chunks of a
   random length and in one call it delivers 2950, 2950 and 2178 of 3018
   whole frames, where they delivered at the most 2757, 2829 and 2177, and
   1450, 1451 and 1093 of 2982 damaged ones, where they delivered at the most
   1344, 1391 and 1079. No whole frame that one of them delivered is lost.
   Three damaged ones are, one of them in 100 ms chunks: 518 octets of
   QAM16-1/2 cut short, in a scene where a whole frame both had lost is now
   delivered.

   Frames of 440 octets at rate 1/2 and 1024 at rate 3/4 with part of the
   body cut down to a floor of −92, −60 or −40 dBFS, sixteen placements a
   cell on three profiles: a cut of 2 symbols lost every one before, and now
   rate 1/2 is delivered in all 16 with up to 12 symbols cut and rate 3/4
   with up to 8. A header for 4095 octets with 4 or 23 symbols of a body
   behind it leaves the gate open for about half a second after the carrier
   has gone, and a frame that starts inside the span it stated is delivered
   at its own end. Of the 195 decodes above two changed, both of air
   recordings on `anyradio` in 100 ms chunks: one of 2026-09-25 gives three of
   its frames where it gave one, and the session under mains hum seven where
   it gave five.

   **How often one call reads the same audio.** The scan goes back over a
   settled region that delivered nothing in two cases named above: to the
   start of a region that a cut frame's header makes longer, and to the first
   quiet that only a hold bridged. Both happen inside one call to the
   receiver, and what is behind can hold another header that does the same.
   Until 2026-12-31 nothing bounded that. Under a closed squelch, six headers
   at three carrier offsets, each kept heard over the dips behind it by
   pilots laid for it, and then 45 s of the staircase of levels of stage 3
   had one 100 ms call read the burst 11.7 times over, and a call that held
   all of it 14.6 times: 5.9 and 7.4 s of an Apple M4 Pro. So the looks at
   one stretch of audio now share one account: together they read at most
   about three times the audio, which is what stage 3 lets one look read, and
   30 s more, which the look that goes back may use for its own stage 3 too.
   One look of that kind can so read more than three times its own audio; the
   bound is on all of them together. The two calls read it 3.0 times and
   take 1.5 s each. The longest of 48 scenes made to use the 30 s up took
   2.3 s in 100 ms chunks and 3.0 s in one call, and 4.9 and 9.6 s before.
   The account is for a burst, or for each part of one that settles by itself:
   a call that holds several can read that much more for each. A look at a
   burst that is still arriving may follow in the same call and is not charged
   to the account; it reads the audio once more, and under its own level what
   the three times have left. Beyond that all such looks have 30 s between
   them, until the scan has passed that audio or a frame decodes, or every
   call that ends in one would be given them again.
   When the account is empty
   the region is consumed whole, and a frame behind a cut one can be lost
   with it; and when the looks at an arriving burst have used their 30 s up, a
   whole frame under louder audio can be passed over, which the settled look
   behind them does not always find. Both are silence, not a wrong frame. None of the 1200 mixes above
   lost one by it; without the 30 s one whole frame was. Nor did any of 2000
   mixes of cut frames, whole frames at another carrier offset and hiss louder
   than both, 2984 whole frames in each of three slicings, against a receiver
   without the account; with the 30 s kept from stage 3, 55 of them were in one
   call and 2 in calls of one second.

   The account is for audio that delivers nothing, and it is closed when a
   frame decodes: a region that holds several frames is looked at once more
   for each, over what is left of it. Handed over in one call that is many
   looks in a row; in 100 ms chunks a frame is delivered as it arrives.

   What this leaves. A sender who follows a header with audio that carries
   the body's pilots is heard, and holds the scan for as long as he sends
   them. A header whose frame never came still stands to its stated end
   when nothing decodes behind it under an open squelch, and the one retry
   then reads the whole stated length in one look (3.0 s for the 52 s of
   4095 octets of BPSK-1/2 on `anyradio`, 2.4 s on `dataport`, with 30 s
   more hiss than that behind the header, on an Apple M4 Pro; 3.5 and 2.4 s
   until 2026-12-29; not measured on a Raspberry Pi). At most four
   appointments stand at once, so that headers sent one after another do
   not cost such a look each. They cost more than four, because a retry that
   fails can read another of the headers and make an appointment for it: 40
   to 200 headers 0.1 s apart and then hiss made 6 to 10 looks of over a
   second, the longest 3.8 s, and the receiver that waited on every header
   made 4 or 5, the longest 5.2 s. In all it is up to 1.8 times the work (40
   headers on `dataport`: 25 s for 70 s of audio, and 14 s then). A fifth
   appointment puts out the one least of whose body was heard over the last
   32 symbols read, the oldest of equals, and that frame is then not
   retried. A frame that is there keeps its place: with 0 to 12 headers of a
   stronger station landing in the body of a 1024-octet BPSK-1/2 frame, 2 to
   5 dB over it, all 309 cells of six frames delivered in 100 ms chunks what
   the receiver before this change did, and so did the 192 cells at 2 and
   4 dB in 256-sample periods and in periods of a second. (Since 2026-12-29
   six of those 309 cells deliver one or two of their six frames more.) And of two
   frames that collide it is not always the same one that is delivered: a
   frame decoded from inside the stated span of another ends
   that other's appointment. With a 13-octet QPSK-1/2 frame 3 dB over the
   body of a 440-octet BPSK-1/2 frame, the long frame was delivered in 6 of
   6 placements before; now it is the long one in 3, 2 and 5 of 6 on the
   three profiles and the short one in the rest. Level with it or 6 dB
   under, and from 6 dB over, the same frame is delivered as before. With
   QAM16-3/4 for the short frame, 6 and 10 dB over, mostly neither survives:
   33 of those 36 placements before and 32 now.

   **Where this gate does not meet §20.9.1 item 5.** The floor is learned
   in the order audio arrives, and one call to the receiver is one look. A
   receiver that has heard nothing, handed open-squelch hiss and the keyups
   that quiet it in a single call, takes its floor from the quietest audio
   in that call, which is the carriers: no idle level stands above them to
   depart from, and frames under the hiss and less than 13 dB over the
   carrier are never offered to the demodulator. Measured 2026-12-27 with
   hiss at −30 dBFS, carriers at −61 and frames at −52: three keyups, 18
   frames over three alignments, delivered 0 in one call and 18 in every
   period from 256 samples to one second; the floor stood at −61.3 dBFS and
   the threshold at −48.3. Nothing is counted but the regions of hiss. The
   same call decodes when anything quieter than the carrier comes first in
   it (a receive mute, a squelch that was closed), and a receiver that has
   already heard the channel idle is not affected. The capture backends
   deliver 100 ms at a time, so a station does not meet this; a program
   that hands a whole recording to the receiver does, and should hand it
   over 100 ms at a time. Having the receiver do that itself removes the
   fault (18 of 18, and the receiver's tests pass), and is not done: it
   changes what a one-call decode costs, and the benchmark's worst-case
   real-time factors fell by up to half on the one machine it was tried
   on, figures this project publishes from hardware that was not at hand.

   When the floor follows a channel that has become louder depends on the
   slicing too, and here the 100 ms calls of the capture backends are among
   those that lose frames. The count of about 5 s that lets it follow starts
   again whenever a look finds a frame still being heard arriving, and whether
   one does depends on where the looks fall. Measured 2026-12-29 with 4 s of
   silence and then hiss at −35 dBFS that no carrier quiets, and 144 short
   frames 10 dB over it, one a second: `dataport` delivered 144 in calls of
   256 and 1024 samples, 107 in 4800 and 112 in 9600; `dataport-wide` 104,
   144, 106 and 112; `anyradio` 144, 144, 144 and 111. The frames are lost
   once the floor has followed, because the gate needs about 12 dB over noise
   that goes on under and between frames, and a receiver that had learned its
   floor from that hiss delivered 0 of 238 on every profile. So it changes
   delivery only for frames under that limit. With a carrier that quieted the
   hiss by 3 to 26 dB, every frame at that level was delivered. In calls
   longer than 100 ms the count also runs slower than the audio: all-loud
   audio was followed after 5.1 s in calls of 4800 samples, 10.0 s in 9600 and
   20.0 s in 19200.

   Apart from the slicing, the floor can settle on a carrier that quiets the
   hiss only a little. In the same scene with frames level with the hiss and a
   carrier 9 to 11 dB under it, in calls of 4800 samples, `dataport` and
   `dataport-wide` delivered 50 or 51 of 117; at 12 dB they lost 3 and 5, and
   at 13 dB none. `anyradio` lost none, and neither did any profile when it had
   heard the hiss first.
2. **Bulk CFO removal before timing.** The Schmidl & Cox correlation is
   computed on the analytic signal (Hilbert transform, 511-tap FIR): its
   magnitude is offset-independent, its angle at the peak is the coarse
   offset (unambiguous to ±46.9 Hz). Real-valued correlation first loses
   13 dB at 20 Hz offset. Candidate lags must carry real energy — within
   13 dB of the loudest level the audio holds for a preamble's length (an
   energy floor of ×0.05 of it; measured from the loudest single window
   until 2026-12-27, a click 25 dB over a frame and 70 ms ahead of it took
   the frame's lags out of this search, nothing was removed, and a frame
   20 Hz off was lost in some slicings of the audio and not in others) —
   and a plausible correlation coefficient: the normalised metric cannot
   legitimately exceed 1, so lags scoring above 1.01 (a 1 % numerical
   tolerance) are disbelieved outright. A normalised metric over
   near-silence otherwise manufactures peaks — measured, a lag in the
   quiet tail after a transmission scored 6.36, beat the genuine sync
   symbol's 1.000, and derotated a good frame by a whole carrier spacing.
   Peaks below 0.5 are disbelieved — a weak accidental peak once invented
   a 46 Hz offset on a perfect channel. Correction below 0.25 Hz is
   skipped.
3. **Coarse timing by Schmidl & Cox, normalised by the geometric mean of
   the two half-window energies; several candidates, not one.** Noise
   eventually scores 1.000 given enough lags, so the top few well-separated
   candidates go to the matched filter instead of trusting the maximum.
   Candidates are screened for energy here too: a lag whose one-symbol
   window holds less than a quarter (−6 dB) of the loudest level the audio
   holds for a preamble's length is not considered. A transmission holds
   its level that long and a click does not: judged against the loudest
   single window, the step of a radio's own receive audio returning vetoed
   the frame behind it (2026-09-25). Open-squelch hiss holds its level too,
   and a frame over a carrier that quiets it sits under it (hiss −30 dBFS,
   frames −52, on the air on 2026-09-28), so a look that held a preamble's
   length of hiss beside a frame refused every lag of the frame, here and
   in stage 2, and counted nothing. Which looks do depended on the slicing
   §20.9.1 item 5 says must not matter: a keyup handed over whole, a
   period over 200 ms, and in 100 ms chunks a carrier that drops less
   than 30 ms after its last frame at a receiver that does not mute (the
   reference sender unkeys 30 ms after its last sample, so it is just
   outside that; a sender with a shorter tail is not). So when the
   audio decodes nothing at its own level, and holds no header of a frame
   still arriving, each stretch of it 3 dB or more under that level is put
   through stages 2 to 9 by itself, provided it is long enough for a frame;
   and so on down, until the look has read again twice the length of the
   audio it began with, or, where it goes back over audio already read, until
   the account of stage 1 is used up. A stretch longer than what is left of
   that is passed over. Without the bound (until 2026-12-29) audio that steps down 3.2 dB
   at a time and then holds its lowest level was read again for one level
   after another, none of it a frame: 72 s of it in one look of 8.4 s on an
   Apple M4 Pro, now 2.1 s. The cost of a pass is nearly all stage 2's filter, which is
   run once for the bulk offset and once more, whatever the number of
   starts, for the offsets of stage 5: some 9 ms of that machine for each
   second of audio each time. A look that finds no header is therefore at
   most six runs of it over at most 75 s of audio, by that figure about 4 s
   there, and the 30 s of stage 1 on top when it goes back; not measured on a
   Raspberry Pi. Demodulating what the header check lets
   through, at most four starts a pass, comes on top, and so does trying a
   frame where its header was read (stage 1): one more run and one more
   demodulation over that frame's own length, for each of the five there can
   be at most in one look and only for one heard to within 20 symbols of its
   end. Over the recordings
   and the receiver's own tests a look had read at the most 0.95 of its
   audio again when it found a frame this way (159 looks).
   The lines overlap (−3 dB to be looked at alone, −6 dB to be refused) so
   that no frame straddles one, and a look does not try again a frame
   start whose header it has judged, so that a frame between them is one
   trial against its block CRCs (§20.9.3) and one count when it fails.
   A stretch runs to the last sample of its last window under the line;
   cut half a symbol inside the louder audio's edge, it stopped short of
   the stated end of a frame that the hiss follows on the very next sample
   (38 of 40 over twenty alignments of two frames, 34 before any of this,
   40 uncut), and uncut it relies on stage 2 judging by the level held for
   a preamble. One edge remains: frames 20 Hz off and 8 dB under a second
   of hiss handed over with them in one call, 36 of 40 (1 before).
4. **Fine timing by matched filter** against the profile's known
   time-domain sync symbol, searched asymmetrically (the correlation
   plateau extends up to 212 samples early — prefix plus cyclic ramp),
   normalised by template energy, not window energy.
5. **Fine CFO from the reference pair**: the per-carrier phase difference
   between the two identical reference symbols, fitted by Theil–Sen against
   carrier index — slope is clock error, intercept is carrier offset
   (unambiguous to ±23 Hz; the coarse stage has already centred it).
6. **Channel estimate** = average of the two reference symbols (after
   removing their mutual gain/phase), divided by the known sequence, then
   smoothed ±6 carriers with the linear-phase ramp removed and restored
   (raw two-symbol estimates put a −10 dB EVM floor under everything).
   In-band SNR is measured from the reference pair's difference — it
   cancels the signal and the transmitter's clip distortion exactly, so
   the number means the same thing whatever mode is riding on the frame.
7. **Header decode** with the FFT window nudged by the drift predicted at
   symbol 3 from the reference-pair clock estimate (without it, frames die
   at the one untracked symbol beyond ~2000 ppm). LLRs are folded modulo 76
   and Viterbi-decoded; the CRC decides.
8. **Data demodulation in two passes.** Pass 1 measures per-symbol timing
   from the pilots' phase slope, flying its window closed-loop on a median
   of recent measurements (a single symbol's measurement is noisier than
   the drift it measures). A Theil–Sen line through all measurements gives
   the drift model; if the line's median absolute residual exceeds 1.5
   samples — a wandering, not linear, clock — a ±8-symbol running median of
   the same measurements replaces it. Pass 2 re-runs the FFTs with windows
   on the model, corrects the residual sub-sample ramp, re-measures only
   common phase and gain per symbol from the pilots, and emits max-log LLRs
   scaled by the per-symbol pilot residual, clamped to ±40.
9. **Depuncture, descramble, deinterleave, per-block soft Viterbi, CRC.**
10. **Input conditioning:** profiles whose lowest carrier is at or above
    1000 Hz get a 2-pole Butterworth high-pass at half the lowest carrier
    frequency (handhelds deliver most of their power as sub-audible rumble;
    measured: 96 % of received power below 100 Hz). Profiles starting lower
    get none — a corner tight enough to help would smear their own bottom
    carriers, whose group delay must stay inside the 20-sample prefix.
11. **Hum retry.** A frame whose header decoded and whose payload did not
    is demodulated again with mains hum taken out. The receiver rebuilds
    what was sent from what decoded — the preamble and pilots outright,
    passing blocks exactly, failed blocks as the Viterbi decoder's best
    guess — through the modulator's own interleaver and clip-and-refilter,
    fits a comb of 50 or 60 Hz harmonics to what the rebuild leaves of the
    audio, subtracts it and demodulates again: only when the comb scores
    8 dB or more (frames killed by white noise alone scored −0.4 to
    5.8 dB), and for at most three passes, a further pass only when the one
    before it turned another failed block into a passing one. A retried
    frame is delivered only on its block CRCs, and only if its header and
    every block that passed the first look read the same. Hum under the far
    carrier cost QAM64-3/4 five of twelve data frames on the air
    (2026-10-07); over the stations' recordings at the `anyradio` profile
    the retry took undecodable frames from 26 to 7.

A frame whose payload fails may be looked at more than once. A streaming
scan that finds no frame starts its next look eight symbols short of where
it stopped, for a preamble straddling the boundary, so once more audio
arrives it reaches again a frame short enough to lie in that overlap; a
settled pass often tries the frame once more when its region ends; a scan
that went on behind a header whose frame was not heard (stage 1) is
followed, at that frame's stated end, by a retry that reads the same audio
again; and the hum retry adds up to three passes. Delivery is decided by the
CRCs at every look, and §20.9.3 counts what the extra looks cost.

**Where stage 3 does not meet §20.9.1 item 5.** Its stretches under a
level are looked at only when nothing decodes at that level. A frame more
than 6 dB under a louder frame that follows it in the same look is
therefore not tried: the louder frame decodes and the scan resumes at its
end. No counter moves, since nothing was tried. Measured 2026-12-28 with two
frames 50 ms apart on one carrier, over twenty alignments: 20 of 40 delivered
in one call with the first frame 7, 9, 15 or 25 dB under the second; 40 of 40
at 3 and 5 dB, and at every level in 100 ms chunks, where the first frame
decodes before the second has arrived. In 400 ms periods it was 20 of 40 too
until 2026-12-29; there an earlier look has read the quiet frame's header, and
it is now tried where that was (stage 1). The loss is as old as
the level test (the same counts before any stretch was looked at), and a
louder frame ahead of a quieter one is delivered every way. The capture
backends deliver 100 ms at a time, so a station does not meet it; a program
that hands the receiver longer pieces does. Having the receiver take a long
call 100 ms at a time removes it (40 of 40 in every cell), and is not done,
for the reason given under stage 1. Of what stage 3 is known to lose, only
its one remaining edge is counted: the four frames 20 Hz off read as three
undecodable frames and one failed header.

None of the constants in this subsection are interoperation requirements;
all of them are answers to failures an independent implementation will
eventually reproduce.

### 20.9.3 Residual error: what "never wrong" costs

The delivery rule of §20.9.1 — a payload reaches the layer above only when
the header CRC and every block CRC verified — is an arithmetic guarantee,
not an absolute one, and an implementation that states the guarantee owes
its reader the residual.

Each block carries CRC-16/CCITT-FALSE over its 32 payload octets (256
bits; with the CRC and the 6 tail bits they make the 278 information bits
of §20.6.3). That polynomial is `(x+1)·p15`, so it detects with certainty
every odd-weight error pattern, every pattern of weight ≤ 3, and **every
single burst of 16 bits or fewer**. The only patterns it can miss are
even-weight, of weight ≥ 4, and spanning more than 16 bits. A block that
fails to decode and then passes its CRC anyway must therefore have failed
in that one specific way.

Two such collisions were observed and analysed in a 76.7-million-block
simulation campaign in August 2026, out of 1,166,558 wrong decodes: error
patterns of weight 10 spanning 23 bits and weight 12 spanning 27 bits,
each with a CRC that legitimately matched. The naive bound predicts
`N × 2⁻¹⁶` undetected acceptances; the measured rate was **0.11 × 2⁻¹⁶ per
wrong decode**, an order of magnitude below the ceiling, because a
constraint-length-7 Viterbi decoder's near-misses are dominated by short
and odd-weight patterns that fall squarely in the guaranteed-detected
classes.

For an implementer sizing the risk: at the block error rate a rate
controller parks on (about 1 %), that is on the order of **one undetected
block per 1.9 GB delivered**; at a 10 % block error rate, per ~170 MB; at
the deep operating point of a marginal path (a 34 % block error rate in
that campaign), per ~37 MB. *Delivered* counts the blocks that decode
correctly, 32 octets each: at a block error rate p each wrong decode comes
with (1 − p)/p of them, so the volume per undetected block is
32 × (1 − p)/p × 2¹⁶/0.11 octets. These figures count one decode
per block. Each further look at a block that does not decode
correctly — a scan re-reading a failed frame, a pass of the hum retry
(§20.9.2) — is another trial against its CRC, so a receiver that looks at a
failed block k times owes up to k times the residual, and the delivered
volumes above shrink in proportion. No layer below the application
currently catches it — this waveform transmits no whole-PDU CRC (§20.8.9),
the frame layer carries no checksum (§10.14), and the link layer has no
transfer digest.

The prime directive is therefore stated exactly: **a bad decode is silent,
never wrong, down to a documented residual of 2⁻¹⁶ per wrong block
decode.** An application that cannot accept that bound — a software
distribution, a financial message — MUST carry its own end-to-end
integrity check, exactly as it would over any other transport. This is not
a defect to be fixed by a larger CRC without measurement: widening the
per-block CRC costs airtime on every block of every frame, while an
end-to-end digest costs a few octets per transfer and catches the residual
wholesale.

> **The residual counts errors, not forgeries.** Nothing in this waveform ties
> a header to the body behind it: each is checked by itself. A station that
> sends a header of its own on a real body, naming a shorter length that takes
> as many blocks, passes the header CRC and every block CRC, and the receiver
> delivers the payload cut to the length the header states. A header stating 33
> octets on a real body of 64 octets did so on each of the three profiles
> (2026-12-29). That meets item 1 of §20.9.1 as written, and it is the frame
> layer's Length rule (§10.6) that has to refuse the result, so a program that
> takes payloads from this layer without the frame layer needs a length check
> of its own.

## 20.10 Known-answer vectors

Notation: bit strings run left to right in transmission order; ±1 sequences
are generator outputs in order.

Every value in this section is held to the reference implementation by
`phy/ofdm/specvectors_test.go`, which computes each one and also checks that
this section still prints it, so the document and the code cannot drift
apart unnoticed.

**CRC-16 (§20.5).**

    CRC16("")           = 0xFFFF
    CRC16("123456789")  = 0x29B1
    CRC16("A")          = 0xB915
    CRC16("sterna")     = 0x16B1
    CRC16(32 x 0x00)    = 0xF14C

**MLS generator (§20.5), first 20 outputs.**

    seed 0x1234: +1 +1 -1 +1 -1 -1 +1 +1 +1 -1 +1 +1 -1 +1 +1 +1 -1 +1 +1 -1
    seed 0x4321: -1 +1 +1 +1 +1 -1 +1 +1 -1 -1 +1 +1 +1 +1 -1 +1 -1 +1 +1 +1
    seed 0x2ACE: +1 -1 -1 -1 +1 +1 -1 -1 +1 -1 +1 -1 +1 -1 +1 +1 +1 -1 +1 +1

**Scrambler (§20.5), first 32 output bits.**

    seed 0x7A5F: 11111010 01011110 00011101 11000100
    seed 0x1B3D: 10111100 11011001 10001010 11010101

**Sync symbol, `dataport` (§20.8.3).** First 13 occupied bins and signs
(sign × √2 is the transmitted value):

    bin  8:+1  10:-1  12:-1  14:+1  16:+1  18:+1  20:-1
    bin 22:+1  24:-1  26:+1  28:-1  30:-1  32:+1

**Pilot values (§20.5)** at the `dataport` pilot indices
i ∈ {0,7,14,21,28,35,42,49}:

    s=0: -1 -1 -1 +1 +1 -1 -1 +1
    s=1: +1 -1 -1 -1 -1 +1 +1 -1
    s=2: +1 -1 -1 -1 -1 -1 -1 +1
    s=3: +1 +1 +1 +1 -1 -1 -1 +1

**Header codeword (§20.8.4)** for mode 3 (QAM16-1/2), length 100:
header word 0x3064, CRC16(0x30,0x64) = 0x34B8, and the 76 coded bits are

    0000111001 1100010100 1001111100 0100110101 0100010101 0101100100
    1110100111 000000

**Block codeword (§20.6.3).** For a block of 32 zero bytes at rate 1/2
(CRC 0xF14C), coded bits 0..503 are all zero and bits 504..555 are

    0000000011 1010010110 0101000010 1110101100 0001011100 00

The same block at rate 3/4 is 372 bits; bits 332..371 are

    0000000000 1110101010 0001110111 0001110000

For a block of the bytes 0x00..0x1F at rate 1/2 (CRC 0x23B3), coded bits
0..63 are

    0000000000 0000000000 0000000000 1101001111 1011110100 1111101100
    1110

---

# 30 The ARQ layer: sessions and reliable delivery

This chapter specifies the sterna link layer: how two stations open a
session, move host data across it reliably, identify themselves, adapt
their transmit rate, and close or abandon the link. It builds on
chapter 10, which defines the frame types, flags, reason codes and
encoding rules used here without restating them. The reference
implementation is the Go package `internal/arq/` in the sterna source
tree.

This chapter leans on the **[guidance]** marker of §3: values so marked
are internal tunables of the reference implementation, not protocol —
two stations with different timers, retry budgets or window depths
interoperate.

---

## 30.1 Model

A session is a reliable, ordered, bidirectional byte conduit between
exactly two stations over a half-duplex frame service. The frame
service delivers whole frames that have already passed integrity
checking (the physical layer's CRC gates — for sterna-OFDM the header
and per-block CRCs of §20.8.9); the ARQ layer never sees a corrupted
frame, only a missing one.

A station is, informally, in one of five states:

| State          | Meaning                                             |
|----------------|-----------------------------------------------------|
| IDLE           | no session, not answering calls                     |
| LISTENING      | no session, willing to answer calls                 |
| CONNECTING     | a call is in progress, outbound                     |
| CONNECTED      | a session is up                                     |
| DISCONNECTING  | an orderly teardown is in progress                  |

The states are a description, not a wire artifact. The
protocol-visible facts are only: whether the station answers a
CONNECT (§30.4.3), whether it holds a live session identifier
(§30.3), and what it transmits.

Everything in this layer is driven by a single logical thread of
control per station. On a half-duplex radio the station can only do
one thing at a time; implementations that mirror that in their
structure remove a whole class of races. **[guidance]**

---

## 30.2 Invariants

The following are frozen for protocol version 1 and MUST NOT be
reinterpreted by any conforming implementation:

- **Session identifier 0 means "no session."** A frame whose Session
  field is 0 belongs to no conversation. A live session identifier is
  never 0 (§30.3).
- **Ack is cumulative.** An Ack value N means every sequence number
  up to and including N, in wraparound order, has been received
  (§30.5.4).
- **SREJ is cumulative plus a bitmap of holes.** Anything covered by
  the bitmap as far as the sender reads it — up to the poll the SREJ
  answers — and *not* flagged has been received and MUST NOT be
  retransmitted. A bit is never clear for a frame the receiver does not
  hold: the padding of the last octet is ones (§30.5.5).
- **FlagPoll marks the frame after which exactly one reply is
  expected.** A receiver MUST answer every DATA frame carrying
  FlagPoll and MUST NOT answer a DATA frame that does not (§30.5.3).
- **Sequence numbers are 16-bit and wrap.** Ordering is decided in a
  half-space window, never by plain integer comparison (§30.5.1).
- **A session frame is marked with the end that sent it.** FlagAnswerer
  is set on every session frame from the station that answered the
  session's CONNECT and clear on every one from the station that sent
  it, and a station never acts on a session frame bearing its own mark
  (§30.3).
- **A refusal is final.** A CONNACK that cites the call's session
  identifier with any reason code but `normal` (0x00) and `retry later`
  (0x07) ends the call attempt; the caller MUST NOT retry it (§30.4.2).
  `retry later` is a question to the station that has the caller's
  callsign, and the call goes on (§30.4.4).
- **A retransmission is never renumbered.** Sequence numbers are
  assigned once, before first transmission (§30.5.7).

A station meeting a frame of a version it does not implement MUST NOT
act on it, but MUST be able to skip it using the frozen length field
in the invariant header prefix (§10.1). An unknown version is never an
excuse to stall the receiver.

---

## 30.3 Session identifiers

A session is named by a 32-bit identifier chosen by the **calling**
station and carried in its CONNECT frame. The answering station
adopts it. All session frames — DATA, ACK, SREJ — cite it, which is
what substitutes for callsigns on those types: the identifier names
the link, so the airtime cost of long callsigns is paid at
establishment and identification only.

Requirements:

- The identifier MUST be drawn from a cryptographically strong random
  source. It MUST NOT be 0; an implementation whose generator yields
  0 substitutes another non-zero value (the reference maps 0 to 1).

  > **Why cryptographic randomness for a non-secret:** until frames are
  > authenticated, the session identifier is the only thing
  > distinguishing the peer's traffic from a stranger's. An identifier
  > an attacker can predict is one an attacker can inject against. A
  > clock-seeded generator additionally fails the collision case: two
  > stations started together seed alike and draw alike.

- A receiver MUST accept a session frame (a type that carries no
  callsigns) only if the frame cites the receiver's current session
  and the receiver is in a session (or opening one). Session frames
  citing any other identifier — including 0 — MUST be ignored.

- **Every session frame carries the mark of the end that sent it**, in
  FlagAnswerer (§10.5, §10.8.2). The station that sent the session's
  CONNECT (the *calling* station: the one whose CONNECT's identifier the
  session has) MUST send every DATA, ACK, NAK, SREJ and MODE frame of the
  session with the flag clear. The station that answered it MUST send
  every one with the flag set. After a crossed call (§30.4.3) the station
  that abandoned its own call and answered is the answering station. A
  receiver MUST ignore a session frame that cites its session and bears
  its own mark — flag clear, at the calling station; flag set, at the
  answering station — silently and whole: nothing delivered or held, no
  poll answered, no acknowledgement taken from it, and the peer not
  counted as heard (§30.8).

  > **Why:** the two directions of a session were indistinguishable. A
  > station that heard one of its own session frames again took it for
  > its peer's: its own DATA was delivered to its own host as received
  > from the peer, and its own ACK, heard while it waited for one,
  > confirmed to it data the peer had never received (both shown on the
  > reference). That takes no forger: a repeater that plays back what it
  > has heard does it, and so does any echo later than the few seconds
  > for which the reference's radio layer discards an exact copy of its
  > own last transmission. On a routed session the path's `Origin` already
  > told a station its own frames (§10.10.4); a direct session had
  > nothing.
  >
  > **What a frame without the mark means:** there is none. The flag
  > clear says "from the calling station". An implementation that never
  > sets the bit can therefore call a conforming station and exchange
  > data with it, and cannot answer one: its session frames would be
  > dropped by the caller as the caller's own. That is the intended
  > price of making the mark mandatory while there is no deployed
  > station to stay compatible with.
  >
  > **What it is not:** authentication. A station that has heard the
  > session can set the bit either way in a frame of its own making
  > (§30.13). The mark stops a frame from being taken for the other
  > direction's by accident or by plain replay; a replay of the *peer's*
  > own frame is still the peer's, and is handled as any duplicate is
  > (§30.5.6).

  Addressed frames (ID, CONNECT, CONNACK, DISC, DISCACK, BEACON, CQ, PING,
  PONG) name their sender in Src and do not use the flag: it MUST be sent
  clear on them, and a receiver MUST NOT read it there.

- Addressed frames (types that carry callsigns) are matched by
  destination callsign against every identifier the station answers
  to, compared case-insensitively, whitespace-trimmed, and otherwise
  exactly: SSIDs and suffixes are never stripped or folded
  (`W1AW-7` and `W1AW` are different stations).

- Frames addressed to nobody or to a broadcast destination (`CQ`,
  `ALL`, or an empty destination) MUST be accepted only when their
  type is one-to-many by design: ID, BEACON and CQ. In particular a
  CONNECT addressed to a broadcast destination MUST NOT be answered.

  > **Why:** an earlier revision exempted every addressed type, and a
  > CONNECT sent to the pseudo-callsign "CQ" was accepted as though it
  > had named the receiver — a station could open a session without
  > knowing the callsign it was calling.

- **Absent identifiers** (the delegation of §10.8.1, answered): version 1
  transmits an empty destination only on ID (§30.7), the pseudo-callsign
  `CQ` as the destination only on CQ (§30.11), `ALL` as the destination
  only on BEACON (§30.15), and both callsigns present
  on every other addressed frame it generates. On receive, the reference
  imposes no explicit presence check; the matching rules above make an
  absent destination unanswerable except on the one-to-many types, and an
  absent *source* on an accepted type leaves any reply unaddressable — see
  the flagged note in §30.4.3.

---

## 30.4 Session establishment

### 30.4.1 Before the call: identification and the calling rung

A calling station MUST transmit a station identification (ID frame,
§30.7) before the first CONNECT of a call attempt. Identification is
not conditional on the identification timer: the call may be the
first thing an otherwise silent station puts on the air. The ID SHOULD
go out in the same transmission as that first CONNECT, ahead of it
(§30.7 says why, and when not); retransmissions of that CONNECT (the
retries of §30.4.2) need not repeat it, except the last, with it or
after it (§30.7).

When rate adaptation is enabled (§30.9) and the modem has a mode
ladder, the pre-call ID, every CONNECT, every CONNACK answering a
CONNECT, and the identification that accompanies an accepting or a
refusing CONNACK MUST be transmitted at the **calling rung**: one rung
above the most robust mode of the ladder, or the most robust mode when the
ladder has only one rung — or at the station's current rung, where that
is already below it. The previous mode is restored afterwards; where data
opens is the station's own choice (§30.9.5). The frames of an orderly teardown go at the calling rung too
(§30.10.1), and so does every identification a connected station
makes, on its interval or as the session ends (§30.7). When adaptation
is disabled the operator has pinned a mode, and calls and teardowns go
out at that mode.

> **Why one above the bottom, not the bottom:** the bottom rung is the
> most robust *modulation*, not the most robust *frame* — its symbols
> carry the fewest bits, so the same bytes take the longest airtime and
> accumulate the most clock drift. Measured on the reference waveform,
> QPSK-1/2 delivered frames a real path where BPSK-1/2 decoded 1 in 18.
>
> **Why the handshake starts low at all:** establishment is the one
> exchange where a mode the far end cannot demodulate is fatal rather
> than slow — there is no session yet for rate control to converge on.
> Both ends stepping down one rung per retry cannot cross a large gap
> inside a shared retry budget. A call is a few dozen bytes; the extra
> airtime at a low rung is a fraction of a second. Teardown starts low
> for a reason of its own (§30.10.1): nothing in it is retried, so rate
> control cannot repair it, and a DISC the far end cannot decode leaves
> that end connected.
>
> **Why not climb to it:** a station already below the calling rung got
> there on rate control's own evidence; a call or a teardown does not
> override it. For a call that evidence is its own unanswered CONNECTs
> (§30.4.2): from the reference's default ceiling the fifth and sixth of
> six attempts go at the most robust mode. Sending all six at the calling
> rung was built, measured and taken out (2026-12-28, the reference
> waveform, in simulation only). The header of a frame is the same at
> every rung; it is the payload that the most robust mode saves, and where
> noise is what ends a CONNECT that is 2 to 3 dB: of 200 CONNECTs through
> a simulated narrow-FM path, 72 were decoded at BPSK-1/2 and 49 at
> QPSK-1/2 at one noise level, 40 and 4 a decibel further down, 9 and 0 a
> decibel below that (`dataport`: 49 and 5, 21 and 0, 4 and 0). As whole
> calls between two stations at the reference defaults, 20 a side, as the
> reference calls against all six at the calling rung: at that second
> noise level towards the called station and 5 dB less on the way back,
> 10 and 4 calls connected; a decibel better, the same both ways, 10 and
> 6; over a 1 Hz fade 20 and 19; over mains hum 7 and 6. On the two noise
> paths 11 of the 60 CONNECTs sent at BPSK-1/2 opened a session, and 9 of
> the 148 sent at QPSK-1/2 beside them. The most robust mode costs a
> call nobody answers 0.59 s more modulated audio (3.19 s against 2.60 s),
> and on a deep fade the shorter CONNECT is the one decoded more
> often (34 against 7 of 200 at 3 Hz to a depth of 0.99), which is why a
> call does not start there.

### 30.4.2 CONNECT / CONNACK

To call, the station:

1. Chooses a fresh session identifier (§30.3) and resets both
   sequence spaces to 0.
2. Transmits CONNECT with Src = its callsign, Dst = the called
   callsign, Session = the new identifier.
3. Waits for a CONNACK addressed to it.

On CONNACK with reason `normal` (0x00), citing the proposed identifier
(below), the session is open: the caller is CONNECTED, and the identifier
proposed in the CONNECT is the session's identifier.

On CONNACK with reason `retry later` (0x07), citing it likewise, the call
stands and is made again: §30.4.4.

On CONNACK with any other reason, citing it likewise, the call has been **refused, and a
refusal is final**: the caller MUST NOT retransmit the CONNECT.
Retrying a station that said "busy" wastes airtime and tells the
operator nothing new.

On no reply within the acknowledgement timeout, the caller MAY
retransmit the CONNECT, up to its retry budget (default: 6 attempts
total **[guidance]**). A routed call (§10.10.4) waits for its CONNACK as
for the reply to a one-frame group: the reference multiplies the timeout by
one plus the number of relays, as in §30.5.7, because the CONNACK crosses
each relay as the CONNECT did **[guidance]**. Each silent attempt SHOULD step the transmit
mode down one rung when adaptation is enabled (§30.9.3). The step is
taken on the rung data would open at: a CONNECT goes at the calling rung
until that rung is below it and then follows it down (§30.4.1), and a
call that ends with no session undoes its steps (§30.9.3). When the
budget is exhausted the call has failed; nothing further is
transmitted but the identification §30.7 owes a call that ends after a
CONNECT sent without one.

**Every CONNACK cites the session identifier of the CONNECT it answers**,
the one the caller proposed, whether it accepts, answers a repeated call
again or refuses:

- An accepting CONNACK (reason `normal`) MUST cite the caller's
  proposed session identifier; the reference ignores one that does not.
- A refusing CONNACK MUST cite it too. It MUST NOT cite an identifier the
  refusing station holds: not the session it is in, not the call it is
  making, not the session it is closing. A CONNECT whose Session is 0 is
  refused citing 0 (§30.4.3).
- The identification sent with a refusal (§30.4.3) MUST cite Session 0.

> **Why a refusal says nothing of the refuser's session:** session frames
> are accepted on the identifier alone (§30.3) and so is a DISC (§30.10.1),
> so the identifier is all that stands between a session and a station that
> has not heard it. The reference once stamped every CONNACK, and the
> identification beside a refusal, with whatever session it held. One
> CONNECT under any callsign, sent to either station of a session or to a
> station making a call, drew a `busy` that cited that identifier; with it
> the sender had its own DATA delivered to the host as the peer's, put a
> frame of its own in place of one of the peer's, ended the session with a
> DISC, and answered a call in flight as the station called. The caller's
> own identifier tells it nothing it did not send.

**A caller MUST ignore a CONNACK that does not cite the session identifier
it proposed**, whatever its reason code: it is not an answer to this call.
Ignored means the wait it arrived in runs on to its deadline, as if the
frame had not been heard; it does not count as the answer, and it does not
bring the next CONNECT forward.

> **Why refusals too:** while a refusal carried the refuser's own
> identifier a caller could not tell one meant for it from any other, and
> the reference took every CONNACK with a reason as the called station's
> answer. That needed no forger: a station called a moment ago, whose
> `busy` was held back by its carrier sense, ended the next call, reported
> to the host as refused by the station called then. With the rule, a
> station must have heard a call's CONNECT, or the question of §30.4.4, to
> answer it with a CONNACK.
>
> **What is left:** a station that has heard the CONNECT can answer it in
> the called station's place, accepting or refusing, and the caller cannot
> tell. And one that has not heard it, but knows or guesses whom this
> station is calling, can send a CONNECT of its own under that callsign: it
> is a crossed call (§30.4.3), and where the callsign called is the lower of
> the two the caller gives up its own call, takes the identifier the CONNECT
> proposes and reports the station called as connected, listening or not.
> Both are the absence of authentication, and the source callsign would not
> help (below).

> **Flagged, not specified:** the reference caller does not check the source
> callsign of a CONNACK — consistent with the protocol's deliberate absence of
> authentication (anyone who could forge a CONNACK could forge worse), and
> because a station answers under its own callsign whatever alias it was
> called by, so the source of a genuine CONNACK need not be the callsign
> called.

**A station MUST NOT call itself.** A connect request whose destination is one
of the calling station's own callsigns is refused locally, before any CONNECT
is transmitted. Otherwise a station that heard its own CONNECT returned —
through a relay, or crosstalk inside its own interface — could answer itself and
open a session with no second party.

### 30.4.3 Answering rules

A station receiving a CONNECT addressed to one of its callsigns MUST
answer it or refuse it; it MUST NOT stay silent by policy. It is silent in
these cases and no others:

- the airtime it gives to such answers is spent (below), or a transmission
  it tried to make failed;
- the CONNECT bears FlagAuth (§10.5.2), or no source callsign (below);
- the CONNECT has not completed its route (below);
- the CONNECT crosses this station's own call and this station's call wins
  (below): the CONNACK it is owed settles both;
- the CONNECT bears the callsign of the peer of the current session, and the
  peer's answer to the question about it is awaited or the question could not
  be sent (§30.4.4);
- the station is one its operator has set never to transmit (the reference's
  `-monitor`).

> **Why:** to a caller, an unwilling station and an absent one are
> indistinguishable from silence, and the caller spends its whole retry
> budget finding out. One frame with a reason code answers the
> question at once.

**What other stations can draw is bounded.** Any station can draw a
transmission from this one with a frame under any callsign, and by a route
of its choosing from up to two relays as well. A station MUST bound the
time its transmitter is keyed for each of the two groups below, and
MUST NOT leave a bound to a setting that removes it.

*Answers nobody arranged:*

- a refusal, whatever its reason and whatever the station is doing;
- the DISCACK re-sent for the session closed before this one (§30.10.1).

*What a station sends for the calls it takes:*

- the acceptance (rule 5), and the acceptance repeated (rule 1);
- the DISCACK that answers the DISC of a session it accepted;
- the question put to a peer that seems to have called again (§30.4.4).

The two MUST NOT share a bound. The reference keeps a store of transmitter
time for each, full when it starts: 10 seconds, filling again at one second
for every twenty that pass, for the first; 10 minutes, filling at one second
for every ten, for the second. Each transmission draws from its store for as
long as it keys, the identification included, and one sent by a route draws
that again for every relay on the route. It goes out while anything is left
**[guidance as to the figures; having the bounds is REQUIRED]**. When nothing
is left the station transmits nothing, and nothing to say so: a call that
would be accepted is passed over and the station stays free. Two things draw
from the second store and are never held back by it: the DISCACK of the
current session, and the answer to a call that crossed the station's own.
The answer to a PING has a bound of its own (§30.13).

> **Why a bound, against the rule above:** the reference answered every
> CONNECT, listening or not. Asked every 2 s it was keyed for 54% of the
> clock (counted in a test, from the frames' keyed time), under its
> operator's licence, for anybody. A limit that says "I will not answer" is a
> transmission and limits nothing.
>
> **Why these figures:** a refusal and its identification are 1.21 s keyed
> at the calling rung on anyradio, 1.60 s at BPSK-1/2, so the store answers
> all six attempts of a call, or eight calls that each hear their first
> refusal. A twentieth of the clock is then one refusal in 24 s, inside the
> half minute a call goes on for, so a caller that meets an empty store is
> still answered unless somebody else takes that answer first. That is the
> cost: while a stranger keeps the store empty, a station that is busy or not
> listening looks absent.
>
> **Why taking calls is bounded too, and apart:** a listening station once
> accepted every call it was free for, on the ground that it had been told
> to. A CONNECT and a DISC under any callsign, one after the other every 2 s,
> then kept it keyed for half of every hour, 186 minutes in six hours by the
> frames' keyed time. A session opened and closed is 2.4 s of the answering
> station's keying on anyradio, so ten minutes is some 250 sessions at once
> and then 150 an hour; the same frames now key it for 46 minutes in six
> hours. Apart, because the first store is emptied with ten refused calls:
> while the two were one, that also stopped the station from answering again
> a caller that had missed its CONNACK, and from asking about a peer that had
> restarted.
>
> **Why the route is followed all the same:** a caller that came through a
> relay hears only what comes back by it. The refusal is charged for what the
> route makes it cost instead, and each relay has a bound of its own
> (§10.10.4).

**A routed call is answered once, and by its route.** A CONNECT carrying a
route (ExtPath, §10.10.4) is dealt with before everything below:

- A route that cannot be decoded is refused with CONNACK reason
  `protocol error` (0x08), sent direct: there is no route to turn around.
- A route not yet complete (`Next` < `HopCount`) means the CONNECT is still in
  transit: this station has heard it before the relay repeated it. It MUST be
  neither answered nor refused. The relay's copy, delivered, is the call, and
  it is answered once, like any other.

Every CONNACK answering a CONNECT, whether it accepts, answers again or
refuses, MUST go back along the route the CONNECT came by, reversed
(§10.10.4, *Direction*), or direct when the CONNECT came direct, and never
along a route of the answering station's own session or call. Its Session
field is that of the CONNECT it answers, as §30.4.2 requires.

> **Why:** a refusal is for the caller, and a caller that came through a relay
> hears only what the relay brings back. The reference once stamped every
> refusal with its own current route: none when it was idle or in a direct
> session, so a routed caller never heard the refusal and spent its whole retry
> budget on a station that had answered; its own session's or call's route
> otherwise, so that route's relay repeated a CONNACK meant for somebody else.
> It also refused both copies of a routed CONNECT it could hear directly as
> well as through the relay, the first keyed into the relay's repeat.

**Crossed calls are resolved first.** If this station is itself calling out —
it has sent a CONNECT and is awaiting the CONNACK — and the arriving CONNECT is
from the very station it is calling, the two calls have crossed. This is settled
before the numbered rules below, deterministically and with no extra frame: the
two callsigns compared are the Src of each station's own CONNECT (in the
reference, its primary MYCALL), and they are compared octet by octet, as
unsigned values, after mapping ASCII `a`–`z` to `A`–`Z` and nothing else
(§10.12), a callsign that is a prefix of the other being the lower, and **the
lower callsign wins.** The direction of
the fold is part of the rule: `[`, `\`, `]`, `^`, `_` and `` ` `` sit between
the upper- and lower-case letters, so two stations that folded in opposite
directions could order the same pair differently and both answer, or both
wait. The station whose callsign wins ignores the crossing CONNECT
and keeps waiting for the CONNACK it is owed; the station whose callsign loses
abandons its own outstanding call and answers the crossing CONNECT under rule 5.
Because both ends compute the same comparison, exactly one answers and the
session comes up under a single identifier. This tiebreak is REQUIRED: a station
that resolved a crossed call any other way could disagree with its peer about
which call survived.

**A teardown is settled first too.** For these rules a station tearing a
session down (DISCONNECTING, §30.10.1) is still in that session, and until the
teardown ends it refuses every CONNECT with CONNACK reason `busy` (0x01), at
the calling rung: from a third station, and from its peer whichever session
identifier the CONNECT cites. Rules 1 and 2 do not apply during a teardown; in the rules below,
"in a session" means CONNECTED.

> **Why the peer too:** a peer re-sending the closing session's CONNECT never
> saw that session open, and re-answering it would reopen what the station is
> closing. A peer calling under a new identifier is the restarted-peer case,
> but that rule (§30.4.4) exists to end a lockout that would otherwise be
> permanent; a teardown ends by itself within its bounded wait for the DISCACK,
> and the peer's next call is answered. The reference once accepted a CONNECT
> during a teardown, and the teardown then closed the session it had just
> opened, without a DISC: the caller was left connected to a station that had
> dropped it.

The decision procedure, in order:

1. **In a session, and the CONNECT cites that session's identifier:**
   this is a retry — the previous CONNACK was lost. Re-answer with
   CONNACK reason `normal`, at the calling rung, as an immediate
   reply (§30.6). No state changes.
2. **In a session, and the CONNECT is from the current peer but cites
   a different session identifier:** the restarted-peer rule,
   §30.4.4, which asks the peer before it gives the session up.
3. **In a session, or calling out, and the CONNECT is from a third
   station:** refuse with CONNACK reason `busy` (0x01), whether
   listening or not. The existing session, or the call in flight, is
   undisturbed.
4. **Not in a session and not listening:** refuse with CONNACK reason
   `not accepting` (0x04).
5. **Not in a session and listening:** accept. Adopt the CONNECT's
   session identifier, reset both sequence spaces to 0, record which
   local callsign was called (hosts route inbound sessions by it),
   and transmit CONNACK reason `normal` at the calling rung as an
   immediate reply (§30.6), identifying with it: the ID SHOULD share
   the CONNACK's transmission and precede it (§30.7). The station is
   now CONNECTED to the caller.

> **Why a station calling out is busy:** it is committed to its own
> call as a station in a session is committed to its peer. The reference
> once answered a third station's CONNECT while calling out, when
> listening, and its own call then took the session that came up for the
> answer it was waiting for: the host was told the station it called had
> answered while the station was connected to somebody else.

If transmitting the accepting CONNACK fails locally, the acceptance
is abandoned: the station remains unconnected and answers later
CONNECTs afresh.

Two degenerate CONNECTs that rule 5 would once have "accepted" into a session
that cannot work are refused instead. A CONNECT with no source callsign is
dropped silently, ahead of everything else in this section, the route rules
included: its CONNACK would be addressed to nobody and no conforming caller
accepts one (§30.3), and there is no station to refuse to. A CONNECT whose
Session field is 0 is refused with a CONNACK bearing `ReasonProtocolError` — a
zero identifier could never match a session frame (§30.3 accepts them only for
a live, non-zero identifier). No conforming v1 station emits either frame; an
independent implementation MUST reject both the same way (Appendix B, Q25).

The Session-0 refusal and the refusal of a CONNECT bearing a critical extension
this station does not implement (`ReasonUnsupportedCritical`, §10.10.2) come
after rule 4 and before rule 5, in that order. They are reached only by a call
the station would otherwise accept — including the call that wins a crossed
call, and a restarted peer's — so a station that is closing a session, busy or
not listening answers either CONNECT with `busy` or `not accepting` instead,
and a re-answer under rule 1 does not reach them.

A refusing CONNACK is an ordinary transmission (carrier sense
applies, §30.6); an accepting or re-answering CONNACK is an immediate
reply, which §30.6 lets skip carrier sense; the reference carrier-senses
it all the same — it has no separate path for replies.
Every refusal identifies the refusing station, as an acceptance
does (§30.7): the ID SHOULD share the CONNACK's transmission and precede
it, and goes the way the CONNACK goes, back along the caller's route,
so a relay that carries the one carries the other; it cites Session 0
(§30.4.2). A re-answer under rule 1 does not identify again; the
acceptance it repeats did.

A CONNECTED station that refuses a call still owes its peer the
identification of its interval, citing the session (§30.7): the one sent
with the refusal cites none and MUST NOT be counted as that one. The
reference leaves its interval where it was, so a refusal can be followed
by an identification sooner than the interval alone would bring one. The
same holds for the identification sent with a DISCACK re-answering a DISC
for the session just closed (§30.10.1), which cites 0 as well and can
reach a station that is already in its next session.

> **Why:** that identification is all an idle session's peer hears
> (§30.8). Were the refusal's to stand in for it, a station that called a
> connected one once an interval would keep it from ever sending the frame
> its peer is listening for, and the peer would drop a session with both
> stations in it.

> **Why a refusal identifies:** it is a transmission like any other, and
> for a station that is not listening, or is busy with someone else, it
> may be the only kind it makes. The reference once sent it alone, so
> such a station could make a run of transmissions none of which named
> it.

### 30.4.4 The restarted-peer rule

A CONNECT from the station a receiver believes it is currently
connected to, citing a **new** session identifier, is not a retry. It
means the peer restarted, or tore its side down without the teardown
ever reaching the air — which is exactly what happens when the peer's
own send failed because its carrier sense was jammed.

Or it means somebody else is using the peer's callsign, which is public.
The receiver MUST NOT release the session on that CONNECT alone. It asks
its peer first:

1. **The question.** The receiver transmits a CONNACK with reason
   `retry later` (0x07), citing the CONNECT's session identifier, addressed
   to the peer, along the session's own route and not the CONNECT's, at the
   calling rung. It MUST NOT cite the session, nor ask by any frame that
   does. It counts against the second airtime bound of §30.4.3, and it
   carries no identification: a CONNECTED station identifies on its interval. A
   receiver that cannot send the question stays silent, and MUST NOT take
   the silence that follows for an answer.
2. **The answer.** A CONNECTED station that receives a CONNACK with reason
   `retry later`, citing a non-zero identifier that is not its session's,
   MUST answer with a DISC citing that same identifier, reason `busy`,
   addressed to its own peer along its session's route, at the calling rung.
   Its session is untouched. It does not compare the question's source, which
   is the callsign the asker answers under and need not be the one it was
   called by. The answers are bounded like those of §30.4.3
   but MUST NOT share a bound with them (reference: 10 minutes keyed at once,
   filling at one second in ten **[guidance]**).
3. **What the receiver does with it.** The peer is there if, since the
   CONNECT, the receiver has been sent a DISC citing the identifier it asked
   about, or has heard any frame citing the session (§30.8). The session
   then stands, that CONNECT when repeated is refused `busy`, and a CONNECT
   citing yet another identifier is a new question. The DISC closes nothing
   and does not refresh the liveness clock, and its source is not compared.
4. **Silence.** If neither has come within the wait for one reply to one
   frame (§30.5.7; the acknowledgement timeout, times one plus the number of
   relays on the session's route), the next CONNECT from the peer's callsign, whatever identifier
   it cites, is the restarted peer's: the receiver MUST release the old
   session (locally, without transmitting a DISC) and process that CONNECT
   as a fresh call under rules 4–5 of §30.4.3 — including the listening
   check, so a station whose operator has since disabled listening refuses
   with `not accepting`. A CONNECT that comes sooner is passed over. The
   reference counts three quarters of the wait as enough, since the CONNECT
   takes the rest to arrive, and forgets an unanswered question after the
   length of a call **[guidance]**.

A CONNECT in the peer's callsign that would be refused if there were no
session, because its Session is 0 or it bears an unknown critical extension,
is refused `busy` and asks nothing. The callsigns are compared as everywhere
(§10.12), ignoring ASCII case.

**The calling side.** `retry later` citing its call is not a refusal
(§30.4.2). The caller starts its wait for the CONNACK again from it, once per
CONNECT, and then sends its next CONNECT as after silence; it does not step
its mode down for that attempt (§30.9), because the CONNECT was heard.

Releasing the old session ends everything that was outstanding in it. DATA
the receiver had sent in the old session and not yet seen acknowledged MUST
NOT be transmitted again, in the old session or in the new one (§30.5.7):
the new session numbers from 1, so a frame carried across arrives as that
session's own data. The same holds for any session that follows another,
also when the two have the same identifier: it is the caller's to choose, so
a station MUST NOT take an unchanged identifier to mean an unchanged
session. The reference ends the send those frames belonged to
with its data refused, as data handed over with no session is, and does not
close the new session for it. What the host hands over next is sent in the
session that exists by then: the reference's host interface is a stream of
octets with no mark of which session they were meant for (`docs/TNC.md`).

> **Why this rule is load-bearing:** without it the lockout is
> permanent. The receiver sits connected to a station that has gone,
> refusing the only frame that station can use to reach it, while the
> caller burns its retry budget on every attempt. Measured on the
> reference harness, this state did not heal on its own.
>
> **Why the peer is asked:** the reference released the session on the
> CONNECT alone, on the reasoning that anyone who can forge the callsign can
> forge a DISC. A DISC has to cite the session, and a callsign is public: a
> station that had never heard the session ended it with one frame. In the
> reference's tests three such calls left the station in a stranger's
> session, and now leave it where it was.
>
> **Why not simply poll the session:** a polled DATA frame is a question
> every receiver answers already. It carries the session identifier. A
> station that sent one CONNECT in the peer's name and listened would have
> been handed it, and with it could inject DATA or send the DISC that ends
> the session: the leak §30.4.2 closes for refusals. Question and answer here
> cite only what the caller chose.
>
> **What it costs the honest case:** one more round. In the link simulator at
> the reference's shipped defaults (anyradio, 500 ms TX delay, 4 s timeout) a
> station that dropped its side and called again was back in after 9.1 to
> 10.1 s, five runs, against 2.8 to 3.3 s before. It is the second CONNECT of
> six that is accepted.
>
> **What is left:** silence is read as absence, and there are ways to make
> a peer silent. A station that has never heard the session, only the two
> callsigns, can still end one that is **idle**, and is then connected under
> the peer's callsign:
>
> - It sends a CONNECT in the peer's name, keeps the channel occupied where
>   the peer is for the three seconds the answer has (three quarters of a 4 s
>   wait), so that the peer's carrier sense holds the answer back, and calls
>   again. Nothing has to be lost. On a path that loses frames, trying often
>   enough does the same. The answer, when it does come, cites what is now
>   the new session and closes it; the peer is left in the old one until its
>   own backstop or its next data.
> - It puts the question itself to the peer until the peer has no airtime
>   left to answer, and then calls twice. At the reference's figures and
>   0.84 s an answer that is some 700 forged questions, fewer where the
>   session has relays, which are charged for as well (180 with two, in the
>   reference's tests), and then one in every eight seconds to keep the store
>   empty.
>
> A frame citing the session, heard after the question, defeats both, so a
> session that carries traffic is not open to them. A longer wait or a second
> question would raise the price of the first and not close it, and the
> honest peer would pay it at every restart.
>
> Each question, forged or not, has the peer transmit a DISC addressed to the
> station it is connected to, by the session's route. So anybody can ask a
> station whom it is connected to; the session it cannot learn that way.
>
> And a forged answer keeps a peer out that really has restarted: a station
> that hears its call, or the question, sends a DISC citing it, and the call
> is refused `busy`, each call in turn, while the station called stays in the
> dead session until the backstop (§30.8) ends it. The answers do not put
> that off. A station that hears a call can refuse it in the called station's
> place without any of this (§30.4.2).
>
> A station that has heard the session needs none of it (§30.13).

### 30.4.5 Reason codes on CONNACK

Version 1 answering stations transmit exactly these reasons in
CONNACK:

| Reason               | Value | Meaning                                         |
|----------------------|-------|-------------------------------------------------|
| normal               | 0x00  | call accepted; session open                     |
| busy                 | 0x01  | in or closing a session, or making a call       |
| unsupported critical | 0x03  | the CONNECT bears a critical extension this station does not implement (§10.10.2) |
| not accepting        | 0x04  | listening disabled; try later or not at all     |
| retry later          | 0x07  | not a refusal: the station is in a session with this callsign and is asking whether its peer is still there (§30.4.4) |
| protocol error       | 0x08  | the CONNECT's route cannot be decoded, or its Session is 0 (§30.4.3) |

Where in the decision procedure each is chosen is §30.4.3's: normal at rules 1
and 5, busy at the teardown rule and rule 3, not accepting at rule 4, protocol
error for an undecodable route ahead of the numbered rules and for Session 0
after rule 4, and unsupported critical after that; retry later at rule 2.

The remaining reason codes defined by chapter 10 (§10.11)
(unsupported version, authentication codes, idle timeout)
are reserved for their stated purposes; a v1 caller MUST treat **any**
non-zero reason but `retry later` as a final refusal, including codes it does
not recognise.

---

## 30.5 Data transfer: windowed selective repeat

Host data moves in DATA frames using selective repeat within a
sender-chosen window. Up to a window of frames go out in one
transmission, the last of them asking for a reply, and the far end
answers once — a cumulative acknowledgement when the group arrived
intact, a selective reject naming exactly the holes when it did not.

> **Why not stop-and-wait:** on a half-duplex radio the turnaround
> costs more than the frame, and paying two turnarounds per frame is
> most of the airtime. Why not go-back-N: on a link that loses a third
> of its bursts, resending everything after a hole is most of the
> remaining airtime.

### 30.5.1 Sequence numbers

Each DATA frame carries a 16-bit sequence number. The first DATA
frame of a session, in each direction independently, is sequence
number **1**; 0 is the implicit "nothing yet" value both sides start
from. Numbers increment by one per frame and wrap through 0 after
65535 (0 is an ordinary sequence number after the first wrap).

All ordering comparisons MUST be made in the wraparound half-space:
sequence `a` is at-or-before `b` iff `(int16)(b - a) >= 0` in
two's-complement arithmetic. A sender MUST keep the span of
unacknowledged sequence numbers far below 32768 so the comparison
cannot invert; any practical window satisfies this by orders of
magnitude.

The comparison is right only for two numbers less than 32768 apart, and
nothing in the numbers shows when they are not. A window bounds the frames
outstanding, not what else a station compares, so two cases need a rule of
their own:

- **A number kept for later.** A station MUST NOT compare a stored
  sequence number with the current ones after they may have moved 32768 or
  more since it was stored. The contiguous delivery point and the highest
  number transmitted move with the session and stay in range; a remembered
  Ack does not (§30.5.4).
- **Frames numbered and not yet sent.** Host data is numbered before it is
  transmitted (§30.5.2), and one submission can be longer than half the
  number space. An acknowledgement MUST NOT be compared with the numbers of
  frames that have not been transmitted: it compares as at or after frames
  more than 32768 above it, which would then be reported delivered without
  having been sent. In a long submission an Ack of the first group is that
  far from the last frames. In a short one an old Ack is: §30.5.4 accepts
  one up to 32767 behind the highest number transmitted, and frames waiting
  their turn are above that number. The reference compares an Ack only with
  frames at or below the highest number transmitted. For that number to be
  in range of every frame of a submission, it sends one in parts of at most
  16384 frames, each confirmed in full before the next begins.

> **Why the second case matters in a short submission:** the reference used
> to compare an Ack with every frame of the part in hand. With frames 40001
> to 40012 to send, an old acknowledgement of frame 7237 played back during
> the first group confirmed 40006 to 40012, and the host was told they were
> delivered when they had not been sent. No path is known by which a
> conforming station's own frame arrives that late; a recording of one does.

### 30.5.2 Chunking and payload limits

The sender splits host data into chunks of at most its payload limit
and assigns each chunk a sequence number **before the first
transmission of any of them**. Multiple submissions of host data
continue the same numbering within the session.

The payload limit has two parts:

- a **maximum** fixed for the life of the session (the modem's
  capacity at the session's construction less the DATA frame's own
  13 octets — 435 octets at the reference command's defaults, the
  `anyradio` profile at QAM16-3/4 — or 128 octets in the reference
  library's default configuration **[guidance]**), which every
  already-numbered chunk remains legal against; and
- a **preference** that MAY move downward as the modem walks its mode
  ladder; new chunks are cut against the preference.

On a routed session (§30.5.9) every DATA frame also carries an extension
block, which a direct DATA frame does not have at all, so both parts of the
sender's limit are lower there by the encoded length of that block: the
block's own 2-octet size field as well as the ExtPath extension's type,
length and value (§10.10.4). The reference measures it from its encoder, as
the difference in length between an empty DATA frame with the path and one
without, instead of summing the parts; a sum that leaves out the size field
puts a full chunk 2 octets over the modem's capacity.

A receiver MUST accept any DATA payload up to the frame service's
limit; it MUST NOT assume the sender's chunk size. Zero-length DATA
frames are tolerated on receive (they advance the sequence space and
deliver nothing) but are not generated.

### 30.5.3 Groups, FlagPoll and FlagHasData

The sender transmits the oldest unconfirmed chunks, up to its window
(default 4 **[guidance]**), as one group — one transmission when the
radio can batch frames, several back-to-back otherwise. Chunks
already confirmed out of order MUST NOT be retransmitted; that is
what makes this selective repeat.

Within a group:

- every frame except the last carries **FlagHasData** (more follows,
  the sender wants the channel);
- the **last frame actually transmitted** carries **FlagPoll** and
  not FlagHasData.

The poll rides the last frame *transmitted*, not the last frame
planned: a sender that trims a group to fit a transmit-time budget
MUST move the poll to the new last frame.

The receiver MUST answer each DATA frame carrying FlagPoll with
exactly one ACK or SREJ (§30.5.4–30.5.5), and MUST NOT answer DATA
frames that do not carry it. This holds even when the polled frame is
a duplicate of something already delivered — the sender needs the
acknowledgement precisely because the previous one was lost.

A sender MAY set FlagPoll on every frame; that is stop-and-wait, it
draws an acknowledgement per frame, and it interoperates.

Every frame of a group, like every session frame, also carries its
sender's mark in FlagAnswerer (§30.3).

FlagPoll is acted on only when it rides a DATA frame. On every other
type FlagPoll and FlagHasData are information, not obligation: the vector ACK
of §40.1.4 carries POLL and HAS-DATA, and it draws no reply — a
receiver MUST NOT answer a poll on a non-DATA frame (the reference
reads FlagPoll only in its DATA handler).

If the polled frame itself is lost, no reply comes; the sender's
timeout and retransmission (§30.5.7) recover the group. That silence costs
the whole group's timeout where a lost unpolled frame costs one SREJ entry,
so an adapting sender has reason to send the poll more robustly than the
rest of the group; the reference does (§30.9.3).

### 30.5.4 ACK — cumulative acknowledgement

An ACK frame cites the session, and its Ack field names the highest
sequence number received **in order** — the receiver's contiguous
delivery point. Its meaning is cumulative: everything at or before
Ack, in wraparound order, has been received. The Seq field of an ACK
(and of a SREJ, §30.5.5) is unused and sent as 0; a receiver MUST
ignore it whatever its value — the reference never examines it.

Every DATA frame also carries the sender's own current contiguous
receive point in its Ack field (the piggyback slot the frame format
provides). Current means at the time of each transmission: a retransmitted
frame states what its sender has received by then, not what it had received
when the frame was first sent (§30.5.7).

The reference now consumes the piggybacked Ack: it records the highest peer
Ack seen on a DATA frame since the group in hand began and, when a group's
own ACK is lost, confirms the group from it rather than retransmitting
blind. Senders MUST populate it; receivers MAY use it. On a link whose
acknowledgements arrive it is an optimisation; after two stations have sent
data over each other it is what ends the exchange (§30.5.7). A receiver that
does use it is bound by the rule below, as it is for ACK and SREJ.

**A remembered Ack MUST NOT outlive its use.** A station that remembers the
piggybacked Ack MUST forget it before its own sequence numbers have moved
32768 past it. The reference forgets it whenever it begins a new group (not
at a retransmission of the same one), and at every session boundary. That
gives nothing up: an Ack heard earlier is no higher than the reply that ended
the group before, since a receiver's delivery point only moves forward, and
what that reply confirmed is not in the new group.

> **Why:** a station that sent data early in a session and has only received
> since has not renewed its Ack, and the other station's numbers go on. More
> than 32768 frames later the comparison of §30.5.1 reads the old Ack as
> *ahead*. The reference kept it for the session. A group lost whole, with no
> reply, was then confirmed by an Ack that predated it and reported to the
> host as delivered. At exactly 32768 the fault was the reverse: the genuine
> Ack of the new frame was taken for the older of the two and dropped, and
> the session was lost with the frame delivered.

**An acknowledgement of a frame that was never transmitted is a protocol
violation, and the frame carrying it MUST be ignored.** A station MUST keep
the highest DATA sequence number it has transmitted in the session (0 before
its first DATA frame; numbers reserved for data not yet on the air do not
count), and MUST compare the Ack of every ACK and SREJ it receives against
it, in the half-space arithmetic of §30.5.1. A station that uses the Ack of
DATA frames MUST compare that one likewise; one that does not SHOULD, and
the reference does. A frame whose Ack is above that number:

- MUST NOT confirm any frame, neither the ones that were sent nor the ones
  that were not. It is not to be read as an acknowledgement "up to the
  highest frame sent".
- MUST NOT be taken as the reply to a poll. The wait it arrived in continues
  to its deadline, and a conforming reply that follows it is acted on as if
  the violating frame had not been heard.
- MUST NOT be remembered as a piggybacked acknowledgement. A station that
  keeps the highest Ack it has heard would otherwise hold the value until its
  own transmissions caught up with it, and confirm those frames then.
- if it is a DATA frame, is ignored whole: its payload is not delivered or
  held, and its poll is not answered. The obligation to answer every polled
  DATA frame (§30.2) is to frames that are acted on; this one is dropped
  before that, as a frame bearing an unknown critical extension is
  (§10.10.2).
- draws no transmission, and MUST NOT by itself end the session, however many
  arrive.

An Ack at or below the number is conforming whatever its age: compared only
with frames that have been transmitted (§30.5.1), a stale acknowledgement
confirms nothing new, and it is otherwise acted on as before. One that is
32768 to 65535 frames behind compares as above the number and is ignored
with those that are. From 65536 on the numbers have wrapped, and an old Ack
can name a frame now outstanding; nothing in this version tells it from a
new one.
The rule covers the frames whose Ack is read. NAK and MODE carry the field
too (§10.8.2) and are ignored without effect whatever it says (§30.13); the
frames of a teardown are addressed frames and carry no Ack (§10.8.1), so
nothing here stands in the way of a DISC.

> **Why ignore, and not acknowledge up to what was sent:** no conforming
> receiver can produce such a frame, so it comes from a faulty
> implementation or from a third party that knows the session identifier,
> and either way it has shown that what it says about the sender's frames is
> not knowledge of them. Counting it as an acknowledgement of everything
> sent gives the one frame known to be wrong the most credit a frame can
> have, and the host is told data arrived that nobody has said arrived.
> Before this rule the reference went further and confirmed the frames not
> yet sent: a far end that answered the first poll of a six-frame message
> with an Ack four above it ended the transfer as delivered with two frames
> on the air.
>
> **Why no count of violations ends the session:** a far end that sends
> nothing else is, to the sender, a far end that never answers, and the
> retry budget already ends that session with an error (§30.5.8). A count
> would end it sooner on frames a third party can send, where today that
> party has to send a DISC citing the session (§30.10.1), which is no
> harder. The rule is meant to give it nothing it did not have.

### 30.5.5 SREJ — selective reject

When the receiver has frames above a hole, it answers a poll with
SREJ instead of ACK. A SREJ is an ACK **plus** a bitmap of what is
missing above it:

- The Ack field is the contiguous delivery point, exactly as in ACK,
  with the same cumulative meaning.
- The payload is a bitmap covering sequence numbers `Ack+1` upward.
  Bit *k* (counting from 0) refers to sequence number `Ack + 1 + k`.
  Bit *k* lives in payload octet `k / 8`, at bit position `k mod 8`,
  **least-significant bit first**. A set bit means *missing*; a clear
  bit means *received*.
- The bitmap extends to the highest sequence number the receiver is
  holding out of order; it is a whole number of octets, and the final
  octet's unused high bits are padding. **The receiver MUST send the
  padding as ones.** No bit of a SREJ is clear unless the receiver holds
  the frame it stands for.

Example: contiguous point 5; frames 7 and 8 held; 6 missing. SREJ
carries Ack = 5 and a one-octet bitmap 0xF9: bit 0 set, for sequence
6; bits 1 and 2 clear, for 7 and 8; bits 3 to 7 set, as padding
(§40.1.7). A frame held directly above the contiguous point would
already have advanced it, so the first bit of every SREJ is set.

> **Why ones:** a reply is not always the answer to the group just sent.
> It can be held up on the way, and a poll sent twice draws two. What an
> ACK says stays true however late it is read, because the delivery point
> only moves forward. A SREJ's bits have to be the same: a clear bit says
> "received", which stays true of a frame the receiver holds; a set bit
> says "missing", and read late that costs at most one retransmission of a
> frame since received, for each such reply that also confirms something new
> (one that does not is no answer, §30.5.7). Padding as zeros broke this. Window 4: frames 1–4 are
> sent and 1 is lost, and the answer is SREJ Ack = 0 with the bitmap
> 0x01, as it was then. The next group is 1, 5, 6, 7 and 6 is lost. A
> second copy of that SREJ arrives as the reply. Its bits for 5, 6 and 7
> are padding, zeros, inside the poll: frame 6 is marked received and
> never sent again, the sender reports the whole message delivered, and
> the receiver's host has it as far as frame 5 and no further. The
> reference did this between two of its own stations, with
> no transmit-time limit and nobody forging anything; with the padding as
> ones (0xF1) the copy confirms 2, 3 and 4, which is true.
>
> **Why not name the poll being answered in the reply's Seq field
> instead,** which is unused (§30.5.4): the sender could then discard a
> reply to an earlier poll. But a late reply's clear bits and its Ack are
> true and worth having, a poll retransmitted has the same sequence number
> as the first copy, so its two replies cannot be told apart that way, and
> the rule would make the sender's correctness depend on a second field
> where one rule about the bitmap is enough. Seq stays unused.

On receiving a SREJ the sender MUST mark received: everything at or
before Ack, and everything covered by a **clear** bit that it reads.
Of the frames whose bits it reads, it MUST retransmit only what a set
bit names. The sender MUST also bound its reading of the bitmap by the
poll the SREJ answers, the sequence number of the last frame of the
group it has just transmitted. The bound was the rule before padding was
ones, when a pad bit inside it was read as "received"; it is kept because
it does not depend on the receiver conforming, which no field of the
frame shows. A receiver that pads with zeros is not conforming, and
against one the bound helps only where the padding lies above the poll.

The Ack can be above that poll, whenever a group ends below a frame
sent before it — a group cut short by the transmit-time limit
(§30.5.3), most simply. Frames 1–7 sent, 1 and 6 outstanding, and
frame 1 retransmitted alone: the conforming answer is SREJ Ack = 5
with the one octet 0xFD, naming 6. "poll − Ack" taken as the bitmap's
length is then 1 − 5 in 16 bits, 65532, which bounds nothing: with
padding as zeros, as it then was, the octet's six pad bits confirmed
frames 8–13. The reference did exactly that. When Ack is above the poll the sender MUST read no bit at all:
here it marks 1–5 received from the Ack and leaves 6 and 7 as they
were. Frame 7, which the receiver holds, is transmitted once more
unless an earlier reply confirmed it. That is the price: one frame the
receiver already has, which it delivers once all the same (§30.5.6).

The bound is not the highest sequence number transmitted in the
session, although that also keeps the subtraction from wrapping, and
with padding as ones would read nothing false. Read as far as the poll,
a late or repeated SREJ confirms nothing above the frames the sender
has just asked about, whatever its padding. The Ack itself is checked
against the highest sequence number transmitted in the session, and a
SREJ whose Ack is above it is ignored whole (§30.5.4).

A receiver with no held out-of-order frames MUST answer with ACK, not
a SREJ with an empty bitmap.

### 30.5.6 Receiver obligations

- Frames at or before the contiguous point (in half-space order) are
  duplicates: acknowledge when polled, deliver nothing. Consecutive
  duplicates are also the answering station's rate-control signal
  (§30.9.4).
- Frames above the contiguous point are held until the gap before
  them fills; data MUST reach the host in sequence order, exactly
  once.
- Held frames make one hole cost one retransmission instead of
  everything after it; a receiver MUST hold out-of-order frames at
  least a sender's window deep. The reference bounds its reassembly
  buffer at eight windows (32 frames at the default window) and silently
  drops a frame beyond that — it will be retransmitted — so a hostile or
  broken peer cannot make it grow without limit; the buffer is also
  cleared at every session boundary. An independent implementation SHOULD
  bound it likewise.
- Received-and-acknowledged payload MUST NOT be discarded afterwards
  by the link layer: the sender believes it was delivered.

### 30.5.7 Retransmission, timeout and backoff

Sequence numbers are assigned exactly once. **A retransmission is
never renumbered** — the far end may already hold the original. Its Seq,
flags and payload are the original's; its Ack field is filled in again at
each attempt with the sender's receive point as it then stands (§30.5.4).
Nothing else is: a frame MUST NOT be retransmitted under any Session but the
one it was first sent in. A station whose session ended or was replaced
while a group waited to be retransmitted (a DISC from the peer, or the
restarted-peer rule of §30.4.4, either of which can be followed at once by a
new session) stops retransmitting it.

> **Why the Ack field is not repeated with the rest:** when both ends of a
> session send at once, each needs the other's acknowledgement and the two
> acknowledgements are transmitted together. One is lost under the other
> station's carrier. The one that arrives is, octet for octet, the
> acknowledgement its receiver has just transmitted (same Session, same Ack,
> Seq unused), and a station that discards its own transmission heard back
> through its own receiver, as the reference must on interfaces that leak
> transmit audio into receive, discards it with it. The data frames are
> then the only way either end can say what it holds. The reference used to
> encode a group once and repeat those octets, so each end went on saying
> "nothing received" from before the collision until its retry budget ran
> out, in most runs with both payloads delivered: measured in the link
> simulator at the reference defaults on 2026-12-27, the session was lost in
> 17 of 19 simultaneous sends, and in 10 of 20 with this change and no other
> (`docs/RELEASE-NOTES.md`).

After transmitting a group, the sender waits for one ACK or SREJ that
confirms at least one frame of the group not confirmed before. **A reply
that confirms none is not the group's answer:** the wait runs on to its
deadline, as if the reply had not come, and if nothing better arrives the
attempt counts as unanswered. The
reference waits the acknowledgement timeout multiplied by the number of frames
in the group — and for a routed session multiplied again by one plus the
number of relays a reply must cross **[guidance]** — because the far end
cannot answer a group until it has demodulated all of it, and a routed reply
crosses each relay twice. On timeout the sender retransmits the
still-unconfirmed frames of the window, oldest first, poll on the last. The
data path bounds its retries by a time budget rather than a fixed count (the
retry count (5 at the default) times the first attempt's measured
duration — its transmission and its wait for a reply together — which
holds about five attempts on a link that is not descending
**[guidance]**), and then makes
exactly one final attempt, at the calling rung when rate control has a rung
above it to drop from and otherwise at the rung already held, about six in
all — so a group gets one guaranteed try before the link is declared lost.
The call path, by contrast, is a fixed
count of Retries + 1 attempts, 6 at the default (§30.4.2).
Acknowledgement timeout default 4 s **[guidance]**.

> **Why a reply must confirm something:** a receiver replies to a poll it
> has taken in, so its reply confirms the polled frame at least. One that
> confirms nothing of the group is a copy of an earlier reply, or comes from
> a station that does not conform or is not the peer. (A conforming receiver
> leaves the polled frame out in one case, when it lies beyond what it holds
> above a hole, §30.5.6; the hole is then the first frame of every attempt,
> inside the same budget.) The reference took any reply for the answer and sent the
> group again at once, with a fresh retry budget and no backoff, so a far
> end that answered every poll with "nothing received" kept the sender
> transmitting without end. In a test on a channel without airtime one frame
> went out thirteen million times in 20 s, and now goes out six at most.

Before each retransmission the sender MUST delay a random interval, drawn
from a cryptographically seeded source **[the randomness itself is
REQUIRED]**. The reference takes a span of half the acknowledgement timeout
and draws uniformly from its first quarter or from its last, and the two ends
of a session take opposite quarters **[guidance]**: let *n* be the number of
times the station has transmitted DATA (a group counting once) since it last
received a session frame citing the session (DATA, ACK or SREJ; an
identification does not count, although a connected station's cites the
session), and take bit *n* mod 32 of the Session
identifier, bit 0 being the least significant. The station that sent the
session's CONNECT draws from the last quarter when the bit is 1 and from the
first when it is 0; the station that answered it does the reverse. Two ends
that go on transmitting over each other count alike, whatever each was
sending when it began, and therefore never draw from the same quarter: when
their timeouts run out together, at the reference timeout their delays are
at least 1 s apart. That is the delays and not the transmissions: what a
station's carrier sense adds before it keys (§30.6) comes after the delay,
and in one of thirty exchanges measured on the final code the station with
the short delay was held 0.7 s longer by it and the two collided again
(`docs/RELEASE-NOTES.md`). The reference starts its last
quarter later than that when its own TX delay (§30.12) is longer than the
500 ms default: no sooner than a quarter of the acknowledgement timeout plus
that delay. A station whose peer draws some other way is no worse off than
two stations drawing alike.

The sender SHOULD spend that delay listening, and SHOULD NOT retransmit while
it can hear a transmission arriving **[guidance]**. What it receives in that
time it acts on as at any other time: a polled DATA frame is answered, and an
ACK or SREJ for the group ends the wait as it would have a moment earlier. A
retransmission that still goes out states in its Ack field what was received
in the meantime (§30.5.4).

A station that has transmitted a SREJ, and has received no frame citing the
session since,
SHOULD NOT begin a retransmission of its own data until a quarter of the
acknowledgement timeout plus its own TX delay has passed since the SREJ
ended (1.5 s at the reference defaults) **[guidance]**. Such a frame
received in that time ends the wait.

> **Why:** two stations that transmit at the same instant collide,
> both time out, and both retransmit a few tens of milliseconds apart,
> every attempt, until both sessions die having delivered nothing.
> Carrier sense cannot separate them — neither is transmitting when the
> other checks. Not clock-seeded: two stations started together
> would seed alike and draw alike, which is lockstep with extra steps.
>
> **Why opposite quarters and not one uniform draw:** the reference drew
> uniformly over the whole span at both ends, on the argument that a
> collision here is two stations and the second attempt should already
> succeed. That needs a station to hear the other key up almost at once, and
> it cannot: the carrier a station holds before modulating (500 ms at the
> reference default) reads as FM quieting to a receiver, which carrier sense
> does not see, and the receiver's own capture latency follows it, about
> 0.7 s in all. Two uniform draws over 2 s fall within 0.7 s of each other
> more often than not, so the retransmissions collided again and again
> (measured in the link simulator on 2026-12-27; the figures are in
> `docs/RELEASE-NOTES.md`). The two ends of a session can do better than
> chance because they are certain to differ in one thing, which of them
> answered the call. The Session bit is there so that neither role is the one
> that always retransmits late, and it is a different bit at each attempt for
> the sake of the stations this rule cannot tell apart: two of *different*
> sessions, which share no identifier. With one bit for a whole session such
> a pair would draw from the same quarter, never more than a quarter of the
> span apart and so inside each other's deaf time, for as long as both
> sessions lasted; with the bit changing they do so, or not, by chance at
> each attempt (measured by proxy, same source).
>
> **Why *n* counts from the last frame received and not the attempts of a
> group:** the reference first took the attempt number of the group being
> retransmitted, and the two ends agree on that only when each collided with
> its first attempt of a group and has had no reply since. A reply to one end
> alone puts them apart. A station whose group of three frames collided with
> the other's single frame is answered with a SREJ for what was lost and
> starts over at a first attempt with it; the other station, unanswered, is
> at its second. When those two transmissions collide as well, the two ends
> are one attempt apart from then on and take adjacent bits of the
> identifier, opposite quarters or the same as the identifier has it.
> Measured in the link simulator at the reference defaults on 2026-12-28,
> twenty such exchanges a kind: with the attempt number, in the rounds where
> both timeouts ran out together the two ends drew from the same quarter 12
> times and from opposite ones 9, and 2 sessions were lost; counting from
> the last frame received, 0 times and 8, and none was lost
> (`docs/RELEASE-NOTES.md`). With one frame each way the two counts are the
> same number. On a link that carries data one way *n* is 1 before every
> first retransmission, so the sender draws from the same quarter each time
> for the life of the session, the first in one session and the last in
> another; over sessions the mean delay is that of one uniform draw.
>
> **Why the TX delay is in it:** the second between the quarters exists to
> exceed the time a station cannot hear the other's key-up, and most of that
> time is the other station's TX delay, which the reference lengthens by
> itself, to as much as 2 s, for a peer that misses replies. A station cannot
> know its peer's delay and uses its own. With the quarters left where the
> default delay puts them and the delay at 1500 ms, the first retransmissions
> collided again in 10 of 12 runs and one session was lost; following the
> delay, in none of 12 (same source). That is with both stations at one
> delay. Where they differ the guarantee above does not hold: the station
> with the longer delay has its timeout run out later by the difference and
> cannot be heard for longer by the difference again. With one station at
> 900 ms and the other at 500 ms the first retransmissions collided again in
> 6 of 19 exchanges, each time with the shorter-delay station drawing from
> the last quarter, and no session was lost (measured 2026-12-28, same
> source).
>
> **Why listen through the delay:** the station that draws late is, by
> construction, waiting while the other's retransmission arrives. Asleep, it
> then transmitted a frame built before that arrival, acknowledging nothing
> of it; both ends next acknowledged each other at the same moment, one
> acknowledgement was lost under the other's carrier, and the exchange took
> a further round to finish. Listening, it answers the frame it has just
> received and its own retransmission carries the acknowledgement as well.
>
> **Why wait after a SREJ:** a SREJ is answered at once, with no backoff,
> because its receiver has been told what to send. The station that sent it
> cannot hear the answer coming until the answering station's carrier sense
> has found the channel clear and its TX delay has passed, and if its own
> acknowledgement timeout runs out in that time and it draws from the first
> quarter, it keys onto the frames it has just asked for. That is how two
> stations that sent over each other with groups of different lengths
> collide a second time. Measured in the link simulator at the reference
> defaults on 2026-12-28, three frames against one, twenty exchanges a
> kind: without the wait the answer was transmitted over in 7 and both
> transfers were done in 13.9 s (median, 29.2 s at worst); with it in none,
> in 12.6 s (15.1 s at worst) (`docs/RELEASE-NOTES.md`). The wait is the
> clearance the last quarter keeps, for the same reason.

### 30.5.8 Link failure

Two failures end a session without an on-air teardown. Both surface
locally with reason `protocol error` and send no teardown frame — the
far end discovers the loss through its own retries or the liveness
backstop (§30.8) — and the one transmission either makes is the
identification §30.7 owes the end of every session: once, best effort,
and only if the station has transmitted anything since it last
identified. The two are:

1. **Retry budget exhausted:** no acknowledgement after every
   attempt, or none that confirmed anything of the group (§30.5.7).
2. **A transmit failure after sequence numbers were assigned** (the
   radio refused the transmission — carrier sense gave up, transmit
   budget exceeded, hardware fault). The numbers are burned: some may
   already be on the air, and a session that carries on will send
   later data under fresh numbers the far end will hold forever while
   it waits for a gap nobody will ever fill. The only honest state
   after a failed send is down. A station in this situation MUST tear
   the session down. A transfer cut short because the station is
   shutting down is not this failure: the session ends with the
   shutdown's best-effort DISC and its identification (§30.10.1), which
   tells the far end, where this rule would end it with the
   identification alone.

> **Why the second rule is written in blood:** without it, one
> 30-second carrier-sense give-up left a session "connected" while the
> peer buffered sixteen undeliverable frames, and both stations
> beaconed identification into a dead link for two hours.

### 30.5.9 Routed sessions

A session established through a digipeater path (§30.4, §10.10.4) carries that
path on **every** frame it exchanges, not only on the CONNECT: each DATA, ACK
and SREJ carries the ExtPath extension, stamped with the same Origin — the
callsign of the station that first sent the frame — that the CONNECT carried. A
relay repeats these frames by the same rule it repeats any other (§10.10.4);
without the path on them the data half of the session would be invisible to the
relay and nothing would move.

Two acceptance rules follow, and both are REQUIRED:

- A station MUST NOT act on a session frame whose ExtPath Origin is one of its
  own callsigns. Such a frame is its own transmission returned by the relay;
  acting on it would file the station's own payload into its own receive stream
  and mis-advance its window. Session frames carry no Src, so the Origin in the
  path is the only thing that identifies the sender — which is why the path
  carries one.
- A station MUST NOT act on a routed session frame whose path is not yet
  complete (`Next` < `HopCount`): the frame is still in transit and it is not
  this station's turn, exactly as a CONNECT still in transit is ignored
  (§30.4.3). Only the station named at `Next` acts on it, by relaying.

The acknowledgement timeout is scaled for the longer round trip a routed reply
makes (§30.5.7), and the sender's payload limit is lower by the length of the
extension block that carries the path (§30.5.2).

---

## 30.6 Replies, carrier sense and channel behaviour

Every transmission a station originates — calls, data groups, ID,
CQ, a datagram (§30.15), DISC — MUST wait for a clear channel first (carrier sense, with
p-persistent backoff on a busy channel; the mechanism and its
parameters are currently specified only by the reference
implementation — Appendix B, Q21).

**Immediate answers are the exception.** A frame that answers one
just decoded — the CONNACK accepting or re-answering a CONNECT, and
the ACK or SREJ answering a poll — MAY be transmitted without carrier
sense. The far station's transmission ending is what created the
frame being answered: the channel has demonstrably this moment gone
quiet, no third station's carrier sense would admit it into that gap
either, and the answering station's own carrier sense is at its least
trustworthy right then (its receiver is still recovering from the
peer's carrier). This is the reply-slot rule half-duplex protocols
have always had.

The exemption is narrow: it applies only to a frame that is genuinely
an immediate answer, and to nothing else — never to data, calls,
identification, CQ or a datagram. An identification that shares an immediate
answer's transmission and precedes it (§30.7) is part of that answer and
takes its exemption: it adds airtime to a transmission the channel has
already cleared, not a new channel access. Sent as a transmission of its
own, an identification waits for a clear channel like any other. Every other transmit interlock (monitor mode,
transmit-time limits, PTT guards) still applies to replies. A station
that carrier-senses its replies anyway interoperates; it merely risks
yielding to phantoms. The reference carrier-senses ALL of its replies — CONNACK, ACK, SREJ and
DISCACK alike; the immediate-answer exemption is a permitted MAY it does not
currently exercise.

A station SHOULD treat evidence of occupancy — an undecodable burst,
or a decoded frame addressed to another station — as "channel busy"
for its carrier-sense and host-notification purposes, and MUST NOT
answer or act on frames not addressed to it (§30.3).

**A channel that has not been measured is busy.** Carrier sense is a
measurement, and for every transmission that has to wait for a clear
channel a station MUST treat the channel as busy whenever it holds no
current one: before it has heard enough of the channel to
know what its quiet sounds like; after a transmission of its own, until
it has measured audio its receiver took in after that transmission ended
and once it could hear again, which a radio cannot do at once; and whenever its receiver has stopped producing measurements, because
its audio input has stalled or its decoder has fallen behind the audio.
A transmission held for that reason is given up as any other held
transmission is. How old a measurement may be is the implementation's
to set from its own audio period.

> The reference judges the channel once per 100 ms chunk of captured
> audio, after its receiver has processed the chunk, and believes a
> reading for that chunk's length and 200 ms more (300 ms). A chunk judged
> with a later one already waiting gives no current reading, so a receiver
> slower than its audio reads busy until it has caught up. It used to
> read its last reading however old it was, and keyed on a channel it
> had stopped listening to (found by review, 2026-12-28). After its own
> transmission it takes no reading as current until a second has passed
> and a second of audio has been judged, or until it has decoded another
> station's frame, which shows that its receiver is hearing: one measured
> radio could not hear for 0.60–0.70 s after its own audio ended, and what
> is captured meanwhile sounds quiet whoever is on the air. Three limits
> remain. A radio deaf for longer than that second, or a capture path that
> holds back more, is not covered. The reading's age is the time since the
> audio was judged, not since it was in the air. And a replayed recording
> has no clock, so a station run from a file reads the last thing the file
> held.

A monitor-only station MUST refuse every transmission at the transmit
choke point, including identification, CQ and a datagram; the refusal
aborts the operation that needed it.

---

## 30.7 Identification

Stations MUST identify in cleartext: an ID frame whose payload is the
station's own callsign, addressed to nobody (empty destination).

The Session field of an ID is whatever identifier the station holds when
it sends it: the session's while it is CONNECTED or closing that session,
the identifier of its own call while it is calling, and 0 otherwise (the
reference clears the field when a session or a call ends, so the
identification that closes a failed call cites 0). A CONNECTED station's
identification MUST cite the session — the one it sends on its interval,
with a data group or an acknowledgement, or with a CQ (§30.11) — because
that frame is what tells its peer it is still there (§30.8). Three
identifications are the exception, because a station that has not heard
the session can draw them: the one sent with a refusal (§30.4.3), the
one sent with a re-answered DISCACK (§30.10.1) and the one a relay sends
with what it repeats for others (§10.10.4) cite 0, whatever the
station holds, and do not count as the interval's. A receiver MUST NOT require any particular value there in
order to take an ID as an identification; only §30.8 reads the field.

Identification MUST be transmitted:

- ahead of the first CONNECT of a call attempt (§30.4.1) — when
  adapting, at the calling rung, because identification sent in a mode
  the far end cannot demodulate identifies nobody;
- at the end of a call attempt that opened no session, when a CONNECT
  of it has gone out since the station last identified — when adapting,
  at the calling rung, or at the station's own where the call's
  unanswered CONNECTs have taken that below it (§30.4.1). The last CONNECT of a call's retry budget
  (§30.4.2) shares its transmission with an identification as the first
  does, where the two fit one (below), so a call nobody answers ends on
  an identified transmission and none is added for it. A call that ends
  any other way after a CONNECT sent in a transmission without an
  identification — refused (§30.4.3), withdrawn by its host, cut short
  because the station is stopping or could not make a transmission, or
  unanswered where the last CONNECT could not share its transmission —
  identifies once, alone and unrouted, attempted and not waited on as
  for a dropped session below. The first CONNECT is no exception: where
  it could not share a transmission it went alone, after its
  identification, and a call that ends after it identifies again — a
  call refused or withdrawn then, and a call whose retry budget is that
  one attempt. Without this the call's last
  transmission is a CONNECT, which names its sender in a header and
  identifies nobody, for up to an interval (below);
- when answering a call, whether accepting it (§30.4.3, rule 5) or
  refusing it (§30.4.3) — when adapting, at the calling rung, for the
  same reason. A re-answer to a repeated call (§30.4.3, rule 1) need
  not identify again;
- before every CQ (§30.11) — typically the first transmission of an
  otherwise silent station, so nothing else will carry the callsign;
- before every datagram (§30.15.2), for the same reason and one more: a
  datagram is complete in itself, and the last of a run would otherwise
  be identified only when the interval next ran out (below);
- during a session, at least every identification interval — when
  adapting, at the calling rung, for the same reason: a station that has
  only received may still be at its configured ceiling (§30.10.1). A
  station sending a data group or an acknowledgement once the interval
  has lapsed identifies with it — in the same transmission, or alone just
  ahead of it where the two cannot share (below) — never after it: one
  host write can keep a sender transmitting for minutes, every
  retransmission of a group included, and an identification that waits
  for the write to end can overrun the interval;
- at the end of every session, by both stations — when adapting, at
  the calling rung, for the same reason. In an orderly teardown
  (§30.10.1) the disconnecting station identifies after its wait for the
  DISCACK, or with the DISCACK it sends a crossing DISC, and the
  answering station identifies with its DISCACK, and again with a
  DISCACK it re-sends for that session once closed (§30.10.1): the
  repeat is a transmission after the identification that ended the
  communication, from a station that may be idle by then; a station
  shutting down identifies with its best-effort DISC. A station that
  drops a session with no teardown — a link failure (§30.5.8), a
  transmission it could not make, a peer it has stopped hearing
  (§30.8), an abort (§30.10.2) — identifies once if it has transmitted
  anything since it last identified; like the shutdown DISC this is
  attempted, not waited on, since nothing will answer it (the reference
  allows it 5 s **[guidance]**). Attempted means behind carrier sense: a
  station that can no longer hear the channel reads it as busy (§30.6) and
  does not send it.

An identification owed with a frame — the first CONNECT of a call
attempt and the last of its retry budget, the accepting or refusing
CONNACK, a CQ, a datagram, a relay's repeats (§10.10.4), the data group or
acknowledgement a connected station sends once the interval has lapsed,
the DISCACK answering a DISC that cites the session or the session
just closed, and the shutdown DISC — SHOULD share that frame's
transmission and precede it, so the transmission ends on the frame the
far station is waiting for.

Where the two cannot share a transmission — a station that cannot batch,
or a transmit-time limit with no room for both — the requirement is
still the identification, not its placement, and the order SHOULD keep
a carrier drop away from the awaited frame: a call, a CQ and a datagram
identify first; an answer sends the CONNACK first and identifies after it. The
last CONNECT of a retry budget goes alone, and the identification
follows the wait for its answer: sent first it would leave the call
ending on a bare CONNECT, behind a carrier drop. A call of one attempt
identifies first, as every call does, and again after the wait. A data
group, an acknowledgement, a DISCACK and the shutdown DISC identify
first: the far station keys as soon as it has what it waited for — its
reply, or after a DISCACK its own closing identification — so an
identification keyed after them lands on its next transmission, as the
identification after the CONNACK below did in every transfer. A routed
session shares as a direct one does: its relays repeat each incoming
transmission as one of their own (§10.10.4), so the identification and
its frame can stay together at every hop. A relay that repeats frame by
frame puts the carrier drop back, just ahead of the frame the
identification travelled with.

> **Why one transmission, ID first:** measured on the air (2026-09-25,
> four transfers between a slow-turnaround radio and a fast one), an
> identification sent as a transmission of its own, at either end of
> the handshake, cost a frame beside it. A carrier drop between the
> caller's ID and its CONNECT made the answering radio mute its
> receiver for 0.86–0.93 s, and the first CONNECT landed in that mute
> in two of the four transfers. The answerer's ID, keyed after its
> CONNACK, overlapped the caller's first data group in all four: in
> three the caller keyed 43–199 ms after the CONNACK decoded, and
> carrier sense at neither end could see the other's FM carrier through
> an open squelch; in the fourth, carrier sense held the ID for 5.6 s
> and it then keyed over the group's last frame. With the ID first and
> the awaited frame last, whatever the far station sends next follows
> the end of the carrier, as every reply does.

> **Why the last CONNECT carries the closing identification, and the
> call does not end on one sent alone:** both forms were measured
> (2026-12-27, the reference waveform and defaults). In the link
> simulator, 20 calls nobody answered each way: sharing, the call is 6
> transmissions, 2.60 s of modulated audio, and its result reaches
> the host after a median 30.4 s; ending on an identification of
> its own it is 7 transmissions, 2.55 s, and 30.9 s. Shared,
> the identification is on the air whenever the last CONNECT is; alone,
> it is one more wait for a clear channel, attempted and not waited on.
> Sharing was first read as costing that one CONNECT's chance of being
> decoded: offline, at the calling rung over fifteen marginal simulated
> paths, a CONNECT behind an identification in the same transmission was
> decoded 3466 times in 6000 and one sent alone 3599, the difference on
> the eight fading paths (1744 against 1865 of 3200) and none on the
> other seven (1722 against 1734 of 2800). That table put the lone
> CONNECT at another place against the fade. Measured again with the CONNECT
> in the same place both ways, behind the identification and behind silence
> of its length (2026-12-28, repeated on the reference receiver of
> 2026-12-29), seven of the eight fading paths show none (1750 against 1751
> of 2800), and the eighth, a fade at 3 Hz to a hundredth of the level, 46
> against 71 of 400. That one was the reference receiver ending a burst at a
> fade's null inside a frame, on that path more often behind another frame
> (§20.9.2 item 1). With that corrected, and a frame whose sync symbol came in
> a fade tried again where its header was read, the eight paths read 2274
> behind an identification and 2202 behind silence. Held in place, sharing
> costs the CONNECT nothing that was measured. The first table, which does not hold the
> place, reads 2274 against 2235 on those paths with both (1792 against
> 1906 with neither).
> Those figures were taken with every CONNECT of the call at the calling
> rung. As the reference calls (§30.4.1: from its default
> ceiling the fifth and sixth CONNECT at the most robust mode, and the
> closing identification with them), measured again the same way
> (2026-12-28, 20 calls each): sharing, 6 transmissions, 3.19 s of
> modulated audio and 31.0 s; an identification of its own, 7
> transmissions, 3.14 s and 31.5 s. And at the most robust mode the
> offline table of 82 path points (2026-12-27) shows no cost to the
> CONNECT: over its 27 marginal points one behind an identification was
> decoded 2029 times in 2700 and one sent alone 2029 (the six fading
> points among them: 298 and 289 of 600).

**Every transmission is followed by an identification, if it did not carry
one.** A station that is not in a session and has transmitted anything since
it last identified MUST identify once an interval has passed since that last
identification, and in any case within the ten minutes below (the reference:
at the first look at its timers, one every 30 s, that finds the interval run
out and the channel clear): a relay that repeated a frame (§10.10.4), a station that sent
or answered a probe (§30.13), one that answered a stranger. One that has
transmitted nothing since stays silent. An identification owed at the end of a
session or a call that could not be sent then, on a channel that stayed busy
for longer than the attempt lasted, stays owed and MUST be sent when the
channel allows, not an interval later; the reference tries again at every
look at its timers, for up to 5 s each **[guidance]**. A station that stops
with an identification owed makes one last attempt first.

> **Why:** the interval once ran only in a session. A relay or a probing
> station that had identified within the interval sent its frame bare, and if
> it was asked for nothing more, that frame was its last transmission and
> nothing followed it. And an end-of-session identification that did not find
> the channel clear within 5 s was forgotten.

The identification interval MUST NOT exceed 10 minutes. It cannot be
disabled. The reference default is 9 minutes, leaving margin under
the common regulatory limit, and a configured interval outside
(0, 10 min] is forcibly replaced by the default rather than accepted
**[guidance as to the exact default; the 10-minute ceiling is
REQUIRED]**.

> **Why a hard clamp instead of trusting configuration:** an
> implementation that silently accepts an out-of-envelope interval
> puts the operator, not the software, in the wrong.

The reference checks its timers every 30 s **[guidance]**, and lets a
configured interval run to 9.5 minutes at most, so that the check that finds
it run out still falls inside the ten; a shorter
identification interval therefore does not identify an idle session
more often than that tick. A data group or acknowledgement made once the
interval has lapsed brings the identification with it (above), whatever
the tick.

Received ID frames are informational. They MUST NOT change session
state and need no reply. A received BEACON is a datagram or is dropped
(§30.15.3); either way it changes no state and draws no reply.

---

## 30.8 Peer liveness

A connected station tracks when it last heard **its peer**: a frame
that cites the current session, of any type but the three below. Nothing
else refreshes the clock — not a frame bearing the peer's callsign that
cites no session or another one, be it an ID, a CQ or anything else; not
a stranger's CQ or third-party traffic, however well it decodes; and
never a frame this station sourced itself, heard back through a relay or a
loop. Three types never refresh it, whatever their source and whatever
session they cite: PING and PONG (§30.13), and BEACON, because a station
in a session sends none (§30.15.3 says why; a station from before §30.15
does refresh it from a BEACON in its peer's callsign, §30.15.4).

> **Why the callsign is not enough:** a callsign is public, and anybody
> can send under it. While a frame bearing the peer's callsign refreshed
> the clock, as it did in the reference, a station that had never heard
> the session could hold a dead one open with one ID in the peer's name
> every few intervals, and the station at the live end stayed CONNECTED
> to nobody, refusing other callers `busy`. The session identifier is
> what such a station does not have. A station that has heard the session
> has it and can still do this; nothing short of authentication stops
> that (§30.13).

> **Why so strict:** a liveness timer that anybody on the frequency
> can reset is not a liveness timer. Measured before the rule: one
> unrelated station calling CQ every two seconds kept a vanished peer
> "alive" forever.

**The clock starts when the session opens.** A station MUST start it at
the moment it becomes CONNECTED, whichever way the session came up: on
transmitting the accepting CONNACK (the station that lost a crossed call
included, §30.4.3), or on receiving it. It MUST NOT carry a time over
from an earlier session, and it MUST NOT leave the clock unset until the
first frame arrives.

> **Why:** the reference did both. Its clock was set only by a frame heard
> while connected, and with no time to compare it did nothing: a station
> that answered one CONNECT, sent under any callsign, and heard nothing
> more stayed CONNECTED until its host hung up, refusing every other
> caller `busy` and identifying on its interval, and a station can listen
> with no host attached. The time was not cleared between sessions
> either, so a session opened later than the backstop's wait after the
> previous one's last frame was dropped at the next tick. With the rule
> one such CONNECT holds a listening station for the backstop's wait, 27
> minutes at the reference's defaults, and no longer.

A connected peer is obliged to transmit a frame citing the session at
least once per identification interval: its identification does
(§30.7). A station that has heard nothing
from its peer for **three** of those obligations MUST conclude the
peer is gone and drop the session — locally, with reason
`protocol error` and no teardown frame, identifying once, best effort,
if it has transmitted anything since it last identified (§30.7). The
interval used for this arithmetic MUST be
floored at the implementation's own timer tick, or a short configured
identification interval would declare a healthy peer dead before it
was ever obliged to speak (the reference floors at its 30 s tick,
giving a minimum backstop of 90 s) **[the multiple of three and the
tick are guidance; having a backstop, and flooring it at the real
beacon rate, are REQUIRED]**.

This is a backstop, not the mechanism: the peer's own retries fail
long before it, and a peer that comes back gets in through the
restarted-peer rule (§30.4.4). It exists for the one state with no
other exit — the far end vanished without a teardown either station
heard, and nothing on this side ever transmits again to discover it.
A permanently connected station is one that keeps refusing the peer
trying to reach it.

---

## 30.9 Rate adaptation

### 30.9.1 The contract

The physical layer transmits every frame's mode in that frame's PHY
header, which is sent at a fixed robust rate; a receiver demodulates
the payload at the mode the header names, not the mode it was
configured with. Consequently:

- **Transmit mode is a per-frame, sender-local choice.** No
  negotiation, no mode-change handshake, no agreement between the
  stations exists or is needed. A retransmission MAY go out at a
  different (typically lower) mode than the transmission it repeats;
  the wire bytes are mode-independent.
- **An acknowledgement is a measurement, never a command.** Each
  station observes the outcomes of its own transmissions and steps
  its own transmit mode. Neither station ever instructs the other.
- **The configured mode is a ceiling, not a promise.** An adapting
  station may open below it and climb toward it, walks down from it and
  probes back up to it; it MUST NOT transmit above it. With adaptation disabled the mode is pinned:
  the operator meant it.
- **The payload maximum does not move with the mode** (§30.5.2).
  Chunks already numbered MUST remain transmittable after any step.

Adaptation itself is OPTIONAL. An adapting and a non-adapting station
interoperate by construction, because the receiver always follows the
header.

### 30.9.2 What the sender measures

The statistic is **first-try frame success**: of the frames in a
group's first transmission, how many the first reply confirmed. Later
attempts are excluded — by then the group is a mix of ages. Where the
frames of one transmission went at different modes, each frame counts
toward the mode it went at and no other: a poll answered one rung below
the current rung says nothing about the current rung.
**[guidance — the mechanism below is one measured-good controller,
not protocol]**

### 30.9.3 The reference controller **[guidance]**

- **Open no higher than QAM16-3/4.** With a ceiling above QAM16-3/4 the
  reference sets its transmit rung to QAM16-3/4 (or, where its transmit-time
  limit leaves no rung that robust, to the most robust rung it has) as each
  session begins — the
  calling station before its first CONNECT, the answering station once its
  accepting CONNACK has been transmitted — and clears the controller's record
  and counters. With a ceiling at or below QAM16-3/4 it does neither, and data
  resumes at the rung the station held before the exchange. On the calling
  side each CONNECT that then drew no reply counts as a silence against that
  rung (§30.4.2), so data may open lower; a call that ends with no session —
  nobody answered, it was refused, its host withdrew it, a transmission could
  not be made — undoes those steps, and the rung and the controller's counters
  are what they were before the call's first CONNECT: what the station held
  before the call at a ceiling of QAM16-3/4 or under, and the opening rung
  above it. Why
  open low: a first group at a rung the far
  end cannot decode draws no reply and costs the whole group's timeout.
  Measured on the air at a QAM64-3/4 ceiling, one direction decoded 0 of 25
  QAM64 frames and each unanswered transmission cost 6-24 s from its keyup
  to its repeat (23-24 s for a group of four), one to three of them per
  transfer; the poll one rung down did not help, because that rung
  was QAM64-1/2 and dead too. QAM16-3/4 is the reference's default ceiling, so
  no default station opens anywhere it did not open before. Why a failed
  call gives the rung back: nobody answering is most often nobody there,
  which says nothing about the path to the next station called, and at a
  ceiling of QAM16-3/4 or under nothing else moves the rung between
  sessions. Measured in the link simulator at the reference defaults
  (2026-12-27, 20 transfers each): after one call nobody answered, the next
  session's data opened at BPSK-1/2 and 1024 octets over a clean path took a
  median 26.1 s (25.6–27.5); with the rung given back they opened at
  QAM16-3/4 and took 3.8 s (3.7–4.3), as from a station just started
  (3.7 s, 3.7–4.0). Over mains hum, 256 octets: 16 of 19 sessions delivered
  them in a median 53.1 s (8.6–148.1) from BPSK-1/2, and 15 of 17 in 23.6 s
  (3.3–33.1) with the rung given back.
- **Climb by the group while the session is young.** Until the session's
  first first-try loss, its first silence (an unanswered CONNECT included), an
  opening probe not carried in full, or its first ordinary probe, a group whose
  first transmission put at least two frames at the current rung, all
  confirmed, probes the next rung at once. With the poll one rung down that
  takes a window of three frames or more. Such a probe is judged when two
  frames have gone at the new rung: under half confirmed returns to the rung
  it left and the next probe needs 32; all confirmed makes the rung the new
  normal and, below the ceiling, probes again; otherwise the rung is kept and
  the step-down rule judges it. A lone frame neither earns such a probe nor
  judges one. A session that ends with such a probe unjudged returns to the
  rung it left. Why: at 16 frames a probe, a 2000-octet transfer (about five
  frames at QAM16-3/4) or an 8000-octet one (about eighteen) would end before
  it had earned one.
- **Step down** one rung when first-try success falls below 0.85 over
  a sample of at least 8 frames (the measured goodput crossover
  between adjacent rungs sits at 83–93%), resetting the statistics
  with the step.
- **Step down** on *silence* — a transmission that drew no reply at all.
  A rung with a proven record (it has carried a group and its measured
  first-try success clears 0.5) steps on the second consecutive unanswered
  transmission, so a single lost acknowledgement does not walk a good rung
  down; an unproven rung steps on the first. The record is this session's,
  forgotten when the session ends, so no rung is proven while a call is
  being made and every unanswered CONNECT steps (§30.4.2). When it does
  step, it retreats not one rung but straight to the highest rung below it
  whose measured first-try success clears 0.85 — the ladder already knows
  which rungs worked, so it need not re-walk them; with no such rung
  measured, it steps one. A rung on trial in the opening climb returns to
  the rung it left on the first silence, and the next probe needs 32.
- **Probe up** one rung after 16 consecutive first-try successes (while the
  session is young, after one clean group; see above). A
  probe that fails (any first-try loss) steps back down and doubles
  the clean run required for the next probe, capped at 128, so a
  channel sitting just under a boundary is not hammered forever; a
  probe that survives a fresh sample of 8 becomes the new normal and
  the requirement resets to 16. After a step-down caused by *silence* rather
  than measured quality, the clean run required to probe back up is only 8,
  not 16: silence is weaker evidence and cheaper to undo.
- **Send the poll one rung down** until the current rung has earned it. In a
  group of two or more, the polled frame goes one rung below the current rung
  (never below the calling rung, §30.4.1) until the current rung has carried 8
  consecutive first-try frames confirmed by this peer in this session; the
  other frames stay at the current rung, and the reply the lowered poll draws
  is what measures them. The run ends at a first-try loss at that rung, at a
  transmission whose poll went at that rung and drew no reply, and at the end
  of the session. A lone frame is not lowered, or a rung carrying only lone
  frames could never be measured. After a step up in the opening climb, until
  the new rung has earned its polls, the poll goes at the rung stepped up from
  if that rung has earned its own and one rung below it if not, and while that
  probe is unjudged a lone frame goes at the rung stepped up from; a probe the
  path cannot carry then comes back as an SREJ. Why: a lost poll draws no reply and costs
  the whole group's timeout, where a lost unpolled frame costs one SREJ entry
  — measured on the air, sixteen 2000-octet transfers opening at a rung with no
  margin took 39-54 s when a group's poll died and 19-26 s when none did.
  A probe's failure is then seen through the SREJ, as a measured failure,
  rather than as a silence.
- **Repeat a lost frame one rung down.** A frame a reply reported missing, or
  a polled frame whose transmission drew no reply, is repeated one rung below
  the rung it was lost at (never below the calling rung), and a repeat never
  goes back above the rung its previous copy went at. Measured on the air,
  frames repeated at the rung they had failed at mostly failed again, on the
  same block — one frame four times in a row — and in one direction 57-83% of
  the error repeated between identical copies.
- A lowered frame is longer. A new group that would not fit the transmit-time
  limit with its poll lowered is shortened by a frame instead, the poll moving
  to the new last frame (§30.5.3); a retransmission that would not fit with a
  frame lowered sends that frame at the current rung.

### 30.9.4 The answering station's signal **[guidance]**

A station that only receives never observes outcomes of its own bulk
transmissions, yet its acknowledgements can be the unheard half of
the link. Its failure signal is already in the receive path: a DATA
frame it has already delivered means the far end never heard its
reply. On the second consecutive already-delivered frame the
answering station steps its own transmit mode down one rung — before
transmitting the acknowledgement, since the previous acknowledgement
at the higher rung is what was missed. One duplicate is not evidence
(a retry can cross an acknowledgement in flight); two in a row
without an intervening new frame is.

The reference adds a second, faster signal on the same path: it caps each
acknowledgement's transmit rung at the rung it most recently decoded the peer's
data at — only ever lowering, and since the receiver follows each frame's own
header a lower acknowledgement rung costs the far end nothing. A station that
is only receiving therefore answers at the rung the data actually arrived on,
rather than at an operator ceiling it may have had no reason to leave. The
frame decoded last before a reply is the poll, so where a reference sender
lowered its poll (§30.9.3) the acknowledgement follows it down a rung. Where
the reference answering station has opened below its ceiling (§30.9.3), its
acknowledgements go no higher than its opening rung until its own data has
climbed.

### 30.9.5 Establishment and teardown (normative)

The calling-rung rule of §30.4.1 is part of adaptation and MUST be
followed when adapting: calls and their answers, every frame of a
teardown (§30.10.1), and every identification a connected station makes
(§30.7) go out no higher than the calling rung. The rung these frames
borrow is given back when they have been sent: the exchange itself does
not choose where data goes.

The rung a session's data opens at is the sending station's own choice
(§30.9.1) and MUST NOT be above the ceiling. How the reference chooses it
is guidance (§30.9.3).

---

## 30.10 Disconnect and abort

### 30.10.1 Orderly disconnect

The disconnecting station sends DISC citing the session, with reason
`normal`, then waits for DISCACK as long as for the reply to a
one-frame group (reference: the acknowledgement timeout, multiplied on
a routed session by one plus the number of relays, as in §30.5.7
**[guidance]**), identifies (§30.7), and drops the session **whether
or not the DISCACK arrived**. A link that cannot be torn down cleanly
must still be torn down, or the station is stuck forever. Queued data
is drained before the DISC by the natural ordering of requests.

When rate adaptation is enabled (§30.9) and the modem has a mode
ladder, every frame of a teardown MUST be transmitted at the calling
rung, or at the current rung where that is already below it (§30.4.1),
the previous mode restored afterwards: the DISC; every
DISCACK, whether it answers a DISC citing the current session, a DISC
crossing the station's own, or a repeated DISC for the previous
session; every identification that ends the exchange, sent alone or
ahead of a DISCACK; and the best-effort DISC on process shutdown, with
the identification ahead of it. When adaptation is disabled they go at
the pinned mode.

> **Why the calling rung:** a teardown, like a call, is an exchange
> rate control cannot repair. Nothing in it is retried — one DISC, and
> one DISCACK for each DISC heard — and the session it would adapt
> within is ending. The rung a station holds when its host hangs up is
> not evidence about the path back: a station that has only received
> steps down only on repeated frames (§30.9.4), so it may never have
> left its ceiling, and capping a DISCACK as §30.9.4 caps
> acknowledgements would not help, because a DISC is a lone frame
> (§30.9.3) and arrives at its sender's own rung. Between two adapting
> stations the calling rung is the one rung the session has already
> used in both directions, for its CONNECT and its CONNACK. Measured
> on the air, twelve 2000-octet transfers between two stations
> configured at QAM64-3/4 (2026-10-07 to 2026-11-02): in the ten where
> the DISC was decoded, the answering station's DISCACK went at its
> untouched QAM64-3/4 ceiling and none was decoded — the header heard,
> the payload lost — though in two of them the DISC itself had arrived
> three and four rungs lower. The same station's CONNACK at the
> calling rung was decoded in all twelve. Of the other two, in one the
> DISC, sent at QAM64-3/4, arrived as a header alone; the far end
> stayed connected for 64 s until its own host gave up, and the DISC
> it then sent at its untouched QAM64-3/4 ceiling arrived the same
> way. In the last the DISC was not heard at all.
>
> **Why the acknowledgement timeout:** a DISCACK is one reply to one
> frame, which is what that timeout is sized for (§30.12). The fixed
> 2 s this section once gave was barely more than the reply takes:
> over those transfers the DISCACK's header had been decoded
> 1.25–1.77 s after the DISC's audio ended, by the disconnecting
> station's own clock, the answering station's carrier sense having
> held it 401–803 ms ahead of a 500 ms TX delay. On the anyradio
> profile a 24-octet frame lasts 152 ms longer at QPSK-1/2 than at
> QAM64-3/4, and one lengthening of the answering station's TX delay
> (§30.12) adds 200 ms more. The wait ends when the DISCACK arrives,
> so the longer bound is paid only when it is lost.

Both ends may start a teardown at once, each DISC crossing the other. A
DISC citing the session being closed that arrives during the wait is the
peer closing the same session: it ends the wait as a DISCACK would, and
it is answered with a DISCACK, as below, and the identification that
goes with that DISCACK is the one that ends the disconnect: none
follows it. The session is then dropped once, and the reason surfaced
to the host is that DISC's. A DISC citing
any other session is handled as below, and the wait goes on.

> **Why:** the reference once answered a DISC only while connected, so two
> stations whose hosts hung up together each ignored the other's DISC and
> sat out the whole wait, refusing every caller meanwhile (§30.4.3).

A station receiving DISC addressed to it:

- **citing its current session:** reply DISCACK (reason `normal`),
  identifying ahead of it, in the same transmission where it can
  (§30.7); drop the session, and surface the DISC's reason code to the
  host — also while it is itself waiting for a DISCACK for that
  session (above);
- **citing the immediately previous session** (the one most recently
  closed): reply DISCACK again — the earlier one was evidently lost —
  identifying ahead of it as before (§30.7), and change nothing. This
  answer is on the bound of §30.4.3: whoever heard that DISC can send it
  again. Implementations MUST retain the last-closed
  session identifier for this purpose. The re-answering DISCACK's
  Session field is not meaningful (the reference stamps 0);
  disconnecting stations match DISCACK by address, not session. If
  that session was routed, the re-answer goes by its route (§10.10.4),
  which is retained with the identifier: the peer may hear this
  station only through the relay.
- **citing a call it has asked its peer about** (§30.4.4): the peer is
  still in the session and did not make that call. The session stands,
  and nothing is transmitted;
- **citing anything else:** ignore it.

On process shutdown while connected, a station SHOULD make one
best-effort DISC (the reference allows it 5 s **[guidance]**) so the
far end is not left to time out, with the identification §30.7 owes
the end of the session ahead of it in the same transmission — also when
the shutdown cuts a data transfer short (§30.5.8). Once it has begun
shutting down, the reference acts on nothing else it hears or is
asked, so a peer's DISC or a host's disconnect arriving in that moment
is left to the shutdown's own DISC **[guidance]**. A shutdown that
arrives while the station is already waiting for a DISCACK sends no
second DISC, but it does not cancel the identification that ends that
disconnect: the reference still makes it, with the same 5 s of its own
**[guidance]**.

> **Why nothing else:** once its shutdown has begun, the reference
> refuses every transmission except the few that end a session, which
> are given a deadline of their own, and it once answered a peer's DISC,
> or served its host's disconnect, in that moment. The session then
> closed with neither the identification nor the DISCACK sent, or with
> the identification and no DISC, and either way the far end was not
> told.

### 30.10.2 Abort

Abort is the escape hatch for a channel that has become unusable: the
station drops the session without a teardown, discards queued data, and
sends **no DISC**. The far end is left to discover the loss through its
own retries or the liveness backstop; that is the accepted cost. It
still owes the end of the session its identification (§30.7), on the
same terms as a session dropped without a teardown: once, best effort,
and only if the station has transmitted anything since it last
identified. The session ends once that identification has been sent or
given up on, which the reference bounds at 5 s of carrier sense
**[guidance]**. An abort with nothing owed transmits nothing and ends
the session at once.

> **Why an abort identifies:** identification at the end of a
> communication is not the host's to switch off, and an abort is the
> host's version of a lost link. The reference once transmitted
> nothing on an abort, so a session aborted after a data frame ended on
> a frame that named nobody.

---

## 30.11 General calls (CQ)

A CQ announces that a station is here and what carrier profile it
runs. It is the discovery half of any chat application: until a heard
CQ is surfaced, a client has no way of learning that anybody is out
there.

Transmitting:

- Dst is the pseudo-callsign `CQ`; Src is the station's callsign.
- Session MUST be 0: a general call belongs to no session, and
  stamping one would label a frame meant for everyone with the name
  of a private conversation.
- The payload is a **bandwidth token**: 1–16 octets, no octet at or
  below ASCII space and no DEL. It MUST describe the waveform
  actually transmitting (e.g. the profile names `NARROW`, `WIDE`),
  not what a client asked for: a CQ advertising a width the
  transmitter cannot produce attracts callers that then cannot be
  worked. A station MUST refuse to transmit a CQ with an invalid
  token.
- Identification precedes the CQ, and SHOULD share its transmission
  (§30.7). If the identification cannot be transmitted, the CQ MUST
  NOT follow it. Sent by a CONNECTED station, that identification cites
  the session and takes the session's route, as its interval's does
  (§30.7); the CQ itself still cites 0.

Receiving — a CQ is information and nothing else:

- It is accepted from any station, with no session and no address
  match, purely on its type. That is safe for one specific reason,
  which MUST be preserved: **a received CQ opens no session, changes
  no state, causes no transmission.** It is only reported to the
  host.
- The bandwidth token is validated by the same rules before being
  passed to the host; a token that fails is dropped while the call is
  still surfaced — a station heard matters more than a missing width.

  > **Why the paranoia about a short string:** the token arrives from
  > the air and is echoed into line-oriented host protocols; without
  > the character rules a remote station could inject text into a
  > client's command stream.

- No CQ refreshes peer liveness (§30.8): it cites no session, whoever
  sent it. A station's OWN CQ, heard back through a relay or a loop, MUST
  NOT be reported to the host either — a station is not a contact of
  itself.

---

## 30.12 Timers and tunables (summary, all [guidance])

| Tunable                        | Reference value    | Constraint that *is* protocol            |
|--------------------------------|--------------------|------------------------------------------|
| Acknowledgement timeout        | 4 s                | must comfortably exceed the longest reply plus two radio turnarounds — for a call, the accepting CONNACK with the identification sharing its transmission (§30.7) |
| Group await                    | timeout × group size × (1 + relays) | —                        |
| Call await                     | timeout × (1 + relays) | —                                      |
| Retry budget                   | call: 6 attempts total; data: 5 × the first attempt's duration, then one last attempt (§30.5.7) | finite; silence at the end, no error frame |
| Retransmission backoff         | uniform over the first or the last quarter of [0, timeout/2), the two ends of a session opposite, the last no sooner than timeout/4 + TX delay; spent listening; no sooner than timeout/4 + TX delay after the station's own SREJ | randomness itself is REQUIRED (§30.5.7) |
| Window                         | 4 frames           | outstanding span ≪ 32768 (§30.5.1)       |
| Payload maximum                | modem capacity at construction less the 13-octet DATA overhead (435 octets at the command's defaults); 128 octets in the library default | fixed for the session (§30.5.2)          |
| Identification interval        | 9 min              | MUST NOT exceed 10 min; MUST NOT be disableable |
| Timer tick                     | 30 s               | liveness floor uses the real beacon rate |
| Peer-gone backstop             | 3 × max(interval, tick) | a backstop MUST exist (§30.8)        |
| DISCACK wait                   | timeout × (1 + relays) | teardown proceeds regardless (§30.10.1) |
| Datagram interval              | 30 s from the end of the last datagram that keyed the transmitter or may have | a bound MUST exist and MUST NOT be the host's to change (§30.15.2) |
| Datagram keyed time            | 5 s at most, identification included, at the mode and lead-in in use | a bound MUST exist and MUST NOT be the host's to change (§30.15.2) |
| Datagram content               | 128 octets sent; 423 accepted | a sender MUST NOT exceed 128; a receiver drops more than 423 (§30.15) |
| Airtime for unasked answers    | 10 s keyed at once, then 1 s in 20 | a bound MUST exist that no setting removes (§30.4.3) |
| Airtime for calls taken        | 10 min keyed at once, then 1 s in 10 | a bound MUST exist that no setting removes, apart from the one above (§30.4.3) |
| Airtime for denying a call in one's name | 10 min keyed at once, then 1 s in 10 | a bound MUST exist, apart from the two above (§30.4.4) |
| Airtime for relaying others    | 10 min keyed at once, then 1 s in 10 | a relay MUST have a bound no setting removes (§10.10.4) |
| Datagram take-up               | given up unsent after 5 s | MUST NOT be held and sent later (§30.15.2) |
| Rate controller constants      | 0.85, 8, 16, 128, 2, 0.5, 0.85, and 8 for a rung to carry its own polls; above a QAM16-3/4 ceiling, open at QAM16-3/4, climb on one clean group of at least 2 frames at the rung, judge that climb on 2 frames (see §30.9.3) | contract of §30.9.1 only |
| TX delay (carrier before modulation) | 500 ms; lengthened per peer in 200 ms steps, to at most 2 s, on a repeated call (one) or unheard acknowledgements (two in a row), each only for a direct, timely reply at a rung that cannot explain the loss; probed one step shorter after 16 heard replies (doubling to 128 after a failed probe); remembered for the 64 stations most recently worked | must exceed the far radio's return to receive after its own transmission, or every reply's preamble is lost |

---

## 30.13 Wire machinery defined but unused in version 1

Chapter 10 defines several elements this layer does not yet
exercise, or exercises only outside the interoperability contract.
Except where a bullet below says otherwise, a v1 station never
transmits them; a conforming receiver MUST tolerate them as chapter 10
directs (ignore optional unknowns, reject critical unknowns — §10.3
note):

- **NAK and MODE** frame types: not generated. Received within a session
  they are ignored without effect.
- **PING and PONG** *are* generated, outside any session (Session 0), by
  the reference's channel-sounding probe: a station sends PING to ask
  another how its transmissions arrive, and a station with probe-answering
  enabled replies PONG with its measurement. Both carry their content in an
  `ExtCapability` (0x0B, optional) extension, not in the payload. Its value
  layout — a payload version, 1, in its first octet, then flag and
  measurement fields, some of them arrays whose length the geometry fields
  set — is defined only by the reference implementation (`internal/probe`),
  not by this document (Appendix B, Q26). The reference limits how often it
  answers, and counts an answer against that limit when it decides to give
  it: an answer its transmitter then refused to send still costs the
  responder's budget, as one that was sent does. The exchange is outside the v1
  interoperability contract: a station need neither send nor answer a probe
  (Appendix A.4), and one that does not implement it ignores both types,
  and the optional extension with them (§10.10.2).
- **FlagAuth**: never set; it awaits an authentication suite (§10.5.2).
  Received, the frame decodes with its trailer at the end of the payload
  and the flag kept, and this layer drops it whole, whatever its type,
  because no suite is selected to read it with (§10.5.2): the reference
  does so after the relay has had the frame and before anything else is
  done with it, in the wait for a reply as well as outside it. **0x20**, formerly FlagMore, is retired:
  no v1 station sets it, and the decoder rejects a frame carrying it as an
  unknown critical bit (§10.5; Appendix B, Q23).
- **ExtMaxRecvPayload, ExtARQWindow** and the other negotiation TLVs:
  no negotiation occurs in v1; window and payload are sender-local choices
  (§30.5), and these TLVs are neither sent nor read. The layer DOES inspect
  `ExtPath`: it honours a route, reverses it for the answer, and refuses a
  session frame whose path origin is itself — and it enforces the
  critical/optional split, refusing a CONNECT bearing an unimplemented
  critical extension and dropping any other frame that bears one
  (§10.10.2). It also sends and reads `ExtCapability`, on
  PING and PONG only (above).
- **Reason codes:** a v1 station transmits `ReasonNormal`, `ReasonBusy`,
  `ReasonNotAccepting`, `ReasonProtocolError` (a Session-0 or malformed-path
  CONNECT), `ReasonUnsupportedCritical` (a CONNECT bearing an unimplemented
  critical extension) and `ReasonRetryLater` (the question of §30.4.4, which
  refuses nothing) in a CONNACK. In a DISC it transmits `ReasonNormal` when
  it ends a session, and `ReasonBusy` when the DISC cites a call its peer
  asked about, which ends none (§30.4.4). `ReasonUnsupportedVersion` is still never
  transmitted by a v1 station (§10.3, §10.4); the wire layer defines it for a
  future revision.
- **Received payload octets** on types this layer assigns none — every
  type except DATA, SREJ, CQ and BEACON (an ID's payload is at most displayed)
  — are tolerated and ignored (§10.8). That includes PING and PONG, whose
  probe content rides in their extension block.
- (The piggybacked Ack on DATA, formerly listed here as unused, is now
  consumed — §30.5.4.)

Stray ACK or SREJ frames citing the current session but arriving when
no reply is awaited are ignored.

---

## 30.14 Unresolved points, flagged deliberately

The behaviours this chapter recorded without fully endorsing are collected,
with the rest of the specification's open questions, in Appendix B. Several
have since been closed in the reference: the reassembly buffer is now bounded
(§30.5.6, Q17), the piggybacked Ack is consumed (§30.5.4, Q18), the
simultaneous cross-connect resolves by a deterministic callsign tiebreak
(§30.4, Q16, now normative and REQUIRED), every CONNACK, accepting or
refusing, is matched by session as well as address (§30.4.2, Q15), and both degenerate CONNECTs
are refused (§30.4.3, Q25). Of Appendix B's link-layer group only Q15 is
not wholly closed, and what it leaves open is by design: the CONNACK's
source stays unchecked, for want of authentication. The probe exchange's
layout (§30.13) is open as Q26, outside the interoperability contract, and
Q27 holds two datagram kind numbers without defining them (§30.15.1).
Independent implementers should still handle establishment defensively.

---

## 30.15 Unconnected datagrams (BEACON)

A datagram is one frame sent to every station in range, outside any
session. Nothing acknowledges it, repeats it, routes it or removes a
duplicate of it: what arrives is handed to the host, and what does not
is lost without either end being told. It is what a group chat or a
bulletin stands on, where a session between two stations cannot serve.
It is carried by the BEACON frame type (0x09, §10.3.1).

Sending datagrams is OPTIONAL (Appendix A.4). The receiver rules of
§30.15.3 bind every station that hands a BEACON to its host.

### 30.15.1 Layout

```
0        Type      0x09 BEACON
1        Version   0x01
2..3     Length    whole PDU, big endian
4        Flags     0x00
5..8     Session   0x00000000
9        SrcLen    1..255
10       DstLen    3
11..     Src       the transmitting station's callsign (§10.12)
..       Dst       "ALL"
payload:
+0       Kind      what the content is (below)
+1..     Content   to the end of the payload; 1..128 octets as sent
```

The frame is 15 octets longer than its content and its source callsign
together: 153 octets for 128 octets of content from a ten-character
callsign. §40.1.6 is a vector.

Kind, one octet:

| Value | Meaning |
|---|---|
| 0x00, 0x01 | Reserved: MUST NOT be sent. Held for AX.25 carriage (Appendix B, Q27). |
| 0x02 | Application-defined octets. The link layer attaches no meaning to them. |
| 0x03 | The data of one KISS data frame (below). The link layer attaches no meaning to it. |
| 0x04–0xEF | Unassigned: MUST NOT be sent. |
| 0xF0–0xFF | Private and experimental. Never assigned by this specification, and MUST NOT be sent in this revision. |

The content of kind 0x02 is the application's: to whom a line is
addressed, which group it belongs to and how a long bulletin is cut
into several datagrams are all inside it. The link layer addresses a
datagram to everyone and filters nothing.

The content of kind 0x03 is the data of one KISS data frame: the octets
a KISS host wrote after the frame's type octet and before its closing
FEND, with the KISS escapes undone, 1 to 128 of them as sent. By that
protocol's convention they are an AX.25 frame without its flags and
frame check sequence, and neither the sender nor the receiver reads,
checks or alters them. A receiver that hands one to a KISS host writes
it as one data frame on KISS port 0, and hands a KISS host no kind
that this specification has not defined as the data of a KISS frame
(§30.15.3); in this revision 0x03 is the only one. **This is not AX.25
on the air**: it is a BEACON of this protocol in this protocol's
waveform, which no AX.25 station decodes.

> **Why not kind 0x00:** the link layer does not read the content, so
> it cannot vouch that the octets are AX.25, and what the two AX.25
> forms that 0x00 and 0x01 are held for are, octet for octet, is not
> established (Q27). A kind of its own says what is carried, the data
> of a KISS frame as a host wrote it, and nothing about either.

> **Why BEACON and not a new type:** a core type this revision does not
> assign (0x0F–0x3F) is rejected by every version-1 decoder, and BEACON
> already decodes everywhere, is accepted on a broadcast destination
> (§30.3) and was acted on by nobody. §30.15.4 says exactly what a
> station from before this section does with one.

> **Why a kind octet:** one octet lets a chat program and a
> packet-radio port share the frame without either guessing what the
> other sent, and a receiver that reports every kind with its number
> (§30.15.3) needs no upgrade when a new one is assigned.

### 30.15.2 Sending

A station that sends a datagram:

- MUST send Kind 0x02 or 0x03 and no other, with at least one content octet;
  Session 0, the destination `ALL`, no flags, no extensions, and its own
  callsign as the source.
- MUST NOT send more than **128** content octets. This cap binds senders
  only (§30.15.3 gives the receiver's), so that raising it later breaks
  no receiver.
- MUST identify first (§30.7): an ID frame precedes every datagram, in
  the same transmission where the two fit one, built as a CQ's is with
  Session 0 and no route. If the identification cannot be transmitted,
  the datagram MUST NOT follow it.

  > **Why every time, and not when the interval has lapsed:** a datagram
  > is a whole communication, and an identification sent only once per
  > interval would follow the last of a run by as much as that interval.
  > The datagram's own source
  > field names its sender in a header and identifies nobody (§30.7).

- MUST wait for a clear channel (§30.6). A monitor-only station sends
  none: the refusal is at the transmit choke point, as for every frame.
- when adapting, MUST send the identification and the datagram at the
  calling rung (§30.4.1), and restore its mode afterwards; with
  adaptation disabled, at the pinned mode. There is no session for rate
  control to converge on and nothing is repeated, the reasons §30.4.1
  gives for calls and teardowns.
- MUST NOT send one while it has a session up, is setting one up or is
  tearing one down, and MUST NOT hold one back to send later. A datagram
  that cannot go when it is asked for is refused to the host. The
  reference also gives one up, unsent, if nothing has taken it up within
  5 s of the request **[guidance]**.

  > **Why not during a session:** a transmission of up to several
  > seconds at the calling rung inside a session costs the peer a group,
  > which its rate control reads as loss. Not measured; the safe side is
  > taken. **Why never later:** a datagram sent late goes out at a
  > moment nobody chose, perhaps after the program that asked has gone.
  > The reference serves host requests one at a time, so without the
  > rule a datagram asked for while a call was being set up would wait
  > behind the call and go on the air when the call ended.

- MUST NOT repeat it, and MUST NOT expect an answer: no frame answers a
  datagram.

**The rate bound.** A station MUST bound both how often it sends a
datagram and how long one keeps its transmitter keyed, and no host
command, setting or option may lift either bound **[the two figures are
guidance; that both bounds exist and that the host cannot move them are
REQUIRED]**. The reference:

- sends at most one datagram at a time, and refuses the next until
  **30 s** after the end of the last one that keyed the transmitter or
  may have. One that keyed nothing (the channel never cleared, the
  station was stopping) does not start the interval. A refused datagram
  is not queued;
- refuses, before anything is keyed, a datagram whose identification and
  frame together would keep the transmitter keyed for more than **5 s**,
  counted from key to unkey at the mode and the lead-in actually in use,
  and as two transmissions where the two frames cannot share one.

The second is what makes the first a bound on airtime: the keyed time
grows with the callsign (carried three times, in the ID's source and
payload and in the datagram's source), with the lead-in and with a more
robust mode, and the host sets the callsign. With both, a station's
datagrams keep its transmitter keyed for at most 5 s in every 35 s,
**14.3%**, whatever its callsign, lead-in or mode. The general call's own
interval (§30.11) is separate and is not shared with this one.

What a datagram costs on the reference waveform, identification and
128 content octets in one transmission from a ten-character callsign,
key to unkey at the reference's 500 ms lead-in, 50 ms gap and 30 ms
tail, with the share of the time a station sending as often as it may
is keyed:

| Mode | `anyradio` | `dataport` | `dataport-wide` |
|---|---|---|---|
| QAM16-3/4 | 1.21 s, 3.9% | 1.10 s, 3.5% | 0.94 s, 3.1% |
| QAM16-1/2 | 1.40 s, 4.5% | 1.23 s, 3.9% | 1.01 s, 3.3% |
| QPSK-3/4 | 1.60 s, 5.1% | 1.38 s, 4.4% | 1.10 s, 3.5% |
| QPSK-1/2 (the calling rung) | 2.01 s, 6.3% | 1.66 s, 5.2% | 1.23 s, 3.9% |
| BPSK-1/2 | 3.21 s, 9.7% | 2.53 s, 7.8% | 1.66 s, 5.2% |

The bottom row is a station pinned there, or one already at the most
robust mode: the calling rung is the row above it. On `anyradio` at
BPSK-1/2, the slowest case: one content octet, 1.60 s and 5.1%; a
24-character callsign, 4.03 s and 11.8% (2.40 s and 7.4% at QPSK-1/2);
a 2 s lead-in, the longest the reference grants, 4.71 s and 13.6%; as
two transmissions at the default lead-in, 3.69 s and 10.9%. Past 5 s,
and refused there at 128 content octets while a shorter datagram still
goes: a 24-character callsign at a 2 s lead-in (5.53 s), two
transmissions at a 2 s lead-in (6.69 s), a 64-character callsign
(5.62 s).

> **Why 30 s and 128 octets:** the interval is about how often a person
> sends a line, and it leaves the channel to the others. Five stations
> all sending as often as they may, on `dataport` at the calling rung,
> key 5 × 1.66 s in every 31.66 s, 26% of the channel; at 10 s they
> would take 71%, and at 60 s 13%, with one line a minute each. 128
> octets is a chat line or a short bulletin, and fits the frame of every
> profile built at QPSK-3/4 or above with a ten-character callsign.
> **Why 5 s:** it admits the slowest ordinary case at the longest
> lead-in (4.71 s) and nothing much longer.

A station's own waveform may carry less than the cap. The reference's
frame is fixed when its waveform is built: 448 octets on `anyradio` as
shipped, and 128 or 64 octets when built at QPSK-1/2 or BPSK-1/2 (96
octets for `dataport` built at BPSK-1/2), which is 103, 39 and 71
content octets from a ten-character callsign. Such a station refuses
what does not fit, before anything is keyed.

### 30.15.3 Receiving

A received BEACON is a datagram, and is handed to the host, only if
**all** of these hold; otherwise it MUST be dropped without a host event:

- the destination is `ALL`, compared as callsigns are (§10.12);
- the source is present, is not a broadcast name, and is not one of the
  receiving station's own callsigns (its own transmission, heard back
  through a relay or a loop);
- Session is 0;
- FlagAuth is clear (the general rule of §10.5.2, which no datagram of
  this revision can meet: none is in a session);
- the frame carries no ExtPath and no critical extension the receiver
  does not implement (§10.10.2). An optional extension it does not know
  is ignored and the datagram is still delivered;
- the payload is a kind octet and at least one content octet;
- the content is at most **423** octets. That is what the smallest frame
  the reference ships (448 octets, `anyradio`) carries from a
  ten-character callsign, more than three times what a sender may send;
  it bounds what one stranger's frame can make a station write to its
  host.

A receiver MUST deliver every kind value, with its number: the kind
registry binds senders. It MUST NOT deliver a datagram to a host that
has not asked for datagrams. How a host asks is the host interface's
matter; in the reference it is the `DATAGRAM ON` command, or the
station having been started with its KISS port on.

The rule to deliver every kind is for an interface that can state the
number beside the content. Through one that cannot, as KISS cannot, a
receiver MUST hand over only kinds that this specification defines as
the data of that interface's frames, and MUST NOT hand over a kind
that is unassigned, reserved, private, or defined as something else:
its host could not tell that content from its own. In this revision
kind 0x03 is the only kind defined as the data of a KISS frame, so the
reference's KISS port hands over 0x03 and no other, and a host that
sent `DATAGRAM ON` is still told of every kind.

> **Why "kinds defined as", and not "the one kind":** written for one
> kind, the rule would forbid every station that follows it from ever
> handing its KISS host a later kind, and a kind this specification
> later defined as an AX.25 frame (0x00 and 0x01 are held for that,
> Q27) could then not be read by the KISS ports already deployed: its
> senders would have to go on sending 0x03 for ever. Written this way a
> later revision may define another kind as the data of a KISS frame,
> and a receiver of that revision hands it over. A receiver of this
> revision does not, and need not: a sender that wants to be read by
> KISS ports of this revision sends 0x03.

Delivery MAY be dropped when the host is not keeping up: nothing was
acknowledged, so nothing is owed, and a delivery that waits would let
any station on the channel stall a session. Datagrams are received
during a session as outside one.

**A received BEACON changes no state and draws no transmission of the
receiving station's own**, delivered or dropped: it opens no session,
answers nothing, and MUST NOT refresh peer liveness (§30.8), whatever
its source and whatever session it cites. It MAY enter its source in a
heard list, as any decoded frame does. Nor does a relay repeat one: BEACON
is not among the types that are relayed (§10.10.4).

> **Why not liveness:** a station in a session sends no datagram
> (§30.15.2), so a BEACON bearing the peer's callsign comes from a peer
> whose side of the session is already gone, or from somebody else. Let
> through, a peer that lost the session and went on chatting every
> 30 s would hold the other end connected for as long as it chatted,
> answering other callers busy. In the reference before the rule, a
> BEACON in the peer's callsign moved the liveness clock, and so did a
> stranger's BEACON that cited the live session identifier.

### 30.15.4 A station that does not implement this section

A version-1 station from before this section decodes a datagram like
any BEACON, and the reference's behaviour is pinned by test: it raises
no host event and transmits nothing, and it enters the sender in its
heard list. A station of the revision that defined kinds 0x00 to 0x02
only, and not 0x03, cannot send kind 0x03; receiving one, it delivers
it with its number to a host that asked for datagrams, as it delivers
every kind (§30.15.3), and to nobody otherwise. Two things about a
station from before this section cannot be changed from here:

- it refreshes peer liveness from a BEACON bearing its session peer's
  callsign, as §30.8 stood then;
- one that relays repeats a BEACON whose ExtPath names it, as that
  station relayed every frame type. A conforming datagram carries no
  path, and a conforming receiver drops a BEACON that has one, so a
  relayed BEACON is delivered nowhere.

### 30.15.5 Reserved for later revisions

Each of these is refused by the receiver rules above, so that a later
use of it is invisible to a station of this revision and not
misdelivered by it:

- **A destination other than `ALL`** (empty, `CQ`, a callsign, a group
  name) and **a Session other than 0**.
- **FlagAuth.** No suite is negotiated for a datagram, so a receiver
  cannot find a trailer's length from a session (§10.5.2). A datagram
  bearing FlagAuth MUST therefore name its suite, and whatever
  identifies its key, in its own extension block; `ExtAuthSuiteSelect`
  (0x83) is critical, so a station without the suite drops the frame
  on that as well as on the flag. Nothing in the payload sits at its
  tail, so a trailer after the content is not in the way of the kind
  octet or of the content.
- **Anything that changes what the content means** — a fragment
  number, a sequence number, compression — MUST be a new kind value or
  a critical extension, never an optional one: a station of this
  revision ignores an optional extension and delivers the content as
  it stands.
- **ExtPath.** Routing datagrams is not defined.

---

# 40 Test vectors

The encoded frames and octet decompositions below are produced by the
deterministic generator `vectors/main.go` in this repository, which calls the
public API of the reference implementation (`github.com/joltcan/sterna/wire`,
`.../phy`, `.../phy/ofdm`) — so every frame byte here is the implementation's,
not a re-implementation's. Run `go run ./vectors` from the module root to
regenerate them; the explanatory prose around each vector is maintained by
hand. The vectors are normative: an independent implementation MUST encode the
listed inputs to byte-identical frames and MUST decode the listed frames to
the listed fields. Each has been machine-verified to survive a decode/re-encode
round trip byte-exactly.

All vectors are protocol version 1. All multi-octet integers are big endian.

## 40.1 Frame vectors

Every frame starts with the frozen four-octet prefix (§10.1) — Type
(octet 0), Version (octet 1), Length (octets 2..3, uint16 big endian,
counting the whole PDU including the header). A receiver that does not
recognise the Version MUST NOT act on the frame but MUST be able to skip it
using Length alone.

### 40.1.1 ID frame

Station identification, cleartext, unconditional. `Src` is `"N0CALL"`;
`Dst` is empty (an ID does not have to be directed at anyone), which is
encoded as a zero destination length. Session is 0 and no flags are set.

Encoded frame, 17 octets:

```
0000  01 01 00 11 00 00 00 00  00 06 00 4e 30 43 41 4c
0010  4c
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `01` | Type | 0x01 ID (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 11` | Length | 17 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `00` | Flags | 0x00 (none set) |
| 5 | `00 00 00 00` | Session | 0x00000000 |
| 9 | `06` | Src length | 6 |
| 10 | `00` | Dst length | 0 |
| 11 | `4E 30 43 41 4C 4C` | Src | "N0CALL" |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0xBA1E`.

### 40.1.2 CONNECT with extensions (TLVs)

A connection request from `"N0CALL-7"` to `"W1AW"`, session identifier
`0x01020304`, carrying two extensions: VERSIONS (`0x01`) with the single
version octet `01`, and NONCE (`0x04`) with the eight octets
`01 02 03 04 05 06 07 08`. The encoder sets `FlagExt` (0x40) itself
whenever extensions are present; a frame whose flags have `FlagExt` set
carries a two-octet extension-block length immediately after the
addressing fields, then the TLVs. A TLV type with the high bit set is
critical: a receiver that does not implement it MUST refuse the frame.

Encoded frame, 38 octets:

```
0000  02 01 00 26 40 01 02 03  04 08 04 4e 30 43 41 4c
0010  4c 2d 37 57 31 41 57 00  0d 01 01 01 04 08 01 02
0020  03 04 05 06 07 08
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `02` | Type | 0x02 CONNECT (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 26` | Length | 38 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `40` | Flags | 0x40 (EXT) |
| 5 | `01 02 03 04` | Session | 0x01020304 |
| 9 | `08` | Src length | 8 |
| 10 | `04` | Dst length | 4 |
| 11 | `4E 30 43 41 4C 4C 2D 37` | Src | "N0CALL-7" |
| 19 | `57 31 41 57` | Dst | "W1AW" |
| 23 | `00 0D` | Ext block length | 13 octets |
| 25 | `01` | Ext[0] type | 0x01 VERSIONS (non-critical) |
| 26 | `01` | Ext[0] length | 1 |
| 27 | `01` | Ext[0] value | 01 |
| 28 | `04` | Ext[1] type | 0x04 NONCE (non-critical) |
| 29 | `08` | Ext[1] length | 8 |
| 30 | `01 02 03 04 05 06 07 08` | Ext[1] value | 01 02 03 04 05 06 07 08 |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0xF259`.

### 40.1.3 DATA with acknowledgement fields

A session (unaddressed) frame: DATA carries no callsigns — the session
identifier names the link — so octets 9..12 are `Seq` and `Ack` instead
of the callsign length pair. `Seq` numbers this frame; `Ack` cumulatively
acknowledges everything up to and including it (§10.9), which lets an
acknowledgement ride along on data flowing the other way. Here `Seq` = 7,
`Ack` = 3, and the payload is the ASCII text `"Hello via sterna"`. No flag
is set, ANSWERER (0x02) included: this frame is from the station that sent
the session's CONNECT (§30.3). The same frame from the station that
answered would have flags `0x02`; §40.1.7 is a session frame from that end.

Encoded frame, 29 octets:

```
0000  04 01 00 1d 00 01 02 03  04 00 07 00 03 48 65 6c
0010  6c 6f 20 76 69 61 20 73  74 65 72 6e 61
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `04` | Type | 0x04 DATA (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 1D` | Length | 29 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `00` | Flags | 0x00 (none set) |
| 5 | `01 02 03 04` | Session | 0x01020304 |
| 9 | `00 07` | Seq | 7 |
| 11 | `00 03` | Ack | 3 (cumulative, inclusive: 1–3 all acknowledged; §10.9) |
| 13 | `48 65 6C 6C 6F 20 76 69 61 20 73 74 65 72 6E 61` | Payload | 16 octets ("Hello via sterna") |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0x942B`.

### 40.1.4 ACK with advisory flags set

The flags octet is split by nibble: the high nibble is critical (an
unrecognised set bit there MUST cause rejection), the low nibble is
advisory (unrecognised bits MUST be ignored, and a v1 decoder drops
advisory bits it does not know rather than carrying them). This ACK sets
two of the advisory bits defined in v1: HAS-DATA (0x08, the sender has traffic
queued and wants the channel) and POLL (0x04, a prompt reply is
expected), giving flags `0x0C`. The third, ANSWERER (0x02), is clear:
this ACK is from the station that sent the session's CONNECT (§30.3). On an ACK HAS-DATA and POLL are advisory
information only: version 1 acts on POLL solely when it rides a DATA
frame (§30.5.3), so this ACK draws no reply.

Encoded frame, 13 octets:

```
0000  05 01 00 0d 0c 01 02 03  04 00 00 00 08
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `05` | Type | 0x05 ACK (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 0D` | Length | 13 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `0C` | Flags | 0x0c (HAS-DATA|POLL) |
| 5 | `01 02 03 04` | Session | 0x01020304 |
| 9 | `00 00` | Seq | 0 |
| 11 | `00 08` | Ack | 8 (cumulative, inclusive: 1–8 all acknowledged; §10.9) |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0xB742`.

### 40.1.5 CONNACK carrying a reason code

CONNACK, DISC, DISCACK and NAK carry a one-octet reason immediately
after the addressing fields. This CONNACK refuses the connection with
reason `0x01` (busy). CONNACK is an addressed frame, so it carries
callsigns; note the reason octet sits after them.

Encoded frame, 24 octets:

```
0000  03 01 00 18 00 01 02 03  04 04 08 57 31 41 57 4e
0010  30 43 41 4c 4c 2d 37 01
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `03` | Type | 0x03 CONNACK (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 18` | Length | 24 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `00` | Flags | 0x00 (none set) |
| 5 | `01 02 03 04` | Session | 0x01020304 |
| 9 | `04` | Src length | 4 |
| 10 | `08` | Dst length | 8 |
| 11 | `57 31 41 57` | Src | "W1AW" |
| 15 | `4E 30 43 41 4C 4C 2D 37` | Dst | "N0CALL-7" |
| 23 | `01` | Reason | 0x01 (busy) |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0x74B8`.

### 40.1.6 BEACON carrying an unconnected datagram

An unconnected datagram (§30.15) from `"N0CALL"`: a BEACON addressed to
the broadcast name `ALL`, Session 0, no flags and no extensions. The
payload is one kind octet, `0x02` (application-defined octets), and then
the content, here the two ASCII octets `"hi"`. The frame layer does not
know the split: the table below shows the payload as the three octets
it carries.

Encoded frame, 23 octets:

```
0000  09 01 00 17 00 00 00 00  00 06 03 4e 30 43 41 4c
0010  4c 41 4c 4c 02 68 69
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `09` | Type | 0x09 BEACON (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 17` | Length | 23 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `00` | Flags | 0x00 (none set) |
| 5 | `00 00 00 00` | Session | 0x00000000 |
| 9 | `06` | Src length | 6 |
| 10 | `03` | Dst length | 3 |
| 11 | `4E 30 43 41 4C 4C` | Src | "N0CALL" |
| 17 | `41 4C 4C` | Dst | "ALL" |
| 20 | `02 68 69` | Payload | 3 octets |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0x5959`.

### 40.1.7 SREJ with its bitmap padded

A selective reject (§10.9.2, §30.5.5), from the station that answered the
session's CONNECT: a session frame from that end has ANSWERER (0x02) set,
and one from the calling end has it clear, as the DATA frame of §40.1.3
does (§30.3). The receiver has everything up to
and including 5, is missing 6, and holds 7 and 8 above the hole. `Ack` = 5
and the payload is the bitmap, which starts at sequence number 6, least
significant bit first: bit 0 set (6 is missing), bits 1 and 2 clear (7 and
8 have arrived). The bitmap ends at the highest frame held, 8, and the
five bits left in its octet are padding, sent as **ones**: the octet is
`0xF9`, not `0x01`. `Seq` is unused on a SREJ and sent as 0.

Encoded frame, 14 octets:

```
0000  0b 01 00 0e 02 01 02 03  04 00 00 00 05 f9
```

| Offset | Octets | Field | Value |
|-------:|--------|-------|-------|
| 0 | `0B` | Type | 0x0b SREJ (frozen position) |
| 1 | `01` | Version | 1 (frozen position) |
| 2 | `00 0E` | Length | 14 octets, whole PDU incl. header (frozen position, big endian) |
| 4 | `02` | Flags | 0x02 (ANSWERER) |
| 5 | `01 02 03 04` | Session | 0x01020304 |
| 9 | `00 00` | Seq | 0 |
| 11 | `00 05` | Ack | 5 (cumulative: everything up to and including 5 is acknowledged) |
| 13 | `F9` | Payload | 1 octets |

CRC-16/CCITT-FALSE over this PDU (a checking aid, §10.14 — not part of the PDU, and not transmitted by the sterna-OFDM waveform, §20.8.9): `0x3C54`.

## 40.2 CRC-16 worked examples

The checksum everywhere in sterna is CRC-16/CCITT-FALSE: polynomial 0x1021,
initial value 0xFFFF, no input or output reflection, no final XOR. The frame
layer (`wire.CRC16`) and the physical layer (`phy.CRC16`) expose the same
function; this generator computes every value below through both and aborts
if they ever disagree.

| Input | Octets | CRC-16 |
|-------|--------|-------:|
| empty input | — | `0xFFFF` |
| `"123456789"` (the standard check string) | `31 32 33 34 35 36 37 38 39` | `0x29B1` |
| `"A"` | `41` | `0xB915` |
| 32 zero octets (one FEC block payload) | (32 octets) | `0xF14C` |
| the encoded ID frame of section 40.1.1 | (17 octets) | `0xBA1E` |

The check value for `"123456789"` MUST come out to `0x29B1`; that single
value distinguishes CCITT-FALSE from every commonly confused CRC-16 variant
(XMODEM, KERMIT, X-25, AUG-CCITT). The intermediate state after each input
byte of the check string, for debugging a fresh implementation:

| Prefix consumed | CRC so far |
|-----------------|-----------:|
| `1` | `0xC782` |
| `12` | `0x3DBA` |
| `123` | `0x5BCE` |
| `1234` | `0x5349` |
| `12345` | `0x4560` |
| `123456` | `0x2EF4` |
| `1234567` | `0x7718` |
| `12345678` | `0xA12B` |
| `123456789` | `0x29B1` |

## 40.3 FEC vectors

**Not producible from the public API — deliberately flagged rather than
faked.** The OFDM block FEC (rate-1/2 K=7 convolutional code with polynomials
0o171/0o133, optional puncturing to 3/4, one CRC-16 per 32-octet block, the
frame interleaver, and the transmit scrambler) is implemented entirely in
unexported functions of `sterna/phy/ofdm` (`encodeBlock`, `convEncode`,
`puncture`, `scramble`). The only exported path through them is
`Waveform.Modulate`, whose output is PCM audio after IFFT, clipping and
scaling — floating-point arithmetic whose low bits are not guaranteed
identical across architectures (Go may or may not fuse multiply-adds), so a
byte-exact PCM vector would falsely fail correct implementations. Publishing
a bit-exact vector produced by re-implementing the encoder in this generator
would violate the rule that every byte here comes from the reference
implementation, so none is published. (The known-answer vectors of §20.10
do cover these primitives. They were first verified by independently
re-implementing the transmit arithmetic against the reference source, and
are now machine-checked against the reference implementation itself by
`phy/ofdm/specvectors_test.go`, an in-package test that reaches the
unexported primitives and also holds the tables of §40.3.1 and §40.3.2 to
the code — see Appendix B, Q19.)

For byte-exact FEC conformance vectors, the implementation SHOULD export,
or provide in a small vectors/conformance subpackage:

- `EncodeBlock(payload []byte, rate34 bool) []uint8` — the coded on-air
  bits for one 32-octet block (payload + CRC-16 + 6 tail bits, convolved,
  punctured);
- `Scramble(bits []uint8, seed uint16)` — the 15-bit LFSR transmit
  scrambler — together with the fixed seeds the modulator uses;
- the frame interleaver's write/read geometry, or a function producing the
  post-interleave bit grid for a given mode, profile and payload.

What the exported surface does pin down, and which an implementation can be
checked against today, are the structural constants below. Sample and
carrier counts are exact integers; durations and frequencies are those
integers divided by the fixed 48000 S/s sample rate (or the 46.875 Hz
carrier spacing), so they too are platform-independent.

### 40.3.1 Mode ladder and per-frame capacity (dataport profile)

Payload capacity is per frame at the default payload sizing (frames near one
second). "PCM samples" is the exact sample count at 48000 S/s that
`Modulate` produces for a 32-octet payload (one FEC block); the sample
count is integer-derived and platform-independent even though the sample
values are not.

| Mode | Bits/cell | Rate | Blocks/frame | Max payload (octets) | PCM samples (32-octet payload) | Duration |
|------|----------:|------|-------------:|---------------------:|------------------------------:|---------:|
| BPSK-1/2 | 1 | 1/2 | 3 | 96 | 19176 | 399.5ms |
| QPSK-1/2 | 2 | 1/2 | 6 | 192 | 11868 | 247.25ms |
| QPSK-3/4 | 2 | 3/4 | 10 | 320 | 9780 | 203.75ms |
| QAM16-1/2 | 4 | 1/2 | 13 | 416 | 8736 | 182ms |
| QAM16-3/4 | 4 | 3/4 | 20 | 640 | 7692 | 160.25ms |
| QAM64-1/2 | 6 | 1/2 | 20 | 640 | 7692 | 160.25ms |
| QAM64-3/4 | 6 | 3/4 | 31 | 992 | 6648 | 138.5ms |
| QAM256-3/4 | 8 | 3/4 | 40 | 1280 | 6648 | 138.5ms |

### 40.3.2 Carrier profiles

From the exported `Profile` accessors. Carrier spacing is 48000/1024 =
46.875 Hz; the occupied and top frequencies below are exact multiples of it.
The occupied width is `OccupiedHz`'s, from the lowest carrier centre to the
highest: one spacing narrower than the band of §20.4.1, which extends half
a spacing beyond each outer centre (Appendix B, Q7).

| Profile | Bins (lo..hi) | Carriers | Occupied width | Top frequency | Bandwidth class |
|---------|---------------|---------:|---------------:|--------------:|-----------------|
| anyradio | 22..57 | 36 | 1640.6 Hz | 2671.9 Hz | NARROW |
| dataport | 8..57 | 50 | 2296.9 Hz | 2671.9 Hz | NARROW |
| dataport-wide | 8..106 | 99 | 4593.8 Hz | 4968.8 Hz | WIDE |

The sample rate is fixed: `Waveform.SampleRate()` returns 48000.

---

# 50 The host interface

sterna is driven over TCP by the same plain-text dialect existing
soundcard modems use (the VARA FM TNC dialect): commands on port 8300,
session payload on port 8301 as a raw, unframed byte stream. The
authoritative description is the document **"The host interface"**
(`docs/TNC.md` in the sterna source tree), which is maintained alongside
the code; this chapter deliberately does not duplicate it, because two
normative copies would drift.

What this specification has to say about it:

* **The host interface is a local matter.** Nothing in it is required to
  interoperate on the air. A second implementation MAY expose the same
  dialect (so that Winlink Express, Pat, BPQ32 and VarAC can drive it
  unmodified), a different interface, or none at all; Appendix A lists it only as
  explicitly not required.
* Where the dialect surfaces protocol facts, the protocol chapters
  govern, not the dialect: the `NARROW`/`WIDE` bandwidth token reported
  in `CONNECTED` and `CQFRAME` names the carrier profile this station
  actually transmits (§20.4.1, §30.11); `CQFRAME` identifies before
  calling (§30.7, §30.11); `DISCONNECT` is the orderly teardown of
  §30.10.1 and `ABORT` the abort of §30.10.2, which sends no DISC;
  `BUFFER` counts bytes accepted from the client but not yet
  acknowledged by the far end (§30.5).
* Three of the dialect's rules exist to protect parties beyond the local
  host, and any reimplementation of the dialect SHOULD keep them: what a
  host wrote in one session is transmitted in that session or discarded,
  never carried in the next, which may be with another station; strings
  that arrived from the air (callsigns, bandwidth tokens) are validated
  before being echoed into the line-oriented client protocol — the
  injection rationale of §10.12 and §30.11; and the modem never claims
  to be another mode (`VERSION` replies `VERSION sterna FM <version>`).
* The reference has an optional third listener, off unless asked for: a
  KISS port, which carries the data of standard KISS data frames between
  stations as datagrams of kind 0x03 (§30.15.1). It is no part of the
  dialect, it is bound by §30.15.2 whole, and no KISS parameter frame
  changes carrier sense, identification or the datagram bounds. What it
  carries is not AX.25 on the air, and a KISS host is written the content
  of a received datagram of that kind as the data of a KISS frame, escaped
  by KISS's own rule. `docs/TNC.md` describes it.
* The dialect adds six commands beyond the VARA vocabulary, all
  documented in `docs/TNC.md`: the queries `PATH` (the receive-path health
  report) and `HEARD` (a passive who-is-on-channel list); `PROBE`,
  `PROBERESPOND` and `PROBEBUDGET`, which drive the channel-sounding probe
  of §30.13; and `DATAGRAM`, which sends and reports the unconnected
  datagrams of §30.15. A datagram's content is the one thing from the air
  that reaches the client as another station wrote it, and it does so only
  as a base64 token, to a client that asked for it.

---

# Appendix A. Interoperability checklist

The minimum a second implementation must do to work a sterna station on
the air. Every item is a compressed pointer into the chapters; the
chapters govern where this list is loose. "Work" here means: call or be
called by an unmodified reference station, move data both ways reliably,
and close the link cleanly.

## A.1 Physical layer (chapter 20)

1. Transmit sterna-OFDM bit-exactly per §20.8 — numerology of §20.3, the
   frozen invariants of §20.2, the four-symbol preamble of §20.8.3–20.8.4,
   the FEC and 32-octet block structure of §20.6, the interleaver and
   scrambler of §20.8.2, cyclic-extension ramps of §20.8.7. The burst
   payload is exactly one frame PDU with **no whole-PDU CRC appended**,
   and the PHY header's length field equals the PDU's Length (§20.8.9).
2. Use the same profile as the far station; both ends MUST share one
   (§20.4). The reference `sterna` command defaults to `anyradio`
   (§20.4.1); `dataport` is only the library constructor's default. A
   profile of your own, which no unmodified reference station can hear
   (§20.4.3), MUST still meet every constraint of §20.4.2, including
   `2 * nCar >= 64`: a narrower one transmits perfectly and is undecodable
   by everyone, its own loopback included.
3. Verify CRC-16/CCITT-FALSE against the check value:
   `CRC16("123456789") = 0x29B1` (§10.14, §40.2).
4. Separate batched bursts by a short silence (the reference leaves
   50 ms), decode batches spaced anywhere from 0 to 250 ms, and end every
   transmission with the channel returning to quiet (§20.8.8).
5. On receive, meet all six MUSTs of §20.9.1 — in particular: deliver
   only frames whose header CRC and every block CRC verified, and
   demodulate the mode the header names. That means implementing **all
   eight assigned modes on receive** (§20.7.2): the peer chooses its
   transmit mode per frame and may change it without notice (§30.9.1).
   On transmit, one pinned mode is enough — rate adaptation is OPTIONAL.
6. To be usable on real FM hardware, meet the SHOULDs of §20.9.1
   (±20 Hz carrier offset, ±1000 ppm clock, prompt re-arm after
   transmit). These are the measured channel, not decoration.

## A.2 Frame layer (chapter 10)

7. Encode and decode version-1 frames exactly per chapter 10; check
   byte-for-byte against the vectors of §40.1.
8. Honour the frozen invariant prefix: Type, Version, Length in octets
   0–3; skip (never act on) frames of an unknown Version using Length
   alone (§10.1, §10.4).
9. Meet all ten decoder requirements of §10.13, including: classify
   unknown types by range (§10.3), reject unknown critical flag bits and
   clear unknown advisory bits (§10.5), reject any Length/size
   disagreement, validate callsigns (§10.12), preserve unknown optional
   extensions (§10.10.2). Decode a frame bearing FlagAuth with the flag
   kept and every trailing octet in the payload, and never act on one:
   version 1 selects no suite to read the trailer with (§10.5.2).
10. Never emit: a PDU over 8192 octets, a type or flag bit you do not
    implement, callsigns on session frames, or an invalid identifier
    (§10.2, §10.5, §10.8.2, §10.12).

## A.3 Link layer (chapter 30)

As the called station:

11. Answer or refuse every CONNECT addressed to you — silent only in the
    cases §30.4.3 lists, one of them that the airtime you allow for such
    answers is spent, and do have such bounds — using the decision procedure of §30.4.3: the REQUIRED
    crossed-call tiebreak (the call whose CONNECT's Src is lower octet
    by octet after upper-casing ASCII letters alone, §10.12, wins), the
    teardown rule, the numbered rules with the restarted-peer rule of
    §30.4.4 (ask the peer with CONNACK `retry later` before giving a
    session up, never in a frame citing the session; in a session, answer
    such a question with a DISC citing the call), and the refusal of the degenerate CONNECTs (no source callsign: drop it;
    Session 0: refuse with `protocol error`). When accepting or refusing,
    identify at the calling rung — in the CONNACK's transmission, ahead
    of it, where you can (§30.4.3, §30.7). Cite the CONNECT's own
    session identifier in every CONNACK, a refusal included, and Session
    0 in the identification sent with a refusal: nothing sent for a
    stranger's call may carry a session identifier you hold (§30.4.2).
12. Adopt the caller's session identifier and cite it in the accepting
    CONNACK; accept session frames only for the current session
    identifier, and only with the other end's mark: send every session
    frame with FlagAnswerer set if you answered the session's CONNECT
    and clear if you sent it, and ignore one that bears your own
    (§30.3); treat session identifier 0 as "no session"; accept a
    frame addressed to nobody or to a broadcast destination only on ID,
    BEACON and CQ — never answer a CONNECT to `CQ` or `ALL` (§30.3,
    §30.4.2).
13. Answer every DATA frame carrying FlagPoll with exactly one ACK or
    SREJ, and never answer a DATA frame without it (§30.5.3).

As the calling station:

14. Identify ahead of the first CONNECT of a call, at the calling rung —
    in the same transmission where you can (§30.4.1, §30.7) — and again
    with the last CONNECT of the retry budget, or once on the way out
    when a call ends after a CONNECT sent without one, the first
    included (§30.7); choose
    a cryptographically random non-zero session identifier (§30.3);
    never call one of your own callsigns (§30.4.2).
15. Treat any non-zero CONNACK reason but `retry later` as a final
    refusal — never retry a refused call (§30.4.2, §30.4.5); on `retry
    later` wait again and send the next CONNECT (§30.4.4). Ignore a CONNACK, accepting or
    refusing, that cites another session than the one you proposed, and
    let the wait for the answer run on past it (§30.4.2).

Data transfer, both roles:

16. Sequence numbers start at 1 per direction, are 16-bit, wrap, and are
    compared only in serial-number (half-space) arithmetic (§10.9,
    §30.5.1). That arithmetic orders only numbers less than 32768 apart:
    never compare an acknowledgement with the number of a frame you have
    not transmitted, however short the submission (§30.5.1). A
    retransmission is never renumbered (§30.5.7).
17. Ack is cumulative and **inclusive**: everything up to and including
    Ack has arrived (§10.9, §30.5.4). Keep the highest DATA sequence
    number you have actually transmitted in the session, and ignore
    whole — no frame confirmed, no reply to a poll taken from it, nothing
    remembered, the session left up — any ACK or SREJ whose Ack is
    serially above it. If you use the Ack piggybacked on DATA, the same
    for a DATA frame, its payload undelivered and its poll unanswered,
    and forget a remembered one before your own numbers have moved 32768
    past it, at each new group most simply (§30.5.4).
18. SREJ: bitmap starts at Ack+1, bit k = sequence Ack+1+k, octet k/8
    bit k%8 **LSB-first**, set = missing, clear = received; pad the last
    octet with **ones**, so that no bit is clear for a frame you do not
    hold (§40.1.7); read the
    bitmap only as far as the poll being answered, and not at all when
    Ack is above that poll (a trimmed group; poll − Ack wraps there)
    (§10.9.2, §30.5.5). With no frames held out of
    order, answer a poll with ACK, never with a SREJ whose bitmap is
    empty (§30.5.5).
19. Carry FlagPoll on the last frame of each group actually transmitted,
    and FlagHasData on the others; a sender that trims a group MUST move
    the poll to the new last frame (§30.5.3).
20. Deliver payload to the host in order, exactly once; hold
    out-of-order frames at least a sender's window deep (§30.5.6); accept
    any DATA payload up to the frame service's limit, whatever chunk size
    you send yourself (§30.5.2).
21. Delay a random interval before every retransmission; the randomness
    is REQUIRED, its distribution is guidance, and the reference's keeps the
    two ends of a session apart and is spent listening (§30.5.7). Fill in
    the Ack field of a retransmitted DATA frame again; never its Seq, and
    never under another Session than it was first sent in (§30.5.7,
    §30.4.4).
22. Take only a reply that confirms a frame of the group for its answer
    (§30.5.7). Tear the session down — no teardown frame, only the best-effort
    identification of §30.7 — when the retry budget is exhausted or a
    transmission fails after sequence numbers were assigned (§30.5.8).

Housekeeping:

23. Identify in cleartext at least every 10 minutes while active — in
    the transmission that finds the interval lapsed, not after it — and
    on every other occasion §30.7 lists, among them before every CQ and
    at the end of every session, by both stations, whether or not it
    ended in a teardown; the ceiling is REQUIRED and MUST NOT be
    disableable. Out of a session too: whatever you transmit, repeats and
    probes included, is followed by an identification within the interval,
    and one the channel held back stays owed (§30.7).
24. Keep a peer-liveness backstop floored at your real identification
    rate, its clock started when the session opens and never carried
    over from an earlier one; only a frame citing the session refreshes
    it, never one that only bears the peer's callsign, and a CONNECTED
    station's identification cites the session (§30.7, §30.8).
25. Wait for a clear channel before every transmission you originate;
    only genuine immediate answers (an accepting CONNACK, or an ACK/SREJ
    to a poll, with any ID sharing its transmission) may skip carrier
    sense (§30.6). Read the channel as busy while you hold no
    current measurement of it: before the first, after your own
    transmission until you have measured audio received since you could
    hear again, and when your receiver has stopped producing them (§30.6).
26. To disconnect: send DISC citing the session, wait for the DISCACK as
    for the reply to a one-frame group, identify (if the peer's DISC
    crossed yours, the identification that goes with your DISCACK is
    that one), and drop the session whether or not the DISCACK arrived.
    When adapting, every frame of a teardown goes at the calling rung
    (§30.10.1, §30.7).
27. On DISC: identify and reply DISCACK — the identification first, in
    the same transmission where you can, and when adapting both at the
    calling rung — and drop the session; retain the last-closed session
    identifier and re-answer a repeated DISC for it, identifying ahead
    of the DISCACK as before (§30.10.1, §30.7).
28. A received BEACON opens no session, changes no state, refreshes no
    liveness clock and draws no transmission, a relay's included
    (§10.10.4). Hand one to a host only
    when the host has asked for datagrams and every rule of §30.15.3
    holds — destination `ALL`, a source that is a station and not your
    own, Session 0, FlagAuth clear, no ExtPath, a kind octet and 1 to 423
    content octets — and then with its kind number, whatever that is.
    Through an interface with no field for the number, such as a KISS
    port, hand over only kinds defined as the data of that interface's
    frames, which in this revision is kind 0x03 alone (§30.15.3).

## A.4 Explicitly not required

* The host interface (chapter 50) — a local matter.
* Rate adaptation (§30.9) — OPTIONAL; a pinned transmit mode
  interoperates. If you do adapt, the calling-rung rule of §30.4.1,
  with its extensions to teardown in §30.10.1 and to identification in
  §30.7, is normative.
* Generating NAK, MODE or any extension TLV, or sending or answering the
  PING/PONG probe (§30.13) — but you must tolerate them as chapter 10
  directs.
* Sending datagrams, or handing received ones to a host (§30.15). A
  station that sends one is bound by §30.15.2 whole: identification,
  carrier sense, the content cap and a rate bound its host cannot lift.
* Routing (ExtPath, §10.10.4, §30.5.9) — neither relaying nor answering
  by a route. A station that does not implement ExtPath MUST NOT act on a
  routed frame as though it understood it, and refuses a routed CONNECT,
  saying so with `ReasonUnsupportedCritical` (§10.10.2, §10.10.4). A station
  that does implement it acts on no routed frame, of any type, that has not
  completed its route. One that relays is bound by all of §10.10.4: only the
  types listed there, never a frame it originated, and an airtime bound no
  setting removes.
* Matching the reference's timers, window, retry budget, chunk size or
  controller constants — all [guidance] (§30.12).

---

# Appendix B. Open questions for the maintainer

Every place where the reference implementation was ambiguous,
self-contradictory, or looser than its own comments claim. In each case
this specification records what the code *does* (while this document is a
draft the code is normative, §1) and flags the question rather than
guessing. Independent implementers
should handle these points defensively; future revisions should close
them. Items are also flagged inline at the cited sections.

## Frame layer

**Q1 — Type range 0x40–0x7F (§10.3).** The code's range commentary never
mentions this range, but `Handling()` classifies everything below 0xC0 as
reject-and-report and the encoder refuses to emit it. Spec'd as
reserved-reject. Confirm the intent and update the code commentary.

**Q2 — Cumulative-ack wording (§10.9). Closed** (d8b858a). The doc comment
in `wire/frame.go` said Ack "acknowledges everything below it", while
`internal/arq/session.go` (`applyAck`) implements and documents
*inclusive* — up to and including Ack, with the SREJ bitmap starting at
Ack+1. The wire comment now reads "Ack is cumulative and inclusive", as
this specification does.

**Q3 — FlagAuth trailer is not frame-delimited (§10.5.2).** The flag is
defined and decoded, but nothing in `wire/` delimits a trailer: `Decode`
leaves trailer octets at the end of the payload. Spec'd as delimited by the
selected authentication suite, not by the frame layer. Confirm before
any auth suite ships. **Closed in part:** what a station without the suite
does with such a frame is no longer open. It drops the frame whole
(§10.5.2); the reference used to act on it and deliver the trailer as
payload.

**Q4 — MaxPDU on receive (§10.2). Closed** (d8b858a). `Encode` enforced
8192 and no receive-path code checked it, though the constant's comment
states receiver-facing intent ("a rejection rather than an allocation").
`Decode` now rejects a frame longer than MaxPDU before any field is
copied out, so the receiver rule of §10.2 is the code's.

**Q5 — Encoder would emit FlagReserved (§10.5). Closed** (e1b81ce).
`knownFlags` includes 0x10, so `Encode` emitted it while `Decode` rejected
it. `Encode` now refuses it too, and §10.5 says so.

**Q6 — Minor tidy-ups (§10.1, §10.10.3). Partly closed** (e1b81ce). The
wire package doc said "Four fields" for the invariant prefix but listed
three fields (four octets); it now reads "Three fields, four octets".
Extension 0x83's optional-form base 0x03 is still absent from the
assigned extension list in `wire/`; §10.10.3 lists it as reserved.

**Q22 — Refusals have no on-air vehicle, and the session layer did not
check critical extensions (§10.3, §10.10.2, §30.13). Partly closed.** The
wire layer's contract says unknown critical types and extensions are
refused "telling the sender why", and its decoder keeps the rejection
reasons distinguishable for exactly that purpose — but v1 has no frame to
carry such a refusal outside CONNECT → CONNACK, and `internal/arq` at
first did not call `UnknownCriticalExtensions` at all: a CONNECT carrying an
unknown critical extension was accepted and the extension ignored,
contradicting the wire package's own documented contract. That half is
now closed: the session layer
calls `UnknownCriticalExtensions` on every CONNECT it would otherwise accept
(§30.4.3) and refuses an unimplemented critical extension with a CONNACK
bearing `ReasonUnsupportedCritical`, and drops any other frame for it that
carries one, as §10.10.2 directs. Giving
OTHER refusals a vehicle — a future authentication/NAK suite — before any
critical extension or 0x80–0xBF type is assigned remains future work.

**Q23 — 0x20 (former FlagMore) is retired (§10.5).** The bit is no longer
defined: the decoder rejects it as an unknown critical bit, no encoder sets it,
and there is no fragmentation or reassembly mechanism. A future fragmentation
scheme must claim a bit afresh and define its semantics before any sender uses
it, or
retire it.

**Q24 — Extension value formats are mostly unspecified (§10.10.3).**
ExtNonce (≥ 8 octets) has a stated constraint, ExtVersions an implied
layout (one octet per version, from the §40.1.2 vector), and ExtPath a full
specification (§10.10.4), because the reference emits it. The other
assigned extensions have meanings but no widths, layouts or validity
rules, and one of them, ExtCapability, is emitted all the same (Q26). Pin
each value format before first use; until then any emitted extension is
vector-copying rather than implementation from text.

**Q26 — The probe exchange's layout is unspecified (§10.3.1, §10.10.3,
§30.13).** The reference emits PING and PONG, each carrying an
ExtCapability (0x0B) extension whose value — a payload version, 1, in
octet 0, then flag and measurement fields — is defined only in
`internal/probe`. That breaks §10.10.3's rule that a value format is
specified before any sender emits it. The extension is optional and
answering is opt-in, so an independent station loses nothing on the air by
ignoring both frames, but it cannot send or answer a probe from this
document. Specify the layout here before the probe exchange is offered as
something a second implementation can take part in.

## Physical layer

**Q7 — Occupied-bandwidth convention (§20.4.1).** `Profile.OccupiedHz()`
returns `(carHi−carLo)·46.875` = 2296.875 Hz for `dataport`, while
comments in `ofdm.go`/`profile.go` say 2343.75/2343.8 Hz (one extra
spacing). The spec sidesteps by stating carrier-centre ranges and
defining the band as centres ± half a spacing. Pick one convention.

**Q8 — Stale wide-profile comment (§20.4.2). Closed** (7742dca). The
`pilotStride` comment in `ofdm.go` claimed "16 pilots and 90 data" for the
wide profile, from before the move from carHi 113; it now gives the 15
pilots and 84 data cells that `wideCarHi = 106` makes.

**Q9 — Stale receive-chain comment (§20.9.2). Closed** (e1b81ce). The
order-of-operations header in `rx.go` listed an "envelope/AM" step and
referenced `am.go`, which no longer exists and had no counterpart in
`decodeBurst`; the step is gone from the list. The receive chain of
§20.9.2 was specified from the code path throughout.

**Q10 — Zero-length frames (§20.8.4).** Closed. `Modulate` now refuses a
0-byte payload, returning an error rather than spending airtime on a burst
every receiver rejects; the transmit prohibition and the receiver-discard rule
are both met.

**Q11 — TX/RX size asymmetry (§20.7.3).** Closed. The transmitter now builds
up to 4095 octets (128 blocks, the last part-used) via an octet ceiling — the
same 4095 the header expresses and the receiver accepts — so the asymmetry is
gone.

**Q12 — txPeak = 13000 (§20.8.7). Closed** (9ba4393). Per its own comment
a simulator-headroom artifact (≈ −8 dBFS); the comment now records it as
confirmed to be exactly that and not a safety limit. Recorded as the
reference value, non-normative.

**Q13 — Batch gap (§20.8.8). Closed.** Fused-batch decoding (e0b69f8)
made the gap pure airtime: TestFramesInOneKeyUpNeedAlmostNoGap decodes
all four frames of a keyed transmission, in order, at every gap from
250 ms down to none, at three modes spanning the ladder. The sender
leaves 50 ms; receivers MUST decode anywhere from 0 to 250 ms. That test's
frames last under a second, and on 2026-10-06 full-size frames stepped
down the ladder were found to lose the later frames of four (from the
second, at BPSK-1/2) under about 10 ms, to the reference receiver's floor
tracker rather than its scan (§20.9.2 item 1). Fixed, and pinned at
QPSK-1/2 and BPSK-1/2 by TestFullSizeFramesStepDownBackToBack; a burst whose
header is lost no longer costs the bursts after it either
(TestALostHeaderCostsOnlyItsOwnFrame). The question stays closed.

**Q14 — Per-block repair is future work (§20.6.3), found in assembly.**
The physical-layer draft justified per-block CRC reporting on the ground
that the ARQ "asks for individual blocks rather than whole frames"; the
v1 ARQ selective repeat operates on whole frames (§30.5.5), and
`internal/arq/session.go` calls soft combining across retransmissions
"future work" that the block structure is "kept friendly to". The
assembled text was softened to match the code. Decide whether block-level
repair is v2 work and keep the per-block reporting SHOULD in the
meantime.

## Link layer

**Q15 — CONNACK matching (§30.4.2). Partly closed.** The accepting case is
now tightened: a reason-normal CONNACK whose Session is not the proposed one
is ignored. A refusal now cites the proposed session as well (2026-12-28):
it used to carry the refuser's own current identifier, which told any
caller the session it had been refused for. The caller ignores a refusal
that cites anything else, as it does an acceptance. Src is still unchecked,
consistent with the protocol's deliberate absence of authentication.

**Q16 — Simultaneous cross-connect now has a deterministic tiebreak (§30.4).**
Two stations calling each other at the same moment resolve it without a coin
flip: on hearing the peer's crossing CONNECT while still connecting, each
compares the Src of its own CONNECT with the Src of the crossing one, octet by
octet after upper-casing ASCII letters and nothing else (§10.12), and the
lower one's call wins — the winner ignores the crossing call and waits
for the answer it is owed, the loser abandons its own call and answers. No
negotiation, no extra frame, no dependence on timing. Now normative and
REQUIRED of all implementations (§30.4.3), the direction of the fold included:
folding to lower case orders `[`, `\`, `]`, `^`, `_` and `` ` `` differently
against letters.

**Q17 — Reassembly buffer (§30.5.6). Closed.** The reference now bounds the
buffer at eight windows (32 frames at the default window), drops a frame beyond
that for retransmission, and clears it at every session boundary.

**Q18 — Piggybacked Ack (§30.5.4). Closed.** The reference now consumes it:
it tracks the highest peer Ack seen since the group began and confirms the
group from it when the group's own ACK is lost. Still MUST-populate /
MAY-consume — it is an optimisation. A consumer MUST ignore a DATA frame whose Ack
cites a sequence number it has not transmitted, as it must an ACK or a SREJ,
and forget a remembered Ack before it is out of range (§30.5.4).

**Q25 — Degenerate CONNECTs (§30.4.3). Closed.** Both are now refused before
the accepting path: a Session-0 CONNECT with a CONNACK bearing
`ReasonProtocolError` (a zero identifier could never match a session frame),
and a CONNECT with no source callsign dropped silently (its CONNACK would be
addressed to nobody, and there is no station to refuse to). No conforming
caller emits either; the spec now requires both be rejected.

**Q27 — Datagram kinds 0 and 1 are held, not defined (§30.15.1).** The
one other open design for unconnected frames this project knows of, the
`DATAGRAM` proposal in vardeFM's issue #26, numbers its types 0 (AX.25),
1 (AX.25 with 8-byte addresses) and 2 (unformatted). Kind 0x02 here is
that unformatted type. What the two AX.25 forms are, octet for octet, has
not been established, so 0x00 and 0x01 are reserved and never sent. The
stage that added the reference's KISS port did not need them: that port
carries what a KISS host wrote without knowing it to be AX.25, so it has
a kind of its own, 0x03. Kinds 0x00 and 0x01 stay held until the two
forms are established with the other project, and are then defined
here or released. Two things follow, and are open with them. A KISS
port of this revision hands its host kind 0x03 only, so a kind defined
later as an AX.25 frame reaches the KISS hosts of stations of that
later revision and of no earlier one (§30.15.3 is worded so that they
may hand it over); until every station that matters has moved, a
sender that wants its KISS frames read sends 0x03. And kind 0x03 is a
number the other project's proposal does not have: if the registry is
shared, it is this project's to propose there or to move before a
release carries it.

## Test vectors

**Q19 — Byte-exact FEC vectors are unreachable from the exported surface
(§40.3).** `encodeBlock`, `convEncode`, `puncture` and `scramble` are
unexported; the only public path, `Waveform.Modulate`, emits post-IFFT
floating-point-derived PCM whose exact samples are architecture-sensitive
(FMA fusing), so a PCM hash would falsely fail correct implementations.
The generator therefore publishes none. The §20.10 known-answer vectors
cover the same primitives. They were first verified by independent
re-implementation of the transmit arithmetic against the source, and are now
machine-checked against the code by `phy/ofdm/specvectors_test.go`, which
runs inside the package. That keeps this document and the code from drifting
apart, but does not close this question: an independent implementation
still has no exported function to check itself against. Recommended: export `EncodeBlock(payload, rate34)`,
`Scramble(bits, seed)`, the modulator's fixed seeds (0x2ACE fill, 0x7A5F
grid, 0x1B3D header) and the interleaver geometry, so the vectors can be
machine-generated.

**Q20 — `carriesReason` is unexported (§40.1).** The vector generator
hardcodes the four reason-carrying types (CONNACK, DISC, DISCACK, NAK)
and validates every decomposition against `wire.Decode`, so drift aborts
generation rather than printing a wrong table. Consider exporting the
set, or documenting it as frozen.

## Editorial

**Q21 — No chapter yet covers station operations.** The
carrier-sense/p-persistence mechanism invoked by §30.6 and the audio
level calibration procedure invoked by §20.8.7 exist only in the
reference implementation; drafts referred to a "station chapter" and an
"operations chapter" that do not yet exist. A future chapter should
specify at least the carrier-sense obligations; chapter numbering leaves
room (§3).
