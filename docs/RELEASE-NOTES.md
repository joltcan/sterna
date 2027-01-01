# Release notes

Each release gets a section here, newest first. A section says what the
release is, what works, what changed since the release before (for the first,
in the run-up to it), what is known not to work, and how it was checked and
under which conditions. It is what the release's page carries as its notes;
what every release shares (which file to take, how to verify it, the macOS
and Linux setup) is written on that page by the release workflow.

## v0.1.0-alpha.1 — not yet tagged

The first alpha of sterna, an open, permissively licensed soundcard modem for
amateur radio data over FM. Its host interface is the TNC-over-TCP dialect
existing soundcard modems speak, so that the clients people already use can
drive it without modification; that is a compatibility interface, and sterna
never claims to be another mode. On the air it talks only to other sterna
stations on the same profile: it cannot connect to a VARA FM station, or to a
Winlink gateway running VARA FM. Run the same release at both ends of a link.

### What works, and where it was shown

- **On the air, between one pair of stations:** calls, transfers and
  teardowns with ARQ and rate control, on the `anyradio` profile: 21 of 26
  transfers on 2026-11-05, all five failures a mode pinned above what one
  direction carried, and 16 of 16 on 2026-11-14. The clients that have been
  on the air are Pat, which carried a Winlink message from Pat to Pat, and
  the built-in `sterna connect`.
- **In simulation and in tests only:** everything the work of 2026-12-27 to
  2026-12-31 added or changed. That is datagrams, the KISS port,
  `sterna-chat`, the changes that came out of the security review, the way
  two stations that send at once draw apart, and the receiver's handling of
  fades and of headers whose frame never comes. No transfer on the air, no
  `sterna bench` figure and no check on a station's hardware is of the
  released code: each is of an earlier commit and carries its date.
- **Not at all, for this release:** a relayed session on the air,
  `dataport-wide` on the air, a Raspberry Pi, a Windows machine, and any other
  existing client (Winlink Express, BPQ32, VarAC).

### What changed on the air: run this release at both ends

**Builds from before 2026-12-28 and this release do not interoperate.** Run
the same release at both ends of a link, and at any relay between them. None
of the earlier builds was a release. The waveform is the same and so is the
layout of a frame, so the two decode each other's frames; what differs is
what a session's frames say and which of them a station acts on. No mixed pair
has been run; this is from the code and the specification.

`docs/SPEC.md` §1 calls the wire format frozen from the first tagged release
on, by which it means that from then the frame layer (chapter 10) and the
invariants of §20.2 change only by the maintainer's decision. Chapter 10 has
changed since those earlier builds, before there was any release: among the
changes are the flag bit (§10.5) and the padding (§10.9.2) below, what a
station does with a frame that says it carries an authentication trailer
(§10.5.2), and what a relay repeats (§10.10.4). The rules that hold for every
version, §10.1 and §20.2, are as they were.

- **A call in the peer's name is a question.** A station in a session that
  hears a call under its peer's callsign answers it with a CONNACK whose
  reason is `retry later`, and the peer, if it is still there, sends a
  disconnect that cites the call and not the session. Both are new uses of
  frames that existed (`docs/SPEC.md` §30.4.4).
- **A refusal cites the caller's session identifier**, and a caller passes
  over one that cites anything else. An earlier build's refusal cites its own
  session or none, so a station of this release does not take it as one, and
  goes on calling (§30.4.2).
- **A selective reject pads its bitmap with ones.** An earlier build pads it
  with zeros. A sender reads the bitmap only as far as the poll the reply
  answers, so that matters when a reject arrives late or twice, after more
  frames have been sent: this release then reads the zeros as frames that
  arrived, and nothing in the frame lets a station tell (§10.9.2).
- **A session's frames say which end sent them**, in one flag bit that was
  unassigned (0x02). A station drops a session frame that bears its own end's
  mark, and the station that called takes a frame without the bit for its
  own. An earlier build never sets it, so a station of this release that
  calls one drops all the data and every acknowledgement it is sent, and no
  transfer completes (§10.5, §30.3).
- **Datagrams are new**: a BEACON frame to `ALL` (§30.15). An earlier build
  decodes one, tells its host nothing, and lists the sender as heard.
- **Stations identify more often outside sessions**, and a relay repeats less
  (§30.7, §10.10.4).

Why each was changed is under "What a frame from the air is trusted for"
below.

### What changed

The work before this alpha was a search for dead code, a release-readiness
audit, a second audit of what the tests did not cover, a security review, and
the fixes they led to. What an operator or a client will notice, or what
bears on transmitting safely:

#### Transmitting, stopping and identifying

- `sterna tx` requires `-mycall` and identifies: its identification frame goes
  out in the same transmission as the first test frame and the last, always
  behind the test frame, and again at least every nine minutes on a long run.
  A run stopped part way, or one whose last keyup failed, identifies once more
  on its way out when anything has gone out since its last identification.
  `rx` reports an identification on a line of its own and does not count it as
  a frame.
- `ptt-test` unkeys on Ctrl-C, SIGTERM or a hangup, refuses a `-hold` longer
  than 60 s and `-ptt none`, and says it is for a dummy load only: it keys a
  bare carrier, with no identification and no carrier sense. It keys through
  the same guard as `run` and `tx`: a release that fails is tried four times
  half a second apart, where it was tried once, and a timer five seconds past
  `-hold` releases a line the command itself failed to. It was the one
  command that keyed a bare keyer.
- A key that fails is released at once, as though it had worked. An error
  from keying does not say the transmitter is unkeyed: rigctld can obey `T 1`
  and its reply be lost, and the rig then stayed keyed until the next
  complete transmission or shutdown, because the release that followed was
  dropped as unneeded. `-ptt rig` now sends `T 0` itself, on a fresh
  connection where the reply was lost, the transmit guard releases whatever
  keyer it wraps, with the four attempts and the refusal to key again that
  any failed release gets, and `ptt-test` releases and says whether that
  went through. A release that fails at the end of a transmission is logged
  as an error and returned to the sender; it used to be discarded. An
  interface that had dropped while idle is reopened by the release a failed
  key gets, and the station log says it had dropped before the transmission
  was keyed and that nothing was sent. Shown with stand-ins, not on a radio.
- A PTT release that fails is retried on a fresh open of the same device
  name by the serial backend on Linux and macOS and by Linux's CM108 one, as
  the Windows serial backend already did. They used to retry on the handle
  that had died, which cannot reach a device that has come back. On Linux a
  name that a device attached somewhere else now answers to is not opened.
  See the known issues for what is still not reached.
- A station that cannot release its transmitter stops, with exit status 3. The
  guard has always refused to key again after a release that failed four
  times; the process then stayed up, refusing, with `PTT ON` and `PTT OFF`
  sent to its host around every refusal and no other sign that it was dead.
  `run` and `tx` now log what happened, shut down and exit with status 3, kept
  for this, so a service manager can be told not to restart on it
  (`SECURITY.md`, "Known limitations"). The status is the same where the
  station was already stopping for another reason when the release failed. A
  refused key no longer sends the host `PTT` lines.
- A stop releases the transmitter at once. Ctrl-C, SIGTERM, a hangup or a
  lost terminal used to reach a transmission in progress only when it ended,
  so the radio stayed keyed, sending, for up to `-max-transmit` (60 s by
  default) after the station had been told to stop. `run` and `tx` now unkey
  there and then and fail the send that was on the air; a send carrier sense
  had already let through does not key. The audio the sound card was handed
  still plays out, into an unkeyed radio, and the DISC and identification
  that end the run go out after it, so the process can still take that long
  to exit. A stop that comes while the station is already stopping for
  another reason, such as a failed host interface, unkeys it the same way. A
  radio keyed by VOX (`-ptt none`) gains nothing from this: it
  has no line to release and transmits for as long as the audio plays.
  Shown with stand-ins, not on a radio.
- `run`, `tx`, `rx` and `ptt-test` run their orderly shutdown on a hangup:
  SIGHUP, unless it was ignored as `nohup` does, or a terminal whose reader has
  gone, as when an ssh session without a pty drops. They used to exit on the
  spot, without unkeying.
- A stopping station acts on nothing but its shutdown's identification and
  DISC, and the radio refuses to key for a send whose caller has already
  stopped.
- The identification interval holds inside a long host write: each data
  group, on every attempt, and each acknowledgement checks the nine-minute
  interval itself. One slow write used to be able to carry a station past ten
  minutes without identifying.
- Everything a station transmits is followed by an identification when the
  nine minutes are up, also when it has no session. The timer used to run only
  in a session, so a frame repeated with `-digipeat`, or a probe sent or
  answered, could be a station's last transmission with nothing after it. An
  identification owed at the end of a session that found the channel busy for
  five seconds is now tried again every thirty until it goes out, where it
  used to be dropped, and a station being stopped identifies first if it owes
  one.
- A session ends on an identification from both ends. The DISCACK and the
  shutdown DISC carry one in the same transmission; a session that ends
  without a teardown (the link lost, an `ABORT`) identifies once, best effort,
  if anything has gone out since the last identification; and a refusal
  identifies, in the same transmission as its CONNACK where the two fit. The
  identification on the timer goes out at the rung a call uses, not at the
  session's current mode.
- A call that opens no session ends on an identification. When nobody
  answers, the last CONNECT of the six carries it in the same transmission,
  as the first does; a call that is refused, withdrawn or cut short after a
  CONNECT that went without one identifies once on its way out. The first
  CONNECT counts too: where the identification and the CONNECT cannot share
  a transmission (a `-max-transmit` with room for one frame), a call that
  ended after its first attempt used to end on the CONNECT.
- A broadcast name (CQ or ALL) is refused as the station's callsign, from
  `-mycall` and from a client's `MYCALL` alike, and as any of `MYCALL`'s
  aliases.
- A callsign that is not valid UTF-8, or holds Unicode whitespace, control or
  format characters, is refused, and callsign case is folded in ASCII alone.
- `-mycall` is checked before any hardware opens. A value that is really the
  next flag is refused, and N0CALL or a callsign with no digit draws a warning,
  from `-mycall` and from a client's `MYCALL` alike.
- The bounds on transmitting cannot be configured away: a `-txdelay` outside 0
  to 2 s, a `-max-transmit` of zero or less, and a `-probe-budget` outside 10 s
  to 24 h are refused before any device opens.
- Carrier sense reads a channel it has no current reading of as busy. The
  reading used to have no age. It is written once per 100 ms of captured
  audio, and a station read the last one for as long as nothing replaced it:
  with a capture device that had stopped delivering audio without closing,
  or with the receiver held up inside one long piece of work, "clear" stayed
  clear and the station keyed on a channel it was no longer listening to
  (shown with stand-ins by the security review of 2026-12-28: forty quiet
  chunks, two seconds of nothing, and the transmitter keyed). A reading is
  now believed for the length of its chunk and 200 ms more. The 200 ms is
  from timing the receiver on this tree's kept recordings on one Mac:
  100,077 calls, 99.9 % of them within 104 ms and 53 over 200 ms. A receiver
  that is slower than its audio all the time, on a machine too small for the
  waveform, has no current reading either: each of its readings looked fresh
  and was of audio up to 0.9 s old. Such a station now does not transmit
  until it keeps up. A
  transmission asked for with no current reading waits for one as it waits
  for a busy channel, and after 30 s fails saying that the station has no
  reading, not that the channel was busy.
