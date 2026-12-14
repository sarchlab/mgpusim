package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/cuissue"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/cuissue"
)

func main() {
	p := cuissue.Parameters{Family: cuissue.Loop}
	flag.StringVar(&p.Program, "program", "loop_only", "Instruction sequence.")
	flag.IntVar(&p.Rounds, "rounds", 8, "Loop iterations.")
	flag.IntVar(&p.WavesPerGroup, "waves-per-group", 1, "Full wavefronts in the single workgroup.")
	cmd.Run(&p)
}
