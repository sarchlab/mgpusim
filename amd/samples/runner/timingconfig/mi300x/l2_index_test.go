package mi300x

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	"testing"
)

func TestPrivateL2Coverage(t *testing.T) {
	b := MakeBuilder()
	masks := b.l2SliceMasks()
	mapping, setMasks := b.l2SetIndexing()
	index := mapping.WithXORMasks(setMasks)
	if err := mem.ValidateXORIndex(masks, l2SlicesPerXCD, 128); err != nil {
		t.Fatal(err)
	}
	if err := index.ValidateForGeometry(128, 128); err != nil {
		t.Fatal(err)
	}
	for _, start := range []uint64{0, 1<<32 + 16*mem.MB, 1 << 36} {
		var counts [l2SlicesPerXCD][128]int
		for addr := start; addr < start+4*mem.MB; addr += 128 {
			slice := mem.XORIndex(addr/128, masks)
			set := index.SetID(addr, 128, 128)
			counts[slice][set]++
			// Physical address equations, independent of the builder's mask construction.
			want := ((addr >> 8) ^ (addr >> 15) ^ (addr >> 22) ^ (addr >> 29) ^ (addr >> 36)) & 15
			h := addr >> 19
			page := ((addr >> 12) & 63) ^ ((h & 6) >> 1) ^ ((h & 1) << 2) ^ (h & 56) ^ ((addr >> 26) & 63) ^ ((addr >> 33) & 63)
			half := ((addr >> 7) ^ (addr >> 18) ^ (addr >> 25) ^ (addr >> 32)) & 1
			if slice != want || set != int(page*2+half) {
				t.Fatalf("address %#x maps to slice %d set %d", addr, slice, set)
			}
		}
		for slice, sets := range counts {
			for set, n := range sets {
				if n != 16 {
					t.Fatalf("base %#x slice %d set %d has %d lines", start, slice, set, n)
				}
			}
		}
	}
}
func TestCustomL2GeometryKeepsExistingMapping(t *testing.T) {
	small := MakeBuilder().WithL2CacheSize(2 * mem.MB)
	index, setMasks := small.l2SetIndexing()
	want := cache.SetIndexing{Mapping: cache.SetMappingModulo, LineStride: l2SlicesPerXCD}
	if len(small.l2SliceMasks()) != 0 || len(setMasks) != 0 || index != want {
		t.Fatal("expected slice-local modulo")
	}
	wide := MakeBuilder().WithLog2MemoryBankInterleavingSize(8)
	index, setMasks = wide.l2SetIndexing()
	if len(wide.l2SliceMasks()) != 0 || len(setMasks) != 0 || index != (cache.SetIndexing{Mapping: cache.SetMappingHash}) {
		t.Fatal("expected hash")
	}
}
