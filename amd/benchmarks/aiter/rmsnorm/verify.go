package rmsnorm

import (
	"fmt"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

// Check the same rows as GPU Benchmarks. An exact sum is representable in
// both formats because the inputs are multiples of 1/16 in [-0.5, 0.5].
func (p Parameters) verify(out, residual []byte) error {
	size := 2 * p.Rows * p.Hidden
	if len(out) != size || (p.Mode == "add" && len(residual) != size) {
		return fmt.Errorf("RMSNorm result length mismatch")
	}
	tol := .002
	if p.DType == "bf16" {
		tol = .01
	}
	z := make([]float64, p.Hidden)
	for r := range p.Rows {
		if p.Rows*p.Hidden > 4096 && r != 0 && r != p.Rows/2 && r != p.Rows-1 {
			continue
		}
		sum := 0.
		for c := range p.Hidden {
			i := r*p.Hidden + c
			v := librarydata.Value(i, 1)
			if p.Mode == "add" {
				v += librarydata.Value(i, 3)
				got := librarydata.OutputValue(residual[2*i:], p.DType)
				if got != float64(v) {
					return fmt.Errorf("residual[%d,%d] mismatch: got %g, want %g", r, c, got, v)
				}
			}
			z[c] = float64(v)
			sum += z[c] * z[c]
		}
		inv := float32(1 / math.Sqrt(sum/float64(p.Hidden)+float64(epsilon)))
		for c, val := range z {
			want := float64(float32(val) * inv * (1 + librarydata.Value(c, 2)))
			got := librarydata.OutputValue(out[2*(r*p.Hidden+c):], p.DType)
			if !(math.Abs(got-want) <= tol*(1+math.Abs(want))) {
				return fmt.Errorf("output[%d,%d] mismatch: got %g, want %g", r, c, got, want)
			}
		}
	}
	return nil
}
