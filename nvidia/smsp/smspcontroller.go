package smsp

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/nvidia/message"
	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

// SMSPController models one SM sub-partition: a warp scheduler that issues
// trace instructions into per-opcode pipelines and sends global memory
// accesses to its L1 vector cache.
type SMSPController struct {
	*Comp
}

type Spec struct {
	ToSM                   messaging.RemotePort `json:"to_sm"`
	ToVectorMem            messaging.RemotePort `json:"to_vector_mem"`
	Freq                   timing.Freq          `json:"freq"`
	Log2CacheLineSize      uint64               `json:"log2_cache_line_size"`
	MemResponseHandleWidth uint64               `json:"mem_response_handle_width"`
}

type State struct {
	Scheduler            SMSPSWarpScheduler
	ResourcePool         ResourcePool
	UnsentMemPipelines   []PipelineRef
	InflightMemPipelines map[uint64]PipelineRef
	FinishedWarps        []trace.WarpRef
	BarrierArrivals      []trace.WarpRef
	InstsCount           uint64
}

// Resources are shared with other components: the trace store, and the
// shared memory banks of the SM.
type Resources struct {
	Traces    *trace.Store
	SharedMem *SharedMemBanks
}
type Ports struct {
	ToSM        messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/nvidia/message.smsp"`
	ToVectorMem messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
}
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Middlewares struct{ Controller *SMSPController }

func (m *Middlewares) Initialize(c *Comp) {
	m.Controller = &SMSPController{Comp: c}
}
func (c *SMSPController) Handle(timing.Event) bool { return c.Tick() }

// Tick advances the SMSP by one cycle.
func (s *SMSPController) Tick() bool {
	madeProgress := false

	s.State.ResourcePool.Reset()
	s.State.ResourcePool.AdvanceCycle()

	madeProgress = s.reportBarrierArrivals() || madeProgress
	madeProgress = s.reportFinishedWarps() || madeProgress
	madeProgress = s.processSMInput() || madeProgress
	madeProgress = s.run() || madeProgress
	madeProgress = s.sendMemRequests() || madeProgress
	madeProgress = s.processMemRsp() || madeProgress

	return madeProgress
}

func (s *SMSPController) processSMInput() bool {
	msg, ok := s.Ports.ToSM.PeekIncoming()
	if !ok {
		return false
	}

	switch msg := msg.Payload.(type) {
	case message.SMToSMSPMsg:
		if msg.ReleaseBarrier {
			s.releaseBarrier(msg.Block)
		} else {
			s.State.Scheduler.insertWarps(msg.WarpList, s.Resources.Traces)
		}
	default:
		panic(fmt.Sprintf("%s: unexpected message %T from SM", s.Name(), msg))
	}

	s.Ports.ToSM.RetrieveIncoming()

	return true
}

// releaseBarrier lets the warps of block that wait at a barrier issue again.
func (s *SMSPController) releaseBarrier(block trace.BlockRef) {
	for wi := range s.State.Scheduler.WarpUnits {
		wu := &s.State.Scheduler.WarpUnits[wi]
		if wu.AtBarrier && wu.Trace.Kernel == block.Kernel && wu.Trace.Block == block.Block {
			wu.AtBarrier = false
			wu.updateStatus()
		}
	}
}

// reportBarrierArrivals tells the SM about warps that issued a BAR.SYNC.
func (s *SMSPController) reportBarrierArrivals() bool {
	madeProgress := false

	for len(s.State.BarrierArrivals) > 0 && s.Ports.ToSM.CanSend() {
		s.Ports.ToSM.Send(messaging.Msg{
			ID: s.NewID(), Src: s.Ports.ToSM.AsRemote(), Dst: s.Spec.ToSM,
			Payload: message.SMSPToSMMsg{
				BarrierArrive: true, SMSPID: s.Name(), Warp: s.State.BarrierArrivals[0],
			},
		})
		s.State.BarrierArrivals = s.State.BarrierArrivals[1:]
		madeProgress = true
	}

	return madeProgress
}

func (s *SMSPController) releasePipelineSrcRegs(pipe *PipelineInstance) bool {
	if pipe.SrcRegsReleased {
		return false
	}

	s.State.Scheduler.warp(pipe.WarpID).Scoreboard.MarkSrcRegsConsumed(pipe.SrcRegs)
	pipe.MarkSrcRegsReleased()

	return true
}

func (s *SMSPController) releasePipelineDstRegs(pipe *PipelineInstance) bool {
	if pipe.DstRegsReleased {
		return false
	}

	s.State.Scheduler.warp(pipe.WarpID).Scoreboard.MarkDstRegsCompleted(pipe.DstRegs)
	pipe.MarkDstRegsReleased()

	return true
}

