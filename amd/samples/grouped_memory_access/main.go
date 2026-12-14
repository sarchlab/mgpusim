package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/vmemgroup"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p vmemgroup.Parameters
	flag.StringVar(&p.Operation, "operation", "load", "Vector memory operation (load or store).")
	flag.IntVar(&p.OpsPerGroup, "ops-per-group", 1, "Instructions between waits.")
	flag.IntVar(&p.NumGroups, "num-groups", 64, "Number of groups.")
	flag.IntVar(&p.InstructionStrideBytes, "instruction-stride-bytes", 128, "Byte stride between instructions.")
	flag.IntVar(&p.GroupStrideBytes, "group-stride-bytes", 8192, "Byte stride between group starts.")
	flag.Parse()

	cfg := sample.ParseConfig()
	simulation, rt, finish := cfg.Build()
	bench := vmemgroup.NewBenchmark(rt)
	bench.Arch = cfg.ArchType
	bench.Parameters = p
	cfg.Configure(bench)

	run := runner.New(simulation, rt)
	run.AddBenchmark(bench)
	if err := simulation.Initialize(); err != nil {
		panic(err)
	}
	if err := run.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
