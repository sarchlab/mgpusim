package cu

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func newIndexedLoadWave(t *testing.T, records uint32) (*ComputeUnit, *Wavefront, *VectorMemoryUnit) {
	t.Helper()
	cu := newTestComputeUnit("CU", nil)
	unit := NewVectorMemoryUnit(cu, defaultCoalescer{ids: &testIDs, log2CacheLineSize: 6})
	cu.ToVectorMem = newFakePort("CU.VectorMem")
	w := newTestWave()
	regs := newMockRegFileAccessor()
	setTestAccessor(w, regs)
	decoder := insts.NewDisassembler()
	decoder.IsCDNA3 = true
	inst, err := decoder.Decode([]byte{0, 0x20, 0x50, 0xe0, 1, 3, 3, 0x80})
	if err != nil {
		t.Fatal(err)
	}
	w.setTestInst(testInst(testIDs.NewID(), inst))
	registerTestWave(cu, w)
	// Lane 3 stays masked. Lanes 0 and 2 can read different cache lines.
	w.SetEXEC(7)
	descriptor := make([]byte, 16)
	binary.LittleEndian.PutUint32(descriptor, 0x1000)
	binary.LittleEndian.PutUint32(descriptor[4:], 64<<16)
	binary.LittleEndian.PutUint32(descriptor[8:], records)
	regs.setRegValue(inst.Base.Register, 4, 0, w.execution().SRegOffset, descriptor)
	for lane, idx := range []uint64{0, 2, 1, 2} {
		w.WriteOperand(inst.Addr, lane, idx)
		w.WriteOperand(inst.Dst, lane, 0xdeadbeef)
	}
	return cu, w, unit
}

func TestIndexedBufferLoadCompletion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		records uint32
	}{{"partial", 2}, {"all_out_of_range", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			cu, w, unit := newIndexedLoadWave(t, tc.records)
			inst := w.Inst()
			if tc.records != 0 {
				cu.InFlightVectorMemAccessLimit = 1
				if unit.executeVectorLoad(w) || w.ReadOperand(inst.Dst, 1) != 0xdeadbeef {
					t.Fatal("retry wrote a destination")
				}
				cu.InFlightVectorMemAccessLimit = 2
			}
			if !unit.executeVectorLoad(w) {
				t.Fatal("load failed admission")
			}
			if w.execution().OutstandingScalarMemAccess != 0 {
				t.Fatal("MUBUF load incremented LGKMCNT")
			}
			pending := len(cu.comp.State.Vector)
			if pending != int(tc.records) || w.ReadOperand(inst.Dst, 1) != 0 {
				t.Fatalf("pending %d, OOB lane %x", pending, w.ReadOperand(inst.Dst, 1))
			}
			drainIndexedLoad(t, cu, w, pending)
			want := [4]uint64{0, 0, 0, 0xdeadbeef}
			if tc.records != 0 {
				want[0], want[2] = 0x1000, 0x1040
			}
			for lane, value := range want {
				if got := w.ReadOperand(inst.Dst, lane); got != value {
					t.Errorf("lane %d = %#x, want %#x", lane, got, value)
				}
			}
		})
	}
}

func drainIndexedLoad(t *testing.T, cu *ComputeUnit, w *Wavefront, pending int) {
	t.Helper()
	for pending > 0 {
		if w.execution().OutstandingVectorMemAccess != 1 {
			t.Fatal("VMCNT released before final response")
		}
		// Return the last emitted cache-line first.
		request := cu.comp.State.Vector[pending-1].Read
		data := make([]byte, 64)
		binary.LittleEndian.PutUint32(data, uint32(request.Payload.(memprotocol.ReadReq).Address))
		cu.handleVectorDataLoadReturn(messaging.Msg{RspTo: request.ID, Payload: memprotocol.DataReadyRsp{Data: data}})
		pending--
	}
	if w.execution().OutstandingVectorMemAccess != 0 || w.execution().OutstandingScalarMemAccess != 0 {
		t.Fatal("load counters did not drain")
	}
}
