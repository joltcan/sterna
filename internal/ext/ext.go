// Package ext is sterna's extension seam: the types an extension implements
// and the validated list a binary is built with.
//
// It imports the standard library only, and a test holds it to that. The
// rule keeps this package a leaf that says nothing about frames, radios or
// keyers. It does not confine an extension: an extension is Go code compiled
// into the binary and can import whatever the compiler lets it, so what one
// may do is a matter for review, not for this package.
//
// Stage 1 is registration and nothing else (docs/EXTENSIONS.md). Nothing here
// is called by the link layer, and nothing here can change what goes on the
// air.
package ext

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Kind says what an extension is, for the operator and for the registry.
type Kind string

const (
	KindAuthentication  Kind = "authentication"
	KindCompression     Kind = "compression"
	KindConfidentiality Kind = "confidentiality"
	KindMonitor         Kind = "monitor"
)

// known reports whether k is one of the kinds above. A kind this package
// does not know is refused rather than carried: the registry's refusals are
// decided by kind, and an unknown one would pass every one of them.
func (k Kind) known() bool {
	switch k {
	case KindAuthentication, KindCompression, KindConfidentiality, KindMonitor:
		return true
	}
	return false
}

// Info is what an extension says about itself. It is printed by `version`
// and in the startup log. It is never sent on the air and never placed in
// the host interface's VERSION reply.
type Info struct {
	Name    string // one token, [a-z0-9-], 1 to 24 octets
	Version string // one token
	Kind    Kind
}

// Extension is all that stage 1 defines. What an extension can do is found
// by type assertion against the capability interfaces of later stages, the
// pattern the link layer already uses for a transceiver's optional
// capabilities.
//
// Info is called once, by NewSet, and the answer it gave then is the one the
// set keeps (Set.Infos). An extension cannot be validated as one thing and
// reported, or treated, as another by answering differently later.
type Extension interface {
	Info() Info
}

// CoreName is the name of the default build. The licence position of the
// project rests on a binary of this name holding no content encryption, so
// the registry refuses a confidentiality extension under it whatever the
// edition declares.
const CoreName = "sterna"

// Edition names a binary.
type Edition struct {
	// Name is the program name: CoreName for the default build, and for
	// every edition "sterna-" followed by a token that begins with a letter
	// or a digit, [a-z0-9-] and 1 to 24 octets in all. The fixed prefix is
	// what keeps a name such as "sternax" or "sterna0", which reads as the
	// default build in a log line, from being an edition that may declare
	// confidentiality. It may not contain "vara" in any letter case: sterna
	// speaks that modem's host dialect and must never be taken for it.
	//
	// The name is the edition's own claim. Nothing compares it with
	// os.Args[0], so a binary can be renamed on disk; what the registry
	// holds is what the binary says about itself in `version` and the log.
	Name string
	// Version is the core's version in the default build, and is not
	// checked there: it comes from a link-time stamp, and a binary stamped
	// oddly should still start and print what it was given rather than
	// refuse every command. In an edition it is the edition's own, one
	// printable token without "vara", because it is printed on a report
	// line that is read by position.
	Version string
	// Confidentiality must be true for an extension of KindConfidentiality
	// to register, and may not be true in an edition named CoreName. The
	// report carries a note once such an extension is registered.
	Confidentiality bool
}

// Set is a validated, immutable list of extensions. It is built once, from
// an explicit list in a main package: there is no registration from init
// and no package-level registry, so what a binary holds can be read in one
// place in its source.
type Set struct {
	ed   Edition
	exts []entry // alphabetical by name
}

// entry is an extension beside the Info it was validated with. The set
// sorts, reports and answers from the stored copy and never asks the
// extension again: what was checked is then what is printed, whatever a
// later call to Info would say.
type entry struct {
	info Info
	ext  Extension
}

// maxName bounds a name so that a report line stays one short line.
const maxName = 24

// checkName holds a name to one lower-case token. One alphabet for every
// name means the "vara" rule and the repeated-name rule need no case
// folding of their own to be right, though the "vara" rule folds anyway so
// that it does not depend on this one.
func checkName(what, name string) error {
	if strings.Contains(strings.ToLower(name), "vara") {
		return fmt.Errorf("ext: %s name %q contains \"vara\"; sterna must never be taken for that modem", what, name)
	}
	if len(name) < 1 || len(name) > maxName {
		return fmt.Errorf("ext: %s name %q must be 1 to %d octets", what, name, maxName)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return fmt.Errorf("ext: %s name %q may hold only a-z, 0-9 and '-'", what, name)
		}
	}
	return nil
}

// checkToken holds a version to one printable token, because a report line
// is read by position: a space would shift the fields, and a line break
// would forge a line of the report.
func checkToken(what, v string) error {
	if v == "" {
		return fmt.Errorf("ext: %s is empty", what)
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= ' ' || v[i] > '~' {
			return fmt.Errorf("ext: %s %q must be one printable token", what, v)
		}
	}
	return nil
}

// editionPrefix is what every edition's name begins with.
const editionPrefix = CoreName + "-"

// checkEdition holds an edition to its name's form and, outside the default
// build, its version to one token.
func checkEdition(ed Edition) error {
	if err := checkName("edition", ed.Name); err != nil {
		return err
	}
	if ed.Name == CoreName {
		return nil
	}
	rest, ok := strings.CutPrefix(ed.Name, editionPrefix)
	if !ok || rest == "" || rest[0] == '-' {
		return fmt.Errorf("ext: edition name %q must be %q, or %q followed by a name that begins with a letter or a digit",
			ed.Name, CoreName, editionPrefix)
	}
	if err := checkToken("edition "+ed.Name+" version", ed.Version); err != nil {
		return err
	}
	if strings.Contains(strings.ToLower(ed.Version), "vara") {
		return fmt.Errorf("ext: edition %s version %q contains \"vara\"; sterna must never be taken for that modem", ed.Name, ed.Version)
	}
	return nil
}

