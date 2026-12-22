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
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// TextureSpec configures the grouped vector memory path. The zero value selects
// the conventional vector memory unit. Both pipelines admit one batch per cycle.
type TextureSpec struct {
	StorePairEntries    int `json:"store_pair_entries"`    // Completed payloads that can wait for matching addresses.
	StoreAddressEntries int `json:"store_address_entries"` // Addresses that can wait for the later write data.
	StoreDataEntries    int `json:"store_data_entries"`    // Payload assembly contexts sharing the dword input banks.
	TALatency           int `json:"ta_latency"`
	L1ReadBanks         int `json:"l1_read_banks"`         // dword banks on the L1V return path; zero disables arbitration
	L1ReadReplayCycles  int `json:"l1_read_replay_cycles"` // cycles per extra word at a tag/data position
	// Zero-count wait visibility delays, calibrated jointly with cache timing.
	ReadNoticeAfterHandoff    int `json:"read_notice_after_handoff"`
	ReadNoticeAfterFirstWrite int `json:"read_notice_after_first_write"`
	ReadNoticeAfterLastWrite  int `json:"read_notice_after_last_write"`
	// Additional half cycles per extra distinct word at the busiest SIMD16 position.
	ExtraWordHalfCycles int `json:"extra_word_half_cycles"`
	// FairIssue serves wavefronts waiting to issue a vector memory instruction
	// least-recently-served first instead of by SIMD turn and pool order.
	FairIssue bool `json:"fair_issue"`
	// WideQuads issues a load or store of two to four dwords per lane in
	// groups of four consecutive lanes, also when the lanes are contiguous.
	WideQuads bool `json:"wide_quads"`
	// HoldGlobalBase delays a scalar ALU overwrite of a GLOBAL address pair
	// until this wave's last address batch enters TA.
	HoldGlobalBase bool `json:"hold_global_base"`
	// DescendingGroups gives the highest interleaved lane group priority
	// within each SIMD16 slice. Contiguous quads keep their lane order.
	DescendingGroups bool `json:"descending_groups"`
	// A store's payload leaves TA StoreDataLatency cycles after its
	// address stage. With StoreDataSerial the vector AT keeps StoreDataEntries
	// payloads in order and serves one at a time when its address reaches the
	// L1 data banks: a cycle per line at its busiest dword position and, with
	// StoreLanesPerBeat, at least a cycle per that many lanes.
	// StoreDataWaitEntries payloads can wait behind a held data exit before
	// TA stops admitting store batches.
	StoreDataLatency     int  `json:"store_data_latency"`
	StoreDataSerial      bool `json:"store_data_serial"`
	StoreLanesPerBeat    int  `json:"store_lanes_per_beat"`
	StoreDataWaitEntries int  `json:"store_data_wait_entries"`
	// StoreReply sends one completion through TD per store instruction
	// once every batch has been acknowledged. TD is busy on that store from its
	// last address handoff. A zero-count wait sees the store StoreNoticeLatency
	// cycles after the completion leaves TD.
	StoreReply         bool `json:"store_reply"`
	StoreNoticeLatency int  `json:"store_notice_latency"`
	// With StoreBufferEntries the vector L1 buffers that many members of whole
	// store instructions and streams each instruction once all of it has
	// arrived. Its lower write port takes a sector every StoreSectorInterval cycles
	// and L1 acknowledges StoreAcksPerCycle member sectors or lanes per cycle
	// of the sectors that follow another store's write of the same bytes.
	StoreBufferEntries  int `json:"store_buffer_entries"`
	StoreSectorInterval int `json:"store_sector_interval"`
	StoreAcksPerCycle   int `json:"store_acks_per_cycle"`
	// Each vector L1 set has one port for the lines it does not serve from a
	// resident copy: it spends SetPortStoreCycles on a line of a store
	// instruction and SetPortReadCycles on a non-temporal line read.
	SetPortStoreCycles int `json:"set_port_store_cycles"`
	SetPortReadCycles  int `json:"set_port_read_cycles"`
	// SetPortTemporalMiss charges allocating read misses the same read service.
	SetPortTemporalMiss bool `json:"set_port_temporal_miss"`
	// NTReadReturnPipeline applies the vector read response delay to bypasses.
	NTReadReturnPipeline bool `json:"nt_read_return_pipeline"`
	// SC1ReadLimit bounds occupied return slots after admitting a read
	// with SC1 set, except for full, aligned 64-byte device-scope quads.
	// Zero keeps the ordinary CU limit for all reads.
	SC1ReadLimit   int `json:"sc1_read_limit"`
	TDLatency      int `json:"td_latency"`
	BatchWidth     int `json:"batch_width"`     // maximum cache-line requests in an envelope
	WritebackWidth int `json:"writeback_width"` // 32-bit VGPR values per CU per cycle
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
	if !storedata.ValidCapacities(s.StorePairEntries, s.StoreAddressEntries, s.StoreDataEntries) {
		panic("cu: store data capacities must be all positive or all zero")
	}
	if s.L1ReadBanks < 0 || s.L1ReadReplayCycles < 0 || (s.L1ReadReplayCycles > 0 && s.L1ReadBanks == 0) {
		panic("cu: invalid L1 read bank or replay timing")
	}
	if min(s.ReadNoticeAfterHandoff, s.ReadNoticeAfterFirstWrite, s.ReadNoticeAfterLastWrite, s.ExtraWordHalfCycles) < 0 {
		panic("cu: negative vector read completion latency")
	}
	if min(s.StoreDataLatency, s.StoreNoticeLatency, s.StoreLanesPerBeat, s.StoreBufferEntries,
		s.StoreSectorInterval, s.StoreAcksPerCycle, s.SetPortStoreCycles, s.SetPortReadCycles,
		s.StoreDataWaitEntries) < 0 ||
		(s.StoreNoticeLatency > 0 && !s.StoreReply) || (s.StoreLanesPerBeat > 0 && !s.StoreDataSerial) {
		panic("cu: invalid vector store timing")
	}
	if s.TALatency < 1 || s.TDLatency < 1 || s.WritebackWidth < 1 || s.BatchWidth < 1 || s.BatchWidth > limit {
		panic("cu: TA and TD require positive latencies and widths, and an in-flight limit that fits a batch")
	}
	if s.SC1ReadLimit != 0 && s.SC1ReadLimit < s.BatchWidth {
		panic("cu: SC1 read limit must fit a complete batch")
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
	StoreLanes   int   // lanes with bytes in this store member
	LaneStarts   []int // for a store: offset in the line of the first byte of each lane that begins here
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
	LDSBase        uint32 // M0 captured at issue for direct LDS reads
	PayloadID      uint64
	ID, Inst, Task uint64
	Wave           waveHandle
	Members        []textureMember
	NonTemporal    bool
	SC1            bool
	Quad           bool // four consecutive lanes of a multi-dword access
	DeviceRead64B  bool // full aligned device-scope quad using the ordinary return window
	StoreReply     bool // acknowledgement of a store that completes through one TD reply
	FirstRead      bool // first real read batch of this instruction
	ReadDepth      int  // on its last real read batch only
	HandedOffAt    timing.VTimeInPicoSec
	Last           bool
	ZeroLanes      uint64 // lanes with at least one out-of-bounds BUFFER component
	ZeroWords      zeroWords
}

// Every batch reserves a return record, including local bounds completions.
func (b textureBatch) slots() int { return max(1, len(b.Members)) }

type textureState struct {
	TDCacheWaiting                    bool
	TDCacheWaitStart, TDCacheWaitTime timing.VTimeInPicoSec
	StoreData                         storeDataSource
	AddressWaitStart                  timing.VTimeInPicoSec
	AddressStalled                    bool
	AddressStallTime                  timing.VTimeInPicoSec
	Wave                              waveHandle     // decoded wave waiting to generate addresses
	Pending                           []textureBatch // unsent suffix of one wave
	PendingBase                       insts.RegType  // first SGPR of Pending's address pair, or InvalidRegType
	TA, TD                            queueing.FastPipeline[textureBatch]
	Offered                           textureBatch          // on the ROB link, out of TA's last stage
	OfferHeld                         bool                  // the link has not accepted Offered yet
	Outstanding                       []textureBatch        // awaiting an in-order reply or local completion
	StoreReplies                      int                   // stores awaiting TD after final TA handoff
	PressureSent                      bool                  // sent a release notice for this credit stall
	InFlight                          int                   // member slots from issue until writeback
	Member, Destination               int                   // cursor within the complete batch at TD's exit
	TAWait                            tasks.MilestoneKind   // current reason the head batch cannot leave TA
	TAOfferedAt                       timing.VTimeInPicoSec // start of the pending link handoff
	FirstReadWrittenAt                timing.VTimeInPicoSec // batches retire in instruction order
	ReadNoticeAt                      timing.VTimeInPicoSec // next CU-wide read-completion notification
	Partial                           []partialTextureValue // only for values crossing a cache block
}

func (s *textureState) initialize(c *Comp) {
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
	return u.CanAcceptWave() && s.TA.Size() == 0 && !s.OfferHeld && s.InFlight == 0 &&
		len(s.StoreData.Pending) == 0 && len(s.StoreData.Sent) == 0
}

func (u *textureUnit) Run() bool {
	progress := u.writeback()
	progress = u.acceptTDInput() || progress
	progress = u.serviceStoreData() || progress
	progress = u.issue() || progress
	progress = u.prepare() || progress
	progress = u.enterTA() || progress
	s := u.state()
	if due, ok := s.TA.NextReadyTime(); ok {
		u.cu.comp.TickAt(due)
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
	inst := w.Inst()
	if inst.FormatType == insts.FLAT && isCDNAALU(u.cu.comp.Resources.ALU.ArchName()) &&
		inst.Segment == 0 && flatTargetsLDS(w) {
		if !u.cu.LDSUnit.CanAcceptWave() {
			return false
		}
		u.cu.LDSUnit.AcceptWave(w)
		s.Wave = 0
		return true
	}
	if u.cu.orderedGlobal(w) {
		if !u.cu.issueGlobalLane(w) {
			return false
		}
		if w.state().CoherentIssue.Remaining == 0 {
			u.cu.UpdatePCAndSetReady(w)
			s.Wave = 0
		}
		return true
	}
	s.Pending = u.plan(w)
	if len(s.Pending) == 0 {
		u.cu.completeInstruction(w, w.InstID())
	} else {
		w.execution().OutstandingVectorMemAccess++
		if inst.FormatType == insts.FLAT {
			w.execution().OutstandingScalarMemAccess++
		}
		s.Pending[len(s.Pending)-1].Last = true
		if u.cu.comp.Spec.Texture.HoldGlobalBase {
			s.PendingBase = globalBase(inst)
		}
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
	for _, member := range b.Members {
		if u.cu.waitForPublication(member.Message) {
			return false
		}
	}
	if !u.queueStoreData(&b) {
		return false
	}
	b.Task = u.pipelineTask(b.Inst, "TA")
	s.TA.Push(b)
	s.Pending[0] = textureBatch{}
	s.Pending = s.Pending[1:]
	if b.Last {
		s.PendingBase = insts.InvalidRegType
	}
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
	if s.OfferHeld {
		return false
	}
	b, ok := s.TA.Peek()
	if !ok {
		return false
	}
	if wait := u.issueWait(b); wait != "" {
		return wait == tasks.MilestoneKindHardwareResource && u.signalStorePressure(b)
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
	envelope := u.envelope(&b, msgs)
	for _, m := range msgs {
		u.cu.startRequest(m, c.State.InstTasks[b.Inst])
	}
	u.cu.startRequest(envelope, c.State.InstTasks[b.Inst])
	port := u.port()
	port.Send(envelope)
	if _, holdsHead := port.(*taOutputPort); holdsHead {
		s.TAWait = tasks.MilestoneKindNetworkBusy
		s.TAOfferedAt = c.CurrentTime()
		u.setAddressWait(true)
		// The offered batch is out of the last stage, so the stages behind
		// it advance on this edge and a full TA admits a batch every cycle.
		// TA offers nothing else until the link has accepted this batch.
		s.Offered, _ = s.TA.Pop()
		s.OfferHeld = true
	} else {
		// An ordinary buffered port takes ownership on Send.
		u.releaseTA(envelope.ID)
	}
	return true
}

// envelope wraps the member requests of a batch with what the ROB, the AT and
// the L1 need to know about it.
func (u *textureUnit) envelope(b *textureBatch, msgs []messaging.Msg) messaging.Msg {
	c := u.cu.comp
	var envelope messaging.Msg
	if _, read := msgs[0].Payload.(memprotocol.ReadReq); read {
		envelope = batchmemprotocol.NewReadReq(c.NewID(), msgs)
		if c.Spec.Texture.L1ReadBanks > 0 {
			words := make([][]uint64, len(b.Members))
			for i, member := range b.Members {
				words[i] = member.readWords()
			}
			envelope = vectorbatch.WithReadWords(envelope, words)
			if b.Quad {
				envelope = vectorbatch.WithQuad(envelope)
			}
		}
	} else {
		envelope = batchmemprotocol.NewWriteReq(c.NewID(), msgs)
		sectors := make([][]vectorcacheprotocol.StoreSector, len(b.Members))
		for i, member := range b.Members {
			sectors[i] = member.Sectors
		}
		envelope = vectorbatch.WithStoreSectors(envelope, sectors, b.PayloadID)
	}
	if b.SC1 {
		envelope = vectorbatch.WithScope(envelope, b.Inst)
	}
	if b.NonTemporal {
		envelope = vectorbatch.WithNonTemporal(envelope)
	}
	return envelope
}

// releaseTA transfers ownership and the busy interval at the same edge.
func (u *textureUnit) releaseTA(id uint64) {
	s := u.state()
	b := s.Offered
	if s.OfferHeld {
		s.Offered, s.OfferHeld = textureBatch{}, false
	} else {
		var ok bool
		if b, ok = s.TA.Pop(); !ok {
			panic("cu: transferred a batch without a ready TA head")
		}
	}
	// A direct connection can accept on the same edge that TA presents the
	// batch. Only a later delivery completes a network wait interval.
	if b.Task != 0 && s.TAWait == tasks.MilestoneKindNetworkBusy && u.cu.comp.CurrentTime() > s.TAOfferedAt {
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: b.Task, Kind: s.TAWait, What: u.port().Name()})
	}
	u.setAddressWait(false)
	s.TAWait = ""
	s.TAOfferedAt = 0
	u.cu.comp.TaskTracker().EndTask(b.Task)
	b.ID, b.Task = id, 0
	switch {
	case !b.StoreReply:
		b.Task = u.pipelineTask(b.Inst, "TD")
	case b.Last:
		// TD waits for this store from the handoff of its last address batch.
		b.Task = u.pipelineTask(b.Inst, "TD")
		s.StoreReplies++
	}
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
	limit := u.cu.InFlightVectorMemAccessLimit
	if n := u.cu.comp.Spec.Texture.SC1ReadLimit; n > 0 && b.SC1 && !b.DeviceRead64B && len(b.Members) > 0 {
		if _, read := b.Members[0].Message.Payload.(memprotocol.ReadReq); read {
			limit = min(limit, n)
		}
	}
	switch {
	case s.InFlight+b.slots() > limit:
		wait = tasks.MilestoneKindHardwareResource
	case b.ZeroLanes == 0 && !u.port().CanSend():
		wait = tasks.MilestoneKindNetworkBusy
	}
	u.setAddressWait(wait == tasks.MilestoneKindNetworkBusy)
	if b.Task != 0 && (s.TAWait == "" || s.TAWait != wait) {
		kind, what := s.TAWait, u.port().Name()
		switch kind {
		case "":
			kind, what = tasks.MilestoneKindWork, u.cu.comp.Name()+".TA"
		case tasks.MilestoneKindHardwareResource:
			what = u.cu.comp.Name() + ".vmem-inflight-reg"
		}
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: b.Task, Kind: kind, What: what})
		s.TAWait = wait
	}
	return wait
}

