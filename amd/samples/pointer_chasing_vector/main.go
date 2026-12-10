package main

import (
	"flag"
	"fmt"
	"strconv"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/cachelatencyvector"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	p := cachelatencyvector.DefaultParameters()
	flag.IntVar(&p.ArrayBytes, "array-bytes", p.ArrayBytes, "Working-set size in bytes.")
	flag.IntVar(&p.CachelineBytes, "cacheline-bytes", p.CachelineBytes, "Byte spacing between chase nodes.")
	flag.IntVar(&p.MeasureLaps, "measure-laps", p.MeasureLaps, "Timed laps used to derive the access count.")
	flag.IntVar(&p.Seed, "seed", p.Seed, "Seed for the chain permutation.")
	flag.IntVar(&p.ActiveLanes, "active-lanes", p.ActiveLanes, "Number of active lanes in one wave (1 or 64).")
	flag.Func("num-accesses", "Override the derived timed length with a positive uint32 count.", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil || n == 0 {
			return fmt.Errorf("expected a positive uint32, got %q", v)
		}
		p.NumAccesses = int(n)
		return nil
	})
	flag.StringVar(&p.InitialState, "initial-state", "", "Overwrite preparation: gpu_written or swept.")
	flag.StringVar(&p.CopyTarget, "copy-target", "", "Overwrite A (same) or B (other); both probes read A.")
	flag.Parse()

	config := sample.ParseConfig()
	// The 4 GiB chain needs room for the page tables, code and return values as well.
	config.MI300XMemoryBytes = 8 << 30
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)

	benchmark := cachelatencyvector.NewBenchmark(runtime)
	benchmark.Parameters = p
	benchmark.Arch = config.ArchType

	config.Configure(benchmark)
	runner.AddBenchmark(benchmark)

	if err := simulation.Initialize(); err != nil {
		panic(err)
	}
	if err := runner.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
