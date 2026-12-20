package instcache

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// control serves the control port with the contract of the other L1 caches:
// pause and enable stop and restart the cache, drain finishes the work in
// progress and pauses, a paused cache can be invalidated, and a running one
// can be for the lines of an address filter.
func (m *pipeline) control(now uint64) bool {
	c := m.c
	s := &c.State
	if m.draining() {
		return m.finishDrain(now)
	}
	if s.Control.ID != 0 {
		return m.finishInvalidate(now)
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
		if !s.Paused {
			s.AwaitingEntry, s.EntryHit = true, false
		}
		m.resume(now)
	case memcontrolprotocol.CmdDrain:
		m.resume(now)
		s.Control = msg

		return true
	case memcontrolprotocol.CmdReset:
		m.reset()
	case memcontrolprotocol.CmdInvalidate, memcontrolprotocol.CmdFlush:
		if r.Command == memcontrolprotocol.CmdInvalidate && !s.Paused &&
			r.AddressingError() == "" && r.HasAddressFilter() {
			s.Control, s.ControlDoneAt = msg, 0

			return true
		}
		err = m.invalidateOrFlush(r)
	default:
		err = memcontrolprotocol.ErrUnsupported
	}
	m.ack(msg, err)

	return true
}

// invalidateOrFlush drops the addressed lines of a paused cache. The cache
// holds no modified data, so a flush has nothing to write.
func (m *pipeline) invalidateOrFlush(r memcontrolprotocol.Req) string {
	if err := r.AddressingError(); err != "" {
		return err
	}
	if !m.c.State.Paused {
		return memcontrolprotocol.ErrMustBePausedOrDrained
	}
	if r.Command == memcontrolprotocol.CmdInvalidate {
		m.invalidate(r)
	}

	return ""
}

// draining reports whether a drain is in progress.
func (m *pipeline) draining() bool {
	s := &m.c.State
	return s.Control.ID != 0 && s.Control.Payload.(memcontrolprotocol.Req).Command == memcontrolprotocol.CmdDrain
}

// holds reports whether the control command in progress keeps the cache from
// taking a request for the line: a drain holds every request, an invalidation
// of a running cache the requests for its lines.
func (m *pipeline) holds(r *request) bool {
	s := &m.c.State
	if s.Control.ID == 0 {
		return false
	}

	return m.draining() || m.matches(s.Control.Payload.(memcontrolprotocol.Req), r.PID, r.Line)
}

// finishInvalidate invalidates the addressed lines of a running cache. The
// requests in progress on those lines finish first; the cache then looks the
// lines up at its request width, one set at a time when the filter covers
// more lines than it has sets, and acknowledges, as the other L1 caches do.
func (m *pipeline) finishInvalidate(now uint64) bool {
	c := m.c
	s := &c.State
	r := s.Control.Payload.(memcontrolprotocol.Req)
	if s.ControlDoneAt == 0 {
		for i := range s.Requests {
			if m.matches(r, s.Requests[i].PID, s.Requests[i].Line) {
				return false
			}
		}
		m.invalidate(r)
		lookups := min(m.filterLines(r), uint64(c.Spec.Lines.NumSets))
		s.ControlDoneAt = now + 1 + (lookups+uint64(c.Spec.NumReqPerCycle)-1)/uint64(c.Spec.NumReqPerCycle)
		m.wake(s.ControlDoneAt)

		return true
	}
	if now < s.ControlDoneAt || !c.Ports.Control.CanSend() {
		return false
	}
	m.ack(s.Control, "")
	s.Control, s.ControlDoneAt = messaging.Msg{}, 0

	return true
}

// filterLines is the number of lines an address filter names.
func (m *pipeline) filterLines(r memcontrolprotocol.Req) uint64 {
	k := m.c.Spec.Lines.Log2BlockSize
	if r.HasRange {
		first, last := r.Range.Bounds(k)
		if n := (last - first) >> k; n < uint64(m.c.Spec.Lines.NumSets) {
			return n + 1
		}

		return uint64(m.c.Spec.Lines.NumSets)
	}
	lines := map[uint64]bool{}
	for _, a := range r.Addresses {
		lines[a>>k] = true
	}

	return uint64(len(lines))
}

// finishDrain acknowledges a drain once no request is in progress and no line
// is on the lower port. Lines read ahead that have not gone down are given up.
func (m *pipeline) finishDrain(now uint64) bool {
	c := m.c
	s := &c.State
	below := slices.ContainsFunc(s.Fills, func(f fill) bool { return f.LowerID != 0 })
	if len(s.Requests) > 0 || below || !c.Ports.Control.CanSend() {
		return false
	}
	for _, f := range s.Fills {
		m.free(f)
	}
	s.Fills = nil
	s.Paused, s.PausedAt = true, now
	m.ack(s.Control, "")
	s.Control = messaging.Msg{}

	return true
}

// free returns the way of a line that is given up before it arrived.
func (m *pipeline) free(f fill) {
	if f.Dropped {
		return
	}
	block := &m.c.State.Directory.Sets[f.Set].Blocks[f.Way]
	block.IsValid, block.IsLocked = false, false
}

func (m *pipeline) resume(now uint64) {
	s := &m.c.State
	if !s.Paused {
		return
	}
	paused := now - s.PausedAt
	for i := range s.Requests {
		if r := &s.Requests[i]; !r.Waiting {
			r.ReadyAt += paused
			m.wake(r.ReadyAt)
		}
	}
	for i := range s.Fills {
		if f := &s.Fills[i]; f.LowerID == 0 {
			f.IssueAt += paused
			m.wake(f.IssueAt)
		}
	}
	s.Paused = false
}

// invalidate drops the addressed lines. A line that is still being read keeps
// its read when a request waits for it, but the cache will not hold it.
func (m *pipeline) invalidate(r memcontrolprotocol.Req) {
	s := &m.c.State
	s.Fills = slices.DeleteFunc(s.Fills, func(f fill) bool {
		return !f.Dropped && m.matches(r, f.PID, f.Line) && f.LowerID == 0 && !f.Fetched
	})
	for i := range s.Fills {
		if f := &s.Fills[i]; m.matches(r, f.PID, f.Line) {
			f.Dropped = true
		}
	}
	for i := range s.Directory.Sets {
		for j := range s.Directory.Sets[i].Blocks {
			block := &s.Directory.Sets[i].Blocks[j]
			if block.IsValid && m.matches(r, vm.PID(block.PID), block.Tag) {
				block.IsValid, block.IsLocked = false, false
			}
		}
	}
}

func (m *pipeline) ack(msg messaging.Msg, err string) {
	c := m.c
	r := msg.Payload.(memcontrolprotocol.Req)
	c.Ports.Control.Send(messaging.Msg{ID: c.NewID(), RspTo: msg.ID, Src: c.Ports.Control.AsRemote(), Dst: msg.Src,
		Payload: memcontrolprotocol.Rsp{Command: r.Command, Success: err == "", Error: err}})
}

// reset empties the cache and forgets the work in progress.
func (m *pipeline) reset() {
	c := m.c
	for _, f := range c.State.Fills {
		if f.LowerID != 0 {
			c.TaskTracker().EndReqOut(f.Task)
		}
	}
	for _, r := range c.State.Requests {
		c.TaskTracker().EndReqIn(r.Task)
	}
	c.State = State{}
	c.State.Initialize(c)
	for _, p := range []messaging.Port{c.Ports.Top, c.Ports.Bottom} {
		for {
			if _, ok := p.RetrieveIncoming(); !ok {
				break
			}
		}
	}
}
