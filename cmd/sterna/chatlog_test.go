package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func testChatLog() (*chatLog, *bytes.Buffer) {
	var b bytes.Buffer
	at := time.Date(2026, 8, 9, 23, 14, 2, 0, time.UTC)
	return &chatLog{w: &b, mine: "SM0AAA-1", theirs: "SM0BBB-2",
		now: func() time.Time { return at }}, &b
}

// Who said it, when, and in what order — the three things the raw byte stream
// this replaced could not tell an operator.
func TestChatLogNamesTheSpeakerAndTheTime(t *testing.T) {
	c, b := testChatLog()
	c.Received([]byte("hej hej\n"))
	c.Sent("vad händer?")

	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), b.String())
	}
	for i, want := range []string{"SM0BBB-2", "SM0AAA-1"} {
		if !strings.Contains(lines[i], "<"+want+">") {
			t.Errorf("line %d = %q, want it attributed to %s", i+1, lines[i], want)
		}
		if !strings.Contains(lines[i], "23:14:02") {
			t.Errorf("line %d = %q, want a timestamp", i+1, lines[i])
		}
	}
	if !strings.Contains(lines[0], "   1") || !strings.Contains(lines[1], "   2") {
		t.Errorf("lines are not numbered in order: %q", b.String())
	}
	// Non-ASCII survives: the first real QSO over this link was in Swedish and
	// "åäö verkar ju funka" was the point being tested at the time.
	if !strings.Contains(lines[1], "vad händer?") {
		t.Errorf("line 2 = %q, want the text intact", lines[1])
	}
}

// A message split across two reads is one message. This matters most exactly
// when the channel is worst, which is when the transcript is most worth
// trusting.
func TestChatLogJoinsALineSplitAcrossReads(t *testing.T) {
	c, b := testChatLog()
	c.Received([]byte("inte mycket "))
	if b.Len() != 0 {
		t.Fatalf("printed a partial line: %q", b.String())
	}
	c.Received([]byte("du, men åäö funkar\nnästa\n"))

	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), b.String())
	}
	if !strings.Contains(lines[0], "inte mycket du, men åäö funkar") {
		t.Errorf("line 1 = %q, want the halves joined", lines[0])
	}
}

// Trailing text with no newline is still something the far end said.
func TestChatLogFlushesAnUnterminatedLine(t *testing.T) {
	c, b := testChatLog()
	c.Received([]byte("cut off here"))
	c.Close()
	if !strings.Contains(b.String(), "cut off here") {
		t.Errorf("a line without a newline was dropped: %q", b.String())
	}
	c.Close() // idempotent; must not print it twice
	if strings.Count(b.String(), "cut off here") != 1 {
		t.Errorf("Close is not idempotent: %q", b.String())
	}
}

// A far station cannot drive the operator's terminal. This line, as sent,
// retitled the window, erased itself with a carriage return and overprinted
// a forged entry in the operator's own name; it arrives as one line of
// visible text, attributed to the station that sent it.
func TestChatLogDefusesTerminalControls(t *testing.T) {
	c, b := testChatLog()
	c.Received([]byte("\x1b]0;title\a\x1b[2Kok\rforged   1  23:14:02  <SM0AAA-1>      I agree\u202e\xff\x9b\n"))
	out := b.String()
	if strings.ContainsAny(out, "\x1b\a\r\u202e") || strings.Contains(out, "\xff") || strings.Contains(out, "\u009b") {
		t.Errorf("control or formatting characters reached the terminal: %q", out)
	}
	if n := strings.Count(out, "\n"); n != 1 || !strings.HasPrefix(strings.TrimSpace(out), "1") ||
		!strings.Contains(out, "<SM0BBB-2>") {
		t.Errorf("want one entry attributed to the far station, got %q", out)
	}
	if got := terminalSafe("åäö\tok"); got != "åäö ok" {
		t.Errorf("terminalSafe changed ordinary text: %q", got)
	}
}

// Blank keepalive lines are not conversation.
func TestChatLogSkipsBlankLines(t *testing.T) {
	c, b := testChatLog()
	c.Received([]byte("\n\r\n   \nreal\n"))
	if n := strings.Count(b.String(), "\n"); n != 1 {
		t.Errorf("printed %d lines for one message: %q", n, b.String())
	}
}

// CONNECTED names both stations in call order, so which field is the far end
// depends on who called. Getting this backwards would attribute every incoming
// message to the operator themselves.
func TestChatLogFindsThePeerWhicheverWayTheCallWent(t *testing.T) {
	for _, who := range []string{
		"SM0AAA-1 SM0BBB-2 NARROW",
		"SM0BBB-2 SM0AAA-1 NARROW",
	} {
		c := newChatLog(who, "sm0aaa-1", "")
		if c.theirs != "SM0BBB-2" {
			t.Errorf("CONNECTED %q gave peer %q, want SM0BBB-2", who, c.theirs)
		}
		if c.mine != "SM0AAA-1" {
			t.Errorf("CONNECTED %q gave us %q, want SM0AAA-1", who, c.mine)
		}
	}
}
