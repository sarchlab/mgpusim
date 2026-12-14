// Package miopen runs original gfx942 MIOpen convolutions and batch normalization.
package miopen

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
)

type Parameters struct {
	Size       int    `json:"size"`
	Operation  string `json:"operation"`
	KernelSize int    `json:"kernel_size"`
	Solver     string `json:"solver"`
}

type solution struct {
	Parameters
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
			return nil, fmt.Errorf("duplicate or empty MIOpen selection %+v", s.Parameters)
		}
		for i := range s.Launches {
			l := &s.Launches[i]
			for _, ref := range l.Pointers {
				if ref.Addend != 0 && (ref.Buffer != "workspace" || ref.Addend >= s.WorkspaceBytes) {
					return nil, fmt.Errorf("invalid MIOpen workspace slice %+v", ref)
				}
			}
			// Only the direct and batch normalization objects declare hidden
			// block counts. The transpose and CK kernels use explicit inputs.
			validate := l.Validate
			if s.Solver != "implicit_gemm" {
				validate = l.AddImplicitDimensions
			}
			if err := validate(); err != nil {
				return nil, fmt.Errorf("MIOpen %+v: %w", s.Parameters, err)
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
		return nil, fmt.Errorf("unsupported MIOpen case %+v", p)
	}
	return s, nil
}

func (p Parameters) Validate() error {
	_, err := p.lookup()
	return err
}

func (p Parameters) channels() int {
	if p.Operation == "conv3d" {
		return 4
	}
	return 16
}

func (p Parameters) outputs() int {
	if p.Operation == "conv3d" {
		return 8
	}
	return 16
}

func (p Parameters) depth(side int) int {
	if p.Operation == "conv3d" {
		return side
	}
	return 1
}

func (p Parameters) volume(side int) int { return p.depth(side) * side * side }

func (p Parameters) resultBytes() int { return 4 * p.outputs() * p.volume(p.Size) }

func (p Parameters) reference(i int) float64 {
	n := p.Size
	oc := i / p.volume(n)
	if p.Operation == "batchnorm" {
		x := float64(librarydata.Value(i, 1))
		scale, bias := 1+float64(librarydata.Value(oc, 3)), float64(librarydata.Value(oc, 4))
		mean, variance := float64(librarydata.Value(oc, 5)), 1+float64(librarydata.Value(oc, 6))
		return scale*(x-mean)/math.Sqrt(variance+1e-5) + bias
	}
	return p.convolve(oc, i%p.volume(n))
}

// Cross-correlation with symmetric zero padding. 2D tensors have depth one.
func (p Parameters) convolve(oc, spatial int) float64 {
	n, k := p.Size, p.KernelSize
	var y float64
	for f := range p.volume(k) {
		x := spatial%n + f%k - k/2
		r := spatial/n%n + f/k%k - k/2
		z := spatial/(n*n) + f/(k*k) - p.depth(k)/2
		if x < 0 || x >= n || r < 0 || r >= n || z < 0 || z >= p.depth(n) {
			continue
		}
		for ic := range p.channels() {
			input := ic*p.volume(n) + (z*n+r)*n + x
			weight := (oc*p.channels()+ic)*p.volume(k) + f
			y += float64(librarydata.Value(input, 1)) * float64(librarydata.Value(weight, 2))
		}
	}
	return y
}

func (p Parameters) verify(data []byte) error {
	if len(data) != p.resultBytes() {
		return fmt.Errorf("MIOpen output size mismatch: %d", len(data))
	}
	for i := range len(data) / 4 {
		got := librarydata.OutputValue(data[4*i:], "fp32")
		want := p.reference(i)
		if !(math.Abs(got-want) <= 1e-5*(1+math.Abs(want))) {
			return fmt.Errorf("MIOpen mismatch at y[%d]: got %g want %g", i, got, want)
		}
	}
	return nil
}
