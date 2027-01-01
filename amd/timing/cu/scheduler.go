package cu

import (
	"errors"
	"log"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// Scheduler does its job
type Scheduler interface {
	Run() bool
}

// SchedulerImpl implements scheduler
// A Scheduler is the controlling unit of a compute unit. It decides which
// wavefront to fetch and to issue.
type SchedulerImpl struct {
	cu           *ComputeUnit
	fetchArbiter WfArbiter
	issueArbiter WfArbiter

	barrierBufferSize int

	stopTickingAfterNCyclesNoProgress int

	scoreboardEnabled bool

	// uniformVALUCycles drops the longer register-busy time of f64
	// instructions.
	uniformVALUCycles bool

	// issueRotation is set when the issue arbiter serves one SIMD per cycle.
	issueRotation bool

	// sccToBranchCycles is Spec.SCCToBranchCycles.
	sccToBranchCycles int
}

// NewScheduler returns a newly created scheduler, injecting dependency
// of the compute unit, the fetch arbiter, and the issue arbiter.
func NewScheduler(
	cu *ComputeUnit,
	fetchArbiter WfArbiter,
	issueArbiter WfArbiter,
) *SchedulerImpl {
	s := new(SchedulerImpl)
	s.cu = cu
	s.fetchArbiter = fetchArbiter
	s.issueArbiter = issueArbiter

	s.barrierBufferSize = 16

	s.stopTickingAfterNCyclesNoProgress = 4

	return s
}

// Run runs scheduler
func (s *SchedulerImpl) Run() bool {
	madeProgress := s.EvaluateInternalInst()
	madeProgress = s.decodeNextInst(s.scoreboardEnabled) || madeProgress
	madeProgress = s.DoIssue() || madeProgress
	if s.issueRotation {
		s.wakeForIssueTurns()
	}
	madeProgress = s.DoFetch() || madeProgress
	if !madeProgress {
		s.state().NoProgress++
	} else {
		s.state().NoProgress = 0
	}

	if s.state().NoProgress > s.stopTickingAfterNCyclesNoProgress {
		return false
	}
	return true
}

// wakeForIssueTurns schedules a tick at the next turn of every SIMD, other
// than the one served in this cycle, that has an instruction its execution
// unit could accept. Without it the compute unit could go idle while such an
// instruction only waits for its SIMD's turn.
func (s *SchedulerImpl) wakeForIssueTurns() {
	served := s.cu.servedSIMD()
	now := s.cu.CurrentTime()

	for simd, wfPool := range s.cu.WfPools {
		if simd != served && s.hasIssuableInst(wfPool) {
			s.cu.comp.TickAt(s.cu.nextIssueTurn(simd, now))
		}
	}
}

// hasIssuableInst reports whether a wavefront in the pool could issue now if
// it were the pool's turn.
func (s *SchedulerImpl) hasIssuableInst(wfPool *WavefrontPool) bool {
	for _, handle := range wfPool.ids() {
		wf := wfPool.cu.wave(handle)
		if wf.execution().State != wavefront.WfReady {
			continue
		}

		inst := wf.NextInst()
		if inst == nil || s.cu.sccBranchWaits(wf, inst) || s.cu.waitsForOrderedVector(wf, inst) ||
			s.cu.matrixCoreWaits(wf, inst) {
			continue
		}

		if s.cu.issueDelayed(wf, inst) {
			continue
		}

		if inst.ExeUnit == insts.ExeUnitSpecial ||
			s.getUnitToIssueTo(inst.ExeUnit).CanAcceptWave() {
			return true
		}
	}

	return false
}

// DecodeNextInst decodes the next instruction of each ready wavefront.
func (s *SchedulerImpl) DecodeNextInst() bool {
	return s.decodeNextInst(false)
}

// Internal instructions do not consult the register scoreboard. Age the
// counters during the decode walk, before arbitration checks hazards.
func (s *SchedulerImpl) decodeNextInst(tickScoreboards bool) bool {
	madeProgress := false
	for _, pool := range s.cu.WfPools {
		for _, handle := range pool.ids() {
			wf := pool.cu.wave(handle)
			wave := wf.state()
			if tickScoreboards && wave.HasScoreboard && wave.Scoreboard.AnyBusy() {
				wave.Scoreboard.Tick()
				madeProgress = true
			}

			state := &wave.Execution
			if len(state.InstBuffer) == 0 {
				state.InstBufferStartPC = state.PC &^ (s.cu.fetchUnitByteSize() - 1)
				continue
			}
			if state.State != wavefront.WfReady || state.ToIssueID != 0 {
				continue
			}

			buf := state.InstBuffer[state.PC-state.InstBufferStartPC:]
			if len(buf) < 4 {
				continue
			}
			inst, err := s.cu.Decoder.Decode(buf)
			if err != nil {
				s.mustBeSupported(wf, err)
				continue
			}
			next := InstructionState{ID: s.cu.comp.NewID(), PC: inst.PC,
				Raw: append([]byte(nil), buf[:inst.ByteSize]...)}
			s.cu.rememberInstruction(handle, next)
			wf.SetNextInstID(next.ID)
			madeProgress = true
		}
	}
	return madeProgress
}

// mustBeSupported stops the simulation when the decoder reports that the
// wavefront's next instruction is complete but not supported. Any other
// decode error means that the instruction's bytes are not all fetched yet,
// and the scheduler decodes again when more arrive; this one would leave the
// wavefront at its PC for ever.
func (s *SchedulerImpl) mustBeSupported(wf *Wavefront, err error) {
	var unsupported *insts.UnsupportedInstError
	if !errors.As(err, &unsupported) {
		return
	}

	start := wf.PC() - wf.execution().InstBufferStartPC
	log.Panicf("%s: failed to decode instruction at PC=0x%x: %v (bytes: %x)",
		s.cu.comp.Name(), wf.PC(), err,
		wf.execution().InstBuffer[start:start+uint64(unsupported.ByteSize)])
}

// DoFetch function of the scheduler will fetch instructions from the
// instruction memory. Without block fetch it requests the next line of the
// one wavefront that has waited longest.
func (s *SchedulerImpl) DoFetch() bool {
	if s.cu.comp.Spec.InstBlockByteSize > 0 {
		return s.doBlockFetch()
	}

	madeProgress := false
	wfs := s.fetchArbiter.Arbitrate(s.cu.WfPools)

	fetchLimit := min(4, len(wfs))
	for idx := 0; idx < fetchLimit; idx++ {
		wf := wfs[idx]

		if !s.cu.instMemPort().CanSend() {
			continue
		}

		if len(wf.execution().InstBuffer) == 0 {
			wf.execution().InstBufferStartPC = wf.PC() &^ (InstFetchByteSize - 1)
		}
		addr := nextFetchPC(wf.execution())
		s.sendInstFetch(wf, addr, InstFetchByteSize, false)
		wf.execution().NextFetchPC = addr + InstFetchByteSize
		madeProgress = true
	}

	return madeProgress
}

// sendInstFetch sends one instruction-memory read for the wavefront: a fetch
// into its instruction buffer, or a prefetch whose data is dropped.
func (s *SchedulerImpl) sendInstFetch(wf *Wavefront, addr uint64, byteSize uint64, prefetch bool) {
	port, dst := s.cu.instMemPort(), s.cu.comp.Spec.InstMem
	if prefetch {
		port, dst = s.cu.instPrefetchPort(), s.cu.comp.Spec.InstPrefetchMem
	}
	req := messaging.Msg{ID: s.cu.comp.NewID(),
		Src: port.AsRemote(),
		Dst: dst, Payload: memprotocol.ReadReq{Address: addr,
			AccessByteSize: byteSize,
			PID:            wf.PID()}}

	info := new(InstFetchReqInfo)
	info.Req = req
	info.Address = addr
	info.Epoch = wf.execution().FetchEpoch
	info.Prefetch = prefetch

	// A prefetch belongs to no wavefront: the wavefront may end, and its slot
	// be reused, before the reply arrives, which is then dropped.
	if !prefetch {
		info.Wavefront = wf
		wf.execution().IsFetching = true
	}

	// Give instruction fetch its own unit location instead of letting it fall
	// back to the bare CU name (singleKindLocation's default). That keeps "one
	// location, one kind": the bare CU name is no longer a task row, and fetch
	// can't collide with the sampled wavefront task (which also used to fall
	// back to the bare CU name). A prefetch is a task kind of its own, at its
	// own location: it stalls no wavefront, so consumers that account for
	// wavefront time, such as the CPI stack tracer, must not count it as a
	// fetch. Its parent is the wavefront whose fetch stream issued it, which
	// may end first, as a memory request may outlive its instruction.
	kind, location := "fetch", s.cu.comp.Name()+".InstFetcher"
	if prefetch {
		kind, location = "prefetch", s.cu.comp.Name()+".InstPrefetcher"
	}
	info.FetchTaskID = s.cu.comp.TaskTracker().StartTask(s.cu.comp, tasks.StartInfo{
		ParentID: s.cu.comp.State.WFTasks[wf.UID],
		Kind:     kind,
		What:     kind,
		Location: location,
	})

	// The demand fetch is the one for the bytes right after the buffer; those
	// requested while it is in flight, and prefetches, wait for nothing.
	state := wf.execution()
	bufferEnd := state.InstBufferStartPC + uint64(len(state.InstBuffer))
	isDemandFetch := !prefetch && addr == bufferEnd&^(byteSize-1)
	if isDemandFetch && state.InFlightInsts == 0 && !s.cu.hasInstructionReady(wf) {
		// Fetching while nothing is in flight: the wavefront is stalled with no
		// instruction available, waiting on the fetch path. (A fetch issued
		// while an instruction executes leaves InFlightInsts > 0 and is silent;
		// one with decoded/available bytes is also silent because the real
		// blocker is the execution unit that has not accepted the ready
		// instruction yet.)
		s.cu.markWfMilestone(wf, tasks.MilestoneKindHardwareResource,
			s.cu.comp.Name()+".InstFetcher")
	}
	s.cu.comp.State.InstFetch = append(s.cu.comp.State.InstFetch, s.cu.fetchState(info))
	s.cu.startRequest(req, info.FetchTaskID)
	port.Send(req)
}

// DoIssue function of the scheduler issues fetched instruction to the decoding
// units
func (s *SchedulerImpl) DoIssue() bool {
	madeProgress := false

	wfs := s.issueArbiter.Arbitrate(s.cu.WfPools)
	for _, wf := range wfs {
		inst := wf.NextInst()
		if inst.ExeUnit == insts.ExeUnitSpecial {
			madeProgress = s.issueToInternal(wf) || madeProgress

			continue
		}

		unit := s.getUnitToIssueTo(inst.ExeUnit)
		if unit.CanAcceptWave() {
			wf.issueNext()

			s.cu.beginInstruction(wf, wf.InstID())

			if s.scoreboardEnabled && wf.scoreboard() != nil {
				latency := scoreboardLatency(inst, s.uniformVALUCycles)
				if cycles := s.cu.matrixCoreCycles(inst); cycles > 0 {
					latency = cycles
					s.cu.occupyMatrixCore(wf, inst)
				}
				if latency > 0 {
					wf.scoreboard().MarkBusy(
						inst, latency)
				}
			}

			if s.sccToBranchCycles > 0 && isScalarALU(inst) {
				wf.execution().SCCBranchNotBefore = s.cu.comp.Spec.Freq.NCyclesLater(
					s.sccToBranchCycles, s.cu.CurrentTime())
			}

			if inst.ExeUnit == insts.ExeUnitVMem {
				wf.state().VectorIssuedAt = s.cu.CurrentTime()
			}

			s.cu.noteIssue(wf, inst)
			unit.AcceptWave(wf)
			wf.execution().State = wavefront.WfRunning

			madeProgress = true
		}
	}
	return madeProgress
}

func (s *SchedulerImpl) issueToInternal(wf *Wavefront) bool {
	wf.issueNext()
	s.state().Internal = append(s.state().Internal, s.cu.useWave(wf))
	if inst := wf.Inst(); (s.cu.comp.Spec.IsCDNA3 || s.cu.comp.Spec.IsCDNA4) && inst.Opcode == 14 {
		// CDNA3 S_SLEEP durations are approximate. Use the upper end of
		// the specified 64-clock interval, starting at issue.
		cycles := 64 * int(inst.SImm16.IntValue&127)
		if cycles != 0 {
			wf.state().SleepUntil = s.cu.comp.Spec.Freq.NCyclesLater(cycles, s.cu.CurrentTime())
			s.cu.comp.TickAt(wf.state().SleepUntil)
		}
	}
	wf.execution().State = wavefront.WfRunning

	s.cu.beginInstruction(wf, wf.InstID())

	return true
}

func (s *SchedulerImpl) getUnitToIssueTo(u insts.ExeUnit) SubComponent {
	switch u {
	case insts.ExeUnitBranch:
		return s.cu.BranchUnit
	case insts.ExeUnitLDS:
		return s.cu.LDSDecoder
	case insts.ExeUnitVALU:
		return s.cu.VectorDecoder
	case insts.ExeUnitVMem:
		return s.cu.VectorMemDecoder
	case insts.ExeUnitScalar:
		return s.cu.ScalarDecoder
	default:
		log.Panic("not sure where to dispatch the instruction")
	}
	return nil
}

// EvaluateInternalInst updates the status of the instruction being executed
// in the scheduler.
func (s *SchedulerImpl) EvaluateInternalInst() bool {
	if len(s.state().Internal) == 0 {
		return false
	}

	madeProgress := false

	// released holds the waves that left the list because their barrier
	// opened while another wave of their work-group was evaluated.
	released := make(map[waveHandle]bool)
	newExecuting := s.state().Internal[:0]
	for _, id := range s.state().Internal {
		if released[id] {
			continue
		}

		executing := s.cu.wave(id)
		instruction := executing.InstID()
		instProgress := false
		instCompleted := false
		opensBarrier := false

		switch executing.Inst().Opcode {
		case 1: // S_ENDPGM
			instProgress, instCompleted, opensBarrier = s.evalSEndPgm(executing)
		case 10: // S_BARRIER
			instProgress, instCompleted, opensBarrier = s.evalSBarrier(executing)
		case 12: // S_WAITCNT
			instProgress, instCompleted = s.evalSWaitCnt(executing)
		case 14: // S_SLEEP
			if executing.state().SleepUntil <= s.cu.CurrentTime() {
				executing.state().SleepUntil = 0
				s.cu.UpdatePCAndSetReady(executing)
				instProgress, instCompleted = true, true
			}
		default:
			// The program has to make progress
			s.cu.UpdatePCAndSetReady(executing)
			instProgress = true
			instCompleted = true
		}
		madeProgress = instProgress || madeProgress

		if opensBarrier {
			s.openBarrier(executing, released)
		}

		if instCompleted {
			s.cu.completeInstruction(executing, instruction)
			if executionEnded(executing.execution().State) {
				s.cu.endWaveTask(executing)
			}
		} else {
			newExecuting = append(newExecuting, id)
		}
	}

	s.state().Internal = slices.DeleteFunc(newExecuting,
		func(id waveHandle) bool { return released[id] })

	return madeProgress
}

// evalSEndPgm ends the wavefront once its memory accesses have drained and
// its MFMA, if any, has completed. It reports whether that opens the barrier
// its work-group waits at: the wavefront was the last one the others at the
// barrier waited for.
func (s *SchedulerImpl) evalSEndPgm(
	wf *Wavefront,
) (madeProgress bool, instCompleted bool, opensBarrier bool) {
	wf.state().StopFetch = true
	if wf.execution().OutstandingVectorMemAccess > 0 ||
		wf.execution().OutstandingScalarMemAccess > 0 || s.cu.matrixPending(wf) {
		return false, false, false
	}

	// sampling
	now := s.cu.CurrentTime()
	if s.cu.comp.Resources.Sampler != nil && !s.cu.comp.Resources.Sampler.IfDisable() {
		issuetime, found := s.cu.comp.State.WFTimes[wf.UID]
		if found {
			finishtime := now
			wf.execution().SampleFinishTime = finishtime
			wf.execution().SampleIssueTime = issuetime
			delete(s.cu.comp.State.WFTimes, wf.UID)
		}
	}

	s.markMemDrained(wf, "s_endpgm")
	s.cu.markWfMilestone(wf, tasks.MilestoneKindWork, "execution")
	opensBarrier = s.areAllOtherWfsInWGAtBarrier(wf.group(), wf) &&
		!s.areAllOtherWfsExecutionEnded(wf.group(), wf)
	s.resetRegisterValue(wf)
	wf.execution().State = wavefront.WfCompleted
	if wf.execution().IsFetching {
		wf.execution().State = wavefront.WfDraining
	}

	return true, true, opensBarrier
}

func (s *SchedulerImpl) areAllOtherWfsExecutionEnded(
	wg *WorkGroup,
	currWf *Wavefront,
) bool {
	for _, wf := range wg.waves() {
		if wf.UID == currWf.UID {
			continue
		}

		if !executionEnded(wf.execution().State) {
			return false
		}
	}

	return true
}

func (s *SchedulerImpl) areAllOtherWfsInWGAtBarrier(
	wg *WorkGroup,
	currWf *Wavefront,
) bool {
	for _, wf := range wg.waves() {
		if wf.UID == currWf.UID {
			continue
		}

		if wf.execution().State != wavefront.WfAtBarrier &&
			!executionEnded(wf.execution().State) {
			return false
		}
	}

	return true
}

func (s *SchedulerImpl) resetRegisterValue(wf *Wavefront) {
	co := &wf.codeObject().Meta
	if co.WIVgprCount > 0 {
		vRegFile := s.cu.VRegFile[wf.execution().SIMDID].(*SimpleRegisterFile)
		vRegStorage := vRegFile.bytes()
		data := make([]byte, co.WIVgprCount*4)
		for i := 0; i < 64; i++ {
			offset := uint64(wf.execution().VRegOffset + vRegFile.ByteSizePerLane*i)
			copy(vRegStorage[offset:], data)
		}
	}

	if co.WFSgprCount > 0 {
		sRegFile := s.cu.SRegFile.(*SimpleRegisterFile)
		sRegStorage := sRegFile.bytes()
		data := make([]byte, co.WFSgprCount*4)
		offset := uint64(wf.execution().SRegOffset)
		copy(sRegStorage[offset:], data)
	}
}

// evalSBarrier brings the wavefront to the barrier. When every wavefront of
// its work-group that still runs is there, the barrier opens: the wavefront's
// s_barrier completes, and the caller releases the others. Otherwise the
// wavefront waits in the barrier buffer, with its s_barrier completed, or, if
// the buffer is full, stays in the scheduler with its s_barrier pending.
func (s *SchedulerImpl) evalSBarrier(
	wf *Wavefront,
) (madeProgress bool, instCompleted bool, opensBarrier bool) {
	wf.execution().State = wavefront.WfAtBarrier

	if s.areAllLiveWfInWGAtBarrier(wf.group()) {
		return true, true, true
	}

	if len(s.state().Barrier) < s.barrierBufferSize {
		s.state().Barrier = append(s.state().Barrier, s.cu.useWave(wf))
		return true, true, false
	}

	return false, false, false
}

// areAllLiveWfInWGAtBarrier reports whether every wavefront of the work-group
// whose execution has not ended is at the barrier. A wavefront that ran
// s_endpgm never reaches the barrier, and the others do not wait for it.
func (s *SchedulerImpl) areAllLiveWfInWGAtBarrier(wg *WorkGroup) bool {
	for _, wf := range wg.waves() {
		state := wf.execution().State
		if state != wavefront.WfAtBarrier && !executionEnded(state) {
			return false
		}
	}
	return true
}

// openBarrier releases the wavefronts of the opener's work-group that wait at
// the barrier: each continues after its s_barrier. The opener is the
// wavefront that reached the barrier last, or the one whose s_endpgm the
// others waited for; the caller completes its instruction. An s_barrier
// completes once: when its wavefront enters the barrier buffer or opens the
// barrier, or here, for a wavefront that found the buffer full and still
// holds its s_barrier in the scheduler. Those wavefronts are recorded as
// released, so that the caller drops them from the scheduler. The wavefronts
// whose execution has ended are left alone.
func (s *SchedulerImpl) openBarrier(opener *Wavefront, released map[waveHandle]bool) {
	wg := opener.group()
	for _, wf := range wg.waves() {
		if wf.execution().State != wavefront.WfAtBarrier {
			continue
		}

		buffered := slices.Contains(s.state().Barrier, wf.handle)
		if !buffered && wf.handle != opener.handle {
			s.cu.completeInstruction(wf, wf.InstID())
			released[wf.handle] = true
		}

		s.cu.UpdatePCAndSetReady(wf)
	}

	s.removeAllWfFromBarrierBuffer(wg)
}

func (s *SchedulerImpl) removeAllWfFromBarrierBuffer(wg *WorkGroup) {
	newBarrierBuffer := make([]waveHandle, 0, s.barrierBufferSize)
	for _, id := range s.state().Barrier {
		wavefront := s.cu.wave(id)
		if wavefront.group().UID != wg.UID {
			newBarrierBuffer = append(newBarrierBuffer, id)
		}
	}
	s.state().Barrier = newBarrierBuffer
}

func (s *SchedulerImpl) evalSWaitCnt(
	wf *Wavefront,
) (madeProgress bool, instCompleted bool) {
	done := true
	inst := wf.Inst()

	// A clock read contributes one LGKM count until its deadline.
	// A real memory reply can satisfy a partial wait sooner, so leave
	// the wait active and recheck the combined count on either event.
	issue := &wf.state().Issue
	issue.retireClocks(s.cu.CurrentTime())
	pending := wf.execution().OutstandingScalarMemAccess
	if need := pending + len(issue.RealtimeReady) - inst.LKGMCNT; need > 0 {
		if need <= len(issue.RealtimeReady) {
			s.cu.comp.TickAt(issue.RealtimeReady[need-1])
		}
		done = false
	}

	if wf.execution().OutstandingVectorMemAccess > inst.VMCNT {
		done = false
	}

	if done && inst.VMCNT == 0 && wf.state().VectorReadVisibleAt > s.cu.CurrentTime() {
		s.cu.comp.TickAt(wf.state().VectorReadVisibleAt)
		return false, false
	}

	if done {
		s.cu.resumeAfterWait(wf, inst)
		// The outstanding memory accesses the S_WAITCNT was waiting on have
		// drained to the requested counts: mark the end of that wait.
		s.markMemDrained(wf, "s_waitcnt")
		s.cu.UpdatePCAndSetReady(wf)
		return true, true
	}

	return false, false
}

// markMemDrained records a "data" milestone on a wavefront's instruction task,
// marking the moment the memory accesses it was waiting on have drained.
func (s *SchedulerImpl) markMemDrained(wf *Wavefront, what string) {
	s.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: s.cu.comp.State.InstTasks[wf.InstID()],
		Kind:   tasks.MilestoneKindData,
		What:   what,
	})
}

func workGroupTimings(wg *WorkGroup) []protocol.WavefrontTiming {
	times := make([]protocol.WavefrontTiming, 0, len(wg.waves()))
	for _, w := range wg.waves() {
		times = append(
			times,
			protocol.WavefrontTiming{WavefrontID: w.UID,
				IssueTime: w.execution().SampleIssueTime, FinishTime: w.execution().SampleFinishTime},
		)
	}
	return times
}

func (s *SchedulerImpl) state() *SchedulerState { return &s.cu.comp.State.Scheduler }