func (s *SMSPController) processMemRsp() bool {
	madeProgress := false

	for range max(s.Spec.MemResponseHandleWidth, 1) {
		msg, ok := s.Ports.ToVectorMem.PeekIncoming()
		if !ok {
			break
		}

		switch msg.Payload.(type) {
		case memprotocol.DataReadyRsp:
			s.completeMemPipeline(msg.RspTo)
		case memprotocol.WriteDoneRsp:
			s.completeMemPipeline(msg.RspTo)
		default:
			panic(fmt.Sprintf("%s: unexpected message %T from memory",
				s.Name(), msg))
		}

		s.Ports.ToVectorMem.RetrieveIncoming()

		madeProgress = true
	}

	return madeProgress
}

func (s *SMSPController) completeMemPipeline(reqID uint64) {
	ref, found := s.State.InflightMemPipelines[reqID]
	if !found {
		panic(fmt.Sprintf("%s: memory response to unknown request %d",
			s.Name(), reqID))
	}

	delete(s.State.InflightMemPipelines, reqID)
	pipe := s.State.Scheduler.pipeline(ref)

	pipe.MemReqsPending--
	if pipe.MemReqsPending > 0 || pipe.MemReqsSent < len(pipe.MemReqs) {
		return // other cache lines of the access are still outstanding
	}

	s.releasePipelineSrcRegs(pipe)
	s.releasePipelineDstRegs(pipe)
	pipe.MarkMemoryResponseReady()
	s.State.Scheduler.warp(pipe.WarpID).updateStatus()
}

// skipMaskedControlOps retires fully-masked BRA/EXIT instructions without
// sending them through a pipeline.
func (s *SMSPController) skipMaskedControlOps() bool {
	madeProgress := false

	for wi := range s.State.Scheduler.WarpUnits {
		wu := &s.State.Scheduler.WarpUnits[wi]
		for wu.HasMoreToIssue() && !wu.AtBarrier {
			inst := wu.NextInstruction(s.Resources.Traces)
			if inst.Mask != 0 || (inst.OpCode != "BRA" && inst.OpCode != "EXIT") {
				break
			}

			wu.NextIssueInstIndex++
			wu.UnfinishedInstsCount--
			s.State.InstsCount++
			madeProgress = true
		}

		wu.updateStatus()
	}

	return madeProgress
}

func (s *SMSPController) launchIssuedPipelines(issued []*IssueDecision) {
	for _, decision := range issued {
		pipe := decision.Pipeline
		s.State.InstsCount++

		if pipe.IsMemoryPipeline() {
			pipe.MarkMemoryRequestSent()
			s.releasePipelineSrcRegs(pipe)
			s.State.UnsentMemPipelines = append(s.State.UnsentMemPipelines, pipe.Ref())
		}

		if pipe.Barrier {
			s.State.BarrierArrivals = append(s.State.BarrierArrivals, decision.WarpUnit.Trace)
		}

		if pipe.SharedMem {
			pipe.SetSharedMemLatency(s.sharedMemLatency(pipe.SharedWavefronts))
		}

		decision.WarpUnit.updateStatus()
	}
}

// sharedMemLatency books the SM's shared-memory banks for an access issued
// now and returns its latency in cycles, waiting for the banks included.
func (s *SMSPController) sharedMemLatency(wavefronts int) int {
	period := s.Spec.Freq.Period()
	now := s.CurrentTime()
	occupancy := timing.VTimeInPicoSec(max(float64(wavefronts), SharedMemMinOccupancy) * float64(period))
	start := s.Resources.SharedMem.Reserve(now, occupancy)
	wait := int((start - now + period - 1) / period)

	return wait + SharedMemLatency + int(float64(wavefronts-1)*SharedMemReplayCycles+0.5)
}

func (s *SMSPController) tickInFlightPipelines() bool {
	madeProgress := false

	for wi := range s.State.Scheduler.WarpUnits {
		wu := &s.State.Scheduler.WarpUnits[wi]
		remaining := make([]PipelineInstance, 0, len(wu.InFlightPipelines))

		for pi := range wu.InFlightPipelines {
			pipe := &wu.InFlightPipelines[pi]
			if !pipe.Done && !pipe.IsMemoryPipeline() {
				madeProgress = pipe.Tick() || madeProgress

				if pipe.ReadyToReleaseSrcRegs() {
					madeProgress = s.releasePipelineSrcRegs(pipe) || madeProgress
				}
			}

			if pipe.Done {
				s.releasePipelineSrcRegs(pipe)
				s.releasePipelineDstRegs(pipe)
				if pipe.SharedStore {
					wu.PendingSharedStores--
				}
				wu.UnfinishedInstsCount--
				madeProgress = true

				continue
			}
			remaining = append(remaining, *pipe)
		}

		wu.InFlightPipelines = remaining
		wu.updateStatus()
	}

	return madeProgress
}

