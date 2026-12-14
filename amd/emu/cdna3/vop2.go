package cdna3

import (
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/bitops"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

//nolint:gocyclo,funlen
func (u *ALU) runVOP2(state emu.InstEmuState) {
	inst := state.Inst()
	switch inst.Opcode {
	case 0:
		u.runVCNDMASKB32(state)
	case 1:
		u.runVADDF32(state)
	case 2:
		u.runVSUBF32(state)
	case 3:
		u.runVSUBREVF32(state)
	case 4:
		u.runVFMACF64(state)
	case 5:
		u.runVMULF32(state)
	case 6:
		u.runVMULI32I24(state)
	case 8, 38, 39, 41:
		u.runNarrowUnsigned(state)
	case 10:
		u.runVMINF32(state)
	case 11:
		u.runVMAXF32(state)
	case 12:
		u.runVMINI32(state)
	case 13:
		u.runVMAXI32(state)
	case 14:
		u.runVMINU32(state)
	case 15:
		u.runVMAXU32(state)
	case 16:
		u.runVLSHRREVB32(state)
	case 17:
		u.runVASHRREVI32(state)
	case 18:
		u.runVLSHLREVB32(state)
	case 19:
		u.runVANDB32(state)
	case 20:
		u.runVORB32(state)
	case 21:
		u.runVXORB32(state)
	case 22:
		u.runVMACF32(state)
	case 23:
		u.runVFMAMKF32(state)
	case 24:
		u.runVFMAAKF32(state)
	case 25:
		u.runVADDI32(state) // v_add_u32 with VCC carry out
	case 26:
		u.runVSUBI32(state) // v_sub_u32 with VCC borrow out
	case 27:
		u.runVSUBREVI32(state) // v_subrev_u32 with VCC borrow out
	case 28:
		u.runVADDCU32(state)
	case 29:
		u.runVSUBBU32(state)
	case 30:
		u.runVSUBBREVU32(state)
	case 31, 45:
		u.runHalfArithmetic(state)
	case 42:
		u.runVLSHLREVB16(state)
	case 43:
		u.runVLSHRREVB16(state)
	case 52:
		u.runVADDU32(state)
	case 53:
		u.runVSUBU32(state)
	case 54:
		u.runVSUBREVU32(state)
	case 59:
		u.runVFMACF32(state)
	default:
		log.Panicf("Opcode %d for VOP2 format is not implemented", inst.Opcode)
	}
}

func (u *ALU) runVCNDMASKB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	vcc := state.VCC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		operand, sel, extend := inst.Src0, inst.Src0Sel, inst.Src0Sext
		if vcc&(1<<uint(i)) != 0 {
			operand, sel, extend = inst.Src1, inst.Src1Sel, inst.Src1Sext
		}
		result := uint32(state.ReadOperand(operand, i))
		if inst.IsSdwa {
			result = u.sdwaRead(result, sel, extend)
			result = u.sdwaDstSelect(uint32(state.ReadOperand(inst.Dst, i)), result, inst.DstSel, inst.DstUnused)
		}
		state.WriteOperand(inst.Dst, i, uint64(result))
	}
}

func (u *ALU) runVADDF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := src0 + src1
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVSUBF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := src0 - src1
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVSUBREVF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := src1 - src0
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVMULF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := src0 * src1
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVMULI32I24(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	const signExtMask int32 = -16777216 // 0xFF000000 as signed int32
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := int32(state.ReadOperand(inst.Src0, i)) & 0x00FFFFFF
		if src0&0x00800000 != 0 {
			src0 |= signExtMask
		}
		src1 := int32(state.ReadOperand(inst.Src1, i)) & 0x00FFFFFF
		if src1&0x00800000 != 0 {
			src1 |= signExtMask
		}
		state.WriteOperand(inst.Dst, i, uint64(emu.Int32ToBits(src0*src1)))
	}
}

// SDWA selects each input before the opcode narrows it to 16 or 24 bits.
func (u *ALU) runNarrowUnsigned(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for lane := range 64 {
		if exec&(1<<lane) == 0 {
			continue
		}
		a := uint32(state.ReadOperand(inst.Src0, lane))
		b := uint32(state.ReadOperand(inst.Src1, lane))
		if inst.IsSdwa {
			a = u.sdwaRead(a, inst.Src0Sel, inst.Src0Sext)
			b = u.sdwaRead(b, inst.Src1Sel, inst.Src1Sext)
		}
		var result uint32
		switch inst.Opcode {
		case 8, 264: // v_mul_u32_u24, VOP2 and VOP3
			result = (a & 0xffffff) * (b & 0xffffff)
		case 38: // v_add_u16
			result = uint32(uint16(a + b))
		case 39: // v_sub_u16
			result = uint32(uint16(a - b))
		case 41: // v_mul_lo_u16
			result = uint32(uint16(a * b))
		}
		if inst.IsSdwa {
			old := uint32(state.ReadOperand(inst.Dst, lane))
			result = u.sdwaDstSelect(old, result, inst.DstSel, inst.DstUnused)
		}
		state.WriteOperand(inst.Dst, lane, uint64(result))
	}
}

