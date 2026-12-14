package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/miopen"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p miopen.Parameters
	flag.IntVar(&p.Size, "size", 8, "Spatial edge length.")
	flag.StringVar(&p.Operation, "operation", "conv2d", "MIOpen operation: conv2d, conv3d or batchnorm.")
	flag.IntVar(&p.KernelSize, "kernel-size", 3, "Filter edge length, or zero for batchnorm.")
	flag.StringVar(&p.Solver, "solver", "direct", "Solver family: direct, implicit_gemm, or native for batchnorm.")
	catalog := flag.String("catalog", os.Getenv("MIOPEN_CATALOG"), "Directory of extracted gfx942 code objects.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or MIOPEN_CATALOG to the gfx942 code object directory")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := miopen.NewBenchmark(rt)
	b.Parameters = p
	b.Catalog = *catalog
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
