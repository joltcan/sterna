package ptt

import "strings"

// cm108IDs is which HID devices cm108:auto takes for a CMedia-style PTT
// interface, by USB vendor id, with the product ids that count for a vendor;
// no product ids means every product of that vendor.
//
// For the two chip vendors the vendor is enough, and has to be: the product
// ids vary from clone to clone, and nothing else those vendors sell with a
// HID interface turns up on a radio bench.
//
// 1209 is not a maker. It is the pid.codes pool, where any open hardware
// project is given a product id: keyboards, debug probes and flight
// controllers share it with the AIOC. Matched on the vendor alone, as it once
// was, any of them alone on a machine was chosen as the PTT interface, the
// keying report went to it, and the radio was never keyed (security review
// 2026-12-28, L-21). So for that vendor the product must be the AIOC's own,
// the pair contrib/udev/99-sterna.rules gives access to.
var cm108IDs = map[string][]string{
	"0d8c": nil,      // C-Media: CM108/CM119 and the fobs built on them
	"0c76": nil,      // SSS/JMTek clone
	"1209": {"7388"}, // pid.codes: the AIOC, and nothing else from that pool
}

// cm108Candidate reports whether a HID device is one cm108:auto may choose,
// from the id the kernel gives in a hidraw node's uevent, HID_ID=: bus,
// vendor and product in hex, each zero-padded (0003:00001209:00007388).
//
// It is apart from the search in cm108_linux.go, which only Linux builds, so
// that the rule deciding which device a station keys is tested on every
// system the tests run on.
func cm108Candidate(hidID string) bool {
	parts := strings.Split(strings.TrimSpace(hidID), ":")
	if len(parts) != 3 {
		return false
	}
	// Leading zeros are padding; an id that only ends in a known one
	// (00010D8C) keeps its other digits and is another vendor.
	short := func(id string) string { return strings.TrimLeft(strings.ToLower(id), "0") }
	products, known := cm108IDs[zeroPad4(short(parts[1]))]
	if !known {
		return false
	}
	if len(products) == 0 {
		return true
	}
	for _, p := range products {
		if short(parts[2]) == short(p) {
			return true
		}
	}
	return false
}

// zeroPad4 writes a hex id with its leading zeros taken off back at the four
// digits the table is keyed by. Longer ones are left as they are and match
// nothing.
func zeroPad4(id string) string {
	for len(id) < 4 {
		id = "0" + id
	}
	return id
}
