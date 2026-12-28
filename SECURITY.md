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
The command port closes a connection that speaks HTTP, and a connection that
says nothing takes the port from a working client only after a minute; the
data port carries binary data and cannot be screened that way. See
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
  a forged disconnect. The random session identifier stops blind injection by
  a station that never heard the session; it does nothing against one that
  did. Authentication is reserved in the frame format (`FlagAuth` and the
  `ExtAuthSuites` extension, [docs/SPEC.md](docs/SPEC.md) §10.5.2) and not
  yet built.
- **Callsigns are not authenticated either.** A forged path probe makes a
  station that answers probes transmit towards a third party, bounded by its
  probe budget. Answering is off unless `-answer-probes` or a client's
  `PROBERESPOND ON` turns it on. See the path probe in
  [docs/TNC.md](docs/TNC.md).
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
  `DATAGRAM ON` is sent none of it.
- **The transmit guard lives inside the process.** If sterna dies while
  keyed — a panic in any goroutine but the one transmitting, a `kill -9`,
  the out-of-memory killer, or Ctrl-\ (SIGQUIT), which sterna does not
  catch — nothing in it is left to unkey the radio, and depending on the
  interface the transmitter can stay keyed. Ctrl-Z (SIGTSTP) is not caught
  either: it freezes the process with the guard's timer in it, and a radio
  keyed at that moment stays keyed until the process is continued. Set the
  radio's own time-out timer; it is the backstop.
- **A stop releases the transmitter at once, and the process may still take
  a while to end.** Ctrl-C, SIGTERM, a hangup or a lost terminal unkeys a
  transmission in progress there and then, and the send it belonged to
  fails. The sound card goes on playing what it had been handed, into a radio
  that is no longer keyed, and sterna waits for that to end before it sends
  its DISC and identification and exits: up to the rest of the
  transmission, which `-max-transmit` bounds at 60 s by default. A second
  Ctrl-C does not hurry it. Shown with stand-ins for the keyer and the sound
  card, not on a radio.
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
  down and exit with status 3; `ptt-test` exits with the same status. Every
  other failure exits with 1. Until 2026-12-28 the process stayed up: it
  refused every key, told its host `PTT ON` and `PTT OFF` around each
  refusal, and nothing but a line in its log per attempt showed that the
  station was dead. On the way down each release sterna still makes (after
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
  station stopping. The cost is that a
  key attempted while rigctld or the interface cannot be reached, or while
  rigctld refuses the command (radio off, CAT cable out), and still cannot
  be released by the fourth attempt, stops the station although nothing may
  have been keyed; before, a rigctld that came back, or a radio switched on,
  was picked up at the next transmission. Nothing received and nothing a
  host sends can make a release fail, but a stranger can choose when a key
  is attempted: every CONNECT addressed to the station is answered with a
  transmission, with `-listen=false` too (only `-monitor` transmits
  nothing), so during such an outage one call from any station is enough to
  stop it. An interface that had dropped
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
