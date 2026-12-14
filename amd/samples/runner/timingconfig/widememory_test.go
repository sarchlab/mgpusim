package timingconfig

import (
	"fmt"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/widememory"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// wideRoundCycles runs sixteen waves of a wide_memory or sustained_memory
// kernel on a small MI300X and returns the cycles of one round of all waves.
func wideRoundCycles(t *testing.T, p widememory.Parameters) int {
	t.Helper()
	fewer, more := 8, 64
	if p.Sustained {
		fewer, more = 64, 128
	}
	return roundCyclesBetween(t, fewer, more, func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark {
		b := widememory.NewBenchmark(rt)
		b.Arch, b.Parameters = arch.CDNA3, p
		b.NumWaves, b.Count = 16, rounds
		return b
	})
}

// A wave of global_load_dwordx2 to dwordx4 issues its lanes four at a time,
// 16 batches, and the lines of a batch that need the same 8-byte position
// return in turn. With sixteen waves a round takes 16 cycles per wave when
// the four lanes share a line (16 B) or fall at four positions (136 B for
// dwordx2), 32 with two lanes per position (64 B) and 64 with a line per lane
// (128 B). MI300X measures 16.0, 16.0, 32.0 and 64.0 cycles per wave.
func TestMI300XWideLoadsReturnByQuad(t *testing.T) {
	for _, tc := range []struct{ width, stride, want int }{{4, 16, 256}, {2, 136, 256}, {4, 64, 512}, {4, 128, 1024}} {
		t.Run(fmt.Sprintf("dwordx%d/%d B", tc.width, tc.stride), func(t *testing.T) {
			got := wideRoundCycles(t, widememory.Parameters{Operation: "read", Width: tc.width, Stride: tc.stride})
			if got < tc.want-8 || got > tc.want+8 {
				t.Fatalf("a round of loads takes %d cycles, want %d", got, tc.want)
			}
		})
	}
}

// Sixteen waves of wide_memory store to the same bytes, so each sector
// follows another wave's write of it and counts up to four lanes at two
// acknowledgements per cycle: two cycles per sector with four lanes or more
// in a sector, 24 cycles per wave for packed dwordx3 and 32 for packed
// dwordx4, and still 32 at 32 B, where the write port takes a cycle for each
// of the 32 sectors. MI300X measures 24.5, 33.2 and 32.6 cycles per wave.
func TestMI300XWideStoresToTheSameBytesFollowEachOther(t *testing.T) {
	for _, tc := range []struct{ width, stride, want int }{{3, 12, 384}, {4, 16, 512}, {4, 32, 512}} {
		t.Run(fmt.Sprintf("dwordx%d/%d B", tc.width, tc.stride), func(t *testing.T) {
			got := wideRoundCycles(t, widememory.Parameters{Operation: "write", Width: tc.width, Stride: tc.stride})
			if got < tc.want-8 || got > tc.want+8 {
				t.Fatalf("a round of stores takes %d cycles, want %d", got, tc.want)
			}
		})
	}
}

// The waves of sustained_memory store packed dwordx4 to their own bytes and
// come back to a sector only after 512 cycles. No sector follows another
// store, and a stream of one-beat batches keeps one batch per cycle: 16
// cycles per wave, 256 for an instruction of all sixteen. MI300X measures
// 256.0.
func TestMI300XWideStoresToOwnBytesStream(t *testing.T) {
	got := wideRoundCycles(t, widememory.Parameters{Sustained: true, Operation: "write", Footprint: "per_group"})
	if got < 256-8 || got > 256+8 {
		t.Fatalf("a dwordx4 store of all waves takes %d cycles, want 256", got)
	}
}
