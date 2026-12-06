// The MI300X vector memory path has one texture address unit (TA) and one
// texture data unit (TD) per CU. All SIMD units share their issue and write ports.
package cu

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// TextureSpec configures the grouped vector memory path. The zero value selects
// the conventional vector memory unit. Both pipelines admit one batch per cycle.
type TextureSpec struct {
	AddressTagBanks     int `json:"address_tag_banks"`     // modulo tag banks shared with the address translator
	StoreDataContexts   int `json:"store_data_contexts"`   // simultaneous payload instruction streams
	StoreDataLatency    int `json:"store_data_latency"`    // pipelined cycles following payload issue
	StoreIssueQuarters  int `json:"store_issue_quarters"`  // quarter cycles for the first payload round
	StoreReplayQuarters int `json:"store_replay_quarters"` // additional service per serialized word-position round

	TALatency          int `json:"ta_latency"`
	L1ReadBanks        int `json:"l1_read_banks"`         // dword banks on the L1V return path; zero disables arbitration
	L1ReadReplayCycles int `json:"l1_read_replay_cycles"` // cycles per additional word at one tag/data position in a batch
	// Zero-count wait visibility delays, calibrated jointly with cache timing.
	ReadNoticeAfterHandoff    int `json:"read_notice_after_handoff"`
	ReadNoticeAfterFirstWrite int `json:"read_notice_after_first_write"`
	ReadNoticeAfterLastWrite  int `json:"read_notice_after_last_write"`
	// Additional half cycles per extra distinct word at the busiest SIMD16 position.
	ExtraWordHalfCycles int `json:"extra_word_half_cycles"`
	StoreAckLatency     int `json:"store_ack_latency"` // cycles from ROB store ACK to eligibility for TD
	TDLatency           int `json:"td_latency"`
	BatchWidth          int `json:"batch_width"`     // maximum cache-line requests in an envelope
	WritebackWidth      int `json:"writeback_width"` // 32-bit VGPR values per CU per cycle
}

func (s TextureSpec) modelsReadCompletion() bool {
	return max(s.ReadNoticeAfterHandoff, s.ReadNoticeAfterFirstWrite,
		s.ReadNoticeAfterLastWrite, s.ExtraWordHalfCycles) > 0
}

func (s TextureSpec) enabled() bool { return s != (TextureSpec{}) }

func (s TextureSpec) validate(limit int) {
	if !s.enabled() {
		return
	}
	if s.L1ReadBanks < 0 || s.L1ReadReplayCycles < 0 || (s.L1ReadReplayCycles > 0 && s.L1ReadBanks == 0) {
		panic("cu: invalid L1 read bank or replay timing")
	}
	s.validateStoreData()
	if s.StoreAckLatency < 0 {
		panic("cu: negative store acknowledgement latency")
	}
	if min(s.ReadNoticeAfterHandoff, s.ReadNoticeAfterFirstWrite, s.ReadNoticeAfterLastWrite, s.ExtraWordHalfCycles) < 0 {
		panic("cu: negative vector read completion latency")
	}
	if s.TALatency < 1 || s.TDLatency < 1 || s.WritebackWidth < 1 || s.BatchWidth < 1 || s.BatchWidth > limit {
		panic("cu: TA and TD require positive latencies and widths, and an in-flight limit that fits a batch")
	}
}

// Every request from this CU must pass through the same in-order ROB.
// An enabled range filter also routes out-of-range addresses to its fallback.
func validateTextureRoute(m mem.AddressMapper) {
	dst := m.Destinations[0] // the caller has already validated the mapper
	for _, port := range m.Destinations[1:] {
		if port != dst {
			panic("cu: grouped vector memory requires a single ROB destination")
		}
	}
	if m.RangeHigh != 0 && m.Fallback != dst {
		panic("cu: grouped vector memory fallback must be the same ROB destination")
	}
}

type textureDest struct {
	Lane, Register                 int
	LineOffset, ValueOffset, Bytes int
}
type textureMember struct {
	Message      messaging.Msg
	Destinations []textureDest
	Sectors      []vectorcacheprotocol.StoreSector
}

// Duplicated lane reads of one word share its bank access. An unaligned
// access can touch two words, including when the coalescer splits a value.
func (m textureMember) readWords() []uint64 {
	var words []uint64
	for _, d := range m.Destinations {
		for w := d.LineOffset / 4; w <= (d.LineOffset+d.Bytes-1)/4; w++ {
			if !slices.Contains(words, uint64(w)) {
				words = append(words, uint64(w))
			}
		}
	}
	return words
}

