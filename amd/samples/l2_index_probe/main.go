package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/l2indexprobe"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p l2indexprobe.Parameters
	flag.StringVar(&p.Pattern, "pattern", "modulo", "Address pattern: modulo, xor or spread.")
	flag.StringVar(&p.Layout, "layout", "single", "Coverage: single, tile or tile_shifted.")
	flag.IntVar(&p.BaseCount, "base-count", 1, "Base count: 1..24, or 56..80, 96, 112, 128 with placement.")
	flag.StringVar(&p.Placement, "placement", "", "Hardware cohort: fast or slow (requires -slot).")
	flag.IntVar(&p.Slot, "slot", -1, "Backing offset in 2 MiB units (0..31, placement only).")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := l2indexprobe.NewBenchmark(rt)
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
