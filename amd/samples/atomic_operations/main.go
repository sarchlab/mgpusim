package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/atomicops"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p atomicops.Parameters
	flag.IntVar(&p.Ops, "ops-per-thread", 8, "Atomic attempts per thread.")
	flag.IntVar(&p.Blocks, "num-blocks", 1, "Number of workgroups.")
	flag.IntVar(&p.Threads, "threads-per-block", 256, "Workgroup size (256).")
	flag.StringVar(&p.Op, "atomic-op", "atomicAdd", "atomicAdd, atomicMin or atomicCAS.")
	flag.StringVar(&p.DataType, "datatype", "uint32", "uint32 or fp32.")
	flag.BoolVar(&p.ReturnValue, "return-value", false, "Consume old values (required for CAS).")
	flag.StringVar(&p.Pattern, "address-pattern", "shared", "shared, private, strided or grouped.")
	flag.IntVar(&p.Stride, "lane-stride-bytes", 0, "Lane stride in bytes.")
	flag.IntVar(&p.Sharing, "sharing-degree", 1, "Workgroups per shared counter array.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := atomicops.NewBenchmark(rt)
	b.Parameters = p
	b.Arch = cfg.ArchType
	cfg.Configure(b)
	run := runner.New(sim, rt)
	run.AddBenchmark(b)
	if err := sim.Initialize(); err != nil {
		panic(err)
	}
	if err := run.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
