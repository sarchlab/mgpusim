package cu

import (
	"math/bits"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
)

// Pair loads and stores need a single indivisible operation for an aligned
// device-scope word. Keep unaligned and other vector traffic on the normal
// path. Check every address before issuing the first lane.
func (cu *ComputeUnit) orderedGlobal(w *Wavefront) bool {
	if cu.comp.State.CoherentIssue.Remaining != 0 {
		return true
	}
	i := w.Inst()
	if i.FormatType != insts.FLAT || i.Segment != 2 {
		return false
	}
	if i.Opcode == 66 {
		return true
	}
	if cu.comp.Spec.CoherentScalar == "" || !i.SC1 || i.Opcode != 21 && i.Opcode != 29 {
		return false
	}
	for active := w.EXEC(); active != 0; active &= active - 1 {
		addr := defaultCoalescer{}.readFlatAddr(w.emulation(), i, bits.TrailingZeros64(active))
		if addr%8 != 0 {
			return false
		}
	}
	return true
}

// Hold the issuing wave until its last active lane has entered the ordered
// device-wide service. An early reply cannot retire the partially issued op.
func (cu *ComputeUnit) issueGlobalLane(w *Wavefront) bool {
	c := cu.comp
	s := &c.State.CoherentIssue
	if c.Spec.CoherentScalar == "" {
		panic("cu: global atomic requires the coherent memory path")
	}
	port := c.Ports.CoherentScalar[0]
	if s.Remaining == 0 {
		if w.EXEC() == 0 {
			cu.completeInstruction(w, w.InstID())
			return true
		}
		s.Remaining = w.EXEC()
		s.Inst = w.InstID()
		w.execution().OutstandingVectorMemAccess++
		w.execution().OutstandingScalarMemAccess++
	}
	if !port.CanSend() {
		return false
	}
	i := w.Inst()
	lane := bits.TrailingZeros64(s.Remaining)
	addr := defaultCoalescer{}.readFlatAddr(w.emulation(), i, lane)
	payload := scalaratomic.Request{PID: w.PID(), Address: addr}
	switch i.Opcode {
	case 66:
		payload.Op = scalaratomic.Add
		payload.Value = uint32(w.ReadOperand(i.Data, lane))
	case 21:
		payload.Op = scalaratomic.LoadPair
	case 29:
		payload.Op = scalaratomic.StorePair
		v := w.ReadOperand(i.Data, lane)
		payload.Value, payload.High = uint32(v), uint32(v>>32)
	}
	req := messaging.Msg{ID: c.NewID(), Src: port.AsRemote(), Dst: c.Spec.CoherentScalar, Payload: payload}
	c.State.Scalar = append(c.State.Scalar, ScalarAccessState{Req: req, WF: w.handle, Inst: s.Inst, VectorLane: lane + 1})
	cu.startRequest(req, c.State.InstTasks[s.Inst])
	port.Send(req)
	s.Remaining &= s.Remaining - 1
	if s.Remaining == 0 {
		s.Inst = 0
	}
	return true
}
