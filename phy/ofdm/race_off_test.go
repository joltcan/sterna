//go:build !race

package ofdm

// raceEnabled reports whether this test binary was built with -race; see
// race_on_test.go for why any cost assertion has to ask.
const raceEnabled = false
