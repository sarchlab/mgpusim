package cdna3

import (
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

//nolint:gocyclo,funlen
func (u *ALU) runVOP1(state emu.InstEmuState) {
	inst := state.Inst()
	switch inst.Opcode {
	case 0: // v_nop
		return
	case 1, 56:
		u.runVMOV(state)
	case 2:
		u.runVREADFIRSTLANEB32(state)
	case 3:
		u.runVCVTI32F64(state)
	case 4:
		u.runVCVTF64I32(state)
	case 21:
		u.runVCVTU32F64(state)
	case 22:
		u.runVCVTF64U32(state)
	case 5:
		u.runVCVTF32I32(state)
	case 6:
		u.runVCVTF32U32(state)
	case 7:
		u.runVCVTU32F32(state)
	case 8:
		u.runVCVTI32F32(state)
	case 10:
		u.runVCVTF16F32(state)
	case 11:
		u.runVCVTF32F16(state)
	case 15:
		u.runVCVTF32F64(state)
	case 16:
		u.runVCVTF64F32(state)
	case 17:
		u.runVCVTF32UBYTE0(state)
	case 25:
		u.runRoundF64(state)
	case 28:
		u.runTRUNKF32(state)
	case 30:
		u.runRNDNEF32(state)
	case 31:
		u.runFloorF32(state)
	case 32:
		u.runEXPF32(state)
	case 33:
		u.runLOGF32(state)
	case 34, 35:
		u.runVRCPIFLAGF32(state)
	case 36:
		u.runVRSQF32(state)
	case 37, 38:
		u.runVRCPF64(state)
	case 39:
		u.runVSQRTF32(state)
	case 41, 42:
		u.runTrigF32(state)
	case 43:
		u.runVNOTB32(state)
	case 44:
		u.runBFREVB32(state)
	case 45:
		u.runVFFBHU32(state)
	case 46:
		for lane := range 64 {
			if state.EXEC()&(1<<lane) != 0 {
				state.WriteOperand(inst.Dst, lane, firstSetBit(state.ReadOperand(inst.Src0, lane)&0xffffffff))
			}
		}
	case 48: // v_frexp_exp_i32_f64
		for lane := range 64 {
			if state.EXEC()&(1<<lane) != 0 {
				_, power := math.Frexp(readF64Operand(state, inst.Src0, lane))
				state.WriteOperand(inst.Dst, lane, uint64(uint32(power)))
			}
		}
	case 51:
		u.runFrexpF32(state, true)
	case 52:
		u.runFrexpF32(state, false)
	case 76:
		u.runLogLegacyF32(state)
	case 82:
		runAccumulatorMove(state)
	default:
		log.Panicf("Opcode %d for VOP1 format is not implemented", inst.Opcode)
	}
}

func (u *ALU) runVCVTU32F64(state emu.InstEmuState) {
	inst := state.Inst()
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		x := readF64Operand(state, inst.Src0, lane)
		var dst uint32
		if x >= math.MaxUint32 {
			dst = math.MaxUint32
		} else if x > 0 {
			dst = uint32(x)
		}
		state.WriteOperand(inst.Dst, lane, uint64(dst))
	}
}

func (u *ALU) runVMOV(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := state.ReadOperand(inst.Src0, i)
		if inst.Opcode == 56 && inst.Src0.OperandType == insts.FloatOperand {
			src0 = math.Float64bits(readF64Operand(state, inst.Src0, i))
		}
		state.WriteOperand(inst.Dst, i, src0)
	}
}

func (u *ALU) runVREADFIRSTLANEB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	var laneid int
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		laneid = i
		break
	}

	src0 := state.ReadOperand(inst.Src0, laneid)
	for i := 0; i < 64; i++ {
		state.WriteOperand(inst.Dst, i, src0)
	}
}

func (u *ALU) runVCVTF64I32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float64(src)
		state.WriteOperand(inst.Dst, i, math.Float64bits(dst))
	}
}

func (u *ALU) runVCVTF64U32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := uint32(state.ReadOperand(inst.Src0, i))
		dst := float64(src)
		state.WriteOperand(inst.Dst, i, math.Float64bits(dst))
	}
}

func (u *ALU) runVCVTF32I32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := emu.AsInt32(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(src)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVCVTF32U32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := uint32(state.ReadOperand(inst.Src0, i))
		dst := float32(src)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVCVTU32F32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		if src < 0 {
			state.WriteOperand(inst.Dst, i, 0)
		} else if src >= float32(math.MaxUint32) {
			state.WriteOperand(inst.Dst, i, math.MaxUint32)
		} else {
			state.WriteOperand(inst.Dst, i, uint64(uint32(src)))
		}
	}
}

