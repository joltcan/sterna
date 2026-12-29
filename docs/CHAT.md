# The chat client

`sterna-chat` is a keyboard-to-keyboard chat for a running sterna modem: call
a station or be called, type lines to each other, and say a short line to
every station in range. It is a separate program from the modem. sterna is a
modem and stays one; applications live outside it, on its host interface.

The program knows the modem only through [TNC.md](TNC.md): the two TCP
sockets and the lines that document lists. It imports nothing of the
modem's, and a test holds it to that, so it is also a second worked example
of the host interface beside `sterna connect`, and could be written again
from that document in any language. Where the document was found not to be
enough, that was treated as a fault in the document and fixed there.

It claims compatibility with no other program and with no other modem. On
the air a station running it talks to other sterna stations, as every sterna
station does.

**It has not been on the air, or on the cabled rig.** Everything here was
shown between two stations on the simulated cable.

## Running it

```bash
go build ./cmd/sterna-chat
```

Start the modem first (`sterna run`, with its `-mycall`), then:

```bash
./sterna-chat
```

`-host` and `-port` name the modem's address and command port when they are
not `127.0.0.1` and `8300`; the data port is the command port plus one. There
is nothing else to set. A release archive does not carry the program yet:
whether it should is not decided.

**The modem serves one program at a time, and this one takes it over.**
Starting `sterna-chat` closes the connection of any other program using the
modem, a Winlink client in the middle of a message included. The modem does
not say whether a session was up, so the program cannot either: if one was,
its text is not shown, and leaving the program hangs it up.

**The callsign is the modem's.** The program has no callsign flag and never
sends `MYCALL`: a second place to type a callsign could only disagree with
the first, and a typing mistake there would change what the station
identifies as. The modem identifies every transmission by itself; the
program does not try to, puts no callsign into anything it sends, and
cannot turn identification off.

## Commands

A line that begins with `/` is a command. Any other line is text for the
station you are connected to.

| Command | What it does |
|---|---|
| `/all TEXT` | Says TEXT to every station in range, as one message nobody acknowledges. |
| `/bye` | Hangs up, or gives up a call that has not been answered. |
| `/call CALLSIGN` | Calls a station. |
| `/cq` | Makes a general call: tells every station in range that you are there. |
| `/heard` | Lists the stations the modem has heard, the latest first. |
| `/quit` | Hangs up if needed, then leaves. |

Anything else after a `/` prints the list.

- **`/all` is not available while you are connected or calling**: the modem
  sends no message to everyone then. It is not available at all on a modem
  that does not have them.
- **`/bye` waits for lines that are still on their way**, since the modem's
  `DISCONNECT` does not. `/bye` a second time, or `/quit`, hangs up at once.
- **`/cq` is not available while you are connected or calling**, and the
  modem allows one general call every 30 seconds.
- **`/quit` a second time leaves at once**, and so does Ctrl-C or closing
  the terminal. The modem hangs up by itself when its client goes. `/quit`
  shows what became of every line still waiting for its mark; Ctrl-C and
  closing the terminal do not.
- **What you type before the modem has answered the program's first two
  commands waits for those answers**, for five seconds at most.
- **An incoming call is announced when it has connected**, not before. The
  modem's `PENDING` line does not say whether a station is calling or the
  modem is working on your own general call.
- **Text typed while you are not connected is not sent.** It is not turned
  into a message to everyone: that transmits to every station in range under
  your callsign, and has to be asked for with `/all`.
- **What you type is filtered as what you receive is** (below) before it is
  sent, so a line arrives as you see it.

## What the screen shows

Plain lines, each starting with the time, and nothing that moves the
cursor, so the output reads the same in a terminal and redirected into a
file.

