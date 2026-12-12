package memorylevelbandwidth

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
	Context                rt.Context
	Queue                  rt.CommandQueue
	GPUs                   []int
	Arch                   arch.Type
	Unified                bool
	Data, Sums             rt.Ptr
	DataResult, SumsResult rt.HostBuffer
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
		return fmt.Errorf("memory level bandwidth requires one gfx942 GPU")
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
	data, sums := b.initialBuffers()
	b.Data, b.Sums = b.allocate(len(data)), b.allocate(len(sums))
	b.Upload(b.runtime, b.Queue, b.Data, data)
	b.Upload(b.runtime, b.Queue, b.Sums, sums)
	q, r := b.partition()
	args := struct {
		Data, Checksum                                rt.Ptr
		SlabsPerWave, WavesWithExtraSlab, Sweeps, Pad uint32
	}{b.Data, b.Sums, uint32(q), uint32(r), uint32(b.sweeps()), 0}
	grid := [3]uint32{uint32(b.Workgroups * groupSize), 1, 1}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, grid, [3]uint16{groupSize, 1, 1}, &args)
	return nil
}

func (b *Benchmark) verifyBuffer(buffer rt.HostBuffer, want []uint32, name string) error {
	got := make([]uint32, len(want))
	if err := benchmarks.Read(b.runtime, buffer, got); err != nil {
		return err
	}
	for i, x := range got {
		if x != want[i] {
			return fmt.Errorf("verification failed: %s %s word %d: got %#x, want %#x", b.symbol(), name, i, x, want[i])
		}
	}
	return nil
}

func (b *Benchmark) verify() error {
	data, sums := b.expectedBuffers()
	if err := b.verifyBuffer(b.DataResult, data, "data"); err != nil {
		return err
	}
	if err := b.verifyBuffer(b.SumsResult, sums, "checksum"); err != nil {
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
		b.DataResult = benchmarks.Download(b.runtime, b.Queue, b.Data, 4*(b.slabs()*slabWords+guardWords))
		b.SumsResult = benchmarks.Download(b.runtime, b.Queue, b.Sums, 4*(b.waves()*64+guardWords))
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
