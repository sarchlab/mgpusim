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
	Write                          memprotocol.WriteReq
	Members                        []uint64
	Ready                          bool
}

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
		for j, dirty := range req.Write.DirtyMask[lo:end] {
			if dirty {
				w.Write.Data[j] = req.Write.Data[lo+j]
				w.Write.DirtyMask[j] = true
			}
		}
		w.Members = append(w.Members, t.Request.ID)
		seen := c.State.SectorMembersSeen[sector.ID] + 1
		if seen == sector.Members {
			delete(c.State.SectorMembersSeen, sector.ID)
			w.Ready = true
		} else {
			c.State.SectorMembersSeen[sector.ID] = seen
		}
		if t.FlushSectors || m.blockedByControl(t) {
			w.Ready = true
		}
		t.PendingSectors++
	}
	t.Phase = waitingLower
}

func (m *pipeline) openSector(t *transaction, sector vectorcacheprotocol.StoreSector, lo, end int) *sectorWrite {
	s := &m.c.State
	addr := t.Address + uint64(lo)
	for i := len(s.SectorWrites) - 1; i >= 0; i-- {
		w := &s.SectorWrites[i]
		if w.Write.Address != addr || w.Write.PID != t.PID {
			continue
		}
		if w.Group == sector.ID && !w.Ready {
			return w
		}
		// A different store now writes the same physical sector. Do not
		// reorder its bytes past a previously gathered write.
		w.Ready = true
		break
	}
	s.SectorWrites = append(s.SectorWrites, sectorWrite{Group: sector.ID, ParentTask: t.InTask,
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

func (m *pipeline) issueSectors(credits int) bool {
	c := m.c
	n := 0
	for i := range c.State.SectorWrites {
		w := &c.State.SectorWrites[i]
		if !w.Ready || w.OutID != 0 {
			continue
		}
		if n == credits || !c.Ports.Bottom.CanSend() {
			break
		}
		msg := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Bottom.Find(w.Write.Address),
			Payload: w.Write, TrafficBytes: 12 + len(w.Write.Data)}
		w.OutID, w.Task = msg.ID, c.TaskTracker().StartReqOut(c, msg, w.ParentTask)
		c.Ports.Bottom.Send(msg)
		n++
	}
	return n > 0
}

func (m *pipeline) receiveSector(msg messaging.Msg) bool {
	c := m.c
	for i, w := range c.State.SectorWrites {
		if w.OutID == 0 || w.OutID != msg.RspTo {
			continue
		}
		if _, ok := msg.Payload.(memprotocol.WriteDoneRsp); !ok {
			panic("vector L1 expected sector write acknowledgement")
		}
		for j := range c.State.Active {
			t := &c.State.Active[j]
			if !slices.Contains(w.Members, t.Request.ID) {
				continue
			}
			m.milestone(t, tasks.MilestoneKindDependency, ".Bottom")
			t.PendingSectors--
			if t.PendingSectors == 0 && t.Phase == waitingLower {
				t.Phase = complete
			}
		}
		c.TaskTracker().EndReqOut(w.Task)
		c.State.SectorWrites = slices.Delete(c.State.SectorWrites, i, i+1)
		return true
	}
	return false
}
