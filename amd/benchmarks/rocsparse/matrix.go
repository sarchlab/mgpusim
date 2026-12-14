// Package rocsparse runs selected rocSPARSE FP32 matrix products on MI300X.
package rocsparse

import (
	"fmt"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

type Parameters struct {
	Size      int    `json:"size"`
	Operation string `json:"operation"`
	Pattern   string `json:"pattern"`
	RHS       int    `json:"rhs"`
}

// Zero-based CSR. Dense operands only use val, in row-major order.
type matrix struct {
	row, col []int32
	val      []float32
}

func (p Parameters) input(right bool) matrix {
	if right && p.RHS > 0 {
		v := make([]float32, p.Size*p.RHS)
		for i := range v {
			v[i] = librarydata.Value(i, 2)
		}
		return matrix{val: v}
	}
	x := matrix{row: []int32{0}}
	for r := range p.Size {
		start, step, count := p.Size+r-2, 1, 5
		if right {
			start, count = r, 2
		} else if p.Pattern == "irregular" {
			start = 37*r + 11
			step = [...]int{5, 7, 11, 13, 17, 19, 23, 29}[r%8]
			count = [...]int{1, 8, 3, 8, 2, 8, 4, 6}[r%8]
		}
		for j := range count {
			x.col = append(x.col, int32((start+j*step)%p.Size))
		}
		slices.Sort(x.col[x.row[r]:])
		x.row = append(x.row, int32(len(x.col)))
	}
	seed := uint32(1)
	if right {
		seed = 2
	}
	x.val = make([]float32, len(x.col))
	for i := range x.val {
		x.val[i] = 1 + librarydata.Value(i, seed)
	}
	return x
}

// Only the numeric SpGEMM stage is measured. Construct the symbolic
// output up front, merging overlapping columns without using values.
func (p Parameters) output(a, b matrix) matrix {
	if p.RHS > 0 {
		return matrix{val: make([]float32, p.Size*p.RHS)}
	}
	c := matrix{row: []int32{0}}
	for r := range p.Size {
		start := len(c.col)
		for _, k := range a.col[a.row[r]:a.row[r+1]] {
			c.col = append(c.col, b.col[b.row[k]:b.row[k+1]]...)
		}
		cols := c.col[start:]
		slices.Sort(cols)
		c.col = c.col[:start+len(slices.Compact(cols))]
		c.row = append(c.row, int32(len(c.col)))
	}
	c.val = make([]float32, len(c.col))
	return c
}

// All inputs are exact multiples of 1/16, and at most eight terms
// contribute to each entry. Every partial sum is exact in FP32.
func (p Parameters) reference() matrix {
	a, b := p.input(false), p.input(true)
	c := p.output(a, b)
	for r := range p.Size {
		for i := a.row[r]; i < a.row[r+1]; i++ {
			k := a.col[i]
			if p.RHS > 0 {
				for col := range p.RHS {
					c.val[r*p.RHS+col] += a.val[i] * b.val[int(k)*p.RHS+col]
				}
				continue
			}
			for j := b.row[k]; j < b.row[k+1]; j++ {
				index, _ := slices.BinarySearch(c.col[c.row[r]:c.row[r+1]], b.col[j])
				c.val[int(c.row[r])+index] += a.val[i] * b.val[j]
			}
		}
	}
	return c
}

func (p Parameters) verify(got matrix) error {
	want := p.reference()
	if !slices.Equal(got.row, want.row) || !slices.Equal(got.col, want.col) || len(got.val) != len(want.val) {
		return fmt.Errorf("rocSPARSE output structure mismatch")
	}
	for i, v := range want.val {
		if got.val[i] != v {
			return fmt.Errorf("rocSPARSE mismatch at C[%d]: got %g want %g", i, got.val[i], v)
		}
	}
	return nil
}
