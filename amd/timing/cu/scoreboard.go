package cu

import (
	"math/bits"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Scoreboard tracks per-wavefront register availability for hazard detection.
// Each entry stores the number of cycles until the register becomes available.
//
// Every counter falls by one per Tick, so the whole scoreboard is idle exactly
// when its largest counter reaches zero. MaxBusy holds that largest counter,
// which lets AnyBusy and an idle Tick answer without scanning the registers.
// MarkBusy raises MaxBusy only when it raises a counter, so an instruction
// that writes no tracked register leaves the scoreboard idle.
// The counters must therefore only be written through MarkBusy, Tick and
// Clear (or by replacing the whole Scoreboard); a counter written directly
// leaves the busy masks and MaxBusy stale.
type Scoreboard struct {
	AccumulatorOffset int      // first physical AGPR in the unified VGPR file
	VGPRBusyUntil     [512]int // cycle counter for each VGPR
	SGPRBusyUntil     [102]int // cycle counter for each SGPR
	SCCBusyUntil      int
	VCCBusyUntil      int
	EXECBusyUntil     int
	// MaxBusy is the largest of the counters above.
	MaxBusy int

	// One bit per physical register with a nonzero counter. Keep these
	// alongside the counters so a restored scoreboard can tick immediately.
	BusyVGPR [8]uint64
	BusySGPR [2]uint64
}

// NewScoreboard creates a new Scoreboard with all counters at zero.
func NewScoreboard() *Scoreboard {
	return &Scoreboard{}
}

// Tick decrements all non-zero counters by 1 each cycle. It does nothing on
// an idle scoreboard.
func (s *Scoreboard) Tick() {
	if s.MaxBusy == 0 {
		return
	}

	s.MaxBusy--

	tickRegisters(s.VGPRBusyUntil[:], s.BusyVGPR[:])
	tickRegisters(s.SGPRBusyUntil[:], s.BusySGPR[:])

	if s.SCCBusyUntil > 0 {
		s.SCCBusyUntil--
	}

	if s.VCCBusyUntil > 0 {
		s.VCCBusyUntil--
	}

	if s.EXECBusyUntil > 0 {
		s.EXECBusyUntil--
	}
}

// tickRegisters visits only busy entries, clearing each bit at expiry.
func tickRegisters(counters []int, busy []uint64) {
	for word, mask := range busy {
		for ; mask != 0; mask &= mask - 1 {
			bit := bits.TrailingZeros64(mask)
			index := word*64 + bit
			counters[index]--
			if counters[index] == 0 {
				busy[word] &^= 1 << bit
			}
		}
	}
}

// MarkBusy marks destination registers of the instruction as busy for the
// given number of cycles. It examines Dst (VGPR/SGPR), SDst, and implicit
// SCC/VCC writes.
func (s *Scoreboard) MarkBusy(inst *insts.Inst, latency int) {
	if latency <= 0 {
		return
	}

	s.markOperandBusy(destination(inst), latency)
	s.markOperandBusy(inst.SDst, latency)

	// Scalar ALU instructions implicitly write SCC.
	if inst.ExeUnit == insts.ExeUnitScalar {
		s.raise(&s.SCCBusyUntil, latency)
	}

	// VOPC comparison instructions implicitly write VCC.
	if inst.Format != nil && inst.FormatType == insts.VOPC {
		s.raise(&s.VCCBusyUntil, latency)
	}
}

// raise keeps a counter busy for at least latency cycles and keeps MaxBusy
// the largest counter.
func (s *Scoreboard) raise(counter *int, latency int) {
	*counter = max(*counter, latency)
	s.MaxBusy = max(s.MaxBusy, latency)
}

func (s *Scoreboard) markOperandBusy(op *insts.Operand, latency int) {
	if op == nil || op.OperandType != insts.RegOperand || op.Register == nil {
		return
	}

	reg := op.Register
	regCount := op.RegCount
	if regCount < 1 {
		regCount = 1
	}

	if reg.IsVReg() {
		base := reg.RegIndex()
		if op.Accumulator {
			base += s.AccumulatorOffset
		}
		for i := 0; i < regCount && reg.RegIndex()+i < 256; i++ {
			index := base + i
			s.raise(&s.VGPRBusyUntil[index], latency)
			s.BusyVGPR[index/64] |= 1 << (index % 64)
		}
		return
	}

	if reg.IsSReg() {
		base := reg.RegIndex()
		for i := 0; i < regCount && base+i < 102; i++ {
			index := base + i
			s.raise(&s.SGPRBusyUntil[index], latency)
			s.BusySGPR[index/64] |= 1 << (index % 64)
		}
		return
	}

	switch reg.RegType {
	case insts.SCC:
		s.raise(&s.SCCBusyUntil, latency)
	case insts.VCC, insts.VCCLO, insts.VCCHI:
		s.raise(&s.VCCBusyUntil, latency)
	case insts.EXEC, insts.EXECLO, insts.EXECHI:
		s.raise(&s.EXECBusyUntil, latency)
	}
}

// vgprSpan returns the physical registers of a vector operand in the unified
// register file, where AGPRs start at AccumulatorOffset. It reports false for
// any other operand.
func (s *Scoreboard) vgprSpan(op *insts.Operand) (first, count int, ok bool) {
	if op == nil || op.OperandType != insts.RegOperand || op.Register == nil || !op.Register.IsVReg() {
		return 0, 0, false
	}
	index := op.Register.RegIndex()
	first, count = index, min(max(op.RegCount, 1), 256-index)
	if op.Accumulator {
		first += s.AccumulatorOffset
	}
	return first, count, true
}

// isFLATLoad and isFLATStore classify FLAT, GLOBAL and SCRATCH loads and
// stores. Their decoder fills both the data and the destination field: a
// load has no data operand, and a store has no destination.
func isFLATLoad(inst *insts.Inst) bool {
	return inst.Format != nil && inst.FormatType == insts.FLAT && inst.Opcode >= 16 && inst.Opcode <= 23
}

func isFLATStore(inst *insts.Inst) bool {
	return inst.Format != nil && inst.FormatType == insts.FLAT && inst.Opcode >= 24 && inst.Opcode <= 31
}

// destination returns the vector destination the instruction writes, if any.
func destination(inst *insts.Inst) *insts.Operand {
	if isFLATStore(inst) || inst.InstName == "v_nop" {
		return nil
	}
	return inst.Dst
}

// HasHazard checks if any source operand reads a register that is still busy.
func (s *Scoreboard) HasHazard(inst *insts.Inst) bool {
	if !s.AnyBusy() {
		return false
	}
	data := inst.Data
	if isFLATLoad(inst) {
		data = nil
	}
	operands := []*insts.Operand{
		inst.Src0, inst.Src1, inst.Src2,
		inst.Addr, data, inst.Data1, inst.Base, inst.Offset,
	}

	for _, op := range operands {
		if s.operandHasHazard(op) {
			return true
		}
	}

	return false
}

func (s *Scoreboard) operandHasHazard(op *insts.Operand) bool {
	if op == nil || op.OperandType != insts.RegOperand || op.Register == nil {
		return false
	}

	reg := op.Register
	regCount := op.RegCount
	if regCount < 1 {
		regCount = 1
	}

	if reg.IsVReg() {
		base := reg.RegIndex()
		if op.Accumulator {
			base += s.AccumulatorOffset
		}
		for i := 0; i < regCount && reg.RegIndex()+i < 256; i++ {
			if s.VGPRBusyUntil[base+i] > 0 {
				return true
			}
		}
		return false
	}

	if reg.IsSReg() {
		base := reg.RegIndex()
		for i := 0; i < regCount && base+i < 102; i++ {
			if s.SGPRBusyUntil[base+i] > 0 {
				return true
			}
		}
		return false
	}

	switch reg.RegType {
	case insts.SCC:
		return s.SCCBusyUntil > 0
	case insts.VCC, insts.VCCLO, insts.VCCHI:
		return s.VCCBusyUntil > 0
	case insts.EXEC, insts.EXECLO, insts.EXECHI:
		return s.EXECBusyUntil > 0
	}

	return false
}

// AnyBusy returns true if any register counter is still > 0.
func (s *Scoreboard) AnyBusy() bool {
	return s.MaxBusy > 0
}

// Clear resets all counters to 0.
func (s *Scoreboard) Clear() {
	*s = Scoreboard{AccumulatorOffset: s.AccumulatorOffset}
}

// isSCCBranch reports whether the instruction is a conditional branch on SCC.
func isSCCBranch(inst *insts.Inst) bool {
	return inst.FormatType == insts.SOPP &&
		(inst.InstName == "s_cbranch_scc0" || inst.InstName == "s_cbranch_scc1")
}

// isIndirectJump reports whether the instruction jumps to an address held in
// SGPRs.
func isIndirectJump(inst *insts.Inst) bool {
	return inst.FormatType == insts.SOP1 && (inst.InstName == "s_setpc_b64" || inst.InstName == "s_swappc_b64")
}

// readsScalarALUResult reports whether the branch unit reads a result of the
// scalar ALU to resolve the instruction: SCC for a conditional branch on SCC,
// or the SGPR pair that holds the target of s_setpc_b64.
func readsScalarALUResult(inst *insts.Inst) bool {
	return isSCCBranch(inst) || isIndirectJump(inst)
}

// isScalarALU reports whether the instruction runs on the scalar ALU, which
// covers every instruction that writes SCC. Scalar memory instructions do not.
func isScalarALU(inst *insts.Inst) bool {
	switch inst.FormatType {
	case insts.SOP1, insts.SOP2, insts.SOPK, insts.SOPC:
		return true
	default:
		return false
	}
}

// scoreboardLatency returns the number of cycles an instruction keeps its
// destination registers busy, based on its execution unit. f64 VALU
// instructions take twice as long as other VALU instructions unless
// uniformVALUCycles is set. LDS/VMem instructions return 0 (not tracked by
// scoreboard; handled by s_waitcnt).
func scoreboardLatency(inst *insts.Inst, uniformVALUCycles bool) int {
	switch inst.ExeUnit {
	case insts.ExeUnitVALU:
		if !uniformVALUCycles && strings.Contains(inst.InstName, "f64") {
			return 8
		}
		return 4
	case insts.ExeUnitScalar:
		return 2
	case insts.ExeUnitBranch:
		return 3
	default:
		return 0 // LDS/VMem/Special - don't track
	}
}
