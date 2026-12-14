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

func matrixInput(op insts.Opcode, x uint64, j int) float32 {
	switch op {
	case 965:
		return math.Float32frombits(uint32(x))
	case 992, 993:
		return math.Float32frombits(uint32(x>>(16*j)) << 16)
	case 1011:
		return fp8ToFloat32(byte(x >> (8 * j)))
	default:
		return float16ToFloat32(uint16(x >> (16 * j)))
	}
}

// A and B supply adjacent K elements for a row and column respectively.
// Outputs are interleaved groups of four rows, with a stride of eight
// between groups on 32x32 tiles. Accumulate in FP32 without modeling
// hardware-internal reduction rounding.
func runMFMA(state emu.InstEmuState) {
	inst := state.Inst()
	checkAccumulator(state, inst.Src0)
	checkAccumulator(state, inst.Src1)
	c := inst.Src2
	checkAccumulator(state, c)
	dst := inst.Dst
	checkAccumulator(state, dst)
	side, packed := 16, 4
	switch inst.Opcode {
	case 965:
		packed = 1
	case 972, 992:
		side = 32
	case 1011:
		packed = 8
	}
	var a, b [32][32]float32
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
			for k := range 64 / side * packed {
				sum += a[row][k] * b[col][k]
			}
			binary.LittleEndian.PutUint32(result[4*j:], math.Float32bits(sum))
		}
		state.WriteOperandBytes(dst, lane, result[:dst.RegCount*4])
	}
}
