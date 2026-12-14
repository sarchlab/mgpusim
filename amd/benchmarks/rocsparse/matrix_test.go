package rocsparse

import (
	"slices"
	"testing"
)

func TestCSRPatterns(t *testing.T) {
	for _, patterns := range []struct {
		name  string
		first []int32
	}{
		{"banded", []int32{0, 1, 2, 30, 31}},
		{"irregular", []int32{11}},
	} {
		p := Parameters{32, "spgemm_numeric", patterns.name, 0}
		a, b := p.input(false), p.input(true)
		if len(a.col) != 5*p.Size || !slices.Equal(a.col[:a.row[1]], patterns.first) {
			t.Fatal(a)
		}
		if !slices.Equal(b.col[len(b.col)-2:], []int32{0, 31}) {
			t.Fatal(b)
		}
		c := p.output(a, b)
		for r := range p.Size {
			cols := c.col[c.row[r]:c.row[r+1]]
			if len(cols) > 16 || !slices.IsSorted(cols) {
				t.Fatal(cols)
			}
			for i := 1; i < len(cols); i++ {
				if cols[i-1] == cols[i] {
					t.Fatal(cols)
				}
			}
		}
	}
}

func TestProducts(t *testing.T) {
	for _, p := range []Parameters{
		{32, "spmv", "banded", 1}, {32, "spmm", "irregular", 16}, {32, "spgemm_numeric", "irregular", 0},
	} {
		a, b := p.input(false), p.input(true)
		c := p.output(a, b)
		// Independent dense dot product for every output element.
		for row := range p.Size {
			n := p.RHS
			if n == 0 {
				n = int(c.row[row+1] - c.row[row])
			}
			for j := range n {
				idx := row*p.RHS + j
				col := j
				if p.RHS == 0 {
					idx = int(c.row[row]) + j
					col = int(c.col[idx])
				}
				for k := range p.Size {
					c.val[idx] += at(a, row, k, 0) * at(b, k, col, p.RHS)
				}
			}
		}
		if err := p.verify(c); err != nil {
			t.Fatal(err)
		}
		if p.RHS == 0 {
			c.col[0]++
			if p.verify(c) == nil {
				t.Fatal("corrupted column accepted")
			}
			c.col[0]--
		}
		c.val[len(c.val)-1]++
		if p.verify(c) == nil {
			t.Fatal("corrupted value accepted")
		}
	}
}
func at(x matrix, row, col, rhs int) float32 {
	if rhs != 0 {
		return x.val[row*rhs+col]
	}
	for i := x.row[row]; i < x.row[row+1]; i++ {
		if int(x.col[i]) == col {
			return x.val[i]
		}
	}
	return 0
}
