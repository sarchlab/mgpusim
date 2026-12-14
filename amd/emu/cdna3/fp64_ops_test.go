package cdna3

import (
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func decodeFP64(t *testing.T, raw ...byte) *mockInstState {
	t.Helper()
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	i, err := d.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	s := newMockInstState()
	s.inst = i
	return s
}

func TestConvertAndReciprocalSquareRoot(t *testing.T) {
	// v_cvt_f64_f32_e64 v[14:15], |v1|
	s := decodeFP64(t, 0x0e, 0x01, 0x50, 0xd1, 0x01, 0x01, 0, 0)
	i := s.inst
	if i.Dst.RegCount != 2 || i.Src1 != nil {
		t.Fatal("expected a pair and a single source")
	}
	s.exec = 1
	s.setOperand(i.Src0, 0, uint64(math.Float32bits(-4)))
	NewALU(nil).Run(s)
	x := s.ReadOperand(i.Dst, 0)
	if x != math.Float64bits(4) {
		t.Fatal(math.Float64frombits(x))
	}
	// v_rsq_f64_e32 v[16:17], v[14:15]
	s = decodeFP64(t, 0x0e, 0x4d, 0x20, 0x7e)
	i = s.inst
	if i.Dst.RegCount != 2 || i.Src0.RegCount != 2 {
		t.Fatal("expected register pairs")
	}
	s.exec = 7
	s.setOperand(i.Src0, 0, x)
	s.setOperand(i.Src0, 1, 1<<63)
	s.setOperand(i.Src0, 2, math.Float64bits(-4))
	s.setOperand(i.Dst, 3, 12)
	NewALU(nil).Run(s)
	if s.ReadOperand(i.Dst, 0) != math.Float64bits(0.5) ||
		s.ReadOperand(i.Dst, 1) != math.Float64bits(math.Inf(-1)) ||
		!math.IsNaN(math.Float64frombits(s.ReadOperand(i.Dst, 2))) ||
		s.ReadOperand(i.Dst, 3) != 12 {
		t.Fatal(s.operands[i.Dst])
	}
}

func TestFP64ComparisonMasks(t *testing.T) {
	// v_cmp_class_f64_e32 vcc, v[14:15], v5
	s := decodeFP64(t, 0x0e, 0x0b, 0x24, 0x7c)
	i := s.inst
	if i.Src0.RegCount != 2 || i.Src1.RegCount > 1 {
		t.Fatal("class mask must be a dword")
	}
	s.exec = 0x3ff
	for lane, x := range []uint64{
		0x7ff0000000000001, math.Float64bits(math.NaN()), math.Float64bits(math.Inf(-1)),
		math.Float64bits(-1), 1<<63 | 1, 1 << 63, 0, 1, math.Float64bits(1), math.Float64bits(math.Inf(1)),
	} {
		s.setOperand(i.Src0, lane, x)
		s.setOperand(i.Src1, lane, 1<<lane)
	}
	s.setOperand(i.Src1, 10, 1<<6)
	NewALU(nil).Run(s)
	if s.vcc != 0x3ff {
		t.Fatal(s.vcc)
	}
	s.setOperand(i.Src1, 4, 1<<3)
	NewALU(nil).Run(s)
	if s.vcc != 0x3ef {
		t.Fatal(s.vcc)
	}

	// v_cmp_neq_f64_e64 s[0:1], s[8:9], 1.0
	s = decodeFP64(t, 0, 0, 0x6d, 0xd0, 0x08, 0xe4, 0x01, 0)
	i = s.inst
	s.exec = 3
	s.setOperand(i.Src0, 0, math.Float64bits(1))
	s.setOperand(i.Src0, 1, math.Float64bits(math.NaN()))
	NewALU(nil).Run(s)
	if got := s.ReadOperand(i.Dst, 0); got != 2 {
		t.Fatal(got)
	}
}
