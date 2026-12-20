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

func TestGlobalAtomicScopeBeforeIssue(t *testing.T) {
	for _, window := range []int{0, 2} {
		for _, test := range []struct {
			opcode, encoding byte
			unified          bool
			reason           string
		}{
			{0x09, 0xdf, false, "SC1"},                     // Returning integer add.
			{0x34, 0xdd, true, "multi-member Unified GPU"}, // Posted float add.
			{0x04, 0xdf, false, "SC1"},                     // Compare and swap.
			{0x14, 0xdd, true, "multi-member Unified GPU"}, // Unsigned min.
			{0x09, 0xdd, false, ""},
			{0x54, 0xde, true, ""}, // SC1 load pair.
			{0x74, 0xde, true, ""}, // SC1 store pair.
		} {
			spec := DefaultSpec()
			spec.IsCDNA3, spec.CoherentScalar, spec.AtomicWindow = true, "Atomic.Top", window
			c := checkpointCU(t, spec)
			w := checkpointGroup(c).waves()[0]
			w.group().raw().MultiMemberUnifiedGPU = test.unified
			inst := lifecycleInstruction(t, c, []byte{0, 0x80, test.opcode, test.encoding, 2, 4, 0x7f, 8})
			w.setTestNextInst(inst)
			w.SetEXEC(1)
			c = roundTripCUState(t, c)
			w = c.wave(w.handle)
			if test.reason == "" {
				w.issueNext()
				if w.InstID() != inst.ID {
					t.Fatal("supported instruction did not issue")
				}
				continue
			}
			func() {
				defer func() {
					msg, _ := recover().(string)
					if !strings.Contains(msg, "unsupported system-scope GLOBAL atomic") || !strings.Contains(msg, test.reason) {
						t.Fatalf("window %d case %+v: got %q", window, test, msg)
					}
				}()
				w.issueNext()
			}()
			if _, sent := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing(); sent || w.InstID() != 0 ||
				w.execution().ToIssueID != inst.ID || w.execution().OutstandingVectorMemAccess != 0 ||
				w.execution().OutstandingScalarMemAccess != 0 || len(w.state().AtomicPackets) != 0 {
				t.Fatalf("unsupported atomic issued for %+v", test)
			}
		}
	}
}

func TestScalarAtomicPacketAcrossCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name     string
		encoding byte
		returns  bool
	}{
		{"returning", 0x33, true},
		{"posted", 0x32, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.IsCDNA3, spec.CoherentScalar, spec.AtomicWindow = true, "Atomic.Top", 2
			c := checkpointCU(t, spec)
			w := checkpointGroup(c).waves()[0]
			// s_atomic_dec s40, s[68:69], 0x24 with and without glc.
			dec := lifecycleInstruction(t, c, []byte{0x22, 0x0a, tc.encoding, 0xc2, 0x24, 0, 0, 0})
			w.setTestInst(dec)
			w.SetEXEC(0)
			w.WriteOperand(dec.Base, 0, 0x100001000)
			w.WriteOperand(dec.Data, 0, 3)
			c.beginInstruction(w, w.InstID())
			c.ScalarUnit.AcceptWave(w)
			c.ScalarUnit.Run()
			c.ScalarUnit.Run()
			req, ok := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing()
			packet, valid := req.Payload.(scalaratomic.WaveRequest)
			if !ok || !valid || packet.Op != scalaratomic.Decrement || packet.Mask != 1 || packet.Returns != tc.returns ||
				packet.Wave != w.UID || packet.PID != w.PID() || len(packet.Lanes) != 1 ||
				packet.Lanes[0] != (scalaratomic.Operand{Address: 0x100001024, Value: 3}) {
				t.Fatal("incorrect scalar atomic packet", req)
			}
			c = roundTripCUState(t, c)
			w = c.wave(w.handle)
			if w.execution().OutstandingScalarMemAccess != 1 || w.execution().OutstandingVectorMemAccess != 0 {
				t.Fatal("scalar decrements count only toward lgkmcnt")
			}
			rsp := scalaratomic.WaveResponse{}
			want := uint64(3)
			if tc.returns {
				rsp.Old = []uint32{2}
				want = 2
			}
			c.handleScalarDataLoadReturn(messaging.Msg{RspTo: req.ID, Payload: rsp})
			if w.execution().OutstandingScalarMemAccess != 0 || w.execution().OutstandingVectorMemAccess != 0 ||
				w.ReadOperand(dec.Data, 0) != want {
				t.Fatal("scalar decrement return or retirement")
			}
		})
	}
}
