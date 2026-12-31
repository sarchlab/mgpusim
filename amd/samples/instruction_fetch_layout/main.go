package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/instructionfetchlayout"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p instructionfetchlayout.Parameters
	flag.IntVar(&p.ShiftBytes, "shift-bytes", 0, "Byte shift of the GEMM setup (0, 64, 128, 256, 508, 512, 516, 768).")
	flag.IntVar(&p.Workgroups, "workgroups", 1, "Workgroups per launch (1 or 16).")
	flag.IntVar(&p.WavesPerGroup, "waves-per-group", 4, "Waves per workgroup (4 only).")
	flag.IntVar(&p.LaunchCount, "launch-count", 2, "Synchronized launches (2 only).")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := instructionfetchlayout.NewBenchmark(rt)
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
