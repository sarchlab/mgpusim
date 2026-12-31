package cu

import (
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// IssueTimingSpec configures issue restrictions beyond the register
// scoreboard. Zero values leave the corresponding restrictions disabled.
type IssueTimingSpec struct {
	// Minimum distance from a VALU scalar result to a scalar ALU operation
	// or a conditional branch on VCC or EXEC, independent of register number.
	ScalarResultCycles int `json:"scalar_result_cycles"`
	MaskBranchCycles   int `json:"mask_branch_cycles"`
	// Minimum issue distance from a scalar ALU instruction to a
	// vector memory operation on the same wave, even with disjoint operands.
	ScalarToVMemCycles int `json:"scalar_to_vmem_cycles"`
	// Minimum issue distance from V_RCP_IFLAG_F32 or V_RCP_F64 to
	// the next instruction in the same wave.
	ReciprocalIssueCycles int `json:"reciprocal_issue_cycles"`
	// Minimum distance from S_MEMREALTIME issue to the instruction
	// after a wait that needs this read. Independent issue can overlap.
	RealtimeWaitCycles int `json:"realtime_wait_cycles"`
	// Minimum distance from a scalar EXEC write to an EXEC branch.
	ExecBranchCycles int `json:"exec_branch_cycles"`
	// Minimum distance from a mask branch to issue in the next fetch block
	// on fallthrough. The instructions left in the current block can issue.
	MaskFallthroughCycles int `json:"mask_fallthrough_cycles"`
	// Time from native DS or vector load notification to resuming issue
	// after a zero-count wait. Stores and shared FLAT have separate paths.
	ReadResumeCycles int `json:"read_resume_cycles"`
	// Once the wave resumes after a stalled VMEM wait, give it priority
	// over non-resuming waves for this number of cycles on its own SIMD.
	VectorResumePriorityCycles int `json:"vector_resume_priority_cycles"`
	// Enable a general first VALU slot followed by a limited second slot.
	AsymmetricVALU bool `json:"asymmetric_valu"`
}

func (s IssueTimingSpec) validate(rotation bool, block int) {
	if min(s.ScalarResultCycles, s.MaskBranchCycles, s.ExecBranchCycles,
		s.ScalarToVMemCycles, s.ReciprocalIssueCycles, s.MaskFallthroughCycles,
		s.RealtimeWaitCycles, s.ReadResumeCycles, s.VectorResumePriorityCycles) < 0 {
		panic("cu: issue timing cycle counts must be non-negative")
	}
	if s.VectorResumePriorityCycles > 0 && s.ReadResumeCycles == 0 {
		panic("cu: VectorResumePriorityCycles requires ReadResumeCycles")
	}
	if s.AsymmetricVALU && !rotation {
		panic("cu: AsymmetricVALU requires IssueRotation")
	}
	if s.MaskFallthroughCycles > 0 && block == 0 {
		panic("cu: MaskFallthroughCycles requires InstBlockByteSize")
	}
}

// IssueTimingState belongs to one wave. Absolute deadlines survive idle
// periods as well as checkpoint/restore.
type IssueTimingState struct {
	VectorReady, DSReady           timing.VTimeInPicoSec
	RealtimeReady                  []timing.VTimeInPicoSec
	PriorityUntil                  timing.VTimeInPicoSec
	Scalar, MaskBranch, ExecBranch timing.VTimeInPicoSec
	VMem                           timing.VTimeInPicoSec
	Fallthrough, Resume            timing.VTimeInPicoSec
	BranchBlock                    uint64
}

func vectorScalarResult(i *insts.Inst) bool {
	if i.ExeUnit != insts.ExeUnitVALU {
		return false
	}
	// VOPC and the VOP2 carry forms have an implicit mask destination.
	if i.FormatType == insts.VOPC || (i.FormatType == insts.VOP2 && i.Opcode >= 25 && i.Opcode <= 30) {
		return true
	}
	return i.SDst != nil || (i.Dst != nil && i.Dst.Register != nil && !i.Dst.Register.IsVReg())
}

func maskBranch(i *insts.Inst) bool {
	return i.FormatType == insts.SOPP && i.Opcode >= 6 && i.Opcode <= 9
}

func scalarWritesExec(i *insts.Inst) bool {
	if !isScalarALU(i) {
		return false
	}
	// The SOP1 SAVEEXEC instructions also replace EXEC implicitly.
	if i.FormatType == insts.SOP1 && i.Opcode >= 32 && i.Opcode <= 39 {
		return true
	}
	if i.Dst == nil || i.Dst.Register == nil {
		return false
	}
	switch i.Dst.Register.RegType {
	case insts.EXEC, insts.EXECLO, insts.EXECHI:
		return true
	default:
		return false
	}
}

func (cu *ComputeUnit) noteIssue(w *Wavefront, i *insts.Inst) {
	cfg := cu.comp.Spec.IssueTiming
	if cfg == (IssueTimingSpec{}) {
		return
	}
	s := &w.state().Issue
	after := func(n int) timing.VTimeInPicoSec { return cu.comp.Spec.Freq.NCyclesLater(n, cu.CurrentTime()) }
	if cfg.ScalarToVMemCycles > 0 && isScalarALU(i) {
		s.VMem = after(cfg.ScalarToVMemCycles)
	}
	// Keep sampling in the scalar unit. Equal latency puts clock
	// deadlines in issue order, even with several reads outstanding.
	if cfg.RealtimeWaitCycles > 0 && i.FormatType == insts.SMEM && i.Opcode == 37 {
		s.retireClocks(cu.CurrentTime())
		s.RealtimeReady = append(s.RealtimeReady, after(cfg.RealtimeWaitCycles))
	}
	// VOP1 V_RCP_IFLAG_F32 and V_RCP_F64 delay the next issue even
	// for an independent branch. Leave register readiness and load-resume
	// priority unchanged.
	if cfg.ReciprocalIssueCycles > 0 && i.FormatType == insts.VOP1 && (i.Opcode == 35 || i.Opcode == 37) {
		s.Resume = max(s.Resume, after(cfg.ReciprocalIssueCycles))
	}
	switch {
	case vectorScalarResult(i):
		s.Scalar = after(cfg.ScalarResultCycles)
		s.MaskBranch = after(cfg.MaskBranchCycles)
	case scalarWritesExec(i):
		s.ExecBranch = after(cfg.ExecBranchCycles)
	case maskBranch(i) && cfg.MaskFallthroughCycles > 0:
		s.BranchBlock = w.PC() / cu.fetchUnitByteSize()
		s.Fallthrough = after(cfg.MaskFallthroughCycles)
	}
}

func (s *IssueTimingState) retireClocks(now timing.VTimeInPicoSec) {
	for len(s.RealtimeReady) > 0 && s.RealtimeReady[0] <= now {
		s.RealtimeReady = s.RealtimeReady[1:]
	}
}

// A zero-count wait can delay the next issue until the relevant
// deadlines expire. A later wait does not renew the delay.
func (cu *ComputeUnit) resumeAfterWait(w *Wavefront, i *insts.Inst) {
	s := &w.state().Issue
	now := cu.CurrentTime()
	if i.VMCNT == 0 && s.VectorReady > now {
		s.Resume = max(s.Resume, s.VectorReady)
		s.PriorityUntil = cu.comp.Spec.Freq.NCyclesLater(cu.comp.Spec.IssueTiming.VectorResumePriorityCycles, s.VectorReady)
	}
	if i.LKGMCNT == 0 && s.DSReady > now {
		s.Resume = max(s.Resume, s.DSReady)
	}
	if s.Resume > now {
		cu.comp.TickAt(s.Resume)
	}
}

// issueDelayed applies to arbitration, vector-memory fairness and wakeups.
// Arm a wakeup even when no other wave can make progress.
func (cu *ComputeUnit) issueDelayed(w *Wavefront, i *insts.Inst) bool {
	s := &w.state().Issue
	now := cu.CurrentTime()
	wait := s.Resume
	if i.ExeUnit == insts.ExeUnitVMem {
		wait = max(wait, s.VMem)
	}
	if s.Scalar > now && isScalarALU(i) {
		wait = max(wait, s.Scalar)
	}
	if (s.MaskBranch > now || s.ExecBranch > now) && maskBranch(i) {
		wait = max(wait, s.MaskBranch)
		if i.Opcode >= 8 {
			wait = max(wait, s.ExecBranch)
		}
	}
	if s.Fallthrough > now && w.PC()/cu.fetchUnitByteSize() != s.BranchBlock {
		wait = max(wait, s.Fallthrough)
	}
	if wait <= now {
		return false
	}
	cu.comp.TickAt(wait)
	return true
}

// valuTurn records which VALU instructions have already won the current
// SIMD turn. An ineligible younger wave leaves the second slot free.
type valuTurn struct {
	first *insts.Inst
	used  int
}

func (t *valuTurn) take(i *insts.Inst, asymmetric bool) bool {
	if !asymmetric {
		cost := valuSlotsTaken(i)
		if t.used+cost > simdTurnVALUSlots {
			return false
		}
		t.used += cost
		return true
	}
	if t.used == simdTurnVALUSlots {
		return false
	}
	if t.first == nil {
		t.first = i
	} else if !secondaryVALU(t.first, i) {
		return false
	}
	t.used++
	return true
}

// secondaryVALU models the younger slot's reduced operation set. In
// particular the slot accepts 32-bit integer arithmetic and logic with
// inline operands but cannot perform shifts with an inline operand.
func secondaryVALU(first, i *insts.Inst) bool {
	if isFastVALU(i) {
		return true
	}
	if i.ByteSize != 4 || i.IsSdwa || i.DPPBankMask != 0 {
		return false
	}
	switch i.FormatType {
	case insts.VOP2:
		// AND, OR, XOR and the three non-carry ADD/SUB forms.
		return (i.Opcode >= 19 && i.Opcode <= 21) || (i.Opcode >= 52 && i.Opcode <= 54)
	case insts.VOP1:
		return i.Opcode == 1 // V_MOV_B32
	case insts.VOPC:
		// A scalar broadcast in the first slot leaves the vector sources
		// available for a compact comparison in the second.
		return first.FormatType == insts.VOP1 && first.Opcode == 1 && !isOneVReg(first.Src0)
	default:
		return false
	}
}

// issueOrder keeps age order within each priority class. The common path
// returns the pool's slice without allocating or changing pool membership.
func (a *IssueArbiter) issueOrder(pool *WavefrontPool) []waveHandle {
	ids := pool.ids()
	if a.cu.comp.Spec.IssueTiming.VectorResumePriorityCycles == 0 || len(ids) < 2 {
		return ids
	}
	now := a.cu.CurrentTime()
	firstRegular := len(ids)
	for j, id := range ids {
		if a.cu.wave(id).state().Issue.PriorityUntil <= now {
			firstRegular = min(firstRegular, j)
		} else if j > firstRegular {
			order := make([]waveHandle, 0, len(ids))
			for _, priority := range []bool{true, false} {
				for _, h := range ids {
					if (a.cu.wave(h).state().Issue.PriorityUntil > now) == priority {
						order = append(order, h)
					}
				}
			}
			return order
		}
	}
	return ids
}
