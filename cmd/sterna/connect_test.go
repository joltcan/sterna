package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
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

// bufferReport is one BUFFER line from a stub modem: the value, and how long
// after the whole file reached its data socket the line is sent.
type bufferReport struct {
	after time.Duration
	value int
}

// sendingModem is a stub modem for one `connect -send` of size bytes. It
// answers CONNECT with a session, and once the whole file is on its data
// socket it sends reports, each timed from that moment. hungUpEarly says
// whether DISCONNECT arrived before the last of them went out, which on a
// modem discards whatever was still queued.
//
// The idle BUFFER 0 goes out ahead of CONNECTED, as sterna's own does: it
// tells a new client its figure within half a second, long before a call can
// be answered. The client reads that zero before it writes a byte, so a wait
// that took it for the transfer's would report no time at all.
func sendingModem(t *testing.T, size int, reports []bufferReport) (port int, hungUpEarly func() bool) {
	t.Helper()
	cmdLn, dataLn, port := stubTNC(t)
	t.Cleanup(func() { cmdLn.Close(); dataLn.Close() })
	var reported, early atomic.Bool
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
		go func() {
			if _, err := io.ReadFull(data, make([]byte, size)); err != nil {
				return
			}
			arrived := time.Now()
			for i, r := range reports {
				time.Sleep(time.Until(arrived.Add(r.after)))
				// Marked before the line is written: the client hangs up
				// on reading the last one, and that is not early.
				reported.Store(i == len(reports)-1)
				fmt.Fprintf(cmd, "BUFFER %d\r", r.value)
			}
		}()
		rd := bufio.NewReader(cmd)
		for {
			line, err := rd.ReadString('\r')
			if err != nil {
				return
			}
			verb, _, _ := strings.Cut(strings.ToUpper(strings.TrimSpace(line)), " ")
			switch verb {
			case "CONNECT":
				fmt.Fprint(cmd, "OK\rBUFFER 0\rCONNECTED N0CALL N0XYZ\r")
			case "DISCONNECT":
				if !reported.Load() {
					early.Store(true)
				}
				fmt.Fprint(cmd, "OK\rDISCONNECTED\r")
			default:
				fmt.Fprint(cmd, "OK\r")
			}
		}
	}()
	return port, early.Load
}

// printed runs fn and returns what it wrote to standard output, which is
// where connect reports a transfer. The swap is of a global, and safe only
// because no test in this package runs in parallel.
func printed(t *testing.T, fn func()) (out string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- string(b)
	}()
	saved := os.Stdout
	os.Stdout = w
	defer func() {
		os.Stdout = saved
		_ = w.Close()
		out = <-read
		_ = r.Close()
		if t.Failed() {
			t.Logf("standard output:\n%s", out)
		}
	}()
	fn()
	return out
}

// sendPrinted sends a file of size bytes through the modem on port and
// returns what the client printed.
func sendPrinted(t *testing.T, port, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "report.bin")
	if err := os.WriteFile(path, bytes.Repeat([]byte{'s'}, size), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	out := printed(t, func() {
		err = connectWithin(t, 20*time.Second, "-host", "127.0.0.1", "-port", fmt.Sprint(port),
			"-mycall", "N0CALL", "-target", "N0XYZ", "-send", path)
	})
	if err != nil {
		t.Fatalf("connect -send: %v\n%s", err, out)
	}
	return out
}

// sentLine is the line that ends a send, with its time to a tenth of a
// second: the tenth is always printed, which is what tells it from the whole
// seconds the polled wait reported.
var sentLine = regexp.MustCompile(`(?m)^Sent (\d+) bytes in (\d+\.\d)s \(\d+ bytes/s\)\. Hanging up\.$`)

// reportedSeconds reads the transfer time off what a send printed.
func reportedSeconds(t *testing.T, out string, size int) float64 {
	t.Helper()
	m := sentLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no line reporting the transfer and its time to a tenth of a second:\n%s", out)
	}
	if m[1] != strconv.Itoa(size) {
		t.Errorf("reported %s bytes sent, want %d:\n%s", m[1], size, out)
	}
	secs, err := strconv.ParseFloat(m[2], 64)
	if err != nil {
		t.Fatal(err)
	}
	return secs
}

