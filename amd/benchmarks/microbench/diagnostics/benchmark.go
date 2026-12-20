package diagnostics

import (
	"embed"
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed *.hsaco
var programs embed.FS

type State struct {
	benchmarks.Progress
	Parameters
	Context                   rt.Context
	Queue                     rt.CommandQueue
	GPUs                      []int
	Arch                      arch.Type
	Unified                   bool
	Data, Out                 rt.Ptr
	DataReadback, OutReadback rt.HostBuffer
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

func (b *Benchmark) SelectGPU(gpus []int) { b.GPUs = gpus }
func (b *Benchmark) SetUnifiedMemory()    { b.Unified = true }

func (b *Benchmark) allocate(data []uint32) rt.Ptr {
	allocate := b.runtime.AllocateMemory
	if b.Unified {
		allocate = b.runtime.AllocateUnifiedMemory
	}
	ptr := allocate(b.Context, uint64(len(data))*4)
	b.Upload(b.runtime, b.Queue, ptr, data)
	return ptr
}

func filled(words int, value uint32) []uint32 {
	data := make([]uint32, words)
	for i := range data {
		data[i] = value
	}
	return data
}

func (b *Benchmark) submit(l launch) error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("%s requires a single gfx942 GPU", b.Family)
	}
	image, err := programs.ReadFile(b.Family + ".hsaco")
	if err != nil {
		return err
	}
	co := insts.LoadKernelCodeObjectFromBytes(image, l.symbol)
	if co == nil {
		return fmt.Errorf("missing kernel %s", l.symbol)
	}

	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	switch b.Family {
	case MemoryReturn:
		b.Data = b.allocate(returnData())
		if b.Data%128 != 0 {
			return fmt.Errorf("memory return input must be 128-byte aligned")
		}
	case Service, Polling:
		b.Data = b.allocate(filled(dataWords, b.initialWord()))
		if b.Data%4096 != 0 {
			return fmt.Errorf("scalar payload must start on a 4 KiB boundary")
		}
	}
	b.Out = b.allocate(filled(l.outputWords, ^uint32(0)))
	grid := [3]uint32{uint32(l.blocks * l.threads), 1, 1}
	group := [3]uint16{uint16(l.threads), 1, 1}
	b.runtime.EnqueueLaunchKernel(b.Queue, co, grid, group, b.arguments(b.Data, b.Out))
	return nil
}

func (b *Benchmark) readbackWords() int {
	if b.Family == MemoryReturn {
		return returnDataWords
	}
	return dataWords
}

func (b *Benchmark) readResults(l launch) error {
	var data []uint32
	if b.Data != 0 {
		data = make([]uint32, b.readbackWords())
		if err := benchmarks.Read(b.runtime, b.DataReadback, data); err != nil {
			return err
		}
	}
	out := make([]uint32, l.outputWords)
	if err := benchmarks.Read(b.runtime, b.OutReadback, out); err != nil {
		return err
	}
	return b.verify(data, out)
}

// Step separates the dispatch and verification by the runner's queue drain.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.runtime); err != nil {
		return err
	}
	if err := b.Validate(); err != nil {
		return err
	}
	l := b.launch()
	switch b.Phase {
	case 0:
		if err := b.submit(l); err != nil {
			return err
		}
		b.Phase = 1
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		if b.Data != 0 {
			b.DataReadback = benchmarks.Download(b.runtime, b.Queue, b.Data, b.readbackWords()*4)
		}
		b.OutReadback = benchmarks.Download(b.runtime, b.Queue, b.Out, l.outputWords*4)
		b.Phase = 2
	case 2:
		if err := b.readResults(l); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
