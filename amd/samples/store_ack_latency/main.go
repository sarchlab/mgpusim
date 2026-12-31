package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/storeacklatency"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p storeacklatency.Parameters
	flag.IntVar(&p.Burst, "burst", 8, "Stores between waits, a power of two from 1 to 64.")
	flag.IntVar(&p.Waves, "waves", 1, "Wave64 waves in the workgroup (1 to 7).")
	flag.IntVar(&p.OffsetBytes, "offset-bytes", 0, "Payload offset from a 2 MiB aligned base (0 or 2048).")
	flag.IntVar(&p.KiBPerWave, "kib-per-wave", 512, "Private working set per wave in KiB (1 to 16384).")
	flag.IntVar(&p.Sweeps, "sweeps", 64, "Traversals per wave (1 to 65535).")
	flag.IntVar(&p.Workgroups, "workgroups", 1, "Number of workgroups (1 only).")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := storeacklatency.NewBenchmark(rt)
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
