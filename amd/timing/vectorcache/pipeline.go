package vectorcache

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func (m *pipeline) Handle(_ timing.Event) bool {
	return m.step(m.c.Spec.Freq.Cycle(m.c.CurrentTime()))
}

func (m *pipeline) step(now uint64) bool {
	c := m.c
	progress := m.control(now)
	if c.State.Control.ID != 0 {
		for i := range c.State.Active {
			t := &c.State.Active[i]
			if t.PendingSectors > 0 && m.blockedByControl(t) {
				m.flushMember(t.Request.ID)
			}
		}
	}
	if c.State.Paused {
		return progress
	}
	progress = m.respond(now) || progress
	progress = m.receiveThrough() || progress
	for range c.Spec.NumReqPerCycle {
		if !m.receive() {
			break
		}
		progress = true
	}
	progress = m.advanceBanks(now) || progress
	lowerCredits := c.Spec.NumReqPerCycle
	issued := m.issueMaintenance(now)
	progress = issued > 0 || progress
	for i := range c.State.Active {
		t := &c.State.Active[i]
		if t.Phase != directory || t.Deferred {
			continue
		}
		// Directory issues in FIFO order just like the temporal L1 it replaces.
		if t.ReadyAt > now || issued == c.Spec.NumReqPerCycle || !m.issue(i, now) {
			break
		}
		if t.LowerID != 0 {
			lowerCredits--
		}
		issued++
		progress = true
	}
	admitted := m.admit(now)
	return m.issueSectors(lowerCredits, now) || admitted || progress
}

func (m *pipeline) advanceBanks(now uint64) bool {
	c := m.c
	progress := false
	for i := range c.State.Active {
		t := &c.State.Active[i]
		if t.Phase == bankQueue {
			// An NT read can leave no earlier than the next response step. Wait
			// until that step would also satisfy the set port before starting the
			// return pipeline. A later L2 response needs no further port wait.
			if t.NT && !t.Write {
				if t.PortDoneAt > now+1 {
					m.blocked(t, tasks.MilestoneKindHardwareResource, ".set_port")
					m.wake(t.PortDoneAt - 1)
					continue
				}
				m.endWait(t)
			}
			m.startBank(t, now)
			progress = true
		} else if t.Phase == bank && t.ReadyAt <= now {
			m.finishBank(t)
			progress = true
		}
	}
	return progress
}

func (m *pipeline) admit(now uint64) bool {
	c := m.c
	n := 0
	for ; n < c.Spec.NumReqPerCycle; n++ {
		msg, ok := c.Ports.Top.PeekIncoming()
		if !ok {
			break
		}
		if flush, ok := msg.Payload.(vectorcacheprotocol.FlushStoreMembers); ok {
			c.Ports.Top.RetrieveIncoming()
			for _, id := range flush.IDs {
				m.flushMember(id)
			}
			continue
		}
		if m.full(msg) {
			if !m.sectorsDraining() {
				m.flushGathered()
			}
			break
		}
		t := decode(msg, c.Spec.Log2BlockSize)
		if m.blockedByControl(&t) {
			if c.State.Control.Payload.(memcontrolprotocol.Req).Command == memcontrolprotocol.CmdDrain {
				break
			}
			t.Deferred = true
		}
		c.Ports.Top.RetrieveIncoming()
		t.InTask = c.TaskTracker().StartReqIn(c, msg)
		if !t.Deferred {
			m.startWork(&t, ".dir_pipeline")
		}
		t.ReadyAt = now + uint64(c.Spec.DirLatency)
		c.State.Active = append(c.State.Active, t)
		m.wake(t.ReadyAt)
	}
	return n > 0
}
func (m *pipeline) wake(cycle uint64) {
	m.c.TickAt(timing.VTimeInPicoSec(cycle) * m.c.Spec.Freq.Period())
}

