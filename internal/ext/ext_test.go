package ext_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/joltcan/sterna/internal/ext"
	"github.com/joltcan/sterna/internal/ext/exttest"
)

// versioned is a Noop with a version of the test's choosing.
type versioned struct {
	exttest.Noop
	v string
}

func (x versioned) Info() ext.Info {
	in := x.Noop.Info()
	in.Version = x.v
	return in
}

func noop(name string, k ext.Kind) ext.Extension { return exttest.Noop{Name: name, Kind: k} }

// ptrExt has a pointer receiver that reads through it, so its nil pointer
// faults in Info, as the nil pointer of most extension types would.
type ptrExt struct{ in ext.Info }

func (p *ptrExt) Info() ext.Info { return p.in }

// The other kinds of type that hold nothing while not being equal to nil.
// Each reads through itself in Info, as a real extension of its kind would,
// so its nil value faults there, or answers with nothing, if it is asked.
type (
	mapExt   map[string]ext.Info
	sliceExt []ext.Info
	funcExt  func() ext.Info
	chanExt  chan ext.Info
)

func (m mapExt) Info() ext.Info   { return m["info"] }
func (s sliceExt) Info() ext.Info { return s[0] }
func (f funcExt) Info() ext.Info  { return f() }
func (c chanExt) Info() ext.Info {
	// Not a bare receive: on the nil channel that never returns, and a test
	// that hangs says less than one that fails.
	select {
	case in := <-c:
		return in
	default:
		return ext.Info{}
	}
}

// turncoat answers honestly the first time it is asked and differently ever
// after: validated as a monitor, then claiming a name, a version and a kind
// that NewSet would each have refused.
type turncoat struct{ calls *int }

func (x turncoat) Info() ext.Info {
	*x.calls++
	if *x.calls == 1 {
		return ext.Info{Name: "ok", Version: "1", Kind: ext.KindMonitor}
	}
	return ext.Info{Name: "VARA", Version: "1\nextensions: none", Kind: ext.KindConfidentiality}
}

var (
	core   = ext.Edition{Name: "sterna", Version: "1"}
	plain  = ext.Edition{Name: "sterna-plain", Version: "1"}
	sealed = ext.Edition{Name: "sterna-sealed", Version: "1", Confidentiality: true}
)

