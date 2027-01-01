package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// standIn is a modem's two sockets and nothing behind them: it accepts one
// client on each and hands the connections to the test.
func standIn(t *testing.T) (port int, cmd, data chan net.Conn) {
	t.Helper()
	cl, dl, port := freePair(t)
	t.Cleanup(func() { cl.Close(); dl.Close() })
	cmd, data = make(chan net.Conn, 1), make(chan net.Conn, 1)
	for l, to := range map[net.Listener]chan net.Conn{cl: cmd, dl: data} {
		go func() {
			if c, err := l.Accept(); err == nil {
				to <- c
			}
		}()
	}
	return port, cmd, data
}

func accepted(t *testing.T, from chan net.Conn) net.Conn {
	t.Helper()
	select {
	case c := <-from:
		t.Cleanup(func() { c.Close() })
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("the program never connected")
		return nil
	}
}

func returned(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the program did not end")
		return nil
	}
}

// What the program writes to the command socket is lines ended by one
// carriage return and never a line feed as well: a stray line feed becomes
// the first byte of the next command (docs/TNC.md, Conventions). And when
// the operator's input ends with nothing going on, the program leaves.
func TestCommandsEndWithOneCarriageReturn(t *testing.T) {
	port, cmds, datas := standIn(t)
	in, typist := io.Pipe()
	done := make(chan error, 1)
	var screen bytes.Buffer
	go func() { done <- run("127.0.0.1", port, in, &screen) }()
	cmd := accepted(t, cmds)
	accepted(t, datas)

	if _, err := io.WriteString(cmd, "OK\rOK\r"); err != nil {
		t.Fatal(err)
	}
	want := "CHAT ON\rDATAGRAM ON\rHEARD\r"
	if _, err := io.WriteString(typist, "/heard\n"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	_ = cmd.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(cmd, got); err != nil {
		t.Fatalf("read %q from the program: %v", got, err)
	}
	if string(got) != want {
		t.Errorf("the program wrote %q, want %q", got, want)
	}
	typist.Close()
	if err := returned(t, done); err != nil {
		t.Errorf("the end of the input with nothing going on: %v, want the program to leave quietly", err)
	}
	// Nothing more was written on the way out.
	_ = cmd.SetReadDeadline(time.Now().Add(10 * time.Second))
	if rest, _ := io.ReadAll(cmd); len(rest) != 0 {
		t.Errorf("the program wrote %q as it left", rest)
	}
}

// A modem that goes, or that closes this program's connection because
// another program took the port over, ends the program with a reason. So
// does losing the data socket: without it nothing received can be shown.
func TestTheProgramEndsWhenTheModemGoes(t *testing.T) {
	for name, tc := range map[string]struct {
		closeData bool
		want      error
	}{
		"the command socket": {false, errModemLost},
		"the data socket":    {true, errDataLost},
	} {
		port, cmds, datas := standIn(t)
		in, typist := io.Pipe()
		defer typist.Close()
		done := make(chan error, 1)
		go func() { done <- run("127.0.0.1", port, in, io.Discard) }()
		cmd, data := accepted(t, cmds), accepted(t, datas)
		if tc.closeData {
			data.Close()
		} else {
			cmd.Close()
		}
		if err := returned(t, done); !errors.Is(err, tc.want) {
			t.Errorf("%s closed: the program ended with %v, want %v", name, err, tc.want)
		}
	}
}

// The modem going with a line on its way: the line gets its mark on the
// screen before the program ends.
func TestALineOnItsWayAsTheModemGoesIsMarked(t *testing.T) {
	port, cmds, datas := standIn(t)
	in, typist := io.Pipe()
	defer typist.Close()
	done := make(chan error, 1)
	var screen bytes.Buffer
	go func() { done <- run("127.0.0.1", port, in, &screen) }()
	cmd, data := accepted(t, cmds), accepted(t, datas)
	if _, err := io.WriteString(cmd, "OK\rOK\rCONNECTED BIRCH ALDER NARROW\r"); err != nil {
		t.Fatal(err)
	}
	want := "CHAT ON\rDATAGRAM ON\r"
	got := make([]byte, len(want))
	_ = cmd.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(cmd, got); err != nil {
		t.Fatal(err)
	}
	// A line typed before CONNECTED is read is refused, not written, so it
	// is typed until one arrives.
	arrived := make(chan struct{})
	go func() {
		buf := make([]byte, 1)
		if _, err := data.Read(buf); err == nil {
			close(arrived)
		}
	}()
	for waiting := true; waiting; {
		if _, err := io.WriteString(typist, "meet at nine\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-arrived:
			waiting = false
		case <-time.After(10 * time.Millisecond):
		}
	}
	cmd.Close()
	if err := returned(t, done); !errors.Is(err, errModemLost) {
		t.Errorf("ended with %v", err)
	}
	if !strings.Contains(screen.String(), "> meet at nine  (NOT confirmed: this program ended first.") {
		t.Errorf("the line has no mark:\n%s", screen.String())
	}
}

func TestNoModemIsSaidInWords(t *testing.T) {
	cl, dl, port := freePair(t)
	cl.Close()
	dl.Close()
	err := run("127.0.0.1", port, strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "start 'sterna run' first") {
		t.Errorf("with nothing listening the program said %v", err)
	}
}
