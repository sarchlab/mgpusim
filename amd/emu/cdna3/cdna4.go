package cdna3

import (
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/bitops"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
)

// AMD CDNA4 ISA, section 12.11. TTBL is indexed by {S0,S1,S2}.
func bitop3(a, b, c uint16, table uint8) uint16 {
	var out uint16
	for i := range 8 {
		if table&(1<<i) == 0 {
			continue
		}
		x, y, z := a, b, c
		if i&4 == 0 {
			x = ^x
		}
		if i&2 == 0 {
			y = ^y
		}
		if i&1 == 0 {
			z = ^z
		}
		out |= x & y & z
	}
	return out
}

func runCDNA4VOP3(state emu.InstEmuState) {
	i := state.Inst()
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		a, b := state.ReadOperand(i.Src0, lane), state.ReadOperand(i.Src1, lane)
		if i.Opcode == 563 {
			c := state.ReadOperand(i.Src2, lane)
			half := func(x uint64, n int) uint16 { return uint16(x >> (16 * ((i.OpSel >> n) & 1))) }
			result := bitop3(half(a, 0), half(b, 1), half(c, 2), i.TruthTable)
			state.WriteOperand(i.Dst, lane, uint64(result)<<(16*(i.OpSel>>3)))
			continue
		}
		pack := func(x uint64, n int) uint64 {
			f := math.Float32frombits(uint32(applyF32Modifier(x, n, i)))
			return uint64(bitops.Float64ToFloat16(float64(f)))
		}
		state.WriteOperand(i.Dst, lane, pack(a, 0)|pack(b, 1)<<16)
	}
}
