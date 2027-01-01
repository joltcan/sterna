package tnc

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
	"github.com/joltcan/sterna/internal/radio"
	"github.com/joltcan/sterna/phy/ofdm"
	"github.com/joltcan/sterna/wire"
)

// datagramKeyed is how long the transmitter stays keyed for one datagram of
// content octets from a station whose callsign is n characters long, on
// this waveform at the rung it stands on: the identification and the
// datagram, from key to unkey, at the radio's defaults but for the lead
// given. In one transmission, or as two where two is set, each with its own
// lead and tail. ok is false where the waveform cannot carry a frame.
//
// A count of the samples the modulator produces, as cqKeyed is, so it is
// the same on every machine and every run.
func datagramKeyed(t *testing.T, w *ofdm.Waveform, n, content int, lead time.Duration, two bool) (keyed time.Duration, ok bool) {
	t.Helper()
	call := strings.Repeat("A", n)
	id, err := (&wire.Frame{Type: wire.TypeID, Src: call, Payload: []byte(call)}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	dg, err := (&wire.Frame{Type: wire.TypeBeacon, Src: call, Dst: "ALL",
		Payload: append([]byte{arq.DatagramKindOctets}, make([]byte, content)...)}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(dg), 15+n+content; got != want {
		t.Fatalf("a datagram of %d content octets from a %d-character callsign is %d octets; SPEC 30.15.1 says %d", content, n, got, want)
	}
	samples := 0
	for _, raw := range [][]byte{id, dg} {
		s, err := w.Modulate(raw)
		if err != nil {
			return 0, false
		}
		samples += len(s)
	}
	cfg := radio.DefaultConfig()
	audio := time.Duration(float64(samples) / float64(w.SampleRate()) * float64(time.Second))
	if two {
		return 2*(lead+cfg.TXTail) + audio, true
	}
	return lead + audio + cfg.InterFrameGap + cfg.TXTail, true
}

// The figures the datagram's two bounds are justified by, in the comments
// of internal/arq/datagram.go, in docs/SPEC.md 30.15.2 and in docs/TNC.md,
// computed here so that they cannot drift from the waveform: a change to a
// frame's length, to the radio's defaults, to the interval or to either cap
// that makes one of them untrue fails this test. The table is looked for in
// both documents as it is computed, and so is each sentence that gives a
// figure: docs/TNC.md says this test holds every figure there, and nine of
// them could once be changed in the text with no test failing.
//
// `go test ./internal/tnc -run TestWhatTheDatagramIntervalCosts -v` prints
// every figure.
func TestWhatTheDatagramIntervalCosts(t *testing.T) {
	const full = arq.DatagramMaxContent
	dflt := radio.DefaultConfig().TXDelay
	share := func(keyed time.Duration) float64 {
		return 100 * keyed.Seconds() / (keyed + arq.DatagramMinInterval).Seconds()
	}
	cell := func(d time.Duration) string { return fmt.Sprintf("%.2f s, %.1f%%", d.Seconds(), share(d)) }
	plain := func(d time.Duration) string { return fmt.Sprintf("%.2f", d.Seconds()) }

	docs := map[string]string{}
	for _, name := range []string{"SPEC.md", "TNC.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		docs[name] = string(b)
	}
	inBoth := func(what, text string) {
		t.Helper()
		for name, doc := range docs {
			if !strings.Contains(doc, text) {
				t.Errorf("%s: docs/%s does not say %q", what, name, text)
			}
		}
	}

	// The figures the documents give in their sentences, each looked for in
	// the sentence it stands in and not as a bare number, which a table row
	// or another sentence would answer for: 3.21 and 1.66 are in the table,
	// and 71 is a percentage as well as a count of octets. The documents
	// are wrapped, so the sentences are looked for with every run of white
	// space read as one space, and without the mark that begins each line
	// of a quoted note.
	flat := map[string]string{}
	for name, doc := range docs {
		var lines []string
		for _, line := range strings.Split(doc, "\n") {
			lines = append(lines, strings.TrimPrefix(strings.TrimPrefix(line, ">"), " "))
		}
		flat[name] = strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	}
	says := func(name, text string) {
		t.Helper()
		if !strings.Contains(flat[name], text) {
			t.Errorf("docs/%s does not say %q", name, text)
		}
	}

	// What the figures are of: the datagram counted, and the radio's lead,
	// gap and tail, which the documents name beside the table.
	rc := radio.DefaultConfig()
	ms := func(d time.Duration) int64 { return d.Milliseconds() }
	says("SPEC.md", fmt.Sprintf("identification and %d content octets in one transmission from a ten-character callsign, "+
		"key to unkey at the reference's %d ms lead-in, %d ms gap and %d ms tail", full, ms(rc.TXDelay), ms(rc.InterFrameGap), ms(rc.TXTail)))
	says("TNC.md", fmt.Sprintf("identification and %d content octets in one transmission from a callsign of ten characters, "+
		"from key to unkey at the default %d ms PTT lead, %d ms gap and %d ms tail", full, ms(rc.TXDelay), ms(rc.InterFrameGap), ms(rc.TXTail)))
	says("TNC.md", "a datagram needs 15 octets and the callsign beside its content")
	secs := func(d time.Duration) int { return int(d.Seconds()) }
	says("SPEC.md", fmt.Sprintf("until **%d s** after the end of the last one", secs(arq.DatagramMinInterval)))
	says("SPEC.md", fmt.Sprintf("keyed for more than **%d s**", secs(arq.DatagramMaxKeyed)))

	// The table: every rung of every profile as shipped, a ten-character
	// callsign and a full datagram in one transmission at the default lead.
	rows := map[string][]string{}
	var order []string
	keyedAt := map[string]time.Duration{}
	for _, p := range ofdm.Profiles() {
		w, err := ofdm.NewWaveformProfile("QAM16-3/4", p)
		if err != nil {
			t.Fatal(err)
		}
		for {
			mode := w.Mode().Name
			d, ok := datagramKeyed(t, w, 10, full, dflt, false)
			if !ok {
				t.Fatalf("%s at %s cannot carry a full datagram", p.Name(), mode)
			}
			if _, seen := rows[mode]; !seen {
				order = append(order, mode)
			}
			rows[mode] = append(rows[mode], cell(d))
			keyedAt[p.Name()+" "+mode] = d
			if !w.StepDown() {
				break
			}
		}
	}
	for _, mode := range order {
		row := strings.Join(rows[mode], " | ") + " |"
		t.Logf("%-10s %s", mode, row)
		inBoth("the table's "+mode+" row", row)
	}
	want := map[string]string{
		"anyradio QAM16-3/4": "1.21 s, 3.9%", "anyradio QPSK-1/2": "2.01 s, 6.3%", "anyradio BPSK-1/2": "3.21 s, 9.7%",
		"dataport QPSK-1/2": "1.66 s, 5.2%", "dataport-wide BPSK-1/2": "1.66 s, 5.2%",
	}
	for where, w := range want {
		if got := cell(keyedAt[where]); got != w {
			t.Errorf("%s: %s; the comments in internal/arq/datagram.go say %s", where, got, w)
		}
	}

	// The slowest case, anyradio at BPSK-1/2, and the calling rung above it.
	slow, err := ofdm.NewWaveformProfile("QAM16-3/4", ofdm.AnyRadio)
	if err != nil {
		t.Fatal(err)
	}
	for slow.Mode().Name != "QPSK-1/2" {
		if !slow.StepDown() {
			t.Fatal("anyradio has no QPSK-1/2 rung")
		}
	}
	calling, _ := datagramKeyed(t, slow, 24, full, dflt, false)
	// The three cases that pass the limit at the bottom rung, here at the
	// calling rung, in the order the documents give them.
	var atCalling []string
	for _, c := range []struct {
		n    int
		lead time.Duration
		two  bool
	}{{24, radio.MaxLeadTime, false}, {10, radio.MaxLeadTime, true}, {64, dflt, false}} {
		d, ok := datagramKeyed(t, slow, c.n, full, c.lead, c.two)
		if !ok {
			t.Fatal("the calling rung cannot carry a case the documents name")
		}
		atCalling = append(atCalling, fmt.Sprintf("%.2f", d.Seconds()))
	}
	for slow.StepDown() {
	}
	if slow.Mode().Name != "BPSK-1/2" {
		t.Fatalf("the bottom rung is %s", slow.Mode().Name)
	}
	at := func(n, content int, lead time.Duration, two bool) time.Duration {
		t.Helper()
		d, ok := datagramKeyed(t, slow, n, content, lead, two)
		if !ok {
			t.Fatalf("anyradio at BPSK-1/2 cannot carry %d content octets from %d characters", content, n)
		}
		return d
	}
	under := []struct {
		what string
		d    time.Duration
		say  string
	}{
		{"one content octet", at(10, 1, dflt, false), "1.60 s and 5.1%"},
		{"a 24-character callsign", at(24, full, dflt, false), "4.03 s and 11.8%"},
		{"a 24-character callsign at the calling rung", calling, "2.40 s and 7.4%"},
		{"a 2 s lead", at(10, full, radio.MaxLeadTime, false), "4.71 s and 13.6%"},
		{"two transmissions", at(10, full, dflt, true), "3.69 s and 10.9%"},
	}
	for _, c := range under {
		got := fmt.Sprintf("%.2f s and %.1f%%", c.d.Seconds(), share(c.d))
		t.Logf("%s: %s", c.what, got)
		if got != c.say {
			t.Errorf("%s: %s; the documents say %s", c.what, got, c.say)
		}
		if c.d > arq.DatagramMaxKeyed {
			t.Errorf("%s keys for %s, past the %s limit; the documents give it as a datagram that goes", c.what, c.d, arq.DatagramMaxKeyed)
		}
	}
	and := func(i int) string {
		return fmt.Sprintf("%.2f s and %.1f%%", under[i].d.Seconds(), share(under[i].d))
	}
	says("SPEC.md", fmt.Sprintf("one content octet, %s; a 24-character callsign, %s (%s at QPSK-1/2); "+
		"a 2 s lead-in, the longest the reference grants, %s; as two transmissions at the default lead-in, %s.",
		and(0), and(1), and(2), and(3), and(4)))
	says("SPEC.md", fmt.Sprintf("it admits the slowest ordinary case at the longest lead-in (%s s)", plain(under[3].d)))
	// docs/TNC.md gives the same cases in its own words.
	says("TNC.md", fmt.Sprintf("a callsign of 24 characters keys for %s; a 2 s lead (`-txdelay 2s`, the longest) for %s; "+
		"and a station that has to send the identification and the datagram as two transmissions for %s.",
		cell(under[1].d), cell(under[3].d), cell(under[4].d)))
	// The three the documents name as past the limit, refused for a full
	// datagram, and not past it at the calling rung.
	over := []struct {
		what string
		d    time.Duration
		say  string
	}{
		{"a 24-character callsign at a 2 s lead", at(24, full, radio.MaxLeadTime, false), "5.53"},
		{"two transmissions at a 2 s lead", at(10, full, radio.MaxLeadTime, true), "6.69"},
		{"a 64-character callsign", at(64, full, dflt, false), "5.62"},
	}
	for _, c := range over {
		t.Logf("%s: %s s", c.what, plain(c.d))
		if plain(c.d) != c.say {
			t.Errorf("%s: %s s; the documents say %s s", c.what, plain(c.d), c.say)
		}
		if c.d <= arq.DatagramMaxKeyed {
			t.Errorf("%s keys for %s, inside the limit; the documents say it is refused", c.what, c.d)
		}
		inBoth(c.what, "("+c.say+" s)")
	}
	lead := secs(radio.MaxLeadTime)
	says("SPEC.md", fmt.Sprintf("Past %d s, and refused there at %d content octets while a shorter datagram still goes: "+
		"a 24-character callsign at a %d s lead-in (%s s), two transmissions at a %d s lead-in (%s s), a 64-character callsign (%s s).",
		secs(arq.DatagramMaxKeyed), full, lead, over[0].say, lead, over[1].say, over[2].say))
	says("TNC.md", fmt.Sprintf("Three cases that pass %d seconds there, and so answer `TOOLONG` for a full datagram while a shorter one still goes: "+
		"24 characters at a %d s lead (%s s), two transmissions at a %d s lead (%s s), and a callsign of 64 characters (%s s).",
		secs(arq.DatagramMaxKeyed), lead, over[0].say, lead, over[1].say, over[2].say))
	if got := strings.Join(atCalling, " "); got != "3.90 5.49 3.21" {
		t.Errorf("at the calling rung those three key for %s s; docs/TNC.md says 3.90, 5.49 and 3.21", got)
	}
	says("TNC.md", fmt.Sprintf("At the calling rung the first keys for %s s and the third for %s s, "+
		"and only the second still passes it, at %s s.", atCalling[0], atCalling[2], atCalling[1]))

	// The ceiling the two bounds make, whatever the callsign, lead and rung.
	if got := math.Round(share(arq.DatagramMaxKeyed)*10) / 10; got != 14.3 ||
		arq.DatagramMaxKeyed != 5*time.Second || arq.DatagramMinInterval != 30*time.Second {
		t.Errorf("the bounds are %s keyed and %s between, %.1f%%; the documents say 5 s, 30 s and 14.3%%",
			arq.DatagramMaxKeyed, arq.DatagramMinInterval, got)
	}
	inBoth("the ceiling", "14.3%")
	says("SPEC.md", "for at most 5 s in every 35 s, **14.3%**")
	says("TNC.md", "at most 5 seconds in every 35, 14.3%")

	// Five stations all at the limit, on dataport at the calling rung, and
	// what 10 s and 60 s would have made of it (SPEC 30.15.2 and the
	// comment on DatagramMinInterval).
	one := keyedAt["dataport QPSK-1/2"]
	crowd := func(interval time.Duration) int {
		return int(math.Round(100 * 5 * one.Seconds() / (one + interval).Seconds()))
	}
	if a, b, c := crowd(arq.DatagramMinInterval), crowd(10*time.Second), crowd(60*time.Second); a != 26 || b != 71 || c != 13 {
		t.Errorf("five stations at the limit key %d%% of the channel, %d%% at 10 s and %d%% at 60 s; the documents say 26%%, 71%% and 13%%", a, b, c)
	}
	says("SPEC.md", fmt.Sprintf("key 5 × %s s in every %s s, %d%% of the channel; at 10 s they would take %d%%, and at 60 s %d%%",
		plain(one), plain(one+arq.DatagramMinInterval), crowd(arq.DatagramMinInterval), crowd(10*time.Second), crowd(60*time.Second)))

	// What a station can transmit at all: the frame is fixed by the mode
	// the waveform is built at.
	frames := map[string][3]int{}
	var built []string
	for _, mode := range []string{"QAM16-3/4", "QAM16-1/2", "QPSK-3/4", "QPSK-1/2", "BPSK-1/2"} {
		var f [3]int
		for i, p := range ofdm.Profiles() {
			w, err := ofdm.NewWaveformProfile(mode, p)
			if err != nil {
				t.Fatal(err)
			}
			f[i] = w.MaxPayload()
		}
		frames[mode] = f
		built = append(built, mode)
		row := fmt.Sprintf("| %d | %d | %d |", f[0], f[1], f[2])
		t.Logf("built at %-10s %s", mode, row)
		if !strings.Contains(docs["TNC.md"], row) {
			t.Errorf("docs/TNC.md has no frame-size row %s for a station started at %s", row, mode)
		}
	}
	if names := ofdm.Profiles(); names[0].Name() != "anyradio" || names[1].Name() != "dataport" || names[2].Name() != "dataport-wide" {
		t.Fatal("the profiles are not in the order the documents' columns are")
	}
	fits := func(frame int) int { return min(full, frame-15-10) }
	for _, mode := range built[:3] {
		for i, frame := range frames[mode] {
			if fits(frame) != full {
				t.Errorf("profile %d started at %s sends %d content octets; the documents say the full %d from QPSK-3/4 up", i, mode, fits(frame), full)
			}
		}
	}
	if a, b, c := fits(frames["QPSK-1/2"][0]), fits(frames["BPSK-1/2"][0]), fits(frames["BPSK-1/2"][1]); a != 103 || b != 39 || c != 71 {
		t.Errorf("a ten-character callsign sends %d, %d and %d content octets where the documents say 103, 39 and 71", a, b, c)
	}
	says("SPEC.md", fmt.Sprintf("%d octets on `anyradio` as shipped, and %d or %d octets when built at QPSK-1/2 or BPSK-1/2 "+
		"(%d octets for `dataport` built at BPSK-1/2), which is %d, %d and %d content octets from a ten-character callsign.",
		frames["QAM16-3/4"][0], frames["QPSK-1/2"][0], frames["BPSK-1/2"][0], frames["BPSK-1/2"][1],
		fits(frames["QPSK-1/2"][0]), fits(frames["BPSK-1/2"][0]), fits(frames["BPSK-1/2"][1])))
	says("TNC.md", fmt.Sprintf("sends the full %d octets on every profile; anyradio started at QPSK-1/2 sends at most %d "+
		"and at BPSK-1/2 at most %d, and dataport started at BPSK-1/2 at most %d.",
		full, fits(frames["QPSK-1/2"][0]), fits(frames["BPSK-1/2"][0]), fits(frames["BPSK-1/2"][1])))
	says("TNC.md", fmt.Sprintf("*receives* a datagram of any length up to %d octets", arq.DatagramMaxReceive))
	// The receive limit is what the smallest shipped frame carries.
	if got := frames["QAM16-3/4"][0] - 15 - 10; got != arq.DatagramMaxReceive {
		t.Errorf("anyradio's shipped frame carries %d content octets from a ten-character callsign; the receive limit is %d", got, arq.DatagramMaxReceive)
	}
}
