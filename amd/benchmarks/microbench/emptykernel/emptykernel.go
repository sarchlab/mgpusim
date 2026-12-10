// Package emptykernel implements the empty_kernel launch-overhead microbenchmark,
// ported from sarchlab/gpu_benchmarks (tier1/empty_kernel) for the MGPUSim MI300X
// (CDNA3 / gfx942) model.
//
// The kernel does no application work. Calibration compares the simulator's
// command-processor dispatch interval with the GPU-side profiler duration for
// the corresponding launch. The hardware benchmark also reports a separate
// host launch-and-synchronize time. The kernel binary is compiled for gfx942
// only (see native/), so the benchmark must be run with `-arch cdna3`.
package emptykernel

import (
	// embed hsaco files
	_ "embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// Benchmark defines the empty_kernel benchmark.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	hsaco *insts.KernelCodeObject
}

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

var releaseFences = map[string]kernels.FenceScope{
	"none":   kernels.FenceScopeNone,
	"agent":  kernels.FenceScopeAgent,
	"system": kernels.FenceScopeSystem,
}

// NewBenchmark returns a new empty_kernel benchmark.
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{LaunchCount: 1, SyncMode: "each"}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = b.rt.Init()

	return b
}

func (b *Benchmark) loadProgram() {
	b.hsaco = insts.LoadKernelCodeObjectFromBytes(
		cdna3HSACOBytes, "empty_kernel")
	if b.hsaco == nil {
		log.Panic("Failed to load kernel binary")
	}
}

// SelectGPU selects the GPUs to run on. empty_kernel uses a single GPU.
func (b *Benchmark) SelectGPU(gpus []int) {
	b.Gpus = gpus
}

// SetUnifiedMemory requests the use of unified memory.
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) setup() {
	if b.Arch != arch.CDNA3 {
		log.Panic("the empty_kernel benchmark ships only a gfx942 " +
			"kernel; run with -arch cdna3 -gpu mi300x")
	}

	b.loadProgram()

	b.rt.SelectGPU(b.Context, b.Gpus[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
}

func (b *Benchmark) exec() {
	if b.NumBlocks <= 0 {
		b.NumBlocks = 1
	}
	if b.BlockSize <= 0 {
		b.BlockSize = 256
	}

	grid := [3]uint32{uint32(b.NumBlocks * b.BlockSize), 1, 1}
	group := [3]uint16{uint16(b.BlockSize), 1, 1}
	if b.ReleaseFence == "" {
		b.rt.EnqueueLaunchKernel(b.Queue, b.hsaco, grid, group, nil)
		return
	}
	b.rt.EnqueueLaunchKernelWithReleaseFence(b.Queue, b.hsaco, grid, group, nil, releaseFences[b.ReleaseFence])
}

// Verify is a no-op: the empty kernel produces no output to check.
func (b *Benchmark) verify() error {
	log.Printf("Passed!\n")

	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}

	if b.Phase == 0 {
		if b.LaunchCount < 1 {
			return fmt.Errorf("launch-count must be positive")
		}
		if b.SyncMode != "each" && b.SyncMode != "end" {
			return fmt.Errorf("sync-mode must be each or end")
		}
		if _, ok := releaseFences[b.ReleaseFence]; b.ReleaseFence != "" && !ok {
			return fmt.Errorf("release-fence must be none, agent, or system")
		}
		b.setup()
	}
	if b.Phase < b.LaunchCount {
		// Between host phases, the runner drains the queue. In end mode,
		// enqueue the entire sequence in one phase so no drain interrupts it.
		submissions := 1
		if b.SyncMode == "end" {
			submissions = b.LaunchCount
		}
		for range submissions {
			b.exec()
		}
		b.Phase += submissions
		return nil
	}
	if b.Verification {
		if err := b.verify(); err != nil {
			return err
		}
	}
	b.Ended = true
	return nil
}
