package cu

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestDirectLoadRestore(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.Log2VectorCachelineSize = 6
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 1}
	f := configuredTextureFixture(t, spec, false)
	cu := f.u.cu
	w := checkpointGroup(cu).waves()[0]
	w.group().state().LDS = bytes.Repeat([]byte{255}, 256)
	w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0x10, 0x51, 0xe0, 1, 0, 3, 0x80}))
	w.SetEXEC(7)
	cu.beginInstruction(w, w.InstID())
	w.execution().M0 = 16
	var desc [16]byte
	binary.LittleEndian.PutUint32(desc[:], 0x1000)
	binary.LittleEndian.PutUint32(desc[8:], 8)
	w.WriteOperandBytes(w.Inst().Base, 0, desc[:])
	for lane := range 3 {
		w.WriteOperand(w.Inst().Addr, lane, uint64(lane*4))
	}
	v0 := insts.NewVRegOperand(0, 0, 1)
	w.WriteOperand(v0, 0, 0xdeadbeef)
	f.u.AcceptWave(w)
	for cycle := range 8 {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.p.sent) != 1 || w.execution().OutstandingVectorMemAccess != 1 ||
		w.execution().OutstandingScalarMemAccess != 0 ||
		binary.LittleEndian.Uint32(w.group().state().LDS[16:]) != 0xffffffff {
		t.Fatal("wrong issue, counters or early LDS write")
	}
	w.execution().M0 = 64
	checkLDSRestore(t, f, w, spec)
}

func checkLDSRestore(t *testing.T, f *textureFixture, w *Wavefront, spec Spec) {
	t.Helper()
	cu := f.u.cu
	v0 := insts.NewVRegOperand(0, 0, 1)
	var saved bytes.Buffer
	if err := cu.comp.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next := configuredTextureFixture(t, spec, false)
	if err := next.u.cu.comp.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next.at(7)
	next.u.state().TA.BindClock(next.clock)
	next.u.state().TD.BindClock(next.clock)
	restored := next.u.cu.wave(w.handle)
	next.p.Deliver(next.reply(f.p.sent[0]))
	for cycle := 8; cycle < 20; cycle++ {
		next.at(cycle)
		next.u.Run()
	}
	lds := restored.group().state().LDS
	if binary.LittleEndian.Uint64(lds[16:]) != 0x0706050403020100 || binary.LittleEndian.Uint32(lds[24:]) != 0 ||
		binary.LittleEndian.Uint32(lds[64:]) != 0xffffffff || restored.ReadOperand(v0, 0) != 0xdeadbeef ||
		restored.execution().OutstandingVectorMemAccess != 0 || restored.execution().InFlightInsts != 0 {
		t.Fatalf("incorrect direct writeback or counters: %x", lds[:80])
	}
}
