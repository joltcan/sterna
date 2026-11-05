package main

import (
	"regexp"
	"runtime/debug"
)

// devVersion is what version holds until a release build stamps it with
// -ldflags "-X main.version=...".
const devVersion = "0.1.0-dev"

var version = devVersion

// buildVersion is the version this binary reports, in `sterna version` and in
// the TNC's VERSION reply.
func buildVersion() string {
	bi, ok := debug.ReadBuildInfo()
	return resolveVersion(version, bi, ok)
}

// pseudoVersion matches the version Go derives from a commit rather than a
// tag, v0.0.0-20261105103000-d222cd04eb94 and its relatives.
var pseudoVersion = regexp.MustCompile(`[-.]\d{14}-[0-9a-f]{12}(\+dirty)?$`)

// resolveVersion falls back, for a binary nobody stamped, on what the Go
// toolchain recorded about its source. Every plain `go build` used to call
// itself 0.1.0-dev, whatever commit it came from and however modified the
// tree, so a bug report from a source build could not say what it was
// reporting on.
//
// A stamped version always wins, since a release build sets it on purpose. A
// module version that is a tag comes next: `go install ...@v0.1.0` has no
// checkout to read, and a clean build at a tag says the same thing. Then the
// commit, cut to the twelve hex digits Go's own pseudo-versions use and
// marked dirty when the tree had changes. Go 1.24 and later turn that commit
// into a pseudo-version too; the commit is preferred to it because it keeps
// the release line in view, which "v0.0.0-..." does not. The result is one
// token, since TNC clients split the VERSION reply on spaces.
//
// The commit is only as good as Go's guess at the checkout, and the guess can
// be wrong. Go reads it from the nearest enclosing directory that has a .git
// directory, and a git worktree's .git is a file. A worktree on its own
// therefore records no commit and reports devVersion; a worktree nested
// inside another checkout, as .claude/worktrees is, records the outer
// checkout's commit and cleanliness, which can name a commit this binary was
// not built from and call it clean. Nothing in the build information says
// which happened. `make` stamps `git describe --tags --always --dirty`
// through -X main.version, which is right in any worktree, so build anything
// that will be deployed or compared with make.
func resolveVersion(stamped string, bi *debug.BuildInfo, ok bool) string {
	if stamped != devVersion || !ok || bi == nil {
		return stamped
	}
	mv := bi.Main.Version
	tagged := mv != "" && mv != "(devel)"
	if tagged && !pseudoVersion.MatchString(mv) {
		return mv
	}
	var rev string
	dirty := false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev != "" {
		if len(rev) > 12 {
			rev = rev[:12]
		}
		v := devVersion + "+" + rev
		if dirty {
			v += "-dirty"
		}
		return v
	}
	if tagged {
		return mv
	}
	return stamped
}
