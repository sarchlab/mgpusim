// Package l2indexprobe runs the gfx942 L2 set-index experiment from gpu_benchmarks.
package l2indexprobe

import "fmt"

const (
	bufferBytes = 8 << 20
	windowBytes = 64 << 20
	slotBytes   = 2 << 20
)

// Parameters selects the address pattern, spatial coverage and number of bases.
type Parameters struct {
	Pattern, Layout string
	BaseCount       int
	Placement       string
	Slot            int
}

func (p Parameters) Validate() error {
	if p.Pattern != "modulo" && p.Pattern != "xor" && p.Pattern != "spread" {
		return fmt.Errorf("invalid pattern %q", p.Pattern)
	}
	if p.Layout != "single" && p.Layout != "tile" && p.Layout != "tile_shifted" {
		return fmt.Errorf("invalid layout %q", p.Layout)
	}
	if p.Placement != "" {
		return p.validatePlacement()
	}
	if p.Slot != -1 {
		return fmt.Errorf("slot requires a placement cohort")
	}
	if p.BaseCount < 1 || p.BaseCount > 24 {
		return fmt.Errorf("base count %d outside 1..24", p.BaseCount)
	}
	return nil
}

func (p Parameters) validatePlacement() error {
	if p.Placement != "fast" && p.Placement != "slow" {
		return fmt.Errorf("unknown placement %q", p.Placement)
	}
	if p.Pattern != "xor" || p.Layout == "single" {
		return fmt.Errorf("placement requires the xor pattern and a tiled layout")
	}
	if p.Slot < 0 || p.Slot >= windowBytes/slotBytes {
		return fmt.Errorf("placement requires slot 0..31")
	}
	n := p.BaseCount
	if (n < 56 || n > 80) && n != 96 && n != 112 && n != 128 {
		return fmt.Errorf("invalid placement base count %d", n)
	}
	return nil
}

func (p Parameters) steps() uint32 {
	if p.Placement != "" {
		return 65537
	}
	if p.Layout == "single" {
		return 2049
	}
	return 8193
}

// Each base advances by 128 slice-local sets. Keep the low index bits
// constant, cancel the next seven bits under XOR, or spread both ways.
// A tile spans two such sets, so its low bit must start clear.
func (p Parameters) base(i int) int {
	low := 0
	switch p.Pattern {
	case "xor":
		low = i
		if p.Layout != "single" {
			low &^= 1
		}
	case "spread":
		low = 2 * i
	}
	return 2048 * (128*i + low)
}

// Visit the same line in every base before advancing to the next line.
func (p Parameters) offsets() []uint32 {
	lines, start := 32, 0
	switch p.Layout {
	case "single":
		lines = 1
	case "tile_shifted":
		start = 128 << 10
	}
	offsets := make([]uint32, 0, lines*p.BaseCount)
	for j := range lines {
		for i := range p.BaseCount {
			offsets = append(offsets, uint32(start+p.base(i)+128*j))
		}
	}
	return offsets
}

func ring(offsets []uint32, size int) []uint32 {
	data := make([]uint32, size/4)
	for i, offset := range offsets {
		data[offset/4] = offsets[(i+1)%len(offsets)]
	}
	return data
}

func (p Parameters) expected() [2]uint32 {
	offsets := p.offsets()
	var result [2]uint32
	for i := 1; i <= int(p.steps()); i++ {
		result[0] = offsets[i%len(offsets)]
		result[1] += result[0]
	}
	return result
}
