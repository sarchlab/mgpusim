package cu

import (
	"math/bits"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
)

// The ordered service bypasses private caches. It serializes global atomics
// (regardless of SC1) and aligned SC1 pairs against each other. It does not
// snoop cached accesses to the same bytes, including retained L2 data.
func (cu *ComputeUnit) orderedCandidate(i *insts.Inst) bool {
	if i.FormatType != insts.FLAT || i.Segment != 2 {
		return false
	}
	return i.IsGlobalAtomic() ||
		cu.comp.Spec.CoherentScalar != "" && i.SC1 && (i.Opcode == 21 || i.Opcode == 29)
}

// Partial vmcnt waits assume completions in issue order. The coherent
// service and normal VMEM return independently, so drain the older path
// before issuing to the other one. Only this wave must wait.
func (cu *ComputeUnit) waitsForOrderedVector(w *Wavefront, next *insts.Inst) bool {
	return next.ExeUnit == insts.ExeUnitVMem && w.execution().OutstandingVectorMemAccess > 0 &&
		(w.state().CoherentIssue.Inst != 0 || cu.orderedCandidate(next))
}

// Pair loads and stores need a single indivisible operation for an aligned
// device-scope word. Keep unaligned and other vector traffic on the normal
// path. Check every address before issuing the first lane.
func (cu *ComputeUnit) orderedGlobal(w *Wavefront) bool {
	if w.state().CoherentIssue.Remaining != 0 {
		return true
	}
	i := w.Inst()
	if !cu.orderedCandidate(i) {
		return false
	}
	if i.IsGlobalAtomic() {
		return true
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
	s := &w.state().CoherentIssue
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
	lane := bits.TrailingZeros64(s.Remaining)
	addr := defaultCoalescer{}.readFlatAddr(w.emulation(), w.Inst(), lane)
	payload := globalLaneRequest(w, lane, addr)
	req := messaging.Msg{ID: c.NewID(), Src: port.AsRemote(), Dst: c.Spec.CoherentScalar, Payload: payload}
	c.State.Scalar = append(c.State.Scalar, ScalarAccessState{Req: req, WF: w.handle, Inst: s.Inst, VectorLane: lane + 1})
	cu.startRequest(req, c.State.InstTasks[s.Inst])
	port.Send(req)
	s.Remaining &= s.Remaining - 1

	return true
}

func globalLaneRequest(w *Wavefront, lane int, addr uint64) scalaratomic.Request {
	i := w.Inst()
	payload := scalaratomic.Request{PID: w.PID(), Address: addr}
	switch i.Opcode {
	case 65:
		v := w.ReadOperand(i.Data, lane)
		payload.Op, payload.Value, payload.High = scalaratomic.CompareSwap, uint32(v), uint32(v>>32)
	case 66:
		payload.Op, payload.Value = scalaratomic.Add, uint32(w.ReadOperand(i.Data, lane))
	case 69:
		payload.Op, payload.Value = scalaratomic.UnsignedMin, uint32(w.ReadOperand(i.Data, lane))
	case 77:
		payload.Op, payload.Value = scalaratomic.AddF32, uint32(w.ReadOperand(i.Data, lane))
	case 21:
		payload.Op = scalaratomic.LoadPair
	case 29:
		payload.Op = scalaratomic.StorePair
		v := w.ReadOperand(i.Data, lane)
		payload.Value, payload.High = uint32(v), uint32(v>>32)
	}
	return payload
}
