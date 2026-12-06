package vectorat

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
)

type earlyStore struct {
	ID    uint64
	Lines []storedata.Line
}

type assembly struct {
	ID       uint64
	Src      messaging.RemotePort
	Lines    []storedata.Line
	Banks    []int
	Complete bool
	// Serial service: remaining beats, and whether TA still awaits the handshake.
	Beats   int
	Unacked bool
}

type storeIngress struct {
	// Payload IDs increase in FIFO order on the dedicated CU/AT pair.
	// Ignore the late half of any locally discarded store after a reset.
	DiscardThrough        uint64
	Early                 []earlyStore // fully accepted payloads waiting for addresses, in link order
	Assembly              []assembly
	Stalled               bool
	StallStart, StallTime timing.VTimeInPicoSec
}

func (m *pipeline) canAcceptStoreAddress(id uint64) bool {
	c := m.c
	if len(c.State.StoreIngress.Early) > 0 {
		if c.State.StoreIngress.Early[0].ID != id {
			panic("vector AT: out-of-order store address")
		}
		return true
	}
	n := 0
	for _, g := range c.State.Groups {
		if g.PayloadID != 0 {
			n++
		}
	}
	return n < c.Spec.StoreAddressEntries
}

func (m *pipeline) pairEarlyData(g *group) {
	s := &m.c.State.StoreIngress
	if g.PayloadID == 0 || len(s.Early) == 0 {
		return
	}
	h := s.Early[0]
	joinPayload(g, h.Lines)
	s.Early[0] = earlyStore{}
	s.Early = s.Early[1:]
}

func joinPayload(g *group, lines []storedata.Line) {
	if len(lines) != len(g.Slots) {
		panic("vector AT: mismatched store address/data width")
	}
	for j, l := range lines {
		sl := &g.Slots[j]
		w := sl.Req.Payload.(memprotocol.WriteReq)
		w.Data, w.DirtyMask = l.Data, l.DirtyMask
		sl.Req.Payload = w
	}
	g.PayloadID = 0
}

// Each distinct dirty dword within a line is one write to its position.
// Different positions progress together; two lines cannot use one position
// twice on the same edge. Retain remaining beats on the actual data port.
func newAssembly(msg messaging.Msg, log2LineSize uint64) assembly {
	lines := msg.Payload.(storedata.Batch).Lines
	s := assembly{ID: msg.ID, Src: msg.Src, Lines: lines}
	for _, l := range lines {
		if uint64(len(l.Data)) != uint64(1)<<log2LineSize || (len(l.DirtyMask) != 0 && len(l.DirtyMask) != len(l.Data)) {
			panic("vector AT: invalid store payload")
		}
		for j := 0; j < len(l.Data); j += 4 {
			if len(l.DirtyMask) != 0 && !slices.Contains(l.DirtyMask[j:min(j+4, len(l.Data))], true) {
				continue
			}
			bank := j / 4
			if bank >= len(s.Banks) {
				s.Banks = append(s.Banks, make([]int, bank+1-len(s.Banks))...)
			}
			s.Banks[bank]++
		}
	}
	return s
}

func (s *storeIngress) wait(now timing.VTimeInPicoSec, blocked bool) {
	if s.Stalled == blocked {
		return
	}
	if blocked {
		s.StallStart = now
	} else {
		s.StallTime += now - s.StallStart
	}
	s.Stalled = blocked
}

