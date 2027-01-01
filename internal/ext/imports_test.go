package ext_test

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importAllowed is the whole rule, kept apart from the walk so that it can
// be shown to refuse: an allowlist that has only ever been seen to pass
// proves little.
//
// Two promises rest on it. The module has no dependencies, so `go build`
// works on a fresh Raspberry Pi: an import is this module or the standard
// library. And sterna's own code holds no content encryption: of the
// standard library's crypto packages, code that is built into a binary may
// import crypto/rand and nothing else (session identifiers and retry
// timing). Test files may also import crypto/sha256, which four phy/ofdm
// tests use to fingerprint decoder output. A hash, MAC or signature package
// is added here by name when authentication lands. A cipher package never
// is.
//
// own is the packages `go list ./...` found in this checkout. A path under
// the module's prefix is allowed only if it is one of them: the prefix is
// also where an edition's packages live (docs/EXTENSIONS.md), in another
// repository, and one of those reaching the default build is exactly what
// this test exists to stop. The prefix alone would let it through.
func importAllowed(module string, own map[string]bool, isTest bool, path string) bool {
	switch {
	case path == module+"/internal/ext/exttest":
		// The no-op extension is for tests. A binary that linked it would
		// report an extension that does nothing.
		return isTest && own[path]
	case path == module || strings.HasPrefix(path, module+"/"):
		return own[path]
	case path == "C":
		// cgo into the system's own audio framework is not a Go dependency
		// and needs nothing installed.
		return true
	case path == "crypto" || strings.HasPrefix(path, "crypto/"):
		return path == "crypto/rand" || isTest && path == "crypto/sha256"
	}
	// The standard library is the import paths whose first element has no
	// dot; anything fetched from a host has one.
	first, _, _ := strings.Cut(path, "/")
	return first != "" && !strings.Contains(first, ".")
}

func TestImportRuleRefuses(t *testing.T) {
	const m = "github.com/joltcan/sterna"
	own := map[string]bool{m + "/wire": true, m + "/internal/ext": true, m + "/internal/ext/exttest": true}
	for _, c := range []struct {
		path   string
		isTest bool
		want   bool
	}{
		{"fmt", false, true},
		{"encoding/binary", false, true},
		{"hash/crc32", false, true},
		{m + "/wire", false, true},
		{m + "/internal/ext", true, true},
		{"C", false, true},
		{"crypto/rand", false, true},
		{"crypto/rand", true, true},
		{"crypto/sha256", true, true},

		{m + "/internal/ext/exttest", true, true},

		{m + "/internal/ext/exttest", false, false},
		// Under the module's prefix and not a package of this checkout:
		// where an edition lives, and the root, which holds no package.
		{m, false, false},
		{m + "/editions/sealed/cipher", false, false},
		{m + "/editions/sealed/cipher", true, false},
		{m + "/wirex", false, false},
		{"crypto/sha256", false, false},
		{"crypto", false, false},
		{"crypto/aes", false, false},
		{"crypto/aes", true, false},
		{"crypto/cipher", false, false},
		{"crypto/cipher", true, false},
		{"crypto/des", false, false},
		{"crypto/rc4", false, false},
		{"crypto/tls", false, false},
		{"crypto/hmac", false, false},
		{"crypto/ed25519", true, false},
		{"crypto/internal/fips140/aes", false, false},
		{"golang.org/x/crypto/chacha20poly1305", false, false},
		{"golang.org/x/sys/unix", false, false},
		{"example.com/x", true, false},
		{m + "-sealed/cipher", false, false},
		{"github.com/joltcan/other", false, false},
		{"", false, false},
	} {
		if got := importAllowed(m, own, c.isTest, c.path); got != c.want {
			t.Errorf("importAllowed(test=%v, %q) = %v, want %v", c.isTest, c.path, got, c.want)
		}
	}
}

// goModule returns this module's path and directory.
//
// A missing go tool fails the test instead of skipping it. These tests are a
// gate, and a gate that reports SKIP where it could not look has passed
// without looking.
func goModule(t *testing.T) (path, dir string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("no go tool on PATH to list the module's packages: %v", err)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Path}}\t{{.Dir}}").Output()
	if err != nil {
		t.Fatalf("go list -m: %v", err)
	}
	path, dir, ok := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if !ok || path == "" || dir == "" {
		t.Fatalf("go list -m printed %q", out)
	}
	return path, dir
}

// noWorkspace fails if a go.work file is in force. A workspace can resolve an
// import path to a directory anywhere on the machine with no require or
// replace line in go.mod, which is the one way code from outside this
// checkout could be built into it while go.mod still read as clean. `go env
// GOWORK` is asked, not only the module's root, because the tool also takes
// a go.work from any directory above.
func noWorkspace(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("go", "env", "GOWORK")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go env GOWORK: %v", err)
	}
	if w := strings.TrimSpace(string(out)); w != "" && w != "off" {
		t.Errorf("a Go workspace is in force (%s); it can bring packages from outside this module into the build without go.mod saying so", w)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
		t.Errorf("the module has a go.work file; it has no dependencies and must not gain a way to one")
	}
}

