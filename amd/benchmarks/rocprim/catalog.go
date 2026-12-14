package rocprim

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
)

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
			return nil, fmt.Errorf("duplicate or empty rocPRIM selection %+v", s.Parameters)
		}
		if s.WorkspaceBytes == 0 {
			return nil, fmt.Errorf("missing rocPRIM workspace")
		}
		for _, l := range s.Launches {
			if err := l.Validate(); err != nil {
				return nil, fmt.Errorf("rocPRIM %+v: %w", s.Parameters, err)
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
		return nil, fmt.Errorf("unsupported rocPRIM case %+v", p)
	}
	return s, nil
}

func (p Parameters) Validate() error {
	_, err := p.lookup()
	return err
}
