package ofdm

import "github.com/joltcan/sterna/phy"

// Block-structured FEC for the sterna OFDM prototype.
//
// Rate-1/2 K=7 convolutional mother code (the NASA/CCSDS 171/133 pair),
// optionally punctured to 3/4, soft-decision Viterbi. Each block is short and
// carries its own CRC-16, so a frame is several independently verifiable
// pieces: the ARQ layer can ask for block 3 again instead of the whole frame.
//
// Why not the polar list decoder aicodix uses: polar codes want one long
// codeword to pay off, which is exactly the structure constraint 3 rules out.
// The cost of that choice is larger than this comment used to claim: "within
// ~0.5 dB of a short polar code" is a k≈64–128 fact that does not survive at
// these block lengths. Measured at k≈272, the K=7 code sits 1.9–2.3 dB above
// literature short-code performance at the 1e-4 tail, less at 1e-2 — d_free
// saturates while the error coefficient grows with n (LDPC scoping decision
// D7, 2026-08-11). Still a tenth of the work. Documented as a known
// limitation rather than pretended away.

const (
	polyA = 0o171
	polyB = 0o133
	convK = 7
	convS = 1 << (convK - 1) // 64 states
	tail  = convK - 1
)

var parityTab [128]uint8

func init() {
	for i := 0; i < 128; i++ {
		v := i
		p := 0
		for v != 0 {
			p ^= v & 1
			v >>= 1
		}
		parityTab[i] = uint8(p)
	}
}

// convEncode encodes info bits (already including the 6 tail zeros) at rate 1/2.
func convEncode(info []uint8) []uint8 {
	out := make([]uint8, 0, 2*len(info))
	reg := 0
	for _, u := range info {
		reg = ((reg << 1) | int(u)) & 0x7F
		out = append(out, parityTab[reg&polyA], parityTab[reg&polyB])
	}
	return out
}

// keep34 is the rate-3/4 puncturing pattern: puncture keeps 4 of every 6
// mother-code bits (X0 Y0 Y1 X2). It is indexed by position in the mother
// stream modulo 6.
var keep34 = [6]bool{true, true, false, true, true, false}

func puncture(coded []uint8, rate34 bool) []uint8 {
	if !rate34 {
		return coded
	}
	out := make([]uint8, 0, len(coded)*2/3)
	for i, b := range coded {
		if keep34[i%6] {
			out = append(out, b)
		}
	}
	return out
}

// depuncture re-inserts zero LLRs (perfect erasures) where bits were dropped.
func depuncture(llr []float64, motherLen int, rate34 bool) []float64 {
	if !rate34 {
		return llr
	}
	out := make([]float64, motherLen)
	j := 0
	for i := 0; i < motherLen; i++ {
		if keep34[i%6] {
			if j < len(llr) {
				out[i] = llr[j]
			}
			j++
		}
	}
	return out
}

// trellis tables, built once.
var (
	trNext [convS][2]int
	trOutA [convS][2]uint8
	trOutB [convS][2]uint8
)

func init() {
	for s := 0; s < convS; s++ {
		for u := 0; u < 2; u++ {
			reg := ((s << 1) | u) & 0x7F
			trNext[s][u] = reg & (convS - 1)
			trOutA[s][u] = parityTab[reg&polyA]
			trOutB[s][u] = parityTab[reg&polyB]
		}
	}
}