// The time a send reports is the time the far end took to acknowledge it. It
// was not: the wait for BUFFER 0 looked only when a 3-second ticker fired, so
// every reported time was rounded up to a multiple of 3 s. Measured over the
// air on 2026-11-13: a 2000-byte transfer the modem's log put at 6.2 s was
// reported as "9s (222 bytes/s)", where 2000 bytes in 6.2 s is 323. Here the
// modem reports the last byte acknowledged 1.2 s after it has the file, which
// the polled wait reported as 3 s.
func TestSendReportsTheTimeTheLastByteWasAcknowledged(t *testing.T) {
	const size = 2000
	port, _ := sendingModem(t, size, []bufferReport{
		{300 * time.Millisecond, size},
		{1200 * time.Millisecond, 0},
	})
	out := sendPrinted(t, port, size)
	if secs := reportedSeconds(t, out, size); secs >= 2 {
		t.Errorf("reported %.1f s for a transfer acknowledged 1.2 s after it was written: "+
			"the clock is not stopping on the BUFFER 0 notification\n%s", secs, out)
	}
}

// A BUFFER that is not zero is progress, not the end. The wait wakes on every
// notification now, and has to go back to waiting on all but the last: ending
// on the first would report a time with bytes still unacknowledged and then
// hang up on them, which is the loss waitDrained exists to prevent. The
// progress line still comes from the 3-second ticker, and says what was
// outstanding when it fired.
func TestSendClockRunsThroughABufferThatIsNotZero(t *testing.T) {
	const size = 2000
	const acknowledged = 4 * time.Second
	port, hungUpEarly := sendingModem(t, size, []bufferReport{
		{300 * time.Millisecond, size},
		{time.Second, 1000},
		{acknowledged, 0},
	})
	out := sendPrinted(t, port, size)
	if secs := reportedSeconds(t, out, size); secs < acknowledged.Seconds() {
		t.Errorf("reported %.1f s, and the last byte was acknowledged %v after the file was "+
			"written: the clock stopped before the BUFFER 0 that ends the transfer\n%s",
			secs, acknowledged, out)
	}
	if hungUpEarly() {
		t.Errorf("DISCONNECT was sent with bytes still unacknowledged\n%s", out)
	}
	if want := "  1000 bytes still unacknowledged\n"; !strings.Contains(out, want) {
		t.Errorf("no progress line %q from the 3-second tick:\n%s", want, out)
	}
}

// A send the modem never acknowledged a byte of is not reported as sent. On
// 2026-12-09 a VARA FM session connected, carried nothing, and was dropped by
// the modem's own timeout 157 minutes later without one BUFFER line; the
// client printed "Sent 2000 bytes in 9465.9s (0 bytes/s)" while the other
// station had 0 bytes. The stub here drops the session as soon as the file is
// on its data socket, and reports nothing about it.
func TestSendFailsWhenTheSessionDropsWithNothingAcknowledged(t *testing.T) {
	const size = 2000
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
		go func() {
			if _, err := io.ReadFull(data, make([]byte, size)); err != nil {
				return
			}
			fmt.Fprint(cmd, "DISCONNECTED\r")
		}()
		rd := bufio.NewReader(cmd)
		for {
			line, err := rd.ReadString('\r')
			if err != nil {
				return
			}
			verb, _, _ := strings.Cut(strings.ToUpper(strings.TrimSpace(line)), " ")
			if verb == "CONNECT" {
				fmt.Fprint(cmd, "OK\rBUFFER 0\rCONNECTED N0CALL N0XYZ\r")
				continue
			}
			fmt.Fprint(cmd, "OK\r")
		}
	}()

	path := filepath.Join(t.TempDir(), "dropped.bin")
	if err := os.WriteFile(path, bytes.Repeat([]byte{'d'}, size), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	out := printed(t, func() {
		err = connectWithin(t, 20*time.Second, "-host", "127.0.0.1", "-port", fmt.Sprint(port),
			"-mycall", "N0CALL", "-target", "N0XYZ", "-send", path)
	})
	if sentLine.MatchString(out) {
		t.Errorf("reported as sent a file the modem never acknowledged a byte of:\n%s", out)
	}
	if want := fmt.Sprintf("any of the %d bytes", size); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want an error saying the session dropped before %s were acknowledged", err, want)
	}
}

