package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/memorylevelbandwidth"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p memorylevelbandwidth.Parameters
	flag.StringVar(&p.Operation, "operation", "read", "Operation: read or write.")
	flag.StringVar(&p.CachePolicy, "cache-policy", "default",
		"Payload cache policy: default, or device_scope (sc1: loads miss the vector L1, stores write through L2).")
	flag.IntVar(&p.Workgroups, "workgroups", 8, "Workgroups, one per CU: 1, 8, 32, 64, 96, 128, 160, 224 or 304.")
	flag.IntVar(&p.WorkingSetMiB, "working-set-mib", 24,
		"Working set in MiB: 2, 4, 8, 16, 24, 32, 48, 64, 96, 128, 192, 256, 320, 384 or 512.")
	flag.IntVar(&p.Burst, "burst", 8, "dwordx4 instructions between vmcnt(0) waits: 8 or 32.")
	flag.IntVar(&p.Passes, "passes", 1, "Passes of ceil(128 MiB / working set) sweeps each: 1, 2 or 4.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := memorylevelbandwidth.NewBenchmark(rt)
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
