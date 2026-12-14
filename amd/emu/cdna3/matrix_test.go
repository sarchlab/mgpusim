package cdna3

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// Decode actual gfx942 words and use the emulator's register file, including
// aliasing between differently sized operands.
type matrixWave struct {
	*emu.Wavefront
	decoder *insts.Disassembler
	alu     *ALU
	current *insts.Inst
}

func (w *matrixWave) Inst() *insts.Inst { return w.current }

func newMatrixWave() *matrixWave {
	co := &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{ComputePgmRsrc3: 11, WIVgprCount: 56}}
	w := &matrixWave{Wavefront: emu.NewWavefront(&kernels.Wavefront{CodeObject: co}),
		alu: NewALU(nil), decoder: insts.NewDisassembler()}
	w.decoder.IsCDNA3 = true
	w.SetEXEC(^uint64(0))
	return w
}

func (w *matrixWave) run(t *testing.T, lo, hi uint32) {
	t.Helper()
	buf := binary.LittleEndian.AppendUint32(nil, lo)
	inst, err := w.decoder.Decode(binary.LittleEndian.AppendUint32(buf, hi))
	if err != nil {
		t.Fatal(err)
	}
	w.current = inst
	w.alu.Run(w)
}

func TestMatrixMultiplyAccumulate(t *testing.T) {
	w := newMatrixWave()
	// A is a scaled identity, B has a distinct value in each position.
	for lane := range 64 {
		var a, b uint64
		for j := range 4 {
			k, col := lane/16*4+j, lane%16
			if k == col {
				a |= uint64(0xc000) << (16 * j)
			}
			b |= uint64(float32ToFloat16(float32(16*k+col))) << (16 * j)
		}
		w.WriteOperand(insts.NewVRegOperand(0, 14, 2), lane, a)
		w.WriteOperand(insts.NewVRegOperand(0, 6, 2), lane, b)
		w.WriteOperand(insts.NewVRegOperand(0, 8, 1), lane, f32bits(3))
	}
	for j := range 4 {
		w.run(t, 0xd3d94000+uint32(j), 0x18000108)
	}
	w.run(t, 0xd3cd8000, 0x04020d0e)
	got := insts.NewInstPrinter(nil).Print(w.Inst())
	if got != "v_mfma_f32_16x16x16_f16 a[0:3], v[14:15], v[6:7], a[0:3]" {
		t.Fatal(got)
	}
	for j := range 4 {
		w.run(t, 0xd3d8400c, 0x18000100+uint32(j))
		for lane := range 64 {
			row, col := lane/16*4+j, lane%16
			got := math.Float32frombits(w.VRegValue(lane, 12))
			if want := float32(3 - 2*(16*row+col)); got != want || w.VRegValue(lane, j) != 0 {
				t.Fatalf("D[%d,%d]=%g want %g or VGPR clobber", row, col, got, want)
			}
		}
	}
}

func TestGFX942ScalarAndVectorSetup(t *testing.T) {
	w := newMatrixWave()
	w.SetSCC(1)
	for src, want := range map[uint64]uint32{0: 0xffffffff, 0x80000000: 31, 12: 2} {
		w.WriteOperand(insts.NewSRegOperand(0, 60, 1), 0, src)
		w.run(t, 0xbebc103c, 0)
		if w.SRegValue(60) != want || w.SCC() != 1 {
			t.Fatalf("s_ff1 %#x", src)
		}
	}
	w.SetPC(0x800)
	w.WriteOperand(insts.NewSRegOperand(0, 26, 2), 0, 0x123456780)
	w.run(t, 0xbea01e1a, 0)
	if w.PC() != 0x123456780 || w.SRegValue(32) != 0x800 {
		t.Fatal("swap PC")
	}
	for lane, x := range []float64{2.75, math.NaN(), -2, math.Inf(1), 1} {
		w.WriteOperand(insts.NewVRegOperand(0, 12, 2), lane, math.Float64bits(x))
	}
	w.SetEXEC(15)
	w.run(t, 0x7e182b0c, 0)
	for lane, want := range []uint32{2, 0, 0, math.MaxUint32, 0} {
		if w.VRegValue(lane, 12) != want {
			t.Fatalf("v_cvt_u32_f64 lane %d", lane)
		}
	}
	w.run(t, 0xd134000c, 0x0001030c)
	if w.VRegValue(3, 12) != 0 || w.VRegValue(0, 12) != 3 || w.VRegValue(4, 12) != 0 {
		t.Fatal("wrapping add or EXEC")
	}
	w.run(t, 0xd0de0004, 0x0001050c) // v_cmpx_ge_u32 s[4:5], v12, 2
	if w.EXEC() != 1 || w.SRegValue(4) != 1 {
		t.Fatal("comparison did not update EXEC and SGPR")
	}
}

