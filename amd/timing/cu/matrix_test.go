package cu

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestAccumulatorScoreboard(t *testing.T) {
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	inst, err := d.Decode([]byte{0, 0x80, 0xcd, 0xd3, 0xe, 0xd, 2, 4})
	if err != nil {
		t.Fatal(err)
	}
	s := Scoreboard{AccumulatorOffset: 48}
	s.MarkBusy(inst, 4)
	if !s.HasHazard(inst) || s.VGPRBusyUntil[51] != 4 || s.VGPRBusyUntil[0] != 0 {
		t.Fatal("AGPR dependencies alias VGPRs")
	}
}

func TestTextureBufferOffen(t *testing.T) {
	for _, tc := range []struct {
		code byte
		want []uint32
	}{
		{0x90, []uint32{0x7d7c}},
		{0x94, []uint32{0x7d7c0000}},
		{0x5c, []uint32{0x7f7e7d7c, 0x83828180, 0x87868584, 0x8b8a8988}},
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
			w.WriteOperand(inst.Addr, lane, uint64(124+lane*16))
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
			for lane, want := range []uint32{value, 0, 0, 0xdeadbeef} {
				if got := w.ReadOperand(insts.NewVRegOperand(0, 4+j, 1), lane); got != uint64(want) {
					t.Fatalf("opcode byte %#x lane %d word %d: %#x want %#x", tc.code, lane, j, got, want)
				}
			}
		}
	}
}
