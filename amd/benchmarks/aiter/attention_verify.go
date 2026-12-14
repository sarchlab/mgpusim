package aiter

import (
	"fmt"
	"math"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

func attentionValue(i int, seed uint32) float64 { return 2 * float64(librarydata.Value(i, seed)) }

// reference uses logical coordinates, never the physical cache tables.
func (p Parameters) reference(b, row, h int) [dim]float64 {
	n := row + 1
	if p.Operation == Paged {
		n = p.Rows
	}
	query := ((b*p.queries()+row)*heads + h) * dim
	kh := h / (heads / p.KVHeads)
	scores := make([]float64, n)
	for t := range n {
		base := ((b*p.Rows+t)*p.KVHeads + kh) * dim
		for i := range dim {
			scores[t] += attentionValue(query+i, 1) * attentionValue(base+i, 2)
		}
		scores[t] /= math.Sqrt(dim)
	}
	peak := slices.Max(scores)
	var out [dim]float64
	sum := 0.
	for t, s := range scores {
		weight := math.Exp(s - peak)
		sum += weight
		base := ((b*p.Rows+t)*p.KVHeads + kh) * dim
		for i := range dim {
			out[i] += weight * attentionValue(base+i, 3)
		}
	}
	for i := range out {
		out[i] /= sum
	}
	return out
}

func (p Parameters) verifyAttention(out []byte) error {
	if len(out) != 2*p.elements() {
		return fmt.Errorf("attention length mismatch")
	}
	for b := range p.Batch {
		for row := range p.queries() {
			if row != 0 && row != p.queries()/2 && row != p.queries()-1 {
				continue
			}
			for h := range heads {
				base := ((b*p.queries()+row)*heads + h) * dim
				for i, want := range p.reference(b, row, h) {
					got := librarydata.OutputValue(out[2*(base+i):], "bf16")
					if !(math.Abs(got-want) <= 0.015*(1+math.Abs(want))) {
						return fmt.Errorf("attention[%d,%d,%d,%d] mismatch: got %g, want %g", b, row, h, i, got, want)
					}
				}
			}
		}
	}
	return nil
}
