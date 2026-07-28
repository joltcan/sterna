# An Open Alternative to VARA — Research & Feasibility Report

*Research date: 2026-07-21/22. Sources: official VARA specification (Rev 2.0.0, 2018), EA5HVK's VARA TNC-commands PDF, Pat-Vara and BPQ32 documentation/source, Winlink N5TW benchmark study (2020), Rhizomatica Mercury source and announcement, ardopcf repository, codec2/FreeDV documentation and ESP32-S3 benchmarks, PTS/SSA correspondence coverage (hamnews.se), ITU RR Article 25, plus a survey of the three codebases already in this folder. Claims below were adversarially verified (3-vote) where marked; a few are flagged as lower-confidence or first-party.*

---

## 1. TL;DR

- VARA's waveform is only partially documented: the official 2018 spec gives the OFDM structure and ARQ frame timing but deliberately omits turbo-code polynomials, interleavers, sync sequences, and constellation mappings. A clean-room *interoperable* reimplementation is not possible from public documentation — which is precisely why none exists.
- The TNC-over-TCP interface, however, is fully documented and trivially clonable (plain-text commands on port 8300, data on 8301). Winlink Express, Pat, and BPQ32 contain **zero modem code** — any daemon that speaks this socket dialect inherits the entire client ecosystem.
- **The project you describe substantially exists since May 2026: Rhizomatica's Mercury v2** (GPL-3.0, C). It uses FreeDV/codec2 data modes as the PHY, does SNR + delivery-feedback adaptive rate control, and deliberately exposes a VARA-compatible TCP interface on 8300/8301 so Pat/VarAC/BPQ32/Winlink connect unchanged. Rhizomatica self-reports near-parity with VARA at good SNR and superiority at poor SNR (unverified, no independent benchmark yet).
- The realistic strategic choice is therefore: **(a) join/extend Mercury**, or **(b) build a new modem whose differentiator is a higher throughput ceiling** (Mercury's FreeDV ladder has only 3 payload modes and tops out far below VARA's ~7–8.5 kbps), plus modern compression, optional encryption, and embedded/portable targets. The aicodix OFDM modem already sitting in this folder (ISC-licensed, polar codes, up to QAM4096 ≈ 16 kb/s in 2400 Hz) is a credible high-rate PHY core for option (b) — or as contributed high-rate modes for option (a).
- Encryption: verified — the Swedish regulator PTS stated in writing (2015, reply to SSA) that encrypted amateur transmissions are permitted in Sweden as long as the transmitting station is identifiable (callsign readable without special keys). ITU RR 25.2A only restricts *international* amateur traffic. Design consequence: encrypt payloads only, keep callsigns/link-control in clear, per-session toggle, off by default.
- Pure Python cannot do this PHY in real time on small hardware; pure Go is marginal for the hot loops. The proven pattern is a **C (or Rust) DSP core + Python/Go control daemon**. codec2's track record shows OFDM modem DSP running real-time on STM32F4 and (with SIMD work) ESP32-S3 — so "runs on anything down to a radio" is achievable if the low-SNR modes use codec2-class waveforms; high-QAM polar-list modes will remain RPi-class and up.

---

## 2. How VARA actually works

### 2.1 VARA HF physical layer (official spec Rev 2.0.0, April 2018 — verified 3-0)

- **OFDM, 52 carriers, 42 baud per carrier.** Symbol = 24 ms total: 2.6 ms cyclic prefix + 21.33 ms FFT block. Fits a standard 2.4 kHz SSB channel.
- **Modulation ladder:** differential PSK for speed levels 1–8 (no equalizer needed), QAM for levels 9–11 (requires equalization).
- **FEC: turbo codes** (not LDPC), at varying redundancy → **11 speed levels, 60–7536 bps net** as specified in 2018. Current VARA HF v4.x binaries are community-reported at ~7050 bps (2.3 kHz) and ~8489 bps ("Tactical" 2750 Hz) — the 4.x waveform changes and the 500/2750 Hz modes are *undocumented*. (Speed-range scoping verified 2-1; treat v4.x numbers as community-reported.)
- What the spec **omits** (verified 3-0): turbo polynomials, interleavers, constellation mappings, sync sequences, tone frequencies, ARQ timing details, and the entire host command set. The spec is a brochure, not an implementable standard.

### 2.2 ARQ and speed negotiation — "how VARA handles signal ratios" (verified 3-0)

- **Fixed-length frames:** a DATA frame is 196 OFDM symbols = **5225 ms**; an ACK is 2×31 parallel **48-tone FSK** symbols = **842 ms**. Fixed timing makes turnaround predictable and keying simple.
- **The receiver drives rate adaptation via ACK type:** ACK1 = received; ACK2 = received, *speed up*; ACK3 = received, *speed down*; NACK = failed. So the "signal ratio investigation" you asked about is mostly implicit: the receiving modem measures its own decode quality/SNR and simply tells the sender which way to move on the 11-level ladder on every frame exchange. Per-session ACK codes prevent a third station's frames from being mistaken for valid ACKs.
- The modem also reports an `SN` (S/N ratio) value over the TCP command port, which clients like VarAC display. Robust ACK/NACK signaling uses FSK precisely so control survives at SNRs where the OFDM payload would not.

### 2.3 VARA FM (reverse-engineered, themodernham.com series — single-source, medium confidence)

- Different waveform from VARA HF entirely. The connection-request frame is a **39-byte OFDM-modulated frame** carrying source/destination callsigns.
- Frames are scrambled with **Visual Basic 6's built-in linear congruential RNG**: the Level-0 connect frame uses a fixed seed of 43; data frames seed the LCG from a CRC of the callsigns. The author of that series built code that can generate and decode interoperable VARA FM connection frames — proof that the waveform is reverse-engineerable with effort, and an amusing confirmation that VARA is VB6 all the way down.

### 2.4 Compression (verified 3-0; reference code is in this folder)

