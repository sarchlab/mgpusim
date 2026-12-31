// Package instructionfetchlayout shifts one straight-line GEMM setup across
// a code boundary and executes it twice on a single MI300X queue.
package instructionfetchlayout

import (
	_ "embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed instruction_fetch_layout.hsaco
var image []byte

const untouched uint32 = 0xfeedc0de

type Parameters struct {
	ShiftBytes, Workgroups, WavesPerGroup, LaunchCount int
}

func (p Parameters) Validate() error {
	switch p.ShiftBytes {
	case 0, 64, 128, 256, 508, 512, 516, 768:
	default:
		return fmt.Errorf("no instruction layout at shift %d", p.ShiftBytes)
	}
	if (p.Workgroups != 1 && p.Workgroups != 16) || p.WavesPerGroup != 4 || p.LaunchCount != 2 {
		return fmt.Errorf("expected two launches of 1 or 16 workgroups with 4 waves each")
	}
	return nil
}

type State struct {
	benchmarks.Progress
	Parameters
	Arch    arch.Type
	GPUs    []int
	Context rt.Context
	Queue   rt.CommandQueue
	Errors  rt.HostBuffer
}

type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt     *rt.Runtime
	kernel *insts.KernelCodeObject
}

func NewBenchmark(r *rt.Runtime) *Benchmark {
	b := &Benchmark{rt: r, State: &State{
		Context: r.Init(), Arch: arch.CDNA3,
		Parameters: Parameters{Workgroups: 1, WavesPerGroup: 4, LaunchCount: 2},
	}}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)
	return b
}

func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }

// The only user buffer is mapped host memory, independent of the allocation policy.
func (b *Benchmark) SetUnifiedMemory() {}

func (b *Benchmark) bind() error {
	if err := b.Validate(); err != nil {
		return err
	}
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("instruction fetch layout requires one gfx942 GPU")
	}
	symbol := fmt.Sprintf("instruction_fetch_layout_%d", b.ShiftBytes)
	b.kernel = insts.LoadKernelCodeObjectFromBytes(image, symbol)
	if b.kernel == nil {
		return fmt.Errorf("missing kernel %s", symbol)
	}
	return nil
}

type kernelArgs struct {
	Setup  [26]uint32
	Errors rt.Ptr
}

func (b *Benchmark) args() *kernelArgs {
	// Match the 104-byte hipBLASLt prefix, including null pointers. This code
	// stops before the matrix loads. Each launch has its own flag per wave.
	return &kernelArgs{
		Setup: [26]uint32{
			1, 0x20104001, 0x4c080006, 16, 64, 64, 1, 64,
			0, 0, 0, 0, 64, 0, 64, 0, 0x3f800000, 0, 0, 0, 0, 0, 64, 0, 64, 0,
		},
		Errors: b.Errors.Address + rt.Ptr(4*b.Phase*b.Workgroups*b.WavesPerGroup),
	}
}

func (b *Benchmark) setup() error {
	if err := b.bind(); err != nil {
		return err
	}
	b.rt.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	flags := make([]uint32, b.Workgroups*b.WavesPerGroup*b.LaunchCount)
	for i := range flags {
		flags[i] = untouched
	}
	// As with hipHostMallocMapped, initializing the flags issues no device copy.
	b.Errors = b.rt.AllocateHostBuffer(b.Queue, 4*len(flags))
	return b.rt.WriteHost(b.Errors, flags)
}

func (b *Benchmark) finish() error {
	if !b.Verification {
		return b.rt.FreeMemory(b.Context, b.Errors.Address)
	}
	flags := make([]uint32, b.Errors.ByteSize/4)
	if err := benchmarks.Read(b.rt, b.Errors, flags); err != nil {
		return err
	}
	waves := b.Workgroups * b.WavesPerGroup
	for i, v := range flags {
		if v != untouched {
			return fmt.Errorf("GEMM setup register mismatch at launch %d, wave %d", i/waves+1, i%waves)
		}
	}
	log.Printf("%s verified", b.kernel.Symbol.Name)
	return nil
}

// Step yields after each enqueue. The runner drains the queue before the
// next call, matching the two synchronized HIP launches.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if b.Phase == 0 {
		if err := b.setup(); err != nil {
			return err
		}
	}
	if b.Phase < b.LaunchCount {
		size := b.WavesPerGroup * 64
		grid := [3]uint32{uint32(size * b.Workgroups), 1, 1}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel, grid, [3]uint16{uint16(size), 1, 1}, b.args())
		b.Phase++
		return nil
	}
	if err := b.finish(); err != nil {
		return err
	}
	b.Ended = true
	return nil
}
