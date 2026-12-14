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
	targetBlocks = flag.Int("target-blocks", instructionpointerchase.DefaultTargetBlocks,
		"Number of distinct instruction blocks in the chain.")
	targetOrder = flag.String("target-order", instructionpointerchase.DefaultTargetOrder,
		"Order of the target addresses: sequential or shuffled.")
	passes = flag.Int("passes", instructionpointerchase.DefaultPasses, "Number of complete traversals.")
)

func main() {
	flag.Parse()

	if err := instructionpointerchase.CheckParameters(*targetBlocks, *targetOrder, *passes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)

	benchmark := instructionpointerchase.NewBenchmark(runtime)
	benchmark.Arch = config.ArchType
	benchmark.TargetBlocks = *targetBlocks
	benchmark.TargetOrder = *targetOrder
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
