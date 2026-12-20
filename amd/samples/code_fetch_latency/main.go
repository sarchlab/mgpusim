package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/codefetchlatency"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

var bodyOps = flag.Int("body-ops", 256,
	"The number of FMAs in the loop body; a power of two from 16 to 65536.")
var warmerImage = flag.String("warmer-image", "",
	"MI300X only. Condition instruction caches using the warmer in a linked GPU Benchmarks gfx942 HSACO.")
var loops = flag.Int("loops", 1, "How many times the kernel executes its body.")
var numBlocks = flag.Int("num-blocks", 1, "The number of thread blocks to launch.")
var threadsPerBlock = flag.Int("threads-per-block", 64,
	"The work-group (block) size; must be <= 1024.")

func main() {
	flag.Parse()

	// The flags carry their own defaults, so a zero here was asked for.
	err := codefetchlatency.CheckParameters(*bodyOps, *loops, *numBlocks, *threadsPerBlock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)

	benchmark := codefetchlatency.NewBenchmark(runtime)
	benchmark.BodyOps = *bodyOps
	benchmark.Loops = *loops
	benchmark.NumBlocks = *numBlocks
	benchmark.ThreadsPerBlock = *threadsPerBlock
	benchmark.Arch = config.ArchType
	if *warmerImage != "" {
		image, err := os.ReadFile(*warmerImage)
		if err != nil {
			panic(err)
		}
		if len(image) == 0 {
			panic("empty warmer image")
		}
		benchmark.WarmerImage = image
	}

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