func TestGFX942HalfwordTransfers(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	w.alu.SetLDS(make([]byte, 600))
	w.WriteOperand(insts.NewVRegOperand(0, 22, 1), 0, 0x1234ffff)
	w.run(t, 0xd8aa0240, 0x1602)
	w.WriteOperand(insts.NewVRegOperand(0, 10, 1), 0, 0xffffffff)
	w.run(t, 0xd8b60240, 0x0a000004)
	w.run(t, 0xd8780240, 0x06000004)
	if w.VRegValue(0, 10) != 0x12340000 || w.VRegValue(0, 6) != 0x1234 {
		t.Fatal("high or low LDS halfword")
	}
	w.WriteOperand(insts.NewVRegOperand(0, 8, 1), 0, f32bits(1.5))
	w.run(t, 0x7e1014f9, 0x00061408)
	if w.VRegValue(0, 8) != 0x3fc03e00 || w.Inst().ByteSize != 8 {
		t.Fatal("SDWA destination preservation")
	}
}

type halfwordMemory [8]byte

func (m *halfwordMemory) Read(_ vm.PID, addr, size uint64) []byte  { return m[addr : addr+size] }
func (m *halfwordMemory) Write(_ vm.PID, addr uint64, data []byte) { copy(m[addr:], data) }

func TestGFX942BufferHalfword(t *testing.T) {
	w := newMatrixWave()
	mem := halfwordMemory{1, 2, 3, 4, 5, 6, 7, 8}
	w.alu = NewALU(&mem)
	w.SetEXEC(3)
	// Byte offset 2 is valid. Offset 4 is outside the 4-byte resource.
	w.WriteOperand(insts.NewSRegOperand(0, 14, 1), 0, 4)
	for lane := range 2 {
		w.WriteOperand(insts.NewVRegOperand(0, 1, 1), lane, uint64(2+2*lane))
		w.WriteOperand(insts.NewVRegOperand(0, 4, 1), lane, 0xdeadbeef)
	}
	w.run(t, 0xe0681000, 0x80030401)
	if mem != (halfwordMemory{1, 2, 0xef, 0xbe, 5, 6, 7, 8}) {
		t.Fatalf("store wrote %x", mem)
	}
	w.run(t, 0xe0901000, 0x80030401)
	if w.VRegValue(0, 4) != 0xbeef || w.VRegValue(1, 4) != 0 {
		t.Fatal("invalid low D16 load")
	}
	w.run(t, 0xe0941000, 0x80030401)
	if w.VRegValue(0, 4) != 0xbeef0000 || w.VRegValue(1, 4) != 0 {
		t.Fatal("invalid high D16 load")
	}
}

