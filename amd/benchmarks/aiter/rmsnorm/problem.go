package rmsnorm

import (
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type Parameters struct {
	Rows, Hidden int
	DType, Mode  string
}

//go:embed params.json
var manifest []byte

func (p Parameters) Validate() error {
	var config struct {
		Scaling struct {
			Values []int `json:"values"`
		} `json:"scaling_param"`
	}
	if err := json.Unmarshal(manifest, &config); err != nil {
		return err
	}
	if !slices.Contains(config.Scaling.Values, p.Rows) ||
		!slices.Contains([]int{1024, 4095, 4096, 8192}, p.Hidden) ||
		(p.DType != "fp16" && p.DType != "bf16") || (p.Mode != "plain" && p.Mode != "add") {
		return fmt.Errorf("aiter_rmsnorm: unsupported configuration %+v", p)
	}
	return nil
}

func (p Parameters) vectorWidth() int {
	if p.Hidden%8 == 0 {
		return 8
	}
	return 1
}

// Reproduce launch_norm and pick_dims from AITER csrc/include/rmsnorm.h.
// Grid coordinates are thread counts, including inactive rows in the last group.
func (p Parameters) geometry() ([3]uint32, [3]uint16) {
	budget := 256
	if p.Rows < 256 {
		budget = 1024
	}
	want := (p.Hidden/p.vectorWidth() + 1) / 2
	threads := 64
	for threads < want && threads < 256 {
		threads *= 2
	}
	packed := min(p.Rows, budget/threads)
	blocks := (p.Rows + packed - 1) / packed
	return [3]uint32{uint32(threads * blocks), uint32(packed), 1},
		[3]uint16{uint16(threads), uint16(packed), 1}
}

//go:embed kernels.json
var kernelData []byte

type entry struct {
	DType  string `json:"dtype"`
	Mode   string `json:"mode"`
	Width  int    `json:"width"`
	Symbol string `json:"symbol"`
}

func (p Parameters) code(path string) (*insts.KernelCodeObject, error) {
	var catalog struct {
		SHA256  string  `json:"sha256"`
		Kernels []entry `json:"kernels"`
	}
	if err := json.Unmarshal(kernelData, &catalog); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != catalog.SHA256 {
		return nil, fmt.Errorf("aiter_rmsnorm: wrong gfx942 object SHA256 for %s", path)
	}
	for _, k := range catalog.Kernels {
		if k.DType == p.DType && k.Mode == p.Mode && k.Width == p.vectorWidth() {
			co := insts.LoadKernelCodeObjectFromBytes(raw, k.Symbol)
			if co == nil || co.KernargSegmentByteSize < uint64(binary.Size(kernelArgs{})) {
				return nil, fmt.Errorf("aiter_rmsnorm: incompatible kernel %s", k.Symbol)
			}
			return co, nil
		}
	}
	return nil, fmt.Errorf("aiter_rmsnorm: missing kernel for %+v", p)
}
