package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/diagnostics"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/diagnostics"
)

func main() {
	p := diagnostics.Parameters{Family: diagnostics.MemoryReturn}
	flag.IntVar(&p.ProbeLoads, "probe-loads", 16, "Loads per probe after priming (0..256, burst 0..14).")
	flag.StringVar(&p.Mode, "mode", "wave",
		"Place the probe in other waves (wave), the same wave (burst), or another workgroup (group).")
	flag.StringVar(&p.Path, "path", "vector", "Load path (scalar or vector, burst requires vector).")
	flag.IntVar(&p.Waves, "num-waves", 2, "Waves in the dispatch (wave 2/4/8/16, burst 1, group 2).")
	flag.IntVar(&p.ProbeLane, "probe-lane", 0, "Active probe lane (0, also 1/4/16/32 for two vector waves, 1 for burst).")
	flag.StringVar(&p.InterfererState, "interferer-state", "cold",
		"Prime the measured chain (hot) or a disjoint chain (cold).")
	cmd.Run(&p)
}
