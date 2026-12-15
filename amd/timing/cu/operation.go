package cu

import (
	"encoding/binary"
	"log"
	"math"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// operationWave is a call-local adapter. ALUs and coalescers must not retain it.
// It resolves the slot once, then accesses current State directly across lanes.
type operationWave struct {
	cu          *ComputeUnit
	value       *wavefront.ExecutionState
	instruction *insts.Inst
	view        *Wavefront
	// pcWritten records that the operation set the PC, as a taken branch does.
	pcWritten bool
}

func (wf *Wavefront) operation() *operationWave {
	return &operationWave{cu: wf.cu, value: wf.execution(), view: wf}
}
func (wf *Wavefront) emulation() *operationWave {
	op := wf.operation()
	op.instruction = wf.cu.instruction(op.value.InstID)
	return op
}
func (wf *operationWave) Inst() *insts.Inst { return wf.instruction }
func (wf *operationWave) regAccessor() *operationRegAccessor {
	return &operationRegAccessor{CU: wf.cu, WF: wf}
}

// PID returns pid
func (wf *operationWave) PID() vm.PID {
	return wf.value.PID
}

// SetPID sets pid
func (wf *operationWave) SetPID(pid vm.PID) {
	wf.value.PID = pid
}

// PC returns the program counter
func (wf *operationWave) PC() uint64 {
	return wf.value.PC
}

// SetPC sets the program counter
func (wf *operationWave) SetPC(v uint64) {
	wf.value.PC = v
	wf.pcWritten = true
}

// EXEC returns the exec mask
func (wf *operationWave) EXEC() uint64 {
	return wf.value.EXEC
}

// SetEXEC sets the exec mask
func (wf *operationWave) SetEXEC(v uint64) {
	wf.value.EXEC = v
}

// VCC returns the vector condition code
func (wf *operationWave) VCC() uint64 {
	return wf.value.VCC
}

// SetVCC sets the vector condition code
func (wf *operationWave) SetVCC(v uint64) {
	wf.value.VCC = v
}

func (wf *operationWave) FP16OverflowClamp() bool { return wf.value.FP16OverflowClamp }

func (wf *operationWave) SetFP16OverflowClamp(v bool) { wf.value.FP16OverflowClamp = v }

// SCC returns the scalar condition code
func (wf *operationWave) SCC() byte {
	return wf.value.SCC
}

// SetSCC sets the scalar condition code
func (wf *operationWave) SetSCC(v byte) {
	wf.value.SCC = v
}

// A memory reply may arrive after the issuing wave has advanced. Use
// its allocation and the original load destination, not the current opcode.
func (wf *Wavefront) loadRegisterOffset(dst *insts.Operand) int {
	if dst == nil || !dst.Accumulator {
		return wf.execution().VRegOffset
	}
	first, end := wf.operation().AccumulatorRange()
	if first+dst.Register.RegIndex()+dst.RegCount > end {
		panic("AGPR load exceeds wave allocation")
	}
	return wf.execution().VRegOffset + 4*first
}

func (wf *operationWave) operandOffset(op *insts.Operand) int {
	if op.Accumulator {
		first, _ := wf.AccumulatorRange()
		return wf.value.VRegOffset + 4*first
	}
	if op.Register.IsVReg() {
		return wf.value.VRegOffset
	}
	return wf.value.SRegOffset
}

// registerBytes borrows a single word or pair from a simple register file.
// Only value reads and writes use the view. Byte-slice reads still return
// independent storage, and custom files still receive RegisterAccess calls.
func (wf *operationWave) registerBytes(op *insts.Operand, lane int) []byte {
	reg := op.Register
	if reg.ByteSize != 4 || op.RegCount < 0 || op.RegCount > 2 {
		return nil
	}

	var file *SimpleRegisterFile
	var start int
	switch {
	case reg.IsVReg():
		file, _ = wf.cu.VRegFile[wf.value.SIMDID].(*SimpleRegisterFile)
		if file == nil {
			return nil
		}
		offset := wf.value.VRegOffset
		if op.Accumulator {
			offset = wf.operandOffset(op)
		}
		start = file.vectorRegOffset(reg, offset, lane)
	case reg.IsSReg():
		file, _ = wf.cu.SRegFile.(*SimpleRegisterFile)
		if file == nil {
			return nil
		}
		start = scalarRegOffset(reg, wf.value.SRegOffset)
	default:
		return nil
	}
	return file.bytes()[start : start+4*max(1, op.RegCount)]
}

// ReadOperand reads the value of an operand using the RegFileAccessor
func (wf *operationWave) ReadOperand(operand *insts.Operand, laneID int) uint64 {
	switch operand.OperandType {
	case insts.RegOperand:
		if data := wf.registerBytes(operand, laneID); data != nil {
			if len(data) == 4 {
				return uint64(binary.LittleEndian.Uint32(data))
			}
			return binary.LittleEndian.Uint64(data)
		}
		waveOffset := wf.operandOffset(operand)
		buf := wf.regAccessor().ReadReg(operand.Register, operand.RegCount, laneID, waveOffset)
		if len(buf) < 8 {
			padded := make([]byte, 8)
			copy(padded, buf)
			buf = padded
		}
		return insts.BytesToUint64(buf)
	case insts.IntOperand:
		return uint64(operand.IntValue)
	case insts.FloatOperand:
		return uint64(math.Float32bits(float32(operand.FloatValue)))
	case insts.LiteralConstant:
		return uint64(operand.LiteralConstant)
	default:
		log.Panicf("Unsupported operand type: %s", operand.String())
		return 0
	}
}

// WriteOperand writes a value to an operand using the RegFileAccessor
func (wf *operationWave) WriteOperand(operand *insts.Operand, laneID int, value uint64) {
	if operand.OperandType != insts.RegOperand {
		log.Panicf("Cannot write to non-register operand: %s", operand.String())
	}

	if data := wf.registerBytes(operand, laneID); data != nil {
		if len(data) == 4 {
			binary.LittleEndian.PutUint32(data, uint32(value))
		} else {
			binary.LittleEndian.PutUint64(data, value)
		}
		return
	}

	numBytes := operand.Register.ByteSize
	if operand.RegCount >= 2 {
		numBytes *= operand.RegCount
	}

	waveOffset := wf.operandOffset(operand)

	data := insts.Uint64ToBytes(value)
	wf.regAccessor().WriteReg(operand.Register, operand.RegCount, laneID, waveOffset, data[:numBytes])
}

// ReadOperandBytes reads the raw bytes of an operand
func (wf *operationWave) ReadOperandBytes(operand *insts.Operand, laneID int, byteCount int) []byte {
	switch operand.OperandType {
	case insts.RegOperand:
		waveOffset := wf.operandOffset(operand)
		buf := wf.regAccessor().ReadReg(operand.Register, operand.RegCount, laneID, waveOffset)
		if len(buf) > byteCount {
			return buf[:byteCount]
		}
		return buf
	case insts.IntOperand:
		data := insts.Uint64ToBytes(uint64(operand.IntValue))
		return data[:byteCount]
	case insts.FloatOperand:
		data := insts.Uint64ToBytes(uint64(math.Float32bits(float32(operand.FloatValue))))
		return data[:byteCount]
	case insts.LiteralConstant:
		data := insts.Uint64ToBytes(uint64(operand.LiteralConstant))
		return data[:byteCount]
	default:
		log.Panicf("Unsupported operand type: %s", operand.String())
		return nil
	}
}

// WriteOperandBytes writes raw bytes to an operand
func (wf *operationWave) WriteOperandBytes(operand *insts.Operand, laneID int, data []byte) {
	if operand.OperandType != insts.RegOperand {
		log.Panicf("Cannot write to non-register operand: %s", operand.String())
	}

	waveOffset := wf.operandOffset(operand)

	wf.regAccessor().WriteReg(operand.Register, operand.RegCount, laneID, waveOffset, data)
}

func (wf *operationWave) InstID() uint64 { return wf.value.InstID }

// AccumulatorRange returns the gfx942 unified register interval reserved for AGPRs.
func (wf *operationWave) AccumulatorRange() (int, int) {
	co := wf.view.codeObject().Meta
	return co.AccumulatorOffset(), int(co.WIVgprCount)
}