// viterbi decodes soft LLRs (positive => bit 0) of the mother code back to
// information bits. Zero-terminated: starts and ends in state 0.
func viterbi(llr []float64) []uint8 {
	n := len(llr) / 2
	// Fewer steps than the tail hold no information bit, and the slice at
	// the end would be cut at a negative length. No caller sends so few
	// (a block and a header are each of one fixed length), so this is for
	// the caller that one day does: FuzzDecodeBlock found the panic.
	if n <= tail {
		return nil
	}
	const inf = -1e30
	cur := make([]float64, convS)
	next := make([]float64, convS)
	back := make([]uint8, n*convS)
	for i := range cur {
		cur[i] = inf
	}
	cur[0] = 0
	for t := 0; t < n; t++ {
		la, lb := llr[2*t], llr[2*t+1]
		for i := range next {
			next[i] = inf
		}
		row := back[t*convS : (t+1)*convS]
		for s := 0; s < convS; s++ {
			m := cur[s]
			if m == inf {
				continue
			}
			for u := 0; u < 2; u++ {
				// correlation metric: +llr if the coded bit is 0
				bm := m
				if trOutA[s][u] == 0 {
					bm += la
				} else {
					bm -= la
				}
				if trOutB[s][u] == 0 {
					bm += lb
				} else {
					bm -= lb
				}
				ns := trNext[s][u]
				if bm > next[ns] {
					next[ns] = bm
					row[ns] = uint8(s<<1) | uint8(u)
				}
			}
		}
		cur, next = next, cur
	}
	// terminated: end state 0
	out := make([]uint8, n)
	s := 0
	for t := n - 1; t >= 0; t-- {
		e := back[t*convS+s]
		out[t] = e & 1
		s = int(e >> 1)
	}
	return out[:n-tail]
}

// ---- scrambler ----

// scramble XORs a bit stream with a 15-bit LFSR sequence so that repetitive
// payloads do not make repetitive (high-PAPR, tonal) waveforms.
func scramble(bits []uint8, seed uint16) {
	lfsr := seed
	for i := range bits {
		b := uint8(lfsr & 1)
		fb := ((lfsr >> 0) ^ (lfsr >> 1)) & 1
		lfsr = (lfsr >> 1) | (fb << 14)
		bits[i] ^= b
	}
}

// ---- block layer ----

const blockBytes = 32 // payload bytes per independently-CRC'd block

// blockInfoBits is 32 payload bytes + CRC-16 + 6 tail bits.
const blockInfoBits = (blockBytes+2)*8 + tail

// codedBitsPerBlock returns the on-air bit count for one block.
func codedBitsPerBlock(rate34 bool) int {
	m := motherBits(rate34)
	if !rate34 {
		return m
	}
	n := 0
	for i := 0; i < m; i++ {
		if keep34[i%6] {
			n++
		}
	}
	return n
}

func motherBits(rate34 bool) int {
	info := blockInfoBits
	if rate34 {
		// pad the information block so the mother stream is a whole number
		// of 6-bit puncture groups
		for (2*info)%6 != 0 {
			info++
		}
	}
	return 2 * info
}

func infoBitsPadded(rate34 bool) int { return motherBits(rate34) / 2 }

// encodeBlock turns 32 payload bytes into on-air bits.
func encodeBlock(payload []byte, rate34 bool) []uint8 {
	buf := make([]byte, blockBytes+2)
	copy(buf, payload)
	c := phy.CRC16(buf[:blockBytes])
	buf[blockBytes] = byte(c >> 8)
	buf[blockBytes+1] = byte(c)
	info := make([]uint8, infoBitsPadded(rate34))
	for i := 0; i < (blockBytes+2)*8; i++ {
		info[i] = (buf[i/8] >> (7 - uint(i%8))) & 1
	}
	// remaining entries stay zero: the 6 tail bits plus any puncture padding
	return puncture(convEncode(info), rate34)
}

// decodeBlock returns the payload and whether the CRC verified.
func decodeBlock(llr []float64, rate34 bool) ([]byte, bool) {
	full := depuncture(llr, motherBits(rate34), rate34)
	info := viterbi(full)
	need := (blockBytes + 2) * 8
	if len(info) < need {
		return nil, false
	}
	buf := make([]byte, blockBytes+2)
	for i := 0; i < need; i++ {
		buf[i/8] |= info[i] << (7 - uint(i%8))
	}
	c := phy.CRC16(buf[:blockBytes])
	if byte(c>>8) != buf[blockBytes] || byte(c) != buf[blockBytes+1] {
		return nil, false
	}
	return buf[:blockBytes], true
}