type textureBatch struct {
	ID, Inst, Task   uint64
	Wave             waveHandle
	Members          []textureMember
	NonTemporal      bool
	FirstRead        bool // first real read batch of this instruction
	ReadDepth        int  // on its last real read batch only
	HandedOffAt      timing.VTimeInPicoSec
	StoreDataReadyAt timing.VTimeInPicoSec // zero for batches without modeled write payload service
	Last             bool
	ZeroLanes        uint64 // local BUFFER bounds result; these lanes issue no memory requests
}

// Every batch reserves a return record, including local bounds completions.
func (b textureBatch) slots() int { return max(1, len(b.Members)) }

type textureState struct {
	Wave                waveHandle     // decoded wave waiting to generate addresses
	Pending             []textureBatch // unsent suffix of one wave
	TA, TD              queueing.FastPipeline[textureBatch]
	StoreAcks           queueing.FastPipeline[textureBatch]
	Outstanding         []textureBatch        // from TA handoff to receipt of an in-order reply or local completion
	PressureSent        bool                  // sent a release notice for this credit stall
	InFlight            int                   // member slots from issue until writeback
	Member, Destination int                   // cursor within the complete batch at TD's exit
	TAWait              tasks.MilestoneKind   // current reason the head batch cannot leave TA
	TAOfferedAt         timing.VTimeInPicoSec // start of the pending link handoff
	FirstReadWrittenAt  timing.VTimeInPicoSec // batches retire in instruction order
	ReadNoticeAt        timing.VTimeInPicoSec // next CU-wide read-completion notification
	Partial             []partialTextureValue // only for values crossing a cache block

	WaitingForStoreData  bool     // distinguishes the payload resource from member credits
	StoreDataFreeQuarter []uint64 // end of each CU-shared issuer reservation
	StoreDataInst        uint64   // instruction owning the current issuer
	StoreDataContext     int
}

func (s *textureState) initialize(c *Comp) {
	if latency := c.Spec.Texture.StoreAckLatency; latency > 0 {
		s.StoreAcks = queueing.MakeFastPipeline[textureBatch](1, latency, c.Spec.Freq, c)
	}
	s.TA = queueing.MakeFastPipeline[textureBatch](1, c.Spec.Texture.TALatency, c.Spec.Freq, c)
	s.TD = queueing.MakeFastPipeline[textureBatch](1, c.Spec.Texture.TDLatency, c.Spec.Freq, c)
}

type textureUnit struct {
	cu        *ComputeUnit
	addresses defaultCoalescer
}

func (u *textureUnit) state() *textureState    { return &u.cu.comp.State.Texture }
func (u *textureUnit) port() messaging.Port    { return u.cu.vectorMemPort() }
func (u *textureUnit) CanAcceptWave() bool     { return u.state().Wave == 0 && len(u.state().Pending) == 0 }
func (u *textureUnit) AcceptWave(w *Wavefront) { u.state().Wave = u.cu.useWave(w) }
func (u *textureUnit) IsIdle() bool {
	s := u.state()
	return u.CanAcceptWave() && s.TA.Size() == 0 && s.InFlight == 0
}

func (u *textureUnit) Run() bool {
	progress := u.writeback()
	progress = u.forwardStoreAck() || progress
	progress = u.receive() || progress
	progress = u.issue() || progress
	progress = u.prepare() || progress
	progress = u.enterTA() || progress
	s := u.state()
	if due, ok := s.TA.NextReadyTime(); ok {
		u.cu.comp.TickAt(due)
	}
	if s.StoreAcks.Size() > 0 {
		if due, ok := s.StoreAcks.NextReadyTime(); ok {
			u.cu.comp.TickAt(due)
		}
	}
	if due, ok := s.TD.NextReadyTime(); ok {
		u.cu.comp.TickAt(due)
	}
	return progress
}

// prepare snapshots operands while this instruction still owns the wave. The
// next wave cannot enter until all these batches have entered TA in order.
func (u *textureUnit) prepare() bool {
	s := u.state()
	if s.Wave == 0 {
		return false
	}
	w := u.cu.wave(s.Wave)
	if w.Inst().FormatType == insts.FLAT && u.cu.comp.Resources.ALU.ArchName() == "CDNA3" &&
		w.Inst().Segment == 0 && flatTargetsLDS(w) {
		if !u.cu.LDSUnit.CanAcceptWave() {
			return false
		}
		u.cu.LDSUnit.AcceptWave(w)
		s.Wave = 0
		return true
	}
	s.Pending = u.plan(w)
	if len(s.Pending) == 0 {
		u.cu.completeInstruction(w, w.InstID())
	} else {
		w.execution().OutstandingVectorMemAccess++
		if w.Inst().FormatType == insts.FLAT {
			w.execution().OutstandingScalarMemAccess++
		}
		s.Pending[len(s.Pending)-1].Last = true
	}
	u.cu.UpdatePCAndSetReady(w)
	s.Wave = 0
	return true
}