func TestGFX942Epilogue(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1)
	w.WriteOperand(insts.NewVRegOperand(0, 22, 1), 0, 0x80223344)
	w.WriteOperand(insts.NewVRegOperand(0, 20, 1), 0, 0x5566ff88)
	for sel, want := range map[uint64]uint32{0x07020400: 0x80664488, 0x0b0a0908: 0xff0000ff, 0xff0c0d0c: 0xff00ff00} {
		w.WriteOperand(insts.NewSRegOperand(0, 63, 1), 0, sel)
		w.run(t, 0xd1ed000c, 0x00fe2916)
		if w.VRegValue(0, 12) != want || w.VRegValue(1, 12) != 0 {
			t.Fatalf("permute %#x got %#x", sel, w.VRegValue(0, 12))
		}
	}
	w.WriteOperand(insts.NewVRegOperand(0, 4, 1), 0, 0xc0003c00)
	w.run(t, 0x7e0816f9, 0x00051604)
	if w.VRegValue(0, 4) != math.Float32bits(-2) {
		t.Fatal("high half conversion")
	}
	w.run(t, 0xd10b0004, 0x00010104)
	if w.VRegValue(0, 4) != 0 {
		t.Fatal("max")
	}
	w.WriteOperand(insts.NewSRegOperand(0, 37, 1), 0, f32bits(2))
	w.WriteOperand(insts.NewVRegOperand(0, 34, 1), 0, 0x40003c00)
	w.run(t, 0xd3a0001e, 0x147a4425)
	if w.VRegValue(0, 30) != math.Float32bits(2) {
		t.Fatal("mixed FMA")
	}
	w.run(t, 0xd13b001e, 0x00004b1e)
	if w.VRegValue(0, 30) != math.Float32bits(6) {
		t.Fatal("FMAC")
	}
}

func TestGFX942MatrixFormats(t *testing.T) {
	for _, tc := range []struct {
		lo    uint32
		input uint64
		width int
		want  float32
	}{
		{0xd3cd0000, 0x3c003c003c003c00, 4, 16},
		{0xd3e10000, 0x3f803f803f803f80, 4, 16},
		{0xd3c50000, 0x3f800000, 4, 4},
		{0xd3f30000, 0x4040404040404040, 4, 32},
		{0xd3cc8000, 0x3c003c003c003c00, 16, 8},
		{0xd3e08000, 0x3f803f803f803f80, 16, 8},
	} {
		w := newMatrixWave()
		co := w.CodeObject
		co.ComputePgmRsrc3, co.WIVgprCount = 62, 272
		w.Wavefront = emu.NewWavefront(&kernels.Wavefront{CodeObject: co})
		w.SetEXEC(^uint64(0))
		for lane := range 64 {
			w.WriteOperand(insts.NewVRegOperand(0, 14, 2), lane, tc.input)
			w.WriteOperand(insts.NewVRegOperand(0, 6, 2), lane, tc.input)
		}
		w.run(t, tc.lo, 0x04020d0e)
		base := 0
		if tc.width == 16 {
			base = 252
		}
		for lane := range 64 {
			for j := range tc.width {
				if got := math.Float32frombits(w.VRegValue(lane, base+j)); got != tc.want {
					t.Fatalf("opcode %#x lane %d word %d got %g", tc.lo, lane, j, got)
				}
			}
		}
	}
	if fp8ToFloat32(1) != 0x1p-10 || fp8ToFloat32(0xff) != -240 || !math.IsNaN(float64(fp8ToFloat32(0x80))) {
		t.Fatal("FNUZ special values")
	}
}

func TestGFX942BPermute(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(7)
	for lane, src := range []int{1, 0, 3, 0} {
		w.WriteOperand(insts.NewVRegOperand(0, 0, 1), lane, uint64(src*4+192))
		w.WriteOperand(insts.NewVRegOperand(0, 7, 1), lane, uint64(10+lane))
	}
	w.run(t, 0xd87e0040, 0x07000700)
	for lane, want := range []uint32{11, 10, 0, 13} {
		if w.VRegValue(lane, 7) != want {
			t.Fatalf("lane %d", lane)
		}
	}
}

func TestGFX942ComponentBounds(t *testing.T) {
	w := newMatrixWave()
	mem := halfwordMemory{1, 2, 3, 4, 5, 6, 7, 8}
	w.alu = NewALU(&mem)
	w.SetEXEC(1)
	w.WriteOperand(insts.NewSRegOperand(0, 14, 1), 0, 4)
	w.run(t, 0xe0541000, 0x80030401)
	if w.VRegValue(0, 4) != 0x04030201 || w.VRegValue(0, 5) != 0 {
		t.Fatal("partial read")
	}
	w.WriteOperand(insts.NewVRegOperand(0, 4, 2), 0, 0xffffffffffffffff)
	w.run(t, 0xe0741000, 0x80030401)
	if mem != (halfwordMemory{255, 255, 255, 255, 5, 6, 7, 8}) {
		t.Fatalf("partial store %x", mem)
	}
}

