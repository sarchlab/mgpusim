package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/rocfft"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p rocfft.Parameters
	flag.IntVar(&p.Size, "size", 64, "Transform length along each axis.")
	flag.IntVar(&p.Rank, "rank", 1, "Number of axes (1, 2 or 3).")
	flag.IntVar(&p.BatchCount, "batch-count", 1, "Independent transforms (1, or 8 for rank 1).")
	catalog := flag.String("catalog", os.Getenv("ROCFFT_CATALOG"), "Directory of extracted gfx942 code objects.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or ROCFFT_CATALOG to the gfx942 code object directory")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := rocfft.NewBenchmark(rt)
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
