package path

import (
	"fmt"
	"math"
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
	b.WriteString(LevelsText(rep, from))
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

// LevelsText is the level lines of a report by themselves: the measuring
// station's own converter headroom, and for a probe the other direction and
// the difference between the two (directionsText). Render prints exactly
// this. It is exported for the one report that has levels and no shape to
// render, a probe answer that arrived without its level curve: only
// InputPeak and ReturnPeak are read, so a Report holding nothing else is
// enough. Empty when neither is known.
func LevelsText(rep Report, from string) string {
	out := ""
	// The measuring station's own headroom, printed whenever it is known.
	// It is the one figure here that is about the receiver rather than the
	// path, and it is what separates "your radio is at fault" from "your gain
	// is too high" -- a distinction that cost an evening on 2026-09-03
	// because the number existed and was never shown next to the verdict.
	if h := rep.HeadroomDB(); h > 0 {
		note := ""
		if h < CrestGuardDB {
			note = fmt.Sprintf("  — under the waveform's %.1f dB crest factor, so its input may be overloaded", CrestGuardDB)
		}
		out = fmt.Sprintf("  measured with %.1f dB of converter headroom%s\n", h, note)
	}
	return out + directionsText(rep, from)
}

// directionsText is the other direction of a probe, and the difference
// between the two when there is one worth a sentence.
//
// A probe is the only exchange in which one station holds both converters'
// levels: the far station's, stated in its answer, and its own while that
// answer arrived. The fault this exists for was a difference between exactly
// those two numbers, printed at two stations and compared by nobody (see
// LevelGapDB), so the comparison is made here and said in words.
//
// The words stop where the measurement does. Each figure is the sum of one
// station's transmit level and the other's receive gain, and a held peak is
// the loudest thing the converter saw, so the report names the input that ran
// hot and the two controls that can cool it, and says it cannot choose
// between them. It gives an instruction only when an input is short of the
// waveform's crest factor; a difference with room at both ends is stated and
// called what it is. Like the verdicts, it names no component.
//
// Silent unless ReturnPeak is known, and the comparison is silent unless both
// are: a level nobody reported must not read as a good one, or as a gap.
//
// These lines are part of the shaped report, and a probe's answer does not
// always have a shape: the responder sheds the level curve when the answer
// does not fit its frame (probe.Shed), and the limit is the one its waveform
// was built with, which follows its -mode ceiling and not the rung in use. On
// the default profile's 36 carriers an answer with the headroom octet is 52
// octets plus the two callsigns, and the limit is 448 octets at the shipped
// QAM16-3/4 ceiling and 64 at BPSK-1/2. So the curve is lost to a responder
// run at that lowest ceiling, or with as few blocks, and there from thirteen
// characters between the two callsigns. Both figures were measured all the
// same, so `sterna run -probe` prints them through LevelsText where it
// reports an answer without a shape.
func directionsText(rep Report, from string) string {
	near := rep.ReturnHeadroomDB()
	if near <= 0 {
		return ""
	}
	far := rep.HeadroomDB()
	who, whose := "the far station", "the far station's"
	if from != "" {
		who, whose = from, from+"'s"
	}
	note := ""
	if near < CrestGuardDB {
		note = fmt.Sprintf("  — under the waveform's %.1f dB crest factor, so this station's input may be overloaded", CrestGuardDB)
	}
	out := fmt.Sprintf("  the answer arrived here with %.1f dB of converter headroom%s\n", near, note)
	if far <= 0 {
		return out
	}
	gap := near - far // positive: the far input ran closer to full scale
	if math.Abs(gap) < LevelGapDB {
		return out
	}
	const limit = "    The figure is the loudest thing each input held, so it cannot say which.\n"
	if gap > 0 {
		out += fmt.Sprintf("  LEVELS DIFFER by %.1f dB between the two directions: %s input ran that much\n"+
			"    closer to full scale hearing you than this station's input did hearing %s.\n",
			gap, whose, who)
		if far < CrestGuardDB {
			return out + fmt.Sprintf("    It is short of headroom. Either %s receive gain is high or your transmit audio\n"+
				"    is: have one turned down and probe again before believing a verdict.\n", whose) + limit
		}
	} else {
		out += fmt.Sprintf("  LEVELS DIFFER by %.1f dB between the two directions: this station's input ran that\n"+
			"    much closer to full scale hearing %s than %s input did hearing you.\n",
			-gap, who, whose)
		if near < CrestGuardDB {
			return out + fmt.Sprintf("    It is short of headroom. Either this station's receive gain is high or %s\n"+
				"    transmit audio is: have one turned down and probe again.\n", whose) + limit
		}
	}
	return out + "    Both inputs have headroom to spare, so this is not a fault by itself: the two ends\n" +
		"    are set differently.\n"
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