func (u *ALU) runVMINF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := float32(math.Min(float64(src0), float64(src1)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVMAXF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(applyF32Modifier(state.ReadOperand(inst.Src0, i), 0, inst)))
		src1 := math.Float32frombits(uint32(applyF32Modifier(state.ReadOperand(inst.Src1, i), 1, inst)))
		dst := float32(math.Max(float64(src0), float64(src1)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVMINI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 < src1 {
			state.WriteOperand(inst.Dst, i, uint64(emu.Int32ToBits(src0)))
		} else {
			state.WriteOperand(inst.Dst, i, uint64(emu.Int32ToBits(src1)))
		}
	}
}

func (u *ALU) runVMAXI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		if src0 > src1 {
			state.WriteOperand(inst.Dst, i, uint64(emu.Int32ToBits(src0)))
		} else {
			state.WriteOperand(inst.Dst, i, uint64(emu.Int32ToBits(src1)))
		}
	}
}

func (u *ALU) runVMINU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		if src0 < src1 {
			state.WriteOperand(inst.Dst, i, uint64(src0))
		} else {
			state.WriteOperand(inst.Dst, i, uint64(src1))
		}
	}
}

func (u *ALU) runVMAXU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		if src0 > src1 {
			state.WriteOperand(inst.Dst, i, uint64(src0))
		} else {
			state.WriteOperand(inst.Dst, i, uint64(src1))
		}
	}
}

func (u *ALU) runVLSHRREVB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i)) & 0x1F
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		state.WriteOperand(inst.Dst, i, uint64(src1>>src0))
	}
}

func (u *ALU) runVLSHRREVB16(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for lane := 0; lane < 64; lane++ {
		if exec&(1<<uint(lane)) == 0 {
			continue
		}
		shift := uint32(state.ReadOperand(inst.Src0, lane))
		value := uint32(state.ReadOperand(inst.Src1, lane))
		if inst.IsSdwa {
			shift = u.sdwaRead(shift, inst.Src0Sel, inst.Src0Sext)
			value = u.sdwaRead(value, inst.Src1Sel, inst.Src1Sext)
		}
		result := uint32(uint16(value) >> (shift & 15))
		if inst.IsSdwa {
			old := uint32(state.ReadOperand(inst.Dst, lane))
			result = u.sdwaDstSelect(old, result, inst.DstSel, inst.DstUnused)
		}
		state.WriteOperand(inst.Dst, lane, uint64(result))
	}
}

func (u *ALU) runVASHRREVI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i)) & 0x1F
		src1 := emu.AsInt32(uint32(state.ReadOperand(inst.Src1, i)))
		state.WriteOperand(inst.Dst, i, uint64(emu.Int32ToBits(src1>>src0)))
	}
}

func (u *ALU) runVLSHLREVB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		shift := uint32(state.ReadOperand(inst.Src0, i))
		value := uint32(state.ReadOperand(inst.Src1, i))
		if inst.IsSdwa {
			shift = u.sdwaRead(shift, inst.Src0Sel, inst.Src0Sext)
			value = u.sdwaRead(value, inst.Src1Sel, inst.Src1Sext)
		}
		result := value << (shift & 31)
		if inst.IsSdwa {
			result = u.sdwaDstSelect(uint32(state.ReadOperand(inst.Dst, i)), result, inst.DstSel, inst.DstUnused)
		}
		state.WriteOperand(inst.Dst, i, uint64(result))
	}
}

func (u *ALU) runVANDB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	if !inst.IsSdwa {
		for i := 0; i < 64; i++ {
			if exec&(1<<uint(i)) == 0 {
				continue
			}
			state.WriteOperand(inst.Dst, i,
				state.ReadOperand(inst.Src0, i)&state.ReadOperand(inst.Src1, i))
		}
	} else {
		for i := 0; i < 64; i++ {
			if exec&(1<<uint(i)) == 0 {
				continue
			}
			src0 := u.sdwaRead(uint32(state.ReadOperand(inst.Src0, i)), inst.Src0Sel, inst.Src0Sext)
			src1 := u.sdwaRead(uint32(state.ReadOperand(inst.Src1, i)), inst.Src1Sel, inst.Src1Sext)
			dst := src0 & src1
			dst = u.sdwaDstSelect(uint32(state.ReadOperand(inst.Dst, i)), dst, inst.DstSel, inst.DstUnused)
			state.WriteOperand(inst.Dst, i, uint64(dst))
		}
	}
}

