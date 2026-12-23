package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/diagnostics"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/diagnostics"
)

func main() {
	p := diagnostics.Parameters{Family: diagnostics.Polling}
	flag.IntVar(&p.Iterations, "iterations", 8, "Scalar reads and waits per wave (1..64).")
	flag.IntVar(&p.Blocks, "num-blocks", 1, "Single-wave workgroups (1..1152).")
	flag.IntVar(&p.Sectors, "sectors", 1, "Number of 64-byte sectors (1..64).")
	flag.StringVar(&p.Init, "init", "clean", "Previous operation on each word (clean, store, dec).")
	cmd.Run(&p)
}
