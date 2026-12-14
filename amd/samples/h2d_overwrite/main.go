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
	var p globalmemoryconcurrency.OverwriteParameters
	flag.IntVar(&p.PayloadMiB, "payload-mib", 48, "Size of each target in MiB.")
	flag.StringVar(&p.Grid, "grid", "cfd5", "Probe grid: cfd5 or fixed8.")
	flag.StringVar(&p.InitialState, "initial-state", "gpu_written", "Target history: gpu_written or swept.")
	flag.StringVar(&p.CopyTarget, "copy-target", "same", "Destination of the host copy: same or other.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := globalmemoryconcurrency.NewOverwrite(rt)
	b.OverwriteParameters = p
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
