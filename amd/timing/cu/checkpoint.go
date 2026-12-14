package cu

import (
	"fmt"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

func handleOf(w *Wavefront) waveHandle {
	if w == nil {
		return 0
	}
	return w.handle
}
func (cu *ComputeUnit) wave(id waveHandle) *Wavefront {
	if id == 0 {
		return nil
	}
	index := slotIndex(id)
	if index < 0 || index >= len(cu.comp.State.Waves) {
		panic("cu: invalid wave slot")
	}
	state := &cu.comp.State.Waves[index]
	if state.ID == 0 || state.Generation != uint32(id>>32) {
		panic("cu: stale wave slot")
	}
	if index >= len(cu.waveViews) {
		cu.waveViews = make([]*Wavefront, len(cu.comp.State.Waves))
	}
	w := cu.waveViews[index]
	if w == nil || w.handle != id || w.UID != state.ID {
		// Never repurpose a view: an old reference must remain stale.
		w = &Wavefront{cu: cu, UID: state.ID, handle: id}
		cu.waveViews[index] = w
	}
	return w
}

func (cu *ComputeUnit) group(index int) *WorkGroup {
	uid := cu.comp.State.Groups[index].Raw.UID
	if index >= len(cu.groupViews) {
		cu.groupViews = make([]*WorkGroup, len(cu.comp.State.Groups))
	}
	g := cu.groupViews[index]
	if g == nil || g.UID != uid {
		g = &WorkGroup{cu: cu, UID: uid, slot: index}
		cu.groupViews[index] = g
	}
	return g
}

func (cu *ComputeUnit) instruction(id uint64) *insts.Inst {
	if id == 0 {
		return nil
	}
	v, ok := cu.comp.State.Instructions[id]
	if !ok {
		panic(fmt.Sprintf("cu: missing instruction %d", id))
	}
	decoded, err := cu.decodeDescription(v.Raw, v.PC)
	if err != nil {
		panic(fmt.Sprintf("cu: decode instruction %d: %v", id, err))
	}
	return decoded
}

func (cu *ComputeUnit) rememberInstruction(owner waveHandle, instruction InstructionState) {
	if instruction.ID == 0 {
		return
	}
	if cu.comp.State.Instructions == nil {
		cu.comp.State.Instructions = make(map[uint64]InstructionState)
	}
	old := cu.comp.State.Instructions[instruction.ID]
	if old.Owner != 0 && old.Owner != owner {
		panic("cu: instruction belongs to another wave slot")
	}
	instruction.Owner = owner
	instruction.ExecutionPending = old.ExecutionPending
	cu.comp.State.Instructions[instruction.ID] = instruction
}

func (cu *ComputeUnit) allocateGroup(raw kernels.WorkGroupValue, req messaging.Msg) *WorkGroup {
	for index := range cu.comp.State.Groups {
		if cu.comp.State.Groups[index].Occupied {
			continue
		}
		cu.comp.State.Groups[index] = WorkGroupState{Occupied: true, Raw: raw, Request: req}
		return cu.group(index)
	}
	panic("cu: hardware work-group slots exhausted")
}
func (cu *ComputeUnit) allocateWave(group *WorkGroup, index int, value WaveState) *Wavefront {
	for slot := range cu.comp.State.Waves {
		old := &cu.comp.State.Waves[slot]
		if old.ID != 0 {
			continue
		}
		generation := old.Generation + 1
		if generation == 0 {
			panic("cu: wave slot generation exhausted")
		}
		value.Generation, value.Group, value.Index = generation, group.slot, index
		*old = value
		handle := makeWaveHandle(slot, generation)
		group.state().Waves = append(group.state().Waves, handle)
		return cu.wave(handle)
	}
	panic("cu: hardware wavefront slots exhausted")
}
func (cu *ComputeUnit) newGroup(raw *kernels.WorkGroup, req messaging.Msg) *WorkGroup {
	free := 0
	for i := range cu.comp.State.Waves {
		if cu.comp.State.Waves[i].ID == 0 {
			free++
		}
	}
	if free < len(raw.Wavefronts) {
		panic("cu: hardware wavefront slots exhausted")
	}
	group := cu.allocateGroup(kernels.WorkGroupSnapshot(raw), req)
	group.state().LDS = make([]byte, raw.Packet.GroupSegmentSize)
	for i, w := range raw.Wavefronts {
		value := WaveState{ID: w.UID, HasScoreboard: cu.comp.Spec.RegisterScoreboard}
		value.Execution.SampleIssueTime = w.IssueTime
		value.Execution.SampleFinishTime = w.FinishTime
		value.Execution.PID = req.Payload.(protocol.MapWGReq).PID
		value.Execution.InstBuffer = make([]byte, 0, 256)
		cu.allocateWave(group, i, value)
	}
	return group
}

// useWave is the stable reference stored by pipeline and queue state.
func (cu *ComputeUnit) useWave(w *Wavefront) waveHandle {
	if w == nil {
		return 0
	}
	if w.cu != cu {
		panic("cu: wavefront is not owned by this CU")
	}
	return w.handle
}

func (cu *ComputeUnit) fetchState(v *InstFetchReqInfo) FetchState {
	return FetchState{Req: v.Req, WF: cu.useWave(v.Wavefront), Address: v.Address, Task: v.FetchTaskID,
		Epoch: v.Epoch, Prefetch: v.Prefetch}
}
func (cu *ComputeUnit) scalarState(v *ScalarMemAccessInfo) ScalarAccessState {
	return ScalarAccessState{Req: v.Req, WF: cu.useWave(v.Wavefront), Inst: v.InstID, Register: v.DstSGPR.RegType}
}
func (cu *ComputeUnit) vectorState(v VectorMemAccessInfo) VectorAccessState {
	s := VectorAccessState{Read: v.Read, Write: v.Write, WF: cu.useWave(v.Wavefront), Inst: v.InstID}
	for _, l := range v.laneInfo {
		lane := LaneState{Lane: l.laneID, Count: l.regCount, Offset: l.addrOffsetInCacheLine}
		if l.reg != nil {
			lane.Register = l.reg.RegType
		}
		s.Lanes = append(s.Lanes, lane)
	}
	return s
}
func (v VectorAccessState) requestID() uint64 {
	if v.Read.ID != 0 {
		return v.Read.ID
	}
	return v.Write.ID
}

// releaseInstruction checks the instruction's owning slot and execution state.
// No tracing status or CU-wide holder search participates in instruction lifetime.
func (cu *ComputeUnit) releaseInstruction(id uint64) {
	value, exists := cu.comp.State.Instructions[id]
	if !exists || value.ExecutionPending {
		return
	}
	if value.Owner != 0 {
		owner := &cu.comp.State.Waves[slotIndex(value.Owner)]
		if owner.ID != 0 && owner.Generation == uint32(value.Owner>>32) &&
			(owner.Execution.InstID == id || owner.Execution.ToIssueID == id) {
			return
		}
	}
	delete(cu.comp.State.Instructions, id)
}

// executionEnded differs from fully drained: prefetch can outlive S_ENDPGM.
func executionEnded(state wavefront.WfState) bool {
	return state == wavefront.WfDraining || state == wavefront.WfCompleted
}

// Completion retains the original hardware slots until all dependent work
// drains. This deliberately conservative timing model also delays CP release.
func (cu *ComputeUnit) retireGroups() {
	for index := range cu.comp.State.Groups {
		group := &cu.comp.State.Groups[index]
		if !group.Occupied || len(group.Waves) == 0 {
			continue
		}
		drained := true
		for _, handle := range group.Waves {
			if cu.wave(handle).execution().State != wavefront.WfCompleted {
				drained = false
				break
			}
		}
		if !drained {
			continue
		}
		wg := cu.group(index)
		if !cu.sendWGCompletionMessage(wg) {
			cu.comp.TickLater()
			continue
		}
		for _, handle := range group.Waves {
			cu.endWaveTask(cu.wave(handle))
		}
		cu.clearWGResource(wg)
		cu.completeWGTask(group.Request.ID)
		cu.retireGroup(index)
	}
}
func (cu *ComputeUnit) retireGroup(index int) {
	s := &cu.comp.State
	group := &s.Groups[index]
	for _, handle := range group.Waves {
		wave := &s.Waves[slotIndex(handle)]
		inst, next := wave.Execution.InstID, wave.Execution.ToIssueID
		delete(s.WFTimes, wave.ID)
		*wave = WaveState{Generation: wave.Generation}
		cu.releaseInstruction(inst)
		cu.releaseInstruction(next)
	}
	*group = WorkGroupState{}
}