func (m *pipeline) issue(idx int, now uint64) bool {
	c := m.c
	s := &c.State
	t := &s.Active[idx]
	if !t.LookupDone {
		m.finishWork(t, ".dir_pipeline")
		t.LookupDone = true
	}
	if m.lineBlocked(idx) {
		return false
	}
	if t.Phase == mergedRead {
		return true
	}
	set, way, hit := c.Spec.SetIndexing.Lookup(&s.Directory, c.Spec.NumSets, 1<<c.Spec.Log2BlockSize, t.PID, t.Line)
	t.Set, t.Way = set, way
	if t.NT {
		return m.bypass(t, hit, now)
	}
	if !hit && !t.Write {
		if !m.miss(t) {
			return false
		}
		if c.Spec.SetPortTemporalMiss {
			m.takeSetPort(t, now)
		}
		return true
	}
	if hit {
		b := m.block(t)
		if b.IsLocked || (t.Write && b.ReadCount > 0) || !m.hasBankPort(t) {
			return m.blocked(t, tasks.MilestoneKindHardwareResource, ".bank")
		}
	}
	if t.Write {
		if w, ok := t.Request.Payload.(vectorcacheprotocol.SectorWriteReq); ok {
			m.gatherSectors(t, w)
		} else if !m.sendLower(t) {
			return false
		}
		m.takeSetPort(t, now)
		if !hit {
			m.tag(t, "write-miss")
			return true
		}
		m.block(t).IsLocked = true
		m.tag(t, "write-hit")
	} else {
		m.block(t).ReadCount++
		m.tag(t, "read-hit")
	}
	cache.DirectoryVisit(&s.Directory, set, way)
	m.queueBank(t)
	return true
}

func (t *transaction) sharesScopeRead(old *transaction) bool {
	return t.ScopeInst != 0 && old.ScopeInst == t.ScopeInst && !t.Write && !old.Write && old.Phase == waitingLower
}

func (m *pipeline) lineBlocked(idx int) bool {
	s := &m.c.State
	t := &s.Active[idx]
	// T reads can join an outstanding T fill. Ordinary write-around misses can
	// stream in lower-port order. Mode transitions wait for the prior line
	// operation so that an old fill cannot resurrect an evicted copy. If that
	// dependency waits on gathered bytes, release them so the line can drain.
	var leader *transaction
	for i := 0; i < idx; i++ {
		old := &s.Active[i]
		if old.Deferred || old.Phase == complete || old.PID != t.PID || old.Line != t.Line {
			continue
		}
		if t.sharesScopeRead(old) {
			leader = old
			continue
		}
		if old.NT && t.NT && old.Write == t.Write {
			// Same-policy bypass reads are independent. Bypass stores are already
			// serialized at the lower port in directory issue order. A subsequent
			// read still waits for all earlier stores on this line to acknowledge.
			continue
		}
		if old.NT || t.NT {
			if old.PendingSectors > 0 {
				m.flushMember(old.Request.ID)
			}
			m.blocked(t, tasks.MilestoneKindDependency, ".line")
			return true
		}
		if !t.Write && old.Fill && old.Phase == waitingLower {
			// Pause followed by invalidate can detach a still-outstanding fill.
			// Its original readers receive it, but later reads must refetch.
			b := m.block(old)
			if b.IsValid && b.Tag == t.Line && b.PID == uint32(t.PID) {
				leader = old
			}
		}
		if old.PendingSectors > 0 && !t.Write {
			m.flushMember(old.Request.ID)
		}
		if old.Write && (!t.Write || old.Phase == bank || old.Phase == bankQueue) {
			m.blocked(t, tasks.MilestoneKindDependency, ".line")
			return true
		}
	}
	// Check every older store before joining a fill on this line.
	if leader != nil {
		t.Phase, t.Leader = mergedRead, leader.Request.ID
		m.tag(t, "read-mshr-hit")
	}

	return false
}

func (m *pipeline) bypass(t *transaction, hit bool, now uint64) bool {
	if hit && (m.block(t).IsLocked || m.block(t).ReadCount > 0) {
		return m.blocked(t, tasks.MilestoneKindDependency, ".line")
	}
	if w, ok := t.Request.Payload.(vectorcacheprotocol.SectorWriteReq); ok {
		m.gatherSectors(t, w)
	} else if !m.sendLower(t) {
		return false
	}
	m.takeSetPort(t, now)
	if hit {
		m.block(t).IsValid = false
	}
	// NT always goes to L2, including a bypass that evicts a resident copy.
	if t.Write {
		m.tag(t, "write-miss")
	} else {
		m.tag(t, "read-miss")
	}
	return true
}

func (m *pipeline) miss(t *transaction) bool {
	c := m.c
	outstanding := 0
	for _, a := range c.State.Active {
		if a.Fill && a.Phase == waitingLower {
			outstanding++
		}
	}
	if outstanding >= c.Spec.NumMSHREntries {
		return m.blocked(t, tasks.MilestoneKindHardwareResource, ".mshr")
	}
	t.Way = replacementWay(&c.State.Directory.Sets[t.Set])
	if t.Way < 0 {
		return m.blocked(t, tasks.MilestoneKindHardwareResource, ".way")
	}
	b := m.block(t)
	if !m.sendLower(t) {
		return false
	}
	b.Tag, b.PID, b.IsValid, b.IsLocked = t.Line, uint32(t.PID), true, true
	cache.DirectoryVisit(&c.State.Directory, t.Set, t.Way)
	t.Fill = true
	m.tag(t, "read-miss")
	return true
}