// A session that drops ends the wait, and whether that is a failure depends
// on what was outstanding: bytes the far end never acknowledged are lost, and
// the caller is told. Until then the wait holds, on a BUFFER that is not zero
// and on a zero from before the caller's snapshot alike. The second is the
// modem's idle report, which says nothing about what has been written since.
//
// Bytes written with no report at all since the snapshot are outstanding too:
// the modem never said it had them. Only a wait with nothing written, the end
// of a chat in which nothing was typed, ends clean on a drop like that.
func TestWaitDrainedEndsWithTheSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wrote   int64 // what the caller wrote after the snapshot
		pending int64 // what BUFFER reports after the snapshot; 0 for no report
		want    string
	}{
		{"with bytes unacknowledged", 1000, 700, "700 bytes unacknowledged"},
		{"with bytes written and nothing reported since the snapshot", 2000, 0,
			"before the modem reported any of the 2000 bytes"},
		{"with nothing written or reported since the snapshot", 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &tncClient{disconnected: make(chan struct{})}
			c.noteBuffer(0)
			before := c.bufSeq.Load()
			if tc.pending > 0 {
				c.noteBuffer(tc.pending)
			}
			done := make(chan error, 1)
			go func() { done <- c.waitDrained(before, tc.wrote, false) }()
			select {
			case err := <-done:
				t.Fatalf("returned %v with the session up and no BUFFER 0 since the snapshot", err)
			case <-time.After(100 * time.Millisecond):
			}
			c.finish()
			select {
			case err := <-done:
				switch {
				case tc.want == "" && err != nil:
					t.Errorf("got %v, want no error: nothing was outstanding", err)
				case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
					t.Errorf("got %v, want an error saying %q", err, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting 5 s after the session ended")
			}
		})
	}
}

// A wait asked to be quiet prints nothing. The end of a chat's typing waits
// that way (readTyping): standard output there is the conversation, and a
// "bytes still unacknowledged" line would land in it as one more of its
// lines. The 3-second ticker is the only thing in the wait that prints, so
// the quiet wait is held across one tick with bytes outstanding.
//
// A second wait runs beside it with progress on and another count
// outstanding. Its line is what says a tick was crossed: without it, a wait
// that ended short of its tick would pass here for having had no chance to
// print.
func TestWaitDrainedPrintsNothingWithProgressOff(t *testing.T) {
	waiting := func(outstanding int64, progress bool) (*tncClient, chan error) {
		c := &tncClient{disconnected: make(chan struct{})}
		c.noteBuffer(0)
		before := c.bufSeq.Load()
		c.noteBuffer(outstanding)
		done := make(chan error, 1)
		go func() { done <- c.waitDrained(before, outstanding, progress) }()
		return c, done
	}
	out := printed(t, func() {
		quiet, quietDone := waiting(321, false)
		loud, loudDone := waiting(654, true)
		time.Sleep(3*time.Second + 500*time.Millisecond)
		quiet.noteBuffer(0)
		loud.noteBuffer(0)
		for _, done := range []chan error{quietDone, loudDone} {
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("got %v from a wait that ended on BUFFER 0", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting 5 s after BUFFER 0")
			}
		}
	})
	const tick = "  654 bytes still unacknowledged\n"
	switch {
	case strings.Contains(out, "321"):
		t.Errorf("the wait with progress off printed what it had outstanding: %q", out)
	case out != tick:
		t.Errorf("printed %q, want only %q from the wait with progress on: "+
			"without that line no tick is known to have been crossed", out, tick)
	}
}
