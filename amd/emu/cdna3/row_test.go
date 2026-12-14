package cdna3

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestRowMovement(t *testing.T) {
	w := newMatrixWave()
	src := insts.NewVRegOperand(0, 9, 1)
	for i := range 64 {
		w.WriteOperand(src, i, uint64(i+1))
	}
	w.run(t, 0x7e1202fa, 0xff012809) // v9 <- rotate right by eight, in place
	for i := range 64 {
		if got := w.ReadOperand(src, i); got != uint64((i^8)+1) {
			t.Fatalf("rotate lane %d: %d", i, got)
		}
	}
	w.run(t, 0x7e1202fa, 0xff090809) // row_shl:8 bound_ctrl:1
	for i := range 64 {
		want := uint64(i + 1)
		if i&8 != 0 {
			want = 0
		}
		if got := w.ReadOperand(src, i); got != want {
			t.Fatalf("shift lane %d: %d", i, got)
		}
	}
	w.run(t, 0x28c0c0fa, 0xff091809) // v96 <- v9 row_shr:8 | v96
	w.run(t, 0x7e1202fa, 0xff015a60) // v9 <- v96 row_newbcast:10
	for i := range 64 {
		if got := w.ReadOperand(src, i); got != uint64(i&^15+3) {
			t.Fatalf("broadcast lane %d: %d", i, got)
		}
	}
}

func TestDSPermute(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		w.WriteOperand(insts.NewVRegOperand(0, 32, 1), lane, uint64((lane+1)*4))
		w.WriteOperand(insts.NewVRegOperand(0, 25, 1), lane, uint64(lane+1))
	}
	w.run(t, 0xd87c0000, 0x18001920)
	for lane := range 64 {
		if got := w.ReadOperand(w.current.Dst, lane); got != uint64((lane+63)%64+1) {
			t.Fatalf("permute lane %d: %d", lane, got)
		}
	}
}

func TestWriteLaneIgnoresExec(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	w.run(t, 0xd28a0001, 0x00016ebc) // v_writelane_b32 v1, 60, 55
	if w.VRegValue(55, 1) != 60 || w.VRegValue(0, 1) != 0 || w.EXEC() != 1 {
		t.Fatal("incorrect writelane or mask")
	}
}