// listed is the part of `go list -json` this file reads.
type listed struct {
	Dir, ImportPath string
	Imports         []string
	GoFiles         []string
	CgoFiles        []string
	IgnoredGoFiles  []string
	TestGoFiles     []string
	XTestGoFiles    []string
}

// goList enumerates packages with the go tool rather than by walking
// directories. The tool skips directories whose names begin with a dot, and
// .claude/worktrees holds whole older copies of this module that a walk
// would judge as if they were the code.
func goList(t *testing.T, dir string, patterns ...string) []listed {
	t.Helper()
	args := append([]string{"list", "-e",
		"-json=Dir,ImportPath,Imports,GoFiles,CgoFiles,IgnoredGoFiles,TestGoFiles,XTestGoFiles"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	var pkgs []listed
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// Every Go file of every package in the module, on every platform, imports
// only what importAllowed permits.
//
// The files are parsed here instead of trusting the Imports the go tool
// reports, because those cover only the files that build on the machine
// running the test. The audio and PTT backends are one file per operating
// system; on any one machine the others arrive as IgnoredGoFiles, and they
// are checked the same.
//
// What this does not show is the contents of the linked binary: the standard
// library links cipher code of its own. The claim is about what sterna's
// code imports.
func TestModuleImportsOnlyTheStandardLibraryAndItself(t *testing.T) {
	module, dir := goModule(t)
	noWorkspace(t, dir)
	pkgs := goList(t, dir, "./...")

	// Every package first, so that an import of one listed later is known
	// to be this module's own.
	seen := map[string]bool{}
	for _, p := range pkgs {
		seen[p.ImportPath] = true
	}
	files, otherPlatform := 0, 0
	fset := token.NewFileSet()
	for _, p := range pkgs {
		otherPlatform += len(p.IgnoredGoFiles)
		for _, group := range [][]string{p.GoFiles, p.CgoFiles, p.IgnoredGoFiles, p.TestGoFiles, p.XTestGoFiles} {
			for _, name := range group {
				file := filepath.Join(p.Dir, name)
				f, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
				if err != nil {
					t.Errorf("%v", err)
					continue
				}
				files++
				isTest := strings.HasSuffix(name, "_test.go")
				for _, im := range f.Imports {
					path, err := strconv.Unquote(im.Path.Value)
					if err != nil {
						t.Errorf("%s: import %s: %v", file, im.Path.Value, err)
						continue
					}
					if !importAllowed(module, seen, isTest, path) {
						rel, _ := filepath.Rel(dir, file)
						t.Errorf("%s imports %q, which is neither a package of this checkout nor an "+
							"allowed standard-library package (see importAllowed)", rel, path)
					}
				}
			}
		}
	}

	// A walk that saw nothing passes too, so say what it must have seen.
	for _, want := range []string{module + "/cmd/sterna", module + "/internal/arq", module + "/wire",
		module + "/phy/ofdm", module + "/internal/ext"} {
		if !seen[want] {
			t.Errorf("go list did not report %s; the walk is not covering the module", want)
		}
	}
	if otherPlatform == 0 {
		t.Error("no file for another platform was listed; the per-OS audio and PTT files went unchecked")
	}
	t.Logf("checked %d files in %d packages, %d of them for other platforms", files, len(pkgs), otherPlatform)

	// The same promise from the other side: nothing to fetch, and nothing
	// redirected to a copy that could hold anything.
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(mod), "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && (f[0] == "require" || f[0] == "replace") {
			t.Errorf("go.mod has a %q directive; the module has no dependencies and must not gain one", f[0])
		}
	}
}

// internal/ext imports the standard library only: nothing from this module,
// so it names no frame, transceiver or keyer type and can be lifted out or
// made public later without dragging the modem with it. Only the package's
// own files count; its tests import exttest, which imports it back.
func TestExtImportsNothingFromThisModule(t *testing.T) {
	module, dir := goModule(t)
	pkgs := goList(t, dir, "./internal/ext")
	if len(pkgs) != 1 || len(pkgs[0].GoFiles) == 0 {
		t.Fatalf("go list ./internal/ext = %+v", pkgs)
	}
	if len(pkgs[0].CgoFiles)+len(pkgs[0].IgnoredGoFiles) != 0 {
		t.Errorf("internal/ext has cgo or per-platform files %v %v; it is meant to be plain Go, the same everywhere",
			pkgs[0].CgoFiles, pkgs[0].IgnoredGoFiles)
	}
	for _, im := range pkgs[0].Imports {
		// With no packages of its own to allow, the rule passes the standard
		// library alone.
		if !importAllowed(module, nil, false, im) {
			t.Errorf("internal/ext imports %q; it may import only what the module's rule allows of the standard library", im)
		}
	}
}
