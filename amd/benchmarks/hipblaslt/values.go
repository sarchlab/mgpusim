package hipblaslt

import (
	"fmt"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

func (p Parameters) reference(batch, row, col int) float64 {
	m, n, k := p.dimensions()
	var sum float64
	for j := range k {
		a, b := row*k+j, j*n+col
		if p.Transpose[0] == 'T' {
			a = j*m + row
		}
		if p.Transpose[1] == 'T' {
			b = col*k + j
		}
		sum += float64(librarydata.Value(batch*m*k+a, 1) * librarydata.Value(batch*n*k+b, 2))
	}
	if p.Epilogue != "none" {
		sum += float64(librarydata.Value(col, 3))
	}
	if p.Epilogue == "bias_gelu" {
		sum *= 0.5 * (1 + math.Tanh(math.Sqrt(2/math.Pi)*(sum+0.044715*sum*sum*sum)))
	}
	return sum
}

// Bound CPU reference cost on large cases, while checking every value
// of small outputs. Keep the same reference and tolerances for both.
func verificationIndices(n int, full bool) []int {
	if !full {
		return []int{0, n / 2, n - 1}
	}
	a := make([]int, n)
	for i := range a {
		a[i] = i
	}
	return a
}

func (p Parameters) verify(data []byte) error {
	m, n, _ := p.dimensions()
	dtype := p.outputType()
	width := librarydata.ByteWidth(dtype)
	if len(data) != p.BatchCount*m*n*width {
		return fmt.Errorf("invalid hipBLASLt output size %d", len(data))
	}
	full := p.BatchCount*m*n <= 4096
	rows, cols := verificationIndices(m, full), verificationIndices(n, full)
	for b := range p.BatchCount {
		for _, r := range rows {
			for _, c := range cols {
				got := librarydata.OutputValue(data[((b*m+r)*n+c)*width:], dtype)
				want := p.reference(b, r, c)
				tol := 1e-5
				if dtype == "fp16" {
					tol = .002 * (1 + math.Abs(want))
				}
				if dtype == "bf16" {
					tol = .01 * (1 + math.Abs(want))
				}
				if !(math.Abs(got-want) <= tol) {
					return fmt.Errorf("verification failed at D[%d,%d,%d]: expected %g, got %g", b, r, c, want, got)
				}
			}
		}
	}
	return nil
}