// The input FIFO accepts at most one payload on an edge. Bank servicing and
// in-order commit are separate edges, so another payload can use disjoint
// positions while an older one replays. A full FIFO drives backpressure.
func (m *pipeline) acceptStoreData() bool {
	c := m.c
	if len(c.Ports.StoreData) == 0 {
		return false
	}
	if c.Spec.StoreDataSerial {
		return m.acceptSerialStoreData()
	}
	p := c.Ports.StoreData[0]
	s := &c.State.StoreIngress
	next, valid := p.PeekIncoming()
	canAdmit := valid && len(s.Assembly) < c.Spec.StoreDataEntries
	if canAdmit && c.State.ControlState == draining && next.ID > s.DiscardThrough {
		canAdmit = slices.ContainsFunc(c.State.Groups, func(g group) bool { return g.PayloadID == next.ID })
	}
	s.wait(c.CurrentTime(), valid && !canAdmit)
	progress := m.commitStoreData()
	progress = s.serviceBanks() || progress
	if canAdmit {
		p.RetrieveIncoming()
		if next.ID <= s.DiscardThrough {
			s.Assembly = append(s.Assembly, assembly{ID: next.ID, Src: next.Src, Complete: true})
		} else {
			s.Assembly = append(s.Assembly, newAssembly(next, c.Spec.Log2LineSize))
		}
		progress = true
	}
	return progress
}

func accepted(c *Comp, a assembly) messaging.Msg {
	p := c.Ports.StoreData[0]
	return messaging.Msg{ID: c.NewID(), RspTo: a.ID, Src: p.AsRemote(), Dst: a.Src,
		TrafficBytes: 4, Payload: storedata.Accepted{}}
}

// The serial ingress is a FIFO in front of the L1 data banks. Entering it
// completes the payload's handshake with TA; a full FIFO holds TA's data exit.
func (m *pipeline) acceptSerialStoreData() bool {
	c := m.c
	p := c.Ports.StoreData[0]
	s := &c.State.StoreIngress
	progress := m.serveStoreData()
	next, valid := p.PeekIncoming()
	canAdmit := valid && len(s.Assembly) < c.Spec.StoreDataEntries && p.CanSend()
	if canAdmit && c.State.ControlState == draining && next.ID > s.DiscardThrough {
		canAdmit = slices.ContainsFunc(c.State.Groups, func(g group) bool { return g.PayloadID == next.ID })
	}
	s.wait(c.CurrentTime(), valid && !canAdmit)
	if !canAdmit {
		return progress
	}
	p.RetrieveIncoming()
	a := assembly{ID: next.ID, Src: next.Src}
	if next.ID > s.DiscardThrough {
		a = newAssembly(next, c.Spec.Log2LineSize)
		a.Beats = 1
		for _, n := range a.Banks {
			a.Beats = max(a.Beats, n)
		}
		if per := c.Spec.StoreLanesPerBeat; per > 0 {
			a.Beats = max(a.Beats, (next.Payload.(storedata.Batch).Lanes+per-1)/per)
		}
	}
	p.Send(accepted(c, a))
	s.Assembly = append(s.Assembly, a)
	return true
}

// The head payload reaches the data banks with its address: its beats begin
// once that address batch has translated and passed the bank latency.
func (m *pipeline) serveStoreData() bool {
	c := m.c
	s := &c.State.StoreIngress
	if len(s.Assembly) == 0 {
		return false
	}
	h := &s.Assembly[0]
	if h.ID <= s.DiscardThrough {
		if h.Unacked {
			if !c.Ports.StoreData[0].CanSend() {
				return false
			}
			c.Ports.StoreData[0].Send(accepted(c, *h))
		}
		s.Assembly = slices.Delete(s.Assembly, 0, 1)
		return true
	}
	var addr *group
	for i := range c.State.Groups {
		g := &c.State.Groups[i]
		if g.PayloadID != 0 {
			addr = g
			break
		}
		// The banks take a batch only after L1 has taken the previous store batch.
		if len(g.Slots[0].Sectors) > 0 && !g.issued() {
			return false
		}
	}
	if addr == nil || !addr.translated() {
		return false
	}
	if addr.PayloadID != h.ID {
		panic("vector AT: out-of-order store data")
	}
	at := addr.TranslatedAt + timing.VTimeInPicoSec(c.Spec.StoreBankLatency)*c.Spec.Freq.Period()
	if at > c.CurrentTime() {
		c.TickAt(at)
		return false
	}
	h.Beats--
	if h.Beats == 0 {
		joinPayload(addr, h.Lines)
		s.Assembly = slices.Delete(s.Assembly, 0, 1)
	}
	return true
}

