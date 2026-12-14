// Package aiter runs AITER samples.
package aiter

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/aiter"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func parameters(operation string) *aiter.Parameters {
	p := aiter.Parameters{Operation: operation}
	switch operation {
	case aiter.Paged, aiter.Flash:
		p.Batch, p.KVHeads, p.DType = 1, 1, "bf16"
		if operation == aiter.Paged {
			flag.IntVar(&p.Rows, "context", 16, "Context length per sequence.")
			flag.IntVar(&p.Batch, "batch", 1, "Number of sequences.")
		} else {
			flag.IntVar(&p.Rows, "tokens", 16, "Sequence length.")
			flag.IntVar(&p.KVHeads, "kv_heads", 1, "Key and value heads.")
		}
	case aiter.Quant:
		flag.IntVar(&p.Rows, "rows", 1, "Number of token rows.")
		flag.IntVar(&p.Width, "width", 1024, "Input elements per token.")
		flag.StringVar(&p.DType, "dtype", "fp8", "Quantized output: fp8 or int8.")
	case aiter.TopK:
		flag.IntVar(&p.Rows, "rows", 1, "Number of token rows.")
		flag.IntVar(&p.Experts, "experts", 8, "Number of experts.")
		flag.StringVar(&p.DType, "dtype", "bf16", "Input format: bf16.")
	default:
		flag.IntVar(&p.Rows, "rows", 1, "Number of token rows.")
		if operation == aiter.RoPE {
			flag.IntVar(&p.Heads, "heads", 8, "Attention heads per token.")
		} else {
			flag.IntVar(&p.Width, "width", 4096, "Output elements per token.")
		}
		flag.StringVar(&p.DType, "dtype", "fp16", "Tensor format: fp16 or bf16.")
	}
	return &p
}

func Run(operation string) {
	p := parameters(operation)
	env := "AITER_" + strings.ToUpper(operation) + "_HSACO"
	object := flag.String("object", os.Getenv(env), "Path to the pinned gfx942 AITER code object.")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *object == "" {
		fmt.Fprintln(os.Stderr, "set -object or", env)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := aiter.NewBenchmark(rt)
	b.Parameters = *p
	b.Object = *object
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
