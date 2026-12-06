package widememory

import (
	"embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed *.hsaco
var kernels embed.FS

type State struct {
	benchmarks.Progress
	Parameters
	Context                  rt.Context
	Queue                    rt.CommandQueue
	GPUs                     []int
	Arch                     arch.Type
	Unified                  bool
	Data, Output             rt.Ptr
	DataResult, OutputResult rt.HostBuffer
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

func (b *Benchmark) allocate(words int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(words)*4)
	}
	return b.runtime.AllocateMemory(b.Context, uint64(words)*4)
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("wide memory requires one gfx942 GPU")
	}
	if err := b.Validate(); err != nil {
		return err
	}
	name := b.symbol()
	object, err := kernels.ReadFile(name + ".hsaco")
	if err != nil {
		return err
	}
	code := insts.LoadKernelCodeObjectFromBytes(object, name)
	if code == nil {
		return fmt.Errorf("missing kernel %s", name)
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	b.initialize()
	threads := uint32(64 * b.NumWaves)
	args := struct {
		Data, Output  rt.Ptr
		Layout, Count uint32
	}{b.Data, b.Output, uint32(b.layout()), uint32(b.Count)}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, [3]uint32{threads, 1, 1}, [3]uint16{uint16(threads), 1, 1}, &args)
	return nil
}

func (b *Benchmark) initialize() {
	data, output := b.initialBuffers()
	b.Data = b.allocate(len(data))
	b.Output = b.allocate(len(output))
	b.Upload(b.runtime, b.Queue, b.Data, data)
	b.Upload(b.runtime, b.Queue, b.Output, output)
}

func (b *Benchmark) verifyBuffer(buffer rt.HostBuffer, want []uint32, name string) error {
	got := make([]uint32, len(want))
	if err := benchmarks.Read(b.runtime, buffer, got); err != nil {
		return err
	}
	for i, x := range got {
		if x != want[i] {
			return fmt.Errorf("%s %s word %d: got %#x, want %#x", b.symbol(), name, i, x, want[i])
		}
	}
	return nil
}

func (b *Benchmark) verify() error {
	data, out := b.expectedBuffers()
	if err := b.verifyBuffer(b.DataResult, data, "data"); err != nil {
		return err
	}
	if err := b.verifyBuffer(b.OutputResult, out, "output"); err != nil {
		return err
	}
	log.Printf("%s verified", b.symbol())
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
		b.DataResult = benchmarks.Download(b.runtime, b.Queue, b.Data, 4*(b.payloadWords()+1))
		b.OutputResult = benchmarks.Download(b.runtime, b.Queue, b.Output, 4*(64*b.NumWaves+1))
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
