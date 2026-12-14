package rocfft

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
)

// rocFFT passes lengths and the two sets of strides in a single
// allocation. Each of the three arrays has room for 16 indices.
// The final stride in each direction is the inter-batch distance.
type planBuffer struct {
	Width   int      `json:"width"`
	Lengths []uint64 `json:"lengths"`
	Input   []uint64 `json:"in_strides"`
	Output  []uint64 `json:"out_strides"`
}

func (p planBuffer) encode() []byte {
	data := make([]byte, 48*p.Width)
	for array, values := range [][]uint64{p.Lengths, p.Input, p.Output} {
		for i, x := range values {
			dest := data[(16*array+i)*p.Width:]
			if p.Width == 4 {
				binary.LittleEndian.PutUint32(dest, uint32(x))
			} else {
				binary.LittleEndian.PutUint64(dest, x)
			}
		}
	}
	return data
}

type solution struct {
	Parameters
	Plans          []planBuffer           `json:"plans"`
	Radices        [][]int                `json:"radices"`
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
			return nil, fmt.Errorf("duplicate or empty rocFFT selection %+v", s.Parameters)
		}
		for _, p := range s.Plans {
			if (p.Width != 4 && p.Width != 8) || len(p.Lengths) > 16 || len(p.Input) > 16 || len(p.Output) > 16 {
				return nil, fmt.Errorf("invalid rocFFT plan buffer %+v", p)
			}
		}
		for _, radices := range s.Radices {
			if len(radices) < 2 {
				return nil, fmt.Errorf("empty rocFFT twiddle plan %v", radices)
			}
		}
		for _, l := range s.Launches {
			if err := l.Validate(); err != nil {
				return nil, fmt.Errorf("rocFFT %+v: %w", s.Parameters, err)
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
		return nil, fmt.Errorf("unsupported rocFFT case %+v", p)
	}
	return s, nil
}

func (p Parameters) Validate() error {
	_, err := p.lookup()
	return err
}
