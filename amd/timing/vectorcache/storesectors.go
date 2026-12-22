package vectorcache

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// sectorWrite holds only bytes whose original member has passed L1 directory
// issue. A pressure flush closes this packet; later members start another.
type sectorWrite struct {
	Group, OutID, Task, ParentTask uint64
	ThroughID, ThroughTask         uint64
	WriteThrough, LocalDone        bool
	DeviceScope                    bool
	StoreEpoch                     uint64
	Store                          uint64 // the instruction this packet gathers for
	Write                          memprotocol.WriteReq
	Members                        []uint64
	Ready                          bool
	Follows                        bool // opened while the L1 still held another store's write of the sector
}

// followedSectorLanes is the number of lanes of a sector that the L1
// acknowledges one by one when the sector follows another store's write of
// it, one the lower cache has not acknowledged yet. MI300X, sixteen waves
// storing to the same bytes at two acknowledgements per cycle: 32 cycles per
// wave with four or more lanes of 4 to 16 B in each 64 B (strides of 16 to
// 28 B, and packed dwordx4), and 24 with the twelve sectors of a wave at
// 12 B. Waves that store to their own bytes are not held to that rate: 20 to
// 28 cycles per wave at 20 to 28 B, the cycle per sector of the write port,
// and 16 for a stream of packed dwordx4.
const followedSectorLanes = 4

// followAcks is what a member owes at the store rate for a sector that
// follows another store's write: one acknowledgement, and for the first
// member of the sector one more for each lane the members do not count.
func followAcks(sector vectorcacheprotocol.StoreSector, first bool) int {
	if !first {
		return 1
	}
	return 1 + max(0, min(sector.Lanes, followedSectorLanes)-sector.Members)
}

// With StoreBufferEntries the L1 store buffer holds a store instruction until
// every member has arrived and then streams it to the lower cache.
func (m *pipeline) storeBuffer() bool { return m.c.Spec.StoreBufferEntries > 0 }

func (m *pipeline) gatherSectors(t *transaction, req vectorcacheprotocol.SectorWriteReq) {
	c := m.c
	if len(req.Sectors) == 0 {
		panic("vector L1 store missing sector selection")
	}
	if c.State.SectorMembersSeen == nil {
		c.State.SectorMembersSeen = make(map[uint64]int)
	}
	for _, sector := range req.Sectors {
		lo := sector.Offset
		end := min(lo+vectorcacheprotocol.StoreSectorBytes, len(req.Write.Data))
		if sector.ID == 0 || sector.Members < 1 || lo < 0 || lo >= end || lo%vectorcacheprotocol.StoreSectorBytes != 0 {
			panic("invalid vector L1 store sector")
		}
		w := m.openSector(t, sector, lo, end)
		w.mergeBytes(req.Write, lo, end)
		w.Members = append(w.Members, t.Request.ID)
		seen := c.State.SectorMembersSeen[sector.ID] + 1
		if w.Follows {
			t.FollowAcks += followAcks(sector, seen == 1)
		}
		if seen == sector.Members {
			delete(c.State.SectorMembersSeen, sector.ID)
			w.Ready = !m.storeBuffer() || sector.Store == 0
		} else {
			c.State.SectorMembersSeen[sector.ID] = seen
		}
		if t.FlushSectors || m.blockedByControl(t) {
			w.Ready = true
		}
		t.PendingSectors++
		t.UnsentSectors++
	}
	// The store buffer drains an instruction once all of it has arrived.
	if first := req.Sectors[0]; m.storeBuffer() && first.Store != 0 {
		if c.State.StoreMembersSeen == nil {
			c.State.StoreMembersSeen = make(map[uint64]int)
		}
		c.State.StoreMembersSeen[first.Store]++
		if c.State.StoreMembersSeen[first.Store] == first.StoreMembers {
			delete(c.State.StoreMembersSeen, first.Store)
			for i := range c.State.SectorWrites {
				if w := &c.State.SectorWrites[i]; w.Store == first.Store {
					w.Ready = true
				}
			}
		}
	}
	t.Phase = waitingLower
}

func (w *sectorWrite) mergeBytes(src memprotocol.WriteReq, lo, end int) {
	for j, data := range src.Data[lo:end] {
		if src.DirtyMask == nil || src.DirtyMask[lo+j] {
			w.Write.Data[j] = data
			w.Write.DirtyMask[j] = true
		}
	}
}

