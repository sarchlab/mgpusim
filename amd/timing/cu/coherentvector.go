package cu

import (
	"math/bits"

	"github.com/sarchlab/akita/v5/mem/memprotocol"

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
	if next.ExeUnit == insts.ExeUnitVMem && len(w.state().AtomicPackets) != 0 {
		return !next.IsGlobalAtomic() || next.Dst != nil ||
			len(w.state().AtomicPackets) >= cu.comp.Spec.AtomicWindow || w.state().AtomicPackets[0].Returns
	}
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
	if c.Spec.AtomicWindow > 0 && w.Inst().IsGlobalAtomic() {
		return cu.issueAtomicPacket(w, port)
	}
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

// Atomic packets keep both wait counters until all older packets have
// retired, including when replies return from the service out of order.
type atomicPacket struct {
	Inst          uint64
	Done, Returns bool
}

func (cu *ComputeUnit) issueAtomicPacket(w *Wavefront, port messaging.Port) bool {
	if w.EXEC() == 0 {
		cu.completeInstruction(w, w.InstID())
		return true
	}
	if !port.CanSend() {
		return false
	}
	c := cu.comp
	r := scalaratomic.WaveRequest{Wave: w.UID, PID: w.PID(), Mask: w.EXEC(),
		Returns: w.Inst().Dst != nil, Lanes: make([]scalaratomic.Operand, 0, bits.OnesCount64(w.EXEC()))}
	for active := r.Mask; active != 0; active &= active - 1 {
		lane := bits.TrailingZeros64(active)
		addr := defaultCoalescer{}.readFlatAddr(w.emulation(), w.Inst(), lane)
		data := globalLaneRequest(w, lane, addr)
		r.Op = data.Op
		r.Lanes = append(r.Lanes, scalaratomic.Operand{Address: addr, Value: data.Value, High: data.High})
	}
	req := messaging.Msg{ID: c.NewID(), Src: port.AsRemote(), Dst: c.Spec.CoherentScalar, Payload: r}
	w.execution().OutstandingVectorMemAccess++
	w.execution().OutstandingScalarMemAccess++
	w.state().AtomicPackets = append(w.state().AtomicPackets, atomicPacket{Inst: w.InstID(), Returns: r.Returns})
	c.State.Scalar = append(c.State.Scalar, ScalarAccessState{Req: req, WF: w.handle, Inst: w.InstID()})
	cu.startRequest(req, c.State.InstTasks[w.InstID()])
	port.Send(req)
	return true
}

func (cu *ComputeUnit) retireAtomicPacket(w *Wavefront, info ScalarAccessState, reply scalaratomic.WaveResponse) {
	if i := cu.instruction(info.Inst); i.Dst != nil {
		active := info.Req.Payload.(scalaratomic.WaveRequest).Mask
		if bits.OnesCount64(active) != len(reply.Old) {
			panic("cu: incomplete atomic wave response")
		}
		for _, old := range reply.Old {
			w.WriteOperand(i.Dst, bits.TrailingZeros64(active), uint64(old))
			active &= active - 1
		}
	}
	s := w.state()
	for j, r := range s.AtomicPackets {
		if r.Inst == info.Inst {
			s.AtomicPackets[j].Done = true
			break
		}
	}
	for len(s.AtomicPackets) > 0 && s.AtomicPackets[0].Done {
		id := s.AtomicPackets[0].Inst
		s.AtomicPackets = s.AtomicPackets[1:]
		w.execution().OutstandingScalarMemAccess--
		w.execution().OutstandingVectorMemAccess--
		cu.markInstDataReturned(id, "vmem")
		cu.completeInstruction(w, id)
	}
}

// A cached request to a sector the atomic unit owns must first let the
// buffered updates through to shared memory. This does not invalidate
// older private-cache copies, just as for the scalar coherent path.
func (cu *ComputeUnit) waitForPublication(m messaging.Msg) bool {
	c := cu.comp
	d := c.Resources.AtomicDirectory
	if d == nil {
		return false
	}
	if c.State.AtomicPublish != 0 {
		return true
	}
	switch r := m.Payload.(type) {
	case memprotocol.ReadReq:
		if !d.Overlaps(r.PID, r.Address, r.AccessByteSize) {
			return false
		}
	case memprotocol.WriteReq:
		if !d.Overlaps(r.PID, r.Address, uint64(len(r.Data))) {
			return false
		}
	default:
		return false
	}
	port := c.Ports.CoherentScalar[0]
	if port.CanSend() {
		req := messaging.Msg{ID: c.NewID(), Src: port.AsRemote(), Dst: c.Spec.CoherentScalar, Payload: scalaratomic.Publish{}}
		c.State.AtomicPublish = req.ID
		cu.startRequest(req, 0)
		port.Send(req)
	}
	return true
}
