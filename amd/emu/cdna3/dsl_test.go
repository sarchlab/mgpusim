package cdna3

import (
	"encoding/binary"
	"math"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestHalfReductions(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	set := func(i int, bits uint64) { w.WriteOperand(insts.NewVRegOperand(i, i, 1), 0, bits) }
	set(2, 0xffff3c00)
	set(4, 0x3c00)
	w.run(t, 0x3e040504, 0) // v_add_f16 v2, v4, v2
	if w.VRegValue(0, 2) != 0x4000 {
		t.Fatal("half sum")
	}
	set(3, 0x7e00)
	w.run(t, 0x5a040503, 0) // v_max_f16 v2, v3, v2
	if w.VRegValue(0, 2) != 0x4000 {
		t.Fatal("maximum with NaN")
	}
	set(8, 0xc000)
	set(7, 0x4200)
	w.run(t, 0xd1f70002, 0x041e1102) // v_max3_f16 v2, v2, v8, v7
	if w.VRegValue(0, 2) != 0x4200 || w.VRegValue(1, 2) != 0 {
		t.Fatal("maximum of three")
	}
	set(6, 0x7c00)
	set(14, 0xfc00)
	set(15, 0x7c01)
	w.run(t, 0x7c4e0f06, 0) // v_cmp_o_f16 vcc, v6, v7
	if w.VCC() != 1 {
		t.Fatal("ordered comparison")
	}
	w.WriteOperand(insts.NewSRegOperand(2, 2, 2), 0, 7)
	w.run(t, 0xd0270002, 0x00021f0e) // v_cmp_o_f16 s[2:3], v14, v15
	if w.SRegValue(2) != 0 || w.VCC() != 1 {
		t.Fatal("unordered comparison")
	}
}

func TestGlobalAtomicAddF32(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(5)
	mem := make(primitiveStorage, 4)
	w.alu = NewALU(mem)
	for i := range 3 {
		w.WriteOperand(insts.NewVRegOperand(2, 2, 1), i, f32bits(float32(i)+0.5))
	}
	w.run(t, 0xdd358000, 0x037f0200)
	if w.VRegValue(2, 3) != math.Float32bits(0.5) || binary.LittleEndian.Uint32(mem) != math.Float32bits(3) {
		t.Fatal("wrong prior or final atomic value")
	}
	w.run(t, 0xdd348000, 0x007f0200)
	if w.Inst().Dst != nil || binary.LittleEndian.Uint32(mem) != math.Float32bits(6) {
		t.Fatal("non-returning atomic add")
	}
}

func TestFP8LargeTile(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		var a, b uint64
		for j := range 8 {
			k := lane/32*8 + j
			if k == lane%16 {
				a |= uint64(float32ToFP8(1)) << (8 * j)
			}
			b |= uint64(float32ToFP8(float32(k-lane%8))) << (8 * j)
		}
		w.WriteOperand(insts.NewVRegOperand(16, 16, 2), lane, a)
		w.WriteOperand(insts.NewVRegOperand(18, 18, 2), lane, b)
	}
	// v_mfma_f32_32x32x16_fp8_fp8 v[0:15], v[16:17], v[18:19], v[0:15]
	w.run(t, 0xd3f70000, 0x04022510)
	for lane := range 64 {
		for j := range 16 {
			row := lane/32*4 + j%4 + j/4*8
			want := float32(row%16 - lane%8)
			if got := math.Float32frombits(w.VRegValue(lane, j)); got != want {
				t.Fatalf("lane %d reg %d got %g want %g", lane, j, got, want)
			}
		}
	}
}

func TestDSLAccumulatorLDS(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	lds := make([]byte, 1024)
	w.alu.SetLDS(lds)
	set := func(i int, bits uint64) { w.WriteOperand(insts.NewVRegOperand(i, i, 2), 0, bits) }
	set(4, 0x1213141501020304)
	set(6, 0x8182838485868788)
	w.run(t, 0xd89e0100, 0x00060400) // ds_write2st64_b64 v0, v[4:5], v[6:7] offset1:1
	if binary.LittleEndian.Uint64(lds[512:]) != 0x8182838485868788 {
		t.Fatal("wrong ST64 stride")
	}
	set(8, 0xffffffff)
	w.run(t, 0xd8740200, 0x08000000) // ds_read_u8 v8, v0 offset:512
	if w.VRegValue(0, 8) != 0x88 {
		t.Fatal("unsigned byte extension")
	}
	w.run(t, 0xdbfe0000, 0) // ds_read_b128 a[0:3], v0
	first, _ := w.AccumulatorRange()
	if w.VRegValue(0, 0) != 0 || w.VRegValue(0, first) != 0x01020304 || w.VRegValue(0, first+1) != 0x12131415 {
		t.Fatal("AGPR load clobbered vector addressing")
	}
	w.run(t, 0x7e08a501, 0) // v_accvgpr_mov_b32 a4, a1
	if w.VRegValue(0, first+4) != 0x12131415 || w.VRegValue(0, 4) != 0x01020304 {
		t.Fatal("AGPR move")
	}
}

