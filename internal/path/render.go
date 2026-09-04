package path

import (
	"fmt"
	"strings"
	"time"
)

// Render draws the operator-facing chart. from is an optional station label
// the caller vouches for (decoded locally from wire headers, never echoed off
// the air raw); empty omits it. age is how old the newest sounding is, judged
// by the caller because this package has no clock.
//
// Three properties are requirements, not styling, and tests hold them:
//
//  1. heard and clean are always adjacent. No view anywhere in sterna may
//     print a per-carrier or per-band level without the quality figure beside
//     it — the one rule the 2026-08-08 fault set exists to impose.
//  2. The verdict names a fault class in words and says what will NOT help.
//     The operator's reflex on a low-end problem is to reach for the gain,
//     and the only inference a level number supports here is the wrong one.
//  3. Every per-carrier column is labelled relative. Absolute lives on the
//     SNR line and nowhere else.
func Render(rep Report, from string, age time.Duration) string {
	var b strings.Builder

	src := ""
	if from != "" {
		src = " from " + from
	}
	fmt.Fprintf(&b, "  path report — %s profile, %d frames%s, newest %s ago\n",
		rep.ProfName, rep.Frames, src, age.Truncate(time.Second))
	b.WriteString("  columns are dB relative to this station's own mid-band; absolute is on the SNR line\n")
	if rep.SNRValid {
		fmt.Fprintf(&b, "  SNR %.1f dB in-band / %.1f dB wideband\n",
			rep.SNRdB, rep.SNRdB-rep.WidebandGapDB)
	}
	// The measuring station's own headroom, printed whenever it is known.
	// It is the one figure here that is about the receiver rather than the
	// path, and it is what separates "your radio is at fault" from "your gain
	// is too high" -- a distinction that cost an evening on 2026-09-03
	// because the number existed and was never shown next to the verdict.
	if h := rep.HeadroomDB(); h > 0 {
		note := ""
		if h < CrestGuardDB {
			note = fmt.Sprintf("  — under the waveform's %.0f dB crest factor, so its input may be overloaded", CrestGuardDB)
		}
		fmt.Fprintf(&b, "  measured with %.1f dB of converter headroom%s\n", h, note)
	}
	if rep.Excluded > 0 {
		fmt.Fprintf(&b, "  %d of %d soundings failed the validity gates and are not in the shape\n",
			rep.Excluded, rep.Window+rep.Excluded)
	}
	b.WriteString("\n")

	if len(rep.Carriers) == 0 {
		b.WriteString("  no validated soundings yet — nothing here is derived from noise\n")
		return b.String()
	}

	b.WriteString("     Hz     heard    clean\n")
	for _, c := range rep.Carriers {
		bar := strings.Repeat("#", barLen(c.MERdB))
		fmt.Fprintf(&b, "   %4.0f    %+5.1f   %+6.1f   %-24s %s\n",
			c.Hz, c.LevelDB, c.MERdB, bar, rowNote(c))
	}

	if rep.Blocks.Total > 1 {
		fail := 0
		var row strings.Builder
		for _, ok := range rep.Blocks.OK {
			if ok {
				row.WriteByte('.')
			} else {
				row.WriteByte('X')
				fail++
			}
		}
		fmt.Fprintf(&b, "\n  blocks:  %s  %d of %d failed\n", row.String(), fail, rep.Blocks.Total)
	}

	if !rep.Pinned && rep.Window < minWindow {
		fmt.Fprintf(&b, "\n  verdict withheld: %d soundings combined, %d needed — one frame is one "+
			"realisation, and a single burst hit must not move a recommendation\n",
			rep.Window, minWindow)
		return b.String()
	}

	b.WriteString("\n" + verdictText(rep))
	b.WriteString(suggestText(rep))
	return b.String()
}

// barLen maps a relative MER onto a bar so the shape is readable at a glance.
// Purely presentational; every decision reads the numbers.
func barLen(rel float64) int {
	n := int((rel + 18) * 0.9)
	if n < 0 {
		return 0
	}
	if n > 24 {
		return 24
	}
	return n
}

