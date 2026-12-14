package cdna3

import (
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func (u *ALU) runDS(state emu.InstEmuState) {
	inst := state.Inst()
	if inst.Opcode == 0 || inst.Opcode == 21 || inst.Opcode == 48 {
		u.atomicLDS(state)
		return
	}
	if inst.Opcode >= 61 && inst.Opcode <= 63 {
		runPermuteLanes(state)
		return
	}
	access := inst.LDSAccess()
	lds := u.LDS()
	src := [2]*insts.Operand{inst.Data, inst.Data1}
	var result [16]byte
	for active := state.EXEC(); active != 0; active &= active - 1 {
		lane := bits.TrailingZeros64(active)
		base := uint32(state.ReadOperand(inst.Addr, lane))
		for n, off := range access.Offsets[:access.Count] {
			begin := int(base + off)
			end := begin + access.Bytes
			// MI300 ISA section 3.6: out-of-range LDS writes are discarded,
			// and reads return zero. Tensile uses this for masked reduction lanes.
			if end > len(lds) {
				if !access.Write {
					clear(result[n*access.Bytes:][:access.Bytes])
				}
				continue
			}
			if inst.Opcode == 85 {
				binary.LittleEndian.PutUint16(lds[begin:end], uint16(state.ReadOperand(inst.Data, lane)>>16))
			} else if access.Write {
				copy(lds[begin:end], state.ReadOperandBytes(src[n], lane, access.Bytes))
			} else {
				copy(result[n*access.Bytes:], lds[begin:end])
			}
		}
		if access.Bytes == 1 && !access.Write {
			state.WriteOperand(inst.Dst, lane, uint64(result[0]))
		} else if access.Bytes == 2 && !access.Write {
			value := uint32(binary.LittleEndian.Uint16(result[:]))
			if inst.Opcode == 91 {
				value <<= 16
			}
			state.WriteOperand(inst.Dst, lane, uint64(value))
		} else if !access.Write {
			state.WriteOperandBytes(inst.Dst, lane, result[:access.Count*access.Bytes])
		}
	}
}

// Serialize contending lanes in ascending order within this grant. Each
// compare-and-store returns the value before its own conditional update.
func (u *ALU) atomicLDS(state emu.InstEmuState) {
	inst := state.Inst()
	lds := u.LDS()
	for active := state.EXEC(); active != 0; active &= active - 1 {
		lane := bits.TrailingZeros64(active)
		start := int(uint32(state.ReadOperand(inst.Addr, lane)) + inst.Offset0)
		var old uint32
		if start+4 <= len(lds) {
			old = binary.LittleEndian.Uint32(lds[start:])
			data := uint32(state.ReadOperand(inst.Data, lane))
			if inst.Opcode == 0 {
				binary.LittleEndian.PutUint32(lds[start:], old+data)
			} else if inst.Opcode == 21 {
				sum := math.Float32frombits(old) + math.Float32frombits(data)
				binary.LittleEndian.PutUint32(lds[start:], math.Float32bits(sum))
			} else if old == data {
				binary.LittleEndian.PutUint32(lds[start:], uint32(state.ReadOperand(inst.Data1, lane)))
			}
		}
		if inst.Dst != nil {
			state.WriteOperand(inst.Dst, lane, uint64(old))
		}
	}
}

// Snapshot the active source lanes before writing any destination. Inactive
// source lanes contribute zero, even when data and destination alias.
func runPermuteLanes(state emu.InstEmuState) {
	inst := state.Inst()
	var data [64]uint64
	operand := inst.Data
	if inst.Opcode == 61 {
		operand = inst.Addr
	}
	for lane := range 64 {
		if state.EXEC()&(1<<lane) != 0 {
			target := lane
			if inst.Opcode == 62 {
				target = int((uint32(state.ReadOperand(inst.Addr, lane)) + inst.Offset0) >> 2 & 63)
			}
			data[target] = state.ReadOperand(operand, lane)
		}
	}
	for lane := range 64 {
		if state.EXEC()&(1<<lane) != 0 {
			source := lane
			if inst.Opcode == 61 {
				source = inst.SwizzleSourceLane(lane)
			} else if inst.Opcode == 63 {
				source = int((uint32(state.ReadOperand(inst.Addr, lane)) + inst.Offset0) >> 2 & 63)
			}
			state.WriteOperand(inst.Dst, lane, data[source])
		}
	}
}
