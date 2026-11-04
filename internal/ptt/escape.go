package ptt

import "fmt"

// EscapeCommFunction codes, from winbase.h.
const (
	setRTS = 3 // SETRTS
	clrRTS = 4 // CLRRTS
	setDTR = 5 // SETDTR
	clrDTR = 6 // CLRDTR
)

// escapeSequences gives the Windows serial backend its line changes for one
// mode: the codes that key the radio and the codes that return both lines
// low, each in the order they must run.
//
// The order matters only on Windows. A Unix TIOCMBIC changes both lines in one
// call, but EscapeCommFunction changes one line per call, so every sequence
// passes through intermediate states the radio can see. Keying clears the
// line that must be low before raising the one that must be high. Idling
// releases the line that keys the radio first, so the first call unkeys it
// whatever state the lines were in: for an AIOC's composite "DTR=1 and RTS=0",
// clearing RTS first would pass through exactly that keyed state from
// DTR=1/RTS=1.
//
// This is kept free of build tags so the ordering is tested on every
// platform, not just the one it matters on.
func escapeSequences(mode string) (keyOps, idleOps []uintptr, err error) {
	switch mode {
	case "rts":
		return []uintptr{setRTS}, []uintptr{clrRTS, clrDTR}, nil
	case "dtr":
		return []uintptr{setDTR}, []uintptr{clrDTR, clrRTS}, nil
	case "dtr-rts":
		return []uintptr{clrRTS, setDTR}, []uintptr{clrDTR, clrRTS}, nil
	default:
		return nil, nil, fmt.Errorf("ptt: serial mode must be rts, dtr or dtr-rts, got %q", mode)
	}
}
