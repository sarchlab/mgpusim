package tier4

import (
	"fmt"
	"math"
	"path/filepath"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State persists the continuation, including verification data. The catalog is
// needed only while preparing the launches in the first host round.
type State struct {
	benchmarks.Progress
	Case       int
	Catalog    string
	PlanSHA256 string
	Arch       arch.Type
	Context    rt.Context
	Queue      rt.CommandQueue
	GPUs       []int
	Unified    bool
	Results    []Result
}

type Result struct {
	Name     string
	DType    string
	Size     int
	Address  rt.Ptr
	Host     rt.HostBuffer
	Expected Expectation
}

type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	runtime *rt.Runtime
}

func NewBenchmark(r *rt.Runtime) *Benchmark {
	s := &State{Context: r.Init()}
	return &Benchmark{State: s, Checkpoint: benchmarks.NewCheckpoint(s, nil), runtime: r}
}

func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }
func (b *Benchmark) SetUnifiedMemory()   { b.Unified = true }

func (b *Benchmark) stage(buffers []buffer) map[string]rt.Ptr {
	allocate := b.runtime.AllocateMemory
	if b.Unified {
		allocate = b.runtime.AllocateUnifiedMemory
	}
	addresses := make(map[string]rt.Ptr)
	for _, item := range buffers {
		addr := allocate(b.Context, uint64(item.bytes()))
		addresses[item.Name] = addr
		b.Upload(b.runtime, b.Queue, addr, item.initialBytes())
		if item.Role == "output" {
			b.Results = append(b.Results, Result{
				Name: item.Name, DType: item.DType, Size: item.bytes(), Address: addr, Expected: *item.Expected,
			})
		}
	}
	return addresses
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("tier4 requires one gfx942 GPU")
	}
	p, err := readPlan(b.Catalog, b.Case, b.PlanSHA256)
	if err != nil {
		return err
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	addresses := b.stage(p.Buffers)
	for _, l := range p.Launches {
		co, err := l.Code(filepath.Join(b.Catalog, "images"))
		if err != nil {
			return err
		}
		args, err := l.Arguments(addresses)
		if err != nil {
			return err
		}
		b.runtime.EnqueueLaunchKernel(b.Queue, co, l.Grid, l.Workgroup, &args)
	}
	return nil
}

// The release runner recognizes "verification failed" and retains the dispatch timings.
func (r *Result) verify(raw []byte) error {
	width := librarydata.ByteWidth(r.DType)
	for offset := 0; offset < len(raw); offset += width {
		v := librarydata.OutputValue(raw[offset:], r.DType)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("verification failed: %s[%d]: non-finite output", r.Name, offset/width)
		}
	}
	e := r.Expected
	for i, idx := range e.Indices {
		got := librarydata.OutputValue(raw[idx*width:], r.DType)
		want := e.Values[i]
		if math.Abs(got-want) > e.Atol+e.Rtol*math.Abs(want) {
			return fmt.Errorf("verification failed: %s[%d]: got %g, want %g (atol %g, rtol %g)",
				r.Name, idx, got, want, e.Atol, e.Rtol)
		}
	}
	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.runtime); err != nil {
		return err
	}
	switch b.Phase {
	case 0:
		if err := b.submit(); err != nil {
			return err
		}
		b.Phase = 1
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		for i := range b.Results {
			r := &b.Results[i]
			r.Host = benchmarks.Download(b.runtime, b.Queue, r.Address, r.Size)
		}
		b.Phase = 2
	case 2:
		for i := range b.Results {
			r := &b.Results[i]
			raw := make([]byte, r.Size)
			if err := benchmarks.Read(b.runtime, r.Host, raw); err != nil {
				return err
			}
			if err := r.verify(raw); err != nil {
				return fmt.Errorf("tier4 case %d: %w", b.Case, err)
			}
		}
		b.Ended = true
	}
	return nil
}
