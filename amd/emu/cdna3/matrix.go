package cdna3

import (
	"encoding/binary"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Check the dispatch allocation once before accessing lanes. Each state
// resolves the actual byte address in its own register file.
func checkAccumulator(state emu.InstEmuState, op *insts.Operand) {
	if !op.Accumulator {
		return
	}
	mapping, ok := state.(emu.AccumulatorState)
	if !ok {
		panic("CDNA3 matrix instruction requires a state with an AGPR mapping")
	}
	first, end := mapping.AccumulatorRange()
	idx := first + op.Register.RegIndex()
	if idx+op.RegCount > end {
		panic("AGPR outside supported unified register allocation")
	}
}

func runAccumulatorMove(state emu.InstEmuState) {
	inst := state.Inst()
	src := inst.Src0
	checkAccumulator(state, src)
	dst := inst.Dst
	checkAccumulator(state, dst)
	for lane := range 64 {
		if state.EXEC()&(1<<lane) != 0 {
			state.WriteOperand(dst, lane, state.ReadOperand(src, lane))
		}
	}
}

// gfx942 uses E4M3 FNUZ with exponent bias 8 and a single NaN.
func fp8ToFloat32(x byte) float32 {
	if x == 0x80 {
		return float32(math.NaN())
	}
	if x&0x78 == 0 {
		v := float32(x&7) * 0x1p-10
		if x&0x80 != 0 {
			return -v
		}
		return v
	}
	return math.Float32frombits(uint32(x&0x80)<<24 | (uint32(x&127)+119*8)<<20)
}

func matrixInput(op insts.Opcode, x uint64, j int) matrixElement {
	switch op {
	case 964, 965:
		return matrixElement{value: math.Float32frombits(uint32(x))}
	case 992, 993:
		return splitElement(math.Float32frombits(uint32(x>>(16*j))<<16), -126)
	case 1011, 1015:
		return splitElement(fp8ToFloat32(byte(x>>(8*j))), -7)
	default:
		return splitElement(float16ToFloat32(uint16(x>>(16*j))), -14)
	}
}

// A and B supply adjacent K elements for a row and column respectively.
// Outputs are interleaved groups of four rows, with a stride of eight
// between groups on 32x32 tiles.
func runMFMA(state emu.InstEmuState) {
	inst := state.Inst()
	checkAccumulator(state, inst.Src0)
	checkAccumulator(state, inst.Src1)
	c := inst.Src2
	checkAccumulator(state, c)
	dst := inst.Dst
	checkAccumulator(state, dst)
	side, packed := matrixShape(inst.Opcode)
	var a, b [32][32]matrixElement
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		x, y := state.ReadOperand(inst.Src0, lane), state.ReadOperand(inst.Src1, lane)
		for j := range packed {
			k := lane/side*packed + j
			a[lane%side][k] = matrixInput(inst.Opcode, x, j)
			b[lane%side][k] = matrixInput(inst.Opcode, y, j)
		}
	}
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		var result [64]byte
		// Inline zero initializes the entire accumulator tuple.
		sums := result[:]
		if c.OperandType == insts.RegOperand {
			sums = state.ReadOperandBytes(c, lane, dst.RegCount*4)
		}
		for j := range dst.RegCount {
			row, col := lane/side*4+j%4+j/4*8, lane%side
			sum := math.Float32frombits(binary.LittleEndian.Uint32(sums[4*j:]))
			n := 64 / side * packed
			if packed == 1 {
				for k := range n {
					sum += a[row][k].value * b[col][k].value
				}
			} else {
				sum = matrixDot(a[row][:n], b[col][:n], sum, packed == 8)
			}
			binary.LittleEndian.PutUint32(result[4*j:], math.Float32bits(sum))
		}
		state.WriteOperandBytes(dst, lane, result[:dst.RegCount*4])
	}
}

func matrixShape(opcode insts.Opcode) (int, int) {
	side, packed := 16, 4
	switch opcode {
	case 964:
		side, packed = 32, 1
	case 965:
		packed = 1
	case 972, 992:
		side = 32
	case 1011:
		packed = 8
	case 1015:
		side, packed = 32, 8
	}
	return side, packed
}

// Each gfx942 FP64 lane supplies one A and B element. A lane holds
// four outputs separated by four rows, unlike the consecutive FP32
// outputs. See ROCm/amd_matrix_instruction_calculator for this layout.
func runMFMAF64(state emu.InstEmuState) {
	inst := state.Inst()
	for _, op := range []*insts.Operand{inst.Src0, inst.Src1, inst.Src2, inst.Dst} {
		checkAccumulator(state, op)
	}
	var a, b [16][4]float64
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		a[lane%16][lane/16] = math.Float64frombits(state.ReadOperand(inst.Src0, lane))
		b[lane%16][lane/16] = math.Float64frombits(state.ReadOperand(inst.Src1, lane))
	}
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		var result [32]byte
		if inst.Src2.OperandType == insts.RegOperand {
			copy(result[:], state.ReadOperandBytes(inst.Src2, lane, len(result)))
		}
		for j := range 4 {
			row, col := lane/16+4*j, lane%16
			data := result[j*8:]
			sum := math.Float64frombits(binary.LittleEndian.Uint64(data))
			for k := range 4 {
				sum = math.FMA(a[row][k], b[col][k], sum)
			}
			binary.LittleEndian.PutUint64(data, math.Float64bits(sum))
		}
		state.WriteOperandBytes(inst.Dst, lane, result[:])
	}
}
