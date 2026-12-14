package cdna3

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestTokenRouting(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		w.WriteOperand(insts.NewVRegOperand(0, 4, 1), lane, uint64(lane+1))
	}
	w.run(t, 0xd87a401f, 0x05000004) // DS_SWIZZLE SWAP 16 within each half-wave
	for lane := range 64 {
		if got := w.VRegValue(lane, 5); got != uint32((lane^16)+1) {
			t.Fatal(lane, got)
		}
	}
	w.run(t, 0x7e0a02fa, 0xf5090404) // row_shl:4 with alternating banks
	for lane := range 64 {
		expected := lane + 5
		if lane&4 != 0 {
			expected = (lane ^ 16) + 1
		}
		if got := w.VRegValue(lane, 5); got != uint32(expected) {
			t.Fatal(lane, got)
		}
	}
	w.run(t, 0x7e0802fa, 0xff00b104) // in-place swap of adjacent lanes
	if w.VRegValue(0, 4) != 2 || w.VRegValue(1, 4) != 1 {
		t.Fatal("quad permute")
	}
	w.SetEXEC(1)
	w.run(t, 0xd2890004, 0x00017f04) // readlane ignores EXEC
	if w.current.Src2 != nil || w.current.SRC2Width != 0 {
		t.Fatal("readlane decoded a third input")
	}
	if w.SRegValue(4) != 63 {
		t.Fatal("readlane")
	}
	w.SetVCC(1 << 44)
	w.run(t, 0xbe84116a, 0)
	if w.SRegValue(4) != 44 {
		t.Fatal("scalar FF1")
	}
	w.run(t, 0x7e065d0e, 0)
	if w.VRegValue(0, 3) != 0xffffffff {
		t.Fatal("zero vector FFBL")
	}
}

func TestDPPArithmetic(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		w.WriteOperand(insts.NewVRegOperand(0, 4, 1), lane, f32bits(float32(64-lane)))
	}
	w.run(t, 0x160808fa, 0xff094204) // max with lane 15 or 47
	w.run(t, 0x160808fa, 0xff094304) // max with lane 31
	if w.VRegValue(63, 4) != uint32(f32bits(49)) {
		t.Fatal("cross-row max")
	}
	w.run(t, 0x020808fa, 0xff08b104)
	if w.VRegValue(0, 4) != uint32(f32bits(127)) {
		t.Fatal("quad add")
	}
	w.WriteOperand(insts.NewVRegOperand(0, 7, 1), 0, f32bits(-4.5))
	w.run(t, 0x7e1210f9, 0x00060107)
	if w.VRegValue(0, 9) != 0xfc00 {
		t.Fatal("byte conversion")
	}
}

func TestRoutingCompares(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	w.WriteOperand(insts.NewVRegOperand(0, 2, 2), 1, 1<<63)
	w.WriteOperand(insts.NewSRegOperand(0, 8, 2), 0, ^uint64(0))
	w.run(t, 0xd0e10002, 0x00020408)
	if w.SRegValue(2) != 1 {
		t.Fatal("signed comparison")
	}
	w.WriteOperand(insts.NewVRegOperand(0, 14, 2), 1, 1<<63)
	w.run(t, 0xd0ed0004, 0x00021c80)
	if w.SRegValue(4) != 2 {
		t.Fatal("nonzero high dword")
	}
	w.run(t, 0xd1110009, 0x0000109f)
	if w.VRegValue(0, 9) != 0xffffffff {
		t.Fatal("signed shift")
	}
}

func TestPreviousRowBroadcast(t *testing.T) {
	w := newMatrixWave()
	v := insts.NewVRegOperand(0, 4, 1)
	for lane := range 64 {
		w.WriteOperand(v, lane, uint64(lane+1))
	}
	w.run(t, 0x7e0802fa, 0xff014204) // v4 <- v4 row_bcast:15 bound_ctrl:0
	for lane := range 64 {
		want := uint32(lane / 16 * 16)
		if lane < 16 {
			want = uint32(lane + 1)
		}
		if got := w.VRegValue(lane, 4); got != want {
			t.Fatal(lane, got, want)
		}
	}
	w.SetEXEC(1 << 32)
	w.run(t, 0x7e0802fa, 0xff014204) // source 31 is inactive, preserve destination
	if w.VRegValue(32, 4) != 32 {
		t.Fatal("inactive source overwrote destination")
	}
	w.run(t, 0x7e0802fa, 0xff094204) // bound_ctrl:1 supplies zero
	if w.VRegValue(32, 4) != 0 {
		t.Fatal("inactive source did not yield zero")
	}
}

