package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/hipblaslt"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p hipblaslt.Parameters
	flag.IntVar(&p.Size, "size", 64, "Scaling dimension in elements.")
	flag.StringVar(&p.Shape, "shape", "square", "Matrix shape in the hipBLASLt case manifest.")
	flag.StringVar(&p.DType, "dtype", "fp16", "A and B type: fp16, bf16, fp32 or fp8 (E4M3 FNUZ).")
	flag.StringVar(&p.Transpose, "transpose", "NN", "Logical transpose flags for A and B: NN, NT, TN or TT.")
	flag.StringVar(&p.Epilogue, "epilogue", "none", "Output operation: none, bias or bias_gelu.")
	flag.IntVar(&p.BatchCount, "batch-count", 1, "Strided batch count: 1, 8 or 32.")
	catalog := flag.String("catalog", os.Getenv("HIPBLASLT_CATALOG"), "Directory of gfx942 solutions and code objects.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or HIPBLASLT_CATALOG to the gfx942 solution directory")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := hipblaslt.NewBenchmark(rt)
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