func (s *SMSPController) collectFinishedWarps() bool {
	madeProgress := false
	remaining := s.State.Scheduler.WarpUnits[:0]

	for wi := range s.State.Scheduler.WarpUnits {
		wu := &s.State.Scheduler.WarpUnits[wi]
		if wu.UnfinishedInstsCount == 0 && len(wu.InFlightPipelines) == 0 {
			s.State.FinishedWarps = append(s.State.FinishedWarps, wu.Trace)
			madeProgress = true

			continue
		}
		remaining = append(remaining, *wu)
	}

	s.State.Scheduler.WarpUnits = remaining

	return madeProgress
}

func (s *SMSPController) run() bool {
	if s.State.Scheduler.isEmpty() {
		return false
	}

	madeProgress := s.skipMaskedControlOps()

	issued := s.State.Scheduler.issueWarps(&s.State.ResourcePool, s.Resources.Traces)
	if len(issued) > 0 {
		s.launchIssuedPipelines(issued)

		madeProgress = true
	}

	madeProgress = s.tickInFlightPipelines() || madeProgress
	madeProgress = s.collectFinishedWarps() || madeProgress
	// a unit within its issue interval frees up by itself: keep ticking
	madeProgress = s.State.ResourcePool.AnyBusy() || madeProgress

	return madeProgress
}

func (s *SMSPController) reportFinishedWarps() bool {
	if len(s.State.FinishedWarps) == 0 || !s.Ports.ToSM.CanSend() {
		return false
	}

	msg := messaging.Msg{ID: s.NewID(), Src: s.Ports.ToSM.AsRemote(), Dst: s.Spec.ToSM, Payload: message.SMSPToSMMsg{
		WarpFinished: true,
		SMSPID:       s.Name(),
		Warp:         s.State.FinishedWarps[0],
	}}
	s.Ports.ToSM.Send(msg)
	s.State.FinishedWarps = s.State.FinishedWarps[1:]

	return true
}

// MemReqsPerCycle is the number of cache-line requests an SMSP sends to the
// L1 per cycle. A global access that touches n cache lines (a coalesced warp
// of 4-byte loads touches one, a fully scattered one 32) takes n cycles to
// send, and completes when every line has been answered.
const MemReqsPerCycle = 1

func (s *SMSPController) sendMemRequests() bool {
	madeProgress := false
	sent := 0

	for len(s.State.UnsentMemPipelines) > 0 && sent < MemReqsPerCycle && s.Ports.ToVectorMem.CanSend() {
		ref := s.State.UnsentMemPipelines[0]
		pipe := s.State.Scheduler.pipeline(ref)

		write := false
		switch pipe.CurrentStage().Def.Name {
		case "MemoryPipeRead":
		case "MemoryPipeWrite":
			write = true
		default:
			panic("unknown memory pipeline stage " + pipe.CurrentStage().Def.Name)
		}

		if pipe.MemReqs == nil {
			inst := &s.Resources.Traces.Warp(s.State.Scheduler.warp(pipe.WarpID).Trace).Instructions[pipe.InstIndex]
			pipe.MemReqs = s.memReqs(inst, write)
		}

		req := pipe.MemReqs[pipe.MemReqsSent]
		var msg messaging.Msg
		if write {
			msg = s.writeReq(req)
		} else {
			msg = s.readReq(req)
		}

		s.Ports.ToVectorMem.Send(msg)
		s.State.InflightMemPipelines[msg.ID] = ref
		pipe.MemReqsSent++
		pipe.MemReqsPending++
		sent++
		madeProgress = true

		if pipe.MemReqsSent == len(pipe.MemReqs) {
			s.State.UnsentMemPipelines = s.State.UnsentMemPipelines[1:]
		}
	}

	return madeProgress
}