```
19:02:11 * BIRCH is calling anyone. /call BIRCH to answer.
19:02:20 * Calling BIRCH... /bye gives up.
19:02:23 * Connected to BIRCH. Type to talk; /bye hangs up.
19:02:41 BIRCH: evening, how do you read me?
19:02:55 > loud and clear  (delivered to BIRCH's modem, 2.3 s)
19:09:03 * The connection to BIRCH has ended: it hung up, or the radio link was lost.
19:09:30 CEDAR to everyone: net at eight on this channel
19:09:58 > to everyone: thanks, will be there  (sent; nobody confirms a message to everyone)
```

- `* ...` is the program speaking.
- `> text  (...)` is a line of your own, shown when its fate is known and
  not when you typed it; your terminal has already shown you the typing.
- A callsign made of anything but letters, digits, `/` and `-` is shown in
  quotation marks. The modem lets a station be called `>` or `*`, and its
  lines would otherwise read as yours or as the program's.
- `CALLSIGN to everyone: text` is a message to everyone. **Nothing proves
  who sent it:** any station can send one under any callsign.
- `CALLSIGN: text` is a line from the station you are connected to.

Everything that came off the air is made safe to print: control characters,
characters that reorder or hide text, line and paragraph separators, letters
that are drawn as nothing, and bytes that are not UTF-8 are each shown as a
dot, and a tab or any other kind of space as a space. The two joining characters that
Persian, the Indic scripts and many emoji are written with (U+200C and
U+200D) are kept, as are the variation selectors that choose how the character
before them is drawn; other invisible format characters are not, so text that
relies on one shows a dot in its place.

## What "delivered" means

A line you typed is marked `delivered to BIRCH's modem` when **the far
station's modem has acknowledged every byte of it**. That is all it means.
It does not mean that a program at the far end showed it, or that a person
read it.

The evidence is the modem's `BUFFER` line, the only evidence the host
interface gives, and it is a count of everything not yet acknowledged and
not a receipt for one line ([TNC.md](TNC.md), "Knowing that data arrived").
So the program writes one batch of lines at a time and marks it delivered
only when, after writing it, it has read a count above 0, then 0, and no
`DISCONNECTED` before that 0. Lines typed meanwhile wait and go together in
the next write, at most 4096 bytes at a time. The other marks:

- `NOT confirmed: the connection ended first. It may not have arrived.` The
  session ended with the line unacknowledged. It may still have arrived: on
  the simulated cable, with only the acknowledgements cut, the far station
  had the line in 3 runs of 3 while the sender was told the link had dropped.
- `sent, NOT confirmed: the modem reported nothing about it.` Five seconds
  passed with no count above 0. Not seen on the simulated cable: a count
  above 0 was read for every one of 40 lines in ten runs of the program's
  own test, and for 40 of 40 in the measurement below.
- `NOT confirmed: this program ended first. It may still arrive.` and `NOT
  sent: this program ended first.` The program ended with the line on its way,
  or not yet given to the modem: you left without waiting, or the modem went.

A message to everyone is marked `sent` when the modem says it left the
transmitter (`DATAGRAM SENT`). Nobody acknowledges one, so nothing more is
known. If the program ends before that, it is marked `NOT known to be sent`. A general call has no line for success at all; the program says it
was sent only when it saw the transmitter keyed (`PTT ON`) between the two
lines that bracket the call (`PENDING` and `CANCELPENDING`). See the known
limits for the one way that can mislead.

The delivered mark needs the modem to write `DISCONNECTED` before the
`BUFFER 0` that a session's end causes. The modem does that from the change
that brought this program; an older build decided it by chance when both
were ready at once, and would let a line be marked delivered as a session
dropped.

## What to expect

Measured on 2026-12-28 on the simulated cable (`internal/link`): two
complete stations, `anyradio` profile, the default `QAM16-3/4` ceiling, the
radio's and the link layer's defaults (500 ms transmit lead), each driven
only through its two TCP sockets, by a measuring harness and not by this
program. No radio, no fading, no other station. Other test jobs were running
on the machine; the cable counted no late tick in these runs.

