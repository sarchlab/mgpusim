package vectorat

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func (m *pipeline) Handle(timing.Event) bool {
	c := m.c
	progress := m.control()
	if c.State.ControlState == paused {
		return progress
	}
	for range c.Spec.Width {
		if !m.receiveMemory() {
			break
		}
		progress = true
	}
	progress = m.retire() || progress
	for range c.Spec.Width {
		if !m.receiveTranslation() {
			break
		}
		progress = true
	}
	progress = m.sendStoreFlushes() || progress
	progress = m.acceptStoreData() || progress
	progress = m.issueMemory() || progress
	// Backpressure at Translation retains the unsent part of the last
	// arbitrated round. A held page does not block work for unrelated pages.
	sent, blocked := m.sendTranslations(c.Spec.Width)
	progress = sent > 0 || progress
	if blocked {
		return progress
	}
	if c.State.ControlState == enabled && !m.hasBankWork() {
		progress = m.admit() || progress
	}
	if m.arbitrate() {
		m.sendTranslations(c.Spec.Width - sent)
		progress = true
	}
	return progress
}

// New batches enter only after the previous batch has issued its final tag round.
func (m *pipeline) hasBankWork() bool {
	g := m.c.State.Groups
	return len(g) > 0 && g[len(g)-1].NextRound < g[len(g)-1].Rounds
}

func (m *pipeline) admit() bool {
	c := m.c
	env, ok := c.Ports.Top.PeekIncoming()
	if !ok {
		return false
	}
	if w, ok := env.Payload.(vectorbatch.SectorWriteReq); ok && w.PayloadID != 0 {
		if c.Spec.StorePairEntries == 0 {
			panic("vector AT: separate store data requires its data link")
		}
		if w.PayloadID <= c.State.StoreIngress.DiscardThrough {
			c.Ports.Top.RetrieveIncoming()
			return true
		}
		if !m.canAcceptStoreAddress(w.PayloadID) {
			return false
		}
	}
	c.Ports.Top.RetrieveIncoming()
	if _, flush := env.Payload.(vectorbatch.FlushStoreMembers); flush {
		m.releaseStoreMembers(nil)
		return true
	}
	g := plan(c.Spec, env, vectorbatch.Requests(env))
	g.InTask = c.TaskTracker().StartReqIn(c, env)
	for i := range g.Slots {
		sl := &g.Slots[i]
		sl.InTask = c.TaskTracker().StartReqIn(c, sl.Req)
	}
	m.pairEarlyData(&g)
	c.State.Groups = append(c.State.Groups, g)
	return true
}

func (m *pipeline) arbitrate() bool {
	if !m.hasBankWork() {
		return false
	}
	c := m.c
	g := &c.State.Groups[len(c.State.Groups)-1]
	for i := range g.Lookups {
		q := &g.Lookups[i]
		if q.Round == g.NextRound {
			q.Phase = needsTranslation
		}
	}
	g.NextRound++
	return true
}

func (m *pipeline) sendTranslations(limit int) (sent int, blocked bool) {
	c := m.c
	for i := c.State.IssuedPrefix; i < len(c.State.Groups); i++ {
		g := &c.State.Groups[i]
		for j := range g.Lookups {
			q := &g.Lookups[j]
			if q.Phase != needsTranslation || m.held(q.PID, q.Page) {
				continue
			}
			if sent == limit || !c.Ports.Translation.CanSend() {
				return sent, true
			}
			msg := messaging.Msg{ID: c.NewID(), Src: c.Ports.Translation.AsRemote(), Dst: c.Spec.Translation.Find(q.Page),
				Payload: addrtransprotocol.Req{PID: q.PID, VAddr: q.Page, DeviceID: c.Spec.DeviceID}}
			q.Task = c.TaskTracker().StartReqOut(c, msg, g.InTask)
			c.Ports.Translation.Send(msg)
			sent++
			q.TranslationID, q.Phase = msg.ID, translating
		}
	}
	return sent, false
}

