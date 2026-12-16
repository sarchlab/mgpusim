// Package cdnakernel selects the linked HIP image and its exact entry symbols.
package cdnakernel

import (
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Program holds the code image for a single target. The gfx942 ports often
// use C linkage while the original gfx950 HIP sources use C++ linkage.
type Program struct {
	Data   []byte
	target arch.Type
}

func Select(target arch.Type, gfx942, gfx950 []byte) Program {
	switch target {
	case arch.CDNA3:
		return Program{Data: gfx942, target: target}
	case arch.CDNA4:
		return Program{Data: gfx950, target: target}
	default:
		panic("benchmark requires CDNA3 or CDNA4")
	}
}

func (p Program) symbol(gfx942, gfx950 string) string {
	if p.target == arch.CDNA4 {
		return gfx950
	}
	return gfx942
}

func (p Program) Load(gfx942, gfx950 string) *insts.KernelCodeObject {
	return insts.LoadKernelCodeObjectFromBytes(p.Data, p.symbol(gfx942, gfx950))
}

func (p Program) LoadReadOnly(gfx942, gfx950 string, constants ...insts.ReadOnlyConstant) *insts.KernelCodeObject {
	return insts.LoadCDNAKernelWithReadOnlyData(p.Data, p.symbol(gfx942, gfx950), constants...)
}