func TestGFX942AtomicDec(t *testing.T) {
	w := newMatrixWave()
	mem := halfwordMemory{}
	w.alu = NewALU(&mem)
	for _, tc := range []struct{ old, want uint32 }{{0, 3}, {5, 3}, {3, 2}, {1, 0}} {
		binary.LittleEndian.PutUint32(mem[:], tc.old)
		w.WriteOperand(insts.NewSRegOperand(0, 40, 1), 0, 3)
		w.run(t, 0xc2330a22, 0)
		if w.SRegValue(40) != tc.old || binary.LittleEndian.Uint32(mem[:]) != tc.want {
			t.Fatal(tc)
		}
	}
}

func TestBFloatMatrixAccumulatorInput(t *testing.T) {
	w := newMatrixWave()
	a := insts.NewVRegOperand(0, 0, 2)
	a.Accumulator = true
	b := insts.NewVRegOperand(0, 6, 2)
	for lane := range 64 {
		w.WriteOperand(a, lane, 0x3f803f803f803f80)
		w.WriteOperand(b, lane, 0x4000400040004000)
	}
	w.run(t, 0xd3e10000, 0x0a020d00)
	for lane := range 64 {
		for word := range 4 {
			got := w.ReadOperand(insts.NewVRegOperand(0, word, 1), lane)
			if got != f32bits(32) {
				t.Fatalf("lane %d, word %d = %#x", lane, word, got)
			}
		}
	}
}

func TestDirectBufferLoad(t *testing.T) {
	w := newMatrixWave()
	mem := halfwordMemory{1, 2, 3, 4, 5, 6, 7, 8}
	w.alu = NewALU(&mem)
	lds := make([]byte, 256)
	w.alu.SetLDS(lds)
	w.SetEXEC(5)
	w.M0 = 0x10010
	w.WriteOperand(insts.NewSRegOperand(0, 14, 1), 0, 8)
	w.WriteOperand(insts.NewVRegOperand(0, 38, 1), 0, 4)
	w.WriteOperand(insts.NewVRegOperand(0, 38, 1), 2, 8)
	w.WriteOperand(insts.NewVRegOperand(0, 0, 1), 0, 0xdeadbeef)
	binary.LittleEndian.PutUint64(lds[20:], ^uint64(0))
	w.run(t, 0xe0511000, 0x80030026)
	if got := insts.NewInstPrinter(nil).Print(w.current); got != "buffer_load_dword v38, s[12:15], 0 offen lds" {
		t.Fatal(got)
	}
	if binary.LittleEndian.Uint32(lds[16:]) != 0x08070605 || binary.LittleEndian.Uint64(lds[20:]) != 0xffffffff ||
		w.VRegValue(0, 0) != 0xdeadbeef {
		t.Fatal("wrong LDS write or VGPR clobber")
	}
}

func TestDoubleMatrixAccumulate(t *testing.T) {
	w := newMatrixWave()
	for lane := range 64 {
		k := lane / 16
		w.WriteOperand(insts.NewVRegOperand(0, 4, 2), lane, math.Float64bits(float64(lane%16+2*k)))
		w.WriteOperand(insts.NewVRegOperand(0, 6, 2), lane, math.Float64bits(float64(3*(lane%16)+k)))
	}
	w.run(t, 0xd3ee8000, 0x02020d04) // a[0:7] <- v[4:5] * v[6:7] + 0
	w.run(t, 0xd3ee8000, 0x04020d04) // accumulate in place
	for lane := range 64 {
		data := w.ReadOperandBytes(w.current.Dst, lane, 32)
		for j := range 4 {
			row, col := lane/16+j*4, lane%16
			var want float64
			for k := range 4 {
				want += 2 * float64((row+2*k)*(3*col+k))
			}
			if got := math.Float64frombits(binary.LittleEndian.Uint64(data[j*8:])); got != want {
				t.Fatalf("D[%d,%d]: got %g want %g", row, col, got, want)
			}
		}
	}
}