| What | Measured |
|---|---|
| A line into a link that has gone (6 runs) | The modem gave up and reported the session ended 33 to 39 s after the write, having keyed 7 times. The far station's program was not told that the session had ended. |
| A message to everyone | Reported sent 1.6 s after it was asked for, and at the other station's program after 1.8 s (one run). |
| Both typing one line at the same moment (20 rounds in one session) | Both lines arrived in 20 rounds of 20 and no session was lost. The first of the two arrived after 1.2 to 13.9 s and the second after 7.7 to 16.8 s; the count was back at 0 after up to 18.5 s. Each station keyed 2 to 4 times a round. |
| Calling a station nobody hears | Reported after 31.6 s, the caller having keyed 6 times (one run). |
| Calling a station that answers | Connected 2.9 s after the call was asked for (one call). |
| Calling a station that declines | Reported after 2.8 s, the caller having keyed once (one run). |
| Hanging up | The far program was told after 2.4 s, the near one after 3.4 s (one run). |
| Leaving the program with a session up | The far program was told 2.5 s later; the modem hung up by itself (one run). |
| One line, the other side not typing (40 lines of 6 to 320 bytes, 20 each way) | At the far station's program after 0.8 to 1.7 s. The sender's transmitter was keyed once, for 0.71 s (6 bytes) to 1.39 s (320 bytes); the receiver's once, for 0.71 to 0.72 s, to acknowledge. The modem's count was back at 0, which is when the line is marked delivered, 2.0 to 3.5 s after the write, for the 35 lines where the harness's own `BUFFER` query, sent straight behind the write, was not answered 0 before the modem had read the write; this program sends no such query. |

**Both typing at once works, and costs time.** The two stations transmit
over each other and the link layer draws them apart ([SPEC.md](SPEC.md)
§30.5.7). In the 20 rounds above the time each station spent keyed in a
round rose from 2.4 s in the first to 3.9 s from the sixth on (5.4 s in the
two rounds that took a fourth transmission) and did not come back down
within the run. That is what stations that have stepped down to a slower
mode look like; the mode itself was not read. So a conversation in which
both keep typing at once gets slower and stays so for a while. The program
says "Still trying to get your last line through" when a line has been on
its way for ten seconds.

**A quiet session is not kept alive by the program.** It sends nothing you
did not type: a keep-alive is airtime nobody asked for. During a session the
modem identifies every nine minutes, and that identification is also what
tells the far station yours is still there. In one run of 28.5 minutes with
nothing typed, both ends stayed connected, each station transmitted its
identification three times and nothing else, and a line each way afterwards
arrived in about a second. That run was made by the step that designed the
program and was not repeated here. See the first known limit below.

## Known limits

- **A quiet session between two healthy stations can end by itself.** The
  modem ends a session when it has heard nothing from the far station for
  three identification intervals. Two stations whose identification timers
  run in step, on radios that cannot hear while they transmit, never hear
  each other's identification, so a session in which nobody types can be
  dropped then. This is in the modem's link layer and not a behaviour of the
  program, and the program does not work around it. It was seen in one run at
  a 30-second interval, made by the step that designed the program, before
  the change described next, and has not been repeated since. It was not run
  at the default nine-minute interval, where the same arithmetic gives 27
  minutes. A line typed now and then keeps the clock fed.

  Two faults of the same clock that stood here were mended in the modem on
  2026-12-28 ([SPEC.md](SPEC.md) §30.8). The clock used to start only at the
  first frame heard after the handshake, so a session in which nothing was
  heard after connecting had no time limit (one run, by the step that designed
  the program: still connected 40 minutes after the far station was cut off).
  It was also not cleared between sessions, so a session begun long after the
  last frame heard in an earlier one could be ended at the link layer's next
  look (two runs, with a 30-second identification interval and 100 s between
  the sessions: ended 7.7 and 7.8 s after connecting, neither station having
  transmitted). Both were also read in the code. The count now starts where
  each session opens, so one whose far station has vanished ends after the
  three intervals: 27 minutes at the default. That is shown in a test of the
  link layer (`TestTheBackstopCountsFromWhereASessionOpens` in
  `internal/arq`), not on the air. An older build still has both faults.