func (u *ALU) runVORB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	if !inst.IsSdwa {
		for i := 0; i < 64; i++ {
			if exec&(1<<uint(i)) == 0 {
				continue
			}
			state.WriteOperand(inst.Dst, i,
				state.ReadOperand(inst.Src0, i)|state.ReadOperand(inst.Src1, i))
		}
	} else {
		for i := 0; i < 64; i++ {
			if exec&(1<<uint(i)) == 0 {
				continue
			}
			src0 := u.sdwaRead(uint32(state.ReadOperand(inst.Src0, i)), inst.Src0Sel, inst.Src0Sext)
			src1 := u.sdwaRead(uint32(state.ReadOperand(inst.Src1, i)), inst.Src1Sel, inst.Src1Sext)
			dst := src0 | src1
			dst = u.sdwaDstSelect(uint32(state.ReadOperand(inst.Dst, i)), dst, inst.DstSel, inst.DstUnused)
			state.WriteOperand(inst.Dst, i, uint64(dst))
		}
	}
}

func (u *ALU) runVXORB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	if !inst.IsSdwa {
		for i := 0; i < 64; i++ {
			if exec&(1<<uint(i)) == 0 {
				continue
			}
			state.WriteOperand(inst.Dst, i,
				state.ReadOperand(inst.Src0, i)^state.ReadOperand(inst.Src1, i))
		}
	} else {
		for i := 0; i < 64; i++ {
			if exec&(1<<uint(i)) == 0 {
				continue
			}
			src0 := u.sdwaRead(uint32(state.ReadOperand(inst.Src0, i)), inst.Src0Sel, inst.Src0Sext)
			src1 := u.sdwaRead(uint32(state.ReadOperand(inst.Src1, i)), inst.Src1Sel, inst.Src1Sext)
			dst := src0 ^ src1
			dst = u.sdwaDstSelect(uint32(state.ReadOperand(inst.Dst, i)), dst, inst.DstSel, inst.DstUnused)
			state.WriteOperand(inst.Dst, i, uint64(dst))
		}
	}
}

func (u *ALU) runVMACF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := math.Float32frombits(uint32(state.ReadOperand(inst.Dst, i)))
		dst = src0*src1 + dst
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

// runVFMAMKF32 implements CDNA3 v_fmamk_f32 (opcode 23)
// D = S0 * K + S1
func (u *ALU) runVFMAMKF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	k := math.Float32frombits(uint32(state.ReadOperand(inst.Src2, 0)))
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := bitops.FMAF32(src0, k, src1)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

// runVFMAAKF32 implements CDNA3 v_fmaak_f32 (opcode 24)
// D = S0 * S1 + K
func (u *ALU) runVFMAAKF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	k := math.Float32frombits(uint32(state.ReadOperand(inst.Src2, 0)))
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		src1 := math.Float32frombits(uint32(state.ReadOperand(inst.Src1, i)))
		dst := bitops.FMAF32(src0, src1, k)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVADDI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := state.ReadOperand(inst.Src0, i)
		src1 := state.ReadOperand(inst.Src1, i)
		result := src0 + src1
		state.WriteOperand(inst.Dst, i, result&0xFFFFFFFF)
		if result > 0xFFFFFFFF {
			vcc |= (1 << uint(i))
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVSUBI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		result := src0 - src1
		state.WriteOperand(inst.Dst, i, uint64(result))
		if src1 > src0 {
			vcc |= (1 << uint(i))
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVSUBREVI32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var vcc uint64
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		result := src1 - src0
		state.WriteOperand(inst.Dst, i, uint64(result))
		if src0 > src1 {
			vcc |= (1 << uint(i))
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVADDCU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	vcc := state.VCC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := state.ReadOperand(inst.Src0, i)
		src1 := state.ReadOperand(inst.Src1, i)
		carry := (vcc >> uint(i)) & 1
		result := src0 + src1 + carry
		state.WriteOperand(inst.Dst, i, result&0xFFFFFFFF)
		if result > 0xFFFFFFFF {
			vcc |= (1 << uint(i))
		} else {
			vcc &= ^(uint64(1) << uint(i))
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVSUBBU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	vcc := state.VCC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := state.ReadOperand(inst.Src0, i)
		src1 := state.ReadOperand(inst.Src1, i)
		borrow := (vcc >> uint(i)) & 1
		result := src0 - src1 - borrow
		state.WriteOperand(inst.Dst, i, result&0xFFFFFFFF)
		if src1+borrow > src0 {
			vcc |= (1 << uint(i))
		} else {
			vcc &= ^(uint64(1) << uint(i))
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVSUBBREVU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	vcc := state.VCC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := state.ReadOperand(inst.Src0, i)
		src1 := state.ReadOperand(inst.Src1, i)
		borrow := (vcc >> uint(i)) & 1
		result := src1 - src0 - borrow
		state.WriteOperand(inst.Dst, i, result&0xFFFFFFFF)
		if src0+borrow > src1 {
			vcc |= (1 << uint(i))
		} else {
			vcc &= ^(uint64(1) << uint(i))
		}
	}
	state.SetVCC(vcc)
}

func (u *ALU) runVLSHLREVB16(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint16(state.ReadOperand(inst.Src0, i)) & 0x0F
		src1 := uint16(state.ReadOperand(inst.Src1, i))
		state.WriteOperand(inst.Dst, i, uint64(src1<<src0))
	}
}

// runVSUBU32 implements v_sub_u32 (simple unsigned 32-bit sub, no borrow output)
func (u *ALU) runVSUBU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		state.WriteOperand(inst.Dst, i, uint64(src0-src1))
	}
}

