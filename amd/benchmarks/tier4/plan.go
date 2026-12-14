// Package tier4 runs the original gfx942 kernels produced by the GPU
// Benchmarks DSL suite. No compiler or GPU runtime is needed at simulation time.
package tier4

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

type plan struct {
	ID       int      `json:"id"`
	DSL      string   `json:"dsl"`
	Op       string   `json:"op"`
	Size     int      `json:"size"`
	Buffers  []buffer `json:"buffers"`
	Launches []launch `json:"launches"`
}

type launch struct {
	librarykernel.Launch
	Implicit bool `json:"implicit_dims"`
}

type buffer struct {
	Name     string       `json:"name"`
	Role     string       `json:"role"`
	DType    string       `json:"dtype"`
	Elements int          `json:"elements"`
	Seed     uint32       `json:"seed"`
	Data     []byte       `json:"data"`
	Expected *Expectation `json:"expected"`
}

// Expectation contains independent reference values at logical flat indices.
type Expectation struct {
	Indices []int     `json:"indices"`
	Values  []float64 `json:"values"`
	Atol    float64   `json:"atol"`
	Rtol    float64   `json:"rtol"`
}

// The release reference pins each case in addition to the archive checksum.
// The optional digest lets developers test a new capture before publication.
func readPlan(dir string, id int, digest string) (*plan, error) {
	if id < 0 || dir == "" {
		return nil, fmt.Errorf("tier4 requires a nonnegative case ID and a catalog directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "catalog", strconv.Itoa(id)+".json"))
	if err != nil {
		return nil, err
	}
	if digest != "" && fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
		return nil, fmt.Errorf("tier4 case %d differs from the measured plan", id)
	}
	p := &plan{ID: -1}
	if err := json.Unmarshal(raw, p); err != nil {
		return nil, err
	}
	if p.ID != id || p.Op == "" || p.Size <= 0 || p.DSL == "" || len(p.Launches) == 0 {
		return nil, fmt.Errorf("missing or mismatched tier4 plan for case %d", id)
	}
	if err := p.bind(); err != nil {
		return nil, fmt.Errorf("tier4 %s %s case %d: %w", p.DSL, p.Op, id, err)
	}
	return p, nil
}

// bind validates the freshly decoded plan and appends implicit dimensions when requested.
func (p *plan) bind() error {
	lengths := make(map[string]uint64)
	addresses := make(map[string]rt.Ptr)
	for i, b := range p.Buffers {
		if b.Name == "" || lengths[b.Name] != 0 {
			return fmt.Errorf("missing or duplicate buffer name %q", b.Name)
		}
		if err := b.validate(); err != nil {
			return fmt.Errorf("buffer %s: %w", b.Name, err)
		}
		lengths[b.Name] = uint64(b.bytes())
		addresses[b.Name] = rt.Ptr(i + 1)
	}
	used := make(map[string]bool)
	for i := range p.Launches {
		l := &p.Launches[i]
		if err := l.Validate(); err != nil {
			return err
		}
		for _, ptr := range l.Pointers {
			if ptr.Addend >= lengths[ptr.Buffer] {
				return fmt.Errorf("pointer outside buffer %q", ptr.Buffer)
			}
			used[ptr.Buffer] = true
		}
		if _, err := l.Arguments(addresses); err != nil {
			return err
		}
		if l.Implicit {
			if err := l.AddImplicitDimensions(); err != nil {
				return err
			}
		}
	}
	output := false
	for _, b := range p.Buffers {
		if b.Role == "output" {
			if !used[b.Name] {
				return fmt.Errorf("output %q is never bound", b.Name)
			}
			output = true
		}
	}
	if !output {
		return fmt.Errorf("no output to verify")
	}
	return nil
}

func (b buffer) bytes() int {
	if b.DType == "i32" {
		return 4 * b.Elements
	}
	return librarydata.ByteWidth(b.DType) * b.Elements
}

func (b buffer) validate() error {
	if b.Elements <= 0 || b.Elements > math.MaxInt/4 {
		return fmt.Errorf("invalid element count %d", b.Elements)
	}
	switch b.DType {
	case "fp16", "bf16", "fp32", "fp8", "i32":
	default:
		return fmt.Errorf("unsupported element type %q", b.DType)
	}
	if b.Data != nil && b.Role != "input" {
		return fmt.Errorf("only metadata inputs may provide initial data")
	}
	if b.Data != nil && len(b.Data) != b.bytes() {
		return fmt.Errorf("metadata length differs from buffer size")
	}
	if b.Role != "output" && b.Expected != nil {
		return fmt.Errorf("unexpected verification values")
	}
	switch b.Role {
	case "input":
		if (b.DType == "i32") != (b.Data != nil) {
			return fmt.Errorf("only integer metadata inputs require explicit bytes")
		}
	case "workspace":
	case "output":
		if b.DType == "i32" || b.DType == "fp8" {
			return fmt.Errorf("unsupported output type %q", b.DType)
		}
		return b.Expected.validate(b.Elements)
	default:
		return fmt.Errorf("unsupported role %q", b.Role)
	}
	return nil
}

func (e *Expectation) validate(n int) error {
	if e == nil || len(e.Indices) == 0 || len(e.Indices) != len(e.Values) || e.Atol < 0 || e.Rtol < 0 {
		return fmt.Errorf("invalid verification samples or tolerances")
	}
	seen := map[int]bool{}
	for _, i := range e.Indices {
		if i < 0 || i >= n || seen[i] {
			return fmt.Errorf("invalid or duplicate verification index %d", i)
		}
		seen[i] = true
	}
	return nil
}

func (b buffer) initialBytes() []byte {
	if b.Data != nil {
		return b.Data
	}
	if b.Role == "input" {
		return librarydata.Input(b.DType, b.Elements, b.Seed, 0)
	}
	return make([]byte, b.bytes())
}
