package cu

import (
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// An IssueArbiter decides which wavefront can issue instruction
type IssueArbiter struct {
	cu                *ComputeUnit
	scoreboardEnabled bool

	// rotation serves one SIMD per cycle instead of all of them.
	rotation bool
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
		return a.arbitratePool(wfPools[a.cu.servedSIMD()], wfToIssue)
	}

	for i := 0; i < len(wfPools); i++ {
		simdID := (a.state().LastSIMD + i) % len(wfPools)
		wfToIssue = a.arbitratePool(wfPools[simdID], wfToIssue)
	}

	a.state().LastSIMD = (a.state().LastSIMD + 1) % len(wfPools)

	return wfToIssue
}

// simdTurnVALUSlots is the number of VALU slots in one issue turn of a SIMD
// under issue rotation. A fast VALU instruction takes one slot and any other
// takes both, so a turn issues two fast VALU instructions or one slow one.
const simdTurnVALUSlots = 2

// arbitratePool picks the wavefronts of one SIMD that issue, oldest wavefront
// first: at most one per type of execution unit, with two exceptions. A
// special instruction, such as s_nop, runs in no execution unit, so every
// ready one issues. With rotation, the VALU instructions share the VALU slots
// of the SIMD's turn.
func (a *IssueArbiter) arbitratePool(
	wfPool *WavefrontPool,
	wfToIssue []*Wavefront,
) []*Wavefront {
	typeMask := make([]bool, 7)
	valuSlots := simdTurnVALUSlots
	for _, handle := range wfPool.ids() {
		wf := wfPool.cu.wave(handle)
		if wf.execution().State != wavefront.WfReady {
			continue
		}

		next := wf.NextInst()
		if next == nil {
			continue
		}
		if a.cu.sccBranchWaits(wf, next) {
			continue
		}
		if a.scoreboardEnabled && wf.scoreboard() != nil {
			sb := wf.scoreboard()
			if sb.HasHazard(next) {
				continue
			}
		}

		switch {
		case next.ExeUnit == insts.ExeUnitSpecial:
			wfToIssue = append(wfToIssue, wf)
		case a.rotation && next.ExeUnit == insts.ExeUnitVALU:
			if slots := valuSlotsTaken(next); slots <= valuSlots {
				wfToIssue = append(wfToIssue, wf)
				valuSlots -= slots
			}
		case !typeMask[next.ExeUnit]:
			wfToIssue = append(wfToIssue, wf)
			typeMask[next.ExeUnit] = true
		}
	}

	return wfToIssue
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
// which issue in one turn of a SIMD: it reads exactly two sources, each one
// 32-bit vector register, and writes one 32-bit vector register of 32-bit
// elements, as v_add_f32 v2, v2, v6 and v_mul_lo_u32 v2, v2, v4 do. An
// instruction with three sources (v_fma_f32), with a 64-bit operand
// (v_mov_b64, v_fma_f64, v_pk_fma_f32), with a scalar register or a constant
// as a source (v_add_u32 v1, s6, v1), or with packed or 16-bit elements
// (v_pk_add_f16) is slow.
func isFastVALU(inst *insts.Inst) bool {
	if inst.Src0 == nil || inst.Src1 == nil || inst.Src2 != nil {
		return false
	}

	return isOneVReg(inst.Src0) && isOneVReg(inst.Src1) && isOneVReg(inst.Dst) &&
		!hasPackedElements(inst)
}

// hasPackedElements reports whether the instruction works on elements
// narrower than its 32-bit registers: 16-bit ones, or several packed into a
// register. The decode table records the width of the operand registers only,
// so the instruction's name has to tell.
func hasPackedElements(inst *insts.Inst) bool {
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
	if !isSCCBranch(next) || cu.CurrentTime() >= notBefore {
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
