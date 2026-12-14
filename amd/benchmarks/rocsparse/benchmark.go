package rocsparse

import (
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
	Result  [3]rt.Ptr
	Counts  [3]int
	Output  [3]rt.HostBuffer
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

func (b *Benchmark) stage(prefix string, x matrix, buffers map[string]rt.Ptr) {
	fields := [3]string{"row", "col", "val"}
	lengths := [3]int{len(x.row), len(x.col), len(x.val)}
	for i, data := range [3]any{x.row, x.col, x.val} {
		if lengths[i] == 0 {
			continue
		}
		ptr := b.alloc(uint64(4 * lengths[i]))
		b.Upload(b.runtime, b.Queue, ptr, data)
		buffers[prefix+"_"+fields[i]] = ptr
		if prefix == "c" {
			b.Result[i] = ptr
			b.Counts[i] = lengths[i]
		}
	}
}

func (b *Benchmark) prepareBuffers(s *solution) map[string]rt.Ptr {
	a, right := b.input(false), b.input(true)
	buffers := map[string]rt.Ptr{}
	b.stage("a", a, buffers)
	b.stage("b", right, buffers)
	b.stage("c", b.output(a, right), buffers)
	if s.WorkspaceBytes > 0 {
		// Numeric SpGEMM has at most 16 entries per output row.
		// The sole group starts at offset zero and needs no permutation.
		buffers["workspace"] = b.alloc(s.WorkspaceBytes)
		b.Upload(b.runtime, b.Queue, buffers["workspace"], make([]byte, min(s.WorkspaceBytes, 4)))
	}
	return buffers
}

func (b *Benchmark) checkOutput() error {
	got := matrix{make([]int32, b.Counts[0]), make([]int32, b.Counts[1]), make([]float32, b.Counts[2])}
	for i, dst := range [3]any{got.row, got.col, got.val} {
		if b.Counts[i] > 0 {
			if err := benchmarks.Read(b.runtime, b.Output[i], dst); err != nil {
				return err
			}
		}
	}
	return b.verify(got)
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("rocsparse requires one gfx942 GPU")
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
		for i, n := range b.Counts {
			if n > 0 {
				b.Output[i] = benchmarks.Download(b.runtime, b.Queue, b.Result[i], 4*n)
			}
		}
		b.Phase = 2
	case 2:
		if err := b.checkOutput(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