- A transmission that follows the station's own, with nothing decoded in
  between, waits until a second of audio has been heard after that one ended.
  Audio captured while keyed is not judged, so a second keyup asked for at
  once was judged on the reading from before the first, and a station that had
  come up meanwhile was keyed over. The first audio after an unkey is no
  better: it was captured while still keyed, or by a radio that has not come
  back to receive (0.60 to 0.70 s on one bench radio, over 18 keyups), and
  sounds quiet whoever is on the air. Decoding another station's frame ends
  the wait at once, so an answer is not held by it; what pays it is the
  station that acknowledges the last data and then sends some of its own, or a
  DISC, which goes up to about 0.9 s later than before. A radio that takes
  longer than a second to hear again is not covered. Shown with stand-ins, not
  on a radio.
- A station whose capture device has delivered nothing for five seconds says
  so in its log, once: that it cannot hear the channel and will not transmit
  until audio arrives again. It says once more when the audio is back.
  Nothing in the host interface reports the state, and `BUSY` is not raised
  for it. After five minutes with no audio `run` and `tx` stop, with exit
  status 1, as they do when the sound card disappears outright: a station
  that can neither hear nor transmit is not left running for someone to find.
  That includes one whose device never delivered anything after it was
  opened. It leaves without the DISC and closing identification it would
  otherwise send, because those wait for a clear channel too and it can no
  longer tell. A station whose sound card disappears sends them only if they
  begin within the 0.3 s its last reading still counts. A station replaying a
  recording (`-audio wav`) is outside all of this; one run without audio
  (`-audio null`) is not stopped, and since it hears nothing it does not
  transmit.
- How long after its own transmission a station will discard a frame equal
  to one it just sent, as its own signal heard back through its receiver,
  now follows the sound backend: three seconds of captured audio as before,
  or as much as the backend says its capture path can hold where that is
  more. Only macOS with `-record` is: 3.8 s, by the count of its buffers.
  With a stalled reader 3.4 to 3.5 s was measured there on 2026-12-27, past
  the three seconds, so a frame of the station's own could have reached its
  session as the far station's. `alsa-exec` and `sox` cannot say what they
  hold and keep the three seconds.

#### What a frame from the air is trusted for

Changes that came out of a security review of the link layer (2026-12-28).
Several change what is sent or accepted on the air; those are also listed
under "What changed on the air" above.

- A refused call is answered with the caller's own session identifier, and
  the identification sent with the refusal cites none. A station that was
  busy used to answer with the identifier of the session it was in, or of
  the call it was making. Data and a disconnect are acted on when they cite
  that identifier and on nothing else, so any station could ask for it with
  one call under any callsign and then put data into the session as the
  peer's, end it, or answer the call in flight. Shown in tests of the link
  layer, not on the air.
- A call is ended only by a refusal that cites it. Any refusal addressed to
  the calling station used to end its call, reported as refused by the
  station called: a late "busy" from a station called just before did that
  with nobody forging anything. A refusal or an acceptance for another call
  is now passed over, and the wait for this call's answer goes on.
- A selective reject pads its bitmap with ones. Padded with zeros, a copy
  of one that arrived late, or twice, told the sender that frames sent since
  had arrived: one of them lost was never sent again, the sender reported
  the transfer complete, and the receiving client was left with the data up
  to that frame and none after it. It needs a reply to arrive late and two
  particular frames to be lost, and has not been seen on the air; it was
  reproduced between two stations in a test, where the far client held 5
  frames of 12.
- A lost group is no longer reported delivered on the strength of an
  acknowledgement the station had remembered from more than 32768 frames
  earlier, nor the end of a single write longer than that before it is sent.
  And an old acknowledgement played back while a message is being sent no
  longer confirms the part of it that has not gone out. All three shown in
  tests of the link layer. One played back after 65536 frames in the same
  direction, when the numbers have come round, can still be taken for a new
  one (`docs/SPEC.md` §30.5.4).
- A reply that confirms nothing no longer keeps a transfer going. A far end
  that answered every group with "nothing received" had it sent again at
  once, without end: the send never failed and the station went on
  transmitting. Such a reply is now passed over, and the group gets the
  retry budget and the backoff that silence gets, after which the session is
  over. Shown in tests of the link layer.
- A data frame or an acknowledgement says which end of the session sent it
  (one flag bit, no extra octet), and a station drops one marked as its own.
  A station that heard its own frame again, off a repeater that plays back
  what it hears or later than the three seconds for which the radio layer
  discards its own echo, used to take it for the other station's: its own
  data was handed to its own client as received, and its own acknowledgement
  confirmed data the far end never got. Shown in tests of the link layer;
  the radio layer's echo filter was not part of them.
- A session's peer is given up as gone after three identification intervals
  counted from where the session opened. The count used to start at the
  first frame heard in the session and was not cleared between sessions. So
  a station that answered one call and then heard nothing stayed connected
  until its host hung up (one was still connected 40 minutes after the far
  station was cut off, on the simulated cable), and one CONNECT under any
  callsign is enough for that. And a session opened more than those 27
  minutes after the previous one's last frame was dropped within 30 seconds
  if its peer had sent nothing yet (with a 30-second identification interval
  and 100 s between the sessions, 7.7 and 7.8 s after connecting in two
  runs). Shown in tests of the link layer, not on the air.
- Only a frame that cites the session counts as hearing the peer. A frame
  that bore the peer's callsign used to count whatever it cited, so a
  station that had never heard a session could keep a dead one open with an
  identification in the peer's name. A station in a session now identifies
  citing the session when it makes a general call too, since that
  identification stands in for the one its peer is waiting to hear. A BEACON
  does not count whatever it cites (`docs/SPEC.md` §30.8), because a station
  in a session sends none; one used to put off the 90 seconds or more after
  which a silent peer is written off. A station running an earlier build still
  counts one.
- A call under the callsign of the station a session is with no longer ends
  the session by itself. The station asks its peer first, and a peer that is
  still there says it made no such call. Before, any station could end a
  session it had never heard with one call. It still can end an idle one if it
  also keeps the peer from answering; `SECURITY.md` says how. A station that
  really has restarted, or dropped its side, gets back in one round later: 9.1
  to 10.1 s against 2.8 to 3.3 in the link simulator at the shipped defaults,
  five runs each. The callsign is compared without regard to case, as
  everywhere; a peer whose callsign came back in another case used to be
  refused as a stranger.
- A frame marked as carrying an authentication trailer (`FlagAuth`) is
  dropped. This release has no authentication, so it cannot tell such a
  frame's payload from its trailer; it used to act on the frame and hand the
  trailer to the client as data. No sterna station sends one.
- A routed frame is acted on only once it has completed its route, whatever
  its type. Where the two ends of a routed session also heard each other, a
  disconnect was answered from the copy heard directly, over the relay's
  repeat, and then again from the relay's copy, and a refusal overheard on
  its way ended the call.
- A station run with `-digipeat` repeats only calls, sessions, teardowns and
  identification, never a frame of its own, and gives other stations ten
  minutes of its transmitter at once and one second in ten after that. It
  used to repeat any frame that named it, for anybody, without limit. A
  transfer of more than about 190 kB through a relay (`anyradio`,
  QAM16-3/4) now fails part-way. The identification it sends with what it
  repeats cites no session, where a relay that was in one itself told
  anybody who named it which. Counted in tests of the link layer; no
  relay has been tried on the air.
- What anybody can make a station transmit is bounded. Refused calls, and a
  disconnect repeated for the session before this one, share ten seconds of
  transmitter time, which fills again at one second in twenty: a refusal to
  every attempt of a call, and then one in about 24 seconds. Calls a
  listening station takes have ten minutes, filling at one second in ten:
  some 250 sessions at once and then 150 an hour. When a store is empty the
  station stays silent and logs it. A station that was not even listening
  used to answer every call it heard, and one call every two seconds kept it
  keyed for half the time; so did calling a listening one and hanging up.
  Counted in tests of the link layer. No flag or command changes the figures.
- Data waiting to be sent again when a session closes is not sent in the next
  one, also when that one has the same identifier, which the calling station
  chooses. The count of a peer's repeats, which steps the mode down after two
  in a row, starts again with each session.
- The lead-in learned for each station is remembered for the 64 stations
  most recently worked, not for every callsign that ever called.

#### Host interface

- `sterna-chat`, a keyboard-to-keyboard chat, as a separate program
  (`cmd/sterna-chat`, built with `go build ./cmd/sterna-chat`; no release
  archive carries it yet). It talks to a running `sterna run` over the host
  interface and uses only what `docs/TNC.md` documents: `CHAT ON`,
  `CQFRAME`, `CONNECT`, `DISCONNECT`, `ABORT`, `HEARD` and the `DATAGRAM`
  lines. Six commands: call a station, make a general call, list the
  stations heard, say a line to everyone in range, hang up, leave. It has no
  callsign setting and never sends `MYCALL`: the station's callsign is the
  modem's, and the modem identifies every transmission. A typed line is
  marked delivered only when the modem's `BUFFER` count shows the far modem
  acknowledged it, and is otherwise marked as not confirmed; a message to
  everyone is marked sent and never confirmed, since nothing acknowledges
  one. It writes nothing to disk. Its non-test code imports only Go's
  standard library, and its test records every line two instances send
  the modem and checks each against the command table of `docs/TNC.md`.
  Shown between two stations on the simulated cable, each program on real
  loopback sockets to a whole station: a general call heard, a call, lines
  both ways and both at once, a message to everyone, a hang-up, with each
  station's identification checked on the cable (10 runs of 10, and 3 of 3
  under the race detector). On that
  cable at the shipped defaults a line reached the far program in 0.8 to
  1.7 s with the other side idle, and both typing one line at the same
  moment cost up to 16.8 s for the second of the two, with no session lost
  in 20 rounds. `docs/CHAT.md` has the commands, the figures, the text
  format on the air and the limits. Not yet run on the cabled rig or on
  the air.
