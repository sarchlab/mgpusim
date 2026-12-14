// Package aiter runs the pinned gfx942 inference kernels.
package aiter

import (
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	RoPE    = "rope"
	SiLU    = "silu_and_mul"
	Flash   = "flash_attention"
	Paged   = "paged_attention"
	Quant   = "per_token_quant"
	TopK    = "moe_topk"
	headDim = 128
)

type Parameters struct {
	Operation      string
	Rows           int // token count, including the full context for paged decode
	Heads          int
	Width          int
	DType          string
	KVHeads, Batch int
	Experts        int
}

//go:embed rope/*.json silu_and_mul/*.json flash_attention/*.json paged_attention/*.json per_token_quant/*.json moe_topk/*.json
var manifests embed.FS

func (p Parameters) supported() bool {
	regular := p.Heads == 0 && p.Experts == 0 && p.KVHeads == 0 && p.Batch == 0
	half := p.DType == "fp16" || p.DType == "bf16"
	switch p.Operation {
	case RoPE:
		return half && (p.Heads == 8 || p.Heads == 32) && p.Width == 0 && p.KVHeads == 0 && p.Batch == 0 && p.Experts == 0
	case SiLU:
		return regular && half && (p.Width == 4096 || p.Width == 11008)
	case Quant:
		return regular && (p.DType == "fp8" || p.DType == "int8") && (p.Width == 1024 || p.Width == 4096 || p.Width == 8192)
	case TopK:
		return p.DType == "bf16" && p.Width == 0 && p.Heads == 0 && p.KVHeads == 0 &&
			p.Batch == 0 && (p.Experts == 8 || p.Experts == 64)
	case Flash, Paged:
		return p.supportedAttention()
	}
	return false
}

func (p Parameters) supportedAttention() bool {
	if p.DType != "bf16" || p.Width != 0 || p.Heads != 0 || p.Experts != 0 {
		return false
	}
	if p.Operation == Flash {
		return p.Batch == 1 && (p.KVHeads == 1 || p.KVHeads == 8)
	}
	return p.KVHeads == 1 && (p.Batch == 1 || p.Batch == 4)
}

func (p Parameters) Validate() error {
	if !p.supported() {
		return fmt.Errorf("unsupported AITER configuration %+v", p)
	}
	raw, err := manifests.ReadFile(p.Operation + "/params.json")
	if err != nil {
		return err
	}
	var config struct {
		Scaling struct {
			Values []int `json:"values"`
		} `json:"scaling_param"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return err
	}
	if !slices.Contains(config.Scaling.Values, p.Rows) {
		return fmt.Errorf("unsupported row count %d", p.Rows)
	}
	return nil
}

func (p Parameters) columns() int {
	if p.Operation == RoPE {
		return p.Heads * headDim
	}
	return p.Width
}

// On MI300X, the NEOX vector-pair candidate yields at most 2048/2 waves,
// below AITER's 304 CU * 8 * 0.5 threshold. Each row uses one wave.
// Both gate widths select eight waves and a single workgroup per row.
func (p Parameters) geometry() ([3]uint32, [3]uint16) {
	if p.Operation == Quant || p.Operation == TopK {
		threads := 256
		if p.Operation == TopK {
			threads = 64
		}
		return [3]uint32{uint32(p.Rows / p.rowsPerBlock() * threads), 1, 1}, [3]uint16{uint16(threads), 1, 1}
	}
	if p.Operation == Paged {
		return [3]uint32{256, uint32(p.Batch), 1}, [3]uint16{256, 1, 1}
	}
	if p.Operation == Flash {
		return [3]uint32{512, heads, 1}, [3]uint16{512, 1, 1}
	}
	if p.Operation == RoPE {
		return [3]uint32{256 * uint32((p.Rows+3)/4), 1, 1}, [3]uint16{256, 1, 1}
	}
	return [3]uint32{512 * uint32(p.Rows), 1, 1}, [3]uint16{512, 1, 1}
}

// RoPE has exactly 100 explicit bytes and no implicit launch fields.
type ropeArgs struct {
	Out, In, Cos, Sin, Positions      rt.Ptr
	MaxPosition, Heads, Dim, FreqDim  int32
	InputStrides, OutputStrides       [4]int32
	Sequence, ThreadsPerToken, Tokens int32
}

// SiLU reads HIP launch dimensions starting at byte 24.
type siluArgs struct {
	Out, In rt.Ptr
	Width   int32
	Limit   float32
	Launch  benchmarks.GFX942LaunchDimensions
}

func (p Parameters) code(path string) (*insts.KernelCodeObject, error) {
	data, err := manifests.ReadFile(p.Operation + "/kernels.json")
	if err != nil {
		return nil, err
	}
	var catalog struct {
		SHA256  string `json:"sha256"`
		Kernels []struct {
			DType        string `json:"dtype"`
			Symbol       string `json:"symbol"`
			Columns      int    `json:"columns"`
			RowsPerBlock int    `json:"rows_per_block"`
		} `json:"kernels"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != catalog.SHA256 {
		return nil, fmt.Errorf("aiter_%s: wrong gfx942 object SHA256 for %s", p.Operation, path)
	}
	size := binary.Size(siluArgs{})
	if p.Operation == RoPE {
		size = binary.Size(ropeArgs{})
	}
	if p.attention() {
		size = p.attentionArgSize()
	}
	if p.Operation == Quant || p.Operation == TopK {
		size = p.tokenArgSize()
	}
	for _, k := range catalog.Kernels {
		if p.Operation == Quant || p.Operation == TopK {
			if k.RowsPerBlock != p.rowsPerBlock() || k.Columns != p.tokenColumns() {
				continue
			}
		}
		if k.DType == p.DType {
			co := insts.LoadKernelCodeObjectFromBytes(raw, k.Symbol)
			if co == nil || co.KernargSegmentByteSize < uint64(size) {
				return nil, fmt.Errorf("incompatible kernel %s", k.Symbol)
			}
			return co, nil
		}
	}
	return nil, fmt.Errorf("missing AITER kernel for %+v", p)
}
