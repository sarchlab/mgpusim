package rocfft

import (
	"bytes"
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/clocksource"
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
	buffers := map[string]rt.Ptr{}
	for i, plan := range s.Plans {
		buffers[fmt.Sprintf("plan%d", i)] = b.stage(plan.encode())
	}
	for i, radices := range s.Radices {
		buffers[fmt.Sprintf("twiddle%d", i)] = b.stage(twiddles(radices))
	}
	buffers["input"] = b.stage(b.inputBytes())
	// Match the hardware host sentinel so an unwritten bin fails verification.
	buffers["output"] = b.stage(bytes.Repeat([]byte{0xff}, b.resultBytes()))
	if s.WorkspaceBytes > 0 {
		buffers["workspace"] = b.stage(make([]byte, s.WorkspaceBytes))
	}
	b.Result = buffers["output"]
	return buffers
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("rocfft requires one gfx942 GPU")
	}
	s, err := b.lookup()
	if err != nil {
		return err
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	buffers := b.prepareBuffers(s)
	for _, l := range s.Launches {
		dir, source := clocksource.Object(b.Catalog, l.ObjectSHA256)
		l.ObjectSHA256 = source
		co, err := l.Code(dir)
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