- Unconnected datagrams: `DATAGRAM ON` / `OFF`, `DATAGRAM <kind> <base64>
  <ref>`, and `DATAGRAM SENT`, `FAILED` and `RX` lines, for a short message
  to every station in range outside any session, which is what a group chat
  or a bulletin needs. A sterna extension, not a VARA command; its lines
  follow the `DATAGRAM` lines proposed for vardeFM (its issue #26), with
  which nothing has been agreed, and `docs/TNC.md` says where they differ.
  On the air a datagram is a BEACON frame to `ALL` (`docs/SPEC.md` §30.15),
  with the station's identification in front of it in the same
  transmission, at the calling rung, after waiting for a clear channel. The
  modem sends it once: nothing acknowledges, repeats or routes one. A
  station sends at most one in 30 seconds, of at most 128 octets, keyed for
  at most 5 seconds with its identification, never during a session and
  never later than it was asked for; no command or flag changes any of
  that. A full datagram from a ten-character callsign keys for 2.01 s at
  the calling rung on `anyradio` (1.66 s on `dataport`, 1.23 s on
  `dataport-wide`), counted from the waveform's samples. Received datagrams
  go only to a client that has sent `DATAGRAM ON`, as one base64 token; a
  client that has not is written nothing new, and a station with no such
  client treats the frame as it always treated a BEACON. Shown between two
  stations on the simulated cable through their command sockets. Not yet
  tried on the air.
- A KISS port, off by default: `sterna run -kiss` serves standard KISS over
  TCP two above the command port (8302). The data of each KISS data frame
  written to it goes out as one datagram of a new kind, 3 (`docs/SPEC.md`
  §30.15.1), through the same admission as the `DATAGRAM` command, so it
  shares that command's bounds: one frame of at most 128 octets in 30
  seconds for the station, identification in front, carrier sense, never
  during a session, nothing under `-monitor`. A frame that cannot go when it
  is written is dropped, counted and logged, never held: a KISS program
  cannot be told. Each datagram of kind 3 that is decoded is written to
  every KISS program connected, up to 4 of them, as a data frame on KISS
  port 0. KISS parameter frames (TXDELAY, P, SlotTime, TXtail, FullDuplex,
  SetHardware) and Return are accepted and change nothing. **On the air
  these frames are not AX.25**: they are sterna datagrams, which no ordinary
  packet station, digipeater or APRS gateway decodes. A connection that does
  not begin with the KISS frame delimiter is closed, so a web page's request
  is not read as a frame. Shown between two stations on the simulated cable,
  with a test's own KISS encoder and decoder standing in for a client.
- `docs/TNC.md` says what a client needs that it did not say, found by writing
  that program from the document: which commands are answered `OK` or `WRONG`
  and that the answers come in order (and which queries can answer a bare
  `WRONG`), that a host need not send `MYCALL`, what `BUFFER 0` does and does
  not show ("Knowing that data arrived"), that `PENDING` does not say whose
  call it reports, that a general call is not refused during a session, that
  the datagram and general-call intervals are separate, the grammar of an age
  in `HEARD`, that a displaced client's connection is closed and that the
  client that displaced it is not told of a session it took over, how the
  refusal of a `CONNECT` is told from the end of a session that came up
  meanwhile ("Two calls at once"), and which lines have no order between them.
  No behaviour changed for any of these.
- `DISCONNECTED` is written before the `BUFFER 0` that a session's end
  causes. A session that ends takes the count of unacknowledged octets to 0
  with it, and a client reads `BUFFER 0` as "everything I wrote was
  acknowledged". The two lines used to be written in whichever order chance
  gave when both were ready at once, and the link layer cleared the count a
  moment before it reported the end, so a client could be told `BUFFER 0`
  first and take data the far station never acknowledged as delivered. The
  link layer now reports the end before the count can read 0, and the
  unsolicited `BUFFER 0` waits while a notification is waiting to be
  written. The answer to a `BUFFER` query is still not ordered against
  `DISCONNECTED` (`docs/TNC.md`, "Knowing that data arrived").
- A client that reads slowly is still told of every session's end before the
  next one's beginning. The link layer dropped those notifications like any
  other when its queue was full, and what the client then went on writing for
  one station was sent to the next.
- `BUFFER` counts what the modem has read from the data socket as well as what
  the link layer holds, so it no longer reads 0 in the middle of a write;
  `sterna connect -send` used to hang up on that 0 and lose the tail of the
  file.
- What a client writes for one station is never sent to the next. When a
  session ended with a long write still coming through and another station's
  call was answered at once, the rest of the write was transmitted to that
  station; a disconnect forged by anyone who had heard the session, with a
  call behind it, was enough. Data is now carried in the session it was
  written in or discarded, and the next `CONNECTED` waits until the data
  socket has been read empty, at the earliest half a second after the
  `DISCONNECTED` before it. Reproduced and tested over loopback with the link
  layer at its shipped timers, not on the air. Also, a send whose session
  ends no longer waits out its acknowledgement time (up to 16 s at the
  defaults), during which the next session's data stood still.
- Received data that cannot be delivered to a client ends the session, so the
  client sees its stream end rather than a stream with a hole in it.
- Lines a displaced command client had sent and the modem had not begun on are
  dropped. They used to run after the takeover: a `LISTEN OFF`, a `MYCALL` or
  a `CONNECT` from a client that was gone, answered `OK` to the one that had
  replaced it.
- The command port closes a connection that speaks HTTP, so a web page's
  request is no longer obeyed; a command line is capped at 64 KiB; and a new
  connection takes the port from a working client only once it has sent a
  command this station knows. It also closes a connection that sends anything
  but text. A TLS client is not HTTP and used to take the port: the working
  client was closed, commands hidden in the TLS message were obeyed, and
  listening went off when the intruder left. A connection that stays silent
  no longer takes the port over after a minute, one that sends something and
  no command is closed after one, and at most 16 may wait. A client that sent
  nothing and waited to be spoken to would now wait for ever; none is
  known.
- One call or probe at a time: a `CONNECT` or `PROBE` while one is in flight
  answers `WRONG`, and `ABORT` stops a call or probe in flight or still
  waiting to start.
- When a client goes, probe answering and its budget go back to
  `-answer-probes` and `-probe-budget`, as the callsign already went back to
  `-mycall`, and listening is switched off, as it already was. A departed
  client's callsign stays until the teardown of a session it left up, or of a
  call it made that was answered as it left, has gone out, so the session ends
  under the callsign it ran under.
- `CQFRAME <call>` with the callsign alone is taken, as a general call at
  this station's own profile; it answered `WRONG`. A form naming digipeaters
  answers `WRONG` and transmits nothing, since a general call carries no
  route on the air.
- General calls are held to one every 30 seconds: a `CQFRAME` sooner than
  that after the last one that keyed the transmitter, or may have, came back
  answers `WRONG`. The interval is the
  station's, carries over from one client to the next, and no command
  changes it. It runs from a call that keyed the transmitter: one the channel
  never cleared for transmitted nothing and may be made again at once.
- `CQ NOTSENT`, a sterna extension, follows a `CQFRAME` that was answered
  `OK` and then could not be transmitted. A call that was transmitted has no
  line of its own. `PENDING` and `CANCELPENDING` bracket every general call
  the link layer takes up, one the channel never cleared for as much as one
  that went; a call it never took up, because the station was stopping or
  was busy with something else for two minutes, has
  no bracket. `CQ NOTSENT` may arrive before, between or after the two.
- With `CHAT ON`, each data block received is followed by an `SN` line, as
  the published command document describes, until `CHAT OFF` or until the
  client goes or is displaced. `docs/TNC.md` has a table of the published
  chat commands and what sterna does with each.
- An entry of `HEARD` ends with the signal-to-noise ratio of the station's
  last frame when there is one: `HEARD <call> <last> <first> <frames>
  [<snr>]`. It is the receiver's newest measurement when the frame was
  registered, and for a station heard through a digipeater it is the
  digipeater's signal.
- `BUSY` and `PTT` notifications no longer wait behind a client that has
  stopped reading, so a stalled client cannot hold up capture or keying.
- The TNC ports are bound before the radio opens, so a port already in use
  stops the start with nothing touched, and the run exits with an error rather
  than status 0. `-bind ::1` now works.
- `-monitor` no longer listens, and the `-listen` help says what
  `-listen=false` does: a call to the station is refused with a short
  transmission, and only `-monitor` keeps the transmitter silent.
- A command the station does not know is logged at the default level, once
  per verb per client, and a failed call logs this station's profile and says
  to check that both ends run the same one.
- A client that repeats a refused command, or reconnects in a loop, no longer
  writes a log line each time: eight lines of a message at once, 32 for an
  unknown command, and then one a minute.
- When a group's retry budget is spent, the modem's log says where the one
  last attempt goes: "retry budget spent; one last attempt, at the calling
  rung" when the ladder was dropped to that rung, and "… at the rung already
  held" when the mode is pinned or the ladder was already at the calling rung
  or under it. The line read "one last attempt at the most robust rung" in
  both cases, and the calling rung is one rung above the most robust mode.
- `sterna run` whose audio capture ends says so: "the audio capture ended
  with nobody stopping it: the audio device is no longer delivering samples",
  with the backend named, and exit status 1, as `sterna rx` already did. It
  said "arq: receiver stopped". Over a recording (`-audio wav`) it now stops
  with the file and exit status 0, as `rx` does; that was status 1 too.
- `sterna connect` waits for the `OK` or `WRONG` answering each command and
  stops on `WRONG`; `-recv` writes each later session to FILE.2, FILE.3 and on
  rather than over the first; and the far station's control characters are
  kept off the terminal.
- `sterna connect` hangs up, and `-send` stops its clock, when the modem's
  `BUFFER 0` arrives, and `-send` prints the time to a tenth of a second. It
  looked for that 0 every three seconds, so it hung up as much as 3 s after
  the 0, the time it printed was rounded up to a multiple of 3 s and its
  bytes/s came out low: on the air on 2026-11-13, a 2000-byte transfer that
  the modem's log put at 6.2 s from the CONNACK to the last ACK was reported
  as "9s (222 bytes/s)". The time still carries the modem's own tick: the
  modem looks for a changed `BUFFER` every 500 ms, so the 0 can arrive that
  long after the acknowledgement. On the air on 2026-11-14 the new line read
  "Sent 2000 bytes in 6.5s (310 bytes/s)" for a transfer the modem's log put
  at 6.2 s, and over four transfers it stood 0.1 to 0.5 s over the modem's
  own time.
- `sterna connect -send` no longer reports a file as sent when the session
  drops before the modem has sent a single `BUFFER` about it: it says the
  session dropped before the modem reported any of the bytes acknowledged, and
  exits with an error. On the air on 2026-12-09, with `sterna connect` driving
  the VARA FM modem in place of sterna, a session that connected and then
  carried nothing until the modem's own timeout 157 minutes later ended in
  "Sent 2000 bytes in 9465.9s (0 bytes/s)", with 0 bytes at the other station.

#### The receiver

Shown in simulation and on recordings, not on the air, and none of what it
costs has been measured on a Raspberry Pi. What is left is under
"Known issues and limitations" below.

- A frame under open-squelch hiss is found when the hiss is in the same
  look. A frame over a carrier that quiets the hiss sits under the hiss,
  and the receiver's timing search refused every part of a frame more than
  6 dB under the loudest sustained level in the audio it was looking at,
  counting nothing. A keyup handed to the receiver whole with a second of
  hiss ahead of it lost every frame, and one in periods of 400 ms or a
  second lost some or all of them; in the 100 ms chunks the capture
  backends deliver, the last frame of a keyup was lost when the far carrier
  dropped less than 30 ms after it at a station whose radio does not mute
  (synthesised at the levels of a recording of 2026-09-28, hiss −30 dBFS
  and frames −52: 20 of 40 frames at tails up to 28 ms, none from 30 ms,
  and none at any tail in 256-sample periods). sterna unkeys 30 ms after
  its last sample, so two sterna stations at their defaults were just
  outside the last case, and no recording decoded in 100 ms chunks changed.
  These now decode, a frame that fails under the hiss is counted where it
  was not, and one recording of 2026-11-05 that gave 8 frames in 400 ms
  periods gives the 10 it gives in 100 ms chunks. Hiss back on the very
  sample after a frame ends, at a receiver that learned its floor from the
  hiss, lost 6 of 40 frames and now loses none. One edge is left: frames
  20 Hz off and 8 dB under a second of hiss handed over with them in one
  call (36 of 40, was 1). `TestAFrameThatSharesALookWithHiss` and
  `TestAKeyupInARegionThatBeganInHiss` in `phy/ofdm`.
  The cost is receiver time when nothing decodes. On an Apple M4 Pro the
  recordings kept for the tests took 9 % longer to decode (233.6 s, now
  253.8 s), and the longest single 100 ms look went from 21 to 167 ms on 31 s
  of a foreign waveform and from 3.2 to 4.2 s on a recording of frames
  under mains hum. Carrier sense is brought up to date when a look ends, so
  a long look is a late reading. The next entry brought both of those looks
  down.
- What one look of the receiver costs is bounded. Audio made of many levels,
  each a little under the one before, had it read the rest again for one level
  after another: 72 s of such audio, which anyone on the channel can send,
  took one look of 8.4 s on an Apple M4 Pro, and carrier sense waits for a
  look to end. A look now reads at most three times the audio it is given,
  unless it goes back over audio already read (below), and the 72 s take
  2.1 s. No recording and no test lost a frame by it. A filter
  that was run again for each frame start a look tries is now run once, with
  the same result to the bit: the longest look on a recording of frames under
  mains hum went from 4.1 to 1.9 s, and on 31 s of a foreign waveform from 166
  to 123 ms. One call can make several looks, and those at one burst that
  delivers nothing, or at one part of it that settles by itself, are bounded
  together, at about three times that audio and 30 s more (a look at a burst
  still arriving comes on top; [SPEC.md](SPEC.md) §20.9.2): without that,
  audio made for it kept one 100 ms call busy for 5.9 s, now 1.5 s
  (`TestARegionIsNotGoneBackIntoForEveryHeader` in `phy/ofdm`). Not measured
  on a Raspberry Pi.
- A frame cut off part-way at a station idling in open-squelch hiss is
  counted. When the far carrier went during a frame and the hiss came back
  over the rest of it, the header had been read and the frame was counted
  as undecodable only if the receiver's region then ended, which on an open
  squelch it does not: ten of ten such frames went uncounted, also after a
  later keyup had decoded, and all ten were counted when a receive mute
  followed the hiss. Each is counted once now, when the receiver has moved
  past it (`TestAFrameCutOffByReturningHissIsCountedOnceAndNotWaitedFor` in
  `phy/ofdm`).
- A header whose frame never comes no longer deafens the receiver. A header
  says how long its frame lasts, and the receiver waited for that long before
  it looked at anything behind it. On an open squelch, or a carrier that
  stays up, a transmission that broke off after the header of the longest
  frame there is (4095 octets of BPSK-1/2) cost whatever followed it for 51 s
  on `anyradio`, 36 s on `dataport` and 18 s on `dataport-wide`; after a frame
  of 440 octets it was 4.3 and 2.8 s on the first two. With a squelch that
  closes, such a header held back the frames of the next keyup until it ended,
  the first by up to 3.7 s. The receiver now listens for the rest of the frame
  while it waits, and goes on looking for others when it is not there: over
  135 synthesised scenes every one of 2403 frames came out within 0.1 s of its
  end, where 2104 came out at all and 1893 within a second. A frame that fades
  and comes back, or that a stronger station's headers land on, is delivered
  as before (`TestHeadersLandingOnALongFrameDoNotPutItOut`). A header whose
  frame never came is counted as undecodable, and logged, once a later frame
  has been delivered; before, most of those behind an open squelch were not
  seen at all, so a channel with such headers on it now reports more
  undecodable frames than it did. Four frames of a recording under mains
  hum that were lost without a trace are now counted as undecodable. When two
  stations send at once and a short QPSK-1/2 frame lands on a long BPSK-1/2
  one, one of the two is delivered as before, but where the short one is 3 dB
  stronger it is now sometimes the short one (8 of 18 placements) where it
  was always the long.
  `TestAHeaderWhoseFrameNeverComesDoesNotDeafenTheScan` in `phy/ofdm`; not
  tried on the air, and its cost not measured on a Raspberry Pi.
- A dip in level inside a frame no longer ends the frame for the receiver. The
  receiver finds a transmission by its level, and a dip longer than one symbol
  (21 ms) used to end it there: the part of the frame before the dip was read
  as a frame cut short and thrown away, also where the frame's own error
  correction would have carried it across. Once a frame's header has been
  read, the receiver now goes on through a dip for as long as the rest of the
  frame is heard, and for 0.43 s past where it was last heard, which is longer
  than the longest gap a frame survives. Offline, on a simulated path fading
  three times a second to a hundredth of its level, a call's CONNECT was
  decoded 183 times in 400 where it was 71, and 199 times where it was 46 when
  it followed an identification in the same transmission: on that path a frame
  behind another was cut more often than a lone one. Of seven other fading
  paths one gained (fading once a second to the same depth: 237 of 400 where
  it was 190) and six did not change. On a quiet channel every frame tried
  with 44 ms or more of its body missing was lost, and the most robust modes
  now come through a gap of up to 0.26 s. A header with nothing behind it does
  not hold the receiver for the length it states (up to 52 s) but for half a
  second, and no longer keeps it from following a channel that has become
  louder. Simulator only; not checked on the air.
- A frame whose start came in a fade is no longer lost when the rest of it is
  clear. The receiver read its header as it arrived, but when the whole
  frame was there it searched for the start again, and refused it for being
  more than 6 dB under the rest. It now goes back to where it read the header.
  On eight simulated fading paths a call's CONNECT was decoded 2202 times in
  3200 alone and 2274 behind an identification, where it was 1822 and 1796
  before this and the change above. An air recording of a session under mains
  hum gives seven frames where it gave five. The same search could also take
  the frequency of another station that followed closely: with the first 20 Hz
  low and the second 2 to 50 ms behind, 34 of 80 first frames were decoded
  on `anyradio`, and now all 80. Two such frames that arrive whole in one piece
  of audio can still be lost to each other.
- `Undecoded` counts more truthfully. A frame that failed could be counted by
  each look that came to it (in 126 of 5400 runs over random mixes of frames it
  read more than were lost, now in none), and one that stopped and was followed
  closely by another station's was sometimes not counted.
- A frame 20 Hz off frequency is no longer lost beside something short and
  loud. The search that removes a carrier offset before timing looked only
  at audio within 13 dB of the loudest moment in what it was handed, so a
  radio's receive audio returning as a step ahead of a frame, or the first
  of the hiss coming back after one, left the offset in. Synthesised with a
  click 25 dB over the frames and 70 ms ahead of them, anything from none
  to all of 40 frames were lost at 20 Hz, depending on how the audio was
  sliced (20 of 40 in 100 ms chunks behind a click of 40 ms), and none on
  frequency or 10 Hz off; none is lost now
  (`TestSomethingShortAndLoudBesideAFrameOffFrequency` in `phy/ofdm`).

#### Two stations sending at once

Measured in the link simulator on 2026-12-27 and 28, not on the air: two
stations in a session at the shipped defaults (a 500 ms TX delay, the
`QAM16-3/4` ceiling with rate control on, a 4 s acknowledgement timeout, 5
retries), each handed one frame of data at the same instant on a clear
channel, so that both key up and neither hears the other
(`LINK_COLLISION_MEASURE=1 go test -count=1 -run TestCollisionAtShippedDefaults ./internal/link`).
Each line is the line above with one more change, twenty runs of each taken in
turn, one at a time, with the machine's load average between 2.5 and 8.1. A
run in which one station deferred instead of colliding is left out.

| | session kept | first retransmissions collided again | both transfers done, median |
|---|---|---|---|
| before | 2 of 19 | 6 of 19 | 36 s, the two that finished |
| a retransmission states the current acknowledgement | 10 of 20 | 12 of 20 | 23 s |
| and the two ends of a session back off apart | 19 of 19 | 0 of 19 | 23 s |
| and the backoff is spent listening | 20 of 20 | 0 of 20 | 13 s |

Before, a session rarely survived this: counting the earlier runs of those
two days as well, 49 of 51 were lost, the link reported down at both ends 41
to 59 s later, and in 44 of those 49 both frames had been delivered by then
(counted again from the kept logs on 2026-12-28; this said 45 of 50, which
took in a run where one station deferred and the session was lost anyway).

- A retransmitted data frame carries the acknowledgement as it stands when
  it is sent again. It repeated the one from its first attempt. When both
  ends have sent at once each needs the other's acknowledgement, the two
  acknowledgements go out together, one is lost under the other station's
  carrier, and the one that arrives equals the one its receiver has just sent
  and is discarded as that station's own signal; the data frames are then the
  only way either end can say what it has received.
- The two ends of a session wait different lengths before a retransmission:
  one up to 0.5 s, the other 1.5 to 2 s, where both drew anywhere from 0 to 2
  s. Which end waits longer follows from the session's identifier and a count
  of the station's transmissions (below), not from who called, and changes
  from one retransmission to the next. A station does not hear the other key
  up until that station's TX delay and its own capture latency have passed,
  about 0.7 s, and two draws from 0 to 2 s fall inside that more often than
  not. Before any one retransmission a station now waits 0.25 s or 1.75 s on
  average, on a link that is losing frames to noise as well; over attempts and
  sessions that is the 1 s it was.
- A station listens through that wait, and for as long as it can then hear a
  transmission arriving, and acts on what it hears before it retransmits. It
  slept through the wait, so a reply that was only late was retransmitted
  over, and a frame from the far station that arrived in it was acknowledged
  after the retransmission and not by it.
- Data waiting to be retransmitted is not sent in another session. Between
  2026-12-27 and 28 (never released, never on the air) a retransmission was
  encoded again whole, so if the far station called again under a new
  session while a frame waited, or disconnected and another station's call
  was answered, the frame went out as the first data of that session and was
  delivered there. It now stops, its data is refused to the host as data
  with no session is, and the new session stays up. Before 2026-12-27 the
  frame was repeated under the old session, which the far station ignores,
  and when its retries ran out the new session was closed for it.

The two lines that back off apart were taken with the choice of which end
waits longer fixed for the session. As released it changes at each attempt,
and the last line taken again that way kept 19 of 19 sessions in a median
12.8 s, against 18 of 18 in 12.6 s for the fixed choice in the same twenty
rounds (load average 3.3 to 7.8), and 16 of 16 in 12.6 s with the next
paragraph's change as well.

The TX delay is most of the time a station cannot hear the other key up,
and the modem lengthens it by itself, to as much as 2 s, for a far station
that misses replies. So the end that waits longer waits at least a second
plus its own TX delay, which at 500 ms is the 1.5 s above. With the delay at
900 ms and at 1500 ms at both stations, twelve runs of each (load average 3.9
to 9.7): 12 of 12 sessions kept at each, in 15 s and 18 s (medians), and no
first retransmissions collided again. With the longer wait left at 1.5 s,
twelve earlier runs at 1500 ms lost one session and the first retransmissions
collided again in 10.

That is with both stations at the same delay. A station cannot know the
other's delay and uses its own, and when they differ the first
retransmissions can still collide: the station with the longer delay has its
timeout run out later by the difference, and is inaudible for longer by the
difference again. With one station at 900 ms and the other at the shipped
500 ms (`LINK_COLLISION_TXDELAY_B=900ms`), twenty runs of each in turn on
2026-12-28, 08:27 to 10:17 UTC, load average 1.8 to 7.1:

| | session kept | first retransmissions collided again | both transfers done, median (range) |
|---|---|---|---|
| before any of this (52c9459) | 0 of 19 | 17 of 19 | none finished |
| the first four changes | 20 of 20 | 5 of 20 | 13.6 s (13.2 to 33.0) |
| all of it, as released | 19 of 19 | 6 of 19 | 14.1 s (13.2 to 22.6) |

In every run of the last two lines that collided again, the station with the
shorter delay had drawn the longer wait (11 of the 19 runs in which it did;
none of the 20 in which it drew the shorter). In 2 more runs of the last
line nothing collided again and a round was still lost: an acknowledgement
arrived that equalled the one its receiver had just sent and was discarded
as that station's own signal. A pair of stations whose TX delays differ
should expect about one simultaneous send in four to cost a second
collision, and the session to stay up.

Every figure above is from two stations sending one frame each. With one
station sending a group of three frames to the other's one
(`LINK_COLLISION_CHUNKS_A=3`), the station with the one frame hears the end
of the group, asks for what it lost with a selective reject, and its own
frame times out in the same second. Twenty runs of each, taken in turn on
2026-12-28, 08:25 to 10:15 UTC, load average 2.5 to 9.6:

| | session kept | first retransmissions collided again | both transfers done, median (range) |
|---|---|---|---|
| before any of this (52c9459) | 19 of 20 | 6 of 20 | 17.8 s (12.9 to 43.1) |
| the four changes above | 18 of 20 | 12 of 20 | 19.6 s (12.1 to 42.1) |
| and the choice of end counted from the last frame heard | 20 of 20 | 7 of 20 | 13.9 s (12.2 to 29.2) |
| and no retransmission onto the answer to a selective reject | 20 of 20 | 0 of 20 | 12.6 s (11.9 to 15.1) |

So for unequal groups the four changes above were no better than what they
replaced, and the reasons are in the last two lines:

- Which end waits longer is chosen by how many data transmissions a station
  has made since it last heard the other, not by how many times it has sent
  the group in hand. The two are the same number after one frame each way.
  They differ once one station has had a reply and the other has not, and
  the two ends, one attempt apart, then waited alike or not as the session's
  identifier had it: in the middle line's runs, alike in 12 of the 21 rounds
  in which both timeouts ran out together, and both lost sessions ended that
  way after five collisions. Counted from the last frame heard: in none of
  8.
- A station that has sent a selective reject and heard nothing since does
  not retransmit data of its own for 1.5 s after it (a quarter of the
  acknowledgement timeout plus its TX delay). The far station answers a
  selective reject at once, and that answer cannot be heard until its
  carrier sense has let it key and its TX delay has passed; a station whose
  own timeout ran out in that time, and which drew the short wait,
  transmitted over the frames it had asked for.

With all of it, one frame each way as in the first table: 20 of 20 sessions
kept, none of the first retransmissions collided again, 12.6 s (12.2 to
13.6), in the same rounds.

Two stations of different sessions have nothing in common for the rule to
use, and no pair of sessions was run. By proxy, with the two ends of one
session made to draw as such a pair would, twelve runs of each in turn (load
average 3.2 to 10.2): 1 of 12 sessions was lost with the choice left to
chance at each attempt at both ends, which is what such a pair gets from this
release; 2 of 12 with the single draw from 0 to 2 s of before; and 8 of 12
with both ends in the same quarter throughout, which is what a choice fixed
for the session would have given half of all such pairs, and why the choice
is not fixed.

A link that only loses frames to noise was measured for what this costs it
on 2026-12-28: a 2048-octet transfer one way at -3 dB from the `QAM16-3/4`
ceiling (`TestAdaptFallsBackAndStillDelivers`), each run once before any of
this (52c9459) and once as released, one at a time.

| | before | as released | pairs faster, slower |
|---|---|---|---|
| shipped timers, 20 noise seeds, 10:38 to 11:13 UTC, load average 2.8 to 11.1 | 380 bit/s (320 to 482) | 376 bit/s (282 to 588) | 10, 10 |
| the test's shortened timers, 20 noise seeds, 11:24 to 12:05 UTC, load average 2.3 to 10.4 | 632 bit/s (354 to 782) | 563 bit/s (476 to 804) | 8, 12 |
| the test's shortened timers, its one noise seed, 30 runs each, 08:30 to 10:30 UTC, load average 2.6 to 24.1 | 636 bit/s (470 to 928) | 594 bit/s (384 to 802) | not paired |

(medians, with the range). At the shipped timers no difference is shown; a
pair differed by 87 bit/s either way (standard deviation), so twenty pairs
cannot rule out some tens of bit/s. At the test's own timers (a 2.4 s
acknowledgement timeout and a 20 ms TX delay) the release read slower in
both sets, by 15 bit/s on average over the paired seeds and 66 over the
thirty. What differs in the logs is one thing: a frame's first attempt at
`QPSK-3/4` went unanswered in 68 of 280 transmissions as released against 47
of 288 before. Those are first attempts that follow the far station's
acknowledgement by the same 0.3 s in both, with the same octets, to the same
receiver code, so no cause for them is known in the change, and whether it
is chance (about one in fifty, for a difference picked after looking) is
open. A session's sender does differ from another's: with data going one
way, the count that picks the wait is 1 before every first retransmission,
so one session draws the short wait every time and another the long one.

