package cu

import (
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// branchPipelineCycles is the number of cycles from issuing a branch to its
// write stage.
const branchPipelineCycles = 3

// A BranchUnit performs branch operations
type BranchUnit struct{ branchOps }

// branchOps supplies branch semantics and fetch redirection to both models.
type branchOps struct {
	cu *ComputeUnit

	alu emu.ALU
}

// NewBranchUnit creates a new branch unit, injecting the dependency of
// the compute unit.
func NewBranchUnit(
	cu *ComputeUnit,
	alu emu.ALU,
) *BranchUnit {
	u := new(BranchUnit)
	u.cu = cu
	u.alu = alu
	return u
}

// CanAcceptWave checks if the buffer of the read stage is occupied or not
func (u *BranchUnit) CanAcceptWave() bool {
	return u.state().Read == 0
}

// IsIdle checks idleness
func (u *BranchUnit) IsIdle() bool {
	u.state().Idle = (u.state().Read == 0) && (u.state().Write == 0) && (u.state().Exec == 0)
	return u.state().Idle
}

// AcceptWave moves one wavefront into the read buffer of the branch unit
func (u *BranchUnit) AcceptWave(
	wave *Wavefront,
) {
	u.state().Read = u.cu.useWave(wave)
}

// Run executes three pipeline stages that are controlled by the BranchUnit
func (u *BranchUnit) Run() bool {
	madeProgress := false
	madeProgress = u.runWriteStage() || madeProgress
	madeProgress = u.runExecStage() || madeProgress
	madeProgress = u.runReadStage() || madeProgress
	return madeProgress
}

func (u *BranchUnit) runReadStage() bool {
	if u.state().Read == 0 {
		return false
	}

	if u.state().Exec == 0 {
		u.state().Exec = u.state().Read
		u.state().Read = 0

		return true
	}
	return false
}

func (u *BranchUnit) runExecStage() bool {
	if u.state().Exec == 0 {
		return false
	}

	if u.state().Write == 0 {
		u.cu.comp.State.BranchTaken = u.executeBranch(u.cu.wave(u.state().Exec))

		u.state().Write = u.state().Exec
		u.state().Exec = 0
		return true
	}
	return false
}

func (u *branchOps) executeBranch(wave *Wavefront) bool {
	// The ALU writes the PC only when the branch is taken, even if the
	// target is the next instruction.
	operation := wave.emulation()
	// S_SWAPPC saves the next PC before replacing it with the target.
	if inst := operation.Inst(); inst != nil && inst.InstName == "s_swappc_b64" {
		operation.SetPC(operation.PC() + uint64(operation.Inst().ByteSize))
	}
	u.alu.Run(operation)
	return operation.pcWritten
}

func (u *BranchUnit) runWriteStage() bool {
	if u.state().Write == 0 {
		return false
	}

	wave := u.cu.wave(u.state().Write)
	u.finishBranch(wave, u.cu.comp.State.BranchTaken)
	u.state().Write = 0
	u.state().Idle = false
	return true
}

func (u *branchOps) finishBranch(wave *Wavefront, taken bool) {
	u.cu.completeInstruction(wave, wave.InstID())

	if u.cu.comp.Spec.InstBlockByteSize > 0 && !taken {
		// Fetch continues in sequence, so the buffered instructions stay valid.
		u.setReadyAtNextPC(wave)
	} else {
		// The buffered lines are not on the taken path; drop them before the
		// PC update walks the buffer.
		wave.execution().InstBuffer = nil
		u.setReadyAtNextPC(wave)
		u.cu.redirectFetch(wave)
		u.delayIndirectTarget(wave)
	}
}

// delayIndirectTarget holds the first block request of the fetch stream that
// an indirect jump starts for Spec.IndirectJumpFetchCycles.
func (u *branchOps) delayIndirectTarget(wave *Wavefront) {
	n := u.cu.comp.Spec.IndirectJumpFetchCycles
	if n == 0 || !isIndirectJump(wave.Inst()) {
		return
	}
	at := u.cu.comp.Spec.Freq.NCyclesLater(n, u.cu.CurrentTime())
	wave.execution().BlockFetchNotBefore = at
	u.cu.comp.TickAt(at)
}

// setReadyAtNextPC readies the wavefront at the address it continues from.
func (u *branchOps) setReadyAtNextPC(wave *Wavefront) {
	if wave.Inst().AssignsPC() {
		// The PC already holds the address to continue at. A PC-relative
		// branch leaves it one instruction short of that address.
		wave.execution().State = wavefront.WfReady
		return
	}

	u.cu.UpdatePCAndSetReady(wave)
}

func (u *BranchUnit) state() *StageState { return &u.cu.comp.State.Branch }