- Host-selectable: `COMPRESSION OFF | TEXT | FILES`. TEXT = **Huffman coding** — on-air `HE3\r` frames with `HE0\r` plain-bytes fallback, fully reverse-engineered in [VaraHuffmanNet](VaraHuffmanNet/README.md) (cloned here). FILES-mode algorithm remains unspecified.
- Context that matters: Winlink payloads are already B2F/LZHUF-compressed at the application layer, so modem-level compression gains little *for Winlink*. It matters for VarAC-style chat, files, and any non-Winlink client. A zstd-with-dictionary scheme will beat per-message Huffman easily (VARA's Huffman even retransmits full code tables per message).

### 2.5 The TNC-over-TCP interface — the part worth copying exactly (verified 3-0)

- **Command port 8300, data port 8301** (second instance: 8302/8303). Plain-text ("Telnet-style") commands.
- Command set (from EA5HVK's own TNC-commands PDF + Pat-Vara source + BPQ32 docs): `MYCALL`, `LISTEN ON/OFF`, `CONNECT a b`, `DISCONNECT`, `ABORT`, `PUBLIC ON`, `COMPRESSION OFF/TEXT/FILES`, `BW500/BW2300/BW2750`, `VERSION`, `CWID` (HF only). The modem emits `CONNECTED`, `DISCONNECTED`, `BUFFER n`, `SN`, `BITRATE`, and **`PTT ON`/`PTT OFF`** notifications that the host forwards to rig control (i.e., VARA does not key the radio itself; the client does).
- **Pat drives VARA through the MIT-licensed Go driver [n8jja/Pat-Vara](https://github.com/n8jja/Pat-Vara)** (pure client, no DSP); BPQ32 defines VARA as an external TNC (`ADDR 127.0.0.1 8300`). Consequence, verified: *any* open modem that replicates this socket dialect gets Winlink Express, Pat, BPQ32, and VarAC support with zero client changes.

---

## 3. Why there is no open implementation

1. **Deliberate information asymmetry.** Proprietary shareware (~€/$ license unlocks full speed); the published spec omits everything needed for interoperability (verified 3-0). The only source code EA5HVK ever published is the Huffman routine — as VB6-in-a-PDF on mega.nz.
2. **The engineering bar is real.** A competitive HF modem needs OFDM sync/equalization that survives multipath and Doppler, near-Shannon FEC, tight ARQ timing, and years of on-air tuning. Hobbyist attempts stall; the handful of funded/organized efforts (codec2, Mercury, ardopcf) are exactly the ones that shipped.
3. **The pain was tolerable.** VARA runs under Wine (incl. RPi via Box86), so Linux users limp along, which drained urgency — a recurring community complaint (see marxy.org "Is VarAC legal? Is it even desirable?" and the RM-11831 debate about unpublished protocols on air).
4. **This just changed:** Mercury v2 (May 2026) is, functionally, the open VARA — see §5.

---

## 4. Benchmarks: where VARA stands (N5TW "Take Three", Nov 2020 — verified 3-0)

Winlink Development Team study on a Teensy-based IONOS Watterson-model channel simulator:

- **HF:** PACTOR 4 outperformed everything over the realistic SNR range; VARA HF 2300 beat PACTOR 3 above ~17 dB SNR and edged PACTOR 4 at 30 dB. 2020-era ARDOP/WINMOR managed a small fraction of VARA/PACTOR throughput and frequently dropped connections in low-SNR multipath; VARA and PACTOR never dropped one.
- **VHF:** VARA FM was so much faster than AX.25/FX.25 1200-baud packet that results needed a log scale. AX.25 died below +1 dB SNR; FX.25 (FEC) worked to −1 dB.
- **Caveats:** simulator (not on-air), SCS helped tune the simulator (mild pro-PACTOR bias), predates VARA 4.x *and* ardopcf's 2024–25 Memory-ARQ/16QAM improvements. Treat as directional, not current.

---

## 5. The open landscape today

| Project | License / language | PHY | Host interface | State |
|---|---|---|---|---|
| **Mercury v2** (Rhizomatica/HERMES) | GPL-3.0, C | FreeDV datac1/3/4 payload, datac13 control | **VARA-compatible TCP 8300/8301** | Released May 2026, active |
| **ardopcf** (pflarue fork of ARDOP) | MIT, C | ARDOP multi-mode (500–2000 Hz), Memory-ARQ, 16QAM fixes | ARDOP host protocol (TCP), supported by Pat/BPQ | Active into July 2026 |
| **FreeDATA** (DJ2LS) | GPL-3.0, Python+Vue | codec2 datac modes | REST API (not a VARA-style TNC) | Alpha, active, v0.17.8 (Oct 2025) |
| **codec2 / FreeDV raw data modes** (David Rowe) | LGPL-2.1, C | OFDM datac0/1/3/4/13; FSK_LDPC; 700D works to −2 dB SNR | library API | Mature, embedded-proven |
| **aicodix/modem** (cloned here) | **ISC (permissive)**, C++17 | 2400 Hz OFDM, 320 carriers, polar list-32 FEC, BPSK→QAM4096, **~0.7–16 kb/s** | none — file/pipe CLI | PHY complete; no ARQ/TNC/adaptive layer |

Key verified facts:

- **Mercury v2 already implements your exact architecture** (verified 3-0 in source, not just README): `DEFAULT_ARQ_PORT 8300`; command parser handling `MYCALL/LISTEN/CONNECT/BUFFER/SN/BITRATE` and accepting VARA `BW2300/BW2750` tokens and no-op `COMPRESSION` commands; docs state channel-busy notices copy "VARA's exact wording so existing VARA-compatible hosts act on them unchanged." Rate control combines an SNR EMA with first-try frame-error-rate damping (OLLA-style outer loop) and per-direction mode negotiation. David Rowe publicly endorsed its use of his data modes.
- **Mercury's weakness = your opportunity:** its payload ladder is **3 modes vs VARA's ~11–14 levels**, and its ceiling is the FreeDV datac ceiling — far below VARA's ~7.5–8.5 kbps, let alone aicodix's ~16 kb/s. Its performance claim vs VARA ("near parity at optimal SNR, better at poor SNR") is first-party with no published methodology (medium confidence).
- **ardopcf is the legally cleanest reusable ARQ+DSP codebase** (MIT with original authors' consent; ~503 commits; asks derivatives not to reuse the "ardop" name).
- **FreeDATA proves Python works at the application layer** (56.7% Python), but it is not a Winlink drop-in and is self-described alpha.

---

## 6. Legal: encryption, and FEC patents

### 6.1 Sweden (recovered from research journal; primary-source confirmation still recommended)

- **September 2015: PTS stated in a written reply to SSA** that encrypting the *content* of amateur transmissions is permitted in Sweden, **provided the transmitting station is identifiable** — callsign readable using generally available methods, no special key needed. Legal basis: neither LEK (Electronic Communications Act) nor PTSFS regulations contain any prohibition. (The old Televerket B90 encryption ban was dropped as "unnecessary" during the PTS transition.)
- **ITU RR 25.2A** (WRC-03 wording) prohibits obscuring meaning only for transmissions **between amateur stations of different countries**. PTS advises following ITU RR for transmissions likely to be heard abroad — which on HF is essentially always. On VHF/UHF FM (your VARA FM use case) domestic-only traffic is realistic.
- Nearly everywhere else it's prohibited (US: FCC reaffirmed 2013; Australia: banned except satellite/remote-control/emergency-service carve-outs). As of 2015 Sweden appeared to be the only country whose regulator had *explicitly* declared it permitted.
- **Design consequences:** (1) callsigns, link-control frames, and IDs always in clear; (2) encryption is a per-session, explicitly-enabled option, off by default; (3) the protocol must be *fully published* regardless — an open spec is what distinguishes "encrypted" from "obscure," and it's also the moral high ground vs VARA.

### 6.2 FEC patents — all clear

- **LDPC:** foundational patents (Gallager, 1960s) long expired — that's exactly why DVB-S2, Wi-Fi, and 5G adopted it.
- **Turbo codes:** the Berrou/France Télécom patents expired around 2013.
- **Polar codes:** Arıkan published without patenting the base construction (aicodix's polar implementation is ISC-licensed working code).
- **PACTOR 2/3/4** is blocked by *closed documentation*, not patents; its US legality issue was the FCC symbol-rate rule, fixed January 8, 2024. No patent barrier exists for any FEC family you'd want.

---

## 7. Feasibility: platforms and languages

### 7.1 Language reality check

- **Pure Python PHY: no.** numpy can FFT in real time on a Pi, but soft-decision demapping + LDPC/turbo/polar-list decoding + tight PTT timing in Python is not viable on small hardware (FreeDATA's answer was: Python app, C modem via libcodec2 — the DSP is not Python).
- **Pure Go PHY: marginal.** Go is excellent for the daemon (Pat itself is Go; Pat-Vara is Go), GC pauses are mostly tamed, but you'd be writing and maintaining your own SIMD-friendly DSP with none of the existing codebases reusable (they're all C/C++).
- **Proven pattern: C core + high-level control.** Every successful open project does this: codec2 (C, runs on STM32F4 — the SM1000 does 700D/700E/1600 mod/demod in real time), Mercury (C on top of vendored FreeDV), ardopcf (C). A Rust core is a defensible modern alternative if starting DSP from scratch, at the cost of reusing less.

**Recommendation:** C/C++ DSP core (reused, not rewritten) behind a small C ABI; daemon in **Go** (single static binary per platform, trivially cross-compiled, same language as Pat's ecosystem) or Python (faster iteration, heavier deployment). Go daemon + C core is the sweet spot for "runs on any modern platform."

### 7.2 Platform matrix

| Platform | Verdict | Evidence |
|---|---|---|
| Desktop (Linux/mac/Win) | Trivial | all existing projects |
| Raspberry Pi (Zero 2 → 5) | Easy for codec2-class modes; aicodix high-QAM modes need Pi-4-class CPU (polar list-32 at N=65536 is the hotspot) | aicodix Makefile ships ARMv7/A72 targets; Mercury targets Pi-class HERMES gateways |
| Android | Feasible: NDK-compiled core + daemon; or Termux. Pat already runs on Android/Termux | standard NDK practice |
| **STM32F4/H7** | **Proven** for codec2 OFDM modes (SM1000 device) | codec2 README (verified) |
| **ESP32-S3** | Feasible for codec2-class OFDM: the modem was ported using ESP-DSP SIMD (upstreamed as codec2 PR #317). Requires FPU variants only (original ESP32/S3; **not** C3/S2/RP2040 — tested slower than real time). Hard wall: workloads needing >512 KB working set hit PSRAM bandwidth (~123 MMACS int8 SIMD); RADAE-class neural modems are out (≈80 MMAC/s + 1 MB weights per direction) | freedv.org ESP32-S3 benchmarks, TAPR DCC 2022 |
| Inside a radio | Same as above — this is literally Rhizomatica's HERMES deployment model (modem daemon on the transceiver's embedded computer) | Mercury/HERMES |

Practical consequence: define a **profile split** — *Profile A (robust/embedded)*: codec2-class OFDM modes, runs everywhere down to ESP32-S3/STM32; *Profile B (high-rate)*: high-QAM polar/LDPC modes (aicodix-class), RPi and up. Same ARQ, same TNC interface, negotiated per session like BW500/BW2300/BW2750 is today.

---

## 8. Recommended architecture

```
                    ┌─────────────────────────────────────────────┐
 pat / Winlink /    │                modem daemon (Go)            │
 BPQ32 / VarAC ────►│ TCP 8300 cmd / 8301 data (VARA dialect)     │
                    │ optional: ARDOP host protocol, KISS         │
                    ├─────────────────────────────────────────────┤
                    │ session layer: compression (zstd+dict) →    │
                    │ optional encryption (X25519 + ChaCha20-     │
                    │ Poly1305) → segmentation                    │
                    ├─────────────────────────────────────────────┤
                    │ ARQ: selective-repeat window, memory-ARQ    │
                    │ (soft-combine retransmissions), fixed frame │
                    │ timing, FSK/robust control frames,          │
                    │ per-session ACK codes                       │
                    ├─────────────────────────────────────────────┤
                    │ rate controller: per-carrier SNR + FER      │
                    │ outer loop (Mercury OLLA pattern), ladder   │
                    │ of ~10+ steps across Profile A+B waveforms  │
                    ├─────────────────────────────────────────────┤
                    │ C ABI boundary                              │
                    │ PHY core (C/C++): libcodec2 datac modes     │
                    │ (Profile A) + aicodix-derived OFDM/polar    │
                    │ high-QAM modes (Profile B)                  │
                    ├─────────────────────────────────────────────┤
                    │ audio I/O (portaudio/ALSA/Android AAudio),  │
                    │ PTT (CAT via hamlib / RTS-DTR / GPIO /      │
                    │ VOX), emits PTT ON/OFF for host-keyed rigs  │
                    └─────────────────────────────────────────────┘
```

Design decisions, with reasoning:

1. **Clone VARA's socket dialect, not its waveform.** The interface is documented, legal to implement, and Mercury has already proven clients accept a stranger speaking it. Add `SN`/`BITRATE` reporting so VarAC-style UIs show link quality.
2. **Don't reimplement VARA's waveform.** Public docs can't support it (verified), interop would make you a "VARA-compatible product" (explicitly not your goal), and it drags you into VB6-LCG archaeology. Define a *published* waveform instead.
3. **Two-profile rate ladder.** Low end: codec2 datac-class modes (proven to −2 dB SNR, embedded-capable). High end: aicodix-class OFDM (QAM64→QAM4096, polar list decoding) reaching ~16 kb/s in 2400 Hz — nearly 2× VARA's Tactical ceiling. This out-VARAs VARA at both ends, which neither Mercury nor ardopcf attempts.
4. **Rate control = Mercury's hybrid pattern + per-carrier SNR.** SNR EMA for coarse mode pick, first-try FER damping as outer loop. Add per-subcarrier SNR from pilots (aicodix's own TODO) so the controller sees frequency-selective fades, not just an average — that's how you get *better* than VARA's ACK1/2/3 ladder-walk, which only moves one step per exchange.
5. **ARQ: selective-repeat + memory-ARQ.** Fixed frame durations (predictable turnaround, like VARA's 5225/842 ms), robust control frames in an FSK/low-order mode, soft-combining of failed frames (ardopcf's Memory-ARQ showed large practical gains).
6. **Compression: zstd with trained dictionaries** (train on B2F/email/JSON corpora), automatic incompressible-payload bypass, `COMPRESSION` command kept for client compatibility. Optionally implement HE0/HE3 Huffman (code already in this folder) purely for measurement comparisons.
7. **Encryption: compress-then-encrypt, X25519 key agreement + ChaCha20-Poly1305** (fast without AES hardware — matters on ESP32/older ARM). Callsigns and link-control always cleartext; per-session opt-in flagged in the connect exchange; off by default. Publish the framing so it's "encrypted," never "obscure."
8. **License: MIT or Apache-2.0 for everything you write.** Compatible with ISC (aicodix) and LGPL (codec2-as-library). Note GPL boundary: lifting *code* from Mercury/FreeDATA makes you GPL; lifting *ideas* doesn't.

### What's reusable from this folder (surveyed in detail)

- **[modem/](modem/README.md)** (aicodix, ISC): complete 2400 Hz OFDM PHY — 320 carriers at 7.5 Hz spacing, rotating pilots, Schmidl & Cox sync, Theil-Sen sample-clock tracking, CRC-aided polar list-32 decoding, BPSK→QAM4096, soft demappers, base-40 callsign metadata frame. Missing: streaming library API (it's constructor-does-everything file/pipe CLI), per-carrier SNR (TODO), ARQ, PTT, audio I/O, runtime rate switching. Build needs sibling repos `aicodix/dsp` + `aicodix/code` (not vendored here).
- **[VaraHuffmanNet/](VaraHuffmanNet/README.md)** (MIT/CC-BY docs): HE0/HE3 format fully specified with a byte-exact test corpus; a Python/Go port is a few hundred dependency-free lines.
- **[Evolve/](Evolve/README.md)** (ours): keep the PTT abstraction (RTS/DTR), audio backend abstraction + loopback test harness, CLI/logging patterns; discard the 100-baud 2-FSK modem and stop-and-wait ARQ.

---

## 9. Strategic recommendation & roadmap

**First decision — relationship to Mercury.** Before writing code, evaluate Mercury v2 hands-on (build it, run Pat against it over an audio loopback, then RF). Then choose:

- **Path A — extend Mercury:** contribute a higher-rate mode family and finer rate ladder (their 3-mode granularity is the acknowledged gap), plus compression/encryption layers. Fastest route to on-air impact; cost: GPL-3 and someone else's architecture. Rhizomatica is funded, active, and shipped exactly your spec sheet two months ago — duplicating them without a differentiator would split a tiny ecosystem.
- **Path B — new modem ("hamlink v2"):** Go daemon + C core as in §8, differentiated on: throughput ceiling (~2× VARA Tactical via QAM high modes), per-carrier-SNR adaptive control, first-class VHF/UHF FM operation (the VARA FM niche Mercury doesn't target — huge in practice for Winlink gateways), zstd+dictionary compression, optional encryption (Sweden-legal), embedded Profile A, and a published spec from day one.

Path B's VHF/FM angle is genuinely open territory: nothing open currently touches VARA FM's performance on FM radios (AX.25/FX.25 are an order of magnitude slower, verified), and an FM channel is far friendlier DSP-wise than HF (no ionospheric multipath/Doppler to first order) — a 4800–25000 bps OFDM or single-carrier PSK mode through a 9600-baud radio port is a *much* easier first target than beating VARA HF on skywave. **Suggested sequence: ship the FM product first, then the HF profile.**

**Roadmap sketch (Path B):**
1. **M0 — TNC skeleton (weeks):** Go daemon speaking the VARA socket dialect end-to-end against Pat over a null/loopback "PHY"; PTT via hamlib/serial; prove a Winlink session completes. (Reuse Evolve scaffolding concepts.)
2. **M1 — FM PHY (1–2 months):** aicodix core refactored to a streaming lib (or first via stdin/stdout pipes — it already supports them) driving a 2400 Hz mode over an FM rig; stop-and-wait ARQ; measure vs VARA FM on the bench (two radios + attenuator, or the IONOS-style simulator).
3. **M2 — adaptive ARQ:** selective-repeat + memory-ARQ, per-carrier SNR (implement aicodix's TODO), FER outer loop, 10+ step ladder; `SN`/`BITRATE` reporting.
4. **M3 — session services:** zstd+dictionary compression, X25519/ChaCha20 opt-in encryption, published spec v1.
5. **M4 — HF profile:** integrate libcodec2 datac modes for the low-SNR end; wideband FM mode (Profile B QAM) for the high end; on-air HF testing.
6. **M5 — portability:** RPi images, Android build, ESP32-S3 Profile-A experiment.

**Open questions to resolve early** (carried over from verification): current-day independent benchmark of Mercury v2 vs VARA 4.x vs ardopcf; primary-source confirmation of the PTS position (write to PTS/SSA — the 2015 statement is reported via hamnews.se, not a published PTSFS rule); and whether VARA HF 4.x's waveform diverges enough from the 2018 spec to invalidate bench comparisons.

---

## Appendix: key sources

- Official VARA HF spec (Rev 2.0.0, 2018): https://sbcara.org/wp-content/uploads/2025/08/VARA-Specification.pdf
- VARA TNC commands PDF (EA5HVK, via Pat-Vara): https://github.com/n8jja/Pat-Vara
- BPQ32 VARA docs: https://www.cantab.net/users/john.wiseman/Documents/VARA.html
- N5TW performance study (Nov 2020): winlink.org "A Winlink Digital Mode Performance Comparison…"
- Mercury: https://github.com/Rhizomatica/mercury + Rhizomatica release announcement (May 2026)
- ardopcf: https://github.com/pflarue/ardop
- FreeDATA: https://github.com/DJ2LS/FreeDATA
- codec2/FreeDV data modes: https://github.com/drowe67/codec2 (README_freedv, README_data)
- ESP32-S3 DSP benchmarks: https://freedv.org/measuring-esp32-s3-performance-for-radae/ ; TAPR DCC 2022 paper (ezDV)
- VARA FM reverse engineering: https://themodernham.com/reverse-engineering-vara-fm-part-1-connection-request/
- Swedish PTS encryption position: hamnews.se (2015-09-12 and 2015-09-15 articles); ITU RR Art. 25 (WRC-03)
- Local: aicodix modem (ISC), VaraHuffmanNet (reverse-engineered HE0/HE3), Evolve/hamlink prototype

---

# Part II — FRO requirements & the Mercury decision (added 2026-07-22)

*Follow-up to Part I: Mercury v2 source-level architecture review (clone in `mercury/`), FRO operational-context research, and the reprioritization from the M-blankett discussion (Winlink/Pat client compatibility first, speed/compression nice-to-have, encryption low priority).*

## 10. FRO's actual operating picture (researched, cited)

- **FRO already runs Winlink operationally — with VARA — on non-amateur frequencies.** Per FRO's own write-up on winlink.org: FRO operates "non-amateur callsigns and frequencies as permitted by The Swedish Post and Telecom Authority in the same way as SHARES" (US federal HF program analogy is FRO's own). Two RMS stations reachable on **both HF and VHF/FM**, plus VHF digipeaters, running as a Winlink Hybrid Network with **Radio-Only** discipline plus peer-to-peer; **VarAC Broadcast** is used to alert stations to pending traffic. Source: https://winlink.org/content/fro_sweden_and_winlink
- **Two legal/operational regimes, one member base:** amateur bands are the training/recruitment substrate (SL0FRO, DMR FRONET+, 80 m nets); *tasked* traffic for Försvarsmakten/MCF(MSB)/länsstyrelser runs on Rakel, military systems, or FRO's own assigned HF/VHF channels — where encryption is a per-license matter, not an amateur-rules debate.
- **Regulation status (verified against full text):** the current instrument is **PTSFS 2025:1** (in force 17 March 2025). It contains **no encryption clause at all** (zero hits for "krypter"), mandates callsign ID at start/end of every contact and at short intervals during it (27 §), and defines amateur traffic as non-professional/personal-interest/non-profit — *that definition*, not encryption rules, is what keeps tasked authority traffic off the amateur bands. (This supersedes Part I's 2015-era sourcing — conclusion unchanged, legal basis now current.)
- **Doctrine:** formal message handling (M-blankett, precedence R/B/O, verbatim relay, kvittens) per Handbok Samband tradition; FRO trains Hemvärnet signalists and signalskydd personnel. Typical traffic = short structured text (a filled M-blankett ≈ 300–600 bytes).
- **Operator spread:** 15-year-old Signalungdom to veteran hams; courses days-to-a-week long. Set-and-forget behavior, auto-connect, broadcast/beacon modes matter more than tuning knobs. Unattended 24/7 RMS/gateway operation is an existing FRO reality.

**Requirements this adds to §8's architecture:**
1. **Dual profiles, switchable:** *Amateur profile* — plaintext, automatic callsign-ID injection satisfying PTSFS 27 § (digital ID frame qualifies as "på annat sätt"); *Assigned-frequency profile* — encryption permitted, non-amateur callsign formats, minimal metadata.
2. **HF and VHF/FM as first-class equals** — FRO's RMS already serve both; the FM side is where no open modem exists at all.
3. **Broadcast/beacon plane** (the VarAC-Broadcast pattern) for alerting and situational awareness, not just point-to-point ARQ.
4. **Short-message session efficiency as a headline metric:** seconds-to-deliver-a-400-byte-M-blankett at given SNR, not peak kbps. Design: first data block piggybacked in the connect exchange, rate ladder seeded from SNR measured on connect frames, short ACKs, optional connectionless fire-and-acknowledge for single-blankett exchanges.
5. **Compression reality check:** Winlink B2F payloads arrive pre-compressed (LZHUF) — modem compression must auto-bypass those (VARA's Huffman gains ~nothing there either). The big win is reserved for native/chat/broadcast traffic and any future FRO-native client: zstd with a dictionary trained on M-blankett/B2F corpora is ideal for 300-byte structured Swedish forms.
6. **Encryption demoted to a designed-in hook** (compress → encrypt → armor ordering documented), off by default; template-level crypto as mission-interim; **P2P routing** (no CMS transit) as standing practice for sensitive traffic — supported by Winlink Express and Pat today.

## 11. Mercury v2: source-level verdict (full review from `mercury/` clone)

**Direct answer: Mercury has no plugin system and is not flexible in the needed dimensions.** It is a well-engineered, actively developed, tightly-integrated monolith.

- **No PHY abstraction.** `generic_modem_t` embeds a `struct freedv *` directly (`modem/modem.h:33`); `freedv_*` calls appear at ~181 sites including throughout the ARQ layer, which reasons in FreeDV mode enums (`arq_fsm.c`). The "mode pool" is a hardcoded struct with named per-mode slots and ~8 hand-written switch/if sites to touch per new mode. Rhizomatica's own workflow for new waveforms is: fork the vendored codec2 (`modem/freedv/ofdm_mode.c`), add an enum, thread it through — that's how their custom DATAC15/16/17 and QAM16C2 modes were born.
- **Rate ladder compiled in:** 6 rungs, one `#define` SNR threshold per mode, hand-coded if-cascade in `select_best_mode()` (`arq_fsm.c:502-573`). The OLLA outer loop itself is clean and mode-agnostic (`arq_protocol.c:223`, targets 30% first-try FER) — worth imitating.
- **Compression: confirmed no-op** (`tcp_interfaces.c:311` — replies "OK" for VARA-client compatibility, does nothing). **Encryption: absent** (one dead `bool encryption;` field, never read).
- **VHF/FM: architecturally out of reach.** 8 kHz sample rate hardwired through modem, audio I/O, and ARQ airtime math; max RF bandwidth ≈ 2.1 kHz; max payload mode QAM16C2 ≈ 3100 bps with ~142 B/s ARQ goodput. A wide FM mode needs a different sample rate, a non-codec2 waveform, and new ARQ timing — months of work fighting the design's deepest assumption.
- **TNC dialect: complete and good** — MYCALL/LISTEN/CONNECT/BW/BUFFER/SN/BITRATE etc., async CONNECTED/PTT/BUSY/BITRATE responses, VARA's exact wording for busy notices (`docs/TNC.md`). Plus a KISS-based broadcast plane (port 8100, verified carrying Reticulum) and a WebSocket JSON GUI API.
- **Portability: real** — Windows (mingw + Inno installer), macOS universal, RPi4/5 tuned builds, ffaudio HAL (ALSA/Pulse/JACK/OSS/WASAPI/DSound/CoreAudio/AAudio), Hamlib or sBitx-SHM PTT. Android is latent (AAudio backend exists, no NDK target).
- **Health: excellent** — Unity unit tests, 5 libFuzzer fuzzers, Go integration harness with Watterson channel sim, rich design docs (ARQ.md, HARQ-FINDINGS.md, ARDOP-IDEAS.md). No CONTRIBUTING/plugin ABI; GPL-3 core; ARDC-sponsored.
- **Effort estimates for extending:** new high-rate PHY family = weeks-to-months, lands as invasive fork; transparent compression = days-to-weeks, upstream-friendly if negotiated; encryption = weeks, likely declined upstream on amateur-policy grounds; VHF-FM wide mode = months, research branch; Windows/RPi ports = already done.

## 12. Final recommendation: two tracks

**Track 1 — Pilot Mercury for HF, now.** For FRO's HF Winlink/P2P use it is usable today: open, VARA-dialect (Pat/Winlink Express/VarAC connect unchanged), actively maintained, runs on RPi-class gateways. Set up a bench pilot (two stations + Watterson sim in `mercury/tests/`), then on-air trials on FRO's assigned HF channels. Contribute where it's welcome: negotiated compression is the obvious upstream-friendly patch; small ladder/threshold tuning likewise. Do **not** attempt to push encryption or FM into Mercury upstream.

**Track 2 — Build the FM/secure modem (the actual project).** The open-source gap that matters most to FRO is exactly the part Mercury cannot cover: **VHF/UHF FM data at VARA-FM-class speeds**, with dual amateur/assigned profiles and short-message-optimized sessions. Architecture per §8, scoped to FM first: Go daemon speaking the VARA TNC dialect + aicodix-derived OFDM PHY at 48 kHz through FM rigs (ISC license, ~16 kb/s ceiling in 2400 Hz — and FM channels can carry wider modes than that), selective-repeat ARQ with connect-exchange data piggybacking, content-aware zstd, encryption hook for the assigned profile, broadcast/beacon frames. HF profile later (libcodec2 datac modes and/or on-air interop with Mercury — evaluate when Track 2 is stable on FM).

This keeps FRO inside the Winlink/Pat world the members know, gets an open HF modem into service immediately, and focuses new engineering where nothing open exists.

---

# Part III — Design review verdict & revised plan (added 2026-07-23)

*Five adversarial expert reviews (DSP, sustainability, adoption, regulatory, protocol/security) + three research reports (FM prior art, community venues, project-survival lessons). All five reviews: **go-with-changes**. This part supersedes conflicting details in Parts I–II.*

## 13. The gap is validated — and the clock is running

- **No open project delivers VARA-FM-class adaptive OFDM ARQ over ordinary FM rig audio.** The open field tops out an order of magnitude lower: Dire Wolf 9600 G3RUH, NinoTNC IL2P 19200, M17 packet ~4.7 kb/s net. NPR-70 (~500 kb/s) and qradiolink need dedicated hardware/SDRs — not the "use your existing rig" niche. VARA FM: WIDE = 13 levels to 25,210 bps via ~6 kHz flat data port; NARROW = 11 levels to ~12,750 bps via mic path; **free tier crippled to 566 bps** (an open modem competes with *that* for unlicensed users).
- **Zero Retries 0236 (Jan 2026)**: Steve Stroh published "What Would A New, More Advanced Amateur Radio VHF/UHF Data Mode Look Like?" — effectively this project's requirements doc — stating "no one / no group is working on" an open replacement. ZR 0247 warns of an audio-OFDM "Tower of Babel" and calls for published specs.
- **Emerging competitor:** ADRCS (IP400) + TARPN announced (Feb 2026) an audio-band OFDM mode for the NinoTNC targeting unmodified FM radios. Early-stage, no rates published. Coordinate or outrun — the niche will not stay empty for years.
- **Rattlegram (the aicodix waveform) already demonstrably survives real FM audio paths, even through voice repeaters** — validating the core PHY family choice.
- KN4MKB's VARA FM reverse engineering got as far as interoperable connect frames, then stopped — nobody is close to an interoperable VARA FM clone, reinforcing "clone the dialect, not the waveform."

## 14. Review verdict — required design changes

**DSP (the big one): re-parameterize, don't reuse.** The aicodix *numerology* is wrong for FM ARQ even though its *components* are right. As-is: 133 ms symbols, 1.0–4.0 s single-codeword frames, ~0.4–0.5 s sync overhead → ACKs cost ~1–1.5 s, sub-frame selective repeat is impossible (one all-or-nothing polar codeword per frame), ~1 Hz Doppler margin (dies in a moving vehicle at 145 MHz), and ARQ overhead hits 30–50%. Required changes:
1. **New numerology at 48 kS/s:** 25–50 Hz carrier spacing (20–40 ms symbols), 1–2% cyclic prefix (FM delay spread is µs), preamble+metadata ≤ 100 ms, short control-frame class (~150–250 ms ACK/NACK).
2. **Block-structured coding:** multiple short polar blocks per frame (N=1024–4096, CRC-16 each, list-8/16) → per-block selective repeat + chase combining, decode overlapped with reception (also fixes decode-latency-in-ACK-path and Pi-class CPU concerns). Keep: polar codec, soft demappers, rotating pilots, Schmidl-Cox (reviewer: it's fine on FM), Theil-Sen.
3. **Honest throughput:** real FM chains have a ~25–30 dB EVM floor → QAM64–256 realistic ceiling in 2400 Hz (~5–10 kb/s), not QAM4096/16 kb/s. Reach WIDE-class rates via a **bandwidth-scalable family**: ~2.4 kHz (mic path, 12.5 kHz channels — worldwide default), ~6 kHz and ~8 kHz (flat data port, 25 kHz channels — regional opt-in). Same numerology, different carrier counts.
4. **Auto-calibration is a headline feature, not an afterthought:** deviation sweep + per-carrier MER feedback, default PAPR backoff + clip-and-filter, rate controller clamped to measured EVM floor (not just SNR). This is VARA FM's most underrated feature.
5. **Rate seeding rescoped:** seed from low-percentile per-carrier MER on connect frames, cap at mid-ladder, per-direction, OLLA converges the rest. Claim "skips the bottom of the ladder," not "lands on the right rung."
6. **Piggybacking rescoped:** connect-frame data only for the beacon/broadcast plane and future native clients (≤128 B robust block, session-nonce dedup, payload held until handshake completes — spoofing defense). Winlink Express/Pat/VarAC only send data after CONNECTED, so their win comes from fewer round trips + short early frames.
7. Also: f²-tilted discriminator noise → per-subband constellation selection / TX pre-shaping; hybrid fast DCD (<100 ms energy + preamble correlation); configurable TX-delay (50–300 ms; VARA convention 100 ms gateways); cap continuous TX at 2–4 s (rig thermal/timeout); mic vs data-port waveform profiles; repeater-path support test; M1 week-one benchmarks: polar decode on Pi 4 / Pi Zero 2, EVM floor of 5–6 common rigs.

**Regulatory: four "legal-by-default" rules.**
1. **Narrow profile is the mandatory worldwide default** (occupied RF ≤ ~11–12 kHz). 25 kHz WIDE is regional opt-in (recommend 70 cm in US: 2 m data is capped at 20 kHz by 97.307(f)(5), and IARU R1 2 m is 12.5 kHz-channelized). US 2 m also retains the 19.6 kbaud symbol limit → stay multicarrier (per-carrier rates are trivially low). Watch WT Docket 16-239.
2. **Dedicated ID frame in the spec:** cleartext callsign, most-robust mode, never scrambled/encrypted, at connect + every ≤10 min + disconnect + in every beacon; timer owned by the modem, **non-bypassable in the amateur profile** (FCC 97.119 / AFuV §11 / PTSFS 2025:1 27 §).
3. **No content-encryption code in the core binary at all** — separate build/plugin with a distinct name for the assigned-frequency edition (avoids the RM-11831 "encryption modem" attack, export-compliance friction, sysop bans). **Ed25519 signatures ARE core** (authentication without obscuring content is legal everywhere and solves gateway spoofing). Rename profiles "amateur" / "assigned-frequency."
4. **Everything published:** spec, FEC polynomials, scramblers, sync sequences — and **zstd dictionaries as versioned, hashed, normative spec artifacts** referenced by on-wire ID with dictionary-less fallback (unpublished dictionary = de facto obscuring code under 97.309). Beacons off until configured, rate-limited, ID'd; busy-detection on by default; region preset files (incl. US Line A).

**Protocol/security: fix the wire format before v1 freezes.**
- Bind 8300/8301 to **localhost by default** (Mercury binds INADDR_ANY — verified; do not copy). Pair data-port acceptance to the live command session.
- Connect exchange: version + TLV capabilities (critical-bit semantics), ≥32-bit session nonces both ways, optional X25519 → truncated 32-bit MAC on all control frames (ACK/NACK/rate/DISCONNECT) — kills ACK spoofing/hijack for ~4 bytes per control frame. Downgrade protection: MAC covers the capability transcript.
- Beacons carry timestamp + per-station sequence (replay/freshness), optional Ed25519 signature.
- Control/connect/beacon frames live forever in a frozen baseline robust mode → v1↔vN interop guaranteed.
- Encrypted profile: pad ciphertext to bucket boundaries (length side channel); no cross-message adaptive dictionaries.
- LBT: p-persistent slotted backoff, preamble-correlation DCD, guard slots around ACK windows. Fuzz the TCP parser + frame decoders from day one (imitate Mercury's fuzz/CI setup). Spec gets an RFC-style Security Considerations chapter.

**Sustainability & adoption: the survival plan (was 0% of the plan, now first-class).**
- **v0.1 cut to the bone, 6–12 weeks:** Go daemon speaking the VARA dialect + aicodix core via existing stdin/stdout pipes (no library refactor yet) + ONE fixed mode + stop-and-wait ARQ + hamlib/serial PTT + one Pat P2P message over loopback, then over two real radios. Demo video = the recruiting and funding artifact.
- **Public repo day 0.** Channel-simulator + CI early → "contribute without owning a radio" (turns the author's no-HF-gear constraint into the onboarding strategy). Community milestones: M0.5 public repo+CI; M1.5 first non-author build; M2.5 first external PR.
- **License: Apache-2.0 code** (patent grant; compatible with ISC aicodix + LGPL codec2-as-library), **CC-BY-4.0 spec**, DCO not CLA. Vendor + license-audit aicodix/dsp + aicodix/code immediately (build depends on them; not in this checkout).
- **Anti-impersonation policy:** distinct mode name everywhere humans/CMS see it; VERSION response parser-compatible but unambiguously not VARA (steal Mercury's answers); never registered as "VARA FM" in Winlink channel lists.
- **Launch product = symmetric "pair kit"** (Pi image + Windows installer + $60 DigiRig BOM): "stand up a fast link between two sites this weekend." Target cohorts owning both ends: EmComm P2P drills, packet-node operators upgrading 1200/9600 inter-node links (LinBPQ driver config shipped). Gateway (RMS) adoption comes later via BPQ32/Pat-native gateways — RMS Trimode is closed and will not add an unofficial modem.
- **Windows is the market** (gateway sysops are Windows-first): continuous audio/PTT testing + installer. Unattended-ops milestone: watchdog, USB-audio-loss recovery, web status UI with level meters, A/B updates, wire-compat promise.
- **Pre-announce coordination:** one-page scope statement ("the FM/wideband one; no competing HF waveform; interop intent") to Rhizomatica (Rafael Diniz PU2UIT, hermes-general list) and Peter LaRue AI7YN (ardop.groups.io) BEFORE any public post; contact ADRCS/TARPN (support@ip400.adrcs.org / Nino KK4HEJ) to coordinate rather than collide.
- **Funding:** NLnet/NGI Zero first (EU-friendly, solo-friendly, small grants) at M1-demo stage; ARDC at spec-v1 + demo (quarterly cycle, ~$3.8M planned 2026, R&D priority; individuals need a fiscal sponsor — M17 precedent shows a European national society works, e.g. SSA; ARDC prefers narrow 1–3-feature proposals). Calibration: Mercury took ~5 years and $600k+ of ARDC funding to ship v2; ardopcf is an unfunded volunteer fork.
- **Survival lessons (14-project survey):** killer-app integration via existing clients beats everything (Dire Wolf/Pat/VARA-vs-ROS); published spec = succession insurance (JS8Call fork-rescue, Reticulum handoff); packaged cheap hardware multiplies adoption (NinoTNC); honest public benchmarks build the credibility Mercury's unverified parity claims lack.

## 15. Venue & people map (for gathering real human insight)

**Tier 1 — go here first:**
1. **Zero Retries / Steve Stroh N8GNJ** — wrote the requirements doc (ZR 0236); takes guest articles via direct email; **ZRDC 2026 conference Oct 16, San Ramon CA** (speaker panel forming now, zrdc@groups.io). Pitch: "the project answering ZR 0236."
2. **Rhizomatica/Mercury** — hermes-general list (riseup.net), not GitHub Discussions (dead). Send the scope statement; Rafael Diniz also mirrors ardopcf → the camps already cooperate.
3. **TARPN/ADRCS (IP400)** — the adjacent live effort; coordinate early (support@ip400.adrcs.org).
4. **pat-users Google Group** — LA5NTA's turf; historically welcomes new open modems (greeted ardopcf warmly). Announce when the daemon talks to Pat. Pat hit v1.0.0 in April 2026.
5. **ardop.groups.io** — Peter LaRue runs open "help wanted" recruiting threads; constructive review culture.

**Tier 2:** David Rowe VK5DGR + digitalvoice Google Group (publicly endorsed Mercury's reuse of his modes); Craig Lamparter KM6LYW (DigiPi; did the first Mercury-over-RF Winlink demo — natural early adopter); Dire Wolf GitHub (WB2OSZ active through 2025); RATPAC weekly Zoom (present via ratpac.us topic form); OARC Discord #packet (strongest EU/UK online venue); BITX20/sBitx groups.io (embedded-radio crossover).

**Tier 3:** SSA Sektion Digital (running Winlink/JS8 exercises spring 2026 — approach as ordinary early testers, per the genericity rule); DARC OV/Notfunk groups (documented Winlink/VARA-under-Linux pain → receptive); r/amateurradio only with a working demo video; VarAC community late (large but VARA-aligned).

**Documented appetite:** "In 2025 VARA is pretty much the only practical choice for Winlink… I look forward to the day a well-supported Open Source project fixes this situation" (turbidplaque.com, Oct 2025); Hackaday/IEEE Spectrum coverage of the closed-VARA pain point; Mercury's warm reception across ham media.

## 16. Revised roadmap

- **M0 (weeks 1–2):** Public repo, Apache-2.0/CC-BY-4.0/DCO, vendored+audited aicodix deps, CI + channel simulator, compatibility matrix vs Winlink Express/Pat/VarAC/BPQ32 over loopback (VERSION/BUFFER/busy-notice semantics), scope letters to Rhizomatica/ardopcf/TARPN.
- **M1 (weeks 3–12):** v0.1 "pair kit": VARA-dialect daemon + piped aicodix + one fixed 2400 Hz mode + stop-and-wait + hamlib PTT; Pat P2P message over loopback → two real FM radios; week-one benchmarks (Pi decode timing, rig EVM floors); demo video. → NLnet application.
- **M2:** FM-optimized numerology (25–50 Hz spacing, block-structured polar), short control frames, selective repeat + chase combining, auto-calibration, hybrid DCD, adaptive ladder with MER seeding + OLLA; honest published benchmarks vs VARA FM NARROW/WIDE, IL2P 9600, Dire Wolf.
- **M3:** Spec v1 (with Security Considerations + test vectors + dictionaries), signatures in core, beacon/broadcast plane, unattended-ops kit (watchdog/web UI/A-B updates), Windows installer + Pi image. → ARDC application (fiscal sponsor: SSA or Conservancy-style).
- **M4:** 6/8 kHz wide profiles (WIDE-class rates), LinBPQ gateway config, assigned-frequency edition as separate plugin/build.
- **M5:** HF profile (libcodec2 datac low-SNR end) — only after FM is stable, and framed as complementary to Mercury.

---

# Part IV — v1 wire format decisions (added 2026-07-25)

*Comparative review against VARA HF/FM, Mercury, ARDOP/ardopcf, AX.25/IL2P, M17, NPR-70, Reticulum, FreeDATA, plus QUIC/LoRaWAN/802.11/SCTP as design precedent. Five threads, 93 must-address findings. Verdict: **the current 8-byte header is not adequate to freeze.** It is missing fields that cannot be retrofitted without a flag-day replacement of every deployed station.*

## 17. The five things that force a header change

1. **No length field.** The payload is implicitly "everything to the end of the PHY frame." This blocks aggregating several PDUs into one keying — which is the single largest airtime win available, because TXDelay + preamble + carrier sense dominate a short exchange. It also blocks appending any trailer (MAC, signature), and blocks padding. Worst: there is *no incremental upgrade path* — an old station cannot find the end of a new frame, so adding it later means replacing every station simultaneously. **Add a 16-bit length at a frozen position.**
2. **No forward-compatibility rule.** `Decode` hard-rejects unknown versions and unknown types, so a newer station is invisible rather than partially understood — it cannot even be logged as identifying itself, which is a regulatory-identification problem. **Freeze an invariants section** (which bytes may never change meaning), and on unknown version reply with a version-negotiation frame instead of silence.
3. **Type space nearly exhausted.** 8 of 16 codes used; the roadmap alone needs CQ, BEACON, SREJ, MODE, PING/PINGREPLY, KEYUPD, AUTH and a turn token — 20+ before anything unplanned. **Widen to a full byte, partitioned so the action-on-unknown is encoded in the number** (core / extension / critical-reject / optional-ignore / experimental), IPv6-option-type style.
4. **Sequence numbers index frames, not bytes.** When the M2 rate ladder changes frame size mid-transfer — the entire point of an adaptive ladder — an unacknowledged frame sized at the old rung cannot be repacketized for the new one. QUIC solved this with {stream, offset, length}. **Move to offset-based sequencing**, or accept a wire break at M2.
5. **16-bit session ID chosen unilaterally, sent in clear, and used as the sole admission check** for callsign-free DATA/ACK/NAK. That makes ACK forgery and session injection a one-frame attack. **32-bit minimum, per-direction, generated with `crypto/rand`, and load-bearing only in combination with a MAC.**

## 18. Decisions

**Header.** Type widens to 8 bits with partitioned ranges. A 16-bit PDU length and the version field take frozen positions that no future version may move. Session ID becomes 32-bit and per-direction (each side advertises the ID it expects inbound). The flags byte is split into a must-understand nibble and an ignore-if-unknown nibble, with "reserved bits MUST be sent zero and MUST be ignored" stated normatively — without that sentence the bits can never be used.

**Extensibility.** A TLV block, present when a flag says so: `[C|type(7)][len][value]`, high bit = critical. Unknown non-critical TLVs are ignored *but still hashed into the handshake transcript*, or an attacker strips them undetected. Unknown critical TLVs cause an explicit refusal with a reason code. Registry frozen in v1: versions, auth suites, nonce, key ID, ephemeral key, max receive payload, ARQ mode and window, compression algorithm + dictionary ID.

**Reason codes.** One byte on CONNACK/DISC/DISCACK/NAK: OK, BUSY, UNSUPPORTED_VERSION, UNSUPPORTED_CAPABILITY, NOT_ACCEPTING, AUTH_REQUIRED, AUTH_FAILED, RETRY_LATER, PROTOCOL_ERROR, IDLE_TIMEOUT, plus a private range. Today a busy station is indistinguishable from an absent one and the caller burns six four-second retries learning nothing.

**ARQ.** Cumulative acknowledgement number in every frame (a single ACK confirming everything below it, piggybackable on data) — both references carry one and we carry none. Selective acknowledgement as `{base, bitmap}`, **not** TCP-style SACK ranges: 8 bytes of bitmap covers 64 blocks in constant space and is immune to the bursty loss an FM fade produces, whereas SACK's range list degenerates in exactly that case. Two bits per block rather than one, encoding *never heard / heard but failed with soft bits retained / decoded OK* — that middle state tells the sender a cheap incremental retransmission will do, which no ham protocol currently expresses. Sequence arithmetic uses unsigned modular distance (Mercury's pattern), so 8 bits suffices per window.

**Adaptive rate.** Rate control is receiver-driven, because only the receiver measures SNR. A compact rate hint piggybacks in every ACK so the ladder converges without extra turnarounds, plus explicit RATE_REQ/RATE_ACK with accept/reject for deliberate changes. A link-quality byte and a measured-turnaround byte ride in every frame — Mercury and ARDOP both carry these and they are what let timeouts be derived from measurement instead of guesswork. Per-mode timing table, not a single `AckTimeout` constant.

**Soft combining.** Reserve a New Data Indicator bit (LTE semantics: toggles per new payload) and a 2–3 bit redundancy version, so the receiver knows whether to combine into its soft buffer or flush it — and so true incremental redundancy stays possible later. Combining identity is (session, sequence, mode); reset on delivery, sequence advance, mode change, state change, and staleness. **Correction to Part I:** ARDOP *does* have memory ARQ (per-carrier magnitude/phase averaging with a per-carrier success flag); Mercury's design note claiming otherwise is wrong.

**Role reversal.** A HAS_DATA flag bit as the cheapest possible turn signal, piggybacked on acknowledgements, with two anti-deadlock rules: never yield the role with an unacknowledged frame outstanding, and the new sender may not immediately demand it back. We currently have no turn mechanism at all — the caller transmits and the answerer only acknowledges.

**Channel access.** A one-byte duration field (units of 100 ms) in every frame, setting a network-allocation vector in every listener. This is 802.11's actual answer to hidden terminals and it costs nothing per exchange, unlike RTS/CTS. A TTL/hop byte is reserved now even though multi-hop is deferred — one byte prevents an unbounded relay loop the first time someone experiments with digipeating.

**Security** (per §14's tiers, now specified). HMAC-SHA-256 truncated is the mandatory MAC — decisive reason: Go's standard library covers the whole scheme with zero dependencies (`crypto/hmac`, `crypto/sha256`, `crypto/hkdf`, `crypto/ed25519`, `crypto/ecdh`), where BLAKE2s and SipHash would both add one. 32-bit tags in-session, 64-bit on CONNECT/CONNACK/DISC/MODE/BEACON, with a **normative cap of 32 consecutive verification failures** before teardown — NIST SP 800-38B permits tags below 64 bits only when the protocol bounds the number of forgery attempts, so the cap is what makes the choice defensible. Replay protection uses a per-direction 32-bit counter transmitted truncated to 16 bits and reconstructed IPsec-style, with a sliding-window bitmap; counters are per-session and die with the session, so a reboot simply re-handshakes. Downgrade protection is structural: the key schedule salts on a hash of the exact handshake bytes (the Noise "prologue" pattern), so a MAC can never be replayed into a different session. A failed MAC is silently discarded with no state change and **no NAK** — otherwise one forged frame buys an attacker a retransmission, and the MAC becomes an amplifier.

**Interoperation.** `AUTH_POLICY` per peer: none / optional / required, defaulting to optional, so v1 works with today's clients unchanged. Once a session authenticates it may never silently downgrade. Every negotiated capability must state its behaviour when the peer lacks it, a refusal reason code, and ship a published test vector — AX.25 v2.2's SREJ and modulo-128 windows are the cautionary tale of negotiated-optional features that decayed into unimplemented fields.

## 19. Feature parity gaps against VARA (host-visible, will be noticed on day one)

- **MYCALL takes up to five callsigns.** BPQ32 unconditionally sends node call plus four application calls and routes inbound sessions by matching the *second* field of `CONNECTED` against its application table. With one callsign, a BPQ32 node answers only its node call and all application routing collapses. This is the largest single host-compatibility gap.
- **VARA FM digipeating is a first-class two-hop addressed relay**: `CONNECT src dst VIA d1 d2`, answered as `CONNECTED src dst VIA d1 d2 BW`. We silently ignore the `VIA` clause and attempt a direct connect — worse than refusing. Minimum for v1: reject it explicitly.
- **CQFRAME is bidirectional and is the entire discovery loop for VarAC and VARA Chat.** We accept the command and do nothing, so that ecosystem is dead on our modem.
- **`CHAT ON` implies `LISTEN ON`** — a hard functional dependency; VarAC issues no separate LISTEN, so VarAC users would never receive a call.
- **FM reports bandwidth as the literal words NARROW/WIDE**, not a number; BPQ32 maps the token onto Winlink CMS mode numbers, so claiming "2300" mis-classifies us upstream.
- **`CANCELPENDING` is the release half of a lock** — BPQ32 stops scanning for six intervals on PENDING and only resumes on CANCELPENDING. We never emit it, and we emit PENDING after the session is already up, which is backwards.
- **ABORT is a dirty disconnect** (drop the queue, send nothing); we alias it to a graceful one. Conversely DISCONNECT should drain the queue first, and we discard it.
- **VARA's ACK carries eight distinct types** including rate-up, rate-down, "your ACK was lost, resend", changeover and end-of-session. Ours has a sequence number and an unused flags byte.
- Also missing: `PUBLIC` (promiscuous answering — decide and document rather than silently accepting), Ping/Auto-Tune (need cooperating frame types, so they must be reserved now), and a `VERSION` reply shape that at least one client library parses positionally.

## 20. Bugs found in live code by this review

Fixed immediately: DISC honoured without a session check (**any third station could tear down our link with one frame**); session IDs from `math/rand` seeded by wall-clock (predictable — now `crypto/rand`); half-open session when a CONNACK is lost (caller gives up, callee stays connected forever, with no keepalive or idle timeout to recover); `BUSY OFF` never emitted, so a client's busy state latched on permanently; `PTT ON`/`PTT OFF` never wired to the radio layer.

Deferred to the restructure: MYCALL never reaching the link layer, the data socket blocking on synchronous sends, ABORT/DISCONNECT semantics, and the whole capability/TLV layer.

**Bottom line: do not freeze the current format.** The header grows by roughly six bytes, which at M2 numerology is 2–3% of a control frame's airtime and under 2% of a data frame's — against a wire break that would otherwise be unavoidable at M2.
