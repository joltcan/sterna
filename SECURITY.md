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
- Anything that lets a party other than the connected peer inject, alter or
  truncate session data.
- Anything that causes the modem to transmit without identifying the station,
  or that allows identification to be suppressed.
- Crashes or resource exhaustion triggered by received frames, since an
  unattended gateway that dies is off the air until someone drives to it.

The host command socket binds to the loopback interface by default. Exposing it
to a network without authentication lets anyone who can reach it transmit under
the operator's licence; that is a documented consequence of overriding the
default, not a vulnerability in itself.

## Reporting

Please report privately first, and allow time for a fix before public
disclosure. Contact details are in the repository metadata.

Include what you need to make it reproducible: the frame or command sequence,
the configuration, and the observed behaviour. A recorded WAV file of the
offending audio is ideal — the modem can be driven entirely from files, so a
recording is usually enough to reproduce a decoder problem exactly.

Reports of resemblance between this code and existing licensed code are handled
under the same process; see [AI_POLICY.md](AI_POLICY.md).
