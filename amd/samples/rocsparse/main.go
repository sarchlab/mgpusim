package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/rocsparse"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p rocsparse.Parameters
	flag.IntVar(&p.Size, "size", 64, "Square CSR matrix dimension.")
	flag.StringVar(&p.Operation, "operation", "spmv", "Product: spmv, spmm or spgemm_numeric.")
	flag.StringVar(&p.Pattern, "pattern", "banded", "CSR row pattern: banded or irregular.")
	flag.IntVar(&p.RHS, "rhs", 1, "Right-hand columns: 1 for SpMV, 16 or 64 for SpMM, 0 for SpGEMM.")
	catalog := flag.String("catalog", os.Getenv("ROCSPARSE_CATALOG"), "Directory of extracted gfx942 code objects.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or ROCSPARSE_CATALOG to the gfx942 code object directory")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := rocsparse.NewBenchmark(rt)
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
