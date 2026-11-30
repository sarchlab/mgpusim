package cu

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// gfx942 encodings of the VALU instructions that share a SIMD's issue turn.
var (
	encVAddF32   = []uint32{0x02040D02}             // v_add_f32_e32 v2, v2, v6
	encVAddU32   = []uint32{0x68040D02}             // v_add_u32_e32 v2, v2, v6
	encVMulF32   = []uint32{0x0A040902}             // v_mul_f32_e32 v2, v2, v4
	encVMulLoU32 = []uint32{0xD2850002, 0x00020902} // v_mul_lo_u32 v2, v2, v4
	encVLdexpF32 = []uint32{0xD2880002, 0x00020902} // v_ldexp_f32 v2, v2, v4
	encVAddU32S  = []uint32{0x68040C06}             // v_add_u32_e32 v2, s6, v6
	encVAddU32K  = []uint32{0x68040C81}             // v_add_u32_e32 v2, 1, v6
	encVFmaF64   = []uint32{0xD1CC0008, 0x041A0902} // v_fma_f64 v[8:9], v[2:3], v[4:5], v[6:7]
	encVPkFmaF32 = []uint32{0xD3B04008, 0x1C1A0902} // v_pk_fma_f32 v[8:9], v[2:3], v[4:5], v[6:7]
	encVMovB64   = []uint32{0x7E107102}             // v_mov_b64 v[8:9], v[2:3]
	encVPackF16  = []uint32{0xD2A00002, 0x00020502} // v_pack_b32_f16 v2, v2, v2
	encVPkAddF16 = []uint32{0xD38F4001, 0x18020302} // v_pk_add_f16 v1, v2, v1
	encVCndmask  = []uint32{0x00040D02}             // v_cndmask_b32_e32 v2, v2, v6
	encVAddCoU32 = []uint32{0x32040D02}             // v_add_co_u32_e32 v2, vcc, v2, v6
	encVSubCoE64 = []uint32{0xD11A0A02, 0x00020D02} // v_sub_co_u32_e64 v2, s[10:11], v2, v6
	encVAndSdwaW = []uint32{0x26040CF9, 0x06040602} // v_and_b32_sdwa v2, v2, v6, src0_sel WORD_0
	encVMadmkF32 = []uint32{0x2E040702, 0x3F800001} // v_madmk_f32 v2, v2, 0x3f800001, v3
	encVMadakF32 = []uint32{0x30040702, 0x3F800001} // v_madak_f32 v2, v2, v3, 0x3f800001
	encVMacF32   = []uint32{0x2C040702}             // v_mac_f32_e32 v2, v2, v3
	encVFmacF32  = []uint32{0x76040702}             // v_fmac_f32_e32 v2, v2, v3
	encVAndSdwaS = []uint32{0x26040CF9, 0x06860602} // v_and_b32_sdwa v2, s2, v6, all DWORD
	encVAndSdwaD = []uint32{0x26040CF9, 0x06060602} // v_and_b32_sdwa v2, v2, v6, all DWORD
)

// straightLine is n copies of an instruction and an s_endpgm.
func straightLine(enc []uint32, n int) []byte {
	var code []byte
	for range n {
		for _, w := range enc {
			code = binary.LittleEndian.AppendUint32(code, w)
		}
	}

	return binary.LittleEndian.AppendUint32(code, encEndPgm[0])
}

// newOneSIMDHarness is a fetch harness whose waves all run on SIMD 0, oldest
// first in the order of h.waves, so that they share its issue turns.
func newOneSIMDHarness(t *testing.T, code []byte, numWaves int) *fetchHarness {
	t.Helper()
	h := newFetchHarness(t, mi300xFetchSpec(), code, numWaves)
	for i, w := range h.waves {
		h.cu.WfPools[i%numWfPools].RemoveWf(w)
	}
	for _, w := range h.waves {
		w.execution().SIMDID = 0
		h.cu.WfPools[0].AddWf(w)
	}

	return h
}

