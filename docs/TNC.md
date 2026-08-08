# The host interface

sterna is driven over TCP by the same plain-text dialect existing soundcard
modems use, so Winlink Express, Pat, BPQ32 and VarAC can drive it without
modification. Two sockets: **commands on 8300**, **session data on 8301**.

This is a compatibility interface, not a disguise. sterna never claims to be
another mode — see [VERSION](#version) — and a node running it must not be
advertised as one.

## Conventions

- Every line, in both directions, ends with a single **carriage return** (`\r`).
  Never CRLF: clients split their read buffer on `\r`, so a stray newline
  becomes the first byte of the next token and breaks their parsing. Inbound,
  sterna also tolerates lines ending in LF, because humans reach for `telnet`.
- Commands are uppercase. Several may arrive before any reply is read, and
  several replies may arrive in one packet — neither side may assume lock-step.
- Every command answers `OK` or `WRONG`, except the queries noted below.
- **Bind address defaults to loopback.** The command socket can key a
  transmitter and set the station callsign, so exposing it to a network without
  authentication lets anyone who can reach it transmit under your licence.

## Commands

| Command | Effect |
|---|---|
| `MYCALL <call> [alias…]` | Sets the station callsign and up to any number of aliases. sterna answers on **all** of them and reports which one was called. Clients typically register a node callsign plus one per application. |
| `CHAT ON` / `OFF` | Enables or disables answering, exactly as `LISTEN`. Chat clients send this instead of `LISTEN`. |
| `LISTEN ON` / `OFF` | Answer, or stop answering, incoming connections. An argument is required. |
| `CONNECT <mycall> <target>` | Open a session. Answers `OK` immediately, before any transmission; the outcome arrives later as `CONNECTED` or `DISCONNECTED`. |
| `DISCONNECT` | Close the session, letting queued data drain first. |
| `ABORT` | Drop the session immediately — queue discarded, nothing transmitted, far end left to time out. |
| `BUFFER` | Query: replies `BUFFER <n>`. |
| `VERSION` | Query: replies `VERSION sterna FM <version>`. |
| `CLEANTXBUFFER` | Accepted; drops queued transmit data. |
| `BW500` / `BW2300` / `BW2750` | Accepted — they are HF vocabulary, and an HF client may still send them — but they do not change anything. The `NARROW` or `WIDE` token reported in `CONNECTED` describes the carrier profile this station is actually transmitting, which is set with `-profile` when the modem is built. A request that agrees with it answers `OK`; one that asks for a different profile answers `WRONG`, because a client cannot widen a radio by asking and answering `OK` would file the station upstream as something it is not. |

### Accepted but not acted on

These are accepted with `OK` so clients initialise cleanly, and are listed here
rather than quietly pretended:

`PUBLIC`, `CHAT`, `CWID`, `CQFRAME`, `COMPRESSION`, `P2P`, `WINLINK`,
`RETRIES`, `CALLINT`, `IGNOREKISSDCD`.

**`CQFRAME`** remains a genuine functional gap rather than a cosmetic one: it is
the discovery mechanism chat applications are built around, and is still
accepted-and-ignored.

`CHAT ON` / `CHAT OFF` is now implemented and **implies `LISTEN ON` / `OFF`** —
a hard dependency, since clients that use it issue no separate `LISTEN` and
would otherwise never receive a call.

`CONNECT … VIA …` — digipeated paths — is **not** supported, and is now
**refused with `WRONG`** rather than silently flattened into a direct call. VARA
FM treats a digipeated path as a first-class two-hop addressed relay, answered
as `CONNECTED src dst VIA d1 d2 BW`. Calling direct instead either fails, or —
worse — succeeds when the target happens to be audible, giving the operator a
contact they did not ask for by a path they did not choose.

## Notifications

Sent unsolicited on the command socket, interleaved with command replies.

| Notification | Meaning |
|---|---|
| `PENDING` | A call addressed to us has been decoded. Hosts pause channel scanning on this. |
| `CANCELPENDING <call>` | That call did not complete. **Releases** the pause above — a host that never sees it stays parked. |
| `CONNECTED <caller> <called> <bw>` | Session established. Callsigns are in **call order**: caller first. The second field is the callsign that was actually called, which is how hosts route a session to an application. `<bw>` is `NARROW` or `WIDE` — VARA FM names bandwidths in words where VARA HF uses a number of hertz, and BPQ32 maps that token onto Winlink CMS mode numbers, so a number here files an FM station upstream as something it is not. |
| `DISCONNECTED` | Session ended, or a connect attempt failed. Both, deliberately: the dialect has no distinct failure code and clients infer failure from context. |
| `BUFFER <n>` | Bytes accepted from the client but not yet acknowledged by the far end. Repeated identical values are suppressed, and the suppression resets when a client connects. This is the only flow-control signal clients have; they block on it. |
| `PTT ON` / `PTT OFF` | The transmitter was keyed or released. Hosts that own rig control act on these. |
| `BUSY ON` / `BUSY OFF` | Channel occupancy changed. Both edges are always sent — a missing clear edge leaves a client blocked forever. |
| `IAMALIVE` | Periodic sign of life on an idle socket. |

## The data socket

Port 8301 carries session payload as a **raw, unframed byte stream** in both
directions. There is no length prefix and no delimiter; segmentation is entirely
the modem's business. Do not invent framing here.

## Client lifecycle

**Outgoing session:** client sends `CONNECT` → `OK` immediately → `PTT ON`/`OFF`
as call frames go out → `CONNECTED <mycall> <target> <bw>`, or `DISCONNECTED` if
nobody answers.

**Incoming session:** `PENDING` when a call addressed to us is decoded →
`CONNECTED <caller> <the callsign they called> <bw>`. If the handshake fails,
`CANCELPENDING <caller>` and no `DISCONNECTED`.

**Teardown:** `DISCONNECT` or `ABORT` → `OK` → `DISCONNECTED`.

## Robustness

- **A new client displaces the old one.** A client that died without closing its
  socket can never lock the modem out — the failure this dialect is otherwise
  prone to.
- **When the client disappears, everything it held is released**: the radio link
  is torn down, listening is switched off, and the data socket is closed. A
  crashed client used to leave a session established with nobody behind it.
- **TCP keepalive** on both sockets notices a peer that vanished without closing
  in about a minute. There is deliberately no application-level idle timeout: a
  gateway sitting in `LISTEN` sends nothing for hours and is perfectly healthy.

## Monitor mode

Started with `-monitor`, sterna is receive-only as a structural guarantee, not a
setting: transmission is refused at the single point every frame passes through
and the PTT device is never opened. `LISTEN ON` and `CONNECT` are refused with
`WRONG` and a logged reason, so a client is told plainly rather than watching a
session fail to establish.

This exists for sharing one antenna with another modem that owns the PTT line.
Only one process can hold a serial port, and two modems on a channel cannot
agree who answers — so listening alongside another modem is safe, and
transmitting is not.
