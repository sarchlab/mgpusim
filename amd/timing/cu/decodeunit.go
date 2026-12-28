package cu

import (
	"log"
	"slices"

	"github.com/sarchlab/akita/v5/sim/tasks"
)

// A DecodeUnit is any type of decode unit that takes one cycle to decode
type DecodeUnit struct {
	cu        *ComputeUnit
	ExecUnits []SubComponent // Execution units, index by SIMD number

	index int

	// stage names this decoder in the CU-qualified tracing location
	// "<cu>.<stage>" (the builder tags each decoder, e.g. "decode_scalar").
	stage string
}

// NewDecodeUnit creates a new decode unit
func NewDecodeUnit(cu *ComputeUnit) *DecodeUnit {
	du := new(DecodeUnit)
	du.cu = cu
	du.stage = "decode"
	return du
}

// AddExecutionUnit registers an executions unit to the decode unit, so that
// the decode unit knows where to send the instruction to after decoding.
// This function has to be called in the order of SIMD number.
func (du *DecodeUnit) AddExecutionUnit(cuComponent SubComponent) {
	du.ExecUnits = append(du.ExecUnits, cuComponent)
}

// CanAcceptWave checks if the DecodeUnit is ready to decode another
// instruction
func (du *DecodeUnit) CanAcceptWave() bool {
	return len(du.state().ToDecode) < 4
}

// IsIdle checks idleness
func (du *DecodeUnit) IsIdle() bool {
	du.state().Idle = (len(du.state().ToDecode) == 0) && (du.state().Decoded == false)
	return du.state().Idle
}

// AcceptWave takes a wavefront and decode the instruction in the next cycle
func (du *DecodeUnit) AcceptWave(
	wave *Wavefront,
) {
	if len(du.state().ToDecode) >= 4 {
		log.Panicf("Decode unit busy, please run CanAcceptWave before accepting a wave")
	}

	du.state().ToDecode = append(du.state().ToDecode, du.cu.useWave(wave))
	du.state().Decoded = false
	du.startDecodeSubtask(wave.InstID())
}

// Run decodes the instruction and sends the instruction to the next pipeline
// stage
func (du *DecodeUnit) Run() bool {
	madeProgress := false

	remaining := make([]waveHandle, 0, len(du.state().ToDecode))
	for i, id := range du.state().ToDecode {
		wave := du.cu.wave(id)
		simdID := wave.execution().SIMDID
		execUnit := du.ExecUnits[simdID]

		if execUnit.CanAcceptWave() {
			if i == 0 && du == du.cu.VectorMemDecoder && du.cu.comp.Spec.Texture.OldestStoreFirst {
				wave = du.preferOlderStore(wave)
			}
			inst := wave.InstID()
			du.endDecodeSubtask(inst)
			if inst != 0 && du.state().Done[inst] {
				du.markExecUnitReady(wave)
			}
			execUnit.AcceptWave(wave)
			if inst != 0 {
				delete(du.state().Done, inst)
			}
			madeProgress = true
		} else {
			remaining = append(remaining, id)
		}
	}
	du.state().ToDecode = remaining

	if len(du.state().ToDecode) > 0 && !du.state().Decoded {
		for _, id := range du.state().ToDecode {
			wave := du.cu.wave(id)
			inst := wave.InstID()
			du.endDecodeSubtask(inst)
			if inst != 0 {
				du.state().Done[inst] = true
			}
		}
		du.state().Decoded = true
		return true
	}

	return madeProgress
}

// The head wins the SIMD grant. Within that SIMD, use residency order
// among stores already queued for TA. Stop at any other operation and
// keep the relative order of all entries that remain in the decoder.
func (du *DecodeUnit) preferOlderStore(head *Wavefront) *Wavefront {
	q := du.state().ToDecode
	if len(q) < 2 || !ordinaryGlobalStore(head) {
		return head
	}
	pool := du.cu.WfPools[head.execution().SIMDID].ids()
	if len(pool) < 2 || pool[0] == head.handle {
		return head
	}
	end := 1
	for end < len(q) && ordinaryGlobalStore(du.cu.wave(q[end])) {
		end++
	}
	for _, id := range pool {
		if i := slices.Index(q[:end], id); i >= 0 {
			copy(q[1:i+1], q[:i])
			q[0] = id
			return du.cu.wave(id)
		}
	}
	return head
}

func ordinaryGlobalStore(w *Wavefront) bool {
	if w.InstID() == 0 {
		return false
	}
	i := w.Inst()
	return isFLATStore(i) && i.Segment == 2 && !i.SC1 &&
		!i.GlobalLevelCoherent && !i.SystemLevelCoherent
}

func (du *DecodeUnit) startDecodeSubtask(inst uint64) {
	if inst == 0 {
		return
	}

	taskID := du.cu.comp.TaskTracker().StartTask(du.cu.comp, tasks.StartInfo{
		ParentID: du.cu.comp.State.InstTasks[inst],
		Kind:     "pipeline",
		What:     du.cu.comp.Name() + "." + du.stage,
	})
	du.state().Tasks[inst] = taskID
}

func (du *DecodeUnit) endDecodeSubtask(inst uint64) {
	if inst == 0 {
		return
	}

	taskID, ok := du.state().Tasks[inst]
	if !ok {
		return
	}

	du.cu.comp.TaskTracker().EndTask(taskID)
	du.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: du.cu.comp.State.InstTasks[inst],
		Kind:   tasks.MilestoneKindWork,
		What:   du.cu.comp.Name() + "." + du.stage,
	})
	delete(du.state().Tasks, inst)
}

func (du *DecodeUnit) markExecUnitReady(wave *Wavefront) {
	if wave.InstID() == 0 {
		return
	}

	du.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: du.cu.comp.State.InstTasks[wave.InstID()],
		Kind:   tasks.MilestoneKindHardwareResource,
		What: du.cu.comp.Name() + "." +
			du.cu.execUnitToString(wave.Inst().ExeUnit),
	})
}

func (du *DecodeUnit) state() *DecoderState { return &du.cu.comp.State.Decoders[du.index] }