// Triton reduces a packed pair by first moving the high half via max(x,x).
func TestHalfReductionHighWord(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	w.WriteOperand(insts.NewVRegOperand(2, 2, 1), 0, 0x42003c00)
	w.run(t, 0x5a0a04f9, 0x05050602) // v_max_f16_sdwa v5, v2, v2 src0_sel:WORD_1 src1_sel:WORD_1
	if got := w.VRegValue(0, 5); got != 0x4200 {
		t.Fatalf("high half: got %#x, want 0x4200", got)
	}
}

func TestDSAccumulatorPairAndByte(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	lds := make([]byte, 1024)
	w.alu.SetLDS(lds)
	first, _ := w.AccumulatorRange()
	w.WriteOperand(insts.NewVRegOperand(first+2, first+2, 2), 0, 0x1234)
	w.WriteOperand(insts.NewVRegOperand(first+4, first+4, 2), 0, 0x5678)
	w.run(t, 0xda9e0100, 0x00040201) // ds_write2st64_b64 v1, a[2:3], a[4:5] offset1:1
	if binary.LittleEndian.Uint64(lds) != 0x1234 || binary.LittleEndian.Uint64(lds[512:]) != 0x5678 {
		t.Fatal("DS pair must use both accumulator sources")
	}
	w.run(t, 0xda740000, 0x00000001) // ds_read_u8 a0, v1
	if w.VRegValue(0, first) != 0x34 || w.VRegValue(0, 0) != 0 {
		t.Fatal("DS byte must target accumulator")
	}
}

func TestGlobalAtomicMinAndCompareSwap(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(5) // two lanes collide on the same word
	mem := make(primitiveStorage, 4)
	binary.LittleEndian.PutUint32(mem, 0xfffffffe)
	w.alu = NewALU(mem)
	data := insts.NewVRegOperand(4, 4, 1)
	w.WriteOperand(data, 0, 10)
	w.WriteOperand(data, 2, 20)
	w.run(t, 0xdd158000, 0x007f0402)
	if got := binary.LittleEndian.Uint32(mem); got != 10 || w.VRegValue(0, 0) != 0xfffffffe ||
		w.VRegValue(2, 0) != 10 || w.VRegValue(1, 0) != 0 {
		t.Fatal("unsigned min did not return the prior values to active lanes")
	}
	for _, lane := range []int{0, 2} {
		w.WriteOperand(insts.NewVRegOperand(4, 4, 2), lane, (10<<32)|42)
	}
	w.run(t, 0xdd058000, 0x007f0402)
	if binary.LittleEndian.Uint32(mem) != 42 || w.VRegValue(0, 0) != 10 || w.VRegValue(2, 0) != 42 {
		t.Fatal("compare-swap match or mismatch")
	}
	w.SetEXEC(1)
	w.run(t, 0xdd048000, 0x007f0402)
	if w.Inst().Dst != nil || w.VRegValue(0, 0) != 10 || binary.LittleEndian.Uint32(mem) != 42 {
		t.Fatal("non-returning mismatched compare-swap")
	}
}

func TestSC1AtomicFailsBeforeWriteback(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	mem := make(primitiveStorage, 4)
	w.alu = NewALU(mem)
	w.WriteOperand(insts.NewVRegOperand(2, 2, 1), 0, f32bits(3))
	w.WriteOperand(insts.NewVRegOperand(3, 3, 1), 0, 99)
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "unsupported system-scope GLOBAL atomic (SC1)") ||
			binary.LittleEndian.Uint32(mem) != 0 || w.VRegValue(0, 3) != 99 {
			t.Fatalf("diagnostic %q, memory %x, previous value %d", msg, mem, w.VRegValue(0, 3))
		}
	}()
	w.run(t, 0xdf358000, 0x037f0200)
}
