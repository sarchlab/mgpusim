package vectorcache

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func (m *pipeline) matches(r memcontrolprotocol.Req, pid vm.PID, line uint64) bool {
	if r.PID != 0 && r.PID != pid {
		return false
	}
	k := m.c.Spec.Log2BlockSize
	if r.HasRange {
		first, last := r.Range.Bounds(k)
		return first <= line && line <= last
	}
	for _, a := range r.Addresses {
		if a>>k == line>>k {
			return true
		}
	}
	return len(r.Addresses) == 0
}
func (m *pipeline) blockedByControl(t *transaction) bool {
	msg := m.c.State.Control
	if msg.ID == 0 {
		return false
	}
	r := msg.Payload.(memcontrolprotocol.Req)
	return r.Command == memcontrolprotocol.CmdDrain || m.matches(r, t.PID, t.Line)
}
func (m *pipeline) invalidate(r memcontrolprotocol.Req) {
	for i := range m.c.State.Directory.Sets {
		set := &m.c.State.Directory.Sets[i]
		for j := range set.Blocks {
			b := &set.Blocks[j]
			if b.IsValid && m.matches(r, vm.PID(b.PID), b.Tag) {
				b.IsValid = false
			}
		}
	}
}

func (m *pipeline) control(now uint64) bool {
	c := m.c
	s := &c.State
	if s.Control.ID != 0 {
		return m.finishControl(now)
	}
	msg, ok := c.Ports.Control.PeekIncoming()
	if !ok || !c.Ports.Control.CanSend() {
		return false
	}
	r := msg.Payload.(memcontrolprotocol.Req)
	c.Ports.Control.RetrieveIncoming()
	err := ""
	switch r.Command {
	case memcontrolprotocol.CmdPause:
		if !s.Paused {
			s.Paused, s.PausedAt = true, now
		}
	case memcontrolprotocol.CmdEnable:
		m.resume(now)
	case memcontrolprotocol.CmdDrain:
		m.resume(now)
		s.Control = msg
		return true
	case memcontrolprotocol.CmdReset:
		m.reset()
	case memcontrolprotocol.CmdInvalidate, memcontrolprotocol.CmdFlush:
		err = r.AddressingError()
		switch {
		case err != "":
		case s.Paused:
			if r.Command == memcontrolprotocol.CmdInvalidate {
				m.invalidate(r)
			}
		case r.Command == memcontrolprotocol.CmdInvalidate && r.HasAddressFilter():
			s.Control = msg
			s.Maintenance = m.planMaintenance(msg, r)
			return true
		default:
			err = memcontrolprotocol.ErrMustBePausedOrDrained
		}
	default:
		err = memcontrolprotocol.ErrUnsupported
	}
	m.ack(msg, err)
	return true
}
func (m *pipeline) finishControl(now uint64) bool {
	s := &m.c.State
	r := s.Control.Payload.(memcontrolprotocol.Req)
	if r.Command == memcontrolprotocol.CmdDrain {
		if len(s.Active) > 0 {
			return false
		}
	} else if !s.Maintenance.Drained || s.Maintenance.Finished < len(s.Maintenance.Jobs) {
		return false
	}
	if !m.c.Ports.Control.CanSend() {
		return false
	}
	if r.Command == memcontrolprotocol.CmdDrain {
		s.Paused = true
		s.PausedAt = now
	} else {
		m.c.TaskTracker().EndReqIn(s.Maintenance.Task)
		s.Maintenance = maintenance{}
		for i := range s.Active {
			if s.Active[i].Deferred {
				s.Active[i].Deferred = false
				m.startWork(&s.Active[i], ".dir_pipeline")
				s.Active[i].ReadyAt = now + uint64(m.c.Spec.DirLatency)
				m.wake(s.Active[i].ReadyAt)
			}
		}
	}
	m.ack(s.Control, "")
	s.Control = messaging.Msg{}
	return true
}
func (m *pipeline) resume(now uint64) {
	s := &m.c.State
	if !s.Paused {
		return
	}
	for i := range s.Active {
		t := &s.Active[i]
		if t.Phase == bank || t.Phase == directory {
			t.ReadyAt += now - s.PausedAt
			if t.ReadyAt > now {
				m.wake(t.ReadyAt)
			}
		}
	}
	if s.SectorIssueAt > s.PausedAt {
		s.SectorIssueAt += now - s.PausedAt
	}
	for store, at := range s.StoreIssueAt {
		if at > s.PausedAt {
			s.StoreIssueAt[store] += now - s.PausedAt
		}
	}
	for i, at := range s.SetPortFreeAt {
		if at > s.PausedAt {
			s.SetPortFreeAt[i] += now - s.PausedAt
		}
	}
	for i := range s.Active {
		if t := &s.Active[i]; t.PortDoneAt > s.PausedAt {
			t.PortDoneAt += now - s.PausedAt
			m.wake(t.PortDoneAt)
		}
	}
	for _, p := range s.StorePorts {
		for i := range p.Lines {
			if p.Lines[i].DoneAt > s.PausedAt {
				p.Lines[i].DoneAt += now - s.PausedAt
			}
		}
	}
	s.Paused = false
}
func (m *pipeline) ack(msg messaging.Msg, err string) {
	c := m.c
	r := msg.Payload.(memcontrolprotocol.Req)
	c.Ports.Control.Send(messaging.Msg{ID: c.NewID(), RspTo: msg.ID, Src: c.Ports.Control.AsRemote(), Dst: msg.Src,
		Payload: memcontrolprotocol.Rsp{Command: r.Command, Success: err == "", Error: err}})
}
func (m *pipeline) reset() {
	c := m.c
	for i := range c.State.Active {
		t := &c.State.Active[i]
		if t.LowerID != 0 {
			c.TaskTracker().EndReqOut(t.OutTask)
		}
		c.TaskTracker().EndTask(t.WorkTask)
		c.TaskTracker().EndReqIn(t.InTask)
	}
	for _, w := range c.State.SectorWrites {
		if w.ThroughID != 0 {
			c.TaskTracker().EndReqOut(w.ThroughTask)
		}
		if w.OutID != 0 && !w.LocalDone {
			c.TaskTracker().EndReqOut(w.Task)
		}
	}
	c.State = State{}
	c.State.Initialize(c)
	for _, p := range append([]messaging.Port{c.Ports.Top, c.Ports.Bottom}, c.Ports.Through...) {
		for {
			if _, ok := p.RetrieveIncoming(); !ok {
				break
			}
		}
	}
}