One frame each way was run again that day, on the code with the two changes for
unequal groups and an identification no longer counted as a frame heard: 10 of
10 sessions kept, and in one the first retransmissions collided again (20.6 s;
the others 12.2 to 13.0 s). In that run the station that drew the short wait,
0.44 s, was then held 0.7 s by its own carrier sense's slots, which the second
between the two waits does not cover; the code as it was before the
identification change had 20 of 20 without it earlier that day. Three frames
against one on that same code: 10 of 10 kept, none collided again, 12.6 s
(11:24 to 11:52 UTC, load average 2.2 to 12.2).

Not measured at all: a collision under noise, two sessions on one channel,
and any of this over radios.

#### Profiles and modes

- With a `-mode` above `QAM16-3/4` and `-adapt` on, each session's data opens
  at `QAM16-3/4` at both ends and climbs toward the ceiling one clean group at
  a time, where it used to resume at the rung the station held before the
  call: the ceiling, unless something had stepped it down. On 2026-11-14, at a
  `QAM64-3/4` ceiling, one direction decoded none of its QAM64 frames, and
  every transfer opened there and paid one to three unanswered transmissions
  for it. At the default `QAM16-3/4` ceiling, or below it, nothing changes.
  On the air on 2026-12-10, interleaved with the build before it on the same
  two stations, at a `QAM64-3/4` ceiling: Digirig → AIOC had no unanswered
  group in 12 transfers, where the build before it had 7 in 4, and 8000 bytes
  took 49.1 s instead of 94.8 s on the sending client's clock (means); AIOC →
  Digirig gave back some of what the higher ceiling buys, 2000 bytes taking
  11.1 s instead of 6.6 s and 8000 bytes a median 31.4 s instead of 29.2 s.
  Against the default ceiling the higher one was still slower Digirig → AIOC
  at 8000 bytes, so the default stays `QAM16-3/4`.