- **A long line can be made to look like two.** The program does not know how
  wide your terminal is. A line that wraps continues at the start of the next
  row, and the far station can choose words that look like a line of the
  program's own there. A real one always begins where the program began it: in
  a copy made with `tee` the two cannot be confused.
- **The longest line is derived, not measured.** See the next section.
- **While a general call of yours waits its turn in the modem, a call
  from another station that fails to connect can be read as yours having
  gone out.** The modem brackets both with the same two lines, has no line
  for a general call that went, and the program goes by the transmitter
  having been keyed inside the bracket. The program can then say "General
  call sent" before yours is, or when it never is; if the modem reports
  yours unsent, the program prints a correction.

## When something does not go

What the program says for each thing the modem can answer:

| The modem said | The program says |
|---|---|
| `CONNECT` answered `WRONG` | The modem refused to call CALLSIGN: it is busy with another call, or set to receive only. Try again shortly; its own log says why. |
| `CONNECTED` naming another station, during a call | The call to CALLSIGN was not made: OTHER called first. Then: Connected to OTHER. |
| `CQ NOTSENT` | The general call was not sent: the channel stayed busy, or the modem was. Try /cq again. |
| nothing about a general call: 5 s after its bracket closed with no transmission seen in it, or 3 minutes after the `OK` | The modem did not say whether the general call went out. |
| `CQFRAME` answered `WRONG` | The modem refused the general call. One is allowed every 30 seconds; try again shortly. |
| `DATAGRAM ...` answered `WRONG` | NOT sent: the modem refused it. Its own log says why. |
| `DATAGRAM FAILED ... BUSY` | NOT sent: the modem is busy with a call or a connection. Try again when it is over. |
| `DATAGRAM FAILED ... MONITOR` | NOT sent: this modem is set to receive only. |
| `DATAGRAM FAILED ... NOTKEYED` | NOT sent: the channel stayed busy, or the modem was. Nothing was transmitted; try again. |
| `DATAGRAM FAILED ... RATE` | NOT sent: one message to everyone is allowed every 30 seconds. Try again shortly. |
| `DATAGRAM FAILED ... TOOLONG` | NOT sent: it is too long for this modem's settings. Shorten it and try again. |
| `DATAGRAM FAILED ... TXERROR` | NOT sent: something went wrong while transmitting, and it may not have gone out. Wait 30 seconds before trying again. |
| `DATAGRAM FAILED ...` with another word | NOT sent: the modem gave the reason WORD. |
| `DISCONNECTED` after `/bye` during a call | Stopped calling CALLSIGN. |
| `DISCONNECTED` after `/bye` in a session | Disconnected from CALLSIGN. |
| `DISCONNECTED` after `/bye` during a call that was answered at that moment | The connection to CALLSIGN was dropped: it came up as you gave up calling. |
| `DISCONNECTED` during a call, while another station's call is being answered | The call to CALLSIGN was not made: another station is calling you. |
| `DISCONNECTED` during a call, with no `PTT ON` since `/call` | The call to CALLSIGN was not made: the modem transmitted nothing. The channel may have stayed busy, or it is not a callsign this station can call, its own for one. The modem's own log says why. |
| `DISCONNECTED` during a call, otherwise | No connection to CALLSIGN after N s: it did not answer, or it declined (busy or not taking calls). If it is on the air, both stations must run the same -profile. |
| `DISCONNECTED` in a session | The connection to CALLSIGN has ended: it hung up, or the radio link was lost. |
| `WRONG` to `CHAT ON` at the start | This modem is set to receive only (-monitor). You can read what is said to everyone, and cannot call or send. |
| `WRONG` to `DATAGRAM ON` at the start | This modem has no messages to everyone, so /all is not available. |
| no answer to the first two commands in 5 s | The modem has not answered. Is it a sterna modem's command port? |
| the command or the data connection closed | lost the connection to the modem, and the program ends. The modem closes the connection of a client that another program has displaced. |

