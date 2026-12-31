package storeacklatency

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

func (b *Benchmark) allocate(size int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(size))
	}
	return b.runtime.AllocateMemory(b.Context, uint64(size))
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("store ack latency requires one gfx942 GPU")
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
	data, sums := guarded(b.dataWords(), true), guarded(b.sumWords(), false)
	b.Data = dataStart(b.allocate(4*len(data) + alignment))
	b.Sums = b.allocate(4 * len(sums))
	b.Upload(b.runtime, b.Queue, b.Data, data)
	b.Upload(b.runtime, b.Queue, b.Sums, sums)
	payload := b.Data + rt.Ptr(b.firstWord()*4)
	args := struct {
		Data, Checksum                                rt.Ptr
		SlabsPerWave, WavesWithExtraSlab, Sweeps, Pad uint32
	}{payload, b.Sums, uint32(b.KiBPerWave), 0, uint32(b.Sweeps), 0}
	groupSize := b.Waves * 64
	grid := [3]uint32{uint32(groupSize), 1, 1}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, grid, [3]uint16{uint16(groupSize), 1, 1}, &args)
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
	data, sums := b.expectedData(), guarded(b.sumWords(), false)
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
		b.DataResult = benchmarks.Download(b.runtime, b.Queue, b.Data, 4*b.dataWords())
		b.SumsResult = benchmarks.Download(b.runtime, b.Queue, b.Sums, 4*b.sumWords())
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
