package benchmarks_test

import (
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/amdappsdk/matrixmultiplication"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
)

// The kernel only computes whole 32-wide blocks of the shared axis, so a
// shared axis X that is not a multiple of 32 used to produce zeros.
func TestMatrixMultiplicationVerifiesWhenXDiffersFromY(t *testing.T) {
	s := sim.MakeBuilder().Build()
	rt := emusystem.MakeBuilder().WithSimulation(s).WithNumGPUs(1).Build()
	b := matrixmultiplication.NewBenchmark(rt)
	b.X, b.Y, b.Z = 16, 32, 32
	b.SelectGPU([]int{1})
	b.SetVerification(true)
	r := runner.New(s, rt)
	r.AddBenchmark(b)
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	}()
	if err := r.Run(); err != nil {
		t.Fatal(err)
	}
}
