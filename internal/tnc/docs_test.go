package tnc

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// SupportedCommands is the host-interface contract: every command this server
// answers. It is declared here rather than inferred from the switch so that
// adding a command is a deliberate act with a documented counterpart, and so
// the tests below can check the claim from both directions.
var SupportedCommands = []string{
	"MYCALL", "LISTEN", "CONNECT", "DISCONNECT", "ABORT",
	"BUFFER", "VERSION", "CLEANTXBUFFER", "HEARD",
	"PUBLIC", "CHAT", "CWID", "CQFRAME", "COMPRESSION",
	"P2P", "WINLINK", "RETRIES", "CALLINT", "IGNOREKISSDCD",
	"BW500", "BW2300", "BW2750",
	"PROBE", "PROBERESPOND", "PROBEBUDGET",
	"DATAGRAM",
	// PATH stays last: it answers with several lines, and the acceptance
	// sweep below reads exactly one reply per command, so anything after it
	// would read PATH's remaining lines as its own reply.
	"SN", "BITRATE", "PATH",
}

// Documentation drift is invisible to the compiler and expensive on the air: a
// command documented but not implemented sends an operator chasing a fault that
// does not exist, and one implemented but not documented is a behaviour nobody
// can rely on because nobody knows it is there. These two tests check both
// directions against the reference document itself.
func TestEverySupportedCommandIsDocumented(t *testing.T) {
	doc := readTNCDoc(t)
	for _, cmd := range SupportedCommands {
		if !strings.Contains(doc, cmd) {
			t.Errorf("%s is implemented but docs/TNC.md never mentions it", cmd)
		}
	}
}

func TestEveryDocumentedCommandIsSupported(t *testing.T) {
	doc := readTNCDoc(t)
	supported := map[string]bool{}
	for _, c := range SupportedCommands {
		supported[c] = true
	}
	// Commands appear in the document as `BACKTICKED` uppercase words. Prose
	// words in capitals (MUST, TCP) would produce noise, so require the
	// backticks the document uses consistently for command names.
	re := regexp.MustCompile("`([A-Z][A-Z0-9]{2,})[^`]*`")
	// Notifications travel the other way — the modem sends them, so they are
	// not commands and must not be demanded of the parser.
	notifications := map[string]bool{
		"PENDING": true, "CANCELPENDING": true, "CONNECTED": true,
		"DISCONNECTED": true, "PTT": true, "BUSY": true, "IAMALIVE": true,
		"OK": true, "WRONG": true, "SN": true, "BITRATE": true,
		"MUST": true, "LISTEN ON": true,
		// Arguments and reported values, not commands. NARROW and WIDE are the
		// bandwidth tokens an FM station reports in CONNECTED, where VARA HF
		// would report a number of hertz; NONE is the verdict PROBE RESULT
		// carries when the answer could not be classified.
		"OFF": true, "ON": true, "TEXT": true, "FILES": true,
		"NARROW": true, "WIDE": true, "NONE": true,
		// VIA is a clause inside CONNECT, not a command of its own:
		// `CONNECT src dst VIA d1 d2`. The parser reads it as an argument,
		// so demanding it of the command table would be demanding the wrong
		// thing.
		"VIA": true,
		// Lines of the published command document that this station never
		// sends, named in the table of published chat commands to say so.
		"REGISTERED": true, "LINK": true,
		// The opening words of a sentence in the report `sterna run -probe`
		// prints on the terminal, quoted where the document describes that
		// report. Nothing sends it over the host interface.
		"LEVELS": true,
		// The DATAGRAM lines' own vocabulary: the two outcome words, the
		// reasons a datagram was not sent (BUSY is above already), and the
		// frame type and destination a datagram has on the air, named where
		// the document says it is not AX.25.
		"SENT": true, "FAILED": true, "MONITOR": true, "NOTKEYED": true,
		"RATE": true, "TOOLONG": true, "TXERROR": true,
		"ALL": true, "BEACON": true,
		// The KISS port's own reasons for dropping a frame, named in its
		// section beside the DATAGRAM reasons. They are logged and counted,
		// and no line of the host protocol carries them.
		"COMMAND": true, "EMPTY": true, "MALFORMED": true, "PORT": true,
	}
	for _, m := range re.FindAllStringSubmatch(doc, -1) {
		word := m[1]
		if supported[word] || notifications[word] {
			continue
		}
		t.Errorf("docs/TNC.md documents %q but the server does not accept it", word)
	}
}