- A call that opens no session leaves the mode ladder where it found it
  (with a `-mode` above `QAM16-3/4`, at the `QAM16-3/4` a session opens at).
  With `-adapt` on, each CONNECT that draws no answer steps the ladder down
  so that a session opened late starts lower, and a call nobody answered
  left it at the bottom: at the default `QAM16-3/4` ceiling nothing moves
  the ladder between sessions, so the next session, with any station,
  opened at `BPSK-1/2`. In the simulator at the shipped defaults, after one
  unanswered call, 1024 bytes over a clean path took a median 26.1 s; they
  now take 3.8 s, as from a station just started (20 transfers each).
  Over a path with mains hum, 256 bytes took a median 53.1 s and now take
  23.6 s (delivered by 16 of 19 sessions and by 15 of 17). A call answered
  after attempts that drew nothing still opens lower, as before. Not tried
  on the air.
- The `-profile` help and `docs/HARDWARE.md` no longer say that `dataport` is
  about 2 dB more sensitive than `anyradio` and `dataport-wide` a further 1 dB.
  Those figures came from a test harness that scaled its noise against a
  stream padded with half a second of silence either side of the burst. With
  the noise set against the burst's own power, in the simulator, the three
  profiles need the same SNR to within half a decibel when the noise continues
  between frames, as through an open squelch or a data port; with the noise
  only around a frame, as through a closed squelch, `anyradio` needs no more
  than `dataport`, and `dataport-wide` the most, up to 3.5 dB over
  `anyradio`. No profile's floor has been measured on a radio.
- The README's `-mode` row gives the measurement behind the `QAM16-3/4`
  default ceiling as it was re-run four times on 2026-11-05, on the simulated
  channel and the `dataport` profile: mean goodputs of 835–882 bit/s at the
  old `QPSK-1/2` ceiling against 1224–1375 bit/s at `QAM16-3/4`, the highest
  mean of the four ceilings tried in every run. The 592 and 1350 bit/s it
  quoted before came from a run whose 0 dB point added no noise. The default
  is unchanged.

#### Audio devices and PTT interfaces

- Linux: with no `-in` or `-out`, sterna takes the one card that looks like a
  radio interface (an AIOC, a Digirig, a USB PnP fob), and refuses, saying
  why, when it is busy or two look like one. Naming one direction makes the
  other use the same card, and with nothing recognisable attached it falls
  back to the first card that fits, and warns. It used to take the
  lowest-numbered card that would open at 48 kHz and 16 bits.
- Linux: a named `-in` or `-out` is opened once at startup, so a card held by
  another program, or one that cannot carry the waveform, is refused before
  the PTT device is opened. It used to be found at the first transmission,
  with the radio keyed.
- The `-in` and `-out` help says which device an unnamed flag stands for
  with the default backend of the system it is read on. What leaving one off
  means was in the README only.
- `rx` no longer opens the PTT device, since opening a serial port can key an
  RTS-keyed interface.
- Linux: `-ptt cm108:auto` takes a device with vendor id `1209` only when its
  product id is the AIOC's, `7388`. `1209` is the pid.codes pool, shared by
  every project that has a product id from it, and any such device with a HID
  interface was taken for the PTT interface when it was the only candidate:
  the keying report went to it and the radio was never keyed. C-Media
  (`0d8c`) and SSS/JMTek (`0c76`) devices are still taken on the vendor id
  alone. The rule is tested on every system; the search of
  `/sys/class/hidraw` that uses it runs on Linux only.
- The `-ptt` help pairs each example with the interface it keys, and a serial
  port that will not open says whether it is missing, busy or not permitted.
- Windows: the header and the samples of a transmission being played are
  pinned in memory for as long as the sound driver holds them. The header
  was a variable on the stack of the part of the modem that transmits, and
  Go may move a stack while it is in use; the driver would then have written
  its "finished" flag into memory that was no longer the header, and the
  send would have failed as "playback stalled" two seconds after its audio
  ended, with the transmitter keyed for those two seconds. Found by reading;
  no log shows it happening, and neither the fault nor the fix has been run
  on Windows.
- Windows: a capture buffer that ran dry is now logged, as an overrun is on
  every other backend, and serial PTT releases the line that keys the radio
  first.
- macOS: playing a transmission through CoreAudio gives up when the output
  has not taken the audio within its own length and two seconds, and the
  send fails with "playback stalled", as it already did on Windows. The wait
  had no end: an output that stopped asking for audio would have held the
  transmitter keyed until the PTT guard released it, and the part of the
  modem that transmits for good. Whether macOS stops asking when the
  interface is unplugged has not been tried, and the deadline itself was
  tested without a sound device, not on one. The `-record` wrapper's own
  goroutine now ends when its capture is stopped, whatever the device under
  it does.
- `-record` stops keeping audio at the most a WAV file can describe, with one
  warning, instead of writing a corrupt file, and a recording that could not
  be written is reported.

#### The level meter and the probe report

- `sterna levels` centres idle hiss on −25 dBFS, where the meter was designed
  to put it, and a received signal on −15 as before. It centred hiss on −31,
  so an operator who centred the hiss left every signal 6 dB lower than the
  design meant. Its verdict for hiss reads "hiss — key the far station"; it
  read "hiss — signal lands higher", and in recordings of 2026-09-28 the far
  station's signal read below the hiss at both bench stations. The
  README and step 7 of `docs/FIELD-TEST.md` now say a signal can land below
  the hiss, and that the far station's signal, not the hiss, is the level to
  centre.
