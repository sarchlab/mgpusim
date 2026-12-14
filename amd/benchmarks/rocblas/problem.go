// Package rocblas runs original gfx942 column-major rocBLAS kernels.
package rocblas

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
)

type Parameters struct {
	Size       int    `json:"size"`
	Operation  string `json:"operation"`
	Transpose  string `json:"transpose"`
	BatchCount int    `json:"batch_count"`
}

type solution struct {
	Parameters
	FlagsBytes     uint64                 `json:"flags_bytes"`
	WorkspaceBytes uint64                 `json:"workspace_bytes"`
	Launches       []librarykernel.Launch `json:"launches"`
}

//go:embed solutions.json.gz
var catalogData []byte

var catalog = sync.OnceValues(func() (map[Parameters]*solution, error) {
	z, err := gzip.NewReader(bytes.NewReader(catalogData))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	var catalog struct {
		Solutions []*solution `json:"solutions"`
	}
	if err := json.NewDecoder(z).Decode(&catalog); err != nil {
		return nil, err
	}
	table := map[Parameters]*solution{}
	for _, s := range catalog.Solutions {
		if table[s.Parameters] != nil || len(s.Launches) == 0 {
			return nil, fmt.Errorf("duplicate or empty rocBLAS selection %+v", s.Parameters)
		}
		for i := range s.Launches {
			l := &s.Launches[i]
			if s.Operation == "sgemv" && s.Transpose == "N" {
				// The HIP code object places the implicit block counts at
				// offset 144 after 140 explicit bytes and four padding bytes.
				if len(l.Args) != 140 {
					return nil, fmt.Errorf("unexpected SGEMV kernarg size %d", len(l.Args))
				}
				args := make([]byte, 400)
				copy(args, l.Args)
				dims := benchmarks.NewGFX942LaunchDimensions(l.Grid, l.Workgroup)
				if _, err := binary.Encode(args[144:], binary.LittleEndian, dims); err != nil {
					return nil, err
				}
				n := uint16(1)
				if l.Grid[1] > 1 {
					n = 2
				}
				if l.Grid[2] > 1 {
					n = 3
				}
				binary.LittleEndian.PutUint16(args[208:], n)
				l.Args = args
			}
			if err := l.Validate(); err != nil {
				return nil, fmt.Errorf("rocBLAS %+v: %w", s.Parameters, err)
			}
		}
		table[s.Parameters] = s
	}
	return table, nil
})

func (p Parameters) lookup() (*solution, error) {
	table, err := catalog()
	if err != nil {
		return nil, err
	}
	s := table[p]
	if s == nil {
		return nil, fmt.Errorf("unsupported rocBLAS case %+v", p)
	}
	return s, nil
}

func (p Parameters) Validate() error {
	_, err := p.lookup()
	return err
}

func (p Parameters) dtype() string {
	if p.Operation == "sgemv" {
		return "fp32"
	}
	return "fp64"
}

// B and D have identical shape (one vector or one square matrix per batch).
func (p Parameters) elementCounts() (a, b int) {
	vectors := p.Size * p.BatchCount
	matrices := vectors * p.Size
	if p.Operation == "sgemv" {
		return matrices, vectors
	}
	return matrices, matrices
}

func (p Parameters) resultBytes() int {
	_, n := p.elementCounts()
	return n * librarydata.ByteWidth(p.dtype())
}

// Every product is an integer multiple of 1/256. With at most 2048
// products in [-1/4, 1/4], partial sums also fit exactly in FP32.
func (p Parameters) reference(batch, row, col int) float64 {
	n := p.Size
	var sum float64
	for k := range n {
		a := row + k*n
		if p.Transpose == "T" {
			a = k + row*n
		}
		b := batch*n + k
		if p.Operation == "dgemm" {
			b = k + col*n
			if p.Transpose == "NT" {
				b = col + k*n
			}
		}
		sum += float64(librarydata.Value(batch*n*n+a, 1)) * float64(librarydata.Value(b, 2))
	}
	return sum
}

func (p Parameters) verify(data []byte) error {
	if len(data) != p.resultBytes() {
		return fmt.Errorf("rocBLAS output size mismatch: %d", len(data))
	}
	dtype := p.dtype()
	width := librarydata.ByteWidth(dtype)
	cols := 1
	if p.Operation == "dgemm" {
		cols = p.Size
	}
	for b := range p.BatchCount {
		for c := range cols {
			for r := range p.Size {
				off := ((b*cols+c)*p.Size + r) * width
				v := librarydata.OutputValue(data[off:], dtype)
				if want := p.reference(b, r, c); v != want {
					return fmt.Errorf("rocBLAS mismatch at D[%d,%d,%d]: got %g want %g", b, r, c, v, want)
				}
			}
		}
	}
	return nil
}
