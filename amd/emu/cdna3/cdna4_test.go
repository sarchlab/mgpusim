package cdna3

import (
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestGFX950VOP3(t *testing.T) {
	w := newMatrixWave()
	if _, err := w.decoder.Decode([]byte{7, 5, 0x33, 0xd2, 7, 0x13, 0x6e, 0x8a}); err == nil {
		t.Fatal("gfx942 accepted gfx950 bitop")
	}
	w.decoder.IsCDNA3 = false
	w.decoder.IsCDNA4 = true
	w.SetEXEC(1)
	write := func(reg int, x uint64) { w.WriteOperand(insts.NewVRegOperand(0, reg, 1), 0, x) }
	// Use the AES TTBL 0x6c, indexed by the three inputs in descending significance.
	write(7, 0xf0)
	write(9, 0xcc)
	write(27, 0xaa)
	w.run(t, 0xd2330507, 0x8c6e1307)
	if w.VRegValue(0, 7) != 0x6c {
		t.Fatalf("bitop %x", w.VRegValue(0, 7))
	}
	// Both values fall halfway between consecutive binary16 numbers.
	write(1, f32bits(1+1.0/2048))
	write(2, f32bits(1+3.0/2048))
	w.run(t, 0xd2670005, 0x00020501)
	if w.VRegValue(0, 5) != 0x3c023c00 || w.VRegValue(1, 5) != 0 {
		t.Fatalf("pack %x", w.VRegValue(0, 5))
	}
}

func TestGFX950LegacyMAD(t *testing.T) {
	w := newMatrixWave()
	w.decoder.IsCDNA3 = false
	w.decoder.IsCDNA4 = true
	w.SetEXEC(1)
	for reg, x := range map[int]uint64{1: 0xffff, 2: 2, 3: 7, 5: 0xabcdef01} {
		w.WriteOperand(insts.NewVRegOperand(0, reg, 1), 0, x)
	}
	w.run(t, 0xd1eb0005, 0x040e0501)
	if w.VRegValue(0, 5) != 5 {
		t.Fatalf("wrap %x", w.VRegValue(0, 5))
	}
	w.run(t, 0xd1ebc005, 0x040e0501)
	if w.VRegValue(0, 5) != 0xffff0005 {
		t.Fatalf("clamp %x", w.VRegValue(0, 5))
	}
}
func TestGFX950FrexpF64(t *testing.T) {
	w := newMatrixWave()
	w.decoder.IsCDNA3 = false
	w.decoder.IsCDNA4 = true
	w.SetEXEC(31)
	for lane, x := range []float64{-8, math.SmallestNonzeroFloat64, 0, math.Inf(1), math.NaN()} {
		w.WriteOperand(insts.NewVRegOperand(0, 2, 2), lane, math.Float64bits(x))
	}
	w.run(t, 0x7e0a6102, 0)
	for lane, want := range []int32{4, -1073, 0, 0, 0} {
		if got := int32(w.VRegValue(lane, 5)); got != want {
			t.Fatalf("lane %d exponent=%d want %d", lane, got, want)
		}
	}
}
