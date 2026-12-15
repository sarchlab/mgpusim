package cu

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestAccumulatorScoreboard(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.RegisterScoreboard = true, true
	cu, _ := checkpointCUAndSimulation(t, false, spec)
	wave := checkpointGroup(cu).waves()[0]
	wave.codeObject().Meta.ComputePgmRsrc3 = 11
	wave.codeObject().Meta.WIVgprCount = 56
	s := wave.scoreboard()
	s.MarkBusy(&insts.Inst{InstType: &insts.InstType{}, Dst: insts.NewVRegOperand(0, 0, 1)}, 4)
	cu.WfDispatcher.DispatchWf(wave, protocol.WfDispatchLocation{})
	if s.AnyBusy() || s.AccumulatorOffset != 48 {
		t.Fatalf("dispatch left busy=%t offset=%d", s.AnyBusy(), s.AccumulatorOffset)
	}
	inst, err := cu.Decoder.Decode([]byte{0, 0x80, 0xcd, 0xd3, 0xe, 0xd, 2, 4})
	if err != nil {
		t.Fatal(err)
	}
	s.MarkBusy(inst, 4)
	if !s.HasHazard(inst) {
		t.Fatal("dependent MFMA did not stall")
	}
	for j := range 4 {
		read := &insts.Inst{Src0: insts.NewVRegOperand(0, j, 1)}
		if s.HasHazard(read) || s.VGPRBusyUntil[48+j] != 4 {
			t.Fatalf("a%d aliased v%d", j, j)
		}
		read.Src0.Accumulator = true
		if !s.HasHazard(read) {
			t.Fatalf("a%d was not busy", j)
		}
	}
}

func TestMatrixCoreCycles(t *testing.T) {
	cu := newTestComputeUnit("CU", nil)
	for name, cycles := range map[string]int{
		"v_mfma_f32_16x16x16_f16":     16,
		"v_mfma_f32_16x16x16_bf16":    16,
		"v_mfma_f32_16x16x32_fp8_fp8": 16,
		"v_mfma_f32_32x32x8_f16":      32,
		"v_mfma_f32_32x32x8_bf16":     32,
		"v_mfma_f32_32x32x16_fp8_fp8": 32,
		"v_mfma_f32_16x16x4_f32":      32,
		"v_mfma_f64_16x16x4_f64":      32,
		"v_mfma_f32_32x32x2_f32":      64,
		"v_fma_f32":                   0,
	} {
		inst := insts.NewInst()
		inst.InstName = name
		cu.comp.Spec.MatrixCoreTiming = false
		if got := cu.matrixCoreCycles(inst); got != 0 {
			t.Fatalf("%s occupies a disabled matrix core for %d cycles", name, got)
		}
		cu.comp.Spec.MatrixCoreTiming = true
		if got := cu.matrixCoreCycles(inst); got != cycles {
			t.Fatalf("%s: %d cycles, want %d", name, got, cycles)
		}
	}
}

func TestTextureBufferOffen(t *testing.T) {
	for _, tc := range []struct {
		code    byte
		partial uint32
		want    []uint32
	}{
		{0x80, 0x88, []uint32{0x7c}},
		{0x84, 0x880000, []uint32{0x7c0000}},
		{0x54, 0x8b8a8988, []uint32{0x7f7e7d7c, 0x83828180}},
		{0x90, 0x8988, []uint32{0x7d7c}},
		{0x94, 0x89880000, []uint32{0x7d7c0000}},
		{0x5c, 0x8b8a8988, []uint32{0x7f7e7d7c, 0x83828180, 0x87868584, 0x8b8a8988}},
	} {
		spec := DefaultSpec()
		spec.IsCDNA3 = true
		spec.Log2VectorCachelineSize = 7
		spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 1}
		f := configuredTextureFixture(t, spec, false)
		cu := f.u.cu
		w := checkpointGroup(cu).waves()[0]
		w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0x10, tc.code, 0xe0, 1, 4, 3, 0x80}))
		w.SetEXEC(7)
		cu.beginInstruction(w, w.InstID())
		inst := w.Inst()
		var desc [16]byte
		binary.LittleEndian.PutUint32(desc[:], 0x1000)
		binary.LittleEndian.PutUint32(desc[8:], 140)
		w.WriteOperandBytes(inst.Base, 0, desc[:])
		for lane := range 4 {
			// Lane 2 has only one dword left in the resource.
			w.WriteOperand(inst.Addr, lane, []uint64{124, 140, 136, 156}[lane])
			for j := range tc.want {
				w.WriteOperand(insts.NewVRegOperand(0, 4+j, 1), lane, 0xdeadbeef)
			}
		}
		f.u.AcceptWave(w)
		replied := 0
		for cycle := range 32 {
			f.at(cycle)
			f.u.Run()
			for _, req := range f.p.sent[replied:] {
				f.p.Deliver(f.reply(req))
				replied++
			}
		}
		for j, value := range tc.want {
			var partial uint32
			if j == 0 {
				partial = tc.partial
			}
			for lane, want := range []uint32{value, 0, partial, 0xdeadbeef} {
				if got := w.ReadOperand(insts.NewVRegOperand(0, 4+j, 1), lane); got != uint64(want) {
					t.Fatalf("opcode byte %#x lane %d word %d: %#x want %#x", tc.code, lane, j, got, want)
				}
			}
		}
	}
}

