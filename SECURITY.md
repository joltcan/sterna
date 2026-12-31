# Security policy

## Scope

This software keys a transmitter under a licensed operator's callsign, and it
accepts input from two untrusted sources: anything demodulated off the air, and
anything written to its host sockets. Treat the following as security issues,
not ordinary bugs:

- Anything that could cause unintended or unattended transmission, or that
  prevents the transmitter from being released.
- Anything that lets a remote station influence the host interface — for
  example by smuggling host-protocol syntax through a field carried on the air.
- Anything that lets a station that has not heard a session inject into it,
  alter it or truncate it — for example by predicting its session identifier.
  A station that *has* heard the session can do all three; see
  [Known limitations](#known-limitations).
- Anything that causes the modem to transmit without identifying the station,
  or that allows identification to be suppressed.
- Crashes or resource exhaustion triggered by received frames, since an
  unattended gateway that dies is off the air until someone drives to it.

The host ports bind to the loopback interface by default. That keeps them off
the network, not away from everything on the machine: any local program can
reach them, and so can a web page if the browser lets it reach a local address.
The command port closes a connection that speaks HTTP or sends anything that
is not text, as a TLS client does, and a connection takes the port from a
working client only by sending a command; the data port carries binary data
and cannot be screened that way. The KISS
port is off unless the station is started with `-kiss`, and binds where the
other two do. With it on, any local program can have 128 octets transmitted
every 30 seconds under the station's callsign, which the command port
already allows. It closes a connection whose first octet is not the KISS
frame delimiter, 0xC0, which no request a browser makes begins with; that
has been shown with a test's own connections and not with a browser. Four
connections that send nothing, from a local program or a page, shut the KISS
port to a fifth until they close; they transmit nothing. A frame written
to the KISS port while the channel is busy holds the link layer for up to
30 seconds, and a call the command client asks for meanwhile waits behind
it, and behind that one frame only, since frames written after the call
is asked for are dropped. See
[docs/TNC.md](docs/TNC.md). Exposing the ports to a network without
authentication lets anyone who can reach them transmit under the operator's
licence; that is a documented consequence of overriding the default, not a
vulnerability in itself.

## Known limitations

These are properties of this release, documented rather than hidden. A report
that one of them can be made worse than described here is welcome; a report
that it exists is not news.

- **Version 1 authenticates nothing.** Frames carry no authentication, so a
  station that can hear a session can inject data into it or tear it down with
  a forged disconnect. A session is named by a random 32-bit identifier, and
  data and a disconnect are acted on only when they cite it. A station that
  has heard no frame of the session does not have the identifier, and
  nothing a station sends in answer to a stranger gives it out: a refused
  call is answered with the caller's own identifier. So such a station can
  inject data or forge a disconnect only by guessing among about four
  thousand million values, each guess a transmission. The identifier does
  nothing against a station that has heard the session: every data frame,
  acknowledgement and in-session identification carries it in clear. A call
  under the peer's callsign may be the peer having restarted, so the station
  asks its peer before it gives the session up, in frames that do not name
  the session ([docs/SPEC.md](docs/SPEC.md) §30.4.4). It gives it up when no
  answer comes, and that leaves a way to end an idle session without ever
  having heard it: call in the peer's name, keep the peer from answering for
  three seconds, by occupying the channel it listens to before it transmits,
  and call again. The caller is then connected as the peer. So does putting
  the question to the peer itself, some 700 times, until it has no airtime
  left to answer with. A session with traffic in it is not open to either.
  Each such question also makes a station name the station it is connected
  to. And whoever hears a peer that really did restart calling can answer the
  question falsely and keep it out until the session is given up as dead,
  27 minutes after the last frame heard in it. A call in flight: an
  answer has to cite the call's identifier, so a station must have heard
  the call to accept or refuse it, and one that has can do either in the
  called station's place. A station that has not heard it, and knows whom
  this one is calling, can send a call under that callsign instead. The two
  are taken for calls that crossed, and where the callsign called sorts
  before this station's own, this station gives up its call and is connected
  to the forger, with `LISTEN OFF` too. A station does not take its own data frames or
  acknowledgements for its peer's when they are played back to it: each
  carries a mark of which end sent it. The mark is one bit in clear, so it
  stops a replay and not a forger who has heard the session. Authentication is reserved in the
  frame format (`FlagAuth` and the `ExtAuthSuites` extension,
  [docs/SPEC.md](docs/SPEC.md) §10.5.2) and not yet built.
- **Callsigns are not authenticated either.** A station that answers calls
  (the default) answers a call under any callsign, and one CONNECT with
  nothing after it holds the station in that session, refusing other callers
  busy, until it has heard nothing for three identification intervals: 27
  minutes at the defaults. It then drops the session, and the next such
  CONNECT holds it again. A forged path probe makes a
  station that answers probes transmit towards a third party, bounded by its
  probe budget. Answering is off unless `-answer-probes` or a client's
  `PROBERESPOND ON` turns it on. See the path probe in
  [docs/TNC.md](docs/TNC.md).
- **Any station can make this one transmit, within bounds.** A listening
  station (the default) accepts a call under any callsign and answers its
  disconnect; one that is busy or not listening (`LISTEN OFF` included)
  refuses it, and the refusal is a transmission. What is sent for calls taken
  has ten minutes of transmitter time, which come back at one second in ten:
  at most 16 minutes in the first hour and 6 in each hour after, for whoever
  goes on calling and hanging up. Refusals, and a disconnect answered again for a closed
  session, share ten seconds, which come back at one second in twenty. A
  station in a session has another ten minutes, at one second in ten, for
  telling its peer that a call in its name was not its own, and a station run
  with `-digipeat` the same for what it repeats, identifications forged in
  another station's name included. An answer to a call that came by a route
  goes back by it, so each relay it names keys as well, and is counted for.
  Nothing configures any of these figures. Whoever uses
  them up makes the station look absent to honest callers, or the relay to
  its users, until the time is back. Only `-monitor` keeps a station from
  transmitting at all.
- **A datagram's source is not authenticated, and its content is a
  stranger's.** An unconnected datagram (`docs/SPEC.md` §30.15) is reported
  to a client that asked for datagrams under whatever callsign its frame
  carries, and any station can send one under any callsign. Its content is
  arbitrary octets of up to 423 at a time, at whatever rate the sender
  chooses: sterna holds its own sending to one datagram in 30 seconds and
  cannot hold anybody else's. The content reaches the command socket only
  as a base64 token, so it cannot forge a line of the host protocol, but
  what a client does with the decoded octets (shows them, stores them,
  parses them) is the client's to make safe. A client that never sends
  `DATAGRAM ON` is sent none of it. A program connected to the KISS port of
  a station started with `-kiss` is written the content of datagrams of
  kind 3, and of no other kind, as binary: it is escaped, so it cannot end
  a KISS frame or begin one, and it is otherwise what the stranger sent.
  The addresses inside such a frame are not authenticated and are not
  compared with the callsign the datagram came under, which a KISS program
  is not shown.
- **Carrier sense is a measurement of level, and a signal sterna cannot
  decode can be transmitted over.** It cannot be switched off, and it is not
  a guarantee. It learns what this station's quiet sounds like and reads the
  channel busy when the level stands 6 dB over that, or, with the radio's
  squelch open, 6 dB under it (a carrier quiets the hiss). Three limits
  follow, and a station operator is responsible for all three:
  - *A signal that holds over the threshold for about three seconds with no
    sterna frame found in it is taken for the new quiet, and about two
    seconds later the channel reads clear with the signal still there.* The
    rule exists because a receive volume turned up looks the same, and
    without it that read busy for a median of 53.0 and 51.5 s per recording
    at the two bench stations in replay. Shown on the squelch alone with a
    constant level 20 dB over the floor, clear at the 49th reading of 100 ms,
    and on audio from the link simulator, where steady noise 50 dB over a
    cable's floor was adopted 5.7 s into the recording and read clear in 220
    of the readings that would otherwise have been busy. It is how voice,
    another data mode or a steady carrier would be read through a closed
    squelch or a data port's hiss if it stood over the floor that long. None
    of the radio recordings replayed for this holds such a signal, so it has
    not been measured on one: replayed, the 22 different station recordings
    under `debug/` (13,074 readings, as either profile) and two recordings of
    VARA FM calls (712 readings) never triggered the rule, because in all of
    them the far station arrives under the hiss or in bursts shorter than
    three seconds. A narrower rule was looked at and not built: how steady
    the level is does not tell a turned-up volume from a steady signal, and
    there is no recording to test anything finer on.
  - *With the squelch open, a signal that arrives about as loud as the hiss
    it replaces is not seen.* In the two VARA FM recordings, one station
    heard the other's call 7 to 13 dB under its hiss and its bare carrier 25
    to 26 dB under, and read all 28 of those readings busy; the other heard
    the call from 0.6 dB under to 2.9 dB over the floor its hiss had set, and
    read busy only for the 8 readings of bare carrier around it, not for the
    call itself. On the `anyradio`
    profile sterna's own frames are caught there by a second measurement,
    in a band sterna leaves empty; another mode need not leave it empty.
  - *A station that starts while a signal is on the channel learns that
    signal as its quiet.* The first two seconds heard are the floor. This
    one is from reading the code, not from a measurement.

  What it does not do is transmit on a channel it has stopped hearing: a
  reading older than the 100 ms of audio it was taken from and 200 ms more
  reads busy, and so does one taken while newer audio was already waiting,
  which is every reading on a machine too slow for its waveform. So does the
  channel after the station's own transmission, until a second has passed and
  a second of audio has been judged, or another station's frame has been
  decoded. A station whose sound card has stopped delivering audio, or never
  began, does not transmit at all: it says so in its log after five seconds,
  and after five minutes of nothing `run` and `tx` stop with exit status 1,
  as they do when the sound card goes away outright. The DISC and the closing
  identification are held by the same rule: a station that lost its audio
  leaves without any it had not begun while its last reading still counted,
  because it cannot tell whether it would send them over someone. Four
  limits: the age is counted from when the audio was judged, and what a sound
  card's driver holds back is not in it; a radio that needs more than that
  second to hear again after transmitting can be keyed over a station it has
  not heard; a sound card that goes on delivering silence looks like a quiet
  channel; and a station run from a recording (`-audio wav`) judges the
  channel by the last thing the recording held, however long ago, and with a
  real `-ptt` line it keys that line all the same. Shown with a stand-in for
  the sound card, not on one.
- **Anyone on the channel can keep a receiver from hearing others.** Any
  signal on the frequency does that; what the receiver adds is small and
  bounded. A frame's header, which nothing authenticates, states how long the
  frame lasts, up to 52 s. A header with nothing behind it does not stop the
  receiver hearing other stations (until 2026-12-28 it did, for as long as it
  said). A header followed by the reference carriers of the body it announces
  does, for as long as they are sent. Under a closed squelch a header alone
  keeps the receiver from closing that transmission for half a second. Under
  an open one it still costs one look over the whole length it stated: up to
  3.0 s of one processor core on an Apple M4 Pro, up to 3.8 s after a run of
  such headers, not measured on a Raspberry Pi, where it will be longer. Received
  audio waits meanwhile, and carrier sense reads late: a reading that has
  grown old counts as a busy channel, so the station waits rather than
  transmits. At most four such headers are remembered at once, and a run of 40
  to 200 made 6 to 10 looks of over a second. Audio need not hold a header to
  cost a long look: a look reads at most three times the audio it is given
  (one that goes back over audio already read can read more, below),
  which for 72 s made to be read that often took 2.1 s, and 8.4 s before
  there was a bound; frames it has read the headers of and heard, five at the
  most, are each read once more. These are figures for one look, and one call
  to the receiver can make several in a row; carrier sense is brought up to
  date only when the call returns. Under a closed squelch, headers whose
  sender keeps their frames heard over short gaps can have the receiver go
  back over the same audio. All its looks at one burst that delivers nothing
  together read about three times that burst and 30 s more at the most, and a
  look at a burst still arriving, one in a call, comes on top, for which there
  are 30 s more, once a burst. Each burst, or part of one that settles by
  itself, has its own allowance, so a call that holds several can read that
  much more for each. The longest 100 ms call made that way took 2.3 s, and
  4.9 s before that bound; another scene took 5.9 s before it and takes 1.5 s
  now. A program that hands over a whole recording in one call got 3.0 s, and
  9.6 s before
  ([docs/SPEC.md](docs/SPEC.md) §20.9.2).
- **A forged header can pass off part of a body as a whole frame.** A frame's
  header and each 32-octet block of its body carry checks of their own, and no
  check on the air covers the whole ([docs/SPEC.md](docs/SPEC.md) §20.8.9). A
  station that transmits a header of its own on a real body can have the
  receiver deliver a truncated payload: a header stating 33 octets on a real
  body of 64 octets did, once on each of the three profiles, in a scene of the
  security review run on this release's receiver. The frame layer above it must
  refuse a frame whose own length field disagrees with the number of octets it
  was handed (§10.6), and the reference does: with the two run together on
  2026-12-29, a data frame of 64 octets under headers stating 33, 40 and 63 was
  delivered cut short by the receiver and refused by `wire.Decode` every time,
  on each profile. No test in the repository holds that. A program that uses
  `phy/ofdm` without `wire` has no such check.
- **The transmit guard lives inside the process.** If sterna dies while
  keyed — a panic in any goroutine but the one transmitting, a `kill -9`,
  the out-of-memory killer, or Ctrl-\ (SIGQUIT), which sterna does not
  catch — nothing in it is left to unkey the radio, and depending on the
  interface the transmitter can stay keyed. Ctrl-Z (SIGTSTP) is not caught
  either: it freezes the process with the guard's timer in it, and a radio
  keyed at that moment stays keyed until the process is continued. Set the
  radio's own time-out timer; it is the backstop.
- **A stop releases the transmitter at once, and the process may still take a
  while to end.** Ctrl-C, SIGTERM, a hangup or a lost terminal unkeys a
  transmission in progress there and then, and the send it belonged to fails.
  With `-ptt rig` a key command still waiting for `rigctld`'s answer is let
  finish first: up to 3 s, and longer when no answer comes, because the
  release that follows a failed key is already being tried then. If the
  station was already stopping for another reason, what is cut can be its
  DISC or its closing identification. The sound card goes on playing what it
  had been handed, into a radio that is no longer keyed, and sterna waits for
  that to end before it sends its DISC and identification and exits: up to
  the rest of the transmission, which `-max-transmit` bounds at 60 s by
  default. A second Ctrl-C does not hurry it, and does not cut the DISC or
  the identification. A radio keyed by its own VOX (`-ptt none`) is not
  covered: there is no line for sterna to release, the audio goes on playing,
  and the radio transmits until it ends, as before. Shown with stand-ins for
  the keyer and the sound card, not on a radio.
- **A PTT release that fails is retried on a fresh open of the same device
  name, and of that name only.** If the interface drops off USB while keyed,
  the serial backends (Linux, macOS and Windows) and Linux's CM108 one close
  the handle that died, open the same name again and release on the new
  handle; `-ptt rig` resets its connection. The release is tried four times,
  half a second apart, by `run`, `tx` and `ptt-test` alike: all three key
  through the same guard. Where the device is back under its name by then,
  the release succeeds, the station log carries a warning that the interface
  dropped while keyed, and `ptt-test` says so for the cycle. A device that
  has come back under another name (`ttyACM1`, a new `hidraw` node) is not
  looked for, `cm108:auto` does not search again, and on Linux a name that a
  device attached somewhere else now answers to is not opened. Each of those
  ends with the release failing and the guard refusing to key again
  (`ptt: the transmitter could not be released`). That is the safe
  direction, but the operator has to unplug the interface and confirm the
  radio has stopped transmitting. A serial name that follows the device,
  `/dev/serial/by-id/...` on Linux, avoids the renaming. No release has yet
  been seen to succeed this way on a real interface, on any system: in the
  one case on record of an interface dropping while keyed, a Digirig on
  Windows on 2026-08-04, the device was not back in time and the radio
  stayed keyed until the cable was unplugged.
- **A station that cannot release its transmitter stops.** When the guard
  refuses to key again, `sterna run` and `sterna tx` log what happened, shut
  down and exit with status 3; `ptt-test` exits with the same status. Other
  failures exit with 1, and an unknown command with 2. The status is 3 also
  where the station was already stopping when the release failed: told to by
  Ctrl-C, or because one interface carried both the audio and the PTT line
  and dropped. Until 2026-12-28 the process stayed up: it refused every key,
  told its host `PTT ON` and `PTT OFF` around each refusal, and nothing but a
  line in its log per attempt showed that the station was dead. On the way down each release sterna still makes (after
  any farewell frame it tries to send, and as it closes the PTT device) is
  tried once more on the device, and one that goes through releases the
  transmitter; where a release after a send attempt took reopening the
  device, the log carries a warning that says so, and a reopen by the
  release at shutdown is not reported. What happens next is the service
  manager's. One that starts the station again opens the PTT device afresh:
  that fails while the device is gone, and when it is back it is a new
  attempt at releasing the line, after which the station runs again with
  nobody having looked at the radio. To keep it stopped until someone has,
  tell the service manager not to restart on that status (systemd:
  `RestartPreventExitStatus=3`). The exit was tested with the real binary
  against a stand-in for rigctld that refuses every release, not on a radio.
- **A key that fails is treated as a transmitter that may be keyed.** An
  error from keying does not say the line is down: rigctld can obey `T 1` and
  its reply be lost. So a failed key gets the same release at once, with the
  same four attempts, and a release that fails ends the same way, with the
  station stopping. The cost is that a key attempted while rigctld or the
  interface cannot be reached, or while rigctld refuses the command (radio
  off, CAT cable out), and still cannot be released by the fourth attempt,
  stops the station although nothing may have been keyed; before, a rigctld
  that came back, or a radio switched on, was picked up at the next
  transmission. Nothing received and nothing a host sends can make a release
  fail, but a stranger can choose when a key is attempted: a CONNECT
  addressed to the station is answered with a transmission, with
  `-listen=false` too (only `-monitor` transmits nothing), so during such an
  outage one call from any station is enough to stop it. An interface that
  had dropped while idle and is back under its name is reopened by that
  release: the key still fails, and the station log says the interface had dropped before the
  transmission was keyed and that nothing was sent. With `-ptt rig` one case
  is not covered: a rigctld that acts on the `T 1` only after the `T 0` sent
  on the new connection has been answered. Shown with stand-ins for the
  keyers and for rigctld, not on a radio.

## Reporting

Please report privately first, through GitHub's private vulnerability
reporting: the **Report a vulnerability** button on the repository's Security
tab, which is switched on when the repository goes public. Allow time for a
fix before public disclosure.

Include what you need to make it reproducible: the frame or command sequence,
the configuration, and the observed behaviour. A recorded WAV file of the
offending audio is ideal — the modem can be driven entirely from files, so a
recording is usually enough to reproduce a decoder problem exactly.

Reports of resemblance between this code and existing licensed code are handled
under the same process; see [AI_POLICY.md](AI_POLICY.md).
