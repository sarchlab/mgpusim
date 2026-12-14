// Package tier5 shares the command-line setup for the inference samples.
package tier5

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/tier5"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func Run(benchmark string, defaultSize int) {
	p := tier5.Parameters{Benchmark: benchmark}
	flag.IntVar(&p.ModelSize, "model-size", defaultSize, "Nominal parameter count.")
	flag.StringVar(&p.Precision, "precision", "fp16", "Linear precision (fp16, bf16 or fp8).")
	flag.IntVar(&p.Batch, "batch", 1, "Number of independent sequences.")
	flag.IntVar(&p.Context, "context", 16, "Prompt tokens per sequence.")
	bundle := flag.String("bundle", os.Getenv("TIER5_BUNDLE"), "Directory with plans, images, inputs and expected outputs.")
	limit := flag.Int("tokens", 0, "Run only this many generation steps. Zero runs all planned steps.")
	plan := flag.String("plan-sha256", "", "Expected SHA256 of the measured dispatch plan.")
	expected := flag.String("expected-sha256", "", "Expected SHA256 of the hardware verification data.")
	flag.Parse()
	cfg := sample.ParseConfig()
	// Large prefill workspaces plus the contiguous KV cache exceed 4 GiB.
	cfg.MI300XMemoryBytes = 16 << 30
	sim, rt, finish := cfg.Build()
	defer finish()
	b := tier5.NewBenchmark(rt)
	b.Parameters, b.Arch = p, cfg.ArchType
	b.Bundle, b.TokenLimit = *bundle, *limit
	b.PlanSHA256, b.ExpectedSHA256 = *plan, *expected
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
	fmt.Println("Generated tokens (step-major)", b.Tokens)
}
