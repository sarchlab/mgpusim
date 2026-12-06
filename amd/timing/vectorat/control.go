package vectorat

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

type controlState uint8

const (
	enabled controlState = iota
	paused
	draining
)

// pageSpan contains inclusive, page-aligned virtual addresses.
type pageSpan struct {
	PID         vm.PID
	First, Last uint64
}

func (s pageSpan) overlaps(t pageSpan) bool {
	return s.PID == t.PID && s.First <= t.Last && t.First <= s.Last
}

func (s pageSpan) contains(pid vm.PID, page uint64) bool {
	return s.PID == pid && s.First <= page && page <= s.Last
}

type pendingHold struct {
	Command  messaging.Msg
	Spans    []pageSpan
	Canceled bool
}

func (m *pipeline) held(pid vm.PID, page uint64) bool {
	return slices.ContainsFunc(m.c.State.Held, func(s pageSpan) bool { return s.contains(pid, page) })
}

func (m *pipeline) spans(r memcontrolprotocol.Req) []pageSpan {
	k := m.c.Spec.Log2PageSize
	if r.HasRange {
		first, last := r.Range.Bounds(k)
		return []pageSpan{{r.PID, first, last}}
	}
	var out []pageSpan
	for _, addr := range r.Addresses {
		page := addr >> k << k
		out = append(out, pageSpan{r.PID, page, page})
	}
	return out
}

func (m *pipeline) hold(s pageSpan) {
	c := m.c
	kept := c.State.Held[:0]
	for _, h := range c.State.Held {
		if !s.overlaps(h) {
			kept = append(kept, h)
			continue
		}
		s.First = min(s.First, h.First)
		s.Last = max(s.Last, h.Last)
	}
	c.State.Held = append(kept, s)
	m.releaseStoreMembers(&s)
	// A partially issued translation may still have unsent children. Keep
	// already-issued accesses alive for the Hold ACK, and retranslate the
	// remaining members after Release.
	for i := range c.State.Groups {
		for j := range c.State.Groups[i].Lookups {
			q := &c.State.Groups[i].Lookups[j]
			if q.Phase == translated && s.contains(q.PID, q.Page) {
				q.Phase = needsTranslation
			}
		}
	}
}

func (m *pipeline) release(s pageSpan) {
	c := m.c
	for _, p := range c.State.Holds {
		if !p.Canceled && slices.ContainsFunc(p.Spans, s.overlaps) {
			panic("release before vector AT hold acknowledgement")
		}
	}
	step := uint64(1) << c.Spec.Log2PageSize
	var kept []pageSpan
	for _, h := range c.State.Held {
		if !s.overlaps(h) {
			kept = append(kept, h)
			continue
		}
		if h.First < s.First {
			kept = append(kept, pageSpan{s.PID, h.First, s.First - step})
		}
		if s.Last < h.Last {
			kept = append(kept, pageSpan{s.PID, s.Last + step, h.Last})
		}
	}
	c.State.Held = kept
}

func (m *pipeline) busy(s pageSpan) bool {
	for i := range m.c.State.Groups {
		g := &m.c.State.Groups[i]
		for _, q := range g.Lookups {
			if !s.contains(q.PID, q.Page) {
				continue
			}
			if q.Phase == translating {
				return true
			}
			for _, n := range q.Members {
				if g.Slots[n].MemID != 0 {
					return true
				}
			}
		}
	}
	return false
}

func (m *pipeline) control() bool {
	c := m.c
	progress := false
	if c.State.ControlState == draining && len(c.State.Groups) == 0 && c.Ports.Control.CanSend() {
		m.ack(c.State.Drain, "")
		c.State.Drain = messaging.Msg{}
		c.State.ControlState = paused
		progress = true
	}
	progress = m.command() || progress
	return m.completeHolds() || progress
}

