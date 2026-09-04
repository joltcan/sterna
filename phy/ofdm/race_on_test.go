//go:build race

package ofdm

// raceEnabled reports whether this test binary was built with -race.
//
// The detector costs roughly an order of magnitude in speed, which no
// assertion about real-time factor can survive: the endless-burst cost test
// measures ~30x normally and 3.7x under -race, so a threshold set anywhere
// useful fails there for a reason that has nothing to do with the code.
// CLAUDE.md asks every session to run `go test -race ./...` before handing
// work back, so a cost test that cannot pass under it is a trap for whoever
// runs that next, not a signal.
const raceEnabled = true
