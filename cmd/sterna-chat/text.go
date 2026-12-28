package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// safe renders text for the operator's terminal: what another station sent,
// and a callsign or a word of the modem's that another station chose. It
// comes from a station nothing authenticates, and a terminal obeys what it
// is sent: a carriage return, an erase or an escape sequence in the middle
// of a line can overprint the screen so that the far station's words read
// as the operator's own, or as a line of this program's. Controls (C0, DEL
// and C1), bidirectional and other format characters, which reorder or hide
// what follows them, and bytes that are not UTF-8 each become a dot; a tab
// becomes a space. Everything else is kept as sent.
//
// It is the rule of terminalSafe in cmd/sterna/connect.go, written again
// here because this program shares no code with the modem, and made one
// step stricter: that one stops at the bidirectional controls, this one
// takes every other format character too (the zero-width space, the byte
// order mark, the invisible tags), which can hide text or make two lines
// that differ look the same. The two joiners are let through, U+200C and
// U+200D: Persian and the Indic scripts are spelt with them, and so are
// many emoji.
func safe(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r == '\u200c' || r == '\u200d':
			b.WriteRune(r)
		case r == utf8.RuneError && size == 1,
			unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), unicode.Is(unicode.Cf, r):
			b.WriteByte('.')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// splitLine cuts text into pieces of at most limit octets: at the last space
// before the limit where there is one, and never inside a character. limit
// is at least four, the longest UTF-8 character.
func splitLine(s string, limit int) []string {
	var out []string
	s = strings.TrimSpace(s)
	for len(s) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if sp := strings.LastIndexByte(s[:cut+1], ' '); sp > 0 {
			cut = sp
		}
		out = append(out, strings.TrimSpace(s[:cut]))
		s = strings.TrimSpace(s[cut:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

// upperCall upper-cases the ASCII letters of a callsign and leaves every
// other octet alone, which docs/TNC.md does not spell out for CONNECT but
// which is all a callsign's case can mean: the general Unicode rules would
// turn one identifier into another.
func upperCall(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// sameCall compares two callsigns ignoring the case of ASCII letters.
func sameCall(a, b string) bool { return upperCall(a) == upperCall(b) }

// callsignProblem says what is wrong with a callsign typed after /call, or
// "" when it can be put in a command line. It is not a check that the
// callsign is anybody's: the modem and the licence decide that. It keeps
// the line this program writes one command of three fields: a callsign has
// no space or control character in it (docs/TNC.md, "What a line can
// contain"), and a command line whose last field begins HTTP/ makes the
// modem close the connection (its Conventions).
func callsignProblem(s string) string {
	switch {
	case s == "":
		return "/call needs a callsign, as in: /call N0CALL"
	case !utf8.ValidString(s) || safe(s) != s || strings.ContainsAny(s, " \t"):
		return "/call takes one callsign with no spaces, as in: /call N0CALL"
	case len(s) > 255:
		return "That is too long to be a callsign."
	case strings.HasPrefix(upperCall(s), "HTTP/"):
		return "That is not a callsign this program can call."
	}
	return ""
}
