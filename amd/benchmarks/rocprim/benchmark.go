package rocprim

import (
	"bytes"
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State retains only the host continuation. Once the launches are enqueued,
// the runtime owns immutable snapshots and no catalog is needed to verify.
type State struct {
	benchmarks.Progress
	Parameters
	Catalog string
	Arch    arch.Type
	Context rt.Context
	Queue   rt.CommandQueue
	GPUs    []int
	Unified bool
	Result  rt.Ptr
	Output  rt.HostBuffer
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

func (b *Benchmark) alloc(size uint64) rt.Ptr {
	allocate := b.runtime.AllocateMemory
	if b.Unified {
		allocate = b.runtime.AllocateUnifiedMemory
	}
	return allocate(b.Context, size)
}

func (b *Benchmark) prepareBuffers(s *solution) map[string]rt.Ptr {
	input := b.alloc(uint64(4 * b.Size))
	b.Upload(b.runtime, b.Queue, input, b.input())
	n := 4 * b.outputCount()
	b.Result = b.alloc(uint64(n))
	b.Upload(b.runtime, b.Queue, b.Result, bytes.Repeat([]byte{0xff}, n))
	// All dispatches in one operation share the same scratch allocation.
	scratch := b.alloc(s.WorkspaceBytes)
	b.Upload(b.runtime, b.Queue, scratch, make([]byte, s.WorkspaceBytes))
	return map[string]rt.Ptr{"input": input, "output": b.Result, "workspace": scratch}
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("rocprim requires one gfx942 GPU")
	}
	s, err := b.lookup()
	if err != nil {
		return err
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	buffers := b.prepareBuffers(s)
	for _, l := range s.Launches {
		co, err := l.Code(b.Catalog)
		if err != nil {
			return err
		}
		args, err := l.Arguments(buffers)
		if err != nil {
			return err
		}
		b.runtime.EnqueueLaunchKernel(b.Queue, co, l.Grid, l.Workgroup, &args)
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
		b.Output = benchmarks.Download(b.runtime, b.Queue, b.Result, 4*b.outputCount())
		b.Phase = 2
	case 2:
		got := make([]uint32, b.outputCount())
		if err := benchmarks.Read(b.runtime, b.Output, got); err != nil {
			return err
		}
		if err := b.verify(got); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
