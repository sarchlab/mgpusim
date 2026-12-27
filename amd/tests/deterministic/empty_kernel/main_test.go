package main

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/emptykernel"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestDeterministicEmptyKernel(t *testing.T) {
	rt := new(gpuruntime.Runtime)
	if _, ok := newBenchmark(rt, arch.GCN3).(*Benchmark); !ok {
		t.Fatal("manual GCN3 runs require the gfx803 fixture")
	}

	groups, waves := *numWGFlag, *numWfPerWGFlag
	t.Cleanup(func() { *numWGFlag, *numWfPerWGFlag = groups, waves })
	for _, grid := range [][2]int{{1, 1}, {8, 4}} {
		*numWGFlag, *numWfPerWGFlag = grid[0], grid[1]
		b, ok := newBenchmark(rt, arch.CDNA3).(*emptykernel.Benchmark)
		if !ok || b.Arch != arch.CDNA3 || b.NumBlocks != grid[0] || b.BlockSize != 64*grid[1] {
			t.Fatalf("expected the CDNA3 empty kernel with %d groups of %d waves", grid[0], grid[1])
		}
	}
}