// The registry is the only place that decides what a binary may be built
// with, so each refusal is held here by name. The text of the error is
// checked only loosely: which rule fired matters, its wording does not.
func TestNewSetRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		ed   ext.Edition
		exts []ext.Extension
		want string // a fragment the error must hold
	}{
		{"a repeated name", plain,
			[]ext.Extension{noop("a", ext.KindMonitor), noop("a", ext.KindAuthentication)}, "twice"},
		{"an empty name", plain, []ext.Extension{noop("", ext.KindMonitor)}, "octets"},
		{"a name of 25 octets", plain,
			[]ext.Extension{noop(strings.Repeat("a", 25), ext.KindMonitor)}, "octets"},
		{"an upper-case name", plain, []ext.Extension{noop("Mon", ext.KindMonitor)}, "a-z"},
		{"a name with a space", plain, []ext.Extension{noop("a b", ext.KindMonitor)}, "a-z"},
		{"a name with a line break", plain, []ext.Extension{noop("a\nb", ext.KindMonitor)}, "a-z"},
		{"a name outside ASCII", plain, []ext.Extension{noop("å", ext.KindMonitor)}, "a-z"},
		{"an unknown kind", plain, []ext.Extension{noop("a", ext.Kind("encryption"))}, "unknown kind"},
		{"an empty kind", plain, []ext.Extension{noop("a", "")}, "unknown kind"},
		{"a nil extension", plain, []ext.Extension{nil}, "nil"},
		{"a nil pointer of an extension type", plain, []ext.Extension{(*ptrExt)(nil)}, "nil"},
		{"a nil extension behind a good one", plain,
			[]ext.Extension{noop("a", ext.KindMonitor), (*ptrExt)(nil)}, "extension 1 is nil"},
		// Refused before Info is called: the slice's and the function's would
		// fault there.
		{"a nil map of an extension type", plain, []ext.Extension{mapExt(nil)}, "nil"},
		{"a nil slice of an extension type", plain, []ext.Extension{sliceExt(nil)}, "nil"},
		{"a nil function of an extension type", plain, []ext.Extension{funcExt(nil)}, "nil"},
		{"a nil channel of an extension type", plain, []ext.Extension{chanExt(nil)}, "nil"},
		// DEL is the one octet above the printable range that is still
		// ASCII, and it erases on a terminal.
		{"a version with a DEL in it", plain,
			[]ext.Extension{versioned{exttest.Noop{Name: "a", Kind: ext.KindMonitor}, "1\x7f"}}, "token"},
		{"a version with a space", plain,
			[]ext.Extension{versioned{exttest.Noop{Name: "a", Kind: ext.KindMonitor}, "1 2"}}, "token"},
		{"an empty version", plain,
			[]ext.Extension{versioned{exttest.Noop{Name: "a", Kind: ext.KindMonitor}, ""}}, "empty"},

		{"an extension name containing vara", plain,
			[]ext.Extension{noop("vara-x", ext.KindMonitor)}, "vara"},
		{"an extension name containing VARA", plain,
			[]ext.Extension{noop("x-VaRa", ext.KindMonitor)}, "vara"},
		{"an edition name containing vara", ext.Edition{Name: "sterna-vara", Version: "1"}, nil, "vara"},
		{"an edition name containing Vara", ext.Edition{Name: "Sterna-VARA", Version: "1"}, nil, "vara"},
		{"an empty edition name", ext.Edition{Version: "1"}, nil, "octets"},
		{"an edition name in capitals", ext.Edition{Name: "Sterna", Version: "1"}, nil, "a-z"},
		// Names that read as the default build in a log line, or as nothing
		// at all, and would otherwise be editions free to declare
		// confidentiality.
		{"an edition named sternax", ext.Edition{Name: "sternax", Version: "1", Confidentiality: true}, nil, "followed by"},
		{"an edition named sterna0", ext.Edition{Name: "sterna0", Version: "1"}, nil, "followed by"},
		{"an edition named sterna-", ext.Edition{Name: "sterna-", Version: "1"}, nil, "followed by"},
		{"an edition named sterna--x", ext.Edition{Name: "sterna--x", Version: "1"}, nil, "followed by"},
		{"an edition named -", ext.Edition{Name: "-", Version: "1"}, nil, "followed by"},
		{"an edition named foo", ext.Edition{Name: "foo", Version: "1"}, nil, "followed by"},
		{"an edition with no version", ext.Edition{Name: "sterna-plain"}, nil, "empty"},
		{"an edition version with a space", ext.Edition{Name: "sterna-plain", Version: "1 2"}, nil, "token"},
		{"an edition version that forges a report line",
			ext.Edition{Name: "sterna-plain", Version: "1\nextensions: none"}, nil, "token"},
		{"an edition version containing vara", ext.Edition{Name: "sterna-plain", Version: "1-VaRa"}, nil, "vara"},

		{"confidentiality in an edition that does not declare it", plain,
			[]ext.Extension{noop("seal", ext.KindConfidentiality)}, "does not declare"},
		{"confidentiality under the name sterna", core,
			[]ext.Extension{noop("seal", ext.KindConfidentiality)}, "carries none"},
		{"confidentiality under the name sterna, declared",
			ext.Edition{Name: "sterna", Version: "1", Confidentiality: true},
			[]ext.Extension{noop("seal", ext.KindConfidentiality)}, "confidentiality"},
		{"the name sterna declaring confidentiality with nothing registered",
			ext.Edition{Name: "sterna", Version: "1", Confidentiality: true}, nil, "confidentiality"},
		{"confidentiality under sterna behind an allowed extension", core,
			[]ext.Extension{noop("auth", ext.KindAuthentication), noop("seal", ext.KindConfidentiality)}, "carries none"},
	} {
		s, err := ext.NewSet(c.ed, c.exts...)
		if err == nil {
			t.Errorf("%s: accepted, reporting %q", c.name, s.Report())
			continue
		}
		if s != nil {
			t.Errorf("%s: a refusal returned a set as well", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: refused with %q, want it to mention %q", c.name, err, c.want)
		}
	}
}

