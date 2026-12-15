// Package scalaratomic orders coherent word accesses from all XCDs.
// The downstream address translator routes them to shared memory, bypassing
// the non-coherent scalar L1 and per-XCD L2 caches.
package scalaratomic

import (
	"encoding/binary"
	"math"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
)

type Operation uint8

// Requests may be checkpointed in flight. Append new operations to preserve existing values.
const (
	Load Operation = iota
	Store
	Decrement
	Add
	LoadPair
	StorePair
	AddF32
	CompareSwap // Value is the proposed value, High is the expected old dword.
	UnsignedMin
)

type Request struct {
	PID         vm.PID
	Address     uint64
	Op          Operation
	Value, High uint32
}

type Response struct{ Value, High uint32 }

func (r Request) width() uint64 {
	if r.Op == LoadPair || r.Op == StorePair {
		return 8
	}
	return 4
}

func (r Request) isAtomic() bool {
	switch r.Op {
	case Decrement, Add, AddF32, CompareSwap, UnsignedMin:
		return true
	}
	return false
}

func (r Request) conflicts(other Request) bool {
	if r.PID != other.PID {
		return false
	}
	mask := max(r.width(), other.width()) - 1
	return r.Address&^mask == other.Address&^mask
}

var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "requester", Sends: []any{Request{}}},
	messaging.RoleDef{Name: "responder", Sends: []any{Response{}}},
)

type Spec struct {
	Freq       timing.Freq          `json:"freq"`
	Memory     messaging.RemotePort `json:"memory"`
	MaxPending int                  `json:"max_pending"`
}

func DefaultSpec() Spec {
	return Spec{Freq: timing.GHz, MaxPending: 64}
}

type transaction struct {
	Request                Request
	ID, MemoryID           uint64
	ParentTask, MemoryTask uint64
	Source                 messaging.RemotePort
	Old, High              uint32
	Writing                bool
}

type State struct{ Pending []transaction }
type Resources struct{}
type Ports struct {
	Top    messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic.responder"`
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
}
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Middlewares struct{ Access *access }
type access struct{ c *Comp }

func (m *Middlewares) Initialize(c *Comp) {
	if c.Spec.Memory == "" || c.Spec.MaxPending < 1 {
		panic("scalaratomic: memory and positive queue depth required")
	}
	m.Access = &access{c}
}

func (a *access) Handle(timing.Event) bool { return a.Tick() }
func (a *access) Tick() bool {
	progress := a.respond()
	return a.issue() || progress
}

func (a *access) issue() bool {
	c := a.c
	msg, ok := c.Ports.Top.PeekIncoming()
	if !ok || len(c.State.Pending) >= c.Spec.MaxPending || !c.Ports.Bottom.CanSend() {
		return false
	}
	r := msg.Payload.(Request)
	if r.Address%r.width() != 0 || r.Op > UnsignedMin {
		panic("scalaratomic: invalid dword access")
	}
	// Keep a word locked through the write acknowledgement. Other words
	// can proceed concurrently. The key is a process virtual address.
	for _, t := range c.State.Pending {
		if t.Request.conflicts(r) {
			return false
		}
	}
	c.Ports.Top.RetrieveIncoming()
	t := transaction{Request: r, ID: msg.ID, Source: msg.Src, ParentTask: c.TaskTracker().StartReqIn(c, msg)}
	a.send(&t, r.Op == Store || r.Op == StorePair, r.Value)
	c.State.Pending = append(c.State.Pending, t)
	return true
}

func (a *access) send(t *transaction, write bool, value uint32) {
	c := a.c
	r := t.Request
	req := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Memory}
	if write {
		data := binary.LittleEndian.AppendUint32(nil, value)
		if r.Op == StorePair {
			data = binary.LittleEndian.AppendUint32(data, r.High)
		}
		req.Payload = memprotocol.WriteReq{PID: r.PID, Address: r.Address, Data: data}
	} else {
		req.Payload = memprotocol.ReadReq{PID: r.PID, Address: r.Address, AccessByteSize: r.width()}
	}
	t.Writing, t.MemoryID = write, req.ID
	t.MemoryTask = c.TaskTracker().StartReqOut(c, req, t.ParentTask)
	c.Ports.Bottom.Send(req)
}

func (a *access) respond() bool {
	c := a.c
	msg, ok := c.Ports.Bottom.PeekIncoming()
	if !ok {
		return false
	}
	i := slices.IndexFunc(c.State.Pending, func(t transaction) bool { return t.MemoryID == msg.RspTo })
	if i < 0 {
		panic("scalaratomic: unknown response")
	}
	t := &c.State.Pending[i]
	update := t.Request.isAtomic() && !t.Writing
	if update && !c.Ports.Bottom.CanSend() || !update && !c.Ports.Top.CanSend() {
		return false
	}
	c.Ports.Bottom.RetrieveIncoming()
	c.TaskTracker().EndReqOut(t.MemoryTask)
	if !t.Writing {
		data := msg.Payload.(memprotocol.DataReadyRsp).Data
		t.Old = binary.LittleEndian.Uint32(data)
		if t.Request.Op == LoadPair {
			t.High = binary.LittleEndian.Uint32(data[4:])
		}
	}
	if update {
		value := t.Request.Value
		switch t.Request.Op {
		case Add:
			value += t.Old
		case AddF32:
			value = math.Float32bits(math.Float32frombits(t.Old) + math.Float32frombits(value))
		case CompareSwap:
			if t.Old != t.Request.High {
				value = t.Old
			}
		case UnsignedMin:
			value = min(t.Old, value)
		case Decrement:
			if t.Old != 0 && t.Old <= value {
				value = t.Old - 1
			}
		}
		a.send(t, true, value)
		return true
	}
	c.Ports.Top.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.Top.AsRemote(), Dst: t.Source,
		RspTo: t.ID, Payload: Response{Value: t.Old, High: t.High}})
	c.TaskTracker().EndReqIn(t.ParentTask)
	c.State.Pending = slices.Delete(c.State.Pending, i, i+1)
	return true
}