func (u *textureUnit) enterTA() bool {
	s := u.state()
	if len(s.Pending) == 0 || !s.TA.CanPush() {
		return false
	}
	b := s.Pending[0]
	b.Task = u.pipelineTask(b.Inst, "TA")
	u.reserveStoreData(&b)
	s.TA.Push(b)
	s.Pending[0] = textureBatch{}
	s.Pending = s.Pending[1:]
	return true
}

func (u *textureUnit) pipelineTask(inst uint64, name string) uint64 {
	c := u.cu.comp
	return c.TaskTracker().StartTask(c, tasks.StartInfo{
		ParentID: c.State.InstTasks[inst], Kind: "pipeline", What: c.Name() + "." + name,
	})
}

func (u *textureUnit) issue() bool {
	s := u.state()
	b, ok := s.TA.Peek()
	if !ok {
		return false
	}
	if wait := u.issueWait(b); wait != "" {
		return wait == tasks.MilestoneKindHardwareResource && !s.WaitingForStoreData && u.signalStorePressure(b)
	}
	s.PressureSent = false
	if b.ZeroLanes != 0 {
		u.releaseTA(0)
		return true
	}
	c := u.cu.comp
	msgs := make([]messaging.Msg, len(b.Members))
	for i, member := range b.Members {
		msgs[i] = member.Message
	}
	var envelope messaging.Msg
	if _, read := msgs[0].Payload.(memprotocol.ReadReq); read {
		envelope = batchmemprotocol.NewReadReq(c.NewID(), msgs)
		if c.Spec.Texture.L1ReadBanks > 0 {
			words := make([][]uint64, len(b.Members))
			for i, member := range b.Members {
				words[i] = member.readWords()
			}
			envelope = vectorbatch.WithReadWords(envelope, words)
		}
	} else {
		envelope = batchmemprotocol.NewWriteReq(c.NewID(), msgs)
		if !b.NonTemporal {
			sectors := make([][]vectorcacheprotocol.StoreSector, len(b.Members))
			for i, member := range b.Members {
				sectors[i] = member.Sectors
			}
			envelope = vectorbatch.WithStoreSectors(envelope, sectors)
		}
	}
	if b.NonTemporal {
		envelope = vectorbatch.WithNonTemporal(envelope)
	}
	for _, m := range msgs {
		u.cu.startRequest(m, c.State.InstTasks[b.Inst])
	}
	u.cu.startRequest(envelope, c.State.InstTasks[b.Inst])
	port := u.port()
	port.Send(envelope)
	if _, holdsHead := port.(*taOutputPort); holdsHead {
		s.TAWait = tasks.MilestoneKindNetworkBusy
		s.TAOfferedAt = c.CurrentTime()
	} else {
		// An ordinary buffered port takes ownership on Send.
		u.releaseTA(envelope.ID)
	}
	return true
}

// releaseTA transfers ownership and the busy interval at the same edge.
func (u *textureUnit) releaseTA(id uint64) {
	s := u.state()
	b, ok := s.TA.Pop()
	if !ok {
		panic("cu: transferred a batch without a ready TA head")
	}
	// A direct connection can accept on the same edge that TA presents the
	// batch. Only a later delivery completes a network wait interval.
	if b.Task != 0 && s.TAWait == tasks.MilestoneKindNetworkBusy && u.cu.comp.CurrentTime() > s.TAOfferedAt {
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: b.Task, Kind: s.TAWait, What: u.port().Name()})
	}
	s.TAWait = ""
	s.TAOfferedAt = 0
	u.cu.comp.TaskTracker().EndTask(b.Task)
	b.ID, b.Task = id, u.pipelineTask(b.Inst, "TD")
	if b.ReadDepth > 0 {
		b.HandedOffAt = u.cu.CurrentTime()
	}
	s.InFlight += b.slots()
	s.Outstanding = append(s.Outstanding, b)
}