// issuesPerTurn runs the harness until its work-group finishes and returns,
// for every cycle in which a wave issued an instruction of the code before
// the closing s_endpgm, the waves that issued one then.
func (h *fetchHarness) issuesPerTurn() map[uint64][]int {
	h.t.Helper()
	h.retiredAt(20000)

	endPgm := h.base + uint64(len(h.code)) - 4
	turns := make(map[uint64][]int)
	for wave, records := range h.issues {
		for _, r := range records {
			if r.addr != endPgm {
				turns[r.cycle] = append(turns[r.cycle], wave)
			}
		}
	}

	return turns
}

// mostPerTurn returns the largest number of waves that issued in one cycle.
func mostPerTurn(turns map[uint64][]int) int {
	most := 0
	for _, waves := range turns {
		most = max(most, len(waves))
	}

	return most
}

// Two fast VALU instructions issue in one turn of a SIMD, and no more than
// two: with two waves on the SIMD the younger keeps up with the older, and a
// third wave waits.
func TestTwoFastVALUIssuePerSIMDTurn(t *testing.T) {
	fast := map[string][]uint32{
		"v_add_f32": encVAddF32, "v_add_u32": encVAddU32,
		"v_mul_f32": encVMulF32, "v_mul_lo_u32": encVMulLoU32,
		"v_ldexp_f32": encVLdexpF32,
	}
	for name, enc := range fast {
		t.Run(name, func(t *testing.T) {
			const n = 24
			h := newOneSIMDHarness(t, straightLine(enc, n), 2)
			turns := h.issuesPerTurn()
			// Wave 1 issues every instruction in the turn in which wave 0
			// issues the same one.
			if !slices.Equal(h.issues[0][:n], h.issues[1][:n]) {
				t.Fatalf("two waves issued at\n%v\n%v\nwant the same turns", h.issues[0], h.issues[1])
			}
			if got := mostPerTurn(turns); got != 2 {
				t.Fatalf("at most %d waves issued in one turn, want 2", got)
			}

			h = newOneSIMDHarness(t, straightLine(enc, n), 3)
			if got := mostPerTurn(h.issuesPerTurn()); got != 2 {
				t.Fatalf("with three waves, at most %d issued in one turn, want 2", got)
			}
		})
	}
}

// A slow VALU instruction takes the whole turn of its SIMD: one with three
// sources, with 64-bit operands, with a scalar register or a constant as a
// source, though the same opcode with two vector registers is fast, with VCC
// as an implicit operand, with a second, scalar result, or with packed,
// 16-bit or 8-bit elements.
func TestOneSlowVALUIssuesPerSIMDTurn(t *testing.T) {
	slow := map[string][]uint32{
		"v_fma_f32, three sources":      encVFma,
		"v_fma_f64":                     encVFmaF64,
		"v_pk_fma_f32":                  encVPkFmaF32,
		"v_mov_b64":                     encVMovB64,
		"v_add_u32, a scalar register":  encVAddU32S,
		"v_add_u32, an inline constant": encVAddU32K,
		"v_mov_b32, a constant":         encVMov,
		"v_pack_b32_f16":                encVPackF16,
		"v_pk_add_f16":                  encVPkAddF16,
		"v_cndmask_b32, reads VCC":      encVCndmask,
		"v_add_co_u32, writes VCC":      encVAddCoU32,
		"v_sub_co_u32, scalar result":   encVSubCoE64,
		"v_and_b32_sdwa, word select":   encVAndSdwaW,
		"v_and_b32_sdwa, scalar src0":   encVAndSdwaS,
		"v_madmk_f32, literal K":        encVMadmkF32,
		"v_madak_f32, literal K":        encVMadakF32,
		"v_mac_f32, accumulator":        encVMacF32,
		"v_fmac_f32, accumulator":       encVFmacF32,
	}
	for name, enc := range slow {
		t.Run(name, func(t *testing.T) {
			const n = 24
			h := newOneSIMDHarness(t, straightLine(enc, n), 2)
			turns := h.issuesPerTurn()
			if got := mostPerTurn(turns); got != 1 {
				t.Fatalf("%d waves issued in one turn, want 1", got)
			}
			if len(turns) != 2*n {
				t.Fatalf("%d issue turns, want %d", len(turns), 2*n)
			}
		})
	}
}

