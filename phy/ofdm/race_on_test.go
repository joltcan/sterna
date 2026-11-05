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
// 600 s default timeout, and one run panicked on it. Most of that was tests
// repeating one assertion across grid alignments, placements, seeds or trials
// to pin a knife-edge decode. The modulator and receiver start no goroutines,
// and the detector has nothing to find in a test that runs on one, so the
// repeats bought the race build nothing its first cases had not; the plain
// suite still runs every case. The tests that do run concurrently —
// TestConcurrentReceiversDoNotRace, TestModulateAndDemodulateConcurrently and
// TestConcurrentReceiversOfTwoProfilesDoNotRace — run whole.
//
// Thinning brought the no-recordings figure to 274 s, and the package has
// grown back: 511 s on the same 12-core M4 Pro on 2026-11-05, with the two
// hum-retry tests alone 93 s of it, and 522 s at the alpha release candidate
// the same day (a full `go test -race ./...`, so the other packages were
// running alongside). Neither hum-retry test calls sweep(), and the first
// asserts a count over its whole sample, so neither can be thinned. That is
// 87 % of the default timeout on a fast laptop, and a hosted runner is slower
// per core. So the timeout is raised rather than more tests trimmed: the
// default 10 m is a hang detector, not a speed gate for the race build, and
// CI and the release gate pass -timeout 30m, as docs/TESTING.md gives it for
// a run by hand.
//
// A measurement whose bar is a count over its whole sample, a recording or a
// rate across seeds, cannot be thinned without changing what it asserts.
// Those that -short already skips as long are skipped under -race too.
func sweep(n int) int { return min(n, 2) }
