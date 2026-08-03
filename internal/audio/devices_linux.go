//go:build linux

package audio

import "fmt"

// ListDevices enumerates the PCM devices the native backend can open.
//
// This is deliberately not "what arecord -l prints". The native backend talks
// to /dev/snd directly, so what it can open is the set of nodes that exist —
// no .asoundrc aliases, no dmix, no "default". Listing anything else would be
// listing devices that then fail.
func ListDevices() (capture, playback []string, ok bool) {
	cards := readSoundCards()
	list := func(pb bool) []string {
		nodes := pcmNodes(pb)
		out := make([]string, 0, len(nodes))
		for _, n := range nodes {
			out = append(out, fmt.Sprintf("hw:%d,%d  %s", n.card, n.dev, cardDescription(cards, n.card)))
		}
		return out
	}
	capture, playback = list(false), list(true)
	if len(capture) == 0 && len(playback) == 0 {
		return nil, nil, false
	}
	return capture, playback, true
}