// rowNote flags the carriers whose two columns disagree — the signature a
// level meter inverts. "LOUD AND UNUSABLE" on one line is the sentence the
// 2026-08-08 fault needed and never got.
func rowNote(c Carrier) string {
	switch {
	case c.MERdB < -DStep && c.LevelDB > 3:
		return "LOUD AND UNUSABLE"
	case c.MERdB < -DStep:
		return "unusable"
	case c.MERdB < -3:
		return "marginal"
	}
	return ""
}

// verdictText names the fault class in words, names the band, and says what
// will not help. It never names a component: this is a claim about the modem
// including its own equaliser, not about a radio, a microphone path or a
// sound device (maintainer decision item 4b — the 2026-08-12 swap test moved
// a fault between radios by moving the dongle, exactly the attribution a
// verdict must not make).
func verdictText(rep Report) string {
	conf := ""
	if !rep.ConfHigh {
		conf = "\n    LOW CONFIDENCE: " + rep.ConfNote + "\n"
	}
	switch rep.Verdict {
	case VerdictGroupDelay:
		// The closing sentence is an instruction not to touch the gain, and it
		// is only earned when the gain has been ruled out. Held back whenever
		// confidence was downgraded: on 2026-09-03 this text was printed by an
		// overloaded receiver, and turning the gain down was the entire fix.
		cause := "    problem. Turning gain down will not help; neither will turning it up.\n"
		if !rep.ConfHigh {
			cause = "    problem — but see below before changing anything.\n"
		}
		return fmt.Sprintf("  verdict: GROUP DELAY between %.0f and %.0f Hz.\n"+
			"    Those carriers arrive at or above mid-band level and still do not\n"+
			"    carry data. That is group delay past the cyclic prefix, not a level\n"+
			"%s%s",
			rep.BandLoHz, rep.BandHiHz, cause, conf)
	case VerdictRollOff:
		tail := "    equaliser amplifies noise as it corrects. Turning gain up will not\n" +
			"    bring those carriers back.\n"
		if !rep.ConfHigh {
			tail = "    equaliser amplifies noise as it corrects — but see below before\n" +
				"    changing anything.\n"
		}
		return fmt.Sprintf("  verdict: ROLL-OFF between %.0f and %.0f Hz.\n"+
			"    The band stops there: level and quality fall together, and the\n"+
			"%s%s",
			rep.BandLoHz, rep.BandHiHz, tail, conf)
	case VerdictDistortion:
		return fmt.Sprintf("  verdict: DISTORTION, flat across the band.\n"+
			"    The path itself is clean (the SNR line says so) and every carrier is\n"+
			"    equally depressed: the transmitting station is overdriving. A profile\n"+
			"    change will not help; reduce transmit drive at the far end.\n%s", conf)
	case VerdictWeak:
		return fmt.Sprintf("  verdict: WEAK signal, flat across the band.\n"+
			"    Nothing is wrong with the audio path and a profile change will not\n"+
			"    help.\n%s", conf)
	}
	return "  verdict: none — every carrier cleared the threshold\n"
}

func suggestText(rep Report) string {
	if rep.Suggest != nil {
		s := rep.Suggest
		pct := 0
		if s.CellsNow > 0 {
			pct = 100 * s.CellsKept / s.CellsNow
		}
		out := fmt.Sprintf("\n  suggest: -profile %s  (%.0f-%.0f Hz)\n"+
			"    %d data cells of %d, about %d%% of the throughput, offset by %+.1f dB\n"+
			"    per carrier at the same transmit power.\n"+
			"    Both ends must be changed together. Nothing switches by itself.\n",
			s.Prof.Name, Hz(s.Prof.CarLo), Hz(s.Prof.CarHi),
			s.CellsKept, s.CellsNow, pct, s.PerCarrierGainDB)
		if rep.RunnerUp != nil {
			out += fmt.Sprintf("    runner-up: -profile %s — %s\n",
				rep.RunnerUp.Prof.Name, rep.RunnerUp.Reason)
		}
		return out
	}
	if rep.NoFit {
		return fmt.Sprintf("\n  suggest: nothing — no catalogue profile avoids the failed carriers.\n"+
			"    The usable run is %.0f to %.0f Hz; no profile the modem can build\n"+
			"    fits inside it, and this report will not invent one.\n",
			rep.UsableLoHz, rep.UsableHiHz)
	}
	return ""
}
