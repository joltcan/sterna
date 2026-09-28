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

// sweep is how many of a sweep's n cases a test runs: every one normally
// (race_off_test.go), the first two under -race.
//
// At ten times the cost the package took 596 s under -race without debug/'s
// recordings and ~700 s with them (M4 Pro, 2026-09-28), against go test's
// 600 s default timeout, which CI and the hand-back check both run under.
// Most of it was tests repeating one assertion across grid alignments,
// placements, seeds or trials to pin a knife-edge decode. The modulator and
// receiver start no goroutines, and the detector has nothing to find in a
// test that runs on one, so the repeats bought the race build nothing its
// first cases had not; the plain suite still runs every case. The tests that
// do run concurrently — TestConcurrentReceiversDoNotRace,
// TestModulateAndDemodulateConcurrently and
// TestConcurrentReceiversOfTwoProfilesDoNotRace — run whole.
//
// A measurement whose bar is a count over its whole sample, a recording or a
// rate across seeds, cannot be thinned without changing what it asserts.
// Those that -short already skips as long are skipped under -race too.
func sweep(n int) int { return min(n, 2) }