// One CU cycle counts as a cache wait when TD can take the oldest memory
// response but none enters TD. A store with a single reply is waited for only
// after its last batch has left TA; its earlier acknowledgements do not enter TD.
func (u *textureUnit) acceptTDInput() bool {
	s := u.state()
	pending := len(s.Outstanding) > 0 && s.Outstanding[0].ZeroLanes == 0 &&
		(!s.Outstanding[0].StoreReply || s.StoreReplies > 0)
	eligible := pending && s.TD.CanPush()
	before := s.TD.Size()
	received := u.receive()
	waiting := eligible && s.TD.Size() == before
	if waiting != s.TDCacheWaiting {
		now := u.cu.comp.CurrentTime()
		if waiting {
			s.TDCacheWaitStart = now
		} else {
			s.TDCacheWaitTime += now - s.TDCacheWaitStart
		}
		s.TDCacheWaiting = waiting
	}
	return received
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
	// Only the final acknowledgement of a single-reply store occupies TD.
	enters := !b.StoreReply || b.Last
	if enters && !s.TD.CanPush() {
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
	if enters {
		if b.StoreReply {
			s.StoreReplies--
		}
		s.TD.Push(b)
	} else {
		s.InFlight -= b.slots()
	}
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
	// A whole-store buffer drains older stores without help; they return the
	// slots this batch waits for. Only the oldest store can be stuck on itself.
	if u.cu.comp.Spec.Texture.StoreBufferEntries > 0 && len(s.Outstanding) > 0 && s.Outstanding[0].Inst != head.Inst {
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