func TestDSReadIntoAccumulator(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	lds := []byte{7, 0, 0, 0}
	w.alu.SetLDS(lds)
	w.WriteOperand(insts.NewVRegOperand(0, 4, 1), 1, 0xf00000)
	for lane := range 2 {
		w.WriteOperand(insts.NewVRegOperand(0, 5, 1), lane, 0xcafe)
	}
	w.run(t, 0xda6c0000, 0x05000004)
	for lane, want := range []uint64{7, 0} {
		if got := w.ReadOperand(w.current.Dst, lane); got != want || w.VRegValue(lane, 5) != 0xcafe {
			t.Fatalf("lane %d got %d, v5=%#x", lane, got, w.VRegValue(lane, 5))
		}
	}
	w.SetEXEC(2)
	w.run(t, 0xd81a0000, 0x00000504)
	if binary.LittleEndian.Uint32(lds) != 7 {
		t.Fatal("out-of-bounds DS store touched LDS")
	}
}

func TestBLAS64BitComparisons(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	w.WriteOperand(insts.NewVRegOperand(0, 0, 2), 0, 1<<63)
	w.WriteOperand(insts.NewVRegOperand(0, 0, 2), 1, math.Float64bits(math.NaN()))
	w.run(t, 0xd0620002, 0x00020080)
	if w.SRegValue(2) != 1 {
		t.Fatal("F64 equality against zero")
	}
	w.WriteOperand(insts.NewVRegOperand(0, 2, 2), 1, 1<<63)
	w.run(t, 0x7dc80400, 0)
	if w.VCC() != 2 {
		t.Fatal("I64 signed comparison")
	}
}

func TestMFMA32x32x2F32(t *testing.T) {
	w := newMatrixWave()
	// For K=0 supply A[r,0]=r and B[0,c]=10. For K=1 supply
	// A[r,1]=1 and B[1,c]=c. Check all rows and columns with C=2.
	for lane := range 64 {
		a, b := lane, 10
		if lane >= 32 {
			a, b = 1, lane-32
		}
		w.WriteOperand(insts.NewVRegOperand(0, 0, 1), lane, f32bits(float32(a)))
		w.WriteOperand(insts.NewVRegOperand(0, 1, 1), lane, f32bits(float32(b)))
		for j := range 16 {
			w.WriteOperand(insts.NewVRegOperand(0, 2+j, 1), lane, f32bits(2))
		}
	}
	// v_mfma_f32_32x32x2_f32 v[2:17], v0, v1, v[2:17]
	w.run(t, 0xd3c40002, 0x040a0300)
	for r := range 32 {
		for c := range 32 {
			lane := c + 32*(r/4%2)
			reg := 2 + r%4 + 4*(r/8)
			got := w.ReadOperand(insts.NewVRegOperand(0, reg, 1), lane)
			if want := 10*r + c + 2; got != f32bits(float32(want)) {
				t.Fatalf("output [%d,%d] = %g want %d", r, c, math.Float32frombits(uint32(got)), want)
			}
		}
	}
}

func TestDSRead2ST64B64(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(3)
	lds := make([]byte, 8+20*512+8)
	binary.LittleEndian.PutUint64(lds[8+16*512:], 0x123456789abcdef)
	binary.LittleEndian.PutUint64(lds[8+20*512:], 0xfedcba987654321)
	w.alu.SetLDS(lds)
	for lane := range 2 {
		w.WriteOperand(insts.NewVRegOperand(0, 1, 1), lane, uint64(8+lane*4*512))
	}
	for _, acc := range []uint32{0, 1} {
		// ds_read2st64_b64 v[4:7] (or a[4:7]), v1 offset0:16 offset1:20
		w.run(t, 0xd8f01410|acc<<25, 0x04000001)
		dst := w.current.Dst
		if dst.RegCount != 4 || dst.Accumulator != (acc == 1) {
			t.Fatal(dst)
		}
		for lane, expected := range [][2]uint64{{0x123456789abcdef, 0xfedcba987654321}, {0xfedcba987654321, 0}} {
			raw := w.ReadOperandBytes(dst, lane, 16)
			for i, want := range expected {
				if got := binary.LittleEndian.Uint64(raw[8*i:]); got != want {
					t.Fatalf("lane %d pair %d: got %#x want %#x", lane, i, got, want)
				}
			}
		}
	}
}

