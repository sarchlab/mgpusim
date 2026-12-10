package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/sequentialscan"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p sequentialscan.Parameters
	flag.Uint64Var(&p.ArrayBytes, "array-bytes", 4096, "Buffer size in bytes. Read one dword per 128-byte line.")
	flag.StringVar(&p.Condition, "condition", "after_h2d",
		"Access history: after_h2d, after_read, after_read_write, after_read_write_b, after_read_h2d_a, or after_read_h2d_b.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	cfg.MI300XMemoryBytes = 8 << 30
	sim, rt, finish := cfg.Build()
	b := sequentialscan.NewBenchmark(rt)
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
