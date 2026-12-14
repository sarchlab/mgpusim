package cdna3

import (
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
)

// A negative index selects an out-of-bound lane. MI300 ISA table 93
// defines row_bcast:15 for every row after the first, including row 2.
func dppSource(c uint16, lane int) int {
	n := int(c & 15)
	switch {
	case c < 256:
		return lane&^3 + int(c>>(2*(lane%4))&3)
	case c < 0x110:
		if lane%16+n < 16 {
			return lane + n
		}
	case c < 0x120:
		if lane%16 >= n {
			return lane - n
		}
	case c < 0x130:
		return lane&^15 + (lane-n)&15
	case c == 0x140:
		return lane ^ 15
	case c == 0x141:
		return lane ^ 7
	case c == 0x142 && lane >= 16:
		return (lane &^ 15) - 1
	case c == 0x143 && lane >= 32:
		return 31
	case c >= 0x150:
		return lane&^15 + n
	}
	return -1
}

// Snapshot sources before writing any lane. The destination may alias src0.
func runRowDPP(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var source [64]uint64
	for lane := range 64 {
		if exec&(1<<lane) != 0 {
			source[lane] = state.ReadOperand(inst.Src0, lane)
		}
	}
	for lane := range 64 {
		if exec&(1<<lane) == 0 || inst.DPPRowMask&(1<<(lane/16)) == 0 || inst.DPPBankMask&(1<<(lane%16/4)) == 0 {
			continue
		}
		src := dppSource(inst.DPPControl, lane)
		var value uint64
		if src >= 0 && exec&(1<<src) != 0 {
			value = source[src]
		} else if !inst.DPPBound {
			continue
		}
		if inst.Src1 != nil {
			b := state.ReadOperand(inst.Src1, lane)
			switch inst.Opcode {
			case 52:
				value = uint64(uint32(value) + uint32(b))
			case 12: // v_min_i32
				value = uint64(uint32(min(int32(value), int32(b))))
			case 20:
				value |= b
			case 1:
				value = uint64(math.Float32bits(math.Float32frombits(uint32(value)) + math.Float32frombits(uint32(b))))
			case 11:
				x, y := math.Float32frombits(uint32(value)), math.Float32frombits(uint32(b))
				if math.IsNaN(float64(x)) {
					value = b
				} else if !math.IsNaN(float64(y)) {
					value = uint64(math.Float32bits(max(x, y)))
				}
			}
		}
		state.WriteOperand(inst.Dst, lane, value)
	}
}