func (m *pipeline) receiveTranslation() bool {
	c := m.c
	msg, ok := c.Ports.Translation.RetrieveIncoming()
	if !ok {
		return false
	}
	for i := c.State.IssuedPrefix; i < len(c.State.Groups); i++ {
		g := &c.State.Groups[i]
		for j := range g.Lookups {
			q := &g.Lookups[j]
			if q.Phase != translating || q.TranslationID != msg.RspTo {
				continue
			}
			r := msg.Payload.(addrtransprotocol.Rsp)
			c.TaskTracker().EndReqOut(q.Task)
			q.Task, q.TranslationID = 0, 0
			for _, n := range q.Members {
				c.TaskTracker().AddMilestone(tasks.Milestone{TaskID: g.Slots[n].InTask,
					Kind: tasks.MilestoneKindTranslation, What: "translation"})
			}
			if r.Fault {
				m.hold(pageSpan{q.PID, q.Page, q.Page})
				c.State.NumFaults++
			}
			if m.held(q.PID, q.Page) {
				q.Phase = needsTranslation
				return true
			}
			q.Phase, q.PAddr = translated, r.Page.PAddr
			g.TranslatedAt = c.CurrentTime()
			return true
		}
	}
	return true
}

func (m *pipeline) issueMemory() bool {
	c := m.c
	n := 0
	for i := c.State.IssuedPrefix; i < len(c.State.Groups); i++ {
		g := &c.State.Groups[i]
		if g.PayloadID != 0 {
			// A translated but unpaired store still precedes later memory
			// accesses. Their tag and translation work can continue.
			break
		}
		for j := range g.Lookups {
			q := &g.Lookups[j]
			if q.Phase != translated {
				continue
			}
			for _, idx := range q.Members {
				s := &g.Slots[idx]
				if s.MemID != 0 || s.Reply.ID != 0 {
					continue
				}
				if n == c.Spec.Width || !c.Ports.Bottom.CanSend() {
					return n > 0
				}
				m.sendMemory(s, q)
				n++
			}
			q.Phase = issued
		}
		if i == c.State.IssuedPrefix && g.allLookupsIssued() {
			c.State.IssuedPrefix++
		}
	}
	return n > 0
}

func (g *group) allLookupsIssued() bool {
	for i := range g.Lookups {
		if g.Lookups[i].Phase != issued {
			return false
		}
	}
	return true
}

func (m *pipeline) sendMemory(s *slot, q *lookup) {
	c := m.c
	_, addr := address(s.Req)
	pa := q.PAddr + (addr - q.Page)
	req := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Bottom.Find(pa), TrafficBytes: 12}
	switch p := s.Req.Payload.(type) {
	case memprotocol.ReadReq:
		p.PID, p.Address = 0, pa
		req.Payload = p
		if s.ScopeInst != 0 {
			req.Payload = vectorcacheprotocol.ScopeReadReq{Read: p, Inst: s.ScopeInst}
		} else if s.NonTemporal {
			req.Payload = vectorcacheprotocol.NTReadReq(p)
		}
	case memprotocol.WriteReq:
		p.PID, p.Address = 0, pa
		req.Payload = p
		if len(s.Sectors) > 0 && singleCache(c.Spec.Bottom) {
			req.Payload = vectorcacheprotocol.SectorWriteReq{Write: p, Sectors: s.Sectors, Flush: s.FlushStore,
				NonTemporal: s.NonTemporal, ScopeInst: s.ScopeInst}
		} else if s.NonTemporal {
			req.Payload = vectorcacheprotocol.NTWriteReq(p)
		}
		req.TrafficBytes += len(p.Data)
	}
	s.MemID, s.PhysicalAddress = req.ID, pa
	c.TaskTracker().AddMilestone(tasks.Milestone{TaskID: s.InTask, Kind: tasks.MilestoneKindNetworkBusy,
		What: c.Ports.Bottom.Name()})
	s.MemTask = c.TaskTracker().StartReqOut(c, req, s.InTask)
	c.Ports.Bottom.Send(req)
}

// Independent caches cannot gather members routed to another destination.
func singleCache(route mem.AddressMapper) bool {
	first := route.Destinations[0]
	if route.RangeHigh != 0 && route.Fallback != first {
		return false
	}
	for _, dst := range route.Destinations[1:] {
		if dst != first {
			return false
		}
	}
	return true
}

