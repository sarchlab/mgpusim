package sequentialscan

import (
	"math"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
)

func TestAllConditions(t *testing.T) {
	for _, cond := range []string{"after_h2d", "after_read", "after_read_write",
		"after_read_write_b", "after_read_h2d_a", "after_read_h2d_b"} {
		t.Run(cond, func(t *testing.T) {
			s := sim.MakeBuilder().Build()
			r := emusystem.MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithArchitecture(arch.CDNA3).Build()
			b := NewBenchmark(r)
			b.Arch = arch.CDNA3
			b.Parameters = Parameters{4096, cond}
			b.SelectGPU([]int{1})
			b.SetVerification(true)
			run := runner.New(s, r)
			run.AddBenchmark(b)
			if err := s.Initialize(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Terminate(); err != nil {
					t.Error(err)
				}
			})
			if err := run.Run(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSizeLimits(t *testing.T) {
	for _, pair := range []struct {
		size  uint64
		valid bool
	}{{0, false}, {7, false}, {4, false}, {128, true}, {132, false}, {1 << 32, true}, {math.MaxUint32 + 129, false}} {
		p := Parameters{pair.size, "after_read"}
		if valid := p.Validate() == nil; valid != pair.valid {
			t.Fatalf("size %d: valid %v", p.ArrayBytes, valid)
		}
	}
}
