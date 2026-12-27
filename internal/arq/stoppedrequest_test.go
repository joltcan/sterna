package arq

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A request made of a station whose run loop has stopped is answered at once,
// and as a stop rather than a failure.
//
// Nothing takes a request once Run has returned, and the request used to wait
// out its whole 120 s before saying so. The host interface queues a
// Disconnect as its client goes, which at shutdown is the moment the run loop
// stops too: when the loop won that race the Disconnect sat for two minutes
// and was then logged as a failed disconnect, long after the session had been
// ended properly by the loop's own shutdown. Only a program that embeds the
// server and keeps running saw the line, and it read as a fault.
//
// The error wraps context.Canceled, which is what the same request gets when
// the loop takes it up after the cancellation, so a requester tells the two
// apart from a real failure the same way.
func TestARequestOfAStoppedStationReturnsAtOnce(t *testing.T) {
	requests := map[string]func(*Session) error{
		"disconnect": func(s *Session) error { return s.Disconnect() },
		"abort":      func(s *Session) error { return s.Abort() },
		"send":       func(s *Session) error { return s.Send([]byte("x")) },
		"cq":         func(s *Session) error { return s.SendCQ("W") },
		"connect":    func(s *Session) error { return s.Connect("N0CALL") },
		"probe": func(s *Session) error {
			_, err := s.Probe("N0CALL")
			return err
		},
	}
	for _, order := range []string{"queued before the stop", "made after the stop"} {
		for name, request := range requests {
			t.Run(name+" "+order, func(t *testing.T) {
				ea, _, _ := newPair()
				cfg := DefaultConfig()
				cfg.MyCall = "W1AW"
				s, err := New(cfg, ea)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				run := func() {
					if err := s.Run(ctx); err != nil {
						t.Errorf("Run returned %v on a stop", err)
					}
				}

				got := make(chan error, 1)
				if order == "made after the stop" {
					run()
					go func() { got <- request(s) }()
				} else {
					go func() { got <- request(s) }()
					time.Sleep(20 * time.Millisecond) // parked on the request channel
					run()
				}
				select {
				case err := <-got:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("the request returned %v, want an error that is context.Canceled: "+
							"the station stopped, which is not a failure of the request", err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("the request was still waiting 3 s after the run loop had stopped; " +
						"nothing is left to take it up")
				}
			})
		}
	}
}
