package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/rocblas"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p rocblas.Parameters
	flag.IntVar(&p.Size, "size", 64, "Scaling dimension in elements.")
	flag.StringVar(&p.Operation, "operation", "sgemv", "rocBLAS operation: sgemv or dgemm.")
	flag.StringVar(&p.Transpose, "transpose", "N", "Column-major transpose: N or T for SGEMV, NN or NT for DGEMM.")
	flag.IntVar(&p.BatchCount, "batch-count", 1, "SGEMV batch count: 1 or 8. DGEMM requires 1.")
	catalog := flag.String("catalog", os.Getenv("ROCBLAS_CATALOG"), "Directory of extracted gfx942 code objects.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or ROCBLAS_CATALOG to the gfx942 code object directory")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := rocblas.NewBenchmark(rt)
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