// memReqs returns one request per cache line that a global access touches,
// covering the sectors it uses in that line. An instruction without lane
// addresses falls back to one request at its first address.
func (s *SMSPController) memReqs(inst *trace.InstructionTrace, write bool) []MemReq {
	log2 := s.Spec.Log2CacheLineSize
	lineSize := uint64(1) << log2

	var lines []uint64
	if inst.MemWidth != 0 {
		lines = trace.GlobalLines(trace.LaneAddresses(inst), inst.MemWidth)
	}

	if len(lines) == 0 {
		size := uint64(4)
		if !write {
			size = uint64(max(inst.MemAddressSuffix1, inst.MemWidth))
		}
		addr, byteSize := s.accessRange(inst.MemAddress, size)

		return []MemReq{{Address: HashAddress(addr, log2), ByteSize: byteSize}}
	}

	reqs := make([]MemReq, 0, len(lines))
	first := make([]uint64, 0, len(lines)) // lowest and highest byte used
	last := make([]uint64, 0, len(lines))

	for _, e := range lines {
		lo, hi := trace.LineSectorRange(e)
		line := lo / lineSize
		found := false

		for i := range reqs {
			if reqs[i].Address == line {
				first[i], last[i] = min(first[i], lo), max(last[i], hi)
				found = true

				break
			}
		}

		if !found {
			reqs = append(reqs, MemReq{Address: line})
			first = append(first, lo)
			last = append(last, hi)
		}
	}

	for i := range reqs {
		lo := max(first[i], reqs[i].Address*lineSize)
		hi := min(last[i], reqs[i].Address*lineSize+lineSize)
		reqs[i] = MemReq{Address: HashAddress(lo, log2), ByteSize: hi - lo}
	}

	return reqs
}

// HashAddress scrambles the cache line number of an address the way GPUs
// hash addresses across L2 slices and memory channels, so that power-of-two
// strides do not all land on a few L2 banks. A multiplicative hash of the
// line number's bits 10 and up is XORed into its low 10 bits; the line offset
// and the high bits are kept, so the mapping is one-to-one and cache capacity
// is unchanged.
func HashAddress(addr, log2LineSize uint64) uint64 {
	line := addr >> log2LineSize
	line ^= (line >> 10) * 0x9e3779b97f4a7c15 >> 54

	return line<<log2LineSize | addr&(1<<log2LineSize-1)
}

// accessRange clips an access so that it does not cross a cache line.
func (s *SMSPController) accessRange(addr, byteSize uint64) (uint64, uint64) {
	lineSize := uint64(1) << s.Spec.Log2CacheLineSize
	byteSize = max(byteSize, 1)

	if byteSize > lineSize {
		byteSize = lineSize
	}

	if addr%lineSize+byteSize > lineSize {
		addr = addr/lineSize*lineSize + lineSize - byteSize
	}

	return addr, byteSize
}

func (s *SMSPController) readReq(req MemReq) messaging.Msg {
	return messaging.Msg{
		ID:  s.NewID(),
		Src: s.Ports.ToVectorMem.AsRemote(),
		Dst: s.Spec.ToVectorMem,
		Payload: memprotocol.ReadReq{
			Address:        req.Address,
			AccessByteSize: req.ByteSize,
			PID:            1,
		},
	}
}

func (s *SMSPController) writeReq(req MemReq) messaging.Msg {
	return messaging.Msg{
		ID:  s.NewID(),
		Src: s.Ports.ToVectorMem.AsRemote(),
		Dst: s.Spec.ToVectorMem,
		Payload: memprotocol.WriteReq{
			Address: req.Address,
			Data:    make([]byte, req.ByteSize),
			PID:     1,
		},
	}
}

// GetTotalInstsCount returns the number of instructions issued or skipped
// so far.
func (s *SMSPController) GetTotalInstsCount() uint64 {
	return s.State.InstsCount
}

// Status reports how much work the SMSP holds: resident warps, memory
// requests waiting to be sent, and memory requests waiting for a response.
func (s *SMSPController) Status() (warps, unsentMem, inflightMem int) {
	return len(s.State.Scheduler.WarpUnits), len(s.State.UnsentMemPipelines),
		len(s.State.InflightMemPipelines)
}

func (s *State) Initialize(c *Comp) {
	if c.Resources.Traces == nil {
		panic("NVIDIA component requires a shared trace store")
	}
	if c.Spec.ToSM == "" || c.Spec.ToVectorMem == "" {
		panic(fmt.Sprintf("SMSP requires SM and memory destinations: to_sm=%q to_vector_mem=%q",
			c.Spec.ToSM, c.Spec.ToVectorMem))
	}
	if c.Resources.SharedMem == nil { // an SMSP built on its own, outside an SM
		c.Resources.SharedMem = NewSharedMemBanks(nil, c.Name()+".SharedMem")
	}
	s.Scheduler = *NewSMSPScheduler()
	s.ResourcePool = *NewH100SMSPResourcePool()
	s.InflightMemPipelines = make(map[uint64]PipelineRef)
}