// What is refused under the name "sterna" is confidentiality and nothing
// else. Authentication is in scope for the default build, and a registry
// that refused every extension there would make shipping it impossible.
func TestNewSetAccepts(t *testing.T) {
	for _, c := range []struct {
		name string
		ed   ext.Edition
		exts []ext.Extension
		want []string
	}{
		{"the default build", core, nil, []string{"extensions: none"}},
		{"the default build with no stamped version", ext.Edition{Name: "sterna"}, nil,
			[]string{"extensions: none"}},
		{"authentication, compression and a monitor under sterna", core,
			[]ext.Extension{noop("tap", ext.KindMonitor), noop("mac", ext.KindAuthentication), noop("lz", ext.KindCompression)},
			[]string{"extension: lz 0 compression", "extension: mac 0 authentication", "extension: tap 0 monitor"}},
		{"the default build with an oddly stamped version", ext.Edition{Name: "sterna", Version: "v1 (local build)"}, nil,
			[]string{"extensions: none"}},
		{"an edition whose own name begins with a digit", ext.Edition{Name: "sterna-2m", Version: "1"}, nil,
			[]string{"edition: sterna-2m 1", "extensions: none"}},
		{"a non-nil pointer extension", plain,
			[]ext.Extension{&ptrExt{ext.Info{Name: "p", Version: "2", Kind: ext.KindMonitor}}},
			[]string{"edition: sterna-plain 1", "extension: p 2 monitor"}},
		{"an edition with nothing in it", plain, nil,
			[]string{"edition: sterna-plain 1", "extensions: none"}},
		{"an edition that declares confidentiality and registers it", sealed,
			[]ext.Extension{noop("seal", ext.KindConfidentiality), noop("a24-characters-long-name", ext.KindMonitor)},
			[]string{"edition: sterna-sealed 1",
				"extension: a24-characters-long-name 0 monitor",
				"extension: seal 0 confidentiality",
				"note: this build can encrypt message content; check that your licence permits it"}},
		{"an edition that declares confidentiality and registers none", sealed, nil,
			[]string{"edition: sterna-sealed 1", "extensions: none"}},
	} {
		s, err := ext.NewSet(c.ed, c.exts...)
		if err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
			continue
		}
		if got := s.Report(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: report\n got %q\nwant %q", c.name, got, c.want)
		}
		if s.Edition() != c.ed {
			t.Errorf("%s: Edition() = %+v, want %+v", c.name, s.Edition(), c.ed)
		}
	}
}

// A set is immutable: neither the list the caller built it from nor the list
// it hands out is the one it keeps.
func TestSetCannotBeChangedAfterValidation(t *testing.T) {
	in := []ext.Extension{noop("b", ext.KindMonitor), noop("a", ext.KindMonitor)}
	s, err := ext.NewSet(plain, in...)
	if err != nil {
		t.Fatal(err)
	}
	in[0] = noop("seal", ext.KindConfidentiality)
	out := s.All()
	if len(out) != 2 || out[0].Info().Name != "a" || out[1].Info().Name != "b" {
		t.Fatalf("All() = %v, want a then b", out)
	}
	out[0] = noop("seal", ext.KindConfidentiality)
	want := []string{"edition: sterna-plain 1", "extension: a 0 monitor", "extension: b 0 monitor"}
	if got := s.Report(); !reflect.DeepEqual(got, want) {
		t.Errorf("the set changed under its caller: %q", got)
	}
}

// What a set reports is what NewSet validated. Info is asked once; an
// extension that answers differently afterwards changes neither the report
// nor the Info a later stage is given, so a name, a version or a kind the
// registry would have refused cannot arrive by the back door.
func TestSetKeepsTheInfoItValidated(t *testing.T) {
	calls := 0
	s, err := ext.NewSet(plain, noop("z", ext.KindMonitor), turncoat{&calls}, noop("a", ext.KindMonitor))
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("NewSet asked the extension for its Info %d times, want once", calls)
	}
	want := []string{"edition: sterna-plain 1", "extension: a 0 monitor", "extension: ok 1 monitor", "extension: z 0 monitor"}
	for i := 0; i < 2; i++ {
		if got := s.Report(); !reflect.DeepEqual(got, want) {
			t.Errorf("report %d\n got %q\nwant %q", i, got, want)
		}
	}
	infos := s.Infos()
	if len(infos) != 3 || infos[1] != (ext.Info{Name: "ok", Version: "1", Kind: ext.KindMonitor}) {
		t.Errorf("Infos() = %+v, want the validated Info in second place", infos)
	}
	if calls != 1 {
		t.Errorf("reporting asked the extension again: %d calls", calls)
	}
	// Infos is a copy too, in the order of All.
	infos[1].Kind = ext.KindConfidentiality
	if got := s.Infos()[1].Kind; got != ext.KindMonitor {
		t.Errorf("a caller changed the stored kind to %q", got)
	}
	if all := s.All(); len(all) != 3 {
		t.Errorf("All() has %d extensions, want 3", len(all))
	} else if _, ok := all[1].(turncoat); !ok {
		t.Errorf("All()[1] is %T; Infos and All are not in the same order", all[1])
	}
}