func (m *pipeline) openSector(t *transaction, sector vectorcacheprotocol.StoreSector, lo, end int) *sectorWrite {
	s := &m.c.State
	addr := t.Address + uint64(lo)
	follows := false
	for i := len(s.SectorWrites) - 1; i >= 0; i-- {
		w := &s.SectorWrites[i]
		if addr-w.Write.Address >= uint64(len(w.Write.Data)) || w.Write.PID != t.PID {
			continue
		}
		if w.Group == sector.ID && !w.Ready {
			return w
		}
		// A different store now writes the same physical sector. Do not
		// reorder its bytes past a previously gathered write.
		w.Ready = true
		follows = w.Follows || w.Group != sector.ID
		break
	}
	s.SectorWrites = append(s.SectorWrites, sectorWrite{Group: sector.ID, Store: sector.Store, ParentTask: t.InTask,
		Follows: follows, WriteThrough: t.ScopeInst != 0 && m.localThrough(addr),
		DeviceScope: sector.DeviceScope,
		Write: memprotocol.WriteReq{
			Address: addr, PID: t.PID, Data: make([]byte, end-lo), DirtyMask: make([]bool, end-lo),
		}})
	return &s.SectorWrites[len(s.SectorWrites)-1]
}

func (m *pipeline) flushMember(id uint64) {
	for i := range m.c.State.Active {
		t := &m.c.State.Active[i]
		if t.Request.ID == id {
			t.FlushSectors = true
			break
		}
	}
	for i := range m.c.State.SectorWrites {
		w := &m.c.State.SectorWrites[i]
		if !w.Ready && slices.Contains(w.Members, id) {
			w.Ready = true
		}
	}
}

// A store member occupies the store buffer from its admission until its last
// gathered sector has left for the lower cache. After that it holds no entry,
// however long the lower acknowledgements, the port of its set or its own
// acknowledgement upward take.
func (m *pipeline) full(msg messaging.Msg) bool {
	if !m.storeBuffer() {
		return len(m.c.State.Active) >= m.c.Spec.MaxInFlightRequests
	}
	_, incomingStore := msg.Payload.(vectorcacheprotocol.SectorWriteReq)
	used := 0
	for i := range m.c.State.Active {
		t := &m.c.State.Active[i]
		_, bufferedStore := t.Request.Payload.(vectorcacheprotocol.SectorWriteReq)
		if bufferedStore != incomingStore {
			continue
		}
		// A member is gathered at directory issue and has left once none
		// of its sectors is unsent.
		if bufferedStore && t.Phase != directory && t.UnsentSectors == 0 {
			continue
		}
		used++
	}
	if incomingStore {
		return used >= m.c.Spec.StoreBufferEntries
	}
	return used >= m.c.Spec.MaxInFlightRequests
}

// A draining store buffer frees entries by itself; flushing it would only
// split the sectors of the stores still arriving.
func (m *pipeline) sectorsDraining() bool {
	if !m.storeBuffer() {
		return false
	}
	for _, w := range m.c.State.SectorWrites {
		if w.Ready {
			return true
		}
	}
	return false
}

func (m *pipeline) flushGathered() {
	for i := range m.c.State.SectorWrites {
		m.c.State.SectorWrites[i].Ready = true
	}
}

// A conventional write sharing a line cannot pass gathered bytes which have
// not yet entered the lower link.
func (m *pipeline) flushOlderSectors(t *transaction) bool {
	wait := false
	for i := range m.c.State.SectorWrites {
		w := &m.c.State.SectorWrites[i]
		if w.OutID == 0 && w.Write.PID == t.PID && w.Write.Address>>m.c.Spec.Log2BlockSize == t.Line>>m.c.Spec.Log2BlockSize {
			w.Ready = true
			wait = true
		}
	}
	return wait
}

