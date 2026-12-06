package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/widememory"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/widememory"
)

func main() {
	p := widememory.Parameters{}
	flag.StringVar(&p.Operation, "operation", "read", "Global memory operation: read or write.")
	flag.IntVar(&p.NumWaves, "num-waves", 1, "Wavefronts in the single workgroup.")
	flag.IntVar(&p.Width, "dwords-per-lane", 1, "Dwords per lane per round (8 uses two dwordx4).")
	flag.IntVar(&p.Stride, "lane-stride-bytes", 4, "Address stride between adjacent lanes.")
	flag.IntVar(&p.Count, "rounds", 64, "Memory rounds per lane, each followed by one wait.")
	cmd.Run(&p)
}
