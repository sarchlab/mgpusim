package tier5

import (
	"fmt"
	"math"
	"path/filepath"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

// Expectation contains the hardware's selected token and its score at each
// (generation step, batch row). These values never feed a kernel.
type Expectation struct {
	Tokens []int32   `json:"tokens"`
	Maxima []float64 `json:"maxima"`
}

func (b *Benchmark) loadExpected(p *plan) error {
	if err := readJSON(filepath.Join(b.Bundle, "expected"), p.ID, b.ExpectedSHA256, &b.Expected); err != nil {
		return err
	}
	n := p.Generated * p.Batch
	if len(b.Expected.Tokens) != n || len(b.Expected.Maxima) != n {
		return fmt.Errorf("case %d requires %d reference tokens and maxima", p.ID, n)
	}
	for _, id := range b.Expected.Tokens {
		if id < 0 || int(id) >= p.Vocab {
			return fmt.Errorf("reference token %d outside vocabulary", id)
		}
	}
	return nil
}

func (b *Benchmark) verify(raw []byte) error {
	dtype, tolerance := "fp16", 0.002
	if b.Precision != "fp16" {
		dtype, tolerance = "bf16", 0.01
	}
	for i, token := range b.Tokens {
		row := raw[2*i*b.Vocab : 2*(i+1)*b.Vocab]
		argmax, score := int32(-1), math.Inf(-1)
		for j := range b.Vocab {
			value := librarydata.OutputValue(row[2*j:], dtype)
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("non-finite logit at step %d row %d index %d", i/b.Batch, i%b.Batch, j)
			}
			if value > score {
				argmax, score = int32(j), value
			}
		}
		if token != argmax {
			return fmt.Errorf("step %d row %d: GPU token %d, first maximum at %d", i/b.Batch, i%b.Batch, token, argmax)
		}
		want, peak := b.Expected.Tokens[i], b.Expected.Maxima[i]
		if token != want || math.Abs(score-peak) > tolerance*(1+math.Abs(peak)) {
			return fmt.Errorf("step %d row %d: token %d score %g, reference token %d score %g (simulated score %g)",
				i/b.Batch, i%b.Batch, token, score, want, peak, librarydata.OutputValue(row[2*want:], dtype))
		}
	}
	return nil
}
