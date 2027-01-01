//go:build darwin && cgo

package audio

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// A CoreAudio device that has been closed plays nothing. The player behind
// it has been freed by then, so the refusal is the only thing between a late
// transmission and a call into memory that is no longer the player's. None
// of the runtime half of this backend had a test that runs without a device
// (audit 2026-12-27, radio-audio-15); this part needs none, since a device
// that was never opened is in the same state as one that was closed.
func TestPlayOnAClosedCoreAudioDeviceIsRefused(t *testing.T) {
	d := &coreAudioDevice{}
	// Nothing to play is not a transmission, open or closed.
	if err := d.Play(nil); err != nil {
		t.Errorf("playing nothing: %v", err)
	}
	if err := d.Play([]int16{1, 2, 3}); err == nil || !strings.Contains(err.Error(), "device closed") {
		t.Errorf("Play with no player returned %v; want it refused as closed", err)
	}
	// Close with no capture running and no player is safe, twice over, and
	// the device stays refused.
	for i := 0; i < 2; i++ {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Play([]int16{1, 2, 3}); err == nil || !strings.Contains(err.Error(), "device closed") {
		t.Errorf("Play after Close returned %v; want it refused as closed", err)
	}
}

// CoreAudio reports most failures as four printable characters packed into
// an integer, and the error an operator reads shows them as text. A status
// that is not four printable characters is left as its number, not printed
// as whatever bytes it holds.
func TestAnOSStatusIsShownAsItsFourCharacters(t *testing.T) {
	for _, tc := range []struct {
		status uint32
		want   string
	}{
		{0x21646576, "'!dev'"}, // kAudioHardwareBadDeviceError
		{0x666d743f, "'fmt?'"}, // kAudioFormatUnsupportedDataFormatError
		{0x7e7e7e20, "'~~~ '"}, // the ends of the printable range
		{0xffffd58f, ""},       // -10865, a plain negative number
		{0x21646500, ""},       // three characters and a NUL
		{0x2164657f, ""},       // DEL is not printable
		{1, ""},
	} {
		if got := fourCC(tc.status); got != tc.want {
			t.Errorf("status %#x is shown as %q, want %q", tc.status, got, tc.want)
		}
	}
}

// fakeCAPlayer is a playback unit with no sound card behind it. A
// transmission stays inside it until the test lets it go, and it records
// the two things the real one cannot survive: being freed with a
// transmission inside, and being played after it was freed.
type fakeCAPlayer struct {
	entered chan struct{} // a transmission has gone in
	release chan struct{} // closed by the test to let transmissions out

	mu                sync.Mutex
	inside, plays     int
	frees             int
	freedWhilePlaying bool
	playedAfterFree   bool
}

func newFakeCAPlayer() *fakeCAPlayer {
	return &fakeCAPlayer{entered: make(chan struct{}, 8), release: make(chan struct{})}
}

func (f *fakeCAPlayer) play([]int16) error {
	f.mu.Lock()
	f.plays++
	f.inside++
	if f.frees > 0 {
		f.playedAfterFree = true
	}
	f.mu.Unlock()
	f.entered <- struct{}{}
	<-f.release
	f.mu.Lock()
	f.inside--
	f.mu.Unlock()
	return nil
}

func (f *fakeCAPlayer) free() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frees++
	if f.inside > 0 {
		f.freedWhilePlaying = true
	}
}

// Close during a transmission does not free the player under it, and does
// not wait for it either. ca_player_close destroys the mutex and the
// condition a transmission is waiting on and frees what the render callback
// reads; Close called it with a Play inside the player, and a second Play,
// waiting its turn with the pointer already in hand, went into the freed
// player afterwards (found by reading, test audit 2026-12-28).
//
// This runs Play and Close against a player that is not CoreAudio's: the
// order they do things in is Go and is what is held here. That the C side
// is then safe was read and not run. No device is opened.
func TestCloseDuringATransmissionLeavesThePlayerToIt(t *testing.T) {
	f := newFakeCAPlayer()
	d := &coreAudioDevice{player: f}

	first := make(chan error, 1)
	go func() { first <- d.Play([]int16{1, 2, 3}) }()
	<-f.entered
	// A second transmission, to wait its turn behind the first. Whether it
	// has asked by the time Close runs is the scheduler's business; it must
	// come to nothing either way.
	second := make(chan error, 1)
	go func() { second <- d.Play([]int16{4, 5, 6}) }()

	closed := make(chan error, 1)
	go func() { closed <- d.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for the transmission: it has to return while audio is playing")
	}
	f.mu.Lock()
	if f.freedWhilePlaying || f.frees != 0 {
		t.Errorf("Close freed the player with a transmission inside it (%d frees)", f.frees)
	}
	f.mu.Unlock()
	// Closed twice in one transmission is still one player to free.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	// A transmission asked for now is refused now. It is not made to wait
	// its turn behind the one still playing to be told so: into a device
	// that has gone, that one may never come out.
	late := make(chan error, 1)
	go func() { late <- d.Play([]int16{7, 8, 9}) }()
	select {
	case err := <-late:
		if err == nil || !strings.Contains(err.Error(), "device closed") {
			t.Errorf("a transmission asked for after Close returned %v; want it refused as closed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a transmission asked for after Close waited behind the one still playing")
	}

	close(f.release)
	if err := <-first; err != nil {
		t.Errorf("the transmission that was playing when Close came returned %v", err)
	}
	if err := <-second; err == nil || !strings.Contains(err.Error(), "device closed") {
		t.Errorf("the transmission waiting its turn when Close came returned %v; want it refused as closed", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.plays != 1 || f.playedAfterFree {
		t.Errorf("%d transmissions went into the player, one of them after it was freed: %v; want the first alone",
			f.plays, f.playedAfterFree)
	}
	if f.frees != 1 {
		t.Errorf("the player was freed %d times once the transmission was out, want once", f.frees)
	}
}

// With nothing playing, Close frees the player itself, once.
func TestCloseWithNothingPlayingFreesThePlayer(t *testing.T) {
	f := newFakeCAPlayer()
	close(f.release)
	d := &coreAudioDevice{player: f}
	if err := d.Play([]int16{1}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.frees != 1 || f.freedWhilePlaying {
		t.Errorf("the player was freed %d times by two Closes with nothing playing, want once", f.frees)
	}
}

// Playback waited for the output unit to take the transmission with no
// deadline, and the transmitter is keyed across that wait: a unit that had
// stopped asking for audio held the call for good (security review
// 2026-12-28, L-14). The wait now gives up. Shown on the wait itself, with a
// player nothing renders and no device opened: it must come back, and not
// before its limit.
func TestCoreAudioPlaybackWaitGivesUp(t *testing.T) {
	const limit = 150 * time.Millisecond
	began := time.Now()
	done := make(chan bool, 1)
	go func() { done <- playbackWaitTimesOut(limit) }()
	select {
	case stalled := <-done:
		if !stalled {
			t.Fatal("the wait reported the audio taken, with nothing there to take it")
		}
		if took := time.Since(began); took < limit {
			t.Fatalf("the wait gave up after %s, before its %s limit", took, limit)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the wait for an output unit that never renders had not come back after 30 s")
	}
}
