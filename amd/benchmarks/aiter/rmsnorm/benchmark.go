// Package rmsnorm launches AITER's gfx942 RMS normalization kernels.
package rmsnorm

import (
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const epsilon float32 = 1e-5

// AITER rmsnorm_opus_kernel uses 60 explicit bytes, then a 4-byte pad
// before the implicit HIP grid fields. Runtime zero-fills the remaining tail.
type kernelArgs struct {
	Out, In, Weight, Residual, ResidualOut rt.Ptr
	Epsilon                                float32
	Rows, Hidden, Stride, ModelSensitive   int32
	Padding                                uint32
	Launch                                 benchmarks.GFX942LaunchDimensions
}

type State struct {
	benchmarks.Progress
	Parameters
	Object           string
	Arch             arch.Type
	Context          rt.Context
	Queue            rt.CommandQueue
	GPUs             []int
	Unified          bool
	Out, ResidualOut rt.Ptr
	Result, Residual rt.HostBuffer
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

func (b *Benchmark) stage(data []byte) rt.Ptr {
	alloc := b.runtime.AllocateMemory
	if b.Unified {
		alloc = b.runtime.AllocateUnifiedMemory
	}
	ptr := alloc(b.Context, uint64(len(data)))
	b.Upload(b.runtime, b.Queue, ptr, data)
	return ptr
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("aiter_rmsnorm requires one gfx942 GPU")
	}
	if err := b.Validate(); err != nil {
		return err
	}
	co, err := b.code(b.Object)
	if err != nil {
		return err
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	n := b.Rows * b.Hidden
	grid, group := b.geometry()
	args := kernelArgs{
		In:     b.stage(librarydata.Input(b.DType, n, 1, 0)),
		Weight: b.stage(librarydata.Input(b.DType, b.Hidden, 2, 1)),

		Epsilon: epsilon, Rows: int32(b.Rows), Hidden: int32(b.Hidden), Stride: int32(b.Hidden),
		Launch: benchmarks.NewGFX942LaunchDimensions(grid, group),
	}
	if b.Mode == "add" {
		args.Residual = b.stage(librarydata.Input(b.DType, n, 3, 0))
	}
	args.Out = b.stage(make([]byte, 2*n))
	if b.Mode == "add" {
		args.ResidualOut = b.stage(make([]byte, 2*n))
	}
	b.Out, b.ResidualOut = args.Out, args.ResidualOut
	b.runtime.EnqueueLaunchKernel(b.Queue, co, grid, group, &args)
	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.runtime); err != nil {
		return err
	}
	size := b.Rows * b.Hidden * 2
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
		b.Result = benchmarks.Download(b.runtime, b.Queue, b.Out, size)
		if b.Mode == "add" {
			b.Residual = benchmarks.Download(b.runtime, b.Queue, b.ResidualOut, size)
		}
		b.Phase = 2
	case 2:
		out := make([]byte, size)
		if err := benchmarks.Read(b.runtime, b.Result, out); err != nil {
			return err
		}
		var residual []byte
		if b.Mode == "add" {
			residual = make([]byte, size)
			if err := benchmarks.Read(b.runtime, b.Residual, residual); err != nil {
				return err
			}
		}
		if err := b.verify(out, residual); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
