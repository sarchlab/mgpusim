// Package hipblaslt drives gfx942 hipBLASLt kernels from a Go host. Inputs
// and device buffers are created locally, independently of the tuning host.
package hipblaslt

import "fmt"

// Parameters follows the GPU Benchmarks Tier 3 case manifest. Transpose
// describes logical row-major A and B, before swapping them for BLAS.
type Parameters struct {
	Size       int    `json:"size"`
	Shape      string `json:"shape"`
	DType      string `json:"dtype"`
	Transpose  string `json:"transpose"`
	Epilogue   string `json:"epilogue"`
	BatchCount int    `json:"batch_count"`
}

func (p Parameters) Validate() error {
	_, err := p.lookup()
	return err
}

func (p Parameters) lookup() (*solution, error) {
	table, err := catalog()
	if err != nil {
		return nil, err
	}
	s := table[p]
	if s == nil {
		return nil, fmt.Errorf("hipblaslt_gemm: configuration outside the gfx942 suite: %+v", p)
	}
	return s, nil
}

func (p Parameters) dimensions() (m, n, k int) {
	s := p.Size
	switch p.Shape {
	case "square":
		return s, s, s
	case "tall_skinny":
		return s, 256, 256
	case "short_wide":
		return 256, s, 256
	case "large_k":
		return 256, 256, s
	case "projection":
		return s, 4096, 4096
	case "qkv":
		return s, 12288, 4096
	case "ffn_up":
		return s, 11008, 4096
	case "ffn_down":
		return s, 4096, 11008
	case "qk":
		return s, s, 128
	case "pv":
		return s, 128, s
	default:
		panic("unknown hipBLASLt matrix shape")
	}
}

func (p Parameters) outputType() string {
	if p.DType == "fp8" {
		return "fp16"
	}
	return p.DType
}

func byteWidth(dtype string) int {
	switch dtype {
	case "fp8":
		return 1
	case "fp16", "bf16":
		return 2
	case "fp32":
		return 4
	default:
		panic("unknown hipBLASLt element type")
	}
}
