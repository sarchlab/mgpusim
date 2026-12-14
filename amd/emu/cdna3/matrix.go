package cdna3

import (
	"encoding/binary"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Resolve against this dispatch, never mutate the cached instruction.
func accumulatorOperand(state emu.InstEmuState, op *insts.Operand) *insts.Operand {
	if !op.Accumulator {
		return op
	}
	mapping, ok := state.(emu.AccumulatorState)
	if !ok {
		panic("CDNA3 matrix instruction requires a state with an AGPR mapping")
	}
	first, end := mapping.AccumulatorRange()
	idx := first + op.Register.RegIndex()
	if idx+op.RegCount > min(256, end) {
		panic("AGPR outside supported unified register allocation")
	}
	return insts.NewVRegOperand(idx, idx, op.RegCount)
}

func runAccumulatorMove(state emu.InstEmuState) {
	inst := state.Inst()
	src := accumulatorOperand(state, inst.Src0)
	dst := accumulatorOperand(state, inst.Dst)
	for lane := range 64 {
		if state.EXEC()&(1<<lane) != 0 {
			state.WriteOperand(dst, lane, state.ReadOperand(src, lane))
		}
	}
}

// The 64 lanes supply four adjacent K elements each. Each output lane
// owns four consecutive rows in one column. Accumulate in FP32; this does
// not model internal hardware reduction rounding.
func runMFMA16(state emu.InstEmuState) {
	inst := state.Inst()
	c := accumulatorOperand(state, inst.Src2)
	dst := accumulatorOperand(state, inst.Dst)
	var a, b [16][16]float32
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		x, y := state.ReadOperand(inst.Src0, lane), state.ReadOperand(inst.Src1, lane)
		for j := range 4 {
			k := lane/16*4 + j
			a[lane%16][k] = float16ToFloat32(uint16(x >> (16 * j)))
			b[lane%16][k] = float16ToFloat32(uint16(y >> (16 * j)))
		}
	}
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		var result [16]byte
		sums := state.ReadOperandBytes(c, lane, 16)
		for j := range 4 {
			row, col := lane/16*4+j, lane%16
			sum := math.Float32frombits(binary.LittleEndian.Uint32(sums[4*j:]))
			for k := range 16 {
				sum += a[row][k] * b[col][k]
			}
			binary.LittleEndian.PutUint32(result[4*j:], math.Float32bits(sum))
		}
		state.WriteOperandBytes(dst, lane, result[:])
	}
}
