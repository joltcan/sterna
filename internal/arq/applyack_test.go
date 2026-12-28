package arq

import (
	"fmt"
	"testing"

	"github.com/joltcan/sterna/wire"
)

// applyAck is where a reply from the far end becomes "these frames arrived",
// and the only test of its arithmetic was whole transfers that went wrong
// some other way when it did: the selective-reject bitmap's bounds were held
// by three rate-control tests timing out. Asked directly here, frame by
// frame. A bit is a claim about one sequence number, and it confirms a frame
// only if that number is one of this message's, was sent, and lies at or
// below the poll the reply is read against (SPEC §30.5.5); a bitmap that is
// longer than the group, starts below the message, or reaches past it must
// confirm nothing else and must not index outside the message doing it.
func TestApplyAckConfirmsExactlyWhatAReplyCovers(t *testing.T) {
	const y, n = true, false
	for _, c := range []struct {
		name        string
		first, poll uint16 // the message's first frame; the poll the reply answers
		sent        uint16 // the highest sequence number on the air
		frames      int    // frames in the message
		reply       wire.Frame
		want        []bool
	}{
		{"an ACK of the frame before the message", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 9}, []bool{n, n, n, n}},
		{"an ACK from well before the message", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 7}, []bool{n, n, n, n}},
		{"an ACK part of the way", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 11}, []bool{y, y, n, n}},
		{"an ACK of the poll", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 13}, []bool{y, y, y, y}},
		{"an ACK one past what was sent", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 14}, []bool{n, n, n, n}},
		{"an ACK of the group, with more of the message unsent", 10, 11, 11, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 11}, []bool{y, y, n, n}},

		{"a SREJ naming two holes", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 9, Payload: []byte{0b0101}}, []bool{n, y, n, y}},
		{"a SREJ with no bitmap is its Ack and no more", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 11}, []bool{y, y, n, n}},
		// Pad bits read clear, and clear means received: they are not
		// read past the poll, or a short group's reply would confirm the
		// rest of the message before it was sent.
		{"a SREJ whose pad bits reach past the poll", 10, 11, 11, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 9, Payload: []byte{0b01}}, []bool{n, y, n, n}},
		{"a SREJ with thirty-two clear bits for a four-frame group", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 9, Payload: make([]byte, 4)}, []bool{y, y, y, y}},
		{"the same with only two frames sent", 10, 11, 11, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 9, Payload: make([]byte, 4)}, []bool{y, y, n, n}},
		// Bits for sequence numbers below the message: an earlier
		// message's frames, confirmed long ago. Nothing here to mark.
		{"a SREJ that starts three frames below the message", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 6, Payload: []byte{0b0100_0000}}, []bool{y, y, y, n}},
		{"a SREJ wholly below the message", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 1, Payload: []byte{0}}, []bool{n, n, n, n}},
		// And for numbers above it: the poll belongs to a later part of
		// the sequence space than the slice being marked.
		{"a SREJ read against a poll above the message's last frame", 10, 15, 15, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 11, Payload: []byte{0b0010}}, []bool{y, y, y, n}},
		{"a SREJ whose Ack is above the poll confirms by its Ack alone", 10, 11, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 12, Payload: []byte{0}}, []bool{y, y, y, n}},
		{"a SREJ one past what was sent", 10, 13, 13, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 14, Payload: []byte{0}}, []bool{n, n, n, n}},

		// Across the wrap the same comparisons are made in serial-number
		// arithmetic, where 65535 is below 0.
		{"an ACK across the wrap", 65534, 1, 1, 4,
			wire.Frame{Type: wire.TypeAck, Ack: 65535}, []bool{y, y, n, n}},
		{"a SREJ across the wrap", 65534, 1, 1, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 65533, Payload: []byte{0b0100}}, []bool{y, y, n, y}},
		{"a SREJ below a message that starts at the wrap", 0, 3, 3, 4,
			wire.Frame{Type: wire.TypeSREJ, Ack: 65533, Payload: []byte{0b0001_0000}}, []bool{y, y, n, y}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MyCall = "N0CALL"
			s, err := New(cfg, &recordingTx{})
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			s.txSent = c.sent
			s.mu.Unlock()
			got := make([]bool, c.frames)
			reply := c.reply
			s.applyAck(&reply, c.first, c.poll, got)
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("%s Ack=%d bitmap %08b, message from %d, poll %d, sent to %d:\nconfirmed %v\n     want %v",
					c.reply.Type, c.reply.Ack, c.reply.Payload, c.first, c.poll, c.sent, got, c.want)
			}
			// What is confirmed stays confirmed: a later reply that covers
			// less takes nothing back.
			s.applyAck(&wire.Frame{Type: wire.TypeAck, Ack: c.first - 1}, c.first, c.poll, got)
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("an ACK of nothing changed what was confirmed to %v", got)
			}
		})
	}
}
