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
	flag.IntVar(&p.PayloadKiB, "payload-kib", 512, "One of the 13 hardware manifest sizes in KiB (512 through 393216).")
	flag.IntVar(&p.WritersPerLine, "writers-per-line", 1, "Producer work-groups per 128-byte line (1, 2, or 4).")
	flag.StringVar(&p.ConsumerBuffer, "consumer-buffer", "same", "Consumer target: producer buffer (same) or control (other).")
	flag.StringVar(&p.ConsumerOp, "consumer-op", "read", "Consumer operation: read or read_write (add one in place).")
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
