package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/instructionstartup"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

var conditioner = flag.String("conditioner", instructionstartup.DefaultConditioner,
	"Instruction startup conditioner: same_pc, same_region, or different_region.")

func main() {
	flag.Parse()
	if err := instructionstartup.CheckConditioner(*conditioner); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)
	benchmark := instructionstartup.NewBenchmark(runtime)
	benchmark.Arch = config.ArchType
	benchmark.Conditioner = *conditioner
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
