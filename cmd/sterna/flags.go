package main

import (
	"flag"
	"fmt"
	"strings"
)

// parseFlags parses a subcommand's flags and refuses anything left over.
//
// No subcommand takes a positional argument, and the flag package stops at
// the first one it meets and leaves everything after it unread, without a
// word. So one stray word used to change a station's configuration silently:
// `sterna run ... stray -monitor` dropped -monitor and came up able to
// transmit, and an unquoted `-in USB PnP Sound Device` — a name `sterna
// devices` prints — lost every flag after "PnP", -ptt and -monitor included.
// It is refused here, by name, before anything is opened.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return nil
	}
	msg := fmt.Sprintf("%s: unexpected argument %q", fs.Name(), fs.Arg(0))
	if rest := fs.Args()[1:]; len(rest) > 0 {
		msg += fmt.Sprintf(", and nothing after it was read (%s)", strings.Join(rest, " "))
	}
	flags := 0
	fs.VisitAll(func(*flag.Flag) { flags++ })
	if flags == 0 {
		return fmt.Errorf("%s. It takes no arguments", msg)
	}
	msg += ". It takes flags only, so a value that contains spaces must be quoted"
	if fs.Lookup("in") != nil {
		msg += `, as in -in "USB PnP Sound Device"`
	}
	return fmt.Errorf("%s", msg)
}
