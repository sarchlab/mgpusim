package cdna3

import "github.com/sarchlab/mgpusim/v5/amd/emu"

// Capture the row before writing any lane. The destination may alias src0.
func runRowDPP(state emu.InstEmuState) {
	inst := state.Inst()
	var source [64]uint64
	for lane := range 64 {
		if state.EXEC()&(1<<lane) != 0 {
			source[lane] = state.ReadOperand(inst.Src0, lane)
		}
	}
	n := int(inst.DPPControl & 15)
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		col := lane % 16
		switch inst.DPPControl >> 4 {
		case 0x10:
			col += n
		case 0x11:
			col -= n
		case 0x12:
			col = (col - n) & 15
		case 0x15:
			col = n
		}
		var value uint64
		src := lane/16*16 + col
		if col >= 0 && col < 16 && state.EXEC()&(1<<src) != 0 {
			value = source[src]
		} else if !inst.DPPBound {
			continue
		}
		if inst.Src1 != nil {
			value |= state.ReadOperand(inst.Src1, lane)
		}
		state.WriteOperand(inst.Dst, lane, value)
	}
}
