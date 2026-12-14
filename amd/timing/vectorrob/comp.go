// Package vectorrob retires complete MI300X vector memory batches in issue order.
package vectorrob

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
)

type Spec struct {
	Freq                       timing.Freq
	Bottom                     messaging.RemotePort
	BufferSize, NumReqPerCycle int // Both limits count member slots.
}

func DefaultSpec() Spec { return Spec{Freq: timing.GHz, BufferSize: 512, NumReqPerCycle: 4} }

type Ports struct {
	Top     messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch.responder"`
	Bottom  messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch.requester"`
	Control messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.responder"`
}

type member struct{ Original, Shadow, InTask, OutTask uint64 }

type entry struct {
	ID, Shadow, InTask, OutTask uint64
	Src                         messaging.RemotePort
	Read                        bool
	SectorWrite                 bool
	Members                     []member
	Replies                     []messaging.Msg
}

type State struct {
	Entries       []entry
	Used          int
	PressureSent  bool
	ControlState  controlState
	CurrentCmdID  uint64
	CurrentCmdSrc messaging.RemotePort
}

type Comp = ticking.Component[Spec, State, modeling.None, Ports, Middlewares]
type Middlewares struct{ Pipeline *pipeline }

type pipeline struct{ comp *Comp }

func (m *Middlewares) Initialize(c *Comp) {
	if c.Spec.NumReqPerCycle < 1 || c.Spec.BufferSize < c.Spec.NumReqPerCycle || c.Spec.Bottom == "" {
		panic("invalid vector ROB configuration")
	}
	m.Pipeline = &pipeline{c}
}

func (m *pipeline) Handle(timing.Event) bool {
	progress := m.processControlMsg()
	if m.comp.State.ControlState == controlStatePaused {
		return progress
	}
	progress = m.retire() || progress
	progress = m.receive() || progress
	if m.comp.State.ControlState == controlStateDraining {
		return m.signalPressure() || progress
	}
	return m.comp.State.ControlState == controlStateEnabled && m.issue() || progress
}

// Forward one complete envelope. If the AT or ROB lacks room, leave the
// original envelope at the port, propagating backpressure without splitting it.
func (m *pipeline) issue() bool {
	c := m.comp
	env, ok := c.Ports.Top.PeekIncoming()
	if !ok || !c.Ports.Bottom.CanSend() {
		return false
	}
	if _, flush := env.Payload.(vectorbatch.FlushStoreMembers); flush {
		c.Ports.Top.RetrieveIncoming()
		m.signalPressure()
		return true
	}
	reqs := vectorbatch.Requests(env)
	if len(reqs) == 0 || len(reqs) > c.Spec.NumReqPerCycle {
		panic("invalid vector ROB input width")
	}
	if c.State.Used+len(reqs) > c.Spec.BufferSize {
		return m.signalPressure()
	}
	c.Ports.Top.RetrieveIncoming()
	_, read := reqs[0].Payload.(memprotocol.ReadReq)
	t := entry{ID: env.ID, Src: env.Src, Read: read, Shadow: c.NewID(),
		InTask: c.TaskTracker().StartReqIn(c, env), Members: make([]member, len(reqs))}
	for i, req := range reqs {
		task := c.TaskTracker().StartReqIn(c, req)
		sh := req
		sh.ID, sh.Src, sh.Dst = c.NewID(), c.Ports.Bottom.AsRemote(), c.Spec.Bottom
		t.Members[i] = member{req.ID, sh.ID, task, c.TaskTracker().StartReqOut(c, sh, task)}
		reqs[i] = sh
	}
	sh := vectorbatch.Request(t.Shadow, reqs)
	if masked, ok := env.Payload.(vectorbatch.ReadReq); ok && masked.Words != nil {
		sh = vectorbatch.WithReadWords(sh, masked.Words)
		if masked.Quad {
			sh = vectorbatch.WithQuad(sh)
		}
	}
	if w, ok := env.Payload.(vectorbatch.SectorWriteReq); ok {
		t.SectorWrite = true
		sh = vectorbatch.WithStoreSectors(sh, w.Sectors, w.PayloadID)
	}
	if id := vectorbatch.ScopeInst(env); id != 0 {
		sh = vectorbatch.WithScope(sh, id)
	}
	if vectorbatch.IsNonTemporal(env) {
		sh = vectorbatch.WithNonTemporal(sh)
	}
	t.OutTask = c.TaskTracker().StartReqOut(c, sh, t.InTask)
	c.Ports.Bottom.Send(sh)
	c.State.Entries = append(c.State.Entries, t)
	c.State.Used += len(reqs)
	c.State.PressureSent = false
	return true
}

func (m *pipeline) receive() bool {
	c := m.comp
	env, ok := c.Ports.Bottom.RetrieveIncoming()
	if !ok {
		return false
	}
	for i := range c.State.Entries {
		t := &c.State.Entries[i]
		if t.Shadow != env.RspTo {
			continue
		}
		replies := vectorbatch.Replies(env)
		if t.Replies != nil || len(replies) != len(t.Members) {
			panic("invalid vector ROB reply group")
		}
		for j, r := range replies {
			_, read := r.Payload.(memprotocol.DataReadyRsp)
			if read != t.Read || r.RspTo != t.Members[j].Shadow {
				panic("invalid vector ROB member response")
			}
			c.TaskTracker().EndReqOut(t.Members[j].OutTask)
			t.Members[j].OutTask = 0
			r.ID, r.RspTo, r.Src, r.Dst = c.NewID(), t.Members[j].Original, c.Ports.Top.AsRemote(), t.Src
			replies[j] = r
		}
		c.TaskTracker().EndReqOut(t.OutTask)
		t.OutTask = 0
		t.Replies = replies
		break
	}
	return true // Late replies after reset are discarded.
}

func (m *pipeline) retire() bool {
	c := m.comp
	if len(c.State.Entries) == 0 {
		return false
	}
	head := c.State.Entries[0]
	if head.Replies == nil || !c.Ports.Top.CanSend() {
		return false
	}
	c.Ports.Top.Send(vectorbatch.Reply(c.NewID(), head.ID, head.Replies))
	for _, slot := range head.Members {
		c.TaskTracker().EndReqIn(slot.InTask)
	}
	c.TaskTracker().EndReqIn(head.InTask)
	c.State.Used -= len(head.Members)
	c.State.Entries[0] = entry{}
	c.State.Entries = c.State.Entries[1:]
	return true
}

func (m *pipeline) reset() {
	c := m.comp
	for _, t := range c.State.Entries {
		for _, e := range t.Members {
			c.TaskTracker().EndReqOut(e.OutTask)
			c.TaskTracker().EndReqIn(e.InTask)
		}
		c.TaskTracker().EndReqOut(t.OutTask)
		c.TaskTracker().EndReqIn(t.InTask)
	}
	c.State = State{}
	drainIncoming(c.Ports.Top)
	drainIncoming(c.Ports.Bottom)
}

// A full ROB cannot admit the later batch that would complete an earlier
// store sector. This notification requires no member slot of its own.
func (m *pipeline) signalPressure() bool {
	c := m.comp
	if c.State.PressureSent || !c.Ports.Bottom.CanSend() {
		return false
	}
	for _, e := range c.State.Entries {
		if e.SectorWrite && e.Replies == nil {
			c.Ports.Bottom.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Bottom,
				TrafficBytes: 4, Payload: vectorbatch.FlushStoreMembers{}})
			c.State.PressureSent = true
			return true
		}
	}
	return false
}