func (m *pipeline) receiveMemory() bool {
	c := m.c
	msg, ok := c.Ports.Bottom.RetrieveIncoming()
	if !ok {
		return false
	}
	for i := range c.State.Groups {
		g := &c.State.Groups[i]
		for j := range g.Slots {
			s := &g.Slots[j]
			if s.MemID == 0 || s.MemID != msg.RspTo {
				continue
			}
			_, read := s.Req.Payload.(memprotocol.ReadReq)
			size := 4
			switch p := msg.Payload.(type) {
			case memprotocol.DataReadyRsp:
				if !read {
					panic("data response to vector write")
				}
				size += len(p.Data)
				if !g.Quad {
					g.DataReadyAt = max(g.DataReadyAt, m.reserveReadBanks(s))
				}
				c.TaskTracker().AddMilestone(tasks.Milestone{TaskID: s.InTask, Kind: tasks.MilestoneKindData, What: "data"})
			case memprotocol.WriteDoneRsp:
				if read {
					panic("write response to vector read")
				}
				c.TaskTracker().AddMilestone(tasks.Milestone{TaskID: s.InTask, Kind: tasks.MilestoneKindSubTask, What: "subtask"})
			default:
				panic("invalid vector AT memory response")
			}
			s.Reply = messaging.Msg{ID: c.NewID(), RspTo: s.Req.ID, Src: c.Ports.Top.AsRemote(),
				Dst: g.Src, Payload: msg.Payload, TrafficBytes: size}
			c.TaskTracker().EndReqOut(s.MemTask)
			s.MemID, s.MemTask = 0, 0
			g.Completed++
			switch {
			case !read || g.Completed != len(g.Slots):
			case g.Quad:
				g.DataReadyAt = max(g.DataReadyAt, m.reserveQuadRead(g))
			case c.Spec.ReadReplayCycles > 0:
				cycles := batchReadReplays(c.Spec, g) * c.Spec.ReadReplayCycles
				g.DataReadyAt += timing.VTimeInPicoSec(cycles) * c.Spec.Freq.Period()
			}
			return true
		}
	}
	return true
}

func (m *pipeline) retire() bool {
	c := m.c
	if !c.Ports.Top.CanSend() {
		return false
	}
	for i := range c.State.Groups {
		g := &c.State.Groups[i]
		if g.Completed != len(g.Slots) {
			continue
		}
		if g.DataReadyAt > c.CurrentTime() {
			c.TickAt(g.DataReadyAt)
			continue
		}
		replies := make([]messaging.Msg, len(g.Slots))
		for j := range g.Slots {
			s := &g.Slots[j]
			replies[j] = s.Reply
			c.TaskTracker().AddMilestone(tasks.Milestone{TaskID: s.InTask, Kind: tasks.MilestoneKindNetworkBusy,
				What: c.Ports.Top.Name()})
			c.TaskTracker().EndReqIn(s.InTask)
		}
		c.Ports.Top.Send(vectorbatch.Reply(c.NewID(), g.ID, replies))
		c.TaskTracker().EndReqIn(g.InTask)
		if i < c.State.IssuedPrefix {
			c.State.IssuedPrefix--
		}
		c.State.Groups = slices.Delete(c.State.Groups, i, i+1)
		return true
	}
	return false
}

// Release arrived bytes on an actual upstream credit stall, drain, or page
// hold. Already-sent physical writes are named by request ID. Members still
// awaiting translation carry the release flag when they eventually issue.
func (m *pipeline) releaseStoreMembers(span *pageSpan) {
	c := m.c
	var dests []messaging.RemotePort
	ids := make(map[messaging.RemotePort][]uint64)
	for i := range c.State.Groups {
		for j := range c.State.Groups[i].Slots {
			s := &c.State.Groups[i].Slots[j]
			if len(s.Sectors) == 0 || s.FlushStore || s.Reply.ID != 0 {
				continue
			}
			pid, addr := address(s.Req)
			page := addr >> c.Spec.Log2PageSize << c.Spec.Log2PageSize
			if span != nil && !span.contains(pid, page) {
				continue
			}
			s.FlushStore = true
			if s.MemID != 0 {
				dst := c.Spec.Bottom.Find(s.PhysicalAddress)
				if len(ids[dst]) == 0 {
					dests = append(dests, dst)
				}
				ids[dst] = append(ids[dst], s.MemID)
			}
		}
	}
	for _, dst := range dests {
		c.State.StoreFlushes = append(c.State.StoreFlushes, messaging.Msg{
			ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: dst,
			TrafficBytes: 4, Payload: vectorcacheprotocol.FlushStoreMembers{IDs: ids[dst]}})
	}
}

func (m *pipeline) sendStoreFlushes() bool {
	c := m.c
	if len(c.State.StoreFlushes) == 0 || !c.Ports.Bottom.CanSend() {
		return false
	}
	c.Ports.Bottom.Send(c.State.StoreFlushes[0])
	c.State.StoreFlushes = slices.Delete(c.State.StoreFlushes, 0, 1)
	return true
}
