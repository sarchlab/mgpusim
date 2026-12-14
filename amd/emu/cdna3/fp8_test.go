package cdna3

import (
	"errors"
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestPackFP8(t *testing.T) {
	for i := range 256 {
		if got := float32ToFP8(fp8ToFloat32(byte(i))); got != byte(i) {
			t.Fatalf("round trip: %x -> %x", i, got)
		}
	}
	for _, c := range []struct {
		x    float32
		want byte
	}{
		{0x1p-11, 0}, {-0x1p-11, 0}, {-0x1p-10, 0x81}, {7.5 / 1024, 8},
		{1.0625, 0x40}, {1.1875, 0x42}, {1.9375, 0x48}, {247, 0x7f}, {-248, 0x80}, {float32(math.Inf(1)), 0x80},
	} {
		if got := float32ToFP8(c.x); got != c.want {
			t.Fatalf("convert %g: %x want %x", c.x, got, c.want)
		}
	}
	w := newMatrixWave()
	w.SetEXEC(1)
	w.WriteOperand(insts.NewVRegOperand(0, 1, 1), 0, f32bits(1))
	w.WriteOperand(insts.NewVRegOperand(0, 2, 1), 0, f32bits(-240))
	for lane := range 2 {
		w.WriteOperand(insts.NewVRegOperand(0, 5, 1), lane, 0xdeadbeef)
	}
	w.run(t, 0xd2a20005, 0x00020501)
	if w.VRegValue(0, 5) != 0xdeadff40 || w.VRegValue(1, 5) != 0xdeadbeef {
		t.Fatal("low pair")
	}
	w.run(t, 0xd2a24005, 0x00020501)
	if w.VRegValue(0, 5) != 0xff40ff40 || w.VRegValue(1, 5) != 0xdeadbeef {
		t.Fatal("high pair")
	}
}

func TestModeFP8Overflow(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	w.SetSCC(1)
	for i, x := range []float32{248, float32(math.NaN())} {
		w.WriteOperand(insts.NewVRegOperand(1, 1, 1), i, f32bits(x))
		w.WriteOperand(insts.NewVRegOperand(2, 2, 1), i, f32bits(float32(math.Inf(-1))))
	}
	w.run(t, 0xba0005c1, 1)
	if w.Inst().ByteSize != 8 || w.Inst().Dst != nil || w.SCC() != 1 ||
		insts.NewInstPrinter(nil).Print(w.Inst()) != "s_setreg_imm32_b32 hwreg(HW_REG_MODE, 23, 1), 1" {
		t.Fatal("incorrect mode write")
	}
	w.run(t, 0xd2a20005, 0x00020501)
	if w.VRegValue(0, 5) != 0xff7f || w.VRegValue(1, 5) != 0xff80 {
		t.Fatal("expected finite clamp with NaN preserved")
	}
	w.run(t, 0xba0005c1, 0)
	w.run(t, 0xd2a20005, 0x00020501)
	if w.VRegValue(0, 5) != 0x8080 {
		t.Fatal("expected default FNUZ overflow after clearing MODE.FP16_OVFL")
	}
}

func TestModeWriteDecodeErrors(t *testing.T) {
	decoder := insts.NewDisassembler()
	decoder.IsCDNA3 = true
	for _, code := range [][]byte{
		{0xc2, 5, 0, 0xba, 1, 0, 0, 0}, // unsupported register
		{0xc1, 5, 0, 0xba, 2, 0, 0, 0}, // unsupported immediate
	} {
		var unsupported *insts.UnsupportedInstError
		if _, err := decoder.Decode(code[:4]); err == nil || errors.As(err, &unsupported) {
			t.Errorf("partial write %x must wait for the next word, got %v", code[:4], err)
		}
		if _, err := decoder.Decode(code); !errors.As(err, &unsupported) || unsupported.ByteSize != len(code) {
			t.Errorf("complete write %x must report an unsupported 8-byte instruction, got %v", code, err)
		}
	}
}

func TestQuantizedBufferStore(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	mem := primitiveStorage{1, 2, 3, 4}
	w.alu = NewALU(mem)
	w.WriteOperand(insts.NewSRegOperand(2, 2, 1), 0, 2)
	for i := range 3 {
		w.WriteOperand(insts.NewVRegOperand(0, 0, 1), i, uint64(i+1))
		w.WriteOperand(insts.NewVRegOperand(1, 1, 1), i, 0x12345678)
	}
	w.run(t, 0xe0601000, 0x80000100)
	if mem[0] != 1 || mem[1] != 0x78 || mem[2] != 3 || mem[3] != 4 {
		t.Fatalf("bad byte store or bounds: %x", mem)
	}
}