// Ready sectors leave oldest first. With an issue interval, the lower write
// port takes one sector every interval. A buffered store instruction streams
// its sectors in turn: one beat for each member with bytes in the sector and
// one closing beat.
func (m *pipeline) issueSectors(credits int, now uint64) bool {
	c := m.c
	n := 0
	for store, at := range c.State.StoreIssueAt {
		if at <= now {
			delete(c.State.StoreIssueAt, store)
		}
	}
	for i := 0; i < len(c.State.SectorWrites); i++ {
		w := &c.State.SectorWrites[i]
		if !w.Ready || w.OutID != 0 || m.hasOlderUnsentSector(i) {
			continue
		}
		if n == credits || !c.Ports.Bottom.CanSend() || w.WriteThrough && !m.throughReady() {
			break
		}
		if at := c.State.StoreIssueAt[w.Store]; at > now {
			m.wake(at)
			continue
		}
		if c.Spec.SectorIssueInterval > 0 && c.State.SectorIssueAt > now {
			m.wake(c.State.SectorIssueAt)
			break
		}
		beats := m.packStoreLine(i)
		c.State.SectorIssueAt = now + uint64(beats*c.Spec.SectorIssueInterval)
		if m.storeBuffer() && w.Store != 0 {
			if c.State.StoreIssueAt == nil {
				c.State.StoreIssueAt = make(map[uint64]uint64)
			}
			c.State.StoreIssueAt[w.Store] = now + uint64(beats+len(w.Members))
		}
		m.sendSector(w)
		n++
	}
	return n > 0
}

func (m *pipeline) sendSector(w *sectorWrite) {
	c := m.c
	dst := c.Spec.StoreTarget
	if dst == "" {
		dst = c.Spec.Bottom.Find(w.Write.Address)
	}
	msg := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: dst,
		Payload: w.Write, TrafficBytes: 12 + len(w.Write.Data)}
	w.OutID, w.Task = msg.ID, c.TaskTracker().StartReqOut(c, msg, w.ParentTask)
	if w.WriteThrough {
		w.ThroughID = c.NewID()
	}
	if d := c.Resources.XCDDirectory; d != nil {
		if w.WriteThrough && w.DeviceScope {
			w.StoreEpoch = d.BeginStore(w.Write, c.Ports.Through[0].AsRemote(), w.OutID, w.ThroughID)
		} else {
			d.BlockStore(w.Write.Address)
		}
	}
	c.Ports.Bottom.Send(msg)
	if w.WriteThrough {
		m.sendThrough(w)
	}
	for j := range c.State.Active {
		t := &c.State.Active[j]
		t.UnsentSectors -= w.memberSectors(t.Request.ID)
	}
}

// A throttled store may be passed only by packets for other sectors.
func (m *pipeline) hasOlderUnsentSector(index int) bool {
	packet := &m.c.State.SectorWrites[index]
	for i := 0; i < index; i++ {
		older := &m.c.State.SectorWrites[i]
		if older.OutID == 0 && older.Write.Address == packet.Write.Address && older.Write.PID == packet.Write.PID {
			return true
		}
	}
	return false
}

func (m *pipeline) receiveSector(msg messaging.Msg) bool {
	c := m.c
	for i := range c.State.SectorWrites {
		w := &c.State.SectorWrites[i]
		if msg.RspTo == 0 || w.OutID != msg.RspTo && w.ThroughID != msg.RspTo {
			continue
		}
		if _, ok := msg.Payload.(memprotocol.WriteDoneRsp); !ok {
			panic("vector L1 expected sector write acknowledgement")
		}
		if w.ThroughID == msg.RspTo {
			c.TaskTracker().EndReqOut(w.ThroughTask)
			w.ThroughID = 0
			c.State.ThroughInFlight--
		} else {
			c.TaskTracker().EndReqOut(w.Task)
			w.LocalDone = true
		}
		if !w.LocalDone || w.ThroughID != 0 {
			return true
		}
		if w.StoreEpoch != 0 {
			c.Resources.XCDDirectory.ConfirmStore(w.Write.Address, w.StoreEpoch, w.OutID)
		}
		for j := range c.State.Active {
			t := &c.State.Active[j]
			count := w.memberSectors(t.Request.ID)
			if count == 0 {
				continue
			}
			m.milestone(t, tasks.MilestoneKindDependency, ".Bottom")
			t.PendingSectors -= count
			if t.PendingSectors == 0 && t.Phase == waitingLower {
				t.Phase = complete
			}
		}
		c.State.SectorWrites = slices.Delete(c.State.SectorWrites, i, i+1)
		return true
	}
	return false
}