- `sterna levels` reads the channel a tenth of a second at a time and keeps
  its floor on the idle hiss. A far carrier that quiets the receiver reads
  "hiss down N dB — carrier?"; a frame of the default profile is judged as
  the signal whether it lands under the hiss or over it, where it stands
  clear of what the carrier leaves of the hiss (on a weak path or one with
  hum on it, it may not: see the known issues); and a volume turned down by
  more than 6 dB reads the same "hiss down" for five seconds and is then the
  new hiss. "CLIPPING — turn down" and "near clipping — back off"
  take a millisecond of samples over the line in one reading, where one
  sample used to do, and "rumble below band" is said from the second reading
  running that shows it. A signal that has ended is held for three seconds of
  audio, so a recording lets go of it as a live meter does, and a recording
  is cut into readings on audio time alone, so the same file reads the same
  way every time. On the Digirig bench station's recording of eight keyups of
  the far station on 2026-11-05, 128 readings, the meter as it was gave 8
  "CLIPPING — turn down", 23 "rumble below band" and 47 "signal N dB over
  floor", 38 of those where no frame was, and its floor went from −25.5 to
  −90.7 dBFS. Each CLIPPING was one or two samples at the rail as the radio's
  receive mute ended, under a second after the far station unkeyed. On the
  same recording the meter now gives none of the three: its floor stays
  between −25.7 and −25.4, the first carrier reads "hiss down 30 dB —
  carrier?", and 79 readings judge the far station's frames "good — -28 dBFS"
  or "good — -27 dBFS", under hiss reading −15. That much is from
  recordings and synthesised audio. Run live on 2026-11-14 at both bench
  stations, squelch open, while the far station sent eight test frames, the
  meter read hiss, named the first carrier and read "good" through all eight
  keyups. At the Digirig station 94 of 175 readings were "good — -28 dBFS",
  the floor stayed between −25.6 and −25.4 dBFS, and none of the eight
  readings whose converter peak passed −1 dBFS was called clipping or
  rumble; at the AIOC station 94 of 178 were "good" at −22 to −24 dBFS. It
  has not been run live with a squelch closed or on a weak path.
- An `-interval` of zero or less is refused by `sterna levels`, naming it. It
  used to end in a panic.
- The report `sterna run -probe` prints has the second direction: beside
  the far station's converter headroom while it heard the probe, this
  station's own while the answer arrived. Where the two differ by 8 dB or
  more it says "LEVELS DIFFER", names the input that ran closer to full
  scale, and tells the operator to have something turned down only where
  that input has less headroom than the waveform's 14.5 dB crest factor.
  The figures are each input's held peak, the loudest thing it heard, so the
  report cannot say whether a receive gain or the other end's transmit audio
  is the high one. Both lines belong to the part of the report that is
  printed only when the answer carried its per-carrier levels. The 8 dB
  rests on one fault, of 2026-09-03, and neither it nor the wording has been
  confirmed on the air. The host's `PROBE RESULT` line is unchanged.

#### Tooling and release

- The macOS release binaries are built on a macOS runner with the native
  CoreAudio backend, for macOS 13 and later, and the release fails if one does
  not link CoreAudio. They used to be the `sox` fallback, which cannot capture
  from an AIOC.
- Releases are built and tested with the newest Go, the race suite has 60
  minutes, and a tag with a suffix such as `-alpha.1` publishes a pre-release.
- The archives carry AI_POLICY.md, CONTRIBUTING.md, SECURITY.md and the Go
  licence, and are assembled deterministically; SHA256SUMS lists each bare
  binary as well as each archive. Only the publishing job holds a write token,
  and the release action is pinned by commit.
- CI has a DCO job: only a commit Sterna Bot both authored and committed
  passes it unsigned, and not in a pull request from a fork; it fails any
  other with no person's Signed-off-by (a bot's does not count), and CI and
  the release gate end their logs with every skipped test and its reason. CI,
  Lint, Licenses and Vulnerabilities run on a pull request and on a push to
  `main`, and Vulnerabilities weekly.
- `sterna eval` keeps one baseline per profile: `eval/baselines.json` for
  the default profile, as before, and `eval/baselines-PROFILE.json` for any
  other, so `sterna eval -profile dataport -check` now has
  `eval/baselines-dataport.json` to be held to where it had nothing. The
  hints `-check` prints name the profile: "run 'sterna eval -profile
  dataport -accept' once" where there is no baseline, and the same command
  where points improved.
- `sterna selftest` round-trips the OFDM waveform `run` uses as well as
  `fsk1200`.
- A stray word on a command line is refused, naming it. It used to end flag
  parsing in silence, dropping every flag after it.
- `sterna version` from a plain `go build` names the commit it was built
  from, as Go guesses it; inside a worktree nested in another checkout the
  guess is the outer checkout's commit, so build with `make` to be sure.
- `sterna version` ends with the extensions the binary was built with, and
  `run` logs the same line at startup. The default build has none and prints
  "extensions: none"; nothing on the air changes
  (`docs/EXTENSIONS.md`).
- The `contrib/` harnesses carry no hosts or callsigns of their own: they read
  `~/.config/sterna/bench.env` or the environment, and every station they start
  identifies.
- `docs/RELEASING.md` says how a release is made and checked.

#### Removed

- From the public API, before anything could depend on them:
  `wire.ErrCriticalExtension`, which nothing returned, and `ofdm.PAPR` and
  `ofdm.Rx.ClockPPMCoarse`, which nothing called.
- `rig`'s frequency setter, `ModeLSB`, `ModePKT` and `Controller.Addr`, which
  nothing used: sterna reads a radio's frequency and never changes it.
- Members of internal packages that nothing set or read (`arq.Event.Busy`,
  two probe getters on the session and `radio.Radio.RxMode`), unexported state
  written and never read in `radio`, `channel`, `audio`, `ofdm` and `tnc`, and
  the demodulator's `rxDebug` trace.
- Three throwaway test files, and from `docs/` a working research note on
  detecting Digirig and AIOC interfaces, whose hardware facts are in
  `docs/HARDWARE.md`.

### Known issues and limitations

#### On the air

- Carrier sense can be transmitted through by a signal sterna cannot decode.
  One that holds over the busy threshold for about three seconds with no
  sterna frame found in it is taken for a change in the channel's noise, as a
  receive volume turned up would be, and about two seconds later the channel
  reads clear with the signal still there. With the squelch open, a signal
  that arrives about as loud as the hiss it replaces is not seen at all, and a
  station started while someone is transmitting learns that signal as its
  quiet. None of this is new in this release and none of it has been seen on
  the air; the first was shown on the squelch alone and on simulated noise,
  and could not be measured on a recording from a radio, because none of those
  replayed holds a long signal louder than the floor (`SECURITY.md`, "Known
  limitations").
- On the data-port profiles, with no squelch to close, a far station arriving
  no louder than the hiss reads as a clear channel and this station can key
  over it (step 11 of `docs/FIELD-TEST.md`); on a radio that has a squelch,
  close it to operate.
- Relaying (`-digipeat`, `CONNECT … VIA …`) and the `dataport-wide` profile
  have not been tried on the air; a relay needs a third station.
- Two stations in a quiet session whose identification timers run in step,
  on radios deaf while they transmit, never hear each other's
  identification: at a 30-second interval a healthy quiet session was dropped
  after three intervals. That was a single run on the simulated cable, before
  the change to when the count of a peer's silence starts, and was not
  repeated after it. How often it happens between real stations was not
  measured. `sterna-chat` does not work around it; a line typed now and then
  does.
- Datagrams have not been on the air: everything about them was shown in
  simulation. Their source is not authenticated, so a datagram can be sent
  under any callsign, and a station can do nothing about how many another
  station sends. A sterna datagram is not decoded by any other modem,
  vardeFM included: only the host lines are shaped to be shared.
- The `PATH` report's usable-carrier threshold is provisional: a carrier whose
  median MER sits more than 6 dB below its frame's mid-band is called unusable,
  a figure derived from two fault cases that has yet to be re-derived over a
  wider channel grid. The test that would calibrate it is skipped
  (`internal/path/path.go`).

#### Security

- Version 1 authenticates nothing, so a station that can hear a session can
  inject data into it or tear it down with a forged disconnect (`SECURITY.md`,
  "Known limitations").
- Nothing ties a frame's header to the body behind it, so a forged header on
  a real body can have the receiver deliver part of that body as a whole
  frame: a header stating 33 octets on a real body of 64 octets did, on each
  of the three profiles. The receiver work above did not change it. The frame
  layer above it refuses a frame whose own length disagrees with what it was
  handed, and did so when the two were run together on 2026-12-29, though no
  test holds that. A program that uses `phy/ofdm` without `wire` has no such
  check (`SECURITY.md`, "Known limitations").
- `wire.ValidCallsign` accepts in a callsign the Hangul fillers U+115F,
  U+3164 and U+FFA0; other invisible default-ignorable characters that are
  not format characters, such as the combining grapheme joiner U+034F and the
  variation selectors; and unassigned code points, default-ignorable ones
  included.

#### Keying and releasing the transmitter

- No panic is recovered, and if sterna dies while it is transmitting (a panic
  in any goroutine but the one transmitting, `kill -9`, the out-of-memory
  killer), nothing in it is left to unkey the radio and, depending on the
  interface, the transmitter can stay keyed: set the radio's own time-out
  timer, to about two minutes.
- An interface that drops off USB while keyed is released, with the station
  carrying on, only if it comes back under the same device name within the
  four attempts, half a second apart, that a failed PTT release gets. One
  that comes back under another name (`ttyACM1`, a new `hidraw` node) is not
  looked for, and `cm108:auto` does not search again: the release fails and
  the station stops, exiting with status 3. On its way down each release it
  still makes is tried once more, so a device that returns under its name
  just after the four attempts can still be released. Unplug the interface
  and confirm the radio has stopped transmitting before starting the station
  again; a service manager that restarts it does so without anyone having
  looked. A serial name that follows the device,
  `/dev/serial/by-id/...` on Linux, avoids it. When the release does succeed
  on the reopened device, the station log carries a warning that the
  interface dropped while keyed, and `ptt-test` says so for the cycle. No
  release has yet been seen to succeed by reopening on a real interface, on
  any system (`SECURITY.md`, "Known limitations").
- A key attempted while rigctld or the PTT interface cannot be reached, or
  while rigctld refuses the command (radio off, CAT cable out), stops the
  station, if the release that follows a failed key still cannot get through
  in its four attempts: a key that fails is treated as a transmitter that
  may be keyed. Nothing may have been keyed. Before, switching the radio on
  or bringing rigctld back was enough. A call from any station is a key
  attempt, since a call addressed to the station is answered with a
  transmission, so during such an outage a stranger's call stops the station.
  With `-ptt rig`, a rigctld that acts on a `T 1` only after it has answered
  the `T 0` that followed on a new connection is not covered (`SECURITY.md`,
  "Known limitations").

#### The receiver

- A header and what follows it can still hold the receiver. A sender who
  follows a header with the reference carriers of the body it announces is
  heard, and keeps the receiver from other stations for as long as he sends
  them. Under an open squelch a header with nothing behind it still costs one
  long look when the length it stated has passed: 3.0 s of an Apple M4 Pro on
  `anyradio` and 2.4 s on `dataport` for the longest frame there is. At most
  four such headers are remembered at once, but 40 to 200 of them one after
  another made 6 to 10 looks of over a second, the longest 3.8 s, and up to
  1.8 times the work of the receiver before. Those are single looks, and one
  call to the receiver can make several in a row. Under a closed squelch,
  headers whose sender keeps their frames heard over short gaps made one
  100 ms call last 2.3 s. Received audio waits until the call returns, and
  carrier sense reads the channel busy (`docs/SPEC.md` §20.9.2,
  `SECURITY.md`).
- Frames 1 to 3 ms apart can cost a batch its last frame or two. Through a
  flat path 6 of 100 batches of four full-size BPSK-1/2 frames came out short
  in 100 ms chunks, on `dataport-wide` and `anyradio`, and none at 0 or at
  10 ms. The receiver's noise floor rises into the last frame. A sterna sender
  leaves 50 ms by default, so two sterna stations do not meet it, but
  `docs/SPEC.md` §20.8.8 has a receiver take anything from 0 to 250 ms, so
  another implementation's frames could. Simulated, on 2026-12-27.
  `STERNA_SHORTGAP=1` runs `TestShortGapsOnAFlatPathLoseTheLastFrames` in
  `phy/ofdm`, which is left failing and is off by default.
- Two stations' frames that arrive whole in one piece of audio can be lost to
  each other, because one look takes one frequency offset for all of it: of
  900 random mixes with offsets of up to 20 Hz and clocks up to 1800 ppm out,
  handed over in one call, 1639 of 2281 whole frames were delivered, and
  2209 in 100 ms chunks.
- A quiet frame just ahead of a louder one is lost when both reach the
  receiver whole in one piece. The timing search refuses
  anything more than 6 dB under the loudest sustained level in the audio it
  is looking at; the louder frame decodes, the receiver moves on from its
  end, and the quiet frame is never tried, nor counted. Two frames 50 ms
  apart: 20 of 40 delivered in one call with the first 7 to 25 dB under the
  second, 40 of 40 at 3 and 5 dB and at every level in 100 ms chunks. When an
  earlier piece held the quiet frame's header it is no longer lost (400 ms
  periods, where it was 20 of 40 too). It has been so since the level test was
  written. It is short of `SPEC.md` §20.9.1 item 5, and §20.9.2 says so. A
  running station is not affected: the capture backends deliver 100 ms at a
  time. `TestAQuietFrameAheadOfALouderOneInOneLook` in `phy/ofdm` ends in a
  skip that counts the cells on every run.
