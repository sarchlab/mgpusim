// Package lineadapter splits whole cache-line fills and writebacks into
// lower-cache accesses and rejoins their responses in address order.
package lineadapter

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
)

type Spec struct {
	Freq           timing.Freq          `json:"freq"`
	LowerLineBytes int                  `json:"lower_line_bytes"`
	Destination    messaging.RemotePort `json:"destination"`
	Width          int                  `json:"width"`
	MaxOutstanding int                  `json:"max_outstanding"`
}

func DefaultSpec() Spec {
	return Spec{Freq: timing.GHz, LowerLineBytes: 64, Width: 64, MaxOutstanding: 1024}
}

type parentRequest struct {
	RecvTaskID uint64
	Src        messaging.RemotePort
	Remaining  int
	Data       []byte
}

type fragment struct {
	SendTaskID uint64
	ParentID   uint64
	Offset     int
	Size       int
}

type State struct {
	// The partially issued request stays at Top until its final fragment is sent.
	NextOffset int
	Parents    map[uint64]parentRequest
	Fragments  map[uint64]fragment
}

type Resources struct{}
type Ports struct {
	Top    messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.responder"`
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
}
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Middlewares struct{ Forward *forwarder }
type forwarder struct{ c *Comp }

func (m *Middlewares) Initialize(c *Comp) {
	if c.Spec.LowerLineBytes <= 0 || c.Spec.Width <= 0 || c.Spec.MaxOutstanding <= 0 || c.Spec.Destination == "" {
		panic("invalid line adapter configuration")
	}
	m.Forward = &forwarder{c}
}
func (m *forwarder) Handle(timing.Event) bool { return m.Tick() }
func (m *forwarder) Tick() bool {
	progress := false
	for i := 0; i < m.c.Spec.Width && m.respond(); i++ {
		progress = true
	}
	for i := 0; i < m.c.Spec.Width && m.issue(); i++ {
		progress = true
	}
	return progress
}

func (m *forwarder) issue() bool {
	c := m.c
	req, ok := c.Ports.Top.PeekIncoming()
	if !ok || !c.Ports.Bottom.CanSend() {
		return false
	}
	s := &c.State
	offset := s.NextOffset
	if offset == 0 && len(s.Parents) >= c.Spec.MaxOutstanding {
		return false
	}
	lower := c.Spec.LowerLineBytes
	piece, total, bytes := split(req.Payload, offset, lower)
	if offset == 0 {
		if s.Parents == nil {
			s.Parents = make(map[uint64]parentRequest)
			s.Fragments = make(map[uint64]fragment)
		}
		p := parentRequest{
			Src: req.Src, Remaining: (total + lower - 1) / lower,
			RecvTaskID: c.TaskTracker().StartReqIn(c, req),
		}
		if _, ok := piece.(memprotocol.ReadReq); ok {
			p.Data = make([]byte, total)
		}
		s.Parents[req.ID] = p
	}
	id := c.NewID()
	traffic := 12
	if _, write := piece.(memprotocol.WriteReq); write {
		traffic += bytes
	}
	msg := messaging.Msg{
		ID: id, Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Destination,
		Payload: piece, TrafficBytes: traffic,
	}
	taskID := c.TaskTracker().StartReqOut(c, msg, s.Parents[req.ID].RecvTaskID)
	c.Ports.Bottom.Send(msg)
	s.Fragments[id] = fragment{ParentID: req.ID, Offset: offset, Size: bytes, SendTaskID: taskID}
	s.NextOffset = offset + bytes
	if s.NextOffset == total {
		s.NextOffset = 0
		c.Ports.Top.RetrieveIncoming()
	}
	return true
}

// L2 sends aligned line fills and whole-line writebacks, including dirty masks.
func split(payload any, offset, lower int) (any, int, int) {
	switch r := payload.(type) {
	case memprotocol.ReadReq:
		total := int(r.AccessByteSize)
		size := fragmentSize(r.Address, total, offset, lower)
		r.Address += uint64(offset)
		r.AccessByteSize = uint64(size)
		return r, total, size
	case memprotocol.WriteReq:
		total := len(r.Data)
		size := fragmentSize(r.Address, total, offset, lower)
		r.Address += uint64(offset)
		r.Data = r.Data[offset : offset+size]
		if r.DirtyMask != nil {
			r.DirtyMask = r.DirtyMask[offset : offset+size]
		}
		return r, total, size
	default:
		panic("unexpected L2 request")
	}
}

func fragmentSize(address uint64, total, offset, lower int) int {
	if address%uint64(lower) != 0 || total <= offset {
		panic("invalid aligned L2 request")
	}
	return min(total-offset, lower)
}

func (m *forwarder) respond() bool {
	c := m.c
	rsp, ok := c.Ports.Bottom.PeekIncoming()
	if !ok {
		return false
	}
	s := &c.State
	f, ok := s.Fragments[rsp.RspTo]
	if !ok {
		panic("unknown lower-cache response")
	}
	p := s.Parents[f.ParentID]
	if p.Remaining == 1 && !c.Ports.Top.CanSend() {
		return false
	}
	switch r := rsp.Payload.(type) {
	case memprotocol.DataReadyRsp:
		if p.Data == nil || len(r.Data) != f.Size {
			panic("invalid lower-cache read response")
		}
		copy(p.Data[f.Offset:], r.Data)
	case memprotocol.WriteDoneRsp:
		if p.Data != nil {
			panic("write response to a read")
		}
	default:
		panic("unexpected lower-cache response")
	}
	c.Ports.Bottom.RetrieveIncoming()
	c.TaskTracker().EndReqOut(f.SendTaskID)
	delete(s.Fragments, rsp.RspTo)
	p.Remaining--
	if p.Remaining > 0 {
		s.Parents[f.ParentID] = p
		return true
	}
	var payload any = memprotocol.WriteDoneRsp{}
	if p.Data != nil {
		payload = memprotocol.DataReadyRsp{Data: p.Data}
	}
	c.Ports.Top.Send(messaging.Msg{
		ID: c.NewID(), RspTo: f.ParentID, Src: c.Ports.Top.AsRemote(), Dst: p.Src,
		Payload: payload, TrafficBytes: 4 + len(p.Data),
	})
	c.TaskTracker().EndReqIn(p.RecvTaskID)
	delete(s.Parents, f.ParentID)
	return true
}
