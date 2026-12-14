package cdna3

import (
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/emu"
)

// gfx942 FP8 is E4M3 FNUZ. The nearest-even overflow boundary is
// halfway between 240 and 256. Infinity and NaN share the overflow code.
func float32ToFP8(f float32) byte {
	x := math.Abs(float64(f))
	if math.IsNaN(x) || x >= 248 {
		return 0x80
	}
	if x <= 0x1p-11 {
		return 0
	}
	sign := byte(math.Float32bits(f)>>24) & 0x80
	if x < 0x1p-7 {
		return sign | byte(math.RoundToEven(x*1024))
	}
	// Round away the low 20 significand bits. Adding to the biased
	// encoding also propagates the carry when the exponent increases.
	bits := math.Float32bits(f) & 0x7fffffff
	rounded := (bits + 0x7ffff + (bits >> 20 & 1)) >> 20
	return sign | byte(rounded-(127-8)*8)
}

type overflowMode interface {
	FP16OverflowClamp() bool
	SetFP16OverflowClamp(bool)
}

func runPackFP8(state emu.InstEmuState) {
	mode, ok := state.(overflowMode)
	clamp := ok && mode.FP16OverflowClamp()
	pack := func(bits uint64) uint64 {
		f := math.Float32frombits(uint32(bits))
		// MI300 ISA §7.2: clamp signed infinities and overflow, preserving NaN.
		if clamp {
			f = min(max(f, -240), 240)
		}
		return uint64(float32ToFP8(f))
	}
	inst := state.Inst()
	shift := uint(inst.OpSel&8) * 2
	for lane := range 64 {
		if state.EXEC()&(1<<lane) == 0 {
			continue
		}
		x := applyF32Modifier(state.ReadOperand(inst.Src0, lane), 0, inst)
		y := applyF32Modifier(state.ReadOperand(inst.Src1, lane), 1, inst)
		pair := pack(x) | pack(y)<<8
		old := state.ReadOperand(inst.Dst, lane)
		state.WriteOperand(inst.Dst, lane, (old&^(0xffff<<shift))|pair<<shift)
	}
}