// runVSUBREVU32 implements v_subrev_u32 (simple unsigned 32-bit subrev, no borrow output)
func (u *ALU) runVSUBREVU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		state.WriteOperand(inst.Dst, i, uint64(src1-src0))
	}
}

// VOP2 expands a floating-point literal by placing its bits in the high word
// of the double. Float inline constants are represented as Go float64 values.
func readF64Operand(state emu.InstEmuState, operand *insts.Operand, lane int) float64 {
	switch operand.OperandType {
	case insts.FloatOperand:
		if operand.Code == 248 {
			// CDNA3 inline 1/(2π) uses the ISA's exact double encoding.
			return math.Float64frombits(0x3fc45f306dc9c882)
		}
		return operand.FloatValue
	case insts.LiteralConstant:
		return math.Float64frombits(uint64(operand.LiteralConstant) << 32)
	default:
		return math.Float64frombits(state.ReadOperand(operand, lane))
	}
}

func (u *ALU) runVFMACF64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for lane := 0; lane < 64; lane++ {
		if exec&(1<<uint(lane)) == 0 {
			continue
		}
		a := readF64Operand(state, inst.Src0, lane)
		b := readF64Operand(state, inst.Src1, lane)
		acc := readF64Operand(state, inst.Dst, lane)
		state.WriteOperand(inst.Dst, lane, math.Float64bits(math.FMA(a, b, acc)))
	}
}

// runVFMACF32 implements v_fmac_f32 (fused multiply-add, dst = src0 * src1 + dst)
func (u *ALU) runVFMACF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := math.Float32frombits(uint32(applyF32Modifier(state.ReadOperand(inst.Src0, i), 0, inst)))
		src1 := math.Float32frombits(uint32(applyF32Modifier(state.ReadOperand(inst.Src1, i), 1, inst)))
		dst := math.Float32frombits(uint32(state.ReadOperand(inst.Dst, i)))
		dst = bitops.FMAF32(src0, src1, dst)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

// runVADDU32 implements v_add_u32 (simple unsigned 32-bit add, no carry output)
func (u *ALU) runVADDU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := uint32(state.ReadOperand(inst.Src0, i))
		src1 := uint32(state.ReadOperand(inst.Src1, i))
		sum := src0 + src1
		if inst.Clamp && sum < src0 {
			sum = math.MaxUint32
		}
		state.WriteOperand(inst.Dst, i, uint64(sum))
	}
}

// The unmodified half instructions read and write the low 16 bits.
func (u *ALU) runHalfArithmetic(state emu.InstEmuState) {
	i := state.Inst()
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		read := func(src *insts.Operand, sel insts.SDWASelect) float32 {
			if src.OperandType == insts.FloatOperand {
				return math.Float32frombits(uint32(state.ReadOperand(src, lane)))
			}
			value := uint32(state.ReadOperand(src, lane))
			if i.IsSdwa {
				value = u.sdwaSrcSelect(value, sel)
			}
			return float16ToFloat32(uint16(value))
		}
		a, b := read(i.Src0, i.Src0Sel), read(i.Src1, i.Src1Sel)
		result := a + b
		if i.Opcode != 31 {
			result = maxNumber(a, b)
			if i.Src2 != nil {
				result = maxNumber(result, read(i.Src2, 0))
			}
		}
		bits := uint32(float32ToFloat16(result))
		if i.IsSdwa {
			bits = u.sdwaDstSelect(uint32(state.ReadOperand(i.Dst, lane)), bits, i.DstSel, i.DstUnused)
		}
		state.WriteOperand(i.Dst, lane, uint64(bits))
	}
}

func maxNumber(a, b float32) float32 {
	if math.IsNaN(float64(a)) {
		return b
	}
	if math.IsNaN(float64(b)) {
		return a
	}
	return max(a, b)
}
