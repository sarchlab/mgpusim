package globalmemoryconcurrency

import (
	"embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed global_memory_*.hsaco
var objects embed.FS

type State struct {
	benchmarks.Progress
	Parameters
	Context                         rt.Context
	Queue                           rt.CommandQueue
	GPUs                            []int
	Arch                            arch.Type
	Unified                         bool
	Data, Status                    rt.Ptr
	PayloadReadback, StatusReadback rt.HostBuffer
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

func (b *Benchmark) allocate(bytes int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(bytes))
	}
	return b.runtime.AllocateMemory(b.Context, uint64(bytes))
}

func (b *Benchmark) submit(g geometry) error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("global_memory_concurrency requires -arch cdna3")
	}
	if len(b.GPUs) != 1 {
		return fmt.Errorf("global_memory_concurrency requires one GPU")
	}
	name := "global_memory_" + b.Operation
	object, err := objects.ReadFile(name + ".hsaco")
	if err != nil {
		return err
	}
	code := insts.LoadKernelCodeObjectFromBytes(object, name)
	if code == nil {
		return fmt.Errorf("missing gfx942 kernel %s", name)
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	b.uploadBuffers(g)

	grid := [3]uint32{uint32(g.groups * blockSize), 1, 1}
	block := [3]uint16{blockSize, 1, 1}
	args := struct {
		Data, Status                          rt.Ptr
		Words, FirstLimit, StepWords, Padding uint32
	}{b.Data, b.Status, uint32(b.PayloadBytes / 4), uint32(g.firstLimit), uint32(g.stepWords), 0}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, grid, block, &args)
	return nil
}

func (b *Benchmark) uploadBuffers(g geometry) {
	data := make([]uint32, b.PayloadBytes/4)
	for i := range data {
		data[i] = sentinel
		if b.Operation == "read" || b.Operation == "control_read" {
			data[i] = payloadValue(i)
		}
	}
	status := make([]uint32, g.groups*statusWordsPerGroup)
	for i := range status {
		status[i] = sentinel
	}
	b.Data = b.allocate(b.PayloadBytes)
	b.Status = b.allocate(len(status) * 4)
	b.Upload(b.runtime, b.Queue, b.Data, data)
	b.Upload(b.runtime, b.Queue, b.Status, status)
}

func (b *Benchmark) verify(g geometry) error {
	status := make([]uint32, g.groups*statusWordsPerGroup)
	if err := benchmarks.Read(b.runtime, b.StatusReadback, status); err != nil {
		return err
	}
	for i, v := range status {
		want := sentinel
		if i%statusWordsPerGroup < blockSize/waveSize {
			want = 0
		}
		if v != want {
			return fmt.Errorf("status word %d: got %#x, want %#x", i, v, want)
		}
	}
	data := make([]uint32, b.PayloadBytes/4)
	if err := benchmarks.Read(b.runtime, b.PayloadReadback, data); err != nil {
		return err
	}
	for i, v := range data {
		want := payloadValue(i)
		if b.Operation == "control_write" {
			want = sentinel
		}
		if v != want {
			return fmt.Errorf("word %d: got %#x, want %#x", i, v, want)
		}
	}
	log.Print("global_memory_concurrency verified")
	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.runtime); err != nil {
		return err
	}
	g, err := b.geometry()
	if err != nil {
		return err
	}
	switch b.Phase {
	case 0:
		if err := b.submit(g); err != nil {
			return err
		}
		b.Phase = 1
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.StatusReadback = benchmarks.Download(b.runtime, b.Queue, b.Status, 4*g.groups*statusWordsPerGroup)
		b.PayloadReadback = benchmarks.Download(b.runtime, b.Queue, b.Data, b.PayloadBytes)
		b.Phase = 2
	case 2:
		if err := b.verify(g); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
