package cu

import (
	"strings"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// An IssueArbiter decides which wavefront can issue instruction
type IssueArbiter struct {
	cu                *ComputeUnit
	scoreboardEnabled bool

	// rotation serves one SIMD per cycle instead of all of them.
	rotation bool

	// fairVectorMem lets only the waiting wavefront that least recently issued
	// a vector memory instruction issue the next one, on its SIMD's turn.
	fairVectorMem bool
}

// NewIssueArbiter returns a newly created IssueArbiter
func NewIssueArbiter(cu *ComputeUnit) *IssueArbiter { return &IssueArbiter{cu: cu} }
func (a *IssueArbiter) state() *SchedulerState      { return &a.cu.comp.State.Scheduler }

// Arbitrate will take a round-robin fashion at SIMD level. For wavefronts
// in each SIMD, oldest first. With rotation, only the SIMD whose turn it is
// in this cycle is served, and its turn has two VALU slots.
func (a *IssueArbiter) Arbitrate(
	wfPools []*WavefrontPool,
) []*Wavefront {
	if a.isAllWfPoolsEmpty(wfPools) {
		return []*Wavefront{}
	}

	wfToIssue := make([]*Wavefront, 0)
	if a.rotation {
		return a.arbitratePool(wfPools, a.cu.servedSIMD(), wfToIssue)
	}

	for i := 0; i < len(wfPools); i++ {
		simdID := (a.state().LastSIMD + i) % len(wfPools)
		wfToIssue = a.arbitratePool(wfPools, simdID, wfToIssue)
	}

	a.state().LastSIMD = (a.state().LastSIMD + 1) % len(wfPools)

	return wfToIssue
}

// simdTurnVALUSlots is the number of VALU slots in one issue turn of a SIMD
// under issue rotation. By default a fast instruction takes one slot and any other
// takes both, so a turn issues two fast VALU instructions or one slow one.
const simdTurnVALUSlots = 2

// arbitratePool picks the wavefronts of one SIMD that issue, oldest wavefront
// first within each priority class: one per execution unit, with two exceptions. A
// special instruction, such as s_nop, runs in no execution unit, so every
// ready one issues. With rotation, the VALU instructions share the VALU slots
// of the SIMD's turn.
func (a *IssueArbiter) arbitratePool(
	wfPools []*WavefrontPool,
	simdID int,
	wfToIssue []*Wavefront,
) []*Wavefront {
	wfPool := wfPools[simdID]
	var vectorTurn waveHandle
	typeMask := make([]bool, 7)
	var turn valuTurn
	for _, handle := range a.issueOrder(wfPool) {
		wf := wfPool.cu.wave(handle)
		if wf.execution().State != wavefront.WfReady {
			continue
		}

		next := wf.NextInst()
		if next == nil {
			continue
		}
		if a.cu.sccBranchWaits(wf, next) || a.cu.waitsForOrderedVector(wf, next) ||
			a.cu.matrixCoreWaits(wf, next) {
			continue
		}
		if a.issueBlocked(wf, next) {
			continue
		}

		// Only compare all SIMDs if this turn can issue vector memory.
		if a.rotation && a.fairVectorMem && next.ExeUnit == insts.ExeUnitVMem {
			if vectorTurn == 0 {
				vectorTurn = a.fairVectorWave(wfPools)
			}
			if handle != vectorTurn {
				continue
			}
		}

		switch {
		case next.ExeUnit == insts.ExeUnitSpecial:
			wfToIssue = append(wfToIssue, wf)
		case a.rotation && next.ExeUnit == insts.ExeUnitVALU:
			if turn.take(next, a.cu.comp.Spec.IssueTiming.AsymmetricVALU) {
				wfToIssue = append(wfToIssue, wf)
			}
		case !typeMask[next.ExeUnit]:
			wfToIssue = append(wfToIssue, wf)
			typeMask[next.ExeUnit] = true
		}
	}

	return wfToIssue
}

func (a *IssueArbiter) issueBlocked(wf *Wavefront, next *insts.Inst) bool {
	if a.cu.issueDelayed(wf, next) {
		return true
	}
	if !a.scoreboardEnabled || wf.scoreboard() == nil {
		return false
	}
	if a.cu.issue == nil {
		return wf.scoreboard().HasHazard(next)
	}
	if !wf.scoreboard().hasHazardAt(next, int(a.cu.issue.cycle())) {
		return false
	}
	// Without rotating turns, a register can become ready while the CU
	// would otherwise sleep. Preserve round-robin arbitration on each edge.
	if !a.rotation {
		a.cu.comp.TickLater()
	}
	return true
}

// fairVectorWave returns the wavefront, among those ready to issue a vector
// memory instruction, whose previous one issued longest ago. The SIMD served
// now breaks ties, so an uncontended wavefront never waits for another's turn.
func (a *IssueArbiter) fairVectorWave(wfPools []*WavefrontPool) waveHandle {
	var best waveHandle
	var bestAt timing.VTimeInPicoSec
	served := a.cu.servedSIMD()
	for i := range wfPools {
		pool := wfPools[(served+i)%len(wfPools)]
		for _, handle := range pool.ids() {
			wf := pool.cu.wave(handle)
			if wf.execution().State != wavefront.WfReady {
				continue
			}
			next := wf.NextInst()
			if next == nil || next.ExeUnit != insts.ExeUnitVMem || a.cu.waitsForOrderedVector(wf, next) ||
				a.cu.matrixCoreWaits(wf, next) {
				continue
			}
			if a.issueBlocked(wf, next) {
				continue
			}
			if at := wf.state().VectorIssuedAt; best == 0 || at < bestAt {
				best, bestAt = handle, at
			}
		}
	}
	return best
}

// valuSlotsTaken returns how many of the VALU slots of a SIMD's turn the
// instruction takes.
func valuSlotsTaken(inst *insts.Inst) int {
	if isFastVALU(inst) {
		return 1
	}

	return simdTurnVALUSlots
}

// isFastVALU reports whether a VALU instruction is of the fast class, two of
// which issue in one turn of a SIMD: all it reads is two sources, each one
// 32-bit vector register, and all it writes is one 32-bit vector register of
// 32-bit elements, as v_add_f32 v2, v2, v6 and v_mul_lo_u32 v2, v2, v4 do.
// Anything else is slow: an instruction with three sources (v_fma_f32), with
// a 64-bit operand (v_mov_b64, v_fma_f64, v_pk_fma_f32), with a scalar
// register or a constant as a source (v_add_u32 v1, s6, v1), with VCC as an
// implicit operand (v_cndmask_b32, v_addc_co_u32), with a second, scalar
// result (v_sub_co_u32 v2, s[10:11], v2, v6), or with packed, 16-bit or 8-bit
// elements (v_pk_add_f16, v_and_b32_sdwa with a word select).
func isFastVALU(inst *insts.Inst) bool {
	if inst.Src0 == nil || inst.Src1 == nil || inst.Src2 != nil || inst.SDst != nil {
		return false
	}

	return isOneVReg(inst.Src0) && isOneVReg(inst.Src1) && isOneVReg(inst.Dst) &&
		!usesVCCImplicitly(inst) && !hasNarrowElements(inst)
}

// usesVCCImplicitly reports whether the instruction reads or writes VCC
// without naming it as an operand. These are the VOP2 encodings of
// v_cndmask_b32, which selects on VCC, and of the carry instructions
// v_add_co_u32, v_sub_co_u32, v_subrev_co_u32, v_addc_co_u32, v_subb_co_u32
// and v_subbrev_co_u32, which write the carry to VCC and, the last three,
// read it. Their VOP3 encodings name the scalar operand as Src2 or SDst.
func usesVCCImplicitly(inst *insts.Inst) bool {
	if inst.FormatType != insts.VOP2 {
		return false
	}

	return inst.Opcode == 0 || (inst.Opcode >= 25 && inst.Opcode <= 30)
}

// hasNarrowElements reports whether the instruction works on elements
// narrower than its 32-bit registers. An SDWA instruction says so when it
// selects a word or a byte of a source or of the destination. For the other
// opcodes with 16-bit elements, or several elements packed into a register,
// the decode table records the width of the operand registers only, so the
// instruction's name has to tell.
func hasNarrowElements(inst *insts.Inst) bool {
	if inst.IsSdwa && (inst.Src0Sel != insts.SDWASelectDWord ||
		inst.Src1Sel != insts.SDWASelectDWord || inst.DstSel != insts.SDWASelectDWord) {
		return true
	}

	name := inst.InstName

	return strings.Contains(name, "16") || strings.Contains(name, "_pk_") ||
		strings.Contains(name, "_pack_")
}

// isOneVReg reports whether the operand is a single 32-bit vector register.
func isOneVReg(o *insts.Operand) bool {
	return o != nil && o.OperandType == insts.RegOperand && o.Register != nil &&
		o.Register.IsVReg() && o.RegCount <= 1
}

// sccBranchWaits reports whether the instruction is a conditional branch on
// SCC that must still wait after a scalar ALU instruction. The compute unit
// then wakes when the wait is over, so that it can go idle meanwhile. Issue
// and the wake-ups for issue turns both ask it.
func (cu *ComputeUnit) sccBranchWaits(wf *Wavefront, next *insts.Inst) bool {
	notBefore := wf.execution().SCCBranchNotBefore
	if !readsScalarALUResult(next) || cu.CurrentTime() >= notBefore {
		return false
	}

	cu.comp.TickAt(notBefore)

	return true
}

func (a *IssueArbiter) moveToNextSIMD(wfPools []*WavefrontPool) {
	a.state().LastSIMD++
	if a.state().LastSIMD >= len(wfPools) {
		a.state().LastSIMD = 0
	}
}

func (a *IssueArbiter) isAllWfPoolsEmpty(wfPools []*WavefrontPool) bool {
	for _, wfPool := range wfPools {
		if len(wfPool.ids()) != 0 {
			return false
		}
	}
	return true
}