- A whole recording handed to the receiver in one call can lose every frame
  under open-squelch hiss. A receiver that has heard nothing takes its floor
  from the quietest audio in its first call. If that call holds the hiss
  and the carriers that quiet it, the floor is the carriers, and frames
  under the hiss and less than 13 dB over their carrier are never looked
  at: 0 of 18 frames in one call, 18 of 18 in every period from 256 samples
  to one second (synthesised: hiss −30 dBFS, carriers −61, frames −52).
  This is short of `SPEC.md` §20.9.1 item 5, which names one-shot delivery,
  and §20.9.2 says so. A running station is not affected: the capture
  backends deliver 100 ms at a time. A program using `phy/ofdm` on
  recordings should hand them over 100 ms at a time.
  `TestKeyupsOverOpenSquelchDecodeTheSameInLongPeriods` in `phy/ofdm` ends
  in a skip that counts the cell on every run.
- When the receiver's noise floor follows a channel that has become louder
  depends on how the audio is sliced into calls. The floor follows after five
  seconds of looks with nothing quiet in them, and a frame that is still being
  heard arriving starts that count again, which happens or not according to
  where the looks fall. It changes delivery only for frames under the limit of
  the receiver's level gate, about 12 to 13 dB over noise that goes on between
  and under the frames. Synthesised, 144 frames 10 dB over hiss that began
  after 4 s of silence, one a second: in calls of 256 samples `anyradio` and
  `dataport` delivered all 144 and `dataport-wide` 104; in calls of 1024 all
  three delivered 144; in the 100 ms calls the capture backends make,
  `anyradio` 144, `dataport` 107 and `dataport-wide` 106 (over three
  alignments on an earlier commit, 104 to 107 and 106 to 107); and in calls of
  200 ms 111 to 112 on all three. With a frame every 10 s all three delivered
  11 of 24, in calls of 256 and 1024 samples and of 100 ms. A receiver that
  had learned its floor from the hiss delivered none of 238 at that level, on
  any profile. A carrier that quiets the hiss, as an FM carrier does, takes
  the frames out of the case: with 3 to 26 dB of quieting every one was
  delivered. It is short of `SPEC.md` §20.9.1 item 5, and no test records the
  part an arriving frame has in it. The floor also moves at a slightly
  different pace in smaller calls, and much slower in calls of a second; two
  tests in `phy/ofdm/chunkfloor_test.go` give those figures.
- With quieting as shallow as 9 to 11 dB the floor can settle on the quieted
  carrier instead of the hiss. Synthesised, with silence heard first and
  frames level with the hiss, `dataport` and `dataport-wide` delivered 50 or
  51 of 117; at 12 dB of quieting 3 and 5 of 117 were lost, and at 13 dB none.
  `anyradio` lost none, and neither did any profile, from 9 dB up, when the
  hiss was heard first. The shallowest quieting on record from the air is 13 dB.

#### Clients and the host interface

- Of the clients, only Pat has been tried. It has driven sterna unmodified,
  end to end over the air: a Winlink message with an attachment, Pat to Pat
  over two radios, delivered byte-exact. That run is not among the
  measurements below. Winlink Express, BPQ32 and VarAC speak the same dialect
  and have not been tried against sterna; reports are welcome.
- Which mode BPQ32 and the Winlink CMS record a sterna session under has not
  been verified, so no gateway should rely on sterna for Winlink traffic, and
  none may be listed in a Winlink channel list under a VARA mode (`docs/TNC.md`,
  "What a gateway reports upstream").
- A station with no client on its data port still answers calls and ends the
  session at the first data it cannot deliver, so start the client before
  expecting traffic, or run with `-listen=false`.
- `sterna-chat` has not been on the air or on the cabled rig: everything
  about it was shown on the simulated cable.
- The KISS port has not been on the air, and no APRS or other KISS program
  and no browser has been run against it: what is known of it comes from
  tests that stand in for one. At one frame of 128 octets in 30 seconds,
  an exchange that needs several frames in quick succession, connected-mode
  AX.25 included, does not work over it.

#### The level meter

- `sterna levels` tells a frame from hiss by the band between 567 and 877 Hz,
  which the default profile leaves empty, and that has been measured on
  speaker audio only, at two stations with one pair of radios. It has not
  been measured on a radio's data port, whose audio is flat and whose hiss is
  shaped otherwise. Frames of the data-port profiles, whose carriers fill
  that band, and other waveforms are seen by their level alone: on a
  recording of six keyups of a station sending on `dataport` (2026-10-07),
  69 of 186 readings now judge a signal.
- `sterna levels` makes a frame out where its shape stands 3 dB over the
  idle channel's. On a weak path, or one with hum on the audio, some frames
  still do not, and read as their carrier: "hiss down N dB — carrier?". Of
  the six transfers into the Digirig bench station recorded on 2026-11-02
  while its radio was charging, five now have readings that judge the frames
  (133 of 499, 133 of 507, 87 of 564, 137 of 438 and 110 of 409) and one
  reads as its carrier throughout (0 of 515). One false reading is known:
  300 s of a hand-keyed bare carrier (2026-10-06) reads one signal at
  −36 dBFS, held for 11 of 1000 readings.
- A far station driven so lightly that its frames stand barely apart from
  the hiss is judged by `sterna levels` only where a frame takes up enough
  of each of two of the meter's tenth-of-a-second chunks running: about half
  of a chunk at the least, synthesised. In the recordings of 2026-09-28 the
  frames peaked at −41 dBFS, 22 dB under the hiss, were 310 ms long and were
  all judged. Synthesised shorter at those levels, a 180 ms frame was judged
  at 74 of 100 placements and a 130.5 ms one at 29; the rest read as the
  carrier alone. And a frame that peaks under −45 dBFS in the band is not
  judged at any length: those recordings turned down 5 dB, which puts their
  hiss on the −25 dBFS the meter centres it on, read "hiss down N dB —
  carrier?" through every frame.
- A far carrier with nothing on it for longer than five seconds is taken by
  `sterna levels` for a volume turned down. For the rest of it the meter
  reads as it does an idle channel ("hiss — key the far station", on a
  recording of 2026-10-06) while the far station is keyed. The hiss it left
  is remembered for half a minute more, and a carrier that drops within that
  gives the hiss back in its first tenth of a second. After a carrier, a
  closed squelch or a volume turned down by 13 dB or more that is held
  longer, the returning hiss reads "signal N dB over floor" and then "good"
  for about eight seconds: synthesised, a carrier of 34 s gave the hiss
  straight back, and one of 40 s drew 16 readings of the first and 11 of the
  second. A volume turned down by 12 to 13 dB sits on the meter's line, and
  its hiss coming back can read so for longer: 12 to 33 s at 12.5 dB,
  synthesised.
- Idle hiss that steps up by 13 dB or more in one move, as when a volume is
  turned up or a squelch is opened, reads as a signal for the same eight
  seconds. Synthesised hiss turned up 13 or 14 dB, and a squelch opened
  after ten seconds closed, each drew 16 readings of "signal N dB over
  floor" and 11 of "good"; turned up 11 dB, it read as hiss throughout. A
  step of 12 to 13 dB sits on the meter's line and can read as a signal for
  longer: 8 to 27 s at 12.5 dB.
- `sterna levels` started in the middle of a far keyup, or less than a tenth
  of a second before one, learns the quieted receiver as its idle level and
  reads the hiss between keyups as a signal. On the recording of 2026-11-05
  cut to start inside a carrier, with twelve seconds of its own opening hiss
  put after it, it did so for as long as the keyups went on, and was back on
  the hiss eight seconds after the last: five of unbroken hiss, and the
  three a signal is held. The tenth of a second is what it costs not to take
  the meter's first tenth of a second for the channel when the next is
  quieter, which is how a recording that sits on a DC offset, or begins on a
  pop, read "hiss down N dB — carrier?" for its first five seconds.
  Synthesised, a keyup that began 10 to 100 ms after the meter started was
  learned as idle, and one that began 110 ms after it or later was read as a
  keyup.
- Where a radio mutes its receiver after a far carrier drops, as the Digirig
  bench station's does for under a second, the reading in which the mute
  ends can say "too quiet — squelch?" once when no frame is being held: 1 of
  186 readings on the recording of 2026-10-07.
- That radio also thumps as the far carrier drops. Where the meter's floor
  is on silence, the thump's tail can draw "rumble below band N dB" in place
  of the "good" being held for the frame before it: two or three readings
  after each of three synthesised keyups over a closed squelch, and one
  reading, of 21 dB, in that station's own capture of a transfer on
  2026-11-05, where the floor had gone to −85.8 dBFS. It has not been looked
  for live with the squelch closed.
- There is no recording of a converter clipping to test `sterna levels` on.
  That it still says "CLIPPING — turn down" in the reading it happens in was
  tested on synthesised audio and on the 2026-11-05 recording amplified into
  the rail. One 179 ms frame of that recording, amplified, put a millisecond
  of samples over −6 dBFS once it peaked at −3.6 dBFS and over −1 dBFS once
  its peak would have stood 1.4 dB past full scale; a signal that arrives
  peaking over −6 dBFS and has reached neither count draws "N dBFS — turn
  down M dB". That recording's idle hiss, amplified until its readings
  peaked at −5.6 to −3.3 dBFS, drew "near clipping — back off" in 22 of 40
  readings, where one sample over −6 dBFS used to draw it and did in all 40;
  1.2 dB hotter, every reading drew it.

#### Platforms, checks and the release

- No Windows machine took part in any of this: the Windows build was
  vetted and compiled, nothing more. CI runs the suite on a hosted
  Windows runner as well, on every pull request.
- The `linux-armv7` binary was built but not run for these measurements, and
  no Raspberry Pi took part.
- A named ALSA card that cannot do S16_LE at 48 kHz is meant to be refused at
  startup with what it does offer and the `-audio alsa-exec` route to it, but
  that has been tested only without a sound card, never on such a card.
