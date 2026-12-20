// Package diagnostics provides the common runner for the gfx942 instruction and scalar service probes.
package diagnostics

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/diagnostics"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func Run(p *diagnostics.Parameters) {
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := diagnostics.NewBenchmark(rt)
	b.Parameters, b.Arch = *p, cfg.ArchType
	cfg.Configure(b)
	r := runner.New(sim, rt)
	r.AddBenchmark(b)
	if err := sim.Initialize(); err != nil {
		panic(err)
	}
	if err := r.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