func TestSwizzleModes(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		w.WriteOperand(insts.NewVRegOperand(0, 4, 1), lane, uint64(lane+1))
	}
	w.run(t, 0xd87a801b, 0x04000004) // reverse each quad in place
	for lane := range 64 {
		if got := w.VRegValue(lane, 4); got != uint32((lane^3)+1) {
			t.Fatal(lane, got)
		}
	}
	for _, high := range []byte{0xc0, 0xdf, 0xe0, 0xff} {
		if _, err := w.decoder.Decode([]byte{0, high, 0x7a, 0xd8, 4, 0, 0, 4}); err == nil {
			t.Fatalf("accepted rotate/FFT offset %#x00", high)
		}
	}
}

func TestDPPBroadcastRowMask(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		w.WriteOperand(insts.NewVRegOperand(0, 0, 1), lane, uint64(lane+1))
	}
	// row_bcast:15 row_mask:0xa enables rows 1 and 3. Lanes in
	// disabled rows still supply values to active destinations.
	w.run(t, 0x7e0202fa, 0xaf014200)
	for lane := range 64 {
		want := [4]uint32{0, 16, 0, 48}[lane/16]
		if got := w.VRegValue(lane, 1); got != want {
			t.Fatal(lane, got, want)
		}
	}
}

func TestSigned64VOPC(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(7)
	w.WriteOperand(insts.NewVRegOperand(0, 2, 2), 0, 1<<63)
	w.WriteOperand(insts.NewVRegOperand(0, 2, 2), 2, 1<<33)
	// Signed zero compared with INT64_MIN, zero and 2^33.
	w.run(t, 0x7dc20402, 0)
	if w.VCC() != 4 {
		t.Fatal(w.VCC())
	}
	w.run(t, 0x7dcc0402, 0)
	if w.VCC() != 3 {
		t.Fatal(w.VCC())
	}
}

func TestLDSAtomicUpdates(t *testing.T) {
	for _, acc := range []uint32{0, 1} {
		w := newMatrixWave()
		w.SetEXEC(7)
		lds := make([]byte, 20)
		lds[16] = 7
		w.alu.SetLDS(lds)
		data := insts.NewVRegOperand(0, 2, 1)
		val := insts.NewVRegOperand(0, 3, 1)
		data.Accumulator = acc != 0
		val.Accumulator = acc != 0
		for lane := range 3 {
			w.WriteOperand(data, lane, 7)
			w.WriteOperand(val, lane, uint64(10+lane))
		}
		w.WriteOperand(insts.NewVRegOperand(0, 0, 1), 2, 4)
		// Compare 7 and replace at offset 16. Lane 0 succeeds, lane 1
		// observes the updated value, lane 2 is out of bounds.
		w.run(t, 0xd8600010|acc<<25, 0x01030200)
		if w.current.GDS || lds[16] != 10 || w.current.Dst.Accumulator != (acc != 0) {
			t.Fatal(acc, lds, w.current.Dst)
		}
		for lane, want := range []uint64{7, 10, 0} {
			if got := w.ReadOperand(w.current.Dst, lane); got != want {
				t.Fatal(lane, got, want)
			}
		}
		w.SetEXEC(3)
		w.WriteOperand(data, 0, f32bits(1.5))
		w.WriteOperand(data, 1, f32bits(-2))
		w.run(t, 0xd82a0000|acc<<25, 0x00000200)
		if lds[3] != 0xbf || lds[2]|lds[1]|lds[0] != 0 {
			t.Fatal(lds)
		}
	}
}
