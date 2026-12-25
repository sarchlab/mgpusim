package dispatchvariants

import (
	"fmt"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
)

func inputs(n int) ([]float32, []float32) {
	x, y := make([]float32, n*n), make([]float32, n*n)
	for i := range x {
		x[i] = float32((i*11+7)%31) / 32
	}
	return x, y
}

// Neither the device kernel nor this reference overwrites boundary cells.
// Each physical buffer keeps its own boundary throughout the sequence.
func stencil(x, y []float32, n int) {
	for i := 1; i < n-1; i++ {
		for j := 1; j < n-1; j++ {
			k := i*n + j
			y[k] = .5*x[k] + .1*(x[k-n]+x[k+n]+x[k-1]+x[k+1]) +
				.025*(x[k-n-1]+x[k-n+1]+x[k+n-1]+x[k+n+1])
		}
	}
}

func (b *Benchmark) verify(n int) error {
	x, y := inputs(n)
	isStencil := b.Variant == "stencil2d_kernel"
	for range b.LaunchCount {
		if isStencil {
			stencil(x, y, n)
		}
		x, y = y, x
	}
	got := make([]float32, n*n)
	for i, want := range [][]float32{x, y} {
		if err := benchmarks.Read(b.rt, b.Readbacks[i], got); err != nil {
			return err
		}
		written := isStencil && (i == 0 || b.LaunchCount > 1)
		if err := check(got, want, n, written); err != nil {
			return fmt.Errorf("%s buffer %d mismatch: %w", b.Variant, i, err)
		}
	}
	return nil
}

func check(got, want []float32, n int, written bool) error {
	for i, v := range want {
		if written && i/n > 0 && i/n < n-1 && i%n > 0 && i%n < n-1 {
			if math.Abs(float64(got[i]-v)) <= 1e-5 {
				continue
			}
		} else if math.Float32bits(got[i]) == math.Float32bits(v) {
			continue
		}
		return fmt.Errorf("index %d got %g, want %g", i, got[i], v)
	}
	return nil
}
