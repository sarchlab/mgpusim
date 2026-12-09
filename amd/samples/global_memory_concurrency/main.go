package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/globalmemoryconcurrency"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p globalmemoryconcurrency.Parameters
	flag.IntVar(&p.PayloadBytes, "payload-bytes", 65536, "Useful payload size in bytes.")
	flag.StringVar(&p.Grid, "grid", "fixed8",
		"Offered work-group grid: fixed8, fixed64, fixed256, cfd5 or custom:GROUPS:FIRST_LIMIT_WORDS:STEP_WORDS.")
	flag.StringVar(&p.Operation, "operation", "write", "Operation: read, write, control_read or control_write.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := globalmemoryconcurrency.NewBenchmark(rt)
	b.Parameters = p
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
