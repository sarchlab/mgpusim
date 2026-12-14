package timingconfig

import (
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/cache/writeback"
)

// Independent physical byte-address equations for the 4-8 GiB GPU range.
// The slice selects bits 8..11 from each seven-bit group.
func privateSlice(addr uint64) int {
	return int((addr>>8 ^ addr>>15 ^ addr>>22 ^ addr>>29) & 15)
}

func privateSet(addr uint64) int {
	half := addr>>7 ^ addr>>18 ^ addr>>25 ^ addr>>32
	page := addr>>12 ^ addr>>26
	// The first tag contribution rotates bits 19..21.
	low := ((addr >> 20) & 3) | ((addr >> 19 & 1) << 2)
	page ^= low | ((addr >> 19) & 56)
	return int((page&63)<<1 | (half & 1))
}

func checkFoldedSets(t *testing.T, c *writeback.Comp) {
	t.Helper()
	index := c.Spec.SetIndexing
	if index.Mapping != cache.SetMappingXOR || index.LineStride != 0 || len(c.Spec.SetXORMasks) != 7 {
		t.Fatalf("%s: want seven XOR set bits, got %+v", c.Name(), index)
	}
	for bit := 7; bit <= 32; bit++ {
		addr := uint64(deviceBytes) | 1<<bit
		if got := c.Spec.SetSelector().SetID(addr, 128, c.Spec.NumSets); got != privateSet(addr) {
			t.Fatalf("%s: address %#x set %d, want %d", c.Name(), addr, got, privateSet(addr))
		}
	}
}

// The release rig injects directly into slice zero. Bit 18 cancels bit
// 32 in the route, leaving a page-aligned frame and two adjacent lines.
const sliceZeroFrame = deviceBytes + 1<<18

// Preserve the original eight channels, eight lines each. Alternate bit 18
// to cancel bit 11, then vary bits 19..21 and 14 for the remaining lines.
func sliceZeroLine(i int) uint64 {
	return deviceBytes + uint64(i%8)*16*128 + uint64(1-i%2)<<18 +
		uint64(i/8%8)<<19 + uint64(i/64)<<14
}

// Vary the tag, then solve for bits 7 and 12..17 to hold the set fixed.
// Bits 8..11 can then restore slice zero without changing the set.
func sliceZeroConflict(t *testing.T, c *writeback.Comp, set, tag int) uint64 {
	t.Helper()
	addr := deviceBytes + uint64(tag)<<18
	fix := uint64(set ^ privateSet(addr))
	addr |= (fix&1)<<7 | (fix>>1)<<12
	addr |= uint64(privateSlice(addr)) << 8
	if got := c.Spec.SetSelector().SetID(addr, 128, c.Spec.NumSets); got != set {
		t.Fatalf("replacement address %#x maps to set %d, want %d", addr, got, set)
	}
	return addr
}

func (r *xcdReleaseRig) requireSliceZero(t *testing.T, die int, addr uint64) {
	t.Helper()
	want := fmt.Sprintf("GPU[1].XCD[%d].L2Cache[0].Top", die)
	if len(r.routes[die].Destinations) != 16 {
		t.Fatalf("missing vector route for XCD %d", die)
	}
	if got := r.routes[die].Find(addr); privateSlice(addr) != 0 || string(got) != want {
		t.Fatalf("direct injection of %#x reaches %s, want %s", addr, got, want)
	}
}
