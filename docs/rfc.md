# RFC: An Open, High-Speed Data Modem for FM Radios

**Status:** Draft for community feedback — nothing is frozen, that's the point
**Working name:** TBD (suggestions welcome)
**License plan:** Apache-2.0 (code), CC-BY-4.0 (protocol specification)
**Contact:** f@mekk.com

---

## 1. Problem

Fast amateur data over ordinary FM radios is a solved problem — but only by one closed program. VARA FM moves 12–25 kbps through the audio ports of unmodified VHF/UHF transceivers and has become load-bearing infrastructure for Winlink gateways, EmComm nets, and VarAC. It is closed-source, Windows-only (Wine elsewhere), pay-to-unlock (the free tier is limited to 566 bps), and its waveform is unpublished.

The open alternatives on FM top out an order of magnitude lower: Dire Wolf at 9600 bps G3RUH, NinoTNC/IL2P at 19200 bps single-carrier FSK without adaptive rates, M17 packet at ~5 kbps. On HF, Rhizomatica's Mercury (May 2026) now provides an excellent open VARA-HF-class modem — but it is architecturally an 8 kHz SSB-audio design and does not address FM at all. Zero Retries 0236 (Jan 2026) described what a modern open VHF/UHF data mode should look like and observed that nobody is building it.

This project proposes to build it.

## 2. Goals

1. **VARA-FM-class performance through ordinary FM rigs' audio ports** — mic/speaker jacks and 6-pin mini-DIN data ports, standard sound interfaces (DigiRig, SignaLink, etc.), no special hardware.
2. **Drop-in client compatibility.** The modem is a daemon exposing the de-facto VARA TNC-over-TCP dialect (command port 8300, data port 8301). Winlink Express, Pat, BPQ32, and VarAC contain no modem code and drive VARA purely through this socket — they should connect to this modem unchanged. (Mercury has already proven this approach on HF.)
3. **Fully published protocol.** Complete air-interface spec: waveform, FEC, sync sequences, scramblers, framing, ARQ timing, test vectors — everything VARA's spec deliberately omits. Anyone may build a compatible implementation, including commercially.
4. **Free and permissively licensed.** Apache-2.0. No feature gates, no license keys.
5. **Portable.** Single static binary per platform: Linux (x86/ARM, Raspberry Pi first-class), Windows (gateway sysops live there), macOS; Android via NDK later.
6. **Honest engineering.** Published, reproducible benchmarks against VARA FM NARROW/WIDE, IL2P 9600, and packet on identical hardware — from the first working version, even when we lose.

### Non-goals

- **No VARA waveform interoperability.** We clone the *socket dialect* (documented, legal), not the on-air waveform (undocumented, and cloning it would just re-implement 2017 with extra steps). This modem talks to itself over the air, to everything else over TCP.
- **No new HF waveform for now.** Mercury and ardopcf serve open HF; fragmenting that space helps no one. An HF profile (reusing established open low-SNR modes) may come after FM is stable, framed as complementary.
- **No encryption in the core.** See §6.

## 3. Technical approach

**PHY.** OFDM through the FM audio channel, built from proven open components (the aicodix modem family — polar codes with CRC-aided list decoding, soft-decision demappers up to high-order QAM, Schmidl & Cox synchronization, pilot-based tracking; ISC-licensed, and its waveform relatives already demonstrably survive real FM audio paths, including voice repeaters). The numerology is purpose-designed for FM ARQ rather than reused from HF/file-transfer designs:

- 48 kHz sample rate; carrier spacing in the 25–50 Hz class (20–40 ms symbols — FM delay spread is microseconds, so cyclic prefix cost is ~1–2%; Doppler margin covers mobile operation).
- Short sync/metadata overhead (≤ ~100 ms) and a short control-frame class (~150–250 ms ACKs), sized against real rig TX/RX turnaround (~100–150 ms on typical VHF transceivers).
- **Block-structured FEC:** each data frame carries multiple independently-CRC'd short polar blocks (N=1024–4096), enabling true selective repeat, per-block soft combining (memory-ARQ), and decode that overlaps reception — no multi-second all-or-nothing codewords in the ACK path.
- **Bandwidth-scalable family, one numerology:** a ~2.4 kHz **narrow profile** (mic path; fits 12.5 kHz channels; the worldwide interop-mandatory default) and ~6/~8 kHz **wide profiles** (flat data port; 25 kHz channels; regional opt-in). Wide profiles are how WIDE-class rates are reached honestly; narrow targets VARA-FM-NARROW-class rates first.

**Realistic performance targets, stated plainly:** the FM audio chain's distortion floor (~25–30 dB EVM through real radios) — not Shannon — caps the constellation. We target roughly 5–10 kbps net in the 2.4 kHz narrow profile and WIDE-class (~20–25 kbps) in the 8 kHz profile, with measured results published as we get them. Claims beyond that await bench data.

**Adaptive rate control.** Per-carrier SNR/MER measured continuously from pilots; initial rate seeded from connect-frame measurements (capped mid-ladder, per direction); an outer loop driven by first-try frame-error feedback converges the rest. The rate controller also clamps to the *measured distortion floor* — a link that measures 30 dB SNR through a clipping mic path still won't be offered QAM1024.

**Auto-calibration as a headline feature.** One-click drive-level/deviation calibration (stepped tone sweep with per-step MER feedback from the far end or local loopback), continuous per-carrier MER diagnostics, and level meters in a web status UI. Setup friction, not throughput, is what actually loses users.

