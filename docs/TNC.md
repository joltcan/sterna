# The host interface

sterna is driven over TCP by the plain-text dialect existing soundcard modems
use, the one Winlink Express, Pat, BPQ32 and VarAC speak to them, so that those
clients can drive it without modification. **Pat has been run end to end**: a
Winlink message with an attachment, Pat to Pat over two radios, delivered
byte-exact. **Winlink Express, BPQ32 and VarAC speak the same dialect and have
not yet been tested against sterna**; reports are welcome. Two sockets:
**commands on 8300**, **session data on 8301**. A third, the
[KISS port](#the-kiss-port-sterna-extension) on 8302, is off unless the station
is started with `-kiss`. It is not part of that dialect, and what it carries
is not AX.25 on the air.

This is a compatibility interface, not a disguise. sterna never claims to be
another mode — see `VERSION` under [Commands](#commands) — and a node running it
must not be advertised as one. What a gateway's sessions are recorded as
upstream is not yet known: see
[what a gateway reports upstream](#what-a-gateway-reports-upstream).

## Conventions

- Every line, in both directions, ends with a single **carriage return** (`\r`).
  Never CRLF: clients split their read buffer on `\r`, so a stray newline
  becomes the first byte of the next token and breaks their parsing. Inbound,
  sterna also tolerates lines ending in LF, because humans reach for `telnet`.
  A line from the modem is complete only when its carriage return has
  arrived: what a stream ends with, without one, is not a line and is
  discarded (see [robustness](#robustness) for the one case where it could
  be mistaken for one).
  On Windows, which ships PowerShell but not `nc`,
  [`contrib/tnc-terminal.ps1`](../contrib/tnc-terminal.ps1) is a minimal line
  terminal that needs nothing installed and ends each line with a bare CR
  (`.\tnc-terminal.ps1 -Port 8300` for the command port; the data port is its
  default). It shows a control character it receives as a dot, as `sterna
  connect` does, so session data cannot drive the console; that filter was
  written by reading and has not been run on Windows.
- The fields of a command are separated by white space, and any Unicode
  space counts: a no-break space inside a callsign ends the field there. A
  host that puts typed text into a command checks it for every kind.
- Commands are uppercase. Several may arrive before any reply is read, and
  several replies may arrive in one packet — neither side may assume lock-step.
- Every command that is not a query is answered by exactly one `OK` or
  `WRONG`, and the answers come in the order the commands were read, so a
  host that has sent several can tell which answer is whose by counting. A
  query (`BITRATE`, `BUFFER`, `HEARD`, `PATH`, `SN`, `VERSION`) is answered
  by its own line or lines and by no `OK`. Three of them can answer a bare
  `WRONG` instead, which a host that counts answers has to allow for:
  `BITRATE` and `SN` when they have no figure, and `PATH` on a station
  with no path analyser. The answer to a `BUFFER` or an `SN` query cannot
  be told from the unsolicited line of the same name. A command this station
  does not know, or a bandwidth it refuses, is logged at the default level
  once per client, naming the verb, so the operator can see what a client
  that failed to initialise asked for.
  What clients make the
  station log is bounded, whoever they are and however often they reconnect:
  eight lines of any one message at once (32 of a refused verb or bandwidth),
  then one a minute, which says how many were held back. `sterna run -v`
  shows them all.
- A command line may be at most **64 KiB**. A longer one closes the connection.
- **Bind address defaults to loopback.** The command socket can key a
  transmitter and set the station callsign, so exposing it to a network without
  authentication lets anyone who can reach it transmit under your licence.
  The KISS port, when it is on, binds the same address and can key the
  transmitter too.
- **Loopback is not the operator alone.** Every program on the machine can
  reach it, and so can a web page if the browser lets public pages reach local
  addresses. So the command port closes a connection that sends what no client
  does, without answering it and without acting on anything behind it: a line
  shaped like HTTP (a request line ending in a protocol version such as
  HTTP/1.1, or a Host header), and anything that is not text, which is what a
  TLS client and most other protocols send. Text is UTF-8 with no control
  character but the tab and the line ends; one NUL ahead of a line is let
  pass, because telnet may end a line with CR NUL. So a telnet program that
  negotiates options, or a terminal that sends backspace, Ctrl-C or an arrow
  key as it is typed, loses the connection; use one that sends whole lines. A line of text that is not
  a command is answered `WRONG`, whoever sent it. The data port carries binary
  and cannot be screened the same way — see [Robustness](#robustness). The KISS port carries binary
  too, and is screened on the first octet a connection sends.

## Commands

| Command | Effect |
|---|---|
| `MYCALL <call> [alias…]` | Sets the station callsign and as many aliases as fit in one command line. sterna answers on **all** of them and reports which one was called. Clients typically register a node callsign plus one per application. A broadcast name (CQ or ALL, in any case) as the callsign or any alias answers `WRONG` with a logged reason and changes nothing, as `-mycall` refuses one: it names every station, so it identifies none. A host need not send `MYCALL` at all: a station started with `-mycall` has its callsign already. There is no query for the callsign; a host that has not set it learns it from `CONNECTED`, where it is the field that is not the far station. |
| `CHAT ON` / `OFF` | Enables or disables answering, exactly as `LISTEN`, refusals included: the published command document says `CHAT ON` "Includes the LISTEN ON command", so a client written to it need send no `LISTEN`. While it is on, each data block received is followed by an `SN` line (see [Notifications](#notifications)). The line per block lasts until `CHAT OFF` or until the client goes, whether it closes or another client displaces it. A client that displaces it is left the answering it turned on, as with `LISTEN ON`, and gets no `SN` per block until it sends `CHAT ON` itself. The other properties the document gives `CHAT ON` are not acted on: see [the published chat commands](#the-published-chat-commands). |
| `LISTEN ON` / `OFF` | Answer, or refuse, calls addressed to this station. An argument is required. **`LISTEN OFF` does not keep the transmitter silent:** a call addressed to this station is refused, and the refusal is a short transmission that identifies the station, so the caller stops retrying instead of calling for its whole retry budget. What strangers can draw this way is bounded: ten seconds keyed at once and then one second in twenty, after which calls go unanswered, with a warning in the log, until the time has come back. With `LISTEN ON` the calls the station takes are bounded too, at ten minutes keyed at once and then one second in ten. No command changes that. Only `-monitor` keeps the transmitter silent. |
| `CONNECT <mycall> <target>` | Open a session. The `<mycall>` argument is not read: the call goes out under `MYCALL`, as a general call does, so a client cannot choose a callsign to transmit under by naming one here. The ASCII letters of `<target>` are upper-cased and nothing else in it is changed, and `CONNECTED` names the station as called. Answers `OK` immediately, before any transmission; the outcome arrives later as `CONNECTED` or `DISCONNECTED`. A `CONNECT` while already connected to a **different** station is refused after the `OK` and arrives as `DISCONNECTED`, leaving the existing session untouched; a `CONNECT` to the station already connected answers `OK` with no further notification. Nothing in that `DISCONNECTED` sets it apart from the one that ends the session, so a host that is connected should not send `CONNECT`. A host cannot always know that it is about to be connected: see [two calls at once](#two-calls-at-once). While the call is in flight, a call from any other station is refused busy, `LISTEN ON` or not. **One call at a time:** a `CONNECT` or a `PROBE` sent while a call or a probe is still in flight answers `WRONG` and is not queued, so nothing is left waiting to transmit after the client that asked has given up or gone. A call stops being in flight as its outcome is sent, so a `CONNECT` sent on reading `CONNECTED` or `DISCONNECTED` is taken. |
| `CQFRAME <sourcecall> [<bandwidth>]` | Transmit a general call. Answers `OK` immediately, before any transmission; `PENDING` and `CANCELPENDING` then bracket the call from the moment the link layer takes it up, so a client can show it as an operation in progress. A form naming digipeaters answers `WRONG`. See [the general call](#the-general-call) for the forms, the bandwidth token and the callsign argument. |
| `DATAGRAM ON` / `OFF`, `DATAGRAM <kind> <base64> <ref>` | A **sterna extension**, proposed for sharing with other open modems and not a VARA command: receive and send unconnected datagrams, short messages to every station in range outside any session. `ON` and `OFF` answer `OK`. A send answers `OK` and then exactly one `DATAGRAM SENT` or `DATAGRAM FAILED` line; it transmits, with the station's identification in front, at most once every 30 seconds. See [datagrams](#datagrams-sterna-extension-proposed-for-sharing). |
| `DISCONNECT` | Close the session once the link layer has carried what it already holds. That is not everything the client has written: data still on its way through the data socket is not waited for, so a client that wants all of it delivered waits, before it sends `DISCONNECT`, until its last write has been acknowledged. A `BUFFER 0` alone does not show that: see [knowing that data arrived](#knowing-that-data-arrived). A second `DISCONNECT` while one is waiting answers `OK` and adds nothing. A call that arrives while the teardown is under way is refused busy, from the old peer as well. |
| `ABORT` | Drop the session — queue discarded, no DISC frame, far end left to time out. The one thing it may transmit is the station's identification, once and best effort, when anything has gone out since the station last identified, as when a link is lost (see [Accepted but not acted on](#accepted-but-not-acted-on)). `OK` is answered at once. A call attempt in flight is abandoned at once, before its next transmission, and reported as `DISCONNECTED`. So is one still waiting to start, without transmitting at all, wherever it waits: behind this station's own general call, or behind anything else the link layer is doing (an identification, a frame being answered). A probe is stopped the same way, in flight or waiting, and reported as `PROBE FAILED <call> NOANSWER`. Any other request already in progress (a data block, a general call) finishes first, since the link layer serves host requests one at a time. |
| `BUFFER` | Query: replies `BUFFER <n>`. |
| `SN` | Query: replies `SN <value>` — the last measured signal-to-noise ratio, in dB over the **whole sample band** (the figure other soundcard modems report), not the in-band figure, which reads higher by a fixed amount set by the profile's carrier count: 11.5 dB on `anyradio`, 10.1 on `dataport`, 7.1 on `dataport-wide`. Answers `WRONG` before the first measurement and whenever the newest measurement is older than 60 seconds: the alternative is reporting a five-minute-old number as current, which is worse than none. |
| `BITRATE` | Query: replies `BITRATE (<mode>) <bps> BPS` — the current transmit mode and its nominal payload rate over one frame's airtime. The mode ladder sources it; it is not a promise about the channel. `WRONG` when no waveform figure exists. |
| `PATH` | Query, and a **sterna extension**: the receive-path health report. Replies a series of `PATH`-prefixed lines ending in `PATH END`: see [the path report](#the-path-report-sterna-extension). Never transmits. |
| `HEARD` | Query, and a **sterna extension** — not part of the VARA dialect, so no existing client sends it. Replies `HEARD <n>`, then one line per station heard: see [the heard list](#the-heard-list-sterna-extension). |
| `PROBE <call>` | A **sterna extension** that transmits: ask a named station to measure this station's transmit path and report what it heard. Answers `OK` immediately; the result arrives later as `PROBE`-prefixed notifications. `WRONG` while a call or another probe is in flight, as for `CONNECT`; a `PROBE` sent on reading `PROBE DONE` or `PROBE FAILED` is taken. See [the path probe](#the-path-probe-sterna-extension). |
| `PROBERESPOND ON` / `OFF` | A **sterna extension**: answer other stations' probes, or stop. **Off at startup unless `-answer-probes` was given**, and back to that when the client goes. Unlike `LISTEN`, the argument must be exactly `ON` or `OFF` — anything else answers `WRONG`, because a typo must not be what authorises a transmitter. |
| `PROBEBUDGET <seconds>` | A **sterna extension**: the shortest interval between probe answers, across all callers. Default 60, or `-probe-budget`, and back to that when the client goes. Refused with `WRONG` outside 10 seconds to 24 hours rather than clamped, so a client is never told a limit that is not in force. The floor is what the worst case is worth quoting against, since a caller does not choose the default: at 10 seconds a station answering forged probes from a fresh callsign each time transmits 8640 times in 24 hours, **9.65% duty** (13.6% counting the identification frames), against 1.6% at the default. |
| `VERSION` | Query: replies `VERSION sterna FM <version>`. A release build reports its tag; a source build that was not stamped reports the commit it was built from, as Go recorded it, for example `0.1.0-dev+d222cd04eb94`, with `-dirty` appended when the tree had changes. The version is one token, since clients split the reply on spaces. |
| `CLEANTXBUFFER` | Accepted with `OK` and **not acted on**: nothing is dropped, and data already queued drains on `DISCONNECT`. A client that needs the queue discarded must use `ABORT`. |
| `BW500` / `BW2300` / `BW2750` | Recognised — they are HF vocabulary, and an HF client may still send them — but they do not change anything, and unlike the commands [accepted but not acted on](#accepted-but-not-acted-on) they do not always answer `OK`. The `NARROW` or `WIDE` token reported in `CONNECTED` describes the carrier profile this station is actually transmitting, which is set with `-profile` when the station is started. A request that agrees with it answers `OK`; one that asks for a different profile answers `WRONG` (a number up to 2750 asks for `NARROW`, a larger one for `WIDE`), because a client cannot widen a radio by asking and answering `OK` would file the station upstream as something it is not. The number is read as `CQFRAME` reads one, digits only and more than zero, so a zero, a sign or a unit after the digits answers `WRONG`. |

### The general call

`CQFRAME` is how a station announces itself to anyone listening, and how a
client learns of a station that has not called it. It is implemented in both
directions.

- **Two forms are accepted.** `CQFRAME <sourcecall>` and
  `CQFRAME <sourcecall> <bandwidth>`. EA5HVK's published command document
  (the 2021-11-01 and 2022-02-13 editions) prints three forms:
  `CQFRAME Source BW` for HF, `CQFRAME Source` for satellite, and
  `CQFRAME Source Digi1 Digi2` for FM, with no bandwidth. The one-argument
  form is the FM form with no digipeater; that the digipeaters may be left
  out is sterna's reading of the document, not something it states. The
  two-argument form is the HF form, which sterna has always taken. Which of
  them any existing client sends to an FM modem has not been established.
- **A form naming digipeaters answers `WRONG`**, with the reason logged, and
  nothing is transmitted. A general call carries no route on the air, so the
  published FM form with `Digi1` or `Digi2` cannot be honoured, and sending
  the call direct instead would be a different transmission from the one
  asked for. The two are told apart by the second argument: one that reads
  as a bandwidth is taken as a bandwidth, and anything else in that
  position, like any third argument, is read as a digipeater. The wire
  allows a station to be named all digits or `NARROW` or `WIDE`; a
  digipeater so named is read as a bandwidth and the call is sent direct.
  No amateur callsign has that form.
- **`<bandwidth>` is accepted in either vocabulary and emitted in one.** A
  number of hertz (`500`, `2300`, `2750`, …) is the published HF form;
  `NARROW` and `WIDE` are the words this station reports in `CONNECTED`, and
  are accepted here as well. Left out, the call goes out the same way: at
  this station's own profile.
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
- **At most one call every 30 seconds.** A `CQFRAME` sent less than 30
  seconds after the last general call that keyed the transmitter, or may have,
  came back from the link layer answers
  `WRONG`, with the reason logged once per call. It is refused, not held back
  and sent later, so nothing goes out at a moment the client did not choose.
  The interval is the station's: it carries over from one client to the next,
  it runs from a call that keyed the transmitter and not from one that keyed
  nothing (see "A call that keyed nothing" below), and no command
  changes it. Without it a client that called again each time the last call
  finished kept the transmitter keyed for as long as the channel allowed. An
  identification and a general call in one transmission keep the transmitter
  keyed for 1.60 s in the slowest case for a callsign of up to ten
  characters, so a client calling as often as it is allowed keys 5.1% of the
  time.

  Thirty seconds is sterna's own figure, and it is fixed: the published
  command document gives `CQFRAME` and no interval between calls, so there
  was none to take. It is about the least a caller can usefully listen for,
  since an answer needs a person at the far end to see the call and decide to
  connect. What it costs is counted from the waveform's samples, for an
  identification and a general call in one transmission, from key to unkey at
  the default 500 ms PTT lead, 50 ms gap between the two frames and 30 ms
  tail. A general call goes out at the mode the station's rate ladder stands
  on, the configured ceiling on a station that has not held a session and
  possibly lower afterwards, so the slowest case is taken over every mode of
  every profile:

  | Callsign | Keyed, slowest case | Share of the time, calling as often as allowed |
  |---|---|---|
  | up to 10 characters | 1.60 s (`anyradio` at BPSK-1/2) | 5.1% |
  | up to 10 characters, at the default QAM16-3/4 | 0.86 to 0.94 s | 3.1% at most |
  | up to 24 characters | 2.42 s (`anyradio` at BPSK-1/2) | 7.5% |
  | the longest that can be sent: 218 characters on `anyradio`, 255 on the other profiles | 9.67 s (`anyradio` at BPSK-1/2) | 24.4% |

  The interval bounds how often a call goes out, so its share of the channel
  grows with the callsign; a station with a very long identifier pays for it
  in every identification, not only here. `go test ./internal/tnc -run
  TestWhatTheGeneralCallIntervalCosts -v` prints the figure for every profile
  and mode.

  The table is not an upper bound for every station: it is at the default
  500 ms lead. The lead can be as long as 2 seconds, set with `-txdelay` or
  lengthened by the link layer during a session for a far station that needs
  it (it goes back to the configured lead when the session ends), and a
  general call made then keys for that much longer: 3.10 s in the slowest
  case for a callsign of up to ten characters, 9.4% of the time. A station
  whose `-max-transmit` is too short for the identification and the call
  together sends them as two transmissions, each with its own lead.
- **`<sourcecall>` does not choose who transmits.** As in `CONNECT`, the call
  goes out under `MYCALL`; a client cannot pick a different callsign to
  transmit under by naming one in an argument.
- **The call identifies the station.** Identification is transmitted before the
  general call, on the same terms as any other transmission — and this is the
  case that needs it most, since a general call is typically the first thing an
  otherwise silent station puts on the air. If the identification cannot be
  transmitted, neither can the call.
- **A call that keyed nothing does not start the interval.** The 30 seconds
  bound airtime, so they run from a call that used some. A call for which
  this station transmitted nothing may be made again at once: one the channel
  never cleared for, or one given back because the station was stopping or
  busy with something else. A call that failed after the transmitter was
  keyed does start the interval, since the identification in front of it may
  have gone out; so does one whose radio cannot say whether it keyed. Whether
  anything was keyed is read from the radio's own count of its keyups, not
  from the error. A failed call that keyed nothing leaves an interval already
  running as it was.

  A client should still not call again the instant it reads `CQ NOTSENT`. A
  call waiting for the channel occupies the link layer for the 30 seconds
  carrier sense gives it, and no command interrupts that wait: `ABORT` is
  answered `OK` at once and withdraws a `CONNECT` or a `PROBE`, not a general
  call. Measured with the radio's shipped defaults on a channel that never
  cleared, the link layer acted on an abort asked for one second into the
  call 29.0 s later, and handled a frame received one second in when the call
  came back; it holds up to 32 received frames meanwhile. `go test
  ./internal/radio -run TestAGeneralCallTheChannelNeverClearedForKeyedNothing
  -v` repeats that measurement. In single runs with a second call made at
  once, the abort and eight held frames were served ahead of it, so calling
  again did not shut them out, though nothing fixes that order; it does put
  the link layer straight back into the same wait, with nothing transmitted
  either time.
- **A general call is a transmission.** It waits for a clear channel like
  everything else, and `-monitor` refuses it with `WRONG` and a logged reason.
- **A session does not refuse one.** A `CQFRAME` sent while a session is up
  is answered `OK` and transmitted like any other. Whether it should be
  refused there, as a datagram is, is an open decision; a host that is
  connected has no use for one and should not send it.
- **A call that could not be transmitted is reported: `CQ NOTSENT`, a sterna
  extension.** `OK` is answered before anything is transmitted, so without
  this line a client cannot tell a call that failed from one that went. It
  is sent once, after the `OK`, when the link layer gives the call back
  untransmitted: for example because the channel did not clear within the 30
  seconds carrier sense waits. `PENDING` and `CANCELPENDING` say nothing
  about the outcome. `PENDING` is sent as the link layer takes the call up,
  before it waits for a clear channel and before anything is keyed, and
  `CANCELPENDING` when it is done with it, so the pair brackets a call the
  channel never cleared for exactly as it brackets one that went. A call the
  link layer never took up, because the station was stopping or was busy
  with something else for the two minutes a request waits, has no bracket
  at all: `OK`, then `CQ NOTSENT`. `CQ NOTSENT` answers the request and the
  bracket reports the link layer's progress, on separate paths, so the line
  may arrive before `PENDING`, between the two or after `CANCELPENDING`; a
  call that waited for the channel has long since sent its `PENDING`.
  `CQ NOTSENT` is not among the modem-to-host lines the published
  command document lists, so it begins with a word none of those lines
  begins with, and a client that does not know it can drop it. A call that was transmitted is followed by nothing: there
  is no line for success. Whether the 30-second interval above runs from a
  call reported this way depends on whether it keyed the transmitter; the
  line does not say which, and a client that wants to call again finds out
  by asking.

Hearing another station's call produces the `CQFRAME` notification below.

### The published chat commands

The lines below are those of EA5HVK's published command document, "VARA
Protocol Native TNC Commands" (the 2022-02-13 edition, with the 2021-11-01
edition where the two differ), that a chat application written to it would
send or expect: `CHAT`, `CQFRAME` and `SN`, which the document ties to chat
use, `LISTEN CQ`, and the registration lines, which it lists among what a
modem sends to any host. Each is listed with what this station does with it,
and every deliberate difference from the document is written in its row. The
document is the only source used: nothing here rests on what any client was
seen to send, and **no chat client has been run against sterna.** The rows
follow the reading of the document made for the chat plan on 2026-12-27; the
document was not read again to write this table.

| Published line | Direction | What sterna does |
|---|---|---|
| `CHAT ON` / `OFF` | host to modem | **Implemented in part.** Listening is switched as the document says (`CHAT ON` includes `LISTEN ON`), and each data block received is followed by an `SN` line while it is on. **Accepted and not acted on:** the other properties the document gives `CHAT ON`, among them an idle session that is kept indefinitely, a handover suited to keyboard-to-keyboard use, and support for high latency. A session runs on the same timers with `CHAT ON` as without; what they amount to for a typed conversation was measured on the simulated cable on 2026-12-28 and is in [CHAT.md](CHAT.md), with the faults it turned up in how a quiet session is kept. |
| `CQFRAME <source>` | host to modem | **Implemented**, as the published FM form with no digipeater. That the digipeaters may be left out is sterna's reading; the document prints `CQFRAME Source Digi1 Digi2` for FM and the bare form for satellite only. |
| `CQFRAME <source> <bandwidth>` | host to modem | **Implemented.** The published HF form. The bandwidth is checked and not transmitted: the call goes out at this station's own profile. |
| `CQFRAME <source> <digi1> [<digi2>]` | host to modem | **Refused** with `WRONG` and a logged reason: a general call carries no route on the air, so it cannot be sent through a digipeater. |
| `CQFRAME <source> …` | modem to host | **Implemented, with a deliberate difference.** sterna reports `CQFRAME <source> <bandwidth>`, the bandwidth as `NARROW` or `WIDE`. The published FM form has digipeaters in those positions and no bandwidth, so a client reading by the document may take the word for a digipeater. Which form to emit is an open decision; a routed general call does not exist here, so there is never a digipeater to report. |
| `LISTEN CQ` | host to modem | **Accepted as `LISTEN ON`**: any argument but `OFF` turns listening on. It is in the 2021 edition only. |
| `REGISTERED <call>`, `LINK REGISTERED`, `LINK UNREGISTERED` | modem to host | **Never sent**, a deliberate difference. sterna has no registration, and a line saying a callsign is registered would read as a claim to be licensed VARA software. |
| `SN <value>` | modem to host | **Implemented, with a deliberate difference.** With `CHAT ON` one follows each data block received, as published. The document sends `SN` only while `CHAT ON` is active; sterna also sends a damped `SN` with `CHAT OFF`, on a change of about 1 dB and at most every 10 seconds (see [Notifications](#notifications)), kept so that a host which never sends `CHAT` is still told when the figure moves without polling for it. sterna also answers `SN` as a query; the document's list of commands from the host has none. |

Two things on this path are sterna's own, not taken from the document: the
30-second interval between general calls, and the `CQ NOTSENT` line for a
call that could not be transmitted. Both are described under
[the general call](#the-general-call).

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
- `HEARD <call> <last> <first> <frames> [<snr>]` — the callsign, how long ago
  its last frame was decoded, how long ago its first was, how many of its
  frames have been decoded in total, and, when there is one, the
  signal-to-noise ratio of that last frame. For example,
  `HEARD N0PEER 1m30s 12m0s 47 11.3` is a station heard ninety seconds ago,
  first heard twelve minutes ago, with 47 frames decoded since, the last of
  them at 11.3 dB. Times are **ages, not timestamps**: the dialect has no
  date vocabulary, and an age is true regardless of whose clock reads it.
  An age is one token of whole seconds, written in hours, minutes and
  seconds with the leading units that are zero left off: `0s`, `47s`,
  `1m30s`, `12m0s`, `2h0m5s`. Hours are the largest unit, so a day is
  `24h0m0s`.
- **`<snr>` is optional, and a line without it is complete.** It is in dB
  over the whole sample band, to one decimal: the figure `SN` reports, and
  it may be negative. It is left off, with no placeholder, when the station's
  last frame was registered with no measurement to give: nothing measured
  yet, or the receiver's newest measurement was of a frame whose payload did
  not decode. A reader takes the four fields after `HEARD` and treats a fifth
  as present or absent.
- **The figure is the receiver's newest measurement at the moment the frame
  was registered.** That is nearly always the frame itself, since a frame is
  registered within milliseconds of being decoded. It is not guaranteed:
  measurements do not yet travel with the frames they describe, so if this
  station was transmitting or waiting for the channel while frames from two
  stations arrived, the earlier station's line can carry the later one's
  figure. Read it as a guide to how well a station is heard, not as a
  measurement to act on.
- **A frame repeated by a digipeater is measured as the digipeater sent it**,
  so for a station heard through a relay the figure says how well the relay
  is heard, not the station.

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

### The path report (sterna extension)

`PATH` queries the passive path analyser: every decoded frame — including the
frames whose payloads failed, which are the measurements that matter most — is
a measurement of the receive path on every carrier of the profile in use (36 on
`anyradio`, 50 on `dataport`, 99 on `dataport-wide`), and the modem
accumulates a bounded, memory-only window of them. `PATH` never transmits,
which is what makes it safe on a socket that can otherwise key a transmitter.

Every reply line begins with the word `PATH`, because the dialect has no
versioning: a client that does not know the word drops the line instead of
desynchronising. Every field is a number this station computed or a token from
a closed set — nothing that arrived off the air is echoed to this socket.

```
PATH PROFILE DATAPORT 375 2672 50
PATH FRAMES 14 AGE 12
PATH SNR 21.4 11.3
PATH HUM 50 49.96 27.2 AGE 12
PATH VERDICT GROUPDELAY 375 703 CONF HIGH
PATH SUGGEST ANYRADIO 1031 2672 CELLS 30 42
PATH CARRIER 375 +9.8 -14.2 D
PATH CARRIER 422 +9.1 -11.0 P
...
PATH END
```

- `PATH PROFILE`: the carrier profile in use, its band edges in hertz, and its
  carrier count.
- `PATH FRAMES <n> AGE <seconds>`: how many measurable frames have been heard
  and how old the newest is. **Zero frames is reported as zero frames** —
  `PATH FRAMES 0 AGE -1`, then `PATH END`, with no verdict and no suggestion,
  because no number is ever derived from noise to fill a field. Only a
  `PATH HUM` line may come between, because it is not measured on frames.
- `PATH SNR <in-band> <wideband>`: the one absolute line, omitted when the
  newest measurement is older than the 60-second staleness window.
- `PATH HUM <grid> <fundamental> <dB> AGE <seconds>`: a hum comb heard on the
  received audio under the far carrier — the mains grid it sits on (50 or 60,
  or `-` for a comb on neither, as a conventional generator's is), its
  fundamental in hertz, how far its lines stand over the noise between them,
  and how long ago a minute of audio last showed it. It stands from that
  minute until a minute holding at least 5 s of far carrier shows none; a
  quiet channel is no evidence either way, since hum shows only under a
  carrier. It is the comb the station logs as a warning (see
  [TESTING.md](TESTING.md)), and it comes after `PATH FRAMES 0` too: a
  station whose frames the hum is killing is the one that most needs to hear
  about it. No comb, no line.
- `PATH VERDICT <class> <lo> <hi> CONF <HIGH or LOW>`: the fault class (one of
  GROUPDELAY, ROLLOFF, DISTORTION, WEAK), the band it names in hertz, and
  whether the block-CRC map corroborates it. Verdicts name a band and a
  profile, never a component of anyone's station.
- `PATH SUGGEST <profile> <lo> <hi> CELLS <kept> <had>`: the widest catalogue
  profile whose carriers all measured usable. It can only ever be narrower
  than the profile in use — there is no evidence about carriers nobody
  transmitted on. **Nothing is applied automatically, ever**: both ends must
  be restarted on the new `-profile` together, and the report only advises.
- `PATH CARRIER <hz> <level> <mer> <P or D>`: one line per carrier. Both
  figures are dB **relative to this station's own mid-band** — level never
  appears anywhere without the quality figure beside it. P marks pilot
  carriers, whose quality figure is decision-free.

### The path probe (sterna extension)

`PATH` above measures what this station *receives*. A receiver is structurally
blind to its own transmitter, so it cannot answer the question an operator
bringing up a new station actually has: what does my audio sound like when it
arrives? `PROBE <call>` asks a named station to answer it — the far station
measures the probe frame as it decodes it and sends the measurement back.

```
PROBE N0PEER
OK
PROBE PENDING N0PEER
PROBE RESULT N0PEER DATAPORT BPSK-1/2 11.3 GROUPDELAY ANYRADIO
PROBE DONE N0PEER
```

- `PROBE PENDING <call>` — the request has reached the link layer. It is sent before any probe frame, so it arrives even when the probe is then refused (for example during a session, below).
- `PROBE RESULT <call> <profile> <mode> <snr> <verdict> <suggested profile>` —
  the answering station's carrier profile as named by *this* station's
  catalogue, the mode the measured frame used, the signal-to-noise ratio over
  the whole sample band (the same figure `SN` reports), the fault class, and
  the profile the analysis recommends. Any field this station cannot name is a
  single `-`; a profile it does not have in its own catalogue is one of those,
  and the measurement is still valid.
- `PROBE DONE <call>` — the result above is complete.
- `PROBE FAILED <call> NOANSWER` — nothing answered inside 45 seconds. **This
  is indistinguishable from the station running a different carrier profile**,
  and from every reason a station has for not answering: over budget, inside
  your cooldown, in a session with somebody else, or unable to fit an answer
  into its own waveform. All of them are silent by design, because a refusal
  would itself be a transmission. It also ends a probe that `ABORT` stopped:
  one already under way, after `PROBE PENDING`, and one still waiting behind a
  general call, which never sent a frame and so never sent `PROBE PENDING`
  either.

Per-carrier rows are deliberately not sent here. `PATH` is the query that
carries them, for the receive direction, and adding a second multi-line
carrier report to a socket that already has one buys nothing.

**`sterna run -probe <call>` prints more than this socket carries**, to the
operator's terminal and not to a client. After the line saying what the far
station heard (the mode and both signal-to-noise figures), an answer that
carried its per-carrier levels is printed as a path report: the carrier
table, the block map, the verdict and the suggestion. Two lines of that
report are about levels, one for each direction, and a third says so when
they differ. With the levels of the fault this was written for (2026-09-03),
as the renderer prints them:

```
  measured with 6.5 dB of converter headroom  — under the waveform's 14.5 dB crest factor, so its input may be overloaded
  the answer arrived here with 16.0 dB of converter headroom
  LEVELS DIFFER by 9.5 dB between the two directions: N0PEER's input ran that much
    closer to full scale hearing you than this station's input did hearing N0PEER.
    It is short of headroom. Either N0PEER's receive gain is high or your transmit audio
    is: have one turned down and probe again before believing a verdict.
    The figure is the loudest thing each input held, so it cannot say which.
```

The first is the far station's input while it heard the probe, stated in its
answer; the second is this station's own while the answer arrived. Each is
how far the loudest thing that input held stood under full scale. Where the
two differ by 8 dB or more the report adds a sentence beginning `LEVELS
DIFFER by`, naming the input that ran closer to full scale. It tells the
operator to have something turned down only where that input is short of
the crest factor, and then names both candidates, that station's receive gain
and the other's transmit audio, because a held peak cannot choose between
them; with headroom to spare at both ends it says the two are set
differently and that this is not a fault by itself. A figure nobody reported
prints no line and compares nothing.

An answer that had to shed its level curve to fit (below) prints "no
per-carrier shape in that answer" and neither level line. At the shipped
QAM16-3/4 ceiling nothing is shed; a responder run with `-mode BPSK-1/2` on
`anyradio` drops the block map from eleven characters between the two
callsigns and the level curve, and with it both level lines, from thirteen
(twelve and fourteen for an answer that states no headroom). The 8 dB rests on
one fault, of 2026-09-03, and neither it nor the wording has been confirmed on
the air.

**What the caller may ask for, in full:** a measurement, from one named
station. No field in the probe payload says where the answer should go, how
large it should be, or how many there should be, and there will not be one — a
redirect field would turn every listening amateur station into a traffic
reflector aimed at a third party.

That is a statement about the payload, and the payload is not the whole frame.
Nothing here is authenticated, and **the answer is addressed to the callsign the
probe claims to come from**: forge that field and you make somebody else's
station transmit towards a third party who never asked, at up to ×2.8 the
airtime of the probe itself. What bounds it is the responder's own budget — one
answer per interval, whoever asks — the fact that a PONG arriving at a station
that asked for nothing is dropped where it lands, and the frame limit, which
caps how much airtime a caller can buy by giving itself a long callsign.

**A measurement that will not fit is not sent.** The answer is one frame, and on
narrow profiles a full report between two long callsigns can exceed it. The
answering station drops the block map first and the per-carrier level array
second — never the scalars or the quality array — and if it still will not fit,
it says nothing. A caller that gets no level array gets `NONE` for the verdict
and `-` for the recommendation: without it there is no discriminator between
roll-off and group delay, and a guess is worse than a gap.

**Rate limits, both directions.** The caller sends at most two probes per
request, at least 30 seconds apart per station, one request at a time. The
answering station answers one caller at a time, once per `PROBEBUDGET` across
all callers, and ignores a caller for 60 seconds after answering it — a figure
it reports back, so an honest caller learns the policy on its first success.
Refusals are silent and logged at debug level: a refusal is a transmission, and
a limiter that answers "I will not answer" has limited nothing.

**Answering is a transmission by this station.** It obeys carrier sense and the
transmit-time cap like everything else, `-monitor` refuses it, and the station
identifies before answering when its identification timer has lapsed.

**And it never happens during a session.** A probe can occupy a station for 45
seconds, which would starve a connected peer past its own timeouts, so `PROBE`
issued while this station is connected is refused by the link layer — the
client gets its `OK`, then `PROBE PENDING <call>`, then `PROBE FAILED <call>
NOANSWER`, and nothing is transmitted. An *incoming* probe is refused for the same reason and just as
silently. Otherwise a stranger, rather than the operator, would be the one
deciding to spend a live link.

### Datagrams (sterna extension, proposed for sharing)

A datagram is a short message to every station in range, outside any session:
the thing a group chat or a bulletin needs and a session between two stations
cannot give. Nothing acknowledges one, repeats it or routes it. The modem
sends it once and reports that it left the transmitter; whether anybody
decoded it is not known to either end.

**These are not VARA commands**, and no VARA modem answers them. They are a
sterna extension, shaped so that they could be shared: the lines follow the
`DATAGRAM` command-port lines proposed for vardeFM, another open modem (its
issue #26), as that proposal stood when it was read on 2026-12-27. Nothing
has been agreed with that project, the proposal was not on its main
branch then, and the frames the two modems put on the air are different, so a
datagram from one is not decoded by the other. What is the same is what a
chat program would write to either. On the air a datagram is sterna's own
BEACON frame (`docs/SPEC.md` §30.15). It is not AX.25.

Host to modem:

| Line | Answer |
|---|---|
| `DATAGRAM OFF` | `OK`. No more `DATAGRAM RX` lines, and no sending. The outcome of a datagram already answered `OK` still arrives. |
| `DATAGRAM ON` | `OK`. From now on this client is sent a `DATAGRAM RX` line for each datagram decoded, and may send. Accepted under `-monitor`. |
| `DATAGRAM <kind> <base64> <ref>` | `OK`, and then exactly one `DATAGRAM SENT <ref>` or `DATAGRAM FAILED <ref> <reason>`. `WRONG`, with nothing following and nothing transmitted, when the client has not sent `DATAGRAM ON`, a field is missing or malformed, or the kind is not one this station sends. |

Modem to host. `DATAGRAM RX` is written only to the connection that sent
`DATAGRAM ON`, and only while that is in force. `DATAGRAM SENT` and
`DATAGRAM FAILED` are written to the connection that sent the datagram and
to no other, exactly once, also after `DATAGRAM OFF`:

| Line | Meaning |
|---|---|
| `DATAGRAM FAILED <ref> <reason>` | It was not sent, or cannot be vouched for. |
| `DATAGRAM RX <source> <kind> <snr> <base64>` | A datagram was decoded. Always the two words and these four fields. |
| `DATAGRAM SENT <ref>` | The frame left this transmitter. Nothing more: no station is known to have decoded it. |

The fields:

- `<base64>` is the content: RFC 4648 section 4, the standard alphabet, with
  `=` padding, one token, canonical (unused trailing bits zero). A token that
  is not all of that answers `WRONG`, and so does empty content. Up to 128
  octets may be sent, which is 172 characters. A received token is at most
  564 characters, 423 octets: a datagram with more content is dropped and
  not reported. With a source of at most 255 octets a `DATAGRAM RX` line is
  under 900 octets.
- `<kind>` says what the content is, as a decimal number 0 to 255 written
  one way: one to three digits, no sign, no leading zero. **This command
  sends only kind 2**: octets the application defines, to which the modem
  attaches no meaning. Any other kind in a send answers `WRONG`. Received,
  every kind is reported with its number, so a client must check the kind
  before it reads the content: 3 is the data of a KISS frame, sent by a
  station's [KISS port](#the-kiss-port-sterna-extension), and 0 and 1 are
  held for AX.25 forms and are not sent by sterna.
- `<ref>` names the datagram in its outcome line. The client chooses it: 1
  to 32 characters from `A-Z a-z 0-9 . _ -`. It is echoed exactly, is never
  sent on the air, and is not checked for uniqueness.
- `<snr>` is the figure the `SN` line gives, to one decimal, or `-` when
  there is no measurement younger than 60 seconds. It is the receiver's
  newest measurement and is not tied to this frame.
- `<source>` is the sending station's callsign as it sent it: one field,
  not necessarily ASCII (see [Notifications](#notifications)). Nothing
  authenticates it: any station can send a datagram under any callsign.

The reasons, a closed set. A client treats a word it does not know as a
failure.

| Reason | Meaning | Starts the 30 seconds |
|---|---|---|
| `BUSY` | A session is up, being set up or torn down; or a call, a probe, a general call or another datagram of this station's is in flight. | No |
| `MONITOR` | The station is receive-only (`-monitor`). | No |
| `NOTKEYED` | Nothing was transmitted: the channel did not clear in 30 seconds, the station was stopping, or the link layer was busy with something else and did not take the datagram up within 5 seconds. | No |
| `RATE` | Less than 30 seconds since the last datagram that keyed the transmitter. | No |
| `TOOLONG` | More than 128 content octets; or the frame does not fit this station's waveform or its `-max-transmit`; or the transmission would keep the transmitter keyed for more than 5 seconds. | No |
| `TXERROR` | It failed after the transmitter was keyed, or the radio cannot say whether it keyed. The identification may have gone out. | Yes |

```
DATAGRAM ON
OK
DATAGRAM 2 aGk= m1
OK
DATAGRAM SENT m1
DATAGRAM 2 aGk= m2
OK
DATAGRAM FAILED m2 RATE
DATAGRAM RX N0PEER 2 11.3 aGk=
DATAGRAM RX N0PEER 2 - aGk=
```

What the modem does with one:

- **It identifies.** The station's identification goes out in front of every
  datagram, in the same transmission, under `MYCALL`. If the identification
  cannot be sent, neither is the datagram.
- **It waits for a clear channel**, like every transmission, and gives up
  after 30 seconds of a busy one (`NOTKEYED`).
- **It is never queued and never sent later.** A datagram that cannot go
  when it is asked for fails with a reason and is forgotten; the client
  decides whether to send it again. Without that a datagram asked for while
  a call was being set up would go out when the call ended, at a moment
  nobody chose. `ABORT` does not withdraw one already taken up, and nor does
  the client leaving: it is one bounded transmission, as a general call is.
- **Not during a session.** A datagram is refused `BUSY` while a session is
  up or a call is in flight. Datagrams are *received* during a session.
- **No `PENDING` and `CANCELPENDING` around it.** `PTT ON` and `PTT OFF`
  show the transmission, and the outcome line reports it.
- **At most one every 30 seconds**, counted from the end of the last one
  that keyed the transmitter or may have. One that keyed nothing does not
  count, so after `NOTKEYED`, `TOOLONG`, `BUSY` or `MONITOR` a client may
  try again at once. The interval is the station's: it carries over from
  one client to the next, it is shared with the KISS port, and **no command,
  flag or setting changes it**. It is not the general call's interval. The
  two are counted apart, so a general call may follow a datagram at once,
  and a datagram a general call.
- **At most 5 seconds keyed**, identification included. The keyed time grows
  with the callsign, with `-txdelay` and with a slower mode, so the interval
  alone would not bound a station's share of the channel; with this it is at
  most 5 seconds in every 35, 14.3%, whatever those are. No command changes
  this either.

What a datagram costs, counted from the waveform's samples: the
identification and 128 content octets in one transmission from a callsign of
ten characters, from key to unkey at the default 500 ms PTT lead, 50 ms gap
and 30 ms tail, and the share of the time a client sending as often as it is
allowed keeps the transmitter keyed. A datagram goes at the calling rung,
QPSK-1/2, the mode a call is made at; a station run with `-adapt=false`
sends it at its pinned mode, and one whose last session ended at BPSK-1/2
sends it there.

| Mode | anyradio | dataport | dataport-wide |
|---|---|---|---|
| QAM16-3/4 | 1.21 s, 3.9% | 1.10 s, 3.5% | 0.94 s, 3.1% |
| QAM16-1/2 | 1.40 s, 4.5% | 1.23 s, 3.9% | 1.01 s, 3.3% |
| QPSK-3/4 | 1.60 s, 5.1% | 1.38 s, 4.4% | 1.10 s, 3.5% |
| QPSK-1/2, the calling rung | 2.01 s, 6.3% | 1.66 s, 5.2% | 1.23 s, 3.9% |
| BPSK-1/2 | 3.21 s, 9.7% | 2.53 s, 7.8% | 1.66 s, 5.2% |

On anyradio at BPSK-1/2, the slowest case: a callsign of 24 characters keys
for 4.03 s, 11.8%; a 2 s lead (`-txdelay 2s`, the longest) for 4.71 s, 13.6%;
and a station that has to send the identification and the datagram as two
transmissions for 3.69 s, 10.9%. Three cases that pass 5 seconds there, and
so answer `TOOLONG` for a full datagram while a shorter one still goes: 24
characters at a 2 s lead (5.53 s), two transmissions at a 2 s lead (6.69 s),
and a callsign of 64 characters (5.62 s). At the calling rung the first
keys for 3.90 s and the third for 3.21 s, and only the second still passes
it, at 5.49 s. `TestWhatTheDatagramIntervalCosts` holds every figure here.

**How much content this station can send** is not always 128 octets, and
there is no query for it: `TOOLONG` keys nothing and starts no interval, so
a client that gets it may send a shorter datagram at once. The frame a
station can transmit is fixed by the mode it was started at (`-mode`), and a
datagram needs 15 octets and the callsign beside its content:

| Started at | anyradio | dataport | dataport-wide |
|---|---|---|---|
| QAM16-3/4 (the default) | 448 | 640 | 1280 |
| QAM16-1/2 | 288 | 416 | 864 |
| QPSK-3/4 | 224 | 320 | 640 |
| QPSK-1/2 | 128 | 192 | 416 |
| BPSK-1/2 | 64 | 96 | 192 |

So with a ten-character callsign a station started at QPSK-3/4 or above
sends the full 128 octets on every profile; anyradio started at QPSK-1/2
sends at most 103 and at BPSK-1/2 at most 39, and dataport started at
BPSK-1/2 at most 71. Every station *receives* a datagram of any length up to
423 octets whatever it was started at.

Differences from the proposal's lines, as they were recorded
(`DATAGRAM type base64 [ref]`, `DATAGRAM SENT ref`, `DATAGRAM FAILED ref
reason`, `DATAGRAM RX source type snr base64`, `DATAGRAM ON|OFF`): **the
reference is required here**, where the proposal has it optional. With no
reference the base64 token would be the last field of the line, and a
command line whose last field begins with the five characters of an HTTP
version closes the connection (see [Conventions](#conventions)); all five are
in the base64 alphabet. A host that always sends a reference works with both
shapes. Nothing else differs in shape. The reason words, the reference's
alphabet, the base64 variant, the `-` for no measurement, the canonical
number and that the command sends only kind 2 are sterna's choices where the proposal,
as recorded, gave none. A modem without datagrams answers `WRONG` to
`DATAGRAM ON`, sterna before this included, so a host can probe for them.

Since that reading, on 28 December 2026, a level on the send line and a level
field on `DATAGRAM RX` were proposed in the same issue, not yet decided there.
Sterna has neither: a datagram goes out at the calling rung.

### Accepted but not acted on

These are accepted with `OK` so clients initialise cleanly, and are listed here
rather than quietly pretended:

`PUBLIC`, `CWID`, `COMPRESSION`, `P2P`, `WINLINK`, `RETRIES`, `CALLINT`,
`IGNOREKISSDCD`, `CLEANTXBUFFER`.

`CWID` and `CALLINT` are ignored because identification is not the client's to
schedule, or to turn off. The station identifies in clear text under its
callsign: `-mycall`, or one a client has set with `MYCALL`, which holds until
no client is left on the command port and the teardown of a session the last
one left up has ended, and to the end if the station is stopped with a client
still connected. It identifies before every call, and again at the end of
one that opened no session if a CONNECT has gone out since; when it answers
one, refusals included; before every general call; at the end of every session;
and during a session whenever nine minutes have passed since it last did,
never more than ten minutes apart while the channel lets it transmit. The
identification sent with a refusal does not restart those nine minutes: the
one a session brings also tells the far station this one is still there,
which a refusal's does not, so a station that has refused a call mid-session
identifies again when it would have without it. A
probe, an answer to one and a frame repeated for others carry an
identification too when nine minutes have passed, and are followed by one
when those nine minutes are up if they did not carry it: a station with no
session identifies on the same interval for as long as it has sent something
since it last did, and otherwise stays silent. A session that ends without
a teardown — the link lost, the far station no longer heard, an `ABORT` — is
identified once if anything has gone out since the last identification, and a
station stopped mid-session sends its identification with a DISC frame. Each
of those is given five seconds to find the channel clear. One that does not is
tried again every thirty seconds until it goes out, except by a station that is
stopping, which has the one attempt.

Arguments accepted and not read:

- the `<mycall>` of `CONNECT` and the `<sourcecall>` of `CQFRAME`. Both go out
  under `MYCALL`, whatever the argument names. Any one token may stand
  there, so a host that does not know the station's callsign writes a
  placeholder.
- the `<bandwidth>` of `CQFRAME`, when one is given, beyond being checked:
  the call goes out at this station's own profile (see
  [the general call](#the-general-call)).

And on the data socket, bytes written while no session is up are discarded
rather than queued: see [the data socket](#the-data-socket).

### Routes and the relay

`CONNECT … VIA …` — digipeated paths — is **accepted and carried**, up to two
hops, matching VARA FM's form. The path travels on every addressed frame of
the session as a **critical** extension, and a call arriving at its
destination is answered along the same route reversed.

**The relay exists and is off by default.** A station started with
`-digipeat` forwards frames that name it as the next hop; one without it does
not, however plainly it can hear them. That default is not timidity: a
digipeater keys *its own operator's* transmitter to carry somebody else's
contact, so carrier sense, the transmit guard and station identification all
apply to a repeated frame exactly as they do to the station's own — and the
operator is responsible for what it repeats.

It repeats what calls and sessions are made of (a call and its answer, data
and its acknowledgements, a teardown, and identification) and nothing else: a
general call, a datagram or a path probe that names it is not repeated, and
neither is a frame it sent itself. And it gives other stations a bounded
share of its transmitter: ten minutes keyed at once, and one second in ten
after that. That is about 190 kB through the relay on `anyradio` at
QAM16-3/4, 40 kB at BPSK-1/2, for everybody who uses it together. When it is spent the relay stops repeating, logs a warning at most
once a minute, and starts again as the time comes back; the two ends see a
relay that has gone quiet. No flag or command changes the figures, because
nothing in a frame tells the relay a stranger's traffic from its friends'.

Within that, a frame the relay is named to carry is repeated every time it is heard —
there is no duplicate suppression. The relay is the two ends' only path and
never learns whether its earlier repeat arrived, so a frame heard again is a
retransmission to carry, not a copy already delivered. Measured in the test
harness, with a lossy second hop: a 30-second suppression window let a single
lost onward copy of a call swallow every retry and kill the routed session.
The far end already tolerates a repeat — a call it has answered is answered
again, and a data frame it already holds is dropped by sequence reassembly —
so repeating a true duplicate costs only airtime, where suppressing a
retransmission costs the session. A route this station cannot read is not
repeated at all, because a relay that guesses at a route delivers a frame
somewhere nobody chose.

What the relay heard in one transmission it repeats in one, with its own
identification at the front when due: it waits for carrier sense to clear and
then repeats every frame it has decoded by then. Repeated a keyup per frame,
as the relay once did, the relayed CONNACK followed a carrier drop by
0.5–0.6 s, inside the 0.86–0.93 s for which one bench radio stays deaf after
any incoming carrier drop — a figure measured between two stations on
2026-09-25, not through a relay. **That grouping is only as good as carrier
sense.** An FM carrier arriving through an open squelch makes the audio
quieter, not louder, and carrier sense once read that as a clear channel: the
relay keyed over the rest of the sender's transmission after the first frame
it decoded. Carrier sense now reads that quiet as a busy channel too.
Replayed over the open-squelch recordings of 2026-09-25 to 28, made between
two stations, a relay that had decoded a frame with more of the same
transmission to come would have waited it out in 76 of 76 cases, against 2
before. Two limits remain. On the data-port profiles a far station whose
frames arrive as loud as the hiss reads clear while they play: those profiles
leave no band under the lowest carrier to hear the quiet in, which `anyradio`
has, and a data port has no squelch to close (`docs/FIELD-TEST.md` step 11).
And on a path where the far carrier quiets the hiss only a little, carrier
sense can still read clear: in the one run of 2026-09-28 flagged as a
degraded path, 4 of 6 requests made over the far carrier still keyed. The
relay itself has not been tried on the air — it needs a third station.

Every routed frame names the station that first sent it, so a station hearing
its own traffic come back off a relay recognises it and does not act on it —
session frames carry no callsign otherwise, and without that mark a station
would accept its own data as the far end's.

Two properties hold today and must survive whatever implements the relay:

- A station **does not answer a call that has not finished travelling**, even
  when it can hear it perfectly and its own callsign is on the envelope.
  Answering would hand the caller a contact by a route that was never taken.
- The path extension is **critical**, so a station that does not understand
  routing refuses the frame with `ReasonUnsupportedCritical` rather than
  delivering it as though it had arrived directly.

Both exist because the alternative — flattening a path into a direct call —
either fails, or, worse, succeeds when the target happens to be audible,
giving the operator a contact they did not ask for by a path they did not
choose.

A `VIA` clause with no path, or one naming more hops than the format carries,
is refused with `WRONG` before the call is accepted. One naming the destination,
this station (including one of its aliases), or the same relay twice is caught
one layer deeper: the call is accepted with `OK` and then refused by the link
layer, which reaches the client as `DISCONNECTED` with nothing transmitted.

### What a gateway reports upstream

`CONNECTED` ends with `NARROW` or `WIDE` because that is how VARA FM reports
bandwidth, and BPQ32 reads that token. sterna's code is written on the
understanding that BPQ32 maps it onto Winlink CMS mode numbers, which is why a
number of hertz is never reported. **That understanding has not been verified
for sterna**, and neither has what follows from it: which mode name or number
BPQ32 and the CMS record a sterna session under, and what a gateway's channel
listing then says. If the only FM modes a VARA-dialect port can be recorded as
are VARA FM's, a gateway running sterna would be listed as VARA FM — the one
place a directory sees, and exactly what the paragraph at the top of this page
rules out.

Until it has been checked — from BPQ32's source, or from the CMS record of a
session through a test gateway — **no gateway should rely on sterna for
Winlink traffic**, and none may be listed in a Winlink channel list under a VARA
mode. If no honest mapping exists, the answer is to raise it with the BPQ32 and
Winlink maintainers, not to report something else.

## Notifications

Sent unsolicited on the command socket, interleaved with command replies.

**A connection is sent nothing until it has taken the port over**, which it
does with the first command it sends that this station knows (see
[Robustness](#robustness)). Until then it gets no `BUFFER`, no `IAMALIVE` and
no other line but `WRONG` to a command this station does not know, and the
lines go to the client it has not yet displaced, if there is one. A client that waits to be spoken to before it sends anything
therefore waits for ever; one that starts with `MYCALL` or any other command
is told `BUFFER` within about half a second of it.

| Notification | Meaning |
|---|---|
| `PENDING` | A call addressed to us has been decoded, **or** the link layer has taken up a general call of ours: before it waits for a clear channel, so before anything is keyed, and also ahead of a call that then cannot be sent. Hosts pause channel scanning on this. The line does not say which of the two it is: a host with a general call of its own outstanding cannot tell a station calling it from that call, least of all when `CQ NOTSENT` has arrived first. What tells a host that it has been called is `CONNECTED`. |
| `CANCELPENDING` | That call did not complete, or the link layer is done with the general call, sent or not. **Releases** the pause above — a host that never sees it stays parked. Always bare, with no callsign: the dialect specifies the exact string, and a client matching it exactly would never release its scan pause if anything were appended. (An earlier revision of this table showed a callsign argument; the code has never sent one.) |
| `CQFRAME <sourcecall> <bandwidth>` | Another station's general call was decoded. `<bandwidth>` is what **they** advertised, since it is what a client needs to decide whether it can work them; it is reported as `NARROW` or `WIDE` whichever vocabulary they used, and a token in neither vocabulary is reported as `NARROW` with a logged warning. A call whose source callsign is empty is not reported at all — the notification has three fields or none, and a client splitting on whitespace would otherwise read the bandwidth as the caller. |
| `CONNECTED <caller> <called> [VIA <d1> [d2]] <bw>` | Session established. Callsigns are in **call order**: caller first. A routed session names its digipeaters after the callsigns and before the bandwidth, VARA FM's own form; a direct one omits the clause entirely. Each station names the route **its own** frames take, so the two ends of a two-hop session report the hops in opposite order — that is the honest reading, since a route is directional and "we got through" is a different fact from "we got through via the hilltop". The second field is the callsign that was actually called, which is how hosts route a session to an application. `<bw>` is `NARROW` or `WIDE` — VARA FM names bandwidths in words where VARA HF uses a number of hertz, and BPQ32 reads the token, so a number here, which is HF vocabulary, risks an FM station being filed upstream as something it is not. What BPQ32 does file a sterna session as is unverified: see [what a gateway reports upstream](#what-a-gateway-reports-upstream). |
| `CQ NOTSENT` | A **sterna extension**: a general call answered `OK` was not transmitted. It goes to the client connected when the call comes back, which after a reconnect is not the one that asked. See [the general call](#the-general-call). |
| `DATAGRAM FAILED <ref> <reason>` | A **sterna extension**: a datagram answered `OK` was not sent, or cannot be vouched for. Only to the connection that sent it. See [datagrams](#datagrams-sterna-extension-proposed-for-sharing). |
| `DATAGRAM RX <source> <kind> <snr> <base64>` | A **sterna extension**: a datagram from another station was decoded. Only to a client that has sent `DATAGRAM ON`. Dropped, not held, for a client that is not reading. |
| `DATAGRAM SENT <ref>` | A **sterna extension**: a datagram answered `OK` left this transmitter. Only to the connection that sent it. |
| `DISCONNECTED` | Session ended, or a connect attempt failed. Both, deliberately: the dialect has no distinct failure code and clients infer failure from context. |
| `BUFFER <n>` | Bytes accepted from the client but not yet acknowledged by the far end — including what the modem has read from the data socket and not yet handed to the link layer, so it does not dip to 0 between two pieces of one long write. It reaches 0 only once the modem has found the data socket empty. Bytes still in the client's own socket buffer cannot be seen from this side. Repeated identical values are suppressed, and the suppression resets when a client takes the port over, so every client is told the current value, `BUFFER 0` when nothing is queued, within about half a second of its first command without asking. This is the only flow-control signal clients have; they block on it. |
| `PTT ON` / `PTT OFF` | The transmitter was keyed or released. Hosts that own rig control act on these. They are written apart from every other line, `BUSY` excepted, so that nothing holds them up, and so have no guaranteed order against the rest: a `PTT ON` can be read before the `PENDING` of the call it belongs to. A keyup refused because an earlier release failed (see [SECURITY.md](../SECURITY.md), "Known limitations") sends neither; the station is stopping at that point, and the client next sees its connections close. `PTT OFF` after a stop signal cut a transmission short comes when the sound card has finished the audio it was handed, which is later than the release itself; with `-ptt none` nothing is released, and a VOX radio transmits until that audio ends. |
| `BUSY ON` / `BUSY OFF` | Channel occupancy changed. Both edges are always sent — a missing clear edge leaves a client blocked forever. The one exception is a client 64 or more edges behind on reading, which is sent the current state when it catches up rather than every edge it missed: see [Robustness](#robustness). The edges report what the receiver last heard. Carrier sense also holds a transmission while it has no current reading of the channel (for about a second after the station's own transmission unless it decodes another station's frame sooner, for as long as the sound card delivers no audio, and for as long as the receiver runs behind the audio), and no edge is sent for that: a client can see `BUSY OFF` standing while a transmission waits, or fails after 30 seconds. A sound card that delivers nothing for five minutes, from the start or later, stops the station, and the client's connections close. |
| `SN <value>` | Unsolicited signal-to-noise update, wideband, same figure as the query. **While `CHAT ON` is in force**, one follows every data block received in a session, as the published command document describes; a block with no measurement younger than 60 seconds behind it gets no line, where the query would answer `WRONG`. The figure is the receiver's newest measurement, which is not tied to that block. **Otherwise**, and between blocks, it is sent only on a change of about 1 dB and at most every 10 seconds, on the same precedent as the `BUFFER` suppression of repeated identical values. Unlike `BUFFER`, this suppression is **not** reset when a client takes the port over, so a freshly connected client should query `SN` once and will then be notified only of subsequent changes. The damped line with `CHAT OFF` is a deliberate difference from the published document, which sends `SN` only while `CHAT ON` is active: see [the published chat commands](#the-published-chat-commands). |
| `IAMALIVE` | Sign of life, sent every 60 seconds whether or not anything else has been sent. |

**What a line can contain.** No free text from the air reaches the command
socket of a client that has not asked for it. For a client that never sends
`DATAGRAM ON`, the only strings on it that another station chose are
callsigns: the far station in `CONNECTED`, the digipeaters after its `VIA`,
the caller in `CQFRAME`, and the stations in `HEARD`. A callsign that gets this far is
valid UTF-8 of at most 255 octets with no whitespace, control or format
character in it, because a frame carrying any other is not decoded at all; so
it is always exactly one field, it is not necessarily ASCII, and its case is
as the station sent it. Everything else is a number this station computed or
a word from a fixed set compiled into it: a bandwidth heard in a general call
is mapped onto `NARROW` or `WIDE` and never echoed, and a probe result names
profiles and verdicts from this station's own tables. The callsign in the
`PROBE` lines is the one the client asked for.

A client that has sent `DATAGRAM ON` is also sent content another station
chose, in `DATAGRAM RX` lines and nowhere else, and always as one base64
token: the alphabet has no whitespace and no control character, so no
content can end a line or begin a field. The source in that line is a
callsign as above, the kind and the signal-to-noise figure are numbers this
station wrote, and the line always has its two words and four fields. What the token decodes
to is arbitrary octets from a station nothing authenticates, and is the
client's to treat as that. There is no other path by which a message
composed by another station could appear as a line here.

## The data socket

Port 8301 carries session payload as a **raw, unframed byte stream** in both
directions. There is no length prefix and no delimiter; segmentation is entirely
the modem's business. Do not invent framing here.

**Bytes written while no session is up are discarded**, not queued for the next
one: there is nobody to send them to. Nothing on either socket says so; the
station logs the first refusal and, when the client next has something accepted
or closes the data connection, how much was discarded in all.

**What is written in a session goes to that session's station or to nobody.**
The stream has no marks in it, so the modem goes by the lines on the command
socket: only octets written after `CONNECTED` was sent belong to the session it
announces. When a session ends, whatever of a write has not been transmitted is
discarded, wherever it is: in the modem, in the socket, or still leaving the
client. Another station's call may already have been answered by then, and its
`CONNECTED` is held back until the data socket has been read empty, at the
earliest half a second after the `DISCONNECTED` before it, and half a second
after the last octet that had to be discarded. The call itself is
not held up: the caller has its answer. So a client

- MUST NOT write for a session before it has read its `CONNECTED`;
- MUST stop writing when it reads `DISCONNECTED`, and MUST do so within half a
  second of being sent it. Data it writes for the old session later than that,
  after a pause of half a second or more, cannot be told from data for the
  next;
- may keep one data connection open for as long as it likes or open a new one
  for each session. Both are safe. One that opens a new one, closing the old at
  `DISCONNECTED` and opening the next at `CONNECTED`, leaves nothing to
  timing on its own side.

A client that is still writing, with no pause of half a second, five seconds later has its data
connection closed, with a warning in the log, and the new session goes on
without one until the client opens another.

**The two sockets have no order between them for a reader.** The modem writes a
session's `CONNECTED` before its first data and `DISCONNECTED` after its last,
but on two connections, so a client can read data before the `CONNECTED` it
belongs to, or after the `DISCONNECTED`. A client that shows data under a
callsign has to allow for both.

**Received data that cannot be delivered ends the session.** By the time it
reaches this socket the link layer has decoded it, checked it and acknowledged
it, so the far end believes it was delivered. If no client is attached to the
data port, or a write to the client fails — 30 seconds without the client
reading, once its socket buffers are full — sterna closes the data connection,
so the client sees its stream end rather than continue past a hole, and
disconnects the session, so the far end stops being told its data arrived.
What was acknowledged before that is lost, and the far end's client may already
have reported it sent; this bounds the loss, it cannot undo it.

That includes a station running with **no client attached at all**. It answers
calls by default (`-listen`), so a caller is connected and the first data it
sends ends the session; a Winlink caller, which waits for the called side to
speak first, sends nothing and times out instead. Whether such a station should
refuse calls rather than answer them is an open decision; until it is taken,
start the client before expecting traffic, or run with `-listen=false`.

### Knowing that data arrived

`BUFFER` is the only evidence the host interface gives that session data
reached the far station, and it is a count, not a receipt: octets accepted
from the client and not yet acknowledged by the far modem, all writes
together. The modem samples it every half second and writes a line only
when the figure differs from the last one it wrote. A host that wants to
say "this arrived" about something it wrote has to allow for four things:

- **A `BUFFER` query sent straight after a write can answer 0 with the
  write still unread.** The query is answered when it is read, and the data
  socket is read by itself.
- **A host that writes again before it has read `BUFFER 0` for its last
  write may be sent no line between the two.** A figure that is above 0 at
  one sample and above 0 at the next says nothing about which write it
  counts.
- **A session that ends takes the count to 0 with it**, whatever was still
  unacknowledged. `DISCONNECTED` is the line that says so, and it is written
  before the `BUFFER 0` that the session's end causes: the unsolicited
  `BUFFER 0` is held back while anything from the link layer is waiting to
  be written, received data included (not `PTT`, `BUSY` or `DATAGRAM`
  lines, which travel apart). The one exception is a client that has
  stopped reading for so long that 64 such events are waiting: later ones
  are dropped, a `DISCONNECTED` among them, and the `BUFFER 0` still comes.
  The answer to a `BUFFER` query has no such order, so a host that wants to
  know whether data arrived reads the unsolicited lines and does not ask.
- **Data written with no session up is counted before it is discarded**, so
  a figure above 0 and then `BUFFER 0` may follow it although nothing was
  sent.

So `BUFFER 0` shows that a write was acknowledged only for a host that
keeps to one write at a time: after the write it has read a `BUFFER` line
above 0, then `BUFFER 0`, and no `DISCONNECTED` before that 0. What that
shows is that the far station's modem acknowledged every octet. It does not
show that a program at the far end read them, or that a person did. A
session that ends with data unacknowledged leaves the host not knowing: the
data may have arrived and only its acknowledgement been lost.

## The KISS port (sterna extension)

Started with `-kiss`, sterna serves a third port two above the command port:
**8302** unless `-port` moved it. **It is off by default.** It speaks standard
KISS over TCP, the framing packet-radio programs use to hand frames to a TNC,
so that an APRS-style program at one sterna station can exchange frames with
programs at others. Only the framing of the 1987 KISS description is spoken
(FEND, FESC and one type octet), and no other modem's additions to it.
**No such program has been run against it**: it is shown between two
stations on the simulated cable, with a test's own KISS encoder and decoder
standing in for one.

**On the air these frames are not AX.25.** A frame written to this port goes
out as a sterna datagram of kind 3 (`docs/SPEC.md` §30.15), in sterna's own
waveform, with the station's identification in front. Only another sterna
station on the same profile decodes it, and only one started with `-kiss`
hands it to a KISS program. No ordinary packet station, digipeater or APRS
gateway hears it, and sterna hears none of theirs. The modem carries the
octets as they are: it does not read the addresses, check that the frame is
AX.25, digipeat, acknowledge or send again.

A frame is judged in the order of this table, and the first row that fits
it decides:

| Frame from the client | What happens |
|---|---|
| A frame with a bad escape | Dropped whole. |
| Return (0xFF) | Accepted and ignored. The connection stays open. |
| TXDELAY, P, SlotTime, TXtail, FullDuplex, SetHardware, for any port and of any length | Accepted and ignored. |
| Any other command but data | Dropped. |
| Data for KISS port 1 to 15 | Dropped: there is one radio. |
| Data of more than 128 octets, or of none | Dropped whole, never cut. |
| Data for KISS port 0, 1 to 128 octets | Sent once, if the station may send a datagram now; otherwise dropped. |

**Parameter frames change nothing.** The transmit lead is `-txdelay`; the
slot, the persistence and carrier sense itself are fixed, and a client that
could set FullDuplex could transmit over a busy channel. Identification and
the datagram bounds cannot be reached from this port at all. The type
octet is read before the length, as the table's order says: a parameter
frame is ignored however long it is, and data for another port is dropped
as that.

**A KISS program is never told that a frame was not sent**: KISS has no way
to say it. A frame that cannot go when it is written is dropped, counted and
logged, never held and sent later. The station log says so the first time for
each reason, then at most once a minute with the counts by reason of the
frames dropped since, and gives each client's totals when it disconnects. A
frame that is still waiting for a clear channel when its program disconnects
is in those totals as still going, and what it came to has a line of its own.
A connection is in the log once its first octet has begun a frame; one that
only listens is there when it leaves, if a frame was written to it. The
reasons are the `DATAGRAM FAILED`
words (`BUSY`, `MONITOR`, `NOTKEYED`, `RATE`, `TOOLONG`, `TXERROR`) and four
of the port's own: `COMMAND`, `EMPTY`, `MALFORMED`, `PORT`.

**What an APRS-style program will experience:**

- **128 octets a frame**, addresses included. A UI frame's header is 16
  octets, so that is 112 octets of information; each digipeater address in
  the path takes 7 more, leaving 98 with two. A station started at a low mode
  carries less (see
  [datagrams](#datagrams-sterna-extension-proposed-for-sharing)): 103 octets
  on anyradio started at QPSK-1/2, with a ten-character callsign.
- **A busy channel delays a frame by up to 30 seconds**, and frames written
  during the wait are dropped.
- **An exchange that needs an answer and then another frame from the same
  station within 30 seconds does not work.** That includes connected-mode
  AX.25.
- **Not during a session.** While this station has a session up, or a call, a
  probe or a general call in flight, frames are dropped. Frames are received
  all the time.
- **Nothing confirms a frame.** No digipeater repeats it, so a program that
  waits to hear its own frame come back hears nothing.
- **One frame every 30 seconds**, counted from the end of the last one this
  station sent, by this port or by the `DATAGRAM` command. A full frame keys
  the transmitter for 2.01 s on anyradio at the calling rung, so a station
  sending full frames as often as it may sends one every 32 seconds: 112 an
  hour, 4 octets a second. No station sends 120 an hour. Of two frames
  written together the first is sent and the second is dropped. Set the
  program to send one frame at a time, more than 30 seconds apart.
- **Received frames** arrive as data frames on KISS port 0, of up to 423
  octets.

**Clients.** Up to 4 programs may be connected at once. Each is written every
frame received; what they send shares the station's one frame in 30 seconds.
A fifth connection is closed. A connection that sends nothing is a client like
any other and keeps its place, because a program that only listens never
writes; so four idle connections, from any program on the machine or from a
browser, shut out a fifth until they close. A connection must begin with the
octet every KISS frame begins with, 0xC0; one that begins with anything else
is closed and nothing it sent is acted on, which is what keeps a web page's
request from being read as a frame. A program that stops reading has 16
frames held for it and then loses the newest; a write to it that does not
finish in 5 seconds closes its connection.

**With a command client.** A client that has sent `DATAGRAM ON` is told of
these frames too, as `DATAGRAM RX <source> 3 <snr> <base64>`; a KISS program
is written kind 3 only, without the source. The transmission goes out under
`MYCALL`, whatever addresses the frame carries. Because the 30 seconds are
the station's, a `DATAGRAM` send may be answered `RATE` or `BUSY` on account
of a KISS frame. And a frame the station has taken is with the link layer
until it is sent or given up, which on a busy channel is up to 30 seconds:
a `CONNECT`, a `PROBE` or a `CQFRAME` asked for meanwhile waits behind it,
and `ABORT` does not withdraw it, as it does not withdraw a datagram the
client sent itself. It waits behind that one frame and no other: from the
moment the call is asked for, frames written to the KISS port are dropped
`BUSY`. The command client is told nothing of a KISS frame until `PTT ON`.
A frame given up on a channel that never cleared starts no 30 seconds, so
while no call is asked for, a program that writes again at once has its
next frame waiting in the same way.

**`-bind` and `-monitor`.** The port binds where the other two do, and an ssh
tunnel needs it forwarded as well:

```bash
STATION=alder
ssh -L 8300:127.0.0.1:8300 -L 8301:127.0.0.1:8301 -L 8302:127.0.0.1:8302 "$STATION"
```

Under `-monitor` frames are received and none is sent: a frame written to
the port is dropped and counted `MONITOR`.


## Client lifecycle

### Two calls at once

Another station's call can be answered just as a host sends `CONNECT` for a
third one. The session that comes up is the other station's, and the `CONNECT`
is refused as one sent while connected is: `OK`, then `DISCONNECTED`, with
nothing transmitted for it. **That `DISCONNECTED` and the session's `CONNECTED`
have no order**, and nothing in the line sets it apart from the one that will
end the session. On the simulated cable the two were written within the same 10
ms, either one first.

What a host can go by is the count. **A `CONNECT` answered `OK` has exactly one
outcome:** a `CONNECTED` in which the far station is the target, whichever of
the two called, or a `DISCONNECTED`. So a host that reads a `CONNECTED` naming
another station while its own `CONNECT` has had no outcome has one
`DISCONNECTED` still to come that is not the session's end. It should skip that
one, and write no session data until it has read it, since until then it could
not tell a session that ended from the refusal. A host that reads the
`DISCONNECTED` first needs to do nothing. A `CONNECT` answered `WRONG` has no
outcome to come.

### In order

**Outgoing session:** client sends `CONNECT` → `OK` immediately → `PTT ON`/`OFF`
as call frames go out → `CONNECTED <mycall> <target> <bw>`, or `DISCONNECTED` if
nobody answers.

**Incoming session:** `PENDING` when a call addressed to us is decoded →
`CONNECTED <caller> <the callsign they called> <bw>`. If the handshake fails,
`CANCELPENDING` (bare, as always) and no `DISCONNECTED`.

**Teardown:** `DISCONNECT` or `ABORT` → `OK` → `DISCONNECTED`. Sent while no session exists and no call or probe is in flight, both still answer `OK` and nothing follows. An `ABORT` that stops a call or a probe is followed by that request's own outcome, `DISCONNECTED` or `PROBE FAILED <call> NOANSWER`, after its `OK`.

**Datagrams:** client sends `DATAGRAM ON` → `OK`; from then on a
`DATAGRAM RX` line arrives for each datagram decoded. Client sends
`DATAGRAM 2 <base64> <ref>` → `OK` immediately → `PTT ON`/`OFF` as the
identification and the datagram go out → `DATAGRAM SENT <ref>`; or, if it
did not go, `DATAGRAM FAILED <ref> <reason>` after the `OK`, with no `PTT`
line when nothing was keyed.

**Discovery:** client sends `CQFRAME` → `OK` immediately → `PENDING` →
`PTT ON`/`OFF` as the identification and the call go out → `CANCELPENDING`
(bare, no callsign). If the call could not be transmitted, `CQ NOTSENT`
follows the `OK`, with `PENDING` and `CANCELPENDING` only if the link layer
had taken the call up. Another station's call arrives unsolicited as `CQFRAME <their call>
<their bandwidth>`.

## Robustness

- **A new client displaces the old one** once it has sent a command this
  station knows, whatever the answer to it is, and the modem closes the old
  one's command connection, so a displaced client sees its stream end. A client that died without closing its
  socket can never lock the modem out — the failure this dialect is otherwise
  prone to. Waiting for a command is what stops a connection that is
  not a client — a port scan, a health check, a web page's request — from
  pushing the working client off, and from releasing everything that client
  held by leaving in its turn. The takeover itself releases nothing: a
  session, a call or a probe in flight, listening, a callsign set with
  `MYCALL`, the probe settings and the data connection all pass to the new
  client as they are, and only two things end: `CHAT ON`'s `SN` line per
  block, and `DATAGRAM ON`, so the new client is sent no datagram it has not
  asked for and sends `DATAGRAM ON` itself. The outcome of a datagram the
  displaced client sent is written to nobody: an outcome goes to the
  connection that sent the datagram and to no other, so a client is never
  told about a reference it did not choose. A line that the displaced client
  had sent and the modem had not yet begun on is dropped unanswered, whatever
  the command, so nothing a client wrote before it was displaced can change
  the station under its successor or key the transmitter after the takeover,
  and a client is answered only for its own commands. What passed to the new
  client is released when that client goes, as below.
  Nothing tells the new client what it has taken over. No line says that a
  session is up, and there is no query for it, so a client that finds itself
  given session data without having read `CONNECTED` has inherited one.
  `DISCONNECT` ends it, and is harmless when there is none.
- **A connection that has not become the client is not kept for ever.** One
  that has sent anything at all has a minute from its first octet to send a
  command, and is then closed. One that has sent nothing is left open, since
  a client may open its sockets long before its operator does anything; but
  at most 16 connections wait at a time, and one more closes the one that has
  waited longest. A client that sends a command as it connects does not
  notice either limit.
- **The data port has no such screen.** It is a raw byte stream, so nothing on
  it can be told apart from payload, and a new data connection replaces the old
  one at once, since a receive-only client may never write a byte. Anything
  that can reach 8301 — any local program, or a web page if the browser lets
  it — can therefore close the client's data connection and have what it sends
  carried as session payload while a session is up. Loopback, or an ssh tunnel
  to it, is the whole of the protection.
- **The KISS port, when it is on, has a screen of its own and no takeover.**
  A connection to it must begin with 0xC0, the octet every KISS frame begins
  with: one that begins with anything else is closed and nothing it sent is
  acted on, so a web page's request is not read as a frame. A connection
  that sends nothing is left alone, since a program that only listens never
  writes. Nothing a KISS program holds needs releasing, so a new connection
  displaces nobody: up to 4 are served and a fifth is closed, which means
  four idle connections shut the port to a fifth until one of them closes.
  A KISS program that stops reading holds up nothing else: received frames
  are dropped for it once 16 are waiting, and its connection is closed when
  a write to it has not finished in 5 seconds, because a KISS frame cut
  short is ended by the next one's first octet and would be read as a
  shorter frame that nobody sent. The command client's `DATAGRAM OFF`, its
  displacement and its going do not stop the KISS port receiving. See
  [the KISS port](#the-kiss-port-sterna-extension).
- **When the client disappears, everything it held is released**, which means
  a client that closes or is found gone, not one that is displaced: the radio link
  is torn down, a call or a probe it asked for is abandoned as `ABORT` abandons
  one, listening is switched off, the data socket is closed, a callsign set
  with `MYCALL` reverts to the one the station was started with — once the
  session it left up has been torn down, unless a new client has set its own
  by then — and probe answering and its budget, if the client changed them,
  revert to `-answer-probes` and `-probe-budget`, and `DATAGRAM ON` ends. A
  datagram already with the link layer still goes out, once. Identity belongs to the station, not to
  whoever connected last — a licence field the operator configured — so a new
  client must send its own `MYCALL` again; and answering probes is an
  authorisation to transmit unattended, which a client that has gone cannot go
  on giving. A crashed client used to leave a session established with nobody
  behind it, a later one answering under the previous client's callsign, and
  the station answering probes at whatever budget the departed client set.
  The callsign waits for the teardown because the teardown is the session's
  DISC frame and closing identification, which go out under the callsign the
  session ran under rather than under one swapped beneath them. For the same
  reason the callsign and the probe settings are left as they are when the
  client is closed because the station itself is stopping: a session still up
  then ends with an identification and a DISC frame under the client's
  callsign, unless the station is stopping because it lost its audio: it
  cannot hear whether the channel is clear, so it sends neither once its last
  reading of the channel is out of date.
- **TCP keepalive** on both sockets notices a peer that vanished without closing
  in about a minute. There is deliberately no application-level idle timeout: a
  gateway sitting in `LISTEN` sends nothing for hours and is perfectly healthy.
- **A client that stops reading the command socket does not stall the radio.**
  `BUSY` and `PTT` edges queue for it; if it falls 64 edges behind, later ones
  are dropped, and when it reads again it is sent the current state of each.
  Nor does a data client that stops reading hold up `BUSY` or `PTT`: they are
  written on their own, so a `PTT OFF` reaches a healthy command client at once
  however long a data write is waiting. What a stalled command client does
  still hold up is everything else written to that socket, for up to 5 seconds
  a line, and while a session is receiving data, eventually the link itself,
  since received data waits behind those lines. Such a client is
  **not** disconnected for it: dropping it would close the data socket too, and
  data the link layer has already acknowledged to the far end would be thrown
  away. A client that freezes for long enough is the operator's to restart.
  **One exception, for a client that has sent `DATAGRAM ON`:** if a
  `DATAGRAM` line reaches it only in part before the 5 seconds run out, the
  command connection is closed, and everything the client held is released
  as above. A line cut short is continued by the next line written, and for
  these lines the result could be a well-formed base64 token that decodes to
  content nobody sent, or an outcome for a reference nobody chose. The cut
  line is then the last thing the client reads before the end of the
  stream, and it can be well formed by itself: a token cut after a multiple
  of four characters is still canonical base64, and a reference cut short
  is still a reference. So a line is complete only when its carriage return
  has arrived, and whatever precedes the end of the stream without one MUST
  be discarded, a `DATAGRAM` line in particular. Received
  datagrams that such a client is not reading are dropped meanwhile, and
  they wait on a queue of their own. `CONNECTED` and `DISCONNECTED` are
  never dropped for a client that reads slowly: they wait for it, in order,
  and other notifications behind them are lost first. The one exception is a
  session that began and ended while its `CONNECTED` was still waiting: the
  client is told of neither.

## Monitor mode

Started with `-monitor`, sterna is receive-only as a structural guarantee, not a
setting: transmission is refused at the single point every frame passes through
and the PTT device is never opened. `LISTEN ON`, `CHAT ON`, `CONNECT`, `CQFRAME`, `PROBE` and `PROBERESPOND ON`
are refused with `WRONG` and a logged reason, so a client is told plainly rather
than watching a session fail to establish. `DATAGRAM ON` is accepted, since
receiving is what a monitor station is for and `WRONG` to it is how a host
finds a modem without datagrams; a datagram sent then is answered `OK` and
`DATAGRAM FAILED <ref> MONITOR`, with nothing transmitted. The
[KISS port](#the-kiss-port-sterna-extension), if it is on, receives as well,
and a frame written to it is dropped and logged.

This exists for sharing one antenna with another modem that owns the PTT line.
Only one process can hold a serial port, and two modems on a channel cannot
agree who answers — so listening alongside another modem is safe, and
transmitting is not.
