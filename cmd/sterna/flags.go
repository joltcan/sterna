package main

import (
	"flag"
	"fmt"
	"strings"
)

// summaries holds each command's one-line summary for its -h text. It is
// filled from the command table by init rather than read from the table
// directly, because the table refers to the commands and a command reading
// the table back would be an initialisation cycle.
var summaries = map[string]string{}

func init() {
	for _, c := range commands {
		summaries[c.name] = c.summary
	}
}

// newFlagSet is a subcommand's flag set, whose -h says what the command is
// for before listing its flags. The flag package's own usage line is "Usage
// of devices:" and nothing more, which for a command with no flags was the
// whole of its help.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.Usage = func() {
		w := fs.Output()
		flags := 0
		fs.VisitAll(func(*flag.Flag) { flags++ })
		synopsis := "sterna " + name
		if flags > 0 {
			synopsis += " [flags]"
		}
		fmt.Fprintf(w, "usage: %s\n\n%s\n", synopsis, summaries[name])
		if flags > 0 {
			fmt.Fprintln(w, "\nflags:")
			fs.PrintDefaults()
		}
	}
	return fs
}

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
