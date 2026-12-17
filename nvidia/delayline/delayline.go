// Package delayline provides a fixed-latency link in front of a memory
// component.
//
// A cache's BankLatency is also how long the cache keeps the accessed line
// locked, so a long BankLatency serializes accesses to the same line: a second
// write to a line waits for the first one's full latency. On a real GPU most of
// the L2 hit latency is the trip through the on-chip network, which does not
// hold the line. A delay line in front of a bank models that trip: requests
// reach the bank Latency cycles after they enter the line, in order, while the
// bank's own latency (and lock time) stays short. Responses pass straight
// back.
package delayline

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// Spec configures a delay line.
type Spec struct {
	Freq timing.Freq `json:"freq"`
	// Latency is the number of cycles from a request entering Top to it
	// being sent to Bottom.
	Latency int `json:"latency"`
	// Width is the most messages moved per cycle in each direction.
	Width int `json:"width"`
	// Bottom is the port of the component behind the line.
	Bottom messaging.RemotePort `json:"bottom"`
}

// DefaultSpec returns a 1 GHz line with no latency and width 16.
func DefaultSpec() Spec {
	return Spec{Freq: 1 * timing.GHz, Width: 16}
}

// Request is a memory request on its way through the line.
type Request struct {
	ID             uint64                `json:"id"`
	Src            messaging.RemotePort  `json:"src"`
	TrafficBytes   int                   `json:"traffic_bytes"`
	Write          bool                  `json:"write"`
	Address        uint64                `json:"address"`
	AccessByteSize uint64                `json:"access_byte_size"`
	Data           []byte                `json:"data"`
	DirtyMask      []bool                `json:"dirty_mask"`
	PID            vm.PID                `json:"pid"`
	Due            timing.VTimeInPicoSec `json:"due"`
}

// State holds the requests in flight, oldest first, and the requester of
// every request sent to Bottom that has not been answered yet.
type State struct {
	Pending []Request
	Return  map[uint64]messaging.RemotePort
}

// Resources is empty: a delay line shares nothing.
type Resources struct{}

// Ports are the requester side (Top) and the memory side (Bottom).
type Ports struct {
	Top    messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.responder"`
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
}

// Comp is a delay line component.
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]

// Middlewares holds the single middleware that moves the messages.
type Middlewares struct{ Line *line }

// Initialize creates the middleware.
func (m *Middlewares) Initialize(c *Comp) { m.Line = &line{c: c} }

type line struct{ c *Comp }

// Handle moves responses up, due requests down, and new requests in.
func (l *line) Handle(timing.Event) bool {
	progress := l.returnResponses()
	progress = l.sendDue() || progress
	progress = l.accept() || progress

	return progress
}

func (l *line) returnResponses() bool {
	c := l.c
	progress := false

	for range c.Spec.Width {
		msg, ok := c.Ports.Bottom.PeekIncoming()
		if !ok || !c.Ports.Top.CanSend() {
			break
		}

		src, found := c.State.Return[msg.RspTo]
		if !found {
			panic(fmt.Sprintf("delayline %s: response to unknown request %d", c.Name(), msg.RspTo))
		}

		delete(c.State.Return, msg.RspTo)
		msg.Src = c.Ports.Top.AsRemote()
		msg.Dst = src
		c.Ports.Top.Send(msg)
		c.Ports.Bottom.RetrieveIncoming()

		progress = true
	}

	return progress
}

func (l *line) sendDue() bool {
	c := l.c
	now := c.CurrentTime()
	progress := false

	for range c.Spec.Width {
		if len(c.State.Pending) == 0 || c.State.Pending[0].Due > now || !c.Ports.Bottom.CanSend() {
			break
		}

		r := c.State.Pending[0]
		msg := messaging.Msg{ID: r.ID, Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Bottom,
			TrafficBytes: r.TrafficBytes}

		if r.Write {
			msg.Payload = memprotocol.WriteReq{Address: r.Address, Data: r.Data, DirtyMask: r.DirtyMask, PID: r.PID}
		} else {
			msg.Payload = memprotocol.ReadReq{Address: r.Address, AccessByteSize: r.AccessByteSize, PID: r.PID}
		}

		if c.State.Return == nil {
			c.State.Return = map[uint64]messaging.RemotePort{}
		}

		c.State.Return[r.ID] = r.Src
		c.Ports.Bottom.Send(msg)
		c.State.Pending[0] = Request{}
		c.State.Pending = c.State.Pending[1:]

		progress = true
	}

	return progress
}

func (l *line) accept() bool {
	c := l.c
	progress := false

	for range c.Spec.Width {
		msg, ok := c.Ports.Top.PeekIncoming()
		if !ok {
			break
		}

		due := c.Spec.Freq.NCyclesLater(c.Spec.Latency, c.CurrentTime())
		r := Request{ID: msg.ID, Src: msg.Src, TrafficBytes: msg.TrafficBytes, Due: due}

		switch p := msg.Payload.(type) {
		case memprotocol.ReadReq:
			r.Address, r.AccessByteSize, r.PID = p.Address, p.AccessByteSize, p.PID
		case memprotocol.WriteReq:
			r.Write = true
			r.Address, r.Data, r.DirtyMask, r.PID = p.Address, p.Data, p.DirtyMask, p.PID
		default:
			panic(fmt.Sprintf("delayline %s: unsupported message %T", c.Name(), msg.Payload))
		}

		c.State.Pending = append(c.State.Pending, r)
		c.Ports.Top.RetrieveIncoming()
		c.TickAt(due)

		progress = true
	}

	return progress
}
