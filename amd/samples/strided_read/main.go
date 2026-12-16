package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedaccess"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedtile"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	blocks := flag.Int("num-blocks", 1, "Number of work-groups sharing the read-only input.")
	sweep := flag.String("sweep", "bytes", "Layout family (bytes, page or tile).")
	waveLayout := flag.String("wave-layout", "shared", "Wave address layout (shared or private).")
	waves := flag.Int("num-waves", 1, "Wavefronts per work-group (1, 2, 4, 8 or 16).")
	stride := flag.Int("lane-stride-bytes", 4,
		"Aligned byte stride (0, multiples of 4 through 256, and larger page strides).")
	reads := flag.Int("reads-per-lane", stridedaccess.DefaultReadsPerLane, "Timed loads per lane (1, 8, 64, 512).")
	mode := flag.String("load-mode", "global", "Load instruction (global or buffer).")
	cache := flag.String("cache-swizzle", "off", "Cache bank swizzle (off or on).")
	address := flag.String("address-swizzle", "off", "Buffer address swizzle (off or on).")
	policy := flag.String("cache-policy", "T", "Cache policy (T or NT).")
	var tile stridedtile.Layout
	tile.Register(flag.CommandLine)
	flag.Parse()
	tile.SetDefaults(flag.CommandLine, *sweep)

	cfg := sample.ParseConfig()
	simulation, rt, finish := cfg.Build()
	bench := stridedaccess.NewBenchmark(rt)
	bench.Arch = cfg.ArchType
	bench.Layout = tile
	bench.NumBlocks = *blocks
	bench.Sweep = *sweep
	bench.WaveLayout = *waveLayout
	bench.NumWaves = *waves
	bench.LaneStrideBytes = *stride
	bench.ReadsPerLane = *reads
	bench.LoadMode = *mode
	configurePolicy(bench, *cache, *address, *policy)
	if err := bench.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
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

func configurePolicy(bench *stridedaccess.Benchmark, cache, address, policy string) {
	if (cache != "off" && cache != "on") || (address != "off" && address != "on") ||
		(policy != "T" && policy != "NT") {
		fmt.Fprintln(os.Stderr, "expected on/off for swizzle and T/NT for cache-policy")
		os.Exit(2)
	}
	bench.CacheSwizzle = cache == "on"
	bench.AddressSwizzle = address == "on"
	bench.NonTemporal = policy == "NT"
}
