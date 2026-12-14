package cdna3

import (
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
