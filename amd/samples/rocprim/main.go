package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/rocprim"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p rocprim.Parameters
	flag.IntVar(&p.Size, "size", 1024, "Number of uint32 operands.")
	flag.StringVar(&p.Operation, "operation", "reduce",
		"Device primitive: reduce, inclusive_scan, radix_sort_keys or histogram_even.")
	catalog := flag.String("catalog", os.Getenv("ROCPRIM_CATALOG"), "Directory of extracted gfx942 code objects.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *catalog == "" {
		fmt.Fprintln(os.Stderr, "set -catalog or ROCPRIM_CATALOG to the gfx942 code object directory")
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := rocprim.NewBenchmark(rt)
	b.Parameters = p
	b.Catalog = *catalog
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