// Prefer an empty, available way, even if NT or maintenance just freed the
// most recently accessed way. Ties and replacement both follow set LRU order.
func replacementWay(set *cache.SetState) int {
	lru := -1
	for _, way := range set.LRUOrder {
		b := &set.Blocks[way]
		if b.IsLocked || b.ReadCount > 0 {
			continue
		}
		if !b.IsValid {
			return way
		}
		if lru < 0 {
			lru = way
		}
	}
	return lru
}

func (m *pipeline) block(t *transaction) *cache.BlockState {
	return &m.c.State.Directory.Sets[t.Set].Blocks[t.Way]
}
func (m *pipeline) tag(t *transaction, value string) {
	m.endWait(t)
	m.c.TaskTracker().AddTag(tasks.Tag{TaskID: t.InTask, What: value})
}
func (m *pipeline) bankID(t *transaction) int {
	return (t.Set*m.c.Spec.NumWays + t.Way) % m.c.Spec.NumBanks
}
func (m *pipeline) hasBankPort(t *transaction) bool {
	return m.c.State.BankQueued[m.bankID(t)] < m.c.Spec.NumReqPerCycle
}
func (m *pipeline) queueBank(t *transaction) {
	m.c.State.BankQueued[m.bankID(t)]++
	t.Phase = bankQueue
}
func (m *pipeline) startBank(t *transaction, now uint64) {
	// A bypass does not consume the queue of a particular way.
	if !t.NT || t.Write {
		m.c.State.BankQueued[m.bankID(t)]--
	}
	m.startWork(t, ".bank_pipeline")
	// The bounded bank input queue is drained once per cycle. Fills arrive
	// before this stage, while newly issued directory hits enter on the next tick.
	t.Phase, t.ReadyAt = bank, now+uint64(m.c.Spec.BankLatency)+1
	m.wake(t.ReadyAt)
}

func (m *pipeline) sendLower(t *transaction) bool {
	c := m.c
	if t.Write && m.flushOlderSectors(t) {
		return m.blocked(t, tasks.MilestoneKindDependency, ".Bottom")
	}
	if !c.Ports.Bottom.CanSend() {
		return m.blocked(t, tasks.MilestoneKindNetworkBusy, ".Bottom")
	}
	msg := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Bottom.Find(t.Line), TrafficBytes: 12}
	if t.Write {
		w := t.writeRequest()
		if d := c.Resources.XCDDirectory; d != nil {
			d.BlockStore(w.Address)
		}
		msg.Payload = w
		msg.TrafficBytes += int(t.Size)
	} else if t.NT && t.ScopeInst == 0 {
		msg.Payload = memprotocol.ReadReq{PID: t.PID, Address: t.Address, AccessByteSize: t.Size, NonTemporal: true}
	} else {
		msg.Payload = memprotocol.ReadReq{PID: t.PID, Address: t.Line, AccessByteSize: 1 << c.Spec.Log2BlockSize}
	}
	t.LowerID, t.Phase = msg.ID, waitingLower
	t.OutTask = c.TaskTracker().StartReqOut(c, msg, t.InTask)
	c.Ports.Bottom.Send(msg)
	return true
}

func (m *pipeline) receive() bool {
	c := m.c
	msg, ok := c.Ports.Bottom.PeekIncoming()
	if !ok {
		return false
	}
	if m.receiveSector(msg) {
		c.Ports.Bottom.RetrieveIncoming()
		return true
	}
	for i := range c.State.Active {
		t := &c.State.Active[i]
		if t.LowerID != msg.RspTo || t.LowerID == 0 {
			continue
		}
		if t.Fill && !m.hasBankPort(t) {
			return false
		}
		switch p := msg.Payload.(type) {
		case memprotocol.WriteDoneRsp:
			m.milestone(t, tasks.MilestoneKindDependency, ".Bottom")
			if !t.Write {
				panic("write acknowledgement for vector read")
			}
			if t.Phase != bank && t.Phase != bankQueue {
				t.Phase = complete
			}
		case memprotocol.DataReadyRsp:
			m.receiveData(t, p.Data)
		default:
			panic("unexpected vector L1 lower response")
		}
		c.TaskTracker().EndReqOut(t.OutTask)
		t.LowerID, t.OutTask = 0, 0
		break
	}
	c.Ports.Bottom.RetrieveIncoming()
	return true
}