// The list above is only worth trusting if it matches what the parser really
// does, so send each command to a live server and require that none is
// rejected as unknown.
func TestEverySupportedCommandIsAccepted(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	conn, r := dialCmd(t, port)
	defer conn.Close()

	// Arguments good enough to get past validation; the point is that the verb
	// is recognised, not that the operation succeeds.
	args := map[string]string{
		"MYCALL":  " N0CALL",
		"LISTEN":  " OFF",
		"CONNECT": " N0CALL W1AW",
		"CHAT":    " OFF", // CHAT now takes an argument: it implies LISTEN
		// CQFRAME is implemented rather than accepted-and-ignored, so it
		// takes arguments: here the callsign and a bandwidth.
		"CQFRAME": " N0CALL NARROW",
		// PROBE transmits, so the sweep gives it a callsign to name. OFF for
		// the responder switch: this sweep must not leave a station answering
		// probes as a side effect of checking that a verb is recognised.
		"PROBE":        " W1AW",
		"PROBERESPOND": " OFF",
		"PROBEBUDGET":  " 60",
		// The switch, and off: a send is answered OK and then with an
		// outcome line, which the next command's reply would be read as.
		"DATAGRAM": " OFF",
	}
	for _, cmd := range SupportedCommands {
		send(t, conn, cmd+args[cmd])
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("%s: reading reply: %v", cmd, err)
		}
		if got := strings.TrimSuffix(line, "\r"); got == "WRONG" {
			t.Errorf("%s is listed as supported but the parser rejects it", cmd)
		}
	}
}

func TestUnknownCommandIsRejected(t *testing.T) {
	sess := newFakeSession()
	port := start(t, sess, false)
	conn, r := dialCmd(t, port)
	defer conn.Close()

	for _, cmd := range []string{"NOTACOMMAND", "MYCAL", "BW9999999999999999999"} {
		send(t, conn, cmd)
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		if got := strings.TrimSuffix(line, "\r"); got != "WRONG" {
			t.Errorf("%q returned %q; an unrecognised command must answer WRONG", cmd, got)
		}
	}
}

// The document promises specific notification strings. Clients match on them
// exactly, so a typo in either place breaks a client silently.
func TestDocumentedNotificationsMatchTheCode(t *testing.T) {
	doc := readTNCDoc(t)
	for _, n := range []string{
		"PENDING", "CANCELPENDING", "CONNECTED", "DISCONNECTED",
		"BUFFER", "PTT ON", "PTT OFF", "BUSY ON", "BUSY OFF", "IAMALIVE",
		// CQFRAME is both a command and a notification, and the map above
		// tolerates that. It was the only notification in the dialect with no
		// drift guard, which is exactly the one a typo would reach.
		"CQFRAME",
		cqNotSent,
		datagramSent + " <ref>", datagramFailed + " <ref> <reason>",
		datagramRX + " <source> <kind> <snr> <base64>",
	} {
		if !strings.Contains(doc, n) {
			t.Errorf("docs/TNC.md does not document the %q notification", n)
		}
	}
	// Every reason a datagram can fail with is in the document's table, and
	// the table has no reason the code cannot send.
	for _, r := range datagramReasons {
		if !strings.Contains(doc, "| `"+r+"` |") {
			t.Errorf("docs/TNC.md has no row for the datagram failure reason %q", r)
		}
	}
	rows := regexp.MustCompile("(?m)^\\| `([A-Z]+)` \\|.*\\| (Yes|No) \\|$").FindAllStringSubmatch(doc, -1)
	if len(rows) != len(datagramReasons) {
		t.Errorf("docs/TNC.md lists %d datagram failure reasons; the code has %d", len(rows), len(datagramReasons))
	}
	for _, row := range rows {
		// Only a failure after keying starts the interval.
		if want := map[bool]string{true: "Yes", false: "No"}[row[1] == reasonTXError]; row[2] != want {
			t.Errorf("docs/TNC.md says %s starts the interval: %s; the code says %s", row[1], row[2], want)
		}
	}
	// The dialect is carriage-return terminated, and the document has to say so
	// or an implementer will reach for CRLF and break every client.
	if !strings.Contains(doc, "carriage return") {
		t.Error("docs/TNC.md must state that lines end with a carriage return")
	}
}

func readTNCDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "TNC.md"))
	if err != nil {
		t.Fatalf("docs/TNC.md is the reference for this package and must exist: %v", err)
	}
	return string(b)
}
