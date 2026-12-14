package cdna3

import (
	"log"
	"math"
	"math/bits"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

//nolint:gocyclo,funlen
func (u *ALU) runVOPC(state emu.InstEmuState) {
	inst := state.Inst()
	if inst.IsSdwa {
		compareByte(state)
		return
	}
	switch inst.Opcode {
	case 0x27:
		state.SetVCC(orderedHalfMask(state))
		// f32 special comparisons
	case 0x10:
		u.runVCmpClassF32(state)
	// f32 comparisons (0x40-0x4f range)
	case 0x41:
		u.runVCmpLtF32(state)
	case 0x42:
		u.runVCmpEqF32(state)
	case 0x43:
		u.runVCmpLeF32(state)
	case 0x44:
		u.runVCmpGtF32(state)
	case 0x45:
		u.runVCmpLgF32(state)
	case 0x46:
		u.runVCmpGeF32(state)
	// f32 unordered comparisons (0x47-0x4f range)
	case 0x47:
		u.runVCmpOF32(state)
	case 0x48:
		u.runVCmpUF32(state)
	case 0x49:
		u.runVCmpNgeF32(state)
	case 0x4a:
		u.runVCmpNlgF32(state)
	case 0x4b:
		u.runVCmpNgtF32(state)
	case 0x4c:
		u.runVCmpNleF32(state)
	case 0x4d:
		u.runVCmpNeqF32(state)
	case 0x4e:
		u.runVCmpNltF32(state)
	case 0x12:
		u.runVCmpClassF64(state)
	case 0x6b, 0x6d, 0x6e:
		u.runVCmpF64(state, nil)
	// i16 comparisons
	case 0xa4:
		u.runVCmpGtI16(state)
	// i32 comparisons (0xc0-0xc7 range)
	case 0xc1:
		u.runVCmpLtI32(state)
	case 0xc3:
		u.runVCmpLeI32(state)
	case 0xc4:
		u.runVCmpGtI32(state)
	case 0xc5:
		u.runVCmpLgI32(state)
	case 0xc6:
		u.runVCmpGeI32(state)
	// u32 comparisons (0xc8-0xcf range)
	case 0xc9:
		u.runVCmpLtU32(state)
	case 0xca:
		u.runVCmpEqU32(state)
	case 0xcb:
		u.runVCmpLeU32(state)
	case 0xcc:
		u.runVCmpGtU32(state)
	case 0xcd:
		u.runVCmpNeU32(state)
	case 0xce:
		u.runVCmpGeU32(state)
	case 0xe1, 0xe3, 0xe4, 0xe6:
		u.runVCmpSigned64(state)
	// u64 comparisons (0xe8-0xef range)
	case 0xe8:
		u.runVCmpFU64(state)
	case 0xe9:
		u.runVCmpLtU64(state)
	case 0xea:
		u.runVCmpEqU64(state)
	case 0xeb:
		u.runVCmpLeU64(state)
	case 0xec:
		u.runVCmpGtU64(state)
	case 0xed:
		u.runVCmpLgU64(state)
	case 0xee:
		u.runVCmpGeU64(state)
	case 0xef:
		u.runVCmpTruU64(state)
	default:
		log.Panicf("Opcode %d for VOPC format is not implemented", inst.Opcode)
	}
}

func (u *ALU) runVCmpLtF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 < src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpEqF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 == src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLeF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 <= src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGtF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 > src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLgF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 != src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGeF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 >= src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

// runVCmpOF32 sets the result when both operands are ordered (neither is NaN).
func (u *ALU) runVCmpOF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !math.IsNaN(float64(src0)) && !math.IsNaN(float64(src1)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

// runVCmpUF32 sets the result when either operand is unordered (NaN).
func (u *ALU) runVCmpUF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if math.IsNaN(float64(src0)) || math.IsNaN(float64(src1)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNgeF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !(src0 >= src1) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNlgF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !(src0 < src1 || src0 > src1) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNgtF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !(src0 > src1) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNleF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !(src0 <= src1) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNeqF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !(src0 == src1) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNltF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		if !(src0 < src1) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGtI16(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		// Extract 16-bit values and sign-extend to int32
		src0 := int16(state.ReadOperand(inst.Src0, i) & 0xFFFF)
		src1 := int16(state.ReadOperand(inst.Src1, i) & 0xFFFF)
		if src0 > src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLtI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 < src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLeI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 <= src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGtI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 > src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLgI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 != src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGeI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 >= src1 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLtU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if uint32(state.ReadOperand(inst.Src0, i)) < uint32(state.ReadOperand(inst.Src1, i)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpEqU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if uint32(state.ReadOperand(inst.Src0, i)) == uint32(state.ReadOperand(inst.Src1, i)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLeU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if uint32(state.ReadOperand(inst.Src0, i)) <= uint32(state.ReadOperand(inst.Src1, i)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGtU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if uint32(state.ReadOperand(inst.Src0, i)) > uint32(state.ReadOperand(inst.Src1, i)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpNeU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if uint32(state.ReadOperand(inst.Src0, i)) != uint32(state.ReadOperand(inst.Src1, i)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGeU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if uint32(state.ReadOperand(inst.Src0, i)) >= uint32(state.ReadOperand(inst.Src1, i)) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpFU64(state emu.InstEmuState) {
	// VCC is always 0 — all bits false
	state.SetVCC(0)
}

func (u *ALU) runVCmpLtU64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if state.ReadOperand(inst.Src0, i) < state.ReadOperand(inst.Src1, i) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpEqU64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if state.ReadOperand(inst.Src0, i) == state.ReadOperand(inst.Src1, i) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLeU64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if state.ReadOperand(inst.Src0, i) <= state.ReadOperand(inst.Src1, i) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGtU64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if state.ReadOperand(inst.Src0, i) > state.ReadOperand(inst.Src1, i) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpLgU64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if state.ReadOperand(inst.Src0, i) != state.ReadOperand(inst.Src1, i) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpGeU64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		if state.ReadOperand(inst.Src0, i) >= state.ReadOperand(inst.Src1, i) {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpTruU64(state emu.InstEmuState) {
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		// Always true
		vcc |= 1 << uint(i)
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVCmpClassF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		classMask := uint32(state.ReadOperand(inst.Src1, i))

		// IEEE754 class bits:
		// 0: signaling NaN
		// 1: quiet NaN
		// 2: negative infinity
		// 3: negative normal
		// 4: negative denormal
		// 5: negative zero
		// 6: positive zero
		// 7: positive denormal
		// 8: positive normal
		// 9: positive infinity

		var class uint32
		if math.IsNaN(float64(src0)) {
			// Treat all NaN as quiet NaN (bit 1)
			class = 1 << 1
		} else if math.IsInf(float64(src0), -1) {
			class = 1 << 2 // negative infinity
		} else if math.IsInf(float64(src0), 1) {
			class = 1 << 9 // positive infinity
		} else if src0 == 0 {
			if math.Signbit(float64(src0)) {
				class = 1 << 5 // negative zero
			} else {
				class = 1 << 6 // positive zero
			}
		} else {
			// Check for denormals
			bits := math.Float32bits(src0)
			exp := (bits >> 23) & 0xFF
			if exp == 0 {
				// Denormal
				if math.Signbit(float64(src0)) {
					class = 1 << 4 // negative denormal
				} else {
					class = 1 << 7 // positive denormal
				}
			} else {
				// Normal
				if math.Signbit(float64(src0)) {
					class = 1 << 3 // negative normal
				} else {
					class = 1 << 8 // positive normal
				}
			}
		}

		if (class & classMask) != 0 {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

// V_CMP_CLASS orders NaNs first, then -Inf through +Inf. Keep raw
// fraction bits to distinguish signaling and quiet NaNs.
func f64ClassMask(x uint64) uint64 {
	exponent, frac := (x>>52)&0x7ff, x&((1<<52)-1)
	var class uint
	switch {
	case exponent == 0x7ff && frac != 0:
		return 1 << (frac >> 51)
	case exponent == 0x7ff:
		class = 9
	case exponent != 0:
		class = 8
	case frac != 0:
		class = 7
	default:
		class = 6
	}
	if x>>63 != 0 {
		class = 11 - class
	}
	return 1 << class
}

func (u *ALU) runVCmpClassF64(state emu.InstEmuState) {
	inst := state.Inst()
	var mask uint64
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		x := math.Float64bits(readF64Operand(state, inst.Src0, lane))
		if f64ClassMask(x)&state.ReadOperand(inst.Src1, lane) != 0 {
			mask |= 1 << lane
		}
	}
	state.SetVCC(mask)
}

func (u *ALU) runVCmpF64(state emu.InstEmuState, dst *insts.Operand) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float64frombits(readModifiedF64(state, inst.Src0, i, 0))
		src1 := math.Float64frombits(readModifiedF64(state, inst.Src1, i, 1))
		match := src0 == src1
		switch inst.Opcode {
		case 0x6b:
			match = !(src0 > src1)
		case 0x6d:
			match = src0 != src1
		case 0x6e:
			match = !(src0 < src1)
		}
		if match {
			vcc |= 1 << uint(i)
		}
	}
	if dst != nil {
		state.WriteOperand(dst, 0, vcc)
	} else {
		state.SetVCC(vcc)
	}
}

func (u *ALU) runVCmpSigned64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := int64(state.ReadOperand(inst.Src0, i))
		src1 := int64(state.ReadOperand(inst.Src1, i))
		var match bool
		switch inst.Opcode {
		case 0xe1:
			match = src0 < src1
		case 0xe3:
			match = src0 <= src1
		case 0xe4:
			match = src0 > src1
		case 0xe6:
			match = src0 >= src1
		}
		if match {
			vcc |= 1 << uint(i)
		}
	}
	state.SetVCC(vcc)
}

func compareByte(state emu.InstEmuState) {
	i := state.Inst()
	shift := bits.TrailingZeros32(uint32(i.Src0Sel))
	eq := i.Opcode == 0xaa || i.Opcode == 0xca
	var mask uint64
	for active := state.EXEC(); active != 0; active &= active - 1 {
		lane := bits.TrailingZeros64(active)
		a := state.ReadOperand(i.Src0, lane) >> shift & 255
		b := state.ReadOperand(i.Src1, lane)
		if i.Opcode == 0xaa || i.Opcode == 0xad {
			b &= 0xffff
		}
		if (a == b) == eq {
			mask |= 1 << lane
		}
	}
	state.WriteOperand(i.Dst, 0, mask)
}

// Sign and absolute-value modifiers cannot change whether a half is NaN.
func orderedHalfMask(state emu.InstEmuState) uint64 {
	inst := state.Inst()
	var result uint64
	for active := state.EXEC(); active != 0; active &= active - 1 {
		lane := bits.TrailingZeros64(active)
		a := state.ReadOperand(inst.Src0, lane)
		b := state.ReadOperand(inst.Src1, lane)
		if a&0x7fff <= 0x7c00 && b&0x7fff <= 0x7c00 {
			result |= 1 << lane
		}
	}
	return result
}
