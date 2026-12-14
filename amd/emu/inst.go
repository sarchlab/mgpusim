package emu

import (
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// AccumulatorState supplies the physical AGPR interval to CDNA3 matrix
// instructions. Non-matrix ALU hosts do not need a unified register file.
type AccumulatorState interface {
	AccumulatorRange() (first, end int)
}

// InstEmuState is the interface used by the emulator to track the instruction
// execution status.
//
// InstEmuState is borrowed for one execution call. Implementations may resolve
// directly into current component State; ALUs must not retain it or values
// borrowed from it after Run returns. Inst returns a read-only description;
// its fields and referenced operands/formats must not be mutated.
type InstEmuState interface {
	PID() vm.PID
	Inst() *insts.Inst

	ReadOperand(operand *insts.Operand, laneID int) uint64
	WriteOperand(operand *insts.Operand, laneID int, value uint64)
	ReadOperandBytes(operand *insts.Operand, laneID int, byteCount int) []byte
	WriteOperandBytes(operand *insts.Operand, laneID int, data []byte)

	EXEC() uint64
	SetEXEC(v uint64)
	VCC() uint64
	SetVCC(v uint64)
	SCC() byte
	SetSCC(v byte)
	PC() uint64
	SetPC(v uint64)
}
