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

// scoreLimits bounds the error of simulated scores by precision. Errors are
// relative to 1 + |hardware maximum|. The README explains the values.
var scoreLimits = map[string]struct{ each, mean float64 }{
	"fp16": {each: 0.01, mean: 0.003},
	"bf16": {each: 0.05, mean: 0.015},
	"fp8":  {each: 0.1, mean: 0.035},
}

// verify checks every logit and GPU token, then compares scores with the
// hardware. A row leaves the comparison after its first different token since
// its later inputs differ.
func (b *Benchmark) verify(raw []byte) error {
	dtype := "bf16"
	if b.Precision == "fp16" {
		dtype = "fp16"
	}
	limit := scoreLimits[b.Precision]
	diverged := make([]bool, b.Batch)
	total, compared := 0.0, 0
	for i, token := range b.Tokens {
		step, row := i/b.Batch, i%b.Batch
		logits := raw[2*i*b.Vocab : 2*(i+1)*b.Vocab]
		argmax, top := int32(-1), math.Inf(-1)
		for j := range b.Vocab {
			value := librarydata.OutputValue(logits[2*j:], dtype)
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("non-finite logit at step %d row %d index %d", step, row, j)
			}
			if value > top {
				argmax, top = int32(j), value
			}
		}
		if token != argmax {
			return fmt.Errorf("step %d row %d: GPU token %d, first maximum at %d", step, row, token, argmax)
		}
		if diverged[row] {
			continue
		}
		want, peak := b.Expected.Tokens[i], b.Expected.Maxima[i]
		score := librarydata.OutputValue(logits[2*want:], dtype)
		scale := 1 + math.Abs(peak)
		scoreError := math.Abs(score-peak) / scale
		if scoreError > limit.each || (top-score)/scale > limit.each {
			return fmt.Errorf("step %d row %d: token %d score %g, reference token %d score %g (simulated score %g)",
				step, row, token, top, want, peak, score)
		}
		total += scoreError
		compared++
		diverged[row] = token != want
	}
	if mean := total / float64(compared); mean > limit.mean {
		return fmt.Errorf("mean relative score error %.4g over %d scores exceeds %g", mean, compared, limit.mean)
	}
	return nil
}
