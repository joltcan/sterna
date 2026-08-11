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
| `CQFRAME <sourcecall> <bandwidth>` | Transmit a general call. Answers `OK` immediately, before any transmission, then brackets the send with `PENDING` and `CANCELPENDING` so a client can show it as an operation in progress. See below for the bandwidth token and the callsign argument. |
| `DISCONNECT` | Close the session, letting queued data drain first. |
| `ABORT` | Drop the session immediately — queue discarded, nothing transmitted, far end left to time out. |
| `BUFFER` | Query: replies `BUFFER <n>`. |
| `HEARD` | Query, and a **sterna extension** — not part of the VARA dialect, so no existing client sends it. Replies `HEARD <n>`, then one line per station heard: see [the heard list](#the-heard-list-sterna-extension). |
| `VERSION` | Query: replies `VERSION sterna FM <version>`. |
| `CLEANTXBUFFER` | Accepted; drops queued transmit data. |
| `BW500` / `BW2300` / `BW2750` | Accepted — they are HF vocabulary, and an HF client may still send them — but they do not change anything. The `NARROW` or `WIDE` token reported in `CONNECTED` describes the carrier profile this station is actually transmitting, which is set with `-profile` when the modem is built. A request that agrees with it answers `OK`; one that asks for a different profile answers `WRONG`, because a client cannot widen a radio by asking and answering `OK` would file the station upstream as something it is not. |

### The general call

`CQFRAME <sourcecall> <bandwidth>` is the discovery mechanism the chat
applications are built around: it is how a station announces itself, and it is
the only way a chat client ever learns that anybody is out there. It is
implemented in both directions.

- **`<bandwidth>` is accepted in either vocabulary and emitted in one.** A
  number of hertz (`500`, `2300`, `2750`, …) is accepted because an HF-minded
  client will send one; `NARROW` and `WIDE` are accepted because that is what
  VARA FM says. Anything else answers `WRONG` and nothing is transmitted.
- **What goes on the air is this station's own profile**, not what the client
  asked for. The token is read from the carrier the modem is actually running —
  the same source as the token in `CONNECTED`, and for the same reason: a call
  advertising a width the transmitter cannot produce collects callers who then
  cannot work it, and a number files an FM station upstream as something it is
  not. A client cannot widen a radio by asking.
- **A token that disagrees with this station's profile is still accepted**, and
  the call goes out at the profile's own width with the difference logged. This
  is deliberately not what `BW` does with the same disagreement. `BW` is a
  request to *configure*, so refusing it tells the client something true;
  `CQFRAME` is a request to *act now*, and its arguments are advisory
  throughout — the callsign is ignored on the same grounds. Refusing a general
  call over an advisory field would break discovery for exactly the clients
  this command exists to serve.
- **Only one call at a time.** A second `CQFRAME` while one is still being
  transmitted answers `WRONG`. Without that a host can queue transmissions
  faster than the radio can make them, and none of them can be called back.
- **`<sourcecall>` does not choose who transmits.** As in `CONNECT`, the call
  goes out under `MYCALL`; a client cannot pick a different callsign to
  transmit under by naming one in an argument.
- **The call identifies the station.** Identification is transmitted before the
  general call, on the same terms as any other transmission — and this is the
  case that needs it most, since a general call is typically the first thing an
  otherwise silent station puts on the air. If the identification cannot be
  transmitted, neither can the call.
- **A general call is a transmission.** It waits for a clear channel like
  everything else, and `-monitor` refuses it with `WRONG` and a logged reason.

Hearing another station's call produces the `CQFRAME` notification below.

### The heard list (sterna extension)

`HEARD` is not VARA dialect: no VARA modem answers it and no existing client
sends it, which is exactly why it is safe to add. It queries a passive
registry of every station the receiver has decoded a frame from — including
frames addressed to other stations, and bare identification frames that name
nobody — so an operator can ask "who is on this channel" without transmitting
anything to find out.

The reply is a count line, then one line per station, most recently heard
first:

- `HEARD <n>` — how many entry lines follow. An empty list answers `HEARD 0`
  and nothing else.
- `HEARD <call> <last> <first> <frames>` — the callsign, how long ago its
  last frame was decoded, how long ago its first was, and how many of its
  frames have been decoded in total. For example, `HEARD SM0XYZ 1m30s 12m0s 47`
  is a station heard ninety seconds ago, first heard twelve minutes ago, with
  47 frames decoded since. Times are **ages, not timestamps**: the dialect has
  no date vocabulary, and an age is true regardless of whose clock reads it.

What the list deliberately does not contain:

- **This station's own callsigns.** The registry observes the receive path
  only; hearing yourself means audio is leaking back into the capture device,
  which is a fault to fix, not a contact to list.
- **Frames that failed to decode.** A bad decode must be silent, never wrong;
  undecodable traffic raises `BUSY`, nothing more.
- **Attribution guessed from session state.** Data and acknowledgement frames
  carry no callsign on the wire and are not counted against the current peer —
  the peer's connect, identification and teardown frames put it in the list
  regardless, so the count understates an active peer rather than ever
  guessing.

The registry holds the **64 most recently heard stations** and evicts the
least recently heard: callsigns arrive off the air, chosen by other stations,
so an unbounded list would be memory anyone on frequency can allocate. It
lives in memory only and starts empty on every run.

`HEARD` transmits nothing and is answered in monitor mode on the same terms as
any other query.

### Accepted but not acted on

These are accepted with `OK` so clients initialise cleanly, and are listed here
rather than quietly pretended:

`PUBLIC`, `CWID`, `COMPRESSION`, `P2P`, `WINLINK`, `RETRIES`, `CALLINT`,
`IGNOREKISSDCD`.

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
| `PENDING` | A call addressed to us has been decoded, **or** a general call of ours has started transmitting. Hosts pause channel scanning on this. |
| `CANCELPENDING <call>` | That call did not complete, or the general call has finished transmitting. **Releases** the pause above — a host that never sees it stays parked. For a general call the callsign is our own, since the operation was ours. |
| `CQFRAME <sourcecall> <bandwidth>` | Another station's general call was decoded. `<bandwidth>` is what **they** advertised, since it is what a client needs to decide whether it can work them; it is reported as `NARROW` or `WIDE` whichever vocabulary they used, and a token in neither vocabulary is reported as `NARROW` with a logged warning. A call whose source callsign is empty is not reported at all — the notification has three fields or none, and a client splitting on whitespace would otherwise read the bandwidth as the caller. |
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

**Discovery:** client sends `CQFRAME` → `OK` immediately → `PENDING` →
`PTT ON`/`OFF` as the identification and the call go out → `CANCELPENDING`
(bare, no callsign). Another station's call arrives unsolicited as `CQFRAME <their call>
<their bandwidth>`.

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
and the PTT device is never opened. `LISTEN ON`, `CONNECT` and `CQFRAME` are
refused with `WRONG` and a logged reason, so a client is told plainly rather
than watching a session fail to establish.

This exists for sharing one antenna with another modem that owns the PTT line.
Only one process can hold a serial port, and two modems on a channel cannot
agree who answers — so listening alongside another modem is safe, and
transmitting is not.
