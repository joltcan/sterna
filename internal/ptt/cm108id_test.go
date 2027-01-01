package ptt

import "testing"

// cm108:auto took any HID device with the pid.codes vendor id for a PTT
// interface. That id is a pool shared by every project pid.codes has given a
// product id to, so the product has to be the AIOC's (security review
// 2026-12-28, L-21). The chip vendors' own ids still match on the vendor
// alone.
//
// The ids are as the kernel writes them in a hidraw node's uevent.
func TestCM108AutoTakesOnlyTheAIOCFromThePidCodesPool(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		want     bool
	}{
		{"a C-Media fob", "0003:00000D8C:0000013C", true},
		{"another C-Media product", "0003:00000D8C:00000012", true},
		{"an SSS/JMTek clone", "0003:00000C76:00001605", true},
		{"the AIOC", "0003:00001209:00007388", true},
		{"the AIOC, unpadded and in lower case", "3:1209:7388", true},
		{"another pid.codes device", "0003:00001209:00002301", false},
		{"a pid.codes product that only ends like the AIOC's", "0003:00001209:00017388", false},
		{"a keyboard", "0003:0000046D:0000C31C", false},
		{"a vendor that only ends like C-Media's", "0003:00010D8C:0000013C", false},
		{"a vendor of all zeros", "0003:00000000:00007388", false},
		{"not an id", "0003:1209", false},
		{"nothing", "", false},
	} {
		if got := cm108Candidate(tc.id); got != tc.want {
			t.Errorf("%s (%s): candidate=%v, want %v", tc.name, tc.id, got, tc.want)
		}
	}
}
