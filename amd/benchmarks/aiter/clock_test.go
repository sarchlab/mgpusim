//go:build calibration

package aiter

import (
	"bytes"
	"flag"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
)

func TestClockedTopKUsesMeasuredArgumentSize(t *testing.T) {
	previous := flag.CommandLine
	flag.CommandLine = flag.NewFlagSet("sample", flag.ContinueOnError)
	t.Cleanup(func() { flag.CommandLine = previous })
	gpu := flag.String("gpu", "mi300x", "")
	clock := flag.String("wave-clock", "", "")
	p := Parameters{Operation: TopK, Rows: 8, Experts: 8, DType: "bf16"}
	grid, group := p.geometry()
	launch := benchmarks.NewGFX942LaunchDimensions(grid, group)
	regular := p.packArgs(1, 2, 3, launch, 72)
	if len(regular) != 96 {
		t.Fatal(len(regular))
	}
	*clock = "clock.json"
	if got := p.packArgs(1, 2, 3, launch, 72); !bytes.Equal(got, regular[:72]) {
		t.Fatal("explicit-only descriptor did not use the measured ABI")
	}
	if got := p.packArgs(1, 2, 3, launch, 96); !bytes.Equal(got, regular) {
		t.Fatal("lost hidden launch dimensions")
	}
	*gpu = "mi355x"
	if got := p.packArgs(1, 2, 3, launch, 72); !bytes.Equal(got, regular) {
		t.Fatal("unexpected change to MI355X")
	}
}
