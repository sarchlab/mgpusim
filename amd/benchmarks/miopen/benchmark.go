package miopen

import (
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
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

func (b *Benchmark) stage(data []byte) rt.Ptr {
	buf := b.alloc(uint64(len(data)))
	b.Upload(b.runtime, b.Queue, buf, data)
	return buf
}

func (b *Benchmark) prepareBuffers(s *solution) map[string]rt.Ptr {
	buffers := map[string]rt.Ptr{
		"x": b.stage(librarydata.Input("fp32", b.channels()*b.volume(b.Size), 1, 0)),
		"y": b.stage(make([]byte, b.resultBytes())),
	}
	if b.Operation == "batchnorm" {
		buffers["scale"] = b.stage(librarydata.Input("fp32", b.channels(), 3, 1))
		buffers["bias"] = b.stage(librarydata.Input("fp32", b.channels(), 4, 0))
		buffers["mean"] = b.stage(librarydata.Input("fp32", b.channels(), 5, 0))
		buffers["variance"] = b.stage(librarydata.Input("fp32", b.channels(), 6, 1))
	} else {
		weights := b.outputs() * b.channels() * b.volume(b.KernelSize)
		buffers["w"] = b.stage(librarydata.Input("fp32", weights, 2, 0))
	}
	if s.WorkspaceBytes > 0 {
		buffers["workspace"] = b.alloc(s.WorkspaceBytes)
	}
	b.Result = buffers["y"]
	return buffers
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("miopen requires one gfx942 GPU")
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
		b.Output = benchmarks.Download(b.runtime, b.Queue, b.Result, b.resultBytes())
		b.Phase = 2
	case 2:
		got := make([]byte, b.resultBytes())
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
