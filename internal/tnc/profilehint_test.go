package tnc

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// unansweredSession fails every call as an unanswered one does.
type unansweredSession struct{ *fakeSession }

func (u unansweredSession) ConnectContext(ctx context.Context, dst string, via ...string) error {
	_ = u.fakeSession.ConnectContext(ctx, dst, via...)
	return errors.New("arq: " + dst + " did not answer after 6 attempts")
}

// Two stations on different carrier profiles is the commonest dead link a
// newcomer builds, and the calling station is the one that gets no hint: the
// far end never hears the call. The failed call's log line names this
// station's profile and says to check the far one's.
func TestAFailedCallNamesThisStationsProfile(t *testing.T) {
	sess := unansweredSession{newFakeSession()}
	logs := &logBuffer{}
	port := startServer(t, sess, func(c *Config) { c.Profile = "anyradio" }, func(srv *Server) {
		srv.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})
	c, r := dialCmd(t, port)
	defer c.Close()
	send(t, c, "MYCALL N0CALL")
	expect(t, r, "OK")
	send(t, c, "CONNECT N0CALL N0DST")
	expect(t, r, "OK")
	expect(t, r, "DISCONNECTED")

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(logs.String(), `msg="connect failed"`) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	line := logs.String()
	for _, want := range []string{`msg="connect failed"`, "profile=anyradio", "same -profile"} {
		if !strings.Contains(line, want) {
			t.Errorf("the failed call's log lacks %q:\n%s", want, line)
		}
	}
}