func TestBufferStoreOffen(t *testing.T) {
	for _, opcode := range []byte{0x60, 0x68} {
		testBufferStoreOffen(t, opcode)
	}
}

func testBufferStoreOffen(t *testing.T, opcode byte) {
	t.Helper()
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 1}
	f := configuredTextureFixture(t, spec, false)
	cu := f.u.cu
	w := checkpointGroup(cu).waves()[0]
	w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0x10, opcode, 0xe0, 1, 4, 3, 0x80}))
	w.SetEXEC(3)
	var desc [16]byte
	binary.LittleEndian.PutUint32(desc[:], 0x1000)
	binary.LittleEndian.PutUint32(desc[8:], 4)
	w.WriteOperandBytes(w.Inst().Base, 0, desc[:])
	for lane := range 2 {
		w.WriteOperand(w.Inst().Addr, lane, uint64(2+2*lane))
		w.WriteOperand(w.Inst().Data, lane, 0xdeadbeef)
	}
	batches := f.u.plan(w)
	legacy := f.u.addresses.generateWriteReqs(w.emulation())
	if len(batches) != 1 || len(batches[0].Members) != 1 || len(legacy) != 1 {
		t.Fatal("unexpected store requests")
	}
	for _, payload := range []any{batches[0].Members[0].Message.Payload, legacy[0].Payload} {
		req := payload.(memprotocol.WriteReq)
		if req.Address != 0x1000 || req.Data[2] != 0xef || opcode == 0x68 && req.Data[3] != 0xbe {
			t.Fatal("wrong store contents")
		}
		for j, dirty := range req.DirtyMask {
			if dirty != (j == 2 || opcode == 0x68 && j == 3) {
				t.Fatalf("unexpected mask bit %d", j)
			}
		}
	}
}

func TestAccumulatorAcrossPhysicalBoundary(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.RegisterScoreboard = true, true
	cu, _ := checkpointCUAndSimulation(t, false, spec)
	w := checkpointGroup(cu).waves()[0]
	w.codeObject().Meta.ComputePgmRsrc3 = 62
	w.codeObject().Meta.WIVgprCount = 272
	cu.WfDispatcher.DispatchWf(w, protocol.WfDispatchLocation{})
	d, err := cu.Decoder.Decode([]byte{0, 0x80, 0xcc, 0xd3, 0xe, 0xd, 2, 4})
	if err != nil {
		t.Fatal(err)
	}
	w.scoreboard().MarkBusy(d, 4)
	v := insts.NewVRegOperand(0, 15, 1)
	a := insts.NewVRegOperand(0, 15, 1)
	a.Accumulator = true
	w.WriteOperand(a, 0, 123)
	if w.ReadOperand(v, 0) != 0 || w.ReadOperand(a, 0) != 123 || !w.scoreboard().HasHazard(&insts.Inst{Src0: a}) {
		t.Fatal("missing or aliased physical word 267")
	}
}

func TestGlobalLoadAccumulator(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.Log2VectorCachelineSize = 6
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 4}
	f := configuredTextureFixture(t, spec, false)
	cu := f.u.cu
	w := checkpointGroup(cu).waves()[0]
	w.codeObject().Meta.ComputePgmRsrc3 = 63
	w.codeObject().Meta.WIVgprCount = 512
	w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0x80, 0x5c, 0xdc, 0x26, 0, 0xff, 0xfc}))
	w.SetEXEC(1)
	cu.beginInstruction(w, w.InstID())
	w.WriteOperand(w.Inst().Addr, 0, 0x1000)
	v := insts.NewVRegOperand(0, 255, 1)
	w.WriteOperand(v, 0, 0xdeadbeef)
	f.u.AcceptWave(w)
	for cycle := range 16 {
		f.at(cycle)
		f.u.Run()
		if cycle == 7 {
			if len(f.p.sent) != 1 {
				t.Fatalf("unexpected transaction count %d", len(f.p.sent))
			}
			f.p.Deliver(f.reply(f.p.sent[0]))
		}
	}
	a := insts.NewVRegOperand(0, 255, 1)
	a.Accumulator = true
	if w.ReadOperand(a, 0) != 0x0f0e0d0c || w.ReadOperand(v, 0) != 0xdeadbeef {
		t.Fatalf("wrong destination a255=%x v255=%x", w.ReadOperand(a, 0), w.ReadOperand(v, 0))
	}
}
