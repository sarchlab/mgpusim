// Package rocprim executes MI300X primitives with unsigned 32-bit operands.
package rocprim

import (
	"fmt"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

type Parameters struct {
	Size      int    `json:"size"`
	Operation string `json:"operation"`
}

func (p Parameters) input() []uint32 {
	values := make([]uint32, p.Size)
	for i := range values {
		values[i] = librarydata.Hash(i, 1)
		if p.Operation == "histogram_even" {
			values[i] &= 255
		}
	}
	return values
}

func (p Parameters) outputCount() int {
	switch p.Operation {
	case "reduce":
		return 1
	case "histogram_even":
		return 256
	default:
		return p.Size
	}
}

// Both sums use the device's modulo-2^32 arithmetic.
func (p Parameters) reference() []uint32 {
	x := p.input()
	switch p.Operation {
	case "histogram_even":
		bins := make([]uint32, 256)
		for _, v := range x {
			bins[v]++
		}
		return bins
	case "radix_sort_keys":
		slices.Sort(x)
		return x
	case "reduce", "inclusive_scan":
		for i := 1; i < len(x); i++ {
			x[i] += x[i-1]
		}
		if p.Operation == "reduce" {
			return x[len(x)-1:]
		}
		return x
	default:
		panic("unexpected rocPRIM operation")
	}
}

func (p Parameters) verify(got []uint32) error {
	if len(got) != p.outputCount() {
		return fmt.Errorf("rocPRIM result count mismatch: %d", len(got))
	}
	for i, want := range p.reference() {
		if got[i] != want {
			return fmt.Errorf("rocPRIM mismatch at output[%d]: got %d want %d", i, got[i], want)
		}
	}
	return nil
}