- No hosted CI run has taken place since 2026-08-07, when much less code was
  there to test, so this code's tests have not run on Windows.
- CI's `dco` job has not yet checked a real Dependabot pull request.
- `sterna eval`'s low-SNR columns measure the receiver's energy gate rather
  than how robust each mode is, because the simulator adds white noise across
  0-24 kHz while the signal sits in 1.0-2.7 kHz, so it cannot yet show the
  ladder's low rungs paying off; on the air, frames have decoded at a modem SNR
  of 7-8 dB.
- SHA256SUMS is not signed, and signing it is a decision to take before the
  first stable release; the macOS binaries are not signed by Apple or
  notarised; and the release page says what each means for a download.
- The similarity scan against other open modem projects, recorded in
  `AI_POLICY.md`, looks for copied or transliterated text. It cannot find a
  method that was read elsewhere and written afresh.

### How it was checked

**Commit 98cadca** (2026-12-29) was checked on one Mac, without a radio. **The
released code has changed since then.** The fixes of 2026-12-30 and 31 are
under What changed: which acknowledgements the link layer believes, and how
often the receiver reads the same audio. The counts, the race run, the slow
contracts and the simulator's figures below are from before them. **Everything
from the air, the `sterna bench` figures and the hardware checks are of earlier
commits**, on one pair of stations, and is dated where it stands: 2026-11-05,
2026-11-14 and, under What changed, 2026-12-10. The receiver, the link layer
and what goes on the air have changed since. It is an alpha's evidence.

**Tests.** Counts include subtests.

| platform | commit | Go | run | tests | pass | fail | skip |
|---|---|---|---|---|---|---|---|
| macOS, arm64 | 98cadca, 2026-12-29 | 1.26.1 | `-cover`, with the on-air recordings | 2172 | 2136 | 0 | 36 |
| macOS, arm64 | 98cadca, 2026-12-29 | 1.26.1 | without the recordings, as CI sees it | 2172 | 2109 | 0 | 63 |
| macOS, arm64 | 98cadca, 2026-12-29 | 1.26.1 | `-race`, with the recordings | 2170 | 2113 | 0 | 57 |
| macOS, arm64 | 4c06c8b, 2026-11-05 | 1.26.1 | `-race`, with the recordings | 1021 | 1001 | 0 | 20 |
| macOS, arm64 | 4c06c8b, 2026-11-05 | 1.26.1 | `-cover`, with the recordings | 1021 | 1006 | 0 | 15 |
| macOS, arm64 | 4c06c8b, 2026-11-05 | 1.26.1 | without the recordings | 1021 | 988 | 0 | 33 |
| Linux, arm64, in a container | 4c06c8b, 2026-11-05 | 1.23 | with the recordings | 1031 | 1016 | 0 | 15 |
| Linux, arm64, in a container | 4c06c8b, 2026-11-05 | 1.23 | `-race`, every package but `phy/ofdm`, `internal/link`, `internal/hum`, `internal/bench` and `vectors` | 805 | 804 | 0 | 1 |

The suite was not run on Linux for 98cadca. Under the race detector
`phy/ofdm` took 1042 s on a 12-core Apple M4 Pro with other jobs running, past
`go test`'s default timeout of ten minutes, and `internal/link` 465 s. For
98cadca, `go vet` for macOS, Linux and Windows is clean, and gofmt over
the tracked files (`git ls-files -z -- '*.go' | xargs -0 gofmt -l`) prints
nothing. None of these runs was on Windows. The skips of 98cadca in
the first two rows are sweeps and measurements that run when asked for (26),
the three slow contracts below, two tests waiting on a maintainer decision,
five known faults of the receiver that end in a skip with their counts and,
without the recordings, the 27 tests that replay recordings; "What a fresh
clone and CI do not run" in `docs/TESTING.md` says what the groups are. Under
the race detector 21 more skip, 18 in `phy/ofdm`, and 3 in `internal/link`
that the machine was too slow to run in real time under it; they passed in the
plain run.

The three slow contracts of `internal/link` that otherwise skip passed on
98cadca, run by themselves with `LINK_SOAK=1` on macOS:
`TestLongFramesSurviveClockWander` in 60.29 s,
`TestCarrierSenseGiveUpTearsTheSessionDown` in 54.39 s and
`TestTornDownSessionStopsBeaconing` in 102.98 s. On 2026-11-05 they had taken
59.15, 49.54 and 102.21 s, in a run of the whole package that passed in
636.189 s, where no test reported that the variable had not reached it.

**Simulator.** `sterna eval -check` on 98cadca, 5 seeds and 4 frames
per point: no regression against either stored baseline, 5 points improved on
the `anyradio` profile and 1 on `dataport`. Its low-SNR columns are a known
limit; see above.

**On the air, 2026-11-05**, on commit 4c06c8b. Two stations, both on Linux:
one with an AIOC (PTT `serial:/dev/ttyACM0:dtr-rts`) on an Intel i5-6360U, one
with a Digirig Mobile (PTT `serial:/dev/ttyUSB0:rts`) on an AMD Ryzen 9 5950X,
both interfaces behind USB isolators. Each of 26 transfers moved a 2000-byte
file through ARQ with `contrib/xfer-link.sh`, whose client at both ends is
`sterna connect`, not Pat: the OFDM waveform, the `anyradio` profile, a 500 ms
TX delay, and a recording at both ends. A transfer passed only when the
received file's SHA-256 matched the sent one.

| mode | rate control | AIOC → Digirig | Digirig → AIOC |
|---|---|---|---|
| QAM64-3/4 ceiling | adaptive | 5/5: 17, 18, 35, 35, 20 s | 5/5: 38, 41, 41, 53, 44 s |
| QPSK-1/2 | fixed | 2/2: 42, 41 s | 2/2: 41, 42 s |
| QAM16-1/2 | fixed | 2/2: 23, 22 s | 2/2: 22, 22 s |
| QAM16-3/4 | fixed | 2/2: 20, 19 s | 1/2: failed (0 bytes in 59 s), 19 s |
| QAM64-3/4 | fixed | 0/2: the call never connected (30 s, 30 s) | 0/2: failed (0 bytes in 124 s); the call never connected (29 s) |

21 of the 26 passed. All five failures were a mode pinned above what the
Digirig → AIOC direction carried that day. In the two fixed QAM64-3/4 runs
that way, most frames arrived strong but undecodable: 2 of 25 decoded (best
SNR 25.4 dB, median 24.5) and 0 of 7 (best 25.4, median 25.2). A fixed
QAM64-3/4 call from the AIOC station failed because the answers come back that
same way at that mode: the Digirig station decoded all 7 of the AIOC station's
frames in each run, and the AIOC station 0 of 7 and 1 of 7 of the replies. The
failed QAM16-3/4 run decoded 7 of its 15 data frames. The adaptive runs lost
the same QAM64-3/4 frames, 5 or 6 per Digirig → AIOC run, stepped down and
finished. Every failed run ended cleanly, with "did not answer after 6
attempts" or a session dropped with its data unacknowledged; nothing was
delivered wrong.

The channel on 2026-11-05: in every run the receiving modem warned of mains
hum under the far carrier, at a fundamental of 49.96-50.04 Hz and 15.4-22.3
dB over the noise, in both directions. The median data SNR of a run was
24.3-28.0 dB, and the median reply SNR 24.2-26.9 dB.

**On the air again, 2026-11-14.** On a later commit, the same two hosts and
interfaces and the same harness ran the adaptive transfers at two ceilings,
two of each in each direction, at 2000 and at 8000 bytes: 16 transfers, 16
passed. Times are the harness's, from the start of the call, as in the table
above. The client in these runs hangs up as soon as the last byte is
acknowledged, where the client of 2026-11-05 waited for its next 3 s check,
so the same transfer reads up to 3 s longer in the table above.

| ceiling | bytes | AIOC → Digirig | Digirig → AIOC |
|---|---|---|---|
| QAM16-3/4, the default | 2000 | 19, 20 s | 20, 21 s |
| QAM64-3/4 | 2000 | 18, 15 s | 40, 56 s |
| QAM16-3/4, the default | 8000 | 46, 47 s | 52, 55 s |
| QAM64-3/4 | 8000 | 36, 37 s | 108, 89 s |

The eight runs at the default ceiling had no group timeout. From the Digirig
station the four at the QAM64-3/4 ceiling each sent their first data
transmission at QAM64-3/4 and their second at QAM64-1/2, the last frame of
each one rung lower, and had one to three group timeouts; the AIOC station
decoded none of the 25 QAM64 frames sent to it (0 of 10 at QAM64-3/4, 0 of
15 at QAM64-1/2). From the AIOC station the higher ceiling was the faster
at 8000 bytes. The adaptive runs of 2026-11-05 above were at the QAM64-3/4
ceiling, so their Digirig → AIOC times are what that ceiling cost on this
path while a session's data opened at the ceiling, and not what the default
does.

**CPU, 2026-11-05**, on commit 4c06c8b. `sterna bench -save=false`, five
repeats per payload size with the fastest kept. Each figure is the worst case
over payload sizes, in times faster than real time; the modem's own threshold
is 3x.

| CPU | `anyradio`, slowest mode (QAM256-3/4) | slowest of all profiles (`dataport-wide` QAM256-3/4) | `fsk1200` |
|---|---|---|---|
| Apple M4 Pro, 12 CPUs, on AC, macOS | 32.2x | 31.5x | 169.7x |
| AMD Ryzen 9 5950X, 32 threads, Linux, powersave governor | 27.2x | 26.2x | 94.1x |
| Intel i5-6360U, 4 threads, on mains, Linux, powersave governor | 15.3x | 11.9x | 40.8x |

No Raspberry Pi was measured for this release.

**Hardware checks, 2026-11-05**, on commit 4c06c8b.

- With another sterna holding the AIOC, `sterna rx` naming
  `plughw:CARD=AllInOneCable` refused at startup with "device or resource busy
  — another program is using this card", and `sterna levels` with no `-in`
  named the AIOC as the only radio card and refused rather than pick another.
- With the Digirig free, `sterna levels` with no `-in` picked it by itself.
- `sterna tx` on the AIOC station, four modes of 10 frames each: every first
  and last keyup carried the station's identification, and carrier sense held
  each first keyup 2-2.5 s while the squelch learned the noise floor.

**To retake them**, from a checkout. The first two lines are the tests, and
`debug/` has to hold the recordings for the fixture tests to run:

```bash
go test -count=1 -timeout 60m ./...
go test -race -count=1 -timeout 60m ./...
LINK_SOAK=1 go test -count=1 -timeout 30m -v ./internal/link/
sterna bench -save=false
sterna eval -check
sterna eval -profile dataport -check
```

and the transfers, between two stations, the receiving one named first:

```bash
RXCALL=$B_CALL TXCALL=$A_CALL ADAPT=1 TXDELAY=500ms contrib/xfer-link.sh "$B_SSH" "$A_SSH" 2000 ofdm QAM64-3/4
```

Set `A_SSH` and `B_SSH` to the two hosts and `A_CALL` and `B_CALL` to their own
callsigns first, as `contrib/bench.env.example` describes. The callsigns go on
the air, so there is no placeholder in the command: with one of them unset it
stops before it keys anything. Swap hosts and callsigns for the other
direction. ADAPT=0
with a fixed mode gives the pinned rows. `xfer-link.sh` takes the rest of a
bench from `~/.config/sterna/bench.env` or the environment, whose variables
`contrib/bench.env.example` documents. The on-air recordings the fixture tests
replay are not published ("Recordings" in `docs/TESTING.md`).
