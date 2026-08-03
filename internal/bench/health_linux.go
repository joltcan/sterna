//go:build linux

package bench

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Health checks whether this machine is in a fit state to be measured.
//
// It exists because a benchmark taken on a throttled machine is not merely
// inaccurate, it is actively harmful: the figure is cached as the station's
// receive capability and gates which modes it will advertise, so one
// measurement taken while the CPU was capped quietly limits the station until
// somebody thinks to re-run it. A wrong number is worse than no number.
//
// The single-board computers this software targets throttle for undramatic
// reasons — a thin USB cable, an adapter that sags under load — and they do it
// silently. Nothing in a benchmark's output would otherwise reveal it.
func Health() []string {
	var problems []string
	problems = append(problems, checkFirmwareThrottle()...)
	problems = append(problems, checkClockHeadroom()...)
	return problems
}

// checkFirmwareThrottle reads the Raspberry Pi firmware's throttle bitmask,
// which is the definitive answer where it is available.
func checkFirmwareThrottle() []string {
	path, err := exec.LookPath("vcgencmd")
	if err != nil {
		return nil
	}
	out, err := exec.Command(path, "get_throttled").Output()
	if err != nil {
		return nil
	}
	field := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "throttled="))
	value, err := strconv.ParseUint(strings.TrimPrefix(field, "0x"), 16, 64)
	if err != nil || value == 0 {
		return nil
	}

	// Bits 0-3 are conditions happening now; 16-19 record that they have
	// happened at some point since boot. Only the live ones invalidate a
	// measurement, but the historical ones are worth saying out loud because
	// they mean the machine is marginal and may throttle again mid-run.
	live := []struct {
		bit  uint64
		what string
	}{
		{1 << 0, "under-voltage right now — the supply or the cable is inadequate"},
		{1 << 1, "the ARM frequency is capped"},
		{1 << 2, "actively throttled"},
		{1 << 3, "at the soft temperature limit"},
	}
	var problems []string
	for _, c := range live {
		if value&c.bit != 0 {
			problems = append(problems, c.what)
		}
	}
	if len(problems) == 0 {
		past := []struct {
			bit  uint64
			what string
		}{
			{1 << 16, "under-voltage has occurred since boot"},
			{1 << 17, "the ARM frequency has been capped since boot"},
			{1 << 18, "throttling has occurred since boot"},
			{1 << 19, "the soft temperature limit has been reached since boot"},
		}
		for _, c := range past {
			if value&c.bit != 0 {
				// Say that it latches. These bits stay set until the next
				// boot, so an operator who has replaced the power supply and
				// re-run would otherwise meet the same refusal with nothing
				// left to fix, and conclude the check is broken.
				problems = append(problems, c.what+
					" — the machine is marginal and may throttle mid-run (this flag stays set until reboot)")
			}
		}
	}
	return problems
}

// checkClockHeadroom compares the current CPU frequency with the maximum. It is
// the portable half of the check: any Linux machine with cpufreq reports these,
// so a capped ARM board or a laptop on a power-saving profile both show up.
func checkClockHeadroom() []string {
	curKHz, ok1 := readKHz("/sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq")
	maxKHz, ok2 := readKHz("/sys/devices/system/cpu/cpu0/cpufreq/scaling_max_freq")
	if !ok1 || !ok2 || maxKHz == 0 {
		return nil
	}
	// A generous bar: an idle governor legitimately sits low, and the caller
	// samples this before the CPU is loaded. Only flag a hard cap.
	if curKHz*2 <= maxKHz {
		return []string{fmt.Sprintf(
			"the CPU is at %d MHz against a %d MHz maximum — if it does not rise under load, the measurement will understate this machine",
			curKHz/1000, maxKHz/1000)}
	}
	return nil
}

func readKHz(path string) (int, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, false
	}
	return v, true
}