func (u *ALU) runVCVTI32F32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		bits := applyF32Modifier(state.ReadOperand(inst.Src0, i), 0, inst)
		src := math.Float32frombits(uint32(bits))
		dst := emu.Int32ToBits(int32FromFloat(float64(src)))
		if inst.IsSdwa {
			dst = u.sdwaDstSelect(0, dst, inst.DstSel, inst.DstUnused)
		}
		state.WriteOperand(inst.Dst, i, uint64(dst))
	}
}

func (u *ALU) runVCVTF16F32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		f16bits := uint32(float32ToFloat16(src))
		if inst.IsSdwa {
			f16bits = u.sdwaDstSelect(uint32(state.ReadOperand(inst.Dst, i)), f16bits, inst.DstSel, inst.DstUnused)
		}
		state.WriteOperand(inst.Dst, i, uint64(f16bits))
	}
}

// float32ToFloat16 converts a float32 to IEEE-754 half precision using
// round-to-nearest-even, matching the CPU reference used by the benchmarks.
func float32ToFloat16(f float32) uint16 {
	bits := math.Float32bits(f)
	sign := uint16((bits >> 16) & 0x8000)
	exp := int32((bits>>23)&0xFF) - 127 + 15
	mant := bits & 0x7FFFFF

	if (bits & 0x7FFFFFFF) == 0 {
		return sign
	}
	if ((bits >> 23) & 0xFF) == 0xFF {
		// Inf / NaN
		if mant != 0 {
			return sign | 0x7E00 // NaN
		}
		return sign | 0x7C00 // Inf
	}

	if exp >= 0x1F {
		return sign | 0x7C00 // overflow -> Inf
	}
	if exp <= 0 {
		if exp < -10 {
			return sign // underflow to zero
		}
		// Subnormal half.
		mant |= 0x800000
		shift := uint32(14 - exp)
		half := mant >> shift
		rem := mant & ((1 << shift) - 1)
		halfway := uint32(1) << (shift - 1)
		if rem > halfway || (rem == halfway && (half&1) == 1) {
			half++
		}
		return sign | uint16(half)
	}

	half := uint16(exp<<10) | uint16(mant>>13)
	rem := mant & 0x1FFF
	if rem > 0x1000 || (rem == 0x1000 && (half&1) == 1) {
		half++
	}
	return sign | half
}

// float16ToFloat32 converts an IEEE-754 half-precision value to float32.
func float16ToFloat32(h uint16) float32 {
	sign := uint32(h&0x8000) << 16
	exp := uint32(h>>10) & 0x1F
	mant := uint32(h & 0x03FF)

	switch {
	case exp == 0 && mant == 0:
		return math.Float32frombits(sign)
	case exp == 0x1F:
		// Inf / NaN
		return math.Float32frombits(sign | 0x7F800000 | (mant << 13))
	case exp == 0:
		// Subnormal half: normalize.
		e := -1
		m := mant
		for (m & 0x0400) == 0 {
			m <<= 1
			e--
		}
		m &= 0x03FF
		exp32 := uint32(127-15+e+2) << 23
		return math.Float32frombits(sign | exp32 | (m << 13))
	default:
		exp32 := (exp + (127 - 15)) << 23
		return math.Float32frombits(sign | exp32 | (mant << 13))
	}
}

func (u *ALU) runVCVTF32F64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float64frombits(state.ReadOperand(inst.Src0, i))
		dst := float32(src)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVCVTF64F32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := applyF32Modifier(state.ReadOperand(inst.Src0, i), 0, inst)
		dst := float64(math.Float32frombits(uint32(src)))
		state.WriteOperand(inst.Dst, i, math.Float64bits(dst))
	}
}

