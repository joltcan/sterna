package main

import (
	"bufio"
	"fmt"
	"strings"
	"testing"
	"time"
)

// scriptedModem accepts one client on both ports and answers each command
// with what answer returns for its verb: OK, WRONG, or OK followed by any
// notifications. It stays up until the test ends.
func scriptedModem(t *testing.T, answer func(verb string) []string) int {
	t.Helper()
	cmdLn, dataLn, port := stubTNC(t)
	t.Cleanup(func() { cmdLn.Close(); dataLn.Close() })
	go func() {
		cmd, err := cmdLn.Accept()
		if err != nil {
			return
		}
		defer cmd.Close()
		data, err := dataLn.Accept()
		if err != nil {
			return
		}
		defer data.Close()
		rd := bufio.NewReader(cmd)
		for {
			line, err := rd.ReadString('\r')
			if err != nil {
				return
			}
			verb, _, _ := strings.Cut(strings.TrimSpace(line), " ")
			for _, out := range answer(strings.ToUpper(verb)) {
				fmt.Fprintf(cmd, "%s\r", out)
			}
		}
	}()
	return port
}

// connectWithin runs the client and fails the test if it is still running
// after the deadline: every case here is one that used to hang.
func connectWithin(t *testing.T, d time.Duration, args ...string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmdConnect(args) }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		t.Fatalf("connect %s still running after %s", strings.Join(args, " "), d)
		return nil
	}
}

// A refusal stops the client and says what was refused. It used to be
// ignored: a refused LISTEN ON, which a -monitor station answers, left the
// client printing "Listening" and waiting for ever, and a refused CONNECT
// waited out the whole of -wait, five minutes by default.
func TestConnectStopsWhenTheModemRefuses(t *testing.T) {
	for _, c := range []struct {
		name    string
		refuse  string
		calling bool
	}{
		{"a refused callsign", "MYCALL", false},
		{"a refused LISTEN ON", "LISTEN", false},
		{"a refused CONNECT", "CONNECT", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			port := scriptedModem(t, func(verb string) []string {
				if verb == c.refuse {
					return []string{"WRONG"}
				}
				return []string{"OK"}
			})
			args := []string{"-host", "127.0.0.1", "-port", fmt.Sprint(port), "-mycall", "N0CALL"}
			if c.calling {
				args = append(args, "-target", "N0XYZ")
			}
			err := connectWithin(t, 10*time.Second, args...)
			if err == nil || !strings.Contains(err.Error(), "refused "+c.refuse) {
				t.Errorf("got %v, want an error saying the modem refused %s", err, c.refuse)
			}
		})
	}
}

// A call that never opens says what the caller cannot see from where it is:
// a station on another profile cannot hear the call at all.
func TestAnUnopenedCallNamesTheProfile(t *testing.T) {
	port := scriptedModem(t, func(verb string) []string {
		if verb == "CONNECT" {
			// The shape of a call that went unanswered: accepted, then over.
			return []string{"OK", "DISCONNECTED"}
		}
		return []string{"OK"}
	})
	err := connectWithin(t, 10*time.Second,
		"-host", "127.0.0.1", "-port", fmt.Sprint(port), "-mycall", "N0CALL", "-target", "N0XYZ")
	if err == nil || !strings.Contains(err.Error(), "-profile") || !strings.Contains(err.Error(), "N0XYZ") {
		t.Errorf("got %v, want it to name the station called and the profile check", err)
	}
}