// Special instructions run in no execution unit and take no slot of the turn:
// every wave of a SIMD issues an s_nop in each of the SIMD's turns, whatever
// the other waves issue. The waves' first blocks arrive a cycle apart, so the
// last wave starts one turn after the first.
func TestSNopTakesNoSlotOfTheTurn(t *testing.T) {
	const n = 12
	h := newOneSIMDHarness(t, straightLine(encSNop, n), 4)
	turns := h.issuesPerTurn()
	for wave, records := range h.issues {
		for i := 1; i < n; i++ {
			if gap := records[i].cycle - records[i-1].cycle; gap != numWfPools {
				t.Fatalf("wave %d issued s_nop %d cycles apart, want every turn: %v", wave, gap, records)
			}
		}
	}
	if got := mostPerTurn(turns); got != 4 {
		t.Fatalf("at most %d waves issued an s_nop in one turn, want 4", got)
	}
	if len(turns) != n+1 {
		t.Fatalf("%d issue turns, want %d", len(turns), n+1)
	}
}

// The fast class is read off the decoded operands.
func TestFastVALUClass(t *testing.T) {
	cases := []struct {
		name string
		enc  []uint32
		fast bool
	}{
		{"v_add_f32 v2, v2, v6", encVAddF32, true},
		{"v_add_u32 v2, v2, v6", encVAddU32, true},
		{"v_mul_f32 v2, v2, v4", encVMulF32, true},
		{"v_mul_lo_u32 v2, v2, v4", encVMulLoU32, true},
		{"v_ldexp_f32 v2, v2, v4", encVLdexpF32, true},
		{"v_add_u32 v2, s6, v6", encVAddU32S, false},
		{"v_add_u32 v2, 1, v6", encVAddU32K, false},
		{"v_mov_b32 v4, 0", encVMov, false},
		{"v_fma_f32 v2, v2, v4, v6", encVFma, false},
		{"v_fma_f64", encVFmaF64, false},
		{"v_pk_fma_f32", encVPkFmaF32, false},
		{"v_mov_b64", encVMovB64, false},
		{"v_pack_b32_f16 v2, v2, v2", encVPackF16, false},
		{"v_pk_add_f16 v1, v2, v1", encVPkAddF16, false},
		{"v_cndmask_b32_e32 v2, v2, v6", encVCndmask, false},
		{"v_add_co_u32_e32 v2, vcc, v2, v6", encVAddCoU32, false},
		{"v_sub_co_u32_e64 v2, s[10:11], v2, v6", encVSubCoE64, false},
		{"v_and_b32_sdwa, src0_sel WORD_0", encVAndSdwaW, false},
		{"v_and_b32_sdwa v2, s2, v6, all DWORD", encVAndSdwaS, false},
		{"v_madmk_f32 v2, v2, 0x3f800001, v3", encVMadmkF32, false},
		{"v_madak_f32 v2, v2, v3, 0x3f800001", encVMadakF32, false},
		{"v_mac_f32_e32 v2, v2, v3", encVMacF32, false},
		{"v_fmac_f32_e32 v2, v2, v3", encVFmacF32, false},
		{"v_and_b32_sdwa, all DWORD", encVAndSdwaD, true},
	}
	decoder := insts.NewDisassembler()
	decoder.IsCDNA3 = true
	for _, c := range cases {
		var raw []byte
		for _, w := range c.enc {
			raw = binary.LittleEndian.AppendUint32(raw, w)
		}
		raw = append(raw, 0, 0, 0, 0)
		inst, err := decoder.Decode(raw)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if inst.ExeUnit != insts.ExeUnitVALU {
			t.Fatalf("%s decoded as %s, not a VALU instruction", c.name, inst.InstName)
		}
		if got := isFastVALU(inst); got != c.fast {
			t.Fatalf("%s (%s): fast %v, want %v", c.name, inst.InstName, got, c.fast)
		}
	}
}