// isNil reports whether e holds nothing to call: the nil interface, or a nil
// pointer, map, slice, function or channel of an extension type. The second
// is not equal to nil in Go and would otherwise reach Info and, for most
// types, fault there instead of being refused.
func isNil(e Extension) bool {
	if e == nil {
		return true
	}
	switch v := reflect.ValueOf(e); v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// NewSet validates an edition and its extensions. It refuses:
//
//   - an edition name that is malformed, that contains "vara" in any letter
//     case, or that is neither CoreName nor "sterna-" followed by a name
//     beginning with a letter or a digit;
//   - outside CoreName, an edition version that is empty, is not one
//     printable token, or contains "vara";
//   - a nil extension, the nil pointer of an extension type included;
//   - an extension whose name is malformed, repeated, or contains "vara", or
//     whose version is empty or not one printable token;
//   - an unknown Kind;
//   - an extension of KindConfidentiality in an edition that does not
//     declare Confidentiality;
//   - confidentiality of any sort, declared or registered, in an edition
//     named CoreName. The declaration alone is refused, with nothing
//     registered: a default build that says it may encrypt is already wrong.
//
// Authentication, compression and monitor extensions are allowed under
// CoreName: authentication is in scope for the default build, and none of
// the three kinds is content encryption. That an extension is what its kind
// says is for review; the registry cannot tell.
//
// Each extension's Info is called exactly once, here, and the set keeps the
// answer. An Info that panics takes NewSet with it; that is before any audio
// or PTT device is opened, and is not recovered.
//
// NewSet cannot tell where an extension's source lives. That the binary
// named CoreName registers nothing from outside this repository is held by
// the import allowlist (imports_test.go), not here.
func NewSet(ed Edition, exts ...Extension) (*Set, error) {
	if err := checkEdition(ed); err != nil {
		return nil, err
	}
	if ed.Name == CoreName && ed.Confidentiality {
		return nil, fmt.Errorf("ext: an edition named %q may not declare confidentiality", CoreName)
	}
	seen := make(map[string]bool, len(exts))
	sorted := make([]entry, 0, len(exts))
	for i, e := range exts {
		if isNil(e) {
			return nil, fmt.Errorf("ext: extension %d is nil", i)
		}
		in := e.Info()
		if err := checkName("extension", in.Name); err != nil {
			return nil, err
		}
		if err := checkToken("extension "+in.Name+" version", in.Version); err != nil {
			return nil, err
		}
		if seen[in.Name] {
			return nil, fmt.Errorf("ext: extension name %q is registered twice", in.Name)
		}
		seen[in.Name] = true
		if !in.Kind.known() {
			return nil, fmt.Errorf("ext: extension %q has unknown kind %q", in.Name, in.Kind)
		}
		if in.Kind == KindConfidentiality {
			if ed.Name == CoreName {
				return nil, fmt.Errorf("ext: extension %q is a confidentiality extension, and a binary named %q carries none", in.Name, CoreName)
			}
			if !ed.Confidentiality {
				return nil, fmt.Errorf("ext: extension %q is a confidentiality extension and edition %q does not declare confidentiality", in.Name, ed.Name)
			}
		}
		sorted = append(sorted, entry{info: in, ext: e})
	}
	// Names are unique, so the order is total and the report is the same on
	// every start whatever order main listed them in.
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].info.Name < sorted[j].info.Name })
	return &Set{ed: ed, exts: sorted}, nil
}

// Edition returns the edition the set was built for.
func (s *Set) Edition() Edition { return s.ed }

// All returns the extensions in alphabetical order of name. The slice is a
// copy, so a caller cannot reorder or replace what was validated.
func (s *Set) All() []Extension {
	out := make([]Extension, len(s.exts))
	for i, e := range s.exts {
		out[i] = e.ext
	}
	return out
}

// Infos returns what each extension said of itself when the set was
// validated, in the order of All. A later stage that decides anything by an
// extension's name or kind reads it here and does not call Info again: the
// registry's refusals were made on these values and on no others.
func (s *Set) Infos() []Info {
	out := make([]Info, len(s.exts))
	for i, e := range s.exts {
		out[i] = e.info
	}
	return out
}

// Report returns the lines `version` and the startup log print: one
// "extension: NAME VERSION KIND" line per extension, or the single line
// "extensions: none". An edition other than CoreName is named on an
// "edition: NAME VERSION" line before them, and one that has a
// confidentiality extension registered says so on a note after them, since
// whether that is lawful depends on where the station is and the operator
// is the one who has to know. Every line is built from what NewSet
// validated.
func (s *Set) Report() []string {
	var out []string
	if s.ed.Name != CoreName {
		out = append(out, fmt.Sprintf("edition: %s %s", s.ed.Name, s.ed.Version))
	}
	if len(s.exts) == 0 {
		return append(out, "extensions: none")
	}
	sealed := false
	for _, e := range s.exts {
		out = append(out, fmt.Sprintf("extension: %s %s %s", e.info.Name, e.info.Version, e.info.Kind))
		sealed = sealed || e.info.Kind == KindConfidentiality
	}
	if sealed {
		out = append(out, "note: this build can encrypt message content; check that your licence permits it")
	}
	return out
}
