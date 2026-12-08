// Package widememory runs the wide_memory and sustained_memory gfx942 kernels.
package widememory

import (
	"fmt"
	"slices"
)

type Parameters struct {
	Sustained                             bool
	Operation, Footprint                  string
	NumWaves, Width, Stride, Burst, Count int
}

// maxStride is the largest lane stride in bytes: eight 128-byte lines.
const maxStride = 1024

func (p Parameters) Validate() error {
	if p.Operation != "read" && p.Operation != "write" {
		return fmt.Errorf("unsupported operation %q", p.Operation)
	}
	if !slices.Contains([]int{1, 2, 4, 8, 16}, p.NumWaves) {
		return fmt.Errorf("unsupported wave count %d", p.NumWaves)
	}
	if p.Sustained {
		if p.Footprint != "per_group" && p.Footprint != "per_wave" {
			return fmt.Errorf("unknown footprint %q", p.Footprint)
		}
		if !slices.Contains([]int{0, 1, 4, 8, 16, 32}, p.Burst) || !slices.Contains([]int{64, 128, 256, 512}, p.Count) {
			return fmt.Errorf("unsupported burst %d or instruction count %d", p.Burst, p.Count)
		}
		return nil
	}
	// Lanes do not overlap: the stride is at least the packed one.
	if !slices.Contains([]int{1, 2, 3, 4, 8}, p.Width) || p.Stride%4 != 0 || p.Stride < 4*p.Width ||
		p.Stride > maxStride {
		return fmt.Errorf("unsupported width %d dwords with stride %d B", p.Width, p.Stride)
	}
	if !slices.Contains([]int{1, 8, 64, 512}, p.Count) {
		return fmt.Errorf("unsupported round count %d", p.Count)
	}
	return nil
}

func (p Parameters) symbol() string {
	if p.Sustained {
		return fmt.Sprintf("sustained_%s_k%d", p.Operation, p.Burst)
	}
	if p.Width == 8 {
		return "wide_" + p.Operation + "_2x4"
	}
	return fmt.Sprintf("wide_%s_x%d", p.Operation, p.Width)
}

func (p Parameters) layout() int {
	if !p.Sustained {
		return p.Stride
	}
	if p.Footprint == "per_wave" {
		return 32 * 1024
	}
	return 32 * 1024 / p.NumWaves
}

func (p Parameters) payloadWords() int {
	if p.Sustained {
		return p.NumWaves * p.layout() / 4
	}
	return 63*p.Stride/4 + p.Width
}

func initialWord(i int) uint32 { return 0x9e3779b9 ^ uint32(i) }
