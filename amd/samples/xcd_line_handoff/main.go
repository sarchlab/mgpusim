package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/xcdlinehandoff"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	var p xcdlinehandoff.Parameters
	flag.IntVar(&p.PayloadKiB, "payload-kib", 512, "Manifest payload in KiB. Block handoff starts at 2048.")
	flag.IntVar(&p.WritersPerLine, "writers-per-line", 1, "Producer work-groups per 128-byte line (1, 2, or 4).")
	flag.StringVar(&p.ConsumerBuffer, "consumer-buffer", "same", "Target: producer (same) or control (other).")
	flag.StringVar(&p.ConsumerOp, "consumer-op", "read", "Consumer operation: read, read_write, or write (block only).")
	flag.StringVar(&p.Pattern, "pattern", "line_handoff", "line_handoff or block_handoff.")
	flag.StringVar(&p.ProducerOp, "producer-op", "write", "write or read_write (block only).")
	flag.IntVar(&p.BytesPerWave, "bytes-per-wave", 4096, "Block chunk size in bytes (4096 or 8192).")
	flag.IntVar(&p.Rotation, "rotation", 0, "Consumer rotation in chunks (0, 1, 2, 4, 8).")
	flag.Parse()
	if err := p.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg := sample.ParseConfig()
	sim, rt, finish := cfg.Build()
	b := xcdlinehandoff.NewBenchmark(rt)
	b.Parameters = p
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