func (m *pipeline) command() bool {
	c := m.c
	msg, ok := c.Ports.Control.PeekIncoming()
	if !ok {
		return false
	}
	r := msg.Payload.(memcontrolprotocol.Req)
	isPage := r.Command == memcontrolprotocol.CmdHold || r.Command == memcontrolprotocol.CmdRelease
	if c.State.ControlState == draining && !isPage {
		return false
	}
	if isPage && r.AddressingError() != "" {
		if !c.Ports.Control.CanSend() {
			return false
		}
		m.ack(msg, r.AddressingError())
		c.Ports.Control.RetrieveIncoming()
		return true
	}
	switch r.Command {
	case memcontrolprotocol.CmdHold:
		spans := m.spans(r)
		for _, s := range spans {
			m.hold(s)
		}
		c.State.Holds = append(c.State.Holds, pendingHold{Command: msg, Spans: spans})
	case memcontrolprotocol.CmdDrain:
		m.resumeStoreTiming()
		m.releaseStoreMembers(nil)
		c.State.ControlState, c.State.Drain = draining, msg
	default:
		if !c.Ports.Control.CanSend() {
			return false
		}
		m.ack(msg, m.applyCommand(r))
	}
	c.Ports.Control.RetrieveIncoming()
	return true
}

func (m *pipeline) applyCommand(r memcontrolprotocol.Req) string {
	c := m.c
	reason := ""
	switch r.Command {
	case memcontrolprotocol.CmdReset:
		m.reset()
	case memcontrolprotocol.CmdPause:
		if c.State.ControlState != paused {
			c.State.PausedAt = c.CurrentTime()
		}
		c.State.ControlState = paused
	case memcontrolprotocol.CmdEnable:
		m.resumeStoreTiming()
		c.State.ControlState = enabled
	case memcontrolprotocol.CmdRelease:
		for _, s := range m.spans(r) {
			m.release(s)
		}
	default:
		reason = memcontrolprotocol.ErrUnsupported
	}
	return reason
}

func (m *pipeline) resumeStoreTiming() {
	c := m.c
	if c.State.ControlState == paused {
		for i := range c.State.Groups {
			g := &c.State.Groups[i]
			if g.PayloadID != 0 && g.translated() {
				g.TranslatedAt += c.CurrentTime() - c.State.PausedAt
			}
		}
	}
}

func (m *pipeline) completeHolds() bool {
	c := m.c
	waiting := c.State.Holds[:0]
	progress := false
	for _, h := range c.State.Holds {
		blocked := false
		for _, s := range h.Spans {
			if m.busy(s) {
				blocked = true
				break
			}
			for _, older := range waiting {
				if slices.ContainsFunc(older.Spans, s.overlaps) {
					blocked = true
					break
				}
			}
		}
		if !c.Ports.Control.CanSend() || blocked && !h.Canceled {
			waiting = append(waiting, h)
			continue
		}
		reason := ""
		if h.Canceled {
			reason = memcontrolprotocol.ErrCanceledByReset
		}
		m.ack(h.Command, reason)
		progress = true
	}
	clear(c.State.Holds[len(waiting):])
	c.State.Holds = waiting
	return progress
}

func (m *pipeline) ack(msg messaging.Msg, reason string) {
	c := m.c
	r := memcontrolprotocol.Rsp{Command: msg.Payload.(memcontrolprotocol.Req).Command,
		Success: reason == "", Error: reason}
	c.Ports.Control.Send(messaging.Msg{ID: c.NewID(), RspTo: msg.ID,
		Src: c.Ports.Control.AsRemote(), Dst: msg.Src, Payload: r})
}

func (m *pipeline) reset() {
	c := m.c
	for _, g := range c.State.Groups {
		for _, q := range g.Lookups {
			c.TaskTracker().EndReqOut(q.Task)
		}
		for _, s := range g.Slots {
			c.TaskTracker().EndReqOut(s.MemTask)
			c.TaskTracker().EndReqIn(s.InTask)
		}
		c.TaskTracker().EndReqIn(g.InTask)
	}
	for i := range c.State.Holds {
		c.State.Holds[i].Canceled = true
	}
	ingress := m.resetStoreData()
	c.State = State{Holds: c.State.Holds, NumFaults: c.State.NumFaults, StoreIngress: ingress}
	for _, port := range []messaging.Port{c.Ports.Translation, c.Ports.Bottom} {
		for {
			if _, ok := port.RetrieveIncoming(); !ok {
				break
			}
		}
	}
}
