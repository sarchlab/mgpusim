package l2indexprobe

import (
	_ "embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed l2_index_probe.hsaco
var object []byte

const kernelName = "l2_index_probe"

type kernelArgs struct {
	Data, Result rt.Ptr
	Steps, Start uint32
}

type State struct {
	benchmarks.Progress
	Parameters
	Context rt.Context
	Queue   rt.CommandQueue
	GPUs    []int
	Arch    arch.Type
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

func (b *Benchmark) allocate(size uint64) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, size)
	}
	return b.runtime.AllocateMemory(b.Context, size)
}

// Reserve the upload buffer before the first GPU allocation. In a fresh
// simulation the GPU frames start just after the page table pool. Match
// the low virtual and physical bits by reserving only CPU address space.
// Rounding the allocation address up then aligns both for the default
// contiguous allocator, without changing either the kernel or its copies.
func (b *Benchmark) stage() rt.HostBuffer {
	src := b.runtime.AllocateHostBuffer(b.Queue, bufferBytes)
	b.Uploads = append(b.Uploads, src)
	base, reserved := b.runtime.PageTablePool(b.GPUs[0])
	next := uint64(src.Address) + bufferBytes
	gap := (base + reserved - next) & (bufferBytes - 1)
	if gap != 0 {
		padding := b.runtime.AllocateHostBuffer(b.Queue, int(gap))
		b.Uploads = append(b.Uploads, padding)
	}
	return src
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("l2_index_probe requires one gfx942 GPU")
	}
	if err := b.Validate(); err != nil {
		return err
	}
	code := insts.LoadKernelCodeObjectFromBytes(object, kernelName)
	if code == nil {
		return fmt.Errorf("missing kernel %s", kernelName)
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	src := b.stage()
	base := b.allocate(2 * bufferBytes)
	data := (base + bufferBytes - 1) &^ (bufferBytes - 1)
	b.Result = b.allocate(8)
	offsets := b.offsets()
	b.Upload(b.runtime, b.Queue, b.Result, []uint32{0xffffffff, 0xffffffff})
	if err := b.runtime.WriteHost(src, ring(offsets)); err != nil {
		return err
	}
	b.runtime.EnqueueMemCopyH2D(b.Queue, data, src.Address, src.ByteSize)
	args := kernelArgs{data, b.Result, b.steps(), offsets[0]}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, &args)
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
		b.Output = benchmarks.Download(b.runtime, b.Queue, b.Result, 8)
		b.Phase = 2
	case 2:
		var got [2]uint32
		if err := benchmarks.Read(b.runtime, b.Output, got[:]); err != nil {
			return err
		}
		if want := b.expected(); got != want {
			return fmt.Errorf("%s: got [offset sum] %#x, want %#x", kernelName, got, want)
		}
		log.Printf("%s verified", kernelName)
		b.Ended = true
	}
	return nil
}
