// Package gatediag carries a receiver's burst-gate diagnostics from phy to
// the radio without making them part of phy's public API.
//
// phy is a commitment: it exists so that independent implementations can be
// written against it, and every exported identifier there is a promise to
// them. What a status line needs in order to explain a deaf receiver is no
// such promise — it is a property of this implementation's gate, and it will
// change whenever the gate does. Go gives internal/radio no way to read a phy
// type's unexported state, so the receiver registers an accessor here
// instead, where nothing outside this module can reach it.
package gatediag

// QuietedBursts reports how many of a receiver's bursts the departure gate
// alone admitted — regions that no block of reached the ordinary threshold,
// taken because the open squelch's hiss fell away under a carrier (see
// departureRatio in phy/ofdm) — and false for a receiver without such a gate.
//
// phy/ofdm sets it when it is linked in. Until then it reports false, so a
// binary without that receiver needs no nil check.
var QuietedBursts = func(rx any) (int, bool) { return 0, false }
