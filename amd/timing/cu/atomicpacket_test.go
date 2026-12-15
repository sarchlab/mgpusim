package cu

import (
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
)

func TestOrdinaryReadsAndWritesPublishOverlappingSectors(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar, spec.AtomicWindow = true, "Atomic.Top", 2
	c := checkpointCU(t, spec)
	d := c.comp.Resources.AtomicDirectory
	if err := d.LoadCheckpoint(strings.NewReader(`{"1":{"64":0}}`)); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []messaging.Msg{
		{Payload: memprotocol.ReadReq{PID: 2, Address: 64, AccessByteSize: 4}},
		{Payload: memprotocol.ReadReq{PID: 1, Address: 60, AccessByteSize: 4}},
		{Payload: memprotocol.WriteReq{PID: 1, Address: 128, Data: make([]byte, 4)}},
	} {
		if c.waitForPublication(msg) {
			t.Fatal("unrelated line stalled")
		}
	}
	for _, msg := range []messaging.Msg{
		{Payload: memprotocol.ReadReq{PID: 1, Address: 60, AccessByteSize: 8}},
		{Payload: memprotocol.WriteReq{PID: 1, Address: 80, Data: make([]byte, 4)}},
	} {
		if !c.waitForPublication(msg) || !c.waitForPublication(msg) {
			t.Fatal("conflicting access did not stall")
		}
		port := c.comp.Ports.CoherentScalar[0]
		publish, ok := port.RetrieveOutgoing()
		if !ok || publish.Payload != (scalaratomic.Publish{}) {
			t.Fatal("missing publish")
		}
		if _, ok := port.RetrieveOutgoing(); ok {
			t.Fatal("repeated publish")
		}
		c.handleScalarDataLoadReturn(messaging.Msg{RspTo: publish.ID, Payload: scalaratomic.Response{}})
	}
	if err := d.LoadCheckpoint(strings.NewReader("{}")); err != nil {
		t.Fatal(err)
	}
	if c.waitForPublication(messaging.Msg{Payload: memprotocol.ReadReq{PID: 1, Address: 64, AccessByteSize: 4}}) {
		t.Fatal("lost acknowledgment")
	}
}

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
