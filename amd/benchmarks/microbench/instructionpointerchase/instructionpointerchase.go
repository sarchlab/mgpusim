// Package instructionpointerchase runs a single gfx942 wave through a linked
// sequence of instruction blocks. Each node encodes its successor in code.
package instructionpointerchase

import (
	_ "embed"
	"fmt"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	waveSize = 64

	DefaultTargetBlocks = 16
	DefaultTargetOrder  = "sequential"
	DefaultPasses       = 1
)

// targetBlockCounts lists the layouts compiled into the shared gfx942 image.
var targetBlockCounts = []int{
	16, 32, 64, 128, 256, 512, 768, 896, 960, 1024, 1088, 1152, 1280, 1536, 2048, 4096,
}

//go:embed instruction_pointer_chase.hsaco
var codeObject []byte

type kernelArgs struct {
	Out    gpuruntime.Ptr
	Passes uint32
	_      uint32
}

// Benchmark executes one dispatch and optionally verifies its visit count.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	runtime *gpuruntime.Runtime
	kernel  *insts.KernelCodeObject
}

func NewBenchmark(runtime *gpuruntime.Runtime) *Benchmark {
	state := &State{
		Context:      runtime.Init(),
		TargetBlocks: DefaultTargetBlocks,
		TargetOrder:  DefaultTargetOrder,
		Passes:       DefaultPasses,
	}

	b := &Benchmark{State: state, runtime: runtime}
	b.Checkpoint = benchmarks.NewCheckpoint(state, b.loadKernel)

	return b
}

func kernelName(blocks int, order string) string {
	return fmt.Sprintf("instruction_pointer_chase_%d_%s", blocks, order)
}

// CheckParameters accepts the layouts and traversal counts in the hardware sweep.
func CheckParameters(blocks int, order string, passes int) error {
	if !slices.Contains(targetBlockCounts, blocks) {
		return fmt.Errorf("unsupported target block count %d; expected one of %v", blocks, targetBlockCounts)
	}
	if order != "sequential" && order != "shuffled" {
		return fmt.Errorf("unsupported target order %q; expected sequential or shuffled", order)
	}
	return checkPasses(passes)
}

func checkPasses(passes int) error {
	switch passes {
	case 1, 2, 4, 8:
		return nil
	default:
		return fmt.Errorf("unsupported pass count %d; expected 1, 2, 4, or 8", passes)
	}
}

func (b *Benchmark) loadKernel() error {
	image := codeObject
	name := kernelName(b.TargetBlocks, b.TargetOrder)
	if b.CodeRegions != 0 {
		if err := CheckPageParameters(b.CodeRegions, b.RegionSpacing, b.Passes); err != nil {
			return err
		}
		image, name = pageChaseCodeObject, pageKernelName(b.CodeRegions, b.RegionSpacing)
	} else {
		if err := CheckParameters(b.TargetBlocks, b.TargetOrder, b.Passes); err != nil {
			return err
		}
	}

	kernel := insts.LoadKernelCodeObjectFromBytes(image, name)
	if kernel == nil {
		return fmt.Errorf("failed to load kernel %s", name)
	}

	b.kernel = kernel
	return nil
}

func (b *Benchmark) SelectGPU(gpus []int) {
	b.GPUs = gpus
}

func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("instruction_pointer_chase requires -arch cdna3")
	}
	if len(b.GPUs) != 1 {
		return fmt.Errorf("instruction_pointer_chase requires one GPU; got %d", len(b.GPUs))
	}
	if err := b.loadKernel(); err != nil {
		return err
	}

	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)

	if b.UseUnifiedMemory {
		b.Output = b.runtime.AllocateUnifiedMemory(b.Context, 4)
	} else {
		b.Output = b.runtime.AllocateMemory(b.Context, 4)
	}
	b.Upload(b.runtime, b.Queue, b.Output, []uint32{0})

	args := kernelArgs{Out: b.Output, Passes: uint32(b.Passes)}
	b.runtime.EnqueueLaunchKernel(
		b.Queue, b.kernel, [3]uint32{waveSize, 1, 1}, [3]uint16{waveSize, 1, 1}, &args,
	)

	return nil
}

func (b *Benchmark) verify() error {
	result := []uint32{0}
	if err := benchmarks.Read(b.runtime, b.Readback, result); err != nil {
		return err
	}
	b.Readback = gpuruntime.HostBuffer{}

	blocks := b.TargetBlocks
	if b.CodeRegions != 0 {
		blocks = pageChaseTargetBlocks
	}
	want := uint32(blocks * b.Passes)
	if result[0] != want {
		return fmt.Errorf("instruction pointer chase visit count: expected %d, got %d", want, result[0])
	}
	return nil
}

// Step advances the benchmark after its prior queue work completes.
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
		b.Readback = benchmarks.Download(b.runtime, b.Queue, b.Output, 4)
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
