package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/diagnostics"
	cmd "github.com/sarchlab/mgpusim/v5/amd/samples/internal/diagnostics"
)

func main() {
	p := diagnostics.Parameters{Family: diagnostics.Matrix}
	flag.IntVar(&p.Instructions, "instructions", 256, "MFMA instructions per wave (16..65536, multiple of 16).")
	flag.IntVar(&p.Waves, "num-waves", 1, "Waves in one workgroup (1..16).")
	flag.StringVar(&p.Dtype, "dtype", "fp16", "MFMA input type (fp16, bf16, fp8).")
	flag.IntVar(&p.Chains, "chains", 1, "Interleaved FP32 accumulator chains (1 or 4).")
	cmd.Run(&p)
}
