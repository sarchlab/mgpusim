package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedstore"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedtile"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	p := stridedstore.Defaults()
	flag.StringVar(&p.Sweep, "sweep", p.Sweep, "Layout family (bytes, page or tile).")
	flag.IntVar(&p.NumWaves, "num-waves", p.NumWaves, "Wavefronts in one work-group (1, 2, 4, 8, 16).")
	flag.IntVar(&p.LaneStrideBytes, "lane-stride-bytes", p.LaneStrideBytes, "Byte stride between lanes.")
	flag.IntVar(&p.WritesPerLane, "writes-per-lane", p.WritesPerLane, "Store rounds per lane (1, 8, 64, 512).")
	flag.StringVar(&p.WaveLayout, "wave-layout", p.WaveLayout, "Wave address layout (shared or private).")
	flag.StringVar(&p.CachePolicy, "cache-policy", p.CachePolicy, "Cache policy (T or NT).")
	var tile stridedtile.Layout
	tile.Register(flag.CommandLine)
	flag.Parse()
	tile.SetDefaults(flag.CommandLine, p.Sweep)
	p.Layout = tile
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	cfg := sample.ParseConfig()
	simulation, rt, finish := cfg.Build()
	bench := stridedstore.NewBenchmark(rt)
	bench.Arch = cfg.ArchType
	bench.Parameters = p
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