// Oldest entry wins a contested bank. Free banks can serve later entries.
func (s *storeIngress) serviceBanks() bool {
	progress := false
	var used []bool
	for i := range s.Assembly {
		h := &s.Assembly[i]
		if h.Complete {
			continue
		}
		if len(used) < len(h.Banks) {
			used = append(used, make([]bool, len(h.Banks)-len(used))...)
		}
		h.Complete = true
		for bank, n := range h.Banks {
			if n == 0 {
				continue
			}
			if !used[bank] {
				h.Banks[bank]--
				used[bank] = true
				progress = true
			}
			h.Complete = h.Complete && h.Banks[bank] == 0
		}
		progress = progress || h.Complete
	}
	return progress
}

func (m *pipeline) commitStoreData() bool {
	c := m.c
	s := &c.State.StoreIngress
	if len(s.Assembly) == 0 || !s.Assembly[0].Complete {
		return false
	}
	p := c.Ports.StoreData[0]
	if !p.CanSend() {
		return false
	}
	h := s.Assembly[0]
	if h.ID > s.DiscardThrough && !m.matchStoreData(h) {
		return false
	}
	p.Send(messaging.Msg{
		ID: c.NewID(), RspTo: h.ID, Src: p.AsRemote(), Dst: h.Src,
		TrafficBytes: 4, Payload: storedata.Accepted{},
	})
	s.Assembly[0] = assembly{}
	s.Assembly = s.Assembly[1:]
	return true
}

func (m *pipeline) matchStoreData(h assembly) bool {
	c := m.c
	s := &c.State.StoreIngress
	var addr *group
	for i := range c.State.Groups {
		g := &c.State.Groups[i]
		if g.PayloadID == 0 {
			continue
		}
		if h.ID != g.PayloadID {
			panic("vector AT: out-of-order store data")
		}
		addr = g
		break
	}
	if addr == nil && (len(s.Early) >= c.Spec.StorePairEntries || c.State.ControlState == draining) {
		return false
	}
	if addr != nil {
		joinPayload(addr, h.Lines)
	} else {
		s.Early = append(s.Early, earlyStore{h.ID, h.Lines})
	}
	return true
}

// Discard the address/data halves already inside this AT, including port
// buffers. Complete outstanding payload handshakes in link order so the
// sender can recycle its latches. No such payload may reach physical memory.
func (m *pipeline) resetStoreData() storeIngress {
	c := m.c
	old := &c.State.StoreIngress
	old.wait(c.CurrentTime(), false)
	s := storeIngress{DiscardThrough: old.DiscardThrough, StallTime: old.StallTime}
	for _, g := range c.State.Groups {
		s.DiscardThrough = max(s.DiscardThrough, g.PayloadID)
	}
	for _, v := range old.Early {
		s.DiscardThrough = max(s.DiscardThrough, v.ID)
	}
	for _, a := range old.Assembly {
		s.DiscardThrough = max(s.DiscardThrough, a.ID)
		// The serial FIFO has already acknowledged its occupants.
		if !c.Spec.StoreDataSerial || a.Unacked {
			s.Assembly = append(s.Assembly, assembly{ID: a.ID, Src: a.Src, Complete: true, Unacked: true})
		}
	}
	for {
		msg, ok := c.Ports.Top.RetrieveIncoming()
		if !ok {
			break
		}
		if w, ok := msg.Payload.(vectorbatch.SectorWriteReq); ok {
			s.DiscardThrough = max(s.DiscardThrough, w.PayloadID)
		}
	}
	if len(c.Ports.StoreData) > 0 {
		for {
			msg, ok := c.Ports.StoreData[0].RetrieveIncoming()
			if !ok {
				break
			}
			s.DiscardThrough = max(s.DiscardThrough, msg.ID)
			s.Assembly = append(s.Assembly, assembly{ID: msg.ID, Src: msg.Src, Complete: true, Unacked: true})
		}
	}
	return s
}
