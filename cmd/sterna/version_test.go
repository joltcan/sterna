package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func buildInfo(mainVersion string, settings ...string) *debug.BuildInfo {
	bi := &debug.BuildInfo{Main: debug.Module{Path: "github.com/joltcan/sterna", Version: mainVersion}}
	for i := 0; i+1 < len(settings); i += 2 {
		bi.Settings = append(bi.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
	}
	return bi
}

// A binary nobody stamped names the source it came from, and a stamped one
// says exactly what it was stamped with. Every source build used to report
// 0.1.0-dev, so no bug report from one could say which commit it was on.
func TestVersionNamesTheSourceOfAnUnstampedBuild(t *testing.T) {
	const rev = "d222cd04eb941234567890abcdef1234567890ab"
	for _, c := range []struct {
		name    string
		stamped string
		bi      *debug.BuildInfo
		ok      bool
		want    string
	}{
		{"a release build", "v0.1.0-alpha.1", buildInfo("(devel)", "vcs.revision", rev), true, "v0.1.0-alpha.1"},
		{"no build info", devVersion, nil, false, devVersion},
		{"Go 1.23 from a clean checkout", devVersion,
			buildInfo("(devel)", "vcs.revision", rev, "vcs.modified", "false"), true, devVersion + "+d222cd04eb94"},
		{"Go 1.23 from a modified checkout", devVersion,
			buildInfo("(devel)", "vcs.revision", rev, "vcs.modified", "true"), true, devVersion + "+d222cd04eb94-dirty"},
		{"Go 1.24 from a checkout between tags", devVersion,
			buildInfo("v0.0.0-20261105103000-d222cd04eb94+dirty", "vcs.revision", rev, "vcs.modified", "true"),
			true, devVersion + "+d222cd04eb94-dirty"},
		{"go install at a tag", devVersion, buildInfo("v0.1.0"), true, "v0.1.0"},
		{"neither tag nor commit", devVersion, buildInfo("(devel)"), true, devVersion},
	} {
		got := resolveVersion(c.stamped, c.bi, c.ok)
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if strings.ContainsAny(got, " \t") {
			t.Errorf("%s: %q has a space, and TNC clients split VERSION on spaces", c.name, got)
		}
	}
}

// -X main.version still stamps the binary: the release workflow and the
// Makefile both depend on it.
func TestLdflagsStillStampTheVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "sterna")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.version=v9.8.7-test", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("version: %v\n%s", err, out)
	}
	if !strings.HasPrefix(string(out), "sterna v9.8.7-test ") {
		t.Errorf("a stamped build reports %q", out)
	}
	// The built binary, not only the set in this test process, says what it
	// holds, and says it last: after the line the contrib harnesses print
	// with `head -1` as the build they ran, and after any note about the
	// build.
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) < 2 || lines[len(lines)-1] != "extensions: none" {
		t.Errorf("the default build's version output does not end with \"extensions: none\": %q", out)
	}
	if strings.Contains(lines[0], "extension") {
		t.Errorf("the first line of version changed: %q", lines[0])
	}
}

// The default build is built with no extensions, and reports exactly that.
// With the import allowlist in internal/ext this is how the default build
// shows it holds no content encryption: nothing is registered, and nothing
// that could encrypt is imported.
func TestDefaultBuildHasNoExtensions(t *testing.T) {
	if got := extensions.Report(); len(got) != 1 || got[0] != "extensions: none" {
		t.Errorf("the default build reports %q, want the one line \"extensions: none\"", got)
	}
	if n := len(extensions.All()); n != 0 {
		t.Errorf("the default build registers %d extensions", n)
	}
	if ed := extensions.Edition(); ed.Name != "sterna" || ed.Confidentiality {
		t.Errorf("the default build is edition %+v", ed)
	}
}
