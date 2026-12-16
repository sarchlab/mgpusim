// Package stridedtile describes the common dword layout used by tiled reads and writes.
package stridedtile

import (
	"fmt"
	"math/bits"
)

// Layout describes one wave's 64 logical elements.
type Layout struct {
	TileWidth, RowStrideBytes int
	LaneOrder                 string
}

// Validate checks the disjoint sweep, including the matched permutation controls.
func (l Layout) Validate(sweep string, waves, stride int, layout string, nt bool) error {
	if sweep != "tile" {
		if l != (Layout{}) {
			return fmt.Errorf("tile parameters require -sweep=tile")
		}
		return nil
	}
	if nt || stride != 4 || (waves != 1 && waves != 4 && waves != 16) ||
		(layout != "shared" && !(layout == "private" && waves > 1)) {
		return fmt.Errorf("tile requires T, dwords, 1 shared or 4/16 shared or private waves")
	}
	switch l.TileWidth {
	case 2, 4, 8, 16:
	default:
		return fmt.Errorf("unsupported tile width %d", l.TileWidth)
	}
	switch l.RowStrideBytes {
	case 256, 384, 448, 512, 576, 1024:
	default:
		return fmt.Errorf("unsupported row stride %d", l.RowStrideBytes)
	}
	if l.LaneOrder != "linear" && !(l.LaneOrder == "interleave" && l.TileWidth == 8 &&
		(l.RowStrideBytes == 448 || l.RowStrideBytes == 512) && layout == "shared" && waves != 4) {
		return fmt.Errorf("invalid tile lane order or control geometry")
	}
	return nil
}

// Offset maps a physical lane to its byte offset within one wave.
func (l Layout) Offset(lane int) int {
	if l.LaneOrder == "interleave" {
		lane = lane/16*16 + lane%2*8 + lane%16/2
	}
	return lane/l.TileWidth*l.RowStrideBytes + 4*(lane%l.TileWidth)
}

// Span excludes trailing padding. Both layouts map lane 63 to the last word.
func (l Layout) Span() int { return l.Offset(63) + 4 }

// LogWidth is the row-index shift in the gfx942 kernel.
func (l Layout) LogWidth() uint32 { return uint32(bits.TrailingZeros(uint(l.TileWidth))) }
