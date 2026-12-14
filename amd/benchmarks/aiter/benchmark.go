package aiter

import (
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

type State struct {
	benchmarks.Progress
	Parameters
	Object  string
	Arch    arch.Type
	Context rt.Context
	Queue   rt.CommandQueue
	GPUs    []int
	Unified bool
	Out     rt.Ptr
	Result  rt.HostBuffer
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
		return fmt.Errorf("AITER requires one gfx942 GPU")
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
	grid, group := b.geometry()
	if b.attention() {
		args := b.attentionArgs()
		b.runtime.EnqueueLaunchKernel(b.Queue, co, grid, group, &args)
		return nil
	}
	launch := benchmarks.NewGFX942LaunchDimensions(grid, group)
	n := b.Rows * b.columns()
	input := n
	if b.Operation == SiLU {
		input *= 2
	}
	in := b.stage(librarydata.ScaledInput(b.DType, input, 1, 4, 0))
	b.Out = b.stage(make([]byte, 2*n))
	if b.Operation == RoPE {
		cos, sin, positions := rotaryTables(b.Rows)
		rows, cols := int32(b.Rows), int32(b.columns())
		strides := [4]int32{cols, cols, headDim, 1}
		args := ropeArgs{
			Out: b.Out, In: in, Cos: b.stage(cos), Sin: b.stage(sin), Positions: b.stage(positions),
			MaxPosition: rows, Heads: int32(b.Heads), Dim: headDim, FreqDim: 64,
			InputStrides: strides, OutputStrides: strides, Sequence: rows,
			ThreadsPerToken: 64, Tokens: rows,
		}
		b.runtime.EnqueueLaunchKernel(b.Queue, co, grid, group, &args)
	} else {
		args := siluArgs{Out: b.Out, In: in, Width: int32(b.Width), Launch: launch}
		b.runtime.EnqueueLaunchKernel(b.Queue, co, grid, group, &args)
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
	size := b.elements() * 2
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
		b.Phase = 2
	case 2:
		out := make([]byte, size)
		if err := benchmarks.Read(b.runtime, b.Result, out); err != nil {
			return err
		}
		if err := b.verify(out); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
