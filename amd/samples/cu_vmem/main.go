package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/cuissue"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/cuissue"
)

func main() {
	p := cuissue.Parameters{Family: cuissue.VMem}
	flag.StringVar(&p.Operation, "operation", "read", "Payload operation or corresponding control.")
	flag.StringVar(&p.Pattern, "pattern", "reuse", "Address pattern: reuse or rotate.")
	flag.StringVar(&p.Shape, "shape", "k1_g1", "Number of instructions per wait and number of one-wave workgroups.")
	flag.IntVar(&p.Rounds, "rounds", 8, "Number of instruction groups per wave.")
	cmd.Run(&p)
}
