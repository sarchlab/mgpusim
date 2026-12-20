package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/diagnostics"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/diagnostics"
)

func main() {
	p := diagnostics.Parameters{Family: diagnostics.Service}
	flag.IntVar(&p.Iterations, "iterations", 8, "Operations and waits per wave (1..64).")
	flag.IntVar(&p.Blocks, "num-blocks", 1152, "Single-wave workgroups (1..1152).")
	flag.IntVar(&p.Sectors, "sectors", 4, "Number of 64-byte sectors (1..64).")
	flag.StringVar(&p.Operation, "operation", "dec",
		"Scalar decrement (dec), scalar load (load) or single-lane vector add of -1 (add).")
	flag.IntVar(&p.StartSector, "start-sector", 0, "Index of the first sector (0..255).")
	flag.IntVar(&p.SpacingSectors, "spacing-sectors", 1, "Distance in sectors between consecutive targets (1..255).")
	flag.IntVar(&p.Spread, "spread", 1, "Use one dword (0) or all 16 dwords (1) per sector.")
	cmd.Run(&p)
}
