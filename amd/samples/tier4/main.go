package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/tier4"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	id := flag.Int("case", 0, "Zero-based case ID from the GPU Benchmarks Tier 4 manifest.")
	catalog := flag.String("catalog", os.Getenv("TIER4_CATALOG"), "Directory containing catalog/ and images/.")
	digest := flag.String("plan-sha256", "", "Expected SHA256 of the case plan for calibration.")
	flag.Parse()
	if *id < 0 || *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or TIER4_CATALOG and choose a nonnegative -case")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	defer finish()
	b := tier4.NewBenchmark(rt)
	b.Case = *id
	b.Catalog = *catalog
	b.PlanSHA256 = *digest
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
