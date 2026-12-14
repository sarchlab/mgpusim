package cdna3

import (
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// These gfx942 encodings come from AITER's RMSNorm load and store paths.
func TestSDWASelectUpperWord(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	w.SetVCC(1)
	for lane := range 3 {
		w.WriteOperand(insts.NewVRegOperand(0, 8, 1), lane, 0x12345678)
		w.WriteOperand(insts.NewVRegOperand(0, 17, 1), lane, 16)
		w.WriteOperand(insts.NewVRegOperand(0, 10, 1), lane, 0x7fff)
		w.WriteOperand(insts.NewVRegOperand(0, 11, 1), lane, 0x3f018888)
	}
	// v_lshlrev_b32_sdwa v5, v17, v8 src1_sel:WORD_1
	w.run(t, 0x240a10f9, 0x05060611)
	if w.VRegValue(0, 5) != 0x12340000 || w.VRegValue(2, 5) != 0 {
		t.Fatal("upper word or EXEC ignored")
	}
	// v_cndmask_b32_sdwa v10, v10, v11, vcc src1_sel:WORD_1
	w.run(t, 0x001416f9, 0x0506060a)
	if w.VRegValue(0, 10) != 0x3f01 || w.VRegValue(1, 10) != 0x7fff || w.VRegValue(2, 10) != 0x7fff {
		t.Fatal("wrong SDWA word, mask or EXEC")
	}
}

func TestMixedInlineFloat(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	w.WriteOperand(insts.NewVRegOperand(0, 15, 1), 0, 0x4000)
	w.WriteOperand(insts.NewVRegOperand(0, 3, 1), 0, 0x3800)
	// v_fma_mix_f32 v2, v15, 1.0, v3 op_sel_hi:[1,1,1]
	w.run(t, 0xd3a04002, 0x1c0de50f)
	if w.VRegValue(0, 2) != math.Float32bits(2.5) {
		t.Fatal("inline fp16 constant read as binary32 bits")
	}
}

func TestGlobalStoreShort(t *testing.T) {
	w := newMatrixWave()
	mem := halfwordMemory{1, 2, 3, 4, 5, 6, 7, 8}
	w.alu = NewALU(&mem)
	w.SetEXEC(1)
	w.WriteOperand(insts.NewVRegOperand(0, 6, 2), 0, 2)
	w.WriteOperand(insts.NewVRegOperand(0, 10, 1), 0, 0x44332211)
	// global_store_short v[6:7], v10, off
	w.run(t, 0xdc688000, 0x007f0a06)
	if mem != (halfwordMemory{1, 2, 0x11, 0x22, 5, 6, 7, 8}) {
		t.Fatalf("incorrect short store %x", mem)
	}
}
