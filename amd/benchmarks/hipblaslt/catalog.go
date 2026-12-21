package hipblaslt

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
)

// A solution describes a particular hipBLASLt algorithm, not a recording
// of GPU memory. Each pointer slot in Args is empty until launch time.
type solution struct {
	tileM, tileN, depthU int
	Parameters
	WorkspaceBytes    uint64 `json:"workspace_bytes"`
	SynchronizerBytes uint64 `json:"synchronizer_bytes"`
	StreamKFlagsBytes uint64 `json:"stream_k_flags_bytes"`
	librarykernel.Launch
}

//go:embed solutions.json.gz
var catalogData []byte

var catalog = sync.OnceValues(func() (map[Parameters]*solution, error) {
	z, err := gzip.NewReader(bytes.NewReader(catalogData))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	data, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	var image struct {
		Solutions []*solution `json:"solutions"`
	}
	if err = json.Unmarshal(data, &image); err != nil {
		return nil, err
	}
	lookup := make(map[Parameters]*solution, len(image.Solutions))
	for _, s := range image.Solutions {
		if lookup[s.Parameters] != nil {
			return nil, fmt.Errorf("duplicate hipBLASLt configuration %+v", s.Parameters)
		}
		if err = s.Launch.Validate(); err != nil {
			return nil, fmt.Errorf("hipBLASLt solution %+v: %w", s.Parameters, err)
		}
		// The pinned TensileLite symbols encode MT{MacroTile0}x{MacroTile1}x{DepthU}.
		_, tile, ok := strings.Cut(s.Kernel, "_MT")
		// The column-major Tensile launch computes the transpose of our
		// row-major output, so its first tile axis is our N axis.
		if _, err := fmt.Sscanf(tile, "%dx%dx%d_", &s.tileN, &s.tileM, &s.depthU); !ok || err != nil ||
			min(s.tileM, s.tileN, s.depthU) <= 0 {
			return nil, fmt.Errorf("missing Tensile macro tile for %+v", s.Parameters)
		}
		lookup[s.Parameters] = s
	}
	return lookup, nil
})
