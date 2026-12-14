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
func (b *Benchmark) stage() (rt.HostBuffer, rt.Ptr) {
	src := b.runtime.AllocateHostBuffer(b.Queue, bufferBytes)
	b.Uploads = append(b.Uploads, src)
	base, reserved := b.runtime.PageTablePool(b.GPUs[0])
	next := uint64(src.Address) + bufferBytes
	gap := (base + reserved - next) & (bufferBytes - 1)
	if gap != 0 {
		padding := b.runtime.AllocateHostBuffer(b.Queue, int(gap))
		b.Uploads = append(b.Uploads, padding)
	}
	allocation := b.allocate(2 * bufferBytes)
	return src, (allocation + bufferBytes - 1) &^ (bufferBytes - 1)
}

// Reproduce a relative offset within one contiguous simulated backing.
// Align its physical start independently of the slot, then offset its
// virtual start so the 64 MiB target always has the same VA. The actual
// hardware frame addresses are unknown. No timing depends on the label.
func (b *Benchmark) stageWindow() (rt.HostBuffer, rt.Ptr) {
	base, reserved := b.runtime.PageTablePool(b.GPUs[0])
	if prefix := (-(base + reserved)) & (windowBytes - 1); prefix != 0 {
		b.allocate(prefix)
	}
	src := b.runtime.AllocateHostBuffer(b.Queue, windowBytes)
	b.Uploads = append(b.Uploads, src)
	next := uint64(src.Address) + windowBytes
	offset := uint64(b.Slot) * slotBytes
	gap := windowBytes + ((-next) & (windowBytes - 1)) - offset
	padding := b.runtime.AllocateHostBuffer(b.Queue, int(gap))
	b.Uploads = append(b.Uploads, padding)
	backing := b.allocate(2 * windowBytes)
	return src, backing + rt.Ptr(offset)
}

func (b *Benchmark) uploadRing(offsets []uint32) (rt.Ptr, error) {
	stage, chunk := b.stage, bufferBytes
	if b.Placement != "" {
		stage, chunk = b.stageWindow, slotBytes
	}
	src, data := stage()
	b.Result = b.allocate(8)
	b.Upload(b.runtime, b.Queue, b.Result, []uint32{0xffffffff, 0xffffffff})
	if err := b.runtime.WriteHost(src, ring(offsets, src.ByteSize)); err != nil {
		return 0, err
	}
	for off := 0; off < src.ByteSize; off += chunk {
		b.runtime.EnqueueMemCopyH2D(b.Queue, data+rt.Ptr(off), src.Address+rt.Ptr(off), chunk)
	}
	return data, nil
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
	offsets := b.offsets()
	data, err := b.uploadRing(offsets)
	if err != nil {
		return err
	}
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
