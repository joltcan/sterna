package main

import (
	"fmt"
	"strings"

	"github.com/joltcan/sterna/wire"
)

// stationCall checks the callsign a transmitting command identifies with and
// returns it as it will go on the air. Commands call it before any hardware
// is opened.
//
// Its shape is not judged. What a licence issues is a worldwide question with
// no single answer, and wire.ValidCallsign deliberately leaves it to the
// application. Three mistakes are caught, because each one used to reach the
// air or be found only after the radio was open:
//
//   - a value that is really the next flag: `-mycall -monitor` identified as
//     "-MONITOR" and silently dropped monitor mode with it;
//   - a broadcast name, which addresses everybody and so identifies nobody;
//   - anything wire.ValidCallsign refuses, which used to surface only after
//     "radio ready", under the TNC's name for it, MYCALL, rather than the
//     flag's.
//
// The call is upper-cased once, here, and that one value is what the session
// sends, the TNC reports and the log shows. They used to differ: the session
// sent the call as typed while the log and the TNC upper-cased it.
func stationCall(raw string) (string, error) {
	call := strings.TrimSpace(raw)
	if call == "" {
		return "", fmt.Errorf("-mycall is required: the station must identify itself")
	}
	if strings.HasPrefix(call, "-") {
		return "", fmt.Errorf("-mycall took the next flag (%s) as its value: give your callsign after -mycall", call)
	}
	call = asciiUpper(call)
	if wire.IsBroadcast(call) {
		return "", fmt.Errorf("-mycall %s is a broadcast name, not a station: give your own callsign", call)
	}
	if err := wire.ValidCallsign(call); err != nil {
		return "", fmt.Errorf("-mycall: %w", err)
	}
	return call, nil
}

// asciiUpper upper-cases ASCII letters and leaves every other byte alone.
// Callsigns are compared case-insensitively by ASCII folding (SPEC §10.12),
// so upper-casing anything outside it would put an identifier on the air
// that differs from the one typed by more than case.
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

// callsignDoubt names what looks wrong with a callsign that is still allowed
// on the air, or returns "" when nothing does. It is a warning and never a
// refusal: the operator is the licensee, and no rule here can know every
// country's calls. Two cases are worth a line. N0CALL is the placeholder the
// documentation uses, so a newcomer who pastes an example transmits it; and
// amateur callsigns carry a digit, so a call without one is likelier a typo
// or a name than a callsign.
func callsignDoubt(call string) string {
	base := call
	if i := strings.LastIndexByte(base, '-'); i > 0 {
		base = base[:i] // an SSID carries a digit of its own
	}
	for _, part := range strings.Split(base, "/") {
		if part == "N0CALL" {
			return "N0CALL is the documentation's placeholder, not a callsign, and this " +
				"station will identify with it on the air: pass your own with -mycall"
		}
	}
	if !strings.ContainsAny(base, "0123456789") {
		return "the callsign has no digit, which amateur callsigns carry: check -mycall, " +
			"because this is what the station identifies with on the air"
	}
	return ""
}
