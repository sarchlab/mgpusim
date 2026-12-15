package atomicops

import (
	_ "embed"
	"fmt"
	"log"
	"math/bits"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed atomic_operations.hsaco
var object []byte

type kernelArgs struct {
	Counters, Results       rt.Ptr
	Ops, Stride, LogSharing uint32
}

type State struct {
	benchmarks.Progress
	Parameters
	Context               rt.Context
	Queue                 rt.CommandQueue
	GPUs                  []int
	Arch                  arch.Type
	Unified               bool
	Counters, Results     rt.Ptr
	CounterOut, ResultOut rt.HostBuffer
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

func (b *Benchmark) allocate(words int, initial uint32) rt.Ptr {
	alloc := b.runtime.AllocateMemory
	if b.Unified {
		alloc = b.runtime.AllocateUnifiedMemory
	}
	ptr := alloc(b.Context, uint64(words)*4)
	data := make([]uint32, words)
	if initial != 0 {
		for i := range data {
			data[i] = initial
		}
	}
	b.Upload(b.runtime, b.Queue, ptr, data)
	return ptr
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("atomic_operations requires one gfx942 GPU")
	}
	if err := b.Validate(); err != nil {
		return err
	}
	co := insts.LoadKernelCodeObjectFromBytes(object, b.symbol())
	if co == nil {
		return fmt.Errorf("missing kernel %s", b.symbol())
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	b.Counters = b.allocate(b.counterWords(), b.initial())
	if b.ReturnValue {
		b.Results = b.allocate(b.numThreads(), 0xa5a5a5a5)
	}
	args := kernelArgs{b.Counters, b.Results, uint32(b.Ops), uint32(b.Stride), uint32(bits.TrailingZeros(uint(b.Sharing)))}
	b.runtime.EnqueueLaunchKernel(b.Queue, co,
		[3]uint32{uint32(b.numThreads()), 1, 1}, [3]uint16{uint16(b.Threads), 1, 1}, &args)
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
		b.CounterOut = benchmarks.Download(b.runtime, b.Queue, b.Counters, b.counterWords()*4)
		if b.ReturnValue {
			b.ResultOut = benchmarks.Download(b.runtime, b.Queue, b.Results, b.numThreads()*4)
		}
		b.Phase = 2
	case 2:
		data := make([]uint32, b.counterWords())
		if err := benchmarks.Read(b.runtime, b.CounterOut, data); err != nil {
			return err
		}
		var results []uint32
		if b.ReturnValue {
			results = make([]uint32, b.numThreads())
			if err := benchmarks.Read(b.runtime, b.ResultOut, results); err != nil {
				return err
			}
		}
		if err := b.verify(data, results); err != nil {
			return err
		}
		log.Printf("%s verified", b.symbol())
		b.Ended = true
	}
	return nil
}
