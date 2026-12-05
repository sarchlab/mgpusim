package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/cuissue"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/cuissue"
)

func main() {
	p := cuissue.Parameters{Family: cuissue.Grid}
	flag.StringVar(&p.Program, "program", "empty", "Work per wave: empty, control_read or control_write.")
	flag.IntVar(&p.Workgroups, "workgroups", 1, "Number of 256-thread workgroups.")
	cmd.Run(&p)
}
