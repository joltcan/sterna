// Package link is a two-station session harness: a simulated audio cable
// joining two complete stations — modem, radio, ARQ — in one process, at
// real time, so the failures the bench produces can be reproduced at a desk.
//
// It is the in-process descendant of contrib/xfer-link.sh and inherits its
// rules: record both ends, wait for conditions rather than sleeping on
// guesses, and refuse to print a number when a precondition fails.
//
// Four bench failure classes drove the design, and every knob here exists to
// reproduce one of them:
//
//  1. Acknowledgements lost at rapid turnaround: audio recorded during our
//     own transmission is delivered after unkey, into a freshly reset
//     demodulator (EndpointSpec.CaptureLatency, EndpointSpec.TXLeak). The
//     same two knobs reproduce the worse outcome that class hides. Once a
//     whole frame fits in the post-unkey backlog, a station demodulates its
//     own data, accepts it — session frames carry no callsign, so arq.forMe
//     can only check a session identifier both ends share — acknowledges it
//     to itself, and reports the transfer to its application as delivered
//     while the far end received nothing. A lost acknowledgement is a slow
//     link; this one is a false one. See TestStationDoesNotAcknowledgeItself.
//  2. A silently dead transmit path: the far station keys and "replies" and
//     nothing arrives (SetGain to zero); the datum is a capture level that
//     never leaves the floor (Tap.MaxLevel).
//  3. Zombie sessions: carrier sense exhausted by local interference
//     (SetInterference) tears the session down on one side only, and a
//     torn-down session must stop beaconing.
//  4. Long frames against real converter clocks: the static offset and slow
//     sinusoidal wander measured on the bench pair (ClockSpec, HostPacing,
//     BenchWander).
//
// The cable paces itself against the wall clock — one mixer goroutine on an
// absolute schedule — because every timer in radio and arq measures true
// airtime only if cable time is real time. Determinism is bought where it is
// cheap (seeded noise, per-chunk clock models); fidelity is bought where it
// is dear (real time, real concurrency, the shipping code paths unfenced
// under -race).
//
// Propagation belongs in channel.Config, exactly as for offline waveform
// work. The endpoint models what a rig and sound card do that propagation
// cannot express: the ADC floor a squelch learns, capture latency, a
// transmitter leaking into its own capture, the converter crystal.
//
// The cable, tap and evidence writer are library code with no testing
// import, and the cable is fully self-tested before any station touches it:
// three multi-hour hunts in this project were harness faults, not modem
// faults.
package link