`DISCONNECTED` carries no reason. A call that was declined and a call nobody
heard differ only in how long they took, so the program prints the seconds
and infers nothing.

**Another station can call as you call a third one.** The modem then refuses
your call with a `DISCONNECTED` that may be read before or after the
`CONNECTED` of the call it answered ([TNC.md](TNC.md), "Two calls at once").
The program knows that one is still to come and does not take it for the end
of the new session, and holds what you type until it has.

## The text on the air

Written down so that another program can talk to this one.

**In a session:** UTF-8 text, one line per message, each line ended by a
line feed (0x0A). That is also what `sterna connect` sends, so the two
programs can talk to each other. Nothing else is sent: no prefix, no
callsign, no timestamp. Receiving, the program splits on the line feed,
drops one carriage return in front of it, drops empty lines, and holds an
unfinished line until its end arrives, since a character can be split
between two blocks. A run of more than 1024 bytes with no line feed is shown
as it is, and so is whatever is left when the session ends.

**The longest line sent is 203 bytes of text.** With its line feed that is
204: four frames of 51 bytes, one acknowledged group at the slowest mode of
the narrowest profile (`anyradio` at BPSK-1/2 carries 64 bytes a frame, 13
of them the data frame's header, and a group is four frames by default). So
a line is at most one group whatever mode the link has fallen to. This is
derived from the modem's figures and has not been run at that mode. A longer
line you type is cut into several at the last space that fits, never inside
a character.

**A message to everyone** is a datagram of kind 2 ([TNC.md](TNC.md),
"Datagrams") whose content is the UTF-8 text and nothing else: no prefix and
no line end. At most 128 bytes, the modem's limit; a longer one is refused
by the program and not cut into several, since each would cost the 30
seconds the modem keeps between two. Receiving, the program shows kind 2
content that is valid UTF-8 and drops everything else without a word: kind 2
is whatever an application says it is, so other programs' datagrams need not
be text.

## What it sends the modem

Eight lines, and no others. A test records every line two instances send
through a whole conversation and checks each against the command table of
[TNC.md](TNC.md).

| Line | When |
|---|---|
| `ABORT` | `/bye` during a call. |
| `CHAT ON` | At the start: answer calls, and report a signal figure with the data received. |
| `CONNECT ME <callsign>` | `/call`. |
| `CQFRAME ME` | `/cq`. |
| `DATAGRAM 2 <base64> <ref>` | `/all`. |
| `DATAGRAM ON` | At the start: receive messages to everyone, and be allowed to send them. |
| `DISCONNECT` | `/bye` in a session. |
| `HEARD` | `/heard`. |

`ME` stands where the modem does not read the argument ([TNC.md](TNC.md),
"Arguments accepted and not read"): the call goes out under the modem's own
callsign, which the program does not know until it is connected. `MYCALL`,
`LISTEN` and the `SN` and `BUFFER` queries are deliberately not used: the
callsign is the modem's, `CHAT ON` includes listening, and the modem sends
the signal figure and the count without being asked.

## What it does not do

- **It does not encrypt.**
- **It does not identify the station**, and nothing it sends can change
  how the modem does.
- **It sends nothing by itself**: no keep-alive, no automatic repeat of a
  line or a message, no general call on a timer.
- **It writes nothing to disk, and has no option to.** What other stations
  say is other people's communication, and whether it may be recorded
  differs from country to country, so the default has to be right
  everywhere. It also keeps text that nothing authenticates off the disk.
  An operator who wants a record makes one, which is then their own act:
  `./sterna-chat | tee chat.txt` keeps a copy of the screen.

## Not settled

Where the program lives and what it is called were assumed so that it could
be built: this repository, `cmd/sterna-chat`, `sterna-chat`. Both are the
maintainer's to change, and so is whether a release carries it.
