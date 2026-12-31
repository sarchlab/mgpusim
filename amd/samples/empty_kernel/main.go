package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/emptykernel"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

var numBlocks = flag.Int("num-blocks", 1,
	"Number of work-groups in the empty grid (scaling axis).")
var blockSize = flag.Int("block-size", 256,
	"Work-items per work-group.")

var launchCount = flag.Int("launch-count", 1, "Number of launches on the same queue.")
var launchSequence = flag.String("launch-sequence", "", "Three-launch kernel sequence (AAA, ABA, or BAA).")
var syncMode = flag.String("sync-mode", "each", "Drain after each launch (each) or after the sequence (end).")
var streamIndex = flag.Int("stream-index", 0, "Select MI300X HIP stream 2 or 4 of 8, or 0 for the legacy queue.")

var fenceScope = flag.String("fence-scope", "", "HIP acquire and release scope for the sequence (agent or system).")

var releaseFence = flag.String("release-fence", "",
	"Explicit AQL release fence (none, agent, system). Empty uses the runtime default.")

func main() {
	flag.Parse()

	config := sample.ParseConfig()
	if *streamIndex != 0 && config.GPUType != "mi300x" {
		panic("-stream-index requires -gpu=mi300x")
	}
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)

	benchmark := emptykernel.NewBenchmark(runtime)
	benchmark.NumBlocks = *numBlocks
	benchmark.BlockSize = *blockSize
	benchmark.LaunchCount = *launchCount
	benchmark.LaunchSequence = *launchSequence
	benchmark.FenceScope = *fenceScope
	benchmark.SyncMode = *syncMode
	benchmark.StreamIndex = *streamIndex
	benchmark.ReleaseFence = *releaseFence
	benchmark.Arch = config.ArchType

	config.Configure(benchmark)
	runner.AddBenchmark(benchmark)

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