func (m *pipeline) receiveData(t *transaction, data []byte) {
	c := m.c
	m.milestone(t, tasks.MilestoneKindData, ".Bottom")
	if t.Write {
		panic("read data for vector write")
	}
	if t.NT && t.ScopeInst == 0 {
		if uint64(len(data)) != t.Size {
			panic("wrong NT read size")
		}
		// Keep the response data without allocating or selecting a vector L1 way.
		t.Data, t.Phase = data, complete
		if c.Spec.NTReadReturnPipeline {
			t.Phase = bankQueue
		}
		return
	}
	if len(data) != 1<<c.Spec.Log2BlockSize {
		panic("wrong vector L1 fill size")
	}
	if t.ScopeInst != 0 {
		off := t.Address - t.Line
		t.Data, t.Phase = data[off:off+t.Size], complete
	} else {
		t.Data = data
		m.queueBank(t)
	}
	for j := range c.State.Active {
		r := &c.State.Active[j]
		if r.Phase == mergedRead && r.Leader == t.Request.ID {
			m.milestone(r, tasks.MilestoneKindData, ".fill")
			off := r.Address - r.Line
			// A merged reader shares the leader's port turn. The data
			// can arrive before the set has finished servicing this line.
			if t.ScopeInst == 0 {
				r.PortDoneAt = t.PortDoneAt
			}
			r.Data, r.Phase = data[off:off+r.Size], complete
		}
	}
}

func (m *pipeline) finishBank(t *transaction) {
	m.finishWork(t, ".bank_pipeline")
	if t.NT && !t.Write {
		t.Phase = complete
		return
	}
	b := m.block(t)
	store := m.c.Resources.Storage
	off := t.Address - t.Line
	switch {
	case t.Fill:
		store.Write(b.CacheAddress, t.Data)
		t.Data = t.Data[off : off+t.Size]
		b.IsLocked = false
	case t.Write:
		w := t.writeRequest()
		if w.DirtyMask == nil {
			store.Write(b.CacheAddress+off, w.Data)
		} else {
			data := store.Read(b.CacheAddress+off, t.Size)
			for i, modified := range w.DirtyMask {
				if modified {
					data[i] = w.Data[i]
				}
			}
			store.Write(b.CacheAddress+off, data)
		}
		b.IsLocked = false
	default:
		t.Data = store.Read(b.CacheAddress+off, t.Size)
		b.ReadCount--
	}
	t.Phase = complete
	if t.LowerID != 0 || t.PendingSectors != 0 {
		t.Phase = waitingLower
	}
}

func (m *pipeline) respond(now uint64) bool {
	c := m.c
	n := 0
	acks, acked := c.Spec.StoreAcksPerCycle, false
	for i := 0; i < len(c.State.Active) && n < c.Spec.NumReqPerCycle; {
		t := &c.State.Active[i]
		if t.Phase != complete {
			i++
			continue
		}
		if t.PortDoneAt > now {
			m.blocked(t, tasks.MilestoneKindHardwareResource, ".set_port")
			i++
			continue
		}
		if !c.Ports.Top.CanSend() {
			m.blocked(t, tasks.MilestoneKindNetworkBusy, ".Top")
			break
		}
		// Store members whose sectors follow another store's write are
		// acknowledged oldest first at the store rate.
		if c.Spec.StoreAcksPerCycle > 0 && t.AckedSectors < t.FollowAcks {
			take := min(acks, t.FollowAcks-t.AckedSectors)
			acks -= take
			t.AckedSectors += take
			acked = acked || take > 0
			if t.AckedSectors < t.FollowAcks {
				acks = 0
				i++
				continue
			}
		}
		r := messaging.Msg{ID: c.NewID(), RspTo: t.Request.ID, Src: c.Ports.Top.AsRemote(),
			Dst: t.Request.Src, Payload: memprotocol.WriteDoneRsp{}, TrafficBytes: 4}
		if !t.Write {
			r.Payload = memprotocol.DataReadyRsp{Data: t.Data}
			r.TrafficBytes += len(t.Data)
		}
		m.endWait(t)
		c.TaskTracker().EndReqIn(t.InTask)
		c.Ports.Top.Send(r)
		c.State.Active = slices.Delete(c.State.Active, i, i+1)
		n++
	}
	return n > 0 || acked
}
