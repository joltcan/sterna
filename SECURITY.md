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
- **The transmit guard lives inside the process.** If sterna dies while
  keyed — a panic in any goroutine but the one transmitting, a `kill -9`,
  the out-of-memory killer — nothing in it is left to unkey the radio, and
  depending on the interface the transmitter can stay keyed. Set the radio's
  own time-out timer; it is the backstop.
- **A PTT release that fails is retried on a fresh open of the same device
  name, and of that name only.** If the interface drops off USB while keyed,
  the serial backends (Linux, macOS and Windows) and Linux's CM108 one close
  the handle that died, open the same name again and release on the new
  handle; `-ptt rig` resets its connection. The release is tried four times,
  half a second apart. Where the device is back under its name by then, the
  release succeeds, the station log carries a warning that the interface
  dropped while keyed, and `ptt-test` says so for the cycle. A device that
  has come back under another name (`ttyACM1`, a new `hidraw` node) is not
  looked for, `cm108:auto` does not search again, and on Linux a name that a
  device attached somewhere else now answers to is not opened. Each of those
  ends with the release failing and the station refusing to key again until
  it is restarted (`ptt: the transmitter could not be released`). That is
  the safe direction, but the operator has to unplug the interface and
  confirm the radio has stopped transmitting. A serial name that follows the
  device, `/dev/serial/by-id/...` on Linux, avoids the renaming. No release
  has yet been seen to succeed this way on a real interface, on any system:
  in the one case on record of an interface dropping while keyed, a Digirig
  on Windows on 2026-08-04, the device was not back in time and the radio
  stayed keyed until the cable was unplugged.
  After that refusal each later release (the one every further send attempt
  ends with, and the one at shutdown) is tried once more on the device, and
  one that goes through releases the transmitter; the station stays stopped
  until it is restarted all the same. Where the release after a send attempt
  took reopening the device, the station log carries a warning that says so;
  a reopen by the release at shutdown is not reported.
- **A key that fails is treated as a transmitter that may be keyed.** An
  error from keying does not say the line is down: rigctld can obey `T 1` and
  its reply be lost. So a failed key gets the same release at once, with the
  same four attempts, and a release that fails ends the same way, with the
  station refusing to key again until it is restarted. The cost is that a
  key attempted while rigctld or the interface cannot be reached, or while
  rigctld refuses the command (radio off, CAT cable out), and still cannot
  be released by the fourth attempt, stops the station although nothing may
  have been keyed; before, a rigctld that came back, or a radio switched on,
  was picked up at the next transmission. An interface that had dropped
  while idle and is back under its name is reopened by that release: the key
  still fails, and the station log says the interface had dropped before the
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
