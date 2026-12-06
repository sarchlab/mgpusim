package cu

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
)

// NewTAOutputPort presents the last TA stage directly to the vector ROB link.
// The single outgoing slot holds the wire representation of that same batch.
// It provides no independent queue capacity: TA keeps its head until delivery.
// Incoming TD responses use their own ordinary buffer.
func NewTAOutputPort(s modeling.Simulation, responseCapacity int) messaging.Port {
	p := twowaybuffered.MakeBuilder().WithSimulation(s).WithSpec(twowaybuffered.Spec{
		IncomingCapacity: responseCapacity, OutgoingCapacity: 1,
	}).Build()
	return &taOutputPort{p}
}

type taOutputPort struct{ *twowaybuffered.Port }

// The direct connection calls this after the destination accepts the message,
// on its secondary tick. Releasing here also lets TA offer the next batch on
// the next CU tick without inserting a bubble.
func (p *taOutputPort) RetrieveOutgoing() (messaging.Msg, bool) {
	msg, ok := p.Port.RetrieveOutgoing()
	if _, flush := msg.Payload.(vectorbatch.FlushStoreMembers); ok && !flush {
		unit := MiddlewareOf(p.Owner().(*Comp)).VectorMemUnit.(*textureUnit)
		unit.releaseTA(msg.ID)
	}
	return msg, ok
}
