package cdna3

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestVOP3EqualityU64(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1<<63 | 3)
	w.WriteOperand(insts.NewSRegOperand(6, 6, 2), 0, 0x12345678deadbeef)
	for _, lane := range []int{0, 2, 63} {
		w.WriteOperand(insts.NewVRegOperand(2, 2, 2), lane, 0x12345678deadbeef)
	}
	w.WriteOperand(insts.NewVRegOperand(2, 2, 2), 1, 0xdeadbeef)
	w.run(t, 0xd0ea0000, 0x00020406) // v_cmp_eq_u64 s[0:1], s[6:7], v[2:3]
	if w.SRegValue(0) != 1 || w.SRegValue(1) != 1<<31 || w.EXEC() != 1<<63|3 {
		t.Fatal("expected both halves to match on active lanes 0 and 63")
	}
}

func TestAlignBitB32(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	for i, shift := range []uint64{32, 40, 8} {
		w.WriteOperand(insts.NewVRegOperand(8, 8, 1), i, 0x01234567)
		w.WriteOperand(insts.NewVRegOperand(10, 10, 1), i, 0x89abcdef)
		w.WriteOperand(insts.NewVRegOperand(15, 15, 1), i, shift)
	}
	w.run(t, 0xd1ce0011, 0x043e1508) // v_alignbit_b32 v17, v8, v10, v15
	if w.VRegValue(0, 17) != 0x89abcdef || w.VRegValue(1, 17) != 0x6789abcd || w.VRegValue(2, 17) != 0 {
		t.Fatal("expected funnel shift by the low five bits on active lanes")
	}
}

func TestGreedyIndexDPP(t *testing.T) {
	w := newMatrixWave()
	reg := insts.NewVRegOperand(0, 0, 1)
	for i := range 64 {
		w.WriteOperand(reg, i, uint64(i+2))
	}
	w.WriteOperand(reg, 2, 0xffffffff)
	w.run(t, 0x180000fa, 0xff091100) // v_min_i32_dpp v0, v0, v0 row_shr:1 bound_ctrl:1
	if w.VRegValue(0, 0) != 0 || w.VRegValue(1, 0) != 2 || w.VRegValue(3, 0) != 0xffffffff ||
		w.VRegValue(4, 0) != 5 || w.VRegValue(16, 0) != 0 {
		t.Fatal("signed row minimum must use the original sources and zero the out-of-bounds source")
	}
}

func TestConditionalMaskSignSelection(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	w.WriteOperand(insts.NewSRegOperand(0, 0, 2), 0, 2)
	for lane := range 3 {
		w.WriteOperand(insts.NewVRegOperand(7, 7, 1), lane, 0xbf000000)
		w.WriteOperand(insts.NewVRegOperand(12, 12, 1), lane, 0x3f800000)
	}
	// The RoPE cosine range reduction selects -v7 in odd quadrants.
	w.run(t, 0xd1000007, 0x20021907) // v_cndmask_b32_e64 v7, -v7, v12, s[0:1]
	if w.VRegValue(0, 7) != 0x3f000000 || w.VRegValue(1, 7) != 0x3f800000 || w.VRegValue(2, 7) != 0xbf000000 {
		t.Fatal("negate only the selected source on active lanes")
	}
}

func TestConditionalMaskAbsPreservesPayload(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	w.WriteOperand(insts.NewVRegOperand(7, 7, 1), 0, 0xff800123)
	w.run(t, 0xd1000107, 0x00021907) // v_cndmask_b32_e64 v7, |v7|, v12, s[0:1]
	if got := w.VRegValue(0, 7); got != 0x7f800123 {
		t.Fatalf("ABS altered the selected NaN payload: %#x", got)
	}
}

func TestMixedFMARoundsOnceToHalf(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	// (1 + 2^-11) * 1 + 2^-26 lies just above a binary16 midpoint.
	// A binary32 intermediate would lose the addend and round down to 1.
	w.WriteOperand(insts.NewVRegOperand(0, 15, 1), 0, f32bits(1+0x1p-11))
	w.WriteOperand(insts.NewVRegOperand(0, 3, 1), 0, f32bits(0x1p-26))
	w.WriteOperand(insts.NewVRegOperand(0, 2, 1), 0, 0xfacebeef)
	w.run(t, 0xd3a10002, 0x140de50f) // v_fma_mixlo_f16 v2, v15, 1.0, v3 op_sel_hi:[0,1,0]
	if got := w.VRegValue(0, 2); got != 0xface3c01 {
		t.Fatalf("mixlo: %#x", got)
	}
	w.run(t, 0xd3a20002, 0x140de50f)
	if got := w.VRegValue(0, 2); got != 0x3c013c01 {
		t.Fatalf("mixhi: %#x", got)
	}
}