func (u *ALU) runVCVTF32UBYTE0(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := uint8(state.ReadOperand(inst.Src0, i) & 0xFF)
		dst := float32(src)
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runTRUNKF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(math.Trunc(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runRNDNEF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(math.RoundToEven(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runEXPF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(math.Exp2(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runLOGF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(math.Log2(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVRCPIFLAGF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := 1.0 / src
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(float32(dst))))
	}
}

func (u *ALU) runVRSQF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(1.0 / math.Sqrt(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVRCPF64(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := readF64Operand(state, inst.Src0, i)
		if inst.Opcode == 38 {
			src = math.Sqrt(src)
		}
		dst := 1.0 / src
		state.WriteOperand(inst.Dst, i, math.Float64bits(dst))
	}
}

func (u *ALU) runVSQRTF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(math.Sqrt(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runVNOTB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src0 := state.ReadOperand(inst.Src0, i)
		state.WriteOperand(inst.Dst, i, ^src0)
	}
}

func (u *ALU) runBFREVB32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := uint32(state.ReadOperand(inst.Src0, i))
		var dst uint32
		for j := 0; j < 32; j++ {
			if (src & (1 << j)) != 0 {
				dst |= 1 << (31 - j)
			}
		}
		state.WriteOperand(inst.Dst, i, uint64(dst))
	}
}

func (u *ALU) runVFFBHU32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := uint32(state.ReadOperand(inst.Src0, i))
		if src == 0 {
			state.WriteOperand(inst.Dst, i, 0xFFFFFFFF)
		} else {
			pos := uint32(0)
			for bit := 31; bit >= 0; bit-- {
				if (src & (1 << uint(bit))) != 0 {
					pos = uint32(31 - bit)
					break
				}
			}
			state.WriteOperand(inst.Dst, i, uint64(pos))
		}
	}
}

func (u *ALU) runLogLegacyF32(state emu.InstEmuState) {
	inst := state.Inst()
	exec := state.EXEC()
	for i := 0; i < 64; i++ {
		if exec&(1<<uint(i)) == 0 {
			continue
		}
		src := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, i)))
		dst := float32(math.Log2(float64(src)))
		state.WriteOperand(inst.Dst, i, uint64(math.Float32bits(dst)))
	}
}

func (u *ALU) runFrexpF32(state emu.InstEmuState, exponent bool) {
	inst := state.Inst()
	exec := state.EXEC()
	for lane := 0; lane < 64; lane++ {
		if exec&(1<<uint(lane)) == 0 {
			continue
		}
		src := applyF32Modifier(state.ReadOperand(inst.Src0, lane), 0, inst)
		value := float64(math.Float32frombits(uint32(src)))
		mantissa, power := math.Frexp(value)
		if exponent {
			state.WriteOperand(inst.Dst, lane, uint64(uint32(power)))
		} else if math.IsNaN(value) || math.IsInf(value, 0) {
			state.WriteOperand(inst.Dst, lane, uint64(uint32(src)))
		} else {
			state.WriteOperand(inst.Dst, lane, uint64(math.Float32bits(float32(mantissa))))
		}
	}
}

func int32FromFloat(value float64) int32 {
	switch {
	case math.IsNaN(value):
		return 0
	case value <= math.MinInt32:
		return math.MinInt32
	case value >= math.MaxInt32:
		return math.MaxInt32
	default:
		return int32(value)
	}
}

func (u *ALU) runVCVTI32F64(state emu.InstEmuState) {
	inst := state.Inst()
	for lane := 0; lane < 64; lane++ {
		if state.EXEC()&(1<<uint(lane)) != 0 {
			value := readF64Operand(state, inst.Src0, lane)
			state.WriteOperand(inst.Dst, lane, uint64(uint32(int32FromFloat(value))))
		}
	}
}

func (u *ALU) runRoundF64(state emu.InstEmuState) {
	inst := state.Inst()
	for lane := 0; lane < 64; lane++ {
		if state.EXEC()&(1<<uint(lane)) != 0 {
			value := readF64Operand(state, inst.Src0, lane)
			state.WriteOperand(inst.Dst, lane, math.Float64bits(math.RoundToEven(value)))
		}
	}
}

func (u *ALU) runFloorF32(state emu.InstEmuState) {
	inst := state.Inst()
	for lane := 0; lane < 64; lane++ {
		if state.EXEC()&(1<<uint(lane)) != 0 {
			value := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, lane)))
			state.WriteOperand(inst.Dst, lane, uint64(math.Float32bits(float32(math.Floor(float64(value))))))
		}
	}
}

func (u *ALU) runTrigF32(state emu.InstEmuState) {
	inst := state.Inst()
	for lane := 0; lane < 64; lane++ {
		if state.EXEC()&(1<<uint(lane)) != 0 {
			value := math.Float32frombits(uint32(state.ReadOperand(inst.Src0, lane)))
			// AMDGPU sine/cosine use turns, so reduce before converting to radians.
			turns := math.Remainder(float64(value), 1)
			var result float64
			if inst.Opcode == 41 {
				result = math.Sin(2 * math.Pi * turns)
				if math.Abs(turns) == 0.5 {
					result = math.Copysign(0, turns)
				}
			} else {
				result = math.Cos(2 * math.Pi * turns)
				if math.Abs(turns) == 0.25 {
					result = 0
				}
			}
			state.WriteOperand(inst.Dst, lane, uint64(math.Float32bits(float32(result))))
		}
	}
}

func (u *ALU) runVCVTF32F16(state emu.InstEmuState) {
	inst := state.Inst()
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		x := state.ReadOperand(inst.Src0, lane)
		if inst.Src0Sel == insts.SDWASelectWord1 {
			x >>= 16
		}
		state.WriteOperand(inst.Dst, lane, uint64(math.Float32bits(float16ToFloat32(uint16(x)))))
	}
}
