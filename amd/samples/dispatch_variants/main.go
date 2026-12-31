package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/dispatchvariants"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

var variant = flag.String("variant", "bare",
	"Kernel variant (bare, unused_args, same_end, cp_end, one_read, arg_only, stencil2d_kernel).")
var launchCount = flag.Int("launch-count", 1, "Launches in the same queue (1, 16, 256, 4096).")
var gridSide = flag.Int("grid-side", 4, "Work-groups per grid dimension (1 to 16).")
var blockSide = flag.Int("block-side", 16, "Work-items per group dimension (1 to 32).")

func main() {
	flag.Parse()
	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)
	b := dispatchvariants.NewBenchmark(runtime)
	b.Variant = *variant
	b.LaunchCount = *launchCount
	b.GridSide = *gridSide
	b.BlockSide = *blockSide
	b.Arch = config.ArchType
	config.Configure(b)
	runner.AddBenchmark(b)
	if err := simulation.Initialize(); err != nil {
		panic(err)
	}
	if err := runner.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
