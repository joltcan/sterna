package tnc

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joltcan/sterna/internal/arq"
)

// silentAir is the least a link layer needs under it: a transmitter that
// accepts every frame and a receiver that hears nothing until it is closed.
type silentAir struct{ frames chan []byte }

func (a *silentAir) Send(context.Context, []byte) error { return nil }
func (a *silentAir) Frames() <-chan []byte              { return a.frames }

// linkBehindHost is a host interface over the real link layer, not the fake
// one every other test here uses: what is under test is what the two do
// together when the link layer stops and the host interface does not.
type linkBehindHost struct {
	srv  *Server
	sess *arq.Session
	air  *silentAir
	logs *logBuffer
	c    net.Conn
	r    *bufio.Reader
}

func newLinkBehindHost(t *testing.T) *linkBehindHost {
	t.Helper()
	air := &silentAir{frames: make(chan []byte)}
	h := newLinkBehindHostOn(t, air)
	h.air = air
	return h
}

// newLinkBehindHostOn is newLinkBehindHost over a transceiver of the test's
// own.
func newLinkBehindHostOn(t *testing.T, air arq.Transceiver) *linkBehindHost {
	t.Helper()
	cfg := arq.DefaultConfig()
	cfg.MyCall = "W1AW"
	sess, err := arq.New(cfg, air)
	if err != nil {
		t.Fatal(err)
	}
	cmdLn, dataLn := holdPortPair(t)
	port := cmdLn.Addr().(*net.TCPAddr).Port
	logs := &logBuffer{}
	srv := New(Config{CommandPort: port, MyCall: "W1AW"}, sess,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	// The server's own context outlives the link layer's: the case is a
	// program that embeds the server and keeps running.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.serve(ctx, cmdLn, dataLn) }()
	c, r := dialCmd(t, port)
	t.Cleanup(func() { c.Close() })
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	return &linkBehindHost{srv: srv, sess: sess, logs: logs, c: c, r: r}
}

func (h *linkBehindHost) disconnectQueued() bool {
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	return h.srv.discQueued
}

const (
	leftToShutdown   = "disconnect left to the link layer's own shutdown"
	disconnectFailed = "disconnect failed"
)

// A DISCONNECT whose link layer has stopped is answered and done with at
// once, on the host interface as well as below it.
//
// The link layer used to hold a request nothing would ever take for its
// whole 120 s. arq has its own test of that (a request of a stopped station
// returns at once); this is the layer above, which is where it was seen: the
// host interface queues one Disconnect at a time, so for those two minutes
// every later DISCONNECT was acknowledged with OK and dropped, and the line
// that finally came out said the disconnect had failed.
//
// Both orders, because they are different paths below: a disconnect already
// queued when the link layer stops, and one asked for afterwards. In both the
// client gets its OK, the queued disconnect is finished within the three
// seconds waitFor allows, it is logged as the link layer's own shutdown and
// not as a failure, the command socket goes on answering, and a second
// DISCONNECT is taken up, which it is not while the first still holds the
// slot.
func TestADisconnectOfAStoppedLinkLayerIsAnsweredAtOnce(t *testing.T) {
	for _, order := range []string{"queued before the stop", "asked for after the stop"} {
		t.Run(order, func(t *testing.T) {
			h := newLinkBehindHost(t)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			stop := func() {
				if err := h.sess.Run(ctx); err != nil {
					t.Errorf("the link layer returned %v on a stop", err)
				}
			}

			if order == "asked for after the stop" {
				stop()
			}
			send(t, h.c, "DISCONNECT")
			expect(t, h.r, "OK")
			if order == "queued before the stop" {
				waitFor(t, h.disconnectQueued, "the disconnect to be queued")
				// Parked on the link layer's request channel, which nothing
				// reads yet. Should the stop win instead, this is the other
				// order, and that one must pass too.
				time.Sleep(20 * time.Millisecond)
				stop()
			}

			// The OK is written before the disconnect is queued, so an empty
			// slot alone can be one that has not been taken yet.
			waitFor(t, func() bool {
				out := h.logs.String()
				return (strings.Contains(out, leftToShutdown) || strings.Contains(out, disconnectFailed)) && !h.disconnectQueued()
			},
				"the queued disconnect to return; the link layer has stopped and nothing is left to take it up")
			out := h.logs.String()
			if !strings.Contains(out, leftToShutdown) {
				t.Errorf("the disconnect was not logged as left to the link layer's shutdown:\n%s", out)
			}
			if strings.Contains(out, disconnectFailed) {
				t.Errorf("a stop was logged as a failed disconnect:\n%s", out)
			}

			// The host connection is still served, and the slot is free.
			send(t, h.c, "DISCONNECT")
			expect(t, h.r, "OK")
			waitFor(t, func() bool { return strings.Count(h.logs.String(), leftToShutdown) == 2 },
				"a second DISCONNECT to be taken up and answered as the first was")
			send(t, h.c, "VERSION")
			if line := readLineOf(t, h.r); !strings.HasPrefix(line, "VERSION ") {
				t.Errorf("VERSION after the link layer stopped answered %q", line)
			}
		})
	}
}

// A link layer that ended because its receiver failed answers as promptly,
// and the host interface logs that one as a failure: nothing below is ending
// the session, which is what the quiet line claims.
func TestADisconnectAfterTheReceiverFailedIsLoggedAsAFailureAtOnce(t *testing.T) {
	h := newLinkBehindHost(t)
	close(h.air.frames) // the sound card has gone
	if err := h.sess.Run(context.Background()); err == nil {
		t.Fatal("the link layer returned nil with its receiver gone")
	}

	send(t, h.c, "DISCONNECT")
	expect(t, h.r, "OK")
	waitFor(t, func() bool { return strings.Contains(h.logs.String(), disconnectFailed) },
		"the disconnect to be reported; the link layer has stopped and nothing is left to take it up")
	waitFor(t, func() bool { return !h.disconnectQueued() }, "the disconnect slot to be freed")
	out := h.logs.String()
	if !strings.Contains(out, "receiver stopped") {
		t.Errorf("the failure does not name what the link layer ended on:\n%s", out)
	}
	if strings.Contains(out, leftToShutdown) {
		t.Errorf("a receiver failure was logged as the link layer's own shutdown, which ends a "+
			"session properly; this exit does not:\n%s", out)
	}
	send(t, h.c, "VERSION")
	if line := readLineOf(t, h.r); !strings.HasPrefix(line, "VERSION ") {
		t.Errorf("VERSION after the receiver failed answered %q", line)
	}
}

// readLineOf reads one reply, skipping the unsolicited lines a real link
// layer's state changes may put ahead of it.
func readLineOf(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			t.Fatalf("reading a reply: %v", err)
		}
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "VERSION ") || line == "WRONG" {
			return line
		}
	}
}
