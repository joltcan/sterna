package ofdm

import "github.com/joltcan/sterna/phy"

// The link layer only ever sees these interfaces, so a change that breaks them
// must fail here rather than at a call site three packages away.
var (
	_ phy.Modem    = (*Waveform)(nil)
	_ phy.Receiver = (*Rx)(nil)
)
