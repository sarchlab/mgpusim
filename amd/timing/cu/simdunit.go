package cu

import (
	"strings"

	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
)

// A SIMDUnit performs branch operations
type SIMDUnit struct {
	hooking.HookableBase

	simdTrace
	index int

	alu emu.ALU

	// Pipeline mode fields (used when scoreboardEnabled)
	pipelineCapacity int

	scoreboardEnabled bool

	// issueOverlap releases the wavefront for its next issue during the last
	// execute cycle of an instruction (pipeline mode only).
	issueOverlap bool

	// uniformCycles gives f64 instructions the same execution time as others.
	uniformCycles bool

	NumSinglePrecisionUnit int
}

// NewSIMDUnit creates a new branch unit, injecting the dependency of
// the compute unit.
func NewSIMDUnit(
	cu *ComputeUnit,
	name string,
	alu emu.ALU,
) *SIMDUnit {
	u := new(SIMDUnit)
	u.name = name
	u.cu = cu
	u.alu = alu

	u.NumSinglePrecisionUnit = 16

	return u
}

// CanAcceptWave checks if the buffer of the read stage is occupied or not
func (u *SIMDUnit) CanAcceptWave() bool {
	if u.scoreboardEnabled {
		return len(u.state().Slots) < u.pipelineCapacity
	}
	return u.state().Exec == 0
}

// IsIdle checks if the buffer of the read stage is occupied or not
func (u *SIMDUnit) IsIdle() bool {
	if u.scoreboardEnabled {
		u.state().Idle = len(u.state().Slots) == 0
		return u.state().Idle
	}
	u.state().Idle = (u.state().Exec == 0)
	return u.state().Idle
}

// AcceptWave moves one wavefront into the read buffer of the branch unit
func (u *SIMDUnit) AcceptWave(wave *Wavefront) {
	cycleLeft := valuLatency(wave, u.NumSinglePrecisionUnit, u.uniformCycles)

	if u.scoreboardEnabled {
		slot := SIMDSlotState{
			WF:     u.cu.useWave(wave),
			Cycles: cycleLeft,
			Inst:   wave.InstID(),
		}
		u.state().Slots = append(u.state().Slots, slot)
		u.state().Slots[len(u.state().Slots)-1].Task = u.logPipelineTaskStart(wave.InstID())
		return
	}

	u.state().Exec = u.cu.useWave(wave)
	u.state().Cycles = cycleLeft
	u.state().Task = u.logPipelineTaskStart(u.cu.wave(u.state().Exec).InstID())
}

func valuLatency(wave *Wavefront, width int, uniform bool) int {
	cycleLeft := 64 / width
	if !uniform && strings.Contains(wave.Inst().InstName, "f64") {
		cycleLeft = 64 / (width / 2)
	}

	return max(1, cycleLeft)
}

// Run executes three pipeline stages that are controlled by the SIMDUnit
func (u *SIMDUnit) Run() bool {
	if u.scoreboardEnabled {
		madeProgress := u.runPipelined()
		return u.cu.finishMatrixCore(u.index) || madeProgress
	}
	return u.runExecStage()
}

func (u *SIMDUnit) runPipelined() bool {
	if len(u.state().Slots) == 0 {
		return false
	}

	madeProgress := false
	remaining := make([]SIMDSlotState, 0, len(u.state().Slots))

	for _, slot := range u.state().Slots {
		slot.Cycles--
		madeProgress = true
		wave := u.cu.wave(slot.WF)

		lastCycle := u.issueOverlap && slot.Cycles == 1
		if !slot.Released && (slot.Cycles <= 0 || lastCycle) {
			// The result is usable from here on, so the wavefront can issue
			// its next instruction while this one finishes its last cycle.
			u.alu.Run(wave.emulation())
			u.cu.UpdatePCAndSetReady(wave)
			slot.Released = true
		}

		if slot.Cycles <= 0 {
			u.logPipelineTaskEnd(slot.Task)
			// An MFMA completes when the matrix core finishes it.
			if !u.cu.holdsMatrixInstruction(u.index, slot.Inst) {
				u.cu.completeInstruction(wave, slot.Inst)
			}
		} else {
			remaining = append(remaining, slot)
		}
	}

	u.state().Slots = remaining
	return madeProgress
}

func (u *SIMDUnit) runExecStage() bool {
	if u.state().Exec == 0 {
		return false
	}

	u.state().Cycles--
	if u.state().Cycles > 0 {
		return true
	}

	u.alu.Run(u.cu.wave(u.state().Exec).emulation())
	u.cu.UpdatePCAndSetReady(u.cu.wave(u.state().Exec))

	u.logPipelineTaskEnd(u.state().Task)
	u.cu.completeInstruction(u.cu.wave(u.state().Exec), u.cu.wave(u.state().Exec).InstID())

	u.state().Exec = 0
	return true
}

type simdTrace struct {
	cu   *ComputeUnit
	name string
}

// logPipelineTaskStart starts the per-SIMD pipeline task for the given
// instruction and returns the task ID (v4 used the string ID
// inst+"_simd_exec").
//
// The task keeps the SIMD's owner name and What label for trace identity.
// SIMD views are not registered simulation entities. The sample reporter uses
// one simulation observer to route completed pipeline tasks by their SIMD name
// to per-SIMD BusyTimeTracers; it does not subscribe on the SIMD view itself.
// The parent instruction task belongs to the CU component.
func (u *simdTrace) logPipelineTaskStart(inst uint64) uint64 {
	taskID := u.cu.comp.TaskTracker().StartTask(u, tasks.StartInfo{
		ParentID: u.cu.comp.State.InstTasks[inst],
		Kind:     "pipeline",
		What:     u.Name() + "." + u.cu.execUnitToString(u.cu.instruction(inst).ExeUnit),
	})

	return taskID
}

func (u *simdTrace) logPipelineTaskEnd(taskID uint64) {
	u.cu.comp.TaskTracker().EndTask(taskID)
}

// Name names the unit
func (u *simdTrace) Name() string {
	return u.name
}

// CurrentTime returns the current time of the compute unit the SIMD unit
// belongs to. It makes the SIMD unit a tracing domain.
func (u *simdTrace) CurrentTime() timing.VTimeInPicoSec {
	return u.cu.comp.CurrentTime()
}

func (u *simdTrace) TaskTracker() *tasks.Tracker { return u.cu.comp.TaskTracker() }

func (u *SIMDUnit) state() *SIMDState { return &u.cu.comp.State.SIMDs[u.index] }