// This variant of the cancellation probe in MMA-Sim (arXiv:2511.10909, Table IV)
// distinguishes the gfx942 accumulator alignment from sequential FP32.
func TestMFMAAccumulatorAlignment(t *testing.T) {
	w := newMatrixWave()
	// In row and column zero, 4096*2048 and -4096*2048 cancel. C is
	// aligned at 2^23 with 24 fractional bits, so its quantum is 0.5.
	w.WriteOperand(insts.NewVRegOperand(0, 14, 2), 0, 0xec006c00)
	w.WriteOperand(insts.NewVRegOperand(0, 6, 2), 0, 0x68006800)
	for _, tc := range []struct{ c, want float32 }{{-0.375, -0.5}, {0.375, 0}} {
		w.WriteOperand(insts.NewVRegOperand(0, 0, 1), 0, f32bits(tc.c))
		w.run(t, 0xd3cd0000, 0x04020d0e) // v_mfma_f32_16x16x16_f16
		if got := math.Float32frombits(w.VRegValue(0, 0)); got != tc.want {
			t.Errorf("C=%g got %g want %g", tc.c, got, tc.want)
		}
	}
}

func TestMFMAProductGroups(t *testing.T) {
	// arXiv:2609.14845, section 4.3. Truncate products toward zero, but
	// round signed sub-sums down when merging the two FP8 groups.
	for _, tc := range []struct {
		name    string
		opcode  insts.Opcode
		a, b    []float32
		c, want float32
	}{
		{"truncate", 972, []float32{4096, -4096, -0.375}, []float32{2048, 2048, 1}, 0, 0},
		{"two blocks", 973, []float32{4096, 4: -4096, 8: 0.25}, []float32{2048, 4: 2048, 8: 1}, 0.375, 0.25},
		{"fp8 odd", 1015, []float32{32, -0x1p-10, -32}, []float32{32, 0x1p-10, 32}, 0, -0x1p-14},
		{"fp8 cutoff", 1015, []float32{32, 0, -32}, []float32{32, 0, 32}, -0x1p-20, 0},
		{"subnormal", 992, []float32{0x1p-75, 0x1p-78}, []float32{0x1p-75, 0x1p-79}, 0, 0x1p-149},
		{"below subnormal", 992, []float32{0x1p-75, 0x1p-79}, []float32{0x1p-75, 0x1p-79}, 0, 0},
		{"normalized tie", 992, []float32{0x1p-24, 0x1p-32}, []float32{1, 1}, 1, 1},
		{"overflow", 992, []float32{0x1p64, -0x1p64}, []float32{0x1p64, 0x1p64}, 0, float32(math.NaN())},
		{"infinity", 972, []float32{float32(math.Inf(-1))}, []float32{1}, 1, float32(math.Inf(-1))},
	} {
		side, packed := matrixShape(tc.opcode)
		n := 64 / side * packed
		minExp := map[insts.Opcode]int16{972: -14, 973: -14, 992: -126, 1015: -7}[tc.opcode]
		var a, b [16]matrixElement
		for j := range tc.a {
			a[j], b[j] = splitElement(tc.a[j], minExp), splitElement(tc.b[j], minExp)
		}
		got := matrixDot(a[:n], b[:n], tc.c, packed == 8)
		if got != tc.want && !(math.IsNaN(float64(got)) && math.IsNaN(float64(tc.want))) {
			t.Errorf("%s: got %g want %g", tc.name, got, tc.want)
		}
	}
}
