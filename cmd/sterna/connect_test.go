package main

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The deadlock this reproduces was found on the bench: a listening
// `connect -recv` whose modem went away mid-evening printed "Session ended.
// 0 bytes received." and then died with "all goroutines are asleep". The
// command reader is the sole writer of every channel the main loop waits
// on, so its exit — the command socket closing — must end the client, not
// re-arm it. A fixed client returns an error promptly; a broken one parks
// forever on channels nobody holds, which this test converts into a
// failure by deadline rather than by runtime panic (other test goroutines
// keep the deadlock detector quiet here).

// stubTNC listens on two consecutive ports, command and data, the way the
// dialect requires. Finding a free consecutive pair is retried because the
// second port is not ours to reserve in advance.
func stubTNC(t *testing.T) (cmdLn, dataLn net.Listener, port int) {
	t.Helper()
	for attempt := 0; attempt < 20; attempt++ {
		c, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := c.Addr().(*net.TCPAddr).Port
		d, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p+1))
		if err != nil {
			c.Close()
			continue
		}
		return c, d, p
	}
	t.Fatal("no consecutive port pair found in 20 attempts")
	return nil, nil, 0
}

// A listening receiver's second session must arrive complete. It did not:
// every session spawned its own data-socket reader which never exited, so
// the leaked reader from session N consumed the first read of session N+1
// and wrote it into a closed file. Measured on the bench ladder: sessions
// two through nine each landed exactly one read-chunk short, and the ninth
// file hashed wrong by its missing first 204 bytes.
func TestSecondSessionReceivesItsFirstBytes(t *testing.T) {
	cmdLn, dataLn, port := stubTNC(t)
	defer cmdLn.Close()
	defer dataLn.Close()

	recv := filepath.Join(t.TempDir(), "got.bin")
	part1 := bytes.Repeat([]byte{'A'}, 300)
	part2 := bytes.Repeat([]byte{'B'}, 200)

	go func() {
		cmd, err := cmdLn.Accept()
		if err != nil {
			return
		}
		data, err := dataLn.Accept()
		if err != nil {
			cmd.Close()
			return
		}
		rd := bufio.NewReader(cmd)
		listens := 0
		for listens < 2 {
			line, err := rd.ReadString('\r')
			if err != nil {
				return
			}
			fmt.Fprintf(cmd, "OK\r") // a modem answers every command
			if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "LISTEN") {
				continue
			}
			listens++
			fmt.Fprintf(cmd, "CONNECTED TESTA TESTB\r")
			if listens == 1 {
				// Session one: a little traffic, then a clean end.
				data.Write([]byte("session-one\n"))
				time.Sleep(50 * time.Millisecond)
				fmt.Fprintf(cmd, "DISCONNECTED\r")
			} else {
				// Session two: the payload under test, split across two
				// writes so a stolen first read is visible as missing bytes.
				data.Write(part1)
				time.Sleep(80 * time.Millisecond)
				data.Write(part2)
				time.Sleep(80 * time.Millisecond)
				fmt.Fprintf(cmd, "DISCONNECTED\r")
			}
		}
		time.Sleep(100 * time.Millisecond)
		data.Close()
		cmd.Close()
	}()

	done := make(chan error, 1)
	go func() {
		done <- cmdConnect([]string{
			"-host", "127.0.0.1", "-port", fmt.Sprint(port),
			"-mycall", "TESTB", "-recv", recv,
		})
	}()
	select {
	case <-done: // ends with the lost-modem error once the stub hangs up
	case <-time.After(10 * time.Second):
		t.Fatal("client still running 10 s after the modem closed")
	}

	// The second session writes beside the first, never over it.
	got, err := os.ReadFile(recv + ".2")
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]byte(nil), part1...), part2...)
	if !bytes.Equal(got, want) {
		t.Fatalf("second session's file holds %d bytes, want %d — the first read was stolen by the previous session's reader", len(got), len(want))
	}
	if first, err := os.ReadFile(recv); err != nil || string(first) != "session-one\n" {
		t.Errorf("the first session's file holds %q (%v); the next caller overwrote it", first, err)
	}
}

// A later session never truncates anything already on disk: not the file an
// earlier session wrote, and not a numbered file left by an earlier run.
func TestLaterSessionsNeverOverwriteAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "incoming.bin")
	if err := os.WriteFile(path+".2", []byte("yesterday"), 0o600); err != nil {
		t.Fatal(err)
	}
	var c tncClient
	var names []string
	for i := 0; i < 3; i++ {
		f, name, err := c.recvFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(f, "session %d", i+1)
		f.Close()
		names = append(names, name)
	}
	if want := []string{path, path + ".3", path + ".4"}; strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("sessions wrote %v, want %v", names, want)
	}
	if old, _ := os.ReadFile(path + ".2"); string(old) != "yesterday" {
		t.Errorf("a file already on disk was overwritten: it now holds %q", old)
	}
}

func TestListenerExitsWhenTheModemConnectionDies(t *testing.T) {
	cmdLn, dataLn, port := stubTNC(t)
	defer cmdLn.Close()
	defer dataLn.Close()

	recv := filepath.Join(t.TempDir(), "got.bin")

	// The modem's half: accept both sockets, see the client arm itself,
	// grant it a session, and then vanish without a DISCONNECTED — the
	// shape of a station process dying or a laptop dropping off the LAN.
	go func() {
		cmd, err := cmdLn.Accept()
		if err != nil {
			return
		}
		data, err := dataLn.Accept()
		if err != nil {
			cmd.Close()
			return
		}
		rd := bufio.NewReader(cmd)
		for {
			line, err := rd.ReadString('\r')
			if err != nil {
				break
			}
			fmt.Fprintf(cmd, "OK\r") // a modem answers every command
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "LISTEN") {
				fmt.Fprintf(cmd, "CONNECTED TESTA TESTB\r")
				break
			}
		}
		// Deliver nothing: the bench case was exactly a session that ended
		// with zero bytes received. Then take the modem away.
		time.Sleep(100 * time.Millisecond)
		data.Close()
		cmd.Close()
	}()

	done := make(chan error, 1)
	go func() {
		done <- cmdConnect([]string{
			"-host", "127.0.0.1", "-port", fmt.Sprint(port),
			"-mycall", "TESTB", "-recv", recv,
		})
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a listener whose modem vanished returned success; want an error naming the lost connection")
		}
		if !strings.Contains(err.Error(), "modem") {
			t.Fatalf("error = %q; want it to say the modem connection was lost", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("connect -recv is still waiting 10 s after the modem connection died — the listener deadlock is back")
	}

	if _, err := os.Stat(recv); err != nil {
		t.Fatalf("the receive file was never created: %v", err)
	}
}