**ARQ/session.** Selective-repeat with per-block soft combining; fixed, published frame timings; short-session optimization (minimal handshake round trips, short early frames) so a 400-byte formal/EmComm message completes in seconds; continuous-TX capped (default a few seconds) to respect rig thermal and timeout limits; listen-before-talk with p-persistent backoff and fast (<100 ms) hybrid carrier sense on shared channels.

**Compression.** Content-aware zstd on the stream, automatically bypassing already-compressed payloads (Winlink B2F traffic arrives pre-compressed; we don't pretend to improve it). Any trained dictionaries are versioned, hashed, published artifacts of the spec, referenced by ID on the wire with dictionary-less fallback — nothing on air is undecodable by third parties.

**Broadcast/beacon plane.** Connectionless one-to-many frames (bulletins, "traffic pending" alerts, situational broadcasts) with timestamps and per-station sequence numbers (replay protection), off until configured, rate-limited, always identified.

## 4. Host interface and ecosystem manners

- VARA TNC dialect on 8300/8301 (localhost-bound by default), plus KISS for the broadcast plane. Commands, responses, and busy-notice semantics verified against Winlink Express, Pat, VarAC, and BPQ32 from milestone zero.
- **Anti-impersonation policy:** this modem never identifies as VARA. Distinct mode name in every human- and machine-visible place, a VERSION response that is parser-compatible but unambiguous, and documentation telling sysops never to list nodes as "VARA FM." The dialect is a compatibility shim, not a disguise.
- Gateway reality: RMS Trimode is closed and Winlink-team-gated; the realistic first deployments are symmetric — two stations running this modem: point-to-point Winlink/EmComm drills, BPQ/packet inter-node links (LinBPQ driver config shipped), Pat-based gateways. We ship a "pair kit": Pi image + Windows installer + a ~$60 interface bill of materials.
- Unattended operation is a first-class milestone: watchdog/auto-restart, USB-audio-loss recovery, remote web status, A/B updates with rollback, and a wire-format backward-compatibility promise (control frames live forever in a frozen baseline mode, so a v0.9 hilltop node still talks to v2).

## 5. Regulatory posture: legal by default, everywhere

- **Automatic station ID, non-bypassable in the amateur profile:** cleartext callsign in a dedicated, never-scrambled, most-robust-mode ID frame at session start, at least every 10 minutes, at disconnect, and in every beacon — satisfying the strictest common denominator (FCC 97.119, German AFuV §11, Swedish PTSFS 2025:1 27 §, and similar).
- **Narrow profile default** fits 12.5 kHz channel plans (IARU Region 1 VHF) and US 2 m emission limits; wide profiles are regional opt-ins (recommended on 70 cm in the US). Multicarrier design keeps per-carrier symbol rates far below remaining US VHF symbol-rate limits. Region preset files encode band-plan specifics.
- **Everything on the air is publicly documented** — waveform, scramblers, dictionaries — satisfying published-protocol rules (e.g. FCC 97.309) and the spirit of ITU RR 25.2A.

## 6. Security and authentication — without encryption

The core binary contains **no content-encryption code at all**. What it does contain:

- **Optional Ed25519 signatures** (authentication without obscuring content — legal on amateur bands everywhere): sign beacons and session setup so a gateway's identity can be verified and spoofed-callsign traffic detected. ~100 ms of airtime per signature at narrow-profile rates.
- **Session integrity:** random session nonces in the connect exchange and short integrity tags on control frames, so ACK spoofing and session hijacking require more than a recording and a sound card. (VARA's cleartext session codes stop accidents, not adversaries.)
- An RFC-style Security Considerations chapter in the spec, with the threat model stated.

Operators of *licensed non-amateur services* (government-assigned frequencies, where traffic protection is normal) can use a **separately built and separately named plugin/edition** that layers payload encryption above compression. It is a different artifact, not a hidden toggle — the amateur build's capabilities are unambiguous by construction.

## 7. Roadmap

- **v0.1 (weeks, not months):** daemon speaking the VARA dialect end-to-end with Pat; one fixed narrow-profile mode; stop-and-wait ARQ; CAT/serial PTT; a message passed over audio loopback, then over two real FM radios. Public repo, CI, and an FM channel simulator from day 0 — you can contribute without owning a radio.
- **v0.2:** FM-optimized numerology, block FEC, selective repeat + soft combining, auto-calibration, adaptive ladder; first published benchmarks vs VARA FM / IL2P / packet.
- **v0.3:** Spec v1 with test vectors, signatures, broadcast plane, unattended-ops kit, Windows installer + Pi image.
- **v0.4:** Wide profiles (data-port, 25 kHz), LinBPQ gateway integration.
- **Later:** HF profile (existing open low-SNR modes), Android, embedded targets.

## 8. What we're asking you

1. Where is this analysis wrong? Especially: the FM audio-path assumptions, the throughput targets, and the choice to speak the VARA dialect rather than KISS-only.
2. Rig reality check: what TX/RX turnaround, data-port frequency response, and deviation behavior do *your* radios exhibit? We're building a public matrix.
3. Would you run this between two of your own stations (EmComm pair, packet link, node backhaul)? What would stop you?
4. Sysops: what would it take to add an *additional* open mode alongside an existing VARA FM install — and what would make you refuse?
5. Adjacent projects (Mercury, ardopcf, TARPN/IP400, Dire Wolf, M17): where should we cooperate, share test vectors, or divide the problem instead of overlapping?
6. Name suggestions. Seriously.

*A detailed research dossier behind this proposal — VARA's documented internals, source-level reviews of Mercury v2 and the aicodix modem, regulatory analysis, and the full design-review findings — is available on request and will ship in the project repository.*