// A TA task first accounts for pipeline work. Further intervals end when
// resources become available. Repeated retries do not create more milestones.
func (u *textureUnit) issueWait(b textureBatch) tasks.MilestoneKind {
	s := u.state()
	var wait tasks.MilestoneKind
	payload := b.StoreDataReadyAt > u.cu.CurrentTime()
	switch {
	case payload:
		u.cu.comp.TickAt(b.StoreDataReadyAt)
		wait = tasks.MilestoneKindHardwareResource
	case s.InFlight+b.slots() > u.cu.InFlightVectorMemAccessLimit:
		wait = tasks.MilestoneKindHardwareResource
	case b.ZeroLanes == 0 && !u.port().CanSend():
		wait = tasks.MilestoneKindNetworkBusy
	}
	if b.Task != 0 && (s.TAWait == "" || s.TAWait != wait || s.WaitingForStoreData != payload) {
		kind, what := s.TAWait, u.port().Name()
		switch kind {
		case "":
			kind, what = tasks.MilestoneKindWork, u.cu.comp.Name()+".TA"
		case tasks.MilestoneKindHardwareResource:
			what = u.cu.comp.Name() + ".vmem-inflight-reg"
			if s.WaitingForStoreData {
				what = u.cu.comp.Name() + ".TA.store-data"
			}
		}
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: b.Task, Kind: kind, What: what})
		s.TAWait = wait
	}
	s.WaitingForStoreData = payload
	return wait
}

// ACKs can overlap while they wait to become visible to TD.
func (u *textureUnit) forwardStoreAck() bool {
	s := u.state()
	if s.StoreAcks.Size() == 0 || !s.TD.CanPush() {
		return false
	}
	b, ok := s.StoreAcks.Pop()
	if !ok {
		return false
	}
	s.TD.Push(b)
	return true
}

// The batching ROB returns complete original groups, including singleton
// groups. Once correlated, a response takes the member request's place.
func (u *textureUnit) receive() bool {
	s := u.state()
	if len(s.Outstanding) == 0 {
		if _, ok := u.port().PeekIncoming(); ok {
			panic("cu: TD received an unexpected batch")
		}
		return false
	}
	b := s.Outstanding[0]
	target := &s.TD
	if u.cu.comp.Spec.Texture.StoreAckLatency > 0 && b.ZeroLanes == 0 {
		if _, store := b.Members[0].Message.Payload.(memprotocol.WriteReq); store {
			target = &s.StoreAcks
		}
	}
	// Loads and local completions cannot overtake an earlier store at TD.
	if (target == &s.TD && s.StoreAcks.Size() > 0) || !target.CanPush() {
		return false
	}
	if b.ZeroLanes == 0 && !u.receiveMemoryReply(&b) {
		return false
	}
	if b.Task != 0 && b.ZeroLanes == 0 {
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: b.Task, Kind: tasks.MilestoneKindData, What: u.port().Name(),
		})
	}
	target.Push(b)
	s.Outstanding[0] = textureBatch{}
	s.Outstanding = s.Outstanding[1:]
	return true
}

func (u *textureUnit) receiveMemoryReply(b *textureBatch) bool {
	rsp, ok := u.port().PeekIncoming()
	if !ok {
		return false
	}
	if rsp.RspTo != b.ID {
		panic("cu: TD received an unexpected batch")
	}
	switch p := rsp.Payload.(type) {
	case batchmemprotocol.BatchDataReadyRsp:
		if _, read := b.Members[0].Message.Payload.(memprotocol.ReadReq); !read || len(p.Members) != len(b.Members) {
			panic("cu: invalid read response batch")
		}
		for i, m := range p.Members {
			u.receiveMember(&b.Members[i], m.Message(rsp.Src, rsp.Dst))
		}
	case batchmemprotocol.BatchWriteDoneRsp:
		if _, write := b.Members[0].Message.Payload.(memprotocol.WriteReq); !write || len(p.Members) != len(b.Members) {
			panic("cu: invalid write response batch")
		}
		for i, m := range p.Members {
			u.receiveMember(&b.Members[i], m.Message(rsp.Src, rsp.Dst))
		}
	default:
		panic("cu: TD requires a batch memory response")
	}
	u.cu.completeRequest(b.ID)
	u.port().RetrieveIncoming()
	return true
}

func (u *textureUnit) receiveMember(member *textureMember, rsp messaging.Msg) {
	if rsp.RspTo != member.Message.ID {
		panic("cu: TD member does not match its original request")
	}
	u.cu.completeRequest(rsp.RspTo)
	member.Message = rsp
}

// Only a later batch of this instruction can be a missing sector contributor.
func (u *textureUnit) signalStorePressure(head textureBatch) bool {
	s := u.state()
	if s.PressureSent || len(head.Members) == 0 || len(head.Members[0].Sectors) == 0 || !u.port().CanSend() {
		return false
	}
	for _, b := range s.Outstanding {
		if b.Inst == head.Inst && len(b.Members) > 0 && len(b.Members[0].Sectors) > 0 {
			u.port().Send(messaging.Msg{ID: u.cu.comp.NewID(), Src: u.port().AsRemote(),
				Dst: u.cu.comp.Spec.VectorMemModules.Destinations[0], TrafficBytes: 4, Payload: vectorbatch.FlushStoreMembers{}})
			s.PressureSent = true
			return true
		}
	}
	return false
}
