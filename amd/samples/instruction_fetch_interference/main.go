package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/diagnostics"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/diagnostics"
)

func main() {
	p := diagnostics.Parameters{Family: diagnostics.Fetch}
	flag.IntVar(&p.ProbeIterations, "probe-iterations", 64, "Number of hot loop iterations per probe wave (0..65535).")
	flag.IntVar(&p.Waves, "num-waves", 2, "Waves in one workgroup, including the interferer (2..16).")
	flag.StringVar(&p.InterfererState, "interferer-state", "cold",
		"Precondition the same targets (hot) or a separate chain (cold).")
	cmd.Run(&p)
}
