// Package dispatchvariants replays the seven gfx942 launch controls from
// gpu_benchmarks/tier1/dispatch_variants using the measured code object.
package dispatchvariants

import (
	_ "embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed dispatch_variants.hsaco
var image []byte

// State persists the next launch and the current order of the two buffers.
type State struct {
	benchmarks.Progress
	Arch                             arch.Type
	Variant                          string
	LaunchCount, GridSide, BlockSide int
	Gpus                             []int
	Context                          rt.Context
	Queue                            rt.CommandQueue
	Src, Dst                         rt.Ptr
	Readbacks                        [2]rt.HostBuffer
}

// Benchmark runs one variant in a single queue, draining after every launch.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt     *rt.Runtime
	kernel *insts.KernelCodeObject
}

// NewBenchmark uses the hardware benchmark's default parameters.
func NewBenchmark(r *rt.Runtime) *Benchmark {
	b := &Benchmark{rt: r, State: &State{
		Context: r.Init(), Arch: arch.CDNA3, Variant: "bare",
		LaunchCount: 1, GridSide: 4, BlockSide: 16,
	}}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)
	return b
}

func (b *Benchmark) SelectGPU(gpus []int) { b.Gpus = gpus }

func (b *Benchmark) SetUnifiedMemory() {
	panic("dispatch_variants requires device allocations")
}

func (b *Benchmark) bind() error {
	if b.Arch != arch.CDNA3 || len(b.Gpus) != 1 {
		return fmt.Errorf("dispatch_variants requires one gfx942 GPU")
	}
	if b.GridSide < 1 || b.GridSide > 16 || b.BlockSide < 1 || b.BlockSide > 32 ||
		b.GridSide*b.BlockSide < 3 {
		return fmt.Errorf("invalid grid-side %d or block-side %d", b.GridSide, b.BlockSide)
	}
	switch b.LaunchCount {
	case 1, 16, 256, 4096:
	default:
		return fmt.Errorf("invalid launch-count %d", b.LaunchCount)
	}
	switch b.Variant {
	case "bare", "unused_args", "same_end", "cp_end", "one_read", "arg_only", "stencil2d_kernel":
	default:
		return fmt.Errorf("unknown dispatch variant %q", b.Variant)
	}
	kernel := insts.LoadKernelCodeObjectFromBytes(image, b.Variant)
	if kernel == nil {
		return fmt.Errorf("missing kernel %q", b.Variant)
	}
	b.kernel = kernel
	return nil
}

type explicitArgs struct {
	Src, Dst rt.Ptr
	N        int32
}

// fullArgs follows the 280-byte descriptor including the implicit arguments
// at offsets 24 (launch dimensions), 64 (global offsets) and 88 (grid rank).
type fullArgs struct {
	Src, Dst     rt.Ptr
	N            int32
	_            uint32
	Launch       benchmarks.GFX942LaunchDimensions
	_            [16]byte
	GlobalOffset [3]uint64
	GridDims     uint16
	_            [190]byte
}

func (b *Benchmark) args(grid [3]uint32, group [3]uint16) any {
	n := int32(grid[0])
	switch b.Variant {
	case "bare":
		return nil
	case "unused_args":
		return &explicitArgs{b.Src, b.Dst, n}
	default:
		// The runtime handles the five-dword preload for cp_end.
		return &fullArgs{
			Src: b.Src, Dst: b.Dst, N: n,
			Launch: benchmarks.NewGFX942LaunchDimensions(grid, group), GridDims: 2,
		}
	}
}

func (b *Benchmark) setup() error {
	if err := b.bind(); err != nil {
		return err
	}
	b.rt.SelectGPU(b.Context, b.Gpus[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	x, y := inputs(b.GridSide * b.BlockSide)
	b.Src = b.rt.AllocateMemory(b.Context, uint64(len(x)*4))
	b.Dst = b.rt.AllocateMemory(b.Context, uint64(len(y)*4))
	b.Upload(b.rt, b.Queue, b.Src, x)
	b.Upload(b.rt, b.Queue, b.Dst, y)
	b.Phase = 1
	return nil
}

// Step returns after each dispatch so the runner waits for its completion
// before submitting another, like the HIP event wait in the original loop.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}
	if b.Phase == 0 {
		return b.setup()
	}
	n := b.GridSide * b.BlockSide
	switch {
	case b.Phase <= b.LaunchCount:
		grid := [3]uint32{uint32(n), uint32(n), 1}
		group := [3]uint16{uint16(b.BlockSide), uint16(b.BlockSide), 1}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel, grid, group, b.args(grid, group))
		b.Src, b.Dst = b.Dst, b.Src
		b.Phase++
	case !b.Verification:
		b.Ended = true
	case b.Phase == b.LaunchCount+1:
		b.Readbacks[0] = benchmarks.Download(b.rt, b.Queue, b.Src, 4*n*n)
		b.Readbacks[1] = benchmarks.Download(b.rt, b.Queue, b.Dst, 4*n*n)
		b.Phase++
	default:
		if err := b.verify(n); err != nil {
			return err
		}
		log.Print("Passed!")
		b.Ended = true
	}
	return nil
}
