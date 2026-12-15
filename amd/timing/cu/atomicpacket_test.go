package cu

import (
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
)

func TestMaskedWavePacketReturns(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar, spec.AtomicWindow = true, "Atomic.Top", 2
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	inst := lifecycleInstruction(t, c, []byte{0, 0x80, 9, 0xdd, 2, 3, 12, 2})
	w.setTestInst(inst)
	w.SetEXEC(5)
	w.WriteOperand(inst.Dst, 1, 99)
	w.WriteOperand(inst.Data, 0, 7)
	w.WriteOperand(inst.Data, 2, 8)
	c.beginInstruction(w, w.InstID())
	if !c.issueGlobalLane(w) {
		t.Fatal("did not issue")
	}
	m, ok := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing()
	if !ok {
		t.Fatal("no packet")
	}
	r := m.Payload.(scalaratomic.WaveRequest)
	if r.Mask != 5 || !r.Returns || len(r.Lanes) != 2 || r.Lanes[0].Value != 7 || r.Lanes[1].Value != 8 {
		t.Fatal(r)
	}
	c = roundTripCUState(t, c)
	w = c.wave(w.handle)
	c.handleScalarDataLoadReturn(messaging.Msg{RspTo: m.ID, Payload: scalaratomic.WaveResponse{Old: []uint32{12, 19}}})
	if w.ReadOperand(inst.Dst, 0) != 12 || w.ReadOperand(inst.Dst, 1) != 99 ||
		w.ReadOperand(inst.Dst, 2) != 19 || w.execution().OutstandingVectorMemAccess != 0 {
		t.Fatal("invalid old-value writeback")
	}
}

func TestPostedPacketsRetireInOrder(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar, spec.AtomicWindow = true, "Atomic.Top", 2
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	w.SetEXEC(1)
	var ids [2]uint64
	for i := range ids {
		op := lifecycleInstruction(t, c, []byte{0, 0x80, 8, 0xdd, 2, 3, 12, 0})
		if c.waitsForOrderedVector(w, op.Inst) {
			t.Fatal("serialized posted requests")
		}
		w.setTestInst(op)
		c.beginInstruction(w, w.InstID())
		if !c.issueGlobalLane(w) {
			t.Fatal("no packet")
		}
		m, _ := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing()
		ids[i] = m.ID
	}
	if !c.waitsForOrderedVector(w, w.Inst()) {
		t.Fatal("exceeded window")
	}
	c.handleScalarDataLoadReturn(messaging.Msg{RspTo: ids[1], Payload: scalaratomic.WaveResponse{}})
	if w.execution().OutstandingVectorMemAccess != 2 {
		t.Fatal("partial wait released out of order")
	}
	c.handleScalarDataLoadReturn(messaging.Msg{RspTo: ids[0], Payload: scalaratomic.WaveResponse{}})
	if w.execution().OutstandingVectorMemAccess != 0 || w.execution().OutstandingScalarMemAccess != 0 {
		t.Fatal("counter leak")
	}
}
