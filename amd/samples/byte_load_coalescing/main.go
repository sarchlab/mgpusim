package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/byteloadcoalescing"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	waves := flag.Int("num-waves", 1, "Wavefronts in the single work-group (1, 2, 4, 8 or 16).")
	stride := flag.Int("lane-stride-bytes", 1, "Byte stride between lanes (0, 1, 2 or multiples of 4 up to 256).")
	reads := flag.Int("reads-per-lane", byteloadcoalescing.DefaultReadsPerLane, "Loop loads per lane after priming.")
	nonTemporal := flag.Bool("non-temporal", false, "Use the non-temporal gfx942 code object.")
	flag.Parse()
	if err := byteloadcoalescing.CheckParameters(*waves, *stride, *reads); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	cfg := sample.ParseConfig()
	simulation, rt, finish := cfg.Build()
	bench := byteloadcoalescing.NewBenchmark(rt)
	bench.Arch = cfg.ArchType
	bench.NumWaves = *waves
	bench.LaneStrideBytes = *stride
	bench.ReadsPerLane = *reads
	bench.NonTemporal = *nonTemporal
	cfg.Configure(bench)

	run := runner.New(simulation, rt)
	run.AddBenchmark(bench)
	if err := simulation.Initialize(); err != nil {
		panic(err)
	}
	if err := run.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
