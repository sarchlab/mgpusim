package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/aiter/rmsnorm"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p rmsnorm.Parameters
	flag.IntVar(&p.Rows, "rows", 1, "Number of token rows.")
	flag.IntVar(&p.Hidden, "hidden", 4096, "Number of elements in each row.")
	flag.StringVar(&p.DType, "dtype", "fp16", "Tensor format: fp16 or bf16.")
	flag.StringVar(&p.Mode, "mode", "plain", "plain or add (out-of-place residual).")
	object := flag.String("object", os.Getenv("AITER_RMSNORM_HSACO"), "Path to the pinned gfx942 AITER code object.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *object == "" {
		fmt.Fprintln(os.Stderr, "set -object or AITER_RMSNORM_HSACO")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := rmsnorm.NewBenchmark(rt)
	b.Parameters = p
	b.Object = *object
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
