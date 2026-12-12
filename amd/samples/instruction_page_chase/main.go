package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/instructionpointerchase"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

var (
	codeRegions = flag.Int("code-regions", instructionpointerchase.DefaultCodeRegions,
		"Number of code regions touched by the fixed 64-node chain.")
	spacing = flag.Int("region-spacing-bytes", instructionpointerchase.DefaultRegionSpacing,
		"Byte spacing between neighboring code regions.")
	passes = flag.Int("passes", instructionpointerchase.DefaultPasses, "Number of complete traversals.")
)

func main() {
	flag.Parse()
	if err := instructionpointerchase.CheckPageParameters(*codeRegions, *spacing, *passes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)
	benchmark := instructionpointerchase.NewBenchmark(runtime)
	benchmark.Arch = config.ArchType
	benchmark.CodeRegions = *codeRegions
	benchmark.RegionSpacing = *spacing
	benchmark.Passes = *passes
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
