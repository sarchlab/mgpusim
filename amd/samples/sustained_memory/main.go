package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/widememory"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/widememory"
)

func main() {
	p := widememory.Parameters{Sustained: true}
	flag.StringVar(&p.Operation, "operation", "read", "Global memory operation: read or write.")
	flag.IntVar(&p.NumWaves, "num-waves", 1, "Wavefronts in the single workgroup.")
	flag.IntVar(&p.Burst, "burst", 1, "Independent dwordx4 instructions issued per wait (0 waits only at the end).")
	flag.StringVar(&p.Footprint, "footprint", "per_group", "32 KiB per_group or per_wave.")
	flag.IntVar(&p.Count, "instructions-per-lane", 64, "Total vector memory instructions per lane.")
	cmd.Run(&p)
}
